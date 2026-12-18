package reportscan

import (
	"strings"
	"testing"
)

// TestFindingMarks covers the finding-mark table of the DJA-684 slice B
// brief: scenarios 1-4. A line counts only with all three valid markers in
// any position, outside fenced blocks; Unmarked is the header total minus
// the counted lines, never negative.
func TestFindingMarks(t *testing.T) {
	header := func(findings int) *ReviewHeaderResult {
		return &ReviewHeaderResult{Findings: float64(findings), Severity: map[string]float64{"P0": 0, "P1": 0, "P2": 0, "P3": 0}, Verdict: "pass"}
	}
	markedLine := func(n, origin, class string) string {
		return "- [" + n + "] [origin: " + origin + "] [class: " + class + "] a finding line\n"
	}
	tests := []struct {
		name     string
		text     string
		header   *ReviewHeaderResult
		brief    int
		impl     int
		unknown  int
		unmarked int
		classes  map[string]int
	}{
		// scenario 1: the three markers count, in any position, in a
		// heading, a table row or a list line.
		{"a bullet line counts", markedLine("F1", "impl", "missing-bound"), header(1), 0, 1, 0, 0, map[string]int{"missing-bound": 1}},
		{"markers in reversed order", "[origin: brief] [class: doc-drift] [F1] tail\n", header(1), 1, 0, 0, 0, map[string]int{"doc-drift": 1}},
		{"a heading line counts", "## [F1] [origin: unknown] [class: follows-link] The title\n", header(1), 0, 0, 1, 0, map[string]int{"follows-link": 1}},
		{"a table row counts", "| [F1] | [origin: brief] | [class: race-read-write] |\n", header(1), 1, 0, 0, 0, map[string]int{"race-read-write": 1}},
		{"a numbered list line counts", "1. [F1] [origin: impl] [class: error-swallowed] text\n", header(1), 0, 1, 0, 0, map[string]int{"error-swallowed": 1}},
		// F<n> is the finding's number in the report: a summary and a detail
		// that both carry it are one finding, and the first valid line decides.
		{"two lines with the same F are one finding", markedLine("F1", "impl", "missing-bound") + markedLine("F1", "brief", "doc-drift"), header(2), 0, 1, 0, 1, map[string]int{"missing-bound": 1}},
		{"an invalid line does not take the number", "- [F1] [origin: other] [class: doc-drift] x\n" + markedLine("F1", "impl", "missing-bound"), header(1), 0, 1, 0, 0, map[string]int{"missing-bound": 1}},
		{"a number too large for an int does not count", "- [F99999999999999999999999] [origin: brief] [class: doc-drift] x\n", header(1), 0, 0, 0, 1, map[string]int{}},
		// scenario 2: an origin outside the list, a class outside the rule,
		// or a missing marker: the line does not count.
		{"origin other does not count", markedLine("F1", "other", "missing-bound"), header(1), 0, 0, 0, 1, map[string]int{}},
		{"class Bad Slug does not count", "- [F1] [origin: brief] [class: Bad Slug] x\n", header(1), 0, 0, 0, 1, map[string]int{}},
		{"an uppercase class does not count", "- [F1] [origin: brief] [class: MissingBound] x\n", header(1), 0, 0, 0, 1, map[string]int{}},
		{"a 42-character class does not count", "- [F1] [origin: brief] [class: " + strings.Repeat("a", 42) + "] x\n", header(1), 0, 0, 0, 1, map[string]int{}},
		{"missing origin does not count", "- [F1] [class: missing-bound] x\n", header(1), 0, 0, 0, 1, map[string]int{}},
		{"missing class does not count", "- [F1] [origin: brief] x\n", header(1), 0, 0, 0, 1, map[string]int{}},
		{"missing F does not count", "- [origin: brief] [class: missing-bound] x\n", header(1), 0, 0, 0, 1, map[string]int{}},
		{"F0 does not count", "- [F0] [origin: brief] [class: missing-bound] x\n", header(1), 0, 0, 0, 1, map[string]int{}},
		{"a case-shifted marker does not count", "- [f1] [origin: brief] [class: missing-bound] x\n", header(1), 0, 0, 0, 1, map[string]int{}},
		{"a 41-character class counts", "- [F1] [origin: brief] [class: " + strings.Repeat("a", 41) + "] x\n", header(1), 1, 0, 0, 0, map[string]int{strings.Repeat("a", 41): 1}},
		// scenario 3: inside a fenced block the lines do not count,
		// including a fence closed with a tab.
		{"fenced block does not count", "```\n" + strings.TrimLeft(markedLine("F1", "impl", "missing-bound"), "- ") + "```\n", header(1), 0, 0, 0, 1, map[string]int{}},
		{"a tab-closed fence does not count", "```\n" + strings.TrimLeft(markedLine("F1", "impl", "missing-bound"), "- ") + "```\t\n", header(1), 0, 0, 0, 1, map[string]int{}},
		{"a mark after a tab-closed fence counts", "```\n" + strings.TrimLeft(markedLine("F1", "impl", "missing-bound"), "- ") + "```\t\n" + markedLine("F2", "brief", "doc-drift"), header(2), 1, 0, 0, 1, map[string]int{"doc-drift": 1}},
		{"a tilde fence does not count", "~~~\n" + strings.TrimLeft(markedLine("F1", "impl", "missing-bound"), "- ") + "~~~\n", header(1), 0, 0, 0, 1, map[string]int{}},
		{"a mark before and after a fence counts once", markedLine("F1", "brief", "doc-drift") + "```\n[F1] [origin: impl] [class: missing-bound]\n```\n" + markedLine("F2", "impl", "missing-bound"), header(2), 1, 1, 0, 0, map[string]int{"doc-drift": 1, "missing-bound": 1}},
		// scenario 4: Unmarked is the total minus the counted lines, never
		// negative.
		{"more marked lines than the total: zero unmarked", markedLine("F1", "impl", "missing-bound") + markedLine("F2", "brief", "doc-drift") + markedLine("F3", "unknown", "follows-link"), header(2), 1, 1, 1, 0, map[string]int{"missing-bound": 1, "doc-drift": 1, "follows-link": 1}},
		{"marks without a header: zero unmarked", markedLine("F1", "impl", "missing-bound") + markedLine("F2", "brief", "doc-drift"), nil, 1, 1, 0, 0, map[string]int{"missing-bound": 1, "doc-drift": 1}},
		{"an empty body keeps the whole total unmarked", "", header(3), 0, 0, 0, 3, map[string]int{}},
		{"nil header and empty body: all zero", "", nil, 0, 0, 0, 0, map[string]int{}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := FindingMarks(tt.text, tt.header)
			if got.Brief != tt.brief || got.Impl != tt.impl || got.Unknown != tt.unknown || got.Unmarked != tt.unmarked {
				t.Fatalf("counts = {brief:%d impl:%d unknown:%d unmarked:%d}, want {brief:%d impl:%d unknown:%d unmarked:%d}", got.Brief, got.Impl, got.Unknown, got.Unmarked, tt.brief, tt.impl, tt.unknown, tt.unmarked)
			}
			if len(got.Classes) != len(tt.classes) {
				t.Fatalf("classes = %v, want %v", got.Classes, tt.classes)
			}
			for slug, want := range tt.classes {
				if got.Classes[slug] != want {
					t.Fatalf("class %q = %d, want %d (classes %v)", slug, got.Classes[slug], want, got.Classes)
				}
			}
		})
	}
}

