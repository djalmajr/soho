package spawn

import (
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/platform"
)

func TestSoh507GuidancePrintedOnce(t *testing.T) {
	var errOut strings.Builder
	old := platform.Stderr
	platform.Stderr = &errOut
	t.Cleanup(func() { platform.Stderr = old })

	res := core.RoleSettings{Kind: "grok", KindFrom: "role file", KindFromDistributedFrontmatter: true}
	warnDistributedKind("scouter", res)
	out := errOut.String()
	if strings.Count(out, "\n") != 1 {
		t.Fatalf("E3 guidance lines=%q, want exactly one line", out)
	}
	for _, want := range []string{"scouter", "grok", "role file", "role.scouter.kind", "lane.build.kind"} {
		if !strings.Contains(out, want) {
			t.Fatalf("E3 guidance %q missing %q", out, want)
		}
	}

	errOut.Reset()
	warnDistributedKind("scouter", core.RoleSettings{Kind: "pi", KindFrom: "lane build (project)"})
	if errOut.String() != "" {
		t.Fatalf("lane-decided kind printed guidance: %q", errOut.String())
	}
	warnDistributedKind("scouter", core.RoleSettings{Kind: "grok", KindFrom: "role file"})
	if errOut.String() != "" {
		t.Fatalf("operator role-file kind printed guidance: %q", errOut.String())
	}
}

const soh507GuidanceText = "kind 'grok' comes from the distributed role file"

func soh507SpawnFixture(t *testing.T) spawnFixture {
	t.Helper()
	f := newSpawnFixture(t, freshSpawnRules())
	configureSpawnFixture(t, &f)
	f.env["TMPDIR"] = f.root
	for _, key := range []string{"HOME", "USERPROFILE", "XDG_CONFIG_HOME", "TMPDIR", "PATH"} {
		t.Setenv(key, f.env[key])
	}
	return f
}

// F2b: through CmdSpawn -> cmdSpawnPrepared, a spawn whose kind comes only
// from the distributed frontmatter prints the guidance line exactly once.
func TestSoh507SpawnGuidanceWiringFrontmatterOnly(t *testing.T) {
	f := soh507SpawnFixture(t)
	code, _, stderr, _ := runCmdSpawn(t, f, []string{"scouter"})
	if n := strings.Count(stderr, soh507GuidanceText); n != 1 {
		t.Fatalf("F2b exit=%d guidance count=%d, want exactly 1; stderr=%q", code, n, stderr)
	}
}

// F2b: when a kind is configured (role.scouter.kind), the real spawn path
// prints no guidance.
func TestSoh507SpawnGuidanceWiringKindConfiguredSilent(t *testing.T) {
	f := soh507SpawnFixture(t)
	f.ctx.Entries["role_scouter_kind"] = core.ConfigEntry{Value: "grok", Source: "project"}
	code, _, stderr, _ := runCmdSpawn(t, f, []string{"scouter"})
	if n := strings.Count(stderr, soh507GuidanceText); n != 0 {
		t.Fatalf("F2b exit=%d guidance count=%d, want 0 when kind is configured; stderr=%q", code, n, stderr)
	}
}

// F2b: admission-only preparation (PreflightFreshSpawn) stays silent. The
// invalid role mcp dies at the check after the guidance wiring point, so
// exit 2 with that message proves preparation reached past it, silently.
func TestSoh507SpawnGuidanceWiringAdmissionOnlySilent(t *testing.T) {
	f := soh507SpawnFixture(t)
	f.ctx.Entries["role_scouter_mcp"] = core.ConfigEntry{Value: "not a mcp", Source: "project"}
	oldOut, oldErr := platform.Stdout, platform.Stderr
	var out, errOut strings.Builder
	platform.Stdout, platform.Stderr = &out, &errOut
	defer func() { platform.Stdout, platform.Stderr = oldOut, oldErr }()
	code, message := configuredExit(func() { PreflightFreshSpawn([]string{"scouter"}, f.ctx, f.env, f.cwd) })
	if code != 2 || !strings.Contains(message, "invalid mcp") {
		t.Fatalf("F2b admission exit=%d message=%q, want 2/invalid mcp (proof it passed the guidance point); stderr=%q", code, message, errOut.String())
	}
	if n := strings.Count(errOut.String(), soh507GuidanceText); n != 0 {
		t.Fatalf("F2b admission guidance count=%d, want 0; stderr=%q", n, errOut.String())
	}
}
