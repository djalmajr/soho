package dispatch

import (
	"path/filepath"
	"strings"
	"testing"
)

// SOH-761: numbered markers (1., 12., 1)) are list markers like -/*/+; the
// close "-->" is searched from right after "<!--", so "<!-->" and "<!--->"
// are abrupt empty comments closed on the spot; and the rest of the line
// after a close is fed back through the same parsing, so an entry written
// after "-->" on the closing line is kept. The three SOH-748 review probe
// variants are table rows below; every SOH-759 row keeps its result.

func TestSoh761InheritCommentFilterVariants(t *testing.T) {
	cases := []struct {
		name    string
		owned   string
		want    []string
		wantOut []string
	}{
		{
			// Probe variant numbered_comment_item_dropped.
			"numbered comment item dropped",
			"1. <!-- guia -->\n- src/real.txt\n",
			[]string{"- src/real.txt"},
			[]string{"guia"},
		},
		{
			// Probe variant abrupt_empty_comment_then_real_entry.
			"abrupt empty comment then real entry",
			"- <!-->\n- src/real.txt\n",
			[]string{"- src/real.txt"},
			nil,
		},
		{
			// Probe variant entry_after_close_on_closing_line_kept.
			"entry after close on closing line kept",
			"<!--\nguia\n--> - src/real.txt\n- src/other.txt\n",
			[]string{"- src/real.txt", "- src/other.txt"},
			[]string{"guia"},
		},
		{
			// The second abrupt form: "<!--->" closes on the spot too.
			"abrupt empty comment with arrow then real entry",
			"- <!--->\n- src/real.txt\n",
			[]string{"- src/real.txt"},
			nil,
		},
		{
			// An abrupt comment beside real content on the same line is not
			// comment-only: the entry is kept (SOH-759 row shape).
			"abrupt comment sharing a line with a real entry keeps it",
			"- <!--> src/real.txt\n",
			[]string{"- <!--> src/real.txt"},
			nil,
		},
		{
			// Numbered real entries keep their shape: the marker is a list
			// marker, so the entry is re-bulleted as "- ".
			"numbered real entries re-bulleted",
			"12. src/real.txt\n1) src/other.txt\n",
			[]string{"- src/real.txt", "- src/other.txt"},
			nil,
		},
		{
			// A decimal point is not a list marker: the content stays.
			"decimal point is not a list marker",
			"1.5 src/fake.txt\n",
			[]string{"- 1.5 src/fake.txt"},
			nil,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			entries, _ := inheritOwnedEntries("# Owned files\n"+tc.owned, nil)
			if len(entries) != len(tc.want) {
				t.Fatalf("entries=%q want %q", entries, tc.want)
			}
			for i := range tc.want {
				if entries[i] != tc.want[i] {
					t.Fatalf("entries[%d]=%q want %q (all=%q)", i, entries[i], tc.want[i], entries)
				}
			}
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
			for _, want := range tc.want {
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

func TestSoh761UnclosedCommentStillHidesLines(t *testing.T) {
	cases := []struct {
		name  string
		owned string
	}{
		{"unclosed comment hides to the end", "<!--\nfake\n"},
		{"unclosed abrupt dash comment hides to the end", "- <!---\n- src/real.txt\n"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			entries, _ := inheritOwnedEntries("# Owned files\n"+tc.owned, nil)
			if len(entries) != 0 {
				t.Fatalf("entries=%q want none", entries)
			}
		})
	}
	// The control: the same lines once the comment closes keep the entry.
	entries, _ := inheritOwnedEntries("# Owned files\n<!--\nfake\n-->\n- src/real.txt\n", nil)
	if len(entries) != 1 || entries[0] != "- src/real.txt" {
		t.Fatalf("entries=%q want [%q]", entries, "- src/real.txt")
	}
}
