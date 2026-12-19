package setup

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/setuptext"
)

// soh813Worktree builds a git repository with one commit and a linked
// worktree beside it, with a hermetic env: fixture home and state, the fake
// herdr and the system git on PATH (isolatedHerdrEnv). It returns the env,
// the canonical main checkout root and the canonical worktree root.
func soh813Worktree(t *testing.T) (platform.Env, string, string) {
	t.Helper()
	git, err := exec.LookPath("git")
	if err != nil {
		t.Skip("git is required for the SOH-813 worktree tests")
	}
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	repo := filepath.Join(root, "repo")
	if err := os.MkdirAll(repo, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "tracked"), []byte("x\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	soh813Git(t, repo, "init", "-q")
	soh813Git(t, repo, "config", "user.email", "test@example.invalid")
	soh813Git(t, repo, "config", "user.name", "Test")
	soh813Git(t, repo, "add", "tracked")
	soh813Git(t, repo, "commit", "-qm", "initial")
	wt := filepath.Join(root, "wt")
	soh813Git(t, repo, "worktree", "add", "-q", "-b", "soh813-wt", wt)
	env := isolatedHerdrEnv(t, git)
	env["HOME"] = filepath.Join(root, "home")
	env["XDG_CONFIG_HOME"] = filepath.Join(env["HOME"], ".config")
	env["SOHO_DIR"] = ".soho"
	env["SOHO_SKILL_DIR"] = filepath.Join("..", "..", "skills", "soho")
	delete(env, "HERDR_WORKSPACE_ID")
	delete(env, "HERDR_ENV")
	return env, repo, wt
}

func soh813Git(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %s: %v: %s", strings.Join(args, " "), err, out)
	}
}

func soh813HasLine(lines []string, want string) bool {
	for _, line := range lines {
		if line == want {
			return true
		}
	}
	return false
}

// TestSoh813MigrateLinkedWorktree is F2.1 and E2: the migration run from a
// linked worktree moves the legacy project config into the main checkout's
// file — the one ProjectConfigPath resolves and the project layer reads —
// and the ignore rule extends the .gitignore of the root that holds that
// file. The dry run projects the same destination and writes nothing.
func TestSoh813MigrateLinkedWorktree(t *testing.T) {
	env, repo, wt := soh813Worktree(t)
	mainConf := filepath.Join(repo, ".agents", "soho.conf")
	wtConf := filepath.Join(wt, ".agents", "soho.conf")
	legacy := filepath.Join(wt, ".agents", "herdr-soho.conf")
	mustWriteFile(t, legacy, "max_workers=11\n")
	mustWriteFile(t, filepath.Join(repo, ".gitignore"), "/.agents/herdr-soho.conf\n")
	ctx := core.LoadConfig(env, wt)

	// The dry run projects the move into the main checkout's file and
	// creates nothing.
	dry := migrateNames(&ctx, env, wt, true)
	if !soh813HasLine(dry, "migrate: would move "+legacy+" to "+mainConf) {
		t.Fatalf("dry steps = %q, want the move to %s", dry, mainConf)
	}
	if _, err := os.Lstat(mainConf); !os.IsNotExist(err) {
		t.Fatalf("the dry run created %s: %v", mainConf, err)
	}

	steps := migrateNames(&ctx, env, wt, false)
	if !soh813HasLine(steps, "migrate: moved "+legacy+" to "+mainConf) {
		t.Fatalf("steps = %q, want the move to %s", steps, mainConf)
	}
	data, err := os.ReadFile(mainConf)
	if err != nil || string(data) != "max_workers=11\n" {
		t.Fatalf("main checkout file = %q err=%v, want the migrated content", data, err)
	}
	if _, err := os.Lstat(wtConf); !os.IsNotExist(err) {
		t.Fatalf("the migration created the worktree's own file: %v", err)
	}
	if _, err := os.Lstat(legacy); !os.IsNotExist(err) {
		t.Fatalf("the legacy file is still in place: %v", err)
	}
	// The ignore rule lands in the main checkout's .gitignore — the root
	// that holds the migrated file — not the worktree's.
	gitignore, err := os.ReadFile(filepath.Join(repo, ".gitignore"))
	if err != nil || !strings.Contains(string(gitignore), ".agents/soho.conf") {
		t.Fatalf("main .gitignore = %q err=%v, want the soho.conf rule added; steps = %q", gitignore, err, steps)
	}
	if _, err := os.Lstat(filepath.Join(wt, ".gitignore")); !os.IsNotExist(err) {
		t.Fatalf("the migration wrote the worktree's .gitignore: %v", err)
	}
}

