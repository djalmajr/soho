package wait

// Test-strength coverage of settled reports (SOH-835 stage 2).
//
// checkTestStrength warns, once per report and per warning kind, when a
// settled implementer, critical-implementer or tester report answers its
// brief's test-strength rules without the evidence they promise: no killed
// obligation mutant under ## Obligation mutants, an obligation mutant whose
// result is not killed by a named test, a killed one without a log path, or a
// correction brief (a Review: line outside fenced code) answered without a
// ## Sweep section. The role is the resolved role
// string, exactly as stage 1's prompt match reads it, and test_strength=off
// (SOHO_TEST_STRENGTH=off included) silences every warning. A report with a
// scope block and no recorded edits, or whose Files changed is only None
// without a scope block, earns no warning, the same skip the verify check
// applies. The checks are warnings only: the status, the verdict, the exit
// code and the settled line's fields never change, and
// no count field joins the line — review_reach, the only precedent that is a
// standalone warning-only settle check with its own marker, adds none (the
// class-variant-evidence check adds entries to the existing review_responses
// field, not a count field). The report text is worker output: the scan is
// one bounded walk per section with fixed regexes, and the warning names at
// most three behaviors, each bounded with every control and separator rune
// escaped.

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/text"
)

// Warning kinds of the test-strength settle warnings (SOH-835 stage 2,
// SOH-984). All are warnings only: none carries a status or an exit change.
// The keys are distinct from every other settle warning kind, and the
// marker file below is distinct from every other settle marker, so no
// warning of another kind ever silences one and none silences another.
const (
	WarningTestStrengthMutants   = "test-strength-mutants"
	WarningTestStrengthNotKilled = "test-strength-not-killed"
	WarningTestStrengthNoLog     = "test-strength-no-log"
	WarningTestStrengthSweep     = "test-strength-sweep"
)

// testStrengthRoles are the resolved role strings stage 1 gives the
// test-strength prompt rules (internal/dispatch's testStrengthRoles): the
// three roles that write or run the slice's tests. Like stage 1 the match is
// on the resolved role string only — never the agent name, a role file's
// display name or text of the brief.
var testStrengthRoles = []string{"implementer", "critical-implementer", "tester"}

// isTestStrengthRole reports whether the resolved role is one of the three.
func isTestStrengthRole(role string) bool {
	for _, want := range testStrengthRoles {
		if role == want {
			return true
		}
	}
	return false
}

// checkTestStrength is the done case's test-strength coverage, called from
// the done case beside the other settle checks: with the resolved role of
// one of the three roles and test_strength not off, the report's
// ## Obligation mutants section and — when the composed brief names a
// Review: line outside fenced code — its ## Sweep section are checked and
// the warnings go out at most once per report and per kind, through the
// test-strength-warned wait file. An unreadable report, another role,
// test_strength=off and a report the verify check skips (a scope block with
// no recorded edits, or Files changed only None without one) change nothing.
// It never changes the status, the exit code, the verdict or any line field.
func checkTestStrength(sd, agent, report, text, role string, ctx *core.Config, env platform.Env) {
	if text == "" || !isTestStrengthRole(role) {
		return
	}
	if core.CfgDefault(ctx, "test_strength", env) == "off" {
		return
	}
	// The verify skip, the same rule: a scope block with no recorded edits,
	// or Files changed only None without one, changed nothing, so it owes no
	// evidence.
	if verifyReportSkipReason(text) != "" {
		return
	}
	warnings := TestStrengthWarnings(agent, text, composedBriefBody(sd, report))
	warnTestStrength(sd, agent, report, warnings)
}

// testStrengthItemForm is the item form both item warnings show.
const testStrengthItemForm = "- <behavior>: <mutation> → killed by `<test>` (<log path>)"

