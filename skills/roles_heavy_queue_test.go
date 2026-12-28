package skill

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestRolesCarryTheHeavyQueueText pins SOH-1026: the nine roles that run
// commands carry the heavy-command and queue text, and the six roles that
// own the suite rule carry it too.
func TestRolesCarryTheHeavyQueueText(t *testing.T) {
	queueNeedles := []string{
		"Heavy means an unfiltered whole suite",
		"`cargo test`/`cargo nextest run`/`cargo clippy`/`cargo build` with `--workspace` or `--all`",
		"`playwright test` or `e2e run` with no file",
		"a `queue.heavy` prefix",
		"`soho queue run --label <worker name> -- …`",
		"a limit of 2 hours",
		"a wait in the queue is not a failure",
	}
	for _, role := range []string{"implementer", "critical-implementer", "tester", "validator", "reviewer", "security-reviewer", "inspector", "tasker", "designer"} {
		t.Run(role, func(t *testing.T) {
			data, err := os.ReadFile(filepath.Join("soho", "roles", role+".md"))
			if err != nil {
				t.Fatal(err)
			}
			for _, want := range queueNeedles {
				if !strings.Contains(string(data), want) {
					t.Errorf("skills/soho/roles/%s.md misses the queue text %q", role, want)
				}
			}
		})
	}
	authorRule := "During the work, run only the tests of what changed, and list what did not run."
	for _, role := range []string{"implementer", "critical-implementer", "tasker"} {
		data, err := os.ReadFile(filepath.Join("soho", "roles", role+".md"))
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(data), authorRule) {
			t.Errorf("skills/soho/roles/%s.md misses the author suite rule", role)
		}
	}
	reviewRule := []string{
		"Accept a record of a whole suite (from CI, or the raw output with its commit) and do not run it again",
		"your own mutants, new inputs and the named tests of the change",
		"Never accept an \"equivalent mutant\" without checking it",
		"A brief that asks for a whole suite still wins",
	}
	for _, role := range []string{"reviewer", "security-reviewer", "inspector"} {
		data, err := os.ReadFile(filepath.Join("soho", "roles", role+".md"))
		if err != nil {
			t.Fatal(err)
		}
		for _, want := range reviewRule {
			if !strings.Contains(string(data), want) {
				t.Errorf("skills/soho/roles/%s.md misses the suite-record rule %q", role, want)
			}
		}
	}
}
