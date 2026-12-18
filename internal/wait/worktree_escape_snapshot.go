package wait

// SOH-826b: the dispatch-time escape snapshot behind the settle
// worktree-escape warning. No clock is right for "the main checkout
// changed an owned file during the task": a moved file keeps its mtime,
// a parent directory moves for unrelated files, and staging changes
// neither. This file replaces the clock with a snapshot taken at
// dispatch (`soho dispatch` writes it right after the last-report
// marker) and compared at settle: for every main-checkout path that
// `git status --porcelain=v1 -z --untracked-files=all` lists (both sides
// of a rename or copy) and an owned pattern covers, the snapshot records
// the two-letter status and the SHA-256 of the content read through an
// os.Root at the main checkout. Settle warns when an owned path's status
// or content differs from the snapshot, or when an owned path is listed
// now and was not then, or was listed then and not now.
//
// Every Git call stays bounded (5 s) with the cleaned Git environment
// gittree.CleanGitEnv already uses, and every failure abstains silently:
// a Git error, a timeout, a missing or malformed snapshot and a
// non-edit-role brief all write no snapshot or warn nothing. The
// snapshot is one file per agent, replaced by each dispatch and removed
// by release; a stale snapshot never matches another report path.

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/platform"
)

// The snapshot bounds: at most escapeSnapshotMaxPaths matched paths are
// recorded (over that the snapshot carries the overflow flag and settle
// abstains), and a file over escapeSnapshotMaxBytes is recorded as its
// size instead of its content hash. The read cap bounds the snapshot
// file itself at settle; a larger one is malformed and abstains.
const (
	escapeSnapshotMaxPaths = 1000
	escapeSnapshotMaxBytes = 32 << 20
	escapeSnapshotReadCap  = 1 << 20
)

// escapeSnapshotEntry is one recorded main-checkout path: the two-letter
// `git status` form and the content marker — the SHA-256 hex of the
// file's content, `absent` when the path has no readable regular file
// (a deletion, a rename source), or `size:<n>` for a file over the
// 32 MiB bound.
type escapeSnapshotEntry struct {
	Status  string `json:"status"`
	Content string `json:"content"`
}

// escapeSnapshot is the dispatch-time record: the report path of this
// dispatch (settle reads it only when it equals the settling report),
// the main checkout the listing was taken at, the overflow flag and the
// owned covered entries keyed by their tree-relative path.
type escapeSnapshot struct {
	Version  int                            `json:"version"`
	Report   string                         `json:"report"`
	Main     string                         `json:"main"`
	Overflow bool                           `json:"overflow,omitempty"`
	Entries  map[string]escapeSnapshotEntry `json:"entries"`
}

// escapeStatusEntry is one changed path of a `git status` listing: path
// is the tree-relative path (both sides of a rename or copy carry the
// entry's status), status the two-letter porcelain form.
type escapeStatusEntry struct {
	path   string
	status string
}

// EscapeSnapshotPath returns the snapshot path next to the last-report
// marker: `<state>/escape-snapshot-<agent>.json`.
func EscapeSnapshotPath(sd, agent string) string {
	return filepath.Join(sd, "escape-snapshot-"+agent+".json")
}

// WriteEscapeSnapshot writes the dispatch-time snapshot for an edit role
// whose composed brief declares an absolute Worktree: that is a linked
// worktree of a repository. It writes nothing — and never fails the
// dispatch — for a read-only role, a brief without an absolute
// Worktree: declaration, a declared tree that is the main checkout
// itself, a Git failure or a write failure. At most
// escapeSnapshotMaxPaths matched paths are recorded; over that the
// snapshot carries the overflow flag and settle abstains.
func WriteEscapeSnapshot(sd, agent, role, report string, env platform.Env) {
	if !worktreeEscapeRole(role) {
		return
	}
	body := composedBriefBody(sd, report)
	tree, state := verifyDeclaredWorktree(body)
	if state != verifyWorktreePath {
		return
	}
	patterns := escapeOwnedPatterns(body)
	main, ok := escapeMainCheckout(env, tree)
	if !ok {
		return
	}
	entries, overflow, ok := escapeSnapshotEntries(env, main, patterns)
	if !ok {
		return
	}
	snap := escapeSnapshot{Version: 1, Report: report, Main: main, Overflow: overflow, Entries: entries}
	data, err := json.Marshal(snap)
	if err != nil {
		return
	}
	if err := os.WriteFile(EscapeSnapshotPath(sd, agent), data, 0o600); err != nil {
		return
	}
}

