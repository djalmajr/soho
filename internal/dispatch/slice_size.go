package dispatch

// SOH-846: the slice size of a dispatch brief. An edit-role brief whose
// Owned files section names more paths or more directories than the
// configured limits is never refused: the limits are advisory, and the brief
// gets one warning naming the counts and the limits and pointing at the
// domain criterion — slice by domain, keep one subject in one slice, split
// only across domains (front and back, code and docs, infra). The exception
// 'Slice size: large — <reason>' outside fenced code with a non-empty reason
// silences the warning and records its reason; an empty reason is a malformed
// line (warn warns, strict refuses), not a size refusal. The counts are
// recorded in the dispatch sidecar for every measured brief. The skill and
// setup text are stage 2 and are not changed here.

import (
	"fmt"
	"path"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/gittree"
	"github.com/djalmajr/soho/internal/platform"
)

// The slice size limits (decision 2): positive integers read through the
// usual layers, the gcPressureThreshold pattern — an invalid value warns on
// stderr and the default stands.
const (
	sliceSizeMaxOwnedDefault     = 8
	sliceSizeMaxOwnedDirsDefault = 3
)

var sliceSizePositiveRE = regexp.MustCompile(`^[1-9][0-9]*$`)

// sliceSizeLimits reads brief_max_owned and brief_max_owned_dirs (decision
// 2): the environment layer over the file layers, each key falling back to
// its default with a configuration warning when its value is not a positive
// integer.
func sliceSizeLimits(ctx *core.Config, env platform.Env) (paths, dirs int) {
	return sliceSizeLimit(ctx, "brief_max_owned", sliceSizeMaxOwnedDefault, env),
		sliceSizeLimit(ctx, "brief_max_owned_dirs", sliceSizeMaxOwnedDirsDefault, env)
}

func sliceSizeLimit(ctx *core.Config, key string, limit int, env platform.Env) int {
	raw := core.Cfg(ctx, key, strconv.Itoa(limit), env)
	if sliceSizePositiveRE.MatchString(raw) {
		if value, err := strconv.Atoi(raw); err == nil {
			return value
		}
	}
	fmt.Fprintf(platform.Stderr, "soho: warning: invalid value '%s' for %s; using the default %d\n", raw, key, limit)
	return limit
}

// sliceSizeException is the brief's 'Slice size: large' declaration (decision
// 4): Declared is true when the line stands outside fenced code, Reason is
// the text after its separator, empty when the line declares none.
type sliceSizeException struct {
	Declared bool
	Reason   string
}

// sliceSizeFacts is what one brief's Owned files section declares about its
// size (decision 1): the counted paths and the distinct directories they span.
type sliceSizeFacts struct {
	Paths     int
	Dirs      int
	Exception sliceSizeException
}

// sliceSizeRecord is the record WriteSidecar adds to the dispatch sidecar
// (decision 5): the two counts of every measured brief and, when the slice
// size exception let an oversized brief through, its reason.
type sliceSizeRecord struct {
	Paths  int
	Dirs   int
	Reason string
}

// sidecarSliceRecord is the record of the brief the process is dispatching.
// BriefLintFindings sets it for every edit-role brief it lints — decision 5
// records every measured brief, brief_lint=off included — and the dispatch
// CLI lints the brief before it writes any sidecar, in the same process, so
// WriteSidecar reads the record of the brief it is writing. A read-only role
// is never measured (decision 1) and an amendment (PathsOnly) keeps the
// original brief's scope: both clear the record, and a direct WriteSidecar
// call without a preceding edit-role lint records no slice fields.
var sidecarSliceRecord *sliceSizeRecord

// briefSliceSizeFacts measures one brief body: the paths and directories of
// its Owned files section, plus its exception declaration. The paths are read
// with the item grammar the owned item lint warnings use, so a path the lint
// counts is a path the size counts.
func briefSliceSizeFacts(body string, aliases map[string][]string, lintTree string) sliceSizeFacts {
	paths := sliceOwnedPaths(ownedBriefSectionLines(body, aliases), lintTree)
	return sliceSizeFacts{
		Paths:     len(paths),
		Dirs:      sliceOwnedDirs(paths),
		Exception: sliceSizeExceptionLine(body),
	}
}

