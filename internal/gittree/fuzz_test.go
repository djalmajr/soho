package gittree

// SOH-824 stage 1: fuzz tests for the Owned item readers. The readers take
// one item line and the backticked spans the caller extracted from it (the
// audit and the scope reader extract them with diffTokenRE, diffreport.go),
// so the targets extract the tokens the same way and call the readers with
// an empty root and no recorded roots: the shape rule only, hermetic — no
// filesystem read on any input. Real Owned items from the release-0.8.9
// briefs seed the corpus.
//
// The fence rule of E1 lives one level up for these readers: an item reader
// never sees a section, and the section readers mask fenced lines before
// calling them (internal/dispatch ownedBriefSectionLines, lint.go:1387).
// FuzzOwnedSectionLines holds the rule at the one gittree reader that reads
// lines with its own fence mask: a masked line never appears in the output.

import (
	"reflect"
	"strings"
	"testing"
)

// fuzzInputMaxBytes is the SOH-824 [boundary] bound.
const fuzzInputMaxBytes = 64 * 1024

// quotedTokens extracts the backticked spans of an item the way the audit
// and scope readers do: diffTokenRE captures, nil when the item holds none.
func quotedTokens(item string) []string {
	matches := diffTokenRE.FindAllStringSubmatch(item, -1)
	if len(matches) == 0 {
		return nil
	}
	tokens := make([]string, 0, len(matches))
	for _, m := range matches {
		tokens = append(tokens, m[1])
	}
	return tokens
}

func fuzzSeedsOwned() []string {
	return []string{
		// Real items from .tmp/release-089/briefs (repo-relative paths).
		"internal/wait/report_settle_warnings.go",
		"internal/wait/soh804_test.go (new)",
		// The anchored-rule forms: a backticked path, a note that must not
		// widen scope, an inherit directive and an empty declaration.
		"`src/a.go` (see `x`)",
		"(only the new fields of `dispatch.json`)",
		"- inherit: previous brief",
		"- None.",
		// A glob and a folder entry.
		"`internal/*/*.go`",
		"`skills/soho/`",
	}
}

// FuzzOwnedItemPaths feeds arbitrary items to the wide historical reader.
func FuzzOwnedItemPaths(f *testing.F) {
	for _, seed := range fuzzSeedsOwned() {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, data string) {
		if len(data) > fuzzInputMaxBytes {
			t.Skipf("input of %d bytes over the 64 KiB fuzz bound", len(data))
		}
		quoted := quotedTokens(data)
		got := OwnedItemPaths(data, quoted, "", nil)
		if again := OwnedItemPaths(data, quoted, "", nil); !reflect.DeepEqual(got, again) {
			t.Fatalf("OwnedItemPaths is not deterministic")
		}
	})
}

// FuzzOwnedQuotedPaths feeds arbitrary items and their spans to the quoted
// token filter.
func FuzzOwnedQuotedPaths(f *testing.F) {
	for _, seed := range fuzzSeedsOwned() {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, data string) {
		if len(data) > fuzzInputMaxBytes {
			t.Skipf("input of %d bytes over the 64 KiB fuzz bound", len(data))
		}
		quoted := quotedTokens(data)
		got := OwnedQuotedPaths(data, quoted, "", nil)
		if again := OwnedQuotedPaths(data, quoted, "", nil); !reflect.DeepEqual(got, again) {
			t.Fatalf("OwnedQuotedPaths is not deterministic")
		}
		// A token the caller passed that the item does not hold is a
		// synthetic span: the filter answers only for what the item carries.
		for _, token := range got {
			if !strings.Contains(data, token) {
				t.Errorf("quoted path %q not held by the item", token)
			}
		}
	})
}

// FuzzOwnedItemPathsAnchored feeds arbitrary items to the lint's anchored
// reader.
func FuzzOwnedItemPathsAnchored(f *testing.F) {
	for _, seed := range fuzzSeedsOwned() {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, data string) {
		if len(data) > fuzzInputMaxBytes {
			t.Skipf("input of %d bytes over the 64 KiB fuzz bound", len(data))
		}
		quoted := quotedTokens(data)
		got := OwnedItemPathsAnchored(data, quoted, "", nil)
		if again := OwnedItemPathsAnchored(data, quoted, "", nil); !reflect.DeepEqual(got, again) {
			t.Fatalf("OwnedItemPathsAnchored is not deterministic")
		}
	})
}

// FuzzOwnedSectionLines holds the E1 fence rule at the section level: every
// line the reader's own fence mask marks never appears in its output.
func FuzzOwnedSectionLines(f *testing.F) {
	for _, seed := range []string{
		"## Owned files\n- internal/wait/report_settle_warnings.go\n- `skills/soho/`\n",
		"- `a.go`\n```\n- `b.go`\n```\n",
		"~~~\n- `c.go`\n~~~\n- `d.go`\n",
		"- Owned: src/ui/app.go\n- Orchestrator files: none\n",
	} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, data string) {
		if len(data) > fuzzInputMaxBytes {
			t.Skipf("input of %d bytes over the 64 KiB fuzz bound", len(data))
		}
		lines := strings.Split(data, "\n")
		kept, mask := OwnedSectionLines(lines)
		keptAgain, maskAgain := OwnedSectionLines(lines)
		if !reflect.DeepEqual(kept, keptAgain) || !reflect.DeepEqual(mask, maskAgain) {
			t.Fatalf("OwnedSectionLines is not deterministic")
		}
		if len(kept) != len(mask) {
			t.Fatalf("output length %d differs from the %d input lines", len(kept), len(mask))
		}
		for i := range mask {
			if mask[i] && kept[i] != "" {
				t.Errorf("fenced line %d leaked into the section output: %q", i+1, kept[i])
			}
		}
	})
}
