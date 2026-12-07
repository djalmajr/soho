package reportscan

import (
	"fmt"
	"slices"
	"strings"
	"testing"
)

// cvID builds an expected identifier from its canonical spelling.
func cvID(id string) ClassVariantID {
	var finding, variant int
	if _, err := fmt.Sscanf(id, "F%d.%d", &finding, &variant); err != nil {
		panic(err)
	}
	return ClassVariantID{Finding: finding, Variant: variant}
}

// cvSection wraps evidence lines in the level-two section heading.
func cvSection(lines ...string) string {
	return "## Class variant evidence\n" + strings.Join(lines, "\n") + "\n"
}

// cvOtherLines builds n valid evidence lines of unrelated variants.
func cvOtherLines(n int) []string {
	lines := make([]string, n)
	for i := range lines {
		lines[i] = fmt.Sprintf("- F9.%d: `Other%d`", i+1, i+1)
	}
	return lines
}

// TestClassVariantEvidence covers the report parser of SOH-534: the exact
// entry grammar, canonical IDs, the section bounds (headings, fences and HTML
// comments), malformed and duplicate lines, and legacy or missing sections.
func TestClassVariantEvidence(t *testing.T) {
	tests := []struct {
		name       string
		text       string
		found      bool
		entries    []ClassVariantEntry
		malformed  []int
		duplicates []int
		truncated  bool
	}{
		{
			name: "absent section",
			text: "# Report\n\n- F1.1: `TestA`\n",
		},
		{
			name: "legacy brief-style Class variants is not evidence",
			text: "## Class variants\n- F1.1: scenario\n- F2.1: another\n",
		},
		{
			name:    "empty section is found",
			text:    "## Class variant evidence\n\n",
			found:   true,
			entries: []ClassVariantEntry{},
		},
		{
			name:  "valid entries keep report order",
			text:  cvSection("- F2.10: `TestB`", "- F1.1: `TestA/sub`"),
			found: true,
			entries: []ClassVariantEntry{
				{ID: cvID("F2.10"), Test: "TestB", Line: 2},
				{ID: cvID("F1.1"), Test: "TestA/sub", Line: 3},
			},
		},
		{
			name:  "heading is case-insensitive and may close with hashes",
			text:  "## CLASS VARIANT EVIDENCE ##\n- F1.1: `TestA`\n",
			found: true,
			entries: []ClassVariantEntry{
				{ID: cvID("F1.1"), Test: "TestA", Line: 2},
			},
		},
		{
			name: "heading extension does not open the section",
			text: "## Class variant evidence: F1\n- F1.1: `TestA`\n",
		},
		{
			name: "level-three heading does not open the section",
			text: "### Class variant evidence\n- F1.1: `TestA`\n",
		},
		{
			name: "heading inside a comment does not open the section",
			text: "<!--\n## Class variant evidence\n- F1.1: `TestA`\n-->\n",
		},
		{
			name: "fenced heading and entries are examples",
			text: "```\n## Class variant evidence\n```\n- F1.1: `TestA`\n",
		},
		{
			name:  "fenced entries inside the section are examples",
			text:  "## Class variant evidence\n```\n- F1.1: `TestA`\n```\n- F2.1: `TestB`\n",
			found: true,
			entries: []ClassVariantEntry{
				{ID: cvID("F2.1"), Test: "TestB", Line: 5},
			},
		},
		{
			name:  "entries inside an HTML comment are hidden",
			text:  "## Class variant evidence\n<!--\n- F1.1: `TestA`\n-->\n- F2.1: `TestB`\n",
			found: true,
			entries: []ClassVariantEntry{
				{ID: cvID("F2.1"), Test: "TestB", Line: 5},
			},
		},
		{
			name: "malformed lines are numbered and table separators skipped",
			text: "## Class variant evidence\n" +
				"- F1.1 `TestA`\n" + // no colon
				"- F1.1: TestA\n" + // no backticks
				"- f1.1: `TestA`\n" + // lowercase id
				"- F0.1: `TestA`\n" + // zero
				"- F01.1: `TestA`\n" + // leading zero
				"- F1.1: ``\n" + // empty name
				"- F1.1: `Test A`\n" + // whitespace in the name
				"* F1.1: `TestA`\n" + // star bullet
				"1. F1.1: `TestA`\n" + // ordered item
				"| --- | --- |\n" + // structural row: skipped
				"| F1.1 | `TestA` |\n", // table row
			found:     true,
			entries:   []ClassVariantEntry{},
			malformed: []int{2, 3, 4, 5, 6, 7, 8, 9, 10, 12},
		},
		{
			name:      "trailing text after the name is malformed",
			text:      "## Class variant evidence\n- F1.1: `TestA` (fixed)\n",
			found:     true,
			entries:   []ClassVariantEntry{},
			malformed: []int{2},
		},
		{
			name:  "duplicate ID keeps both entries and numbers the repeat",
			text:  cvSection("- F1.1: `TestA`", "- F1.1: `TestB`", "- F1.2: `TestB`"),
			found: true,
			entries: []ClassVariantEntry{
				{ID: cvID("F1.1"), Test: "TestA", Line: 2},
				{ID: cvID("F1.1"), Test: "TestB", Line: 3},
				{ID: cvID("F1.2"), Test: "TestB", Line: 4},
			},
			duplicates: []int{3},
		},
		{
			name:  "next level-two heading ends the section",
			text:  "## Class variant evidence\n- F1.1: `TestA`\n## Other\n- F2.1: `TestB`\n",
			found: true,
			entries: []ClassVariantEntry{
				{ID: cvID("F1.1"), Test: "TestA", Line: 2},
			},
		},
		{
			name:  "level-one heading ends the section",
			text:  "## Class variant evidence\n- F1.1: `TestA`\n# Top\n- F2.1: `TestB`\n",
			found: true,
			entries: []ClassVariantEntry{
				{ID: cvID("F1.1"), Test: "TestA", Line: 2},
			},
		},
		{
			name:  "level-three heading stays inside the section",
			text:  "## Class variant evidence\n- F1.1: `TestA`\n### Deep\n- F1.2: `TestC`\n## Other\n- F2.1: `TestB`\n",
			found: true,
			entries: []ClassVariantEntry{
				{ID: cvID("F1.1"), Test: "TestA", Line: 2},
				{ID: cvID("F1.2"), Test: "TestC", Line: 4},
			},
		},
		{
			name:  "CRLF lines are read",
			text:  "## Class variant evidence\r\n- F1.1: `TestA`\r\n",
			found: true,
			entries: []ClassVariantEntry{
				{ID: cvID("F1.1"), Test: "TestA", Line: 2},
			},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := ClassVariantEvidence(tc.text)
			if got.Found != tc.found {
				t.Fatalf("Found = %v, want %v", got.Found, tc.found)
			}
			if !slices.Equal(got.Entries, tc.entries) {
				t.Fatalf("Entries = %v, want %v", got.Entries, tc.entries)
			}
			if !slices.Equal(got.Malformed, tc.malformed) {
				t.Fatalf("Malformed = %v, want %v", got.Malformed, tc.malformed)
			}
			if !slices.Equal(got.Duplicates, tc.duplicates) {
				t.Fatalf("Duplicates = %v, want %v", got.Duplicates, tc.duplicates)
			}
			if got.Truncated != tc.truncated {
				t.Fatalf("Truncated = %v, want %v", got.Truncated, tc.truncated)
			}
		})
	}
}

