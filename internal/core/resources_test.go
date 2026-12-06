package core

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestResourceRegistryScope is the negative and control pair of the
// SOH-581 ownership rule: a line whose path is outside the project's .tmp/
// or .worktrees/ is never written, and a malformed or outside line on read
// is ignored with a warning and never becomes a row.
func TestResourceRegistryScope(t *testing.T) {
	root := t.TempDir()
	stateDir := t.TempDir()
	tmpScope := filepath.Join(root, ".tmp")

	t.Run("a path outside the scope is refused and nothing is written", func(t *testing.T) {
		for _, path := range []string{
			filepath.Join(root, "elsewhere"),
			filepath.Join(root, ".tmpx", "a"),
			filepath.Join(root, ".tmp"),
			root,
			"relative/.tmp/a",
			filepath.Join(tmpScope, "..", "..", "escape"),
		} {
			if _, err := UpsertTmp(stateDir, root, TmpRow{Path: path, Owner: "-", Pane: "-", Created: "2026-01-01T00:00:00Z"}); err == nil {
				t.Errorf("UpsertTmp accepted the outside path %q", path)
			}
			if _, err := UpsertWorktree(stateDir, root, WorktreeRow{Path: path, Owner: "-", Pane: "-", Created: "2026-01-01T00:00:00Z"}); err == nil {
				t.Errorf("UpsertWorktree accepted the outside path %q", path)
			}
		}
		if _, err := os.Stat(TmpFile(stateDir)); !os.IsNotExist(err) {
			t.Errorf("a refused write created tmp.tsv: %v", err)
		}
		if _, err := os.Stat(WorktreesFile(stateDir)); !os.IsNotExist(err) {
			t.Errorf("a refused write created worktrees.tsv: %v", err)
		}
	})

	t.Run("the scope compares by path component", func(t *testing.T) {
		// .tmp/copy is in; .tmp/copy-2 and .tmp/copy/deep are in (inside the
		// scope directory); .tmpx and .tmp itself are out.
		if !pathInRegistryScope(filepath.Join(tmpScope, "copy"), tmpScope) {
			t.Error("a direct child of the scope is out")
		}
		if !pathInRegistryScope(filepath.Join(tmpScope, "copy", "deep"), tmpScope) {
			t.Error("a descendant of the scope is out")
		}
		if pathInRegistryScope(filepath.Join(tmpScope+"x", "copy"), tmpScope) {
			t.Error("a prefix sibling of the scope is in")
		}
		if pathInRegistryScope(tmpScope, tmpScope) {
			t.Error("the scope directory itself is in")
		}
		if pathInRegistryScope(filepath.Join(root, ".worktrees", "w1"), tmpScope) {
			t.Error("a path of the other scope is in")
		}
	})
}

