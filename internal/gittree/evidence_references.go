package gittree

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/jsonjs"
	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/reportscan"
)

// The fixed result vocabulary of one evidence check. A result is only one of
// these words: it never carries source content, a filesystem message or
// command output.
const (
	// EvidenceVerified: the referenced line exists and, for a test
	// reference, carries the exact test name.
	EvidenceVerified = "verified"
	// EvidenceFileNotFound: the reference names no file of the recorded
	// worktree's Git inventory, or an inventory file that is gone.
	EvidenceFileNotFound = "file-not-found"
	// EvidenceLineNotFound: the file exists and the line is past its end.
	EvidenceLineNotFound = "line-not-found"
	// EvidenceTestNameMismatch: the line exists but does not carry the
	// exact case-sensitive test name.
	EvidenceTestNameMismatch = "test-name-mismatch"
	// EvidenceNotChecked: the trusted context is missing or the entry is
	// refused (ambiguous, aliased, metadata, symlink, special file, unstable
	// identity or non-text), so the claim is neither confirmed nor
	// contradicted.
	EvidenceNotChecked = "not-checked"
)

// EvidenceCheck is the outcome of one explicit reference of a report: the
// reference's fields as parsed (the one-based report line that carries it,
// the kind, the claimed tree-relative path and the claimed one-based source
// line) and the fixed Result. It never holds file content.
type EvidenceCheck struct {
	ReportLine int
	Kind       string
	Path       string
	Line       int
	Result     string
}

// EvidenceAudit is the read-only audit of a report's explicit references:
// one Check per parsed reference in report order, the one-based report lines
// of the malformed explicit entries, and whether the reference parser found
// more entries than its limit.
type EvidenceAudit struct {
	Checks         []EvidenceCheck
	MalformedLines []int
	Truncated      bool
}

// evidenceReadLimit is the most bytes read of one unique source file. A
// reference past the bounded prefix of a longer file is not-checked, never
// line-not-found: the line may exist beyond what was read.
const evidenceReadLimit = 128 << 10

// The bounds of the one inventory invocation. Its command is fixed: no
// report-supplied argument, pathspec, revision or shell ever reaches it.
const (
	// evidenceGitWaitDelay bounds the wait for the output pipe after the
	// child is signalled, like the runner's.
	evidenceGitWaitDelay = 1 * time.Second
	// evidenceInventoryEntryLimit bounds one streamed inventory entry: a
	// longer one is refused, never truncated.
	evidenceInventoryEntryLimit = 64 << 10
)

// evidenceGitTimeout is the shared read-only runner's five-second Git
// deadline. It bounds the complete inventory read and process lifetime,
// including an incomplete or stuck stream.
const evidenceGitTimeout = 5 * time.Second

// AuditEvidenceReferences checks the explicit test and mutation references
// of a report against the dispatch worktree recorded in sidecar, read-only
// and nonfatal. The report text only proposes references: the worktree comes
// from the sidecar's git_tree, and every path is resolved through the
// worktree's Git inventory, never through the report's own spelling.
//
// A reference is checked only when the sidecar supplies the trusted context:
// an absolute git_tree, an edit role, a recorded Git head, a repository
// top-level equal to that root and a current HEAD equal to or descended from
// the recorded head. Without it every reference is not-checked. The inventory
// lookup keeps only the canonical keys the parsed references requested, so
// what it retains is bounded by the reference count, not by the repository
// size. A report with no parsed references returns no checks and reads no
// sidecar, Git tree or source file, so a legacy text-only report costs
// nothing; malformed entries and the parser's truncation are still reported.
// The named paths are never opened outside the recorded worktree, Tree, Git
// and task state are never changed, and no file content reaches the result.
func AuditEvidenceReferences(sidecar, text string, env platform.Env) EvidenceAudit {
	return auditEvidenceReferences(reportscan.EvidenceReferences(text), func(requested map[string]bool) *evidenceContext {
		return openEvidenceContext(sidecar, env, requested)
	})
}

// EvidenceIdentity is the accepted dispatch identity of one settled report:
// the report path the current task pointer names, the pointer's stable task
// report, and the task's recorded role. It comes from the state dir's pointer
// and roster, never from the report text; the zero value names no dispatch.
type EvidenceIdentity struct {
	Current    string
	TaskReport string
	Role       string
}

// valid reports whether every identity element is present: a missing one is
// no identity, and the audit then abstains without reading a sidecar.
func (id EvidenceIdentity) valid() bool {
	return id.Current != "" && id.TaskReport != "" && id.Role != ""
}

