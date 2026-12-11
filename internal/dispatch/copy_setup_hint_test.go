package dispatch

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/collaboration"
	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/platform"
)

const copySetupHintLine = "- This project declares copy.setup: create mutation copies with soho mutation-copy --print-path --prepare.\n"

func copySetupCtx() *core.Config {
	return &core.Config{
		Entries: map[string]core.ConfigEntry{
			"copy_setup": {Value: "npm ci", Source: "project"},
		},
		Layers: []core.ConfigLayer{{
			Source: "project",
			Entries: map[string]core.ConfigEntry{
				"copy_setup": {Value: "npm ci", Source: "project"},
			},
		}},
	}
}

func copySetupRoleFile(t *testing.T) string {
	t.Helper()
	role := filepath.Join(t.TempDir(), "role.md")
	if err := os.WriteFile(role, []byte("---\nname: Role\n---\nRole body.\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return role
}

func TestCopySetupHintPromptRoles(t *testing.T) {
	roleFile := copySetupRoleFile(t)
	env := composeEnv(t)
	for _, role := range []string{"reviewer", "security-reviewer", "implementer", "critical-implementer"} {
		prompt := ComposePrompt(roleFile, role, "worker", "brief", "/report.md", copySetupCtx(), env, "codex", "", "", false)
		if got := strings.Count(prompt, copySetupHintLine); got != 1 {
			t.Fatalf("role %s: hint count=%d want 1:\n%s", role, got, prompt)
		}
	}
	prompt := ComposePrompt(roleFile, "scouter", "worker", "brief", "/report.md", copySetupCtx(), env, "codex", "", "", false)
	if got := strings.Count(prompt, copySetupHintLine); got != 0 {
		t.Fatalf("role scouter: hint count=%d want 0:\n%s", got, prompt)
	}
}

func TestCopySetupHintUnsetKeyHasNone(t *testing.T) {
	roleFile := copySetupRoleFile(t)
	env := composeEnv(t)
	ctx := &core.Config{Entries: map[string]core.ConfigEntry{}}
	for _, role := range []string{"reviewer", "security-reviewer", "implementer", "critical-implementer"} {
		prompt := ComposePrompt(roleFile, role, "worker", "brief", "/report.md", ctx, env, "codex", "", "", false)
		if got := strings.Count(prompt, copySetupHintLine); got != 0 {
			t.Fatalf("role %s unset key: hint count=%d want 0:\n%s", role, got, prompt)
		}
		// Byte-identity against the keyed prompt minus exactly the hint
		// line: any other unset-key output (a blank line included) shows
		// up here, unlike comparing two unset-key compositions.
		keyed := ComposePrompt(roleFile, role, "worker", "brief", "/report.md", copySetupCtx(), env, "codex", "", "", false)
		if got := strings.Count(keyed, copySetupHintLine); got != 1 {
			t.Fatalf("role %s keyed: hint count=%d want 1 (the baseline must carry the line to remove)", role, got)
		}
		stripped := strings.Replace(keyed, copySetupHintLine, "", 1)
		if prompt != stripped {
			t.Fatalf("role %s unset key: prompt differs from the keyed prompt minus the hint line", role)
		}
	}
}

func TestCopySetupHintEnvOnlyHasNone(t *testing.T) {
	roleFile := copySetupRoleFile(t)
	env := composeEnv(t)
	env["SOHO_COPY_SETUP"] = "npm ci"
	ctx := &core.Config{Entries: map[string]core.ConfigEntry{}}
	for _, role := range []string{"reviewer", "implementer"} {
		prompt := ComposePrompt(roleFile, role, "worker", "brief", "/report.md", ctx, env, "codex", "", "", false)
		if got := strings.Count(prompt, copySetupHintLine); got != 0 {
			t.Fatalf("role %s env-only: hint count=%d want 0:\n%s", role, got, prompt)
		}
	}
	// Guard the fixture itself: the generic reader would see the env value.
	if got := core.Cfg(ctx, "copy_setup", "", platform.Env(env)); got != "npm ci" {
		t.Fatalf("fixture: core.Cfg copy_setup=%q want npm ci", got)
	}
	if got := core.CopySetup(ctx); got != "" {
		t.Fatalf("fixture: core.CopySetup=%q want empty", got)
	}
}

// TestCopySetupHintCooperativePath pins the hint on the active-
// collaboration path: the prompt below is cooperative (it carries the
// collaboration contract and no normal-completion note), so a hint gated
// on the non-cooperative path would be absent here.
func TestCopySetupHintCooperativePath(t *testing.T) {
	root := t.TempDir()
	env := platform.Env{"SOHO_DIR": t.TempDir(), "HERDR_WORKSPACE_ID": "ws"}
	skill, _ := filepath.Abs(filepath.Join("..", "..", "skills", "soho"))
	env["SOHO_SKILL_DIR"] = skill
	ctx := copySetupCtx()
	sd := core.StateDir(ctx, env, root)
	core.RosterAppend(sd, []string{"author", "ws:p1", "codex", "implementer", "openai", "0", root, "one", "gpt-5.4", "ask", "implementer", "build"})
	if _, err := (collaboration.Store{StateDir: sd}).Create(collaboration.Assignment{Author: collaboration.Participant{Name: "author", Pane: "ws:p1", Role: "implementer", Family: "openai", Cwd: root, Started: "one", Session: "a"}, Reviewer: collaboration.Participant{Name: "reviewer", Pane: "ws:p2", Role: "reviewer", Family: "anthropic", Cwd: root, Started: "two", Session: "r"}, Workspace: "ws", Root: root, BriefHash: "brief", Paths: []string{"file.go"}}); err != nil {
		t.Fatal(err)
	}
	roleFile := filepath.Join(root, "role.md")
	if err := os.WriteFile(roleFile, []byte("---\nname: reviewer\n---\nRole body\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	prompts := map[string]string{
		"prompt":    ComposePrompt(roleFile, "reviewer", "author", "Brief", "/report.md", ctx, env, "codex", "", "", false),
		"amendment": ComposeAmendment("Amendment", "/report.md", "", "reviewer", ctx, env, "codex", "", "", false, "author"),
	}
	for name, prompt := range prompts {
		if !strings.Contains(prompt, "# Active collaboration") {
			t.Fatalf("%s is not cooperative; the fixture did not activate the collaboration path:\n%s", name, prompt)
		}
		if got := strings.Count(prompt, copySetupHintLine); got != 1 {
			t.Fatalf("%s cooperative: hint count=%d want 1:\n%s", name, got, prompt)
		}
	}
}

func TestCopySetupHintAmendment(t *testing.T) {
	env := composeEnv(t)
	got := ComposeAmendment("amend", "/report.md", "", "implementer", copySetupCtx(), env, "codex", "", "", false)
	if n := strings.Count(got, copySetupHintLine); n != 1 {
		t.Fatalf("implementer amendment: hint count=%d want 1:\n%s", n, got)
	}
	got = ComposeAmendment("amend", "/report.md", "", "scouter", copySetupCtx(), env, "codex", "", "", false)
	if n := strings.Count(got, copySetupHintLine); n != 0 {
		t.Fatalf("scouter amendment: hint count=%d want 0:\n%s", n, got)
	}
}