// TestStrengthWarnings builds the warnings of one settled report. The
// missing-mutant warning stands when the section is absent or carries no item
// of the item shape (an empty section, wrong-form lines only). Otherwise the
// not-killed warning names the count and the behaviors of the items whose
// result is not `killed by` a test named in backticks, and says how many of
// them only lack the name; and the softer no-log warning gives the number of
// killed items without a log path, unless a line of the section that is not
// an item names the log of all of them. The sweep warning stands when the
// brief names a Review: line outside fenced code and the report has no
// ## Sweep section or an empty one.
func TestStrengthWarnings(agent, reportText, briefBody string) []ReportWarning {
	out := []ReportWarning{}
	section, subheadings, found := testStrengthSection(reportText, "obligation mutants")
	mutants := testStrengthObligationItems(section, subheadings)
	if !found || mutants.items == 0 {
		out = append(out, ReportWarning{WarningTestStrengthMutants, fmt.Sprintf("report of '%s' has no killed obligation mutant under '## Obligation mutants': list each behavior's suppression mutant and the test that killed it", agent)})
	}
	if mutants.notKilled > 0 {
		unnamed := ""
		if mutants.unnamed > 0 {
			unnamed = fmt.Sprintf("; the test name is missing in %d of them, which say killed without a test in backticks", mutants.unnamed)
		}
		// The count is items, not unique behavior names: two surviving items
		// for one behavior are two mutants, while the preview may list each
		// behavior once.
		out = append(out, ReportWarning{WarningTestStrengthNotKilled, fmt.Sprintf("report of '%s' has %d obligation mutant(s) not killed under '## Obligation mutants' (%s): each behavior's suppression mutant must be killed by a named test%s; expected '%s'", agent, mutants.notKilled, testStrengthBehaviorPreview(mutants.behaviors), unnamed, testStrengthItemForm)})
	}
	if mutants.noLog > 0 && !mutants.sectionLog {
		out = append(out, ReportWarning{WarningTestStrengthNoLog, fmt.Sprintf("report of '%s' has %d killed obligation mutant(s) without a log path under '## Obligation mutants'; expected '%s', or one line that names the log of the whole section", agent, mutants.noLog, testStrengthItemForm)})
	}
	if briefHasReviewLine(briefBody) {
		sweep, _, sweepFound := testStrengthSection(reportText, "sweep")
		if !sweepFound || len(sweep) == 0 {
			out = append(out, ReportWarning{WarningTestStrengthSweep, fmt.Sprintf("report of '%s' answers a correction brief without '## Sweep'", agent)})
		}
	}
	return out
}

// warnTestStrength sends each kind of warning at most once per report,
// through the test-strength-warned wait file: the report path, quoted so a
// line break cannot split it, on the first line and the kinds already sent
// below it, exactly as the review-responses marker does. A marker that
// cannot persist only lets the warning repeat on the next poll, never
// aborting the settlement.
func warnTestStrength(sd, agent, report string, warnings []ReportWarning) {
	if len(warnings) == 0 {
		return
	}
	sent := []string{}
	prev, _ := readWaitFile(sd, agent, "test-strength-warned")
	key := strconv.Quote(report)
	if lines := strings.Split(prev, "\n"); lines[0] == key {
		sent = lines[1:]
	}
	fresh := false
	for _, warning := range warnings {
		if slices.Contains(sent, warning.Kind) {
			continue
		}
		sendWarning(warning.Message)
		sent = append(sent, warning.Kind)
		fresh = true
	}
	if !fresh {
		return
	}
	// The warning already went out; a marker that cannot persist only lets
	// it repeat on the next poll, never aborting the settlement.
	_ = os.WriteFile(filepath.Join(sd, "wait", agent+".test-strength-warned"), []byte(key+"\n"+strings.Join(sent, "\n")+"\n"), 0o666)
}

// testStrengthHeadingRE matches an ATX heading of one to six levels (up to
// three spaces of indentation, then the hashes, then either the end of the
// line or a space or tab and the title): the section opener the walker
// reads, and any heading closes or restructures a section.
var testStrengthHeadingRE = regexp.MustCompile(`^ {0,3}(#{1,6})(?:[ \t]+(.*?))?[ \t]*$`)