// TestClassVariantEvidenceCommentFenceOrder keeps the two excluded contexts
// independent: a fence marker inside an HTML comment is inert, and a comment
// opener inside a fence is inert.
func TestClassVariantEvidenceCommentFenceOrder(t *testing.T) {
	tests := []struct {
		name    string
		text    string
		entries []ClassVariantEntry
	}{
		{
			name: "fence inside a comment does not hide the evidence after it",
			text: "## Class variant evidence\n<!--\n```\n-->\n- F1.1: `TestA`\n",
			entries: []ClassVariantEntry{
				{ID: cvID("F1.1"), Test: "TestA", Line: 5},
			},
		},
		{
			name: "comment opener inside a fence stays inert",
			text: "## Class variant evidence\n```\n<!--\n- F9.9: `Fenced`\n```\n- F1.1: `Real`\n",
			entries: []ClassVariantEntry{
				{ID: cvID("F1.1"), Test: "Real", Line: 6},
			},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := ClassVariantEvidence(tc.text)
			if !got.Found {
				t.Fatalf("Found = false, want true")
			}
			if !slices.Equal(got.Entries, tc.entries) {
				t.Fatalf("Entries = %v, want %v", got.Entries, tc.entries)
			}
		})
	}
}

// TestClassVariantEvidenceIndentedCode covers the F1 class: four or more
// columns of leading whitespace (a tab counting to the next stop, so a tab
// after one to three spaces too) is Markdown indented code for this grammar.
// It never opens or closes a section, never counts as an attempted entry and
// never opens a comment; zero to three spaces stay ordinary markup.
func TestClassVariantEvidenceIndentedCode(t *testing.T) {
	t.Run("heading_indented_is_code", func(t *testing.T) {
		for _, text := range []string{
			"    ## Class variant evidence\n- F1.1: `TestA`\n",
			"\t## Class variant evidence\n- F1.1: `TestA`\n",
			"  \t## Class variant evidence\n- F1.1: `TestA`\n",
		} {
			if got := ClassVariantEvidence(text); got.Found || len(got.Entries) != 0 {
				t.Fatalf("indented heading opened evidence: %+v", got)
			}
		}
		got := ClassVariantEvidence("   ## Class variant evidence\n   - F1.1: `TestA`\n")
		if !got.Found || !slices.Equal(got.Entries, []ClassVariantEntry{{ID: cvID("F1.1"), Test: "TestA", Line: 2}}) {
			t.Fatalf("three-space heading = %+v, want the section and its entry", got)
		}
	})
	t.Run("indented_heading_does_not_close", func(t *testing.T) {
		for _, text := range []string{
			"## Class variant evidence\n    ## Other\n- F1.1: `TestA`\n",
			"## Class variant evidence\n\t## Other\n- F1.1: `TestA`\n",
		} {
			got := ClassVariantEvidence(text)
			if !got.Found || !slices.Equal(got.Entries, []ClassVariantEntry{{ID: cvID("F1.1"), Test: "TestA", Line: 3}}) {
				t.Fatalf("indented heading closed the section: %+v", got)
			}
		}
	})
	t.Run("indented_citation_neither_covers_nor_consumes_inventory", func(t *testing.T) {
		indented := ClassVariantEvidence(cvSection("    - F1.1: `TestA`"))
		if len(indented.Entries) != 0 || len(indented.Malformed) != 0 {
			t.Fatalf("indented citation was read as an entry: %+v", indented)
		}
		if cover := indented.Coverage(1, []ClassVariantID{cvID("F1.1")}); cover.State != ClassVariantsIncomplete || !slices.Equal(cover.Missing, []ClassVariantID{cvID("F1.1")}) {
			t.Fatalf("indented citation covered a variant: %+v", cover)
		}
		// 64 indented citations must not fill the 64-attempt inventory: the
		// real entry after them is still read.
		text := cvSection(append(slices.Repeat([]string{"    - F9.9: `Filler`"}, 64), "- F1.1: `TestA`")...)
		got := ClassVariantEvidence(text)
		if got.Truncated || !slices.Equal(got.Entries, []ClassVariantEntry{{ID: cvID("F1.1"), Test: "TestA", Line: 66}}) {
			t.Fatalf("indented citations consumed the inventory: truncated=%v entries=%v", got.Truncated, got.Entries)
		}
		if cover := ClassVariantEvidence(cvSection("   - F1.1: `TestA`")).Coverage(1, []ClassVariantID{cvID("F1.1")}); cover.State != ClassVariantsComplete {
			t.Fatalf("three-space citation did not cover: %+v", cover)
		}
	})
	t.Run("indented_comment_opener_is_code", func(t *testing.T) {
		got := ClassVariantEvidence("## Class variant evidence\n    <!--\n- F1.1: `TestA`\n-->\n- F2.1: `TestB`\n")
		if !slices.Equal(got.Entries, []ClassVariantEntry{
			{ID: cvID("F1.1"), Test: "TestA", Line: 3},
			{ID: cvID("F2.1"), Test: "TestB", Line: 5},
		}) {
			t.Fatalf("indented comment opener hid evidence: %+v", got)
		}
	})
}

