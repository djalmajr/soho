package core

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSoh507BuildLaneFallbackLanesOff(t *testing.T) {
	env, repo := fixture(t)
	write(t, filepath.Join(repo, ".agents", "soho.conf"), "lanes=off\nlane.build.kind=pi\n")
	ctx := LoadConfig(env, repo)
	res := ResolveRoleSettings("scouter", &ctx, env, repo, RoleFlags{})
	if res.Kind != "pi" {
		t.Fatalf("E1 lanes=off: kind=%q from=%q, want pi from lane build", res.Kind, res.KindFrom)
	}
	if res.KindFrom != "lane build (project)" {
		t.Fatalf("E1: KindFrom=%q, want lane build (project)", res.KindFrom)
	}
	if res.KindFromDistributedFrontmatter {
		t.Fatalf("E1: distributed-frontmatter flag set though lane build decided")
	}
	if got := DistributedKindGuidance("scouter", res); got != "" {
		t.Fatalf("E1: guidance=%q, want empty", got)
	}
}

func TestSoh507BuildLaneFallbackLanesOnBuildRole(t *testing.T) {
	env, repo := fixture(t)
	write(t, filepath.Join(repo, ".agents", "soho.conf"), "lanes=on\nlane.build.kind=pi\n")
	ctx := LoadConfig(env, repo)
	res := ResolveRoleSettings("scouter", &ctx, env, repo, RoleFlags{})
	if res.Kind != "pi" || res.Lane != "build" {
		t.Fatalf("lanes=on build role: %+v, want kind pi lane build", res)
	}
}

func TestSoh507ProjectRoleKindWinsOverBuildFallback(t *testing.T) {
	env, repo := fixture(t)
	write(t, filepath.Join(repo, ".agents", "soho.conf"), "lanes=off\nlane.build.kind=pi\n")
	dir := filepath.Join(repo, ".agents", "soho-roles")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(dir, "scouter.md"), "---\nname: scouter\nkind: grok\nmode: read-only\n---\nbody\n")
	ctx := LoadConfig(env, repo)
	res := ResolveRoleSettings("scouter", &ctx, env, repo, RoleFlags{})
	if res.Kind != "grok" || res.KindFrom != "role file" || res.KindFromDistributedFrontmatter {
		t.Fatalf("E2 project role: %+v, want grok from role file, not distributed", res)
	}
	if got := DistributedKindGuidance("scouter", res); got != "" {
		t.Fatalf("E2: guidance=%q, want empty for operator role file", got)
	}
}

func TestSoh507SohRolesKindWinsOverBuildFallback(t *testing.T) {
	env, repo := fixture(t)
	write(t, filepath.Join(repo, ".agents", "soho.conf"), "lanes=off\nlane.build.kind=pi\n")
	roles := t.TempDir()
	write(t, filepath.Join(roles, "scouter.md"), "---\nname: scouter\nkind: grok\nmode: read-only\n---\nbody\n")
	env["SOHO_ROLES"] = roles
	ctx := LoadConfig(env, repo)
	res := ResolveRoleSettings("scouter", &ctx, env, repo, RoleFlags{})
	if res.Kind != "grok" || res.KindFromDistributedFrontmatter {
		t.Fatalf("E2 SOHO_ROLES role: %+v, want grok operator kind", res)
	}
}

func TestSoh507DistributedFrontmatterGuidance(t *testing.T) {
	env, repo := fixture(t)
	write(t, filepath.Join(repo, ".agents", "soho.conf"), "lanes=off\n")
	ctx := LoadConfig(env, repo)
	res := ResolveRoleSettings("scouter", &ctx, env, repo, RoleFlags{})
	if res.Kind != "grok" || res.KindFrom != "role file" {
		t.Fatalf("E3: %+v, want frontmatter grok", res)
	}
	if !res.KindFromDistributedFrontmatter {
		t.Fatalf("E3: distributed flag unset for skill frontmatter: %+v", res)
	}
	line := DistributedKindGuidance("scouter", res)
	for _, want := range []string{"scouter", "grok", "role file", "role.scouter.kind", "lane.build.kind"} {
		if !strings.Contains(line, want) {
			t.Fatalf("E3 guidance %q missing %q", line, want)
		}
	}
	if strings.Contains(line, "\n") {
		t.Fatalf("E3 guidance must be one line: %q", line)
	}
}

