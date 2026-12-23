package dispatch

import (
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/platform"
)

// SOH-775, SOH-776, SOH-777 and SOH-774: the four brief-quality
// suggestions. Every case runs BriefLintFindings on a brief file over a
// throwaway git repository, in warn and strict alike: the warning rides
// the Warnings channel only and never joins MissingMessage (E2: strict
// never refuses for these), and brief_lint=off silences it like every
// other finding.

const (
	sohlintdVariantsWarning = "speaks of parsing or matching"
	sohlintdReadonlyWarning = "claims a read-only mode"
	sohlintdRunnerWarning   = "owns a CI job file"
	sohlintdGitleaksWarning = "gitleaks dir"
)

// TestSoh775LintVariantsSuggestion is E1 for SOH-775: a parsing or
// matching brief with no Class variants section and no Variants: line
// warns; the Variants: line (with the SOH-758 n/a grammar), the section
// itself and a Review: line silence it; fenced or backticked words and a
// read-only role never fire it.
func TestSoh775LintVariantsSuggestion(t *testing.T) {
	repo, env := scopeFixtureRepo(t, map[string]string{"a.txt": "x\n"})
	cases := []struct {
		name     string
		goal     string
		expected string
		extra    []string
		opts     BriefLintOptions
		want     bool
	}{
		{"parse word in Goal warns", "Parse the input path before writing.", "Done.", nil, BriefLintOptions{}, true},
		{"match word in Expected result warns", "Do the slice.", "The test must match the expected output.", nil, BriefLintOptions{}, true},
		{"regex phrase warns", "Do the slice.", "Cover the regex rule of the matcher.", nil, BriefLintOptions{}, true},
		{"normalizar and casar warn", "Do the slice.", "normalizar o caminho antes de casar.", nil, BriefLintOptions{}, true},
		{"expressão regular phrase warns", "Do the slice.", "Cobrir a expressão regular do lexer.", nil, BriefLintOptions{}, true},
		{"Variants line silences", "Parse the input path.", "Done.", []string{"Variants: comment, prefix, trailing slash"}, BriefLintOptions{}, false},
		{"Variants n/a reason silences", "Parse the input path.", "Done.", []string{"Variants: n/a: no parsing in this slice"}, BriefLintOptions{}, false},
		{"Variants uppercase N/A with reason silences", "Parse the input path.", "Done.", []string{"Variants: N/A: no parsing in this slice"}, BriefLintOptions{}, false},
		{"Variants n/a without reason warns", "Parse the input path.", "Done.", []string{"Variants: n/a:"}, BriefLintOptions{}, true},
		{"Variants empty warns", "Parse the input path.", "Done.", []string{"Variants:"}, BriefLintOptions{}, true},
		{"indented Variants does not silence", "Parse the input path.", "Done.", []string{" Variants: comment"}, BriefLintOptions{}, true},
		{"list item Variants does not silence", "Parse the input path.", "Done.", []string{"- Variants: comment"}, BriefLintOptions{}, true},
		{"Class variants section silences", "Parse the input path.", "Done.\n\n## Class variants\n\n- V1: trailing slash\n", nil, BriefLintOptions{}, false},
		{"Review line silences", "Parse the input path.", "Done.", []string{"Review: /nonexistent/review.md"}, BriefLintOptions{}, false},
		{"word inside fenced code only is silent", "Do the slice.", "Done.\n\n```\nmatch the parser\n```", nil, BriefLintOptions{}, false},
		{"word inside inline code is silent", "Do the `parse` slice.", "Done.", nil, BriefLintOptions{}, false},
		{"no trigger word", "Rename the flag.", "Done.", nil, BriefLintOptions{}, false},
		{"read-only role never warns", "Parse the input path.", "Done.", nil, BriefLintOptions{ReadOnly: true}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			for _, mode := range []string{"warn", "strict"} {
				env["SOHO_BRIEF_LINT"] = mode
				file := soh599Brief(t, repo, "backend", tc.goal, tc.expected, tc.extra, []string{"a.txt"})
				got := soh599Lint(t, file, env, tc.opts)
				if soh599Warns(got.Warnings, sohlintdVariantsWarning) != tc.want {
					t.Errorf("%s: Warnings = %#v, want variants warning=%v", mode, got.Warnings, tc.want)
				}
				// E2: the suggestion never joins the refusal message.
				if strings.Contains(got.MissingMessage, sohlintdVariantsWarning) {
					t.Errorf("%s: MissingMessage = %q, want no variants refusal", mode, got.MissingMessage)
				}
			}
		})
	}
	env["SOHO_BRIEF_LINT"] = "off"
	file := soh599Brief(t, repo, "backend", "Parse the input path.", "Done.", nil, []string{"a.txt"})
	if got := soh599Lint(t, file, env, BriefLintOptions{}); soh599Warns(got.Warnings, sohlintdVariantsWarning) {
		t.Errorf("off: Warnings = %#v, want silence", got.Warnings)
	}
}

