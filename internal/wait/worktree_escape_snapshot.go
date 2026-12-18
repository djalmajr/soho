package wait

// SOH-826b: the dispatch-time escape snapshot behind the settle
// worktree-escape warning. No clock is right for "the main checkout
// changed an owned file during the task": a moved file keeps its mtime,
// a parent directory moves for unrelated files, and staging changes
// neither. This file replaces the clock with a snapshot taken at
// dispatch (`soho dispatch` writes it right after the last-report
// marker) and compared at settle. The record is the full owned union:
// every main-checkout path the owned patterns cover through
// `git ls-files -z --cached --others --exclude-standard -- <patterns>`
// — clean paths included — together with every path
// `git status --porcelain=v1 -z --untracked-files=all` lists (deletions
// and both rename or copy sides). Each entry carries its two-letter
// status (`  ` when clean), its own file mode under `Lstat` semantics and
// the content marker — the SHA-256 of the content read through an os.Root
// at the main checkout for a regular file, the `link:` marker plus the
// link target text for a symlink (never the followed file), `absent` when
// the path has no stat-able entry, or `size:<n>` over the 32 MiB bound —
// all read the same way at settle. Every NUL-delimited Git path is kept
// byte for byte, so an edge-whitespace name is snapshotted and compared
// under its real name. Settle warns when an owned path's status, mode,
// link identity or content differs from the snapshot, or when an owned
// path is in one listing and not the other.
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
// file itself at settle; a larger one is malformed and abstains. The
// writer never writes a snapshot over the cap: one whose encoding would
// exceed it is written as an overflow record instead, so a valid
// snapshot always fits the read (SOH-826b review round 3 F6).
const (
	escapeSnapshotMaxPaths = 1000
	escapeSnapshotMaxBytes = 32 << 20
)

// escapeSnapshotReadCap is a variable only so a test can lower it.
var escapeSnapshotReadCap int64 = 16 << 20

// escapeSnapshotEntry is one recorded main-checkout path: the two-letter
// `git status` form (`  ` when the path is clean), the file mode in four
// octal permission digits under `Lstat` semantics, and the content
// marker — the SHA-256 hex of a regular file's content, `link:` plus the
// target text of a symlink (bounded like content), `absent` when the
// path has no readable entry (a deletion, a rename source, a directory),
// or `size:<n>` for content or link target over the 32 MiB bound.
type escapeSnapshotEntry struct {
	Status  string `json:"status"`
	Mode    string `json:"mode"`
	Content string `json:"content"`
}

