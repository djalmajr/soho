package wait

// SOH-826c: the settle warning compares the main checkout against the
// dispatch-time escape snapshot of the brief's literal owned paths —
// items that name one file, no glob character and no trailing `/` — and
// against no clock and no Git listing. The fixtures are real temporary
// Git repositories: a main checkout with one commit and a linked
// worktree of it, so the repository identity resolves through
// `git rev-parse --git-common-dir` exactly as production does — never a
// path guess. The dispatch stands in for `soho dispatch`'s snapshot
// write: WriteEscapeSnapshot over the composed brief the settle path
// reads (sd/briefs/task.md).

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/testutil"
)

type soh826Fixture struct {
	main   string // the main checkout of the temporary repository
	wt     string // a linked worktree of it
	sd     string // the state dir (briefs, the snapshot)
	agent  string
	report string
	env    platform.Env
}

// soh826FileMode is the recorded mode of a file the fixture wrote with 0600:
// Windows keeps no owner, group and other bits, so Go reports 0666 for any
// writable file there.
func soh826FileMode() string {
	if runtime.GOOS == "windows" {
		return "666"
	}
	return "600"
}

// soh826ChangeMode changes the mode of a file and not its content: the owner
// execute bit, or on Windows the read-only attribute, the one mode change
// that exists there. The file is writable again before the fixture is removed.
func soh826ChangeMode(t *testing.T, path string) {
	t.Helper()
	mode := os.FileMode(0o700)
	if runtime.GOOS == "windows" {
		mode = 0o400
	}
	if err := os.Chmod(path, mode); err != nil {
		t.Skipf("chmod is unavailable: %v", err)
	}
	t.Cleanup(func() { _ = os.Chmod(path, 0o600) })
}

