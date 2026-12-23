package reportscan

import (
	"reflect"
	"strings"
	"testing"
)

func TestItemsMatchLimitCountsOutsideFences(t *testing.T) {
	text := strings.Join([]string{
		"# report",
		"- [done] first",
		"- [partial] real",
		"| [env] | note |",
		"- [env] --",
		"- [skipped] last",
		"```text",
		"- [partial] fenced",
		"```",
		"## Follow-ups",
		"- [partial] follow-up, not an item",
		"## Open questions",
		"- [partial] counted again",
		"",
	}, "\n")
	items := Items(text)
	want := []Item{
		{Line: 2, Mark: "done", Text: "- [done] first"},
		{Line: 3, Mark: "partial", Text: "- [partial] real"},
		{Line: 4, Mark: "env", Text: "| [env] | note |"},
		{Line: 5, Mark: "partial", Text: "- [env] --"},
		{Line: 6, Mark: "skipped", Text: "- [skipped] last"},
		{Line: 13, Mark: "partial", Text: "- [partial] counted again"},
	}
	if !reflect.DeepEqual(items, want) {
		t.Fatalf("items:\n got %#v\nwant %#v", items, want)
	}
	partial, env := 0, 0
	for _, item := range items {
		if item.Mark == "partial" {
			partial++
		}
		if item.Mark == "env" {
			env++
		}
	}
	if partial != PartialCount(text) || env != EnvCount(text) {
		t.Fatalf("item counts partial=%d env=%d; limits partial=%d env=%d", partial, env, PartialCount(text), EnvCount(text))
	}
}

func TestItemsFenceAndHeadingHostileText(t *testing.T) {
	text := "# report\r\n" +
		"```md\r\n" +
		"## Test layers\r\n" +
		"- [partial] inside fence\r\n" +
		"```\r\n" +
		"## Follow-ups\r\n" +
		"<!-- ## Open questions -->\r\n" +
		"- [partial] still in follow-ups\r\n" +
		"## Open questions\r\n" +
		"- `[partial]` inline code in a bullet\r\n" +
		strings.Repeat("x", 400) + " [partial]\r\n"
	items := Items(text)
	marks := map[int]string{}
	for _, item := range items {
		marks[item.Line] = item.Mark
	}
	want := map[int]string{10: "partial"}
	if !reflect.DeepEqual(marks, want) {
		t.Fatalf("marks by line: got %v, want %v", marks, want)
	}
	partial, env := 0, 0
	for _, item := range items {
		if item.Mark == "partial" {
			partial++
		}
		if item.Mark == "env" {
			env++
		}
	}
	if partial != PartialCount(text) || env != EnvCount(text) {
		t.Fatalf("item counts partial=%d env=%d; limits partial=%d env=%d", partial, env, PartialCount(text), EnvCount(text))
	}
}

func TestItemsEmptyAndOnlyFence(t *testing.T) {
	for _, text := range []string{"", "```\n- [partial] fenced\n```\n"} {
		if got := Items(text); len(got) != 0 {
			t.Fatalf("Items(%q) = %#v, want empty", text, got)
		}
	}
}

// TestItemsOnePerEligibleMark pins the per-line classification shared with
// PartialCount/EnvCount: a line with a partial and an env mark yields both
// items, done and skipped need the position predicate too (an inline-code
// mention in prose is no item), CRLF and fences change nothing, and the
// projected totals equal the limit scanners.
func TestItemsOnePerEligibleMark(t *testing.T) {
	text := "# Report\r\n" +
		"- [partial] needs a rerun | [env] | Linux host only |\r\n" +
		"- mentions `[done]` and nothing else\r\n" +
		"- mentions `[skipped]` and nothing else\r\n" +
		"~~~md\r\n" +
		"- [env] fenced\r\n" +
		"~~~\r\n" +
		"- `[partial]` real inline-code marker\r\n"
	want := []Item{
		{Line: 2, Mark: "partial", Text: "- [partial] needs a rerun | [env] | Linux host only |"},
		{Line: 2, Mark: "env", Text: "- [partial] needs a rerun | [env] | Linux host only |"},
		{Line: 8, Mark: "partial", Text: "- `[partial]` real inline-code marker"},
	}
	items := Items(text)
	if !reflect.DeepEqual(items, want) {
		t.Fatalf("items:\n got %#v\nwant %#v", items, want)
	}
	totals := map[string]int{}
	for _, item := range items {
		totals[item.Mark]++
	}
	wantTotals := map[string]int{"partial": 2, "env": 1}
	if !reflect.DeepEqual(totals, wantTotals) {
		t.Fatalf("totals: got %v, want %v (no done or skipped item)", totals, wantTotals)
	}
	if totals["partial"] != PartialCount(text) || totals["env"] != EnvCount(text) {
		t.Fatalf("items partial=%d env=%d; limits partial=%d env=%d", totals["partial"], totals["env"], PartialCount(text), EnvCount(text))
	}
}

