package dispatch

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/djalmajr/soho/internal/briefverify"
	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/gittree"
	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/text"
)

var briefSectionHeadings = map[string][]string{
	"Goal":            {"Goal"},
	"Expected result": {"Expected result", "Acceptance", "Definition of done"},
	"Owned files":     {"Owned files", "Owned"},
	"Forbidden":       {"Forbidden", "Non-goals", "Constraints"},
	"Report":          {"Report"},
}

var briefSectionPortugueseHeadings = map[string][]string{
	"Goal":            {"Objetivo", "Meta"},
	"Expected result": {"Resultado esperado", "Critérios de aceitação", "Critérios de aceite", "Pronto quando"},
	"Owned files":     {"Arquivos"},
	"Forbidden":       {"Proibido", "Proibidos", "Fora do escopo", "Restrições"},
	"Report":          {"Relatório"},
}

var lintSectionOrder = []string{"Goal", "Expected result", "Owned files", "Forbidden", "Report"}
var lintSectionReasons = map[string]string{
	"Goal":                              "the worker does not know what the slice is for",
	"Expected result":                   "nothing says when the slice is done",
	"Owned files":                       "workers without owned files collide",
	"Forbidden":                         "nothing keeps the worker out of other files",
	"Report":                            "without a report section the worker may never write one",
	"no-git line: say 'no commit/push'": "the worker may commit or push",
}
var noGitLintMarker = "no-git line: say 'no commit/push'"

// `<slot>` counts only inside a path (next to a slash): briefs also use it as a
// label, as in "(`<slot>` = `build`)".
var unfilledPlaceholderBuiltins = []string{"AGENT_NAME", "WORKTREE_PATH", "<slot>"}
var slotInPath = regexp.MustCompile(`/<slot>|<slot>/`)
var missingSectionPattern = regexp.MustCompile(`\[([^\]]+)\]`)
var failureMatrixMarkers = []struct{ marker, reason string }{
	{"crash", "a crash between publish and prune/delete is not covered"},
	{"retry", "a repeated or retried step is not covered"},
	{"clock", "a clock that goes backwards is not covered"},
}
var emptyBacktickRun = regexp.MustCompile("`+")

// BriefLintOptions controls the role-dependent part of the brief contract.
type BriefLintOptions struct {
	PreviousTask    bool
	ReadOnly        bool
	PathsOnly       bool
	WorkerCwd       string
	OrchestratorCwd string
	// LintInheritHintPath is set only by standalone lint without --agent. The
	// CLI supplies a shell-quoted argument. If escaping for display would
	// change it, the hint asks the caller to reuse the original invocation.
	LintInheritHintPath string
	// InheritedWorktree is the tree of the original brief, for an amendment:
	// one that declares no Worktree: line of its own keeps the original's.
	InheritedWorktree string
}

// BriefLintResult is the diagnostic payload shared by lint and dispatch.
type BriefLintResult struct {
	Mode           string
	Warnings       []string
	MissingMessage string
	// UnseenPaths are the warnings about a path the worker cannot see and the
	// Owned-files-names-no-path warning, the warnings brief_lint=strict
	// refuses. They are also in Warnings.
	UnseenPaths []string
	// MissingOwnedFiles is true when the section check itself found no
	// Owned files section (never derived from the message text).
	MissingOwnedFiles bool
}

// ParseBriefLintAliases parses Section=Heading1|Heading2 values. Malformed
// entries are returned in input order and valid entries remain active.
func ParseBriefLintAliases(value string) (map[string][]string, []string) {
	sections := make(map[string][]string)
	ignored := make([]string, 0)
	for _, item := range strings.Split(value, ",") {
		if item == "" {
			continue
		}
		eq := strings.IndexByte(item, '=')
		name := ""
		heads := []string(nil)
		if eq >= 0 {
			name = item[:eq]
			for _, heading := range strings.Split(item[eq+1:], "|") {
				// A heading title never starts with the spaces after the
				// ATX marker (briefHeadingTitle skips them), so leading
				// spaces could never match and are dropped: the spelling the
				// warning lists is the one a pasted heading matches. A
				// trailing space stays: it is a word delimiter ("Edit "
				// accepts "Edit scope", not "Editorial notes"; R568).
				heading = strings.TrimLeft(heading, " ")
				if heading != "" {
					heads = append(heads, heading)
				}
			}
		}
		valid := false
		for _, section := range lintSectionOrder {
			if name == section {
				valid = true
				break
			}
		}
		if eq < 0 || !valid || len(heads) == 0 {
			ignored = append(ignored, item)
			continue
		}
		sections[name] = heads
	}
	return sections, ignored
}

func normalizeBriefHeading(value string) string {
	return text.JSLower(text.StripMarksNFD(value))
}

func startsWithHeadingPrefix(title string, prefixes []string, strictBoundary bool) bool {
	normalizedTitle := normalizeBriefHeading(title)
	for _, prefix := range prefixes {
		normalizedPrefix := normalizeBriefHeading(prefix)
		if normalizedPrefix == "" || !strings.HasPrefix(normalizedTitle, normalizedPrefix) {
			continue
		}
		if !strictBoundary {
			return true
		}
		remainder := strings.TrimLeftFunc(normalizedTitle[len(normalizedPrefix):], isLintWhitespace)
		if remainder == "" {
			return true
		}
		var r rune
		for _, first := range remainder {
			r = first
			break
		}
		if !unicode.IsLetter(r) && !unicode.IsNumber(r) {
			return true
		}
	}
	return false
}

