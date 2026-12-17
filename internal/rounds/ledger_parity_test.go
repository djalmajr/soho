package rounds

import (
	"fmt"
	"math/rand"
	"sort"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/reportscan"
)

// TestSoh562LedgerPriorityScanMatchesFindingMarks pins the ledger's priority
// scan to reportscan.FindingMarks (soh562b review F1): over fixed seeds of
// reports mixing fences, Ruled out and Follow-ups sections, HTML comments,
// list continuations and finding lines with valid and invalid origins and
// class slugs, every finding line carries a unique id, so the ids the scan
// keeps must equal FindingMarks' Numbers exactly.
func TestSoh562LedgerPriorityScanMatchesFindingMarks(t *testing.T) {
	structural := []string{
		"```", "~~~", "````", "## Ruled out", "## Follow-ups", "## Findings", "# Title", "### Sub", "  ## indented in item",
		"- list item", "  continuation", "", "<!-- comment start", "end -->", "<!-- one line -->", "## Ruled out ##", "   ## Follow ups",
		"1. numbered", "plain text", "## Checks",
	}
	valid := []string{
		"- [F%d] [origin: impl] [class: missing-bound] P3 — t",
		"- [F%d] [origin: brief] [class: doc-drift] P1 — t",
		"| [F%d] [origin: unknown] [class: x] | P2 |",
		"- [F%d] [origin: other] [class: x] P3 — bad origin",
		"- [F%d] [origin: impl] [class: Bad_Slug] P3 — bad class",
		"- [F%d] [origin: impl] P3 — no class",
		"  - [F%d] [origin: impl] [class: nested] P2 — nested",
		"<!-- [F%d] [origin: impl] [class: incomment] P3 -->",
	}
	bad := 0
	for seed := int64(0); seed < 600 && bad < 5; seed++ {
		rng := rand.New(rand.NewSource(seed))
		var lines []string
		id := 0
		for i, n := 0, 5+rng.Intn(25); i < n; i++ {
			if rng.Intn(2) == 0 {
				lines = append(lines, structural[rng.Intn(len(structural))])
			} else {
				id++
				lines = append(lines, fmt.Sprintf(valid[rng.Intn(len(valid))], id))
			}
		}
		text := strings.Join(lines, "\n")
		marks := reportscan.FindingMarks(text, nil)
		got := ledgerFindingPriorities(text)
		var gk []int
		for k := range got {
			gk = append(gk, k)
		}
		sort.Ints(gk)
		want := append([]int{}, marks.Numbers...)
		sort.Ints(want)
		if fmt.Sprint(gk) != fmt.Sprint(want) {
			bad++
			t.Errorf("seed %d: scan ids %v != FindingMarks ids %v\n---\n%s\n---", seed, gk, want, text)
		}
	}
}