// TestSoh776LintReadonlyProofSuggestion is E1 for SOH-776: a brief claiming
// a read-only mode with no Verify: line and no Read-only proof: line warns;
// either line silences it; the trigger is whole-token and section-scoped,
// so --plan never matches --planned or planned, fenced claims never count
// and a read-only role never fires.
func TestSoh776LintReadonlyProofSuggestion(t *testing.T) {
	repo, env := scopeFixtureRepo(t, map[string]string{"a.txt": "x\n"})
	cases := []struct {
		name     string
		goal     string
		expected string
		extra    []string
		opts     BriefLintOptions
		want     bool
	}{
		{"--check claim warns", "Do the slice.", "The checker runs --check on the tree.", nil, BriefLintOptions{}, true},
		{"--dry-run claim warns", "Do the slice.", "Run --dry-run before the change.", nil, BriefLintOptions{}, true},
		{"--plan claim warns", "Do the slice.", "The setup runs --plan first.", nil, BriefLintOptions{}, true},
		{"não grava warns", "Do the slice.", "O modo não grava nada.", nil, BriefLintOptions{}, true},
		{"does not write warns", "Do the slice.", "The command does not write state.", nil, BriefLintOptions{}, true},
		{"no writes warns", "Do the slice.", "The job makes no writes to the tree.", nil, BriefLintOptions{}, true},
		{"read-only mode warns", "Do the slice.", "Enter read-only mode first.", nil, BriefLintOptions{}, true},
		{"dry run warns", "Do the slice.", "Do a dry run before the change.", nil, BriefLintOptions{}, true},
		{"--planned is not the flag", "Do the slice.", "The --planned flag is renamed.", nil, BriefLintOptions{}, false},
		{"planned is not the flag", "Do the slice.", "The planned change is listed.", nil, BriefLintOptions{}, false},
		{"Verify line silences", "Do the slice.", "The checker runs --check on the tree.", []string{"Verify: sha256sum a.txt → ok"}, BriefLintOptions{}, false},
		{"Hard verify line silences", "Do the slice.", "The checker runs --check on the tree.", []string{"Hard verify: sha256sum a.txt → ok"}, BriefLintOptions{}, false},
		{"Read-only proof line silences", "Do the slice.", "The checker runs --check on the tree.", []string{"Read-only proof: sha256 and mtime equal before and after"}, BriefLintOptions{}, false},
		{"Read-only proof n/a reason silences", "Do the slice.", "The checker runs --check on the tree.", []string{"Read-only proof: n/a: the mode writes nothing to measure"}, BriefLintOptions{}, false},
		{"Read-only proof n/a without reason warns", "Do the slice.", "The checker runs --check on the tree.", []string{"Read-only proof: n/a:"}, BriefLintOptions{}, true},
		{"Read-only proof empty warns", "Do the slice.", "The checker runs --check on the tree.", []string{"Read-only proof:"}, BriefLintOptions{}, true},
		{"indented Read-only proof does not silence", "Do the slice.", "The checker runs --check on the tree.", []string{" Read-only proof: sha256"}, BriefLintOptions{}, true},
		{"claim inside fenced code only is silent", "Do the slice.", "Done.\n\n```\n--check --dry-run\n```", nil, BriefLintOptions{}, false},
		{"claim inside inline code is silent", "The `--check` mode of the tool.", "Done.", nil, BriefLintOptions{}, false},
		{"no claim", "Rename the flag.", "Done.", nil, BriefLintOptions{}, false},
		{"read-only role never warns", "Do the slice.", "The checker runs --check on the tree.", nil, BriefLintOptions{ReadOnly: true}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			for _, mode := range []string{"warn", "strict"} {
				env["SOHO_BRIEF_LINT"] = mode
				file := soh599Brief(t, repo, "backend", tc.goal, tc.expected, tc.extra, []string{"a.txt"})
				got := soh599Lint(t, file, env, tc.opts)
				if soh599Warns(got.Warnings, sohlintdReadonlyWarning) != tc.want {
					t.Errorf("%s: Warnings = %#v, want read-only warning=%v", mode, got.Warnings, tc.want)
				}
				// E2: the suggestion never joins the refusal message.
				if strings.Contains(got.MissingMessage, sohlintdReadonlyWarning) {
					t.Errorf("%s: MissingMessage = %q, want no read-only refusal", mode, got.MissingMessage)
				}
			}
		})
	}
	env["SOHO_BRIEF_LINT"] = "off"
	file := soh599Brief(t, repo, "backend", "Do the slice.", "The checker runs --check on the tree.", nil, []string{"a.txt"})
	if got := soh599Lint(t, file, env, BriefLintOptions{}); soh599Warns(got.Warnings, sohlintdReadonlyWarning) {
		t.Errorf("off: Warnings = %#v, want silence", got.Warnings)
	}
}

