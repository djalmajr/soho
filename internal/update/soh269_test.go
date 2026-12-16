package update

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// TestSoh269CompareHomeSkillStates pins the read-only comparison split out
// of RefreshHomeSkill: current, stale and missing home skills, and the dev
// build skip that is decided before any state is read from disk.
func TestSoh269CompareHomeSkillStates(t *testing.T) {
	const release = "v0.3.1-rc.19"

	t.Run("current", func(t *testing.T) {
		home := t.TempDir()
		env := testUpdateEnv(t, home)
		dir := filepath.Join(home, ".agents", "skills", "soho")
		copyBundle(t, dir)
		got := CompareHomeSkill(env, release)
		if got.State != HomeSkillStateCurrent {
			t.Fatalf("state = %s (reason: %s), want current", got.State, got.Reason)
		}
		if got.Dir != dir {
			t.Fatalf("dir = %s, want %s", got.Dir, dir)
		}
	})

	t.Run("stale", func(t *testing.T) {
		home := t.TempDir()
		env := testUpdateEnv(t, home)
		dir := filepath.Join(home, ".agents", "skills", "soho")
		staleSkillDir(t, dir)
		got := CompareHomeSkill(env, release)
		if got.State != HomeSkillStateStale {
			t.Fatalf("state = %s (reason: %s), want stale", got.State, got.Reason)
		}
		if got.Dir != dir {
			t.Fatalf("dir = %s, want %s", got.Dir, dir)
		}
		// The comparison is read-only: the stale file is untouched.
		data, err := os.ReadFile(filepath.Join(dir, "SKILL.md"))
		if err != nil || string(data) != "stale skill\n" {
			t.Fatalf("SKILL.md = %q, %v; want the stale fixture untouched", data, err)
		}
	})

	t.Run("missing", func(t *testing.T) {
		home := t.TempDir()
		env := testUpdateEnv(t, home)
		got := CompareHomeSkill(env, release)
		if got.State != HomeSkillStateMissing {
			t.Fatalf("state = %s (reason: %s), want missing", got.State, got.Reason)
		}
		wantDir := filepath.Join(home, ".agents", "skills", "soho")
		if got.Dir != wantDir {
			t.Fatalf("dir = %s, want %s", got.Dir, wantDir)
		}
	})

	t.Run("skipped dev build", func(t *testing.T) {
		home := t.TempDir()
		env := testUpdateEnv(t, home)
		dir := filepath.Join(home, ".agents", "skills", "soho")
		staleSkillDir(t, dir)
		for _, version := range []string{"dev", "", "garbage"} {
			got := CompareHomeSkill(env, version)
			if got.State != HomeSkillStateSkipped {
				t.Fatalf("version %q: state = %s, want skipped", version, got.State)
			}
			if got.Reason == "" {
				t.Fatalf("version %q: reason is empty", version)
			}
		}
		data, err := os.ReadFile(filepath.Join(dir, "SKILL.md"))
		if err != nil || string(data) != "stale skill\n" {
			t.Fatalf("SKILL.md = %q, %v; want untouched", data, err)
		}
	})
}

// TestSoh269CompareHomeSkillRefusedSymlink pins the refused branch the
// split comparison must preserve for RefreshHomeSkill: a symlinked home
// skill directory is refused, never followed.
func TestSoh269CompareHomeSkillRefusedSymlink(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlinks on windows need privileges")
	}
	home := t.TempDir()
	env := testUpdateEnv(t, home)
	parent := filepath.Join(home, ".agents", "skills")
	if err := os.MkdirAll(parent, 0o755); err != nil {
		t.Fatal(err)
	}
	target := t.TempDir()
	if err := os.Symlink(target, filepath.Join(parent, "soho")); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	got := CompareHomeSkill(env, "v0.3.1-rc.19")
	if got.State != HomeSkillStateRefused {
		t.Fatalf("state = %s, want refused", got.State)
	}
	if !strings.Contains(got.Reason, "symlink") {
		t.Fatalf("reason = %q, want a symlink reason", got.Reason)
	}
}
