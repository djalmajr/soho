package core

import (
	"path/filepath"
	"testing"
)

// SOH-727: role.<role>.config_dir and lane.<lane>.config_dir resolve like
// approvals (role before lane), the flag beats both, and there is no global
// config_dir key.

func TestConfigDirResolvePrecedence(t *testing.T) {
	env, repo := fixture(t)
	laneDir := filepath.Join(t.TempDir(), "lane-profile")
	roleDir := filepath.Join(t.TempDir(), "role-profile")
	flagDir := filepath.Join(t.TempDir(), "flag-profile")
	write(t, filepath.Join(repo, ".agents", "soho.conf"),
		"lanes=on\nlane.review.roles=reviewer\nlane.review.kind=codex\nlane.review.config_dir="+laneDir+"\n")
	ctx := LoadConfig(env, repo)

	got := ResolveRoleSettings("reviewer", &ctx, env, repo, RoleFlags{})
	if got.ConfigDir != laneDir || got.ConfigDirFrom != "lane.review.config_dir" {
		t.Fatalf("lane only: ConfigDir=%q From=%q, want %q lane.review.config_dir", got.ConfigDir, got.ConfigDirFrom, laneDir)
	}

	write(t, filepath.Join(repo, ".agents", "soho.conf"),
		"lanes=on\nlane.review.roles=reviewer\nlane.review.kind=codex\nlane.review.config_dir="+laneDir+"\nrole.reviewer.config_dir="+roleDir+"\n")
	ctx = LoadConfig(env, repo)
	got = ResolveRoleSettings("reviewer", &ctx, env, repo, RoleFlags{})
	if got.ConfigDir != roleDir || got.ConfigDirFrom != "role.reviewer.config_dir" {
		t.Fatalf("role beats lane: ConfigDir=%q From=%q, want %q role.reviewer.config_dir", got.ConfigDir, got.ConfigDirFrom, roleDir)
	}

	got = ResolveRoleSettings("reviewer", &ctx, env, repo, RoleFlags{ConfigDir: flagDir})
	if got.ConfigDir != flagDir || got.ConfigDirFrom != "flag" {
		t.Fatalf("flag beats both: ConfigDir=%q From=%q, want %q flag", got.ConfigDir, got.ConfigDirFrom, flagDir)
	}

	got = ResolveRoleSettings("missing", &ctx, env, repo, RoleFlags{})
	if got.ConfigDir != "" {
		t.Fatalf("unset: ConfigDir=%q, want empty (control)", got.ConfigDir)
	}
}

func TestConfigDirValueValidation(t *testing.T) {
	env, repo := fixture(t)
	abs := filepath.Join(t.TempDir(), "profile")
	for _, key := range []string{"role.reviewer.config_dir", "lane.review.config_dir"} {
		if !ConfigKeyOk(key) {
			t.Fatalf("ConfigKeyOk(%q) = false, want true", key)
		}
		if !ConfigValueOk(key, abs, env, repo) {
			t.Fatalf("ConfigValueOk(%q, %q) = false, want true", key, abs)
		}
		for _, bad := range []string{"", "relative/profile", abs + "/", abs + "/./sub", "/tmp//x", "/tmp/with\ttab", "/tmp/with\nnewline", "/tmp/with\rcr", "/tmp/with\x00nul"} {
			if ConfigValueOk(key, bad, env, repo) {
				t.Fatalf("ConfigValueOk(%q, %q) = true, want false", key, bad)
			}
		}
	}
	if ConfigKeyOk("config_dir") {
		t.Fatal("a global config_dir key must not be known")
	}
}
