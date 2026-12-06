package cli

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/testutil/fakecli"
)

// The SOH-581b registry sweep of gc: tmp.tsv and worktrees.tsv lines whose
// path is gone leave the registry, every other line stays, and the step
// never changes gc's exit code.

// gcRegistryFixture is a copies fixture with its state dir created, where
// the registries live.
func gcRegistryFixture(t *testing.T) *copiesFixture {
	t.Helper()
	f := newCopiesFixture(t, []fakecli.Rule{})
	f.stateDir(t)
	return f
}

func gcRegistryRegisterTmp(t *testing.T, f *copiesFixture, path string) {
	t.Helper()
	warnings, err := core.UpsertTmp(f.stateDir(t), f.cwd, core.TmpRow{Path: path, Owner: "worker", Pane: "p-worker", Created: "2026-01-01T00:00:00Z"})
	if err != nil || len(warnings) != 0 {
		t.Fatalf("UpsertTmp(%s): warnings=%v err=%v", path, warnings, err)
	}
}

func gcRegistryRegisterWorktree(t *testing.T, f *copiesFixture, path string) {
	t.Helper()
	warnings, err := core.UpsertWorktree(f.stateDir(t), f.cwd, core.WorktreeRow{Path: path, Owner: "worker", Pane: "p-worker", Created: "2026-01-01T00:00:00Z", Branch: "", Base: "HEAD"})
	if err != nil || len(warnings) != 0 {
		t.Fatalf("UpsertWorktree(%s): warnings=%v err=%v", path, warnings, err)
	}
}