// soh826Repo builds the fixture: main at src/ with files a-e plus other,
// one commit, a detached linked worktree, and a state dir with the brief
// path composedBriefBody reads (sd/briefs/task.md).
func soh826Repo(t *testing.T) soh826Fixture {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not installed")
	}
	main := t.TempDir()
	home := t.TempDir()
	git := func(dir string, args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
		cmd.Env = []string{
			"PATH=" + testutil.HostPath(), "HOME=" + home, "USERPROFILE=" + home, "XDG_CONFIG_HOME=" + home,
			"GIT_CONFIG_NOSYSTEM=1", "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.invalid",
			"GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@example.invalid",
			"GIT_CONFIG_COUNT=1", "GIT_CONFIG_KEY_0=commit.gpgsign", "GIT_CONFIG_VALUE_0=false",
		}
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	for _, rel := range []string{"src/a.go", "src/b.go", "src/c.go", "src/d.go", "src/e.go", "src/other.go"} {
		p := filepath.Join(main, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("package src\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	git(main, "init", "-q")
	git(main, "add", "--all")
	git(main, "commit", "-qm", "init")
	wt := filepath.Join(t.TempDir(), "wt")
	git(main, "worktree", "add", "-q", "--detach", wt)
	sd := t.TempDir()
	if err := os.MkdirAll(filepath.Join(sd, "briefs"), 0o700); err != nil {
		t.Fatal(err)
	}
	env := platform.Env{
		"PATH": testutil.HostPath(), "HOME": home, "USERPROFILE": home,
		"XDG_CONFIG_HOME": home, "GIT_CONFIG_NOSYSTEM": "1",
		"GIT_CONFIG_COUNT": "1", "GIT_CONFIG_KEY_0": "commit.gpgsign", "GIT_CONFIG_VALUE_0": "false",
	}
	return soh826Fixture{
		main: main, wt: wt, sd: sd, agent: "worker",
		report: filepath.Join(sd, "reports", "task.md"),
		env:    env,
	}
}

// brief writes the composed brief the settle path reads: the Worktree:
// declaration and the Owned files section, as `soho dispatch` leaves it.
func (f soh826Fixture) brief(t *testing.T, worktree string, owned ...string) {
	t.Helper()
	var b strings.Builder
	b.WriteString("# Brief — SOH-826\n\nType: backend\n")
	if worktree != "" {
		b.WriteString("Worktree: " + worktree + "\n")
	}
	b.WriteString("\n## Owned files\n")
	for _, pattern := range owned {
		b.WriteString("- " + pattern + "\n")
	}
	b.WriteString("\n## Forbidden\n- Nothing.\n")
	p := filepath.Join(f.sd, "briefs", "task.md")
	if err := os.WriteFile(p, []byte(b.String()), 0o600); err != nil {
		t.Fatal(err)
	}
}

// dispatch stands in for `soho dispatch`: it writes the escape snapshot
// next to the last-report marker for this dispatch's report path.
func (f soh826Fixture) dispatch(t *testing.T) {
	t.Helper()
	WriteEscapeSnapshot(f.sd, f.agent, "implementer", f.report, f.env)
	if _, err := os.Stat(EscapeSnapshotPath(f.sd, f.agent)); err != nil {
		t.Fatalf("dispatch wrote no escape snapshot: %v", err)
	}
}

// snapshot reads the dispatch-time snapshot back for assertions.
func (f soh826Fixture) snapshot(t *testing.T) escapeSnapshot {
	t.Helper()
	raw, err := os.ReadFile(EscapeSnapshotPath(f.sd, f.agent))
	if err != nil {
		t.Fatal(err)
	}
	var snap escapeSnapshot
	if err := json.Unmarshal(raw, &snap); err != nil {
		t.Fatal(err)
	}
	return snap
}

// touchMain rewrites one main-checkout file and pins its mtime, standing
// in for the worker's edit landing there. The mtime is irrelevant to the
// snapshot comparison; pinning keeps hostile-clock variants honest.
func (f soh826Fixture) touchMain(t *testing.T, rel string, when time.Time) {
	t.Helper()
	p := filepath.Join(f.main, filepath.FromSlash(rel))
	if err := os.WriteFile(p, []byte("package src\n// edited\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(p, when, when); err != nil {
		t.Fatal(err)
	}
}

func (f soh826Fixture) settle(t *testing.T, role string) []ReportWarning {
	t.Helper()
	return SettledWorktreeEscapeWarnings(f.agent, role, f.sd, f.report, f.env)
}

// soh826Git runs one git command in the fixture's main checkout with the
// fixture's hermetic environment plus a commit identity, and returns its
// trimmed output; a failed command fails the test.
func (f soh826Fixture) git(t *testing.T, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", f.main}, args...)...)
	env := f.env.Clone()
	env["GIT_AUTHOR_NAME"] = "t"
	env["GIT_AUTHOR_EMAIL"] = "t@example.invalid"
	env["GIT_COMMITTER_NAME"] = "t"
	env["GIT_COMMITTER_EMAIL"] = "t@example.invalid"
	cmd.Env = env.List()
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

// pinMtime sets one main-checkout file's mtime (and atime) to when: the
// clock a `git mv` leaves the moved file with, untouched by the move.
func (f soh826Fixture) pinMtime(t *testing.T, rel string, when time.Time) {
	t.Helper()
	if err := os.Chtimes(filepath.Join(f.main, filepath.FromSlash(rel)), when, when); err != nil {
		t.Fatal(err)
	}
}

// pinDirMtime sets a main-checkout directory's mtime (and atime) to when.
func (f soh826Fixture) pinDirMtime(t *testing.T, rel string, when time.Time) {
	t.Helper()
	if err := os.Chtimes(filepath.Join(f.main, filepath.FromSlash(rel)), when, when); err != nil {
		t.Fatal(err)
	}
}

// TestSoh826WorktreeCleanMainOwnedChangedWarns is F1.1's warning shape:
// the worktree is clean, the main checkout changed an owned file after
// the dispatch, and settle warns once with the exact text — the count and
// the path.
func TestSoh826WorktreeCleanMainOwnedChangedWarns(t *testing.T) {
	f := soh826Repo(t)
	f.brief(t, f.wt, "src/a.go", "src/b.go")
	now := time.Now()
	f.dispatch(t)
	f.touchMain(t, "src/a.go", now)
	got := f.settle(t, "implementer")
	if len(got) != 1 {
		t.Fatalf("warnings=%d, want 1: %#v", len(got), got)
	}
	// The warning names the main checkout as Git resolved it (the common
	// dir's parent), which on macOS is the symlink-resolved spelling.
	resolvedMain, err := filepath.EvalSymlinks(f.main)
	if err != nil {
		resolvedMain = f.main
	}
	want := fmt.Sprintf("report of '%s' declares Worktree %s, which has no changes, but the main checkout %s changed 1 owned file(s) during the task (src/a.go); the edits may have landed outside the worktree", f.agent, f.wt, resolvedMain)
	if got[0].Kind != WarningWorktreeEscape || got[0].Message != want {
		t.Fatalf("warning=%#v\nwant message:\n%s", got[0], want)
	}
}

// TestSoh826SnapshotRecordsLiteralPaths proves E1's record: the snapshot
// holds this dispatch's report path, the main checkout as Git resolved
// it, the literal owned paths in brief order, and for each — the dirty,
// the untracked and the clean ones alike — the full mode and the content
// marker. The listing-based status field is gone, and a path that does
// not exist yet is recorded as `absent`, never dropped.
func TestSoh826SnapshotRecordsLiteralPaths(t *testing.T) {
	f := soh826Repo(t)
	f.brief(t, f.wt, "src/a.go", "src/b.go", "src/new.go")
	f.touchMain(t, "src/a.go", time.Now())
	if err := os.WriteFile(filepath.Join(f.main, "src", "new.go"), []byte("package src\n// new\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	f.dispatch(t)
	snap := f.snapshot(t)
	if snap.Version != 3 || snap.Report != f.report {
		t.Fatalf("snapshot=%#v, want version 3 for report %s", snap, f.report)
	}
	resolvedMain, err := filepath.EvalSymlinks(f.main)
	if err != nil {
		resolvedMain = f.main
	}
	if snap.Main != resolvedMain {
		t.Fatalf("snapshot main=%q, want %q", snap.Main, resolvedMain)
	}
	if snap.Overflow {
		t.Fatal("small snapshot must not overflow")
	}
	if len(snap.Paths) != 3 || snap.Paths[0] != "src/a.go" || snap.Paths[2] != "src/new.go" {
		t.Fatalf("paths=%v, want the three literal owned paths in brief order", snap.Paths)
	}
	sum := sha256.Sum256([]byte("package src\n// edited\n"))
	if entry := snap.Entries["src/a.go"]; entry.Mode != soh826FileMode() || entry.Content != hex.EncodeToString(sum[:]) {
		t.Fatalf("src/a.go entry=%#v, want mode '600' and the content SHA-256", entry)
	}
	if entry := snap.Entries["src/new.go"]; entry.Mode != soh826FileMode() || entry.Content == "" {
		t.Fatalf("src/new.go entry=%#v, want mode '600' and a content marker", entry)
	}
	// The clean baseline: the untouched owned file carries its mode and
	// its content hash.
	cleanSum := sha256.Sum256([]byte("package src\n"))
	if entry := snap.Entries["src/b.go"]; entry.Mode != soh826FileMode() || entry.Content != hex.EncodeToString(cleanSum[:]) {
		t.Fatalf("src/b.go entry=%#v, want mode '600' and the content SHA-256", entry)
	}
	if _, listed := snap.Entries["src/other.go"]; listed {
		t.Fatal("a non-owned path must not be recorded")
	}
}

// TestSoh826UntrackedOwnedChangedWarns: a literal owned path recorded
// `absent` at dispatch that appears during the task counts (E2: appeared).
func TestSoh826UntrackedOwnedChangedWarns(t *testing.T) {
	f := soh826Repo(t)
	f.brief(t, f.wt, "src/new.go")
	now := time.Now()
	f.dispatch(t)
	if entry := f.snapshot(t).Entries["src/new.go"]; entry.Content != "absent" {
		t.Fatalf("snapshot entry=%#v, want the absent marker for the not-yet-existing path", entry)
	}
	f.touchMain(t, "src/new.go", now)
	got := f.settle(t, "implementer")
	if len(got) != 1 || !strings.Contains(got[0].Message, "(src/new.go)") {
		t.Fatalf("warnings=%#v, want one naming src/new.go", got)
	}
}

// TestSoh826WorktreeDirtyNoWarning is the dirty-worktree abstention: the
// worktree has a change, so the edits did not escape — no warning, even
// with the main checkout also changed after the dispatch.
func TestSoh826WorktreeDirtyNoWarning(t *testing.T) {
	f := soh826Repo(t)
	f.brief(t, f.wt, "src/a.go")
	now := time.Now()
	f.dispatch(t)
	f.touchMain(t, "src/a.go", now)
	p := filepath.Join(f.wt, "src", "a.go")
	if err := os.WriteFile(p, []byte("package src\n// worktree edit\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := f.settle(t, "implementer"); len(got) != 0 {
		t.Fatalf("warnings=%#v, want none for a dirty worktree", got)
	}
}

// TestSoh826OwnedDirtBeforeDispatchNoWarning is F3.1: the owned dirt was
// present before the dispatch and stayed untouched — the snapshot
// recorded it and settle reads the same mode and content, so nothing
// warns.
func TestSoh826OwnedDirtBeforeDispatchNoWarning(t *testing.T) {
	f := soh826Repo(t)
	f.brief(t, f.wt, "src/a.go")
	f.touchMain(t, "src/a.go", time.Now())
	f.dispatch(t)
	if got := f.settle(t, "implementer"); len(got) != 0 {
		t.Fatalf("warnings=%#v, want none for pre-dispatch dirt left untouched", got)
	}
}

// TestSoh826NonOwnedChangedNoWarning: the main checkout changed only a
// file the brief does not own — no warning.
func TestSoh826NonOwnedChangedNoWarning(t *testing.T) {
	f := soh826Repo(t)
	f.brief(t, f.wt, "src/a.go", "src/b.go")
	now := time.Now()
	f.dispatch(t)
	f.touchMain(t, "src/other.go", now)
	if got := f.settle(t, "implementer"); len(got) != 0 {
		t.Fatalf("warnings=%#v, want none for a non-owned change", got)
	}
}

// TestSoh826MainCheckoutDeclaredNoWarning: the declared Worktree is the
// main checkout itself — nothing escaped it, and the dispatch writes no
// snapshot either.
func TestSoh826MainCheckoutDeclaredNoWarning(t *testing.T) {
	f := soh826Repo(t)
	f.brief(t, f.main, "src/a.go")
	now := time.Now()
	WriteEscapeSnapshot(f.sd, f.agent, "implementer", f.report, f.env)
	if _, err := os.Stat(EscapeSnapshotPath(f.sd, f.agent)); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("a main-checkout declaration must write no snapshot: %v", err)
	}
	f.touchMain(t, "src/a.go", now)
	if got := f.settle(t, "implementer"); len(got) != 0 {
		t.Fatalf("warnings=%#v, want none when the main checkout is the declared tree", got)
	}
}

// TestSoh826ReadOnlyRoleNoWarning: a read-only role (reviewer included)
// never warns and never writes a snapshot, even under the full warning
// condition.
func TestSoh826ReadOnlyRoleNoWarning(t *testing.T) {
	f := soh826Repo(t)
	f.brief(t, f.wt, "src/a.go")
	now := time.Now()
	for _, role := range []string{"reviewer", "security-reviewer", "scouter", "planner"} {
		WriteEscapeSnapshot(f.sd, f.agent, role, f.report, f.env)
		if _, err := os.Stat(EscapeSnapshotPath(f.sd, f.agent)); !errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("role %s wrote a snapshot: %v", role, err)
		}
		f.touchMain(t, "src/a.go", now)
		if got := f.settle(t, role); len(got) != 0 {
			t.Fatalf("role %s: warnings=%#v, want none", role, got)
		}
	}
}

// TestSoh826BoundaryMoreThanThreePaths covers the [boundary] marker: more
// than three owned files changed after the dispatch — the count is the
// full one and the preview names the first three sorted.
func TestSoh826BoundaryMoreThanThreePaths(t *testing.T) {
	f := soh826Repo(t)
	f.brief(t, f.wt, "src/a.go", "src/b.go", "src/c.go", "src/d.go", "src/e.go")
	now := time.Now()
	f.dispatch(t)
	// Written out of order: the warning must still sort.
	for _, rel := range []string{"src/e.go", "src/b.go", "src/c.go", "src/a.go", "src/d.go"} {
		f.touchMain(t, rel, now)
	}
	got := f.settle(t, "implementer")
	if len(got) != 1 {
		t.Fatalf("warnings=%d, want 1", len(got))
	}
	if !strings.Contains(got[0].Message, "changed 5 owned file(s) during the task (src/a.go, src/b.go, src/c.go)") {
		t.Fatalf("message misses the count and the sorted first three:\n%s", got[0].Message)
	}
}

// TestSoh826BoundaryLiteralCount covers the [boundary] marker of the
// literal-item bound: zero literal items write no snapshot at all (a
// glob-only or a directory-only brief), exactly escapeSnapshotMaxPaths
// items are recorded, and one over turns the snapshot into an overflow
// record settle abstains on.
func TestSoh826BoundaryLiteralCount(t *testing.T) {
	t.Run("no literal item writes no snapshot", func(t *testing.T) {
		for name, owned := range map[string][]string{
			"glob only": {"src/*.go", "src/**/*.go"},
			"directory": {"src/"},
			"hostile":   {"../evil", "/etc/passwd"},
			"empty":     {},
		} {
			f := soh826Repo(t)
			f.brief(t, f.wt, owned...)
			WriteEscapeSnapshot(f.sd, f.agent, "implementer", f.report, f.env)
			if _, err := os.Stat(EscapeSnapshotPath(f.sd, f.agent)); !errors.Is(err, fs.ErrNotExist) {
				t.Fatalf("%s: a brief without a literal owned item must write no snapshot: %v", name, err)
			}
		}
	})
	t.Run("exactly the cap is recorded", func(t *testing.T) {
		f := soh826Repo(t)
		owned := make([]string, 0, escapeSnapshotMaxPaths)
		for i := 0; i < escapeSnapshotMaxPaths; i++ {
			rel := fmt.Sprintf("src/bulk-%04d.go", i)
			owned = append(owned, rel)
			p := filepath.Join(f.main, "src", fmt.Sprintf("bulk-%04d.go", i))
			if err := os.WriteFile(p, []byte("package src\n"), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		f.brief(t, f.wt, owned...)
		f.dispatch(t)
		snap := f.snapshot(t)
		if snap.Overflow {
			t.Fatal("exactly the cap must not overflow")
		}
		if len(snap.Entries) != escapeSnapshotMaxPaths || len(snap.Paths) != escapeSnapshotMaxPaths {
			t.Fatalf("entries=%d paths=%d, want the %d bound", len(snap.Entries), len(snap.Paths), escapeSnapshotMaxPaths)
		}
	})
	t.Run("one over the cap overflows and abstains", func(t *testing.T) {
		f := soh826Repo(t)
		owned := make([]string, 0, escapeSnapshotMaxPaths+1)
		for i := 0; i <= escapeSnapshotMaxPaths; i++ {
			rel := fmt.Sprintf("src/bulk-%04d.go", i)
			owned = append(owned, rel)
			p := filepath.Join(f.main, "src", fmt.Sprintf("bulk-%04d.go", i))
			if err := os.WriteFile(p, []byte("package src\n"), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		f.brief(t, f.wt, owned...)
		f.dispatch(t)
		snap := f.snapshot(t)
		if !snap.Overflow {
			t.Fatalf("snapshot must record the overflow flag: entries=%d overflow=%v", len(snap.Entries), snap.Overflow)
		}
		if len(snap.Entries) != 0 || len(snap.Paths) != 0 {
			t.Fatalf("overflow record must carry no entries and no paths: entries=%d paths=%d", len(snap.Entries), len(snap.Paths))
		}
		f.touchMain(t, "src/a.go", time.Now())
		if got := f.settle(t, "implementer"); len(got) != 0 {
			t.Fatalf("warnings=%#v, want an overflowed snapshot to abstain", got)
		}
	})
}

// TestSoh826BoundaryOversizeFileIsSizeOnly covers the 32 MiB bound: a
// file over it is recorded as its size, a size change warns, and a content
// change under the same size is the bound's blind spot (no warning) —
// recorded here so the limitation stays visible.
func TestSoh826BoundaryOversizeFileIsSizeOnly(t *testing.T) {
	f := soh826Repo(t)
	f.brief(t, f.wt, "src/big.go")
	p := filepath.Join(f.main, "src", "big.go")
	content := bytes.Repeat([]byte("x"), escapeSnapshotMaxBytes+1)
	if err := os.WriteFile(p, content, 0o600); err != nil {
		t.Fatal(err)
	}
	f.dispatch(t)
	if entry := f.snapshot(t).Entries["src/big.go"]; entry.Content != fmt.Sprintf("size:%d", len(content)) {
		t.Fatalf("oversize entry=%#v, want the size marker", entry)
	}
	// Same size, different content: the bound gives up on the hash.
	other := bytes.Repeat([]byte("y"), escapeSnapshotMaxBytes+1)
	if err := os.WriteFile(p, other, 0o600); err != nil {
		t.Fatal(err)
	}
	if got := f.settle(t, "implementer"); len(got) != 0 {
		t.Fatalf("warnings=%#v, want none: the size marker did not change", got)
	}
	// A size change warns.
	if err := os.WriteFile(p, bytes.Repeat([]byte("z"), escapeSnapshotMaxBytes), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := f.settle(t, "implementer"); len(got) != 1 || !strings.Contains(got[0].Message, "(src/big.go)") {
		t.Fatalf("warnings=%#v, want one naming src/big.go", got)
	}
}

// TestSoh826Abstains: every silent path — no Worktree: declaration, a
// missing snapshot, a malformed snapshot, a foreign snapshot (another
// dispatch's report path), a worktree that is no repository, a worktree
// that does not exist, and a hostile owned item that escapes the tree.
func TestSoh826Abstains(t *testing.T) {
	now := time.Now()
	t.Run("no worktree line", func(t *testing.T) {
		f := soh826Repo(t)
		f.brief(t, "", "src/a.go")
		f.touchMain(t, "src/a.go", now)
		if got := f.settle(t, "implementer"); len(got) != 0 {
			t.Fatalf("warnings=%#v, want none without a Worktree: line", got)
		}
	})
	t.Run("no snapshot", func(t *testing.T) {
		f := soh826Repo(t)
		f.brief(t, f.wt, "src/a.go")
		f.touchMain(t, "src/a.go", now)
		if got := f.settle(t, "implementer"); len(got) != 0 {
			t.Fatalf("warnings=%#v, want none without a dispatch snapshot", got)
		}
	})
	t.Run("malformed snapshot", func(t *testing.T) {
		f := soh826Repo(t)
		f.brief(t, f.wt, "src/a.go")
		f.dispatch(t)
		if err := os.WriteFile(EscapeSnapshotPath(f.sd, f.agent), []byte("{not json"), 0o600); err != nil {
			t.Fatal(err)
		}
		f.touchMain(t, "src/a.go", now)
		if got := f.settle(t, "implementer"); len(got) != 0 {
			t.Fatalf("warnings=%#v, want none for a malformed snapshot", got)
		}
	})
	t.Run("foreign snapshot", func(t *testing.T) {
		f := soh826Repo(t)
		f.brief(t, f.wt, "src/a.go")
		f.dispatch(t)
		// F3.2: a snapshot of another dispatch — a different report path —
		// never matches this settle, even with the full warning condition.
		raw, err := os.ReadFile(EscapeSnapshotPath(f.sd, f.agent))
		if err != nil {
			t.Fatal(err)
		}
		var snap map[string]any
		if err := json.Unmarshal(raw, &snap); err != nil {
			t.Fatal(err)
		}
		snap["report"] = filepath.Join(f.sd, "reports", "other.md")
		data, err := json.Marshal(snap)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(EscapeSnapshotPath(f.sd, f.agent), data, 0o600); err != nil {
			t.Fatal(err)
		}
		f.touchMain(t, "src/a.go", now)
		if got := f.settle(t, "implementer"); len(got) != 0 {
			t.Fatalf("warnings=%#v, want none for another dispatch's snapshot", got)
		}
	})
	t.Run("worktree not a repository", func(t *testing.T) {
		f := soh826Repo(t)
		plain := t.TempDir()
		f.brief(t, plain, "src/a.go")
		f.touchMain(t, "src/a.go", now)
		if got := f.settle(t, "implementer"); len(got) != 0 {
			t.Fatalf("warnings=%#v, want none for a non-repository tree", got)
		}
	})
	t.Run("worktree gone", func(t *testing.T) {
		f := soh826Repo(t)
		gone := filepath.Join(f.wt, "removed")
		f.brief(t, gone, "src/a.go")
		if err := os.RemoveAll(f.wt); err != nil {
			t.Fatal(err)
		}
		f.touchMain(t, "src/a.go", now)
		if got := f.settle(t, "implementer"); len(got) != 0 {
			t.Fatalf("warnings=%#v, want none for a missing worktree", got)
		}
	})
	t.Run("hostile owned item", func(t *testing.T) {
		f := soh826Repo(t)
		f.brief(t, f.wt, "../evil", "/etc/passwd", "src/a.go")
		f.dispatch(t)
		snap := f.snapshot(t)
		// The hostile items are refused by the validation and never reach
		// a read; only the literal owned path is recorded.
		if len(snap.Paths) != 1 || snap.Paths[0] != "src/a.go" {
			t.Fatalf("paths=%v, want only the clean literal owned path", snap.Paths)
		}
		f.touchMain(t, "src/a.go", now)
		got := f.settle(t, "implementer")
		if len(got) != 1 || !strings.Contains(got[0].Message, "changed 1 owned file(s) during the task (src/a.go)") {
			t.Fatalf("warnings=%#v, want only src/a.go to count", got)
		}
	})
}

// TestSoh826GlobAndDirectoryItemsNotRecorded is the E1 boundary of the
// new design: a glob item and a directory item are not recorded. A
// glob-only or directory-only brief writes no snapshot; beside a literal
// item they stay out of the record, and a change under the glob's reach
// warns nothing while the literal item's own change does.
func TestSoh826GlobAndDirectoryItemsNotRecorded(t *testing.T) {
	f := soh826Repo(t)
	f.brief(t, f.wt, "src/*.go", "src/", "src/b.go")
	now := time.Now()
	f.dispatch(t)
	snap := f.snapshot(t)
	if len(snap.Paths) != 1 || snap.Paths[0] != "src/b.go" {
		t.Fatalf("paths=%v, want only the literal item src/b.go", snap.Paths)
	}
	for _, p := range snap.Paths {
		if strings.ContainsAny(p, "*?[") || strings.HasSuffix(p, "/") {
			t.Fatalf("recorded path %q carries a glob character or a trailing slash", p)
		}
	}
	if _, ok := snap.Entries["src/a.go"]; ok {
		t.Fatal("a file under the glob's reach must not be recorded")
	}
	// The glob-matched file changes: nothing recorded it, so nothing warns.
	f.touchMain(t, "src/a.go", now)
	if got := f.settle(t, "implementer"); len(got) != 0 {
		t.Fatalf("warnings=%#v, want silence for a change under a glob item", got)
	}
	// The literal item changes: it warns.
	f.touchMain(t, "src/b.go", now)
	got := f.settle(t, "implementer")
	if len(got) != 1 || !strings.Contains(got[0].Message, "(src/b.go)") {
		t.Fatalf("warnings=%#v, want one naming the literal owned src/b.go", got)
	}
}

// TestSoh826SpecialModeBitChangeWarns is E2's identity bound: the
// comparison carries the full FileMode, so a change of a special bit
// alone — the permission digits untouched — warns where a comparison of
// `Perm()` alone would see the same mode. The sticky-bit variant changes
// a directory item's special bit and runs on every platform; the setuid
// variant needs a platform whose chmod keeps the bit on a regular file
// (macOS drops it) and skips there.
func TestSoh826SpecialModeBitChangeWarns(t *testing.T) {
	t.Run("sticky bit on a directory item", func(t *testing.T) {
		f := soh826Repo(t)
		// A directory item spelled without its trailing slash is a
		// literal owned path and records its own mode. The shared item
		// reader keeps a lone backticked name even without a path shape
		// (the lint's bare-name rule), so the item is quoted.
		f.brief(t, f.wt, "`src`")
		f.dispatch(t)
		if entry := f.snapshot(t).Entries["src"]; entry.Mode == "" {
			t.Fatalf("snapshot entry=%#v, want the directory's recorded mode", entry)
		}
		// Control before the change: the untouched item stays quiet.
		if got := f.settle(t, "implementer"); len(got) != 0 {
			t.Fatalf("warnings=%#v, want none before the mode change", got)
		}
		p := filepath.Join(f.main, "src")
		// The system chmod: this host's Go os.Chmod drops the sticky bit
		// silently, the shell tool sets it.
		if out, err := exec.Command("chmod", "+t", p).CombinedOutput(); err != nil {
			t.Skipf("chmod +t is unavailable: %v: %s", err, out)
		}
		info, err := os.Lstat(p)
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode()&os.ModeSticky == 0 {
			t.Skipf("the platform dropped the sticky bit: mode=%v", info.Mode())
		}
		// The permission digits are untouched (0700 before and after):
		// only the special bit differs, and only the full mode catches it.
		got := f.settle(t, "implementer")
		if len(got) != 1 || !strings.Contains(got[0].Message, "(src)") {
			t.Fatalf("warnings=%#v, want one naming the sticky-changed src", got)
		}
	})
	t.Run("setuid bit on a regular file", func(t *testing.T) {
		f := soh826Repo(t)
		f.brief(t, f.wt, "src/c.go", "src/d.go")
		f.dispatch(t)
		if entry := f.snapshot(t).Entries["src/c.go"]; entry.Mode != soh826FileMode() {
			t.Fatalf("snapshot entry=%#v, want mode '600' at dispatch", entry)
		}
		// Control before the change: the untouched owned files stay quiet.
		if got := f.settle(t, "implementer"); len(got) != 0 {
			t.Fatalf("warnings=%#v, want none before the mode change", got)
		}
		p := filepath.Join(f.main, "src", "c.go")
		// The system chmod: this host's Go os.Chmod drops the setuid bit
		// silently, the shell tool sets it.
		if out, err := exec.Command("chmod", "4600", p).CombinedOutput(); err != nil {
			t.Skipf("chmod 4600 is unavailable: %v: %s", err, out)
		}
		info, err := os.Lstat(p)
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode()&os.ModeSetuid == 0 {
			t.Skipf("the platform dropped the setuid bit: mode=%v", info.Mode())
		}
		// The permission digits are untouched (0600 before and after): only
		// the special bit differs, and only the full mode catches it.
		got := f.settle(t, "implementer")
		if len(got) != 1 || !strings.Contains(got[0].Message, "(src/c.go)") {
			t.Fatalf("warnings=%#v, want one naming the setuid-changed src/c.go", got)
		}
	})
}

// TestSoh826SymlinkRetargetedWarns is class variant F2.2: a symlink
// retargeted to another file with the same content keeps mode and the
// followed content, so only the recorded link target text tells the two
// apart — and it warns.
func TestSoh826SymlinkRetargetedWarns(t *testing.T) {
	f := soh826Repo(t)
	p := filepath.Join(f.main, "src", "b.go")
	if err := os.Remove(p); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("a.go", p); err != nil {
		t.Skipf("symlinks are unavailable: %v", err)
	}
	f.git(t, "add", "--all")
	f.git(t, "commit", "-qm", "make b a symlink to a")
	f.brief(t, f.wt, "src/b.go")
	f.dispatch(t)
	if entry := f.snapshot(t).Entries["src/b.go"]; entry.Content != "link:a.go" {
		t.Fatalf("snapshot entry=%#v, want the link target text a.go", entry)
	}
	if err := os.Remove(p); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("c.go", p); err != nil {
		t.Fatal(err)
	}
	f.git(t, "add", "--all")
	f.git(t, "commit", "-qm", "retarget the symlink to same-content c")
	got := f.settle(t, "implementer")
	if len(got) != 1 || !strings.Contains(got[0].Message, "(src/b.go)") {
		t.Fatalf("warnings=%#v, want one for the retargeted symlink", got)
	}
}

// TestSoh826SymlinkReplacedByRegularFileWarns is class variant F2.1: a
// clean owned symlink is recorded by its own Lstat identity — mode and
// `link:` target text, never the followed file — and a regular file
// carrying the target's content replaces it: the identity change warns
// even though the content hash would be the same.
func TestSoh826SymlinkReplacedByRegularFileWarns(t *testing.T) {
	f := soh826Repo(t)
	p := filepath.Join(f.main, "src", "c.go")
	if err := os.Remove(p); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("a.go", p); err != nil {
		t.Skipf("symlinks are unavailable: %v", err)
	}
	f.git(t, "add", "--all")
	f.git(t, "commit", "-qm", "replace c with a symlink to a")
	f.brief(t, f.wt, "src/c.go")
	f.dispatch(t)
	if entry := f.snapshot(t).Entries["src/c.go"]; entry.Content != "link:a.go" {
		t.Fatalf("snapshot entry=%#v, want the link target text, not the followed file", entry)
	}
	// The escape: a regular file with the target's exact content.
	target, err := os.ReadFile(filepath.Join(f.main, "src", "a.go"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(p); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, target, 0o600); err != nil {
		t.Fatal(err)
	}
	f.git(t, "add", "--all")
	f.git(t, "commit", "-qm", "replace the symlink with a same-content regular file")
	got := f.settle(t, "implementer")
	if len(got) != 1 || !strings.Contains(got[0].Message, "(src/c.go)") {
		t.Fatalf("warnings=%#v, want one for the symlink-to-regular replacement", got)
	}
}

// TestSoh826SymlinkOutsideCheckoutRecordsTargetOnly is class variant
// F2.3: a symlink pointing outside the main checkout is recorded by its
// target text and never read through — the snapshot holds the `link:`
// marker, and editing the outside file the link points at changes
// nothing the snapshot or settle ever read, so settle stays quiet.
func TestSoh826SymlinkOutsideCheckoutRecordsTargetOnly(t *testing.T) {
	f := soh826Repo(t)
	outside := filepath.Join(f.sd, "outside.txt")
	if err := os.WriteFile(outside, []byte("outside content\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(f.main, "src", "d.go")
	if err := os.Remove(p); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, p); err != nil {
		t.Skipf("symlinks are unavailable: %v", err)
	}
	f.git(t, "add", "--all")
	f.git(t, "commit", "-qm", "link d to a file outside the checkout")
	f.brief(t, f.wt, "src/d.go")
	f.dispatch(t)
	if entry := f.snapshot(t).Entries["src/d.go"]; entry.Content != "link:"+outside {
		t.Fatalf("snapshot entry=%#v, want the raw link target text %q, never the outside file's content", entry, outside)
	}
	// The hostile probe: the outside file changes; nothing inside the
	// checkout did, so settle must stay quiet.
	if err := os.WriteFile(outside, []byte("outside content edited\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := f.settle(t, "implementer"); len(got) != 0 {
		t.Fatalf("warnings=%#v, want silence: the link's target changed outside the checkout, the link itself did not", got)
	}
}

// TestSoh826TrailingSpaceOwnedPathEditWarns is the checklist's
// edge-whitespace path: the owned item “ `src/space.go ` “ keeps its
// exact bytes (the backticked token counts exactly as written), the
// snapshot records the real name with the real content hash, and the
// committed edit during the task warns under that name — a trimmed name
// would warn nothing.
func TestSoh826TrailingSpaceOwnedPathEditWarns(t *testing.T) {
	f := soh826Repo(t)
	const rel = "src/space.go "
	if err := os.WriteFile(filepath.Join(f.main, filepath.FromSlash(rel)), []byte("package src\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	f.git(t, "add", "--all")
	f.git(t, "commit", "-qm", "add trailing space file")
	f.brief(t, f.wt, "`"+rel+"`")
	f.dispatch(t)
	sum := sha256.Sum256([]byte("package src\n"))
	if entry := f.snapshot(t).Entries[rel]; entry.Mode != soh826FileMode() || entry.Content != hex.EncodeToString(sum[:]) {
		t.Fatalf("snapshot entry=%#v, want the raw path %q with mode 0600 and the content SHA-256", entry, rel)
	}
	if _, trimmed := f.snapshot(t).Entries["src/space.go"]; trimmed {
		t.Fatal("the trimmed spelling must not be recorded")
	}
	f.touchMain(t, rel, time.Now())
	f.git(t, "add", "--all")
	f.git(t, "commit", "-qm", "edit trailing space file")
	got := f.settle(t, "implementer")
	if len(got) != 1 || !strings.Contains(got[0].Message, "("+rel+")") {
		t.Fatalf("warnings=%#v, want one naming %q", got, rel)
	}
}

// TestSoh826LeadingSpaceOwnedPathEditWarns: the same at a leading space,
// at the checkout root, where the trimmed name would collide with nothing
// and warn nothing.
func TestSoh826LeadingSpaceOwnedPathEditWarns(t *testing.T) {
	f := soh826Repo(t)
	const rel = " space.go"
	if err := os.WriteFile(filepath.Join(f.main, rel), []byte("package main\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	f.git(t, "add", "--all")
	f.git(t, "commit", "-qm", "add root leading space file")
	f.brief(t, f.wt, "`"+rel+"`")
	f.dispatch(t)
	if entry := f.snapshot(t).Entries[rel]; entry.Content == "absent" || entry.Content == "" {
		t.Fatalf("snapshot entry=%#v, want the raw path %q recorded with real content", entry, rel)
	}
	f.touchMain(t, rel, time.Now())
	f.git(t, "add", "--all")
	f.git(t, "commit", "-qm", "edit root leading space file")
	got := f.settle(t, "implementer")
	if len(got) != 1 || !strings.Contains(got[0].Message, "("+rel+")") {
		t.Fatalf("warnings=%#v, want one naming %q", got, rel)
	}
}

// TestSoh826SnapshotPathSymlinkNotFollowed is the [hostile] marker of
// the write: a symlink planted at the snapshot path is replaced by the
// rename, never written through — the link target keeps its bytes and
// the snapshot stands as a regular file with this dispatch's record.
func TestSoh826SnapshotPathSymlinkNotFollowed(t *testing.T) {
	f := soh826Repo(t)
	f.brief(t, f.wt, "src/a.go")
	target := filepath.Join(t.TempDir(), "planted.txt")
	if err := os.WriteFile(target, []byte("planted content\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	snapPath := EscapeSnapshotPath(f.sd, f.agent)
	if err := os.Symlink(target, snapPath); err != nil {
		t.Skipf("symlinks are unavailable: %v", err)
	}
	WriteEscapeSnapshot(f.sd, f.agent, "implementer", f.report, f.env)
	info, err := os.Lstat(snapPath)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode()&os.ModeSymlink != 0 {
		t.Fatalf("the snapshot path is still a symlink: %v", info.Mode())
	}
	if !info.Mode().IsRegular() {
		t.Fatalf("the snapshot path is not a regular file: %v", info.Mode())
	}
	raw, err := os.ReadFile(target)
	if err != nil {
		t.Fatal(err)
	}
	if string(raw) != "planted content\n" {
		t.Fatalf("the planted target was written through: %q", raw)
	}
	if snap := f.snapshot(t); snap.Version != 3 || len(snap.Entries) != 1 {
		t.Fatalf("snapshot=%#v, want the regular v3 record", snap)
	}
	// No temporary file is left beside the snapshot.
	entries, err := os.ReadDir(f.sd)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".escape-snapshot-") {
			t.Fatalf("temporary snapshot file left behind: %s", e.Name())
		}
	}
}

// TestSoh826IgnoredOwnedFileEditWarns: an owned file the checkout's
// ignore rules hide is still a literal owned path, so it is recorded and
// an edit of it in the main checkout warns — no Git listing decides what
// is recorded any more.
func TestSoh826IgnoredOwnedFileEditWarns(t *testing.T) {
	f := soh826Repo(t)
	if err := os.WriteFile(filepath.Join(f.main, ".gitignore"), []byte("src/gen.go\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.main, "src", "gen.go"), []byte("package src\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	f.brief(t, f.wt, "src/gen.go")
	f.dispatch(t)
	if _, ok := f.snapshot(t).Entries["src/gen.go"]; !ok {
		t.Fatalf("snapshot entries=%v, want the ignored owned src/gen.go", f.snapshot(t).Entries)
	}
	f.touchMain(t, "src/gen.go", time.Now())
	got := f.settle(t, "implementer")
	if len(got) != 1 || got[0].Kind != WarningWorktreeEscape || !strings.Contains(got[0].Message, "changed 1 owned file(s) during the task (src/gen.go)") {
		t.Fatalf("warnings=%#v, want one escape warning naming src/gen.go", got)
	}
}

// soh826Settle drives the real settle path — the same entry the
// slice-time tests use (WaitFor over the queued probe fixture, stdout and
// stderr captured) — with the linked-worktree git fixture, a brief
// declaring it, and the dispatch-time snapshot over the probe's own state
// dir. worktreeDirty stands in for the dirty-worktree abstention: the
// worktree itself carries a change.
func soh826Settle(t *testing.T, worktreeDirty bool) (stderr, out string, code int) {
	t.Helper()
	g := soh826Repo(t)
	p := newQueuedProbeFixture(t, "idle", "5", "done screen\n", nil)
	p.env["HERDR_WORKSPACE_ID"] = "ws"
	// The settle check runs read-only Git: the probe's PATH holds only the
	// fake CLI, so the real git joins it after the fake bin, with a fixture
	// HOME (the check's own environment stays hermetic).
	gitHome := t.TempDir()
	p.env["PATH"] = p.env["PATH"] + string(filepath.ListSeparator) + testutil.HostPath()
	p.env["HOME"], p.env["USERPROFILE"], p.env["XDG_CONFIG_HOME"] = gitHome, gitHome, gitHome
	p.env["GIT_CONFIG_NOSYSTEM"] = "1"
	brief := "# Brief — SOH-826\n\nType: backend\nWorktree: " + g.wt + "\n\n## Owned files\n\n- src/a.go\n\n## Forbidden\n- Nothing.\n"
	if err := os.MkdirAll(filepath.Join(p.sd, "briefs"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(p.sd, "briefs", "worker.md"), []byte(brief), 0o600); err != nil {
		t.Fatal(err)
	}
	report := filepath.Join(p.sd, "reports", "worker.md")
	if err := os.MkdirAll(filepath.Dir(report), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(report, []byte("# Report\n\n- [done] the slice\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	WriteEscapeSnapshot(p.sd, "worker", "implementer", report, p.env)
	if _, err := os.Stat(EscapeSnapshotPath(p.sd, "worker")); err != nil {
		t.Fatalf("no dispatch snapshot for the settle path: %v", err)
	}
	// The last-report marker the dispatch also writes: the settle path's
	// report lookup resolves the report through it.
	marker := core.LastReportPath(p.sd, "worker")
	if err := os.WriteFile(marker, []byte(report+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	g.touchMain(t, "src/a.go", now)
	if worktreeDirty {
		p2 := filepath.Join(g.wt, "src", "a.go")
		if err := os.WriteFile(p2, []byte("package src\n// worktree edit\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	friction := filepath.Join(t.TempDir(), "friction.log")
	oldFriction := frictionLogFile
	SetFrictionLogFile(friction)
	var stdout, stderrBuf bytes.Buffer
	oldOut, oldErr := platform.Stdout, platform.Stderr
	platform.Stdout, platform.Stderr = &stdout, &stderrBuf
	code = WaitFor([]string{"worker"}, p.sd, p.ctx, p.env, 5000, false, "")
	platform.Stdout, platform.Stderr = oldOut, oldErr
	SetFrictionLogFile(oldFriction)
	return stderrBuf.String(), stdout.String(), code
}

// TestSoh826SettleWarnsOnce is F1.1 over the real settle path: the
// declared worktree stayed clean, the main checkout changed the owned file
// after the dispatch, and wait prints the warning exactly once.
func TestSoh826SettleWarnsOnce(t *testing.T) {
	errText, out, code := soh826Settle(t, false)
	if code != 0 || !strings.Contains(out, `"status":"done"`) {
		t.Fatalf("code=%d out=%q", code, out)
	}
	if n := strings.Count(errText, "declares Worktree"); n != 1 {
		t.Fatalf("want the worktree-escape warning exactly once, got %d: stderr=%q", n, errText)
	}
	if !strings.Contains(errText, "which has no changes") || !strings.Contains(errText, "changed 1 owned file(s) during the task (src/a.go)") {
		t.Fatalf("stderr lacks the warning's claim: %q", errText)
	}
}

// TestSoh826SettleDirtyWorktreeSilent is the dirty-worktree abstention
// over the real settle path: the worktree carries the change, so settle
// stays quiet about it.
func TestSoh826SettleDirtyWorktreeSilent(t *testing.T) {
	errText, out, code := soh826Settle(t, true)
	if code != 0 || !strings.Contains(out, `"status":"done"`) {
		t.Fatalf("code=%d out=%q", code, out)
	}
	if strings.Contains(errText, "declares Worktree") {
		t.Fatalf("a dirty worktree must stay silent: stderr=%q", errText)
	}
}

// TestSoh826RenameBeforeDispatchContentEditAfterWarns is class variant
// F1.1: the owned rename happened before the dispatch (the source is
// recorded absent, the destination with its content), the owned content
// was edited after it, and settle warns on the destination — only the
// content hash differs.
func TestSoh826RenameBeforeDispatchContentEditAfterWarns(t *testing.T) {
	f := soh826Repo(t)
	f.brief(t, f.wt, "src/a.go", "src/renamed.go")
	f.git(t, "mv", "src/a.go", "src/renamed.go")
	f.dispatch(t)
	now := time.Now()
	f.touchMain(t, "src/renamed.go", now.Add(-2*time.Hour))
	got := f.settle(t, "implementer")
	if len(got) != 1 || !strings.Contains(got[0].Message, "changed 1 owned file(s) during the task (src/renamed.go)") {
		t.Fatalf("warnings=%#v, want one naming the edited destination src/renamed.go", got)
	}
}

// TestSoh826RenameBeforeDispatchUnrelatedAfterNoWarning is class variant
// F1.2: the owned rename happened before the dispatch and an unrelated
// non-owned file was added after it in the same directory — no recorded
// path changed, so settle stays quiet.
func TestSoh826RenameBeforeDispatchUnrelatedAfterNoWarning(t *testing.T) {
	f := soh826Repo(t)
	f.brief(t, f.wt, "src/a.go", "src/renamed.go")
	f.git(t, "mv", "src/a.go", "src/renamed.go")
	f.dispatch(t)
	now := time.Now()
	f.touchMain(t, "src/unrelated.go", now)
	if got := f.settle(t, "implementer"); len(got) != 0 {
		t.Fatalf("warnings=%#v, want none for an unrelated post-dispatch file", got)
	}
}

// TestSoh826RenameAfterDispatchPreservedMtimeWarns is class variant
// F1.3: the owned `git mv` happened after the dispatch and the moved
// file's mtime was set before the dispatch with os.Chtimes — the clock
// that once hid this rename is gone; the recorded source path is simply
// absent now.
func TestSoh826RenameAfterDispatchPreservedMtimeWarns(t *testing.T) {
	f := soh826Repo(t)
	f.brief(t, f.wt, "src/a.go")
	now := time.Now()
	f.dispatch(t)
	f.git(t, "mv", "src/a.go", "src/renamed.go")
	f.pinMtime(t, "src/renamed.go", now.Add(-2*time.Hour))
	if got := f.settle(t, "implementer"); len(got) != 1 || !strings.Contains(got[0].Message, "changed 1 owned file(s) during the task (src/a.go)") {
		t.Fatalf("warnings=%#v, want one naming the post-dispatch rename source src/a.go", got)
	}
}

// TestSoh826RenameOwnedSideWarns: a post-dispatch rename touches both
// sides — the recorded source is absent now and a recorded destination
// that did not exist at dispatch appeared. The owned sides warn and the
// neither-owned case stays quiet.
func TestSoh826RenameOwnedSideWarns(t *testing.T) {
	for _, tc := range []struct {
		name  string
		owned []string
		want  string
	}{
		{name: "owned source", owned: []string{"src/a.go"}, want: "changed 1 owned file(s) during the task (src/a.go)"},
		{name: "owned destination", owned: []string{"src/renamed.go"}, want: "changed 1 owned file(s) during the task (src/renamed.go)"},
		{name: "both owned", owned: []string{"src/a.go", "src/renamed.go"}, want: "changed 2 owned file(s) during the task (src/a.go, src/renamed.go)"},
		{name: "neither owned", owned: []string{"src/other.go"}, want: ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := soh826Repo(t)
			f.brief(t, f.wt, tc.owned...)
			f.dispatch(t)
			f.git(t, "mv", "src/a.go", "src/renamed.go")
			got := f.settle(t, "implementer")
			if tc.want == "" {
				if len(got) != 0 {
					t.Fatalf("warnings=%#v, want none", got)
				}
				return
			}
			if len(got) != 1 || !strings.Contains(got[0].Message, tc.want) {
				t.Fatalf("warnings=%#v, want one containing %q", got, tc.want)
			}
		})
	}
}

// TestSoh826RenameBeforeDispatchNoWarning is the rename form's control:
// the rename happened before the dispatch, the snapshot recorded both
// sides and nothing changed after — no warning, whatever the file and
// directory mtimes say.
func TestSoh826RenameBeforeDispatchNoWarning(t *testing.T) {
	f := soh826Repo(t)
	f.brief(t, f.wt, "src/a.go", "src/renamed.go")
	f.git(t, "mv", "src/a.go", "src/renamed.go")
	f.dispatch(t)
	now := time.Now()
	f.pinDirMtime(t, "src", now.Add(time.Hour))
	f.pinMtime(t, "src/renamed.go", now.Add(-2*time.Hour))
	if got := f.settle(t, "implementer"); len(got) != 0 {
		t.Fatalf("warnings=%#v, want none for an untouched pre-dispatch rename", got)
	}
}

// TestSoh826StagedNewFileContentEditWarns: a staged new file modified
// again after the dispatch changes its content under the same recorded
// state — the content hash catches it (the old design's `AM` status form
// no longer plays any role).
func TestSoh826StagedNewFileContentEditWarns(t *testing.T) {
	f := soh826Repo(t)
	f.brief(t, f.wt, "src/new.go")
	if err := os.WriteFile(filepath.Join(f.main, "src", "new.go"), []byte("package src\n// staged\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	f.git(t, "add", "src/new.go")
	if err := os.WriteFile(filepath.Join(f.main, "src", "new.go"), []byte("package src\n// staged edited\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	f.dispatch(t)
	f.touchMain(t, "src/new.go", time.Now())
	got := f.settle(t, "implementer")
	if len(got) != 1 || !strings.Contains(got[0].Message, "(src/new.go)") {
		t.Fatalf("warnings=%#v, want one naming the edited src/new.go", got)
	}
}

// TestSoh826DeletedOwnedFileAfterDispatchWarns: a tracked owned file
// deleted after the dispatch is recorded with content and absent now —
// the disappeared form of E2.
func TestSoh826DeletedOwnedFileAfterDispatchWarns(t *testing.T) {
	f := soh826Repo(t)
	f.brief(t, f.wt, "src/a.go")
	f.dispatch(t)
	if err := os.Remove(filepath.Join(f.main, "src", "a.go")); err != nil {
		t.Fatal(err)
	}
	got := f.settle(t, "implementer")
	if len(got) != 1 || !strings.Contains(got[0].Message, "(src/a.go)") {
		t.Fatalf("warnings=%#v, want one naming the deleted src/a.go", got)
	}
}

// TestSoh826DeletedOwnedFileBeforeDispatchNoWarning is the deleted form's
// control: the dirt was present at dispatch (recorded as absent), stayed
// untouched, and settle stays quiet.
func TestSoh826DeletedOwnedFileBeforeDispatchNoWarning(t *testing.T) {
	f := soh826Repo(t)
	f.brief(t, f.wt, "src/a.go")
	if err := os.Remove(filepath.Join(f.main, "src", "a.go")); err != nil {
		t.Fatal(err)
	}
	f.dispatch(t)
	if entry := f.snapshot(t).Entries["src/a.go"]; entry.Content != "absent" {
		t.Fatalf("snapshot entry=%#v, want the absent marker", entry)
	}
	if got := f.settle(t, "implementer"); len(got) != 0 {
		t.Fatalf("warnings=%#v, want none for an untouched pre-dispatch deletion", got)
	}
}

// TestSoh826RenameSourceDirRemovedWarns: the post-dispatch rename moved a
// file out of `sub/` and that directory is gone. The owned source is
// absent now and was recorded with content; the missing parent plays no
// role — the path's own state decides.
func TestSoh826RenameSourceDirRemovedWarns(t *testing.T) {
	f := soh826Repo(t)
	f.brief(t, f.wt, "sub/x.go")
	if err := os.MkdirAll(filepath.Join(f.main, "sub"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.main, "sub", "x.go"), []byte("package sub\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	f.git(t, "add", "sub/x.go")
	f.git(t, "commit", "-qm", "add sub/x.go")
	f.dispatch(t)
	f.git(t, "mv", "sub/x.go", "src/x.go")
	if err := os.Remove(filepath.Join(f.main, "sub")); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(f.main, "sub")); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("the source parent is still there: %v", err)
	}
	got := f.settle(t, "implementer")
	if len(got) != 1 || !strings.Contains(got[0].Message, "changed 1 owned file(s) during the task (sub/x.go)") {
		t.Fatalf("warnings=%#v, want one naming the owned source sub/x.go", got)
	}
}

// TestSoh826RenameAtCheckoutRootWarns covers a post-dispatch rename whose
// owned source sits at the checkout root: it is absent now and was
// recorded with content.
func TestSoh826RenameAtCheckoutRootWarns(t *testing.T) {
	f := soh826Repo(t)
	f.brief(t, f.wt, "top.go")
	if err := os.WriteFile(filepath.Join(f.main, "top.go"), []byte("package main\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	f.git(t, "add", "top.go")
	f.git(t, "commit", "-qm", "add top.go")
	f.dispatch(t)
	f.git(t, "mv", "top.go", "top2.go")
	got := f.settle(t, "implementer")
	if len(got) != 1 || !strings.Contains(got[0].Message, "changed 1 owned file(s) during the task (top.go)") {
		t.Fatalf("warnings=%#v, want one naming the owned source top.go", got)
	}
}

// TestSoh826TypeChangeOwnedFileWarns: replacing the owned regular file
// with a symlink changes the recorded type and content — the mode alone
// would not tell the two apart, the content marker does.
func TestSoh826TypeChangeOwnedFileWarns(t *testing.T) {
	f := soh826Repo(t)
	f.brief(t, f.wt, "src/b.go")
	f.dispatch(t)
	p := filepath.Join(f.main, "src", "b.go")
	if err := os.Remove(p); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("a.go", p); err != nil {
		t.Skipf("symlinks are unavailable: %v", err)
	}
	got := f.settle(t, "implementer")
	if len(got) != 1 || !strings.Contains(got[0].Message, "(src/b.go)") {
		t.Fatalf("warnings=%#v, want one naming src/b.go", got)
	}
}

// TestSoh826ModeChangeOwnedFileWarns: `chmod +x` after the dispatch keeps
// the content and changes the mode — which the mtime clock abstained on
// and the snapshot comparison catches.
func TestSoh826ModeChangeOwnedFileWarns(t *testing.T) {
	f := soh826Repo(t)
	f.brief(t, f.wt, "src/c.go")
	f.dispatch(t)
	p := filepath.Join(f.main, "src", "c.go")
	soh826ChangeMode(t, p)
	got := f.settle(t, "implementer")
	if len(got) != 1 || !strings.Contains(got[0].Message, "(src/c.go)") {
		t.Fatalf("warnings=%#v, want one naming the mode-changed src/c.go", got)
	}
}

// TestSoh826WriteSnapshotGitFailureNoSnapshot: a Git failure at dispatch
// writes no snapshot and never fails — the declared tree exists but its
// repository is gone by the time the snapshot is taken.
func TestSoh826WriteSnapshotGitFailureNoSnapshot(t *testing.T) {
	f := soh826Repo(t)
	f.brief(t, f.wt, "src/a.go")
	if err := os.RemoveAll(f.wt); err != nil {
		t.Fatal(err)
	}
	WriteEscapeSnapshot(f.sd, f.agent, "implementer", f.report, f.env)
	if _, err := os.Stat(EscapeSnapshotPath(f.sd, f.agent)); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("a Git failure must write no snapshot: %v", err)
	}
}

// TestSoh826F11CleanOwnedFileEditCommitWarns is class variant F1.1: a
// clean owned file edited and committed in the main checkout during the
// task warns — the snapshot's content hash is what catches it; a status
// listing saw nothing after the commit cleaned the path. The control is
// the commit of dirt recorded at dispatch: committing changes no path's
// own state, so the literal-path design stays quiet — recorded here so
// the design's blind spot stays visible.
func TestSoh826F11CleanOwnedFileEditCommitWarns(t *testing.T) {
	t.Run("clean at dispatch then edited and committed", func(t *testing.T) {
		f := soh826Repo(t)
		f.brief(t, f.wt, "src/a.go")
		f.dispatch(t)
		f.touchMain(t, "src/a.go", time.Now())
		f.git(t, "add", "src/a.go")
		f.git(t, "commit", "-qm", "main checkout edit")
		got := f.settle(t, "implementer")
		if len(got) != 1 || !strings.Contains(got[0].Message, "changed 1 owned file(s) during the task (src/a.go)") {
			t.Fatalf("warnings=%#v, want one for the committed post-dispatch edit", got)
		}
	})
	t.Run("dirty at dispatch then committed stays quiet", func(t *testing.T) {
		f := soh826Repo(t)
		f.brief(t, f.wt, "src/a.go")
		f.touchMain(t, "src/a.go", time.Now())
		f.dispatch(t)
		f.git(t, "add", "src/a.go")
		f.git(t, "commit", "-qm", "main checkout edit")
		if got := f.settle(t, "implementer"); len(got) != 0 {
			t.Fatalf("warnings=%#v, want none: committing recorded dirt changes no path's own state", got)
		}
	})
}

// TestSoh826F12CommittedVariantsWarn is class variant F1.2: a clean owned
// file renamed, deleted or mode-changed during the task warns. The mode
// variants are the mode field's discriminating cases: the content is the
// same before and after the chmod, so only the recorded mode catches it.
func TestSoh826F12CommittedVariantsWarn(t *testing.T) {
	t.Run("rename committed", func(t *testing.T) {
		f := soh826Repo(t)
		f.brief(t, f.wt, "src/a.go")
		f.dispatch(t)
		f.git(t, "mv", "src/a.go", "src/renamed.go")
		f.git(t, "commit", "-qm", "main checkout rename")
		got := f.settle(t, "implementer")
		if len(got) != 1 || !strings.Contains(got[0].Message, "(src/a.go)") {
			t.Fatalf("warnings=%#v, want one for the committed post-dispatch rename", got)
		}
	})
	t.Run("deletion committed", func(t *testing.T) {
		f := soh826Repo(t)
		f.brief(t, f.wt, "src/a.go")
		f.dispatch(t)
		if err := os.Remove(filepath.Join(f.main, "src", "a.go")); err != nil {
			t.Fatal(err)
		}
		f.git(t, "add", "-u", "src/a.go")
		f.git(t, "commit", "-qm", "main checkout deletion")
		got := f.settle(t, "implementer")
		if len(got) != 1 || !strings.Contains(got[0].Message, "(src/a.go)") {
			t.Fatalf("warnings=%#v, want one for the committed post-dispatch deletion", got)
		}
	})
	t.Run("mode change on recorded dirt", func(t *testing.T) {
		f := soh826Repo(t)
		f.brief(t, f.wt, "src/c.go")
		f.touchMain(t, "src/c.go", time.Now())
		f.dispatch(t)
		p := filepath.Join(f.main, "src", "c.go")
		before := f.snapshot(t).Entries["src/c.go"]
		if before.Mode != soh826FileMode() {
			t.Fatalf("snapshot entry=%#v, want mode 0600 at dispatch", before)
		}
		soh826ChangeMode(t, p)
		after := f.settle(t, "implementer")
		if len(after) != 1 || !strings.Contains(after[0].Message, "(src/c.go)") {
			t.Fatalf("warnings=%#v, want one for the mode-only edit of recorded dirt", after)
		}
	})
	t.Run("mode change of a clean owned file", func(t *testing.T) {
		f := soh826Repo(t)
		f.brief(t, f.wt, "src/c.go")
		f.dispatch(t)
		p := filepath.Join(f.main, "src", "c.go")
		soh826ChangeMode(t, p)
		got := f.settle(t, "implementer")
		if len(got) != 1 || !strings.Contains(got[0].Message, "(src/c.go)") {
			t.Fatalf("warnings=%#v, want one for the post-dispatch mode change", got)
		}
	})
}

// TestSoh826F13NewOwnedFileCreateCommitWarns is class variant F1.3: a new
// owned file created during the task and committed warns — the snapshot
// recorded the path `absent` at dispatch, and it exists with content now.
func TestSoh826F13NewOwnedFileCreateCommitWarns(t *testing.T) {
	f := soh826Repo(t)
	f.brief(t, f.wt, "src/new.go")
	f.dispatch(t)
	if entry := f.snapshot(t).Entries["src/new.go"]; entry.Content != "absent" {
		t.Fatalf("snapshot entry=%#v, want the not-yet-existing path recorded absent", entry)
	}
	if err := os.WriteFile(filepath.Join(f.main, "src", "new.go"), []byte("package src\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	f.git(t, "add", "src/new.go")
	f.git(t, "commit", "-qm", "main checkout new file")
	got := f.settle(t, "implementer")
	if len(got) != 1 || !strings.Contains(got[0].Message, "changed 1 owned file(s) during the task (src/new.go)") {
		t.Fatalf("warnings=%#v, want one for the committed post-dispatch creation", got)
	}
}

// TestSoh826F41ForeignMainAbstains is class variant F4.1: a snapshot
// recorded at another main checkout never compares against this settle,
// however the report path, the state dir and the agent collide. The
// foreign checkout's owned file differs from the recorded dirt, so only
// the main comparison keeps the settle quiet; the same snapshot warns
// against the checkout it was recorded at (the control).
func TestSoh826F41ForeignMainAbstains(t *testing.T) {
	first := soh826Repo(t)
	second := soh826Repo(t)
	second.sd = first.sd
	second.report = first.report
	second.agent = first.agent
	// Dirt present at dispatch: the snapshot records this content, which
	// the foreign checkout's untouched file does not have.
	first.touchMain(t, "src/a.go", time.Now())
	first.brief(t, first.wt, "src/a.go")
	first.dispatch(t)
	// The control's own escape: a post-dispatch edit with content the
	// snapshot never recorded.
	if err := os.WriteFile(filepath.Join(first.main, "src", "a.go"), []byte("package src\n// post-dispatch edit\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := first.settle(t, "implementer"); len(got) != 1 {
		t.Fatalf("control warnings=%#v, want one at the recorded main checkout", got)
	}
	second.brief(t, second.wt, "src/a.go")
	if got := second.settle(t, "implementer"); len(got) != 0 {
		t.Fatalf("foreign-main snapshot produced warnings=%#v, want abstention", got)
	}
}

// TestSoh826PointSnapshotOverOneMiBReads is the point fix of review round
// 3 F6: a valid snapshot over the old 1 MiB read cap is read, not
// abstained on.
func TestSoh826PointSnapshotOverOneMiBReads(t *testing.T) {
	f := soh826Repo(t)
	paths := make([]string, 0, escapeSnapshotMaxPaths)
	entries := map[string]escapeSnapshotEntry{}
	for i := 0; i < escapeSnapshotMaxPaths; i++ {
		name := fmt.Sprintf("src/%04d-%s.go", i, strings.Repeat("x", 1200))
		paths = append(paths, name)
		entries[name] = escapeSnapshotEntry{Mode: "644", Content: strings.Repeat("a", 64)}
	}
	data, err := json.Marshal(escapeSnapshot{Version: 3, Report: f.report, Main: f.main, Paths: paths, Entries: entries})
	if err != nil {
		t.Fatal(err)
	}
	if len(data) <= 1<<20 {
		t.Fatalf("fixture snapshot is %d bytes, want over 1 MiB", len(data))
	}
	if err := os.WriteFile(EscapeSnapshotPath(f.sd, f.agent), data, 0o600); err != nil {
		t.Fatal(err)
	}
	snap, ok := readEscapeSnapshot(f.sd, f.agent, f.report)
	if !ok || len(snapshotEntriesOrNil(snap)) != escapeSnapshotMaxPaths {
		t.Fatalf("read ok=%v entries=%d, want ok with %d entries", ok, len(snapshotEntriesOrNil(snap)), escapeSnapshotMaxPaths)
	}
}

// TestSoh826PointSnapshotOverReadCapWritesOverflow proves the writer side
// of F6: a snapshot whose encoding would exceed the read cap is written
// as an overflow record, never as a file the settle read refuses. The cap
// sits just above the overflow record's own encoding, so the full record
// exceeds it and the checked fallback fits (SOH-826c review F3: an
// overflow record that would still exceed the cap writes nothing —
// TestSoh826cR1FallbackOverCapWritesNothing).
func TestSoh826PointSnapshotOverReadCapWritesOverflow(t *testing.T) {
	f := soh826Repo(t)
	f.brief(t, f.wt, "src/a.go", "src/b.go")
	// The real record first, so the cap is measured against the snapshot's
	// own resolved Main and Report spellings, exactly as the writer
	// re-marshals them for the fallback.
	f.dispatch(t)
	var recorded escapeSnapshot
	raw, err := os.ReadFile(EscapeSnapshotPath(f.sd, f.agent))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &recorded); err != nil {
		t.Fatal(err)
	}
	overflow, err := json.Marshal(escapeSnapshot{Version: 3, Report: recorded.Report, Main: recorded.Main, Overflow: true, Entries: map[string]escapeSnapshotEntry{}})
	if err != nil {
		t.Fatal(err)
	}
	saved := escapeSnapshotReadCap
	escapeSnapshotReadCap = int64(len(overflow)) + 1
	defer func() { escapeSnapshotReadCap = saved }()
	if err := os.Remove(EscapeSnapshotPath(f.sd, f.agent)); err != nil {
		t.Fatal(err)
	}
	f.dispatch(t)
	snap := f.snapshot(t)
	if !snap.Overflow || len(snap.Entries) != 0 {
		t.Fatalf("snapshot overflow=%v entries=%d, want an overflow record with no entries", snap.Overflow, len(snap.Entries))
	}
}

func snapshotEntriesOrNil(snap *escapeSnapshot) map[string]escapeSnapshotEntry {
	if snap == nil {
		return nil
	}
	return snap.Entries
}

// SOH-826c review round 1: the class variants F1–F4 of the correction
// brief. The fixtures are the same real temporary repositories; the test
// names carry the round so the earlier rounds' F1.1–F4.1 variants (a
// different review) keep their own names.

// TestSoh826cR1CommaPathRecordedAndEditWarns is class variant F1.1: a
// backticked owned path with a comma inside the quotes is recorded
// exactly as written — the shared item reader never splits an item on
// commas — and an edit of that exact file in the main checkout warns.
func TestSoh826cR1CommaPathRecordedAndEditWarns(t *testing.T) {
	f := soh826Repo(t)
	const rel = "src/a,b.go"
	if err := os.WriteFile(filepath.Join(f.main, filepath.FromSlash(rel)), []byte("package src\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	f.brief(t, f.wt, "`"+rel+"`")
	f.dispatch(t)
	snap := f.snapshot(t)
	if len(snap.Paths) != 1 || snap.Paths[0] != rel {
		t.Fatalf("paths=%v, want the single literal %q recorded whole", snap.Paths, rel)
	}
	if entry, ok := snap.Entries[rel]; !ok || entry.Content == "" {
		t.Fatalf("entries=%v, want the comma path recorded with real content", snap.Entries)
	}
	f.touchMain(t, rel, time.Now())
	got := f.settle(t, "implementer")
	if len(got) != 1 || !strings.Contains(got[0].Message, "("+rel+")") {
		t.Fatalf("warnings=%#v, want one naming %q", got, rel)
	}
}

// TestSoh826cR1TwoPathsOneItemRecorded is class variant F1.2: one owned
// item carrying two backticked paths records both, in item order, as the
// lint reads them — and an edit of either warns.
func TestSoh826cR1TwoPathsOneItemRecorded(t *testing.T) {
	f := soh826Repo(t)
	f.brief(t, f.wt, "`src/a.go` and `src/b.go`")
	f.dispatch(t)
	snap := f.snapshot(t)
	if len(snap.Paths) != 2 || snap.Paths[0] != "src/a.go" || snap.Paths[1] != "src/b.go" {
		t.Fatalf("paths=%v, want both backticked paths of the one item in order", snap.Paths)
	}
	f.touchMain(t, "src/b.go", time.Now())
	got := f.settle(t, "implementer")
	if len(got) != 1 || !strings.Contains(got[0].Message, "(src/b.go)") {
		t.Fatalf("warnings=%#v, want one naming the edited src/b.go", got)
	}
}

// TestSoh826cR1GlobOnlyDispatchRemovesSnapshot is class variant F2.1: a
// second dispatch whose only owned item is a glob replaces the agent's
// snapshot with nothing — the first dispatch's record is removed, not
// left behind — and settle abstains on the removed snapshot.
func TestSoh826cR1GlobOnlyDispatchRemovesSnapshot(t *testing.T) {
	f := soh826Repo(t)
	f.brief(t, f.wt, "src/a.go")
	f.dispatch(t)
	f.brief(t, f.wt, "src/*.go")
	WriteEscapeSnapshot(f.sd, f.agent, "implementer", f.report, f.env)
	if _, err := os.Stat(EscapeSnapshotPath(f.sd, f.agent)); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("a glob-only dispatch left the previous snapshot behind: %v", err)
	}
	f.touchMain(t, "src/a.go", time.Now())
	if got := f.settle(t, "implementer"); len(got) != 0 {
		t.Fatalf("warnings=%#v, want silence after the snapshot was removed", got)
	}
}

// TestSoh826cR1GitFailureDispatchRemovesSnapshot is class variant F2.2:
// a dispatch whose Git resolution fails (the declared worktree is gone)
// removes the previous snapshot instead of leaving it stale.
func TestSoh826cR1GitFailureDispatchRemovesSnapshot(t *testing.T) {
	f := soh826Repo(t)
	f.brief(t, f.wt, "src/a.go")
	f.dispatch(t)
	if err := os.RemoveAll(f.wt); err != nil {
		t.Fatal(err)
	}
	WriteEscapeSnapshot(f.sd, f.agent, "implementer", f.report, f.env)
	if _, err := os.Stat(EscapeSnapshotPath(f.sd, f.agent)); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("a Git-failure dispatch left the previous snapshot behind: %v", err)
	}
}

// TestSoh826cR1FallbackOverCapWritesNothing is class variant F3.1: when
// even the overflow fallback exceeds the read cap, no snapshot is
// written and the previous one is removed.
func TestSoh826cR1FallbackOverCapWritesNothing(t *testing.T) {
	f := soh826Repo(t)
	f.brief(t, f.wt, "src/a.go")
	f.dispatch(t)
	saved := escapeSnapshotReadCap
	escapeSnapshotReadCap = 8 // not even the overflow record fits
	defer func() { escapeSnapshotReadCap = saved }()
	WriteEscapeSnapshot(f.sd, f.agent, "implementer", f.report, f.env)
	if _, err := os.Stat(EscapeSnapshotPath(f.sd, f.agent)); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("an overflow record over the cap must not be written, and the previous snapshot must go: %v", err)
	}
}

// SOH-826c review round 2: the class variants of the correction brief —
// a read failure is never `absent` (F1), and a failed replacement write
// never leaves the previous snapshot behind (F2).

// TestSoh826cR2WriteOnlyOwnedFileEditWarns is class variant F1.1: a
// write-only owned file is recorded with its mode and the size and
// modification time Lstat gives — never `absent` — and an edit of it
// during the task changes that record and warns. The control is the
// untouched file: the stable record stays quiet.
func TestSoh826cR2WriteOnlyOwnedFileEditWarns(t *testing.T) {
	f := soh826Repo(t)
	f.brief(t, f.wt, "src/a.go")
	p := filepath.Join(f.main, "src", "a.go")
	if err := os.Chmod(p, 0o200); err != nil {
		t.Skipf("chmod 0200 is unavailable: %v", err)
	}
	f.dispatch(t)
	entry := f.snapshot(t).Entries["src/a.go"]
	cleanSum := sha256.Sum256([]byte("package src\n"))
	if entry.Content == hex.EncodeToString(cleanSum[:]) {
		// A root run reads the write-only file after all; the variant
		// only exists where the read fails.
		t.Skipf("this host reads the write-only file (root?): entry=%#v", entry)
	}
	info, err := os.Lstat(p)
	if err != nil {
		t.Fatal(err)
	}
	if entry.Mode != "200" || entry.Content != fmt.Sprintf("unreadable:size=%d:mtime=%d", info.Size(), info.ModTime().UnixNano()) {
		t.Fatalf("snapshot entry=%#v, want mode '200' and the Lstat size/mtime marker", entry)
	}
	if got := f.settle(t, "implementer"); len(got) != 0 {
		t.Fatalf("warnings=%#v, want none for the untouched write-only file", got)
	}
	// The escape: the owner still writes the file (0200 grants write),
	// and the recorded size and mtime change — the edit warns.
	f.touchMain(t, "src/a.go", time.Now())
	got := f.settle(t, "implementer")
	if len(got) != 1 || !strings.Contains(got[0].Message, "(src/a.go)") {
		t.Fatalf("warnings=%#v, want one naming the edited write-only src/a.go", got)
	}
}

// TestSoh826cR2MissingFileStillAbsentAndCreationWarns is class variant
// F1.2: a path Lstat reports as not existing stays the `absent` record —
// the unreadable markers never replace it — and its creation during the
// task warns.
func TestSoh826cR2MissingFileStillAbsentAndCreationWarns(t *testing.T) {
	f := soh826Repo(t)
	f.brief(t, f.wt, "src/new.go")
	f.dispatch(t)
	entry := f.snapshot(t).Entries["src/new.go"]
	if entry.Mode != "absent" || entry.Content != "absent" {
		t.Fatalf("snapshot entry=%#v, want the absent marker for the missing path", entry)
	}
	f.touchMain(t, "src/new.go", time.Now())
	got := f.settle(t, "implementer")
	if len(got) != 1 || !strings.Contains(got[0].Message, "(src/new.go)") {
		t.Fatalf("warnings=%#v, want one naming the created src/new.go", got)
	}
}

// TestSoh826cR2UnlstatablePathNotComparedNoWarning is class variant
// F1.3: a path whose Lstat fails for a reason other than non-existence
// (an unsearchable parent directory) records the bare `unreadable`
// marker and is listed as not compared at settle — an edit behind it
// earns no warning, never a false one.
func TestSoh826cR2UnlstatablePathNotComparedNoWarning(t *testing.T) {
	f := soh826Repo(t)
	locked := filepath.Join(f.main, "locked")
	if err := os.MkdirAll(locked, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(locked, "a.go"), []byte("package src\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(locked, 0o000); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(locked, 0o700) })
	f.brief(t, f.wt, "locked/a.go")
	f.dispatch(t)
	entry := f.snapshot(t).Entries["locked/a.go"]
	lockedSum := sha256.Sum256([]byte("package src\n"))
	if entry.Content == hex.EncodeToString(lockedSum[:]) {
		// A root run reads through the locked directory after all.
		t.Skipf("this host reads through the locked directory (root?): entry=%#v", entry)
	}
	if entry.Content != escapeContentUnreadable || entry.Mode != escapeContentUnreadable {
		t.Fatalf("snapshot entry=%#v, want the bare unreadable marker for the unlstatable path", entry)
	}
	if got := f.settle(t, "implementer"); len(got) != 0 {
		t.Fatalf("warnings=%#v, want none for an unreadable path", got)
	}
	// The lock opens and the file is edited: the path was recorded
	// unreadable, so settle does not compare it — no warning.
	if err := os.Chmod(locked, 0o700); err != nil {
		t.Fatal(err)
	}
	f.touchMain(t, "locked/a.go", time.Now())
	if got := f.settle(t, "implementer"); len(got) != 0 {
		t.Fatalf("warnings=%#v, want an unreadable-recorded path to stay not compared", got)
	}
}

// TestSoh826cR2FailedReplacementRemovesPrevious is class variant F2.1:
// a replacement write that fails at its rename step (an empty directory
// stands where the snapshot belongs) removes what stood at the snapshot
// path instead of leaving it behind — settle abstains, and no temporary
// file is littered in the state dir.
func TestSoh826cR2FailedReplacementRemovesPrevious(t *testing.T) {
	t.Run("a failed rename removes the snapshot path", func(t *testing.T) {
		f := soh826Repo(t)
		f.brief(t, f.wt, "src/a.go", "src/b.go")
		snapPath := EscapeSnapshotPath(f.sd, f.agent)
		if err := os.Mkdir(snapPath, 0o700); err != nil {
			t.Fatal(err)
		}
		WriteEscapeSnapshot(f.sd, f.agent, "implementer", f.report, f.env)
		if _, err := os.Lstat(snapPath); !errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("a failed replacement left something at the snapshot path: %v", err)
		}
		entries, err := os.ReadDir(f.sd)
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range entries {
			if strings.HasPrefix(e.Name(), ".escape-snapshot-") {
				t.Fatalf("temporary snapshot file left behind: %s", e.Name())
			}
		}
		f.touchMain(t, "src/a.go", time.Now())
		if got := f.settle(t, "implementer"); len(got) != 0 {
			t.Fatalf("warnings=%#v, want abstention after the failed replacement", got)
		}
	})
	t.Run("a state dir that forbids the removal stays silent", func(t *testing.T) {
		f := soh826Repo(t)
		f.brief(t, f.wt, "src/a.go")
		f.dispatch(t)
		f.brief(t, f.wt, "src/a.go", "src/b.go")
		if err := os.Chmod(f.sd, 0o500); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(f.sd, 0o700) })
		// The state dir forbids the temporary create, the write and the
		// removal alike: the dispatch stays silent and leaves no
		// temporary litter. The previous bytes can only survive, because
		// the OS forbids their removal — nothing could be written there
		// either — and their report path is this dispatch's, never a
		// later one's.
		WriteEscapeSnapshot(f.sd, f.agent, "implementer", f.report, f.env)
		entries, err := os.ReadDir(f.sd)
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range entries {
			if strings.HasPrefix(e.Name(), ".escape-snapshot-") {
				t.Fatalf("temporary snapshot file left behind: %s", e.Name())
			}
		}
		// Once the dir is writable again, the next dispatch replaces the
		// record with the full one.
		if err := os.Chmod(f.sd, 0o700); err != nil {
			t.Fatal(err)
		}
		f.dispatch(t)
		snap := f.snapshot(t)
		if snap.Report != f.report || len(snap.Entries) != 2 {
			t.Fatalf("snapshot=%#v, want the next dispatch to replace the record", snap)
		}
	})
}
