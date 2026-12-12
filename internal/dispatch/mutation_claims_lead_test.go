package dispatch

import "testing"

// SOH-709 item 1: a prose lead before the first list item of Expected result
// holds no entry when the section has list items; prose after a list item
// and prose-only sections keep counting as entries.
func TestMutationClaimsLeadProseBlock(t *testing.T) {
	t.Run("E1 lead sentence before labelled items is not an entry", func(t *testing.T) {
		body := "## Expected result\n" +
			"All in internal/x.go, using the helper:\n" +
			"- [E1] first behavior\n" +
			"- [E2] second behavior\n" +
			"## Mutations\n" +
			"- [E1] mutation one\n" +
			"- [E2] mutation two\n"
		got := briefMutationClaimCoverage(body, nil)
		if len(got.Uncovered) != 0 {
			t.Fatalf("Uncovered = %+v, want none (lead prose must not warn)", got.Uncovered)
		}
	})
	t.Run("E2 prose paragraph after a list item still warns", func(t *testing.T) {
		body := "## Expected result\n" + // line 1
			"- [E1] first behavior\n" + // line 2
			"A trailing prose paragraph.\n" + // line 3
			"## Mutations\n" +
			"- [E1] mutation one\n"
		got := briefMutationClaimCoverage(body, nil)
		if len(got.Uncovered) != 1 || got.Uncovered[0].Line != 3 || got.Uncovered[0].ID != "" {
			t.Fatalf("Uncovered = %+v, want exactly [{Line:3 ID:\"\"}]", got.Uncovered)
		}
	})
	t.Run("E3 prose-only section keeps today's behavior", func(t *testing.T) {
		body := "## Expected result\n" +
			"Only prose here, no list items at all.\n" +
			"## Mutations\n" +
			"- [E1] mutation one\n"
		got := briefMutationClaimCoverage(body, nil)
		if len(got.Uncovered) != 1 || got.Uncovered[0].Line != 2 || got.Uncovered[0].ID != "" {
			t.Fatalf("Uncovered = %+v, want exactly [{Line:2 ID:\"\"}]", got.Uncovered)
		}
	})
}