// TestResourceRegistriesUpsertAndDrop exercises the upsert-by-path, the
// read warnings and the line drop of both registries.
func TestResourceRegistriesUpsertAndDrop(t *testing.T) {
	root := t.TempDir()
	stateDir := t.TempDir()
	tmpDir := filepath.Join(root, ".tmp", "gate-1")
	wtDir := filepath.Join(root, ".worktrees", "w1")
	created := "2026-01-01T00:00:00Z"

	t.Run("tmp rows upsert by path without duplicating", func(t *testing.T) {
		if _, err := UpsertTmp(stateDir, root, TmpRow{Path: tmpDir, Owner: "worker", Pane: "p-worker", Created: created}); err != nil {
			t.Fatal(err)
		}
		if _, err := UpsertTmp(stateDir, root, TmpRow{Path: tmpDir, Owner: "other", Pane: "p-other", Created: created}); err != nil {
			t.Fatal(err)
		}
		rows, warnings, err := ReadTmps(stateDir, root)
		if err != nil || len(warnings) != 0 {
			t.Fatalf("rows=%#v warnings=%v err=%v", rows, warnings, err)
		}
		if len(rows) != 1 || rows[0].Path != tmpDir || rows[0].Owner != "other" || rows[0].Pane != "p-other" {
			t.Fatalf("rows=%#v; want the single replaced row", rows)
		}
	})

	t.Run("a malformed or outside tmp line is ignored with a warning", func(t *testing.T) {
		raw := strings.Join([]string{
			tmpHeader,
			"malformed",
			"outside\t-\t-\t" + created,
			tmpDir + "\tworker\tp-worker\t" + created,
		}, "\n") + "\n"
		if err := os.WriteFile(TmpFile(stateDir), []byte(raw), 0o600); err != nil {
			t.Fatal(err)
		}
		rows, warnings, err := ReadTmps(stateDir, root)
		if err != nil {
			t.Fatal(err)
		}
		if len(rows) != 1 || rows[0].Path != tmpDir {
			t.Fatalf("rows=%#v; want only the in-scope row", rows)
		}
		if len(warnings) != 2 ||
			!strings.Contains(warnings[0], "malformed") ||
			!strings.Contains(warnings[1], "outside") {
			t.Fatalf("warnings=%v; want the malformed and the outside line", warnings)
		}
	})

	t.Run("worktree rows upsert, drop by path and keep the other lines", func(t *testing.T) {
		other := filepath.Join(root, ".worktrees", "w2")
		if _, err := UpsertWorktree(stateDir, root, WorktreeRow{Path: wtDir, Owner: "worker", Pane: "p-worker", Created: created, Branch: "soho/w1", Base: "HEAD"}); err != nil {
			t.Fatal(err)
		}
		if _, err := UpsertWorktree(stateDir, root, WorktreeRow{Path: other, Owner: "-", Pane: "-", Created: created, Branch: "", Base: "HEAD"}); err != nil {
			t.Fatal(err)
		}
		if _, err := UpsertWorktree(stateDir, root, WorktreeRow{Path: wtDir, Owner: "worker", Pane: "p-worker", Created: created, Branch: "soho/w1", Base: "release/0.6.0"}); err != nil {
			t.Fatal(err)
		}
		rows, warnings, err := ReadWorktrees(stateDir, root)
		if err != nil || len(warnings) != 0 {
			t.Fatalf("rows=%#v warnings=%v err=%v", rows, warnings, err)
		}
		if len(rows) != 2 || rows[0].Path != wtDir || rows[0].Base != "release/0.6.0" || rows[1].Branch != "" {
			t.Fatalf("rows=%#v; want the replaced w1 row and the untouched w2 row", rows)
		}
		if err := DropWorktrees(stateDir, root, wtDir); err != nil {
			t.Fatal(err)
		}
		wtRows, _, err := ReadWorktrees(stateDir, root)
		if err != nil || len(wtRows) != 1 || wtRows[0].Path != other {
			t.Fatalf("rows=%#v err=%v; want only w2 after the drop", wtRows, err)
		}
	})

	t.Run("a missing registry reads as no rows", func(t *testing.T) {
		empty := t.TempDir()
		rows, warnings, err := ReadTmps(empty, root)
		if err != nil || len(rows) != 0 || len(warnings) != 0 {
			t.Fatalf("rows=%#v warnings=%v err=%v", rows, warnings, err)
		}
		wtRows, wtWarnings, wtErr := ReadWorktrees(empty, root)
		if wtErr != nil || len(wtRows) != 0 || len(wtWarnings) != 0 {
			t.Fatalf("rows=%#v warnings=%v err=%v", wtRows, wtWarnings, wtErr)
		}
	})
}

// TestResourceRegistryLockTimeout is the lock behaviour shared with
// copies.tsv: a held lock waits for CopiesLockTimeout and then reports the
// registry lock error naming the registry.
func TestResourceRegistryLockTimeout(t *testing.T) {
	old := CopiesLockTimeout
	CopiesLockTimeout = 150 * time.Millisecond
	t.Cleanup(func() { CopiesLockTimeout = old })
	stateDir := t.TempDir()
	root := t.TempDir()
	unlock, err := LockTmp(stateDir)
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()
	_, err = UpsertTmp(stateDir, root, TmpRow{Path: filepath.Join(root, ".tmp", "a"), Owner: "-", Pane: "-", Created: "2026-01-01T00:00:00Z"})
	var locked *RegistryLockedError
	if err == nil || !errors.As(err, &locked) || locked.Kind != "tmp" {
		t.Fatalf("err=%v; want the tmp registry lock error", err)
	}
	unlockWorktrees, err := LockWorktrees(stateDir)
	if err != nil {
		t.Fatal(err)
	}
	defer unlockWorktrees()
	_, err = UpsertWorktree(stateDir, root, WorktreeRow{Path: filepath.Join(root, ".worktrees", "a"), Owner: "-", Pane: "-", Created: "2026-01-01T00:00:00Z"})
	if err == nil || !errors.As(err, &locked) || locked.Kind != "worktrees" {
		t.Fatalf("err=%v; want the worktrees registry lock error", err)
	}
}
