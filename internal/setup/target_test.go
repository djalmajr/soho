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

// TestFormerNameLeftoversNamesTheMigrationsONames proves the refusal
// detector names the same former-name artifacts setup would move: a former
// project config, a former user config directory and a former state dir.
func TestFormerNameLeftoversNamesTheMigrationNames(t *testing.T) {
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
	former := FormerNameLeftovers(env, root)
	wantProject := filepath.Join(root, ".agents", "herdr-soho.conf")
	wantUser := filepath.Join(xdg, "herdr-soho")
	wantState := filepath.Join(root, ".herdr-soho")
	found := map[string]bool{}
	for _, f := range former {
		found[f] = true
	}
	if !found[wantProject] {
		t.Fatalf("former project conf not named (for} := %v)", former)
	}
	if !found[wantUser] {
		t.Fatalf("former user config dir not named (for := %v)", former)
	}
	if !found[wantState] {
		t.Fatalf("former state dir not named (for := %v)", former)
	}
	if len(former) != 3 {
		t.Fatalf("former names = %v, want 3 entries", former)
	}
}

// TestFormerNameLeftoversEmptyWhenClean proves a project with no former
// names yields an empty list.
func TestFormerNameLeftoversEmptyWhenClean(t *testing.T) {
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
	if former := FormerNameLeftovers(env, root); len(former) != 0 {
		t.Fatalf("clean project named %v, want none", former)
	}
}
