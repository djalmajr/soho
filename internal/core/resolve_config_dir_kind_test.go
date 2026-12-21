package core

import (
	"path/filepath"
	"testing"
)

// SOH-897: a configured config_dir belongs to the kind that configured its
// layer. An explicit kind flag changes the effective kind without changing
// that layer's kind.
func TestResolveConfigDirKindLaneMismatchAndMatch(t *testing.T) {
	t.Run("lane kind differs from the flag", func(t *testing.T) {
		env, repo := fixture(t)
		dir := filepath.Join(t.TempDir(), "lane-profile")
		write(t, filepath.Join(repo, ".agents", "soho.conf"),
			"lanes=on\nlane.review.roles=reviewer\nlane.review.kind=claude\nlane.review.config_dir="+dir+"\n")
		ctx := LoadConfig(env, repo)

		got := ResolveRoleSettings("reviewer", &ctx, env, repo, RoleFlags{Kind: "pi"})
		if got.ConfigDir != "" || got.ConfigDirFrom != "lane.review.config_dir (kind claude; effective kind pi)" {
			t.Fatalf("lane mismatch: ConfigDir=%q From=%q, want empty and the annotated lane origin", got.ConfigDir, got.ConfigDirFrom)
		}
	})

	t.Run("lane kind matches without a flag", func(t *testing.T) {
		env, repo := fixture(t)
		dir := filepath.Join(t.TempDir(), "lane-profile")
		write(t, filepath.Join(repo, ".agents", "soho.conf"),
			"lanes=on\nlane.review.roles=reviewer\nlane.review.kind=claude\nlane.review.config_dir="+dir+"\n")
		ctx := LoadConfig(env, repo)

		got := ResolveRoleSettings("reviewer", &ctx, env, repo, RoleFlags{})
		if got.ConfigDir != dir || got.ConfigDirFrom != "lane.review.config_dir" {
			t.Fatalf("lane match: ConfigDir=%q From=%q, want %q and lane.review.config_dir", got.ConfigDir, got.ConfigDirFrom, dir)
		}
	})
}

func TestResolveConfigDirKindRoleLayer(t *testing.T) {
	t.Run("role kind differs from the flag", func(t *testing.T) {
		env, repo := fixture(t)
		dir := filepath.Join(t.TempDir(), "role-profile")
		write(t, filepath.Join(repo, ".agents", "soho.conf"),
			"lanes=on\nlane.review.roles=reviewer\nlane.review.kind=claude\nrole.reviewer.kind=codex\nrole.reviewer.config_dir="+dir+"\n")
		ctx := LoadConfig(env, repo)

		got := ResolveRoleSettings("reviewer", &ctx, env, repo, RoleFlags{Kind: "claude"})
		if got.ConfigDir != "" || got.ConfigDirFrom != "role.reviewer.config_dir (kind codex; effective kind claude)" {
			t.Fatalf("role mismatch: ConfigDir=%q From=%q, want empty and the annotated role origin", got.ConfigDir, got.ConfigDirFrom)
		}
	})

	t.Run("role kind is unset so the lane kind decides", func(t *testing.T) {
		env, repo := fixture(t)
		dir := filepath.Join(t.TempDir(), "role-profile")
		write(t, filepath.Join(repo, ".agents", "soho.conf"),
			"lanes=on\nlane.review.roles=reviewer\nlane.review.kind=codex\nrole.reviewer.config_dir="+dir+"\n")
		ctx := LoadConfig(env, repo)

		got := ResolveRoleSettings("reviewer", &ctx, env, repo, RoleFlags{Kind: "claude"})
		if got.ConfigDir != "" || got.ConfigDirFrom != "role.reviewer.config_dir (kind codex; effective kind claude)" {
			t.Fatalf("role fallback mismatch: ConfigDir=%q From=%q, want empty and the lane-kind annotation", got.ConfigDir, got.ConfigDirFrom)
		}

		got = ResolveRoleSettings("reviewer", &ctx, env, repo, RoleFlags{})
		if got.ConfigDir != dir || got.ConfigDirFrom != "role.reviewer.config_dir" {
			t.Fatalf("role fallback match: ConfigDir=%q From=%q, want %q and role.reviewer.config_dir", got.ConfigDir, got.ConfigDirFrom, dir)
		}
	})

	t.Run("hyphenated role reads its own role kind", func(t *testing.T) {
		env, repo := fixture(t)
		dir := filepath.Join(t.TempDir(), "role-profile")
		write(t, filepath.Join(repo, ".agents", "soho.conf"),
			"lanes=on\nlane.review.roles=security-reviewer\nrole.security-reviewer.kind=codex\nrole.security-reviewer.config_dir="+dir+"\n")
		ctx := LoadConfig(env, repo)

		got := ResolveRoleSettings("security-reviewer", &ctx, env, repo, RoleFlags{Kind: "claude"})
		if got.ConfigDir != "" || got.DiscardedConfigDirFrom != "role.security-reviewer.config_dir" || got.DiscardedConfigDirKind != "codex" {
			t.Fatalf("hyphen role mismatch: ConfigDir=%q From=%q Discarded=%q/%q, want empty and discarded from the codex role", got.ConfigDir, got.ConfigDirFrom, got.DiscardedConfigDirFrom, got.DiscardedConfigDirKind)
		}

		got = ResolveRoleSettings("security-reviewer", &ctx, env, repo, RoleFlags{})
		if got.ConfigDir != dir || got.ConfigDirFrom != "role.security-reviewer.config_dir" {
			t.Fatalf("hyphen role match: ConfigDir=%q From=%q, want %q and role.security-reviewer.config_dir", got.ConfigDir, got.ConfigDirFrom, dir)
		}
	})
}

