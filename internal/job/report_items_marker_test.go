package job

import "testing"

// TestReportItemsMarkerLeadingMarkerWins covers SOH-722 item 1: a line whose
// item starts with a marker takes that leading marker whatever markers
// appear later in its text; a line without a leading marker keeps the
// exactly-one rule.
func TestReportItemsMarkerLeadingMarkerWins(t *testing.T) {
	t.Run("E1 a leading done with a later done is kept as the first of six items", func(t *testing.T) {
		text := "- [done] Decision: record a separate bullet with [done] here\n" +
			"- [done] ordinary done\n" +
			"- [partial] ordinary partial\n" +
			"- [env] no ports; host: go test ./...\n" +
			"- [skipped] ordinary skipped\n" +
			"* [done] ordinary star done\n"
		items := reportItems(text)
		if len(items) != 6 {
			t.Fatalf("items=%+v, want 6", items)
		}
		if items[0].Estado != "done" || items[0].N != 1 {
			t.Fatalf("first item=%+v, want N=1 done", items[0])
		}
	})

	t.Run("E2 two markers without a leading marker are still dropped", func(t *testing.T) {
		text := "notes [done] and [partial] here\n" +
			"- plain [done] [skipped] in the text\n" +
			"[done] no bullet then [partial]\n" +
			"- [done] ordinary kept\n"
		items := reportItems(text)
		if len(items) != 1 || items[0].Estado != "done" {
			t.Fatalf("items=%+v, want only the ordinary done item", items)
		}
	})

	t.Run("E3 a leading partial wins over a later done", func(t *testing.T) {
		items := reportItems("- [partial] blocked here [done] mentioned later\n")
		if len(items) != 1 || items[0].Estado != "partial" {
			t.Fatalf("items=%+v, want one partial item", items)
		}
	})

	t.Run("a leading env with a later done keeps the env state", func(t *testing.T) {
		items := reportItems("- [env] no browser; host: browser test [done]\n")
		if len(items) != 1 || items[0].Estado != "env" {
			t.Fatalf("items=%+v, want one env item", items)
		}
	})

	t.Run("numbered and table items also take their leading marker", func(t *testing.T) {
		items := reportItems("1. [done] noted [partial] later\n| [partial] | x [done] |\n")
		if len(items) != 2 || items[0].Estado != "done" || items[1].Estado != "partial" {
			t.Fatalf("items=%+v, want a done item then a partial item", items)
		}
	})

	t.Run("a leading env with no reason counts as partial even with a later marker", func(t *testing.T) {
		items := reportItems("* [env] [done]\n")
		if len(items) != 1 || items[0].Estado != "partial" {
			t.Fatalf("items=%+v, want one partial item", items)
		}
	})
}
