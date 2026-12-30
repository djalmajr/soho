package reportscan

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// SOH-922 E1: every combination of the three closed values, with the level
// written by hand for each row of the derivation table, plus the malformed
// Facts: lines. The oracle is the brief's table, in rule order, not the
// code's switch: each row below is one rule of the table, written out.
func TestSeverityFactsDerivationTable(t *testing.T) {
	reaches := []string{"normal", "unusual-config", "hostile-input", "test-only", "unknown"}
	impacts := []string{"data-lost", "wrong-result", "false-message", "security", "resource-leak", "gate-broken", "missing-test", "none"}
	baselines := []string{"new", "regression", "same"}
	for _, hasCommand := range []bool{false, true} {
		for _, reach := range reaches {
			for _, impact := range impacts {
				for _, baseline := range baselines {
					f := SeverityFacts{Reach: reach, Impact: impact, Baseline: baseline}
					// The table, row by row, first rule that fits.
					want := ""
					switch {
					case baseline == "same": // baseline=same -> follow-up
						want = "follow-up"
					case impact == "none": // impact=none -> P3
						want = "P3"
					case impact == "missing-test" && hasCommand: // missing-test with a command layer -> P2+
						want = "P2+"
					case impact == "missing-test": // missing-test without one -> P3
						want = "P3"
					case reach == "normal": // reach=normal -> P2+
						want = "P2+"
					case reach == "hostile-input" && (impact == "security" || impact == "data-lost"): // hostile-input security/data-lost -> P2+
						want = "P2+"
					case reach == "unusual-config" && (impact == "data-lost" || impact == "security"): // unusual-config data-lost/security -> P2+
						want = "P2+"
					case reach == "unknown": // reach=unknown -> P3, to be confirmed
						want = "P3"
					default: // every other one -> P3
						want = "P3"
					}
					if got, _ := DeriveSeverity(f, hasCommand); got != want {
						t.Errorf("DeriveSeverity(%+v, hasCommand=%v) = %q, want %q", f, hasCommand, got, want)
					}
				}
			}
		}
	}
}

// TestSeverityFactsParseLine covers the closed values, any key order and
// both separators, and every malformed shape the brief names.
func TestSeverityFactsParseLine(t *testing.T) {
	valid := []struct {
		line  string
		facts SeverityFacts
	}{
		{"  Facts: reach=normal; impact=wrong-result; baseline=new", SeverityFacts{"normal", "wrong-result", "new"}},
		{"- Facts: baseline=same, impact=none, reach=test-only", SeverityFacts{"test-only", "none", "same"}},
		{"  - Facts: impact=security; reach=hostile-input, baseline=regression", SeverityFacts{"hostile-input", "security", "regression"}},
		{"Facts: reach=unknown; impact=gate-broken; baseline=new", SeverityFacts{"unknown", "gate-broken", "new"}},
	}
	for _, tc := range valid {
		got, isFacts, ok := ParseSeverityFactsLine(tc.line)
		if !isFacts || !ok || got != tc.facts {
			t.Errorf("ParseSeverityFactsLine(%q) = %+v, %v, %v, want %+v, true, true", tc.line, got, isFacts, ok, tc.facts)
		}
	}
	malformed := []string{
		"  Facts: reach=normal; impact=wrong-result",                        // missing key
		"  Facts: reach=normal; reach=test-only; impact=none; baseline=new", // repeated key
		"  Facts: reach=everywhere; impact=none; baseline=new",              // another value
		"  Facts: reach=Normal; impact=none; baseline=new",                  // upper case value
		"  Facts: REACH=normal; impact=none; baseline=new",                  // upper case key
		"  Facts:", // no Facts: value
		"  Facts: reach=normal;; impact=none; baseline=new",         // empty segment
		"  Facts: reach=normal; impact=none; baseline=new;",         // trailing separator
		"  Facts: reach=normal impact=none baseline=new",            // no separator
		"  Facts: reach=normal; impact=none; baseline=new; extra=1", // unknown key
	}
	for _, line := range malformed {
		if _, isFacts, ok := ParseSeverityFactsLine(line); !isFacts || ok {
			t.Errorf("ParseSeverityFactsLine(%q) isFacts=%v ok=%v, want true, false", line, isFacts, ok)
		}
	}
	for _, line := range []string{"  Normal path: the user submits the form", "  Facts are stated in prose", "  facts: reach=normal; impact=none; baseline=new"} {
		if _, isFacts, _ := ParseSeverityFactsLine(line); isFacts {
			t.Errorf("ParseSeverityFactsLine(%q) is a Facts: line, want not", line)
		}
	}
}

