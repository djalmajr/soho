package dispatch

import "testing"

// SOH-715 (E5): the `!seenListItem` lead-sentence rule in mutation_claims.go
// — a prose block ending in ":" counts as no entry only before the first
// list item of Expected result. After a list item the same prose line is an
// entry, and with no mutation naming it (unstructured entries carry no ID)
// it is reported as uncovered.
func TestMutationClaimsProseColonAfterListItem(t *testing.T) {
	t.Run("E5 prose ending in colon after a list item is reported", func(t *testing.T) {
		body := "## Expected result\n" + // line 1
			"- [E1] first behavior\n" + // line 2
			"More behavior follows:\n" + // line 3
			"- [E2] second behavior\n" + // line 4
			"## Mutations\n" +
			"- [E1] mutation one\n" +
			"- [E2] mutation two\n"
		got := briefMutationClaimCoverage(body, nil)
		if len(got.Uncovered) != 1 || got.Uncovered[0].Line != 3 || got.Uncovered[0].ID != "" {
			t.Fatalf("Uncovered = %+v, want exactly [{Line:3 ID:\"\"}]", got.Uncovered)
		}
	})
	t.Run("E5 control same prose before the first list item is not reported", func(t *testing.T) {
		body := "## Expected result\n" +
			"More behavior follows:\n" +
			"- [E1] first behavior\n" +
			"- [E2] second behavior\n" +
			"## Mutations\n" +
			"- [E1] mutation one\n" +
			"- [E2] mutation two\n"
		got := briefMutationClaimCoverage(body, nil)
		if len(got.Uncovered) != 0 {
			t.Fatalf("Uncovered = %+v, want none (lead prose before the first list item)", got.Uncovered)
		}
	})
}
