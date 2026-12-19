package wait

// SOH-826c: the dispatch-time escape snapshot behind the settle
// worktree-escape warning, recording only the brief's literal owned
// paths. 826b listed every path the owned patterns covered through Git
// (`ls-files`, `git status`) and kept producing new classes of problems
// (ignored files, path bytes, overflow, read caps); this design reads the
// snapshot's inputs and its settle comparison the same way: the `Owned
// files` items that name one file path — no glob character (`*`, `?`,
// `[`) and no trailing `/` — are read directly from the main checkout
// through `os.Root` with `Lstat` semantics, and nothing else is recorded.
// Glob and directory items are not recorded; a brief with no literal item
// writes no snapshot and removes any previous one, so settle abstains
// instead of reading a stale record. Each entry
// carries the path's full `FileMode` bits (so special bits count), and
// the content marker — the SHA-256 of the content read through the
// checkout's root for a regular file, `link:` plus the link target text
// for a symlink (never the followed file), `absent` when Lstat reports
// the path does not exist, `unreadable:size=<n>:mtime=<ns>` when the
// entry exists but its content could not be read (the size and
// modification time Lstat still gives, so an edit of it still changes
// the record — SOH-826c review round 2 F1), or the bare `unreadable`
// when even Lstat failed for another reason and settle does not compare
// the path, or `size:<n>` over the 32 MiB bound. Paths keep their exact
// bytes; the validation refuses only what cannot be a repository-relative
// path: empty, absolute, a `..` component, NUL. Settle compares the same
// literal paths the same way and warns when the declared worktree is
// clean and any of them changed during the task — content, mode, type,
// link target, appeared or disappeared. No Git listing and no
// `git status` take part: the worktree-clean check and the main-checkout
// resolution stay as they are.
//
// Every Git call stays bounded (5 s) with the cleaned Git environment
// gittree.CleanGitEnv already uses, and every failure abstains silently:
// a Git error, a timeout, a missing or malformed snapshot and a
// non-edit-role brief all write no snapshot or warn nothing. Over
// escapeSnapshotMaxPaths literal items the snapshot is an overflow record
// and settle abstains; the writer never writes a file over the read cap
// (one whose encoding would exceed it is written as an overflow record
// instead, and an overflow record that would still exceed the cap is not
// written at all — any previous snapshot is removed), and the write does
// not follow a symlink planted at the snapshot path (a temporary file,
// renamed over the destination). Every dispatch of an edit role replaces
// the agent's snapshot: a dispatch that records no literal path, fails
// its Git or root reads, cannot fit the read cap, or whose replacement
// write fails at any step — the temporary create, the write, the close
// or the rename — removes the previous snapshot (never following a
// symlink at its path), so settle abstains instead of reading a stale
// one (SOH-826c review round 2 F2). The snapshot is one file per agent,
// replaced by each dispatch and removed by release; a stale snapshot
// never matches another report path.

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/gittree"
	"github.com/djalmajr/soho/internal/platform"
)

// The snapshot bounds: at most escapeSnapshotMaxPaths literal owned
// paths are recorded (over that the snapshot carries the overflow flag
// and settle abstains), and a file over escapeSnapshotMaxBytes is
// recorded as its size instead of its content hash. The read cap bounds
// the snapshot file itself at settle; a larger one is malformed and
// abstains. The writer never writes a snapshot over the cap: one whose
// encoding would exceed it is written as an overflow record instead, so
// a valid snapshot always fits the read (SOH-826b review round 3 F6).
const (
	escapeSnapshotMaxPaths = 1000
	escapeSnapshotMaxBytes = 32 << 20
)

// escapeContentUnreadable is the content marker of an entry dispatch
// could not read (SOH-826c review round 2 F1): bare when even Lstat
// failed for a reason other than non-existence — settle does not
// compare that path, so no warning ever stands on it — and with the
// `:size=`/`:mtime=` fields below when Lstat still gave the entry, so an
// edit of the unreadable file still changes the record.
const escapeContentUnreadable = "unreadable"