// AuditSettledEvidenceReferences checks the parsed explicit references of a
// settled report against the accepted dispatch identity names, read-only and
// nonfatal. It locates the sidecar through the same two admitted candidates
// of sd as the wait (the session briefs directory of a flat or own nested
// report, or the scratch session directory beside the report), and accepts it
// only when its stable task report and recorded role agree with the identity,
// its submission is accepted and its arrival is not not-received. A missing,
// stale, unaccepted or foreign sidecar leaves every reference not-checked: it
// never falls back to another candidate once identity fails. Malformed entries
// and truncation are reported without any sidecar read, and a set with no
// references does no work at all.
func AuditSettledEvidenceReferences(sd string, refs reportscan.EvidenceReferenceSet, identity EvidenceIdentity, env platform.Env) EvidenceAudit {
	return auditEvidenceReferences(refs, func(requested map[string]bool) *evidenceContext {
		if !identity.valid() {
			return nil
		}
		sidecar := sidecarLocate(sd, identity.Current, readSidecarInspect)
		if sidecar == "" {
			return nil
		}
		return openEvidenceContextIdentified(sidecar, identity, env, requested)
	})
}

// auditEvidenceReferences is the shared loop of both entry points: the parsed
// references are classified against the context open supplies for the
// requested canonical keys, or not-checked when it supplies none.
func auditEvidenceReferences(refs reportscan.EvidenceReferenceSet, open func(map[string]bool) *evidenceContext) EvidenceAudit {
	audit := EvidenceAudit{MalformedLines: refs.MalformedLines, Truncated: refs.Truncated}
	if len(refs.References) == 0 {
		return audit
	}
	goos := platform.Current()
	requested := make(map[string]bool, len(refs.References))
	for _, ref := range refs.References {
		requested[platform.CanonPath(ref.Path, goos)] = true
	}
	ctx := open(requested)
	if ctx != nil {
		defer ctx.close()
	}
	for _, ref := range refs.References {
		check := EvidenceCheck{ReportLine: ref.ReportLine, Kind: ref.Kind, Path: ref.Path, Line: ref.Line, Result: EvidenceNotChecked}
		if ctx != nil {
			check.Result = ctx.check(ref)
		}
		audit.Checks = append(audit.Checks, check)
	}
	return audit
}

// evidenceFile is one unique inventory file's bounded read: its logical
// lines (a final CR of a CRLF line trimmed), whether the 128 KiB cap cut it,
// and a refusal result when it could not be read ("" when it was). A refusal
// is cached with the read, so a repeated reference does no second read.
type evidenceFile struct {
	lines     []string
	truncated bool
	result    string
}

// evidenceContext is the trusted context one audit works in: the opened
// worktree root, the requested part of the exact Git inventory keyed by its
// platform spelling, the ambiguous keys, and the per-file read cache.
type evidenceContext struct {
	root      *os.Root
	inventory map[string]string
	ambiguous map[string]bool
	files     map[string]*evidenceFile
}

func (c *evidenceContext) close() {
	if c != nil && c.root != nil {
		_ = c.root.Close()
	}
}

// openEvidenceContext derives the worktree from the dispatch sidecar alone,
// through the existing capped nonfatal sidecar reader, and opens it. It
// returns nil when any trusted element is missing or does not line up; the
// caller then reports every reference as not-checked. The inventory is
// streamed once and only requested keys are retained.
func openEvidenceContext(sidecar string, env platform.Env, requested map[string]bool) *evidenceContext {
	o := readSidecarInspect(sidecar)
	if o == nil {
		return nil
	}
	return openEvidenceContextObject(o, env, requested)
}

// openEvidenceContextIdentified is openEvidenceContext for a settled report:
// the same sidecar read must first agree with the accepted dispatch identity,
// and a sidecar that does not is no context at all (every reference stays
// not-checked). The report text supplies none of the identity.
func openEvidenceContextIdentified(sidecar string, identity EvidenceIdentity, env platform.Env, requested map[string]bool) *evidenceContext {
	o := readSidecarInspect(sidecar)
	if o == nil || !evidenceIdentityMatches(o, identity) {
		return nil
	}
	return openEvidenceContextObject(o, env, requested)
}

