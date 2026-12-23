//go:build !windows

package cli

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/testutil/fakecli"
)

// SOH-921: a copy with folders the user cannot write in is removed. The mode
// bits stop nothing for root, and mean something else on Windows.

func needModeBits(t *testing.T) {
	t.Helper()
	if os.Geteuid() == 0 {
		t.Skip("root ignores the mode bits")
	}
}

// lockFolders sets the mode of the folders, the deepest first, and gives
// them back at the end so the test directory can be removed.
func lockFolders(t *testing.T, mode fs.FileMode, folders ...string) {
	t.Helper()
	for _, folder := range folders {
		if err := os.Chmod(folder, mode); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() {
		for i := len(folders) - 1; i >= 0; i-- {
			_ = os.Chmod(folders[i], 0o700)
		}
	})
}

func onRemoveRetry(t *testing.T, fn func(path string, repaired bool)) {
	t.Helper()
	old := removeRetryHook
	removeRetryHook = fn
	t.Cleanup(func() { removeRetryHook = old })
}

// removalPaths are the commands that remove a copy: each prepares the
// registration or the marker of the copy and returns the command to run.
var removalPaths = map[string]func(t *testing.T, f *copiesFixture, copy string) []string{
	"copies release": func(t *testing.T, f *copiesFixture, copy string) []string {
		f.env["SOHO_AGENT"] = "worker"
		f.writeCopies(t, []core.CopyRow{{Path: copy, Owner: "worker", Pane: "p-worker", Created: "2020-01-01T00:00:00Z", Source: "-", Origin: "add"}})
		return []string{"copies", "release", copy}
	},
	"release": func(t *testing.T, f *copiesFixture, copy string) []string {
		f.writeCopies(t, []core.CopyRow{{Path: copy, Owner: "worker", Pane: "p-worker", Created: "2020-01-01T00:00:00Z", Source: "-", Origin: "add"}})
		return []string{"release", "worker"}
	},
	"gc registered": func(t *testing.T, f *copiesFixture, copy string) []string {
		f.writeCopies(t, []core.CopyRow{{Path: copy, Owner: "ghost", Pane: "-", Created: "2020-01-01T00:00:00Z", Source: "-", Origin: "add"}})
		return []string{"gc", "--yes"}
	},
	"gc unregistered": func(t *testing.T, f *copiesFixture, copy string) []string {
		writeTestOriginMarker(t, copy, gitCommonDirOf(t, f.repo, f.env), f.repo)
		old := platform.Now().Add(-3 * time.Hour)
		if err := os.Chtimes(copy, old, old); err != nil {
			t.Fatal(err)
		}
		return []string{"gc", "--yes", "--include-unregistered"}
	},
}

func newWritableFixture(t *testing.T) (*copiesFixture, string) {
	t.Helper()
	f := newCopiesFixture(t, []fakecli.Rule{
		{Argv: []string{"agent", "get", "worker"}, Stdout: agentIdleJSON},
		{Argv: []string{"pane", "report-metadata", "p-worker", "--source", "soho", "--clear-title"}},
		{Argv: []string{"pane", "list", "--workspace", "ws"}, Stdout: `{"result":{"panes":[]}}`},
	})
	f.writeRoster(t, copiesRosterRow("worker", "p-worker"))
	addReleaseReport(t, f.stateDir(t), "worker", false)
	copy := filepath.Join(f.tmp, "soho-mutation-ro")
	writeFileAt(t, filepath.Join(copy, "a", "b", "c", "deep.txt"), "deep", time.Now())
	writeFileAt(t, filepath.Join(copy, "a", "top.txt"), "top", time.Now())
	return f, copy
}

