package dispatch

// SOH-593 correction round 1 (F1 slice-size/scope, F3 aliases listing):
// the slice-size counter and the scope reader count exactly the paths
// the lint counts, and `soho lint --aliases` reveals the read-only
// Expected-result headings on their own line.

import (
	"reflect"
	"strings"
	"testing"
)

func TestSoh593SliceSizeProbeBriefReadsRealGoOnly(t *testing.T) {
	lines := []string{"- real.go", "- (só os campos novos do `dispatch.json`)"}
	if got, want := sliceOwnedPaths(lines, ""), []string{"real.go"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("slice-size paths = %q, want %q", got, want)
	}
	body := "# Brief\n# Owned files\n- real.go\n- (só os campos novos do `dispatch.json`)\n# Report contract\nComplete.\n"
	if got, want := scopeOwnedItems(body, nil, ""), []string{"real.go"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("scope paths = %q, want %q", got, want)
	}
	// Review variants: a parenthesized backtick adds no second path, and
	// a prose-opened item names none.
	if got, want := sliceOwnedPaths([]string{"- `a.go` (note `b.go`)", "- (note) `c.go`"}, ""), []string{"a.go"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("slice-size variant paths = %q, want %q", got, want)
	}
}

func TestSoh593FixAliasesListingIncludesReadOnlyHeadings(t *testing.T) {
	lines := BriefAcceptedHeadings(nil)
	wantLine := "Expected result (read-only roles): Questions, What to check, Perguntas, O que conferir"
	found := 0
	for i, line := range lines {
		if line == wantLine {
			found++
			if i == 0 || !strings.HasPrefix(lines[i-1], "Expected result: ") {
				t.Fatalf("read-only line is not right after Expected result: %q then %q", lines[i-1], line)
			}
		}
	}
	if found != 1 {
		t.Fatalf("read-only headings line found %d times, want 1:\n%s", found, strings.Join(lines, "\n"))
	}
	for _, heading := range []string{"Questions", "What to check", "Perguntas", "O que conferir"} {
		if !strings.Contains(linesWantReadOnly(lines), heading) {
			t.Fatalf("listing misses read-only heading %q:\n%s", heading, strings.Join(lines, "\n"))
		}
	}
}

func linesWantReadOnly(lines []string) string {
	for _, line := range lines {
		if strings.HasPrefix(line, "Expected result (read-only roles):") {
			return line
		}
	}
	return ""
}