// evidenceIdentityMatches requires the sidecar of the exact settled report's
// dispatch: its task report is the pointer's stable one, its role is the
// recorded role, its submission is accepted and its arrival is not
// not-received. Any absent or disagreeing field refuses the identity.
func evidenceIdentityMatches(o *jsonjs.Object, identity EvidenceIdentity) bool {
	taskReport, ok := stringField(o, "task_report")
	if !ok || taskReport != identity.TaskReport {
		return false
	}
	role, ok := stringField(o, "role")
	if !ok || role != identity.Role {
		return false
	}
	submission, ok := stringField(o, "submission")
	if !ok || submission != "accepted" {
		return false
	}
	arrival, _ := stringField(o, "arrival")
	return arrival != "not-received"
}

// openEvidenceContextObject derives the worktree from one already parsed
// sidecar object and opens it; it is the shared part of the two readers.
func openEvidenceContextObject(o *jsonjs.Object, env platform.Env, requested map[string]bool) *evidenceContext {
	tree, _ := stringField(o, "git_tree")
	head, _ := stringField(o, "git_head")
	role, _ := stringField(o, "role")
	if !filepath.IsAbs(tree) || !diffHeadRE.MatchString(head) || role == "" || !core.RoleIsEditReadOnly(role, env, tree) {
		return nil
	}
	top, ok := gitOutput(env, tree, "rev-parse", "--show-toplevel")
	if !ok {
		return nil
	}
	if !evidenceSameRoot(strings.TrimRight(top, "\r\n"), tree) {
		return nil
	}
	current, ok := git(env, tree, "rev-parse", "--verify", "HEAD")
	if !ok || !diffHeadRE.MatchString(current) {
		return nil
	}
	if current != head {
		if _, ancestor := gitOutput(env, tree, "merge-base", "--is-ancestor", head, current); !ancestor {
			return nil
		}
	}
	inventory := make(map[string]string, len(requested))
	ambiguous := make(map[string]bool)
	if !streamEvidenceInventory(env, tree, requested, inventory, ambiguous) {
		return nil
	}
	root, err := os.OpenRoot(tree)
	if err != nil {
		return nil
	}
	return &evidenceContext{root: root, inventory: inventory, ambiguous: ambiguous, files: map[string]*evidenceFile{}}
}

// streamEvidenceInventory runs the one fixed inventory command in tree and
// records only the entries whose canonical key was requested: the first Git
// spelling of a key, and ambiguity when a second entry maps to it. It
// reports true only when Git exited zero with a complete, well-framed stream
// inside the deadline; partial output is never trusted, so an unavailable,
// failed, oversized, malformed or timed-out inventory reports false and the
// caller abstains.
func streamEvidenceInventory(env platform.Env, tree string, requested map[string]bool, inventory map[string]string, ambiguous map[string]bool) bool {
	ctx, cancel := context.WithTimeout(context.Background(), evidenceGitTimeout)
	defer cancel()
	sink := &inventorySink{requested: requested, inventory: inventory, ambiguous: ambiguous, goos: platform.Current(), stop: cancel}
	return sink.run(ctx, env, tree) && !sink.failed && len(sink.entry) == 0
}

// run executes the one fixed inventory command in tree with s as its stdout
// and reports whether Git exited zero inside ctx. The sink's own state is the
// caller's to judge: a refused stream (s.failed) ends the command early
// through s.stop, and a partial entry (s.entry) is an incomplete stream.
//
// The stream is parsed by the writer exec copies stdout into and Wait runs
// from the start. That is what bounds the complete read and process
// lifetime: per the Go contract (Cmd.StdoutPipe, Cmd.WaitDelay), a caller
// blocked in a Read before Wait is not released by the wait delay, while
// Wait itself signals the child at the deadline, kills it after the delay
// and closes the pipe of a copier that is still stuck.
func (s *inventorySink) run(ctx context.Context, env platform.Env, tree string) bool {
	goos := platform.Current()
	clean := CleanGitEnv(env)
	resolved, ok := platform.FindExecutable("git", clean, goos)
	if !ok {
		return false
	}
	cmd := exec.CommandContext(ctx, resolved, "-C", tree, "ls-files", "--cached", "--others", "--exclude-standard", "-z")
	cmd.Env = clean.List()
	if goos != "win32" {
		// The ordinary cancellation: ask Git to stop, and the wait delay
		// kills a child that still holds the pipe.
		cmd.Cancel = func() error {
			if cmd.Process == nil {
				return os.ErrProcessDone
			}
			return cmd.Process.Signal(syscall.SIGTERM)
		}
	}
	cmd.WaitDelay = evidenceGitWaitDelay
	cmd.Stdout = s
	if err := cmd.Start(); err != nil {
		return false
	}
	// Wait joins the copy goroutine. After the wait delay it can kill the
	// direct child and close the pipe even if a descendant still holds it open.
	waitErr := cmd.Wait()
	return waitErr == nil && ctx.Err() == nil
}