func TestResolveConfigDirKindRoleFileKindDoesNotReplaceConfigKind(t *testing.T) {
	for _, tc := range []struct {
		name      string
		effective string
		apply     bool
		wantFrom  string
	}{
		{name: "config kind matches", effective: "codex", apply: true, wantFrom: "role.reviewer.config_dir"},
		{name: "config kind differs", effective: "pi", apply: false, wantFrom: "role.reviewer.config_dir (kind codex; effective kind pi)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env, repo := fixture(t)
			roles := filepath.Join(t.TempDir(), "roles")
			env["SOHO_ROLES"] = roles
			write(t, filepath.Join(roles, "reviewer.md"), "---\nkind: pi\n---\n")
			dir := filepath.Join(t.TempDir(), "role-profile")
			write(t, filepath.Join(repo, ".agents", "soho.conf"),
				"lanes=on\nlane.review.roles=reviewer\nlane.review.kind=claude\nrole.reviewer.kind=codex\nrole.reviewer.config_dir="+dir+"\n")
			ctx := LoadConfig(env, repo)

			got := ResolveRoleSettings("reviewer", &ctx, env, repo, RoleFlags{Kind: tc.effective})
			wantDir := ""
			if tc.apply {
				wantDir = dir
			}
			if got.ConfigDir != wantDir || got.ConfigDirFrom != tc.wantFrom {
				t.Fatalf("ConfigDir=%q From=%q, want %q and %q (role file kind must not replace the configured kind)", got.ConfigDir, got.ConfigDirFrom, wantDir, tc.wantFrom)
			}
		})
	}
}

func TestResolveConfigDirKindExplicitFlagIsNotDropped(t *testing.T) {
	env, repo := fixture(t)
	flagDir := filepath.Join(t.TempDir(), "flag-profile")
	write(t, filepath.Join(repo, ".agents", "soho.conf"),
		"lanes=on\nlane.review.roles=reviewer\nlane.review.kind=claude\nlane.review.config_dir="+filepath.Join(t.TempDir(), "lane-profile")+"\n")
	ctx := LoadConfig(env, repo)

	got := ResolveRoleSettings("reviewer", &ctx, env, repo, RoleFlags{Kind: "pi", ConfigDir: flagDir})
	if got.ConfigDir != flagDir || got.ConfigDirFrom != "flag" {
		t.Fatalf("explicit flag: ConfigDir=%q From=%q, want %q and flag", got.ConfigDir, got.ConfigDirFrom, flagDir)
	}
}

