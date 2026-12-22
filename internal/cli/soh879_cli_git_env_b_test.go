package cli

// SOH-879 stage 3b: the gc, release, procs and validate Git calls run
// scrubbed (gitenv). Each test here inherits the hostile environment the
// brief names — GIT_DIR+GIT_WORK_TREE pointing at another repository,
// GIT_CONFIG_PARAMETERS, a GIT_CONFIG_COUNT-enabled pair and
// GIT_CEILING_DIRECTORIES — over its command's existing fixture, and
// asserts the answer stays the project's own: gc lists and removes only the
// project's registered leftover, the two worktree listings name the
// project's worktrees, and validate records the project's own HEAD and
// status. Every repository lives under t.TempDir(); nothing touches the
// real checkout.

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/testutil"
)

// soh879HostileGitEnv returns base with the hostile Git environment the
// brief names, all pointing at other: the two redirect variables, the
// config-injection family (the parameters and the count-enabled pair) and a
// ceiling directory above other.
func soh879HostileGitEnv(base platform.Env, other string) platform.Env {
	env := base.Clone()
	env["GIT_DIR"] = filepath.Join(other, ".git")
	env["GIT_WORK_TREE"] = other
	env["GIT_CONFIG_PARAMETERS"] = "'core.worktree=" + other + "'"
	env["GIT_CONFIG_COUNT"] = "1"
	env["GIT_CONFIG_KEY_0"] = "core.worktree"
	env["GIT_CONFIG_VALUE_0"] = other
	env["GIT_CEILING_DIRECTORIES"] = filepath.Dir(other)
	return env
}