// errInventoryRefused ends exec's copy loop once the stream is refused.
var errInventoryRefused = errors.New("inventory refused")

// inventorySink parses the NUL-framed Git inventory as exec copies it into
// it, holding at most one bounded entry and never waiting for EOF. The first
// malformed or oversized entry fails the stream and cancels the command, so
// a refused stream is never partially trusted.
type inventorySink struct {
	requested map[string]bool
	inventory map[string]string
	ambiguous map[string]bool
	goos      string
	stop      context.CancelFunc
	entry     []byte
	failed    bool
	// recorded, when non-nil, is closed after the first requested entry is
	// kept. Tests use it to cancel an active stream; the audit leaves it nil.
	recorded chan struct{}
}

func (s *inventorySink) Write(p []byte) (int, error) {
	written := len(p)
	for len(p) > 0 && !s.failed {
		end := bytes.IndexByte(p, 0)
		if end < 0 {
			s.append(p)
			break
		}
		s.append(p[:end])
		if !s.failed {
			s.record()
		}
		p = p[end+1:]
	}
	if s.failed {
		s.stop()
		return 0, errInventoryRefused
	}
	return written, nil
}

// append adds to the current entry, refusing one that would exceed the
// single-entry bound.
func (s *inventorySink) append(p []byte) {
	if len(s.entry)+len(p) > evidenceInventoryEntryLimit {
		s.failed = true
		return
	}
	s.entry = append(s.entry, p...)
}

// record finishes one NUL-terminated entry: an empty name is malformed, and
// a requested key keeps its first Git spelling or becomes ambiguous on a
// second one.
func (s *inventorySink) record() {
	if len(s.entry) == 0 {
		s.failed = true
		return
	}
	name := string(s.entry)
	s.entry = s.entry[:0]
	key := platform.CanonPath(name, s.goos)
	if !s.requested[key] {
		return
	}
	if _, exists := s.inventory[key]; exists {
		s.ambiguous[key] = true
	} else {
		s.inventory[key] = name
	}
	if s.recorded != nil {
		close(s.recorded)
		s.recorded = nil
	}
}

// evidenceSameRoot compares the repository top-level with the recorded root
// under the shared platform path convention. Both exist, so a symlinked
// prefix (a macOS temporary directory) resolves before the comparison while
// case, drive and separator folding stay platform.CanonPath's rule.
func evidenceSameRoot(top, tree string) bool {
	goos := platform.Current()
	return platform.CanonPath(evidenceResolved(top), goos) == platform.CanonPath(evidenceResolved(tree), goos)
}

func evidenceResolved(p string) string {
	if resolved, err := filepath.EvalSymlinks(p); err == nil {
		return resolved
	}
	return filepath.Clean(p)
}

// check classifies one parsed reference against the trusted context. The
// report's spelling is only a lookup key: the inventory's original Git
// spelling is what is opened, so an alias never redirects the read.
func (c *evidenceContext) check(ref reportscan.EvidenceReference) string {
	goos := platform.Current()
	if evidenceMetadataPath(ref.Path) || evidenceWindowsAlias(ref.Path, goos) {
		return EvidenceNotChecked
	}
	key := platform.CanonPath(ref.Path, goos)
	if c.ambiguous[key] {
		return EvidenceNotChecked
	}
	name, ok := c.inventory[key]
	if !ok {
		return EvidenceFileNotFound
	}
	file := c.file(name)
	if file.result != "" {
		return file.result
	}
	if ref.Line < 1 || ref.Line > len(file.lines) {
		if file.truncated {
			return EvidenceNotChecked
		}
		return EvidenceLineNotFound
	}
	if ref.Kind == "test" && !strings.Contains(file.lines[ref.Line-1], ref.Test) {
		return EvidenceTestNameMismatch
	}
	return EvidenceVerified
}

// file returns the cached read of one inventory spelling.
func (c *evidenceContext) file(name string) *evidenceFile {
	if f, ok := c.files[name]; ok {
		return f
	}
	f := c.read(name)
	c.files[name] = f
	return f
}

