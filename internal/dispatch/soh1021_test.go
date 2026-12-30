package dispatch

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/platform"
)

const soh1021DataSentence = "Never invent data, measurements, records or results: a missing input is `BLOCKED` with the name of what is missing, and the output file is not created; synthetic data only in a test fixture, or when the brief asks for it; outside a fixture the file and the report say that it is synthetic."

func TestSoh1021PromptCarriesDataSentence(t *testing.T) {
	role := filepath.Join(t.TempDir(), "role.md")
	if err := os.WriteFile(role, []byte("---\nname: Worker\n---\nRole.\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	ctx := &core.Config{Entries: map[string]core.ConfigEntry{}}
	env := composeEnv(t)
	for _, prompt := range []string{
		ComposePrompt(role, "implementer", "worker", "# Goal\nDo it.\n", "/report.md", ctx, env, "codex", "", "", false),
		ComposePrompt(role, "reviewer", "worker", "# Goal\nDo it.\n", "/report.md", ctx, env, "codex", "", "", false),
		ComposeAmendment("# Goal\nDo it.\n", "/report.md", "", "scouter", ctx, env, "codex", "", "", false),
	} {
		if got := strings.Count(prompt, soh1021DataSentence); got != 1 {
			t.Fatalf("data sentence count=%d, want 1", got)
		}
		if !strings.Contains(prompt, "Never invent names, endpoints, flags, credentials, URLs or requirements. "+soh1021DataSentence) {
			t.Fatal("data sentence must follow the never-invent line")
		}
	}
}

func TestSoh1021RolesCarryDataSentenceAndGeneratedData(t *testing.T) {
	for _, role := range []string{"implementer", "critical-implementer", "tester", "tasker", "designer", "documenter", "researcher", "scouter"} {
		data, err := os.ReadFile(filepath.Join("..", "..", "skills", "soho", "roles", role+".md"))
		if err != nil {
			t.Fatal(err)
		}
		if got := strings.Count(string(data), soh1021DataSentence); got != 1 {
			t.Errorf("%s.md: data sentence count=%d, want 1", role, got)
		}
		if strings.Contains(string(data), "synthetic data only when the brief asks for it, and then") {
			t.Errorf("%s.md still carries the old sentence without the fixture carve-out", role)
		}
	}
	for _, role := range []string{"implementer", "critical-implementer", "tester", "tasker", "designer", "documenter"} {
		data, err := os.ReadFile(filepath.Join("..", "..", "skills", "soho", "roles", role+".md"))
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(data), "## Generated data") || !strings.Contains(string(data), "- <path>: from <input>, with <command>") || !strings.Contains(string(data), "- <path>: synthetic, asked by the brief") || !strings.Contains(string(data), "A fixture needs no item in `## Generated data`") {
			t.Errorf("%s.md misses the Generated data contract", role)
		}
	}
	data, err := os.ReadFile(filepath.Join("..", "..", "skills", "soho", "roles", "reviewer.md"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "open the origin it names and compare a sample of the generated file with it") {
		t.Error("reviewer.md misses the generated-data origin check")
	}
}

func TestSoh1021InputLineLint(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "raw.csv"), []byte("a\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, "empty"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, "full"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "full", "x"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	body := "# Goal\nDo it.\nWorktree: " + root + "\nInput: data/raw\nInput: empty\nInput: raw.csv\nInput: full\nInput: `" + filepath.Join(root, "nope") + "`\n```\nInput: fenced/missing\n```\n## Owned files\n- src/\n## Forbidden\n- none\n## Report\nDone.\n## Checklist\n- [ ] one\n"
	file := filepath.Join(t.TempDir(), "brief.md")
	if err := os.WriteFile(file, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	got := BriefLintFindings(file, &core.Config{}, platform.Env{"SOHO_BRIEF_LINT": "warn"}, BriefLintOptions{})
	var input []string
	for _, w := range got.Warnings {
		if strings.Contains(w, "Input:") {
			input = append(input, w)
		}
	}
	joined := strings.Join(input, "\n")
	for _, want := range []string{"does not exist: data/raw", "empty folder: empty", "does not exist: " + filepath.Join(root, "nope")} {
		if !strings.Contains(joined, want) {
			t.Fatalf("warnings %q miss %q", joined, want)
		}
	}
	for _, absent := range []string{"raw.csv", "full", "fenced/missing"} {
		if strings.Contains(joined, absent) {
			t.Fatalf("warnings %q wrongly warn on %q", joined, absent)
		}
	}
	// brief_lint=off is silent, strict warns without refusing (no MissingMessage from Input).
	if got := BriefLintFindings(file, &core.Config{}, platform.Env{"SOHO_BRIEF_LINT": "off"}, BriefLintOptions{}); len(got.Warnings) != 0 {
		t.Fatalf("off: warnings=%v", got.Warnings)
	}
	strict := BriefLintFindings(file, &core.Config{}, platform.Env{"SOHO_BRIEF_LINT": "strict"}, BriefLintOptions{})
	if !strings.Contains(strings.Join(strict.Warnings, "\n"), "Input:") || strings.Contains(strict.MissingMessage, "Input:") {
		t.Fatalf("strict: warnings=%v missing=%q", strict.Warnings, strict.MissingMessage)
	}
}
