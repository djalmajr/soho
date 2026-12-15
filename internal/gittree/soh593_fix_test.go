package gittree

// SOH-593 correction round 1 (F1): one Owned item reader for everyone.
// The lint, the settled audit (OwnedItemPaths / diffSection) and every
// other reader must agree: an item counts as paths only when it starts
// with a path (backticked or plain); then every backticked span outside
// parentheses is a path; an item that starts with prose or a parenthesis
// names none.

import (
	"reflect"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/platform"
)

func TestSoh593OwnedProbeBriefReadsRealGoOnlyEverywhere(t *testing.T) {
	lines := []string{"- real.go", "- (só os campos novos do `dispatch.json`)"}
	if got, want := OwnedBareNamesAnchored(lines, ""), []string{"real.go"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("lint bare names = %q, want %q", got, want)
	}
	// The audit reader agrees: the note item contributes no path.
	noteItem := "(só os campos novos do `dispatch.json`)"
	if got := OwnedItemPathsAnchored(noteItem, ownedItemQuoted(noteItem), "", nil); len(got) != 0 {
		t.Fatalf("audit OwnedItemPaths(note) = %q, want none", got)
	}
	body := "# Brief\n# Owned files\n- real.go\n- (só os campos novos do `dispatch.json`)\n# Report contract\nComplete.\n"
	got, found := diffSection(body, "", platform.Current(), "owned files")
	if !found || !reflect.DeepEqual(got, []string{"real.go"}) {
		t.Fatalf("audit diffSection = %q (found=%t), want [real.go]", got, found)
	}
	// The note still warns as naming no path in the lint.
	msgs := OwnedItemLintMessagesAnchored(lines, "")
	if len(msgs) != 1 || !strings.Contains(msgs[0], "names no path") {
		t.Fatalf("lint messages = %q, want one 'names no path' for the note", msgs)
	}
}

func TestSoh593OwnedAuditMatchesLintOnReviewVariants(t *testing.T) {
	cases := []struct {
		name string
		line string
		want []string
	}{
		{"backticked path with parenthesized note", "- `a.go` (note `b.go`)", []string{"a.go"}},
		{"parenthesized note before a backticked path", "- (note) `real.go`", nil},
		{"paren inside an earlier span masks the later span", "- `src/(old.go` `new.go`", []string{"src/(old.go"}},
		{"two backticked paths at the start", "- `a.go` and `b.go`", []string{"a.go", "b.go"}},
		{"plain path before a parenthesized backtick", "- src/a.go (see `b.go`)", []string{"src/a.go"}},
		{"prose first names no backticked path", "- See `a.go` for details", nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			item := strings.TrimSpace(diffBulletRE.ReplaceAllString(tc.line, ""))
			if got := OwnedItemPathsAnchored(item, ownedItemQuoted(item), "", nil); !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("audit OwnedItemPathsAnchored(%q) = %q, want %q", tc.line, got, tc.want)
			}
			tokens, skip := ownedLintTokensAnchored(tc.line, "")
			if skip {
				t.Fatal("lint reader skipped the item")
			}
			if !reflect.DeepEqual(tokens, tc.want) {
				t.Fatalf("lint tokens(%q) = %q, want %q", tc.line, tokens, tc.want)
			}
		})
	}
}