// sliceOwnedPaths counts the paths of the normalized Owned section lines:
// every path an item declares, a glob counting once, items without a path
// contributing nothing (SOH-415 already treats them).
func sliceOwnedPaths(lines []string, root string) []string {
	var out []string
	for _, line := range lines {
		out = append(out, sliceOwnedItemTokens(line, root)...)
	}
	return out
}

// sliceOwnedItemTokens counts the paths of one Owned item through the
// lint's anchored reader (gittree.OwnedItemLintTokensAnchored): the same
// bullet, inherit, new-tests and no-files exemptions and the same anchored
// backticked-span rule the brief lint applies, so a path the lint counts
// is a path the slice size counts — and a parenthesized note names none
// in both.
func sliceOwnedItemTokens(line, root string) []string {
	tokens, skip := gittree.OwnedItemLintTokensAnchored(line, root)
	if skip {
		return nil
	}
	return tokens
}

// sliceOwnedDirs counts the distinct directories the counted paths stand in
// (decision 1): a file contributes its directory, a folder entry and a glob
// contribute the prefix before the glob.
func sliceOwnedDirs(paths []string) int {
	seen := make(map[string]bool, len(paths))
	dirs := 0
	for _, p := range paths {
		d := slicePathDir(p)
		if !seen[d] {
			seen[d] = true
			dirs++
		}
	}
	return dirs
}

// sliceGlobMeta are the glob metacharacters that start the glob tail of an
// Owned path; separators are not glob starts, so a prefix is read up to the
// first of these.
const sliceGlobMeta = "*?[]"

// slicePathDir is the directory one counted path stands in: the prefix before
// the glob for a glob or a folder entry (the trailing-slash marker), the
// file's directory otherwise; a bare name is the file at the worktree root.
func slicePathDir(p string) string {
	p = filepath.ToSlash(p)
	if i := strings.IndexAny(p, sliceGlobMeta); i >= 0 {
		return sliceCleanDir(p[:i])
	}
	if gittree.OwnedEntryIsFolder(p, platform.Current()) {
		return sliceCleanDir(p)
	}
	return path.Dir(p)
}

func sliceCleanDir(p string) string {
	if c := path.Clean(p); c != "" {
		return c
	}
	return "."
}

// sliceSizeExceptionLine finds the brief's exception declaration (decision
// 4): the first 'Slice size: large' line outside fenced code decides — a
// repeated or fenced line never counts twice or from inside a block — and
// the reason is its text after the separator. '-' and ':' stand in for the
// em dash; 'large' must be the whole word, so 'larger' is not a declaration.
func sliceSizeExceptionLine(body string) sliceSizeException {
	lines := strings.Split(body, "\n")
	fenced := briefFenceMask(lines)
	for i, line := range lines {
		if fenced[i] {
			continue
		}
		rest, ok := strings.CutPrefix(strings.TrimSpace(line), "Slice size:")
		if !ok {
			continue
		}
		if reason, declared := sliceParseExceptionRest(rest); declared {
			return sliceSizeException{Declared: true, Reason: reason}
		}
	}
	return sliceSizeException{}
}

// sliceParseExceptionRest reads what follows the 'Slice size:' prefix: the
// word 'large', then end of line or a separator ('—', '-' or ':') and the
// reason. ok is false for anything that is not the declaration (a 'small'
// line, 'larger', a word glued to the dash), which the scan skips.
func sliceParseExceptionRest(rest string) (reason string, ok bool) {
	rest = strings.TrimLeft(rest, " \t")
	if rest == "large" {
		return "", true
	}
	if !strings.HasPrefix(rest, "large") {
		return "", false
	}
	after := strings.TrimLeft(rest[len("large"):], " \t")
	if after == "" {
		return "", true
	}
	if strings.HasPrefix(after, "\u2014") {
		return strings.TrimSpace(after[len("\u2014"):]), true
	}
	switch after[0] {
	case '-', ':':
		return strings.TrimSpace(after[1:]), true
	}
	return "", false
}