// The item grammar of ## Obligation mutants (SOH-984).
var (
	// testStrengthMarkerRE matches the list marker that opens a new item.
	testStrengthMarkerRE = regexp.MustCompile(`^[ \t]*(?:[-*+]|[0-9]+[.)])[ \t]+`)
	testStrengthArrowRE  = regexp.MustCompile(`→|->`)
	// testStrengthResultRE matches a result word right after an arrow, past
	// spaces, emphasis and other marks (few, so a run of arrows stays cheap).
	testStrengthResultRE = regexp.MustCompile(`(?i)^[^\pL\pN→]{0,16}(killed|survived|not[ \t]+killed|not[ \t-]+run)\b`)
	testStrengthByRE     = regexp.MustCompile(`(?i)\bby\b`)
	testStrengthSpanRE   = regexp.MustCompile("`+([^`]+)`+")
	// testStrengthSentenceEndRE matches the end of the statement that names the
	// killing test; a code span after it is about something else.
	testStrengthSentenceEndRE = regexp.MustCompile(`[.;!?][ \t]`)
	// testStrengthDenialRE matches a denial right before a span: "not by the",
	// "none of", "no test named", "not a test".
	testStrengthDenialRE = regexp.MustCompile(`(?i)\b(?:(?:not|nor|never)[ \t]+by\b[^,;:()]*|(?:not|no|none|neither|nor|without|instead|rather|não|nem|nenhum|nenhuma)(?:[ \t]+(?:than|of|by|in|the|an?|any|one|single|new|named|both|either|(?:sub)?tests?|cases?|por|pel[oa]s?|d[eoa]s?|os?|as|testes?))*[ \t]*[(\[]?)$`)
	testStrengthButRE    = regexp.MustCompile(`(?i)\bbut\b`)
	// testStrengthJoinerRE matches the text between two spans of one list, where
	// a denial of the first covers the second.
	testStrengthJoinerRE = regexp.MustCompile(`(?i)^[ \t]*(?:,|and|or|nor)*[ \t]*(?:and|or|nor)?[ \t]*$`)
	// testStrengthCommandRE matches a span that is a command, not a name: an
	// option, or a program with arguments, after any VAR=value. The programs
	// that are also English words need an argument of a command, so a test
	// title such as "make sure it closes" stays a name.
	testStrengthCommandRE     = regexp.MustCompile(`^(?:-|(?:[A-Z_][A-Z0-9_]*=\S*[ \t]+)+\S|(?:go|gofmt|npm|npx|pnpm|yarn|bun|bunx|deno|tsc|cargo|rustc|python3?|pytest|uv|pip|git|gh|docker|kubectl|bash|zsh|sh|soho|hc|gradle|\./gradlew|mvn|dotnet|swift|xcodebuild|vitest|jest|playwright|biome|eslint|golangci-lint|staticcheck|grep|rg|sed|curl)[ \t]+\S|make[ \t]+(?:-\S.*|[\w./-]+)$|node[ \t]+(?:-|\S+\.[cm]?[jt]s\b))`)
	testStrengthTestFuncRE    = regexp.MustCompile(`^Test[\p{Lu}\d_]`)
	testStrengthLogWordOnlyRE = regexp.MustCompile(`(?i)^(?:logs?|<[^<>]*\blog\b[^<>]*>)$`)
	// testStrengthFormNoteRE matches prose that describes the columns of the
	// items ("behavior → mutation → killed by → log").
	testStrengthFormNoteRE = regexp.MustCompile(`(?i)^[ \t]+by[ \t]*(?:→|->)`)
	// testStrengthLogFileRE matches a path that ends like a log, never a call
	// such as console.log(x) nor a folder.
	testStrengthLogFileRE = regexp.MustCompile(`(?i)[^\s.]\.(?:log|txt|out)(?:$|[^\pL\pN_(/\\])`)
	// testStrengthReportDirRE matches a path in the report folder of a soho
	// state directory.
	testStrengthReportDirRE = regexp.MustCompile("(?:^|[^\\pL\\pN_])\\.soho[/\\\\](?:[^\\s`]*[/\\\\])?reports[/\\\\][^\\s`]")
	// testStrengthLogIntroRE matches the word log that introduces a path: "Logs:
	// `out/`", "the logs are in ./mut/". The word inside a path introduces none.
	testStrengthLogIntroRE = regexp.MustCompile("(?i)(?:^|[\\s(\\[_])logs?(?:[^`/\\\\.;]{0,80}?(?:[:=]|\\b(?:in|at|is|are|to|under|files?|paths?|folder|dir|directory|em)[ \t])|[ \t])[ \t]*[(\\[]?(?:`([^`]*[/\\\\.][^`]*)`|((?:[.~]{0,2}/|[^\\s`/]+/)[^\\s`]*|[^\\s`]+\\.jsonl?\\b))")
	testStrengthNoLogRE    = regexp.MustCompile(`(?i)\b(?:no|not|without|missing)\b`)
	testStrengthSourceRE   = regexp.MustCompile(`(?i)\.(?:go|[cm]?[jt]sx?|py|rs|rb|sh|java|kt|swift|c|h|cc|cpp|cs|md|ya?ml|toml|css|html?)(?:$|[^\pL\pN_])`)
	// testStrengthLogNoteRE matches a parenthesized word that stands for a log:
	// (`log`), (<log path>).
	testStrengthLogNoteRE = regexp.MustCompile("(?i)\\([ \t]*`?(?:logs?|<[^<>()]*\\blog\\b[^<>()]*>)`?[ \t]*\\)")
)

