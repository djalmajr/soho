package wait

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// SOH-618: a Previous: line carries the worker's own earlier report as
// context for a retry. Settle never treats it as a review: no
// ## Review responses counting and no 'no review header' warning.
// Review: keeps its contract unchanged.

func previousBrief(previousPath string) string {
	return metricsBriefBackend + "\nPrevious: " + previousPath + "\n"
}

func TestSoh618PreviousNoReviewWarningAtSettle(t *testing.T) {
	plainReport := "# Report\n\n## Items\n| item | state |\n| --- | --- |\n| slice a | [done] |\n"
	t.Run("a Previous: naming a validation report without a review header warns nothing", func(t *testing.T) {
		dir := t.TempDir()
		previous := filepath.Join(dir, "previous-report.md")
		writeReviewFile(t, previous, "# Report\n\n| item | state |\n| --- | --- |\n| slice a | [partial] |\n")
		f := newMetricsFixture(t, "off", metricsImplementerRoster, plainReport, previousBrief(previous), "")
		out, errText, rc := f.run(t)
		if rc != 0 {
			t.Fatalf("rc=%d out=%q err=%q", rc, out, errText)
		}
		if hasReviewWarning(errText) {
			t.Fatalf("a Previous: brief warned as a review: %q", errText)
		}
		if strings.Contains(out, "review_responses") {
			t.Fatalf("a Previous: brief published review_responses: %q", out)
		}
	})
	t.Run("a Previous: naming a missing file warns nothing at settle", func(t *testing.T) {
		absent := filepath.Join(t.TempDir(), "absent.md")
		f := newMetricsFixture(t, "off", metricsImplementerRoster, plainReport, previousBrief(absent), "")
		out, errText, rc := f.run(t)
		if rc != 0 {
			t.Fatalf("rc=%d out=%q err=%q", rc, out, errText)
		}
		if hasReviewWarning(errText) || strings.Contains(out, "review_responses") {
			t.Fatalf("a missing Previous: file warned or counted: out=%q err=%q", out, errText)
		}
	})
	t.Run("a fenced Previous: line is not a declaration", func(t *testing.T) {
		dir := t.TempDir()
		previous := filepath.Join(dir, "previous-report.md")
		writeReviewFile(t, previous, "# Report\n")
		brief := metricsBriefBackend + "\n```\nPrevious: " + previous + "\n```\n"
		f := newMetricsFixture(t, "off", metricsImplementerRoster, plainReport, brief, "")
		out, errText, rc := f.run(t)
		if rc != 0 || hasReviewWarning(errText) || strings.Contains(out, "review_responses") {
			t.Fatalf("rc=%d out=%q err=%q, want a quiet settle", rc, out, errText)
		}
	})
}

// E2 boundary: with both lines, Review: still counts and warns exactly
// as before; Previous: adds nothing.
func TestSoh618PreviousAndReviewBoth(t *testing.T) {
	plainReport := "# Report\n\n## Items\n| item | state |\n| --- | --- |\n| slice a | [done] |\n"
	dir := t.TempDir()
	previous := filepath.Join(dir, "previous-report.md")
	writeReviewFile(t, previous, "# Report\n\n[partial] earlier validation\n")
	reviewPath := filepath.Join(dir, "review.md")
	writeReviewFile(t, reviewPath, markedReview(2))
	brief := metricsBriefBackend + "\nPrevious: " + previous + "\nReview: " + reviewPath + "\n"
	f := newMetricsFixture(t, "off", metricsImplementerRoster, plainReport, brief, "")
	out, errText, rc := f.run(t)
	if rc != 0 {
		t.Fatalf("rc=%d out=%q err=%q", rc, out, errText)
	}
	if !strings.Contains(out, `"review_responses":{"fixed":[],"declined":[],"missing":[1,2],"unknown":[],"unmarked":0,"unnumbered":0}`) {
		t.Fatalf("Review: counting changed beside Previous:: %q", out)
	}
	if !strings.Contains(errText, "has no Review responses section") {
		t.Fatalf("Review: still warns beside Previous:: %q", errText)
	}
	if strings.Contains(errText, "has no review header") {
		t.Fatalf("Previous: target warned about its missing header: %q", errText)
	}
}

func TestSoh618DeclaredPrevious(t *testing.T) {
	dir := t.TempDir()
	abs := filepath.Join(dir, "a b.md")
	other := filepath.Join(dir, "other.md")
	// The bare case names an unquoted absolute path built with
	// filepath.Join: a literal /a/b/c.md is not absolute on Windows
	// (SOH-760).
	bare := filepath.Join(dir, "a", "b", "c.md")
	for _, tc := range []struct{ name, body, want string }{
		{name: "quoted", body: "Previous: `" + abs + "`", want: abs},
		{name: "bare", body: "Previous: " + bare, want: bare},
		{name: "relative", body: "Previous: ../prev.md"},
		{name: "fenced-then-real", body: "```\nPrevious: `" + other + "`\n```\nPrevious: `" + abs + "`", want: abs},
		{name: "fenced-only", body: "```\nPrevious: `" + other + "`\n```\n"},
		{name: "first-declaration", body: "Previous: `" + abs + "`\nPrevious: `" + other + "`", want: abs},
		{name: "invalid-first", body: "Previous: ../x.md\nPrevious: `" + abs + "`"},
		{name: "unclosed-quote", body: "Previous: `" + abs},
		{name: "empty", body: "Previous:"},
		{name: "review-is-not-previous", body: "Review: `" + abs + "`"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := DeclaredPrevious(tc.body); got != tc.want {
				t.Fatalf("DeclaredPrevious(%q) = %q, want %q", tc.body, got, tc.want)
			}
		})
	}
	// A Previous: line declares no review.
	body := "Previous: `" + abs + "`\n"
	if got := DeclaredReview(body); got != "" {
		t.Fatalf("DeclaredReview over a Previous: brief = %q, want empty", got)
	}
	if _, err := os.Stat(abs); err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
}
