package core

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/platform"
)

// laneConfAliases is a custom-lane configuration with only the four
// approved canonical names, so every retired worker name is in no lane
// (custom lanes replace the preset membership entirely).
const laneConfAliases = "lane.build.roles=implementer,scouter,reviewer,planner,sub-orchestrator,job-orchestrator\n"

func loadAliasConfig(t *testing.T, env platform.Env, cwd, conf string) *Config {
	t.Helper()
	if err := os.MkdirAll(filepath.Join(cwd, ".agents"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cwd, ".agents", "soho.conf"), []byte(conf), 0o600); err != nil {
		t.Fatal(err)
	}
	ctx := LoadConfig(env, cwd)
	return &ctx
}

// TestLegacyRoleAliasMap pins the compatibility map itself: every retired
// worker name reaches its canonical role, and the orchestrator-side names
// are not aliased (the planner stays in the orchestrator; critical work
// remains available through the explicit effort flag).
func TestLegacyRoleAliasMap(t *testing.T) {
	for _, tc := range []struct{ retired, canonical string }{
		{"tasker", "implementer"},
		{"documenter", "implementer"},
		{"tester", "implementer"},
		{"designer", "implementer"},
		{"critical-implementer", "implementer"},
		{"researcher", "scouter"},
		{"security-reviewer", "reviewer"},
		{"ui-reviewer", "reviewer"},
		{"validator", "reviewer"},
	} {
		got, ok := LegacyRoleAlias(tc.retired)
		if !ok || got != tc.canonical {
			t.Fatalf("LegacyRoleAlias(%q) = %q, %v; want %q", tc.retired, got, ok, tc.canonical)
		}
	}
	for _, name := range []string{"implementer", "scouter", "reviewer", "planner", "sub-orchestrator", "job-orchestrator", "inspector", "worker", ""} {
		if _, ok := LegacyRoleAlias(name); ok {
			t.Fatalf("role %q must not be aliased", name)
		}
	}
}

// TestResolveLegacyRoleNameAliasesCoveredNames: with a lane configuration
// that holds only the four approved names, each mapped name resolves to the
// canonical role before any defaults or admission, and the Alias field
// carries the retired name for the one-shot operator notice.
func TestResolveLegacyRoleNameAliasesCoveredNames(t *testing.T) {
	env, repo := fixture(t)
	ctx := loadAliasConfig(t, env, repo, laneConfAliases)
	for _, tc := range []struct{ retired, canonical string }{
		{"tasker", "implementer"},
		{"documenter", "implementer"},
		{"tester", "implementer"},
		{"designer", "implementer"},
		{"critical-implementer", "implementer"},
		{"researcher", "scouter"},
		{"security-reviewer", "reviewer"},
		{"ui-reviewer", "reviewer"},
		{"validator", "reviewer"},
	} {
		res := ResolveLegacyRoleName(ctx, env, repo, tc.retired)
		if res.Role != tc.canonical || res.Alias != tc.retired || res.Refuses() {
			t.Fatalf("%s: res = %#v; want Role=%s Alias=%s without refusal", tc.retired, res, tc.canonical, tc.retired)
		}
	}
	for _, name := range []string{"implementer", "scouter", "reviewer", "planner", "sub-orchestrator", "job-orchestrator", "nosuchrole"} {
		res := ResolveLegacyRoleName(ctx, env, repo, name)
		if res.Role != name || res.Alias != "" || res.Refuses() {
			t.Fatalf("%s: res = %#v; want unchanged", name, res)
		}
	}
}

