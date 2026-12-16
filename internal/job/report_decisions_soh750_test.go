package job

import (
	"testing"

	"github.com/djalmajr/soho/internal/reportscan"
)

// TestSoh750DecisionItems: a [decision] line is a job report item with
// estado decision, in leading and in single-marker inline form, and a job
// whose other items are done is still done: decision items never count as
// partial, so the supervisor's partials==0 done gate (supervise.go) stays
// open (E3).
func TestSoh750DecisionItems(t *testing.T) {
	t.Run("leading and inline decision items", func(t *testing.T) {
		text := "- [done] delivered\n" +
			"- [decision] owner picks A or B\n" +
			"[decision] inline single-marker decision\n" +
			"1. [decision] numbered decision\n"
		items := reportItems(text)
		if len(items) != 4 {
			t.Fatalf("items=%+v, want 4", items)
		}
		want := []string{"done", "decision", "decision", "decision"}
		for i, estado := range want {
			if items[i].Estado != estado || items[i].N != i+1 {
				t.Fatalf("items=%+v, want estado %v in order", items, want)
			}
		}
		if got := reportscan.PartialCount(text); got != 0 {
			t.Fatalf("PartialCount=%d, want 0 (decisions never count as partial)", got)
		}
		if got := reportscan.DecisionCount(text); got != 3 {
			t.Fatalf("DecisionCount=%d, want 3", got)
		}
	})

	t.Run("the job report lists the decision item and stays done by partials", func(t *testing.T) {
		s, root := startedJob(t)
		writeReportMD(t, root, "- [done] delivered\n- [decision] owner picks A or B\n")
		rep, err := s.WriteReport("job-1", ReportFacts{})
		if err != nil {
			t.Fatalf("WriteReport: %v", err)
		}
		if len(rep.Itens) != 2 || rep.Itens[0].Estado != "done" || rep.Itens[1].Estado != "decision" {
			t.Fatalf("itens=%+v, want done then decision", rep.Itens)
		}
		if rep.Parciais != 0 {
			t.Fatalf("parciais=%d, want 0 so the job is still done", rep.Parciais)
		}
	})

	t.Run("several markers follow the existing single-marker rule", func(t *testing.T) {
		// Hostile: a leading [decision] wins over a later marker, exactly
		// like a leading [partial] wins over a later [done]; two markers
		// with no leading marker stay dropped.
		text := "- [decision] leading decision with a [done] mentioned later\n" +
			"- [done] leading done with a [decision] mentioned later\n" +
			"notes [decision] and [done] here\n" +
			"- plain [decision] [done] in the text\n"
		items := reportItems(text)
		if len(items) != 2 || items[0].Estado != "decision" || items[1].Estado != "done" {
			t.Fatalf("items=%+v, want leading decision then leading done", items)
		}
	})
}

// TestSoh750DecisionItemsExcludedSections: a [decision] inside fenced code
// or under ## Follow-ups (or ## Ruled out) is not a job item, the same
// lines wait does not count (E4).
func TestSoh750DecisionItemsExcludedSections(t *testing.T) {
	text := "- [decision] counted decision\n" +
		"```text\n" +
		"- [decision] fenced decision\n" +
		"```\n" +
		"## Follow-ups\n" +
		"- [decision] follow-up decision\n" +
		"## Ruled out\n" +
		"- [decision] ruled out decision\n" +
		"## Open questions\n" +
		"- [done] delivered\n"
	items := reportItems(text)
	if len(items) != 2 || items[0].Estado != "decision" || items[1].Estado != "done" {
		t.Fatalf("items=%+v, want only the counted decision and the done", items)
	}
	if got := reportscan.DecisionCount(text); got != 1 {
		t.Fatalf("DecisionCount=%d, want 1", got)
	}
}
