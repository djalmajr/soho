package gittree

import (
	"context"
	"fmt"
	"math"
	"path"
	"sort"
	"strings"

	"github.com/djalmajr/soho/internal/platform"
)

// guardCandidatePaths enumerates the tracked repository-relative paths whose
// old-side text can have changed since the verified dispatch baseline, so a
// later stage reads patches only for them.
//
// It reads the HEAD-to-worktree tracked delta against the baseline's exact
// commit with one bounded, read-only Git command: --numstat -z with renames,
// submodules, external diff and text conversion disabled, no replacement
// objects, the collector's isolated Git environment, no optional index refresh
// and no pathspec. An entry is a candidate when it is text (numeric counts)
// with a positive deleted-line count: a changed tracked text file with
// removals and a fully deleted text file both qualify, while binary entries,
// addition-only entries, untracked files and paths already dirty at dispatch
// do not. No report or Owned file list decides it. The result is sorted by
// literal path.
//
// The second result reports clean, complete evidence. It is false whenever
// the command fails, is canceled, times out or overruns the capture bound, or
// the numstat stream is malformed, unterminated or carries an invalid
// relative path. The paths are nil whenever the evidence is unavailable, so a
// caller never reads a partial inventory; a clean complete inventory may be
// empty, which is available evidence.
func guardCandidatePaths(ctx context.Context, env platform.Env, baseline guardDispatchBaseline) ([]string, bool) {
	ctx, cancel := context.WithTimeout(ctx, guardPatchTimeout)
	defer cancel()
	capture, ok := captureGuardNumstat(ctx, env, baseline)
	if !ok {
		return nil, false
	}
	return guardCandidateEvidence(ctx, capture, baseline.dirty)
}

// captureGuardNumstat runs the one numstat command that the guard inventory
// and the test inventory share.
func captureGuardNumstat(ctx context.Context, env platform.Env, baseline guardDispatchBaseline) (guardCapture, bool) {
	// The baseline supplies the verified worktree and commit, and -- ends
	// option parsing with no pathspec, so every tracked path is inventoried.
	// --no-replace-objects is a global option, so replacement refs cannot
	// substitute the verified base's contents, and -C fixes the worktree.
	// Renames are disabled so every record is one path (no rename pair),
	// submodule entries are ignored, and the collector environment already
	// carries GIT_OPTIONAL_LOCKS=0; diff.autoRefreshIndex=false keeps the index
	// from being refreshed as well.
	args := []string{
		"--no-replace-objects",
		"-C", baseline.worktree,
		"--no-pager",
		"-c", "color.ui=false",
		"-c", "core.autocrlf=false",
		"-c", "diff.autoRefreshIndex=false",
		"diff",
		"--numstat",
		"-z",
		"--no-color",
		"--no-ext-diff",
		"--no-textconv",
		"--no-renames",
		"--ignore-submodules=all",
		baseline.base,
		"--",
	}
	return captureGuardCommand(ctx, env, args)
}

// guardCandidateEvidence decides one collected inventory. Evidence is
// available only when the direct process exited successfully, the
// parent-owned drain ended at a normal EOF, the output stayed within the cap,
// the caller's bound is still live before and after parsing and after
// selection, and the whole numstat stream parsed. Parsing and selection are
// not interrupted by the deadline, so their completion is checked again: a
// canceled or expired context never publishes a late inventory.
func guardCandidateEvidence(ctx context.Context, capture guardCapture, dirty []string) ([]string, bool) {
	if capture.waitErr != nil || capture.readErr != nil || capture.over || ctx.Err() != nil {
		return nil, false
	}
	entries, err := parseGuardNumstat(capture.data)
	if err != nil || ctx.Err() != nil {
		return nil, false
	}
	paths := guardCandidates(entries, dirty)
	if ctx.Err() != nil {
		return nil, false
	}
	return paths, true
}

// guardNumstatEntry is one parsed record of a --numstat -z stream: the raw
// repository-relative path and its line counts. binary marks Git's "-"
// counts, which carry no line numbers.
type guardNumstatEntry struct {
	path    string
	added   int
	deleted int
	binary  bool
}