const severityFactsHeader = "findings: 3 (P0 0, P1 1, P2 1, P3 1) | verdict: fail\n\n## Findings\n\n"

// TestSeverityFactsScan covers the finding spans: a Facts: line of the next
// finding, a fence, a comment, before the finding, and a second line make
// no finding's facts.
func TestSeverityFactsScan(t *testing.T) {
	t.Run("declared P2 with P3 facts and declared P3 with P2+ facts differ, P1 with P2+ agrees", func(t *testing.T) {
		text := severityFactsHeader +
			"- [F1] [origin: impl] [class: missing-bound] P2 — a process left alive\n" +
			"  Facts: reach=unusual-config; impact=wrong-result; baseline=new\n" +
			"- [F2] [origin: impl] [class: doc-drift] P3 — a wrong result\n" +
			"  Facts: reach=normal; impact=wrong-result; baseline=new\n" +
			"- [F3] [origin: impl] [class: error-swallowed] P1 — the main path fails\n" +
			"  Facts: reach=normal; impact=wrong-result; baseline=new\n"
		res := SeverityFactsFor(text, false)
		if res.Checked != 3 || len(res.Malformed) != 0 || len(res.Missing) != 0 {
			t.Fatalf("Checked=%d Malformed=%v Missing=%v, want 3, [], []", res.Checked, res.Malformed, res.Missing)
		}
		if len(res.Differs) != 2 || res.Differs[0] != (SeverityDiff{Finding: 1, Declared: "P2", Derived: "P3", Why: "reach=unusual-config"}) ||
			res.Differs[1] != (SeverityDiff{Finding: 2, Declared: "P3", Derived: "P2+", Why: "reach=normal"}) {
			t.Fatalf("Differs=%+v, want F1 P2->P3 and F2 P3->P2+", res.Differs)
		}
	})
	t.Run("baseline=same derives follow-up", func(t *testing.T) {
		text := severityFactsHeader + "- [F1] [origin: brief] [class: doc-drift] P2 — old behavior\n" +
			"  Facts: reach=normal; impact=wrong-result; baseline=same\n"
		res := SeverityFactsFor(text, false)
		if len(res.Differs) != 1 || res.Differs[0].Derived != "follow-up" || res.Differs[0].Why != "baseline=same" {
			t.Fatalf("Differs=%+v, want one follow-up diff", res.Differs)
		}
	})
	t.Run("reach=unknown is to be confirmed and differs from P2", func(t *testing.T) {
		text := severityFactsHeader + "- [F1] [origin: impl] [class: missing-bound] P2 — maybe reachable\n" +
			"  Facts: reach=unknown; impact=wrong-result; baseline=new\n"
		res := SeverityFactsFor(text, false)
		if len(res.ToConfirm) != 1 || res.ToConfirm[0] != 1 || len(res.Differs) != 1 || res.Differs[0].Derived != "P3" {
			t.Fatalf("ToConfirm=%v Differs=%+v, want F1 confirmed and differing", res.ToConfirm, res.Differs)
		}
	})
	t.Run("the next finding's line does not count for this one", func(t *testing.T) {
		text := severityFactsHeader +
			"- [F1] [origin: impl] [class: missing-bound] P2 — a process left alive\n" +
			"- [F2] [origin: impl] [class: doc-drift] P2 — a wrong result\n" +
			"  Facts: reach=normal; impact=wrong-result; baseline=new\n"
		res := SeverityFactsFor(text, false)
		if len(res.Missing) != 1 || res.Missing[0] != 1 || res.Checked != 1 {
			t.Fatalf("Missing=%v Checked=%d, want [1] and 1", res.Missing, res.Checked)
		}
	})
	t.Run("a line in a fence, a comment or before the finding counts for nothing", func(t *testing.T) {
		text := severityFactsHeader +
			"  Facts: reach=normal; impact=wrong-result; baseline=new\n" +
			"- [F1] [origin: impl] [class: missing-bound] P2 — a process left alive\n" +
			"```\n  Facts: reach=normal; impact=wrong-result; baseline=new\n```\n" +
			"<!-- Facts: reach=normal; impact=wrong-result; baseline=new -->\n"
		res := SeverityFactsFor(text, false)
		if res.Checked != 0 || len(res.Missing) != 1 || res.Missing[0] != 1 || res.AnyFacts {
			t.Fatalf("Checked=%d Missing=%v AnyFacts=%v, want 0, [1], false", res.Checked, res.Missing, res.AnyFacts)
		}
	})
	t.Run("two Facts: lines in one finding are malformed", func(t *testing.T) {
		text := severityFactsHeader + "- [F1] [origin: impl] [class: missing-bound] P2 — a process left alive\n" +
			"  Facts: reach=normal; impact=wrong-result; baseline=new\n" +
			"  Facts: reach=normal; impact=wrong-result; baseline=new\n"
		res := SeverityFactsFor(text, false)
		if len(res.Malformed) != 1 || res.Malformed[0] != 1 || len(res.Differs) != 0 {
			t.Fatalf("Malformed=%v Differs=%+v, want [1] and no diffs", res.Malformed, res.Differs)
		}
	})
	t.Run("a malformed line counts as malformed, not missing", func(t *testing.T) {
		text := severityFactsHeader + "- [F1] [origin: impl] [class: missing-bound] P2 — a process left alive\n" +
			"  Facts: reach=nowhere; impact=wrong-result; baseline=new\n"
		res := SeverityFactsFor(text, false)
		if len(res.Malformed) != 1 || len(res.Missing) != 0 || res.Checked != 1 {
			t.Fatalf("Malformed=%v Missing=%v Checked=%d, want [1], [], 1", res.Malformed, res.Missing, res.Checked)
		}
	})
}

