package gittree

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/testutil"
)

// TestNewFilesSubfolderTree: with tree a folder inside a repository, both
// calls answer relative to tree (staged, committed and untracked inside
// count; outside does not), and a name with a space or an accent survives
// the -z split.
func TestNewFilesSubfolderTree(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not installed")
	}
	repo := t.TempDir()
	home := t.TempDir()
	git := func(args ...string) string {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", repo}, args...)...)
		cmd.Env = []string{
			"PATH=" + testutil.HostPath(), "HOME=" + home, "USERPROFILE=" + home, "XDG_CONFIG_HOME=" + home,
			"GIT_CONFIG_NOSYSTEM=1", "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.invalid",
			"GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@example.invalid",
			"GIT_CONFIG_COUNT=1", "GIT_CONFIG_KEY_0=commit.gpgsign", "GIT_CONFIG_VALUE_0=false",
		}
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	write := func(rel, content string) {
		t.Helper()
		p := filepath.Join(repo, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("sub/seed.json", "{}\n")
	write("other/seed.json", "{}\n")
	git("init", "-q")
	git("add", "--all")
	git("commit", "-qm", "init")
	baseline := git("rev-parse", "HEAD")
	write("sub/staged.json", "{}\n")
	git("add", "sub/staged.json")
	write("sub/committed.json", "{}\n")
	git("add", "sub/committed.json")
	git("commit", "-qm", "add committed.json")
	write("sub/untracked.json", "{}\n")
	write("sub/café file.json", "{}\n")
	write("other/outside.json", "{}\n")
	env := platform.Env{
		"PATH": testutil.HostPath(), "HOME": home, "USERPROFILE": home,
		"XDG_CONFIG_HOME": home, "GIT_CONFIG_NOSYSTEM": "1",
	}
	got, ok := NewFiles(env, filepath.Join(repo, "sub"), baseline)
	if !ok {
		t.Fatal("NewFiles(sub) failed")
	}
	want := map[string]bool{"staged.json": true, "committed.json": true, "untracked.json": true, "café file.json": true}
	if len(got) != len(want) {
		t.Fatalf("NewFiles(sub) = %v, want %v", got, want)
	}
	for _, name := range got {
		if !want[name] {
			t.Fatalf("NewFiles(sub) = %v, unexpected %q", got, name)
		}
	}
}
