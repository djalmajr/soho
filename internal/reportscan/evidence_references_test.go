package reportscan

import (
	"fmt"
	"reflect"
	"strings"
	"testing"
)

func testEvidenceReference(path string, line int, test string, reportLine int) EvidenceReference {
	return EvidenceReference{Kind: "test", Path: path, Line: line, Test: test, ReportLine: reportLine}
}

func mutationEvidenceReference(path string, line, reportLine int) EvidenceReference {
	return EvidenceReference{Kind: "mutation", Path: path, Line: line, ReportLine: reportLine}
}

// TestEvidenceReferences covers the explicit reference forms, the section
// boundaries, CRLF, wrong-section markers, legacy prose, fences and comments,
// malformed entries and exact one-based report lines.
func TestEvidenceReferences(t *testing.T) {
	tests := []struct {
		name string
		text string
		want EvidenceReferenceSet
	}{
		{
			name: "empty report",
			text: "",
			want: EvidenceReferenceSet{},
		},
		{
			name: "legacy prose without explicit references",
			text: "## Tests and checks\n\nRan go test ./internal/reportscan: PASS\n\n## Mutations\n\nOne mutation killed by TestEvidenceReferences.\n",
			want: EvidenceReferenceSet{},
		},
		{
			name: "reference without a section is ignored",
			text: "# Report\n\n- Test reference: `a_test.go:1` → `TestA`\n",
			want: EvidenceReferenceSet{},
		},
		{
			name: "test reference",
			text: "## Tests and checks\n\n- Test reference: `internal/reportscan/evidence_references_test.go:42` → `TestEvidenceReferences`\n",
			want: EvidenceReferenceSet{References: []EvidenceReference{
				testEvidenceReference("internal/reportscan/evidence_references_test.go", 42, "TestEvidenceReferences", 3),
			}},
		},
		{
			name: "mutation reference",
			text: "## Mutations\n\n- Mutation reference: `internal/reportscan/evidence_references.go:64`\n",
			want: EvidenceReferenceSet{References: []EvidenceReference{
				mutationEvidenceReference("internal/reportscan/evidence_references.go", 64, 3),
			}},
		},
		{
			name: "both sections keep report order",
			text: "## Mutations\n- Mutation reference: `a.go:2`\n## Tests and checks\n- Test reference: `a_test.go:1` → `TestA`\n",
			want: EvidenceReferenceSet{References: []EvidenceReference{
				mutationEvidenceReference("a.go", 2, 2),
				testEvidenceReference("a_test.go", 1, "TestA", 4),
			}},
		},
		{
			name: "two test sections",
			text: "## Tests and checks\n- Test reference: `a_test.go:1` → `TestA`\n## Tests and checks\n- Test reference: `b_test.go:2` → `TestB`\n",
			want: EvidenceReferenceSet{References: []EvidenceReference{
				testEvidenceReference("a_test.go", 1, "TestA", 2),
				testEvidenceReference("b_test.go", 2, "TestB", 4),
			}},
		},
		{
			name: "crlf lines",
			text: "## Tests and checks\r\n\r\n- Test reference: `a_test.go:7` → `TestA`\r\n",
			want: EvidenceReferenceSet{References: []EvidenceReference{
				testEvidenceReference("a_test.go", 7, "TestA", 3),
			}},
		},
		{
			name: "heading titles are case-insensitive",
			text: "## TESTS AND CHECKS\n- Test reference: `a_test.go:1` → `TestA`\n## mutations\n- Mutation reference: `a.go:2`\n",
			want: EvidenceReferenceSet{References: []EvidenceReference{
				testEvidenceReference("a_test.go", 1, "TestA", 2),
				mutationEvidenceReference("a.go", 2, 4),
			}},
		},
		{
			name: "heading closing sequence",
			text: "## Tests and checks ##\n- Test reference: `a_test.go:1` → `TestA`\n",
			want: EvidenceReferenceSet{References: []EvidenceReference{
				testEvidenceReference("a_test.go", 1, "TestA", 2),
			}},
		},
		{
			name: "nested heading ends the section",
			text: "## Tests and checks\n- Test reference: `a_test.go:1` → `TestA`\n### Details\n- Test reference: `b_test.go:2` → `TestB`\n",
			want: EvidenceReferenceSet{References: []EvidenceReference{
				testEvidenceReference("a_test.go", 1, "TestA", 2),
			}},
		},
		{
			name: "next h2 ends the section",
			text: "## Tests and checks\n- Test reference: `a_test.go:1` → `TestA`\n## Other\n- Test reference: `b_test.go:2` → `TestB`\n",
			want: EvidenceReferenceSet{References: []EvidenceReference{
				testEvidenceReference("a_test.go", 1, "TestA", 2),
			}},
		},
		{
			name: "h1 ends the section",
			text: "## Mutations\n- Mutation reference: `a.go:1`\n# Top\n- Mutation reference: `b.go:2`\n",
			want: EvidenceReferenceSet{References: []EvidenceReference{
				mutationEvidenceReference("a.go", 1, 2),
			}},
		},
		{
			name: "setext title does not end the section",
			text: "## Tests and checks\n- Test reference: `a_test.go:1` → `TestA`\nSub\n---\n- Test reference: `b_test.go:2` → `TestB`\n",
			want: EvidenceReferenceSet{References: []EvidenceReference{
				testEvidenceReference("a_test.go", 1, "TestA", 2),
				testEvidenceReference("b_test.go", 2, "TestB", 5),
			}},
		},
		{
			name: "indented heading does not start the section",
			text: " ## Tests and checks\n- Test reference: `a_test.go:1` → `TestA`\n",
			want: EvidenceReferenceSet{},
		},
		{
			name: "level three heading does not start the section",
			text: "### Tests and checks\n- Test reference: `a_test.go:1` → `TestA`\n",
			want: EvidenceReferenceSet{},
		},
		{
			name: "test marker under mutations is ignored",
			text: "## Mutations\n- Test reference: `a_test.go:1` → `TestA`\n",
			want: EvidenceReferenceSet{},
		},
		{
			name: "mutation marker under tests is ignored",
			text: "## Tests and checks\n- Mutation reference: `a.go:1`\n",
			want: EvidenceReferenceSet{},
		},
		{
			name: "quoted, indented and prose lines are ignored",
			text: "## Tests and checks\n> - Test reference: `a_test.go:1` → `TestA`\n - Test reference: `b_test.go:2` → `TestB`\n    - Test reference: `c_test.go:3` → `TestC`\nPlain prose: - Test reference: `d_test.go:4` → `TestD`\n",
			want: EvidenceReferenceSet{},
		},
		{
			name: "fenced examples are ignored",
			text: "## Tests and checks\n```\n- Test reference: `a_test.go:1` → `TestA`\n```\n~~~md\n- Test reference: `b_test.go:2` → `TestB`\n~~~\n- Test reference: `c_test.go:3` → `TestC`\n",
			want: EvidenceReferenceSet{References: []EvidenceReference{
				testEvidenceReference("c_test.go", 3, "TestC", 8),
			}},
		},
		{
			name: "fenced heading does not end the section",
			text: "## Tests and checks\n```\n## Mutations\n```\n- Test reference: `a_test.go:1` → `TestA`\n",
			want: EvidenceReferenceSet{References: []EvidenceReference{
				testEvidenceReference("a_test.go", 1, "TestA", 5),
			}},
		},
		{
			name: "html comments are ignored",
			text: "## Tests and checks\n<!--\n- Test reference: `a_test.go:1` → `TestA`\n-->\n<!-- - Test reference: `b_test.go:2` → `TestB` -->\n- Test reference: `c_test.go:3` → `TestC`\n",
			want: EvidenceReferenceSet{References: []EvidenceReference{
				testEvidenceReference("c_test.go", 3, "TestC", 6),
			}},
		},
		{
			name: "heading inside a comment does not start a section",
			text: "<!--\n## Mutations\n-->\n- Mutation reference: `a.go:1`\n",
			want: EvidenceReferenceSet{},
		},
		{
			name: "fence inside a comment cannot hide a later reference",
			text: "## Mutations\n<!--\n```\n-->\n- Mutation reference: `a.go:1`\n",
			want: EvidenceReferenceSet{References: []EvidenceReference{
				mutationEvidenceReference("a.go", 1, 5),
			}},
		},
		{
			name: "a fence marker on the comment closing line is inert",
			text: "## Mutations\n<!--\n~~~ -->\n- Mutation reference: `a.go:1`\n",
			want: EvidenceReferenceSet{References: []EvidenceReference{
				mutationEvidenceReference("a.go", 1, 4),
			}},
		},
		{
			name: "comment inside a fence cannot hide a later reference",
			text: "## Mutations\n```\n<!--\n```\n- Mutation reference: `a.go:1`\n",
			want: EvidenceReferenceSet{References: []EvidenceReference{
				mutationEvidenceReference("a.go", 1, 5),
			}},
		},
		{
			name: "valid and malformed in report order",
			text: "## Tests and checks\n- Test reference: `a_test.go:1` → `TestA`\n- Test reference: broken\n- Test reference: `b_test.go:2` → `TestB`\n",
			want: EvidenceReferenceSet{
				References: []EvidenceReference{
					testEvidenceReference("a_test.go", 1, "TestA", 2),
					testEvidenceReference("b_test.go", 2, "TestB", 4),
				},
				MalformedLines: []int{3},
			},
		},
		{
			name: "malformed test entries",
			text: strings.Join([]string{
				"## Tests and checks",
				"- Test reference:",
				"- Test reference: `a_test.go:1`",
				"- Test reference: `a_test.go:0` → `TestA`",
				"- Test reference: `a_test.go:1` → ``",
				"- Test reference: `a_test.go:1` -> `TestA`",
				"- Test reference: `a_test.go:1`→ `TestA`",
				"- Test reference: `a_test.go:1` →`TestA`",
				"- Test reference: no backticks",
				"- Test reference: `a_test.go:1` → ` TestA`",
				"- Test reference: `a_test.go:1` → `TestA` extra",
				"- Test reference:  `a_test.go:1` → `TestA`",
			}, "\n") + "\n",
			want: EvidenceReferenceSet{MalformedLines: []int{2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12}},
		},
		{
			name: "malformed mutation entries",
			text: strings.Join([]string{
				"## Mutations",
				"- Mutation reference: `a.go:1` extra",
				"- Mutation reference:",
				"- Mutation reference: `a.go:x`",
				"- Mutation reference: `a.go:1` → `TestA`",
			}, "\n") + "\n",
			want: EvidenceReferenceSet{MalformedLines: []int{2, 3, 4, 5}},
		},
		{
			name: "path with spaces",
			text: "## Mutations\n- Mutation reference: `dir with space/file name.go:12`\n",
			want: EvidenceReferenceSet{References: []EvidenceReference{
				mutationEvidenceReference("dir with space/file name.go", 12, 2),
			}},
		},
		{
			name: "report lines are one-based",
			text: "\n\n## Mutations\n\n- Mutation reference: `a.go:3`\n",
			want: EvidenceReferenceSet{References: []EvidenceReference{
				mutationEvidenceReference("a.go", 3, 5),
			}},
		},
		{
			name: "named path is not read from disk",
			text: "## Tests and checks\n- Test reference: `does/not/exist_test.go:1` → `TestMissing`\n",
			want: EvidenceReferenceSet{References: []EvidenceReference{
				testEvidenceReference("does/not/exist_test.go", 1, "TestMissing", 2),
			}},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := EvidenceReferences(tc.text); !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("EvidenceReferences() = %#v, want %#v", got, tc.want)
			}
		})
	}
}