// TestSeverityFactsOutside covers E3: Follow-ups and Ruled out items with
// reach=unknown and an impact other than none or missing-test.
func TestSeverityFactsOutside(t *testing.T) {
	text := severityFactsHeader +
		"- [F1] [origin: impl] [class: missing-bound] P2 — a process left alive\n" +
		"  Facts: reach=normal; impact=wrong-result; baseline=new\n" +
		"\n## Follow-ups\n\n" +
		"- Pre-existing check to confirm later\n" +
		"  Facts: reach=unknown; impact=wrong-result; baseline=new\n" +
		"- Harmless note\n" +
		"  Facts: reach=unknown; impact=none; baseline=new\n" +
		"- Test gap to confirm later\n" +
		"  Facts: reach=unknown; impact=missing-test; baseline=new\n" +
		"\n## Ruled out\n\n" +
		"- Ruled-out candidate with proof\n" +
		"  Facts: reach=unknown; impact=false-message; baseline=new\n"
	res := SeverityFactsFor(text, false)
	if len(res.ToConfirmOutside) != 2 {
		t.Fatalf("ToConfirmOutside=%+v, want 2", res.ToConfirmOutside)
	}
	if got := res.ToConfirmOutside[0]; got.Section != "## Follow-ups" || got.First != "Pre-existing check to confirm later" || got.Facts.Impact != "wrong-result" {
		t.Fatalf("first outside=%+v, want the Follow-ups wrong-result item", got)
	}
	if got := res.ToConfirmOutside[1]; got.Section != "## Ruled out" || got.Facts.Impact != "false-message" {
		t.Fatalf("second outside=%+v, want the Ruled out false-message item", got)
	}
	if len(res.ToConfirm) != 0 {
		t.Fatalf("outside items leaked into ToConfirm: %v", res.ToConfirm)
	}
}