func isLintWhitespace(r rune) bool {
	return r == '\t' || r == '\n' || r == '\v' || r == '\f' || r == '\r' || r == ' ' ||
		unicode.Is(unicode.Zs, r) || r == '\u2028' || r == '\u2029' || r == '\ufeff'
}

func briefHeadingTitle(line string) (string, bool) {
	if strings.ContainsAny(line, "\r\u2028\u2029") {
		return "", false
	}
	level := 0
	for level < len(line) && level < 4 && line[level] == '#' {
		level++
	}
	if level < 1 || level > 3 || level >= len(line) || line[level] != ' ' {
		return "", false
	}
	i := level
	for i < len(line) && line[i] == ' ' {
		i++
	}
	if i == len(line) {
		return "", false
	}
	return line[i:], true
}

// BriefSectionTitleMatches shares the lint and ownership heading rules,
// including strict Portuguese boundaries and explicitly configured aliases.
func BriefSectionTitleMatches(title, label string, aliases map[string][]string) bool {
	return startsWithHeadingPrefix(title, briefSectionHeadings[label], false) ||
		startsWithHeadingPrefix(title, briefSectionPortugueseHeadings[label], true) ||
		startsWithHeadingPrefix(title, aliases[label], false)
}

func hasBriefSectionHeading(body, label string, aliases map[string][]string) bool {
	for _, line := range strings.Split(body, "\n") {
		title, ok := briefHeadingTitle(line)
		if !ok {
			continue
		}
		if BriefSectionTitleMatches(title, label, aliases) {
			return true
		}
	}
	return false
}

// BriefMissingSections returns the ordered, display-ready missing section list.
func BriefMissingSections(body string, readOnly bool, aliases map[string][]string) string {
	checks := lintSectionOrder
	if readOnly {
		checks = []string{"Goal", "Expected result", "Forbidden", "Report"}
	}
	var missing strings.Builder
	for _, label := range checks {
		if !hasBriefSectionHeading(body, label, aliases) && !(label == "Forbidden" && hasForbiddenLabel(body)) {
			fmt.Fprintf(&missing, " [%s]", label)
		}
	}
	if !strings.Contains(text.ASCIILower(body), "commit") && !strings.Contains(text.ASCIILower(body), "push") {
		fmt.Fprintf(&missing, " [%s]", noGitLintMarker)
	}
	return missing.String()
}

// MissingSectionsReasons explains each missing label in the input order;
// labels without a known reason (the unfilled placeholder marks) add none.
func MissingSectionsReasons(missing string) string {
	labels := missingSectionPattern.FindAllStringSubmatch(missing, -1)
	reasons := make([]string, 0, len(labels))
	for _, label := range labels {
		reason := lintSectionReasons[label[1]]
		if reason != "" {
			reasons = append(reasons, reason)
		}
	}
	return strings.Join(reasons, "; ")
}

// missingAcceptedHeadings renders only standard missing sections, deduplicated
// using the same normalization as heading matching.
func missingAcceptedHeadings(missing string, aliases map[string][]string) string {
	var sections []string
	for _, match := range missingSectionPattern.FindAllStringSubmatch(missing, -1) {
		label := match[1]
		if _, ok := briefSectionHeadings[label]; !ok {
			continue
		}
		seen := map[string]bool{}
		var headings []string
		for _, group := range [][]string{briefSectionHeadings[label], briefSectionPortugueseHeadings[label], aliases[label]} {
			for _, heading := range group {
				key := normalizeBriefHeading(heading)
				if key != "" && !seen[key] {
					seen[key] = true
					headings = append(headings, heading)
				}
			}
		}
		sections = append(sections, label+": "+strings.Join(headings, ", "))
	}
	if len(sections) == 0 {
		return ""
	}
	return "accepted headings: " + strings.Join(sections, "; ") + "; add your own with brief_lint_aliases=<Section>=<Heading>|<Heading>"
}

// FailureMatrixMissing checks only a level 1-3 Failure matrix section.
func FailureMatrixMissing(body string) []string {
	lines := strings.Split(body, "\n")
	start, level := -1, 0
	for i, line := range lines {
		title, gotLevel, ok := lintHeading(line)
		if ok && strings.HasPrefix(text.ASCIILower(title), "failure matrix") {
			start, level = i, gotLevel
			break
		}
	}
	if start < 0 {
		return nil
	}
	end := len(lines)
	for i := start + 1; i < len(lines); i++ {
		if gotLevel, ok := lintHeadingPrefix(lines[i]); ok && gotLevel <= level {
			end = i
			break
		}
	}
	section := strings.Join(lines[start+1:end], "\n")
	missing := make([]string, 0, 3)
	for _, item := range failureMatrixMarkers {
		if !strings.Contains(section, "["+item.marker+"]") {
			missing = append(missing, item.marker)
		}
	}
	return missing
}