// escapeSnapshotReadCap is a variable only so a test can lower it.
var escapeSnapshotReadCap int64 = 16 << 20

// escapeSnapshotEntry is one recorded main-checkout path: the file mode
// in full `FileMode` bits as one octal number (so the setuid, setgid and
// sticky bits count, and the type bits separate a symlink from the file
// it may replace), and the content marker — the SHA-256 hex of a regular
// file's content, `link:` plus the target text of a symlink (bounded like
// content), `absent` when Lstat reports the path does not exist (a
// deletion, a path that did not exist at dispatch),
// `unreadable:size=<n>:mtime=<ns>` when the entry exists but its content
// could not be read, or the bare `unreadable` when even Lstat failed
// (settle does not compare that path), or `size:<n>` over the 32 MiB
// bound.
type escapeSnapshotEntry struct {
	Mode    string `json:"mode"`
	Content string `json:"content"`
}

// escapeSnapshot is the dispatch-time record: the report path of this
// dispatch (settle reads it only when it equals the settling report), the
// main checkout the paths were read at (settle abstains when it resolves
// another one), the literal owned paths in brief order — the validated
// union of the composed brief's and, for an amendment, the lineage's —
// the overflow flag and the entries keyed by their exact path bytes.
type escapeSnapshot struct {
	Version  int                            `json:"version"`
	Report   string                         `json:"report"`
	Main     string                         `json:"main"`
	Paths    []string                       `json:"paths,omitempty"`
	Overflow bool                           `json:"overflow,omitempty"`
	Entries  map[string]escapeSnapshotEntry `json:"entries"`
}

// EscapeSnapshotPath returns the snapshot path next to the last-report
// marker: `<state>/escape-snapshot-<agent>.json`.
func EscapeSnapshotPath(sd, agent string) string {
	return filepath.Join(sd, "escape-snapshot-"+agent+".json")
}

// WriteEscapeSnapshot writes the dispatch-time snapshot for an edit role
// whose composed brief declares an absolute Worktree: that is a linked
// worktree of a repository. The recorded paths are the literal owned
// paths — the `Owned files` items that name one file path — of the
// validated union of the composed brief's and the extra bodies' (for an
// amendment, the lineage's composed briefs, whose owned scope the
// composed amendment itself does not carry; SOH-826b F2). It writes
// nothing — and never fails the dispatch — for a read-only role. Every
// dispatch of an edit role replaces the agent's snapshot (SOH-826c
// review F2): a brief without an absolute Worktree: declaration, a
// declared tree that is the main checkout itself, a brief whose owned
// items are all globs or directories (no literal path to record), a Git
// failure, a root-open failure or a snapshot that cannot fit the read
// cap removes any previous snapshot, so settle abstains instead of
// reading a stale one — and a replacement write that fails at any step
// removes the previous snapshot too (SOH-826c review round 2 F2). At
// most escapeSnapshotMaxPaths literal paths are
// recorded; over that the snapshot carries the overflow flag and settle
// abstains.
func WriteEscapeSnapshot(sd, agent, role, report string, env platform.Env, extraBodies ...string) {
	if !worktreeEscapeRole(role) {
		return
	}
	body := composedBriefBody(sd, report)
	tree, state := verifyDeclaredWorktree(body)
	if state != verifyWorktreePath {
		removeEscapeSnapshot(sd, agent)
		return
	}
	paths := escapeOwnedLiteralPaths(body)
	for _, extra := range extraBodies {
		paths = append(paths, escapeOwnedLiteralPaths(extra)...)
	}
	paths = dedupeLiteralPaths(paths)
	if len(paths) == 0 {
		// No literal owned item: no snapshot, and the previous one goes
		// with it — settle abstains like on a missing one.
		removeEscapeSnapshot(sd, agent)
		return
	}
	main, ok := escapeMainCheckout(env, tree)
	if !ok {
		removeEscapeSnapshot(sd, agent)
		return
	}
	snap := escapeSnapshot{Version: 3, Report: report, Main: main}
	if len(paths) > escapeSnapshotMaxPaths {
		snap.Overflow = true
		snap.Entries = map[string]escapeSnapshotEntry{}
	} else {
		snap.Paths = paths
		entries, ok := escapeLiteralEntries(main, paths)
		if !ok {
			removeEscapeSnapshot(sd, agent)
			return
		}
		snap.Entries = entries
	}
	data, err := json.Marshal(snap)
	if err != nil {
		removeEscapeSnapshot(sd, agent)
		return
	}
	if int64(len(data)) > escapeSnapshotReadCap {
		// The writer never writes a file over the read cap: the overflow
		// record carries no paths and no entries, so it fits whenever the
		// record itself does. An overflow record that would still exceed
		// the cap is not written at all, and the previous snapshot goes
		// with it (SOH-826c review F3).
		snap.Overflow, snap.Paths, snap.Entries = true, nil, map[string]escapeSnapshotEntry{}
		if data, err = json.Marshal(snap); err != nil {
			removeEscapeSnapshot(sd, agent)
			return
		}
		if int64(len(data)) > escapeSnapshotReadCap {
			removeEscapeSnapshot(sd, agent)
			return
		}
	}
	WriteSnapshotFile(sd, agent, data)
}

