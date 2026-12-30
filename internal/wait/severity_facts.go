package wait

// Severity-facts advisory of settled review reports (SOH-922).
//
// A reviewer states, on a `Facts:` line inside each finding, how the defect
// is reached, what it costs and whether it is new. checkSeverityFacts
// publishes the `severity_facts` field on the done line when at least one
// finding carries a Facts: line, and warns — once per report, through the
// severity-facts-warned wait file — when a declared level differs from the
// level the facts give, a finding is to be confirmed, a Facts: line is
// malformed, a P0–P2 finding has no Facts: line, or a Follow-ups or Ruled
// out item is to be confirmed. The derivation is reportscan's, the
// missing-test rule reads only the reviewed tree's VALIDATION.md through
// the project's validation reader, and the check never changes status,
// exit code, verdict or counts. review_reach=off silences the warning too;
// the field stays.

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/djalmajr/soho/internal/gittree"
	"github.com/djalmajr/soho/internal/jsonjs"
	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/reportscan"
	"github.com/djalmajr/soho/internal/text"
	"github.com/djalmajr/soho/internal/validation"
)

// severityFactsShown is how many named findings or items one warning names;
// the rest are counted.
const severityFactsShown = 5

// checkSeverityFacts is the done case's severity-facts coverage, called
// from checkFindingMarks after checkReviewReach: the field goes to the line
// when a finding carries a Facts: line, and the warning fires at most once
// per report.
func checkSeverityFacts(sd, agent, report, text string, header *reportscan.ReviewHeaderResult, line *jsonjs.Object, cwd string, env platform.Env) {
	if text == "" || header == nil {
		return
	}
	res := reportscan.SeverityFactsFor(text, severityFactsHasCommandLayer(sd, report))
	if res.Checked > 0 {
		line.Set("severity_facts", severityFactsField(res))
	}
	if reviewReachSilenced(sd, report, cwd, env) {
		return
	}
	warning := severityFactsWarning(agent, res)
	if warning == "" {
		return
	}
	prev, _ := readWaitFile(sd, agent, "severity-facts-warned")
	if prev == report {
		return
	}
	sendWarning(warning)
	// The warning already went out; a marker that cannot persist only lets
	// it repeat on the next poll, never aborting the settlement.
	_ = os.WriteFile(filepath.Join(sd, "wait", agent+".severity-facts-warned"), []byte(report+"\n"), 0o666)
}

// severityFactsField builds the `severity_facts` JSON object: checked, the
// differing findings, the numbers to confirm, the malformed and missing
// numbers, and the count of Follow-ups or Ruled out items to be confirmed.
func severityFactsField(res reportscan.SeverityFactsResult) *jsonjs.Object {
	differs := make([]any, 0, len(res.Differs))
	for _, d := range res.Differs {
		differs = append(differs, jsonjs.O("finding", d.Finding, "declared", d.Declared, "derived", d.Derived, "why", d.Why))
	}
	return jsonjs.O(
		"checked", res.Checked,
		"differs", differs,
		"to_confirm", severityInts(res.ToConfirm),
		"malformed", severityInts(res.Malformed),
		"missing", severityInts(res.Missing),
		"to_confirm_outside", len(res.ToConfirmOutside),
	)
}

func severityInts(numbers []int) []any {
	out := make([]any, 0, len(numbers))
	for _, n := range numbers {
		out = append(out, n)
	}
	return out
}