// testStrengthSection returns the content lines of the level-2 ATX section
// whose normalized title equals title, in report order, and whether the
// section was found. The walk is the shared one the review-reach scan uses
// (fence lines skipped, HTML comment spans masked with reviewReachMask, a
// fence opener inside a comment opening none), so a heading, an item or a
// blank line hidden in fenced code or a comment never counts. The section
// closes on the next heading of level 2 or less; a deeper heading inside is
// structure and its lines still belong to the section, as the files-changed
// reader decides. Blank lines and heading lines never count as content; the
// deeper headings come back apart, because one may name the section's log.
func testStrengthSection(reportText, title string) (out, subheadings []string, found bool) {
	out = []string{}
	inSection := false
	fence := ""
	inComment := false
	for _, raw := range strings.Split(reportText, "\n") {
		var masked string
		if inComment {
			masked, inComment = reviewReachMask(raw, true)
		} else {
			if fence == "" {
				if opened := metricsFenceOpen.FindStringSubmatch(raw); opened != nil {
					fence = opened[1]
					continue
				}
			} else {
				if closed := metricsFenceClose.FindStringSubmatch(raw); closed != nil && closed[1][0] == fence[0] && len(closed[1]) >= len(fence) {
					fence = ""
				}
				continue
			}
			masked, inComment = reviewReachMask(strings.TrimRight(raw, "\r"), false)
		}
		// A blank line and a comment-only line (the shared mask leaves its
		// NUL runs) carry no content.
		if strings.TrimSpace(strings.Trim(masked, "\x00")) == "" {
			continue
		}
		m := testStrengthHeadingRE.FindStringSubmatch(masked)
		if m != nil {
			level := len(m[1])
			if inSection && level <= 2 {
				inSection = false
				continue
			}
			if level == 2 && testStrengthTitle(m[2]) == title {
				inSection, found = true, true
			} else if inSection {
				subheadings = append(subheadings, m[2])
			}
			continue
		}
		if inSection {
			out = append(out, masked)
		}
	}
	return out, subheadings, found
}

// testStrengthHeadingCloseRE matches the CommonMark closing sequence of an
// ATX heading — one or more spaces or tabs and then one or more hashes at
// the end of the title: "## Sweep ###" closes to "Sweep", while "##
// Sweep###" carries its hashes as heading text and never matches.
var testStrengthHeadingCloseRE = regexp.MustCompile(`[ \t]+#+$`)

// testStrengthTitle normalizes an ATX heading title (marks stripped,
// lowercased) after removing the trailing spaces and the spaced closing
// "#" sequence CommonMark allows, so the section match is spelling-robust
// but exact: "Obligation mutants" matches, "Obligation mutants notes" and
// "Obligation mutants###" do not.
func testStrengthTitle(title string) string {
	// A trailing comment masks to NULs (reviewReachMask): not title text.
	title = strings.TrimRight(title, " \t\x00")
	title = testStrengthHeadingCloseRE.ReplaceAllString(title, "")
	title = strings.TrimRight(title, " \t")
	return text.StripMarksNFD(text.JSLower(title))
}

