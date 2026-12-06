package cli

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/platform"
)

const (
	releaseLeftoverPlainHeader      = "leftover worktrees (not removed):"
	releaseLeftoverIntegratedHeader = "integrated leftover worktrees (not removed):"
)

// releaseLeftoverGit runs git in dir and fails the test on any error.
func releaseLeftoverGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %s: %s: %v", strings.Join(args, " "), output, err)
	}
	return strings.TrimSpace(string(output))
}

// releaseLeftoverEnv builds a hermetic environment whose PATH carries only
// the system git: doctor.DoctorWorktrees resolves git through it.
func releaseLeftoverEnv(t *testing.T) platform.Env {
	t.Helper()
	home := t.TempDir()
	gitPath, err := exec.LookPath("git")
	if err != nil {
		t.Skip("git is required for the leftover worktree fixture")
	}
	bin := t.TempDir()
	link := filepath.Join(bin, "git"+filepath.Ext(gitPath))
	if err := os.Symlink(gitPath, link); err != nil {
		// Windows without the symlink privilege: git's own directory.
		return platform.Env{
			"HOME": home, "USERPROFILE": home,
			"XDG_CONFIG_HOME": filepath.Join(home, ".config"),
			"TMPDIR":          home,
			"PATH":            filepath.Dir(gitPath),
		}
	}
	return platform.Env{
		"HOME":            home,
		"USERPROFILE":     home,
		"XDG_CONFIG_HOME": filepath.Join(home, ".config"),
		"TMPDIR":          home,
		"PATH":            bin,
	}
}