func TestCopiesReadOnlyFoldersAreRemoved(t *testing.T) {
	needModeBits(t)
	shapes := []struct {
		name    string
		mode    fs.FileMode
		folders []string
	}{
		{"no write at depth 1", 0o500, []string{"a"}},
		{"no write at depth 3", 0o500, []string{"a/b/c"}},
		{"no write at every depth", 0o500, []string{"a/b/c", "a/b", "a", "."}},
		{"no search", 0o600, []string{"a/b", "a"}},
		{"no bits", 0, []string{"a/b/c", "a/b", "a"}},
	}
	for path, prepare := range removalPaths {
		for _, shape := range shapes {
			t.Run(path+"/"+shape.name, func(t *testing.T) {
				f, copy := newWritableFixture(t)
				argv := prepare(t, f, copy)
				folders := []string{}
				for _, folder := range shape.folders {
					folders = append(folders, filepath.Join(copy, folder))
				}
				lockFolders(t, shape.mode, folders...)
				code, out, errOut := f.run(t, f.env, argv...)
				if code != 0 || !strings.Contains(out, "removed ") || strings.Contains(out+errOut, "kept") {
					t.Fatalf("code=%d out=%q err=%q; want the copy removed", code, out, errOut)
				}
				left, err := filepath.Glob(copy + "*")
				if err != nil || len(left) != 0 {
					t.Fatalf("left on disk: %v (%v)", left, err)
				}
				if rows := f.copiesRows(t); len(rows) != 0 {
					t.Fatalf("registry rows=%#v; want none", rows)
				}
			})
		}
	}
	t.Run("gc idle owner", func(t *testing.T) {
		g := newIdleGc(t, idleRules("idle"))
		g.register(t)
		lockFolders(t, 0o500, filepath.Join(g.copy, "sub"))
		code, out, errOut := g.f.run(t, g.f.env, "gc", "--yes")
		if left, _ := filepath.Glob(g.copy + "*"); code != 0 || len(left) != 0 {
			t.Fatalf("code=%d out=%q err=%q left=%v; want the copy removed", code, out, errOut, left)
		}
	})
}

// A link in the copy never takes the mode change out of it, whether it is
// absolute or climbs to a folder beside the copy.
func TestCopiesReadOnlyRemovalLeavesLinkTargets(t *testing.T) {
	needModeBits(t)
	for path, prepare := range removalPaths {
		t.Run(path, func(t *testing.T) {
			f, copy := newWritableFixture(t)
			outside, beside := filepath.Join(f.root, "outside"), filepath.Join(f.tmp, "beside")
			for _, dir := range []string{outside, beside} {
				writeFileAt(t, filepath.Join(dir, "keep.txt"), "keep", time.Now())
			}
			for link, target := range map[string]string{"abs": outside, "rel": filepath.Join("..", "..", "beside")} {
				if err := os.Symlink(target, filepath.Join(copy, "a", link)); err != nil {
					t.Fatal(err)
				}
			}
			argv := prepare(t, f, copy)
			lockFolders(t, 0o500, outside, beside, filepath.Join(copy, "a"))
			if code, out, errOut := f.run(t, f.env, argv...); code != 0 {
				t.Fatalf("code=%d out=%q err=%q", code, out, errOut)
			}
			if left, _ := filepath.Glob(copy + "*"); len(left) != 0 {
				t.Fatalf("left on disk: %v", left)
			}
			for _, dir := range []string{outside, beside} {
				info, err := os.Stat(dir)
				if err != nil || info.Mode().Perm() != 0o500 {
					t.Errorf("%s: mode=%v err=%v; want 0500 kept", dir, info, err)
				}
				if raw, err := os.ReadFile(filepath.Join(dir, "keep.txt")); err != nil || string(raw) != "keep" {
					t.Errorf("%s: keep.txt=%q err=%v", dir, raw, err)
				}
			}
		})
	}
}

// The second try fails: the copy stays, with the exit code each path had,
// and only folders changed mode. The first try stopped halfway.
func TestCopiesRemovalThatStillFails(t *testing.T) {
	needModeBits(t)
	want := map[string]struct {
		code int
		text []string
		rows int
	}{
		"copies release":  {4, []string{"kept ", ".soho-gc-", "nothing else to do now", "the orchestrator's 'soho gc --yes --include-unregistered' removes it"}, 0},
		"release":         {0, []string{"release: kept copy "}, 1},
		"gc registered":   {0, []string{"kept "}, 1},
		"gc unregistered": {0, []string{"kept "}, 0},
	}
	for path, prepare := range removalPaths {
		t.Run(path, func(t *testing.T) {
			f, copy := newWritableFixture(t)
			writeTestOriginMarker(t, copy, gitCommonDirOf(t, f.repo, f.env), f.repo)
			if err := os.Chmod(filepath.Join(copy, "a", "top.txt"), 0o400); err != nil {
				t.Fatal(err)
			}
			argv := prepare(t, f, copy)
			lockFolders(t, 0o500, filepath.Join(copy, "a"))
			left := ""
			onRemoveRetry(t, func(path string, repaired bool) {
				if left = path; repaired {
					lockFolders(t, 0o500, filepath.Join(path, "a"))
				}
			})
			code, out, errOut := f.run(t, f.env, argv...)
			if code != want[path].code || strings.Contains(out, "removed "+copy) || strings.Contains(out, "removed copy ") {
				t.Fatalf("code=%d out=%q err=%q; want exit %d and nothing removed", code, out, errOut, want[path].code)
			}
			for _, part := range want[path].text {
				if !strings.Contains(out+errOut, part) {
					t.Errorf("out=%q err=%q; want %q", out, errOut, part)
				}
			}
			info, err := os.Stat(filepath.Join(left, "a", "top.txt"))
			if err != nil || info.Mode().Perm() != 0o400 {
				t.Errorf("top.txt: %v err=%v; want it kept with mode 0400", info, err)
			}
			if rows := f.copiesRows(t); len(rows) != want[path].rows {
				t.Errorf("registry rows=%#v; want %d", rows, want[path].rows)
			}
		})
	}
}