// removeEscapeSnapshot removes the agent's snapshot without following a
// symlink at its path — os.Remove deletes the link itself, never its
// target — so a dispatch that writes no snapshot leaves nothing stale
// behind (SOH-826c review F2). Every failure stays silent, like the rest
// of the snapshot write.
func removeEscapeSnapshot(sd, agent string) {
	_ = os.Remove(EscapeSnapshotPath(sd, agent))
}

// WriteSnapshotFile writes the snapshot bytes without following a
// symlink planted at the snapshot path (SOH-826c [hostile]): the data
// goes to a temporary file in the state dir and is renamed over the
// destination — rename replaces the link itself, never its target. When
// a step of the replacement fails — the temporary create, the write, the
// close or the rename — the previous snapshot is removed (no-follow), so
// settle abstains instead of reading a stale one (SOH-826c review round
// 2 F2). The removal is best effort: a state dir that forbids the write
// forbids the removal too, and nothing can be written or removed there.
// The dispatch write and the refused-send restore both go through it, so
// a restore can never overwrite a symlink's target either and the same
// rule covers both.
func WriteSnapshotFile(sd, agent string, data []byte) {
	tmp, err := os.CreateTemp(sd, ".escape-snapshot-"+agent+"-*.tmp")
	if err != nil {
		removeEscapeSnapshot(sd, agent)
		return
	}
	name := tmp.Name()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		_ = os.Remove(name)
		removeEscapeSnapshot(sd, agent)
		return
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(name)
		removeEscapeSnapshot(sd, agent)
		return
	}
	if err := os.Rename(name, EscapeSnapshotPath(sd, agent)); err != nil {
		_ = os.Remove(name)
		removeEscapeSnapshot(sd, agent)
	}
}

// readEscapeSnapshot reads the snapshot of agent bounded and as a regular
// file only (core.ReadScratchReportLimited), and reports ok only for a
// well-formed version-3 snapshot whose report path equals the settling
// report: a snapshot of another dispatch never matches, so a stale one
// abstains like a missing one, and an older record never compares
// against a settle that reads this design's entries.
func readEscapeSnapshot(sd, agent, report string) (*escapeSnapshot, bool) {
	raw, err := core.ReadScratchReportLimited(EscapeSnapshotPath(sd, agent), escapeSnapshotReadCap)
	if err != nil {
		return nil, false
	}
	var snap escapeSnapshot
	if err := json.Unmarshal(raw, &snap); err != nil {
		return nil, false
	}
	if snap.Version != 3 || snap.Report != report {
		return nil, false
	}
	if snap.Entries == nil {
		snap.Entries = map[string]escapeSnapshotEntry{}
	}
	return &snap, true
}