// TestEvidenceReferencesPaths covers the source path rule: a non-empty
// tree-relative slash-separated path with no backslash, colon, control
// character or forbidden component, ordinary spaces allowed.
func TestEvidenceReferencesPaths(t *testing.T) {
	tests := []struct {
		name string
		path string
		ok   bool
	}{
		{name: "relative", path: "internal/reportscan/evidence_references.go", ok: true},
		{name: "spaces", path: "dir with space/file name_test.go", ok: true},
		{name: "single component", path: "a.go", ok: true},
		{name: "unicode filename", path: "docs/sermão_test.go", ok: true},
		{name: "empty", path: ""},
		{name: "leading slash", path: "/abs/a.go"},
		{name: "empty component", path: "a//b.go"},
		{name: "trailing slash", path: "a/"},
		{name: "dot component", path: "./a.go"},
		{name: "inner dot component", path: "a/./b.go"},
		{name: "dot dot component", path: "a/../b.go"},
		{name: "git component", path: "a/.git/config"},
		{name: "git component uppercase", path: "a/.GIT/config"},
		{name: "backslash", path: `a\b.go`},
		{name: "drive", path: "C:/x.go"},
		{name: "drive backslash", path: `C:\x.go`},
		{name: "colon", path: "a:b"},
		{name: "nul", path: "a\x00b.go"},
		{name: "control", path: "a\x1fb.go"},
		{name: "tab", path: "a\tb.go"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := EvidenceReferences("## Tests and checks\n- Test reference: `" + tc.path + ":12` → `TestA`\n")
			if !tc.ok {
				if len(got.References) != 0 || !reflect.DeepEqual(got.MalformedLines, []int{2}) {
					t.Fatalf("EvidenceReferences(%q) = %#v, want malformed line 2", tc.path, got)
				}
				return
			}
			want := EvidenceReferenceSet{References: []EvidenceReference{testEvidenceReference(tc.path, 12, "TestA", 2)}}
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("EvidenceReferences(%q) = %#v, want %#v", tc.path, got, want)
			}
		})
	}
}

