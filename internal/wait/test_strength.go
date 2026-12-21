package wait

// Test-strength coverage of settled reports (SOH-835 stage 2).
//
// checkTestStrength warns, once per report and per warning kind, when a
// settled implementer, critical-implementer or tester report answers its
// brief's test-strength rules without the evidence they promise: no killed
// obligation mutant under ## Obligation mutants, an obligation mutant whose
// result is not killed, or a correction brief (a Review: line outside fenced
// code) answered without a ## Sweep section. The role is the resolved role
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

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/text"
)

// Warning kinds of the three test-strength settle warnings (SOH-835 stage
// 2). All three are warnings only: none carries a status or an exit change.
// The keys are distinct from every other settle warning kind, and the
// marker file below is distinct from every other settle marker, so no
// warning of another kind ever silences one and none silences another.
const (
	WarningTestStrengthMutants   = "test-strength-mutants"
	WarningTestStrengthNotKilled = "test-strength-not-killed"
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

// TestStrengthWarnings builds the warnings of one settled report: at most
// one obligation-mutant warning and at most one sweep warning. The mutants
// warning is the missing-section warning when the section is absent or
// carries no item of the item shape (an empty section, wrong-form lines
// only), and the not-killed warning naming the count and the behaviors when
// the section has items whose result is not killed — a result other than
// killed, or killed without the documented `by `<test>` (<log>)` tail,
// which proves nothing. The sweep warning stands when the brief names a
// Review: line outside fenced code and the report has no ## Sweep section
// or an empty one.
func TestStrengthWarnings(agent, reportText, briefBody string) []ReportWarning {
	out := []ReportWarning{}
	section, found := testStrengthSection(reportText, "obligation mutants")
	items, notKilled, behaviors := testStrengthObligationItems(section)
	switch {
	case !found || items == 0:
		out = append(out, ReportWarning{WarningTestStrengthMutants, fmt.Sprintf("report of '%s' has no killed obligation mutant under '## Obligation mutants': list each behavior's suppression mutant and the test that killed it", agent)})
	case notKilled > 0:
		// The count is items, not unique behavior names: two surviving items
		// for one behavior are two mutants, while the preview may list each
		// behavior once.
		out = append(out, ReportWarning{WarningTestStrengthNotKilled, fmt.Sprintf("report of '%s' has %d obligation mutant(s) not killed under '## Obligation mutants' (%s): each behavior's suppression mutant must be killed by a named test", agent, notKilled, testStrengthBehaviorPreview(behaviors))})
	}
	if briefHasReviewLine(briefBody) {
		sweep, sweepFound := testStrengthSection(reportText, "sweep")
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

// testStrengthKilledTailRE matches the documented tail of a killed item:
// `by `<test>` (<log>)` — the killing test in backticks and the log path
// in parentheses, the form the stage 1 prompt documents. An item whose
// result is killed but whose tail is missing or malformed proves nothing.
var testStrengthKilledTailRE = regexp.MustCompile("^by[ \t]+`[^`]+`[ \t]*\\([^)]+\\)$")

// testStrengthSection returns the content lines of the level-2 ATX section
// whose normalized title equals title, in report order, and whether the
// section was found. The walk is the shared one the review-reach scan uses
// (fence lines skipped, HTML comment spans masked with reviewReachMask, a
// fence opener inside a comment opening none), so a heading, an item or a
// blank line hidden in fenced code or a comment never counts. The section
// closes on the next heading of level 2 or less; a deeper heading inside is
// structure and its lines still belong to the section, as the files-changed
// reader decides. Blank lines and heading lines never count as content.
func testStrengthSection(reportText, title string) ([]string, bool) {
	out := []string{}
	found := false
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
			}
			continue
		}
		if inSection {
			out = append(out, masked)
		}
	}
	return out, found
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

// testStrengthObligationItems reads the section's item lines: the count of
// the items of the item shape (an optional list marker, a behavior, a colon,
// a mutation and the → arrow with a result), the count of the items whose
// result is not killed — an empty mutation, a result other than killed, or
// killed without the documented tail — and the behaviors of those items,
// each named once, in report order. Lines without the item shape are not
// items; they are what an empty or wrong-form-only section consists of.
func testStrengthObligationItems(section []string) (items, notKilled int, behaviors []string) {
	behaviors = []string{}
	seen := map[string]bool{}
	for _, line := range section {
		rest := strings.TrimSpace(reviewReachListPrefixRE.ReplaceAllString(line, ""))
		// A trailing HTML comment masks to a run of NULs (reviewReachMask):
		// the runs are the comment, not the item, and never change the parse.
		rest = strings.TrimRight(rest, "\x00")
		if rest == "" {
			continue
		}
		behavior, remainder, ok := strings.Cut(rest, ":")
		if !ok {
			continue
		}
		behavior = strings.TrimSpace(behavior)
		if behavior == "" {
			continue
		}
		arrow := strings.Index(remainder, "→")
		if arrow < 0 {
			continue
		}
		items++
		// The mutation text between the colon and the arrow: an item with no
		// mutation proves nothing, so its result never counts as killed.
		// A comment inside the mutation masks to NULs: it is not mutation
		// text, so a comment-only mutation is empty.
		mutation := strings.TrimSpace(strings.ReplaceAll(remainder[:arrow], "\x00", " "))
		after := strings.TrimSpace(remainder[arrow+len("→"):])
		word, tail, _ := strings.Cut(after, " ")
		if mutation != "" && strings.EqualFold(word, "killed") && testStrengthKilledTailRE.MatchString(testStrengthTailText(tail)) {
			continue
		}
		notKilled++
		if !seen[behavior] {
			seen[behavior] = true
			behaviors = append(behaviors, behavior)
		}
	}
	return items, notKilled, behaviors
}

// testStrengthTailText cleans the tail for the killed-tail match: trailing
// comment NULs and the stray backticks the stage 1 prompt's own outer-
// backtick example leaves after the log parenthesis are artifacts of the
// writing, never of the proof.
func testStrengthTailText(tail string) string {
	return strings.TrimRight(strings.TrimSpace(tail), " `\x00\t")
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
