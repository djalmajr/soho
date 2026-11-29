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

// testUpdateEnv is the Home/USERPROFILE fixture for the refresh tests.
func testUpdateEnv(t *testing.T, home string) platform.Env {
	t.Helper()
	return platform.Env{
		"HOME":            home,
		"USERPROFILE":     home,
		"XDG_CONFIG_HOME": t.TempDir(),
		"TMPDIR":          t.TempDir(),
		"PATH":            t.TempDir(),
	}
}

// copyBundle copies the embedded bundle into dir.
func copyBundle(t *testing.T, dir string) {
	t.Helper()
	bundle, err := skillassets.Materialize(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	err = filepath.WalkDir(bundle, func(path string, entry os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			return nil
		}
		rel, err := filepath.Rel(bundle, path)
		if err != nil {
			return err
		}
		dst := filepath.Join(dir, rel)
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			return err
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		return os.WriteFile(dst, data, 0o644)
	})
	if err != nil {
		t.Fatal(err)
	}
}

// staleSkillDir copies the embedded bundle into dir, then corrupts one file.
func staleSkillDir(t *testing.T, dir string) {
	t.Helper()
	copyBundle(t, dir)
	if err := os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte("stale skill\n"), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestRefreshHomeSkillRewritesAStaleSkill(t *testing.T) {
	home := t.TempDir()
	env := testUpdateEnv(t, home)
	dir := filepath.Join(home, ".agents", "skills", "soho")
	staleSkillDir(t, dir)
	extra := filepath.Join(dir, "user-addition")
	if err := os.WriteFile(extra, []byte("keep"), 0o644); err != nil {
		t.Fatal(err)
	}

	res := RefreshHomeSkill(env, "v0.3.1-rc.19")
	if res.State != RefreshStateRefreshed {
		t.Fatalf("state = %s (reason: %s), want refreshed", res.State, res.Reason)
	}
	if same, err := skillassets.MatchesEmbedded(dir); err != nil || !same {
		t.Fatalf("written skill does not verify: %t, %v", same, err)
	}
	if data, err := os.ReadFile(extra); err != nil || string(data) != "keep" {
		t.Fatalf("extra file = %q, %v; want preserved", data, err)
	}
	if res.Files == 0 {
		t.Fatalf("files rewritten = 0, want > 0")
	}
}

func TestRefreshHomeSkillIsVerifiedWhenAlreadyCurrent(t *testing.T) {
	home := t.TempDir()
	env := testUpdateEnv(t, home)
	dir := filepath.Join(home, ".agents", "skills", "soho")
	copyBundle(t, dir)

	res := RefreshHomeSkill(env, "v0.3.1-rc.19")
	if res.State != RefreshStateVerified {
		t.Fatalf("state = %s, want verified", res.State)
	}
	if res.Files != 0 {
		t.Fatalf("files rewritten = %d, want 0", res.Files)
	}
}

func TestRefreshHomeSkillMissing(t *testing.T) {
	home := t.TempDir()
	env := testUpdateEnv(t, home)
	res := RefreshHomeSkill(env, "v0.3.1-rc.19")
	if res.State != RefreshStateMissing {
		t.Fatalf("state = %s, want missing", res.State)
	}
	if res.Dir != filepath.Join(home, ".agents", "skills", "soho") {
		t.Fatalf("dir = %s", res.Dir)
	}
}

func TestRefreshHomeSkillDevBuildSkips(t *testing.T) {
	home := t.TempDir()
	env := testUpdateEnv(t, home)
	dir := filepath.Join(home, ".agents", "skills", "soho")
	staleSkillDir(t, dir)

	for _, version := range []string{"dev", "", "garbage"} {
		res := RefreshHomeSkill(env, version)
		if res.State != RefreshStateSkipped {
			t.Fatalf("version %q: state = %s, want skipped", version, res.State)
		}
	}
	data, err := os.ReadFile(filepath.Join(dir, "SKILL.md"))
	if err != nil || string(data) != "stale skill\n" {
		t.Fatalf("SKILL.md = %q, %v; want untouched", data, err)
	}
}

func TestRefreshHomeSkillRefusesASymlinkedSkillDir(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlinks on windows need privileges")
	}
	home := t.TempDir()
	env := testUpdateEnv(t, home)
	bundle, err := skillassets.Materialize(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	parent := filepath.Join(home, ".agents", "skills")
	if err := os.MkdirAll(parent, 0o755); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(parent, "soho")
	if err := os.Symlink(bundle, dir); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	data, _ := os.ReadFile(filepath.Join(bundle, "SKILL.md"))
	res := RefreshHomeSkill(env, "v0.3.1-rc.19")
	if res.State != RefreshStateRefused {
		t.Fatalf("state = %s, want refused", res.State)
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

func TestRefreshHomeSkillRefusesANonDirectorySkillDir(t *testing.T) {
	home := t.TempDir()
	env := testUpdateEnv(t, home)
	dir := filepath.Join(home, ".agents", "skills", "soho")
	if err := os.MkdirAll(filepath.Dir(dir), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dir, []byte("not a directory\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	res := RefreshHomeSkill(env, "v0.3.1-rc.19")
	if res.State != RefreshStateRefused {
		t.Fatalf("state = %s, want refused", res.State)
	}
	data, _ := os.ReadFile(dir)
	if string(data) != "not a directory\n" {
		t.Fatalf("skill path = %q, want untouched", data)
	}
}

func TestRefreshHomeSkillRefusesASymlinkedParent(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlinks on windows need privileges")
	}
	home := t.TempDir()
	env := testUpdateEnv(t, home)
	bundle, err := skillassets.Materialize(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	skillsParent := filepath.Join(home, ".agents", "skills")
	if err := os.MkdirAll(filepath.Dir(skillsParent), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(bundle, skillsParent); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	dir := filepath.Join(skillsParent, "soho")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Skipf("cannot create fixture: %v", err)
	}
	res := RefreshHomeSkill(env, "v0.3.1-rc.19")
	if res.State != RefreshStateRefused {
		t.Fatalf("state = %s, want refused", res.State)
	}
	if !strings.Contains(res.Reason, "symlink") {
		t.Fatalf("reason = %q, want a symlink reason", res.Reason)
	}
}

func TestRefreshHomeSkillRefusesASymlinkedBundledFile(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlinks on windows need privileges")
	}
	home := t.TempDir()
	env := testUpdateEnv(t, home)
	dir := filepath.Join(home, ".agents", "skills", "soho")
	staleSkillDir(t, dir)
	victim := filepath.Join(home, "victim.md")
	if err := os.WriteFile(victim, []byte("victim"), 0o644); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "SKILL.md")
	if err := os.Remove(link); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(victim, link); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	res := RefreshHomeSkill(env, "v0.3.1-rc.19")
	if res.State != RefreshStateRefused {
		t.Fatalf("state = %s, want refused", res.State)
	}
	// The victim is untouched.
	data, _ := os.ReadFile(victim)
	if string(data) != "victim" {
		t.Fatalf("victim = %q, want untouched", data)
	}
}

func TestRefreshHomeSkillExtraFilesSurvive(t *testing.T) {
	home := t.TempDir()
	env := testUpdateEnv(t, home)
	dir := filepath.Join(home, ".agents", "skills", "soho")
	staleSkillDir(t, dir)
	deepest := filepath.Join(dir, "roles", "user-addition.md")
	if err := os.WriteFile(deepest, []byte("keep"), 0o644); err != nil {
		t.Fatal(err)
	}
	res := RefreshHomeSkill(env, "v0.3.1-rc.19")
	if res.State != RefreshStateRefreshed {
		t.Fatalf("state = %s (reason: %s), want refreshed", res.State, res.Reason)
	}
	data, err := os.ReadFile(deepest)
	if err != nil || string(data) != "keep" {
		t.Fatalf("extra file = %q, %v; want preserved", data, err)
	}
}

func TestRefreshHomeSkillDevBuildMissingSkips(t *testing.T) {
	// The dev-build check runs before the missing branch, so a dev build with no
	// home skill reports skipped — never missing, never an npx line for a tag
	// that does not exist.
	home := t.TempDir()
	env := testUpdateEnv(t, home)
	for _, version := range []string{"dev", "", "garbage"} {
		res := RefreshHomeSkill(env, version)
		if res.State != RefreshStateSkipped {
			t.Fatalf("version %q: state = %s, want skipped", version, res.State)
		}
		if res.Reason == "" {
			t.Fatalf("version %q: reason is empty", version)
		}
	}
}
