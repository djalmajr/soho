package gittree

import (
	"bytes"
	"context"
	"io"
	"os"
	"os/exec"
	"time"

	"github.com/djalmajr/soho/internal/platform"
)

// The bounds of one guard patch collection: at most guardPatchLimit patch
// bytes and five seconds per call, whichever ends first with the caller's
// context. The patch is read through a bounded writer, so Git output never
// grows the caller's memory past the limit.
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
	git, ok := platform.FindExecutable("git", env, platform.Current())
	if !ok {
		return nil, false
	}
	ctx, cancel := context.WithTimeout(ctx, guardPatchTimeout)
	defer cancel()
	// The base is the caller's verified commit id and the path is trusted,
	// but --literal-pathspecs still keeps glob syntax in the path literal, and
	// -- ends option parsing before it. -C fixes the worktree, and the diff is
	// zero-context against the base with external diff, text conversion,
	// colors, renames and submodule entries disabled.
	args := []string{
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
	cmd := exec.CommandContext(ctx, git, args...)
	// CleanGitEnv drops the repository selectors (GIT_DIR, GIT_WORK_TREE,
	// GIT_INDEX_FILE) and disables optional locks; the locale is fixed so the
	// output does not depend on the caller's.
	clean := CleanGitEnv(env)
	clean["LC_ALL"] = "C"
	clean["LANG"] = "C"
	cmd.Env = clean.List()
	// stderr goes to the subprocess's null stream (the nil default), never a
	// writer that would need its own copy pipe.
	readEnd, writeEnd, err := os.Pipe()
	if err != nil {
		return nil, false
	}
	cmd.Stdout = writeEnd
	patch := &boundedPatch{limit: guardPatchLimit}
	if err := cmd.Start(); err != nil {
		_ = readEnd.Close()
		_ = writeEnd.Close()
		return nil, false
	}
	// The parent keeps only the read end, so it owns when the capture stops;
	// the child and any descendant it starts share the write end.
	if err := writeEnd.Close(); err != nil {
		_ = readEnd.Close()
		_ = cmd.Wait()
		return nil, false
	}
	// The parent-owned reader reuses io.Copy: it reports nil only at a normal
	// EOF, so a read error after a valid prefix stays distinguishable from a
	// complete drain.
	readErrCh := make(chan error, 1)
	go func() {
		_, err := io.Copy(patch, readEnd)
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
			return nil, false
		}
	case <-ctx.Done():
		_ = readEnd.Close()
		waitErr = <-waitDone
		<-readErrCh
		return nil, false
	}
	return guardPatchEvidence(ctx, waitErr, readErr, patch.over, relPath, patch.buf.String())
}

// guardPatchEvidence decides one collected patch. Evidence is available only
// when the direct process exited successfully, the parent-owned drain ended at
// a normal EOF, the output stayed within the cap, the caller's bound is still
// live, and the parser accepted the whole single-file patch. A ready success
// channel is not enough when the deadline has already fired, and a read error
// after a valid prefix is not EOF.
func guardPatchEvidence(ctx context.Context, waitErr, readErr error, over bool, relPath, patch string) ([]removedGuard, bool) {
	if waitErr != nil || readErr != nil || over || ctx.Err() != nil {
		return nil, false
	}
	audit, err := removedBehaviorGuards(relPath, patch)
	if err != nil || !audit.complete {
		return nil, false
	}
	return audit.removals, true
}

// boundedPatch keeps the first limit bytes written and records any overrun.
// It always reports a full write, so the child runs to its own end instead of
// failing on a short write, and the overrun is decided by the collector, never
// by the truncated prefix.
type boundedPatch struct {
	buf   bytes.Buffer
	limit int
	over  bool
}

func (p *boundedPatch) Write(b []byte) (int, error) {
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
