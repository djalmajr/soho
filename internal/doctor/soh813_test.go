package doctor

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/setuptext"
)

// soh813Env builds a hermetic env for the SOH-813 doctor tests: HOME,
// XDG_CONFIG_HOME and SOHO_DIR point at the fixture, SOHO_SKILL_DIR at a
// fixture directory, and PATH holds only a link to the system git, so the
// root and ignore probes resolve git and nothing else.
func soh813Env(t *testing.T, root string) platform.Env {
	t.Helper()
	git, err := exec.LookPath("git")
	if err != nil {
		t.Skip("git is required for the SOH-813 doctor tests")
	}
	bin := filepath.Join(root, "bin")
	if err := os.MkdirAll(bin, 0o700); err != nil {
		t.Fatal(err)
	}
	name := "git"
	if runtime.GOOS == "windows" {
		name = "git.exe"
	}
	if err := os.Symlink(git, filepath.Join(bin, name)); err != nil {
		data, readErr := os.ReadFile(git)
		if readErr != nil {
			t.Fatalf("read the system git: %v", readErr)
		}
		if err := os.WriteFile(filepath.Join(bin, name), data, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	return platform.Env{
		"HOME":               filepath.Join(root, "home"),
		"XDG_CONFIG_HOME":    filepath.Join(root, "home", ".config"),
		"SOHO_DIR":           filepath.Join(root, "state"),
		"SOHO_SKILL_DIR":     filepath.Join(root, "skill"),
		"HERDR_WORKSPACE_ID": "ws",
		"PATH":               bin,
	}
}

// soh813Worktree builds a git repository with one commit and a linked
// worktree beside it under the fixture root, and returns the env, the
// canonical main checkout root and the canonical worktree root.
func soh813Worktree(t *testing.T) (platform.Env, string, string) {
	t.Helper()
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
	env := soh813Env(t, root)
	soh813Git(t, repo, "init", "-q")
	soh813Git(t, repo, "config", "user.email", "test@example.invalid")
	soh813Git(t, repo, "config", "user.name", "Test")
	soh813Git(t, repo, "add", "tracked")
	soh813Git(t, repo, "commit", "-qm", "initial")
	wt := filepath.Join(root, "wt")
	soh813Git(t, repo, "worktree", "add", "-q", "-b", "soh813-wt", wt)
	return env, repo, wt
}

func soh813Git(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL="+filepath.Join(t.TempDir(), "gitconfig"))
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %s: %v: %s", strings.Join(args, " "), err, out)
	}
}

func soh813Write(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

// TestSoh813ProjectIsFirstRunLinkedWorktree is F2.2: the first-run answer
// reads the project config from ProjectConfigPath, so a linked worktree
// sees the main checkout's team choice exactly like the project layer does.
func TestSoh813ProjectIsFirstRunLinkedWorktree(t *testing.T) {
	env, _, wt := soh813Worktree(t)
	root := filepath.Dir(wt)
	mainConf := filepath.Join(root, "repo", ".agents", "soho.conf")
	soh813Write(t, mainConf, "multi_role=on\n")
	ctx := core.LoadConfig(env, wt)
	if ProjectIsFirstRun(&ctx, env, wt) {
		t.Fatalf("first run = true; the main checkout's team choice must count from the worktree (file: %s)", mainConf)
	}
	// Control: a project without a config in either root stays a first run.
	env2, _, wt2 := soh813Worktree(t)
	ctx2 := core.LoadConfig(env2, wt2)
	if !ProjectIsFirstRun(&ctx2, env2, wt2) {
		t.Fatal("first run = false; an empty project stays a first run")
	}
}

// TestSoh813DoctorFixRefusesConfigSymlinkIntoSkill is E1 on the doctor
// --fix guard: the project target's resolved write destination is a
// symlink into the skill, so doctor --fix refuses before any file or herdr
// call, even though the checkout root itself stays outside the skill.
func TestSoh813DoctorFixRefusesConfigSymlinkIntoSkill(t *testing.T) {
	env, _, wt := soh813Worktree(t)
	root := filepath.Dir(wt)
	skill := filepath.Join(root, "skill")
	if err := os.MkdirAll(skill, 0o700); err != nil {
		t.Fatal(err)
	}
	skillConf := filepath.Join(skill, "soho.conf")
	soh813Write(t, skillConf, "panes=2\nlane.review.kind=claude\n")
	mainConf := filepath.Join(root, "repo", ".agents", "soho.conf")
	if err := os.MkdirAll(filepath.Dir(mainConf), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(skillConf, mainConf); err != nil {
		t.Skipf("symlink not supported here: %v", err)
	}
	env["SOHO_SKILL_DIR"] = skill
	ctx := core.LoadConfig(env, wt)
	var exit *platform.ExitError
	func() {
		defer func() {
			r := recover()
			if r == nil {
				return
			}
			e, ok := r.(*platform.ExitError)
			if !ok {
				panic(r)
			}
			exit = e
		}()
		doctorFix("project", "", &ctx, env, wt)
	}()
	if exit == nil || exit.Code != 2 || !strings.Contains(exit.Error(), "inside the soho skill") {
		t.Fatalf("doctor --fix exit = %v, want the skill refusal (exit 2)", exit)
	}
	data, err := os.ReadFile(skillConf)
	if err != nil || string(data) != "panes=2\nlane.review.kind=claude\n" {
		t.Fatalf("skill file = %q err=%v, want the refused fix untouched", data, err)
	}
}

// TestSoh813DoctorLocalSetupUsesConfigRootLinkedWorktree is F1.1: the
// doctor's local-setup decisions (doctorSetupMemo.local and
// validationPathLocalSetup) read the config-holding root,
// core.ProjectConfigRoot. The main checkout tracks a role file, so the
// implicit-local probe must not run against the worktree root, whose local
// instruction block would otherwise suppress the check: doctor reports no
// local setup and the missing-VALIDATION.md warning appears.
func TestSoh813DoctorLocalSetupUsesConfigRootLinkedWorktree(t *testing.T) {
	env, repo, wt := soh813Worktree(t)
	soh813Write(t, filepath.Join(repo, ".agents", "soho-roles", "main.md"), "main role\n")
	soh813Git(t, repo, "add", ".agents/soho-roles/main.md")
	soh813Git(t, repo, "commit", "-qm", "role")
	soh813Write(t, filepath.Join(wt, "CLAUDE.local.md"), setuptext.SetupBlock())
	ctx := core.LoadConfig(env, wt)
	memo := &doctorSetupMemo{}
	gotMemo := memo.local(&ctx, env, wt)
	gotPath := validationPathLocalSetup(&ctx, env, wt)
	var out strings.Builder
	doctorValidation(&ctx, env, wt, &Say{Out: &out}, memo)
	if gotMemo || gotPath || !strings.Contains(out.String(), "no VALIDATION.md in the project root") {
		t.Fatalf("doctor local-setup decision used the worktree root: memo=%t validationPath=%t output=%q; want false from %s and a VALIDATION.md warning", gotMemo, gotPath, out.String(), core.ProjectConfigRoot(env, wt))
	}
}

// TestSoh813DoctorLocalSetupPlainCheckoutUnchanged is F1.2: an ordinary
// checkout (no linked worktree) keeps today's result — the config-holding
// root is the checkout root, so the implicit-local decision and the
// VALIDATION.md warning are unchanged: a local instruction block makes the
// setup local and silences the check, and an empty repository still warns.
func TestSoh813DoctorLocalSetupPlainCheckoutUnchanged(t *testing.T) {
	env, repo := plainCheckout(t)
	// Empty repository: no soho file, no local block — local stays false
	// and the missing-VALIDATION.md warning appears, as before.
	ctx := core.LoadConfig(env, repo)
	memo := &doctorSetupMemo{}
	if gotMemo, gotPath := memo.local(&ctx, env, repo), validationPathLocalSetup(&ctx, env, repo); gotMemo || gotPath {
		t.Fatalf("empty checkout local-setup = memo %t / path %t; want false/false", gotMemo, gotPath)
	}
	var out strings.Builder
	doctorValidation(&ctx, env, repo, &Say{Out: &out}, memo)
	if !strings.Contains(out.String(), "no VALIDATION.md in the project root") {
		t.Fatalf("empty checkout output = %q; want the VALIDATION.md warning", out.String())
	}
	// Local instruction block: the implicit-local setup is in effect, the
	// setup is local and the validation check stays silent.
	soh813Write(t, filepath.Join(repo, "CLAUDE.local.md"), setuptext.SetupBlock())
	ctx = core.LoadConfig(env, repo)
	memo = &doctorSetupMemo{}
	if gotMemo, gotPath := memo.local(&ctx, env, repo), validationPathLocalSetup(&ctx, env, repo); !gotMemo || !gotPath {
		t.Fatalf("local-block checkout local-setup = memo %t / path %t; want true/true", gotMemo, gotPath)
	}
	out.Reset()
	doctorValidation(&ctx, env, repo, &Say{Out: &out}, memo)
	if strings.Contains(out.String(), "VALIDATION.md") {
		t.Fatalf("local-block checkout output = %q; want the check silent under a local setup", out.String())
	}
}

// plainCheckout builds an ordinary git repository (no linked worktree) with
// one commit and returns the hermetic env and the checkout root.
func plainCheckout(t *testing.T) (platform.Env, string) {
	t.Helper()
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
	env := soh813Env(t, root)
	soh813Git(t, repo, "init", "-q")
	soh813Git(t, repo, "config", "user.email", "test@example.invalid")
	soh813Git(t, repo, "config", "user.name", "Test")
	soh813Git(t, repo, "add", "tracked")
	soh813Git(t, repo, "commit", "-qm", "initial")
	return env, repo
}