func lintHeadingPrefix(line string) (int, bool) {
	level := 0
	for level < len(line) && level < 4 && line[level] == '#' {
		level++
	}
	if level < 1 || level > 3 || level == len(line) || line[level] != ' ' {
		return 0, false
	}
	return level, true
}

func lintHeading(line string) (string, int, bool) {
	level, ok := lintHeadingPrefix(line)
	if !ok {
		return "", 0, false
	}
	title, ok := briefHeadingTitle(line)
	return title, level, ok
}

// briefFenceMask reports, for each line, whether it belongs to a fenced code
// block: a fence line (three or more ` or ~, up to three leading spaces) or a
// line inside one. A fence closes only with the same character, at least as
// many marks, and nothing after but spaces or tabs.
func briefFenceMask(lines []string) []bool {
	mask := make([]bool, len(lines))
	inFence := false
	fenceChar := byte(0)
	fenceLen := 0
	for i, line := range lines {
		indent := 0
		for indent < len(line) && indent < 4 && line[indent] == ' ' {
			indent++
		}
		if indent <= 3 && indent < len(line) && (line[indent] == '`' || line[indent] == '~') {
			end := indent
			for end < len(line) && line[end] == line[indent] {
				end++
			}
			if end-indent >= 3 {
				if !inFence {
					inFence, fenceChar, fenceLen = true, line[indent], end-indent
				} else if line[indent] == fenceChar && end-indent >= fenceLen && strings.Trim(line[end:], " \t\r") == "" {
					inFence = false
				}
				mask[i] = true
				continue
			}
		}
		mask[i] = inFence
	}
	return mask
}

// EmptyCodeLines reports 1-based lines with an exact double-backtick run
// outside fenced code blocks that does not open a double-backtick code span.
// Such a span exists to hold a backtick, so two runs on a line pair into one
// only when the text between them holds a backtick: the residue of commands
// an unquoted heredoc ran has none, even when two of them sit around a word,
// and is still reported.
func EmptyCodeLines(body string) []int {
	lines := strings.Split(body, "\n")
	mask := briefFenceMask(lines)
	var out []int
	for i, line := range lines {
		if mask[i] {
			continue
		}
		runs := emptyBacktickRun.FindAllStringIndex(line, -1)
		for r := 0; r < len(runs); r++ {
			loc := runs[r]
			if loc[1]-loc[0] != 2 {
				continue
			}
			next := r + 1
			for next < len(runs) && runs[next][1]-runs[next][0] != 2 {
				next++
			}
			if next < len(runs) && strings.Contains(line[loc[1]:runs[next][0]], "`") {
				r = next
				continue
			}
			out = append(out, i+1)
			break
		}
	}
	return out
}

// briefLintPlaceholderMarkers returns the built-in unfilled placeholder
// markers followed by the comma-separated items of brief_lint_placeholders,
// trimmed, de-duplicated, in order.
func briefLintPlaceholderMarkers(value string) []string {
	out := make([]string, 0, len(unfilledPlaceholderBuiltins))
	for _, marker := range unfilledPlaceholderBuiltins {
		out = append(out, marker)
	}
	for _, item := range strings.Split(value, ",") {
		item = strings.TrimSpace(item)
		if item == "" {
			continue
		}
		duplicate := false
		for _, existing := range out {
			if existing == item {
				duplicate = true
				break
			}
		}
		if !duplicate {
			out = append(out, item)
		}
	}
	return out
}

// UnfilledPlaceholders returns one mark per brief line (1-based) outside a
// fenced code block that contains a marker, in line order then marker order:
// "unfilled placeholder '<marker>' (line <n>)".
func UnfilledPlaceholders(body string, markers []string) []string {
	lines := strings.Split(body, "\n")
	mask := briefFenceMask(lines)
	var out []string
	for i, line := range lines {
		if mask[i] {
			continue
		}
		for _, marker := range markers {
			hit := placeholderIn(line, marker)
			if marker == "<slot>" {
				hit = slotInPath.MatchString(line)
			}
			if hit {
				out = append(out, fmt.Sprintf("unfilled placeholder '%s' (line %d)", marker, i+1))
			}
		}
	}
	return out
}

// placeholderIn reports whether line holds marker. A marker made only of
// ASCII letters, digits and underscores (AGENT_NAME, MY_SLOT) counts only as
// a whole word: SOHO_AGENT_NAME or AGENT_NAMES is another identifier, not the
// unfilled placeholder. Any other marker is a plain substring.
func placeholderIn(line, marker string) bool {
	if marker == "" || !isIdentifierWord(marker) {
		return strings.Contains(line, marker)
	}
	for from := 0; from <= len(line)-len(marker); {
		at := strings.Index(line[from:], marker)
		if at < 0 {
			return false
		}
		start, end := from+at, from+at+len(marker)
		if (start == 0 || !isIdentifierByte(line[start-1])) && (end == len(line) || !isIdentifierByte(line[end])) {
			return true
		}
		from = start + 1
	}
	return false
}

func isIdentifierWord(s string) bool {
	for i := 0; i < len(s); i++ {
		if !isIdentifierByte(s[i]) {
			return false
		}
	}
	return true
}