// escapeMainCheckout resolves the main checkout of the declared linked
// worktree through `git rev-parse --path-format=absolute
// --git-common-dir` — the same resolution and abstentions as the settle
// check: a Git failure, a common dir that is not a `.git` directory and
// a declared tree that is the main checkout itself all abstain.
func escapeMainCheckout(env platform.Env, tree string) (string, bool) {
	common, ok := worktreeEscapeGit(env, tree, "rev-parse", "--path-format=absolute", "--git-common-dir")
	if !ok {
		return "", false
	}
	common = strings.TrimSpace(common)
	if !filepath.IsAbs(common) || filepath.Base(common) != ".git" {
		return "", false
	}
	main := filepath.Dir(common)
	if sameEscapeTree(tree, main) {
		return "", false
	}
	return main, true
}

// escapeOwnedLiteralPaths returns one brief body's literal owned paths:
// the `Owned files` items that name a single file path — no glob
// character (`*`, `?`, `[`) and no trailing `/`, which marks a directory
// item — in brief order. The items are read with the same reader the
// brief lint and the slice-size counter use
// (gittree.OwnedItemLintTokensAnchored over the anchored token rule, the
// backticked spans of gittree.OwnedQuotedPaths and the plain-token
// fallback of gittree.OwnedItemPaths), so a path the lint masks cannot
// slip into the snapshot and a backticked token counts exactly as
// written — including a comma inside the quotes (SOH-826c review F1).
// The reader's root argument is "" here: the shape rule alone decides,
// the snapshot records the brief's spelling, never a live-tree guess.
// What the shared reader returns that cannot be a literal — a glob
// character or a trailing `/` — is refused, and so is what cannot be a
// repository-relative path at all: empty, absolute, a `..` component or
// NUL. A hostile item therefore never reaches a read, and a valid one
// keeps its exact bytes (SOH-826c [identity], [hostile]).
func escapeOwnedLiteralPaths(body string) []string {
	out := []string{}
	inSection := false
	sectionLevel := 0
	fence := ""
	for _, raw := range strings.Split(body, "\n") {
		if fence != "" {
			if close := metricsFenceClose.FindStringSubmatch(raw); close != nil && close[1][0] == fence[0] && len(close[1]) >= len(fence) {
				fence = ""
			}
			continue
		}
		if open := metricsFenceOpen.FindStringSubmatch(raw); open != nil {
			fence = open[1]
			continue
		}
		trim := strings.TrimSpace(raw)
		if level, owned := ownedFilesHeading(trim); owned {
			inSection, sectionLevel = true, level
			continue
		} else if level > 0 && inSection && level <= sectionLevel {
			inSection = false
			continue
		}
		if !inSection || trim == "" {
			continue
		}
		if lvl, _ := ownedFilesHeading(trim); lvl > 0 {
			// A deeper heading inside the section is structure, not a
			// pattern; its lines still belong to the section.
			continue
		}
		tokens, skip := gittree.OwnedItemLintTokensAnchored(trim, "")
		if skip {
			continue
		}
		for _, token := range tokens {
			if p, ok := escapeLiteralToken(token); ok {
				out = append(out, p)
			}
		}
	}
	return out
}

// escapeLiteralToken keeps one token of the shared item reader when it
// names a single file path: no glob character, no trailing slash, and
// the repository-relative validation of escapeLiteralPathValid. The
// token keeps its exact bytes — the shared reader returns it as written.
func escapeLiteralToken(token string) (string, bool) {
	if token == "" || strings.HasSuffix(token, "/") || strings.ContainsAny(token, "*?[") {
		return "", false
	}
	if !escapeLiteralPathValid(token) {
		return "", false
	}
	return token, true
}

// escapeLiteralPathValid refuses only what cannot be a
// repository-relative path: empty, absolute, a `..` component or NUL.
// Every other byte survives — the paths keep their exact bytes.
func escapeLiteralPathValid(p string) bool {
	if p == "" || strings.ContainsRune(p, 0) || strings.HasPrefix(p, "/") {
		return false
	}
	for _, component := range strings.Split(p, "/") {
		if component == ".." {
			return false
		}
	}
	return true
}

