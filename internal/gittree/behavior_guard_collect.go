package gittree

import (
	"bytes"
	"context"
	"io"
	"os"
	"os/exec"
	"strings"
	"time"

	"github.com/djalmajr/soho/internal/platform"
)

// The bounds of one guard collection: at most guardPatchLimit captured bytes
// and five seconds per call, whichever ends first with the caller's context.
// Output is read through a bounded writer, so Git output never grows the
// caller's memory past the limit.
const (
	guardPatchLimit   = 1 << 20
	guardPatchTimeout = 5 * time.Second
)

// collectGuardRemovals reads one trusted repository-relative file's patch
// between the verified base commit and the worktree, and returns the removed
// behavior guards it contains. It is read-only: one bounded Git command, with
// no worktree, index, config or report writes.
//
// The second result reports whether the evidence is clean and complete. It is
// false whenever the Git command fails, is canceled, times out or writes more
// than guardPatchLimit bytes, or the patch parser refuses the output
// (multi-file, combined, incomplete, binary or malformed). The removals are
// nil whenever the evidence is unavailable, so a caller never reads a partial
// conclusion; a successful empty patch is available with no removals.
func collectGuardRemovals(ctx context.Context, env platform.Env, tree, base, relPath string) ([]removedGuard, bool) {
	ctx, cancel := context.WithTimeout(ctx, guardPatchTimeout)
	defer cancel()
	// The base is the caller's verified commit id and the path is trusted,
	// but --literal-pathspecs still keeps glob syntax in the path literal, and
	// -- ends option parsing before it. --no-replace-objects is a global
	// option, so replacement refs cannot substitute the verified base's
	// contents, and -C fixes the worktree. The diff is zero-context against
	// the base with external diff, text conversion, colors, renames and
	// submodule entries disabled.
	args := []string{
		"--no-replace-objects",
		"-C", tree,
		"--literal-pathspecs",
		"--no-pager",
		"-c", "color.ui=false",
		"-c", "core.autocrlf=false",
		"diff",
		"--no-color",
		"--no-ext-diff",
		"--no-textconv",
		"--no-renames",
		"--ignore-submodules=all",
		"--inter-hunk-context=0",
		"-U0",
		base,
		"--",
		relPath,
	}
	capture, ok := captureGuardCommand(ctx, env, args)
	if !ok {
		return nil, false
	}
	return guardPatchEvidence(ctx, capture.waitErr, capture.readErr, capture.over, relPath, capture.data)
}

// guardCapture is one parent-owned bounded capture of a Git command's stdout:
// the bytes kept within guardPatchLimit, whether the output overran that cap,
// and the two completion errors the evidence decisions distinguish. A nil
// waitErr and readErr with over false mean the direct process exited
// successfully and the drain ended at a normal EOF.
type guardCapture struct {
	data    string
	over    bool
	waitErr error
	readErr error
}

