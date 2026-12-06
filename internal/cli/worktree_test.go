package cli

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/testutil"
	"github.com/djalmajr/soho/internal/testutil/fakecli"
)

// worktreeBranchExists reports whether the fixture repository holds the
// local branch, through the real git.
func worktreeBranchExists(t *testing.T, f *copiesFixture, branch string) bool {
	t.Helper()
	gitPath, err := exec.LookPath("git")
	if err != nil {
		t.Skip("git is not available on PATH")
	}
	cmd := exec.Command(gitPath, "-C", f.repo, "show-ref", "--verify", "--quiet", "refs/heads/"+branch)
	cmd.Env = append(testutil.CleanEnv(t), "GIT_CONFIG_GLOBAL="+os.DevNull, "GIT_CONFIG_SYSTEM="+os.DevNull)
	return cmd.Run() == nil
}

// swapOrphanProcesses replaces the process listing the worktree rm gate
// reads, and restores it: every rm test runs on a controlled listing, so no
// test depends on the real process table.
func swapOrphanProcesses(t *testing.T, list func() ([]platform.OrphanProc, error)) {
	t.Helper()
	old := orphanProcesses
	orphanProcesses = list
	t.Cleanup(func() { orphanProcesses = old })
}

// TestWorktreeAdd covers the `soho worktree add` lines of the SOH-581
// "Input and response" table: the branch from --base, the detached form,
// the registration fields, the existing-destination refusal and the
// usage/git failures.
func TestWorktreeAdd(t *testing.T) {
	t.Run("creates the worktree and the branch from --base and registers", func(t *testing.T) {
		f := newCopiesFixture(t, []fakecli.Rule{})
		f.writeRoster(t, copiesRosterRow("worker", "p-worker"))
		f.git(t, f.repo, "branch", "release/0.6.0")
		code, out, errOut := f.run(t, f.env, "worktree", "add", "w1", "--branch", "soho/w1", "--base", "release/0.6.0")
		want := filepath.Join(f.repo, ".worktrees", "w1")
		if code != 0 || out != want+"\n" || errOut != "" {
			t.Fatalf("code=%d out=%q err=%q; want the printed path %q", code, out, errOut, want)
		}
		if !worktreeBranchExists(t, f, "soho/w1") {
			t.Fatal("the branch soho/w1 was not created")
		}
		rows, warnings, err := core.ReadWorktrees(f.stateDir(t), f.repo)
		if err != nil || len(warnings) != 0 {
			t.Fatalf("rows=%#v warnings=%v err=%v", rows, warnings, err)
		}
		if len(rows) != 1 || rows[0].Path != want || rows[0].Owner != "worker" || rows[0].Pane != "p-worker" || rows[0].Branch != "soho/w1" || rows[0].Base != "release/0.6.0" {
			t.Fatalf("rows=%#v; want the registered row with branch and base", rows)
		}
	})

	t.Run("without --branch the worktree is detached and the base records HEAD", func(t *testing.T) {
		f := newCopiesFixture(t, []fakecli.Rule{})
		code, out, errOut := f.run(t, f.env, "worktree", "add", "w2")
		want := filepath.Join(f.repo, ".worktrees", "w2")
		if code != 0 || out != want+"\n" || errOut != "" {
			t.Fatalf("code=%d out=%q err=%q", code, out, errOut)
		}
		rows, _, err := core.ReadWorktrees(f.stateDir(t), f.repo)
		if err != nil || len(rows) != 1 || rows[0].Branch != "" || rows[0].Base != "HEAD" {
			t.Fatalf("rows=%#v err=%v; want the detached row with base HEAD", rows, err)
		}
	})

	t.Run("an existing destination refuses with exit 2 and creates nothing", func(t *testing.T) {
		f := newCopiesFixture(t, []fakecli.Rule{})
		if code, _, _ := f.run(t, f.env, "worktree", "add", "w1"); code != 0 {
			t.Fatalf("first add exited %d", code)
		}
		code, out, errOut := f.run(t, f.env, "worktree", "add", "w1")
		if code != 2 || out != "" || !strings.Contains(errOut, "already exists") {
			t.Fatalf("code=%d out=%q err=%q; want the exit-2 refusal", code, out, errOut)
		}
		// A destination that exists before any add refuses the same way.
		manual := filepath.Join(f.repo, ".worktrees", "manual")
		if err := os.MkdirAll(manual, 0o700); err != nil {
			t.Fatal(err)
		}
		code, out, errOut = f.run(t, f.env, "worktree", "add", "manual")
		if code != 2 || out != "" || !strings.Contains(errOut, "already exists") {
			t.Fatalf("pre-existing: code=%d out=%q err=%q", code, out, errOut)
		}
	})

	t.Run("refuses names outside the rule with exit 2", func(t *testing.T) {
		bad := []string{"../x", "", "A", "a/b", "..", "a b", "--force"}
		for _, name := range bad {
			f := newCopiesFixture(t, []fakecli.Rule{})
			code, out, errOut := f.run(t, f.env, "worktree", "add", name)
			if code != 2 || out != "" || !strings.Contains(errOut, worktreeUsage) {
				t.Fatalf("add name=%q: code=%d out=%q err=%q", name, code, out, errOut)
			}
			code, out, errOut = f.run(t, f.env, "worktree", "rm", name)
			if code != 2 || out != "" || !strings.Contains(errOut, worktreeUsage) {
				t.Fatalf("rm name=%q: code=%d out=%q err=%q", name, code, out, errOut)
			}
		}
	})

	t.Run("usage errors exit 2", func(t *testing.T) {
		f := newCopiesFixture(t, []fakecli.Rule{})
		for _, argv := range [][]string{
			{"worktree"},
			{"worktree", "bogus"},
			{"worktree", "add"},
			{"worktree", "add", "w1", "w2"},
			{"worktree", "add", "w1", "--branch"},
			{"worktree", "add", "w1", "--base"},
			{"worktree", "add", "w1", "--unknown"},
			{"worktree", "rm"},
			{"worktree", "rm", "w1", "w2"},
			{"worktree", "rm", "w1", "--unknown"},
		} {
			code, out, errOut := f.run(t, f.env, argv...)
			if code != 2 || out != "" || !strings.Contains(errOut, worktreeUsage) {
				t.Fatalf("argv=%v: code=%d out=%q err=%q", argv, code, out, errOut)
			}
		}
	})

	t.Run("a failed git run exits 4 and registers nothing", func(t *testing.T) {
		f := newCopiesFixture(t, []fakecli.Rule{})
		code, out, errOut := f.run(t, f.env, "worktree", "add", "w1", "--base", "no-such-ref")
		if code != 4 || out != "" || !strings.Contains(errOut, "git worktree add failed") {
			t.Fatalf("code=%d out=%q err=%q; want the exit-4 git failure", code, out, errOut)
		}
		if _, err := os.Stat(core.WorktreesFile(f.stateDir(t))); !os.IsNotExist(err) {
			t.Fatalf("the failed add wrote the registry: %v", err)
		}
		if _, err := os.Stat(filepath.Join(f.repo, ".worktrees", "w1")); !os.IsNotExist(err) {
			t.Fatalf("the failed add left the directory: %v", err)
		}
	})

	t.Run("SOHO_NOWRITE=1 refuses because it writes", func(t *testing.T) {
		f := newCopiesFixture(t, []fakecli.Rule{})
		env := f.env.Clone()
		env["SOHO_NOWRITE"] = "1"
		code, out, errOut := f.run(t, env, "worktree", "add", "w1")
		if code != 2 || out != "" || !strings.Contains(errOut, "SOHO_NOWRITE=1 is read-only") {
			t.Fatalf("code=%d out=%q err=%q", code, out, errOut)
		}
	})
}

