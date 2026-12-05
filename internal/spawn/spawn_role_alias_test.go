package spawn

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/platform"
)

// aliasCanonicalLanes is the four-approved-names lane configuration: one
// custom lane holding only the canonical worker roles (custom lanes replace
// the preset membership entirely), so every retired name is in no lane and
// the alias route decides what launches.
const aliasCanonicalLanes = "implementer,scouter,reviewer"

// aliasSpawnFixture is a lanes-on fixture whose build lane holds the given
// role names; pins are project-layer role.<name>.* settings.
func aliasSpawnFixture(t *testing.T, laneRoles string, pins map[string]string) spawnFixture {
	t.Helper()
	f := laneKindFixture(t, "")
	f.ctx.Entries["lane_build_roles"] = core.ConfigEntry{Value: laneRoles, Source: "project"}
	for k, v := range pins {
		f.ctx.Entries[k] = core.ConfigEntry{Value: v, Source: "project"}
		f.ctx.Order = append(f.ctx.Order, k)
	}
	return f
}

func aliasNotice(alias, canonical string) string {
	return "soho: spawn: role alias '" + alias + "' resolved to role '" + canonical + "'"
}

func rosterRowWithRole(t *testing.T, f spawnFixture, role string) []string {
	t.Helper()
	for _, line := range core.RosterRows(filepath.Join(f.state, "ws")) {
		fields := strings.Split(line, "\t")
		if len(fields) > 3 && fields[3] == role {
			return fields
		}
	}
	t.Fatalf("no roster row holds role %q: %v", role, core.RosterRows(filepath.Join(f.state, "ws")))
	return nil
}

// TestSpawnRetiredRoleAliasLaunchesCanonicalWorker: with only the canonical
// names in the lane, each retired worker name launches the canonical role:
// canonical kind/settings in the JSON, canonical role and lane in the
// roster (the persisted name), one stderr notice per successful command,
// and a real launch through the fake backend.
func TestSpawnRetiredRoleAliasLaunchesCanonicalWorker(t *testing.T) {
	for _, tc := range []struct{ retired, canonical, kind, effort string }{
		{"tasker", "implementer", "grok", "xhigh"},
		{"documenter", "implementer", "grok", "xhigh"},
		{"tester", "implementer", "grok", "xhigh"},
		{"designer", "implementer", "grok", "xhigh"},
		{"critical-implementer", "implementer", "grok", "xhigh"},
		{"researcher", "scouter", "grok", "high"},
		{"ui-reviewer", "reviewer", "codex", "high"},
		{"security-reviewer", "reviewer", "codex", "high"},
		{"validator", "reviewer", "codex", "high"},
	} {
		t.Run(tc.retired, func(t *testing.T) {
			f := aliasSpawnFixture(t, aliasCanonicalLanes, nil)
			code, stdout, stderr, calls := runCmdSpawn(t, f, []string{tc.retired})
			if code != 0 || !spawnJSONHasField(t, stdout, `"role": "`+tc.canonical+`"`) || !spawnJSONHasField(t, stdout, `"kind": "`+tc.kind+`"`) || !spawnJSONHasField(t, stdout, `"effort": "`+tc.effort+`"`) {
				t.Fatalf("exit=%d stdout=%q stderr=%q", code, stdout, stderr)
			}
			if strings.Count(stderr, "resolved to role") != 1 || !strings.Contains(stderr, aliasNotice(tc.retired, tc.canonical)) {
				t.Fatalf("the alias notice must appear exactly once on stderr: %q", stderr)
			}
			row := rosterRowWithRole(t, f, tc.canonical)
			if fieldAt(row, 11) != "build" || len(herdrActs(calls)) == 0 {
				t.Fatalf("canonical worker not recorded in the lane: row=%v acts=%v", row, herdrActs(calls))
			}
			for _, legacy := range []string{"tasker", "documenter", "tester", "designer", "critical-implementer", "researcher", "ui-reviewer", "security-reviewer", "validator"} {
				if legacy == tc.retired {
					continue
				}
				if strings.Contains(stdout, `"`+legacy+`"`) {
					t.Fatalf("the JSON leaked the retired name %s: %q", legacy, stdout)
				}
			}
		})
	}
}