// TestClassVariantEvidenceCommentTransitions covers the F2 class: every
// open/close marker of a line is tracked, not only the first one, so a close
// followed by another opener keeps the next line hidden, while completely
// closed comments leave the following evidence visible. A closing marker of an
// already-active comment may be indented, and comment-only content never
// opens or closes a section.
func TestClassVariantEvidenceCommentTransitions(t *testing.T) {
	tests := []struct {
		name    string
		text    string
		found   bool
		entries []ClassVariantEntry
	}{
		{
			name:  "closed_then_reopened_comment_hides_next_line",
			text:  "## Class variant evidence\n<!-- first --> <!-- second\n- F1.1: `Hidden`\n-->\n- F2.1: `Visible`\n",
			found: true,
			entries: []ClassVariantEntry{
				{ID: cvID("F2.1"), Test: "Visible", Line: 5},
			},
		},
		{
			name:  "close_then_reopen_hides_next_line",
			text:  "## Class variant evidence\n<!-- open\n--> <!-- again\n- F1.1: `Hidden`\n-->\n- F2.1: `Visible`\n",
			found: true,
			entries: []ClassVariantEntry{
				{ID: cvID("F2.1"), Test: "Visible", Line: 6},
			},
		},
		{
			name:  "two_comments_closed_on_one_line_keep_evidence",
			text:  "## Class variant evidence\n<!-- one --> <!-- two -->\n- F1.1: `Visible`\n",
			found: true,
			entries: []ClassVariantEntry{
				{ID: cvID("F1.1"), Test: "Visible", Line: 3},
			},
		},
		{
			name:  "close_of_an_open_comment_then_another_closed_one",
			text:  "## Class variant evidence\n<!-- one\n--> <!-- two -->\n- F1.1: `Visible`\n",
			found: true,
			entries: []ClassVariantEntry{
				{ID: cvID("F1.1"), Test: "Visible", Line: 4},
			},
		},
		{
			name:  "indented_close_inside_comment_is_found",
			text:  "## Class variant evidence\n<!-- open\n    -->\n- F1.1: `Visible`\n",
			found: true,
			entries: []ClassVariantEntry{
				{ID: cvID("F1.1"), Test: "Visible", Line: 4},
			},
		},
		{
			name: "comment_only_heading_does_not_open_a_section",
			text: "<!-- ## Class variant evidence -->\n- F1.1: `TestA`\n",
		},
		{
			name:  "comment_only_heading_does_not_close_a_section",
			text:  "## Class variant evidence\n<!-- ## Other -->\n- F1.1: `TestA`\n",
			found: true,
			entries: []ClassVariantEntry{
				{ID: cvID("F1.1"), Test: "TestA", Line: 3},
			},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := ClassVariantEvidence(tc.text)
			if got.Found != tc.found {
				t.Fatalf("Found = %v, want %v", got.Found, tc.found)
			}
			if !slices.Equal(got.Entries, tc.entries) {
				t.Fatalf("Entries = %v, want %v", got.Entries, tc.entries)
			}
		})
	}
}