// TestSoh813SetupRefusesConfigSymlinkIntoSkill is E1 on the setup guard: the
// project config's resolved write target is a symlink into the skill, so
// setup refuses before anything is written, even though the checkout root
// itself stays outside the skill.
func TestSoh813SetupRefusesConfigSymlinkIntoSkill(t *testing.T) {
	env, repo, wt := soh813Worktree(t)
	skill := filepath.Join(filepath.Dir(repo), "skill")
	if err := os.MkdirAll(skill, 0o700); err != nil {
		t.Fatal(err)
	}
	skillConf := filepath.Join(skill, "soho.conf")
	mustWriteFile(t, skillConf, "lane.review.kind=claude\n")
	mainConf := filepath.Join(repo, ".agents", "soho.conf")
	if err := os.MkdirAll(filepath.Dir(mainConf), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(skillConf, mainConf); err != nil {
		t.Skipf("symlink not supported here: %v", err)
	}
	env["SOHO_SKILL_DIR"] = skill
	ctx := core.LoadConfig(env, wt)
	code, _, msg := runSetupWrite(nil, &ctx, env, wt)
	if code != 2 || !strings.Contains(msg, "inside the soho skill") {
		t.Fatalf("setup code=%d msg=%q, want the skill refusal (exit 2)", code, msg)
	}
	data, err := os.ReadFile(skillConf)
	if err != nil || string(data) != "lane.review.kind=claude\n" {
		t.Fatalf("skill file = %q err=%v, want the refused setup untouched", data, err)
	}
	for _, name := range []string{"AGENTS.md", "CLAUDE.md", "CLAUDE.local.md"} {
		if _, err := os.Lstat(filepath.Join(wt, name)); !os.IsNotExist(err) {
			t.Fatalf("the refused setup wrote the worktree's %s: %v", name, err)
		}
	}
}

// TestSoh813ImplicitLocalAsksConfigHoldingRoot is the E2 implicit-local
// site: in a linked worktree the local-vs-canonical decision reads the root
// that holds the project config file (the main checkout) — a soho file
// tracked only there already pins the canonical mode, while the worktree's
// own index tracks no soho file. The canonical block still lands in the
// worktree's own AGENTS.md: the checkout being set up owns its instruction
// file.
func TestSoh813ImplicitLocalAsksConfigHoldingRoot(t *testing.T) {
	env, repo, wt := soh813Worktree(t)
	// The role file lands in the main checkout after the worktree branch
	// was created: the worktree's index keeps tracking no soho file.
	mustWriteFile(t, filepath.Join(repo, ".agents", "soho-roles", "main.md"), "main role\n")
	soh813Git(t, repo, "add", ".agents/soho-roles/main.md")
	soh813Git(t, repo, "-c", "user.name=Test", "-c", "user.email=test@example.invalid", "commit", "-qm", "role")
	ctx := core.LoadConfig(env, wt)
	code, out, msg := runSetupWrite([]string{"--no-hooks"}, &ctx, env, wt)
	if code != 0 {
		t.Fatalf("setup: code=%d msg=%q", code, msg)
	}
	if strings.Contains(out, implicitLocalNotice) || strings.Contains(msg, implicitLocalNotice) {
		t.Fatalf("setup chose the local setup although the config-holding root tracks a soho file: out=%q msg=%q", out, msg)
	}
	agents, err := os.ReadFile(filepath.Join(wt, "AGENTS.md"))
	if err != nil || !strings.Contains(string(agents), setuptext.SetupStart) {
		t.Fatalf("worktree AGENTS.md = %q err=%v, want the canonical block there", agents, err)
	}
	if _, err := os.Lstat(filepath.Join(wt, localInstructionFile)); !os.IsNotExist(err) {
		t.Fatalf("the canonical setup wrote the local instruction file: %v", err)
	}
}