// TestSoh777LintRunnerProofSuggestion is E1 for SOH-777: an Owned files
// section naming a CI job file — exact, directory, glob or backticked —
// with no Runner proof: line warns; the line (with the SOH-758 n/a grammar)
// silences it; unrelated Owned paths, a prose-first item, a read-only role
// and the fenced line never fire it.
func TestSoh777LintRunnerProofSuggestion(t *testing.T) {
	repo, env := scopeFixtureRepo(t, map[string]string{"a.txt": "x\n"})
	cases := []struct {
		name     string
		goal     string
		expected string
		owned    []string
		extra    []string
		opts     BriefLintOptions
		want     bool
	}{
		{"workflow file Owned warns", "Do the slice.", "Done.", []string{".github/workflows/check.yml"}, nil, BriefLintOptions{}, true},
		{"workflows directory Owned warns", "Do the slice.", "Done.", []string{".github/workflows/"}, nil, BriefLintOptions{}, true},
		{"workflows glob Owned warns", "Do the slice.", "Done.", []string{".github/workflows/*.yml"}, nil, BriefLintOptions{}, true},
		{"gitlab glob Owned warns", "Do the slice.", "Done.", []string{".gitlab*"}, nil, BriefLintOptions{}, true},
		{"gitlab-ci Owned warns", "Do the slice.", "Done.", []string{".gitlab-ci.yml"}, nil, BriefLintOptions{}, true},
		{"backticked workflow path warns", "Do the slice.", "Done.", []string{"`.github/workflows/check.yml`"}, nil, BriefLintOptions{}, true},
		{"Runner proof line silences", "Do the slice.", "Done.", []string{".github/workflows/check.yml"}, []string{"Runner proof: the runner proves the pwsh matrix"}, BriefLintOptions{}, false},
		{"Runner proof n/a reason silences", "Do the slice.", "Done.", []string{".github/workflows/check.yml"}, []string{"Runner proof: n/a: the job runs on push to main only"}, BriefLintOptions{}, false},
		{"Runner proof n/a without reason warns", "Do the slice.", "Done.", []string{".github/workflows/check.yml"}, []string{"Runner proof: n/a:"}, BriefLintOptions{}, true},
		{"Runner proof empty warns", "Do the slice.", "Done.", []string{".github/workflows/check.yml"}, []string{"Runner proof:"}, BriefLintOptions{}, true},
		{"indented Runner proof does not silence", "Do the slice.", "Done.", []string{".github/workflows/check.yml"}, []string{" Runner proof: the runner"}, BriefLintOptions{}, true},
		{"unrelated Owned is silent", "Do the slice.", "Done.", []string{"internal/lint/lint.go"}, nil, BriefLintOptions{}, false},
		{"prose-first item does not warn", "Do the slice.", "Done.", []string{"the `.github/workflows/check.yml` job"}, nil, BriefLintOptions{}, false},
		{"CI path in fenced prose is silent", "Do the slice.", "Done.\n\n```\n.github/workflows/check.yml\n```", []string{"a.txt"}, nil, BriefLintOptions{}, false},
		{"read-only role never warns", "Do the slice.", "Done.", []string{".github/workflows/check.yml"}, nil, BriefLintOptions{ReadOnly: true}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			for _, mode := range []string{"warn", "strict"} {
				env["SOHO_BRIEF_LINT"] = mode
				file := soh599Brief(t, repo, "backend", tc.goal, tc.expected, tc.extra, tc.owned)
				got := soh599Lint(t, file, env, tc.opts)
				if soh599Warns(got.Warnings, sohlintdRunnerWarning) != tc.want {
					t.Errorf("%s: Warnings = %#v, want runner warning=%v", mode, got.Warnings, tc.want)
				}
				// E2: the suggestion never joins the refusal message.
				if strings.Contains(got.MissingMessage, sohlintdRunnerWarning) {
					t.Errorf("%s: MissingMessage = %q, want no runner refusal", mode, got.MissingMessage)
				}
			}
		})
	}
	env["SOHO_BRIEF_LINT"] = "off"
	file := soh599Brief(t, repo, "backend", "Do the slice.", "Done.", nil, []string{".github/workflows/check.yml"})
	if got := soh599Lint(t, file, env, BriefLintOptions{}); soh599Warns(got.Warnings, sohlintdRunnerWarning) {
		t.Errorf("off: Warnings = %#v, want silence", got.Warnings)
	}
}