// SOH-816 E1: a bare F<n> counts when it is the first token of an ATX
// heading (levels 1-6, up to three spaces of indentation) and the line
// carries valid origin and class marks. The bracketed form keeps working,
// the bracketed number decides when the line carries one, the number still
// counts once per report, and a class variant F<n>.<m> or a bare F<n>
// outside a heading never counts.
func TestFindingMarksBareHeadingNumber(t *testing.T) {
	header := func(findings int) *ReviewHeaderResult {
		return &ReviewHeaderResult{Findings: float64(findings), Severity: map[string]float64{"P0": 0, "P1": 0, "P2": 0, "P3": 0}, Verdict: "pass"}
	}
	heading := func(level int, id, origin, class string) string {
		return strings.Repeat("#", level) + " " + id + " — a finding [origin: " + origin + "] [class: " + class + "]\n"
	}
	tests := []struct {
		name     string
		text     string
		findings int
		brief    int
		impl     int
		unknown  int
		unmarked int
		numbers  []int
		classes  map[string]int
	}{
		// the accepted form: an H3 heading whose first token is F<n>.
		{"an H3 bare heading counts", heading(3, "F1", "impl", "parser"), 1, 0, 1, 0, 0, []int{1}, map[string]int{"parser": 1}},
		{"an H1 bare heading counts", heading(1, "F1", "brief", "parser"), 1, 1, 0, 0, 0, []int{1}, map[string]int{"parser": 1}},
		{"a level 2-6 bare heading counts", heading(2, "F1", "impl", "a") + heading(4, "F2", "impl", "b") + heading(5, "F3", "impl", "c") + heading(6, "F4", "impl", "d"), 4, 0, 4, 0, 0, []int{1, 2, 3, 4}, map[string]int{"a": 1, "b": 1, "c": 1, "d": 1}},
		{"three leading spaces are still a heading", "   " + heading(3, "F1", "impl", "parser"), 1, 0, 1, 0, 0, []int{1}, map[string]int{"parser": 1}},
		{"a heading and a detail line are one finding", heading(3, "F1", "impl", "parser") + "- [F1] [origin: brief] [class: doc-drift] the detail\n", 1, 0, 1, 0, 0, []int{1}, map[string]int{"parser": 1}},
		// the two headings of the E1 acceptance case: numbers 1 and 2,
		// nothing unmarked against findings: 2.
		{"two bare headings answer a findings: 2 header", heading(3, "F1", "impl", "parser") + heading(3, "F2", "brief", "parser"), 2, 1, 1, 0, 0, []int{1, 2}, map[string]int{"parser": 2}},
		{"one bare heading leaves the rest unmarked", heading(3, "F1", "impl", "parser"), 2, 0, 1, 0, 1, []int{1}, map[string]int{"parser": 1}},
		// precedence: a bracketed number on the line decides.
		{"a bracketed number decides over the heading token", "### F9 — fixed [F1] [origin: impl] [class: parser]\n", 1, 0, 1, 0, 0, []int{1}, map[string]int{"parser": 1}},
		// the rejections: not a heading, not a token of its own, not the form.
		{"four leading spaces are code, not a heading", "    " + heading(3, "F1", "impl", "parser"), 1, 0, 0, 0, 1, []int{}, map[string]int{}},
		{"seven hashes are not a heading", strings.Repeat("#", 7) + " F1 [origin: impl] [class: parser]\n", 1, 0, 0, 0, 1, []int{}, map[string]int{}},
		{"no space after the hashes is not a heading", "#F1 [origin: impl] [class: parser]\n", 1, 0, 0, 0, 1, []int{}, map[string]int{}},
		{"a class variant never counts", heading(3, "F1.2", "impl", "parser"), 1, 0, 0, 0, 1, []int{}, map[string]int{}},
		{"a number and a letter is another token", heading(3, "F1x", "impl", "parser"), 1, 0, 0, 0, 1, []int{}, map[string]int{}},
		{"a lowercase f1 never counts", heading(3, "f1", "impl", "parser"), 1, 0, 0, 0, 1, []int{}, map[string]int{}},
		{"F0 never counts", heading(3, "F0", "impl", "parser"), 1, 0, 0, 0, 1, []int{}, map[string]int{}},
		{"a bare F outside a heading never counts", "- F1 — a finding [origin: impl] [class: parser]\nThe fix for F2 [origin: brief] [class: parser] landed\n", 2, 0, 0, 0, 2, []int{}, map[string]int{}},
		{"a bare heading without an origin never counts", "### F1 — a finding [class: parser]\n", 1, 0, 0, 0, 1, []int{}, map[string]int{}},
		{"a bare heading without a class never counts", "### F1 — a finding [origin: impl]\n", 1, 0, 0, 0, 1, []int{}, map[string]int{}},
		{"a bare heading with an invalid class never counts", "### F1 — a finding [origin: impl] [class: Bad Slug]\n", 1, 0, 0, 0, 1, []int{}, map[string]int{}},
		{"a fenced bare heading never counts", "```\n" + heading(3, "F1", "impl", "parser") + "```\n", 1, 0, 0, 0, 1, []int{}, map[string]int{}},
		{"a bare heading in the Ruled out section never counts", "## Ruled out\n" + heading(3, "F1", "impl", "parser"), 1, 0, 0, 0, 1, []int{}, map[string]int{}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := FindingMarks(tt.text, header(tt.findings))
			if got.Brief != tt.brief || got.Impl != tt.impl || got.Unknown != tt.unknown || got.Unmarked != tt.unmarked {
				t.Fatalf("counts = {brief:%d impl:%d unknown:%d unmarked:%d}, want {brief:%d impl:%d unknown:%d unmarked:%d}", got.Brief, got.Impl, got.Unknown, got.Unmarked, tt.brief, tt.impl, tt.unknown, tt.unmarked)
			}
			if len(got.Numbers) != len(tt.numbers) {
				t.Fatalf("Numbers = %v, want %v", got.Numbers, tt.numbers)
			}
			for i, n := range tt.numbers {
				if got.Numbers[i] != n {
					t.Fatalf("Numbers = %v, want %v", got.Numbers, tt.numbers)
				}
			}
			if len(got.Classes) != len(tt.classes) {
				t.Fatalf("classes = %v, want %v", got.Classes, tt.classes)
			}
			for slug, want := range tt.classes {
				if got.Classes[slug] != want {
					t.Fatalf("class %q = %d, want %d (classes %v)", slug, got.Classes[slug], want, got.Classes)
				}
			}
		})
	}
}