// read reads one inventory entry through the worktree root: no symlink at
// any component, no special file, the opened handle identical to the entry
// before and after the open, text only, and at most evidenceReadLimit bytes.
// Every refusal is not-checked; only an absent entry is file-not-found.
func (c *evidenceContext) read(name string) *evidenceFile {
	refused := &evidenceFile{result: EvidenceNotChecked}
	before, missing, refusedEntry := evidenceEntry(c.root, name)
	if missing {
		return &evidenceFile{result: EvidenceFileNotFound}
	}
	if refusedEntry {
		return refused
	}
	f, err := c.root.OpenFile(filepath.FromSlash(name), platform.ReadOnlyNonBlocking, 0)
	if err != nil {
		if os.IsNotExist(err) {
			return &evidenceFile{result: EvidenceFileNotFound}
		}
		return refused
	}
	defer func() { _ = f.Close() }()
	opened, err := f.Stat()
	if err != nil || !opened.Mode().IsRegular() || !os.SameFile(before, opened) {
		return refused
	}
	after, err := c.root.Lstat(filepath.FromSlash(name))
	if err != nil || !os.SameFile(opened, after) {
		return refused
	}
	data, err := io.ReadAll(io.LimitReader(f, evidenceReadLimit+1))
	if err != nil {
		return refused
	}
	truncated := len(data) > evidenceReadLimit
	if truncated {
		data = data[:evidenceReadLimit]
	}
	if !evidenceIsText(data, truncated) {
		return refused
	}
	lines := strings.Split(string(data), "\n")
	if len(lines) > 0 && lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	if truncated && len(lines) > 0 && data[len(data)-1] != '\n' {
		// The last line of the prefix may be cut: it is not checked.
		lines = lines[:len(lines)-1]
	}
	for i := range lines {
		lines[i] = strings.TrimSuffix(lines[i], "\r")
	}
	return &evidenceFile{lines: lines, truncated: truncated}
}

// evidenceIsText accepts UTF-8 source with tabs and LF or CR line endings.
// The byte limit may leave a partial final rune, but never excuses invalid
// encoding earlier in the prefix.
func evidenceIsText(data []byte, truncated bool) bool {
	for len(data) > 0 {
		r, size := utf8.DecodeRune(data)
		if r == utf8.RuneError && size == 1 {
			return truncated && !utf8.FullRune(data)
		}
		if unicode.IsControl(r) && r != '\t' && r != '\n' && r != '\r' {
			return false
		}
		data = data[size:]
	}
	return true
}

// evidenceEntry walks the components of one inventory path through root
// without following anything: every ancestor must be a real directory and the
// final entry a real regular file. It returns the final entry's Lstat
// information; missing reports an absent path and refused a symlink, a
// special file or a non-directory ancestor.
func evidenceEntry(root *os.Root, name string) (info os.FileInfo, missing, refused bool) {
	parts := strings.Split(name, "/")
	for i := range parts {
		entry, err := root.Lstat(filepath.FromSlash(strings.Join(parts[:i+1], "/")))
		if err != nil {
			return nil, os.IsNotExist(err), !os.IsNotExist(err)
		}
		if entry.Mode()&os.ModeSymlink != 0 || i < len(parts)-1 && !entry.IsDir() {
			return nil, false, true
		}
		if i == len(parts)-1 {
			if !entry.Mode().IsRegular() {
				return nil, false, true
			}
			return entry, false, false
		}
	}
	return nil, true, false
}

// evidenceMetadataPath reports a path that names Git's own metadata: any
// .git component, compared case-insensitively. The reference parser already
// refuses such a path; the audit keeps the refusal as its own gate so a
// future caller cannot reach the metadata through it.
func evidenceMetadataPath(p string) bool {
	for _, component := range strings.Split(p, "/") {
		if strings.EqualFold(component, ".git") {
			return true
		}
	}
	return false
}

// evidenceWindowsAlias reports whether a path uses a win32 name alias on the
// requested system: a component with a trailing dot or space, or a reserved
// device name, which the Win32 API maps onto a different name. On the other
// systems those are ordinary name characters, so nothing is refused there.
func evidenceWindowsAlias(p, goos string) bool {
	if goos != "win32" {
		return false
	}
	for _, component := range strings.Split(p, "/") {
		if strings.HasSuffix(component, ".") || strings.HasSuffix(component, " ") {
			return true
		}
		base := component
		if dot := strings.IndexByte(base, '.'); dot >= 0 {
			base = base[:dot]
		}
		upper := strings.ToUpper(base)
		switch upper {
		case "CON", "PRN", "AUX", "NUL", "CLOCK$", "CONIN$", "CONOUT$":
			return true
		}
		if len(upper) == 4 && (strings.HasPrefix(upper, "COM") || strings.HasPrefix(upper, "LPT")) && upper[3] >= '1' && upper[3] <= '9' {
			return true
		}
	}
	return false
}
