package reportscan

import "testing"

// TestSoh439DecisionCountedApart: [decision] lines in item position count
// as decisions, never as partial; a fenced [decision], one inside Ruled
// out and a mid-sentence mention count nothing (E1, boundary).
func TestSoh439DecisionCountedApart(t *testing.T) {
	text := "# Report\n\n" +
		"- [decision] owner picks A or B\n" +
		"- [decision] orchestrator confirms the budget\n" +
		"- [partial] a real gap\n" +
		"- a sentence that mentions [decision] mid-line\n" +
		"```text\n- [decision] fenced\n```\n" +
		"## Ruled out\n\n- [decision] discarded candidate\n"
	if got := DecisionCount(text); got != 2 {
		t.Fatalf("DecisionCount() = %d, want 2", got)
	}
	if got := PartialCount(text); got != 1 {
		t.Fatalf("PartialCount() = %d, want 1 (decisions never count as partial)", got)
	}
	if got := EnvCount(text); got != 0 {
		t.Fatalf("EnvCount() = %d, want 0", got)
	}
	items := Items(text)
	decisions := 0
	for _, item := range items {
		if item.Mark == "decision" {
			decisions++
			if item.Line != 3 && item.Line != 4 {
				t.Fatalf("decision item at line %d, want 3 or 4: %#v", item.Line, items)
			}
		}
	}
	if decisions != 2 {
		t.Fatalf("Items carries %d decision items, want 2: %#v", decisions, items)
	}
}

// TestSoh439DecisionOnlyReportHasNoPartial: a report whose only open items
// are decisions has no partial count (E1 control for the verdict).
func TestSoh439DecisionOnlyReportHasNoPartial(t *testing.T) {
	text := "- [decision] the owner decides\n- [done] everything else\n"
	if got := DecisionCount(text); got != 1 {
		t.Fatalf("DecisionCount() = %d, want 1", got)
	}
	if got := PartialCount(text); got != 0 {
		t.Fatalf("PartialCount() = %d, want 0", got)
	}
}