// TestGcRegistryGoneLineIsReportedThenDropped covers the gone-path rule of
// both registries: without --yes the line is only reported and the registry
// file stays byte-identical; with --yes the line leaves the registry. The
// live tmp line proves the sweep drops only the gone path.
func TestGcRegistryGoneLineIsReportedThenDropped(t *testing.T) {
	t.Run("tmp", func(t *testing.T) {
		f := gcRegistryFixture(t)
		sd := f.stateDir(t)
		gone := filepath.Join(f.repo, ".tmp", "gone-task")
		live := filepath.Join(f.repo, ".tmp", "live-task")
		if err := os.MkdirAll(gone, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(live, 0o700); err != nil {
			t.Fatal(err)
		}
		gcRegistryRegisterTmp(t, f, gone)
		gcRegistryRegisterTmp(t, f, live)
		before, err := os.ReadFile(core.TmpFile(sd))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.RemoveAll(gone); err != nil {
			t.Fatal(err)
		}

		code, out, errOut := f.run(t, f.env, "gc")
		want := "gc: registry: would drop tmp line " + gone + " (path is gone)\n"
		if code != 0 || !strings.Contains(out, want) {
			t.Fatalf("code=%d out=%q err=%q; want %q", code, out, errOut, want)
		}
		if strings.Contains(out, live) {
			t.Fatalf("out=%q; want no line for the live path", out)
		}
		after, err := os.ReadFile(core.TmpFile(sd))
		if err != nil || string(after) != string(before) {
			t.Fatalf("the dry run rewrote the registry: got %q, want %q (err %v)", after, before, err)
		}
		rows, _, err := core.ReadTmps(sd, f.cwd)
		if err != nil || len(rows) != 2 {
			t.Fatalf("rows=%#v err=%v; want both lines kept in the dry run", rows, err)
		}

		code, out, errOut = f.run(t, f.env, "gc", "--yes")
		want = "gc: registry: dropped tmp line " + gone + " (path is gone)\n"
		if code != 0 || !strings.Contains(out, want) {
			t.Fatalf("code=%d out=%q err=%q; want %q", code, out, errOut, want)
		}
		rows, _, err = core.ReadTmps(sd, f.cwd)
		if err != nil || len(rows) != 1 || rows[0].Path != live {
			t.Fatalf("rows=%#v err=%v; want only the live line left", rows, err)
		}
	})

	t.Run("worktree", func(t *testing.T) {
		f := gcRegistryFixture(t)
		sd := f.stateDir(t)
		gone := filepath.Join(f.repo, ".worktrees", "gone-wt")
		live := filepath.Join(f.repo, ".worktrees", "live-wt")
		if err := os.MkdirAll(gone, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(live, 0o700); err != nil {
			t.Fatal(err)
		}
		gcRegistryRegisterWorktree(t, f, gone)
		gcRegistryRegisterWorktree(t, f, live)
		before, err := os.ReadFile(core.WorktreesFile(sd))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.RemoveAll(gone); err != nil {
			t.Fatal(err)
		}

		code, out, errOut := f.run(t, f.env, "gc")
		want := "gc: registry: would drop worktree line " + gone + " (path is gone)\n"
		if code != 0 || !strings.Contains(out, want) {
			t.Fatalf("code=%d out=%q err=%q; want %q", code, out, errOut, want)
		}
		if strings.Contains(out, live) {
			t.Fatalf("out=%q; want no line for the live path", out)
		}
		after, err := os.ReadFile(core.WorktreesFile(sd))
		if err != nil || string(after) != string(before) {
			t.Fatalf("the dry run rewrote the registry: got %q, want %q (err %v)", after, before, err)
		}
		rows, _, err := core.ReadWorktrees(sd, f.cwd)
		if err != nil || len(rows) != 2 {
			t.Fatalf("rows=%#v err=%v; want both lines kept in the dry run", rows, err)
		}

		code, out, errOut = f.run(t, f.env, "gc", "--yes")
		want = "gc: registry: dropped worktree line " + gone + " (path is gone)\n"
		if code != 0 || !strings.Contains(out, want) {
			t.Fatalf("code=%d out=%q err=%q; want %q", code, out, errOut, want)
		}
		rows, _, err = core.ReadWorktrees(sd, f.cwd)
		if err != nil || len(rows) != 1 || rows[0].Path != live {
			t.Fatalf("rows=%#v err=%v; want only the live line left", rows, err)
		}
	})
}

// TestGcRegistryKeepsExistingLines proves a path that exists is always
// kept, empty or not, in both modes and in both registries.
func TestGcRegistryKeepsExistingLines(t *testing.T) {
	f := gcRegistryFixture(t)
	sd := f.stateDir(t)
	live := filepath.Join(f.repo, ".tmp", "live-task")
	empty := filepath.Join(f.repo, ".tmp", "empty-task")
	if err := os.MkdirAll(live, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(live, "a.txt"), []byte("0"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(empty, 0o700); err != nil {
		t.Fatal(err)
	}
	gcRegistryRegisterTmp(t, f, live)
	gcRegistryRegisterTmp(t, f, empty)
	wt := filepath.Join(f.repo, ".worktrees", "keep-wt")
	if err := os.MkdirAll(wt, 0o700); err != nil {
		t.Fatal(err)
	}
	gcRegistryRegisterWorktree(t, f, wt)

	for _, args := range [][]string{{"gc"}, {"gc", "--yes"}} {
		code, out, errOut := f.run(t, f.env, args...)
		if code != 0 {
			t.Fatalf("args=%v code=%d out=%q err=%q", args, code, out, errOut)
		}
		if strings.Contains(out, "gc: registry:") {
			t.Fatalf("args=%v out=%q; want no registry line for existing paths", args, out)
		}
		tmpRows, _, err := core.ReadTmps(sd, f.cwd)
		if err != nil || len(tmpRows) != 2 {
			t.Fatalf("args=%v rows=%#v err=%v; want both tmp lines kept", args, tmpRows, err)
		}
		wtRows, _, err := core.ReadWorktrees(sd, f.cwd)
		if err != nil || len(wtRows) != 1 {
			t.Fatalf("args=%v rows=%#v err=%v; want the worktree line kept", args, wtRows, err)
		}
	}
}

// TestGcRegistryKeepsLineOnOtherStatError covers the rule that only
// fs.ErrNotExist drops a line: any other Lstat error keeps the line and
// warns through the friction log, in both modes and in both registries.
// The hook replaces the stat so the error shape is deterministic on every
// platform (the package's swap-hook pattern, as gcBeforeBatchHook and
// worktreeProcessCwds).
func TestGcRegistryKeepsLineOnOtherStatError(t *testing.T) {
	f := gcRegistryFixture(t)
	sd := f.stateDir(t)
	tmp := filepath.Join(f.repo, ".tmp", "blocked-task")
	wt := filepath.Join(f.repo, ".worktrees", "blocked-wt")
	gcRegistryRegisterTmp(t, f, tmp)
	gcRegistryRegisterWorktree(t, f, wt)

	old := gcLstatHook
	gcLstatHook = func(path string) (os.FileInfo, error) {
		return nil, &fs.PathError{Op: "lstat", Path: path, Err: os.ErrPermission}
	}
	t.Cleanup(func() { gcLstatHook = old })

	for _, args := range [][]string{{"gc"}, {"gc", "--yes"}} {
		code, out, errOut := f.run(t, f.env, args...)
		if code != 0 {
			t.Fatalf("args=%v code=%d out=%q err=%q", args, code, out, errOut)
		}
		if strings.Contains(out, "gc: registry:") {
			t.Fatalf("args=%v out=%q; want no drop report for a kept line", args, out)
		}
		if !strings.Contains(errOut, "soho: warning:") ||
			!strings.Contains(errOut, tmp) || !strings.Contains(errOut, "the tmp line was kept") ||
			!strings.Contains(errOut, wt) || !strings.Contains(errOut, "the worktree line was kept") {
			t.Fatalf("args=%v err=%q; want the warning naming both kept paths", args, errOut)
		}
		tmpRows, _, err := core.ReadTmps(sd, f.cwd)
		if err != nil || len(tmpRows) != 1 || tmpRows[0].Path != tmp {
			t.Fatalf("args=%v rows=%#v err=%v; want the tmp line kept", args, tmpRows, err)
		}
		wtRows, _, err := core.ReadWorktrees(sd, f.cwd)
		if err != nil || len(wtRows) != 1 || wtRows[0].Path != wt {
			t.Fatalf("args=%v rows=%#v err=%v; want the worktree line kept", args, wtRows, err)
		}
	}
}

// TestGcRegistryMissingRegistryPrintsNothing covers the registries that do
// not exist yet: gc prints no registry line, does not fail and never
// creates the files.
func TestGcRegistryMissingRegistryPrintsNothing(t *testing.T) {
	f := gcRegistryFixture(t)
	sd := f.stateDir(t)
	for _, args := range [][]string{{"gc"}, {"gc", "--yes"}} {
		code, out, errOut := f.run(t, f.env, args...)
		if code != 0 {
			t.Fatalf("args=%v code=%d out=%q err=%q", args, code, out, errOut)
		}
		if strings.Contains(out, "gc: registry:") || errOut != "" {
			t.Fatalf("args=%v out=%q err=%q; want silence for a missing registry", args, out, errOut)
		}
		if !strings.Contains(out, "nothing to remove") {
			t.Fatalf("args=%v out=%q; want the closing line with no registry activity", args, out)
		}
		for _, file := range []string{core.TmpFile(sd), core.WorktreesFile(sd)} {
			if _, err := os.Lstat(file); !errors.Is(err, fs.ErrNotExist) {
				t.Fatalf("args=%v: %s exists (err %v); want the sweep to create nothing", args, file, err)
			}
		}
	}
}

// TestGcRegistryNowriteSkipsTheSweep proves the read-only gate: a NOWRITE
// gc with a gone line reports nothing and leaves the registry untouched,
// because the sweep locks and a lock is a write.
func TestGcRegistryNowriteSkipsTheSweep(t *testing.T) {
	f := gcRegistryFixture(t)
	sd := f.stateDir(t)
	gone := filepath.Join(f.repo, ".tmp", "gone-task")
	if err := os.MkdirAll(gone, 0o700); err != nil {
		t.Fatal(err)
	}
	gcRegistryRegisterTmp(t, f, gone)
	before, err := os.ReadFile(core.TmpFile(sd))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(gone); err != nil {
		t.Fatal(err)
	}

	env := platform.Env{}
	for k, v := range f.env {
		env[k] = v
	}
	env["SOHO_NOWRITE"] = "1"
	code, out, errOut := f.run(t, env, "gc")
	if code != 0 || errOut != "" {
		t.Fatalf("code=%d out=%q err=%q", code, out, errOut)
	}
	if strings.Contains(out, "gc: registry:") {
		t.Fatalf("out=%q; want no registry line under SOHO_NOWRITE", out)
	}
	after, err := os.ReadFile(core.TmpFile(sd))
	if err != nil || string(after) != string(before) {
		t.Fatalf("the sweep ran under SOHO_NOWRITE: got %q, want %q (err %v)", after, before, err)
	}
	if _, err := os.Lstat(filepath.Join(sd, "tmp.tsv.lock")); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("tmp.tsv.lock left behind (err %v); want no lock under SOHO_NOWRITE", err)
	}
}

// TestGcRegistryClosingLineWeighsActivity covers review F1: with a reported
// or dropped registry line and no other candidate, gc must not also close
// with "nothing to remove" — that closing line would contradict the step's
// own lines. With no registry activity the closing line stays as before.
func TestGcRegistryClosingLineWeighsActivity(t *testing.T) {
	t.Run("gone tmp line suppresses nothing to remove", func(t *testing.T) {
		f := gcRegistryFixture(t)
		gone := filepath.Join(f.repo, ".tmp", "gone-task")
		if err := os.MkdirAll(gone, 0o700); err != nil {
			t.Fatal(err)
		}
		gcRegistryRegisterTmp(t, f, gone)
		if err := os.RemoveAll(gone); err != nil {
			t.Fatal(err)
		}

		code, out, errOut := f.run(t, f.env, "gc")
		if code != 0 || errOut != "" {
			t.Fatalf("code=%d out=%q err=%q", code, out, errOut)
		}
		if !strings.Contains(out, "gc: registry: would drop tmp line "+gone+" (path is gone)") {
			t.Fatalf("out=%q; want the would-drop line", out)
		}
		if strings.Contains(out, "nothing to remove") {
			t.Fatalf("out=%q; the dry run must not close with nothing to remove after reporting a line", out)
		}

		code, out, errOut = f.run(t, f.env, "gc", "--yes")
		if code != 0 || errOut != "" {
			t.Fatalf("code=%d out=%q err=%q", code, out, errOut)
		}
		if !strings.Contains(out, "gc: registry: dropped tmp line "+gone+" (path is gone)") {
			t.Fatalf("out=%q; want the dropped line", out)
		}
		if strings.Contains(out, "nothing to remove") {
			t.Fatalf("out=%q; --yes must not close with nothing to remove after dropping a line", out)
		}
	})

	t.Run("gone worktree line suppresses nothing to remove", func(t *testing.T) {
		f := gcRegistryFixture(t)
		gone := filepath.Join(f.repo, ".worktrees", "gone-wt")
		if err := os.MkdirAll(gone, 0o700); err != nil {
			t.Fatal(err)
		}
		gcRegistryRegisterWorktree(t, f, gone)
		if err := os.RemoveAll(gone); err != nil {
			t.Fatal(err)
		}

		code, out, errOut := f.run(t, f.env, "gc")
		if code != 0 || errOut != "" {
			t.Fatalf("code=%d out=%q err=%q", code, out, errOut)
		}
		if !strings.Contains(out, "gc: registry: would drop worktree line "+gone+" (path is gone)") {
			t.Fatalf("out=%q; want the would-drop line", out)
		}
		if strings.Contains(out, "nothing to remove") {
			t.Fatalf("out=%q; the dry run must not close with nothing to remove after reporting a line", out)
		}

		code, out, errOut = f.run(t, f.env, "gc", "--yes")
		if code != 0 || errOut != "" {
			t.Fatalf("code=%d out=%q err=%q", code, out, errOut)
		}
		if !strings.Contains(out, "gc: registry: dropped worktree line "+gone+" (path is gone)") {
			t.Fatalf("out=%q; want the dropped line", out)
		}
		if strings.Contains(out, "nothing to remove") {
			t.Fatalf("out=%q; --yes must not close with nothing to remove after dropping a line", out)
		}
	})

	t.Run("no gone lines keeps nothing to remove", func(t *testing.T) {
		f := gcRegistryFixture(t)
		live := filepath.Join(f.repo, ".tmp", "live-task")
		if err := os.MkdirAll(live, 0o700); err != nil {
			t.Fatal(err)
		}
		gcRegistryRegisterTmp(t, f, live)
		wt := filepath.Join(f.repo, ".worktrees", "keep-wt")
		if err := os.MkdirAll(wt, 0o700); err != nil {
			t.Fatal(err)
		}
		gcRegistryRegisterWorktree(t, f, wt)

		for _, args := range [][]string{{"gc"}, {"gc", "--yes"}} {
			code, out, errOut := f.run(t, f.env, args...)
			if code != 0 || errOut != "" {
				t.Fatalf("args=%v code=%d out=%q err=%q", args, code, out, errOut)
			}
			if strings.Contains(out, "gc: registry:") {
				t.Fatalf("args=%v out=%q; want no registry line for existing paths", args, out)
			}
			if !strings.Contains(out, "nothing to remove") {
				t.Fatalf("args=%v out=%q; want the closing line as before with no registry activity", args, out)
			}
		}
	})
}
