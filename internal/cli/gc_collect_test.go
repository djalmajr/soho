package cli

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/testutil"
	"github.com/djalmajr/soho/internal/testutil/fakecli"
	"github.com/djalmajr/soho/internal/transport"
)

// The SOH-581 collection step of gc: registered worktrees and .tmp task
// dirs soho can prove finished are previewed, kept with their reason, or
// removed with --yes after a recheck. Tests run on the copies fixture (a
// real git repository) with the transport listing swapped for a controlled
// one, so no real Herdr/Core is read.

// gcCollectSetListing swaps the collection listing for one holding exactly
// panes (live terminal ids) and cwds (terminal working directories).
func gcCollectSetListing(t *testing.T, panes, cwds []string) {
	t.Helper()
	old := gcCollectListingHook
	gcCollectListingHook = func(transport.Services) gcCollectListing {
		m := map[string]bool{}
		for _, p := range panes {
			m[p] = true
		}
		return gcCollectListing{panes: m, cwds: cwds, ok: true}
	}
	t.Cleanup(func() { gcCollectListingHook = old })
}

// gcCollectAddWorktree creates a real git worktree at .worktrees/<name>
// (detached, or on a new branch when branch is given) and registers it.
func gcCollectAddWorktree(t *testing.T, f *copiesFixture, name, branch string) string {
	t.Helper()
	path := filepath.Join(f.repo, ".worktrees", name)
	if branch != "" {
		f.git(t, f.repo, "worktree", "add", "-q", "-b", branch, path)
	} else {
		f.git(t, f.repo, "worktree", "add", "-q", path)
	}
	gcRegistryRegisterWorktree(t, f, path)
	return path
}

func gcCollectOriginMain(t *testing.T, f *copiesFixture) {
	t.Helper()
	f.git(t, f.repo, "update-ref", "refs/remotes/origin/main", "HEAD")
}

func gcCollectCommitFile(t *testing.T, dir, name, content string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	gcCollectGitRun(t, dir, "add", "-A")
	gcCollectGitRun(t, dir, "commit", "-q", "-m", "fixture commit")
}

// gcCollectGitRun runs git in dir with the fixture identity, failing the
// test on error (the copies fixture's git helper, returning nothing).
func gcCollectGitRun(t *testing.T, dir string, args ...string) {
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
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
}

func gcCollectWorktreeRows(t *testing.T, f *copiesFixture) []core.WorktreeRow {
	t.Helper()
	rows, _, err := core.ReadWorktrees(f.stateDir(t), f.cwd)
	if err != nil {
		t.Fatal(err)
	}
	return rows
}

func gcCollectTmpRows(t *testing.T, f *copiesFixture) []core.TmpRow {
	t.Helper()
	rows, _, err := core.ReadTmps(f.stateDir(t), f.cwd)
	if err != nil {
		t.Fatal(err)
	}
	return rows
}

