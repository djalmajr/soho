package cli

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/platform"
)

// writePrepareLogFixture creates the prepare log mutation-copy --prepare
// leaves for root, under <stateDir>/prepare/, and returns its path.
func writePrepareLogFixture(t *testing.T, sd, root string) string {
	t.Helper()
	dir := filepath.Join(sd, "prepare")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, MutationCopyPrepareLogName(root))
	if err := os.WriteFile(path, []byte("prepare output\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func assertAbsent(t *testing.T, path string) {
	t.Helper()
	if _, err := os.Lstat(path); !os.IsNotExist(err) {
		t.Fatalf("%s still there (err=%v)", path, err)
	}
}

func assertPresent(t *testing.T, path string) {
	t.Helper()
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("%s missing: %v", path, err)
	}
}

// SOH-691 part B (E5): gc --yes removes a copy's prepare log with the
// copy, and keeps it when the copy stays.
func TestGcRemovesPrepareLogWithItsCopy(t *testing.T) {
	t.Run("removed copy takes its log", func(t *testing.T) {
		f := gcGuardFixture(t)
		copyPath := filepath.Join(f.tmp, "old-copy")
		if err := os.MkdirAll(copyPath, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(copyPath, "data"), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
		f.writeCopies(t, []core.CopyRow{{Path: copyPath, Owner: "ghost", Pane: "-", Created: core.FrictionISO(platform.Now().Add(-3 * time.Hour)), Source: "-", Origin: "mutation-copy"}})
		log := writePrepareLogFixture(t, f.stateDir(t), copyPath)
		code, out, errOut := f.run(t, f.env, "gc", "--yes")
		if code != 0 || errOut != "" {
			t.Fatalf("code=%d out=%q err=%q", code, out, errOut)
		}
		assertAbsent(t, copyPath)
		assertAbsent(t, log)
		// A second run without any log stays silent and succeeds.
		code, _, _ = f.run(t, f.env, "gc", "--yes")
		if code != 0 {
			t.Fatalf("second gc code=%d", code)
		}
	})
	t.Run("failed removal keeps copy and log", func(t *testing.T) {
		f := gcGuardFixture(t)
		copyPath := filepath.Join(f.tmp, "old-copy")
		if err := os.MkdirAll(copyPath, 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(copyPath, "data"), []byte("x"), 0600); err != nil {
			t.Fatal(err)
		}
		f.writeCopies(t, []core.CopyRow{{Path: copyPath, Owner: "ghost", Pane: "-", Created: core.FrictionISO(platform.Now().Add(-3 * time.Hour)), Source: "-", Origin: "mutation-copy"}})
		log := writePrepareLogFixture(t, f.stateDir(t), copyPath)
		hidden := filepath.Join(f.root, "tmp-hidden")
		swapped := false
		oldHook := removeCopyHook
		t.Cleanup(func() { removeCopyHook = oldHook })
		removeCopyHook = func(path string) {
			if swapped || path != copyPath {
				return
			}
			swapped = true
			if err := os.Rename(f.tmp, hidden); err != nil {
				t.Error(err)
			}
			if err := os.MkdirAll(f.tmp, 0700); err != nil {
				t.Error(err)
			}
		}
		code, out, errOut := f.run(t, f.env, "gc", "--yes")
		if code != 0 || errOut != "" || !strings.Contains(out, "kept "+copyPath+" (changed after the check)\n") {
			t.Fatalf("code=%d out=%q err=%q", code, out, errOut)
		}
		if !swapped {
			t.Fatal("the parent-swap hook never ran")
		}
		assertPresent(t, filepath.Join(hidden, "old-copy", "data"))
		assertPresent(t, log)
		if rows := f.copiesRows(t); len(rows) != 1 || rows[0].Path != copyPath {
			t.Fatalf("registry rows=%#v; want the copy line to remain", rows)
		}
	})
	t.Run("kept copy keeps its log", func(t *testing.T) {
		f := gcGuardFixture(t)
		copyPath := filepath.Join(f.tmp, "git-copy")
		if err := os.MkdirAll(filepath.Join(copyPath, ".git"), 0o700); err != nil {
			t.Fatal(err)
		}
		f.writeCopies(t, []core.CopyRow{{Path: copyPath, Owner: "ghost", Pane: "-", Created: core.FrictionISO(platform.Now().Add(-3 * time.Hour)), Source: "-", Origin: "mutation-copy"}})
		log := writePrepareLogFixture(t, f.stateDir(t), copyPath)
		code, _, errOut := f.run(t, f.env, "gc", "--yes")
		if code != 0 || errOut != "" {
			t.Fatalf("code=%d err=%q", code, errOut)
		}
		assertPresent(t, copyPath)
		assertPresent(t, log)
	})
	t.Run("a symlinked log is not followed out of prepare", func(t *testing.T) {
		if runtime.GOOS == "windows" {
			t.Skip("symlinks need elevation on Windows without developer mode")
		}
		f := gcGuardFixture(t)
		copyPath := filepath.Join(f.tmp, "old-copy")
		if err := os.MkdirAll(copyPath, 0o700); err != nil {
			t.Fatal(err)
		}
		f.writeCopies(t, []core.CopyRow{{Path: copyPath, Owner: "ghost", Pane: "-", Created: core.FrictionISO(platform.Now().Add(-3 * time.Hour)), Source: "-", Origin: "mutation-copy"}})
		log := writePrepareLogFixture(t, f.stateDir(t), copyPath)
		outside := filepath.Join(f.tmp, "outside-target.txt")
		if err := os.WriteFile(outside, []byte("keep me"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Remove(log); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(outside, log); err != nil {
			t.Fatal(err)
		}
		code, _, errOut := f.run(t, f.env, "gc", "--yes")
		if code != 0 || errOut != "" {
			t.Fatalf("code=%d err=%q", code, errOut)
		}
		assertAbsent(t, copyPath)
		data, err := os.ReadFile(outside)
		if err != nil || string(data) != "keep me" {
			t.Fatalf("the symlink target was followed: %q %v", data, err)
		}
	})
}

// SOH-738: the idle-owner lane (gcRemoveIdleOwnerCopy) removes the
// prepare log only after removeCopy succeeds; a failed removal there
// keeps the copy (as its discard directory) and its prepare log.
func TestSoh738IdleOwnerFailedRemovalKeepsCopyAndPrepareLog(t *testing.T) {
	t.Run("failed removal keeps copy and log", func(t *testing.T) {
		g := newIdleGc(t, idleRules("idle"))
		g.register(t)
		log := writePrepareLogFixture(t, g.sd, g.copy)
		hidden := filepath.Join(g.f.root, "tmp-hidden")
		swapped := false
		oldHook := removeCopyHook
		t.Cleanup(func() { removeCopyHook = oldHook })
		removeCopyHook = func(path string) {
			if swapped {
				return
			}
			swapped = true
			if err := os.Rename(g.f.tmp, hidden); err != nil {
				t.Error(err)
			}
			if err := os.MkdirAll(g.f.tmp, 0700); err != nil {
				t.Error(err)
			}
		}
		code, out, errOut := g.f.run(t, g.f.env, "gc", "--yes")
		if code != 0 || errOut != "" || !strings.Contains(out, "kept ") {
			t.Fatalf("code=%d out=%q err=%q; want a kept line for the failed idle-owner removal", code, out, errOut)
		}
		if !swapped {
			t.Fatal("the parent-swap hook never ran")
		}
		// The copy survives as its discard directory under the swapped
		// parent, with its data intact.
		found := false
		entries, err := os.ReadDir(hidden)
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range entries {
			data, err := os.ReadFile(filepath.Join(hidden, e.Name(), "sub", "a.txt"))
			if err == nil && string(data) == "0123456789" {
				found = true
			}
		}
		if !found {
			t.Fatalf("the copy's data is gone; hidden=%v", entries)
		}
		assertPresent(t, log)
	})
	t.Run("removed copy takes its log", func(t *testing.T) {
		g := newIdleGc(t, idleRules("idle"))
		g.register(t)
		log := writePrepareLogFixture(t, g.sd, g.copy)
		code, out, errOut := g.f.run(t, g.f.env, "gc", "--yes")
		if code != 0 || errOut != "" {
			t.Fatalf("code=%d out=%q err=%q", code, out, errOut)
		}
		if !strings.Contains(out, "removed "+g.copy) {
			t.Fatalf("out=%q; want the copy removed", out)
		}
		assertAbsent(t, g.copy)
		assertAbsent(t, log)
	})
}

// F2.1: a copy registered only in the pending queue is incorporated
// by copies release itself; its prepare log goes with it.
func TestCopiesReleaseQueuedCopyRemovesPrepareLog(t *testing.T) {
	f := newCopiesFixture(t, nil)
	copyPath := filepath.Join(f.tmp, "queued-copy")
	if err := os.MkdirAll(copyPath, 0700); err != nil {
		t.Fatal(err)
	}
	sd := f.stateDir(t)
	if _, err := core.QueueCopy(f.env, "ws", sd, core.CopyRow{Path: copyPath, Owner: "worker", Pane: "p-worker", Created: "2026-01-01T00:00:00Z", Source: "-", Origin: "add"}); err != nil {
		t.Fatal(err)
	}
	if rows := f.copiesRows(t); len(rows) != 0 {
		t.Fatalf("registry rows=%#v; want queued-only registration", rows)
	}
	log := writePrepareLogFixture(t, sd, copyPath)
	f.env["SOHO_AGENT"] = "worker"
	code, out, errOut := f.run(t, f.env, "copies", "release", copyPath)
	if code != 0 {
		t.Fatalf("code=%d out=%q err=%q", code, out, errOut)
	}
	assertAbsent(t, copyPath)
	assertAbsent(t, log)
	if rows := f.copiesRows(t); len(rows) != 0 {
		t.Fatalf("registry rows=%#v", rows)
	}
}

// SOH-691 part B (E5): copies release removes the prepare log after the
// copy is gone, and a failed release (restored copy) keeps it.
func TestCopiesReleaseRemovesPrepareLogWithItsCopy(t *testing.T) {
	t.Run("released copy takes its log", func(t *testing.T) {
		f := newCopiesFixture(t, nil)
		copyPath := filepath.Join(f.tmp, "copy")
		if err := os.MkdirAll(copyPath, 0o700); err != nil {
			t.Fatal(err)
		}
		f.writeCopies(t, []core.CopyRow{{Path: copyPath, Owner: "worker", Pane: "p-worker", Created: "2026-01-01T00:00:00Z", Source: "-", Origin: "add"}})
		log := writePrepareLogFixture(t, f.stateDir(t), copyPath)
		f.env["SOHO_AGENT"] = "worker"
		code, out, errOut := f.run(t, f.env, "copies", "release", copyPath)
		if code != 0 {
			t.Fatalf("code=%d out=%q err=%q", code, out, errOut)
		}
		assertAbsent(t, copyPath)
		assertAbsent(t, log)
	})
	t.Run("failed release keeps its log", func(t *testing.T) {
		f := newCopiesFixture(t, nil)
		copyPath := filepath.Join(f.tmp, "copy")
		if err := os.MkdirAll(copyPath, 0o700); err != nil {
			t.Fatal(err)
		}
		f.writeCopies(t, []core.CopyRow{{Path: copyPath, Owner: "worker", Pane: "p-worker", Created: "2026-01-01T00:00:00Z", Source: "-", Origin: "add"}})
		log := writePrepareLogFixture(t, f.stateDir(t), copyPath)
		f.env["SOHO_AGENT"] = "worker"
		original := copiesReleaseDrop
		t.Cleanup(func() { copiesReleaseDrop = original })
		copiesReleaseDrop = func(string, map[string]bool) error {
			return errors.New("injected registry write failure")
		}
		code, _, _ := f.run(t, f.env, "copies", "release", copyPath)
		if code != 4 {
			t.Fatalf("code=%d; want 4", code)
		}
		assertPresent(t, copyPath)
		assertPresent(t, log)
	})
}