// testStrengthMutants is the reading of one ## Obligation mutants section.
type testStrengthMutants struct {
	items     int      // lines of the item shape
	notKilled int      // items whose result is not killed by a named test
	unnamed   int      // the not-killed items that say killed but name no test
	noLog     int      // killed items without a log path of their own
	behaviors []string // the behaviors of the not-killed items, each once
	// sectionLog is true when a line that is not an item names a log.
	sectionLog bool
}

// testStrengthObligationItems reads the section's items: an optional list
// marker, a behavior, a colon, a mutation and an arrow with a result, on one
// line or wrapped. Lines without the item shape are not items; they are what
// an empty or wrong-form-only section consists of, and one of them may name
// the log of every item, as a subheading may.
func testStrengthObligationItems(section, subheadings []string) testStrengthMutants {
	out := testStrengthMutants{behaviors: []string{}}
	for _, heading := range subheadings {
		out.sectionLog = out.sectionLog || testStrengthNamesLog(heading)
	}
	seen := map[string]bool{}
	for _, line := range testStrengthJoinWrapped(section) {
		item, ok := testStrengthParseItem(line)
		if !ok {
			out.sectionLog = out.sectionLog || testStrengthNamesLog(line)
			continue
		}
		out.items++
		if item.killed && item.named && item.mutated {
			if !item.logged {
				out.noLog++
			}
			continue
		}
		out.notKilled++
		if item.killed && !item.named {
			out.unnamed++
		}
		if !seen[item.behavior] {
			seen[item.behavior] = true
			out.behaviors = append(out.behaviors, item.behavior)
		}
	}
	return out
}

// testStrengthJoinWrapped joins each wrapped item into one line. A line
// without a list marker continues the line before it when it is indented,
// unless both already carry a result of their own; an unindented one does so
// only when it brings the result the open list item still lacks. The work is
// linear in the section: only the pieces are read here, never the joined text.
func testStrengthJoinWrapped(section []string) []string {
	out := []string{}
	pieces := []string{}
	marked, hasResult := false, false
	flush := func() {
		if len(pieces) > 0 {
			out = append(out, strings.Join(pieces, " "))
		}
		pieces, marked, hasResult = nil, false, false
	}
	for _, raw := range section {
		// A comment masks to a run of NULs (reviewReachMask): it is not text
		// of the item, so it never changes the parse.
		line := strings.TrimRight(strings.ReplaceAll(raw, "\x00", " "), " \t\r")
		_, _, lineResult := testStrengthResult(line)
		isMarked := testStrengthMarkerRE.MatchString(line)
		joins := false
		if len(pieces) > 0 && !isMarked && !strings.HasPrefix(strings.TrimSpace(line), "|") {
			item, ok := testStrengthParseItem(line)
			ownItem := ok && item.result
			if line != "" && (line[0] == ' ' || line[0] == '\t') {
				joins = !ownItem || !hasResult
			} else if marked && !ownItem {
				last := strings.ToLower(pieces[len(pieces)-1])
				joins = !hasResult && (lineResult || strings.HasSuffix(last, "→") || strings.HasSuffix(last, "->")) || strings.HasSuffix(last, "killed by")
			}
		}
		if !joins {
			flush()
			marked = isMarked
		}
		pieces = append(pieces, line)
		hasResult = hasResult || lineResult
	}
	flush()
	return out
}

// testStrengthItem is one parsed item.
type testStrengthItem struct {
	behavior string
	mutated  bool // the mutation is not empty
	result   bool // an arrow is followed by a result word
	killed   bool // that word is killed
	named    bool // `by` and a test in backticks follow it (testStrengthNamesTest)
	logged   bool // a log follows it
}

// testStrengthParseItem parses one joined line; ok is false when it has not
// the item shape: no behavior before the colon, or no arrow after it. An
// arrow without a result word still makes an item, of unknown result, but
// only the → of the documented form: a bare -> is too common in plain notes.
// A line without a list marker that only describes the form is no item.
func testStrengthParseItem(line string) (item testStrengthItem, ok bool) {
	rest := strings.TrimSpace(reviewReachListPrefixRE.ReplaceAllString(line, ""))
	behavior, remainder, found := strings.Cut(rest, ":")
	item.behavior = strings.Trim(behavior, " \t|")
	if !found || item.behavior == "" {
		return item, false
	}
	at, word, found := testStrengthResult(remainder)
	if !found {
		return item, strings.Contains(remainder, "→")
	}
	if testStrengthFormNoteRE.MatchString(remainder[word.end:]) && !testStrengthMarkerRE.MatchString(line) {
		return item, false
	}
	item.result = true
	mutation := testStrengthArrowRE.ReplaceAllString(remainder[:at], "")
	item.mutated = strings.Trim(mutation, " \t|`") != ""
	item.killed = strings.EqualFold(word.text, "killed")
	if item.killed {
		tail := strings.TrimLeft(strings.ReplaceAll(remainder[word.end:], "*", ""), "`_")
		item.named = testStrengthNamesTest(tail)
		item.logged = testStrengthNamesLog(tail) || testStrengthLogNoteRE.MatchString(tail)
	}
	return item, true
}