func isIdentifierByte(b byte) bool {
	return b == '_' || (b >= '0' && b <= '9') || (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z')
}

// BriefLintFindings computes the diagnostics used by both lint and dispatch.
// LintTree is the tree a brief's Owned paths resolve against: the first
// existing directory among the brief's declared Worktree, the inherited
// worktree and the worker's own directory, so a stale declared Worktree falls
// through to the worker's directory (R587). reopen uses the same rule for its
// slice size preflight.
func LintTree(body, inheritedWorktree, workerCwd string) string {
	for _, candidate := range []string{DeclaredWorktree(body), inheritedWorktree, workerCwd} {
		if candidate == "" {
			continue
		}
		if info, err := os.Stat(candidate); err == nil && info.IsDir() {
			return candidate
		}
	}
	return ""
}

// sidecarVerifyCount is the number of Verify: lines of the brief the process
// is dispatching (SOH-587 decision 5): BriefLintFindings sets it for every
// brief it lints — brief_lint=off included, the mode silences the findings,
// never the record — and the dispatch CLI lints the brief before it writes
// any sidecar, in the same process, so WriteSidecar reads the count of the
// brief it is writing. A direct WriteSidecar call without a preceding lint
// records no verify_count.
var sidecarVerifyCount int

func BriefLintFindings(brief string, ctx *core.Config, env platform.Env, options BriefLintOptions) BriefLintResult {
	mode := core.Cfg(ctx, "brief_lint", "warn", env)
	result := BriefLintResult{Mode: mode, Warnings: []string{}}
	aliases, ignored := ParseBriefLintAliases(core.Cfg(ctx, "brief_lint_aliases", "", env))
	bodyBytes, err := os.ReadFile(brief)
	if err != nil {
		bodyBytes = nil
	}
	body := strings.ToValidUTF8(string(bodyBytes), "\uFFFD")
	// The first candidate that is an existing directory is the tree: a
	// stale declared Worktree falls through to the worker's own directory,
	// the one dispatch records (R587).
	lintTree := LintTree(body, options.InheritedWorktree, options.WorkerCwd)
	// SOH-585 (decisions 1 and 5): the slice size is measured for edit roles
	// only — a read-only role is never measured — and every measured brief is
	// recorded in its dispatch sidecar, brief_lint=off included: the mode
	// silences the check (decision 3), never the record. An amendment
	// (PathsOnly) keeps the original brief's scope and records none.
	var sliceFacts *sliceSizeFacts
	if !options.ReadOnly && !options.PathsOnly {
		facts := briefSliceSizeFacts(body, aliases, lintTree)
		sliceFacts = &facts
		sidecarSliceRecord = &sliceSizeRecord{Paths: facts.Paths, Dirs: facts.Dirs}
	} else {
		sidecarSliceRecord = nil
	}
	// SOH-587 (decisions 4 and 5): the Verify: lines are read for every
	// brief and every role, and the count is recorded even in
	// brief_lint=off — the mode silences the findings, never the record.
	verifies, malformedVerifies := briefverify.Parse(body)
	sidecarVerifyCount = len(verifies)
	if mode == "off" {
		return result
	}
	for _, item := range ignored {
		result.Warnings = append(result.Warnings, fmt.Sprintf("brief_lint_aliases: ignored '%s' (use Section=Heading|Heading)", item))
	}
	// A path with spaces in Worktree: or Review: is read only up to its
	// first field. Say so when the full path names something real and the
	// first field does not; the parsed value is unchanged and this is never
	// a strict refusal.
	result.Warnings = append(result.Warnings, spacedPathHints(brief, body)...)
	if !options.PathsOnly && !options.PreviousTask && gittree.InheritsPrevious(body) {
		warning := fmt.Sprintf("brief %s inherits Owned files but the worker has no previous task in this worktree", brief)
		if hintPath := options.LintInheritHintPath; hintPath != "" {
			displayPath := hintPath
			retry := "soho lint " + hintPath + " --agent <name>"
			if escaped := text.QuoteControls(hintPath); escaped != hintPath {
				displayPath = text.QuoteControls(brief)
				retry = "rerun the original invocation with --agent <name>"
			}
			warning = fmt.Sprintf("brief %s inherits Owned files from the worker's previous task; lint cannot check that without the worker: %s (dispatch checks it)", displayPath, retry)
		}
		result.Warnings = append(result.Warnings, warning)
	}
	result.MissingMessage = strings.Join(referenceLintFindings(body, env), "; ")
	// SOH-587 (decision 4): a malformed Verify: line is a fault like the
	// malformed Reference: ones above — warn warns, strict refuses. A
	// whole-suite Verify command is a warning that never refuses,
	// brief_lint=strict included, on the warnings channel.
	for _, m := range malformedVerifies {
		finding := fmt.Sprintf("malformed Verify line %d: %s", m.Line, m.Reason)
		if result.MissingMessage != "" {
			result.MissingMessage += "; "
		}
		result.MissingMessage += finding
	}
	for _, v := range verifies {
		if briefverify.IsUnfilteredSuite(v.Command) {
			result.Warnings = append(result.Warnings, fmt.Sprintf("brief %s: Verify line %d runs a whole suite (%s); name the packages or add a -run filter", brief, v.Line, v.Command))
		}
	}
	if options.WorkerCwd != "" {
		// The worker works in the tree the brief declares. A reused pane
		// stays in the directory it opened in, often an older worktree, so
		// the pane only decides when no tree is declared.
		workerTree := DeclaredWorktree(body)
		if workerTree == "" {
			workerTree = options.InheritedWorktree
		}
		if workerTree == "" {
			workerTree = options.WorkerCwd
		}
		project := platform.ProjectRoot(env, options.OrchestratorCwd)
		state := platform.StateProjectRoot(env, options.OrchestratorCwd)
		if !SamePath(workerTree, project, platform.Current()) || !SamePath(workerTree, state, platform.Current()) {
			var roots []string
			for _, root := range []string{project, state} {
				if SameRepository(env, workerTree, root) != RepositoryDifferent {
					roots = append(roots, root)
				}
			}
			result.UnseenPaths = unseenPathWarnings(brief, body, workerTree, roots)
			result.Warnings = append(result.Warnings, result.UnseenPaths...)
		}
	}
	// Warning only: Owned item warnings are never added to UnseenPaths, so
	// brief_lint=strict cannot refuse them. The only filesystem check is one
	// os.Stat per bare name at the worktree root; the tree is never listed.
	// Without a known tree the warnings stay silent.
	ownedLines := ownedBriefSectionLines(body, aliases)
	if lintTree != "" {
		result.Warnings = append(result.Warnings, ownedItemLintWarnings(brief, lintTree, ownedLines)...)
	}
	if options.PathsOnly {
		return result
	}
	// SOH-415: an edit brief with an Owned files section that declares no path
	// leaves the audit with no scope and every change outside it. An inherit
	// directive is a scope, and an explicit no-files declaration ("- None.")
	// is the way to own nothing, so only a section with none of the three
	// warns; an empty section warns too. This one is a strict refusal, unlike
	// the per-item warnings above.
	if !options.ReadOnly && ownedLines != nil && !gittree.InheritsPrevious(body) && !gittree.OwnedSectionDeclaresScope(ownedLines, lintTree) {
		message := fmt.Sprintf("brief %s: Owned files names no path; list paths or globs, write '- inherit: previous brief', or write '- None.' when the slice edits no file", brief)
		result.Warnings = append(result.Warnings, message)
		result.UnseenPaths = append(result.UnseenPaths, message)
	}
	// SOH-585 (decision 3): over either limit the brief is refused with exit
	// 2 and nothing is sent, in brief_lint=warn and strict alike — unlike the
	// SOH-415 refusal this one does not ride brief_lint=strict. The exception
	// line (decision 4) lets the brief through with a one-line warning
	// carrying the numbers; a declared exception without a reason is refused
	// with the same message plus the reason mention.
	if sliceFacts != nil {
		maxPaths, maxDirs := sliceSizeLimits(ctx, env)
		if sliceFacts.Paths > maxPaths || sliceFacts.Dirs > maxDirs {
			switch {
			case sliceFacts.Exception.Declared && sliceFacts.Exception.Reason != "":
				sidecarSliceRecord.Reason = sliceFacts.Exception.Reason
				result.Warnings = append(result.Warnings, sliceSizeExceptionWarning(brief, *sliceFacts, maxPaths, maxDirs))
			case sliceFacts.Exception.Declared:
				platform.DieFriction(sliceSizeRefusal(brief, *sliceFacts, maxPaths, maxDirs)+sliceSizeReasonRequired, 2)
			default:
				platform.DieFriction(sliceSizeRefusal(brief, *sliceFacts, maxPaths, maxDirs), 2)
			}
		}
	}
	badLines := EmptyCodeLines(body)
	for _, line := range badLines[:min(3, len(badLines))] {
		result.Warnings = append(result.Warnings, fmt.Sprintf("brief %s line %d has empty inline code (``): a shell heredoc without quotes may have run the backticks", brief, line))
	}
	if len(badLines) > 3 {
		result.Warnings = append(result.Warnings, fmt.Sprintf("… and %d more line(s)", len(badLines)-3))
	}
	missingMarkers := FailureMatrixMissing(body)
	if len(missingMarkers) > 0 {
		markers, reasons := make([]string, 0, len(missingMarkers)), make([]string, 0, len(missingMarkers))
		for _, marker := range missingMarkers {
			markers = append(markers, "["+marker+"]")
			for _, item := range failureMatrixMarkers {
				if item.marker == marker {
					reasons = append(reasons, item.reason)
					break
				}
			}
		}
		result.Warnings = append(result.Warnings, fmt.Sprintf("brief %s failure matrix is missing: %s — %s", brief, strings.Join(markers, " "), strings.Join(reasons, "; ")))
	}
	// The per-Type section warnings are for edit roles only (the PathsOnly
	// amendment already returned above); they never join the refusal
	// message, even in strict mode.
	if !options.ReadOnly {
		result.Warnings = append(result.Warnings, TypeSectionWarnings(brief, body)...)
	}
	// A Review: line the wait cannot answer from: a relative or malformed
	// path (absent to the wait) or a file that does not exist. It is a
	// warning, never a refusal — the wait simply skips the check.
	if value, found := declaredReviewValue(body); found {
		if !filepath.IsAbs(value) {
			result.Warnings = append(result.Warnings, fmt.Sprintf("brief %s has a Review: line that is not an absolute path: %s", brief, text.SanitizeCause(value)))
		} else if _, statErr := os.Stat(value); statErr != nil {
			result.Warnings = append(result.Warnings, fmt.Sprintf("brief %s has a Review: line that names a file that does not exist: %s", brief, text.SanitizeCause(value)))
		}
	}
	// A review brief without a Baseline: ref leaves the reviewer without
	// the distinction between a defect of the slice and pre-existing behavior.
	// Warning only, for edit and read-only roles alike; the ref is not resolved.
	if BriefType(body) == "review" {
		value, found := declaredBaselineValue(body)
		if !found || value == "" {
			result.Warnings = append(result.Warnings, fmt.Sprintf("brief %s has Type: review and no 'Baseline: <ref>' line: nothing tells the reviewer which behavior is already on the base", brief))
		}
	}
	missing := BriefMissingSections(body, options.ReadOnly, aliases)
	result.MissingOwnedFiles = strings.Contains(missing, " [Owned files]")
	placeholderMarks := UnfilledPlaceholders(body, briefLintPlaceholderMarkers(core.Cfg(ctx, "brief_lint_placeholders", "", env)))
	if missing == "" && len(placeholderMarks) == 0 {
		return result
	}
	missingList := missing
	for _, mark := range placeholderMarks {
		missingList += " [" + mark + "]"
	}
	message := fmt.Sprintf("brief %s is missing sections:%s", brief, missingList)
	if reasons := MissingSectionsReasons(missingList); reasons != "" {
		message += " — " + reasons
	}
	if accepted := missingAcceptedHeadings(missing, aliases); accepted != "" {
		message += " — " + accepted
	}
	if result.MissingMessage != "" {
		result.MissingMessage += "; "
	}
	result.MissingMessage += message
	return result
}

// spacedPathHints names the one-line correction for an unquoted Worktree:
// or Review: value whose full path exists while its first field does not.
// The two fields keep their grammar: a quoted value is already whole, and
// when the first field exists the reader's value names a real path.
func spacedPathHints(brief, body string) []string {
	lines := strings.Split(body, "\n")
	fenced := briefFenceMask(lines)
	hints := []string{}
	for _, field := range []string{"Worktree", "Review"} {
		prefix := field + ":"
		seen := false
		for i, line := range lines {
			if seen || fenced[i] || !strings.HasPrefix(line, prefix) {
				continue
			}
			seen = true
			value := strings.TrimSpace(strings.TrimPrefix(line, prefix))
			if value == "" || strings.HasPrefix(value, "`") {
				break
			}
			fields := strings.Fields(value)
			if len(fields) == 0 {
				break
			}
			// Only a first field that is absent as written gets a hint: an
			// entry that exists (a symlink, broken or looping, included) or
			// cannot be checked stays silent.
			if _, err := os.Lstat(fields[0]); !errors.Is(err, fs.ErrNotExist) {
				break
			}
			full := value
			if at := strings.Index(full, " ("); at >= 0 {
				full = full[:at]
			}
			full = strings.TrimSpace(full)
			if full == "" || full == fields[0] {
				break
			}
			// Only an absolute spelling that can be checked as written gets a
			// hint. A relative value can resolve to a different object when
			// the path is cleaned, so it stays silent rather than naming one.
			if !filepath.IsAbs(full) {
				break
			}
			if _, err := os.Stat(full); err != nil {
				break
			}
			// The hint names no path at all: only the escaped brief locator,
			// the field and a literal placeholder. It cannot recommend a path
			// that differs from the one that was checked.
			hints = append(hints, fmt.Sprintf("brief %s line %d: the %s path contains a space and is read only up to it; write the whole path in backticks: %s: `/absolute/path`", text.QuoteControls(brief), i+1, field, field))
		}
	}
	return hints
}

// lineCitesPath reports whether a brief line already spells out the absolute
// path, as a whole path token: the warning would only repeat it.
func lineCitesPath(line, path string) bool {
	for from := 0; ; {
		i := strings.Index(line[from:], path)
		if i < 0 {
			return false
		}
		start, end := from+i, from+i+len(path)
		before, _ := utf8.DecodeLastRuneInString(line[:start])
		after, _ := utf8.DecodeRuneInString(line[end:])
		if (start == 0 || !pathRune(before)) && (end == len(line) || !pathRune(after)) {
			return true
		}
		from = start + 1
	}
}

// pathRune reports whether r can continue a path token.
func pathRune(r rune) bool {
	return unicode.IsLetter(r) || unicode.IsDigit(r) || unicode.IsMark(r) || strings.ContainsRune("._-/\\~", r)
}

var exampleMarker = []byte("example")

// asciiExampleAt reports whether the ASCII marker "example",
// case-insensitive, starts at i. The byte-wise comparison never folds
// non-ASCII input, so a multibyte rune can neither match the marker nor
// shift a position.
func asciiExampleAt(line string, i int) bool {
	if i+len(exampleMarker) > len(line) {
		return false
	}
	for k, marker := range exampleMarker {
		got := line[i+k]
		if got >= 'A' && got <= 'Z' {
			got += 'a' - 'A'
		}
		if got != marker {
			return false
		}
	}
	return true
}

// exampleSpanMask replaces every example-marked span in line with spaces,
// keeping every other byte and its position intact. The marker is the
// ASCII "example", case-insensitive, at the line start or right after
// whitespace or one opening delimiter (, [ or {, followed by a colon, the
// optional ASCII spaces or tabs, and exactly one ordinary single-backtick
// span: one backtick that is not part of a longer run, opening a
// non-empty span whose closing backtick is also a single delimiter, not
// the start of a longer backtick run. Anything else — a missing colon
// (including a line that ends exactly in the example word), an escaped or
// word-attached marker, a double or triple backtick run at either end, an
// empty or unclosed span — is ordinary text. Only the marked span is
// exempted from the unseen-path scan; the rest of the line keeps its exact
// positions, so an unmarked citation later on the same line is still
// checked. The marker can repeat on one line.
func exampleSpanMask(line string) string {
	out := []byte(line)
	n := len(line)
	for i := 0; i+len(exampleMarker) <= n; i++ {
		if !asciiExampleAt(line, i) {
			continue
		}
		if i > 0 {
			prev, _ := utf8.DecodeLastRuneInString(line[:i])
			if prev != '(' && prev != '[' && prev != '{' && !unicode.IsSpace(prev) {
				continue
			}
		}
		p := i + len(exampleMarker)
		if p >= n || line[p] != ':' {
			continue
		}
		q := p + 1
		for q < n && (line[q] == ' ' || line[q] == '\t') {
			q++
		}
		if q+1 >= n || line[q] != '`' || line[q+1] == '`' {
			continue
		}
		closeIdx := strings.IndexByte(line[q+1:], '`')
		if closeIdx < 0 {
			continue
		}
		closeEnd := q + 1 + closeIdx
		// The closing backtick must be a single delimiter, not the start of
		// a longer backtick run; a longer closing run is a malformed
		// citation and stays visible to the ordinary extraction policy.
		if closeEnd+1 < n && line[closeEnd+1] == '`' {
			continue
		}
		end := q + 1 + closeIdx + 1
		for k := q; k < end; k++ {
			out[k] = ' '
		}
		i = end - 1
	}
	return string(out)
}

// ReferenceGit removes inherited Git routing/configuration and never relies on
// the caller's repository selection. All callers supply read-only Git commands.
func ReferenceGit(env platform.Env, args ...string) platform.RunResult {
	return ReferenceGitWithin(0, env, args...)
}

// ReferenceGitWithin is ReferenceGit with a caller-supplied bound for the
// probe itself: within == 0 keeps the standard five-second timeout (the
// configured default, unchanged), within > 0 shortens it to the caller's
// remaining deadline, and within < 0 runs no probe and answers exactly like
// a timed-out one, so the answer stays unknown and never equal.
func ReferenceGitWithin(timeout time.Duration, env platform.Env, args ...string) platform.RunResult {
	if timeout < 0 {
		return platform.RunResult{TimedOut: true}
	}
	clean := env.Clone()
	for key := range clean {
		if strings.HasPrefix(strings.ToUpper(key), "GIT_") {
			delete(clean, key)
		}
	}
	clean["GIT_CONFIG_NOSYSTEM"], clean["GIT_CONFIG_GLOBAL"], clean["GIT_OPTIONAL_LOCKS"] = "1", os.DevNull, "0"
	resolved, ok := platform.FindExecutable("git", clean, platform.Current())
	if !ok {
		return platform.RunResult{NotFound: true}
	}
	bound := 5 * time.Second
	if timeout > 0 && timeout < bound {
		bound = timeout
	}
	ctx, cancel := context.WithTimeout(context.Background(), bound)
	defer cancel()
	cmd := exec.CommandContext(ctx, resolved, append([]string{"--no-pager", "--literal-pathspecs", "-c", "color.ui=false"}, args...)...)
	cmd.Env = clean.List()
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	result := platform.RunResult{Resolved: resolved, Stdout: string(stdout.Bytes()), Stderr: string(stderr.Bytes()), TimedOut: ctx.Err() != nil}
	if err != nil {
		result.Error = err.Error()
	}
	if cmd.ProcessState != nil && cmd.ProcessState.ExitCode() >= 0 {
		status := cmd.ProcessState.ExitCode()
		result.Status = &status
	}
	return result
}

func referenceLintFindings(body string, env platform.Env) []string {
	refs, bad := declaredReferences(body)
	var findings []string
	for _, line := range bad {
		findings = append(findings, fmt.Sprintf("malformed Reference: declaration (line %d)", line))
	}
	for _, ref := range refs {
		repo := ReferenceGit(env, "-C", ref.Repo, "rev-parse", "--git-dir")
		if repo.Status == nil || *repo.Status != 0 {
			findings = append(findings, "Reference: not a readable git repository: "+ref.Repo)
			continue
		}
		commit := ReferenceGit(env, "-C", ref.Repo, "cat-file", "-e", ref.Commit+"^{commit}")
		if commit.Status == nil || *commit.Status != 0 {
			findings = append(findings, "Reference: commit does not exist: "+ref.Commit)
			continue
		}
		for _, p := range ref.Paths {
			r := ReferenceGit(env, "-C", ref.Repo, "cat-file", "-e", ref.Commit+":"+p)
			if r.Status == nil || *r.Status != 0 {
				findings = append(findings, "Reference: path does not exist at commit: "+p)
			}
		}
	}
	return findings
}

func unseenPathWarnings(brief, body, workerCwd string, roots []string) []string {
	lines := strings.Split(body, "\n")
	out := []string{}
	seen := map[string]bool{}
	add := func(value string, line int, inline bool, text string) {
		candidate := strings.TrimRight(strings.TrimSpace(value), "),.;:")
		if candidate == "" || filepath.IsAbs(candidate) {
			return
		}
		looks := strings.ContainsAny(candidate, "/\\") || strings.HasPrefix(candidate, ".") || strings.HasPrefix(candidate, "~") || regexp.MustCompile(`^[^\s/]+\.[A-Za-z0-9_-]+$`).MatchString(candidate)
		if !inline && !looks {
			return
		}
		if _, err := os.Stat(filepath.Join(workerCwd, candidate)); err == nil {
			return
		}
		absolute, matchedRoot := "", ""
		for _, root := range roots {
			p := filepath.Join(root, candidate)
			rel, e := filepath.Rel(root, p)
			if e == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel) {
				if _, e = os.Stat(p); e == nil {
					absolute, matchedRoot = p, root
					break
				}
			}
		}
		if absolute == "" || lineCitesPath(text, absolute) {
			return
		}
		key := fmt.Sprintf("%d\x00%s", line, candidate)
		if seen[key] {
			return
		}
		seen[key] = true
		out = append(out, fmt.Sprintf("brief %s line %d cites '%s', which the worker in %s does not find at that relative path; a matching path exists at %s under checkout %s, outside the worker tree; use it only if this brief intends that file", brief, line, candidate, workerCwd, absolute, matchedRoot))
	}
	// A path the brief forbids is not one the worker must find: lines under
	// a Forbidden heading (until the next heading) and Forbidden label lines
	// are not checked.
	// Fenced lines (examples) never open or close a section, and a heading
	// line itself is always checked: the state applies from the next line.
	inForbidden := false
	fenced := briefFenceMask(lines)
	for i, line := range lines {
		heading := false
		if !fenced[i] {
			if title, ok := briefHeadingTitle(line); ok {
				heading = true
				inForbidden = BriefSectionTitleMatches(title, "Forbidden", nil)
			}
		}
		if !heading {
			if negative, _, _ := ownedLabel(line); inForbidden || (negative && !fenced[i]) {
				continue
			}
		}
		// A span marked `example:` is an explicit citation, not a path the
		// worker must find. Mask it before both the candidate extraction
		// and the same-line absolute-path suppression, so a marked absolute
		// example cannot silence a real relative citation on the same line
		// and a marked path with spaces cannot leak a bare suffix.
		masked := exampleSpanMask(line)
		for _, m := range regexp.MustCompile("`([^`]+)`").FindAllStringSubmatch(masked, -1) {
			add(m[1], i+1, true, masked)
		}
		for _, m := range regexp.MustCompile(`(?:^|[\s"'(])([^\s"'<>`+"`"+`]+)`).FindAllStringSubmatch(masked, -1) {
			add(m[1], i+1, false, masked)
		}
	}
	return out
}

