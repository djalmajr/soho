package doctor

// The retired role is diagnostics-only: the doctor names every persisted
// key that still configures it — the role.<name>.<attr> settings, the lane
// role lists and the orchestrator model position — with the drop advice, and
// rewrites nothing. Keys from the shipped layers (defaults, builtin) and the
// env layer are not persisted file selections and stay silent.

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/platform"
)

func retiredRoleFixtureEnv(t *testing.T) (platform.Env, string) {
	t.Helper()
	root := t.TempDir()
	env := platform.Env{
		"HOME": root, "USERPROFILE": root, "PATH": filepath.Join(root, "bin"),
		"HERDR_ENV": "1", "SOHO_DIR": filepath.Join(root, "state"),
		"SOHO_LANES": "off", "SOHO_ROLES": filepath.Join(root, "roles"), "SOHO_SKILL_DIR": root,
	}
	if err := os.MkdirAll(filepath.Join(env["SOHO_ROLES"]), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(env["PATH"], 0o700); err != nil {
		t.Fatal(err)
	}
	return env, root
}

func TestDoctorNamesRetiredRoleKeys(t *testing.T) {
	env, root := retiredRoleFixtureEnv(t)
	ctx := core.Config{Entries: map[string]core.ConfigEntry{
		"role_sub_orchestrator_kind": {Value: "claude", Source: "project"},
		"lane_planners_roles":        {Value: "planner,sub-orchestrator,job-orchestrator", Source: "session", Original: "lane.planners.roles"},
		"model_claude_orchestrator":  {Value: "fable", Source: "user"},
	}}
	var out strings.Builder
	DoctorCheck(&ctx, env, root, &out)
	report := out.String()
	for _, want := range []string{
		"role.sub-orchestrator.kind: role 'sub-orchestrator' is retired; drop this key",
		"lane.planners.roles: role 'sub-orchestrator' is retired; remove it from this list and keep the other roles",
		"model.claude.orchestrator: the orchestrator model position was used only by the retired role 'sub-orchestrator'; drop this key",
	} {
		if !strings.Contains(report, want) {
			t.Errorf("the warning %q is missing:\n%s", want, report)
		}
	}
	// A lane list can name roles still in use: never advise dropping it whole.
	if strings.Contains(report, "lane.planners.roles: role 'sub-orchestrator' is retired; drop this key") {
		t.Errorf("the lane warning advises dropping the whole list:\n%s", report)
	}
	// The warning never promises a rewrite: the keys stay on disk.
	if !strings.Contains(report, "drop this key") {
		t.Fatalf("the warnings lack the drop advice:\n%s", report)
	}
}

func TestDoctorStaysQuietAboutRetiredRoleWithoutPersistedKeys(t *testing.T) {
	env, root := retiredRoleFixtureEnv(t)
	ctx := core.Config{Entries: map[string]core.ConfigEntry{
		// Shipped layers are not a persisted selection.
		"role_sub_orchestrator_kind": {Value: "claude", Source: "defaults"},
		"model_claude_orchestrator":  {Value: "fable", Source: "defaults"},
		// A persisted lane that does not name the role.
		"lane_build_roles": {Value: "implementer", Source: "project", Original: "lane.build.roles"},
	}}
	env["SOHO_ROLE_SUB_ORCHESTRATOR_EFFORT"] = "high"
	env["SOHO_MODEL_CLAUDE_ORCHESTRATOR"] = "fable"
	var out strings.Builder
	DoctorCheck(&ctx, env, root, &out)
	report := out.String()
	for _, not := range []string{
		"role 'sub-orchestrator' is retired",
		"the orchestrator model position was used only by the retired role",
	} {
		if strings.Contains(report, not) {
			t.Errorf("an unpersisted retired-role key drew a warning (%q):\n%s", not, report)
		}
	}
}