// TestResolveLegacyRoleNameAuthoritiesKeepTheOldName: an explicit lane
// entry naming the old role, a project role file and a SOHO_ROLES role file
// each keep the requested name authoritative, with and without legacy pins;
// and lanes=off keeps the legacy behavior entirely.
func TestResolveLegacyRoleNameAuthoritiesKeepTheOldName(t *testing.T) {
	env, repo := fixture(t)
	write(t, filepath.Join(repo, ".agents", "soho-roles", "tester.md"), "---\nkind: grok\nmode: edit\n---\nbody\n")
	rolesDir := filepath.Join(t.TempDir(), "extra-roles")
	write(t, filepath.Join(rolesDir, "validator.md"), "---\nkind: codex\nmode: read-only\n---\nbody\n")
	for _, tc := range []struct {
		name, conf  string
		setEnv      map[string]string
		role, want  string
		wantRefuses bool
	}{
		{name: "explicit lane entry", conf: "lane.build.roles=implementer,tasker\nrole.tasker.model=pin\n", role: "tasker", want: "tasker"},
		{name: "project role file without lane", conf: laneConfAliases, role: "tester", want: "tester"},
		{name: "project role file with pin", conf: laneConfAliases + "role.tester.model=pin\n", role: "tester", want: "tester"},
		{name: "SOHO_ROLES role file", conf: laneConfAliases + "role.validator.model=pin\n", setEnv: map[string]string{"SOHO_ROLES": rolesDir}, role: "validator", want: "validator"},
		{name: "lanes off", conf: "lanes=off\n", role: "tasker", want: "tasker"},
		{name: "lanes off with pin", conf: "lanes=off\nrole.tasker.model=pin\n", role: "tasker", want: "tasker"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := platformClone(env)
			for k, v := range tc.setEnv {
				e[k] = v
			}
			ctx := loadAliasConfig(t, e, repo, tc.conf)
			res := ResolveLegacyRoleName(ctx, e, repo, tc.role)
			if res.Role != tc.want || res.Alias != "" || res.Refuses() != tc.wantRefuses {
				t.Fatalf("res = %#v; want Role=%s", res, tc.want)
			}
		})
	}
}

// TestResolveLegacyRoleNamePinnedRefuses: a retired name left in no lane
// while role.<name>.* is configured refuses (the caller stops before launch
// or send) and names every configured legacy setting; the settings stay on
// disk (the resolver reads only) and the control — the same lane without
// the pin — resolves to the canonical role.
func TestResolveLegacyRoleNamePinnedRefuses(t *testing.T) {
	env, repo := fixture(t)
	ctx := loadAliasConfig(t, env, repo, laneConfAliases+"role.tester.kind=pi\nrole.tester.model=pin\n")
	res := ResolveLegacyRoleName(ctx, env, repo, "tester")
	if !res.Refuses() || res.Role != "tester" || res.Alias != "" {
		t.Fatalf("res = %#v; want refusal keeping the name", res)
	}
	if want := []string{"role.tester.kind", "role.tester.model"}; !reflect.DeepEqual(res.LegacyKeys, want) {
		t.Fatalf("LegacyKeys = %v; want %v", res.LegacyKeys, want)
	}
	ctxPin := loadAliasConfig(t, env, repo, laneConfAliases+"role.critical-implementer.model=pin\n")
	resPin := ResolveLegacyRoleName(ctxPin, env, repo, "critical-implementer")
	if want := []string{"role.critical-implementer.model"}; !resPin.Refuses() || !reflect.DeepEqual(resPin.LegacyKeys, want) {
		t.Fatalf("res = %#v; want refusal naming %v", resPin, want)
	}
	control := ResolveLegacyRoleName(loadAliasConfig(t, env, repo, laneConfAliases), env, repo, "tester")
	if control.Role != "implementer" || control.Alias != "tester" {
		t.Fatalf("control res = %#v", control)
	}
	hint := LegacyRoleMigrationHint("tester", res.LegacyKeys)
	for _, want := range []string{"role.tester.kind", "role.tester.model", "role.implementer.*", "'implementer'", "stay on disk"} {
		if !strings.Contains(hint, want) {
			t.Fatalf("hint %q missing %q", hint, want)
		}
	}
}

func platformClone(env platform.Env) platform.Env {
	out := platform.Env{}
	for k, v := range env {
		out[k] = v
	}
	return out
}
