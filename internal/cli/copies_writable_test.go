//go:build !windows

package cli

import (
	"errors"
	"fmt"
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

// openedNote is what a kept line says when the folders were opened.
const openedNote = "its closed folders are writable now"

// hiddenCase is one of the six removals with content that a closed folder
// hides. put runs build on the copy's folder at the moment the content has
// to be there: before the command, except for the idle owner, whose copy gc
// never offers while a folder of it cannot be read, so the folder closes
// right before the removal.
type hiddenCase struct {
	f    *copiesFixture
	copy string
	argv []string
	put  func(build func(root string))
}

var hiddenCallers = []string{"copies release", "release", "release attributed", "gc registered", "gc idle owner", "gc unregistered"}

func newHiddenCase(t *testing.T, caller string) hiddenCase {
	t.Helper()
	if caller == "gc idle owner" {
		g := newIdleGc(t, append(idleRules("idle"), fakecli.Rule{Argv: []string{"agent", "get", "other"}, Stdout: agentStatusJSON("working")}))
		g.f.writeRoster(t, copiesRosterRow("worker", "p-worker"), copiesRosterRow("other", "p-other"))
		g.register(t)
		return hiddenCase{f: g.f, copy: g.copy, argv: []string{"gc", "--yes"}, put: func(build func(string)) { g.atRemoval(t, build) }}
	}
	f, copy := newWritableFixture(t)
	f.writeRoster(t, copiesRosterRow("worker", "p-worker"), copiesRosterRow("other", "p-other"))
	c := hiddenCase{f: f, copy: copy, put: func(build func(string)) {
		info, err := os.Stat(copy)
		if err != nil {
			t.Fatal(err)
		}
		build(copy)
		if err := os.Chtimes(copy, info.ModTime(), info.ModTime()); err != nil {
			t.Fatal(err)
		}
	}}
	if caller == "release attributed" {
		body := attributionWorkspaceMarker(gitCommonDirOf(t, f.repo, f.env), f.repo, "worker", "p-worker", "ws")
		if err := os.WriteFile(copy+".soho-origin", []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		c.argv = []string{"release", "worker"}
		return c
	}
	c.argv = removalPaths[caller](t, f, copy)
	return c
}

// findCopy is the copy's folder after the command: under its own name or
// under the discard name.
func findCopy(t *testing.T, copy string) string {
	t.Helper()
	left, err := filepath.Glob(copy + "*")
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range left {
		if info, err := os.Lstat(path); err == nil && info.IsDir() {
			return path
		}
	}
	return ""
}

// hide creates the hidden content below root and closes the folder, and
// returns the file that must survive, relative to root. copy is the path
// the registries name.
type hide func(t *testing.T, f *copiesFixture, root, copy string, mode fs.FileMode) string

// closeLater sets the mode of the folders, deepest first.
func closeLater(t *testing.T, root string, mode fs.FileMode, folders ...string) {
	t.Helper()
	for _, folder := range folders {
		if err := os.Chmod(filepath.Join(root, folder), mode); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() {
		for i := len(folders) - 1; i >= 0; i-- {
			_ = os.Chmod(filepath.Join(root, folders[i]), 0o700)
		}
	})
}

func hideOthersCopy(t *testing.T, f *copiesFixture, root, copy string, mode fs.FileMode) string {
	keep := filepath.Join("closed", "between", "theirs", "work.txt")
	writeFileAt(t, filepath.Join(root, keep), "keep", time.Now())
	rows := append(f.copiesRows(t), core.CopyRow{Path: filepath.Join(copy, "closed", "between", "theirs"), Owner: "other", Pane: "p-other", Created: "2020-01-01T00:00:00Z", Source: "-", Origin: "add"})
	f.writeCopies(t, rows)
	closeLater(t, root, mode, filepath.Join("closed", "between", "theirs"), "closed")
	return keep
}

func hideOthersSnapshot(t *testing.T, f *copiesFixture, root, copy string, mode fs.FileMode) string {
	keep := filepath.Join("closed", "snap", "work.txt")
	writeFileAt(t, filepath.Join(root, keep), "keep", time.Now())
	line := strings.Join([]string{"other", filepath.Join(copy, "closed", "snap"), "sha", filepath.Join(copy, "closed", "snap.patch"), "2026-01-01T00:00:00Z"}, "\t")
	if err := os.WriteFile(filepath.Join(f.stateDir(t), "snapshots.tsv"), []byte("owner\tworktree\tsha\tpatch\tcreated\n"+line+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	closeLater(t, root, mode, "closed")
	return keep
}

func hideGitFile(t *testing.T, f *copiesFixture, root, copy string, mode fs.FileMode) string {
	writeFileAt(t, filepath.Join(root, ".git"), "gitdir: /elsewhere\n", time.Now())
	closeLater(t, root, mode, ".")
	return ".git"
}

// hideNestedGitFile puts it where a sibling-layout copy keeps its tree: the
// last component of the marker's source, below the registered root.
func hideNestedGitFile(t *testing.T, f *copiesFixture, root, copy string, mode fs.FileMode) string {
	keep := filepath.Join(filepath.Base(f.repo), ".git")
	writeFileAt(t, filepath.Join(root, keep), "gitdir: /elsewhere\n", time.Now())
	if _, err := os.Stat(root + ".soho-origin"); os.IsNotExist(err) {
		writeTestOriginMarker(t, root, gitCommonDirOf(t, f.repo, f.env), f.repo)
	}
	closeLater(t, root, mode, filepath.Base(f.repo))
	return keep
}

// What a closed folder hides from the first checks keeps the copy as it does
// when the folder is open, on each of the six removals.
func TestCopiesHiddenContentKeepsTheCopy(t *testing.T) {
	needModeBits(t)
	kinds := []struct {
		name string
		hide hide
		want string
	}{
		{"copy of another worker", hideOthersCopy, "registered by other"},
		{"snapshot of another worker", hideOthersSnapshot, "registered by other"},
		{"git file at the top", hideGitFile, "contains a .git (another repository or a worktree)"},
		{"git file of the nested tree", hideNestedGitFile, "contains a .git (another repository or a worktree)"},
	}
	for _, caller := range hiddenCallers {
		for _, kind := range kinds {
			t.Run(caller+"/"+kind.name, func(t *testing.T) {
				run := func(mode fs.FileMode) (int, string) {
					c := newHiddenCase(t, caller)
					keep := ""
					c.put(func(root string) { keep = kind.hide(t, c.f, root, c.copy, mode) })
					code, out, errOut := c.f.run(t, c.f.env, c.argv...)
					left := findCopy(t, c.copy)
					for _, folder := range []string{"closed", filepath.Join("closed", "between", "theirs")} {
						// A request refused at once leaves them closed.
						_ = os.Chmod(filepath.Join(left, folder), 0o700)
					}
					if raw, err := os.ReadFile(filepath.Join(left, keep)); left == "" || err != nil || len(raw) == 0 {
						t.Fatalf("mode %v: code=%d out=%q err=%q read=%v; want %s kept", mode, code, out, errOut, err, keep)
					}
					return code, out + errOut
				}
				code, text := run(0)
				want := 0
				if caller == "copies release" {
					want = 4
				}
				if caller == "copies release" && kind.name == "copy of another worker" {
					// Refused by the path alone, before anything opens.
					want = 2
				} else if !strings.Contains(text, openedNote) {
					t.Errorf("text=%q; want it to say that the folders were opened", text)
				} else if !strings.Contains(text, kind.want) {
					t.Errorf("text=%q; want %q", text, kind.want)
				}
				if code != want {
					t.Errorf("code=%d text=%q; want %d", code, text, want)
				}
				if caller == "gc idle owner" {
					return
				}
				openCode, openText := run(0o700)
				if strings.Contains(openText, openedNote) {
					t.Errorf("an open folder: text=%q", openText)
				}
				if caller == "copies release" && kind.name == "snapshot of another worker" {
					// With the folder open the request is refused before the
					// copy is renamed.
					want = 2
				}
				if openCode != want {
					t.Errorf("an open folder: code=%d text=%q; want %d", openCode, openText, want)
				}
			})
		}
	}
}

// A hidden copy of the same owner goes with its parent, as with an open
// folder, whichever line comes first.
func TestCopiesHiddenCopyOfTheSameOwnerIsRemoved(t *testing.T) {
	needModeBits(t)
	for _, caller := range []string{"copies release", "release"} {
		for _, childFirst := range []bool{false, true} {
			t.Run(caller, func(t *testing.T) {
				c := newHiddenCase(t, caller)
				writeFileAt(t, filepath.Join(c.copy, "closed", "mine", "f.txt"), "x", time.Now())
				rows := append(c.f.copiesRows(t), core.CopyRow{Path: filepath.Join(c.copy, "closed", "mine"), Owner: "worker", Pane: "p-worker", Created: "2020-01-01T00:00:00Z", Source: "-", Origin: "add"})
				if childFirst {
					rows[0], rows[1] = rows[1], rows[0]
				}
				c.f.writeCopies(t, rows)
				closeLater(t, c.copy, 0, "closed")
				code, out, errOut := c.f.run(t, c.f.env, c.argv...)
				if left := findCopy(t, c.copy); code != 0 || left != "" || len(c.f.copiesRows(t)) != 0 {
					t.Fatalf("code=%d out=%q err=%q left=%q rows=%v; want both gone", code, out, errOut, left, c.f.copiesRows(t))
				}
			})
		}
	}
}

// What still cannot be read after the folders were opened keeps the copy
// with the check's own cause, not as if nothing were there.
func TestCopiesUnreadableAfterOpeningKeepsTheCopy(t *testing.T) {
	needModeBits(t)
	core := func(t *testing.T, f *copiesFixture, root, copy string, mode fs.FileMode) string {
		keep := filepath.Join(".tmp", "e2e", "home", "f.txt")
		writeFileAt(t, filepath.Join(root, keep), "keep", time.Now())
		closeLater(t, root, mode, ".tmp")
		return keep
	}
	for _, tc := range []struct {
		name, folder, want string
		hide               hide
	}{
		{"deletion guard", "closed", "registered by other", hideOthersCopy},
		{"path check", ".", "cannot verify the copy path", hideGitFile},
		{"nested tree", "repo", "cannot verify the copy path", hideNestedGitFile},
		{"live core", ".tmp", "could not be read; the copy is kept so a live Herdr Core is never deleted", core},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := newHiddenCase(t, "gc unregistered")
			keep := ""
			c.put(func(root string) { keep = tc.hide(t, c.f, root, c.copy, 0) })
			onRemoveRetry(t, func(path string, repaired bool) {
				if repaired {
					closeLater(t, path, 0, tc.folder)
				}
			})
			code, out, errOut := c.f.run(t, c.f.env, c.argv...)
			if code != 0 || !strings.Contains(out+errOut, tc.want) || strings.Contains(out+errOut, "permission denied") {
				t.Fatalf("code=%d out=%q err=%q; want %q", code, out, errOut, tc.want)
			}
			_ = os.Chmod(filepath.Join(c.copy, tc.folder), 0o700)
			if _, err := os.Stat(filepath.Join(c.copy, keep)); err != nil {
				t.Fatalf("%s: %v", keep, err)
			}
		})
	}
}

// A registered path below a closed folder is not missing: its line stays,
// and with it the protection of the copy. A path that is really gone still
// leaves the registry.
func TestCopiesLineBelowAClosedFolderStays(t *testing.T) {
	needModeBits(t)
	f, _ := newWritableFixture(t)
	hidden := filepath.Join(f.tmp, "shared", "copy")
	writeFileAt(t, filepath.Join(hidden, "f.txt"), "x", time.Now())
	row := core.CopyRow{Path: hidden, Owner: "worker", Pane: "p-worker", Created: "2020-01-01T00:00:00Z", Source: "-", Origin: "add"}
	gone := row
	gone.Path = filepath.Join(f.tmp, "gone")
	f.writeCopies(t, []core.CopyRow{row, gone})
	closeLater(t, filepath.Dir(hidden), 0, ".")
	code, out, errOut := f.run(t, f.env, "copies")
	if code != 0 || !strings.Contains(out, hidden+"  worker  ") || !strings.Contains(out, "  owned\n") || strings.Count(out, "missing") != 1 {
		t.Fatalf("copies: code=%d out=%q err=%q", code, out, errOut)
	}
	code, out, errOut = f.run(t, f.env, "gc", "--yes")
	if rows := f.copiesRows(t); code != 0 || len(rows) != 1 || rows[0].Path != hidden {
		t.Fatalf("gc: code=%d out=%q err=%q rows=%v; want only the hidden line", code, out, errOut, rows)
	}
}

// copies add cannot rule out a .git in a folder it cannot search.
func TestCopiesAddRefusesAClosedFolder(t *testing.T) {
	needModeBits(t)
	f, copy := newWritableFixture(t)
	closeLater(t, copy, 0, ".")
	code, out, errOut := f.run(t, f.env, "copies", "add", copy)
	if code != 2 || !strings.Contains(errOut, "cannot verify the copy path") || len(f.copiesRows(t)) != 0 {
		t.Fatalf("closed: code=%d out=%q err=%q", code, out, errOut)
	}
	if err := os.Chmod(copy, 0o700); err != nil {
		t.Fatal(err)
	}
	if code, out, errOut = f.run(t, f.env, "copies", "add", copy); code != 0 || len(f.copiesRows(t)) != 1 {
		t.Fatalf("open: code=%d out=%q err=%q", code, out, errOut)
	}
}

// The folder is swapped between the check and the change of its mode: what
// took its place, and what a link there points to, keep their modes.
func TestCopiesSwappedFolderKeepsTheTargetsMode(t *testing.T) {
	needModeBits(t)
	for _, folder := range []string{"top", "inner"} {
		for _, target := range []string{"link to a folder", "link to a file", "file"} {
			t.Run(folder+"/"+target, func(t *testing.T) {
				c := newHiddenCase(t, "gc unregistered")
				// Beside the entry that is swapped, so the link stays inside
				// the folder whose descriptor the change goes through.
				parent, entry := filepath.Dir(c.copy), filepath.Base(c.copy)
				if folder == "inner" {
					parent, entry = c.copy, "a"
				}
				victim := filepath.Join(parent, "victim")
				moved := filepath.Join(c.f.root, "moved")
				old := platform.Now().Add(-3 * time.Hour)
				if err := os.Chtimes(c.copy, old, old); err != nil {
					t.Fatal(err)
				}
				closeLater(t, filepath.Join(parent, entry), 0o500, ".")
				swaps := 0
				openFolderHook = func(dir, name string) {
					if name != entry {
						return
					}
					swaps++
					// A folder without w cannot be moved to another parent.
					if err := os.Chmod(filepath.Join(parent, entry), 0o700); err != nil {
						t.Fatal(err)
					}
					if err := os.Rename(filepath.Join(parent, entry), moved); err != nil {
						t.Fatal(err)
					}
					// The first removal would have taken an earlier victim.
					var err error
					switch target {
					case "file":
						victim = filepath.Join(parent, entry)
						err = os.WriteFile(victim, []byte("v"), 0o400)
					case "link to a file":
						err = errors.Join(os.WriteFile(victim, []byte("v"), 0o400), os.Symlink("victim", filepath.Join(parent, entry)))
					case "link to a folder":
						err = errors.Join(os.Mkdir(victim, 0o500), os.Symlink("victim", filepath.Join(parent, entry)))
					}
					if err != nil {
						t.Fatal(err)
					}
				}
				t.Cleanup(func() { openFolderHook = nil })
				// The second removal would take an inner victim with it.
				modes := []fs.FileMode{}
				onRemoveRetry(t, func(_ string, repaired bool) {
					if info, err := os.Lstat(victim); repaired && err == nil {
						modes = append(modes, info.Mode().Perm())
					}
				})
				want := fs.FileMode(0o400)
				if target == "link to a folder" {
					want = 0o500
				}
				code, out, errOut := c.f.run(t, c.f.env, c.argv...)
				if swaps != 1 || len(modes) != 1 || modes[0] != want {
					t.Fatalf("swaps=%d modes=%v code=%d out=%q err=%q; want %v kept", swaps, modes, code, out, errOut, want)
				}
				if folder == "top" {
					if _, err := os.Lstat(victim); err != nil {
						t.Fatalf("the target is gone: %v", err)
					}
					if !strings.Contains(out+errOut, "kept") {
						t.Fatalf("code=%d out=%q err=%q; want a kept line", code, out, errOut)
					}
				}
			})
		}
	}
}

// The folder keeps its own bits and gains only u+rwx.
func TestCopiesOpenedFolderKeepsItsOtherBits(t *testing.T) {
	needModeBits(t)
	f, copy := newWritableFixture(t)
	argv := removalPaths["gc unregistered"](t, f, copy)
	lockFolders(t, 0o051, filepath.Join(copy, "a"))
	var mode fs.FileMode
	onRemoveRetry(t, func(path string, repaired bool) {
		if info, err := os.Lstat(filepath.Join(path, "a")); repaired && err == nil {
			mode = info.Mode().Perm()
		}
	})
	if code, out, errOut := f.run(t, f.env, argv...); code != 0 || mode != 0o751 {
		t.Fatalf("mode=%v code=%d out=%q err=%q; want 0751", mode, code, out, errOut)
	}
}

// The registry may name the hidden content through a link to the copies
// folder; after the rename to the discard the line still counts.
func TestCopiesHiddenContentNamedThroughALink(t *testing.T) {
	needModeBits(t)
	c := newHiddenCase(t, "copies release")
	alias := filepath.Join(c.f.root, "alias")
	if err := os.Symlink(c.f.tmp, alias); err != nil {
		t.Fatal(err)
	}
	keep := hideOthersSnapshot(t, c.f, c.copy, filepath.Join(alias, filepath.Base(c.copy)), 0)
	code, out, errOut := c.f.run(t, c.f.env, c.argv...)
	if _, err := os.Stat(filepath.Join(findCopy(t, c.copy), keep)); code != 4 || err != nil || !strings.Contains(errOut, "registered by other") {
		t.Fatalf("code=%d out=%q err=%q stat=%v; want the snapshot kept", code, out, errOut, err)
	}
}

// The registry line of another worker's hidden copy leaves the registry
// between the two tries; the copy is still there, so it is still kept.
func TestCopiesHiddenCopyWhoseLineLeavesMidway(t *testing.T) {
	needModeBits(t)
	c := newHiddenCase(t, "release")
	own := c.f.copiesRows(t)
	keep := hideOthersCopy(t, c.f, c.copy, c.copy, 0)
	onRemoveRetry(t, func(_ string, repaired bool) {
		if !repaired {
			c.f.writeCopies(t, own)
		}
	})
	code, out, errOut := c.f.run(t, c.f.env, c.argv...)
	if _, err := os.Stat(filepath.Join(c.copy, keep)); code != 0 || err != nil || !strings.Contains(errOut, "registered by other") {
		t.Fatalf("code=%d out=%q err=%q stat=%v; want the copy of the other worker kept", code, out, errOut, err)
	}
}

// The folder that holds the copy is replaced between the two tries. The
// checks read by path and would judge the clean copy in the new folder,
// while the removal still points at the old one.
func TestCopiesHiddenCopyInAFolderThatMoved(t *testing.T) {
	needModeBits(t)
	f, made := newWritableFixture(t)
	f.writeRoster(t, copiesRosterRow("worker", "p-worker"), copiesRosterRow("other", "p-other"))
	shared, moved := filepath.Join(f.tmp, "shared"), filepath.Join(f.tmp, "moved")
	copy := filepath.Join(shared, "copy")
	if err := errors.Join(os.Mkdir(shared, 0o700), os.Rename(made, copy)); err != nil {
		t.Fatal(err)
	}
	argv := removalPaths["release"](t, f, copy)
	keep := hideOthersCopy(t, f, copy, copy, 0)
	onRemoveRetry(t, func(_ string, repaired bool) {
		if repaired {
			if err := errors.Join(os.Rename(shared, moved), os.MkdirAll(copy, 0o700)); err != nil {
				t.Fatal(err)
			}
		}
	})
	code, out, errOut := f.run(t, f.env, argv...)
	_, err := os.Stat(filepath.Join(moved, "copy", keep))
	_, newErr := os.Stat(copy)
	if code != 0 || err != nil || newErr != nil || !strings.Contains(errOut, "changed after the check") {
		t.Fatalf("code=%d out=%q err=%q old=%v new=%v; want both copies kept", code, out, errOut, err, newErr)
	}
}

// gc removes a mutation copy with an empty git layout; a read-only .git
// only makes it take the second try, which decides with the same exception.
// A layout with an object in it is a repository and stays.
func TestCopiesHiddenByAReadOnlyEmptyGit(t *testing.T) {
	needModeBits(t)
	for _, empty := range []bool{true, false} {
		t.Run(map[bool]string{true: "empty", false: "with an object"}[empty], func(t *testing.T) {
			f, copy := gcEmptyGitFixture(t, "mutation-copy", func(t *testing.T, _ *copiesFixture, copy string) {
				gitDir := filepath.Join(copy, ".git")
				writeGitInitLayout(t, gitDir)
				if !empty {
					writeFileAt(t, filepath.Join(gitDir, "objects", "ab", "cdef"), "object", time.Now())
				}
				lockFolders(t, 0o500, gitDir)
			})
			retried := false
			onRemoveRetry(t, func(string, bool) { retried = true })
			code, out, errOut := f.run(t, f.env, "gc", "--yes")
			_, err := os.Lstat(copy)
			if code != 0 || retried != empty || os.IsNotExist(err) != empty || strings.Contains(out, "contains a .git") == empty {
				t.Fatalf("code=%d retried=%v out=%q err=%q lstat=%v; want removed=%v", code, retried, out, errOut, err, empty)
			}
		})
	}
}

// refuseClosedRename makes a rename refuse what macOS 15 refuses: a folder
// that the user cannot write. Later versions and Linux allow it.
func refuseClosedRename(t *testing.T) *int {
	t.Helper()
	refused := 0
	old := renameCopyEntry
	t.Cleanup(func() { renameCopyEntry = old })
	renameCopyEntry = func(dir *os.Root, from, to string) error {
		if info, err := dir.Lstat(from); err == nil && info.Mode().Perm()&0o200 == 0 {
			refused++
			return &os.LinkError{Op: "renameat", Old: from, New: to, Err: fs.ErrPermission}
		}
		return old(dir, from, to)
	}
	return &refused
}

// Where a closed folder cannot be renamed, copies release still removes the
// copy, and still keeps the one whose closed top folder hid a .git: the
// second decision runs because the mode went back after the rename.
func TestCopiesReleaseWhereAClosedFolderCannotBeRenamed(t *testing.T) {
	needModeBits(t)
	for _, mode := range []fs.FileMode{0o500, 0} {
		t.Run(fmt.Sprintf("removed %o", mode), func(t *testing.T) {
			f, copy := newWritableFixture(t)
			argv := removalPaths["copies release"](t, f, copy)
			lockFolders(t, mode, copy)
			refused := refuseClosedRename(t)
			code, out, errOut := f.run(t, f.env, argv...)
			left, _ := filepath.Glob(copy + "*")
			if code != 0 || !strings.Contains(out, "removed ") || len(left) != 0 || *refused != 1 {
				t.Fatalf("code=%d out=%q err=%q left=%v refused=%d; want the copy removed after one refused rename", code, out, errOut, left, *refused)
			}
		})
		t.Run(fmt.Sprintf("kept %o", mode), func(t *testing.T) {
			f, copy := newWritableFixture(t)
			argv := removalPaths["copies release"](t, f, copy)
			writeFileAt(t, filepath.Join(copy, ".git"), "gitdir: /elsewhere\n", time.Now())
			lockFolders(t, mode, copy)
			refuseClosedRename(t)
			code, out, errOut := f.run(t, f.env, argv...)
			left := findCopy(t, copy)
			if left != "" {
				_ = os.Chmod(left, 0o700)
			}
			if _, err := os.Stat(filepath.Join(left, ".git")); code == 0 || left == "" || err != nil || !strings.Contains(out+errOut, "contains a .git") {
				t.Fatalf("code=%d out=%q err=%q left=%q stat=%v; want the copy kept for its .git", code, out, errOut, left, err)
			}
		})
	}
}

// The mode goes back after the rename, whole, and in both directions: the
// second one is the undo of a release whose registry write failed.
func TestRenameCopyFolderGivesTheModeBack(t *testing.T) {
	needModeBits(t)
	const mode = 0o500 | fs.ModeSticky
	parent, dir := closedCopyFolder(t, mode)
	refused := refuseClosedRename(t)
	if err := renameCopyFolder(dir, "copy", "discard"); err != nil {
		t.Fatal(err)
	}
	wantCopyFolder(t, dir, "discard", mode)
	info, err := statByHandle(parent)
	if err != nil {
		t.Fatal(err)
	}
	if err := restoreDiscard(filepath.Join(parent, "discard"), filepath.Join(parent, "copy"), info); err != nil {
		t.Fatal(err)
	}
	wantCopyFolder(t, dir, "copy", mode)
	if *refused != 2 {
		t.Fatalf("refused renames=%d; want one in each direction", *refused)
	}
}

// A failure in the middle leaves the folder under its own name, says so, and
// never reports the rename as done: a removal after it would find the folder
// open and skip the second decision.
func TestRenameCopyFolderFailures(t *testing.T) {
	needModeBits(t)
	t.Run("the second rename fails", func(t *testing.T) {
		_, dir := closedCopyFolder(t, 0o500)
		refused, broken := refuseClosedRename(t), errors.New("disk error")
		closed := renameCopyEntry
		renameCopyEntry = func(dir *os.Root, from, to string) error {
			if *refused > 0 {
				return broken
			}
			return closed(dir, from, to)
		}
		if err := renameCopyFolder(dir, "copy", "discard"); !errors.Is(err, broken) {
			t.Fatalf("err=%v; want the error of the second rename", err)
		}
		wantCopyFolder(t, dir, "copy", 0o500)
	})
	t.Run("the mode does not go back", func(t *testing.T) {
		_, dir := closedCopyFolder(t, 0o500)
		refuseClosedRename(t)
		old, calls := setCopyFolderMode, 0
		t.Cleanup(func() { setCopyFolderMode = old })
		setCopyFolderMode = func(dir *os.Root, name string, checked fs.FileInfo, mode fs.FileMode) bool {
			calls++
			return calls == 1 && old(dir, name, checked, mode)
		}
		if err := renameCopyFolder(dir, "copy", "discard"); err == nil || !strings.Contains(err.Error(), "cannot be restored") {
			t.Fatalf("err=%v; want it to say that the mode cannot be restored", err)
		}
		wantCopyFolder(t, dir, "copy", 0o700)
	})
}

// closedCopyFolder makes a folder "copy" with the mode and opens its parent.
func closedCopyFolder(t *testing.T, mode fs.FileMode) (string, *os.Root) {
	t.Helper()
	parent := t.TempDir()
	if err := os.Mkdir(filepath.Join(parent, "copy"), 0o700); err != nil {
		t.Fatal(err)
	}
	lockFolders(t, mode, filepath.Join(parent, "copy"))
	dir, err := os.OpenRoot(parent)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = dir.Close() })
	return parent, dir
}

// wantCopyFolder checks that name, with the mode, is all the parent holds.
func wantCopyFolder(t *testing.T, dir *os.Root, name string, mode fs.FileMode) {
	t.Helper()
	names, err := fs.Glob(dir.FS(), "*")
	if err != nil || len(names) != 1 || names[0] != name {
		t.Fatalf("folders=%v err=%v; want only %s", names, err, name)
	}
	info, err := dir.Lstat(name)
	if err != nil || info.Mode()&(fs.ModePerm|fs.ModeSticky) != mode {
		t.Fatalf("%s: info=%v err=%v; want mode %v", name, info, err, mode)
	}
}
