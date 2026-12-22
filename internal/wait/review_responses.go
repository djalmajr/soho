package wait

// Review-response coverage of settled correction reports.
//
// checkReviewResponses matches the report's ## Review responses section
// against the review the composed brief names with a Review: line, and
// publishes the counts on the done line. A fixed answer of a known finding
// also needs complete ## Class variant evidence for the variants the settled
// report's accepted dispatch recorded (SOH-534): an uncovered answer leaves
// fixed and is listed in fixed_without_variant_evidence. It warns — once per
// report, never changing the wait result — about findings without a
// response, answers to numbers the review does not have, lines without the
// exact form, review findings without a valid number, and fixed answers
// without complete variant evidence. The wait never executes anything from
// the project.

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/jsonjs"
	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/reportscan"
	"github.com/djalmajr/soho/internal/text"
)

// reviewResponsesLimit is the review inspection cap: 4 MiB.
const reviewResponsesLimit = 4 << 20

// checkReviewResponses is the done case's review-response coverage: when
// the composed brief names a review with a Review: line and the role is an
// edit role, the report's answers go to the line and the warnings fire at
// most once per report, through the review-responses-warned wait file. A
// brief without the line changes nothing, and an unreadable report stays
// exactly as today.
func checkReviewResponses(sd, agent, report, reportText string, line *jsonjs.Object, role string, env platform.Env, cwd string) {
	if reportText == "" {
		return // an unreadable report stays exactly as today
	}
	// Only the composed brief's Review: line decides, and only an edit role
	// answers: a read role or an unreadable role is no role.
	briefBody := composedBriefBody(sd, report)
	declared := declaredBriefReview(briefBody)
	if declared == "" || !core.RoleIsEditReadOnly(role, env, cwd) {
		return
	}
	data, err := core.ReadScratchReportLimited(declared, reviewResponsesLimit)
	if err != nil {
		warnReviewResponses(sd, agent, report, []reviewWarning{UnreadableReviewWarning(agent, text.SanitizeCause(declared))})
		return
	}
	reviewText := platform.DecodeText(data)
	reviewHeader := reportscan.ReviewHeader(reviewText)
	if reviewHeader == nil {
		warnReviewResponses(sd, agent, report, []reviewWarning{NoReviewHeaderWarning(agent)})
		return
	}
	marks := reportscan.FindingMarks(reviewText, reviewHeader)
	reviewNumbers := marks.Numbers
	responses := reportscan.ReviewResponses(reportText)
	fixed, declined := responses.Fixed, responses.Declined
	missing := reviewNumbersMissing(reviewNumbers, fixed, declined)
	unknown := reviewNumbersUnknown(reviewNumbers, fixed, declined)
	// SOH-711: a correction brief that names finding IDs scopes this
	// check to them — another worker's findings are not missing here,
	// and an answer to an unnamed ID is not unknown.
	scope := briefFindingScope(briefBody)
	if len(scope) > 0 {
		missing = reviewNumbersScopedMissing(scope, reviewNumbers, fixed, declined)
		unknown = reviewNumbersScopedUnknown(scope, reviewNumbers, fixed, declined)
	}
	unnumbered := int(reviewHeader.Findings) - len(reviewNumbers)
	if unnumbered < 0 {
		unnumbered = 0
	}
	// SOH-534: a fixed answer of a known finding stands only when the report
	// cites every variant the accepted dispatch recorded. missing and unknown
	// keep their meaning (no answer, an answer to a number the review does not
	// have): they are computed from the parsed answers before withholding.
	kept, withheld := reviewVariantWithholdings(reportText, fixed, reviewNumbers, classVariantExpectedIDs(sd, report, role))
	review := jsonjs.O(
		"fixed", reviewNumberArray(kept),
		"declined", reviewNumberArray(declined),
		"missing", reviewNumberArray(missing),
		"unknown", reviewNumberArray(unknown),
		"unmarked", responses.Unmarked,
		"unnumbered", unnumbered,
	)
	if len(scope) > 0 {
		review.Set("scope", reviewNumberArray(scope))
	}
	if len(withheld) > 0 {
		review.Set("fixed_without_variant_evidence", variantWithheldEntries(withheld))
	}
	line.Set("review_responses", review)
	warnings := ReviewResponseWarnings(agent, responses, missing, unknown, unnumbered)
	if len(withheld) > 0 {
		warnings = append(warnings, VariantEvidenceWarning(agent, withheld))
	}
	warnReviewResponses(sd, agent, report, warnings)
}

// reviewWarning is one kind of warning: the key the marker remembers, so a kind
// that has not gone out yet is never silenced by another that has. The shared
// builder returns the same key/message pair as ReportWarning.
type reviewWarning = ReportWarning

// warnReviewResponses sends each kind of warning at most once per report,
// through the review-responses-warned wait file: the report path, quoted so a
// line break cannot split it, on the first line and the kinds already sent below
// it. A marker that cannot persist only
// lets the warning repeat on the next poll, never aborting the settlement.
func warnReviewResponses(sd, agent, report string, warnings []reviewWarning) {
	if len(warnings) == 0 {
		return
	}
	sent := []string{}
	prev, _ := readWaitFile(sd, agent, "review-responses-warned")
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
	_ = os.WriteFile(filepath.Join(sd, "wait", agent+".review-responses-warned"), []byte(key+"\n"+strings.Join(sent, "\n")+"\n"), 0o666)
}