// escapeSnapshot is the dispatch-time record: the report path of this
// dispatch (settle reads it only when it equals the settling report),
// the main checkout the listing was taken at (settle abstains when it
// resolves another one), the owned patterns the listing was filtered
// with — the validated union of the composed brief's and, for an
// amendment, the lineage's (settle compares the same scope), the overflow
// flag and the owned covered entries keyed by their tree-relative path.
type escapeSnapshot struct {
	Version  int                            `json:"version"`
	Report   string                         `json:"report"`
	Main     string                         `json:"main"`
	Patterns []string                       `json:"patterns,omitempty"`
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
// worktree of a repository. The owned patterns are the validated union of
// the composed brief's and the extra bodies' — for an amendment, the
// lineage's composed briefs, whose owned scope the composed amendment
// itself does not carry (SOH-826b F2). It writes nothing — and never
// fails the dispatch — for a read-only role, a brief without an absolute
// Worktree: declaration, a declared tree that is the main checkout
// itself, a Git failure or a write failure. Every main-checkout path the
// union covers is recorded, clean ones included; at most
// escapeSnapshotMaxPaths of them, and over that the snapshot carries the
// overflow flag and settle abstains.
func WriteEscapeSnapshot(sd, agent, role, report string, env platform.Env, extraBodies ...string) {
	if !worktreeEscapeRole(role) {
		return
	}
	body := composedBriefBody(sd, report)
	tree, state := verifyDeclaredWorktree(body)
	if state != verifyWorktreePath {
		return
	}
	patterns := escapeOwnedPatterns(body)
	for _, extra := range extraBodies {
		patterns = append(patterns, escapeOwnedPatterns(extra)...)
	}
	patterns = dedupeEscapePatterns(patterns)
	main, ok := escapeMainCheckout(env, tree)
	if !ok {
		return
	}
	entries, overflow, ok := escapeSnapshotEntries(env, main, patterns)
	if !ok {
		return
	}
	snap := escapeSnapshot{Version: 2, Report: report, Main: main, Patterns: patterns, Overflow: overflow, Entries: entries}
	data, err := json.Marshal(snap)
	if err != nil {
		return
	}
	if int64(len(data)) > escapeSnapshotReadCap {
		snap.Overflow, snap.Entries = true, map[string]escapeSnapshotEntry{}
		if data, err = json.Marshal(snap); err != nil {
			return
		}
	}
	if err := os.WriteFile(EscapeSnapshotPath(sd, agent), data, 0o600); err != nil {
		return
	}
}

// readEscapeSnapshot reads the snapshot of agent bounded and as a regular
// file only (core.ReadScratchReportLimited), and reports ok only for a
// well-formed version-2 snapshot whose report path equals the settling
// report: a snapshot of another dispatch never matches, so a stale one
// abstains like a missing one, and a version-1 record (no mode) never
// compares against a settle that reads modes.
func readEscapeSnapshot(sd, agent, report string) (*escapeSnapshot, bool) {
	raw, err := core.ReadScratchReportLimited(EscapeSnapshotPath(sd, agent), escapeSnapshotReadCap)
	if err != nil {
		return nil, false
	}
	var snap escapeSnapshot
	if err := json.Unmarshal(raw, &snap); err != nil {
		return nil, false
	}
	if snap.Version != 2 || snap.Report != report {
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

// dedupeEscapePatterns keeps the first spelling of every pattern, so a
// union of several briefs records each owned path pattern once.
func dedupeEscapePatterns(patterns []string) []string {
	out := make([]string, 0, len(patterns))
	seen := map[string]bool{}
	for _, pattern := range patterns {
		if !seen[pattern] {
			seen[pattern] = true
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
// checkout's two listings: the `git status` form of every changed owned
// path (both sides of a rename or copy carry the entry's status) and the
// full cached-plus-untracked listing of the owned patterns, which adds
// the clean paths the status listing never mentions. Over
// escapeSnapshotMaxPaths covered paths the entries stop growing and
// overflow is true, and settle abstains on the flag. ok is false when
// Git fails or times out: no listing, no snapshot.
func escapeSnapshotEntries(env platform.Env, main string, patterns []string) (map[string]escapeSnapshotEntry, bool, bool) {
	listed, ok := worktreeEscapeGitStatusPaths(env, main)
	if !ok {
		return nil, false, false
	}
	cached, ok := escapeGitLsFilesPaths(env, main, patterns)
	if !ok {
		return nil, false, false
	}
	root, err := os.OpenRoot(main)
	if err != nil {
		return nil, false, false
	}
	defer func() { _ = root.Close() }()
	// The status listing first — its two-letter form is the specific one —
	// then the ls-files listing for the clean paths it adds; the first
	// spelling of a path wins, hostile paths drop by the same entry
	// validation the settle comparison uses.
	status := map[string]string{}
	ordered := []string{}
	seen := map[string]bool{}
	for _, entry := range append(listed, cachedStatusEntries(cached)...) {
		// The raw path bytes: a NUL-delimited Git listing field is never
		// trimmed, so an edge-whitespace name keeps its real spelling.
		name := entry.path
		if seen[name] {
			continue
		}
		seen[name] = true
		ordered = append(ordered, name)
		if _, dup := status[name]; !dup && citationBaseEntryValid(name) {
			status[name] = entry.status
		}
	}
	entries := map[string]escapeSnapshotEntry{}
	overflow := false
	for _, name := range ordered {
		if !citationBaseEntryValid(name) || !escapeCovered(name, patterns) {
			continue
		}
		if len(entries) >= escapeSnapshotMaxPaths {
			overflow = true
			continue
		}
		state, listed := status[name]
		if !listed {
			state = escapeCleanStatus
		}
		mode, content := escapePathState(name, root)
		entries[name] = escapeSnapshotEntry{Status: state, Mode: mode, Content: content}
	}
	return entries, overflow, true
}

// escapeCleanStatus is the two-letter form of a path neither staged nor
// changed: clean in the snapshot, clean at settle.
const escapeCleanStatus = "  "

// cachedStatusEntries gives the ls-files listing the clean status form:
// the same escapeStatusEntry shape the git status listing yields, so one
// ordered pass covers both listings.
func cachedStatusEntries(paths []string) []escapeStatusEntry {
	out := make([]escapeStatusEntry, 0, len(paths))
	for _, path := range paths {
		out = append(out, escapeStatusEntry{path: path, status: escapeCleanStatus})
	}
	return out
}

// escapeGitLsFilesPaths lists every cached and untracked (not ignored)
// main-checkout path under the owned patterns through
// `git ls-files -z --cached --others --exclude-standard -- <patterns>`:
// the clean baseline the status listing cannot give. The patterns go to
// Git after `--` as pathspecs — escapeOwnedPatterns already dropped
// every pattern that is not a clean tree-relative path, so a hostile one
// (`..`, an absolute path) never reaches the call. Each NUL-delimited
// field is kept byte for byte — no trimming of any kind — so a path with
// leading or trailing spaces or other unusual bytes is recorded under its
// real name (SOH-826b review F1). No patterns, no call
// and no listing: the snapshot then records nothing, like before. ok is
// false when Git fails or times out.
func escapeGitLsFilesPaths(env platform.Env, main string, patterns []string) ([]string, bool) {
	if len(patterns) == 0 {
		return nil, true
	}
	args := append([]string{"ls-files", "-z", "--cached", "--others", "--exclude-standard", "--"}, patterns...)
	out, ok := worktreeEscapeGit(env, main, args...)
	if !ok {
		return nil, false
	}
	// An ignored owned file is still owned (SOH-826b review round 3 F2):
	// a second listing adds the ignored untracked files the patterns
	// match. --directory keeps a wholly ignored directory as one
	// "dir/" entry, which is dropped, so an ignored dependency tree is
	// never walked.
	ignoredArgs := append([]string{"ls-files", "-z", "--others", "--ignored", "--exclude-standard", "--directory", "--"}, patterns...)
	ignored, ok := worktreeEscapeGit(env, main, ignoredArgs...)
	if !ok {
		return nil, false
	}
	paths := []string{}
	for _, field := range strings.Split(out+"\x00"+ignored, "\x00") {
		if field != "" && !strings.HasSuffix(field, "/") {
			paths = append(paths, field)
		}
	}
	return paths, true
}

// escapePathState reads one main-checkout path's own state through the
// checkout's os.Root — `Lstat` semantics: a hostile path from either
// listing cannot redirect a read outside it, and a symlink is recorded
// as the link itself, never as the file it points at (SOH-826b review
// F2). It returns the mode and the content marker: the four octal
// permission digits of the path's own mode, and for a regular file
// within the 32 MiB bound the SHA-256 hex of its content, `size:<n>`
// over that bound, for a symlink the `link:` prefix plus its target text
// (bounded like content, `size:<n>` over the bound — the text comes from
// Readlink, which never follows the link out of the root), and `absent`
// for the content of a deletion, a rename source or any other non-regular
// non-symlink entry.
func escapePathState(name string, root *os.Root) (string, string) {
	slash := filepath.FromSlash(name)
	info, err := root.Lstat(slash)
	if err != nil {
		return "absent", "absent"
	}
	mode := info.Mode()
	perm := fmt.Sprintf("%04o", mode.Perm())
	if mode&os.ModeSymlink != 0 {
		target, err := root.Readlink(slash)
		if err != nil {
			return "absent", "absent"
		}
		if len(target) > escapeSnapshotMaxBytes {
			return perm, fmt.Sprintf("size:%d", len(target))
		}
		return perm, "link:" + target
	}
	if !mode.IsRegular() {
		return perm, "absent"
	}
	f, err := root.Open(slash)
	if err != nil {
		return perm, "absent"
	}
	defer func() { _ = f.Close() }()
	if info.Size() > escapeSnapshotMaxBytes {
		return perm, fmt.Sprintf("size:%d", info.Size())
	}
	data, err := io.ReadAll(f)
	if err != nil {
		return perm, "absent"
	}
	sum := sha256.Sum256(data)
	return perm, hex.EncodeToString(sum[:])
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