// TestSeverityFactsTableMatchesReference compares the derivation table in
// references/review-severity.md with DeriveSeverity: every row of the
// document's table must give the level the code gives for the facts the
// row names, and the document must carry all eight rows.
func TestSeverityFactsTableMatchesReference(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("..", "..", "skills", "soho", "references", "review-severity.md"))
	if err != nil {
		t.Fatalf("read review-severity.md: %v", err)
	}
	rows := map[string]string{}
	inTable := false
	for _, line := range strings.Split(string(data), "\n") {
		if strings.HasPrefix(line, "## Severity facts") {
			inTable = true
			continue
		}
		if inTable && strings.HasPrefix(line, "## ") {
			break
		}
		if !inTable || !strings.HasPrefix(line, "|") {
			continue
		}
		cells := strings.Split(strings.Trim(line, "|"), "|")
		if len(cells) != 2 {
			continue
		}
		key := strings.ReplaceAll(strings.TrimSpace(cells[0]), "`", "")
		level := strings.ReplaceAll(strings.TrimSpace(cells[1]), "`", "")
		if strings.Contains(key, "---") || key == "Facts" {
			continue
		}
		rows[key] = level
	}
	want := map[string]string{
		"baseline=same": "follow-up",
		"impact=none":   "P3",
		"impact=missing-test, with a command layer":    "P2+",
		"impact=missing-test, without a command layer": "P3",
		"reach=normal": "P2+",
		"reach=hostile-input, impact=security or data-lost":  "P2+",
		"reach=unusual-config, impact=data-lost or security": "P2+",
		"reach=unknown":           "P3",
		"every other combination": "P3",
	}
	for key, level := range want {
		if got, ok := rows[key]; !ok {
			t.Errorf("review-severity.md has no row %q", key)
		} else if got != level {
			t.Errorf("review-severity.md row %q says %q, want %q", key, got, level)
		}
	}
	if len(rows) != len(want) {
		t.Errorf("review-severity.md has %d severity-facts rows, want %d: %v", len(rows), len(want), rows)
	}
	// The levels the rows name are the levels the code derives.
	cases := []struct {
		facts SeverityFacts
		has   bool
		want  string
	}{
		{SeverityFacts{"normal", "wrong-result", "same"}, false, "follow-up"},
		{SeverityFacts{"normal", "none", "new"}, false, "P3"},
		{SeverityFacts{"test-only", "missing-test", "new"}, true, "P2+"},
		{SeverityFacts{"test-only", "missing-test", "new"}, false, "P3"},
		{SeverityFacts{"normal", "wrong-result", "new"}, false, "P2+"},
		{SeverityFacts{"hostile-input", "security", "new"}, false, "P2+"},
		{SeverityFacts{"hostile-input", "data-lost", "new"}, false, "P2+"},
		{SeverityFacts{"unusual-config", "data-lost", "new"}, false, "P2+"},
		{SeverityFacts{"unusual-config", "security", "new"}, false, "P2+"},
		{SeverityFacts{"unknown", "wrong-result", "new"}, false, "P3"},
		{SeverityFacts{"test-only", "wrong-result", "new"}, false, "P3"},
	}
	for _, tc := range cases {
		if got, _ := DeriveSeverity(tc.facts, tc.has); got != tc.want {
			t.Errorf("DeriveSeverity(%+v, %v) = %q, want %q", tc.facts, tc.has, got, tc.want)
		}
	}
}