// sliceSizeAdvisory is the SOH-846 advisory: the numbers and the limits, and
// the domain guidance — a slice is cut by domain, never refused for its size.
func sliceSizeAdvisory(brief string, facts sliceSizeFacts, maxPaths, maxDirs int) string {
	return fmt.Sprintf("brief %s: Owned files declares %d paths in %d directories, over the advisory slice size limits of %d paths and %d directories; slice by domain — keep one subject in one slice, split only across domains (front and back, code and docs, infra)", brief, facts.Paths, facts.Dirs, maxPaths, maxDirs)
}

// sliceSizeReasonRequiredFault is the malformed-line fault of SOH-846: a
// 'Slice size: large' line with an empty or whitespace-only reason is a
// malformed line, not a size refusal. It carries the numbers and the
// required-reason mention on the fault channel (warn warns, strict refuses),
// like the malformed Verify lines.
func sliceSizeReasonRequiredFault(brief string, facts sliceSizeFacts) string {
	return fmt.Sprintf("brief %s: Owned files declares %d paths in %d directories and the 'Slice size: large' line has no reason; the exception reason is required", brief, facts.Paths, facts.Dirs)
}

// sliceSizeExceptionWarning is the one-line warning of decision 4: with a
// valid exception the dispatch passes and the numbers are printed.
func sliceSizeExceptionWarning(brief string, facts sliceSizeFacts, maxPaths, maxDirs int) string {
	return fmt.Sprintf("brief %s: slice size exception declared: %d paths in %d directories (limits %d paths and %d directories)", brief, facts.Paths, facts.Dirs, maxPaths, maxDirs)
}

// sliceReviewRound reports whether the brief is a correction round: it carries
// a Review: line outside fenced code, read by the reader the dispatch already
// uses for the review path (declaredReviewValue), so an indented or fenced
// line is no round. SOH-815: a correction round answers a review of the slice
// it keeps, so its Owned files keep the reviewed slice's scope and its size is
// accepted with a warning instead of refusing the dispatch.
func sliceReviewRound(body string) bool {
	// Only an absolute review path is a round (SOH-815 review F1): an empty
	// or relative Review: value reads as absent, as DeclaredReview reads it.
	return DeclaredReview(body) != ""
}

// sliceSizeReviewWarning is the SOH-815 warning of a correction round: the
// brief passes with the numbers and the reason the exemption stands on.
func sliceSizeReviewWarning(brief string, facts sliceSizeFacts, maxPaths, maxDirs int) string {
	return fmt.Sprintf("brief %s: slice size accepted for a correction round: %d paths in %d directories (limits %d paths and %d directories); the brief carries a Review: line, so the reviewed slice keeps its scope", brief, facts.Paths, facts.Dirs, maxPaths, maxDirs)
}

// SliceSizeAdvisory reports the advisory the lint gives an edit brief body
// over the slice size limits, or "" when the lint stays silent: brief_lint=off,
// within the limits, a valid exception, or a correction round carrying a
// Review: line (SOH-815). SOH-846: the limits are advisory — the string never
// carries a refusal and no caller exits on the size. malformed is true when
// the brief declares the exception with an empty or whitespace-only reason:
// that line is malformed, not a size refusal, and the lint treats it as such
// (warn warns, strict refuses). reopen prints the advisory before it
// redispatches. It records nothing in the dispatch sidecar.
func SliceSizeAdvisory(brief, body, tree string, ctx *core.Config, env platform.Env) (advisory string, malformed bool) {
	if core.Cfg(ctx, "brief_lint", "warn", env) == "off" {
		return "", false
	}
	aliases, _ := ParseBriefLintAliases(core.Cfg(ctx, "brief_lint_aliases", "", env))
	facts := briefSliceSizeFacts(body, aliases, tree)
	maxPaths, maxDirs := sliceSizeLimits(ctx, env)
	if facts.Paths <= maxPaths && facts.Dirs <= maxDirs {
		return "", false
	}
	if facts.Exception.Declared && facts.Exception.Reason != "" {
		return "", false
	}
	// A malformed exception (no reason) stays malformed even in a correction
	// round (SOH-815 review round 2 F1): the empty-reason rule comes first.
	if facts.Exception.Declared {
		return sliceSizeReasonRequiredFault(brief, facts), true
	}
	if sliceReviewRound(body) {
		return "", false
	}
	return sliceSizeAdvisory(brief, facts, maxPaths, maxDirs), false
}