// declaredBriefReview returns the absolute path of the first Review: line in
// the composed brief body, outside fenced code blocks, read exactly the way
// dispatch.DeclaredReview reads it (the wait cannot import dispatch: that
// package imports wait): the path between backticks when the value is
// quoted (an unclosed quote has no review), else the first field. A
// relative or malformed path has no review, and the first declaration
// decides.
func declaredBriefReview(body string) string {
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
		if !strings.HasPrefix(raw, "Review:") {
			continue
		}
		value := strings.TrimSpace(strings.TrimPrefix(raw, "Review:"))
		if value == "" {
			return ""
		}
		if rest, quoted := strings.CutPrefix(value, "`"); quoted {
			tree, _, closed := strings.Cut(rest, "`")
			if !closed || !DeclaredPathAbs(tree) {
				return ""
			}
			return tree
		}
		if fields := strings.Fields(value); len(fields) > 0 {
			if DeclaredPathAbs(fields[0]) {
				return fields[0]
			}
		}
		return ""
	}
	return ""
}

// reviewNumbersMissing lists the review's valid numbers the report never
// answered, in review report order.
func reviewNumbersMissing(reviewNumbers, fixed, declined []int) []int {
	answered := map[int]bool{}
	for _, n := range append(append([]int{}, fixed...), declined...) {
		answered[n] = true
	}
	out := []int{}
	for _, n := range reviewNumbers {
		if !answered[n] {
			out = append(out, n)
		}
	}
	return out
}

// reviewNumbersUnknown lists the answered numbers the review does not have,
// in answer order (fixed first, then declined): a number appears in at most
// one list, so the order is the section's.
func reviewNumbersUnknown(reviewNumbers, fixed, declined []int) []int {
	review := map[int]bool{}
	for _, n := range reviewNumbers {
		review[n] = true
	}
	out := []int{}
	for _, n := range append(append([]int{}, fixed...), declined...) {
		if !review[n] {
			out = append(out, n)
		}
	}
	return out
}

// reviewNumberArray is the JSON array form of a finding-number list.
func reviewNumberArray(numbers []int) []any {
	out := make([]any, len(numbers))
	for i, n := range numbers {
		out[i] = n
	}
	return out
}

// formatFindingNumbers is the warning form of a finding-number list: F1, F3.
func formatFindingNumbers(numbers []int) string {
	parts := make([]string, len(numbers))
	for i, n := range numbers {
		parts[i] = fmt.Sprintf("F%d", n)
	}
	return strings.Join(parts, ", ")
}

// briefFindingRE matches a finding ID as reportscan.FindingMarks reads
// its number: F<n> with n at least 1, as a word of its own. A class
// variant F<n>.<m> is not the finding ID F<n> here.
var briefFindingRE = regexp.MustCompile(`\bF([0-9]+)`)

// briefFindingScope lists the finding IDs the composed brief body names
// outside fenced code, ascending and deduplicated; empty when it names
// none (the check then keeps its whole-review behavior).
func briefFindingScope(body string) []int {
	seen := map[int]bool{}
	out := []int{}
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
		for _, loc := range briefFindingRE.FindAllStringSubmatchIndex(raw, -1) {
			if end := loc[1]; end+1 < len(raw) && raw[end] == '.' && raw[end+1] >= '0' && raw[end+1] <= '9' {
				continue
			}
			n, err := strconv.Atoi(raw[loc[2]:loc[3]])
			if err != nil || n < 1 || seen[n] {
				continue
			}
			seen[n] = true
			out = append(out, n)
		}
	}
	slices.Sort(out)
	return out
}

// reviewNumbersScopedMissing lists the in-scope review numbers the
// report never answered, in review report order.
func reviewNumbersScopedMissing(scope, reviewNumbers, fixed, declined []int) []int {
	inScope := map[int]bool{}
	for _, n := range scope {
		inScope[n] = true
	}
	answered := map[int]bool{}
	for _, n := range append(append([]int{}, fixed...), declined...) {
		answered[n] = true
	}
	out := []int{}
	for _, n := range reviewNumbers {
		if inScope[n] && !answered[n] {
			out = append(out, n)
		}
	}
	return out
}

// reviewNumbersScopedUnknown lists the answered in-scope numbers the
// review does not have, in answer order. An answer to an unnamed ID is
// never unknown under a scoped brief.
func reviewNumbersScopedUnknown(scope, reviewNumbers, fixed, declined []int) []int {
	review := map[int]bool{}
	for _, n := range reviewNumbers {
		review[n] = true
	}
	inScope := map[int]bool{}
	for _, n := range scope {
		inScope[n] = true
	}
	out := []int{}
	for _, n := range append(append([]int{}, fixed...), declined...) {
		if inScope[n] && !review[n] {
			out = append(out, n)
		}
	}
	return out
}
