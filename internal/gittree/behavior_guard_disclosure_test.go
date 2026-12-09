package gittree

import (
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/reportscan"
)

// disclosureReport wraps entries in the level-two section the report parser
// reads, so the visibility and cap cases below run through the real parser.
func disclosureReport(entries ...string) string {
	return "## Behavior changes\n" + strings.Join(entries, "\n") + "\n"
}

// TestCompareGuardDisclosures pins the pure comparison: a removal is
// suppressed only by the exact literal path and old-side line, the result keeps
// the batch's order, and a truncated disclosure list is unavailable instead of
// a partial answer. The visibility and entry-cap boundaries come from the real
// report parser.
func TestCompareGuardDisclosures(t *testing.T) {
	// Fixtures at the parser boundary are checked before they are asserted on.
	visible := reportscan.BehaviorChangeCitations(disclosureReport("- `internal/a.go:3`: removed the nil guard"))
	if !visible.Found || visible.Truncated || len(visible.Citations) != 1 ||
		visible.Citations[0].Path != "internal/a.go" || visible.Citations[0].OldLine != 3 {
		t.Fatalf("visible fixture parsed as %#v, want one citation for internal/a.go:3", visible)
	}
	hiddenOnly := reportscan.BehaviorChangeCitations(disclosureReport(
		"<!--",
		"- `hidden.go:4`: commented out",
		"-->",
		"- `desc.go:7`: <!-- fully hidden description -->",
	))
	if !hiddenOnly.Found || hiddenOnly.Truncated || len(hiddenOnly.Citations) != 0 {
		t.Fatalf("hidden fixture parsed as %#v, want a found section with no citations", hiddenOnly)
	}
	var truncatedEntries []string
	for i := 1; i <= 129; i++ {
		truncatedEntries = append(truncatedEntries, fmt.Sprintf("- `p.go:%d`: change", i))
	}
	truncated := reportscan.BehaviorChangeCitations(disclosureReport(truncatedEntries...))
	if !truncated.Truncated {
		t.Fatalf("cap fixture parsed as %#v, want a truncated section", truncated)
	}

	tests := []struct {
		name        string
		groups      []guardBatchGroup
		disclosures reportscan.BehaviorChangeCitationsResult
		want        []guardBatchOmission
		wantOK      bool
	}{
		{
			// Citation order is the reverse of the batch order: the result
			// follows the batch, and only unmatched removals are reported.
			name: "partial matches keep batch order",
			groups: []guardBatchGroup{
				{path: "internal/a.go", removals: []removedGuard{
					{oldLine: 3, category: guardGoIf},
					{oldLine: 9, category: guardGoIf},
				}},
				{path: "internal/b.js", removals: []removedGuard{
					{oldLine: 2, category: guardJSIf},
					{oldLine: 5, category: guardJSIf},
				}},
			},
			disclosures: reportscan.BehaviorChangeCitationsResult{Found: true, Citations: []reportscan.BehaviorChangeCitation{
				{Path: "internal/b.js", OldLine: 5},
				{Path: "internal/a.go", OldLine: 9},
			}},
			want: []guardBatchOmission{
				{path: "internal/a.go", oldLine: 3, category: guardGoIf},
				{path: "internal/b.js", oldLine: 2, category: guardJSIf},
			},
			wantOK: true,
		},
		{
			name: "nearby lines are distinct",
			groups: []guardBatchGroup{
				{path: "near.go", removals: []removedGuard{
					{oldLine: 10, category: guardGoIf},
					{oldLine: 12, category: guardGoIf},
				}},
			},
			disclosures: reportscan.BehaviorChangeCitationsResult{Found: true, Citations: []reportscan.BehaviorChangeCitation{
				{Path: "near.go", OldLine: 11},
			}},
			want: []guardBatchOmission{
				{path: "near.go", oldLine: 10, category: guardGoIf},
				{path: "near.go", oldLine: 12, category: guardGoIf},
			},
			wantOK: true,
		},
		{
			name: "similar paths are distinct",
			groups: []guardBatchGroup{
				{path: "internal/x.go", removals: []removedGuard{{oldLine: 4, category: guardGoIf}}},
				{path: "internal/x.go.bak", removals: []removedGuard{{oldLine: 4, category: guardGoIf}}},
			},
			disclosures: reportscan.BehaviorChangeCitationsResult{Found: true, Citations: []reportscan.BehaviorChangeCitation{
				{Path: "internal/x.go", OldLine: 4},
			}},
			want: []guardBatchOmission{
				{path: "internal/x.go.bak", oldLine: 4, category: guardGoIf},
			},
			wantOK: true,
		},
		{
			name: "paths are compared literally",
			groups: []guardBatchGroup{
				{path: "a/b.go", removals: []removedGuard{{oldLine: 1, category: guardGoIf}}},
			},
			disclosures: reportscan.BehaviorChangeCitationsResult{Found: true, Citations: []reportscan.BehaviorChangeCitation{
				{Path: "a//b.go", OldLine: 1},
				{Path: "./a/b.go", OldLine: 1},
				{Path: "a/b.go ", OldLine: 1},
			}},
			want: []guardBatchOmission{
				{path: "a/b.go", oldLine: 1, category: guardGoIf},
			},
			wantOK: true,
		},
		{
			name: "case-different path is distinct",
			groups: []guardBatchGroup{
				{path: "internal/x.go", removals: []removedGuard{{oldLine: 4, category: guardGoIf}}},
			},
			disclosures: reportscan.BehaviorChangeCitationsResult{Found: true, Citations: []reportscan.BehaviorChangeCitation{
				{Path: "Internal/X.go", OldLine: 4},
			}},
			want: []guardBatchOmission{
				{path: "internal/x.go", oldLine: 4, category: guardGoIf},
			},
			wantOK: true,
		},
		{
			name: "visible exact citation suppresses",
			groups: []guardBatchGroup{
				{path: "internal/a.go", removals: []removedGuard{
					{oldLine: 3, category: guardGoIf},
					{oldLine: 4, category: guardGoIf},
				}},
			},
			disclosures: visible,
			want: []guardBatchOmission{
				{path: "internal/a.go", oldLine: 4, category: guardGoIf},
			},
			wantOK: true,
		},
		{
			name: "hidden-only citations suppress nothing",
			groups: []guardBatchGroup{
				{path: "hidden.go", removals: []removedGuard{{oldLine: 4, category: guardGoIf}}},
				{path: "desc.go", removals: []removedGuard{{oldLine: 7, category: guardGoIf}}},
			},
			disclosures: hiddenOnly,
			want: []guardBatchOmission{
				{path: "hidden.go", oldLine: 4, category: guardGoIf},
				{path: "desc.go", oldLine: 7, category: guardGoIf},
			},
			wantOK: true,
		},
		{
			name:   "absent section means no disclosures",
			groups: []guardBatchGroup{{path: "x.go", removals: []removedGuard{{oldLine: 5, category: guardGoIf}}}},
			// The zero value is an absent section: not found, no citations.
			disclosures: reportscan.BehaviorChangeCitationsResult{},
			want:        []guardBatchOmission{{path: "x.go", oldLine: 5, category: guardGoIf}},
			wantOK:      true,
		},
		{
			name:        "empty section means no disclosures",
			groups:      []guardBatchGroup{{path: "x.go", removals: []removedGuard{{oldLine: 5, category: guardGoIf}}}},
			disclosures: reportscan.BehaviorChangeCitations("## Behavior changes\n"),
			want:        []guardBatchOmission{{path: "x.go", oldLine: 5, category: guardGoIf}},
			wantOK:      true,
		},
		{
			name: "all disclosed",
			groups: []guardBatchGroup{
				{path: "a.go", removals: []removedGuard{
					{oldLine: 1, category: guardGoIf},
					{oldLine: 2, category: guardAlways},
				}},
				{path: "b.yml", removals: []removedGuard{{oldLine: 3, category: guardWorkflowIf}}},
			},
			disclosures: reportscan.BehaviorChangeCitationsResult{Found: true, Citations: []reportscan.BehaviorChangeCitation{
				{Path: "b.yml", OldLine: 3},
				{Path: "a.go", OldLine: 2},
				{Path: "a.go", OldLine: 1},
			}},
			want:   []guardBatchOmission{},
			wantOK: true,
		},
		{
			name:   "empty batch is available",
			groups: nil,
			disclosures: reportscan.BehaviorChangeCitationsResult{Found: true, Citations: []reportscan.BehaviorChangeCitation{
				{Path: "a.go", OldLine: 1},
			}},
			want:   []guardBatchOmission{},
			wantOK: true,
		},
		{
			// No partial comparison: even the removals before the truncation
			// point are not reported as omissions.
			name:        "truncated disclosures are unavailable",
			groups:      []guardBatchGroup{{path: "p.go", removals: []removedGuard{{oldLine: 1, category: guardGoIf}}}},
			disclosures: truncated,
			want:        nil,
			wantOK:      false,
		},
		{
			// Only Path and OldLine are read: a description that names another
			// removal is not evidence for it.
			name: "description is not interpreted",
			groups: []guardBatchGroup{
				{path: "a.go", removals: []removedGuard{{oldLine: 4, category: guardGoIf}}},
				{path: "b.go", removals: []removedGuard{{oldLine: 9, category: guardGoIf}}},
			},
			disclosures: reportscan.BehaviorChangeCitationsResult{Found: true, Citations: []reportscan.BehaviorChangeCitation{
				{Path: "a.go", OldLine: 4, Line: "- `a.go:4`: also removes the guard at b.go:9"},
			}},
			want: []guardBatchOmission{
				{path: "b.go", oldLine: 9, category: guardGoIf},
			},
			wantOK: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, ok := compareGuardDisclosures(tt.groups, tt.disclosures)
			if ok != tt.wantOK {
				t.Fatalf("available = %t, want %t", ok, tt.wantOK)
			}
			if !reflect.DeepEqual(got, tt.want) {
				t.Fatalf("omissions = %#v, want %#v", got, tt.want)
			}
			if ok && got == nil {
				t.Fatal("an available comparison returned nil omissions")
			}
		})
	}
}
