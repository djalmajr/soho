package briefscope

// SOH-834: the property test for the scope lines of a brief. The raw-byte
// target of Parse is FuzzScopeQueryDeclarations in internal/dispatch, next to
// the argv builder that reads its answer.

import (
	"reflect"
	"strings"
	"testing"

	"pgregory.net/rapid"
)

// TestRapidParse writes scope lines of every kind among prose, list items and
// fences that hold decoys. The expected Scope is what the generator wrote.
func TestRapidParse(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		var lines []string
		add := func(line string) int {
			lines = append(lines, line)
			return len(lines)
		}
		decoys := []string{"Scope query: git grep decoy", "Scope query: rm", "Removes: decoy", "Changes: decoy", "Sweep: report", "Sweep: decoy"}
		decoy := func() string { return rapid.SampledFrom(decoys).Draw(rt, "decoy") }
		fence := func(closed bool) {
			char, other := "`", "~~~~~~"
			if rapid.Bool().Draw(rt, "tildes") {
				char, other = "~", "``````"
			}
			marks := strings.Repeat(char, rapid.IntRange(3, 5).Draw(rt, "fenceSize"))
			add(marks + rapid.SampledFrom([]string{"", "text"}).Draw(rt, "fenceInfo"))
			add(rapid.SampledFrom([]string{"<!-- opens in a fence", other, marks[1:], marks + " text"}).Draw(rt, "nearFence"))
			add(decoy())
			if closed {
				add(marks + rapid.SampledFrom([]string{"", char, "  "}).Draw(rt, "fenceEnd"))
			}
		}
		noise := func() {
			for range rapid.IntRange(0, 2).Draw(rt, "noiseBlocks") {
				switch rapid.IntRange(0, 2).Draw(rt, "noiseKind") {
				case 0:
					add(rapid.SampledFrom([]string{"", "ação: é", "caf\xe9 is not UTF-8", "## Removes:"}).Draw(rt, "prose"))
				case 1:
					add("- " + decoy()) // the grammar is column zero
				case 2:
					fence(true)
				}
			}
		}
		word := func() string {
			return rapid.StringMatching(`[A-Za-z_][A-Za-z0-9_.-]{0,7}`).Draw(rt, "word") + rapid.SampledFrom([]string{"", "ção"}).Draw(rt, "wordEnd")
		}
		// identifiers returns the names and how the line writes them.
		identifiers := func() ([]string, string) {
			names := make([]string, rapid.IntRange(1, 3).Draw(rt, "names"))
			for i := range names {
				names[i] = word()
			}
			return names, strings.Join(names, rapid.SampledFrom([]string{",", ", ", " , "}).Draw(rt, "comma"))
		}
		trail := func() string { return rapid.SampledFrom([]string{"", "  \t"}).Draw(rt, "trail") }

		var want Scope
		swept := false
		for range rapid.IntRange(1, 6).Draw(rt, "declarations") {
			noise()
			switch rapid.IntRange(0, 4).Draw(rt, "kind") {
			case 0:
				command := rapid.SampledFrom([]string{"git grep -n -e '", "git ls-files '"}).Draw(rt, "query") + word() + " x'"
				want.Queries = append(want.Queries, ScopeQuery{Line: add("Scope query: " + command + trail()), Command: command})
			case 1:
				names, text := identifiers()
				want.Removes = append(want.Removes, Removes{Line: add("Removes: " + text + trail()), Identifiers: names})
			case 2:
				names, text := identifiers()
				want.Changes = append(want.Changes, Changes{Line: add("Changes: " + text + trail()), Identifiers: names})
			case 3:
				value := rapid.SampledFrom([]string{"report", "fix-owned"}).Draw(rt, "sweep")
				at := add("Sweep: " + value + trail())
				if swept {
					want.Malformed = append(want.Malformed, Malformed{at, "Sweep", "more than one Sweep: line"})
				} else {
					want.Sweep, swept = &Sweep{Line: at, Value: value}, true
				}
			case 4:
				want.Malformed = append(want.Malformed, Malformed{add("Removes:" + trail()), "Removes", "no identifier"})
			}
		}
		noise()
		if rapid.Bool().Draw(rt, "unclosedFence") {
			fence(false)
		}
		body := strings.Join(lines, rapid.SampledFrom([]string{"\n", "\r\n"}).Draw(rt, "lineEnd"))
		if got := Parse(body); !reflect.DeepEqual(got, want) {
			rt.Fatalf("Parse(%q)\n got %+v\nwant %+v", body, got, want)
		}
	})
}