// dedupeLiteralPaths keeps the first spelling of every path, so a union
// of several briefs records each literal owned path once.
func dedupeLiteralPaths(paths []string) []string {
	out := make([]string, 0, len(paths))
	seen := map[string]bool{}
	for _, p := range paths {
		if !seen[p] {
			seen[p] = true
			out = append(out, p)
		}
	}
	return out
}

// escapeLiteralEntries reads every literal owned path's own state from
// the main checkout through its os.Root. ok is false when the checkout
// cannot be opened: no snapshot, never a partial one.
func escapeLiteralEntries(main string, paths []string) (map[string]escapeSnapshotEntry, bool) {
	root, err := os.OpenRoot(main)
	if err != nil {
		return nil, false
	}
	defer func() { _ = root.Close() }()
	entries := make(map[string]escapeSnapshotEntry, len(paths))
	for _, p := range paths {
		mode, content := escapePathState(p, root)
		entries[p] = escapeSnapshotEntry{Mode: mode, Content: content}
	}
	return entries, true
}

// escapePathState reads one main-checkout path's own state through the
// checkout's os.Root — `Lstat` semantics: a hostile path from the brief
// cannot redirect a read outside it, and a symlink is recorded as the
// link itself, never as the file it points at (SOH-826b review F2). It
// returns the mode — the full `FileMode` bits as one octal number, so
// the special bits and the type count — and the content marker: the
// SHA-256 hex of a regular file's content within the 32 MiB bound,
// `size:<n>` over that bound, for a symlink the `link:` prefix plus its
// target text (bounded like content, `size:<n>` over the bound — the
// text comes from Readlink, which never follows the link out of the
// root), and `absent` only when Lstat reports the path does not exist.
// A read failure is never `absent` (SOH-826c review round 2 F1): an
// entry that exists but cannot be read carries `unreadable` plus what
// Lstat still gives — `unreadable:size=<n>:mtime=<ns>` from the Lstat
// info, never from following a link — so an edit of the unreadable file
// still changes the record; when even Lstat fails for another reason the
// marker is the bare `unreadable` and settle lists the path as not
// compared.
func escapePathState(name string, root *os.Root) (string, string) {
	slash := filepath.FromSlash(name)
	info, err := root.Lstat(slash)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return "absent", "absent"
		}
		// Not existence: Lstat gives nothing to record, and the path
		// stays not compared at settle.
		return escapeContentUnreadable, escapeContentUnreadable
	}
	mode := strconv.FormatUint(uint64(info.Mode()), 8)
	if info.Mode()&os.ModeSymlink != 0 {
		target, err := root.Readlink(slash)
		if err != nil {
			return mode, escapeUnreadableMarker(info)
		}
		if len(target) > escapeSnapshotMaxBytes {
			return mode, fmt.Sprintf("size:%d", len(target))
		}
		return mode, "link:" + target
	}
	if !info.Mode().IsRegular() {
		return mode, "absent"
	}
	f, err := root.Open(slash)
	if err != nil {
		// A write-only owned file: the mode counts, and the size and
		// mtime keep an edit visible.
		return mode, escapeUnreadableMarker(info)
	}
	defer func() { _ = f.Close() }()
	if info.Size() > escapeSnapshotMaxBytes {
		return mode, fmt.Sprintf("size:%d", info.Size())
	}
	data, err := io.ReadAll(f)
	if err != nil {
		return mode, escapeUnreadableMarker(info)
	}
	sum := sha256.Sum256(data)
	return mode, hex.EncodeToString(sum[:])
}

// escapeUnreadableMarker is the content marker of an entry whose content
// could not be read but whose own state Lstat still gave: its size and
// modification time in nanoseconds, so an edit of the unreadable file
// still changes the record (SOH-826c review round 2 F1). Both fields
// come from the Lstat info, never from following a link.
func escapeUnreadableMarker(info fs.FileInfo) string {
	return fmt.Sprintf("%s:size=%d:mtime=%d", escapeContentUnreadable, info.Size(), info.ModTime().UnixNano())
}
