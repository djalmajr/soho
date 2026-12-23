package skill

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestSkillTextPins pins the sentences corrected in commit 69af5134 so
// bringing the old text back fails a gate instead of surviving silently.
func TestSkillTextPins(t *testing.T) {
	root := ".."
	read := func(rel string) string {
		t.Helper()
		data, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(rel)))
		if err != nil {
			t.Fatalf("%s: %v", rel, err)
		}
		return string(data)
	}

	skillMD := read("skills/soho/SKILL.md")
	if strings.Contains(skillMD, "`reopen` remains refused") {
		t.Fatalf("skills/soho/SKILL.md contains the corrected-away reopen sentence")
	}

	reviewer := read("skills/soho/roles/reviewer.md")
	step5 := ""
	for _, line := range strings.Split(reviewer, "\n") {
		if strings.HasPrefix(line, "5. ") {
			step5 = line
			break
		}
	}
	if step5 == "" {
		t.Fatalf("skills/soho/roles/reviewer.md has no numbered step 5")
	}
	if strings.Contains(step5, "even when the brief names only focused tests") {
		t.Fatalf("reviewer step 5 contains the corrected-away focused-gates phrase: %s", step5)
	}

	severity := read("skills/soho/references/review-severity.md")
	clause := "confined to test code and only rejecting an equivalent, harmless input, it is P3 unless it hides a real regression"
	if !strings.Contains(severity, clause) {
		t.Fatalf("skills/soho/references/review-severity.md misses the test-only severity clause %q", clause)
	}
}

// TestRolesThatRunCommandsStopOnAChangedOutsideFile pins the SOH-977 rule in
// every role that runs commands: restoring such a file from Git destroyed
// uncommitted work of the owner.
func TestRolesThatRunCommandsStopOnAChangedOutsideFile(t *testing.T) {
	const rule = "When a command changed a file outside your task, stop and report the path first. Do not restore it: `git checkout` and `git restore` on a file that was already modified destroy uncommitted work of the owner."
	for _, role := range []string{
		"implementer", "critical-implementer", "tasker", "designer", "tester",
		"documenter", "reviewer", "security-reviewer", "validator",
		"ui-reviewer", "inspector",
	} {
		t.Run(role, func(t *testing.T) {
			data, err := os.ReadFile(filepath.Join("soho", "roles", role+".md"))
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(string(data), rule) {
				t.Fatalf("skills/soho/roles/%s.md misses the rule %q", role, rule)
			}
		})
	}
}

// TestTestDisclosureTexts pins the SOH-945 disclosure: every text that asks for
// ## Behavior changes from a role that edits tests names both categories and
// the side of the change each line comes from.
func TestTestDisclosureTexts(t *testing.T) {
	const rule = "for a disabled test, the line of the skip itself after the change; for a removed test, the line of its name before the change"
	for rel, wants := range map[string][]string{
		"skills/soho/roles/implementer.md":          {rule},
		"skills/soho/roles/critical-implementer.md": {rule},
		"skills/soho/roles/tester.md":               {rule},
		"skills/soho/roles/designer.md":             {rule},
		"skills/soho/roles/tasker.md":               {rule},
		"skills/soho/templates/report.md":           {"disabled or removed no test", "for a removed test, the line of its name; for a disabled test, the line of the skip itself after the change"},
		"skills/soho/SKILL.md":                      {"`test skipped`: ", "`test removed`: ", "`new_line` instead of `old_line`", "the line of the skip itself after the change", "the line of its name before the change", "A skip on a test that is new in the change is silent", "A skip that now runs always, or covers the whole test, where it was conditional or partial before, is reported", "It does not see subtests", "a build tag, `runIf`, `@EnabledIf…`"},
		"docs/guide.md":                             {"disabled (path and the line of the skip itself after the change) or removed (path and the line of its name before the change)"},
	} {
		data, err := os.ReadFile(filepath.Join("..", filepath.FromSlash(rel)))
		if err != nil {
			t.Fatal(err)
		}
		for _, want := range wants {
			if !strings.Contains(string(data), want) {
				t.Errorf("%s misses %q", rel, want)
			}
		}
	}
}

// TestReportFormsWaitAccepts pins the two report forms wait reads (SOH-984,
// SOH-962) where a worker looks them up: the report template and the tester
// role.
func TestReportFormsWaitAccepts(t *testing.T) {
	const mutant = "- <behavior>: <mutation> → killed by `<test>` (<log path>)"
	for _, rel := range []string{"soho/templates/report.md", "soho/roles/tester.md"} {
		t.Run(rel, func(t *testing.T) {
			data, err := os.ReadFile(filepath.FromSlash(rel))
			if err != nil {
				t.Fatal(err)
			}
			for _, want := range []string{
				mutant,
				"one line that names the log of the whole section",
				"- <layer>: PASS|FAIL|NOT RUN|BLOCKED|n/a|CI-only",
				"goes in bullets indented under its line by two columns or more",
			} {
				if !strings.Contains(strings.ToLower(string(data)), strings.ToLower(want)) {
					t.Errorf("%s misses %q", rel, want)
				}
			}
		})
	}
}