// ownedBriefSectionLines returns the fenced-filtered lines of the brief's
// Owned files section, using the same heading aliases as the other lint
// checks. A negative Owned label is kept out by OwnedSectionLines.
func ownedBriefSectionLines(body string, aliases map[string][]string) []string {
	lines := strings.Split(body, "\n")
	fenced := briefFenceMask(lines)
	start, level := -1, 0
	for i, line := range lines {
		if fenced[i] {
			continue
		}
		title, ok := briefHeadingTitle(line)
		if !ok || !BriefSectionTitleMatches(title, "Owned files", aliases) {
			continue
		}
		start, level = i, briefHeadingLevel(line)
		break
	}
	if start < 0 {
		return nil
	}
	end := len(lines)
	for i := start + 1; i < len(lines); i++ {
		if fenced[i] {
			continue
		}
		if _, ok := briefHeadingTitle(lines[i]); ok && briefHeadingLevel(lines[i]) <= level {
			end = i
			break
		}
	}
	filtered, _ := OwnedSectionLines(lines[start+1 : end])
	return filtered
}

func briefHeadingLevel(line string) int {
	level := 0
	for level < len(line) && level < 3 && line[level] == '#' {
		level++
	}
	return level
}

func ownedItemLintWarnings(brief, tree string, lines []string) []string {
	messages := gittree.OwnedItemLintMessages(lines, tree)
	bareNames := gittree.OwnedBareNames(lines, tree)
	out := make([]string, 0, len(messages)+len(bareNames))
	for _, message := range messages {
		out = append(out, fmt.Sprintf("brief %s: Owned files item %s", brief, message))
	}
	// A declared tree that does not exist is not a usable worker tree:
	// checking bare names against it would warn on every name. One stat of
	// the tree itself guards that case without listing it.
	if info, err := os.Stat(tree); err == nil && info.IsDir() {
		for _, name := range bareNames {
			if _, err := os.Stat(filepath.Join(tree, name)); err != nil {
				out = append(out, fmt.Sprintf("brief %s: Owned files item '%s' is not a file at the worktree root; write its path from the root", brief, name))
			}
		}
	}
	return out
}
