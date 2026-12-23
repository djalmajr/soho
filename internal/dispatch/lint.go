package dispatch

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/djalmajr/soho/internal/briefscope"
	"github.com/djalmajr/soho/internal/briefverify"
	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/gittree"
	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/text"
	"github.com/djalmajr/soho/internal/wait"
)

var briefSectionHeadings = map[string][]string{
	"Goal":            {"Goal"},
	"Expected result": {"Expected result", "Acceptance", "Definition of done"},
	"Owned files":     {"Owned files", "Owned"},
	"Forbidden":       {"Forbidden", "Non-goals", "Constraints"},
	"Report":          {"Report"},
	// SOH-568: Checklist is a recognized section for heading matching and
	// configured aliases, but it is not in lintSectionOrder: a missing
	// Checklist warns (see BriefLintFindings), it never refuses.
	"Checklist": {"Checklist"},
}

var briefSectionPortugueseHeadings = map[string][]string{
	"Goal":            {"Objetivo", "Meta"},
	"Expected result": {"Resultado esperado", "Critérios de aceitação", "Critérios de aceite", "Pronto quando"},
	"Owned files":     {"Arquivos"},
	"Forbidden":       {"Proibido", "Proibidos", "Fora do escopo", "Restrições"},
	"Report":          {"Relatório"},
	"Checklist":       {"Lista de tarefas"},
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
	// Role is the dispatched role name (SOH-400): the credentials-channel
	// check keys on it, never on the brief title.
	Role string
	// ExpandedBody, when set by dispatch, is the brief text after
	// ExpandInheritOwned replaced every "- inherit: <path>" directive by
	// the target's entries; the lint then measures and checks that text
	// instead of the file, so the slice size counts the expanded entries.
	ExpandedBody string
	// SliceSizeSilent is set by `soho run`'s pre-spawn lint (SOH-846
	// review F1): the slice size is still measured and the exception
	// reason still recorded, but no slice-size diagnostic is emitted —
	// the final dispatch lint is the sole emitter of the advisory and of
	// the warn-mode malformed fault. A malformed exception stays visible
	// to the caller through SliceSizeFault, so the caller can still
	// refuse before spawning under brief_lint=strict.
	SliceSizeSilent bool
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
	// SliceSizeFault is the SOH-846 malformed-exception fault for a
	// silent lint (SliceSizeSilent): the fault rides this field instead
	// of MissingMessage, so the silent caller refuses before spawning
	// under brief_lint=strict without printing anything — the final
	// dispatch lint keeps carrying the fault on MissingMessage (warn
	// warns, strict refuses) and is the sole emitter of it.
	SliceSizeFault string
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
		// Checklist (SOH-568) is aliasable like the lint sections even
		// though it never joins the missing-section refusal list.
		for _, section := range append(slices.Clone(lintSectionOrder), "Checklist") {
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
		// SOH-593: a read-only role's Questions/Perguntas or What to check/
		// O que conferir section satisfies Expected result for that role
		// only; an edit role still needs the real heading.
		if !hasBriefSectionHeading(body, label, aliases) && !(label == "Forbidden" && hasForbiddenLabel(body)) && !(label == "Expected result" && readOnly && hasReadOnlyExpectedResultHeading(body)) {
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

// SOH-593: the missing-section warning stays one line: it names the
// missing sections and the command that lists the accepted headings
// (`soho lint --aliases`, BriefAcceptedHeadings) instead of spelling the
// whole alias list out on every brief.
const missingAcceptedHeadingsHint = "accepted headings: soho lint --aliases lists them"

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

// sohoForbiddenPathPatterns are the denial phrases (already in the
// normalized heading form: lowercased, marks stripped) that deny a path
// soho needs itself — the mutation-copy location under /tmp or TMPDIR,
// anything outside the worktree, or temporaries confined to .tmp.
var sohoForbiddenPathPatterns = []string{
	"/tmp", "tmpdir", "outside the worktree", "fora do worktree",
	"nunca /tmp", "so em .tmp", "only in .tmp", "somente em .tmp",
}

// sohoForbiddenPathsWarning is the SOH-602 lint: one warning, naming the
// exception the composed prompt's paths block already grants, when a
// Forbidden line (in the Forbidden section, on a Forbidden label line, or
// among the lines a Forbidden: label introduces, never a fenced example)
// denies one of those paths. The brief text is untrusted input here: the
// scan only ever warns.
func sohoForbiddenPathsWarning(brief, body string, aliases map[string][]string) string {
	lines := strings.Split(body, "\n")
	mask := briefFenceMask(lines)
	inForbidden, level := false, 0
	inForbiddenLabel := false
	for i, line := range lines {
		if mask[i] {
			continue
		}
		if title, ok := briefHeadingTitle(line); ok {
			inForbiddenLabel = false
			lv := briefHeadingLevel(line)
			if BriefSectionTitleMatches(title, "Forbidden", aliases) {
				inForbidden, level = true, lv
				continue
			}
			if inForbidden && lv <= level {
				inForbidden = false
			}
		}
		// SOH-748: a negative (Forbidden:) label makes its own line and the
		// lines that follow candidates — the list under a label alone is
		// read exactly as items under a Forbidden heading — until the next
		// label (a positive one ends the scope and is no candidate itself)
		// or heading (handled above). Blank lines do not end the scope.
		negative, positive, _ := ownedLabel(line)
		candidate := inForbidden || inForbiddenLabel
		if negative {
			candidate = true
			inForbiddenLabel = true
		} else if positive {
			candidate = inForbidden
			inForbiddenLabel = false
		}
		if !candidate {
			continue
		}
		// The copies the paths block grants live under the resolved
		// copies_dir or TMPDIR; a line confining temporaries to .tmp or
		// banning /tmp, TMPDIR or outside-the-worktree denies them.
		normalized := normalizeBriefHeading(line)
		for _, pattern := range sohoForbiddenPathPatterns {
			if strings.Contains(normalized, pattern) {
				return fmt.Sprintf("brief %s: a Forbidden line denies a path soho needs (/tmp, TMPDIR or outside the worktree); the composed prompt already allows the report directory, mutation copies and `.tmp/<task>/` inside the worktree whatever Forbidden says", brief)
			}
		}
	}
	return ""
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
	mode := core.CfgDefault(ctx, "brief_lint", env)
	result := BriefLintResult{Mode: mode, Warnings: []string{}}
	aliases, ignored := ParseBriefLintAliases(core.Cfg(ctx, "brief_lint_aliases", "", env))
	bodyBytes, err := os.ReadFile(brief)
	if err != nil {
		bodyBytes = nil
	}
	body := strings.ToValidUTF8(string(bodyBytes), "\uFFFD")
	if options.ExpandedBody != "" {
		body = options.ExpandedBody
	}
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
		if options.ExpandedBody == "" {
			facts = adjustSliceFactsForInherit(body, aliases, lintTree, facts)
		}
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
	// A path with spaces in Worktree:, Review: or Previous: is read only up to its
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
	// SOH-427: an "- inherit: <path>" directive is checked, not expanded,
	// here: the target must exist as a regular file under the limit and
	// carry Owned entries. Dispatch expands a valid directive before
	// composing and passes that text as ExpandedBody, so it never
	// re-checks one. The fault rides the MissingMessage channel: warn
	// warns, strict refuses with exit 2 and nothing is sent.
	for _, problem := range inheritValidationProblems(brief, body, aliases) {
		if result.MissingMessage != "" {
			result.MissingMessage += "; "
		}
		result.MissingMessage += problem
	}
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
	lintVerifyCommands := func(kind string, lines []briefverify.Verify) {
		for _, v := range lines {
			if briefverify.IsUnfilteredSuite(v.Command) {
				result.Warnings = append(result.Warnings, fmt.Sprintf("brief %s: %s line %d runs a whole suite (%s); name the packages or add a -run filter", brief, kind, v.Line, v.Command))
			}
			// SOH-730: Verify lines run without a shell, so a quote passes into
			// the argument itself. Like the whole-suite warning above it only
			// warns, never refuses, in warn and strict alike (and brief_lint=off
			// already returned above).
			if strings.ContainsAny(v.Command, "'\"") {
				result.Warnings = append(result.Warnings, fmt.Sprintf("brief %s: %s line %d quotes an argument (%s); %s lines run without a shell, so the quotes become part of the argument: remove them", brief, kind, v.Line, v.Command, kind))
			}
		}
	}
	lintVerifyCommands("Verify", verifies)
	// SOH-944: a Hard verify: line has the same faults and warnings. A
	// read-only role never runs it, and a hard check must not be ignored in
	// silence, so there each line is a fault of its own.
	hardVerifies, malformedHard := briefverify.ParseHard(body)
	hardFaults := []string{}
	for _, m := range malformedHard {
		hardFaults = append(hardFaults, fmt.Sprintf("malformed Hard verify line %d: %s", m.Line, m.Reason))
	}
	if options.ReadOnly {
		for _, v := range hardVerifies {
			hardFaults = append(hardFaults, fmt.Sprintf("Hard verify line %d never runs for a read-only role; use an edit role or remove it", v.Line))
		}
	}
	for _, fault := range hardFaults {
		if result.MissingMessage != "" {
			result.MissingMessage += "; "
		}
		result.MissingMessage += fault
	}
	lintVerifyCommands("Hard verify", hardVerifies)
	// SOH-718: a read-only role asked to run a state-changing command is
	// warned, never refused, in warn and strict alike; brief_lint=off
	// silences it above like the other findings.
	if options.ReadOnly {
		if warning := stateChangingCommandWarning(brief, body, verifies, aliases); warning != "" {
			result.Warnings = append(result.Warnings, warning)
		}
	}
	// SOH-597 (stage 1, decisions 2, 3 and 4): an edit-role brief's Scope
	// query: and Removes: lines run against the lint tree and the paths they
	// find outside Owned files join the fault list — warn warns, strict
	// refuses, like the malformed Verify lines above. The brief_lint=off
	// return above runs nothing, a read-only role runs nothing (it owns no
	// files to check against) and an amendment keeps the original brief's
	// scope.
	// SOH-599: the Round trip: and Oracle: warnings (brief_oracle_lint.go):
	// warnings only, never a refusal, strict included; brief_lint=off
	// already returned above.
	if !options.ReadOnly && !options.PathsOnly {
		result.Warnings = append(result.Warnings, briefOracleWarnings(brief, body, aliases)...)
	}
	// SOH-775, SOH-776, SOH-777 and SOH-774: the brief-quality suggestions
	// (lint_variants.go, lint_readonly_proof.go, lint_runner_proof.go and
	// lint_gitleaks.go) — warnings only, never a refusal, strict included;
	// brief_lint=off already returned above, and the same edit-role guard
	// keeps read-only roles and amendments out. Each of the first three is
	// silenced by its own line (Variants:, Read-only proof:, Runner proof:)
	// with the SOH-758 grammar; the gitleaks suggestion is silenced by the
	// brief mentioning gitleaks or by the tree carrying no gate. SOH-835
	// stage 1 adds the Test layers: suggestion of the three test-writing
	// roles to the same block, silenced by its own line.
	if !options.ReadOnly && !options.PathsOnly {
		result.Warnings = append(result.Warnings, briefVariantsWarnings(brief, body, aliases)...)
		result.Warnings = append(result.Warnings, briefReadonlyProofWarnings(brief, body, aliases)...)
		result.Warnings = append(result.Warnings, briefRunnerProofWarnings(brief, body, aliases)...)
		result.Warnings = append(result.Warnings, briefGitleaksWarnings(brief, body, lintTree)...)
		result.Warnings = append(result.Warnings, briefTestLayersWarnings(brief, body, options.Role)...)
	}
	if !options.ReadOnly && !options.PathsOnly {
		scopeWarnings, scopeMissing := scopeLint(brief, body, aliases, lintTree, env)
		result.Warnings = append(result.Warnings, scopeWarnings...)
		for _, finding := range scopeMissing {
			if result.MissingMessage != "" {
				result.MissingMessage += "; "
			}
			result.MissingMessage += finding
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
			result.UnseenPaths = unseenPathWarningsWithEnv(brief, body, workerTree, roots, env)
			result.Warnings = append(result.Warnings, result.UnseenPaths...)
		}
	}
	// SOH-634: a bare Owned name resolves against the tracked files of the
	// lint tree (one `git ls-files` listing, argv only). One candidate is an
	// informative warning line, never a refusal; zero or several candidates
	// are a fault on the MissingMessage channel (warn warns, strict
	// refuses). Without a known tree, or when git cannot list it, the
	// warnings stay as they were: one os.Stat per bare name at the root.
	ownedLines := ownedBriefSectionLines(body, aliases)
	if lintTree != "" {
		ownedWarnings, ownedFaults := ownedItemLintWarnings(brief, lintTree, ownedLines, env)
		result.Warnings = append(result.Warnings, ownedWarnings...)
		for _, fault := range ownedFaults {
			if options.ReadOnly || options.PathsOnly {
				result.Warnings = append(result.Warnings, fault)
			} else {
				if result.MissingMessage != "" {
					result.MissingMessage += "; "
				}
				result.MissingMessage += fault
			}
		}
	}
	if options.PathsOnly {
		// SOH-748: an amendment keeps the original brief's scope, but the
		// SOH-602 paths warning still runs on this path, as it does for a
		// full brief below (the early return alone once skipped it).
		if warning := sohoForbiddenPathsWarning(brief, body, aliases); warning != "" {
			result.Warnings = append(result.Warnings, warning)
		}
		return result
	}
	// SOH-415: an edit brief with an Owned files section that declares no path
	// leaves the audit with no scope and every change outside it. An inherit
	// directive is a scope, and an explicit no-files declaration ("- None.")
	// is the way to own nothing, so only a section with none of the three
	// warns; an empty section warns too. This one is a strict refusal, unlike
	// the per-item warnings above.
	if !options.ReadOnly && ownedLines != nil && !gittree.InheritsPrevious(body) && len(inheritPathDirectives(body, aliases)) == 0 && !gittree.OwnedSectionDeclaresScopeAnchored(ownedLines, lintTree) {
		message := fmt.Sprintf("brief %s: Owned files names no path; list paths or globs, write '- inherit: previous brief', or write '- None.' when the slice edits no file", brief)
		result.Warnings = append(result.Warnings, message)
		result.UnseenPaths = append(result.UnseenPaths, message)
	}
	// SOH-846: over either limit the brief is never refused — the limits are
	// advisory in warn and strict alike. One warning names the counts, the
	// limits and the domain guidance: slice by domain, keep one subject in one
	// slice, split only across domains (front and back, code and docs, infra).
	// The exception line silences it and records its reason; a declared
	// exception without a reason is malformed — fault channel, warn warns,
	// strict refuses — and comes before the SOH-815 correction round.
	if sliceFacts != nil {
		maxPaths, maxDirs := sliceSizeLimits(ctx, env)
		if sliceFacts.Paths > maxPaths || sliceFacts.Dirs > maxDirs {
			// SOH-846 review F1: a silent lint (the `soho run` pre-spawn
			// half) prints no slice-size diagnostic at all — the final
			// dispatch lint is the sole emitter — and a malformed
			// exception stays visible to the caller through
			// SliceSizeFault alone, so the caller's strict refusal
			// before the spawn keeps its signal without a warn-mode
			// line the dispatch lint would print twice.
			switch {
			case sliceFacts.Exception.Declared && sliceFacts.Exception.Reason != "":
				sidecarSliceRecord.Reason = sliceFacts.Exception.Reason
				if !options.SliceSizeSilent {
					result.Warnings = append(result.Warnings, sliceSizeExceptionWarning(brief, *sliceFacts, maxPaths, maxDirs))
				}
			case sliceFacts.Exception.Declared:
				if options.SliceSizeSilent {
					result.SliceSizeFault = sliceSizeReasonRequiredFault(brief, *sliceFacts)
				} else {
					if result.MissingMessage != "" {
						result.MissingMessage += "; "
					}
					result.MissingMessage += sliceSizeReasonRequiredFault(brief, *sliceFacts)
				}
			case sliceReviewRound(body):
				if !options.SliceSizeSilent {
					result.Warnings = append(result.Warnings, sliceSizeReviewWarning(brief, *sliceFacts, maxPaths, maxDirs))
				}
			default:
				if !options.SliceSizeSilent {
					result.Warnings = append(result.Warnings, sliceSizeAdvisory(brief, *sliceFacts, maxPaths, maxDirs))
				}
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
	if !options.ReadOnly && !hasBriefSectionHeading(body, "Checklist", aliases) {
		// SOH-568: an edit-role brief without a Checklist section still
		// warns — the composed prompt adds the worker's native checklist
		// line — but it never refuses, brief_lint=strict included, so the
		// warning stays off the MissingMessage/UnseenPaths channels.
		result.Warnings = append(result.Warnings, fmt.Sprintf("brief %s has no '## Checklist' section: the composed prompt adds the worker's native checklist line; add the section to list the items yourself", brief))
	}
	// SOH-602: a Forbidden line that denies a path soho needs warns once,
	// naming the exception the composed prompt's paths block already
	// grants. Warning only, for edit and read-only roles alike.
	if warning := sohoForbiddenPathsWarning(brief, body, aliases); warning != "" {
		result.Warnings = append(result.Warnings, warning)
	}
	// SOH-542: a Type: docs brief names its canonical sources so each
	// legal, license or product term can be checked at the source.
	// Warning only, for edit and read-only roles alike, never a refusal.
	if BriefType(body) == "docs" && !hasCanonicalSourcesLine(body) {
		result.Warnings = append(result.Warnings, fmt.Sprintf("brief %s has Type: docs and no 'Canonical sources:' line: name the canonical source of each legal, license or product term (LICENSE, legal pages, i18n, code)", brief))
	}
	if !options.ReadOnly {
		result.Warnings = append(result.Warnings, TypeSectionWarnings(brief, body)...)
		// SOH-530: for the same edit-role briefs whose Type: requires a
		// Mutations section, each Expected result entry is matched to a
		// mutation naming the same [E<n>] claim ID. Advisory like the
		// section warnings above: the warnings channel, never the refusal.
		result.Warnings = append(result.Warnings, mutationClaimWarnings(brief, body, aliases)...)
	}
	// SOH-400: a validator brief naming login, sign-up or accounts warns
	// once when it has no Credentials: channel line. Warnings only, for
	// the read-only validator too: never the refusal message, not even
	// under strict.
	result.Warnings = append(result.Warnings, CredentialsWarnings(brief, body, options.Role)...)
	// A Review: line the wait cannot answer from: a relative or malformed
	// path (absent to the wait) or a file that does not exist. It is a
	// warning, never a refusal — the wait simply skips the check.
	if value, found := declaredReviewValue(body); found {
		if !wait.DeclaredPathAbs(value) {
			result.Warnings = append(result.Warnings, fmt.Sprintf("brief %s has a Review: line that is not an absolute path: %s", brief, text.SanitizeCause(value)))
		} else if _, statErr := os.Stat(value); statErr != nil {
			result.Warnings = append(result.Warnings, fmt.Sprintf("brief %s has a Review: line that names a file that does not exist: %s", brief, text.SanitizeCause(value)))
		}
	}
	// SOH-618: a Previous: line carries the worker's own earlier report as
	// context for a retry. It follows the Review: grammar and the same
	// warning contract — a relative or malformed path, or a file that does
	// not exist, warns and never refuses — but settle never treats it as a
	// review, so no Review responses are counted from it.
	if value, found := declaredPreviousValue(body); found {
		if !wait.DeclaredPathAbs(value) {
			result.Warnings = append(result.Warnings, fmt.Sprintf("brief %s has a Previous: line that is not an absolute path: %s", brief, text.SanitizeCause(value)))
		} else if _, statErr := os.Stat(value); statErr != nil {
			result.Warnings = append(result.Warnings, fmt.Sprintf("brief %s has a Previous: line that names a file that does not exist: %s", brief, text.SanitizeCause(value)))
		}
	}
	// SOH-562 (decision 1): a 'Slice:' line at column 0 outside fenced code
	// declares the slice the brief's rounds belong to; a line whose value is
	// not a slice key joins the fault list — warn warns, strict refuses, and
	// off returned above. A well-formed or absent line is no fault: the
	// dispatch derives the slice key from the task lineage.
	if fault := sliceLineFault(brief, body); fault != "" {
		if result.MissingMessage != "" {
			result.MissingMessage += "; "
		}
		result.MissingMessage += fault
	}
	// SOH-534: an edit-role fix brief (one that declares a Review: line)
	// lists the neighboring cases the fix must preserve under exactly one
	// Class variants section. The findings join the fault list: warn warns,
	// strict refuses, and off returned above. A read-only role and the
	// paths-only amendment (returned above) keep their behavior.
	if !options.ReadOnly {
		for _, finding := range classVariantsFindings(brief, body) {
			if result.MissingMessage != "" {
				result.MissingMessage += "; "
			}
			result.MissingMessage += finding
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
	// SOH-623 (stage c2): a malformed Read-only: line, or one naming a path
	// the brief owns, joins the fault list — warn warns, strict refuses —
	// like the malformed Verify lines above; brief_lint=off already
	// returned. A read-only role has no Owned scope to overlap, but a
	// malformed line is malformed either way.
	for _, finding := range readOnlyLintFindings(brief, body, aliases, lintTree) {
		if result.MissingMessage != "" {
			result.MissingMessage += "; "
		}
		result.MissingMessage += finding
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
	if hasStandardMissingSection(missing) {
		message += " — " + missingAcceptedHeadingsHint
	}
	if result.MissingMessage != "" {
		result.MissingMessage += "; "
	}
	result.MissingMessage += message
	return result
}

// mutationClaimWarnings returns the SOH-530 advisory diagnostics of an
// edit-role brief whose Type: requires a Mutations section: every Expected
// result entry should be covered by a mutation naming the same [E<n>] claim ID.
// The output is grouped: at most the first three uncovered entries in document
// order, each as its line and canonical ID, then the remaining count. It never
// prints claim or mutation text and never executes it. Nothing is emitted for
// complete coverage. The inventory bound is reported instead of implying
// completeness: a truncated Mutations inventory suppresses the misses it
// cannot judge (an uninspected mutation may cover them), while a truncated
// Expected result inventory keeps the precise misses of the retained entries
// next to its warning. A sole valid n/a in the result section yields no claim.
// Without a Mutations section the per-Type section warning already names the
// fault, so coverage adds no per-claim duplicate.
func mutationClaimWarnings(briefPath, body string, aliases map[string][]string) []string {
	if !mutationTypes[BriefType(body)] {
		return nil
	}
	if _, _, found := findMutationSection(mutationVisibleLines(strings.Split(body, "\n"))); !found {
		return nil
	}
	coverage := briefMutationClaimCoverage(body, aliases)
	var out []string
	if coverage.MutationsTruncated {
		out = append(out, fmt.Sprintf("brief %s: the Mutations section has more than %d entries; the rest were not inspected, so an uncovered result is not reported as missing its mutation", briefPath, mutationClaimInventoryLimit))
	}
	if coverage.ClaimsTruncated {
		out = append(out, fmt.Sprintf("brief %s: the Expected result section has more than %d entries; only the retained ones were checked", briefPath, mutationClaimInventoryLimit))
	}
	if coverage.MutationsTruncated {
		return out
	}
	if len(coverage.Uncovered) == 0 {
		return out
	}
	examples := make([]string, 0, 4)
	for i, miss := range coverage.Uncovered {
		if i == 3 {
			examples = append(examples, fmt.Sprintf("… and %d more", len(coverage.Uncovered)-3))
			break
		}
		if miss.ID == "" {
			examples = append(examples, fmt.Sprintf("line %d (unlabelled: give it and its mutation the same [E<n>] ID)", miss.Line))
			continue
		}
		examples = append(examples, fmt.Sprintf("line %d [%s]", miss.Line, miss.ID))
	}
	out = append(out, fmt.Sprintf("brief %s: Expected result entries without a matching mutation: %s", briefPath, strings.Join(examples, "; ")))
	return out
}

// declaredPreviousValue returns the value of the first Previous: line
// outside fenced code blocks, read the way declaredReviewValue reads
// Review:: the path between backticks when the value starts with one (an
// unclosed quote is absent), else the first field. It applies no
// absoluteness check; that is the caller's decision. found is true when a
// Previous: line was present.
func declaredPreviousValue(body string) (value string, found bool) {
	lines := strings.Split(body, "\n")
	fenced := briefFenceMask(lines)
	for i, line := range lines {
		if fenced[i] || !strings.HasPrefix(line, "Previous:") {
			continue
		}
		raw := strings.TrimSpace(strings.TrimPrefix(line, "Previous:"))
		if raw == "" {
			return "", true
		}
		if rest, quoted := strings.CutPrefix(raw, "`"); quoted {
			tree, _, closed := strings.Cut(rest, "`")
			if !closed {
				return "", true
			}
			return tree, true
		}
		if fields := strings.Fields(raw); len(fields) > 0 {
			return fields[0], true
		}
		return "", true
	}
	return "", false
}

// DeclaredPrevious returns the absolute path in the first Previous: line
// outside fenced code blocks, read the way DeclaredReview reads Review::
// the path between backticks when the value is quoted, else the first
// field. A relative or malformed path has no previous report, and the
// first declaration decides. SOH-618: the previous report is context for
// a retry, never a review to answer.
func DeclaredPrevious(body string) string {
	value, _ := declaredPreviousValue(body)
	if wait.DeclaredPathAbs(value) {
		return value
	}
	return ""
}

// spacedPathHints names the one-line correction for an unquoted Worktree:
// or Review: value whose full path exists while its first field does not.
// The two fields keep their grammar: a quoted value is already whole, and
// when the first field exists the reader's value names a real path.
func spacedPathHints(brief, body string) []string {
	lines := strings.Split(body, "\n")
	fenced := briefFenceMask(lines)
	hints := []string{}
	for _, field := range []string{"Worktree", "Review", "Previous"} {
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
			if !wait.DeclaredPathAbs(full) {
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

// unseenPathWarnings is unseenPathWarningsWithEnv over the OS environment:
// the existing callers and tests that carry no Env keep their signature.
func unseenPathWarnings(brief, body, workerCwd string, roots []string) []string {
	return unseenPathWarningsWithEnv(brief, body, workerCwd, roots, platform.EnvFromOS())
}

// baselineDeletedPaths returns the worker-tree relative paths deleted by
// the diff from the declared Baseline to HEAD (SOH-610): a brief citing a
// path the slice deleted is correct, not a stale citation. The baseline
// crosses to Git as one argv operand after the option list (never a
// shell); a ref starting with `-` is refused, so Git never reads it as an
// option. A missing Baseline, a refused ref, or a failed/timed-out Git
// call returns nil, and the caller warns as today.
func baselineDeletedPaths(body, workerCwd string, env platform.Env) map[string]bool {
	value, found := declaredBaselineValue(body)
	if !found || value == "" || strings.HasPrefix(value, "-") {
		return nil
	}
	res := ReferenceGit(env, "-C", workerCwd, "diff", "--name-only", "--diff-filter=D", value+"...HEAD")
	if res.NotFound || res.TimedOut || res.Status == nil || *res.Status != 0 {
		return nil
	}
	deleted := map[string]bool{}
	for _, line := range strings.Split(res.Stdout, "\n") {
		if p := strings.TrimSpace(line); p != "" {
			deleted[p] = true
		}
	}
	return deleted
}

func unseenPathWarningsWithEnv(brief, body, workerCwd string, roots []string, env platform.Env) []string {
	lines := strings.Split(body, "\n")
	out := []string{}
	seen := map[string]bool{}
	deleted := baselineDeletedPaths(body, workerCwd, env)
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
		if deleted[filepath.ToSlash(candidate)] || deleted[filepath.ToSlash(filepath.Clean(candidate))] {
			// SOH-610: the slice deleted this path from the declared
			// Baseline; citing it is the point, not a stale citation.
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

// ownedItemLintWarnings returns the Owned item warnings and the bare-name
// faults of one brief (SOH-634). A bare name absent at the root resolves
// against the tracked files of the tree through gittree.OwnedBareCandidates
// (git ls-files, argv only, the cleaned Git environment): exactly one
// candidate is an informative warning line naming the resolved path; zero
// candidates keep the root fault with "no candidate" and several name
// every candidate (up to 10, then …). Both faults ride the caller's strict
// channel. When git cannot list the tree, the check falls back to the
// historical root stat warning, which never refuses. A file at the root
// counts as a candidate, and a directory at the root is folder scope.
func ownedItemLintWarnings(brief, tree string, input []string, env platform.Env) (warnings, faults []string) {
	// SOH-427: an "- inherit: <path>" directive names a brief, not a path
	// the item readers can tokenize; inheritValidationProblems checks it.
	var lines []string
	for _, line := range input {
		if _, isPath, _ := parseInheritLine(line); isPath {
			continue
		}
		lines = append(lines, line)
	}
	// SOH-593: the lint reads an item's backticked path only when the item
	// is anchored by a path at its start; a backticked name inside a
	// parenthesized note (or after prose) is not a path item.
	messages := gittree.OwnedItemLintMessagesAnchored(lines, tree)
	bareNames := gittree.OwnedBareNamesAnchored(lines, tree)
	warnings = make([]string, 0, len(messages)+len(bareNames))
	for _, message := range messages {
		warnings = append(warnings, fmt.Sprintf("brief %s: Owned files item %s", brief, message))
	}
	// A declared tree that does not exist is not a usable worker tree:
	// checking bare names against it would warn on every name. One stat of
	// the tree itself guards that case without listing it.
	if info, err := os.Stat(tree); err != nil || !info.IsDir() {
		return warnings, faults
	}
	var tracked []string
	trackedOK := false
	listed := false
	for _, name := range bareNames {
		rootInfo, rootErr := os.Stat(filepath.Join(tree, name))
		if rootErr == nil && rootInfo.IsDir() {
			continue // a root directory is folder scope, as recorded
		}
		if !listed {
			tracked, trackedOK = gittree.TrackedFiles(env, tree)
			listed = true
		}
		if !trackedOK {
			if rootErr != nil {
				warnings = append(warnings, fmt.Sprintf("brief %s: Owned files item '%s' is not a file at the worktree root; write its path from the root", brief, name))
			}
			continue
		}
		candidates := gittree.BareNameCandidates(tracked, name)
		if rootErr == nil && !containsString(candidates, name) {
			candidates = append([]string{name}, candidates...)
		}
		switch len(candidates) {
		case 1:
			if candidates[0] != name {
				warnings = append(warnings, fmt.Sprintf("brief %s: Owned files: '%s' resolved to %s", brief, name, candidates[0]))
			}
		case 0:
			faults = append(faults, fmt.Sprintf("brief %s: Owned files item '%s' is not a file at the worktree root; write its path from the root (no candidate named '%s' in the tracked tree)", brief, name, name))
		default:
			faults = append(faults, fmt.Sprintf("brief %s: Owned files item '%s' is ambiguous; candidates: %s", brief, name, bareCandidateList(candidates)))
		}
	}
	return warnings, faults
}

func containsString(values []string, want string) bool {
	for _, value := range values {
		if value == want {
			return true
		}
	}
	return false
}

// bareCandidateList names the candidates of an ambiguous bare Owned name:
// up to 10, then ….
func bareCandidateList(candidates []string) string {
	listed := candidates
	ellipsis := ""
	if len(listed) > 10 {
		listed, ellipsis = listed[:10], ", …"
	}
	return strings.Join(listed, ", ") + ellipsis
}

// SOH-597 (stage 1): the scope lines of a dispatch brief — Scope query:,
// Removes: and Sweep: — read by internal/briefscope and checked here against
// the Owned files section (decision 3). The queries run with git directly in
// the lint tree the rest of the lint already uses, never through a shell.

// scopeQueryTimeout bounds one Scope query or Removes probe (decision 2):
// the production path never changes it; a test injects a shorter bound.
var scopeQueryTimeout = 5 * time.Second

// scopeTotalBudget bounds the Scope queries of one brief together (SOH-621
// decision 3): N slow queries used to hold the dispatch for N ×
// scopeQueryTimeout; once the brief's queries have spent the budget the
// remaining ones do not run and the lint warns once instead. The production
// path never changes it; a test injects a shorter budget.
var scopeTotalBudget = 20 * time.Second

// now is the clock the total budget reads (SOH-621 decision 3): the
// production path never changes it; a test swaps it to freeze or step time.
var now = time.Now

// scopeBudget tracks the total time the scope queries of one brief spend
// (SOH-621 decision 3): the first query starts the clock, every query asks
// allow for the timeout it runs with — min(scopeQueryTimeout, the remaining
// budget) — and once the budget is spent allow refuses, counting the query
// as not run, so the lint warns once with the total instead of holding the
// dispatch for every remaining query.
type scopeBudget struct {
	start   time.Time
	started bool
	stopped bool
	// notRun counts the queries the spent budget kept from running.
	notRun int
	// spentAfter is the time from the first query when the budget was found
	// spent — the seconds the stop warning names, truncated to whole
	// seconds.
	spentAfter time.Duration
}

// allow returns the timeout one query runs with and whether it may run at
// all. The first call starts the clock; later calls compare the budget with
// the elapsed time and stop the whole run once it is spent. Once stopped,
// every call refuses and counts, without reading the clock again.
func (b *scopeBudget) allow() (time.Duration, bool) {
	if b.stopped {
		b.notRun++
		return 0, false
	}
	at := now()
	elapsed := time.Duration(0)
	if b.started {
		elapsed = at.Sub(b.start)
		if scopeTotalBudget-elapsed <= 0 {
			b.stopped, b.spentAfter, b.notRun = true, elapsed, 1
			return 0, false
		}
	} else {
		b.start, b.started = at, true
	}
	timeout := scopeQueryTimeout
	if remaining := scopeTotalBudget - elapsed; remaining < timeout {
		timeout = remaining
	}
	return timeout, true
}

// The output limits of one query (decision 2): at most scopeQueryMaxPaths
// paths or scopeQueryMaxBytes bytes of output. Above either the query is
// stopped or truncated and the lint warns; the limit never refuses. A test
// injects smaller bounds.
var (
	scopeQueryMaxPaths = 2000
	scopeQueryMaxBytes = 1 << 20
)

// scopeQueryResult is the outcome of one query run in the lint tree.
type scopeQueryResult struct {
	// Paths are the paths the query found, in the order git listed them.
	Paths []string
	// Stopped names the limit the query reached — "5s timeout", "2000 paths"
	// or "1 MiB" — or "" when the query finished inside every bound.
	Stopped string
	// GitErr is the first stderr line when git failed with an exit other
	// than 0 and 1 (the grep exit 1 is "no result").
	GitErr string
}

// scopeLint runs the scope lines of one edit-role brief (SOH-597 stage 1).
// It returns the warnings — the stop and git-failure notices, the total-budget
// stop (SOH-621 decision 3) and the sweep word notice, none of which ever
// refuses, strict included — and the entries of the fault list
// (MissingMessage): the malformed scope lines and the paths the queries found
// outside Owned files.
func scopeLint(brief, body string, aliases map[string][]string, lintTree string, env platform.Env) (warnings, missing []string) {
	scope := briefscope.Parse(body)
	// Decision 4: a brief that asks for a sweep without declaring how the
	// sweep is bounded gets the warning in every mode — it never joins the
	// refusal message. A brief with a Sweep: line — the value the prompt
	// rule reads — stays silent.
	if scope.Sweep == nil && briefAsksForSweep(body) {
		warnings = append(warnings, fmt.Sprintf("brief %s: asks for a sweep without a Sweep: line; add Sweep: report (the default) or Sweep: fix-owned", brief))
	}
	for _, m := range scope.Malformed {
		missing = append(missing, fmt.Sprintf("malformed %s line %d: %s", m.Kind, m.Line, m.Reason))
	}
	// Review F3: an Owned files section that inherits the previous brief
	// names no files of this brief to compare against — resolving the
	// inherited scope needs the previous task, which the lint does not
	// have. Warn once per brief and compare nothing, Scope query and Removes
	// alike, strict included, instead of refusing work the previous brief
	// already authorized. '- None.' is not inheritance: it keeps comparing
	// as the empty scope.
	if gittree.InheritsPrevious(body) {
		if len(scope.Queries) > 0 || len(scope.Removes) > 0 || len(scope.Changes) > 0 {
			warnings = append(warnings, "Scope query not compared: Owned files inherits the previous brief")
		}
		return warnings, missing
	}
	if lintTree == "" || (len(scope.Queries) == 0 && len(scope.Removes) == 0 && len(scope.Changes) == 0) {
		// Without a known tree there is nowhere to run the queries; the
		// Owned item warnings stay silent the same way.
		return warnings, missing
	}
	owned := scopeOwnedItems(body, aliases, lintTree)
	budget := &scopeBudget{}
	for _, q := range scope.Queries {
		timeout, ok := budget.allow()
		if !ok {
			continue
		}
		result := runScopeQuery(env, lintTree, scopeQueryFields(q.Command), timeout)
		if result.Stopped != "" {
			warnings = append(warnings, fmt.Sprintf("Scope query line %d stopped at %s", q.Line, result.Stopped))
		}
		if result.GitErr != "" {
			warnings = append(warnings, fmt.Sprintf("Scope query line %d: git failed: %s", q.Line, result.GitErr))
		}
		if outside := scopeOutsideOwned(result.Paths, owned); len(outside) > 0 {
			missing = append(missing, fmt.Sprintf("Scope query line %d finds %d path(s) outside Owned files: %s", q.Line, len(outside), scopeListPaths(outside)))
		}
	}
	// SOH-599: Changes: probes like Removes: (same bounded git grep, same
	// budget) but the fault names Changes: and says "is used" — the
	// identifier's semantics changed, it was not removed.
	type identProbe struct {
		kind  string
		ident string
		verb  string
	}
	var probes []identProbe
	for _, r := range scope.Removes {
		for _, ident := range r.Identifiers {
			probes = append(probes, identProbe{"Removes", ident, "is still used"})
		}
	}
	for _, c := range scope.Changes {
		for _, ident := range c.Identifiers {
			probes = append(probes, identProbe{"Changes", ident, "is used"})
		}
	}
	for _, probe := range probes {
		timeout, ok := budget.allow()
		if !ok {
			continue
		}
		result := runScopeQuery(env, lintTree, []string{"grep", "-l", "-z", "-F", "-e", probe.ident}, timeout)
		if result.Stopped != "" {
			warnings = append(warnings, fmt.Sprintf("%s '%s' stopped at %s", probe.kind, probe.ident, result.Stopped))
		}
		if result.GitErr != "" {
			warnings = append(warnings, fmt.Sprintf("%s '%s': git failed: %s", probe.kind, probe.ident, result.GitErr))
		}
		if outside := scopeOutsideOwned(result.Paths, owned); len(outside) > 0 {
			missing = append(missing, fmt.Sprintf("%s '%s' %s in %d path(s) outside Owned files: %s", probe.kind, probe.ident, probe.verb, len(outside), scopeListPaths(outside)))
		}
	}
	if budget.stopped {
		// SOH-621 decision 3: the stop warns once, in every mode, with the
		// seconds elapsed from the first query and the queries left — it
		// never joins the fault list.
		warnings = append(warnings, fmt.Sprintf("Scope checks stopped after %ds; %d query(ies) not run", int64(budget.spentAfter.Seconds()), budget.notRun))
	}
	return warnings, missing
}

// scopeQueryFields builds the git argv of one Scope query line — the fields
// after git, the way the rest of the package calls it: the command's own
// fields, split by briefscope.SplitQuery so a quoted pattern stays one field
// (SOH-821), with -l and -z added to a git grep, so it answers with paths
// only and every path byte survives — a path with a control character cannot
// fabricate a phantom one. A git ls-files query already answers with paths;
// it keeps -z for the same byte-exact reading. The commands reaching here
// come from briefscope.Parse, which refuses an unterminated quote, so the
// splitter's reason is empty on every call.
func scopeQueryFields(command string) []string {
	fields, _ := briefscope.SplitQuery(command)
	if len(fields) >= 2 && fields[0] == "git" && fields[1] == "grep" {
		return append([]string{"grep", "-l", "-z"}, fields[2:]...)
	}
	// The parser admits only git grep and git ls-files: what is left is
	// ls-files.
	return append([]string{"ls-files", "-z"}, fields[2:]...)
}

// scopeQueryContext builds the context that bounds one query: the production
// path applies the timeout the budget selected — min(scopeQueryTimeout, the
// remaining total budget, SOH-621 decision 3) — through context.WithTimeout,
// so the query's only cancellation source is its deadline. A test replaces it
// to cancel a started query deterministically and to read the selected
// duration at the boundary where production applies it; the real
// exec.CommandContext kill and Wait stay in the path the tests exercise
// (SOH-636).
var scopeQueryContext = func(timeout time.Duration) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.Background(), timeout)
}

// scopeQueryStop classifies one finished query (SOH-636). The expired
// deadline wins over the exit code: on Windows a killed process reports exit
// code 1, the same code git grep uses for "no match", so reading the code
// first would turn a timed-out query there into an empty result and drop the
// warning. A nil wait error is a query that finished inside its bound, and an
// exit 1 without a timeout is an ordinary query that found nothing; any other
// code is a git failure and keeps its first stderr line.
func scopeQueryStop(waitErr error, timeout time.Duration, timedOut bool, stderr string) (stopped, gitErr string) {
	if waitErr == nil {
		return "", ""
	}
	if timedOut {
		return timeout.String() + " timeout", ""
	}
	var exitErr *exec.ExitError
	if !errors.As(waitErr, &exitErr) {
		return "", waitErr.Error()
	}
	if exitErr.ExitCode() == 1 {
		// git grep's exit 1 is "no result", not a failure.
		return "", ""
	}
	gitErr = scopeFirstLine(stderr)
	if gitErr == "" {
		gitErr = waitErr.Error()
	}
	return "", gitErr
}

// runScopeQuery runs one query in the lint tree: the fields are the argv
// after git, built by the caller, and git starts directly — no shell. The
// environment loses every inherited GIT_* variable — which subsumes the
// redirecting ones (GIT_DIR, GIT_WORK_TREE, GIT_INDEX_FILE,
// GIT_OBJECT_DIRECTORY, GIT_ALTERNATE_OBJECT_DIRECTORIES, GIT_CONFIG* and
// GIT_EXEC_PATH) — the way ReferenceGit does, keeps GIT_CONFIG_NOSYSTEM=1,
// the bound is the timeout the caller passes — min(scopeQueryTimeout, the
// remaining total budget, SOH-621 decision 3) — and the output is read entry
// by entry against the path and byte limits: above either, the query is
// stopped and the paths found so far are kept — they are real findings, the
// limit bounds the query, never the comparison.
func runScopeQuery(env platform.Env, tree string, fields []string, timeout time.Duration) scopeQueryResult {
	clean := env.Clone()
	for key := range clean {
		if strings.HasPrefix(strings.ToUpper(key), "GIT_") {
			delete(clean, key)
		}
	}
	clean["GIT_CONFIG_NOSYSTEM"], clean["GIT_CONFIG_GLOBAL"], clean["GIT_OPTIONAL_LOCKS"] = "1", os.DevNull, "0"
	resolved, ok := platform.FindExecutable("git", clean, platform.Current())
	if !ok {
		return scopeQueryResult{GitErr: "git executable not found"}
	}
	ctx, cancel := scopeQueryContext(timeout)
	defer cancel()
	// The git-level flags stay before the subcommand: -c core.pager=cat pins
	// the pager to a harmless program — never the user's core.pager — and
	// --no-pager turns paging off (review F1/F2).
	cmd := exec.CommandContext(ctx, resolved, append([]string{"-c", "core.pager=cat", "--no-pager"}, fields...)...)
	cmd.Dir = tree
	cmd.Env = clean.List()
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return scopeQueryResult{GitErr: err.Error()}
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		stdout.Close()
		if ctx.Err() != nil {
			// The bound ran out before git started (a nearly spent budget):
			// that is the timeout stop, not a git failure.
			return scopeQueryResult{Stopped: timeout.String() + " timeout"}
		}
		return scopeQueryResult{GitErr: err.Error()}
	}
	var result scopeQueryResult
	// The queries ask for -z (scopeQueryFields and the Removes builder), so
	// every entry is NUL-terminated: an entry counts only when its NUL
	// arrived and a tail killed mid-write is dropped.
	reader := bufio.NewReader(stdout)
	var written int
	for result.Stopped == "" {
		chunk, readErr := reader.ReadString(0)
		if strings.HasSuffix(chunk, "\x00") {
			entry := chunk[:len(chunk)-1]
			if entry != "" {
				written += len(entry) + 1
				switch {
				case len(result.Paths) >= scopeQueryMaxPaths:
					result.Stopped = fmt.Sprintf("%d paths", scopeQueryMaxPaths)
				case written > scopeQueryMaxBytes:
					result.Stopped = scopeFormatBytes(scopeQueryMaxBytes)
				default:
					result.Paths = append(result.Paths, entry)
				}
			}
		}
		if readErr != nil || result.Stopped != "" {
			break
		}
	}
	if result.Stopped != "" && cmd.Process != nil {
		// The query is over its bound: kill it so Wait cannot block on a
		// pipe the stopped query still fills, then drain the pipe to its
		// end — the process is dead, the reads finish at once — so Wait
		// sees every read completed, the way StdoutPipe asks for.
		_ = cmd.Process.Kill()
		for {
			if _, readErr := reader.ReadString(0); readErr != nil {
				break
			}
		}
	}
	waitErr := cmd.Wait()
	if result.Stopped == "" {
		// SOH-636: the expired deadline is classified before the exit code
		// (scopeQueryStop), because a killed process reports exit code 1 on
		// Windows — the same code git grep uses for "no match".
		result.Stopped, result.GitErr = scopeQueryStop(waitErr, timeout, ctx.Err() != nil, stderr.String())
	}
	return result
}

// scopeOwnedItems reads the Owned items the way the slice-size count does
// (ownedBriefSectionLines + sliceOwnedPaths, SOH-585) and resolves an
// absolute item inside the tree to its tree-relative form; an absolute item
// outside the tree covers nothing inside it and drops out.
func scopeOwnedItems(body string, aliases map[string][]string, tree string) []string {
	paths := sliceOwnedPaths(ownedBriefSectionLines(body, aliases), tree)
	out := make([]string, 0, len(paths))
	for _, p := range paths {
		if gittree.PathEntryAbsolute(p, platform.Current()) {
			p = gittree.TreeRelative(p, tree, platform.Current())
		}
		if p != "" {
			out = append(out, p)
		}
	}
	return out
}

// scopeOutsideOwned returns the found paths no Owned item covers, in the
// order the query found them and without duplicates.
func scopeOutsideOwned(paths, owned []string) []string {
	var out []string
	seen := make(map[string]bool, len(paths))
	for _, p := range paths {
		if seen[p] {
			continue
		}
		seen[p] = true
		covered := false
		for _, item := range owned {
			if scopeOwnedCovers(item, p) {
				covered = true
				break
			}
		}
		if !covered {
			out = append(out, p)
		}
	}
	return out
}

// scopeOwnedCovers reports whether one Owned item covers a found path — the
// exact path, a directory containing it or a glob matching it (decision 3).
// An item that resolved to the tree root itself covers the whole tree.
func scopeOwnedCovers(item, found string) bool {
	if item == "." {
		return found != ""
	}
	if item == found {
		return true
	}
	if strings.HasPrefix(found, strings.TrimSuffix(item, "/")+"/") {
		return true
	}
	if strings.ContainsAny(item, "/*?[]") {
		return scopeOwnedMatch(item, found)
	}
	return false
}

// scopeOwnedMatch mirrors gittree's unexported diffOwnedMatch, the Owned
// pattern matcher of the audit: the pattern covers the path segment by
// segment, each pattern segment globs with filepath.Match, "**" spans any
// number of segments and a trailing slash makes the pattern a directory
// covering its children.
func scopeOwnedMatch(pattern, file string) bool {
	directory := strings.HasSuffix(pattern, "/")
	parts, names := strings.Split(strings.TrimSuffix(pattern, "/"), "/"), strings.Split(file, "/")
	type state struct{ part, name int }
	memo := map[state]bool{}
	visited := map[state]bool{}
	var match func(int, int) bool
	match = func(i, j int) bool {
		key := state{i, j}
		if visited[key] {
			return memo[key]
		}
		visited[key] = true
		result := false
		switch {
		case i == len(parts):
			result = j == len(names) && !directory || j < len(names) && directory
		case parts[i] == "**":
			result = match(i+1, j) || j < len(names) && match(i, j+1)
		case j < len(names):
			matched, err := filepath.Match(parts[i], names[j])
			result = err == nil && matched && match(i+1, j+1)
		}
		memo[key] = result
		return result
	}
	return match(0, 0)
}

// scopeListPaths renders the outside-Owned list: up to 10 paths joined with
// ", ", then ", …" when the query found more (decision 3: "até 10 caminhos").
func scopeListPaths(paths []string) string {
	const listed = 10
	if len(paths) <= listed {
		return strings.Join(paths, ", ")
	}
	return strings.Join(paths[:listed], ", ") + ", …"
}

// scopeFormatBytes names a byte limit the way the decision names it: a whole
// number of MiB when it is one ("1 MiB"), bytes otherwise.
func scopeFormatBytes(n int) string {
	if n >= 1<<20 && n%(1<<20) == 0 {
		return fmt.Sprintf("%d MiB", n>>20)
	}
	return fmt.Sprintf("%d bytes", n)
}

// scopeFirstLine is the first line of git's stderr, the notice decision 2
// warns with; "" when the stderr is empty.
func scopeFirstLine(stderr string) string {
	line, _, _ := strings.Cut(stderr, "\n")
	return strings.TrimSpace(line)
}

// sweepWordRE are the words that ask for a sweep, as whole words and
// case-insensitive (decision 4).
var sweepWordRE = regexp.MustCompile(`(?i)\b(?:varra|varrer|varredura|sweep)\b`)

// sweepWordNeighbourChars are the immediate neighbours that disqualify a
// match (review F4): a path like dir/sweep-file.go and a name like
// sweep_helper are prose, never a request for a sweep.
const sweepWordNeighbourChars = "/.-_"

// briefAsksForSweep reports whether the brief body asks for a sweep: one of
// the sweep words as a whole word, outside fenced code and outside backtick
// spans, with no '/', '.', '-' or '_' as its immediate neighbours inside a
// token (review F4; a sentence-ending '.' still asks, second review F1).
func briefAsksForSweep(body string) bool {
	lines := strings.Split(body, "\n")
	fenced := briefFenceMask(lines)
	for i, line := range lines {
		if fenced[i] {
			continue
		}
		masked := maskSweepInlineCode(line)
		for _, m := range sweepWordRE.FindAllStringIndex(masked, -1) {
			if m[0] > 0 && strings.ContainsRune(sweepWordNeighbourChars, rune(masked[m[0]-1])) {
				continue
			}
			if sweepWordFollowedByPath(masked, m[1]) {
				continue
			}
			return true
		}
	}
	return false
}

// sweepWordFollowedByPath reports whether the byte at end continues a path
// or a code name: '/', '-' and '_' always do (sweep/, sweep-file,
// sweep_helper); a '.' does only when a letter or digit follows it
// (sweep.go), so the '.' that ends a sentence — before a space, a quote, a
// parenthesis or the end of the line — still asks for a sweep (second and
// third review F1). The rune after the '.' is decoded whole, so a non-ASCII
// space or quote is read as one character.
func sweepWordFollowedByPath(text string, end int) bool {
	if end >= len(text) {
		return false
	}
	switch text[end] {
	case '/', '-', '_':
		return true
	case '.':
		next, _ := utf8.DecodeRuneInString(text[end+1:])
		return end+1 < len(text) && (unicode.IsLetter(next) || unicode.IsDigit(next))
	}
	return false
}

// ReadOnlyLine is one `Read-only:` declaration of a brief (SOH-623 stage
// c2): Path holds the cleaned tree-relative path of a well-formed line
// and Malformed the reason a malformed one was refused; exactly one of
// the two is set. Line is the 1-based line number in the brief.
type ReadOnlyLine struct {
	Path      string
	Line      int
	Malformed string
}

// ReadOnlyLines reads the `Read-only: <relative path>` lines of a brief:
// outside fenced code, starting at column 0, one path per line, relative
// to the worker tree, with no `..` component and not absolute. A line
// that breaks the shape is reported malformed instead of read as a path:
// an empty value, more than one field, an absolute spelling (a leading
// `/` or `\`, a drive prefix, or the platform's own absolute form), a
// backslash anywhere, a `..` component, or the tree root itself. A
// well-formed value is cleaned (`./a.md` reads as `a.md`).
func ReadOnlyLines(body string) []ReadOnlyLine {
	lines := strings.Split(body, "\n")
	mask := briefFenceMask(lines)
	var out []ReadOnlyLine
	for i, line := range lines {
		if mask[i] || !strings.HasPrefix(line, "Read-only:") {
			continue
		}
		entry := ReadOnlyLine{Line: i + 1}
		value := strings.TrimSpace(strings.TrimSuffix(line[len("Read-only:"):], "\r"))
		switch {
		case value == "":
			entry.Malformed = "empty path"
		case len(strings.Fields(value)) != 1:
			entry.Malformed = "want one relative path"
		default:
			entry.Path, entry.Malformed = readOnlyPathValue(value)
		}
		out = append(out, entry)
	}
	return out
}

func readOnlyPathValue(value string) (string, string) {
	if strings.HasPrefix(value, "/") || strings.HasPrefix(value, "\\") || strings.Contains(value, "\\") ||
		filepath.IsAbs(value) || (len(value) > 1 && value[1] == ':' && isIdentifierByte(value[0])) {
		return "", "path is absolute"
	}
	for _, segment := range strings.Split(value, "/") {
		if segment == ".." {
			return "", "path holds a '..' component"
		}
	}
	cleaned := filepath.ToSlash(filepath.Clean(value))
	if cleaned == "." || cleaned == ".." {
		return "", "path is the tree root, not a path inside the tree"
	}
	return cleaned, ""
}

var readOnlyBulletRE = regexp.MustCompile(`^\s*(?:[-*+]|\d+[.)])\s+`)
var readOnlyQuotedRE = regexp.MustCompile("`([^`\\r\\n]+)`")

// readOnlyOwnedToken normalizes one Owned token before the Read-only
// overlap check the way a declared Read-only path is normalized (review
// F1): strip surrounding backticks, clean the path, resolve an absolute
// item inside the lint tree to its tree-relative spelling, and keep a
// glob item's trailing slash so the scope matcher reads it as a
// directory (SOH-773 decision 2). An item that resolves to the tree root
// — an absolute item equal to the tree, with or without a trailing
// slash, or "." — stays ".", the spelling scopeOwnedCovers reads as the
// whole tree (SOH-773 decision 1); an absolute item outside the tree
// covers nothing inside it.
func readOnlyOwnedToken(raw, lintTree string) string {
	token := strings.TrimSpace(strings.Trim(strings.TrimSpace(raw), "`"))
	if token == "" {
		return ""
	}
	if gittree.PathEntryAbsolute(token, platform.Current()) {
		token = gittree.TreeRelative(token, lintTree, platform.Current())
		if token == "" {
			return ""
		}
	}
	// filepath.Clean would drop a trailing slash, so remember it before
	// cleaning: only a glob item keeps it, and only as the directory
	// marker scopeOwnedMatch reads.
	trailing := strings.HasSuffix(token, "/") || strings.HasSuffix(token, string(filepath.Separator))
	cleaned := filepath.ToSlash(filepath.Clean(token))
	if cleaned == ".." {
		return ""
	}
	if cleaned == "." {
		// The tree root itself covers every path inside it.
		return "."
	}
	if trailing && strings.ContainsAny(cleaned, "*?[]") {
		return cleaned + "/"
	}
	return cleaned
}

// readOnlyLintFindings returns the SOH-623 stage c2 faults of a brief's
// Read-only lines: one per malformed line and one per well-formed path
// an Owned files item covers (the path itself, a path inside an Owned
// directory, or a glob match — the scope check's own coverage rule).
// Both the bulleted items the scope reader counts and the plain section
// lines contribute their normalized paths, so an unbulleted Owned section
// overlaps the same way.
func readOnlyLintFindings(brief, body string, aliases map[string][]string, lintTree string) []string {
	lines := ReadOnlyLines(body)
	if len(lines) == 0 {
		return nil
	}
	owned := make([]string, 0)
	seenOwned := make(map[string]bool)
	addOwned := func(raw string) {
		item := readOnlyOwnedToken(raw, lintTree)
		if item == "" || seenOwned[item] {
			return
		}
		seenOwned[item] = true
		owned = append(owned, item)
	}
	for _, item := range scopeOwnedItems(body, aliases, lintTree) {
		addOwned(item)
	}
	// The scope reader counts bulleted items through the lint's anchored
	// reader; a plain (unbulleted) Owned section line contributes its
	// paths through the shared OwnedItemPaths reader (backticked spans
	// included), or its plain path-shaped tokens when it has no span.
	for _, line := range ownedBriefSectionLines(body, aliases) {
		if readOnlyBulletRE.MatchString(line) {
			continue
		}
		item := strings.TrimSpace(line)
		if item == "" {
			continue
		}
		var tokens []string
		if matches := readOnlyQuotedRE.FindAllStringSubmatch(item, -1); len(matches) > 0 {
			quoted := make([]string, 0, len(matches))
			for _, m := range matches {
				quoted = append(quoted, m[1])
			}
			tokens = gittree.OwnedItemPaths(item, quoted, lintTree, nil)
		} else {
			tokens = gittree.OwnedPlainPaths(item)
		}
		for _, p := range tokens {
			addOwned(p)
		}
	}
	var out []string
	for _, line := range lines {
		if line.Malformed != "" {
			out = append(out, fmt.Sprintf("brief %s: malformed Read-only line %d: %s (want one relative path, no '..' component, not absolute)", brief, line.Line, line.Malformed))
			continue
		}
		for _, item := range owned {
			if scopeOwnedCovers(item, line.Path) {
				out = append(out, fmt.Sprintf("brief %s: Read-only path '%s' (line %d) overlaps Owned files item '%s'", brief, line.Path, line.Line, item))
				break
			}
		}
	}
	return out
}

// maskSweepInlineCode blanks the text between paired single backticks,
// keeping every other byte and its position: a word inside an inline code
// span is a citation, never a request (review F4). An unpaired backtick is
// prose, the way the Markdown rule reads it, and the line stays as it is.
func maskSweepInlineCode(line string) string {
	out := []byte(line)
	for i := 0; i < len(out); i++ {
		if out[i] != '`' {
			continue
		}
		j := i + 1
		for j < len(out) && out[j] != '`' {
			j++
		}
		if j >= len(out) {
			break
		}
		for k := i; k <= j; k++ {
			out[k] = ' '
		}
		i = j
	}
	return string(out)
}

// briefTestLayersWarnings is the SOH-835 stage 1 brief-quality suggestion: a
// warning that never refuses (not under brief_lint=strict either;
// brief_lint=off returns before this runs), for a brief dispatched to one of
// the three roles that write or run the slice's tests — the resolved role
// string only, the same match the prompt's test-strength rules use, never the
// agent name or the brief's text — and that carries no `Test layers:` line
// outside fenced code naming at least one layer. The line is what tells the
// worker which layers apply, what the prompt's browser rule keys on and what
// the settled report checks its layer lines against, so a brief without it
// leaves all three to guess. An empty list asks alike: the line has to name
// the layers.
func briefTestLayersWarnings(brief, body, role string) []string {
	if !isTestStrengthRole(role) || len(wait.DeclaredTestLayers(body)) != 0 {
		return nil
	}
	return []string{fmt.Sprintf("brief %s has no Test layers: line; name the layers that apply (unit, mutation, e2e, …)", brief)}
}