// testStrengthNamesTest reports whether the text after the word killed names
// the killing test: after `by`, a span in backticks that is a name, with any
// words, brackets or parentheses around them. A command, a log and a span
// denied right before it name no test, and the search goes on to the next
// span until the sentence ends.
func testStrengthNamesTest(tail string) bool {
	by, denied, end := false, false, 0
	for _, span := range testStrengthSpanRE.FindAllStringSubmatchIndex(tail, -1) {
		gap := tail[end:span[0]]
		if testStrengthSentenceEndRE.MatchString(gap) {
			return false
		}
		by = by || testStrengthByRE.MatchString(gap)
		// "not by hand but by `T`" denies only what comes before the but.
		near := gap
		if but := testStrengthButRE.FindAllStringIndex(gap, -1); but != nil {
			near = gap[but[len(but)-1][1]:]
		}
		denied = testStrengthDenialRE.MatchString(near) || denied && testStrengthJoinerRE.MatchString(gap)
		if by && !denied && testStrengthIsName(tail[span[2]:span[3]]) {
			return true
		}
		end = span[1]
	}
	return false
}

// testStrengthIsName reports whether a code span can be the name of a test:
// it has a letter or a digit and is neither a command nor a log.
func testStrengthIsName(span string) bool {
	span = strings.TrimSpace(span)
	if testStrengthTestFuncRE.MatchString(span) {
		return true
	}
	return strings.IndexFunc(span, func(r rune) bool { return unicode.IsLetter(r) || unicode.IsDigit(r) }) >= 0 &&
		!testStrengthCommandRE.MatchString(span) && !testStrengthLogWordOnlyRE.MatchString(span) &&
		!testStrengthLogFileRE.MatchString(span) && !testStrengthReportDirRE.MatchString(span)
}

// testStrengthResultWindow bounds the bytes read after one arrow, so a line
// with many arrows stays linear: the marks and the result word fit in it.
const testStrengthResultWindow = 128

// testStrengthWord is a result word and the offset right after it.
type testStrengthWord struct {
	text string
	end  int
}

// testStrengthResult finds the result of a line: the last arrow followed by a
// result word, because the mutation itself may contain arrows. An arrow in a
// code span is quoted text (a mutation, a subtest name), so it decides only
// when no arrow outside one does, as in an item wrapped whole in backticks.
func testStrengthResult(line string) (at int, word testStrengthWord, found bool) {
	quoted := testStrengthCodeSpans(line)
	outside := false
	for _, arrow := range testStrengthArrowRE.FindAllStringIndex(line, -1) {
		for len(quoted) > 0 && quoted[0][1] <= arrow[0] {
			quoted = quoted[1:]
		}
		inside := len(quoted) > 0 && quoted[0][0] < arrow[0]
		if inside && outside {
			continue
		}
		after := line[arrow[1]:]
		m := testStrengthResultRE.FindStringSubmatchIndex(after[:min(len(after), testStrengthResultWindow)])
		if m == nil {
			continue
		}
		at, found, outside = arrow[0], true, !inside
		word = testStrengthWord{line[arrow[1]+m[2] : arrow[1]+m[3]], arrow[1] + m[3]}
	}
	return at, word, found
}

// testStrengthCodeSpans returns the [start, end) offsets of the backtick
// spans of a line, each closed by the next backtick.
func testStrengthCodeSpans(line string) [][2]int {
	spans := [][2]int{}
	open := -1
	for i := 0; i < len(line); i++ {
		if line[i] != '`' {
			continue
		}
		if open < 0 {
			open = i
			continue
		}
		spans = append(spans, [2]int{open, i + 1})
		open = -1
	}
	return spans
}

