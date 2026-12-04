package doctor

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/testutil/fakecli"
)

// Retired kinds are diagnostics-only: the doctor names them instead of
// reporting a missing executable, points at the exact re-point command, and
// lists persisted per-kind keys as inert leftovers it never rewrites.
func TestDoctorNamesRetiredKindsAndPersistedKeys(t *testing.T) {
	root := t.TempDir()
	roles := filepath.Join(root, "roles")
	if err := os.MkdirAll(roles, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(roles, "implementer.md"), []byte("---\nkind: cursor\n---\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(roles, "reviewer.md"), []byte("---\nkind: grok\n---\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(root, "bin")
	if err := os.MkdirAll(bin, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := fakecli.Install(t, bin, "grok", nil); err != nil {
		t.Fatal(err)
	}
	env := platform.Env{
		"HOME": root, "USERPROFILE": root, "PATH": bin,
		"HERDR_ENV": "1", "SOHO_DIR": filepath.Join(root, "state"),
		"SOHO_LANES": "off", "SOHO_ROLES": roles, "SOHO_SKILL_DIR": root,
		"SOHO_ARGS_GEMINI": "--yolo",
	}
	ctx := core.Config{Entries: map[string]core.ConfigEntry{
		"model_cursor_orchestrator": {Value: "fixture-model", Source: "project"},
		"model_gemini_orchestrator": {Value: "fixture-model", Source: "user"},
		"model_agy_orchestrator":    {Value: "agy/gemini-3.1-pro", Source: "project"},
	}}
	var out strings.Builder
	DoctorCheck(&ctx, env, root, &out)
	report := out.String()
	if !strings.Contains(report, "kinds in use but retired: cursor") {
		t.Fatalf("the retired kind is not named: %s", report)
	}
	if !strings.Contains(report, "config set role.<role>.kind") {
		t.Fatalf("the retired warning lacks the re-point command: %s", report)
	}
	if strings.Contains(report, "kinds in use but not in PATH") {
		t.Fatalf("a kind was reported as a missing executable: %s", report)
	}
	if !strings.Contains(report, "retired-kind config kept on disk") || !strings.Contains(report, "args.gemini (env)") {
		t.Fatalf("the persisted retired-kind key is not listed: %s", report)
	}
	for _, key := range []string{"model.cursor.orchestrator (project)", "model.gemini.orchestrator (user)"} {
		if !strings.Contains(report, key) {
			t.Errorf("the persisted retired model key %q is not listed: %s", key, report)
		}
	}
	if strings.Contains(report, "model.agy.orchestrator (project)") {
		t.Fatalf("the active Agy model key is listed as retired: %s", report)
	}
	if !strings.Contains(report, "never rewritten automatically") {
		t.Fatalf("the persisted warning does not promise to keep the file: %s", report)
	}
	// Active kinds keep their ordinary verdicts: grok is installed.
	if !strings.Contains(report, "kinds in use and installed: grok") && strings.Contains(report, "not in PATH: grok") {
		t.Fatalf("the active kind lost its installed verdict: %s", report)
	}
}
