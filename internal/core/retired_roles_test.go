package core

import (
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/platform"
)

func TestRetiredRoleRecognition(t *testing.T) {
	// The one retired role, under the exact matching role resolution uses.
	for _, name := range []string{"sub-orchestrator"} {
		if !RetiredRole(name) {
			t.Errorf("RetiredRole(%q)=false, want true", name)
		}
	}
	// Alternative spellings keep the ordinary resolution: no case folding,
	// no whitespace trimming — they resolve like any other unknown name.
	for _, name := range []string{
		"Sub-Orchestrator", "SUB-ORCHESTRATOR", "sub orchestrator", "sub_orchestrator",
		" sub-orchestrator ", "orchestrator", "job-orchestrator", "planner", "implementer", "",
	} {
		if RetiredRole(name) {
			t.Errorf("RetiredRole(%q)=true, want false: the check adds no new normalization", name)
		}
	}
}

func TestRetiredRoleMessageIsStable(t *testing.T) {
	want := "role 'sub-orchestrator' is retired: the orchestrator plans and runs the team itself; existing roster rows stay readable for status, collect and release"
	if got := RetiredRoleMessage("sub-orchestrator"); got != want {
		t.Errorf("RetiredMessage=%q, want %q", got, want)
	}
}

func TestPersistedRetiredRoleKeys(t *testing.T) {
	env := platform.Env{}
	ctx := &Config{Entries: map[string]ConfigEntry{
		// Persisted role settings: all three file layers are reported.
		"role_sub_orchestrator_kind":   {Value: "claude", Source: "project"},
		"role_sub_orchestrator_model":  {Value: "fable", Source: "user"},
		"role_sub_orchestrator_effort": {Value: "high", Source: "session"},
		// Shipped layers are not a persisted selection.
		"role_implementer_kind": {Value: "codex", Source: "defaults"},
		"role_reviewer_kind":    {Value: "claude", Source: "builtin"},
		// Lane lists: one names the retired role in each file layer, one
		// does not name it at all.
		"lane_planners_roles": {Value: "planner,sub-orchestrator,job-orchestrator", Source: "project", Original: "lane.planners.roles"},
		"lane_custom_roles":   {Value: "sub-orchestrator reviewer", Source: "session", Original: "lane.custom-lane.roles"},
		"lane_build_roles":    {Value: "implementer", Source: "project", Original: "lane.build.roles"},
		// The model position the retired role used alone.
		"model_claude_orchestrator": {Value: "fable", Source: "user"},
		"model_codex_orchestrator":  {Value: "astra", Source: "project"},
		// Positions and shapes that are not the retired role's.
		"model_claude_worker":       {Value: "opus", Source: "project"},
		"model_cursor_orchestrator": {Value: "x", Source: "defaults"},
	}}
	got := strings.Join(PersistedRetiredRoleKeys(ctx, env), "\n")
	for _, want := range []string{
		"role.sub-orchestrator.kind",
		"role.sub-orchestrator.model",
		"role.sub-orchestrator.effort",
		"lane.planners.roles",
		"lane.custom-lane.roles",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in %q", want, got)
		}
	}
	for _, not := range []string{
		"role.implementer", "role.reviewer", "lane.build.roles",
	} {
		if strings.Contains(got, not) {
			t.Errorf("unexpected %q in %q", not, got)
		}
	}
	model := strings.Join(PersistedOrchestratorModelKeys(ctx, env), "\n")
	for _, want := range []string{"model.claude.orchestrator", "model.codex.orchestrator"} {
		if !strings.Contains(model, want) {
			t.Errorf("missing %q in %q", want, model)
		}
	}
	for _, not := range []string{"model.claude.worker", "model.cursor.orchestrator"} {
		if strings.Contains(model, not) {
			t.Errorf("unexpected %q in %q", not, model)
		}
	}
	// The env layer is not a file: an env value shadows its key, and a key
	// that resolves to the env source is never a persisted-file warning.
	envKeyed := platform.Env{"SOHO_ROLE_SUB_ORCHESTRATOR_MODEL": "fable", "SOHO_MODEL_CLAUDE_ORCHESTRATOR": "fable"}
	gotEnv := strings.Join(PersistedRetiredRoleKeys(ctx, envKeyed), "\n")
	if strings.Contains(gotEnv, "role.sub-orchestrator.model") {
		t.Errorf("env-shadowed role key reported: %q", gotEnv)
	}
	if !strings.Contains(gotEnv, "role.sub-orchestrator.kind") {
		t.Errorf("the file-layer role key disappeared under env: %q", gotEnv)
	}
	modelEnv := strings.Join(PersistedOrchestratorModelKeys(ctx, envKeyed), "\n")
	if strings.Contains(modelEnv, "model.claude.orchestrator") {
		t.Errorf("env-shadowed model key reported: %q", modelEnv)
	}
	if !strings.Contains(modelEnv, "model.codex.orchestrator") {
		t.Errorf("the file-layer model key disappeared under env: %q", modelEnv)
	}
}

func TestRetiredOrchestratorModelKeyIsInertForActiveRoles(t *testing.T) {
	// A hostile value in the retired position must not reach any active
	// role's resolution: only the retired role ever read model.<kind>.
	// orchestrator, and no role resolves that position now.
	root := t.TempDir()
	env := platform.Env{
		"HOME": root, "USERPROFILE": root, "PATH": root,
		"SOHO_DIR": root + "/state", "SOHO_SKILL_DIR": root + "/skill",
		"SOHO_ROLES": root + "/roles", "SOHO_LANES": "off",
	}
	ctx := &Config{Entries: map[string]ConfigEntry{
		"role_implementer_kind":     {Value: "claude", Source: "project"},
		"model_claude_orchestrator": {Value: "weird|value", Source: "project"},
		"model_claude_worker":       {Value: "opus", Source: "project"},
	}}
	got := ResolveRoleSettings("implementer", ctx, env, root, RoleFlags{})
	if got.ModelSpec != "opus" || !strings.Contains(got.ModelFrom, "model.claude.worker") {
		t.Errorf("ModelSpec=%q ModelFrom=%q, want opus from model.claude.worker", got.ModelSpec, got.ModelFrom)
	}
	if strings.Contains(got.ModelSpec, "weird") {
		t.Errorf("the retired position leaked into the model: %q", got.ModelSpec)
	}
}
