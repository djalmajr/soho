package dispatch

// SOH-593/SOH-542: short actionable lint warnings. Fixtures are built from
// the shapes the cards quote (the real 05/12 briefs are not in the repo):
// a review brief with a Perguntas section and no Expected result, and an
// Owned files note "(só os campos novos do `dispatch.json`)".

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/platform"
)

func soh593Lint(t *testing.T, root, body string, options BriefLintOptions) BriefLintResult {
	t.Helper()
	brief := filepath.Join(root, "brief.md")
	if err := os.WriteFile(brief, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	env := platform.Env{
		"SOHO_BRIEF_LINT":         "warn",
		"HOME":                    root,
		"USERPROFILE":             root,
		"XDG_CONFIG_HOME":         root,
		"SOHO_BRIEF_LINT_ALIASES": "",
		"TMPDIR":                  root,
	}
	ctx := &core.Config{Entries: map[string]core.ConfigEntry{}}
	return BriefLintFindings(brief, ctx, env, options)
}

func TestSoh593MissingSectionWarningIsOneLineWithAliasesCommand(t *testing.T) {
	root := t.TempDir()
	body := "## Expected result\nDone\n## Owned files\n- a.go\n## Report\nNo commit.\n"
	got := soh593Lint(t, root, body, BriefLintOptions{WorkerCwd: root}).MissingMessage
	if !strings.Contains(got, "[Goal]") || !strings.Contains(got, "[Forbidden]") {
		t.Fatalf("missing labels gone: %q", got)
	}
	if !strings.Contains(got, "soho lint --aliases") {
		t.Fatalf("warning does not name the aliases command: %q", got)
	}
	if strings.Contains(got, "\n") {
		t.Fatalf("warning is not one line: %q", got)
	}
	// The whole alias list no longer rides the warning.
	for _, heading := range []string{"Objetivo", "Restrições", "add your own with brief_lint_aliases"} {
		if strings.Contains(got, heading) {
			t.Fatalf("warning still spells out %q: %q", heading, got)
		}
	}
}

func TestSoh593AcceptedHeadingsListing(t *testing.T) {
	aliases, ignored := ParseBriefLintAliases("Goal=Pedido do dono")
	if len(ignored) != 0 {
		t.Fatalf("ignored aliases: %q", ignored)
	}
	lines := BriefAcceptedHeadings(aliases)
	joined := strings.Join(lines, "\n")
	for _, want := range []string{
		"Goal: Goal, Objetivo, Meta, Pedido do dono",
		"Expected result: Expected result, Acceptance, Definition of done, Resultado esperado",
		"Owned files: Owned files, Owned, Arquivos",
		"Forbidden: Forbidden, Non-goals, Constraints, Proibido",
		"Report: Report, Relatório",
		"Checklist: Checklist, Lista de tarefas",
	} {
		if !strings.Contains(joined, want) {
			t.Fatalf("accepted headings missing %q:\n%s", want, joined)
		}
	}
}

func TestSoh593ReadOnlyExpectedResultAliases(t *testing.T) {
	for _, heading := range []string{"Perguntas", "O que conferir", "Questions", "What to check"} {
		body := "## Goal\nReview it.\n## " + heading + "\n- the question\n## Forbidden\nNo commit or push.\n## Report\nDone.\n"
		if got := BriefMissingSections(body, true, nil); strings.Contains(got, "[Expected result]") {
			t.Fatalf("read-only heading %q still warns Expected result: %q", heading, got)
		}
		// The same heading does not satisfy an edit role.
		if got := BriefMissingSections(body, false, nil); !strings.Contains(got, "[Expected result]") {
			t.Fatalf("edit role with %q lost the Expected result warning: %q", heading, got)
		}
	}
	// A read-only brief with neither heading still warns.
	body := "## Goal\nReview it.\n## Forbidden\nNo commit or push.\n## Report\nDone.\n"
	if got := BriefMissingSections(body, true, nil); !strings.Contains(got, "[Expected result]") {
		t.Fatalf("read-only brief without questions lost the warning: %q", got)
	}
	// Integration: the findings of a read-only review brief carry no
	// missing Expected result fault.
	root := t.TempDir()
	findings := soh593Lint(t, root, "## Goal\nReview it.\n## Perguntas\n- por quê?\n## Forbidden\nNo commit or push.\n## Report\nDone.\n", BriefLintOptions{ReadOnly: true, WorkerCwd: root})
	if strings.Contains(findings.MissingMessage, "[Expected result]") {
		t.Fatalf("read-only findings still fault Expected result: %q", findings.MissingMessage)
	}
}

func TestSoh593OwnedParenthesizedBacktickIsNotAPath(t *testing.T) {
	root := t.TempDir()
	body := "# Goal\nDo it.\n# Expected result\nDone.\n# Owned files\n- real.go\n- (só os campos novos do `dispatch.json`)\n# Forbidden\nNo commit or push.\n# Report\nDone.\n"
	if err := os.WriteFile(filepath.Join(root, "real.go"), []byte("package x\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	findings := soh593Lint(t, root, body, BriefLintOptions{WorkerCwd: root})
	for _, warning := range findings.Warnings {
		if strings.Contains(warning, "'dispatch.json' is not a file") || strings.Contains(warning, "no candidate named 'dispatch.json'") {
			t.Fatalf("parenthesized backtick read as a path: %q", warning)
		}
	}
	if !strings.Contains(strings.Join(findings.Warnings, "\n"), "names no path") {
		t.Fatalf("the note item should warn that it names no path: %q", findings.Warnings)
	}
}

func TestSoh593CanonicalSourcesWarning(t *testing.T) {
	base := "Type: docs\n## Goal\nWrite the notes.\n## Expected result\nDone.\n## Owned files\n- docs/notes.md\n## Forbidden\nNo commit or push.\n## Report\nDone.\n"
	canonical := func(body string) bool {
		t.Helper()
		root := t.TempDir()
		findings := soh593Lint(t, root, body, BriefLintOptions{WorkerCwd: root})
		for _, warning := range append(append([]string{}, findings.Warnings...), findings.MissingMessage) {
			if strings.Contains(warning, "Canonical sources") {
				return true
			}
		}
		return false
	}
	if !canonical(base) {
		t.Fatal("Type: docs without Canonical sources: did not warn")
	}
	if canonical(strings.Replace(base, "## Goal", "Canonical sources: LICENSE, docs/legal.md\n## Goal", 1)) {
		t.Fatal("Type: docs with Canonical sources: still warned")
	}
	// A fenced example does not count.
	if !canonical(strings.Replace(base, "## Goal", "```\nCanonical sources: LICENSE\n```\n## Goal", 1)) {
		t.Fatal("a fenced Canonical sources: line satisfied the check")
	}
	// A non-docs brief is not asked.
	if canonical(strings.Replace(base, "Type: docs", "Type: backend", 1)) {
		t.Fatal("Type: backend brief warned about Canonical sources:")
	}
	// Warning only: it never rides the strict refusal message.
	root := t.TempDir()
	findings := soh593Lint(t, root, base, BriefLintOptions{WorkerCwd: root})
	if strings.Contains(findings.MissingMessage, "Canonical sources") {
		t.Fatalf("Canonical sources warning rode the refusal message: %q", findings.MissingMessage)
	}
}