// TestSoh774LintSecretsGateSuggestion is E1 for SOH-774: a tree with a
// gitleaks gate (.gitleaksignore, gitleaks in a workflow, .gitlab-ci.yml or
// VALIDATION.md) and a brief mentioning no gitleaks warns; a brief that
// mentions gitleaks, a tree without a gate and a read-only role never fire
// it. The workflow without the word proves the plain-text check reads
// content, not mere existence. The test name keeps the word gitleaks out of
// itself: the fixture repo path rides the brief's Worktree: line, and a name
// holding the word would silence every case through the body check.
func TestSoh774LintSecretsGateSuggestion(t *testing.T) {
	ignoresRepo, ignoresEnv := scopeFixtureRepo(t, map[string]string{".gitleaksignore": "# the gate is live\n"})
	workflowRepo, workflowEnv := scopeFixtureRepo(t, map[string]string{".github/workflows/check.yml": "name: check\njobs:\n  gate:\n    steps:\n      - run: gitleaks dir .\n"})
	plainWorkflowRepo, plainWorkflowEnv := scopeFixtureRepo(t, map[string]string{".github/workflows/check.yml": "name: check\njobs:\n  test:\n    runs-on: ubuntu-latest\n"})
	gitlabRepo, gitlabEnv := scopeFixtureRepo(t, map[string]string{".gitlab-ci.yml": "gate:\n  script:\n    - gitleaks dir .\n"})
	validationRepo, validationEnv := scopeFixtureRepo(t, map[string]string{"VALIDATION.md": "# Validation\n\nThe secrets gate runs gitleaks dir on the touched paths.\n"})
	plainRepo, plainEnv := scopeFixtureRepo(t, map[string]string{"a.txt": "x\n"})
	// Review F1: the file read folds case, and it stops at the read limit.
	upperRepo, upperEnv := scopeFixtureRepo(t, map[string]string{".github/workflows/check.yml": "name: check\njobs:\n  gate:\n    steps:\n      - run: GITLEAKS dir .\n"})
	pastLimitRepo, pastLimitEnv := scopeFixtureRepo(t, map[string]string{".github/workflows/check.yml": "name: check\n" + strings.Repeat("# pad\n", gitleaksGateReadLimit/6+1) + "      - run: gitleaks dir .\n"})
	cases := []struct {
		name string
		repo string
		env  platform.Env
		goal string
		opts BriefLintOptions
		want bool
	}{
		{".gitleaksignore gate warns", ignoresRepo, ignoresEnv, "Do the slice.", BriefLintOptions{}, true},
		{"brief mentions gitleaks is silent", ignoresRepo, ignoresEnv, "Run gitleaks dir on the touched paths.", BriefLintOptions{}, false},
		{"workflow mentioning gitleaks warns", workflowRepo, workflowEnv, "Do the slice.", BriefLintOptions{}, true},
		{"workflow without gitleaks is silent", plainWorkflowRepo, plainWorkflowEnv, "Do the slice.", BriefLintOptions{}, false},
		{"gitlab-ci mentioning gitleaks warns", gitlabRepo, gitlabEnv, "Do the slice.", BriefLintOptions{}, true},
		{"VALIDATION.md mentioning gitleaks warns", validationRepo, validationEnv, "Do the slice.", BriefLintOptions{}, true},
		{"tree without a gate is silent", plainRepo, plainEnv, "Do the slice.", BriefLintOptions{}, false},
		{"capitalised Gitleaks in the brief is silent", ignoresRepo, ignoresEnv, "Run Gitleaks on the touched paths.", BriefLintOptions{}, false},
		{"upper-case GITLEAKS in a workflow warns", upperRepo, upperEnv, "Do the slice.", BriefLintOptions{}, true},
		{"gitleaks past the read limit is not seen", pastLimitRepo, pastLimitEnv, "Do the slice.", BriefLintOptions{}, false},
		{"read-only role never warns", ignoresRepo, ignoresEnv, "Do the slice.", BriefLintOptions{ReadOnly: true}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			for _, mode := range []string{"warn", "strict"} {
				tc.env["SOHO_BRIEF_LINT"] = mode
				file := soh599Brief(t, tc.repo, "backend", tc.goal, "Done.", nil, []string{"None."})
				got := soh599Lint(t, file, tc.env, tc.opts)
				if soh599Warns(got.Warnings, sohlintdGitleaksWarning) != tc.want {
					t.Errorf("%s: Warnings = %#v, want gitleaks warning=%v", mode, got.Warnings, tc.want)
				}
				// E2: the suggestion never joins the refusal message.
				if strings.Contains(got.MissingMessage, sohlintdGitleaksWarning) {
					t.Errorf("%s: MissingMessage = %q, want no gitleaks refusal", mode, got.MissingMessage)
				}
			}
		})
	}
	ignoresEnv["SOHO_BRIEF_LINT"] = "off"
	file := soh599Brief(t, ignoresRepo, "backend", "Do the slice.", "Done.", nil, []string{"None."})
	if got := soh599Lint(t, file, ignoresEnv, BriefLintOptions{}); soh599Warns(got.Warnings, sohlintdGitleaksWarning) {
		t.Errorf("off: Warnings = %#v, want silence", got.Warnings)
	}
}
