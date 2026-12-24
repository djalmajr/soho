package dispatch

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/platform"
)

func soh568RoleFile(t *testing.T) string {
	t.Helper()
	role := filepath.Join(t.TempDir(), "role.md")
	if err := os.WriteFile(role, []byte("---\nname: Role\n---\nRole body.\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return role
}

func TestSoh568ChecklistLinePerKind(t *testing.T) {
	roleFile := soh568RoleFile(t)
	env := composeEnv(t)
	ctx := &core.Config{Entries: map[string]core.ConfigEntry{}}
	const brief = "# Goal\nDo the slice.\n"
	const common = "one item per criterion or decision and one for the report"
	cases := []struct {
		kind string
		want []string
	}{
		{"claude", []string{"TaskCreate", "TaskUpdate", "ToolSearch", "select:TaskCreate,TaskUpdate", common, "mark an item in progress when starting it", "done only with its proof run"}},
		{"codex", []string{"update_plan", "if the tool is absent, go on without it", common}},
		{"opencode", []string{"todowrite", common}},
		{"grok", []string{"todo_write", common}},
		{"pi", nil},
		{"omp", nil},
		{"agy", nil},
		{"unknown-kind", nil},
	}
	for _, tc := range cases {
		t.Run(tc.kind, func(t *testing.T) {
			prompt := ComposePrompt(roleFile, "implementer", "worker", brief, "/report.md", ctx, env, tc.kind, "", "", false)
			if len(tc.want) == 0 {
				for _, tool := range []string{"TaskCreate", "update_plan", "todowrite", "todo_write", "native task list", common} {
					if strings.Contains(prompt, tool) {
						t.Fatalf("kind %s must get no checklist line, found %q:\n%s", tc.kind, tool, prompt)
					}
				}
				return
			}
			for _, want := range tc.want {
				if !strings.Contains(prompt, want) {
					t.Fatalf("kind %s prompt missing %q:\n%s", tc.kind, want, prompt)
				}
			}
			if strings.Count(prompt, "native task list") != 1 {
				t.Fatalf("kind %s: checklist line count = %d, want 1", tc.kind, strings.Count(prompt, "native task list"))
			}
		})
	}
}

func TestSoh568ChecklistLineSuppressedBySection(t *testing.T) {
	roleFile := soh568RoleFile(t)
	env := composeEnv(t)
	ctx := &core.Config{Entries: map[string]core.ConfigEntry{}}
	briefs := map[string]string{
		"english":    "# Goal\nDo it.\n## Checklist\n- [ ] one\n",
		"lowercase":  "# Goal\nDo it.\n## checklist\n- [ ] one\n",
		"portuguese": "# Goal\nDo it.\n## Lista de tarefas\n- [ ] one\n",
	}
	for name, brief := range briefs {
		for _, kind := range []string{"claude", "codex", "opencode", "grok"} {
			prompt := ComposePrompt(roleFile, "implementer", "worker", brief, "/report.md", ctx, env, kind, "", "", false)
			if strings.Contains(prompt, "native task list") {
				t.Fatalf("%s/%s: brief with Checklist section still got the added line:\n%s", name, kind, prompt)
			}
		}
	}
	// A configured brief_lint_aliases heading counts the same way.
	aliasCtx := &core.Config{Entries: map[string]core.ConfigEntry{
		"brief_lint_aliases": {Value: "Checklist=My list"},
	}}
	prompt := ComposePrompt(roleFile, "implementer", "worker", "# Goal\nDo it.\n## My list\n- [ ] one\n", "/report.md", aliasCtx, env, "claude", "", "", false)
	if strings.Contains(prompt, "native task list") {
		t.Fatalf("configured Checklist alias still got the added line:\n%s", prompt)
	}
}

func soh568LintBrief(t *testing.T, body string) string {
	t.Helper()
	file := filepath.Join(t.TempDir(), "brief.md")
	if err := os.WriteFile(file, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return file
}

const soh568WellFormed = "# Goal\nDo it.\n# Expected result\nTests pass.\n# Owned files\n- src/a.go\n# Forbidden\nNo commit/push.\n# Report\nWrite the report.\n"

func TestSoh568LintWarnsEditRoleWithoutChecklist(t *testing.T) {
	ctx := &core.Config{Entries: map[string]core.ConfigEntry{}}
	count := func(warnings []string, needle string) int {
		n := 0
		for _, w := range warnings {
			if strings.Contains(w, needle) {
				n++
			}
		}
		return n
	}
	file := soh568LintBrief(t, soh568WellFormed)
	got := BriefLintFindings(file, ctx, platform.Env{}, BriefLintOptions{})
	if n := count(got.Warnings, "Checklist"); n != 1 {
		t.Fatalf("edit role without Checklist: checklist warnings=%d want 1: %#v", n, got.Warnings)
	}
	if strings.Contains(got.MissingMessage, "Checklist") {
		t.Fatalf("checklist warning must never refuse: %q", got.MissingMessage)
	}
	strict := BriefLintFindings(file, ctx, platform.Env{"SOHO_BRIEF_LINT": "strict"}, BriefLintOptions{})
	if n := count(strict.Warnings, "Checklist"); n != 1 || strings.Contains(strict.MissingMessage, "Checklist") {
		t.Fatalf("strict: warnings=%#v missing=%q", strict.Warnings, strict.MissingMessage)
	}
	// A reviewer (read-only) brief is not warned.
	reviewer := BriefLintFindings(file, ctx, platform.Env{}, BriefLintOptions{ReadOnly: true})
	if n := count(reviewer.Warnings, "Checklist"); n != 0 {
		t.Fatalf("reviewer brief warned about Checklist: %#v", reviewer.Warnings)
	}
	// With the section, an edit brief is not warned.
	withSection := soh568LintBrief(t, soh568WellFormed+"## Checklist\n- [ ] one\n")
	got = BriefLintFindings(withSection, ctx, platform.Env{}, BriefLintOptions{})
	if n := count(got.Warnings, "Checklist"); n != 0 {
		t.Fatalf("edit brief with Checklist warned: %#v", got.Warnings)
	}
}

func TestSoh602PathsBlockResolvedCopiesDir(t *testing.T) {
	roleFile := soh568RoleFile(t)
	root := t.TempDir()
	copiesDir := filepath.Join(root, "my-copies")
	report := filepath.Join(root, "reports", "r.md")
	env := composeEnv(t)
	env["TMPDIR"] = filepath.Join(root, "tmpdir")
	ctx := &core.Config{Entries: map[string]core.ConfigEntry{
		"copies_dir": {Value: copiesDir},
	}}
	for _, role := range []string{"implementer", "reviewer"} {
		prompt := ComposePrompt(roleFile, role, "worker", "# Goal\nDo it.\n", report, ctx, env, "codex", "", "", false)
		for _, want := range []string{filepath.Dir(report), copiesDir, ".tmp/<task>/", "whatever the brief's Forbidden says"} {
			if !strings.Contains(prompt, want) {
				t.Fatalf("role %s: paths block missing %q:\n%s", role, want, prompt)
			}
		}
		if idx := strings.Index(prompt, "whatever the brief's Forbidden says"); idx < strings.Index(prompt, "Role body.") || idx > strings.Index(prompt, "# Brief") {
			t.Fatalf("role %s: paths block must sit after the role text and before the brief:\n%s", role, prompt)
		}
		if strings.Contains(prompt, env["TMPDIR"]) {
			t.Fatalf("role %s: paths block names TMPDIR instead of the configured copies_dir:\n%s", role, prompt)
		}
	}
	// A role that neither edits nor reviews gets no block.
	prompt := ComposePrompt(roleFile, "scouter", "worker", "# Goal\nDo it.\n", report, ctx, env, "codex", "", "", false)
	if strings.Contains(prompt, "whatever the brief's Forbidden says") {
		t.Fatalf("scouter prompt carries the edit/review paths block:\n%s", prompt)
	}
}

func TestSoh602PathsBlockFallsBackToTmpdir(t *testing.T) {
	roleFile := soh568RoleFile(t)
	root := t.TempDir()
	tmpdir := filepath.Join(root, "resolved-tmp")
	env := composeEnv(t)
	env["TMPDIR"] = tmpdir
	ctx := &core.Config{Entries: map[string]core.ConfigEntry{}}
	prompt := ComposePrompt(roleFile, "implementer", "worker", "# Goal\nDo it.\n", filepath.Join(root, "reports", "r.md"), ctx, env, "codex", "", "", false)
	if !strings.Contains(prompt, tmpdir) {
		t.Fatalf("unset copies_dir: paths block must name the resolved TMPDIR %q:\n%s", tmpdir, prompt)
	}
	if !strings.Contains(prompt, ".tmp/<task>/") {
		t.Fatalf("unset copies_dir: paths block missing .tmp/<task>/:\n%s", prompt)
	}
}

func TestSoh602LintForbiddenPathsWarnsOnce(t *testing.T) {
	ctx := &core.Config{Entries: map[string]core.ConfigEntry{}}
	withForbidden := func(line string) string {
		return "# Goal\nDo it.\n# Expected result\nTests pass.\n# Owned files\n- src/a.go\n# Forbidden\n" + line + "\n# Report\nWrite the report.\n## Checklist\n- [ ] one\n"
	}
	count := func(warnings []string, needle string) int {
		n := 0
		for _, w := range warnings {
			if strings.Contains(w, needle) {
				n++
			}
		}
		return n
	}
	denying := []string{
		"Temporaries only in .tmp/, never /tmp; no commit/push.",
		"Nothing outside the worktree; no commit/push.",
		"Nada fora do worktree; no commit/push.",
		"Templates so em .tmp; no commit/push.",
		"No TMPDIR use; no commit/push.",
	}
	for _, line := range denying {
		file := soh568LintBrief(t, withForbidden(line))
		got := BriefLintFindings(file, ctx, platform.Env{}, BriefLintOptions{})
		matched := []string{}
		for _, w := range got.Warnings {
			if strings.Contains(w, "Forbidden") && strings.Contains(w, "mutation cop") {
				matched = append(matched, w)
			}
		}
		if len(matched) != 1 {
			t.Fatalf("line %q: paths warnings=%d want 1: %#v", line, len(matched), got.Warnings)
		}
		for _, want := range []string{"report directory", ".tmp/<task>/"} {
			if !strings.Contains(matched[0], want) {
				t.Fatalf("line %q: warning %q missing exception part %q", line, matched[0], want)
			}
		}
	}
	// A Forbidden line about something else does not warn.
	file := soh568LintBrief(t, withForbidden("No commit/push; do not edit files you do not own."))
	got := BriefLintFindings(file, ctx, platform.Env{}, BriefLintOptions{})
	if n := count(got.Warnings, "mutation cop"); n != 0 {
		t.Fatalf("unrelated Forbidden line warned: %#v", got.Warnings)
	}
	// The same words outside the Forbidden section do not warn.
	body := "# Goal\nTemporaries only in .tmp/, never /tmp.\n# Expected result\nTests pass.\n# Owned files\n- src/a.go\n# Forbidden\nNo commit/push.\n# Report\nWrite the report.\n## Checklist\n- [ ] one\n"
	file = soh568LintBrief(t, body)
	got = BriefLintFindings(file, ctx, platform.Env{}, BriefLintOptions{})
	if n := count(got.Warnings, "mutation cop"); n != 0 {
		t.Fatalf("denial outside Forbidden warned: %#v", got.Warnings)
	}
	// A fenced example inside Forbidden does not warn.
	file = soh568LintBrief(t, withForbidden("No commit/push.\n```\nnever /tmp\n```"))
	got = BriefLintFindings(file, ctx, platform.Env{}, BriefLintOptions{})
	if n := count(got.Warnings, "mutation cop"); n != 0 {
		t.Fatalf("fenced denial warned: %#v", got.Warnings)
	}
}
