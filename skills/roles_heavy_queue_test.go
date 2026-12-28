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
		"Run a heavy command locally only when the brief or the project's role append asks for it",
		"`soho queue run --label <worker name> [--priority release|e2e] -- <command>`",
		"with a shell-tool limit of 2 hours",
		"a wait in the queue is not a failure",
		"On Windows, where the queue does not exist, a heavy command goes to CI",
	}
	for _, role := range []string{"implementer", "critical-implementer", "tester", "validator", "reviewer", "security-reviewer", "inspector", "tasker", "designer"} {
		t.Run(role, func(t *testing.T) {
			data, err := os.ReadFile(filepath.Join("soho", "roles", role+".md"))
			if err != nil {
				t.Fatal(err)
			}
			text := string(data)
			for _, want := range queueNeedles {
				if !strings.Contains(text, want) {
					t.Errorf("skills/soho/roles/%s.md misses the queue text %q", role, want)
				}
			}
			// One queue paragraph: the queue command and the heavy
			// definition each appear exactly once.
			if got := strings.Count(text, "`soho queue run --label <worker name> [--priority release|e2e] -- <command>`"); got != 1 {
				t.Errorf("skills/soho/roles/%s.md carries the queue command %d times, want 1", role, got)
			}
			if got := strings.Count(text, "Heavy means an unfiltered whole suite"); got != 1 {
				t.Errorf("skills/soho/roles/%s.md carries the heavy definition %d times, want 1", role, got)
			}
			if strings.Contains(text, "--priority <release|e2e|normal>") {
				t.Errorf("skills/soho/roles/%s.md still carries the old unconditional priority form", role)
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
