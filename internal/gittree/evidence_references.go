package gittree

import (
	"io"
	"os"
	"path/filepath"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/djalmajr/soho/internal/core"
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

// AuditEvidenceReferences checks the explicit test and mutation references
// of a report against the dispatch worktree recorded in sidecar, read-only
// and nonfatal. The report text only proposes references: the worktree comes
// from the sidecar's git_tree, and every path is resolved through the
// worktree's Git inventory, never through the report's own spelling.
//
// A reference is checked only when the sidecar supplies the trusted context:
// an absolute git_tree, an edit role, a recorded Git head, a repository
// top-level equal to that root and a current HEAD equal to or descended from
// the recorded head. Without it every reference is not-checked. A report with
// no parsed references returns no checks and reads no sidecar, Git tree or
// source file, so a legacy text-only report costs nothing; malformed entries
// and the parser's truncation are still reported. The named paths are never
// opened outside the recorded worktree, Tree, Git and task state are never
// changed, and no file content reaches the result.
func AuditEvidenceReferences(sidecar, text string, env platform.Env) EvidenceAudit {
	refs := reportscan.EvidenceReferences(text)
	audit := EvidenceAudit{MalformedLines: refs.MalformedLines, Truncated: refs.Truncated}
	if len(refs.References) == 0 {
		return audit
	}
	ctx := openEvidenceContext(sidecar, env)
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
// worktree root, the exact Git inventory keyed by its platform spelling, the
// ambiguous keys, and the per-file read cache.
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
// caller then reports every reference as not-checked.
func openEvidenceContext(sidecar string, env platform.Env) *evidenceContext {
	o := readSidecarInspect(sidecar)
	if o == nil {
		return nil
	}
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
	tracked, ok := gitOutput(env, tree, "ls-files", "-z")
	if !ok {
		return nil
	}
	untracked, ok := gitOutput(env, tree, "ls-files", "--others", "--exclude-standard", "-z")
	if !ok {
		return nil
	}
	root, err := os.OpenRoot(tree)
	if err != nil {
		return nil
	}
	ctx := &evidenceContext{root: root, inventory: map[string]string{}, ambiguous: map[string]bool{}, files: map[string]*evidenceFile{}}
	goos := platform.Current()
	for _, list := range []string{tracked, untracked} {
		for _, name := range strings.Split(list, "\x00") {
			if name == "" {
				continue
			}
			key := platform.CanonPath(name, goos)
			if _, exists := ctx.inventory[key]; exists {
				// Two Git spellings with one platform spelling cannot be told
				// apart by the report's path: refuse both.
				ctx.ambiguous[key] = true
				continue
			}
			ctx.inventory[key] = name
		}
	}
	return ctx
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
