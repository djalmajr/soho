package doctor

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/platform"
	skillassets "github.com/djalmajr/soho/skills"
)

// soh269DoctorRun runs a full DoctorCheck against a fixture home whose
// skill directory setup prepares, with the given build version, and
// returns the doctor output and the home skill directory.
func soh269DoctorRun(t *testing.T, build string, setup func(home string)) (string, string) {
	t.Helper()
	home := t.TempDir()
	if setup != nil {
		setup(home)
	}
	env := platform.Env{
		"HOME":            home,
		"USERPROFILE":     home,
		"SOHO_DIR":        filepath.Join(home, "state"),
		"PATH":            "",
		"HERDR_ENV":       "1",
		"SOHO_NOWRITE":    "1",
		"TMPDIR":          t.TempDir(),
		"XDG_CONFIG_HOME": t.TempDir(),
	}
	homeSkill := func(root string) bool {
		_, err := os.Stat(filepath.Join(root, "skills", "soho"))
		return err == nil
	}
	if !homeSkill(filepath.Join(home, ".agents")) && !homeSkill(filepath.Join(home, ".claude")) {
		// No home skill in either candidate: point the configured skill
		// at a materialized bundle so the later doctor checks that
		// resolve the skill do not die; the receipt still compares the
		// missing home dir.
		bundle, err := skillassets.Materialize(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		env["SOHO_SKILL_DIR"] = bundle
	}
	ctx := core.Config{Entries: map[string]core.ConfigEntry{}}
	old := BuildVersion
	BuildVersion = build
	t.Cleanup(func() { BuildVersion = old })
	var out strings.Builder
	DoctorCheck(&ctx, env, t.TempDir(), &out)
	return out.String(), filepath.Join(home, ".agents", "skills", "soho")
}

// soh269SkillCounts counts receipt lines and legacy home-skill lines for
// dir in doctor output: the receipt must be the only skill line for a
// home-sourced skill on a release build.
func soh269SkillCounts(out, dir string) (receipt, legacy int) {
	for _, line := range strings.Split(out, "\n") {
		if strings.Contains(line, "soho skill:") {
			receipt++
		}
		if strings.Contains(line, "skill: "+dir+" (home)") ||
			strings.Contains(line, "skill: "+dir+" differs") ||
			strings.Contains(line, "skill: cannot read "+dir) {
			legacy++
		}
	}
	return receipt, legacy
}

// soh269CopyBundleTo copies the embedded bundle into dir.
func soh269CopyBundleTo(t *testing.T, dir string) {
	t.Helper()
	bundle, err := skillassets.Materialize(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.CopyFS(dir, os.DirFS(bundle)); err != nil {
		t.Fatal(err)
	}
}

// soh269CopyBundle copies the embedded bundle into the home skill dir.
func soh269CopyBundle(t *testing.T, home string) string {
	t.Helper()
	bundle, err := skillassets.Materialize(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(home, ".agents", "skills", "soho")
	if err := os.CopyFS(dir, os.DirFS(bundle)); err != nil {
		t.Fatal(err)
	}
	return dir
}

// TestSoh269DoctorHomeSkillReceiptLines pins the SOH-269 receipt lines: a
// current home skill reports ok, a stale or missing one warns with the npx
// remedy for this binary's tag, and a dev build prints no receipt line.
func TestSoh269DoctorHomeSkillReceiptLines(t *testing.T) {
	const build = "v1.2.3"
	remedy := `update the home skill to this release: npx -y skills add "djalmajr/soho#v1.2.3" --global --skill soho -y`

	t.Run("current", func(t *testing.T) {
		out, dir := soh269DoctorRun(t, build, func(home string) {
			soh269CopyBundle(t, home)
		})
		want := "ok     soho skill: current (" + dir + ")\n"
		if !strings.Contains(out, want) {
			t.Fatalf("missing %q in:\n%s", want, out)
		}
		if strings.Contains(out, "warn   soho skill:") {
			t.Fatalf("current home skill warned:\n%s", out)
		}
		// Exactly one skill line: the receipt replaces the legacy ok line.
		if receipt, legacy := soh269SkillCounts(out, dir); receipt != 1 || legacy != 0 {
			t.Fatalf("skill lines receipt=%d legacy=%d, want 1/0:\n%s", receipt, legacy, out)
		}
	})

	t.Run("stale", func(t *testing.T) {
		out, dir := soh269DoctorRun(t, build, func(home string) {
			soh269CopyBundle(t, home)
			if err := os.WriteFile(filepath.Join(home, ".agents", "skills", "soho", "SKILL.md"), []byte("stale skill\n"), 0o644); err != nil {
				t.Fatal(err)
			}
		})
		want := "warn   soho skill: stale (" + dir + "); " + remedy + "\n"
		if !strings.Contains(out, want) {
			t.Fatalf("missing %q in:\n%s", want, out)
		}
		// Exactly one warning for the stale skill: no legacy ok line and
		// no legacy differs warning beside the receipt.
		if receipt, legacy := soh269SkillCounts(out, dir); receipt != 1 || legacy != 0 {
			t.Fatalf("skill lines receipt=%d legacy=%d, want 1/0:\n%s", receipt, legacy, out)
		}
		if n := strings.Count(out, "warn   soho skill:"); n != 1 {
			t.Fatalf("soho skill warnings = %d, want 1:\n%s", n, out)
		}
	})

	t.Run("missing", func(t *testing.T) {
		out, dir := soh269DoctorRun(t, build, nil)
		want := "warn   soho skill: missing (" + dir + "); " + remedy + "\n"
		if !strings.Contains(out, want) {
			t.Fatalf("missing %q in:\n%s", want, out)
		}
		if receipt, _ := soh269SkillCounts(out, dir); receipt != 1 {
			t.Fatalf("receipt lines = %d, want 1:\n%s", receipt, out)
		}
	})

	t.Run("symlinked current reports current", func(t *testing.T) {
		if runtime.GOOS == "windows" {
			t.Skip("symlinks on windows need privileges")
		}
		out, dir := soh269DoctorRun(t, build, func(home string) {
			bundle, err := skillassets.Materialize(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			parent := filepath.Join(home, ".agents", "skills")
			if err := os.MkdirAll(parent, 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(bundle, filepath.Join(parent, "soho")); err != nil {
				t.Skipf("symlink unavailable: %v", err)
			}
		})
		want := "ok     soho skill: current (" + dir + ")\n"
		if !strings.Contains(out, want) {
			t.Fatalf("missing %q in:\n%s", want, out)
		}
		if strings.Contains(out, "refused") {
			t.Fatalf("symlinked current skill was refused:\n%s", out)
		}
		if receipt, legacy := soh269SkillCounts(out, dir); receipt != 1 || legacy != 0 {
			t.Fatalf("skill lines receipt=%d legacy=%d, want 1/0:\n%s", receipt, legacy, out)
		}
	})

	t.Run("symlinked stale warns once with the remedy", func(t *testing.T) {
		if runtime.GOOS == "windows" {
			t.Skip("symlinks on windows need privileges")
		}
		out, dir := soh269DoctorRun(t, build, func(home string) {
			bundle, err := skillassets.Materialize(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(bundle, "SKILL.md"), []byte("stale skill\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			parent := filepath.Join(home, ".agents", "skills")
			if err := os.MkdirAll(parent, 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(bundle, filepath.Join(parent, "soho")); err != nil {
				t.Skipf("symlink unavailable: %v", err)
			}
		})
		want := "warn   soho skill: stale (" + dir + "); " + remedy + "\n"
		if !strings.Contains(out, want) {
			t.Fatalf("missing %q in:\n%s", want, out)
		}
		if strings.Contains(out, "refused") {
			t.Fatalf("symlinked stale skill was refused:\n%s", out)
		}
		if receipt, legacy := soh269SkillCounts(out, dir); receipt != 1 || legacy != 0 {
			t.Fatalf("skill lines receipt=%d legacy=%d, want 1/0:\n%s", receipt, legacy, out)
		}
	})

	t.Run("skill behind a symlinked ancestor reports current", func(t *testing.T) {
		if runtime.GOOS == "windows" {
			t.Skip("symlinks on windows need privileges")
		}
		out, dir := soh269DoctorRun(t, build, func(home string) {
			realAgents := filepath.Join(home, "real-agents")
			soh269CopyBundleTo(t, filepath.Join(realAgents, "skills", "soho"))
			if err := os.Symlink(realAgents, filepath.Join(home, ".agents")); err != nil {
				t.Skipf("symlink unavailable: %v", err)
			}
		})
		want := "ok     soho skill: current (" + dir + ")\n"
		if !strings.Contains(out, want) {
			t.Fatalf("missing %q in:\n%s", want, out)
		}
		if strings.Contains(out, "refused") {
			t.Fatalf("ancestor-symlinked current skill was refused:\n%s", out)
		}
		if receipt, legacy := soh269SkillCounts(out, dir); receipt != 1 || legacy != 0 {
			t.Fatalf("skill lines receipt=%d legacy=%d, want 1/0:\n%s", receipt, legacy, out)
		}
	})

	t.Run("claude-only current reports current", func(t *testing.T) {
		out, dir := soh269DoctorRun(t, build, func(home string) {
			soh269CopyBundleTo(t, filepath.Join(home, ".claude", "skills", "soho"))
		})
		home := filepath.Dir(filepath.Dir(filepath.Dir(dir)))
		claudeDir := filepath.Join(home, ".claude", "skills", "soho")
		want := "ok     soho skill: current (" + claudeDir + ")\n"
		if !strings.Contains(out, want) {
			t.Fatalf("missing %q in:\n%s", want, out)
		}
		if strings.Contains(out, "soho skill: missing") {
			t.Fatalf("claude-only skill reported missing at .agents:\n%s", out)
		}
		if receipt, legacy := soh269SkillCounts(out, claudeDir); receipt != 1 || legacy != 0 {
			t.Fatalf("skill lines receipt=%d legacy=%d, want 1/0:\n%s", receipt, legacy, out)
		}
	})

	t.Run("claude-only stale warns once for the claude dir", func(t *testing.T) {
		out, dir := soh269DoctorRun(t, build, func(home string) {
			claudeDir := filepath.Join(home, ".claude", "skills", "soho")
			soh269CopyBundleTo(t, claudeDir)
			if err := os.WriteFile(filepath.Join(claudeDir, "SKILL.md"), []byte("stale skill\n"), 0o644); err != nil {
				t.Fatal(err)
			}
		})
		home := filepath.Dir(filepath.Dir(filepath.Dir(dir)))
		claudeDir := filepath.Join(home, ".claude", "skills", "soho")
		want := "warn   soho skill: stale (" + claudeDir + "); " + remedy + "\n"
		if !strings.Contains(out, want) {
			t.Fatalf("missing %q in:\n%s", want, out)
		}
		if strings.Contains(out, "soho skill: missing") {
			t.Fatalf("claude-only stale skill reported missing at .agents:\n%s", out)
		}
		if receipt, legacy := soh269SkillCounts(out, claudeDir); receipt != 1 || legacy != 0 {
			t.Fatalf("skill lines receipt=%d legacy=%d, want 1/0:\n%s", receipt, legacy, out)
		}
	})

	t.Run("non-directory home skill warns stale with the remedy", func(t *testing.T) {
		home := t.TempDir()
		dir := filepath.Join(home, ".agents", "skills", "soho")
		if err := os.MkdirAll(filepath.Dir(dir), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(dir, []byte("not a directory\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		bundle, err := skillassets.Materialize(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		env := platform.Env{
			"HOME":            home,
			"USERPROFILE":     home,
			"SOHO_SKILL_DIR":  bundle,
			"SOHO_DIR":        filepath.Join(home, "state"),
			"PATH":            "",
			"XDG_CONFIG_HOME": t.TempDir(),
			"TMPDIR":          t.TempDir(),
		}
		old := BuildVersion
		BuildVersion = build
		t.Cleanup(func() { BuildVersion = old })
		var out strings.Builder
		s := &Say{Out: &out}
		doctorSohoSkill(env, s)
		want := "warn   soho skill: stale (" + dir + "); " + remedy + "\n"
		if !strings.Contains(out.String(), want) {
			t.Fatalf("missing %q in:\n%s", want, out.String())
		}
		if strings.Contains(out.String(), "refused") {
			t.Fatalf("non-directory home skill was refused:\n%s", out.String())
		}
		if s.Warn != 1 {
			t.Fatalf("warnings = %d, want exactly 1:\n%s", s.Warn, out.String())
		}
	})

	t.Run("dev build prints no receipt", func(t *testing.T) {
		out, _ := soh269DoctorRun(t, "dev", func(home string) {
			soh269CopyBundle(t, home)
			if err := os.WriteFile(filepath.Join(home, ".agents", "skills", "soho", "SKILL.md"), []byte("stale skill\n"), 0o644); err != nil {
				t.Fatal(err)
			}
		})
		if strings.Contains(out, "soho skill:") {
			t.Fatalf("dev build printed a soho skill receipt:\n%s", out)
		}
	})
}

// TestSoh269DoctorWritesNothingInHomeSkillDir pins E3: the doctor's home
// skill check is read-only, so no file in the home skill directory changes
// (name set and mtimes) across a doctor run.
func TestSoh269DoctorWritesNothingInHomeSkillDir(t *testing.T) {
	home := t.TempDir()
	dir := soh269CopyBundle(t, home)
	if err := os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte("stale skill\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	fixed := time.Unix(946684800, 0)
	snapshot := func() map[string]int64 {
		t.Helper()
		got := map[string]int64{}
		err := filepath.WalkDir(dir, func(path string, entry os.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if entry.IsDir() {
				return nil
			}
			info, err := entry.Info()
			if err != nil {
				return err
			}
			rel, err := filepath.Rel(dir, path)
			if err != nil {
				return err
			}
			got[rel] = info.ModTime().UnixNano()
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	if err := filepath.WalkDir(dir, func(path string, entry os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !entry.IsDir() {
			return os.Chtimes(path, fixed, fixed)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	before := snapshot()

	env := platform.Env{
		"HOME":            home,
		"USERPROFILE":     home,
		"SOHO_DIR":        filepath.Join(home, "state"),
		"PATH":            "",
		"HERDR_ENV":       "1",
		"SOHO_NOWRITE":    "1",
		"TMPDIR":          t.TempDir(),
		"XDG_CONFIG_HOME": t.TempDir(),
	}
	ctx := core.Config{Entries: map[string]core.ConfigEntry{}}
	old := BuildVersion
	BuildVersion = "v1.2.3"
	t.Cleanup(func() { BuildVersion = old })
	var out strings.Builder
	DoctorCheck(&ctx, env, t.TempDir(), &out)
	if !strings.Contains(out.String(), "soho skill: stale ("+dir+")") {
		t.Fatalf("doctor did not run the home skill check:\n%s", out.String())
	}

	after := snapshot()
	if len(after) != len(before) {
		t.Fatalf("home skill file count changed: before %d, after %d (%v -> %v)", len(before), len(after), before, after)
	}
	for rel, mtime := range before {
		if after[rel] != mtime {
			t.Fatalf("home skill file %s mtime changed: %d -> %d", rel, mtime, after[rel])
		}
	}
}