// parseGuardNumstat reads a complete NUL-terminated --numstat -z stream. Each
// record is "<added>\t<deleted>\t<path>": only the first two tabs are split,
// so a path keeps its own tabs and every other byte exactly as Git printed it.
// A missing final terminator, a record without both tabs, a count that is not
// decimal (or "-" on both sides, Git's binary form), a mixed binary/text pair,
// an overflowing count or an invalid relative path refuses the whole stream:
// no usable prefix is returned.
func parseGuardNumstat(data string) ([]guardNumstatEntry, error) {
	if data == "" {
		return nil, nil
	}
	if !strings.HasSuffix(data, "\x00") {
		return nil, fmt.Errorf("gittree: numstat output does not end at a record boundary")
	}
	records := strings.Split(data[:len(data)-1], "\x00")
	entries := make([]guardNumstatEntry, 0, len(records))
	for i, record := range records {
		addedField, rest, ok := strings.Cut(record, "\t")
		if !ok {
			return nil, fmt.Errorf("gittree: numstat record %d: missing path", i+1)
		}
		deletedField, rawPath, ok := strings.Cut(rest, "\t")
		if !ok {
			return nil, fmt.Errorf("gittree: numstat record %d: missing path", i+1)
		}
		added, addedBinary, ok := numstatCount(addedField)
		if !ok {
			return nil, fmt.Errorf("gittree: numstat record %d: malformed added count", i+1)
		}
		deleted, deletedBinary, ok := numstatCount(deletedField)
		if !ok || deletedBinary != addedBinary {
			return nil, fmt.Errorf("gittree: numstat record %d: malformed deleted count", i+1)
		}
		if !validGuardRelativePath(rawPath) {
			return nil, fmt.Errorf("gittree: numstat record %d: invalid relative path", i+1)
		}
		entries = append(entries, guardNumstatEntry{path: rawPath, added: added, deleted: deleted, binary: addedBinary})
	}
	return entries, nil
}

// numstatCount reads one numstat count field: a decimal number that fits an
// int, or "-" for Git's binary marker.
func numstatCount(field string) (value int, binary, ok bool) {
	if field == "-" {
		return 0, true, true
	}
	if field == "" {
		return 0, false, false
	}
	for i := 0; i < len(field); i++ {
		digit := field[i] - '0'
		if digit > 9 {
			return 0, false, false
		}
		if value > (math.MaxInt-int(digit))/10 {
			return 0, false, false
		}
		value = value*10 + int(digit)
	}
	return value, false, true
}

// validGuardRelativePath reports a raw numstat path that is a nonempty
// relative path inside the repository: no absolute spelling (POSIX root,
// Windows drive or a leading backslash), no URL-like form, and no element that
// walks out of the root under either separator rule. The raw path is never
// cleaned or rewritten.
func validGuardRelativePath(raw string) bool {
	if raw == "" || strings.Contains(raw, "://") {
		return false
	}
	if path.IsAbs(raw) || strings.HasPrefix(raw, `\`) || driveAbsolute(raw) {
		return false
	}
	// Both separators count for the escape check: a ".." element spelled
	// with a backslash must not slip through on a host that only splits "/".
	clean := path.Clean(strings.ReplaceAll(raw, `\`, "/"))
	return clean != "." && clean != ".." && !strings.HasPrefix(clean, "../")
}

// guardCandidates selects the inventory entries that can carry an old-side
// text change: text entries (not binary) with at least one deleted line, so a
// modified file with removals and a fully deleted text file both qualify while
// an addition-only entry does not. Paths already dirty at dispatch are
// excluded: the baseline stored only their fingerprints, so their old content
// cannot be reconstructed and their removals are not attributed to the task.
// The result is sorted by literal path.
func guardCandidates(entries []guardNumstatEntry, dirty []string) []string {
	excluded := make(map[string]struct{}, len(dirty))
	for _, name := range dirty {
		excluded[name] = struct{}{}
	}
	paths := make([]string, 0, len(entries))
	for _, entry := range entries {
		if entry.binary || entry.deleted <= 0 {
			continue
		}
		if _, skip := excluded[entry.path]; skip {
			continue
		}
		paths = append(paths, entry.path)
	}
	sort.Strings(paths)
	return paths
}