// TestEvidenceReferencesLineNumbers covers the bare positive decimal after
// the final colon: signs, spaces, fractions, zero and overflow are malformed.
func TestEvidenceReferencesLineNumbers(t *testing.T) {
	tests := []struct {
		name string
		line string
		want int // 0 means malformed
	}{
		{name: "one", line: "1", want: 1},
		{name: "large", line: "2147483647", want: 2147483647},
		{name: "zero", line: "0"},
		{name: "overflow", line: "9223372036854775808"},
		{name: "plus sign", line: "+1"},
		{name: "minus sign", line: "-1"},
		{name: "leading space", line: " 1"},
		{name: "fraction", line: "1.5"},
		{name: "empty", line: ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := EvidenceReferences("## Mutations\n- Mutation reference: `a.go:" + tc.line + "`\n")
			if tc.want == 0 {
				if len(got.References) != 0 || !reflect.DeepEqual(got.MalformedLines, []int{2}) {
					t.Fatalf("line %q: %#v, want malformed line 2", tc.line, got)
				}
				return
			}
			want := EvidenceReferenceSet{References: []EvidenceReference{mutationEvidenceReference("a.go", tc.want, 2)}}
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("line %q: %#v, want %#v", tc.line, got, want)
			}
		})
	}
}

// TestEvidenceReferencesLimit covers the 64-entry bound over explicit
// entries, valid or malformed: the first 64 are processed, a further one only
// marks truncation.
func TestEvidenceReferencesLimit(t *testing.T) {
	entries := func(n int) string {
		var b strings.Builder
		b.WriteString("## Tests and checks\n")
		for i := 1; i <= n; i++ {
			fmt.Fprintf(&b, "- Test reference: `f%d_test.go:%d` → `Test%d`\n", i, i, i)
		}
		return b.String()
	}
	got := EvidenceReferences(entries(64))
	if len(got.References) != 64 || got.Truncated || len(got.MalformedLines) != 0 {
		t.Fatalf("64 entries: %d references, truncated %v, malformed %v", len(got.References), got.Truncated, got.MalformedLines)
	}
	if last := got.References[63]; last.Path != "f64_test.go" || last.Line != 64 || last.ReportLine != 65 {
		t.Fatalf("last reference = %#v", last)
	}
	got = EvidenceReferences(entries(65))
	if len(got.References) != 64 || !got.Truncated {
		t.Fatalf("65 entries: %d references, truncated %v", len(got.References), got.Truncated)
	}
}

// TestEvidenceReferencesLimitCountsMalformed keeps malformed entries in the
// bound: 64 malformed entries fill it, and the 65th valid entry is not
// processed.
func TestEvidenceReferencesLimitCountsMalformed(t *testing.T) {
	var b strings.Builder
	b.WriteString("## Mutations\n")
	for i := 0; i < 64; i++ {
		b.WriteString("- Mutation reference: `a.go:0`\n")
	}
	b.WriteString("- Mutation reference: `a.go:1`\n")
	got := EvidenceReferences(b.String())
	if len(got.References) != 0 || !got.Truncated || len(got.MalformedLines) != 64 {
		t.Fatalf("%d references, truncated %v, %d malformed", len(got.References), got.Truncated, len(got.MalformedLines))
	}
	if got.MalformedLines[0] != 2 || got.MalformedLines[63] != 65 {
		t.Fatalf("malformed lines = %v", got.MalformedLines)
	}
}
