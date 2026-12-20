package queue

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/testutil"
)

// SOH-879 stage 5: projectOf must resolve the ticket's project from the
// ticket cwd's own repository even when the caller's environment carries the
// redirect family. The test drives the production function with a hostile
// KEY=VALUE list built from fixture environment plus decoy-repository paths,
// never from the scrub lists.

func queueGitFixtureEnv(t *testing.T) []string {
	t.Helper()
	env := testutil.HermeticGitEnv(testutil.CleanEnv(t))
	return append(env,
		"GIT_AUTHOR_NAME=Fixture",
		"GIT_AUTHOR_EMAIL=fixture@example.invalid",
		"GIT_COMMITTER_NAME=Fixture",
		"GIT_COMMITTER_EMAIL=fixture@example.invalid",
	)
}

func queueGitRun(t *testing.T, dir string, env []string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	cmd.Dir = dir
	cmd.Env = env
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git -C %s %v: %v\n%s", dir, args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func queueGitInit(t *testing.T, dir string, env []string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	queueGitRun(t, dir, env, "init", "-q", "-b", "main")
	queueGitRun(t, dir, env, "config", "user.email", "soho-test@invalid")
	queueGitRun(t, dir, env, "config", "user.name", "Soho Test")
	if err := os.WriteFile(filepath.Join(dir, "tracked.txt"), []byte("base\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	queueGitRun(t, dir, env, "add", "-A")
	queueGitRun(t, dir, env, "commit", "-q", "-m", "base")
}

// TestProjectOfIgnoresHostileGitEnvironment: from a subdirectory of the
// ticket repository, projectOf answers the ticket's own top level even with
// GIT_DIR, GIT_WORK_TREE, a config-injection pair, the object store and the
// discovery guards pointing elsewhere. The control with the benign
// environment proves the fixture resolves; the hostile run must match it,
// and the top level must differ from the cwd so a Git failure falling back
// to cwd cannot pass as a success.
func TestProjectOfIgnoresHostileGitEnvironment(t *testing.T) {
	root := t.TempDir()
	real := filepath.Join(root, "real")
	sub := filepath.Join(real, "sub")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	decoy := filepath.Join(root, "decoy")
	env := queueGitFixtureEnv(t)
	queueGitInit(t, real, env)
	queueGitInit(t, decoy, env)

	want := queueGitRun(t, real, env, "rev-parse", "--show-toplevel")
	if want == "" || want == sub {
		t.Fatalf("the fixture top level is %q, cwd is %q: the test cannot discriminate", want, sub)
	}

	if got := projectOf(sub, env); got != want {
		t.Fatalf("control: projectOf(%s, benign) = %q, want the fixture top level %q", sub, got, want)
	}

	hostile := append(append([]string{}, env...),
		"GIT_DIR="+filepath.Join(decoy, ".git"),
		"GIT_WORK_TREE="+decoy,
		"gIT_config_parameters=core.worktree="+decoy,
		"GIT_CONFIG_COUNT=1",
		"GIT_CONFIG_KEY_0=core.bare",
		"GIT_CONFIG_VALUE_0=true",
		"GIT_OBJECT_DIRECTORY="+filepath.Join(decoy, ".git", "objects"),
		"git_ceiling_directories="+root,
		"GIT_DISCOVERY_ACROSS_FILESYSTEM=0",
	)
	if got := projectOf(sub, hostile); got != want {
		t.Errorf("projectOf(%s, hostile) = %q, want the ticket's own top level %q", sub, got, want)
	}
}
