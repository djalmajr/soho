package gittree

// SOH-824 stage 1: fuzz tests for the Owned item readers. The readers take
// one item line and the backticked spans the caller extracted from it (the
// audit and the scope reader extract them with diffTokenRE, diffreport.go),
// so the targets extract the tokens the same way and call the readers with
// an empty root and no recorded roots: the shape rule only, hermetic — no
// filesystem read on any input. Generic Owned items seed the corpus — no
// project-private identifier.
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
		// Generic Owned items (repo-relative placeholder paths).
		"internal/wait/report_settle_warnings.go",
		"internal/wait/example_test.go (new)",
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

// fenceMaskOracle is the independent fence oracle of the section rule: a
// minimal CommonMark fence scanner that shares no code with the reader's
// diffFenceMask, so a broken detector cannot mask itself. A backtick or
// tilde run of three or more (up to three leading spaces; four indent the
// line as code, never as a fence) opens a block; a closing run is the same
// character, at least the opening length, and nothing but spaces or tabs
// after it. The oracle marks every line of a block, fences included.
func fenceMaskOracle(lines []string) []bool {
	mask := make([]bool, len(lines))
	char := byte(0)
	length := 0
	for i, line := range lines {
		indent := 0
		for indent < len(line) && line[indent] == ' ' && indent < 4 {
			indent++
		}
		rest := line[indent:]
		if indent < 4 && len(rest) >= 3 && (rest[0] == '`' || rest[0] == '~') {
			n := 0
			for n < len(rest) && rest[n] == rest[0] {
				n++
			}
			if n >= 3 {
				mask[i] = true
				switch {
				case char == 0:
					char, length = rest[0], n
				case rest[0] == char && n >= length && strings.TrimSpace(rest[n:]) == "":
					char, length = 0, 0
				}
				continue
			}
		}
		mask[i] = char != 0
	}
	return mask
}

// checkOwnedSectionLines holds the section rule for one input: the reader
// is deterministic, keeps one output line per input line (a truncated
// output fails the length check), and no line the independent oracle marks
// fenced appears in the output.
func checkOwnedSectionLines(t *testing.T, lines []string) {
	t.Helper()
	kept, mask := OwnedSectionLines(lines)
	keptAgain, maskAgain := OwnedSectionLines(lines)
	if !reflect.DeepEqual(kept, keptAgain) || !reflect.DeepEqual(mask, maskAgain) {
		t.Fatalf("OwnedSectionLines is not deterministic")
	}
	if len(kept) != len(lines) {
		t.Fatalf("output holds %d lines for %d input lines", len(kept), len(lines))
	}
	if len(mask) != len(lines) {
		t.Fatalf("mask holds %d entries for %d input lines", len(mask), len(lines))
	}
	oracle := fenceMaskOracle(lines)
	for i := range lines {
		if oracle[i] && kept[i] != "" {
			t.Errorf("fenced line %d leaked into the section output: %q", i+1, kept[i])
		}
		// Both directions (SOH-824 review round 2 F1): a line the oracle
		// reads as outside any fence must not be masked, so a mask that
		// hides too much fails as surely as one that hides too little.
		if mask[i] != oracle[i] {
			t.Errorf("line %d: fence mask=%t, independent oracle=%t: %q", i+1, mask[i], oracle[i], lines[i])
		}
	}
}

// TestOwnedSectionLinesFenceOracle checks the oracle rule on fixed fixtures:
// every fixture line the oracle marks fenced stays empty in the output — a
// fence detector that found no fences would leak these lines — and the
// near-fence forms (a short run, an info string, a longer closer, an
// indented fence) mark exactly the lines the grammar says.
func TestOwnedSectionLinesFenceOracle(t *testing.T) {
	for _, lines := range [][]string{
		{"- `a.go`", "```", "- `b.go`", "```"},
		{"~~~", "- `c.go`", "~~~", "- `d.go`"},
		{"```", "- `e.go`", "````", "```"},
		{"```js", "- `f.go`", "```"},
		{"   ```", "- `g.go`", "   ```"},
		{"```", "- `h.go`", "``", "- `i.go`", "```"},
		{"~~~", "- `j.go`", "```", "- `k.go`", "~~~"},
		{"- `l.go`"},
	} {
		checkOwnedSectionLines(t, lines)
	}
	// Four spaces indent the line as code, never as a fence — the first
	// fuzz counterexample of this oracle: the reader keeps every line and
	// the oracle marks none of them.
	indented := []string{"    ```", "- `m.go`", "    ```"}
	checkOwnedSectionLines(t, indented)
	kept, _ := OwnedSectionLines(indented)
	for i := range indented {
		if kept[i] != indented[i] {
			t.Errorf("line %d = %q, want the indented fence line kept as-is", i+1, kept[i])
		}
	}
}

// TestOwnedSectionLinesKeepsEveryLine checks the position rule on fixed
// fixtures, including the boundary shapes: an empty input, a heading-only
// section and a fence-only section keep one output line per input line.
func TestOwnedSectionLinesKeepsEveryLine(t *testing.T) {
	for _, data := range []string{
		"",
		"## Owned files\n",
		"```\n- `a.go`\n```\n",
		"- `a.go`\n- `b.go`\n",
		"- Owned: src/ui/app.go\n- Orchestrator files: none\n",
	} {
		checkOwnedSectionLines(t, strings.Split(data, "\n"))
	}
}

// FuzzOwnedSectionLines holds the E1 fence rule at the section level through
// the independent oracle: no line the oracle marks fenced appears in the
// output, and the output keeps one line per input line.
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
		checkOwnedSectionLines(t, strings.Split(data, "\n"))
	})
}