func TestResolveConfigDirKindExplicitSameKindFlag(t *testing.T) {
	env, repo := fixture(t)
	dir := filepath.Join(t.TempDir(), "lane-profile")
	write(t, filepath.Join(repo, ".agents", "soho.conf"),
		"lanes=on\nlane.review.roles=reviewer\nlane.review.kind=claude\nlane.review.config_dir="+dir+"\n")
	ctx := LoadConfig(env, repo)

	got := ResolveRoleSettings("reviewer", &ctx, env, repo, RoleFlags{Kind: "claude"})
	if got.ConfigDir != dir || got.ConfigDirFrom != "lane.review.config_dir" || got.DiscardedConfigDirFrom != "" {
		t.Fatalf("same-kind flag: ConfigDir=%q From=%q Discarded=%q, want %q and lane.review.config_dir with no discard", got.ConfigDir, got.ConfigDirFrom, got.DiscardedConfigDirFrom, dir)
	}
}

func TestResolveConfigDirKindUnsetLayerKindApplies(t *testing.T) {
	t.Run("lane without kind", func(t *testing.T) {
		env, repo := fixture(t)
		roles := filepath.Join(t.TempDir(), "roles")
		env["SOHO_ROLES"] = roles
		write(t, filepath.Join(roles, "reviewer.md"), "---\nkind: claude\n---\n")
		dir := filepath.Join(t.TempDir(), "lane-profile")
		write(t, filepath.Join(repo, ".agents", "soho.conf"),
			"lanes=on\nlane.review.roles=reviewer\nlane.review.config_dir="+dir+"\n")
		ctx := LoadConfig(env, repo)

		got := ResolveRoleSettings("reviewer", &ctx, env, repo, RoleFlags{})
		if got.ConfigDir != dir || got.ConfigDirFrom != "lane.review.config_dir" || got.DiscardedConfigDirFrom != "" {
			t.Fatalf("lane without kind: ConfigDir=%q From=%q Discarded=%q, want %q and lane.review.config_dir with no discard", got.ConfigDir, got.ConfigDirFrom, got.DiscardedConfigDirFrom, dir)
		}
	})

	t.Run("role without kind or lane kind", func(t *testing.T) {
		env, repo := fixture(t)
		roles := filepath.Join(t.TempDir(), "roles")
		env["SOHO_ROLES"] = roles
		write(t, filepath.Join(roles, "reviewer.md"), "---\nkind: claude\n---\n")
		dir := filepath.Join(t.TempDir(), "role-profile")
		write(t, filepath.Join(repo, ".agents", "soho.conf"),
			"lanes=on\nlane.review.roles=reviewer\nrole.reviewer.config_dir="+dir+"\n")
		ctx := LoadConfig(env, repo)

		got := ResolveRoleSettings("reviewer", &ctx, env, repo, RoleFlags{})
		if got.ConfigDir != dir || got.ConfigDirFrom != "role.reviewer.config_dir" || got.DiscardedConfigDirFrom != "" {
			t.Fatalf("role without kind: ConfigDir=%q From=%q Discarded=%q, want %q and role.reviewer.config_dir with no discard", got.ConfigDir, got.ConfigDirFrom, got.DiscardedConfigDirFrom, dir)
		}
	})

	t.Run("lanes off", func(t *testing.T) {
		env, repo := fixture(t)
		roles := filepath.Join(t.TempDir(), "roles")
		env["SOHO_ROLES"] = roles
		write(t, filepath.Join(roles, "reviewer.md"), "---\nkind: claude\n---\n")
		dir := filepath.Join(t.TempDir(), "role-profile")
		write(t, filepath.Join(repo, ".agents", "soho.conf"), "lanes=off\nrole.reviewer.config_dir="+dir+"\n")
		ctx := LoadConfig(env, repo)

		got := ResolveRoleSettings("reviewer", &ctx, env, repo, RoleFlags{})
		if got.ConfigDir != dir || got.ConfigDirFrom != "role.reviewer.config_dir" || got.DiscardedConfigDirFrom != "" {
			t.Fatalf("lanes off: ConfigDir=%q From=%q Discarded=%q, want %q and role.reviewer.config_dir with no discard", got.ConfigDir, got.ConfigDirFrom, got.DiscardedConfigDirFrom, dir)
		}
	})
}

