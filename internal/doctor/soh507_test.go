package doctor

import (
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/platform"
)

// soh507DoctorFixture builds a hermetic config whose only role files are
// distributed (skill) frontmatter: scouter kind grok, documenter kind codex.
func soh507DoctorFixture(t *testing.T, buildKind string) (*core.Config, platform.Env, string) {
	t.Helper()
	root := t.TempDir()
	skill := filepath.Join(root, "skill")
	roles := filepath.Join(skill, "roles")
	if err := os.MkdirAll(roles, 0o700); err != nil {
		t.Fatal(err)
	}
	for name, kind := range map[string]string{"scouter": "grok", "documenter": "codex"} {
		body := "---\nname: " + name + "\nkind: " + kind + "\nmode: read-only\n---\nbody\n"
		if err := os.WriteFile(filepath.Join(roles, name+".md"), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	env := platform.Env{
		"HOME": root, "USERPROFILE": root, "XDG_CONFIG_HOME": root, "TMPDIR": root,
		"PATH": root, "SOHO_DIR": filepath.Join(root, "state"), "HERDR_WORKSPACE_ID": "ws",
		"SOHO_SKILL_DIR": skill,
	}
	ctx := &core.Config{Entries: map[string]core.ConfigEntry{
		"lanes":           {Value: "off", Source: "project"},
		"lane_build_kind": {Value: buildKind, Source: "project"},
	}}
	return ctx, env, root
}

func TestSoh507DoctorUsedKindsLanesOffUsesEffectiveKind(t *testing.T) {
	ctx, env, cwd := soh507DoctorFixture(t, "pi")
	used := usedKinds(ctx, env, cwd)
	if !slices.Contains(used, "pi") {
		t.Fatalf("F1 usedKinds=%v, want pi (effective kind of distributed scouter under lanes=off + lane.build.kind=pi)", used)
	}
	if slices.Contains(used, "grok") {
		t.Fatalf("F1 usedKinds=%v, must not list grok (only the distributed frontmatter kind)", used)
	}
}

func TestSoh507DoctorDocumenterUsesPiLanesOffBuildFallback(t *testing.T) {
	ctx, env, cwd := soh507DoctorFixture(t, "pi")
	if !doctorDocumenterUsesPi(ctx, env, cwd) {
		t.Fatal("F1 documenter: distributed documenter (frontmatter codex) under lanes=off + lane.build.kind=pi must resolve to pi")
	}
	// Control: without the build fallback the frontmatter kind stands.
	ctx2, env2, cwd2 := soh507DoctorFixture(t, "")
	ctx2.Entries["lane_build_kind"] = core.ConfigEntry{}
	if doctorDocumenterUsesPi(ctx2, env2, cwd2) {
		t.Fatal("F1 documenter control: frontmatter codex without lane.build.kind must not resolve to pi")
	}
}

func TestSoh507DoctorUsedKindsBuildKindOpencodeCodex(t *testing.T) {
	for _, buildKind := range []string{"opencode", "codex"} {
		ctx, env, cwd := soh507DoctorFixture(t, buildKind)
		used := usedKinds(ctx, env, cwd)
		if !slices.Contains(used, buildKind) || slices.Contains(used, "grok") {
			t.Fatalf("F1 build=%s usedKinds=%v, want %s and not grok", buildKind, used, buildKind)
		}
	}
}