// TestSpawnRetiredRoleAliasControls: an explicit lane entry naming the old
// role, a SOHO_ROLES role file, a project role file and lanes=off each keep
// the old name functional exactly as before, without an alias notice.
func TestSpawnRetiredRoleAliasControls(t *testing.T) {
	t.Run("an explicit lane entry keeps the old name", func(t *testing.T) {
		f := aliasSpawnFixture(t, "implementer,tasker", nil)
		code, stdout, stderr, calls := runCmdSpawn(t, f, []string{"tasker"})
		if code != 0 || !spawnJSONHasField(t, stdout, `"role": "tasker"`) || strings.Contains(stderr, "resolved to role") || len(herdrActs(calls)) == 0 {
			t.Fatalf("exit=%d stdout=%q stderr=%q", code, stdout, stderr)
		}
		_ = rosterRowWithRole(t, f, "tasker")
	})
	// The custom file keeps the name authoritative, so the launch stays a
	// lane question for the custom role itself: the lane refusal must name
	// 'tester', never the alias target (had the name been aliased, the
	// spawn would have launched implementer). A pin on the custom name
	// cannot trigger the retired-pin refusal either.
	for _, dir := range []struct {
		name string
		at   func(f spawnFixture) string
	}{
		{"SOHO_ROLES", func(f spawnFixture) string { return filepath.Join(f.root, "roles") }},
		{"project", func(f spawnFixture) string {
			if err := os.MkdirAll(filepath.Join(f.cwd, ".agents", "soho-roles"), 0o700); err != nil {
				t.Fatal(err)
			}
			return filepath.Join(f.cwd, ".agents", "soho-roles")
		}},
	} {
		t.Run("a "+dir.name+" role file is authoritative", func(t *testing.T) {
			f := aliasSpawnFixture(t, aliasCanonicalLanes, map[string]string{"role.tester.model": "must-not-refuse"})
			if err := os.WriteFile(filepath.Join(dir.at(f), "tester.md"), []byte("---\nkind: grok\nmodel: grok-4.7\neffort: high\n---\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			code, message, calls := runCmdSpawnExpectError(t, f, []string{"tester"})
			if code != 3 || !strings.Contains(message, "role 'tester' is not in any lane") || strings.Contains(message, "'implementer'") || strings.Contains(message, "retired") {
				t.Fatalf("exit=%d message=%q", code, message)
			}
			if len(calls) != 0 {
				t.Fatalf("refusal touched herdr: %v", calls)
			}
		})
	}
	t.Run("lanes off keeps the legacy path", func(t *testing.T) {
		f := aliasSpawnFixture(t, aliasCanonicalLanes, map[string]string{"role.tasker.model": "must-not-refuse"})
		f.env["SOHO_LANES"] = "off"
		code, stdout, stderr, calls := runCmdSpawn(t, f, []string{"tasker"})
		if code != 0 || !spawnJSONHasField(t, stdout, `"role": "tasker"`) || strings.Contains(stderr, "resolved to role") || len(herdrActs(calls)) == 0 {
			t.Fatalf("exit=%d stdout=%q stderr=%q", code, stdout, stderr)
		}
	})
}

// TestSpawnRetiredRoleWithLegacyPinRefusesBeforeLaunch: a retired name in
// no lane while role.<name>.* is configured refuses with exit 3 and the
// migration hint naming the replacement and the legacy settings, before any
// herdr call and without touching the roster; the settings are only read
// (never rewritten here).
func TestSpawnRetiredRoleWithLegacyPinRefusesBeforeLaunch(t *testing.T) {
	for _, tc := range []struct {
		name, retired, pinKey, pinDisplay string
	}{
		{"single pin", "tester", "role_tester_model", "role.tester.model"},
		{"dashed name pin", "critical-implementer", "role_critical_implementer_effort", "role.critical-implementer.effort"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := aliasSpawnFixture(t, aliasCanonicalLanes, map[string]string{tc.pinKey: "pi"})
			before := rosterBytes(t, f)
			code, message, calls := runCmdSpawnExpectError(t, f, []string{tc.retired})
			if code != 3 || !strings.Contains(message, "role '"+tc.retired+"' is retired") || !strings.Contains(message, tc.pinDisplay) {
				t.Fatalf("exit=%d message=%q", code, message)
			}
			for _, want := range []string{"role." + tc.retired + ".", "stay on disk", "lane.<name>.roles"} {
				if !strings.Contains(message, want) {
					t.Fatalf("migration hint missing %q: %q", want, message)
				}
			}
			canonical, _ := core.LegacyRoleAlias(tc.retired)
			if !strings.Contains(message, "role."+canonical+".*") || !strings.Contains(message, "'"+canonical+"'") {
				t.Fatalf("the hint must name the replacement %s: %q", canonical, message)
			}
			if len(calls) != 0 {
				t.Fatalf("refusal touched herdr: %v", calls)
			}
			if rosterBytes(t, f) != before {
				t.Fatal("refusal changed the roster")
			}
		})
	}
	t.Run("the same pin in a lane entry does not refuse", func(t *testing.T) {
		f := aliasSpawnFixture(t, "implementer,tester", map[string]string{"role_tester_model": "pi"})
		code, _, stderr, _ := runCmdSpawn(t, f, []string{"tester"})
		if code != 0 || strings.Contains(stderr, "resolved to role") {
			t.Fatalf("exit=%d stderr=%q", code, stderr)
		}
	})
}

// TestSpawnLegacyAliasKeepsExplicitEffortFlag: the retired critical work
// stays available through the explicit effort flag on the canonical role.
func TestSpawnLegacyAliasKeepsExplicitEffortFlag(t *testing.T) {
	f := aliasSpawnFixture(t, aliasCanonicalLanes, nil)
	code, stdout, stderr, calls := runCmdSpawn(t, f, []string{"critical-implementer", "--effort", "low"})
	if code != 0 || !spawnJSONHasField(t, stdout, `"role": "implementer"`) || !spawnJSONHasField(t, stdout, `"effort": "low"`) || len(herdrActs(calls)) == 0 {
		t.Fatalf("exit=%d stdout=%q stderr=%q calls=%v", code, stdout, stderr, calls)
	}
	if got := fieldAt(rosterRowWithRole(t, f, "implementer"), 14); got != "low" {
		t.Fatalf("persisted effort=%q want low", got)
	}
}

// TestPreflightFreshSpawnResolvesRetiredRole: the admission preflight runs
// the same resolution — a retired name that aliases into the lane passes
// admission, and a pinned retired name refuses before any effect.
func TestPreflightFreshSpawnResolvesRetiredRole(t *testing.T) {
	t.Run("alias passes admission", func(t *testing.T) {
		f := aliasSpawnFixture(t, aliasCanonicalLanes, nil)
		if value := preflightPanic(func() {
			PreflightFreshSpawn([]string{"ui-reviewer"}, f.ctx, f.env, f.cwd)
		}); value != nil {
			t.Fatalf("preflight refused the aliased role: %#v", value)
		}
	})
	t.Run("pin refuses before effects", func(t *testing.T) {
		f := aliasSpawnFixture(t, aliasCanonicalLanes, map[string]string{"role_validator_kind": "codex"})
		before := rosterBytes(t, f)
		value := preflightPanic(func() {
			PreflightFreshSpawn([]string{"validator"}, f.ctx, f.env, f.cwd)
		})
		exit, ok := value.(*platform.ExitError)
		if !ok || exit == nil || exit.Code != 3 || !strings.Contains(exit.Msg, "role.validator.kind") {
			t.Fatalf("preflight metadata=%#v", value)
		}
		if rosterBytes(t, f) != before {
			t.Fatal("preflight changed the roster")
		}
	})
}
