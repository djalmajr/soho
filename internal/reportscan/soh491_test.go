package reportscan

import "testing"

// TestSoh491ListContinuationHeadingStaysInRuledOut: a two-space-indented
// H2 directly inside a candidate's evidence (a tight list continuation)
// does not end the section, so the candidate after it still counts (E2).
func TestSoh491ListContinuationHeadingStaysInRuledOut(t *testing.T) {
	text := "## Ruled out\n\n- candidate\n  ## Evidence log\n- second\n"
	if got := RuledOutCount(text); got != 2 {
		t.Fatalf("RuledOutCount() = %d, want 2", got)
	}
	text = "## Ruled out\n\n- candidate\n  evidence from the probe\n  ## Evidence log\n- second\n"
	if got := RuledOutCount(text); got != 2 {
		t.Fatalf("RuledOutCount() with evidence lines = %d, want 2", got)
	}
}

// TestSoh491CommentHeldFenceHidesNothing: a fence opener inside a closed
// HTML comment opens no fence, so the candidates after the comment still
// count (E2).
func TestSoh491CommentHeldFenceHidesNothing(t *testing.T) {
	text := "## Ruled out\n\n- first\n\n<!--\n```\n-->\n\n- second\n"
	if got := RuledOutCount(text); got != 2 {
		t.Fatalf("RuledOutCount() = %d, want 2", got)
	}
	// Control: candidates inside the comment still do not count.
	text = "## Ruled out\n\n- first\n\n<!--\n```\n- hidden\n-->\n\n- second\n"
	if got := RuledOutCount(text); got != 2 {
		t.Fatalf("RuledOutCount() with a hidden candidate = %d, want 2", got)
	}
}

// TestSoh491IndentedHeadingAfterBlankStillEndsSection: the pinned shapes
// stay boundaries — a blank line ends the tight list item, so an indented
// heading after one still ends or opens a section as before (E2, E4).
func TestSoh491IndentedHeadingAfterBlankStillEndsSection(t *testing.T) {
	if got := RuledOutCount("## Ruled out\n\n- first\n\n  ## Findings ##\n\n- second\n"); got != 1 {
		t.Fatalf("two-space Findings after a blank: RuledOutCount() = %d, want 1", got)
	}
	if got := RuledOutCount("## Ruled out\n\n- first\n- second\n\n   ## Follow-ups\n\n- hidden third\n"); got != 2 {
		t.Fatalf("three-space Follow-ups after a blank: RuledOutCount() = %d, want 2", got)
	}
	if got := RuledOutCount("## Ruled out\n\n- first\n\n # Next\n\n- second\n"); got != 1 {
		t.Fatalf("one-space heading: RuledOutCount() = %d, want 1", got)
	}
}