// A reviewer may give the Facts: line a bullet of its own, indented or not:
// it still speaks of the item above.
func TestSeverityFactsOutsideBulletedLine(t *testing.T) {
	for _, bullet := range []string{"  ", "  - ", "- ", "* "} {
		text := severityFactsHeader + "\n## Follow-ups\n\n- First item\n" + bullet + "Facts: reach=unknown; impact=wrong-result; baseline=new\n- Second item\n"
		got := SeverityFactsFor(text, false).ToConfirmOutside
		if len(got) != 1 || got[0].First != "First item" {
			t.Errorf("bullet %q: ToConfirmOutside=%+v, want the first item", bullet, got)
		}
	}
}

// Report shapes that a reviewer writes: the list first and the details after,
// a comment at the end of the line, and two sections in a row.
func TestSeverityFactsReportShapes(t *testing.T) {
	const one = "- [F1] [origin: impl] [class: missing-bound] P2 — first\n"
	const two = "- [F2] [origin: impl] [class: doc-drift] P2 — second\n"
	const rare = "Facts: reach=unusual-config; impact=wrong-result; baseline=new"
	const usual = "Facts: reach=normal; impact=wrong-result; baseline=new"
	for name, body := range map[string]string{
		"a marked detail":   one + two + "\n### [F1] [origin: impl] [class: missing-bound] P2 — first\n" + rare + "\n\n### [F2] [origin: impl] [class: doc-drift] P2 — second\n" + usual + "\n",
		"a plain heading":   one + two + "\n### F1 — first\n" + rare + "\n\n### F2 — second\n" + usual + "\n",
		"a level-2 heading": one + two + "\n## F1 — first\n\n" + rare + "\n\n## F2 — second\n\n" + usual + "\n",
		"the other order":   one + two + "\n### F2\n" + usual + "\n\n### F1\n" + rare + "\n",
		"a last comment":    one + "  " + rare + " <!-- checked -->\n" + two + "  " + usual + "\n",
	} {
		t.Run(name, func(t *testing.T) {
			got := SeverityFactsFor(severityFactsHeader+body, false)
			if got.Checked != 2 || len(got.Missing) != 0 || len(got.Malformed) != 0 || len(got.Differs) != 1 || got.Differs[0].Finding != 1 {
				t.Fatalf("%+v, want both checked and only F1 different", got)
			}
		})
	}
	t.Run("two sections in a row", func(t *testing.T) {
		got := SeverityFactsFor(severityFactsHeader+"\n## Follow-ups\n\n- Old item\n\n## Ruled out\n\nFacts: reach=unknown; impact=wrong-result; baseline=new\n", false).ToConfirmOutside
		if len(got) != 1 || got[0].First != "" || got[0].Section != "## Ruled out" {
			t.Errorf("%+v, want one item with no words, of ## Ruled out", got)
		}
		got = SeverityFactsFor(severityFactsHeader+"\n## Follow-ups\n\n- Old item\n  Facts: reach=unknown; impact=wrong-result; baseline=new\n\n## Ruled out\n\n"+rare+"\n", false).ToConfirmOutside
		if len(got) != 1 || got[0].First != "Old item" || got[0].Section != "## Follow-ups" {
			t.Errorf("%+v, want the item of ## Follow-ups", got)
		}
	})
}

func TestSeverityFactsOutsideIndentedAndMalformed(t *testing.T) {
	const ask = "Facts: reach=unknown; impact=wrong-result; baseline=new\n"
	got := SeverityFactsFor(severityFactsHeader+"\n## Follow-ups\n\n  - First item\n    "+ask+"  - Second item\n    - a detail of it\n    "+ask+"- Third item\n  Facts: reach=maybe; impact=none; baseline=new\n", false)
	var words []string
	for _, item := range got.ToConfirmOutside {
		words = append(words, item.First)
	}
	if strings.Join(words, "|") != "First item|Second item" {
		t.Errorf("to confirm = %q, want the first two items", words)
	}
	if len(got.MalformedOutside) != 1 || got.MalformedOutside[0].First != "Third item" || got.MalformedOutside[0].Section != "## Follow-ups" {
		t.Errorf("malformed = %+v, want the third item", got.MalformedOutside)
	}
}
