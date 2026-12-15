package skill

import (
	"strings"
	"testing"
)

// SOH-434 item 1: the four roles carry the project-lock/lease/queue-ticket
// rule, and the validator also carries the named-environment rule.
func TestSoh434RolesCarryLeaseRule(t *testing.T) {
	leaseRule := []string{
		"A project lock, lease or queue ticket is taken only through the wrapper the brief or `VALIDATION.md` names",
		"is released before the report; the report lists what you held",
	}
	for _, name := range []string{"validator.md", "implementer.md", "critical-implementer.md", "tester.md"} {
		body := roleBody(t, name)
		for _, phrase := range leaseRule {
			if !strings.Contains(body, phrase) {
				t.Errorf("%s: missing lease rule %q", name, phrase)
			}
		}
	}
	validator := roleBody(t, "validator.md")
	for _, phrase := range []string{
		"Validate in the environment the brief names",
		"never start a local server or queue a job the brief does not ask for",
		"when the named environment does not answer, the item is `BLOCKED`",
	} {
		if !strings.Contains(validator, phrase) {
			t.Errorf("validator.md: missing named-environment rule %q", phrase)
		}
	}
}