// TestWorktreeRm covers the `soho worktree rm` lines of the SOH-581 "Input
// and response" table: the clean removal with the merged branch, the
// unmerged branch that stays, the dirty refusal and its --force, the live
// process gate, the unregistered refusal and the hostile registry lines.
func TestWorktreeRm(t *testing.T) {
	t.Run("removes a clean registered worktree and deletes the merged branch", func(t *testing.T) {
		f := newCopiesFixture(t, []fakecli.Rule{})
		swapOrphanProcesses(t, func() ([]platform.OrphanProc, error) { return nil, nil })
		f.git(t, f.repo, "branch", "release/0.6.0")
		if code, _, _ := f.run(t, f.env, "worktree", "add", "w1", "--branch", "soho/w1", "--base", "release/0.6.0"); code != 0 {
			t.Fatalf("add exited %d", code)
		}
		dir := filepath.Join(f.repo, ".worktrees", "w1")
		code, out, errOut := f.run(t, f.env, "worktree", "rm", "w1")
		if code != 0 || errOut != "" {
			t.Fatalf("code=%d out=%q err=%q", code, out, errOut)
		}
		if !strings.Contains(out, "removed "+dir) || !strings.Contains(out, "branch soho/w1 was merged and is deleted") {
			t.Fatalf("out=%q; want the removed and deleted lines", out)
		}
		if _, err := os.Lstat(dir); !os.IsNotExist(err) {
			t.Fatalf("the worktree directory stayed: %v", err)
		}
		if worktreeBranchExists(t, f, "soho/w1") {
			t.Fatal("the merged branch stayed")
		}
		rows, _, err := core.ReadWorktrees(f.stateDir(t), f.repo)
		if err != nil || len(rows) != 0 {
			t.Fatalf("rows=%#v err=%v; want the line dropped", rows, err)
		}
	})

	t.Run("an unmerged branch stays and the output says so", func(t *testing.T) {
		f := newCopiesFixture(t, []fakecli.Rule{})
		swapOrphanProcesses(t, func() ([]platform.OrphanProc, error) { return nil, nil })
		if code, _, _ := f.run(t, f.env, "worktree", "add", "w1", "--branch", "soho/w1"); code != 0 {
			t.Fatalf("add exited %d", code)
		}
		dir := filepath.Join(f.repo, ".worktrees", "w1")
		f.git(t, dir, "commit", "-q", "--allow-empty", "-m", "wip")
		code, out, errOut := f.run(t, f.env, "worktree", "rm", "w1")
		if code != 0 || errOut != "" {
			t.Fatalf("code=%d out=%q err=%q", code, out, errOut)
		}
		if !strings.Contains(out, "removed "+dir) || !strings.Contains(out, "branch soho/w1 stays") {
			t.Fatalf("out=%q; want the removed line and the branch staying", out)
		}
		if _, err := os.Lstat(dir); !os.IsNotExist(err) {
			t.Fatalf("the worktree directory stayed: %v", err)
		}
		if !worktreeBranchExists(t, f, "soho/w1") {
			t.Fatal("the unmerged branch was deleted; git branch -d must never be -D")
		}
	})

	t.Run("a dirty worktree refuses without --force and removes with it", func(t *testing.T) {
		f := newCopiesFixture(t, []fakecli.Rule{})
		swapOrphanProcesses(t, func() ([]platform.OrphanProc, error) { return nil, nil })
		if code, _, _ := f.run(t, f.env, "worktree", "add", "w1"); code != 0 {
			t.Fatalf("add exited %d", code)
		}
		dir := filepath.Join(f.repo, ".worktrees", "w1")
		if err := os.WriteFile(filepath.Join(dir, "dirty.txt"), []byte("x\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		code, out, errOut := f.run(t, f.env, "worktree", "rm", "w1")
		if code != 2 || out != "" || !strings.Contains(errOut, "it is dirty") {
			t.Fatalf("dirty: code=%d out=%q err=%q", code, out, errOut)
		}
		if _, err := os.Lstat(dir); err != nil {
			t.Fatalf("the refused rm removed the worktree: %v", err)
		}
		code, out, errOut = f.run(t, f.env, "worktree", "rm", "w1", "--force")
		if code != 0 || errOut != "" {
			t.Fatalf("force: code=%d out=%q err=%q", code, out, errOut)
		}
		if _, err := os.Lstat(dir); !os.IsNotExist(err) {
			t.Fatalf("the forced rm left the directory: %v", err)
		}
	})

	t.Run("a live process with its cwd inside refuses with exit 2", func(t *testing.T) {
		f := newCopiesFixture(t, []fakecli.Rule{})
		if code, _, _ := f.run(t, f.env, "worktree", "add", "w1"); code != 0 {
			t.Fatalf("add exited %d", code)
		}
		dir := filepath.Join(f.repo, ".worktrees", "w1")
		inside := filepath.Join(dir, "nested")
		if err := os.MkdirAll(inside, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(inside, "keep.txt"), []byte("x\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		// A nested cwd counts: the component rule holds the whole subtree.
		swapOrphanProcesses(t, func() ([]platform.OrphanProc, error) {
			return []platform.OrphanProc{{Pid: 4242, Name: "sleep", Cwd: inside}}, nil
		})
		code, out, errOut := f.run(t, f.env, "worktree", "rm", "w1", "--force")
		if code != 2 || out != "" || !strings.Contains(errOut, "process 4242") {
			t.Fatalf("nested cwd: code=%d out=%q err=%q", code, out, errOut)
		}
		swapOrphanProcesses(t, func() ([]platform.OrphanProc, error) {
			return []platform.OrphanProc{{Pid: 4243, Name: "sleep", Cwd: filepath.Join(f.repo, ".worktrees", "other")}}, nil
		})
		// A cwd outside the worktree does not refuse; the dirty file does,
		// so the gate is the process, not the content: remove the file and
		// the same listing lets the removal through.
		if err := os.Remove(filepath.Join(inside, "keep.txt")); err != nil {
			t.Fatal(err)
		}
		if err := os.Remove(inside); err != nil {
			t.Fatal(err)
		}
		code, _, errOut = f.run(t, f.env, "worktree", "rm", "w1")
		if code != 0 || errOut != "" {
			t.Fatalf("outside cwd: code=%d err=%q", code, errOut)
		}
	})

	t.Run("a failed process listing refuses with exit 2", func(t *testing.T) {
		f := newCopiesFixture(t, []fakecli.Rule{})
		if code, _, _ := f.run(t, f.env, "worktree", "add", "w1"); code != 0 {
			t.Fatalf("add exited %d", code)
		}
		dir := filepath.Join(f.repo, ".worktrees", "w1")
		swapOrphanProcesses(t, func() ([]platform.OrphanProc, error) {
			return nil, platform.ErrOrphansNotDetected
		})
		code, out, errOut := f.run(t, f.env, "worktree", "rm", "w1")
		if code != 2 || out != "" || !strings.Contains(errOut, "cannot be read") {
			t.Fatalf("code=%d out=%q err=%q; want the failed-read refusal", code, out, errOut)
		}
		if _, err := os.Lstat(dir); err != nil {
			t.Fatalf("the refused rm removed the worktree: %v", err)
		}
	})

	t.Run("an unregistered worktree refuses even when it exists on disk", func(t *testing.T) {
		f := newCopiesFixture(t, []fakecli.Rule{})
		swapOrphanProcesses(t, func() ([]platform.OrphanProc, error) { return nil, nil })
		manual := filepath.Join(f.repo, ".worktrees", "manual")
		f.git(t, f.repo, "worktree", "add", "-q", manual)
		code, out, errOut := f.run(t, f.env, "worktree", "rm", "manual")
		if code != 2 || out != "" || !strings.Contains(errOut, "not a worktree soho registered") {
			t.Fatalf("code=%d out=%q err=%q", code, out, errOut)
		}
		if _, err := os.Lstat(manual); err != nil {
			t.Fatalf("the refused rm removed the unregistered worktree: %v", err)
		}
		// The name rule keeps the main checkout out of reach: no name
		// resolves to it, and an unregistered name refuses anyway.
		code, out, errOut = f.run(t, f.env, "worktree", "rm", "wt")
		if code != 2 || out != "" || !strings.Contains(errOut, "not a worktree soho registered") {
			t.Fatalf("the fixture's own worktree: code=%d out=%q err=%q", code, out, errOut)
		}
	})

	t.Run("ignores malformed and outside registry lines with a warning", func(t *testing.T) {
		f := newCopiesFixture(t, []fakecli.Rule{})
		swapOrphanProcesses(t, func() ([]platform.OrphanProc, error) { return nil, nil })
		if code, _, _ := f.run(t, f.env, "worktree", "add", "w1"); code != 0 {
			t.Fatalf("add exited %d", code)
		}
		sd := f.stateDir(t)
		raw := "path\towner\tpane\tcreated\tbranch\tbase\n" +
			"malformed\n" +
			"/outside\t-\t-\t2026-01-01T00:00:00Z\t\tHEAD\n" +
			filepath.Join(f.repo, ".worktrees", "w1") + "\tworker\tp-worker\t2026-01-01T00:00:00Z\t\tHEAD\n"
		if err := os.WriteFile(core.WorktreesFile(sd), []byte(raw), 0o600); err != nil {
			t.Fatal(err)
		}
		code, out, errOut := f.run(t, f.env, "worktree", "rm", "w1")
		if code != 0 || out == "" {
			t.Fatalf("code=%d out=%q err=%q", code, out, errOut)
		}
		if !strings.Contains(errOut, "worktrees.tsv: ignored the malformed line") || !strings.Contains(errOut, "its path is outside") {
			t.Fatalf("err=%q; want the two warnings", errOut)
		}
	})

	t.Run("SOHO_NOWRITE=1 refuses because it removes", func(t *testing.T) {
		f := newCopiesFixture(t, []fakecli.Rule{})
		env := f.env.Clone()
		env["SOHO_NOWRITE"] = "1"
		code, out, errOut := f.run(t, env, "worktree", "rm", "w1")
		if code != 2 || out != "" || !strings.Contains(errOut, "SOHO_NOWRITE=1 is read-only") {
			t.Fatalf("code=%d out=%q err=%q", code, out, errOut)
		}
	})
}

// TestWorktreeEmptyLeftover is the decision-7 Windows rule: a git refusal
// whose directory is an empty real directory the checkout no longer lists
// counts as removed. The helper is exercised directly because the real
// Windows hold cannot be reproduced here.
func TestWorktreeEmptyLeftover(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the leftover rule is for the platform hold this run cannot reproduce")
	}
	f := newCopiesFixture(t, []fakecli.Rule{})
	dir := filepath.Join(f.repo, ".worktrees", "leftover")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if !worktreeEmptyLeftover(f.repo, dir, f.env) {
		t.Fatal("an empty unlisted directory is not an empty leftover")
	}
	if err := os.WriteFile(filepath.Join(dir, "x"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if worktreeEmptyLeftover(f.repo, dir, f.env) {
		t.Fatal("a non-empty directory is not an empty leftover")
	}
	if err := os.Remove(filepath.Join(dir, "x")); err != nil {
		t.Fatal(err)
	}
	if !acceptWorktreeLeftover(dir) {
		t.Fatal("acceptWorktreeLeftover did not delete the empty directory")
	}
	if _, err := os.Lstat(dir); !os.IsNotExist(err) {
		t.Fatalf("the leftover directory stayed: %v", err)
	}
}