// releaseLeftoverRepo builds a repository with two commits: the first carries
// refs/remotes/origin/main, the second a release/0.1.0 branch (local and
// origin/). It returns the repo path (the canonical spelling git reports)
// and the two commit shas.
func releaseLeftoverRepo(t *testing.T) (string, string, string) {
	t.Helper()
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	repo := filepath.Join(base, "projeto-r")
	if err := os.MkdirAll(repo, 0o700); err != nil {
		t.Fatal(err)
	}
	releaseLeftoverGit(t, repo, "init", "-q")
	releaseLeftoverGit(t, repo, "config", "user.email", "test@example.invalid")
	releaseLeftoverGit(t, repo, "config", "user.name", "Test")
	if err := os.WriteFile(filepath.Join(repo, "tracked"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	releaseLeftoverGit(t, repo, "add", "tracked")
	releaseLeftoverGit(t, repo, "commit", "-qm", "initial")
	first := releaseLeftoverGit(t, repo, "rev-parse", "HEAD")
	releaseLeftoverGit(t, repo, "update-ref", "refs/remotes/origin/main", first)
	if err := os.WriteFile(filepath.Join(repo, "second"), []byte("y"), 0o600); err != nil {
		t.Fatal(err)
	}
	releaseLeftoverGit(t, repo, "add", "second")
	releaseLeftoverGit(t, repo, "commit", "-qm", "second")
	second := releaseLeftoverGit(t, repo, "rev-parse", "HEAD")
	releaseLeftoverGit(t, repo, "update-ref", "refs/heads/release/0.1.0", second)
	releaseLeftoverGit(t, repo, "update-ref", "refs/remotes/origin/release/0.1.0", second)
	return repo, first, second
}

// releaseLeftoverRun runs releaseLeftoverWorktrees capturing stdout.
func releaseLeftoverRun(t *testing.T, wdir string, env platform.Env) string {
	t.Helper()
	oldOut := platform.Stdout
	var out bytes.Buffer
	platform.Stdout = &out
	t.Cleanup(func() { platform.Stdout = oldOut })
	releaseLeftoverWorktrees(wdir, env)
	return out.String()
}

// releaseLeftoverBlock splits the listing into the plain and the integrated
// blocks by their header lines; the indexes are the line each header starts.
func releaseLeftoverBlock(got string) (plain, integrated []string) {
	inIntegrated := false
	for _, line := range strings.Split(got, "\n") {
		switch line {
		case "leftover worktrees (not removed):":
			inIntegrated = false
			continue
		case "integrated leftover worktrees (not removed):":
			inIntegrated = true
			continue
		}
		if line == "" {
			continue
		}
		if inIntegrated {
			integrated = append(integrated, line)
		} else {
			plain = append(plain, line)
		}
	}
	return plain, integrated
}

func TestReleaseLeftoverWorktreesSeparatesIntegrated(t *testing.T) {
	repo, first, second := releaseLeftoverRepo(t)
	base := filepath.Dir(repo)
	clean := filepath.Join(base, ".worktrees", "wt-clean")
	releaseOnly := filepath.Join(base, ".worktrees", "wt-release-only")
	dirty := filepath.Join(base, ".worktrees", "wt-dirty")
	own := filepath.Join(base, ".worktrees", "wt-own")
	outside := filepath.Join(base, "outside-wt")
	releaseLeftoverGit(t, repo, "worktree", "add", "-q", "--detach", clean, first)
	// The HEAD is an ancestor of release/0.1.0 but not of origin/main.
	releaseLeftoverGit(t, repo, "worktree", "add", "-q", "--detach", releaseOnly, second)
	releaseLeftoverGit(t, repo, "worktree", "add", "-q", "--detach", dirty, first)
	releaseLeftoverGit(t, repo, "worktree", "add", "-q", "-b", "own-branch", own, first)
	releaseLeftoverGit(t, repo, "worktree", "add", "-q", "--detach", outside, first)
	if err := os.WriteFile(filepath.Join(dirty, "junk"), []byte("dirty"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(own, "own"), []byte("own"), 0o600); err != nil {
		t.Fatal(err)
	}
	releaseLeftoverGit(t, own, "add", "own")
	releaseLeftoverGit(t, own, "commit", "-qm", "own commit")

	got := releaseLeftoverRun(t, repo, releaseLeftoverEnv(t))
	plain, integrated := releaseLeftoverBlock(got)

	// The clean integrated worktrees are listed apart with the removal
	// command: one whose HEAD is on origin/main and one whose HEAD is only
	// on the release. The path carries the POSIX shell quoting.
	for _, wt := range []string{clean, releaseOnly} {
		gitWt := gitWorktreePath(wt)
		found := false
		for _, line := range integrated {
			if strings.HasPrefix(line, gitWt+" ") && strings.Contains(line, wantRemovalHint(gitWt)) {
				found = true
			}
		}
		if !found {
			t.Fatalf("the integrated worktree %s is not listed apart with the removal command:\n%s", wt, got)
		}
	}
	// The dirty and the own-commit worktrees stay in the listing as today,
	// without a command.
	for _, wt := range []string{dirty, own} {
		found := false
		for _, line := range plain {
			if strings.HasPrefix(line, gitWorktreePath(wt)+" ") {
				found = true
				if strings.Contains(line, "git worktree remove") {
					t.Fatalf("the non-integrated worktree must not carry the removal command:\n%s", got)
				}
			}
		}
		if !found {
			t.Fatalf("the worktree %s is not listed as today:\n%s", wt, got)
		}
	}
	// A worktree outside .worktrees/ is never listed.
	if strings.Contains(got, gitWorktreePath(outside)) {
		t.Fatalf("the worktree outside .worktrees/ was listed:\n%s", got)
	}
	// Nothing was removed: the worktrees still exist.
	for _, path := range []string{clean, releaseOnly, dirty, own, outside} {
		if _, err := os.Stat(path); err != nil {
			t.Fatalf("the listing removed %s: %v", path, err)
		}
	}
}

func TestReleaseLeftoverWorktreesListsEveryIntegratedWorktree(t *testing.T) {
	repo, first, _ := releaseLeftoverRepo(t)
	base := filepath.Dir(repo)
	for i := 1; i <= 12; i++ {
		wt := filepath.Join(base, ".worktrees", fmt.Sprintf("wt-%02d", i))
		releaseLeftoverGit(t, repo, "worktree", "add", "-q", "--detach", wt, first)
	}

	got := releaseLeftoverRun(t, repo, releaseLeftoverEnv(t))
	if strings.Contains(got, "\nleftover worktrees (not removed):") || strings.HasPrefix(got, "leftover worktrees (not removed):") {
		t.Fatalf("with only integrated leftovers the plain header must not appear:\n%s", got)
	}
	_, integrated := releaseLeftoverBlock(got)
	if len(integrated) != 12 {
		t.Fatalf("integrated rows = %d, want 12:\n%s", len(integrated), got)
	}
	if n := strings.Count(got, "remove it with"); n != 12 {
		t.Fatalf("removal commands = %d, want 12:\n%s", n, got)
	}
}

func TestReleaseLeftoverWorktreesSilentWithoutLeftovers(t *testing.T) {
	repo, _, _ := releaseLeftoverRepo(t)
	if got := releaseLeftoverRun(t, repo, releaseLeftoverEnv(t)); got != "" {
		t.Fatalf("a repository without leftovers listed:\n%s", got)
	}
}

func TestReleaseLeftoverWorktreesSilentOnGitFailure(t *testing.T) {
	plain := t.TempDir()
	if got := releaseLeftoverRun(t, plain, releaseLeftoverEnv(t)); got != "" {
		t.Fatalf("outside a repository the listing must stay silent, got:\n%s", got)
	}
}

// TestReleaseLeftoverWorktreesLocalReleaseOnlyIsNotIntegrated proves that a
// release branch that exists only locally — ahead of its remote — does not
// integrate a worktree: the worktree stays in the plain listing without the
// removal command. The control in the same repository keeps the published
// origin/main rule from breaking.
func TestReleaseLeftoverWorktreesLocalReleaseOnlyIsNotIntegrated(t *testing.T) {
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	repo := filepath.Join(base, "projeto-local")
	if err := os.MkdirAll(repo, 0o700); err != nil {
		t.Fatal(err)
	}
	releaseLeftoverGit(t, repo, "init", "-q")
	releaseLeftoverGit(t, repo, "config", "user.email", "test@example.invalid")
	releaseLeftoverGit(t, repo, "config", "user.name", "Test")
	if err := os.WriteFile(filepath.Join(repo, "tracked"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	releaseLeftoverGit(t, repo, "add", "tracked")
	releaseLeftoverGit(t, repo, "commit", "-qm", "initial")
	first := releaseLeftoverGit(t, repo, "rev-parse", "HEAD")
	releaseLeftoverGit(t, repo, "update-ref", "refs/remotes/origin/main", first)
	if err := os.WriteFile(filepath.Join(repo, "tracked"), []byte("xy"), 0o600); err != nil {
		t.Fatal(err)
	}
	releaseLeftoverGit(t, repo, "add", "tracked")
	releaseLeftoverGit(t, repo, "commit", "-qm", "second")
	second := releaseLeftoverGit(t, repo, "rev-parse", "HEAD")
	// The release branch is local only: there is no origin/release/0.2.0.
	releaseLeftoverGit(t, repo, "update-ref", "refs/heads/release/0.2.0", second)

	wtLocal := filepath.Join(base, ".worktrees", "wt-local-rel")
	wtPublished := filepath.Join(base, ".worktrees", "wt-published")
	releaseLeftoverGit(t, repo, "worktree", "add", "-q", "--detach", wtLocal, second)
	releaseLeftoverGit(t, repo, "worktree", "add", "-q", "--detach", wtPublished, first)

	got := releaseLeftoverRun(t, repo, releaseLeftoverEnv(t))
	plain, integrated := releaseLeftoverBlock(got)
	if len(integrated) != 1 {
		t.Fatalf("only the published control may be integrated, got %d rows:\n%s", len(integrated), got)
	}
	if !strings.HasPrefix(integrated[0], gitWorktreePath(wtPublished)+" ") {
		t.Fatalf("the integrated row is the control's:\n%s", got)
	}
	found := false
	for _, line := range plain {
		if strings.HasPrefix(line, gitWorktreePath(wtLocal)+" ") {
			found = true
			if strings.Contains(line, "git worktree remove") {
				t.Fatalf("the non-integrated worktree must not carry the removal command:\n%s", got)
			}
		}
	}
	if !found {
		t.Fatalf("the local-release-only worktree is not listed:\n%s", got)
	}
}

// TestReleaseLeftoverWorktreesSpecialPathQuoted proves the listing reads the
// porcelain paths raw (a path with a space and non-ASCII characters still
// matches the integrated map) and prints the path quoted for a POSIX shell.
func TestReleaseLeftoverWorktreesSpecialPathQuoted(t *testing.T) {
	repo, first, _ := releaseLeftoverRepo(t)
	base := filepath.Dir(repo)
	wt := filepath.Join(base, ".worktrees", "wt-çãö wörk")
	releaseLeftoverGit(t, repo, "worktree", "add", "-q", "--detach", wt, first)

	got := releaseLeftoverRun(t, repo, releaseLeftoverEnv(t))
	plain, integrated := releaseLeftoverBlock(got)
	if len(plain) != 0 {
		t.Fatalf("the special-path worktree was not classified integrated:\n%s", got)
	}
	gitWt := gitWorktreePath(wt)
	found := false
	for _, line := range integrated {
		if strings.HasPrefix(line, gitWt+" ") && strings.Contains(line, wantRemovalHint(gitWt)) {
			found = true
		}
	}
	if !found {
		t.Fatalf("the integrated special-path worktree is missing with the removal clause %q:\n%s", wantRemovalHint(gitWt), got)
	}
}

func TestReleaseLeftoverRowPath(t *testing.T) {
	integrated := map[string]bool{
		"/a/.worktrees/wt":  true,
		"/a/.worktrees/wt2": true,
	}
	for _, tc := range []struct {
		name string
		row  string
		want string
	}{
		{"the row of the integrated worktree", "/a/.worktrees/wt  abc1234 [x]", "/a/.worktrees/wt"},
		{"a longer path is not the shorter one", "/a/.worktrees/wt2  abc1234 [x]", "/a/.worktrees/wt2"},
		{"the shorter path does not match the longer row", "/a/.worktrees/wt2  abc1234 [x]", "/a/.worktrees/wt2"},
		{"an unrelated row", "/b/other  abc1234 [x]", ""},
		{"the main checkout row", "/repo  abc1234 [main]", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := releaseLeftoverRowPath(tc.row, integrated); got != tc.want {
				t.Fatalf("releaseLeftoverRowPath(%q) = %q, want %q", tc.row, got, tc.want)
			}
		})
	}
}

// gitWorktreePath spells path the way `git worktree list --porcelain` emits
// it: Git prints forward slashes on every platform, so on Windows the listing
// carries D:/... while filepath.Join builds D:\.... The comparison converts
// the expected path; file operations keep the native one. On macOS and Linux
// it is the identity.
func gitWorktreePath(path string) string {
	return filepath.ToSlash(path)
}

// wantRemovalHint is the removal clause a consumer line must carry on the
// host the test runs on, written out per platform: a copyable POSIX command
// with the path single-quoted, or on Windows a clause with no command line.
func wantRemovalHint(path string) string {
	if runtime.GOOS == "windows" {
		return "remove it with git worktree remove and the path above"
	}
	return "remove it with: git worktree remove '" + strings.ReplaceAll(path, "'", `'\''`) + "'"
}