// readEscapeSnapshot reads the snapshot of agent bounded and as a regular
// file only (core.ReadScratchReportLimited), and reports ok only for a
// well-formed version-1 snapshot whose report path equals the settling
// report: a snapshot of another dispatch never matches, so a stale one
// abstains like a missing one.
func readEscapeSnapshot(sd, agent, report string) (*escapeSnapshot, bool) {
	raw, err := core.ReadScratchReportLimited(EscapeSnapshotPath(sd, agent), escapeSnapshotReadCap)
	if err != nil {
		return nil, false
	}
	var snap escapeSnapshot
	if err := json.Unmarshal(raw, &snap); err != nil {
		return nil, false
	}
	if snap.Version != 1 || snap.Report != report {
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

// escapeOwnedPatterns returns the brief's Owned files patterns the
// snapshot filters with: trailing slashes dropped and the same entry
// validation the citation bases use, so a hostile pattern can never
// redirect a read.
func escapeOwnedPatterns(body string) []string {
	out := []string{}
	for _, pattern := range OwnedFilesFromBrief(body) {
		// A directory entry may carry its trailing slash; the matching rule
		// treats it as the prefix, and the validation reads the cleaned form.
		pattern = strings.TrimSuffix(pattern, "/")
		if citationBaseEntryValid(pattern) {
			out = append(out, pattern)
		}
	}
	return out
}

// escapeCovered reports whether one tree-relative path is covered by any
// owned pattern.
func escapeCovered(name string, patterns []string) bool {
	for _, pattern := range patterns {
		if MatchOwnedFile(name, pattern) {
			return true
		}
	}
	return false
}

// escapeSnapshotEntries builds the snapshot's entries from the main
// checkout's listing: every listed path an owned pattern covers, with
// its two-letter status and its content marker. Both sides of a rename
// or copy are recorded with the entry's status. Over
// escapeSnapshotMaxPaths matched paths the entries stop growing and
// overflow is true, and settle abstains on the flag. ok is false when
// Git fails or times out: no listing, no snapshot.
func escapeSnapshotEntries(env platform.Env, main string, patterns []string) (map[string]escapeSnapshotEntry, bool, bool) {
	paths, ok := worktreeEscapeGitStatusPaths(env, main)
	if !ok {
		return nil, false, false
	}
	root, err := os.OpenRoot(main)
	if err != nil {
		return nil, false, false
	}
	defer func() { _ = root.Close() }()
	entries := map[string]escapeSnapshotEntry{}
	overflow := false
	seen := map[string]bool{}
	for _, listed := range paths {
		name := strings.TrimSuffix(listed.path, "/")
		if seen[name] || !citationBaseEntryValid(name) || !escapeCovered(name, patterns) {
			continue
		}
		seen[name] = true
		if len(entries) >= escapeSnapshotMaxPaths {
			overflow = true
			continue
		}
		entries[name] = escapeSnapshotEntry{Status: listed.status, Content: escapeContentHash(name, root)}
	}
	return entries, overflow, true
}

// escapeContentHash reads one main-checkout path through the checkout's
// os.Root — a hostile path from the Git listing cannot redirect a read
// outside it — and returns its content marker: `absent` when there is no
// readable regular file (a deletion, a rename source, a dangling link),
// `size:<n>` for a file over the 32 MiB bound, and the SHA-256 hex of
// the content otherwise.
func escapeContentHash(name string, root *os.Root) string {
	f, err := root.Open(filepath.FromSlash(name))
	if err != nil {
		return "absent"
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return "absent"
	}
	if info.Size() > escapeSnapshotMaxBytes {
		return fmt.Sprintf("size:%d", info.Size())
	}
	data, err := io.ReadAll(f)
	if err != nil {
		return "absent"
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// worktreeEscapeGitStatusPaths lists the tree's changed paths from
// `git status --porcelain=v1 -z --untracked-files=all`: one NUL-separated
// `XY <path>` entry per change, so a wholly untracked directory is listed
// as each of its files instead of one collapsed directory entry. A rename
// or copy entry carries its source path as the bare field after the
// destination's, and both paths are listed with the entry's two-letter
// status; unmerged, type-change and deleted entries are single paths like
// any other. ok is false when Git fails or times out.
func worktreeEscapeGitStatusPaths(env platform.Env, tree string) ([]escapeStatusEntry, bool) {
	out, ok := worktreeEscapeGit(env, tree, "status", "--porcelain=v1", "-z", "--untracked-files=all")
	if !ok {
		return nil, false
	}
	return parseEscapeStatusOutput(out), true
}

// parseEscapeStatusOutput splits one NUL-separated porcelain listing into
// its entries, both sides of a rename or copy included. It is the pure
// half of worktreeEscapeGitStatusPaths, so the sweep of status forms can
// exercise a form (a copy, an unmerged pair) without a Git operation that
// may not produce it.
func parseEscapeStatusOutput(out string) []escapeStatusEntry {
	fields := strings.Split(out, "\x00")
	paths := []escapeStatusEntry{}
	for i := 0; i < len(fields); i++ {
		entry := fields[i]
		if len(entry) < 4 {
			continue
		}
		status, destination := entry[:2], entry[3:]
		// Only a rename or copy entry carries the bare source field.
		if strings.ContainsAny(status, "RC") && i+1 < len(fields) {
			i++
			if source := fields[i]; source != "" {
				paths = append(paths, escapeStatusEntry{path: source, status: status})
			}
		}
		paths = append(paths, escapeStatusEntry{path: destination, status: status})
	}
	return paths
}