// TestItemsDoneAndSkippedNeedPosition: a positioned done or skipped mark is an
// item; prose that merely mentions the inline-code mark is not.
func TestItemsDoneAndSkippedNeedPosition(t *testing.T) {
	text := "- [done] positioned\n" +
		"| [skipped] | in a table cell |\n" +
		"- `[done]` inline code positioned by the bullet\n" +
		"- a sentence that mentions `[done]` mid-line\n" +
		"- [done] and [skipped] on one line is ambiguous\n"
	want := []Item{
		{Line: 1, Mark: "done", Text: "- [done] positioned"},
		{Line: 2, Mark: "skipped", Text: "| [skipped] | in a table cell |"},
		{Line: 3, Mark: "done", Text: "- `[done]` inline code positioned by the bullet"},
	}
	if got := Items(text); !reflect.DeepEqual(got, want) {
		t.Fatalf("items:\n got %#v\nwant %#v", got, want)
	}
}

func TestTestLayerEntries(t *testing.T) {
	text := "## Test layers\n\n- unit: PASS\n- race: NOT RUN: host gate\n- other: FAIL — failed for a reason\n- bad: x\n| --- |\n- [partial] an item, not a layer\n```md\n- docs: n/a\n```\n## Open questions\n- unit: PASS\n"
	got := TestLayerEntries(text)
	want := []LayerEntry{
		{Name: "unit", Result: "PASS"},
		{Name: "race", Result: "NOT RUN", Reason: "host gate"},
		{Name: "other", Result: "FAIL", Reason: "failed for a reason"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("entries:\n got %#v\nwant %#v", got, want)
	}
}

// TestLayerNestedEvidence covers SOH-962: a list line indented under the
// last layer line is evidence of that layer, for the counts and the entries.
func TestLayerNestedEvidence(t *testing.T) {
	unit, lint := LayerEntry{Name: "unit", Result: "PASS"}, LayerEntry{Name: "lint", Result: "PASS"}
	for _, tc := range []struct {
		name          string
		body          string
		entries       []LayerEntry
		unmarked      int
		firstUnmarked string
	}{
		{name: "two layers with three sub-bullets each", body: "- unit: PASS\n  - command: go test\n  - log: a.log\n  - 3 tests\n- lint: PASS\n  - command: go vet\n  - log: b.log\n  - clean\n", entries: []LayerEntry{unit, lint}},
		{name: "a layer without a result after evidence", body: "- unit: PASS\n  - log: a.log\n- lint\n  - log: b.log\n", entries: []LayerEntry{unit}, unmarked: 1, firstUnmarked: "- lint"},
		{name: "a nested bullet that looks like a layer", body: "- unit: PASS\n  - unit: FAIL: on the first run\n  - race: PASS\n- lint: PASS\n", entries: []LayerEntry{unit, lint}},
		{name: "every item indented the same", body: "  - unit: PASS\n  - lint: PASS\n  - race\n", entries: []LayerEntry{unit, lint}, unmarked: 1, firstUnmarked: "- race"},
		{name: "two levels of evidence", body: "- unit: PASS\n    - a\n  - b\n      - c\n- lint: PASS\n", entries: []LayerEntry{unit, lint}},
		{name: "tabs and spaces mixed", body: "- unit: PASS\n\t- a\n  \t- b\n- lint: PASS\n", entries: []LayerEntry{unit, lint}},
		{name: "a tab equals four columns", body: "\t- unit: PASS\n    - lint: PASS\n  \t- race\n", entries: []LayerEntry{unit, lint}, unmarked: 1, firstUnmarked: "- race"},
		{name: "other markers and a table as evidence", body: "* unit: PASS\n  1. first\n  2) second\n  + third\n  | a | b |\n  | - | - |\n+ lint: PASS\n", entries: []LayerEntry{unit, lint}},
		{name: "top-level numbered and table rows still warn", body: "- unit: PASS\n  - a\n1. race\n| x | y |\n- lint: PASS\n", entries: []LayerEntry{unit, lint}, unmarked: 2, firstUnmarked: "1. race"},
		{name: "CRLF", body: "- unit: PASS\r\n  - log: a.log\r\n- lint: PASS\r\n", entries: []LayerEntry{unit, lint}},
		{name: "evidence after a blank line", body: "- unit: PASS\n\n  - log: a.log\n\n- lint: PASS\n", entries: []LayerEntry{unit, lint}},
		{name: "a paragraph between two layers", body: "- unit: PASS\n  - log: a.log\n\nThe second one:\n\n- lint: PASS\n  - log: b.log\n", entries: []LayerEntry{unit, lint}},
		{name: "a paragraph starts a new list", body: "- unit: PASS\n\nFrontend:\n\n  - lint: PASS\n    - log: b.log\n  - race\n", entries: []LayerEntry{unit, lint}, unmarked: 1, firstUnmarked: "- race"},
		{name: "a paragraph after CRLF starts one too", body: "- unit: PASS\r\n\r\nFrontend:\r\n  - lint: PASS\r\n", entries: []LayerEntry{unit, lint}},
		{name: "a hard-wrapped note belongs to the layer", body: "- unit: PASS — a long note\nthat wraps here\n  - log: a.log\n- lint: PASS\n", entries: []LayerEntry{{Name: "unit", Result: "PASS", Reason: "a long note"}, lint}},
		{name: "a comment right under the layer belongs to it", body: "- unit: PASS\n<!-- runs -->\n  - log: a.log\n- lint: PASS\n", entries: []LayerEntry{unit, lint}},
		{name: "a fence right under the layer belongs to it", body: "- unit: PASS\n```\nout\n\n```\n  - log: a.log\n- lint: PASS\n", entries: []LayerEntry{unit, lint}},
		{name: "a wrapped line under evidence keeps the list", body: "- unit: PASS\n\n  - a long\nnote\n  - log: a.log\n- lint: PASS\n", entries: []LayerEntry{unit, lint}},
		{name: "an unindented fence starts a new list", body: "- unit: PASS\n\n```\nout\n```\n  - lint: PASS\n", entries: []LayerEntry{unit, lint}},
		{name: "an indented paragraph keeps the list", body: "- unit: PASS\n\n  Runs:\n\n  - log: a.log\n- lint: PASS\n", entries: []LayerEntry{unit, lint}},
		{name: "a list that starts indented and moves left", body: "  - unit: PASS\n- lint: PASS\n  - log: a.log\n", entries: []LayerEntry{unit, lint}},
		{name: "one column more is a sibling", body: "- unit: PASS\n - lint: PASS\n - race\n", entries: []LayerEntry{unit, lint}, unmarked: 1, firstUnmarked: "- race"},
		{name: "two columns more is evidence", body: " - unit: PASS\n   - race\n - lint: PASS\n", entries: []LayerEntry{unit, lint}},
		{name: "a fence in the evidence", body: "- unit: PASS\n  ```\n- race\n  ```\n  - log: a.log\n- lint: PASS\n", entries: []LayerEntry{unit, lint}},
		{name: "a second section starts its own level", body: "- unit: PASS\n\n## Test layers\n\n  - lint: PASS\n", entries: []LayerEntry{unit, lint}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			text := "# Report\n\n## Test layers\n\n" + tc.body
			got := TestLayers(text)
			if got.Pass != len(tc.entries) || got.Fail != 0 || len(got.NonPass) != 0 || got.Unmarked != tc.unmarked || got.FirstUnmarked != tc.firstUnmarked {
				t.Errorf("counts: %+v", got)
			}
			if entries := TestLayerEntries(text); !reflect.DeepEqual(entries, tc.entries) {
				t.Errorf("entries: %+v, want %+v", entries, tc.entries)
			}
		})
	}
}

// TestLayerFailureStaysVisible settles the two shapes that hid a failing layer
// in the first version of SOH-962: a stray column and a list after a paragraph.
func TestLayerFailureStaysVisible(t *testing.T) {
	for name, body := range map[string]string{
		"one column":         "- unit: PASS\n - e2e: FAIL: x\n",
		"after a paragraph":  "- unit: PASS\n\nFrontend:\n\n  - e2e: FAIL: x\n",
		"after a table":      "| layer | result |\n| --- | --- |\n- unit: PASS\n- e2e: FAIL: x\n",
		"in a list set left": "    - unit: PASS\n  - e2e: FAIL: x\n",
	} {
		t.Run(name, func(t *testing.T) {
			got := TestLayers("## Test layers\n\n" + body)
			if got.Pass != 1 || got.Fail != 1 || !reflect.DeepEqual(got.NonPass, []LayerResult{{Name: "e2e", Result: "FAIL"}}) {
				t.Fatalf("%+v", got)
			}
		})
	}
}