// No mode changes before the first failure, and the removal claim covers the
// second try: a registration inside the copy is refused there, and then the
// removal is abandoned.
func TestCopiesRemovalRetryHoldsTheClaim(t *testing.T) {
	needModeBits(t)
	f, copy := newWritableFixture(t)
	argv := removalPaths["copies release"](t, f, copy)
	lockFolders(t, 0o500, filepath.Join(copy, "a"))
	left, stages := "", []bool{}
	onRemoveRetry(t, func(path string, repaired bool) {
		left, stages = path, append(stages, repaired)
		info, err := os.Stat(filepath.Join(path, "a"))
		if err != nil {
			t.Fatal(err)
		}
		if mode := info.Mode().Perm(); mode != map[bool]fs.FileMode{false: 0o500, true: 0o700}[repaired] {
			t.Errorf("repaired=%v: mode=%v", repaired, mode)
		}
		if repaired {
			err := core.UpsertCopies(f.stateDir(t), core.CopyRow{Path: filepath.Join(path, "a", "b"), Owner: "worker", Pane: "p-worker", Created: "2020-01-01T00:00:00Z", Source: "-", Origin: "add"})
			var removing *core.CopiesRemovingError
			if !errors.As(err, &removing) {
				t.Errorf("a registration before the second try gave %v; want the removal claim's refusal", err)
			}
		}
	})
	code, out, errOut := f.run(t, f.env, argv...)
	if len(stages) != 2 || stages[0] || !stages[1] {
		t.Fatalf("stages=%v code=%d out=%q err=%q", stages, code, out, errOut)
	}
	if _, err := os.Stat(filepath.Join(left, "a", "top.txt")); err != nil || !strings.Contains(errOut, "the removal is abandoned") || !strings.Contains(errOut, "nothing else to do now") {
		t.Fatalf("code=%d out=%q err=%q stat=%v; want the copy kept for the refused registration", code, out, errOut, err)
	}
	t.Run("a removal that works never gets there", func(t *testing.T) {
		f, copy := newWritableFixture(t)
		argv := removalPaths["copies release"](t, f, copy)
		onRemoveRetry(t, func(string, bool) { t.Error("the retry ran without a failure") })
		if code, out, errOut := f.run(t, f.env, argv...); code != 0 {
			t.Fatalf("code=%d out=%q err=%q", code, out, errOut)
		}
	})
}

// A folder without bits hides a live core from the checks that run before
// the removal; the second try must not delete it.
func TestCopiesLiveCoreBehindAClosedFolderKeepsCopy(t *testing.T) {
	needModeBits(t)
	f, host, _, _ := newOwnedLiveCoreFixture(t, true)
	f.env["SOHO_AGENT"] = "worker"
	lockFolders(t, 0, filepath.Join(host, ".tmp"))
	left := ""
	onRemoveRetry(t, func(path string, _ bool) {
		left = path
		t.Cleanup(func() { _ = os.Chmod(filepath.Join(path, ".tmp"), 0o700) })
	})
	code, out, errOut := f.run(t, f.env, "copies", "release", host)
	if _, err := os.Lstat(filepath.Join(append([]string{left}, liveCoreSocketRel...)...)); err != nil || !strings.Contains(errOut, "live Herdr Core control socket") {
		t.Fatalf("code=%d out=%q err=%q lstat=%v; want the copy of the live core kept", code, out, errOut, err)
	}
}

// Only the folders of the user are changed.
func TestCopyFolderOwned(t *testing.T) {
	needModeBits(t)
	for dir, want := range map[string]bool{t.TempDir(): true, "/": false} {
		info, err := os.Lstat(dir)
		if err != nil {
			t.Fatal(err)
		}
		if got := copyFolderOwned(info); got != want {
			t.Errorf("copyFolderOwned(%s)=%v; want %v", dir, got, want)
		}
	}
}