// severityFactsWarning builds the one advisory warning, or "" when there is
// nothing to say. A report with no Facts: line at all names only the count
// of its P0–P2 findings without one.
func severityFactsWarning(agent string, res reportscan.SeverityFactsResult) string {
	if !res.AnyFacts {
		if len(res.Missing) == 0 {
			return ""
		}
		names := make([]string, 0, min(len(res.Missing), severityFactsShown))
		for _, n := range res.Missing[:min(len(res.Missing), severityFactsShown)] {
			names = append(names, "F"+strconv.Itoa(n))
		}
		more := ""
		if rest := len(res.Missing) - len(names); rest > 0 {
			more = fmt.Sprintf(" and %d more", rest)
		}
		return fmt.Sprintf("review of '%s' has %d P0-P2 finding(s) without a 'Facts:' line (%s%s)", agent, len(res.Missing), strings.Join(names, ", "), more)
	}
	segments := make([]string, 0, len(res.Differs)+len(res.ToConfirm)+len(res.Malformed)+len(res.Missing)+len(res.ToConfirmOutside))
	differed := make(map[int]bool, len(res.Differs))
	for _, d := range res.Differs {
		differed[d.Finding] = true
		segments = append(segments, fmt.Sprintf("F%d says %s and its facts give %s (%s)", d.Finding, d.Declared, d.Derived, d.Why))
	}
	for _, n := range res.ToConfirm {
		if !differed[n] {
			segments = append(segments, fmt.Sprintf("F%d is to be confirmed (reach=unknown)", n))
		}
	}
	for _, n := range res.Malformed {
		segments = append(segments, fmt.Sprintf("F%d has a malformed 'Facts:' line", n))
	}
	for _, n := range res.Missing {
		segments = append(segments, fmt.Sprintf("F%d has no Facts line", n))
	}
	for _, item := range res.ToConfirmOutside {
		segment := fmt.Sprintf("an item of %s is to be confirmed (reach=unknown, impact=%s)", item.Section, item.Facts.Impact)
		if first := severityOutsideFirstWords(item.First); first != "" {
			segment += ": " + first
		}
		segments = append(segments, segment)
	}
	for _, item := range res.MalformedOutside {
		segment := fmt.Sprintf("an item of %s has a malformed 'Facts:' line", item.Section)
		if first := severityOutsideFirstWords(item.First); first != "" {
			segment += ": " + first
		}
		segments = append(segments, segment)
	}
	if len(segments) == 0 {
		return ""
	}
	shown := segments
	more := ""
	if len(segments) > severityFactsShown {
		shown = segments[:severityFactsShown]
		more = fmt.Sprintf("; and %d more", len(segments)-severityFactsShown)
	}
	return fmt.Sprintf("review of '%s': %s%s", agent, strings.Join(shown, "; "), more)
}

// severityOutsideFirstWords cleans a Follow-ups or Ruled out item's opening
// line for the warning with the function the other warnings use and cuts it
// to its first eight words: report text never reaches the terminal raw.
func severityOutsideFirstWords(first string) string {
	words := strings.Fields(text.SanitizeCause(first))
	if len(words) > 8 {
		words = words[:8]
	}
	return strings.Join(words, " ")
}

// severityFactsHasCommandLayer reports whether the reviewed tree's
// VALIDATION.md declares a test layer with a command (directly, or through
// a `covered:` chain). Nothing else is opened; a missing, unreadable or
// oversized file reads as no command layer.
func severityFactsHasCommandLayer(sd, report string) bool {
	root := gittree.GitTree(sd, report)
	if root == "" {
		return false
	}
	file, err := platform.OpenRegularFile(filepath.Join(root, "VALIDATION.md"))
	if err != nil {
		return false
	}
	defer file.Close()
	raw, err := io.ReadAll(io.LimitReader(file, 1<<20+1))
	if err != nil || len(raw) > 1<<20 {
		return false
	}
	return severityDocHasCommand(validation.Parse(platform.DecodeText(raw)))
}

func severityDocHasCommand(doc validation.Document) bool {
	byName := make(map[string]validation.Layer, len(doc.Layers))
	for _, layer := range doc.Layers {
		byName[layer.Name] = layer
	}
	for _, layer := range doc.Layers {
		if severityLayerHasCommand(layer, byName) {
			return true
		}
	}
	return false
}

// severityLayerHasCommand follows a command layer directly, or a covered
// chain to its command layer, refusing cycles and placeholder commands.
func severityLayerHasCommand(layer validation.Layer, byName map[string]validation.Layer) bool {
	seen := map[string]bool{layer.Name: true}
	current := layer
	for {
		switch current.Kind {
		case "command":
			return !validation.IsPlaceholder(current.Value)
		case "covered":
			target, ok := byName[current.Value]
			if !ok || seen[target.Name] {
				return false
			}
			seen[target.Name] = true
			current = target
		default:
			return false
		}
	}
}