// soh879GitRun runs git in dir with the fixture's isolated configuration
// and returns the trimmed combined output.
func soh879GitRun(t *testing.T, dir string, args ...string) string {
	t.Helper()
	gitPath, err := exec.LookPath("git")
	if err != nil {
		t.Skip("git is not available on PATH")
	}
	cmd := exec.Command(gitPath, args...)
	cmd.Dir = dir
	cmd.Env = append(testutil.CleanEnv(t),
		"GIT_CONFIG_GLOBAL="+os.DevNull, "GIT_CONFIG_SYSTEM="+os.DevNull,
		"GIT_AUTHOR_NAME=fixture", "GIT_AUTHOR_EMAIL=fixture@example.invalid",
		"GIT_COMMITTER_NAME=fixture", "GIT_COMMITTER_EMAIL=fixture@example.invalid")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

// soh879OtherRepo builds the hostile target: a second git repository with
// one commit and a worktree of its own under .worktrees/, so a probe that
// inherits the hostile environment answers from it. It returns the resolved
// repository path and the resolved path of its worktree.
func soh879OtherRepo(t *testing.T) (string, string) {
	t.Helper()
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	other := filepath.Join(base, "other")
	if err := os.MkdirAll(other, 0o700); err != nil {
		t.Fatal(err)
	}
	soh879GitRun(t, other, "init", "-q")
	if err := os.WriteFile(filepath.Join(other, "other-file"), []byte("other\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	soh879GitRun(t, other, "add", "other-file")
	soh879GitRun(t, other, "commit", "-qm", "other")
	otherWt := filepath.Join(other, ".worktrees", "other-wt")
	soh879GitRun(t, other, "worktree", "add", "-q", otherWt)
	return other, otherWt
}

// soh879GitBin returns a directory whose only entry is a link to the host
// git, for a fixture PATH that holds no git (the procs fixture narrows it).
func soh879GitBin(t *testing.T) string {
	t.Helper()
	gitPath, err := exec.LookPath("git")
	if err != nil {
		t.Skip("git is not available on PATH")
	}
	bin := t.TempDir()
	if err := os.Symlink(gitPath, filepath.Join(bin, "git"+filepath.Ext(gitPath))); err != nil {
		// Windows without the symlink privilege: git's own directory.
		return filepath.Dir(gitPath)
	}
	return bin
}

// TestSoh879GcIgnoresHostileGitEnv covers gc: with the hostile environment
// inherited, `soho gc` still lists the project's own registered leftover
// (preview and --yes) and removes only it, while the other repository and
// its worktree stay untouched.
func TestSoh879GcIgnoresHostileGitEnv(t *testing.T) {
	f := gcRegistryFixture(t)
	gcCollectSetListing(t, nil, nil)
	gcCollectOriginMain(t, f)
	wt := gcCollectAddWorktree(t, f, "soh879-merged", "")
	other, otherWt := soh879OtherRepo(t)
	hostile := soh879HostileGitEnv(f.env, other)

	code, out, errOut := f.run(t, hostile, "gc")
	want := "gc: collect: would remove worktree " + wt + "\n"
	if code != 0 || !strings.Contains(out, want) {
		t.Fatalf("preview code=%d out=%q err=%q; want %q", code, out, errOut, want)
	}
	if strings.Contains(filepath.ToSlash(out), gitWorktreePath(otherWt)) {
		t.Fatalf("the preview lists the other repository's worktree: out=%q", out)
	}

	code, out, errOut = f.run(t, hostile, "gc", "--yes")
	want = "gc: collect: removed worktree " + wt + "\n"
	if code != 0 || !strings.Contains(out, want) {
		t.Fatalf("--yes code=%d out=%q err=%q; want %q", code, out, errOut, want)
	}
	if _, err := os.Lstat(wt); !os.IsNotExist(err) {
		t.Fatalf("the project's worktree still exists (err %v)", err)
	}
	if _, err := os.Lstat(otherWt); err != nil {
		t.Fatalf("the other repository's worktree was touched: %v", err)
	}
	if rows := gcCollectWorktreeRows(t, f); len(rows) != 0 {
		t.Fatalf("rows=%#v; want the registry line dropped with the worktree", rows)
	}
}

// TestSoh879ReleaseWorktreeListIgnoresHostileGitEnv covers release's
// worktree listing: with the hostile environment inherited, the leftover
// listing names the project's own worktree and never the other repository's.
func TestSoh879ReleaseWorktreeListIgnoresHostileGitEnv(t *testing.T) {
	repo, first, _ := releaseLeftoverRepo(t)
	clean := filepath.Join(filepath.Dir(repo), ".worktrees", "soh879-clean")
	releaseLeftoverGit(t, repo, "worktree", "add", "-q", "--detach", clean, first)
	other, otherWt := soh879OtherRepo(t)
	env := soh879HostileGitEnv(releaseLeftoverEnv(t), other)

	got := releaseLeftoverRun(t, repo, env)
	if !strings.Contains(got, gitWorktreePath(clean)) {
		t.Fatalf("the project's worktree is not listed:\n%s", got)
	}
	if strings.Contains(filepath.ToSlash(got), gitWorktreePath(otherWt)) {
		t.Fatalf("the listing answered from the other repository:\n%s", got)
	}
	if _, err := os.Stat(clean); err != nil {
		t.Fatalf("the listing removed %s: %v", clean, err)
	}
}

// TestSoh879ProcsWorktreeListingIgnoresHostileGitEnv covers the procs
// worktree listing: with the hostile environment inherited, an orphan whose
// cwd is the project's worktree is still scoped as a worktree (the listing
// answers from the project, not from the other repository).
func TestSoh879ProcsWorktreeListingIgnoresHostileGitEnv(t *testing.T) {
	f := newProcsFixture(t)
	soh879GitRun(t, f.cwd, "commit", "-q", "--allow-empty", "-m", "seed")
	wt := filepath.Join(f.cwd, ".worktrees", "soh879-wt")
	soh879GitRun(t, f.cwd, "worktree", "add", "-q", wt)
	other, otherWt := soh879OtherRepo(t)

	env := soh879HostileGitEnv(f.env, other)
	// The fixture narrows PATH to the fake CLI and ps: add the host git.
	env["PATH"] = env.Get("PATH") + string(os.PathListSeparator) + soh879GitBin(t)
	stubOrphans(t, []platform.OrphanProc{
		fakeOrphan(4100001, "zsh", wt, 3*time.Hour),
	}, nil)

	code, out, errOut := f.runWithEnv(t, env, "procs")
	if code != 0 || errOut != "" {
		t.Fatalf("procs: code=%d err=%q out=%q", code, errOut, out)
	}
	line := ""
	for _, candidate := range strings.Split(out, "\n") {
		if strings.HasPrefix(candidate, "4100001 ") {
			line = candidate
		}
	}
	if !strings.Contains(line, wt) || !strings.Contains(line, "(worktree)") {
		t.Fatalf("the orphan is not scoped as the project's worktree: line=%q out=%q", line, out)
	}
	if strings.Contains(filepath.ToSlash(out), gitWorktreePath(otherWt)) {
		t.Fatalf("the listing leaked the other repository's worktree: out=%q", out)
	}
}

// TestSoh879ValidateCommitLineIgnoresHostileGitEnv covers validate's commit
// line: with the hostile environment inherited, the run records the
// project's own HEAD and its own dirty status, never the other repository's.
func TestSoh879ValidateCommitLineIgnoresHostileGitEnv(t *testing.T) {
	requireSh(t)
	env, cwd := commandFixture(t)
	writeValidationMD(t, cwd, validateAllPassMD)
	soh879GitRun(t, cwd, "add", "VALIDATION.md")
	soh879GitRun(t, cwd, "commit", "-qm", "seed")
	projectSha := soh879GitRun(t, cwd, "rev-parse", "HEAD")
	// Dirty: the project's own status must show the untracked file.
	if err := os.WriteFile(filepath.Join(cwd, "dirty.txt"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	other, _ := soh879OtherRepo(t)
	otherSha := soh879GitRun(t, other, "rev-parse", "HEAD")
	hostile := soh879HostileGitEnv(env, other)

	code, out, errOut := runIn(t, []string{"validate", "--layer", "unit"}, hostile, cwd)
	if code != 0 {
		t.Fatalf("code=%d (selected unit should PASS) out=%s err=%s", code, out, errOut)
	}
	commitRE := regexp.MustCompile(`^commit: ` + regexp.QuoteMeta(projectSha) + ` \(dirty\)$`)
	if !hasLineMatch(out, commitRE) {
		t.Fatalf("no commit line for the project's own HEAD and status in:\n%s", out)
	}
	if strings.Contains(out, otherSha) {
		t.Fatalf("the commit line answered from the other repository:\n%s", out)
	}
}

// TestSoh879ReleaseIntegratedListingScrubbed holds that release's integration
// listing reads the project's repository under an inherited hostile Git
// environment: the project's integrated worktree is listed as integrated,
// with its removal hint, not as a plain leftover.
func TestSoh879ReleaseIntegratedListingScrubbed(t *testing.T) {
	repo, first, _ := releaseLeftoverRepo(t)
	clean := filepath.Join(filepath.Dir(repo), ".worktrees", "soh879-integrated")
	releaseLeftoverGit(t, repo, "worktree", "add", "-q", "--detach", clean, first)
	other, _ := soh879OtherRepo(t)
	env := soh879HostileGitEnv(releaseLeftoverEnv(t), other)

	got := releaseLeftoverRun(t, repo, env)
	plain, integrated := releaseLeftoverBlock(got)
	if len(integrated) != 1 || !strings.Contains(integrated[0], gitWorktreePath(clean)) {
		t.Fatalf("the project's integrated worktree was not classified correctly: plain=%q integrated=%q out=%q", plain, integrated, got)
	}
}