// SOH-816 correction round 1, F2: the bare-heading number follows the ATX
// and token boundaries exactly — a tab after the hashes is a valid heading
// separator, the bare F<n> must be a token of its own (F1!, F1.foo, F1é and
// F1/F2 do not count), and a heading inside an HTML comment or a fenced
// block never counts (the shared section walker skips both).
func TestFindingMarksHeadingBoundary(t *testing.T) {
	header := func(findings int) *ReviewHeaderResult {
		return &ReviewHeaderResult{Findings: float64(findings), Severity: map[string]float64{"P0": 0, "P1": 0, "P2": 0, "P3": 0}, Verdict: "fail"}
	}
	heading := func(id, origin, class string) string {
		return "### " + id + " — a finding [origin: " + origin + "] [class: " + class + "]\n"
	}
	tests := []struct {
		name     string
		text     string
		findings int
		numbers  []int
	}{
		// F2.1: a tab after the hashes is the ATX separator.
		{"a tab after the hashes counts", "###\tF1 — a finding [origin: impl] [class: parser]\n", 1, []int{1}},
		{"spaces then a tab after the hashes count", "  ### \tF1 — a finding [origin: impl] [class: parser]\n", 1, []int{1}},
		// F2.2: the bare F<n> is a token of its own — punctuation, a
		// letter, an accent or a slash after it is another token.
		{"F1! is not the finding ID", heading("F1!", "impl", "parser"), 1, []int{}},
		{"F1.foo is not the finding ID", heading("F1.foo", "impl", "parser"), 1, []int{}},
		{"F1é is not the finding ID", heading("F1é", "impl", "parser"), 1, []int{}},
		{"F1/F2 is not the finding ID", heading("F1/F2", "impl", "parser"), 1, []int{}},
		{"F1_ is not the finding ID", heading("F1_", "impl", "parser"), 1, []int{}},
		// F2.3: the scanner\'s skips — a multi-line HTML comment hides its
		// lines and a fenced block is not content.
		{"a heading inside an HTML comment never counts", "<!--\n" + heading("F1", "impl", "parser") + "-->\n", 1, []int{}},
		{"a bracketed mark inside an HTML comment never counts", "<!--\n- [F1] [origin: impl] [class: parser] x\n-->\n", 1, []int{}},
		// round 2, F2: the comment's own text is hidden, so a mark that only
		// a one-line comment carries no longer counts.
		{"a one-line HTML comment hides its marks", "<!-- [F1] [origin: impl] [class: parser] -->\n", 1, []int{}},
		{"a fenced heading never counts", "```\n" + heading("F1", "impl", "parser") + "```\n", 1, []int{}},
		{"a heading and a real line are one finding", heading("F1", "impl", "parser") + "<!--\n" + heading("F1", "brief", "parser") + "-->\n", 1, []int{1}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := FindingMarks(tt.text, header(tt.findings))
			if len(got.Numbers) != len(tt.numbers) {
				t.Fatalf("Numbers = %v, want %v", got.Numbers, tt.numbers)
			}
			for i, n := range tt.numbers {
				if got.Numbers[i] != n {
					t.Fatalf("Numbers = %v, want %v", got.Numbers, tt.numbers)
				}
			}
			wantUnmarked := tt.findings - len(tt.numbers)
			if got.Unmarked != wantUnmarked {
				t.Fatalf("Unmarked = %d, want %d", got.Unmarked, wantUnmarked)
			}
		})
	}
}