// TestClassVariantEvidenceInventoryBound covers the 64-attempt bound: exactly
// 64 entries are complete, the 65th only sets truncation, and after the bound
// no further line is recorded as valid, malformed or duplicate.
func TestClassVariantEvidenceInventoryBound(t *testing.T) {
	entries := func(n int) []string {
		lines := make([]string, n)
		for i := range lines {
			lines[i] = fmt.Sprintf("- F1.%d: `Test%d`", i+1, i+1)
		}
		return lines
	}
	exact := ClassVariantEvidence(cvSection(entries(64)...))
	if exact.Truncated || len(exact.Entries) != 64 || len(exact.Malformed) != 0 {
		t.Fatalf("64 attempts: truncated=%v entries=%d malformed=%v", exact.Truncated, len(exact.Entries), exact.Malformed)
	}
	over := ClassVariantEvidence(cvSection(append(entries(64), "- F2.1: `TestExtra`")...))
	if !over.Truncated || len(over.Entries) != 64 {
		t.Fatalf("65 attempts: truncated=%v entries=%d", over.Truncated, len(over.Entries))
	}
	// The 65th line and later ones are not recorded whatever their kind.
	mixed := ClassVariantEvidence(cvSection(append(entries(63),
		"- F9.9 broken",   // 64th attempt: malformed, recorded
		"- F1.1: `Again`", // 65th: duplicate form, not recorded
		"- F8.8: `Late`",  // 66th: valid form, not recorded
	)...))
	if !mixed.Truncated || len(mixed.Entries) != 63 {
		t.Fatalf("mixed bound: truncated=%v entries=%d", mixed.Truncated, len(mixed.Entries))
	}
	if !slices.Equal(mixed.Malformed, []int{65}) {
		t.Fatalf("mixed bound malformed = %v, want [65]", mixed.Malformed)
	}
	if len(mixed.Duplicates) != 0 {
		t.Fatalf("mixed bound duplicates = %v, want none", mixed.Duplicates)
	}
}

