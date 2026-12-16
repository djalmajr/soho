package gittree

// SOH-593: the anchored Owned item rule for the brief lint. A backticked
// name inside a parenthesized note (or after prose) is not a path item;
// every form accepted today at the start of an item stays accepted.

import (
	"reflect"
	"testing"
)

func TestSoh593OwnedAnchoredLint(t *testing.T) {
	note := "- (só os campos novos do `dispatch.json`)"
	if got := OwnedBareNamesAnchored([]string{note}, ""); len(got) != 0 {
		t.Fatalf("bare names = %q, want none (note is not a path)", got)
	}
	wantMsg := []string{"'(só os campos novos do `dispatch.json`)' names no path"}
	if got := OwnedItemLintMessagesAnchored([]string{note}, ""); !reflect.DeepEqual(got, wantMsg) {
		t.Fatalf("lint messages = %q, want %q", got, wantMsg)
	}
	if OwnedSectionDeclaresScopeAnchored([]string{note}, "") {
		t.Fatal("a parenthesized note alone must not declare scope")
	}

	accepted := []struct {
		name  string
		lines []string
		bare  []string
	}{
		{"backticked at start", []string{"- `dispatch.json`"}, []string{"dispatch.json"}},
		{"bare at start", []string{"- dispatch.json"}, []string{"dispatch.json"}},
		{"glob at start", []string{"- src/*.go"}, nil},
		{"inherit", []string{"- inherit: previous brief"}, nil},
		{"none", []string{"- None."}, nil},
		{"two backticked at start", []string{"- `pane-view.tsx` e `editor.tsx` (nota)"}, []string{"pane-view.tsx", "editor.tsx"}},
	}
	for _, tc := range accepted {
		t.Run(tc.name, func(t *testing.T) {
			if got := OwnedItemLintMessagesAnchored(tc.lines, ""); len(got) != 0 {
				t.Fatalf("lint messages = %q, want none", got)
			}
			if got := OwnedBareNamesAnchored(tc.lines, ""); !reflect.DeepEqual(got, tc.bare) {
				t.Fatalf("bare names = %q, want %q", got, tc.bare)
			}
			if !OwnedSectionDeclaresScopeAnchored(tc.lines, "") {
				t.Fatal("an accepted start form must declare scope (or its exemption)")
			}
		})
	}

	// A plain path at the start keeps the item, and the backticked name
	// inside its parenthesized note adds no second path.
	mixed := "- src/a.go (see `docs/guide.md`)"
	if tokens, skip := ownedLintTokensAnchored(mixed, ""); skip || !reflect.DeepEqual(tokens, []string{"src/a.go"}) {
		t.Fatalf("mixed tokens = %q skip=%t, want [src/a.go]", tokens, skip)
	}
	if got := OwnedItemLintMessagesAnchored([]string{mixed}, ""); len(got) != 0 {
		t.Fatalf("mixed lint messages = %q, want none", got)
	}

	// Prose at the start: a later backticked path is not an item path.
	prose := "- See `docs/guide.md` for details"
	if tokens, skip := ownedLintTokensAnchored(prose, ""); skip || len(tokens) != 0 {
		t.Fatalf("prose tokens = %q skip=%t, want none", tokens, skip)
	}
	if OwnedSectionDeclaresScopeAnchored([]string{prose}, "") {
		t.Fatal("a prose item with a later backticked path must not declare scope")
	}
}