// SOH-816 correction round 1, E1: FindingLines is the one finding
// recognizer — the lines FindingMarks counts, in report order, each number
// once from its first valid line, with the raw line text the consumers
// (the rounds ledger priority read) need.
func TestFindingLinesSharedRecognizer(t *testing.T) {
	text := "## Findings\n### F1 — bare [origin: impl] [class: parser] P3\n- [F2] [origin: brief] [class: doc-drift] P1 — bracketed\n### F1x — not [origin: impl] [class: parser]\n- [F1] [origin: unknown] [class: parser] duplicate\n"
	got := FindingLines(text)
	if len(got) != 2 {
		t.Fatalf("FindingLines = %+v, want the two valid lines", got)
	}
	if got[0].Number != 1 || !strings.HasPrefix(got[0].Line, "### F1 ") {
		t.Fatalf("first line = %+v, want F1 from the bare heading", got[0])
	}
	if got[1].Number != 2 || !strings.HasPrefix(got[1].Line, "- [F2] ") {
		t.Fatalf("second line = %+v, want F2 from the bracketed line", got[1])
	}
	// The same lines FindingMarks counts, and the empty report is empty.
	marks := FindingMarks(text, nil)
	if len(marks.Numbers) != len(got) {
		t.Fatalf("FindingMarks numbers %v != FindingLines %d lines", marks.Numbers, len(got))
	}
	if lines := FindingLines(""); len(lines) != 0 {
		t.Fatalf("FindingLines of the empty text = %v, want empty", lines)
	}
}