func TestResolveConfigDirKindDroppedRoleFallsBackToLane(t *testing.T) {
	t.Run("configured lane kind", func(t *testing.T) {
		env, repo := fixture(t)
		roleDir := filepath.Join(t.TempDir(), "role-profile")
		laneDir := filepath.Join(t.TempDir(), "lane-profile")
		write(t, filepath.Join(repo, ".agents", "soho.conf"),
			"lanes=on\nlane.review.roles=reviewer\nlane.review.kind=claude\nlane.review.config_dir="+laneDir+"\nrole.reviewer.kind=codex\nrole.reviewer.config_dir="+roleDir+"\n")
		ctx := LoadConfig(env, repo)

		got := ResolveRoleSettings("reviewer", &ctx, env, repo, RoleFlags{Kind: "claude"})
		if got.ConfigDir != laneDir || got.ConfigDirFrom != "lane.review.config_dir" {
			t.Fatalf("configured lane fallback: ConfigDir=%q From=%q, want %q and lane.review.config_dir", got.ConfigDir, got.ConfigDirFrom, laneDir)
		}
		if got.DiscardedConfigDirFrom != "role.reviewer.config_dir" || got.DiscardedConfigDirKind != "codex" {
			t.Fatalf("configured lane fallback: Discarded=%q/%q, want the role origin and codex kind", got.DiscardedConfigDirFrom, got.DiscardedConfigDirKind)
		}
	})

	t.Run("lane without kind", func(t *testing.T) {
		env, repo := fixture(t)
		roleDir := filepath.Join(t.TempDir(), "role-profile")
		laneDir := filepath.Join(t.TempDir(), "lane-profile")
		write(t, filepath.Join(repo, ".agents", "soho.conf"),
			"lanes=on\nlane.review.roles=reviewer\nlane.review.config_dir="+laneDir+"\nrole.reviewer.kind=codex\nrole.reviewer.config_dir="+roleDir+"\n")
		ctx := LoadConfig(env, repo)

		got := ResolveRoleSettings("reviewer", &ctx, env, repo, RoleFlags{Kind: "claude"})
		if got.ConfigDir != laneDir || got.ConfigDirFrom != "lane.review.config_dir" {
			t.Fatalf("unset lane fallback: ConfigDir=%q From=%q, want %q and lane.review.config_dir", got.ConfigDir, got.ConfigDirFrom, laneDir)
		}
		if got.DiscardedConfigDirFrom != "role.reviewer.config_dir" || got.DiscardedConfigDirKind != "codex" {
			t.Fatalf("unset lane fallback: Discarded=%q/%q, want the role origin and codex kind", got.DiscardedConfigDirFrom, got.DiscardedConfigDirKind)
		}
	})

	t.Run("lane kind differs from effective kind", func(t *testing.T) {
		env, repo := fixture(t)
		roleDir := filepath.Join(t.TempDir(), "role-profile")
		laneDir := filepath.Join(t.TempDir(), "lane-profile")
		write(t, filepath.Join(repo, ".agents", "soho.conf"),
			"lanes=on\nlane.review.roles=reviewer\nlane.review.kind=codex\nlane.review.config_dir="+laneDir+"\nrole.reviewer.kind=pi\nrole.reviewer.config_dir="+roleDir+"\n")
		ctx := LoadConfig(env, repo)

		got := ResolveRoleSettings("reviewer", &ctx, env, repo, RoleFlags{Kind: "claude"})
		if got.ConfigDir != "" || got.DiscardedConfigDirFrom != "role.reviewer.config_dir" || got.DiscardedConfigDirKind != "pi" {
			t.Fatalf("mismatched lane fallback: ConfigDir=%q Discarded=%q/%q, want empty with the role origin and pi kind", got.ConfigDir, got.DiscardedConfigDirFrom, got.DiscardedConfigDirKind)
		}
	})
}

func TestResolveConfigDirKindNoConfiguredValueUsesDefault(t *testing.T) {
	env, repo := fixture(t)
	ctx := LoadConfig(env, repo)

	got := ResolveRoleSettings("missing", &ctx, env, repo, RoleFlags{})
	if got.ConfigDir != "" || got.ConfigDirFrom != "default" || got.DiscardedConfigDirFrom != "" || got.DiscardedConfigDirKind != "" {
		t.Fatalf("no configured value: ConfigDir=%q From=%q Discarded=%q/%q, want empty default with no discard", got.ConfigDir, got.ConfigDirFrom, got.DiscardedConfigDirFrom, got.DiscardedConfigDirKind)
	}
}
