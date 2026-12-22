package job

// git_env_hostile_test.go pins the SOH-879 scrub of every Git site of the
// job package against the hostile inherited environment: the redirect class
// (GIT_DIR and GIT_WORK_TREE inside another repository, the two config
// injection channels GIT_CONFIG_PARAMETERS and GIT_CONFIG_COUNT/KEY/VALUE,
// a ceiling directory) plus a credential variable the scrub must keep.
// Every repository is a local fixture under t.TempDir with a local bare
// origin; no test reaches the network — the only remote URL used is an ssh
// URL whose transport is the test's own GIT_SSH_COMMAND wrapper, which
// fails without connecting anywhere.

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/testutil/fakecli"
)

// fixtureGit runs one git command from dir with the fixture's own
// hermetic environment. Every fixture git method has this shape, and the
// own-checkout fixture adapts gitIn to it.
type fixtureGit func(dir string, args ...string) (string, error)

// hostileDecoy is the other repository the hostile environment points at: a
// working repository with one commit, its own bare origin holding that
// commit, and a worktree of its own, so a redirected probe answers from it
// and a redirected write lands in it. head and refs are the state captured
// before the run under test; the assertions compare against them.
type hostileDecoy struct {
	bare     string
	work     string
	gitDir   string
	worktree string
	head     string
	refs     string
}

