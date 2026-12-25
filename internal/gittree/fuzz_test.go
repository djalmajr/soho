package gittree

// SOH-824 stage 1: fuzz tests for the Owned item readers. The readers take
// one item line and the backticked spans the caller extracted from it (the
// audit and the scope reader extract them with diffTokenRE, diffreport.go),
// so the targets extract the same tokens and call the readers with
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

	"pgregory.net/rapid"
)

// fuzzInputMaxBytes is the SOH-824 [boundary] bound.
const fuzzInputMaxBytes = 64 * 1024

// quotedTokens extracts the backticked spans of an item with its own scanner
// (SOH-834), not with the diffTokenRE of the readers: a span is one or more
// characters between two backticks on one line. An empty pair starts no span:
// its second backtick can open the next one.
func quotedTokens(item string) []string {
	var tokens []string
	open := -1
	for i := 0; i < len(item); i++ {
		switch item[i] {
		case '\r', '\n':
			open = -1
		case '`':
			if open >= 0 && i > open+1 {
				tokens = append(tokens, item[open+1:i])
				open = -1
			} else {
				open = i
			}
		}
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
	// A section label needs a colon. Without one, every line outside a fence
	// comes back as written (SOH-834): an output of empty lines fails here.
	unlabeled := !strings.Contains(strings.Join(lines, "\n"), ":")
	for i := range lines {
		if unlabeled && !oracle[i] && kept[i] != lines[i] {
			t.Errorf("line %d = %q, want it unchanged: %q", i+1, kept[i], lines[i])
		}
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

// ownedToken is a generated backticked token and whether it names a path. The
// kinds are the ones the Owned grammar documents.
type ownedToken struct {
	text string
	path bool
}

func drawOwnedToken(rt *rapid.T) ownedToken {
	word := rapid.StringMatching(`[a-z][a-z0-9]{0,6}`).Draw(rt, "word")
	folder := rapid.SampledFrom([]string{"src/", "ação/", "my dir/"}).Draw(rt, "folder")
	return rapid.SampledFrom([]ownedToken{
		{folder + word + ".go", true},
		{folder, true},
		{"src/*." + word, true},
		{word + ".mp4", true},
		{word, false},
		{word + ".openChat", false},
		{"ask the " + word, false},
		{word + "ção", false},
	}).Draw(rt, "token")
}

// TestRapidOwnedItemReaders is the SOH-834 positive oracle of the three item
// readers: each returns exactly the path tokens that the generator wrote.
func TestRapidOwnedItemReaders(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		first := ownedToken{"src/" + rapid.StringMatching(`[a-z]{1,6}`).Draw(rt, "first") + ".go", true}
		tokens := []ownedToken{first}
		item := "`" + first.text + "`"
		for range rapid.IntRange(0, 4).Draw(rt, "more") {
			token := drawOwnedToken(rt)
			tokens = append(tokens, token)
			item += rapid.SampledFrom([]string{", ", " and ", " é\xff "}).Draw(rt, "between") + "`" + token.text + "`"
		}
		// The quoted reader takes every span; the anchored one drops the
		// spans inside parentheses.
		var quoted, all, anchored []string
		for _, token := range tokens {
			quoted = append(quoted, token.text)
			if token.path {
				all = append(all, token.text)
				anchored = append(anchored, token.text)
			}
		}
		if rapid.Bool().Draw(rt, "aside") {
			item += " (see `src/aside.go`)"
			quoted = append(quoted, "src/aside.go")
			all = append(all, "src/aside.go")
		}
		item += rapid.SampledFrom([]string{"", "  ", "\r"}).Draw(rt, "trail")
		if got := quotedTokens(item); !reflect.DeepEqual(got, quoted) {
			rt.Fatalf("the scanner of this test read %q from %q, want %q", got, item, quoted)
		}
		if got := OwnedQuotedPaths(item, quoted, "", nil); !reflect.DeepEqual(got, all) {
			rt.Errorf("OwnedQuotedPaths(%q) = %q, want %q", item, got, all)
		}
		if got := OwnedItemPaths(item, quoted, "", nil); !reflect.DeepEqual(got, all) {
			rt.Errorf("OwnedItemPaths(%q) = %q, want %q", item, got, all)
		}
		if got := OwnedItemPathsAnchored(item, quoted, "", nil); !reflect.DeepEqual(got, anchored) {
			rt.Errorf("OwnedItemPathsAnchored(%q) = %q, want %q", item, got, anchored)
		}
	})
}

// TestRapidOwnedSectionLines is the SOH-834 positive oracle of the section
// reader: positive labels are stripped, a negative label hides what follows
// it until the next positive one, fences are left out, and every other line
// comes back as written, at its own position.
func TestRapidOwnedSectionLines(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		var lines, want []string
		var fenced []bool
		add := func(line, kept string, inFence bool) {
			lines, want, fenced = append(lines, line), append(want, kept), append(fenced, inFence)
		}
		excluded := false
		for range rapid.IntRange(1, 10).Draw(rt, "blocks") {
			path := "src/" + rapid.StringMatching(`[a-z]{1,6}`).Draw(rt, "path") + ".go"
			switch rapid.IntRange(0, 3).Draw(rt, "block") {
			case 0:
				line := rapid.SampledFrom([]string{"- `", "  * `", "1. ação `", "caf\xe9 `"}).Draw(rt, "marker") + path + "`" + rapid.SampledFrom([]string{"", "  ", "\r"}).Draw(rt, "trail")
				if excluded {
					add(line, "", false)
				} else {
					add(line, line, false)
				}
			case 1:
				add(rapid.SampledFrom([]string{"- Owned: ", "**Owned:** ", "May edit: ", "- arquivos próprios: "}).Draw(rt, "positive")+path, "- "+path, false)
				excluded = false
			case 2:
				add(rapid.SampledFrom([]string{"- Forbidden: ", "**Do not touch:** ", "Não tocar: "}).Draw(rt, "negative")+path, "", false)
				excluded = true
			case 3:
				marks := rapid.SampledFrom([]string{"```", "~~~~"}).Draw(rt, "fence")
				for _, line := range []string{marks, "- Owned: decoy.go", "- Forbidden: decoy.go", marks[1:], marks} {
					add(line, "", true)
				}
			}
		}
		got, mask := OwnedSectionLines(lines)
		if !reflect.DeepEqual(got, want) || !reflect.DeepEqual(mask, fenced) {
			rt.Fatalf("OwnedSectionLines(%q)\n got %q %v\nwant %q %v", lines, got, mask, want, fenced)
		}
		if got := OwnedSectionLinesWithMask(lines, fenced); !reflect.DeepEqual(got, want) {
			rt.Errorf("OwnedSectionLinesWithMask(%q)\n got %q\nwant %q", lines, got, want)
		}
	})
}