// SOH-816 correction round 2, F1: the bare heading number is a token of its
// own against every Unicode space — the ASCII space, the NBSP, the em space,
// the NEL and the vertical tab end it — while punctuation, letters, marks and
// the zero-width space keep it one token.
func TestFindingMarksUnicodeHeadingBoundary(t *testing.T) {
	header := func(findings int) *ReviewHeaderResult {
		return &ReviewHeaderResult{Findings: float64(findings), Severity: map[string]float64{"P0": 0, "P1": 0, "P2": 0, "P3": 0}, Verdict: "fail"}
	}
	heading := func(token, origin, class string) string {
		return "### " + token + " — a finding [origin: " + origin + "] [class: " + class + "]\n"
	}
	tests := []struct {
		name     string
		text     string
		findings int
		numbers  []int
	}{
		// F1.1: the four Unicode spaces the review named count, with the
		// ASCII space and the tab after the hashes as controls.
		{"an NBSP after F1 counts", heading("F1\u00a0", "impl", "parser"), 1, []int{1}},
		{"an em space after F1 counts", heading("F1\u2003", "impl", "parser"), 1, []int{1}},
		{"a NEL after F1 counts", heading("F1\u0085", "impl", "parser"), 1, []int{1}},
		{"a vertical tab after F1 counts", heading("F1\v", "impl", "parser"), 1, []int{1}},
		{"an ASCII space after F1 counts", heading("F1 ", "impl", "parser"), 1, []int{1}},
		{"a tab after the hashes counts", "###\tF1 — a finding [origin: impl] [class: parser]\n", 1, []int{1}},
		// the boundary still rejects everything that is not a space.
		{"F1! is not the finding ID", heading("F1!", "impl", "parser"), 1, []int{}},
		{"F1.foo is not the finding ID", heading("F1.foo", "impl", "parser"), 1, []int{}},
		{"F1é is not the finding ID", heading("F1é", "impl", "parser"), 1, []int{}},
		{"F1/F2 is not the finding ID", heading("F1/F2", "impl", "parser"), 1, []int{}},
		{"F1x is not the finding ID", heading("F1x", "impl", "parser"), 1, []int{}},
		{"a zero-width space after F1 is not the finding ID", heading("F1\u200b", "impl", "parser"), 1, []int{}},
		{"a soft hyphen after F1 is not the finding ID", heading("F1\u00ad", "impl", "parser"), 1, []int{}},
		// the shared recognizer reads the same numbers (checked after the
		// table below), so the ledger and wait see them too.
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := FindingMarks(tt.text, header(tt.findings))
			if len(got.Numbers) != len(tt.numbers) {
				t.Fatalf("Numbers = %v, want %v", got.Numbers, tt.numbers)
			}
			for i, n := range tt.numbers {
				if got.Numbers[i] != n {
					t.Fatalf("Numbers = %v, want %v", got.Numbers, tt.numbers)
				}
			}
			if want := tt.findings - len(tt.numbers); got.Unmarked != want {
				t.Fatalf("Unmarked = %d, want %d", got.Unmarked, want)
			}
		})
	}
	if lines := FindingLines(heading("F1\u00a0", "impl", "parser")); len(lines) != 1 || lines[0].Number != 1 {
		t.Fatalf("FindingLines = %+v, want the one F1 line of the NBSP heading", lines)
	}
}