// captureGuardCommand runs one Git command in the collector's isolated
// environment and captures its stdout through a parent-owned bounded writer.
// It is the single bounded command runner the guard collectors share, so no
// caller grows its own unbounded one.
//
// ok is false when Git cannot be found, the capture pipe cannot be
// established or the command cannot be started. The caller's context bounds
// process collection and draining together: a direct process that exits while
// a descendant keeps the capture pipe open is still stopped at the deadline,
// not when that descendant closes it. The returned capture is the raw
// completion state; the caller decides the evidence from it and from its own
// context, exactly as the patch and inventory decisions do.
func captureGuardCommand(ctx context.Context, env platform.Env, args []string) (guardCapture, bool) {
	git, ok := platform.FindExecutable("git", env, platform.Current())
	if !ok {
		return guardCapture{}, false
	}
	cmd := exec.CommandContext(ctx, git, args...)
	// collectorGitEnv drops every inherited GIT_* selector and override, so
	// neither the caller's repository metadata, object stores, config nor
	// pathspec interpretation can decide what this Git reads.
	cmd.Env = collectorGitEnv(env).List()
	// stderr goes to the subprocess's null stream (the nil default), never a
	// writer that would need its own copy pipe.
	readEnd, writeEnd, err := os.Pipe()
	if err != nil {
		return guardCapture{}, false
	}
	cmd.Stdout = writeEnd
	output := &boundedOutput{limit: guardPatchLimit}
	if err := cmd.Start(); err != nil {
		_ = readEnd.Close()
		_ = writeEnd.Close()
		return guardCapture{}, false
	}
	// The parent keeps only the read end, so it owns when the capture stops;
	// the child and any descendant it starts share the write end.
	if err := writeEnd.Close(); err != nil {
		_ = readEnd.Close()
		_ = cmd.Wait()
		return guardCapture{}, false
	}
	// The parent-owned reader reuses io.Copy: it reports nil only at a normal
	// EOF, so a read error after a valid prefix stays distinguishable from a
	// complete drain.
	readErrCh := make(chan error, 1)
	go func() {
		_, err := io.Copy(output, readEnd)
		_ = readEnd.Close()
		readErrCh <- err
	}()
	waitDone := make(chan error, 1)
	go func() { waitDone <- cmd.Wait() }()
	// The deadline bounds process collection and draining together: a direct
	// process that exits while a descendant keeps the capture pipe open is
	// still stopped at the deadline, not when that descendant closes it.
	var waitErr, readErr error
	select {
	case waitErr = <-waitDone:
		select {
		case readErr = <-readErrCh:
		case <-ctx.Done():
			_ = readEnd.Close()
			<-readErrCh
			return guardCapture{}, false
		}
	case <-ctx.Done():
		_ = readEnd.Close()
		waitErr = <-waitDone
		<-readErrCh
		return guardCapture{}, false
	}
	return guardCapture{data: output.buf.String(), over: output.over, waitErr: waitErr, readErr: readErr}, true
}

// collectorGitEnv is the collector's private subprocess environment: every
// inherited GIT_* variable is dropped case-insensitively, the way the lint
// scope reader does, so no caller selector or override (repository, worktree,
// index, common dir, object stores, config, pathspec interpretation) can
// decide which repository, objects or pathspec Git reads. The supplied PATH,
// the non-Git environment and Git's ordinary filesystem-based configuration
// discovery stay; optional locks are disabled again and the locale is fixed.
func collectorGitEnv(env platform.Env) platform.Env {
	clean := platform.Env{}
	for k, v := range env {
		if strings.HasPrefix(strings.ToUpper(k), "GIT_") {
			continue
		}
		clean[k] = v
	}
	clean["GIT_OPTIONAL_LOCKS"] = "0"
	clean["LC_ALL"] = "C"
	clean["LANG"] = "C"
	return clean
}

// guardPatchEvidence decides one collected patch. Evidence is available only
// when the direct process exited successfully, the parent-owned drain ended at
// a normal EOF, the output stayed within the cap, the caller's bound is still
// live before and after parsing, and the parser accepted the whole single-file
// patch. A ready success channel is not enough when the deadline has already
// fired, a read error after a valid prefix is not EOF, and parsing is not
// interrupted by the deadline, so its completion is checked again.
func guardPatchEvidence(ctx context.Context, waitErr, readErr error, over bool, relPath, patch string) ([]removedGuard, bool) {
	if waitErr != nil || readErr != nil || over || ctx.Err() != nil {
		return nil, false
	}
	audit, err := removedBehaviorGuards(relPath, patch)
	if err != nil || !audit.complete || ctx.Err() != nil {
		return nil, false
	}
	return audit.removals, true
}

// boundedOutput keeps the first limit bytes written and records any overrun.
// It always reports a full write, so the child runs to its own end instead of
// failing on a short write, and the overrun is decided by the collector, never
// by the truncated prefix.
type boundedOutput struct {
	buf   bytes.Buffer
	limit int
	over  bool
}

func (p *boundedOutput) Write(b []byte) (int, error) {
	if free := p.limit - p.buf.Len(); free < len(b) {
		if free > 0 {
			p.buf.Write(b[:free])
		}
		p.over = true
		return len(b), nil
	}
	p.buf.Write(b)
	return len(b), nil
}
