package dispatch

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/platform"
)

// SOH-759: an HTML comment as a list item, under a positive label, or
// spanning several lines never becomes an inherit entry; a target holding
// only those has no Owned files entries.

func TestSoh759InheritCommentItemsAreNotEntries(t *testing.T) {
	cases := []struct {
		name    string
		owned   string
		wantIn  []string
		wantOut []string
	}{
		{
			"bullet comment item",
			"- <!-- guia -->\n- src/real.txt\n",
			[]string{"- src/real.txt"},
			[]string{"<!--", "guia"},
		},
		{
			"positive label comment item",
			"- Owned: <!-- guia -->\n- src/real.txt\n",
			[]string{"- src/real.txt"},
			[]string{"<!--", "guia"},
		},
		{
			"standalone multi-line comment",
			"<!--\n- src/fake.txt\n-->\n- src/real.txt\n",
			[]string{"- src/real.txt"},
			[]string{"<!--", "src/fake.txt", "-->"},
		},
		{
			"multi-line comment opened by an item",
			"- <!-- guia\n  src/fake.txt\n  fim -->\n- src/real.txt\n",
			[]string{"- src/real.txt"},
			[]string{"<!--", "src/fake.txt", "guia"},
		},
		{
			"comment sharing a line with a real entry keeps the entry",
			"- src/real.txt <!-- guia -->\n",
			[]string{"- src/real.txt"},
			nil,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			target := soh427Write(t, filepath.Join(root, "b1.md"), "# Owned files\n"+tc.owned+"# Forbidden\nNo commit or push.\n")
			briefPath := filepath.Join(root, "brief.md")
			body := soh427CompleteBrief("- inherit: " + target)
			soh427Write(t, briefPath, body)
			expanded, warnings, failures := ExpandInheritOwned(briefPath, body, nil)
			if len(failures) != 0 || len(warnings) != 0 {
				t.Fatalf("warnings=%q failures=%q", warnings, failures)
			}
			if strings.Contains(expanded, "inherit:") {
				t.Fatalf("directive not expanded:\n%s", expanded)
			}
			for _, want := range tc.wantIn {
				if !strings.Contains(expanded, want) {
					t.Fatalf("expanded missing %q:\n%s", want, expanded)
				}
			}
			for _, unwanted := range tc.wantOut {
				if strings.Contains(expanded, unwanted) {
					t.Fatalf("expanded still contains %q:\n%s", unwanted, expanded)
				}
			}
		})
	}
}

func TestSoh759InheritCommentOnlyTargetHasNoEntries(t *testing.T) {
	cases := []struct {
		name  string
		owned string
	}{
		{"bullet comment only", "- <!-- guia -->\n"},
		{"positive label comment only", "- Owned: <!-- guia -->\n"},
		{"multi-line comment only", "<!--\nguia\n-->\n"},
		{"multi-line item comment only", "- <!-- guia\nfim -->\n"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			target := soh427Write(t, filepath.Join(root, "b1.md"), "# Owned files\n"+tc.owned+"# Forbidden\nNo commit or push.\n")
			entries, _ := inheritOwnedEntries("# Owned files\n"+tc.owned, nil)
			if len(entries) != 0 {
				t.Fatalf("entries=%q want none", entries)
			}
			briefPath := filepath.Join(root, "brief.md")
			body := soh427CompleteBrief("- inherit: " + target)
			soh427Write(t, briefPath, body)
			_, _, failures := ExpandInheritOwned(briefPath, body, nil)
			if len(failures) != 1 || !strings.Contains(failures[0], "has no Owned files entries") {
				t.Fatalf("failures=%q want one 'has no Owned files entries'", failures)
			}
			result := BriefLintFindings(briefPath, &core.Config{Entries: map[string]core.ConfigEntry{}}, platform.Env{}, BriefLintOptions{})
			if !strings.Contains(result.MissingMessage, "has no Owned files entries") {
				t.Fatalf("lint MissingMessage=%q want 'has no Owned files entries' (warnings=%q)", result.MissingMessage, result.Warnings)
			}
		})
	}
}
