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

// TestReviewRolesCompareWithTheMergeBase pins the SOH-970 rule in every role
// whose dispatch the Baseline ancestry check covers.
func TestReviewRolesCompareWithTheMergeBase(t *testing.T) {
	for _, role := range []string{"reviewer", "security-reviewer", "validator"} {
		t.Run(role, func(t *testing.T) {
			data, err := os.ReadFile(filepath.Join("soho", "roles", role+".md"))
			if err != nil {
				t.Fatal(err)
			}
			for _, rule := range []string{
				"is not an ancestor of HEAD (`git merge-base --is-ancestor <ref> HEAD` exits 1), compare with the merge base (`git merge-base <ref> HEAD`) instead",
				"When the branch was rebased, the right base is the commit that it starts from now.",
				"Do not report that difference as a finding.",
			} {
				if !strings.Contains(string(data), rule) {
					t.Fatalf("skills/soho/roles/%s.md misses the rule %q", role, rule)
				}
			}
		})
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

// TestSkillTextWorkerNeverReleasesItself pins what a worker does when the
// removal of its copy fails (SOH-921): report the line and go on.
func TestSkillTextWorkerNeverReleasesItself(t *testing.T) {
	for rel, wants := range map[string][]string{
		"roles/implementer.md":          {"copy that line to the report and go on", "never run `soho release`"},
		"roles/critical-implementer.md": {"copy that line to the report and go on", "never run `soho release`"},
		"roles/reviewer.md":             {"copy that line to the report and go on", "never run `soho release`"},
		"roles/security-reviewer.md":    {"copy that line to the report and go on", "never run `soho release`"},
		"roles/tester.md":               {"copy that line to the report and go on", "never run `soho release`"},
		"roles/tasker.md":               {"copy that line to the report and go on", "never run `soho release`"},
		"SKILL.md":                      {"reports the printed line and goes on", "a worker cannot release itself"},
		"references/commands.md":        {"the worker reports it and goes on", "a release of the terminal it runs in is refused (exit 2)"},
	} {
		data, err := os.ReadFile(filepath.Join("soho", filepath.FromSlash(rel)))
		if err != nil {
			t.Fatal(err)
		}
		for _, want := range wants {
			if !strings.Contains(string(data), want) {
				t.Errorf("%s does not say %q", rel, want)
			}
		}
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

// TestEditRolesListChangedValues pins the section that wait reads (SOH-893) in
// every role that edits, and in the report template and the user texts.
func TestEditRolesListChangedValues(t *testing.T) {
	files := map[string][]string{
		"soho/templates/report.md": {"## Changed values", "- `116` → `117`", "- removed `old-id`"},
		"soho/SKILL.md":            {"**Stale values advisory.**", "`stale_values`", "a number is searched only when it is declared", "No output carries the old value", "`from`", "import line"},
		"../docs/guide.md":         {"`## Changed values`", "`stale_values`"},
	}
	for _, role := range []string{"implementer", "critical-implementer", "tasker", "designer", "tester", "documenter"} {
		files["soho/roles/"+role+".md"] = []string{"list it under `## Changed values`: ``- `old` → `new` ``, or ``- removed `old` ``", "`wait` searches a number only when it is declared"}
	}
	for name, needles := range files {
		data, err := os.ReadFile(filepath.FromSlash(name))
		if err != nil {
			t.Fatal(err)
		}
		for _, needle := range needles {
			if !strings.Contains(string(data), needle) {
				t.Errorf("%s misses %q", name, needle)
			}
		}
	}
}

// TestHardVerifyAfterAKilledWaitTexts pins what a second run after a killed
// wait does, and what an amendment of a read-only worker does (SOH-996).
func TestHardVerifyAfterAKilledWaitTexts(t *testing.T) {
	for name, needles := range map[string][]string{
		"soho/SKILL.md": {
			"such as the child of a killed wait, holds it",
			"is not killed and ends at its own time bound",
			"a correction when the code hangs or crashes, or the repair",
			"takes the amendment, with one warning that the lines do not run for its role",
		},
		"soho/references/commands.md": {"on the legacy transport the command of a killed wait can still run while the next wait starts the same line in the same worktree"},
		"../docs/guide.md":            {"names both the correction and the repair"},
	} {
		data, err := os.ReadFile(filepath.FromSlash(name))
		if err != nil {
			t.Fatal(err)
		}
		for _, needle := range needles {
			if !strings.Contains(string(data), needle) {
				t.Errorf("%s misses %q", name, needle)
			}
		}
	}
}

// TestRiskRulesReachTheRoles pins the rules of SOH-971, SOH-956 and SOH-958
// where a worker or a brief writer reads them.
func TestRiskRulesReachTheRoles(t *testing.T) {
	const (
		change  = "Loosen, replace or delete what an existing test checks only when the brief asks for that change, and list each one in the report with the reason. Adding a case or an assertion is allowed."
		rewrite = "For a rewritten test, name the mutant that the old test killed and show that the new one kills it too."
		loosen  = "When you remove or loosen an assertion, name the test that still covers the behavior."
		loop    = "A fixture for a rule about a loop has a good item after the skipped one."
		program = "Code that calls an optional program is also tested without that program on the PATH."
		tables  = "](../references/risk-tables.md)"
	)
	files := map[string][]string{
		"roles/reviewer.md": {
			"Check that the test the report names still covers the behavior; do not guess.",
			"Check each item of the `Process lifecycle` section of the implementer's brief with an executed fixture: a child that ignores TERM, a grandchild, an exit after ready.",
			tables,
		},
		"roles/security-reviewer.md": {
			"For each new or changed denial, check that a test pins the order of the checks and that the reason does not reveal, to a caller who cannot see the resource, that it exists.",
			tables,
		},
		"templates/brief.md": {
			"The risk tables in references/risk-tables.md list the cases to test",
			"or `n/a: <reason>` when the slice refuses nobody",
			"\nOrder of checks: ",
			"\n## Process lifecycle (only when the slice starts processes)\n",
			"\n- Processes: ", "\n- Whole tree: ", "\n- TERM to KILL: ", "\n- Readiness: ",
			"After a late edit, run only the tests of the package that changed. Run the complete gate of this brief once, on the final tree.",
		},
		"SKILL.md": {"](references/risk-tables.md)"},
		"references/risk-tables.md": {
			"\n## Every slice\n",
			"\n## Protected routes and denials\n",
			"\n## Parsers and input validators\n",
			"\n## List and query parameters\n",
			"\n## Messages built from data\n",
			"\n## Locks and guards under concurrency\n",
			"\n## Processes\n",
			"\n## State on disk and swaps of a file\n",
			"\n## API documents next to the code\n",
			"\n## User-facing errors\n",
		},
	}
	for _, role := range []string{"implementer", "critical-implementer", "tasker", "tester"} {
		files["roles/"+role+".md"] = []string{change, rewrite, loosen, loop, program}
	}
	files["roles/tester.md"] = append(files["roles/tester.md"], "rewrite it if it is new, and report it if it already existed.")
	for rel, wants := range files {
		t.Run(rel, func(t *testing.T) {
			data, err := os.ReadFile(filepath.Join("soho", filepath.FromSlash(rel)))
			if err != nil {
				t.Fatal(err)
			}
			for _, want := range wants {
				if !strings.Contains(string(data), want) {
					t.Errorf("%s misses %q", rel, want)
				}
			}
		})
	}
}

// TestRolesSayThatWaitKeepsCitedFiles pins the SOH-838 sentence, with the
// same words in every role that writes a report, right after the rule that
// the log goes beside the report: the kept copy is only a safety net.
func TestRolesSayThatWaitKeepsCitedFiles(t *testing.T) {
	const rule = "put the whole log in a .log file beside the report and link it. As a safety net, `wait` keeps each file that the report cites inside your own mutation copy in `<report name without .md>.evidence/` beside the report, up to 5 MiB for each file and 20 files or 20 MiB in all."
	roles, err := filepath.Glob(filepath.Join("soho", "roles", "*.md"))
	if err != nil || len(roles) == 0 {
		t.Fatalf("roles = %v, err=%v", roles, err)
	}
	for _, role := range roles {
		t.Run(filepath.Base(role), func(t *testing.T) {
			data, err := os.ReadFile(role)
			if err != nil {
				t.Fatal(err)
			}
			if n := strings.Count(string(data), rule); n != 1 {
				t.Fatalf("the sentence is there %d times, want 1", n)
			}
		})
	}
}

// TestCopyCitationWarningIsDescribedOnce pins SOH-838: a citation inside a copy
// warns only for a file that wait did not keep, and no text says otherwise.
func TestCopyCitationWarningIsDescribedOnce(t *testing.T) {
	for file, rule := range map[string]string{
		"SKILL.md":                  "one warning names each cited file that was not kept, with the reason; a kept file and the copy itself do not warn.",
		"references/feature-map.md": "one warning names only what was not kept, with its reason,",
	} {
		data, err := os.ReadFile(filepath.Join("soho", filepath.FromSlash(file)))
		if err != nil {
			t.Fatal(err)
		}
		if n := strings.Count(string(data), rule); n != 1 {
			t.Errorf("%s: the rule is there %d times, want 1", file, n)
		}
		if strings.Contains(string(data), "cites a path inside") {
			t.Errorf("%s: the old sentence is back", file)
		}
	}
}