func TestSoh507ExplicitFlagAndRoleConfigPrecedence(t *testing.T) {
	env, repo := fixture(t)
	write(t, filepath.Join(repo, ".agents", "soho.conf"), "lanes=off\nlane.build.kind=pi\nrole.scouter.kind=codex\n")
	ctx := LoadConfig(env, repo)
	if res := ResolveRoleSettings("scouter", &ctx, env, repo, RoleFlags{}); res.Kind != "codex" {
		t.Fatalf("E4 role config: kind=%q from=%q, want codex", res.Kind, res.KindFrom)
	}
	if res := ResolveRoleSettings("scouter", &ctx, env, repo, RoleFlags{Kind: "claude"}); res.Kind != "claude" || res.KindFrom != "flag" {
		t.Fatalf("E4 flag: %+v, want claude from flag", res)
	}
}

func TestSoh507OwnLaneKindBeatsBuildFallback(t *testing.T) {
	env, repo := fixture(t)
	write(t, filepath.Join(repo, ".agents", "soho.conf"), "lanes=on\nlane.build.kind=pi\nlane.review.kind=codex\n")
	ctx := LoadConfig(env, repo)
	res := ResolveRoleSettings("reviewer", &ctx, env, repo, RoleFlags{})
	if res.Kind != "codex" || res.Lane != "review" {
		t.Fatalf("own lane: %+v, want codex from review lane", res)
	}
}

func TestSoh507UiReviewerBuildFallbackDiscardsFrontmatterModel(t *testing.T) {
	env, repo := fixture(t)
	write(t, filepath.Join(repo, ".agents", "soho.conf"), "lanes=off\nlane.build.kind=pi\n")
	ctx := LoadConfig(env, repo)
	res := ResolveRoleSettings("ui-reviewer", &ctx, env, repo, RoleFlags{})
	if res.Kind != "pi" {
		t.Fatalf("F2a: kind=%q from=%q, want pi from lane build", res.Kind, res.KindFrom)
	}
	if res.ModelSpec != "" {
		t.Fatalf("F2a: model=%q from=%q, want empty (agy frontmatter model discarded on build fallback)", res.ModelSpec, res.ModelFrom)
	}
	// Control: without lane.build.kind the frontmatter kind and model stand.
	env2, repo2 := fixture(t)
	write(t, filepath.Join(repo2, ".agents", "soho.conf"), "lanes=off\n")
	ctx2 := LoadConfig(env2, repo2)
	res2 := ResolveRoleSettings("ui-reviewer", &ctx2, env2, repo2, RoleFlags{})
	if res2.Kind != "agy" || res2.ModelSpec != "gemini|sonnet" {
		t.Fatalf("F2a control: %+v, want agy with frontmatter model gemini|sonnet", res2)
	}
}

func TestSoh507RolesShowsBuildFallbackSource(t *testing.T) {
	env, repo := fixture(t)
	write(t, filepath.Join(repo, ".agents", "soho.conf"), "lanes=off\nlane.build.kind=pi\n")
	out, errOut := capture(t, func() { CmdRoles(env, repo) })
	if errOut != "" {
		t.Fatalf("roles stderr=%q", errOut)
	}
	found := false
	for _, line := range strings.Split(out, "\n") {
		if strings.HasPrefix(line, "scouter") {
			found = true
			if !strings.Contains(line, "pi") || !strings.Contains(line, "kind: lane build (project)") {
				t.Fatalf("E1 roles row=%q, want pi with lane build source", line)
			}
		}
	}
	if !found {
		t.Fatalf("roles output missing scouter:\n%s", out)
	}
}