// SOH-816 correction round 2, F2: the comment skip hides only the text
// inside <!-- … --> — the visible text before and after a comment on one
// line is still read, a line wholly inside a multi-line comment stays
// hidden, and a comment span before a bare heading keeps it from being the
// line's heading.
func TestFindingMarksCommentSpanBoundary(t *testing.T) {
	header := func(findings int) *ReviewHeaderResult {
		return &ReviewHeaderResult{Findings: float64(findings), Severity: map[string]float64{"P0": 0, "P1": 0, "P2": 0, "P3": 0}, Verdict: "fail"}
	}
	heading := "### F1 — a finding [origin: impl] [class: parser]\n"
	bracketed := "- [F1] [origin: impl] [class: parser] a finding line\n"
	tests := []struct {
		name     string
		text     string
		findings int
		numbers  []int
	}{
		// F2.1: the visible text around a comment is read.
		{"a bracketed mark before a same-line comment counts", strings.TrimSuffix(bracketed, "\n") + " <!-- note -->\n", 1, []int{1}},
		{"a heading with a trailing comment counts", "### F1 — a finding [origin: impl] [class: parser] <!-- note -->\n", 1, []int{1}},
		{"a mark after a comment that closes counts", "<!--\nnote\n--> " + bracketed, 1, []int{1}},
		{"a mark after a comment that opens and closes counts", "<!-- note --> " + bracketed, 1, []int{1}},
		{"two comments on one line hide only their spans", "<!-- a --> <!-- b --> " + bracketed, 1, []int{1}},
		// F2.2: the comment text itself stays hidden.
		{"a line wholly inside a multi-line comment stays hidden", "<!--\n" + heading + "-->\n", 1, []int{}},
		{"a bracketed line wholly inside a comment stays hidden", "<!--\n" + bracketed + "-->\n", 1, []int{}},
		{"a one-line comment hides its own marks", "<!-- " + strings.TrimSuffix(bracketed, "\n") + " -->\n", 1, []int{}},
		{"marks inside a comment span never count", "- x <!-- [F1] [origin: impl] [class: parser] --> [F2] [origin: brief] [class: doc-drift]\n", 2, []int{2}},
		{"an unterminated comment hides the rest of its line", "### F1 — a finding <!-- note\n[origin: impl] [class: parser]\n", 1, []int{}},
		// a comment before the hashes keeps the bare number from being the
		// heading of the line.
		{"a comment before a bare heading is not a heading", "<!-- note --> " + heading, 1, []int{}},
		{"two comments before a bare heading are not a heading", "<!-- a --> <!-- b --> " + heading, 1, []int{}},
		// SOH-816 review round 3 F1: a carried comment that closes before a
		// bare heading still masks its prefix, and a second comment that
		// opens on a closing line stays open.
		{"a carried close before a bare heading is not a heading", "<!--\n--> " + heading, 1, []int{}},
		{"a carried close with no space before a bare heading is not a heading", "<!--\n-->" + heading, 1, []int{}},
		{"a second unclosed comment after a closed one hides the next line", "<!-- a --> <!-- b\n" + heading + "-->\n", 1, []int{}},
		{"a second unclosed comment after a carried close hides the next line", "<!--\n--> <!-- b\n" + heading + "-->\n", 1, []int{}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := FindingMarks(tt.text, header(tt.findings))
			if len(got.Numbers) != len(tt.numbers) {
				t.Fatalf("Numbers = %v, want %v", got.Numbers, tt.numbers)
			}
			for i, n := range tt.numbers {
				if got.Numbers[i] != n {
					t.Fatalf("Numbers = %v, want %v", got.Numbers, tt.numbers)
				}
			}
			if want := tt.findings - len(tt.numbers); got.Unmarked != want {
				t.Fatalf("Unmarked = %d, want %d", got.Unmarked, want)
			}
		})
	}
}