// TestClassVariantCoverage covers the SOH-534 coverage comparison for one
// finding: complete and incomplete coverage, no required IDs, distinct
// subtests of one function, repeated names, ambiguous duplicates, unexpected
// IDs, another finding's evidence, a truncated inventory and malformed lines.
func TestClassVariantCoverage(t *testing.T) {
	tests := []struct {
		name      string
		text      string
		finding   int
		expected  []ClassVariantID
		state     ClassVariantCoverageState
		covered   int
		missing   []ClassVariantID
		ambiguous []ClassVariantID
		repeated  []ClassVariantID
		truncated bool
	}{
		{
			name:     "no required IDs is not complete coverage",
			text:     cvSection("- F1.1: `TestA`"),
			finding:  1,
			expected: nil,
			state:    ClassVariantsNotRequired,
		},
		{
			name:     "no section and no required IDs",
			finding:  1,
			expected: nil,
			state:    ClassVariantsNotRequired,
		},
		{
			name:     "single variant complete",
			text:     cvSection("- F1.1: `TestA`"),
			finding:  1,
			expected: []ClassVariantID{cvID("F1.1")},
			state:    ClassVariantsComplete,
			covered:  1,
		},
		{
			name:     "distinct subtests under one function complete",
			text:     cvSection("- F1.1: `TestA/case_a`", "- F1.2: `TestA/case_b`"),
			finding:  1,
			expected: []ClassVariantID{cvID("F1.1"), cvID("F1.2")},
			state:    ClassVariantsComplete,
			covered:  2,
		},
		{
			name:     "missing variant is incomplete",
			text:     cvSection("- F1.1: `TestA`"),
			finding:  1,
			expected: []ClassVariantID{cvID("F1.1"), cvID("F1.2")},
			state:    ClassVariantsIncomplete,
			covered:  1,
			missing:  []ClassVariantID{cvID("F1.2")},
		},
		{
			name:     "missing section with expected IDs is incomplete",
			text:     "# Report\n",
			finding:  1,
			expected: []ClassVariantID{cvID("F1.1")},
			state:    ClassVariantsIncomplete,
			missing:  []ClassVariantID{cvID("F1.1")},
		},
		{
			name:     "one repeated name cannot prove distinct variants",
			text:     cvSection("- F1.1: `TestA`", "- F1.2: `TestA`"),
			finding:  1,
			expected: []ClassVariantID{cvID("F1.1"), cvID("F1.2")},
			state:    ClassVariantsIncomplete,
			repeated: []ClassVariantID{cvID("F1.1"), cvID("F1.2")},
		},
		{
			name:     "a repeated name leaves the other variant covered",
			text:     cvSection("- F1.1: `TestA`", "- F1.2: `TestA`", "- F1.3: `TestB`"),
			finding:  1,
			expected: []ClassVariantID{cvID("F1.1"), cvID("F1.2"), cvID("F1.3")},
			state:    ClassVariantsIncomplete,
			covered:  1,
			repeated: []ClassVariantID{cvID("F1.1"), cvID("F1.2")},
		},
		{
			name:      "duplicate ID is ambiguous even with one name",
			text:      cvSection("- F1.1: `TestA`", "- F1.1: `TestA`"),
			finding:   1,
			expected:  []ClassVariantID{cvID("F1.1")},
			state:     ClassVariantsIncomplete,
			ambiguous: []ClassVariantID{cvID("F1.1")},
		},
		{
			name:     "unexpected ID cannot fill a missing variant",
			text:     cvSection("- F1.1: `TestA`", "- F1.3: `TestB`"),
			finding:  1,
			expected: []ClassVariantID{cvID("F1.1"), cvID("F1.2")},
			state:    ClassVariantsIncomplete,
			covered:  1,
			missing:  []ClassVariantID{cvID("F1.2")},
		},
		{
			name:     "another finding's duplicates and repeats do not affect this one",
			text:     cvSection("- F1.1: `TestA`", "- F1.2: `TestB`", "- F2.1: `TestC`", "- F2.1: `TestC`", "- F2.2: `TestC`"),
			finding:  1,
			expected: []ClassVariantID{cvID("F1.1"), cvID("F1.2")},
			state:    ClassVariantsComplete,
			covered:  2,
		},
		{
			name:     "the same name in another finding is not a repeat",
			text:     cvSection("- F1.1: `TestA`", "- F2.1: `TestA`"),
			finding:  1,
			expected: []ClassVariantID{cvID("F1.1")},
			state:    ClassVariantsComplete,
			covered:  1,
		},
		{
			name:      "truncated inventory cannot prove complete coverage",
			text:      cvSection(append([]string{"- F1.1: `TestA`"}, cvOtherLines(64)...)...),
			finding:   1,
			expected:  []ClassVariantID{cvID("F1.1")},
			state:     ClassVariantsIncomplete,
			covered:   1,
			truncated: true,
		},
		{
			name:     "malformed lines do not affect coverage",
			text:     cvSection("- F1.1: `TestA`", "- F1.1 broken"),
			finding:  1,
			expected: []ClassVariantID{cvID("F1.1")},
			state:    ClassVariantsComplete,
			covered:  1,
		},
		{
			name:     "expected IDs of another finding are ignored",
			text:     cvSection("- F2.1: `TestA`"),
			finding:  1,
			expected: []ClassVariantID{cvID("F2.1")},
			state:    ClassVariantsNotRequired,
		},
		{
			name:     "repeated expected IDs are one variant",
			text:     cvSection("- F1.1: `TestA`"),
			finding:  1,
			expected: []ClassVariantID{cvID("F1.1"), cvID("F1.1")},
			state:    ClassVariantsComplete,
			covered:  1,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := ClassVariantEvidence(tc.text).Coverage(tc.finding, tc.expected)
			if got.State != tc.state {
				t.Fatalf("State = %v, want %v", got.State, tc.state)
			}
			if got.Covered != tc.covered {
				t.Fatalf("Covered = %d, want %d", got.Covered, tc.covered)
			}
			if !slices.Equal(got.Missing, tc.missing) {
				t.Fatalf("Missing = %v, want %v", got.Missing, tc.missing)
			}
			if !slices.Equal(got.Ambiguous, tc.ambiguous) {
				t.Fatalf("Ambiguous = %v, want %v", got.Ambiguous, tc.ambiguous)
			}
			if !slices.Equal(got.Repeated, tc.repeated) {
				t.Fatalf("Repeated = %v, want %v", got.Repeated, tc.repeated)
			}
			if got.Truncated != tc.truncated {
				t.Fatalf("Truncated = %v, want %v", got.Truncated, tc.truncated)
			}
		})
	}
}
