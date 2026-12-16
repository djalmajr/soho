package update

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/platform"
	skillassets "github.com/djalmajr/soho/skills"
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

// soh269LinkedHome installs a symlinked home skill directory pointing at
// a materialized bundle (corrupted when stale) and returns the home env,
// the symlinked directory and the bundle target.
func soh269LinkedHome(t *testing.T, stale bool) (platform.Env, string, string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("symlinks on windows need privileges")
	}
	home := t.TempDir()
	env := testUpdateEnv(t, home)
	bundle, err := skillassets.Materialize(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if stale {
		if err := os.WriteFile(filepath.Join(bundle, "SKILL.md"), []byte("stale skill\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	parent := filepath.Join(home, ".agents", "skills")
	if err := os.MkdirAll(parent, 0o755); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(parent, "soho")
	if err := os.Symlink(bundle, dir); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	return env, dir, bundle
}

// TestSoh269CompareHomeSkillFollowsSymlinks pins the read-only comparison:
// a symlinked home skill (or a symlinked ancestor) is classified by
// content — current or stale — never refused, and a non-directory home
// skill path is stale, not refused.
func TestSoh269CompareHomeSkillFollowsSymlinks(t *testing.T) {
	const release = "v0.3.1-rc.19"

	t.Run("current symlinked skill", func(t *testing.T) {
		env, dir, _ := soh269LinkedHome(t, false)
		got := CompareHomeSkill(env, release)
		if got.State != HomeSkillStateCurrent {
			t.Fatalf("state = %s (reason: %s), want current", got.State, got.Reason)
		}
		if got.Dir != dir {
			t.Fatalf("dir = %s, want %s", got.Dir, dir)
		}
	})

	t.Run("stale symlinked skill", func(t *testing.T) {
		env, dir, _ := soh269LinkedHome(t, true)
		got := CompareHomeSkill(env, release)
		if got.State != HomeSkillStateStale {
			t.Fatalf("state = %s (reason: %s), want stale", got.State, got.Reason)
		}
		if got.Dir != dir {
			t.Fatalf("dir = %s, want %s", got.Dir, dir)
		}
	})

	t.Run("current skill behind a symlinked ancestor", func(t *testing.T) {
		if runtime.GOOS == "windows" {
			t.Skip("symlinks on windows need privileges")
		}
		home := t.TempDir()
		env := testUpdateEnv(t, home)
		realAgents := filepath.Join(t.TempDir(), "real-agents")
		copyBundle(t, filepath.Join(realAgents, "skills", "soho"))
		if err := os.Symlink(realAgents, filepath.Join(home, ".agents")); err != nil {
			t.Skipf("symlink unavailable: %v", err)
		}
		got := CompareHomeSkill(env, release)
		wantDir := filepath.Join(home, ".agents", "skills", "soho")
		if got.State != HomeSkillStateCurrent {
			t.Fatalf("state = %s (reason: %s), want current", got.State, got.Reason)
		}
		if got.Dir != wantDir {
			t.Fatalf("dir = %s, want %s", got.Dir, wantDir)
		}
	})

	t.Run("non-directory home skill path is stale", func(t *testing.T) {
		home := t.TempDir()
		env := testUpdateEnv(t, home)
		dir := filepath.Join(home, ".agents", "skills", "soho")
		if err := os.MkdirAll(filepath.Dir(dir), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(dir, []byte("not a directory\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		got := CompareHomeSkill(env, release)
		if got.State != HomeSkillStateStale {
			t.Fatalf("state = %s (reason: %s), want stale", got.State, got.Reason)
		}
		if got.Dir != dir {
			t.Fatalf("dir = %s, want %s", got.Dir, dir)
		}
	})
}

// TestSoh269RefreshHomeSkillStillRefusesSymlink pins the split: the same
// symlinked current skill the read-only comparison reports current is
// refused by the write path without touching the bundle behind the link.
func TestSoh269RefreshHomeSkillStillRefusesSymlink(t *testing.T) {
	env, _, bundle := soh269LinkedHome(t, false)
	got := CompareHomeSkill(env, "v0.3.1-rc.19")
	if got.State != HomeSkillStateCurrent {
		t.Fatalf("compare state = %s, want current", got.State)
	}
	data, err := os.ReadFile(filepath.Join(bundle, "SKILL.md"))
	if err != nil {
		t.Fatal(err)
	}
	res := RefreshHomeSkill(env, "v0.3.1-rc.19")
	if res.State != RefreshStateRefused {
		t.Fatalf("refresh state = %s, want refused", res.State)
	}
	if !strings.Contains(res.Reason, "symlink") {
		t.Fatalf("reason = %q, want a symlink reason", res.Reason)
	}
	now, err := os.ReadFile(filepath.Join(bundle, "SKILL.md"))
	if err != nil {
		t.Fatal(err)
	}
	if string(now) != string(data) {
		t.Fatalf("the skill bundle behind the symlink was modified")
	}
}

// TestSoh269CompareHomeSkillClaudeCandidate pins the receipt subject: a
// skill held only under .claude is compared there, not reported missing
// at .agents.
func TestSoh269CompareHomeSkillClaudeCandidate(t *testing.T) {
	const release = "v0.3.1-rc.19"

	setup := func(t *testing.T, stale bool) (platform.Env, string) {
		t.Helper()
		home := t.TempDir()
		env := testUpdateEnv(t, home)
		dir := filepath.Join(home, ".claude", "skills", "soho")
		if stale {
			staleSkillDir(t, dir)
		} else {
			copyBundle(t, dir)
		}
		return env, dir
	}

	t.Run("claude-only current", func(t *testing.T) {
		env, dir := setup(t, false)
		got := CompareHomeSkill(env, release)
		if got.State != HomeSkillStateCurrent {
			t.Fatalf("state = %s (reason: %s), want current", got.State, got.Reason)
		}
		if got.Dir != dir {
			t.Fatalf("dir = %s, want %s", got.Dir, dir)
		}
	})

	t.Run("claude-only stale", func(t *testing.T) {
		env, dir := setup(t, true)
		got := CompareHomeSkill(env, release)
		if got.State != HomeSkillStateStale {
			t.Fatalf("state = %s (reason: %s), want stale", got.State, got.Reason)
		}
		if got.Dir != dir {
			t.Fatalf("dir = %s, want %s", got.Dir, dir)
		}
	})
}

// TestSoh269CompareHomeSkillCompetingCandidates pins the receipt's pick when
// both home candidates exist: it is the directory skill resolution picks
// (.agents before .claude, and only a directory holding SKILL.md and roles),
// so the receipt never reports on a skill the binary does not load.
func TestSoh269CompareHomeSkillCompetingCandidates(t *testing.T) {
	const release = "v0.3.1-rc.19"

	cases := []struct {
		name       string
		agents     string // "current", "stale" or "mark-only" (SKILL.md without roles)
		claude     string
		wantState  string
		wantClaude bool
	}{
		{"agents current over claude stale", "current", "stale", HomeSkillStateCurrent, false},
		{"agents stale over claude current", "stale", "current", HomeSkillStateStale, false},
		{"agents without roles falls to claude", "mark-only", "current", HomeSkillStateCurrent, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			home := t.TempDir()
			env := testUpdateEnv(t, home)
			agents := filepath.Join(home, ".agents", "skills", "soho")
			claude := filepath.Join(home, ".claude", "skills", "soho")
			for dir, kind := range map[string]string{agents: tc.agents, claude: tc.claude} {
				switch kind {
				case "current":
					copyBundle(t, dir)
				case "stale":
					staleSkillDir(t, dir)
				case "mark-only":
					if err := os.MkdirAll(dir, 0o755); err != nil {
						t.Fatal(err)
					}
					if err := os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte("x\n"), 0o644); err != nil {
						t.Fatal(err)
					}
				}
			}
			want := agents
			if tc.wantClaude {
				want = claude
			}
			if got, _ := platform.SkillDirSourceOrEmpty(env); got != want {
				t.Fatalf("skill resolution picked %s, want %s (fixture drifted from the resolver)", got, want)
			}
			got := CompareHomeSkill(env, release)
			if got.State != tc.wantState || got.Dir != want {
				t.Fatalf("receipt = %s on %s (reason: %s), want %s on %s", got.State, got.Dir, got.Reason, tc.wantState, want)
			}
		})
	}
}
