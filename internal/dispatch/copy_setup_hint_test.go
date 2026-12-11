package dispatch

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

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
		without := ComposePrompt(roleFile, role, "worker", "brief", "/report.md", &core.Config{Entries: map[string]core.ConfigEntry{}}, env, "codex", "", "", false)
		if prompt != without {
			t.Fatalf("role %s unset key: prompt differs from prompt composed without the key", role)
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