// testStrengthNamesLog reports whether a text names a log: a path that ends
// like a log or is in the report folder, or the word log introducing a path
// that is not a source file, without a negation.
func testStrengthNamesLog(line string) bool {
	if testStrengthLogFileRE.MatchString(line) || testStrengthReportDirRE.MatchString(line) {
		return true
	}
	if testStrengthNoLogRE.MatchString(line) {
		return false
	}
	for _, m := range testStrengthLogIntroRE.FindAllStringSubmatch(line, -1) {
		if !testStrengthSourceRE.MatchString(m[1] + m[2]) {
			return true
		}
	}
	return false
}

// testStrengthBehaviorBound is the excerpt bound one named behavior keeps:
// at most 120 runes, the 120th becoming an ellipsis, the bound the
// unmarked-layer example keeps.
const testStrengthBehaviorBound = 120

// testStrengthBehaviorPreview is the warning form of the behavior list: at
// most three distinct behaviors in report order, each escaped and bounded, with
// an ellipsis when more were withheld.
func testStrengthBehaviorPreview(behaviors []string) string {
	shown := behaviors
	if len(shown) > 3 {
		shown = shown[:3]
	}
	parts := make([]string, len(shown))
	for i, behavior := range shown {
		parts[i] = testStrengthBehaviorBoundText(behavior)
	}
	out := strings.Join(parts, ", ")
	if len(behaviors) > 3 {
		out += ", …"
	}
	return out
}

// testStrengthBehaviorBoundText makes one behavior printable and bounded:
// every control and separator rune becomes its \u escape (hostile report
// text cannot inject a line break, a separator or a direction flip into the
// warning), runs of spaces collapse and the escaped text is cut at
// testStrengthBehaviorBound runes with an ellipsis.
func testStrengthBehaviorBoundText(behavior string) string {
	var b strings.Builder
	b.Grow(len(behavior))
	lastSpace := false
	for _, r := range behavior {
		if testStrengthEscapes(r) {
			fmt.Fprintf(&b, `\u%04x`, r)
			lastSpace = false
			continue
		}
		if r == ' ' {
			if lastSpace {
				continue
			}
			lastSpace = true
		} else {
			lastSpace = false
		}
		b.WriteRune(r)
	}
	out := strings.Trim(b.String(), " ")
	runes := []rune(out)
	if len(runes) > testStrengthBehaviorBound {
		out = string(runes[:testStrengthBehaviorBound]) + "…"
	}
	return out
}

// testStrengthEscapes reports whether a behavior rune must not reach the
// warning raw: the C0 controls and DEL, the C1 controls (U+0085 included),
// the line and paragraph separators U+2028 and U+2029, and the bidi controls
// (U+061C, U+200E, U+200F, U+202A–U+202E and U+2066–U+2069).
func testStrengthEscapes(r rune) bool {
	switch {
	case r < 0x20 || r == 0x7f:
		return true
	case r >= 0x80 && r <= 0x9f:
		return true
	case r == 0x061c || r == 0x200e || r == 0x200f || r == 0x2028 || r == 0x2029:
		return true
	case r >= 0x202a && r <= 0x202e:
		return true
	case r >= 0x2066 && r <= 0x2069:
		return true
	}
	return false
}

// briefHasReviewLine reports whether the composed brief body carries a
// Review: line at column 0 outside fenced code — the condition stage 1's
// sweep rule and this check read, with the same fence walk as the review
// reading: the value's shape never matters, its presence does.
func briefHasReviewLine(body string) bool {
	fence := ""
	for _, raw := range strings.Split(body, "\n") {
		if fence != "" {
			if closed := metricsFenceClose.FindStringSubmatch(raw); closed != nil && closed[1][0] == fence[0] && len(closed[1]) >= len(fence) {
				fence = ""
			}
			continue
		}
		if opened := metricsFenceOpen.FindStringSubmatch(raw); opened != nil {
			fence = opened[1]
			continue
		}
		if strings.HasPrefix(raw, "Review:") {
			return true
		}
	}
	return false
}
