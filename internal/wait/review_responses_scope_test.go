package wait

import (
	"path/filepath"
	"strings"
	"testing"
)

// A correction brief that names finding IDs scopes the review-responses
// check to those IDs (SOH-711): findings another worker answers are no
// longer missing for this one, and the scope is published on the line.

func scopedReviewBrief(reviewPath, note string) string {
	return reviewBrief(reviewPath) + "\nCorrection slice: answer F1 and F3 from the review.\n" + note
}

func TestWaitReviewResponsesScopeAnswersNamedOnly(t *testing.T) { // E5
	dir := t.TempDir()
	reviewPath := filepath.Join(dir, "review.md")
	writeReviewFile(t, reviewPath, markedReview(4))
	f := newMetricsFixture(t, "off", metricsImplementerRoster, responsesReport("- F1: fixed\n- F3: fixed\n"), scopedReviewBrief(reviewPath, ""), "")
	out, errText, rc := f.run(t)
	if rc != 0 {
		t.Fatalf("rc=%d out=%q err=%q", rc, out, errText)
	}
	want := `"review_responses":{"fixed":[1,3],"declined":[],"missing":[],"unknown":[],"unmarked":0,"unnumbered":0,"scope":[1,3]}`
	if !strings.Contains(out, want) {
		t.Fatalf("review_responses missing or wrong: %q", out)
	}
	if hasReviewWarning(errText) {
		t.Fatalf("scoped all-answered report warned: %q", errText)
	}
}

func TestWaitReviewResponsesScopeUnnamedAnswerNotUnknown(t *testing.T) { // E5, decision 2
	dir := t.TempDir()
	reviewPath := filepath.Join(dir, "review.md")
	writeReviewFile(t, reviewPath, markedReview(4))
	f := newMetricsFixture(t, "off", metricsImplementerRoster, responsesReport("- F1: fixed\n- F3: fixed\n- F9: fixed\n"), scopedReviewBrief(reviewPath, ""), "")
	out, errText, rc := f.run(t)
	if rc != 0 {
		t.Fatalf("rc=%d out=%q err=%q", rc, out, errText)
	}
	want := `"review_responses":{"fixed":[1,3,9],"declined":[],"missing":[],"unknown":[],"unmarked":0,"unnumbered":0,"scope":[1,3]}`
	if !strings.Contains(out, want) {
		t.Fatalf("review_responses missing or wrong: %q", out)
	}
	if strings.Contains(errText, "the review does not have") {
		t.Fatalf("unnamed answer warned as unknown: %q", errText)
	}
}

func TestWaitReviewResponsesScopeMissingNamedOnly(t *testing.T) { // E6
	dir := t.TempDir()
	reviewPath := filepath.Join(dir, "review.md")
	writeReviewFile(t, reviewPath, markedReview(4))
	f := newMetricsFixture(t, "off", metricsImplementerRoster, responsesReport("- F1: fixed\n"), scopedReviewBrief(reviewPath, ""), "")
	out, errText, rc := f.run(t)
	if rc != 0 {
		t.Fatalf("rc=%d out=%q err=%q", rc, out, errText)
	}
	want := `"review_responses":{"fixed":[1],"declined":[],"missing":[3],"unknown":[],"unmarked":0,"unnumbered":0,"scope":[1,3]}`
	if !strings.Contains(out, want) {
		t.Fatalf("review_responses missing or wrong: %q", out)
	}
	if !strings.Contains(errText, "report of 'worker' leaves 1 finding(s) of the review without a response (F3)") {
		t.Fatalf("missing warning does not name only F3: %q", errText)
	}
}

func TestWaitReviewResponsesScopeAbsentWithoutIDs(t *testing.T) { // E7 control
	dir := t.TempDir()
	reviewPath := filepath.Join(dir, "review.md")
	writeReviewFile(t, reviewPath, markedReview(4))
	f := newMetricsFixture(t, "off", metricsImplementerRoster, responsesReport("- F1: fixed\n"), reviewBrief(reviewPath), "")
	out, errText, rc := f.run(t)
	if rc != 0 {
		t.Fatalf("rc=%d out=%q err=%q", rc, out, errText)
	}
	want := `"review_responses":{"fixed":[1],"declined":[],"missing":[2,3,4],"unknown":[],"unmarked":0,"unnumbered":0}`
	if !strings.Contains(out, want) {
		t.Fatalf("review_responses missing or wrong: %q", out)
	}
	if strings.Contains(out, `"scope"`) {
		t.Fatalf("unscoped brief published a scope: %q", out)
	}
	if !strings.Contains(errText, "without a response (F2, F3, F4)") {
		t.Fatalf("missing warning changed: %q", errText)
	}
}

func TestWaitReviewResponsesScopeIgnoresFencedIDs(t *testing.T) {
	dir := t.TempDir()
	reviewPath := filepath.Join(dir, "review.md")
	writeReviewFile(t, reviewPath, markedReview(4))
	note := "```\nF2 and F4 belong to the other slice\n```\n"
	f := newMetricsFixture(t, "off", metricsImplementerRoster, responsesReport("- F1: fixed\n- F3: fixed\n"), scopedReviewBrief(reviewPath, note), "")
	out, errText, rc := f.run(t)
	if rc != 0 {
		t.Fatalf("rc=%d out=%q err=%q", rc, out, errText)
	}
	if !strings.Contains(out, `"scope":[1,3]`) {
		t.Fatalf("fenced IDs widened the scope: %q", out)
	}
}

func TestWaitReviewResponsesScopeIgnoresClassVariantLine(t *testing.T) { // E4/F3
	dir := t.TempDir()
	reviewPath := filepath.Join(dir, "review.md")
	writeReviewFile(t, reviewPath, markedReview(4))
	// The shipped implementer role puts a class-variant evidence line
	// `- F2.1: \`TestX/case\`` into every composed brief; it names no
	// plain finding ID, so the check stays whole-review.
	brief := reviewBrief(reviewPath) + "\nCorrection: fix every finding.\n- F2.1: `TestX/case`\n"
	f := newMetricsFixture(t, "off", metricsImplementerRoster, responsesReport("- F1: fixed\n"), brief, "")
	out, errText, rc := f.run(t)
	if rc != 0 {
		t.Fatalf("rc=%d out=%q err=%q", rc, out, errText)
	}
	want := `"review_responses":{"fixed":[1],"declined":[],"missing":[2,3,4],"unknown":[],"unmarked":0,"unnumbered":0}`
	if !strings.Contains(out, want) {
		t.Fatalf("review_responses missing or wrong: %q", out)
	}
	if strings.Contains(out, `"scope"`) {
		t.Fatalf("class-variant line scoped the check: %q", out)
	}
}
