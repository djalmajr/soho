package setup

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/setuptext"
)

// TestRefreshTargetForNamesTheSelectedTarget proves the read-only refresh
// target decision: the canonical project picks the canonical file, the
// configured local project picks the local block, and the implicit-local
// choice picks the local block without requiring any tracked soho file.
func TestRefreshTargetForNamesTheSelectedTarget(t *testing.T) {
	t.Run("canonical project picks the canonical file", func(t *testing.T) {
		root, env, _ := setupWriteFixture(t)
		noMigrationWrite(t, root, "AGENTS.md", "# Project\n\n"+setuptext.SetupBlock())
		target := RefreshTargetFor(env, root)
		if target.Local {
			t.Fatalf("canonical project decided local: %+v", target)
		}
		if filepath.Base(target.Dest) != "AGENTS.md" {
			t.Fatalf("target.Dest = %q, want the canonical file", target.Dest)
		}
	})
	t.Run("configured local project picks the local block", func(t *testing.T) {
		root, env, _ := setupWriteFixture(t)
		noMigrationWrite(t, root, ".agents/soho.conf", "setup_target=local\n")
		target := RefreshTargetFor(env, root)
		if !target.Local {
			t.Fatalf("configured local project decided canonical: %+v", target)
		}
		if filepath.Base(target.Dest) != "CLAUDE.local.md" {
			t.Fatalf("target.Dest = %q, want the local block", target.Dest)
		}
	})
	t.Run("implicit-local project picks the local block", func(t *testing.T) {
		root, env, _ := setupWriteUntrackedFixture(t)
		target := RefreshTargetFor(env, root)
		if !target.Local {
			t.Fatalf("implicit-local project decided canonical: %+v", target)
		}
		if filepath.Base(target.Dest) != "CLAUDE.local.md" {
			t.Fatalf("target.Dest = %q, want the local block", target.Dest)
		}
	})
}

// TestFormerNamePlanNamesTheMigrationActions proves the refusal detector
// returns the migration's own planned actions for the former-name
// artifacts: the former project config and user config entry would move,
// the emptied former user dir would be removed, and the former state dir
// would move. It names the same artifacts `soho setup` would change.
func TestFormerNamePlanNamesTheMigrationActions(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the fixture is POSIX")
	}
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, ".agents"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, ".agents", "herdr-soho.conf"), []byte("panes=2\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	home := t.TempDir()
	xdg := filepath.Join(home, ".config")
	if err := os.MkdirAll(filepath.Join(xdg, "herdr-soho"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(xdg, "herdr-soho", "config"), []byte("panes=2\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	stateDir := filepath.Join(root, ".herdr-soho")
	if err := os.MkdirAll(stateDir, 0o755); err != nil {
		t.Fatal(err)
	}
	env := platform.Env{
		"HOME":            home,
		"USERPROFILE":     home,
		"XDG_CONFIG_HOME": xdg,
	}
	// A plain os.Getwd-independent caller: LoadLocalConfigReadOnly needs the
	// cwd's own git root, so the state is pointed at the project root.
	plan := FormerNamePlan(env, root)
	got := map[string]string{}
	for _, action := range plan {
		got[action.Path] = action.Kind
	}
	wants := []struct {
		path string
		kind string
		to   string
	}{
		{filepath.Join(root, ".agents", "herdr-soho.conf"), FormerNameMove, filepath.Join(root, ".agents", "soho.conf")},
		{filepath.Join(xdg, "herdr-soho", "config"), FormerNameMove, filepath.Join(xdg, "soho", "config")},
		{filepath.Join(xdg, "herdr-soho"), FormerNameRemove, ""},
		{filepath.Join(root, ".herdr-soho"), FormerNameMove, filepath.Join(root, ".soho")},
	}
	for _, w := range wants {
		if got[w.path] != w.kind {
			t.Fatalf("action for %s = %q, want %q (plan = %+v)", w.path, got[w.path], w.kind, plan)
		}
		for _, action := range plan {
			if action.Path == w.path && action.To != w.to {
				t.Fatalf("action for %s has To = %q, want %q", w.path, action.To, w.to)
			}
		}
	}
	if len(plan) != len(wants) {
		t.Fatalf("plan = %+v, want %d actions", plan, len(wants))
	}
}

// TestFormerNamePlanEmptyWhenClean proves a project with no former names
// yields no action at all.
func TestFormerNamePlanEmptyWhenClean(t *testing.T) {
	root := t.TempDir()
	home := t.TempDir()
	xdg := filepath.Join(home, ".config")
	if err := os.MkdirAll(filepath.Join(xdg, "soho"), 0o755); err != nil {
		t.Fatal(err)
	}
	env := platform.Env{
		"HOME":            home,
		"USERPROFILE":     home,
		"XDG_CONFIG_HOME": xdg,
	}
	if plan := FormerNamePlan(env, root); len(plan) != 0 {
		t.Fatalf("clean project planned %+v, want none", plan)
	}
}