// E1: a clean merged registered worktree is previewed as would-remove and
// removed by --yes with git worktree remove, registry line included.
func TestSoh581CleanMergedWorktreeRemoved(t *testing.T) {
	t.Run("ancestor of origin main", func(t *testing.T) {
		f := gcRegistryFixture(t)
		gcCollectSetListing(t, nil, nil)
		gcCollectOriginMain(t, f)
		wt := gcCollectAddWorktree(t, f, "merged-wt", "")

		code, out, errOut := f.run(t, f.env, "gc")
		if code != 0 || !strings.Contains(out, "gc: collect: would remove worktree "+wt+"\n") {
			t.Fatalf("code=%d out=%q err=%q; want the would-remove line", code, out, errOut)
		}
		if _, err := os.Lstat(wt); err != nil {
			t.Fatalf("preview removed the worktree: %v", err)
		}

		code, out, errOut = f.run(t, f.env, "gc", "--yes")
		if code != 0 || !strings.Contains(out, "gc: collect: removed worktree "+wt+"\n") {
			t.Fatalf("code=%d out=%q err=%q; want the removed line", code, out, errOut)
		}
		if _, err := os.Lstat(wt); !os.IsNotExist(err) {
			t.Fatalf("worktree still there (err %v)", err)
		}
		if rows := gcCollectWorktreeRows(t, f); len(rows) != 0 {
			t.Fatalf("rows=%#v; want the registry line dropped with the worktree", rows)
		}
	})

	t.Run("ancestor of origin release branch", func(t *testing.T) {
		f := gcRegistryFixture(t)
		gcCollectSetListing(t, nil, nil)
		f.git(t, f.repo, "update-ref", "refs/remotes/origin/release/0.8.6", "HEAD")
		wt := gcCollectAddWorktree(t, f, "release-wt", "")

		code, out, errOut := f.run(t, f.env, "gc", "--yes")
		if code != 0 || !strings.Contains(out, "gc: collect: removed worktree "+wt+"\n") {
			t.Fatalf("code=%d out=%q err=%q; want the release-merged worktree removed", code, out, errOut)
		}
		if _, err := os.Lstat(wt); !os.IsNotExist(err) {
			t.Fatalf("worktree still there (err %v)", err)
		}
	})

	t.Run("cherry lists only equivalent commits", func(t *testing.T) {
		f := gcRegistryFixture(t)
		gcCollectSetListing(t, nil, nil)
		wt := gcCollectAddWorktree(t, f, "cherry-wt", "soh581-feature")
		gcCollectCommitFile(t, wt, "patch.txt", "same patch\n")
		// The same patch lands on the target under a different sha: the
		// target branch advances first, so cherry-pick cannot fast-forward
		// and the worktree HEAD is not an ancestor of origin/main (only
		// the cherry `-` line proves it merged).
		if err := os.WriteFile(filepath.Join(f.repo, "base.txt"), []byte("base\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		gcCollectGitRun(t, f.repo, "add", "base.txt")
		gcCollectGitRun(t, f.repo, "commit", "-q", "-m", "base")
		f.git(t, f.repo, "cherry-pick", "soh581-feature")
		gcCollectOriginMain(t, f)

		code, out, errOut := f.run(t, f.env, "gc", "--yes")
		if code != 0 || !strings.Contains(out, "gc: collect: removed worktree "+wt+"\n") {
			t.Fatalf("code=%d out=%q err=%q; want the cherry-merged worktree removed", code, out, errOut)
		}
		if _, err := os.Lstat(wt); !os.IsNotExist(err) {
			t.Fatalf("worktree still there (err %v)", err)
		}
		if rows := gcCollectWorktreeRows(t, f); len(rows) != 0 {
			t.Fatalf("rows=%#v; want the registry line dropped", rows)
		}
	})
}

// E2: a dirty worktree is kept with its reason in preview and --yes.
func TestSoh581DirtyWorktreeKept(t *testing.T) {
	f := gcRegistryFixture(t)
	gcCollectSetListing(t, nil, nil)
	gcCollectOriginMain(t, f)
	wt := gcCollectAddWorktree(t, f, "dirty-wt", "")
	if err := os.WriteFile(filepath.Join(wt, "untracked.txt"), []byte("x\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	want := "gc: collect: kept worktree " + wt + " (dirty)\n"
	for _, args := range [][]string{{"gc"}, {"gc", "--yes"}} {
		code, out, errOut := f.run(t, f.env, args...)
		if code != 0 || !strings.Contains(out, want) {
			t.Fatalf("args=%v code=%d out=%q err=%q; want %q", args, code, out, errOut, want)
		}
		if _, err := os.Lstat(wt); err != nil {
			t.Fatalf("args=%v: the dirty worktree was removed: %v", args, err)
		}
		if rows := gcCollectWorktreeRows(t, f); len(rows) != 1 {
			t.Fatalf("args=%v rows=%#v; want the line kept", args, rows)
		}
	}
}

// E2: an unmerged worktree (HEAD reachable from no target, cherry `+`)
// is kept with its reason in preview and --yes.
func TestSoh581UnmergedWorktreeKept(t *testing.T) {
	f := gcRegistryFixture(t)
	gcCollectSetListing(t, nil, nil)
	gcCollectOriginMain(t, f)
	wt := gcCollectAddWorktree(t, f, "unmerged-wt", "")
	gcCollectCommitFile(t, wt, "only-here.txt", "not on main\n")
	want := "gc: collect: kept worktree " + wt + " (not merged)\n"
	for _, args := range [][]string{{"gc"}, {"gc", "--yes"}} {
		code, out, errOut := f.run(t, f.env, args...)
		if code != 0 || !strings.Contains(out, want) {
			t.Fatalf("args=%v code=%d out=%q err=%q; want %q", args, code, out, errOut, want)
		}
		if _, err := os.Lstat(wt); err != nil {
			t.Fatalf("args=%v: the unmerged worktree was removed: %v", args, err)
		}
		if rows := gcCollectWorktreeRows(t, f); len(rows) != 1 {
			t.Fatalf("args=%v rows=%#v; want the line kept", args, rows)
		}
	}
}

// E2: a worktree with a live terminal cwd inside it is kept with its
// reason, identified through the transport listing, never by name.
func TestSoh581LiveTerminalWorktreeKept(t *testing.T) {
	f := gcRegistryFixture(t)
	gcCollectOriginMain(t, f)
	wt := gcCollectAddWorktree(t, f, "busy-wt", "")
	sub := filepath.Join(wt, "sub")
	if err := os.MkdirAll(sub, 0o700); err != nil {
		t.Fatal(err)
	}
	gcCollectSetListing(t, []string{"t-worker"}, []string{sub})
	want := "gc: collect: kept worktree " + wt + " (a live terminal works inside it)\n"
	for _, args := range [][]string{{"gc"}, {"gc", "--yes"}} {
		code, out, errOut := f.run(t, f.env, args...)
		if code != 0 || !strings.Contains(out, want) {
			t.Fatalf("args=%v code=%d out=%q err=%q; want %q", args, code, out, errOut, want)
		}
		if _, err := os.Lstat(wt); err != nil {
			t.Fatalf("args=%v: the busy worktree was removed: %v", args, err)
		}
		if rows := gcCollectWorktreeRows(t, f); len(rows) != 1 {
			t.Fatalf("args=%v rows=%#v; want the line kept", args, rows)
		}
	}
}

// E3: an unregistered worktree and the frozen release-070 worktree are
// never listed and never removed, even under --yes.
func TestSoh581UnregisteredAndFrozenNeverListed(t *testing.T) {
	f := gcRegistryFixture(t)
	gcCollectSetListing(t, nil, nil)
	gcCollectOriginMain(t, f)
	frozen := gcCollectAddWorktree(t, f, gcFrozenWorktreeName, "")
	plain := filepath.Join(f.repo, ".worktrees", "plain-wt")
	f.git(t, f.repo, "worktree", "add", "-q", plain)

	for _, args := range [][]string{{"gc"}, {"gc", "--yes"}} {
		code, out, errOut := f.run(t, f.env, args...)
		if code != 0 {
			t.Fatalf("args=%v code=%d out=%q err=%q", args, code, out, errOut)
		}
		if strings.Contains(out, frozen) || strings.Contains(out, plain) {
			t.Fatalf("args=%v out=%q; want neither the frozen nor the unregistered worktree listed", args, out)
		}
		for _, path := range []string{frozen, plain} {
			if _, err := os.Lstat(path); err != nil {
				t.Fatalf("args=%v: %s was removed: %v", args, path, err)
			}
		}
	}
	if rows := gcCollectWorktreeRows(t, f); len(rows) != 1 || rows[0].Path != frozen {
		t.Fatalf("rows=%#v; want the frozen line kept", rows)
	}
}

// E3 (hostile): a registry line naming a path outside .tmp/ (written by
// hand, bypassing the scoped writer) and a symlinked task dir pointing
// outside are refused: the outside victim stays intact and unlisted.
func TestSoh581HostilePathsOutsideScopeRefused(t *testing.T) {
	f := gcRegistryFixture(t)
	gcCollectSetListing(t, nil, nil)
	victim := filepath.Join(f.repo, "victim")
	if err := os.MkdirAll(victim, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(victim, "keep.txt"), []byte("keep me\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	// A hand-written line outside the scope (ReadTmps ignores it).
	sd := f.stateDir(t)
	raw := core.TmpFile(sd)
	content := "path\towner\tpane\tcreated\n" + victim + "\t-\tt-gone\t2026-01-01T00:00:00Z\n"
	if err := os.WriteFile(raw, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" {
		link := filepath.Join(f.repo, ".tmp", "evil-task")
		if err := os.MkdirAll(filepath.Dir(link), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(victim, link); err != nil {
			t.Fatal(err)
		}
		// The hand-written outside line comes back as a warning; the
		// symlinked row itself registers as an in-scope line.
		if _, err := core.UpsertTmp(sd, f.cwd, core.TmpRow{Path: link, Owner: "-", Pane: "t-gone", Created: "2026-01-01T00:00:00Z"}); err != nil {
			t.Fatalf("UpsertTmp(link): err=%v", err)
		}
	}

	code, out, _ := f.run(t, f.env, "gc", "--yes")
	if code != 0 {
		t.Fatalf("code=%d out=%q; want gc to succeed", code, out)
	}
	if strings.Contains(out, "would remove "+victim) || strings.Contains(out, "removed tmp "+victim) {
		t.Fatalf("out=%q; want no removal line for the outside victim", out)
	}
	data, err := os.ReadFile(filepath.Join(victim, "keep.txt"))
	if err != nil || string(data) != "keep me\n" {
		t.Fatalf("the outside victim was touched: %q err=%v", data, err)
	}
}

// E4: a finished task dir (owning terminal absent from a successful
// listing) is collected; one whose session is live is kept.
func TestSoh581TmpFinishedCollectedLiveKept(t *testing.T) {
	t.Run("finished", func(t *testing.T) {
		f := gcRegistryFixture(t)
		gcCollectSetListing(t, nil, nil)
		dir := filepath.Join(f.repo, ".tmp", "done-task")
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "gate.log"), []byte("log\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		warnings, err := core.UpsertTmp(f.stateDir(t), f.cwd, core.TmpRow{Path: dir, Owner: "-", Pane: "t-gone", Created: "2026-01-01T00:00:00Z"})
		if err != nil || len(warnings) != 0 {
			t.Fatalf("UpsertTmp: warnings=%v err=%v", warnings, err)
		}

		code, out, errOut := f.run(t, f.env, "gc")
		if code != 0 || !strings.Contains(out, "gc: collect: would remove tmp "+dir+"\n") {
			t.Fatalf("code=%d out=%q err=%q; want the would-remove line", code, out, errOut)
		}
		code, out, errOut = f.run(t, f.env, "gc", "--yes")
		if code != 0 || !strings.Contains(out, "gc: collect: removed tmp "+dir+"\n") {
			t.Fatalf("code=%d out=%q err=%q; want the removed line", code, out, errOut)
		}
		if _, err := os.Lstat(dir); !os.IsNotExist(err) {
			t.Fatalf("task dir still there (err %v)", err)
		}
		if rows := gcCollectTmpRows(t, f); len(rows) != 0 {
			t.Fatalf("rows=%#v; want the tmp line dropped with the dir", rows)
		}
	})

	t.Run("live session kept", func(t *testing.T) {
		f := gcRegistryFixture(t)
		gcCollectSetListing(t, []string{"t-live"}, nil)
		dir := filepath.Join(f.repo, ".tmp", "live-task")
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		warnings, err := core.UpsertTmp(f.stateDir(t), f.cwd, core.TmpRow{Path: dir, Owner: "-", Pane: "t-live", Created: "2026-01-01T00:00:00Z"})
		if err != nil || len(warnings) != 0 {
			t.Fatalf("UpsertTmp: warnings=%v err=%v", warnings, err)
		}
		want := "gc: collect: kept tmp " + dir + " (its owning session is live)\n"
		for _, args := range [][]string{{"gc"}, {"gc", "--yes"}} {
			code, out, errOut := f.run(t, f.env, args...)
			if code != 0 || !strings.Contains(out, want) {
				t.Fatalf("args=%v code=%d out=%q err=%q; want %q", args, code, out, errOut, want)
			}
			if _, err := os.Lstat(dir); err != nil {
				t.Fatalf("args=%v: the live task dir was removed: %v", args, err)
			}
			if rows := gcCollectTmpRows(t, f); len(rows) != 1 {
				t.Fatalf("args=%v rows=%#v; want the line kept", args, rows)
			}
		}
	})

	t.Run("live terminal cwd inside kept", func(t *testing.T) {
		f := gcRegistryFixture(t)
		dir := filepath.Join(f.repo, ".tmp", "busy-task")
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		gcCollectSetListing(t, nil, []string{dir})
		warnings, err := core.UpsertTmp(f.stateDir(t), f.cwd, core.TmpRow{Path: dir, Owner: "-", Pane: "t-gone", Created: "2026-01-01T00:00:00Z"})
		if err != nil || len(warnings) != 0 {
			t.Fatalf("UpsertTmp: warnings=%v err=%v", warnings, err)
		}
		want := "gc: collect: kept tmp " + dir + " (a live terminal works inside it)\n"
		code, out, errOut := f.run(t, f.env, "gc", "--yes")
		if code != 0 || !strings.Contains(out, want) {
			t.Fatalf("code=%d out=%q err=%q; want %q", code, out, errOut, want)
		}
		if _, err := os.Lstat(dir); err != nil {
			t.Fatalf("the busy task dir was removed: %v", err)
		}
	})
}

// E5: a candidate that became dirty is kept. Between preview and --yes,
// and inside a single --yes run (the recheck right before removal).
func TestSoh581RecheckKeepsDirtiedWorktree(t *testing.T) {
	t.Run("between preview and yes", func(t *testing.T) {
		f := gcRegistryFixture(t)
		gcCollectSetListing(t, nil, nil)
		gcCollectOriginMain(t, f)
		wt := gcCollectAddWorktree(t, f, "race-wt", "")

		code, out, errOut := f.run(t, f.env, "gc")
		if code != 0 || !strings.Contains(out, "gc: collect: would remove worktree "+wt+"\n") {
			t.Fatalf("code=%d out=%q err=%q; want the would-remove line", code, out, errOut)
		}
		if err := os.WriteFile(filepath.Join(wt, "late.txt"), []byte("dirty now\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		code, out, errOut = f.run(t, f.env, "gc", "--yes")
		want := "gc: collect: kept worktree " + wt + " (dirty)\n"
		if code != 0 || !strings.Contains(out, want) {
			t.Fatalf("code=%d out=%q err=%q; want %q", code, out, errOut, want)
		}
		if _, err := os.Lstat(wt); err != nil {
			t.Fatalf("the dirtied worktree was removed: %v", err)
		}
		if rows := gcCollectWorktreeRows(t, f); len(rows) != 1 {
			t.Fatalf("rows=%#v; want the line kept", rows)
		}
	})

	t.Run("inside the yes run", func(t *testing.T) {
		f := gcRegistryFixture(t)
		gcCollectSetListing(t, nil, nil)
		gcCollectOriginMain(t, f)
		wt := gcCollectAddWorktree(t, f, "race2-wt", "")
		old := gcCollectBeforeRemoveHook
		ran := false
		gcCollectBeforeRemoveHook = func(path string) {
			if path != wt || ran {
				return
			}
			ran = true
			if err := os.WriteFile(filepath.Join(wt, "late.txt"), []byte("dirty now\n"), 0o600); err != nil {
				t.Error(err)
			}
		}
		t.Cleanup(func() { gcCollectBeforeRemoveHook = old })

		code, out, errOut := f.run(t, f.env, "gc", "--yes")
		if !ran {
			t.Fatal("the before-remove hook never ran")
		}
		want := "gc: collect: kept worktree " + wt + " (dirty)\n"
		if code != 0 || !strings.Contains(out, want) {
			t.Fatalf("code=%d out=%q err=%q; want %q", code, out, errOut, want)
		}
		if _, err := os.Lstat(wt); err != nil {
			t.Fatalf("the dirtied worktree was removed: %v", err)
		}
		if rows := gcCollectWorktreeRows(t, f); len(rows) != 1 {
			t.Fatalf("rows=%#v; want the line kept", rows)
		}
	})
}

// gcCollectSetFailedListing swaps in a listing whose read failed.
func gcCollectSetFailedListing(t *testing.T) {
	t.Helper()
	old := gcCollectListingHook
	gcCollectListingHook = func(transport.Services) gcCollectListing {
		return gcCollectListing{}
	}
	t.Cleanup(func() { gcCollectListingHook = old })
}

// F1: gc run from a repository subdirectory (or through a symlinked
// spelling of the root) still scopes the registry reads and drops by
// the resolved project root: the registered worktree and tmp row are
// listed, removed under --yes, and their lines dropped.
func TestSoh581SubdirCwdCollects(t *testing.T) {
	register := func(t *testing.T, f *copiesFixture) (wt, dir string) {
		t.Helper()
		gcCollectOriginMain(t, f)
		wt = gcCollectAddWorktree(t, f, "subdir-wt", "")
		dir = filepath.Join(f.repo, ".tmp", "subdir-task")
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		if _, err := core.UpsertTmp(f.stateDir(t), f.repo, core.TmpRow{Path: dir, Owner: "-", Pane: "t-gone", Created: "2026-01-01T00:00:00Z"}); err != nil {
			t.Fatal(err)
		}
		return wt, dir
	}

	t.Run("worktree and tmp from a subdirectory", func(t *testing.T) {
		f := gcRegistryFixture(t)
		gcCollectSetListing(t, nil, nil)
		wt, dir := register(t, f)
		sub := filepath.Join(f.repo, "sub", "dir")
		if err := os.MkdirAll(sub, 0o700); err != nil {
			t.Fatal(err)
		}
		f.cwd = sub

		code, out, errOut := f.run(t, f.env, "gc")
		if code != 0 || !strings.Contains(out, "gc: collect: would remove worktree "+wt+"\n") || !strings.Contains(out, "gc: collect: would remove tmp "+dir+"\n") {
			code2, out2, err2 := f.run(t, f.env, "gc", "--yes")
			t.Fatalf("code=%d out=%q err=%q (yes: code=%d out=%q err=%q); want both would-remove lines from a subdirectory cwd", code, out, errOut, code2, out2, err2)
		}
		code, out, errOut = f.run(t, f.env, "gc", "--yes")
		if code != 0 || !strings.Contains(out, "gc: collect: removed worktree "+wt+"\n") || !strings.Contains(out, "gc: collect: removed tmp "+dir+"\n") {
			t.Fatalf("code=%d out=%q err=%q; want both removed lines from a subdirectory cwd", code, out, errOut)
		}
		for _, path := range []string{wt, dir} {
			if _, err := os.Lstat(path); !os.IsNotExist(err) {
				t.Fatalf("%s still there (err %v)", path, err)
			}
		}
		if rows, _, err := core.ReadWorktrees(f.stateDir(t), f.repo); err != nil || len(rows) != 0 {
			t.Fatalf("worktree rows=%#v err=%v; want the line dropped", rows, err)
		}
		if rows, _, err := core.ReadTmps(f.stateDir(t), f.repo); err != nil || len(rows) != 0 {
			t.Fatalf("tmp rows=%#v err=%v; want the line dropped", rows, err)
		}
	})

	t.Run("symlinked root spelling", func(t *testing.T) {
		if runtime.GOOS == "windows" {
			t.Skip("symlink creation needs privilege on windows")
		}
		f := gcRegistryFixture(t)
		gcCollectSetListing(t, nil, nil)
		wt, _ := register(t, f)
		sub := filepath.Join(f.repo, "sub", "dir")
		if err := os.MkdirAll(sub, 0o700); err != nil {
			t.Fatal(err)
		}
		link := filepath.Join(f.root, "linkrepo")
		if err := os.Symlink(f.repo, link); err != nil {
			t.Fatal(err)
		}
		f.cwd = filepath.Join(link, "sub", "dir")

		code, out, errOut := f.run(t, f.env, "gc", "--yes")
		if code != 0 || !strings.Contains(out, "gc: collect: removed worktree "+wt+"\n") {
			t.Fatalf("code=%d out=%q err=%q; want the worktree removed through a symlinked root spelling", code, out, errOut)
		}
	})
}

// F1 (sweep): the baseline registry sweep also scopes by the resolved
// project root, so gone lines are reported from a subdirectory cwd.
func TestSoh581RegistrySweepFromSubdir(t *testing.T) {
	f := gcRegistryFixture(t)
	gcCollectSetListing(t, nil, nil)
	gone := filepath.Join(f.repo, ".tmp", "gone-task")
	if err := os.MkdirAll(gone, 0o700); err != nil {
		t.Fatal(err)
	}
	gcRegistryRegisterTmp(t, f, gone)
	if err := os.RemoveAll(gone); err != nil {
		t.Fatal(err)
	}
	sub := filepath.Join(f.repo, "sub", "dir")
	if err := os.MkdirAll(sub, 0o700); err != nil {
		t.Fatal(err)
	}
	f.cwd = sub

	code, out, errOut := f.run(t, f.env, "gc", "--yes")
	want := "gc: registry: dropped tmp line " + gone + " (path is gone)\n"
	if code != 0 || !strings.Contains(out, want) {
		t.Fatalf("code=%d out=%q err=%q; want %q from a subdirectory cwd", code, out, errOut, want)
	}
}

// F2/F3a: a failed listing lists candidates as kept with the reason,
// for a clean merged worktree and for every "-"-owner tmp pane shape;
// the unverified pane stays an unlisted skip.
func TestSoh581ListingFailureKept(t *testing.T) {
	t.Run("worktree", func(t *testing.T) {
		f := gcRegistryFixture(t)
		gcCollectSetFailedListing(t)
		gcCollectOriginMain(t, f)
		wt := gcCollectAddWorktree(t, f, "unlisted-wt", "")
		want := "gc: collect: kept worktree " + wt + " (could not check the live terminals)\n"
		for _, args := range [][]string{{"gc"}, {"gc", "--yes"}} {
			code, out, errOut := f.run(t, f.env, args...)
			if code != 0 || !strings.Contains(out, want) {
				t.Fatalf("args=%v code=%d out=%q err=%q; want %q", args, code, out, errOut, want)
			}
			if _, err := os.Lstat(wt); err != nil {
				t.Fatalf("args=%v: the worktree was removed on a failed listing: %v", args, err)
			}
		}
	})

	for name, pane := range map[string]string{"pane id": "t-gone", "empty pane": "", "dash pane": "-"} {
		t.Run("tmp "+name, func(t *testing.T) {
			f := gcRegistryFixture(t)
			gcCollectSetFailedListing(t)
			dir := filepath.Join(f.repo, ".tmp", "listed-fail-task")
			if err := os.MkdirAll(dir, 0o700); err != nil {
				t.Fatal(err)
			}
			if _, err := core.UpsertTmp(f.stateDir(t), f.cwd, core.TmpRow{Path: dir, Owner: "-", Pane: pane, Created: "2026-01-01T00:00:00Z"}); err != nil {
				t.Fatal(err)
			}
			want := "gc: collect: kept tmp " + dir + " (could not check the live terminals)\n"
			for _, args := range [][]string{{"gc"}, {"gc", "--yes"}} {
				code, out, errOut := f.run(t, f.env, args...)
				if code != 0 || !strings.Contains(out, want) {
					t.Fatalf("args=%v code=%d out=%q err=%q; want %q", args, code, out, errOut, want)
				}
				if _, err := os.Lstat(dir); err != nil {
					t.Fatalf("args=%v: the task dir was removed on a failed listing: %v", args, err)
				}
			}
		})
	}

	t.Run("tmp unverified pane stays unlisted", func(t *testing.T) {
		f := gcRegistryFixture(t)
		gcCollectSetFailedListing(t)
		dir := filepath.Join(f.repo, ".tmp", "unverified-task")
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		if _, err := core.UpsertTmp(f.stateDir(t), f.cwd, core.TmpRow{Path: dir, Owner: "-", Pane: registrantUnverifiedPane, Created: "2026-01-01T00:00:00Z"}); err != nil {
			t.Fatal(err)
		}
		code, out, errOut := f.run(t, f.env, "gc", "--yes")
		if code != 0 || strings.Contains(out, "collect:") || strings.Contains(out, dir) {
			t.Fatalf("code=%d out=%q err=%q; want the unverified row unlisted", code, out, errOut)
		}
		if _, err := os.Lstat(dir); err != nil {
			t.Fatalf("the unverified task dir was removed: %v", err)
		}
	})
}

// F3b: a named-owner tmp row follows the roster owner's state: gone is
// collected, a working owner is kept with its reason.
func TestSoh581NamedOwnerTmp(t *testing.T) {
	setup := func(t *testing.T, rules []fakecli.Rule) (*copiesFixture, string) {
		t.Helper()
		f := newCopiesFixture(t, rules)
		f.stateDir(t)
		f.writeRoster(t, copiesRosterRow("worker", "p-worker"))
		gcCollectSetListing(t, nil, nil)
		dir := filepath.Join(f.repo, ".tmp", "named-task")
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		if _, err := core.UpsertTmp(f.stateDir(t), f.cwd, core.TmpRow{Path: dir, Owner: "worker", Pane: "p-worker", Created: "2026-01-01T00:00:00Z"}); err != nil {
			t.Fatal(err)
		}
		return f, dir
	}

	t.Run("gone owner collected", func(t *testing.T) {
		f, dir := setup(t, []fakecli.Rule{{Argv: []string{"agent", "get", "worker"}, Stderr: agentGoneJSON, Code: 1}})
		code, out, errOut := f.run(t, f.env, "gc")
		if code != 0 || !strings.Contains(out, "gc: collect: would remove tmp "+dir+"\n") {
			t.Fatalf("code=%d out=%q err=%q; want the would-remove line for a gone named owner", code, out, errOut)
		}
		code, out, errOut = f.run(t, f.env, "gc", "--yes")
		if code != 0 || !strings.Contains(out, "gc: collect: removed tmp "+dir+"\n") {
			t.Fatalf("code=%d out=%q err=%q; want the removed line for a gone named owner", code, out, errOut)
		}
		if _, err := os.Lstat(dir); !os.IsNotExist(err) {
			t.Fatalf("task dir still there (err %v)", err)
		}
		if rows, _, err := core.ReadTmps(f.stateDir(t), f.repo); err != nil || len(rows) != 0 {
			t.Fatalf("rows=%#v err=%v; want the line dropped", rows, err)
		}
	})

	t.Run("working owner kept", func(t *testing.T) {
		f, dir := setup(t, []fakecli.Rule{{Argv: []string{"agent", "get", "worker"}, Stdout: agentIdleJSON}})
		want := "gc: collect: kept tmp " + dir + " (its owning session is live)\n"
		for _, args := range [][]string{{"gc"}, {"gc", "--yes"}} {
			code, out, errOut := f.run(t, f.env, args...)
			if code != 0 || !strings.Contains(out, want) {
				t.Fatalf("args=%v code=%d out=%q err=%q; want %q", args, code, out, errOut, want)
			}
			if _, err := os.Lstat(dir); err != nil {
				t.Fatalf("args=%v: the working owner's task dir was removed: %v", args, err)
			}
		}
	})
}

// F3c: inside one --yes run, removeTmp rechecks before removing: a
// terminal that starts working inside the task dir keeps it.
func TestSoh581TmpRecheckInsideYesRun(t *testing.T) {
	f := gcRegistryFixture(t)
	dir := filepath.Join(f.repo, ".tmp", "recheck-task")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := core.UpsertTmp(f.stateDir(t), f.cwd, core.TmpRow{Path: dir, Owner: "-", Pane: "t-gone", Created: "2026-01-01T00:00:00Z"}); err != nil {
		t.Fatal(err)
	}
	calls := 0
	old := gcCollectListingHook
	gcCollectListingHook = func(transport.Services) gcCollectListing {
		calls++
		if calls == 1 {
			return gcCollectListing{panes: map[string]bool{}, ok: true}
		}
		return gcCollectListing{panes: map[string]bool{}, cwds: []string{dir}, ok: true}
	}
	t.Cleanup(func() { gcCollectListingHook = old })

	code, out, errOut := f.run(t, f.env, "gc", "--yes")
	want := "gc: collect: kept tmp " + dir + " (a live terminal works inside it)\n"
	if code != 0 || !strings.Contains(out, want) {
		t.Fatalf("code=%d out=%q err=%q; want %q", code, out, errOut, want)
	}
	if calls < 2 {
		t.Fatalf("listing calls=%d; want the recheck refresh inside the --yes run", calls)
	}
	if _, err := os.Lstat(dir); err != nil {
		t.Fatalf("the task dir was removed despite the recheck: %v", err)
	}
	if rows := gcCollectTmpRows(t, f); len(rows) != 1 {
		t.Fatalf("rows=%#v; want the line kept", rows)
	}
}

// gcCollectFakeWindow answers an empty but valid pane list: the legacy
// pane list failing silently shape (F4).
type gcCollectFakeWindow struct {
	transport.Window
	panes []transport.View
}

func (w gcCollectFakeWindow) ListPanes(context.Context, transport.Scope, transport.Call) transport.Reply[[]transport.View] {
	panes := w.panes
	if panes == nil {
		panes = []transport.View{}
	}
	return transport.Reply[[]transport.View]{Value: panes, Valid: true}
}

// gcCollectFakeTransport answers the runtime listing with one terminal
// whose pane the empty pane list does not name.
type gcCollectFakeTransport struct {
	transport.Transport
	terminals []transport.Terminal
}

func (svc gcCollectFakeTransport) List(context.Context, transport.Scope, transport.Call) transport.Reply[[]transport.Terminal] {
	return transport.Reply[[]transport.Terminal]{Value: svc.terminals, Valid: true}
}

// F4: when the pane list silently reads empty, the runtime listing's
// PaneID still proves the "-" owner's pane live, so its task dir is
// kept instead of collected on absence.
func TestSoh581LegacyEmptyPaneListKeepsLiveOwner(t *testing.T) {
	f := gcRegistryFixture(t)
	dir := filepath.Join(f.repo, ".tmp", "legacy-live-task")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	// The pane list holds another pane but not the owner's: the runtime
	// leg's PaneID is the only proof the owner's pane is live.
	svc := transport.Services{
		Window: gcCollectFakeWindow{panes: []transport.View{{PaneID: "t-other"}}},
		Runtime: gcCollectFakeTransport{terminals: []transport.Terminal{{
			Target: transport.Target{ID: "worker"},
			PaneID: "t-live",
			Cwd:    f.repo,
		}}},
	}
	listing := gcCollectListingFor(svc)
	if !listing.ok || !listing.panes["t-live"] {
		t.Fatalf("listing=%#v; want ok with the runtime PaneID proven live", listing)
	}
	ctx := &gcCollectCtx{sd: f.stateDir(t), root: f.repo, listing: listing}
	verdict, reason := ctx.evaluateTmp(core.TmpRow{Path: dir, Owner: "-", Pane: "t-live"})
	if verdict != gcCollectKept || reason != "its owning session is live" {
		t.Fatalf("verdict=%d reason=%q; want kept (its owning session is live)", verdict, reason)
	}
}

// F4 variant: the runtime terminal carries no pane id. The empty pane
// list beside a live terminal is inconsistent, so the listing as a
// whole is unproved and the candidate is kept on that reason.
func TestSoh581LegacyEmptyPaneListInconsistentFailsListing(t *testing.T) {
	f := gcRegistryFixture(t)
	dir := filepath.Join(f.repo, ".tmp", "legacy-live-task")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	svc := transport.Services{
		Window: gcCollectFakeWindow{},
		Runtime: gcCollectFakeTransport{terminals: []transport.Terminal{{
			Target: transport.Target{ID: "worker"},
			Cwd:    f.repo,
		}}},
	}
	listing := gcCollectListingFor(svc)
	if listing.ok {
		t.Fatalf("listing=%#v; want a failed listing when live terminals sit beside an empty pane list", listing)
	}
	ctx := &gcCollectCtx{sd: f.stateDir(t), root: f.repo, listing: listing}
	verdict, reason := ctx.evaluateTmp(core.TmpRow{Path: dir, Owner: "-", Pane: "t-live"})
	if verdict != gcCollectKept || reason != "could not check the live terminals" {
		t.Fatalf("verdict=%d reason=%q; want kept (could not check the live terminals)", verdict, reason)
	}
}