// newHostileDecoy builds the decoy under root; run is the fixture git.
func newHostileDecoy(t *testing.T, run fixtureGit, root, name string) hostileDecoy {
	t.Helper()
	d := hostileDecoy{
		bare:     filepath.Join(root, name+"-origin.git"),
		work:     filepath.Join(root, name),
		worktree: filepath.Join(root, name+"-wt"),
	}
	d.gitDir = filepath.Join(d.work, ".git")
	if err := os.MkdirAll(d.work, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{
		{"init", "-q"},
		{"commit", "-q", "--allow-empty", "-m", "decoy"},
	} {
		if _, err := run(d.work, args...); err != nil {
			t.Fatalf("decoy git %v: %v", args, err)
		}
	}
	if _, err := run(root, "init", "-q", "--bare", d.bare); err != nil {
		t.Fatalf("decoy bare init: %v", err)
	}
	if _, err := run(d.work, "remote", "add", "origin", d.bare); err != nil {
		t.Fatalf("decoy remote add: %v", err)
	}
	if _, err := run(d.work, "push", "-q", "origin", "HEAD:refs/heads/main"); err != nil {
		t.Fatalf("decoy push: %v", err)
	}
	if _, err := run(d.work, "worktree", "add", "-q", "-b", "decoy-side", d.worktree); err != nil {
		t.Fatalf("decoy worktree add: %v", err)
	}
	head, err := run(d.work, "rev-parse", "HEAD")
	if err != nil {
		t.Fatalf("decoy rev-parse HEAD: %v", err)
	}
	d.head = strings.TrimSpace(head)
	refs, err := run(d.bare, "for-each-ref", "refs/heads")
	if err != nil {
		t.Fatalf("decoy bare for-each-ref: %v", err)
	}
	d.refs = refs
	return d
}

// hostileVars is the inherited-redirect class gitenv.Scrub must remove: the
// GIT_DIR and GIT_WORK_TREE pair inside the decoy, the two config injection
// channels (GIT_CONFIG_PARAMETERS and one GIT_CONFIG_COUNT pair) that
// override remote.origin.url in every repository to the decoy's bare, and a
// ceiling directory above the fixture root.
func hostileVars(decoy hostileDecoy, ceiling string) map[string]string {
	return map[string]string{
		"GIT_DIR":                 decoy.gitDir,
		"GIT_WORK_TREE":           decoy.work,
		"GIT_CONFIG_PARAMETERS":   "'remote.origin.url=" + decoy.bare + "'",
		"GIT_CONFIG_COUNT":        "1",
		"GIT_CONFIG_KEY_0":        "remote.origin.url",
		"GIT_CONFIG_VALUE_0":      decoy.bare,
		"GIT_CEILING_DIRECTORIES": ceiling,
	}
}

// assertDecoyUntouched proves no write landed in the decoy: its bare holds
// exactly the refs it held before the run, its work head is unchanged, and
// its worktree still exists.
func assertDecoyUntouched(t *testing.T, run fixtureGit, decoy hostileDecoy) {
	t.Helper()
	refs, err := run(decoy.bare, "for-each-ref", "refs/heads")
	if err != nil {
		t.Fatalf("decoy bare for-each-ref: %v", err)
	}
	if refs != decoy.refs {
		t.Fatalf("the decoy's bare changed refs:\nbefore %q\nafter  %q", decoy.refs, refs)
	}
	head, err := run(decoy.work, "rev-parse", "HEAD")
	if err != nil {
		t.Fatalf("decoy rev-parse HEAD: %v", err)
	}
	if strings.TrimSpace(head) != decoy.head {
		t.Fatalf("the decoy's head moved: %q, want %q", strings.TrimSpace(head), decoy.head)
	}
	if _, err := os.Stat(decoy.worktree); err != nil {
		t.Fatalf("the decoy's worktree was touched: %v", err)
	}
}

// TestGitSyncHostileEnv is acceptance (a): under the hostile environment
// the checkpoint commits and the push pushes the job checkout's own head to
// its own origin, and nothing lands in the other repository.
func TestGitSyncHostileEnv(t *testing.T) {
	t.Run("checkpoint and push under the redirect environment stay on the job repository", func(t *testing.T) {
		j := newJobSyncFixture(t, nil)
		decoy := newHostileDecoy(t, j.base.git, j.base.root, "decoy")
		if err := os.WriteFile(filepath.Join(j.dir, "work.txt"), []byte("work\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		env := j.sync.Env.Clone()
		for key, value := range hostileVars(decoy, j.base.root) {
			env[key] = value
		}
		j.sync.Env = env
		ok, err := j.sync.Checkpoint()
		if err != nil || !ok {
			t.Fatalf("Checkpoint = %v err=%v, want the checkpoint committed on the job worktree", ok, err)
		}
		head := j.head(t)
		res, err := j.sync.Push()
		if err != nil || !res.Pushed || res.Rejected || res.Head != head {
			t.Fatalf("Push = %+v err=%v, want pushed with the job head %q", res, err, head)
		}
		if got := j.remoteRef(t); got != head {
			t.Fatalf("the job's bare gained %q, want the job head %q", got, head)
		}
		subject, _ := j.base.git(j.dir, "log", "-1", "--format=%s")
		if strings.TrimSpace(subject) != "wip(job): checkpoint" {
			t.Fatalf("checkpoint subject = %q, want wip(job): checkpoint", strings.TrimSpace(subject))
		}
		assertDecoyUntouched(t, j.base.git, decoy)
		assertSyncPostconditions(t, j)
	})

	t.Run("a credential variable outside the scrub list reaches the push", func(t *testing.T) {
		if runtime.GOOS == "windows" {
			// The wrapper is a POSIX shell script; as in the window-commit
			// test of gitsync_test.go the Windows runner does not start
			// shell wrappers.
			t.Skip("needs a POSIX shell script as GIT_SSH_COMMAND; the Windows runner does not start shell wrappers")
		}
		j := newJobSyncFixture(t, nil)
		sha := j.commitIn(t, "first")
		wrapDir := t.TempDir()
		marker := filepath.Join(wrapDir, "ssh-invoked")
		wrapper := filepath.Join(wrapDir, "fake-ssh")
		script := "#!/bin/sh\n: > '" + marker + "'\nexit 128\n"
		if err := os.WriteFile(wrapper, []byte(script), 0o755); err != nil {
			t.Fatal(err)
		}
		// The push URL is an ssh URL, so git invokes GIT_SSH_COMMAND for
		// the push; the fetch URL stays the local bare, so the head and
		// remote reads still work. The wrapper fails without connecting
		// anywhere: no network is used.
		if out, err := j.base.git(j.dir, "remote", "set-url", "--push", "origin", "ssh://git@example.invalid/job-repo.git"); err != nil {
			t.Fatalf("set the push url: %s: %v", out, err)
		}
		env := j.sync.Env.Clone()
		env["GIT_SSH_COMMAND"] = wrapper
		j.sync.Env = env
		res, err := j.sync.Push()
		wantExit(t, err, ExitFailed, "job: git sync failed: push")
		if res.Pushed || res.Rejected || res.Head != sha {
			t.Fatalf("Push = %+v err=%v, want the failed push with the read head %q", res, err, sha)
		}
		if _, statErr := os.Stat(marker); statErr != nil {
			t.Fatalf("GIT_SSH_COMMAND did not reach the push subprocess: %v", statErr)
		}
		if got := j.remoteRef(t); got != "" {
			t.Fatalf("the local bare gained %q from a failed push", got)
		}
	})
}

// TestPrepareHostileEnv is acceptance (b): under the hostile environment
// prepare creates the worktree from the job checkout, and nothing lands in
// the other repository.
func TestPrepareHostileEnv(t *testing.T) {
	t.Run("prepare builds the worktree from the job checkout under the redirect environment", func(t *testing.T) {
		f := newPrepareFixture(t, []fakecli.Rule{{Argv: []string{"auth", "status"}}})
		checkout := f.cloneCheckout()
		decoy := newHostileDecoy(t, f.git, f.root, "decoy")
		prep := f.preparer()
		env := prep.Env.Clone()
		for key, value := range hostileVars(decoy, f.root) {
			env[key] = value
		}
		prep.Env = env
		out, err := prep.Prepare(f.req("main", ""))
		if err != nil {
			t.Fatalf("Prepare: %v", err)
		}
		worktree := filepath.Join(checkout, ".worktrees", "job-"+prepID)
		if out.Dir != worktree || out.Branch != "job/"+prepID || out.Base != "main" {
			t.Fatalf("Prepared = %+v, want the job worktree at %q on job/%s", out, worktree, prepID)
		}
		head, _ := f.git(worktree, "rev-parse", "HEAD")
		baseSHA, _ := f.git(checkout, "rev-parse", "refs/remotes/origin/main")
		if strings.TrimSpace(head) == "" || strings.TrimSpace(head) != strings.TrimSpace(baseSHA) {
			t.Fatalf("the worktree head %q is not the job checkout's origin/main %q", strings.TrimSpace(head), strings.TrimSpace(baseSHA))
		}
		assertNoJobRefs(t, f)
		assertDecoyUntouched(t, f.git, decoy)
	})
}

// TestWorktreeRemoveHostileEnv is acceptance (c): removeOwnedWorktree reads
// the process environment (platform.EnvFromOS), so the hostile variables go
// in with t.Setenv; the removal must remove the job's worktree and leave
// the other repository's worktrees alone.
func TestWorktreeRemoveHostileEnv(t *testing.T) {
	t.Run("removal removes the job worktree and leaves the other repository alone under the redirect environment", func(t *testing.T) {
		f := newWorktreeRemoveFixture(t)
		decoy := newHostileDecoy(t, f.git, f.root, "decoy")
		for key, value := range hostileVars(decoy, f.root) {
			t.Setenv(key, value)
		}
		removed, motivo := removeOwnedWorktree(f.checkout, f.dir, worktreeRemovalID, f.facts(true))
		if !removed || motivo != "" {
			t.Fatalf("removeOwnedWorktree = %v %q, want removed with the empty motivo", removed, motivo)
		}
		if _, err := os.Stat(f.dir); !os.IsNotExist(err) {
			t.Fatalf("the job worktree %s still exists (stat err %v)", f.dir, err)
		}
		if !f.branchExists() {
			t.Fatalf("the branch job/%s was deleted (it must stay)", worktreeRemovalID)
		}
		if f.registrations() != 0 {
			t.Fatalf("worktree registrations = %d, want 0 (git cleaned the registration)", f.registrations())
		}
		// The decoy keeps its own worktree, refs and head.
		assertDecoyUntouched(t, f.git, decoy)
	})
}

// TestOwnCheckoutHostileEnv is acceptance (d): the anchor's git query runs
// under the scrubbed environment, so the own-checkout detection names the
// job checkout even when the environment points git at another repository.
func TestOwnCheckoutHostileEnv(t *testing.T) {
	t.Run("the anchor names the job checkout under the redirect environment", func(t *testing.T) {
		f := newOwnWorktreeFixture(t, "j1")
		f.installStore(t, f.storeRoot())
		decoy := newHostileDecoy(t, func(dir string, args ...string) (string, error) {
			gitIn(t, f.env, dir, args...)
			return "", nil
		}, f.tmp, "decoy")
		env := f.env.Clone()
		for key, value := range hostileVars(decoy, f.tmp) {
			env[key] = value
		}
		// Control: the clean environment names the store.
		f.expectStore(t, f.env, f.top, f.storeRoot())
		// Hostile: the same anchor on the same job must still name it —
		// the query must answer from the job checkout, not the decoy.
		f.expectStore(t, env, f.top, f.storeRoot())
	})
}
