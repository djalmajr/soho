package wait

// SOH-826b: the settle warning compares the main checkout against the
// dispatch-time escape snapshot, not against a clock. The fixtures are
// real temporary Git repositories: a main checkout with one commit and a
// linked worktree of it, so the repository identity resolves through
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

// TestSoh826SnapshotRecordsStatusAndHash proves E1's record: the snapshot
// holds this dispatch's report path, the main checkout as Git resolved
// it, and for every owned path — the dirty and untracked ones and the
// clean ones the status listing never mentions — the two-letter status
// (`  ` when clean), the file mode and the content SHA-256.
func TestSoh826SnapshotRecordsStatusAndHash(t *testing.T) {
	f := soh826Repo(t)
	f.brief(t, f.wt, "src/a.go", "src/b.go", "src/new.go")
	f.touchMain(t, "src/a.go", time.Now())
	if err := os.WriteFile(filepath.Join(f.main, "src", "new.go"), []byte("package src\n// new\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	f.dispatch(t)
	snap := f.snapshot(t)
	if snap.Version != 2 || snap.Report != f.report {
		t.Fatalf("snapshot=%#v, want version 2 for report %s", snap, f.report)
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
	sum := sha256.Sum256([]byte("package src\n// edited\n"))
	if entry := snap.Entries["src/a.go"]; entry.Status != " M" || entry.Mode != "0600" || entry.Content != hex.EncodeToString(sum[:]) {
		t.Fatalf("src/a.go entry=%#v, want status ' M', mode '0600' and the content SHA-256", entry)
	}
	if entry := snap.Entries["src/new.go"]; entry.Status != "??" || entry.Mode != "0600" || entry.Content == "" {
		t.Fatalf("src/new.go entry=%#v, want status '??', mode '0600' and a content marker", entry)
	}
	// E1's clean baseline: the untouched owned file is recorded with the
	// clean status, its mode and its content hash.
	cleanSum := sha256.Sum256([]byte("package src\n"))
	if entry := snap.Entries["src/b.go"]; entry.Status != "  " || entry.Mode != "0600" || entry.Content != hex.EncodeToString(cleanSum[:]) {
		t.Fatalf("src/b.go entry=%#v, want status '  ', mode '0600' and the content SHA-256", entry)
	}
	if _, listed := snap.Entries["src/other.go"]; listed {
		t.Fatal("a clean, non-owned path must not be recorded")
	}
}

// TestSoh826UntrackedOwnedChangedWarns: an untracked owned path that
// appears after the dispatch counts (E2: listed now and not then).
func TestSoh826UntrackedOwnedChangedWarns(t *testing.T) {
	f := soh826Repo(t)
	f.brief(t, f.wt, "src/new.go")
	now := time.Now()
	f.dispatch(t)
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
// recorded it and settle finds the same status and content, so nothing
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

// TestSoh826BoundaryOverflowAbstains covers the 1000-path bound: over it
// the snapshot records the overflow flag and settle abstains, even though
// owned paths changed after the dispatch.
func TestSoh826BoundaryOverflowAbstains(t *testing.T) {
	f := soh826Repo(t)
	f.brief(t, f.wt, "src/")
	now := time.Now()
	for i := 0; i <= escapeSnapshotMaxPaths; i++ {
		p := filepath.Join(f.main, "src", fmt.Sprintf("bulk-%04d.go", i))
		if err := os.WriteFile(p, []byte("package src\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	f.dispatch(t)
	snap := f.snapshot(t)
	if !snap.Overflow {
		t.Fatalf("snapshot must record the overflow flag: entries=%d overflow=%v", len(snap.Entries), snap.Overflow)
	}
	if len(snap.Entries) != escapeSnapshotMaxPaths {
		t.Fatalf("entries=%d, want the %d bound", len(snap.Entries), escapeSnapshotMaxPaths)
	}
	f.touchMain(t, "src/a.go", now)
	if got := f.settle(t, "implementer"); len(got) != 0 {
		t.Fatalf("warnings=%#v, want an overflowed snapshot to abstain", got)
	}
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
// that does not exist, and a hostile owned pattern that escapes the tree.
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
	t.Run("hostile owned pattern", func(t *testing.T) {
		f := soh826Repo(t)
		f.brief(t, f.wt, "../evil", "/etc/passwd", "src/a.go")
		f.dispatch(t)
		f.touchMain(t, "src/a.go", now)
		// The hostile patterns are dropped; the owned file still warns on
		// its own, and no escaped pattern ever reaches a read.
		got := f.settle(t, "implementer")
		if len(got) != 1 || !strings.Contains(got[0].Message, "changed 1 owned file(s) during the task (src/a.go)") {
			t.Fatalf("warnings=%#v, want only src/a.go to count", got)
		}
	})
}

// TestSoh826DirectoryOwnedPattern covers an Owned files entry given as a
// directory prefix: an untracked file beneath it in the main checkout
// counts (the entry keeps its trailing-slash spelling too).
func TestSoh826DirectoryOwnedPattern(t *testing.T) {
	f := soh826Repo(t)
	f.brief(t, f.wt, "src/")
	now := time.Now()
	f.dispatch(t)
	f.touchMain(t, "src/new.go", now)
	got := f.settle(t, "implementer")
	if len(got) != 1 || !strings.Contains(got[0].Message, "changed 1 owned file(s) during the task (src/new.go)") {
		t.Fatalf("warnings=%#v, want the directory pattern to cover src/new.go", got)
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
// F1.1: the owned rename happened before the dispatch (the snapshot holds
// both sides at `R `), the owned content was edited after it and the edit
// re-staged, so the status is `R ` again — only the content hash differs,
// and settle warns on the destination. That makes F1.1 the mutation's
// discriminating case for the hash: a status-only snapshot sees no change.
func TestSoh826RenameBeforeDispatchContentEditAfterWarns(t *testing.T) {
	f := soh826Repo(t)
	f.brief(t, f.wt, "src/a.go", "src/renamed.go")
	f.git(t, "mv", "src/a.go", "src/renamed.go")
	f.dispatch(t)
	now := time.Now()
	f.touchMain(t, "src/renamed.go", now.Add(-2*time.Hour))
	f.git(t, "add", "src/renamed.go")
	if status := f.git(t, "status", "--porcelain"); !strings.HasPrefix(status, "R ") {
		t.Fatalf("fixture status=%q, want the staged rename form 'R '", status)
	}
	got := f.settle(t, "implementer")
	if len(got) != 1 || !strings.Contains(got[0].Message, "changed 1 owned file(s) during the task (src/renamed.go)") {
		t.Fatalf("warnings=%#v, want one naming the edited destination src/renamed.go", got)
	}
}

// TestSoh826RenameBeforeDispatchUnrelatedAfterNoWarning is class variant
// F1.2: the owned rename happened before the dispatch and an unrelated
// non-owned file was added after it in the same directory — under the
// directory clock that moved the parent, but no owned path changed, so
// settle stays quiet.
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
// that once hid this rename is gone; the paths are simply listed now and
// were not then.
func TestSoh826RenameAfterDispatchPreservedMtimeWarns(t *testing.T) {
	f := soh826Repo(t)
	f.brief(t, f.wt, "src/a.go")
	now := time.Now()
	f.dispatch(t)
	f.git(t, "mv", "src/a.go", "src/renamed.go")
	f.pinMtime(t, "src/renamed.go", now.Add(-2*time.Hour))
	f.pinDirMtime(t, "src", now.Add(-2*time.Hour))
	got := f.settle(t, "implementer")
	if len(got) != 1 || !strings.Contains(got[0].Message, "changed 1 owned file(s) during the task (src/a.go)") {
		t.Fatalf("warnings=%#v, want one naming the post-dispatch rename source src/a.go", got)
	}
}

// TestSoh826UntrackedOwnedRenamedAfterDispatchWarns is class variant
// F2.1: an untracked owned file was in the snapshot (`??`), renamed after
// the dispatch — listed now and not then, and listed then and not now.
func TestSoh826UntrackedOwnedRenamedAfterDispatchWarns(t *testing.T) {
	f := soh826Repo(t)
	f.brief(t, f.wt, "src/new.go", "src/new2.go")
	if err := os.WriteFile(filepath.Join(f.main, "src", "new.go"), []byte("package src\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	f.dispatch(t)
	if entry := f.snapshot(t).Entries["src/new.go"]; entry.Status != "??" {
		t.Fatalf("snapshot entry=%#v, want the untracked status", entry)
	}
	if err := os.Rename(filepath.Join(f.main, "src", "new.go"), filepath.Join(f.main, "src", "new2.go")); err != nil {
		t.Fatal(err)
	}
	got := f.settle(t, "implementer")
	if len(got) != 1 {
		t.Fatalf("warnings=%d, want 1: %#v", len(got), got)
	}
	if !strings.Contains(got[0].Message, "changed 2 owned file(s) during the task (src/new.go, src/new2.go)") {
		t.Fatalf("message misses both rename sides:\n%s", got[0].Message)
	}
}

// TestSoh826UntrackedOwnedStagedAfterDispatchWarns is class variant
// F2.2: an untracked owned file was created before the dispatch and
// `git add`ed after it — the same content under a different status, which
// the snapshot comparison catches where no clock could.
func TestSoh826UntrackedOwnedStagedAfterDispatchWarns(t *testing.T) {
	f := soh826Repo(t)
	f.brief(t, f.wt, "src/new.go")
	if err := os.WriteFile(filepath.Join(f.main, "src", "new.go"), []byte("package src\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	f.dispatch(t)
	f.git(t, "add", "src/new.go")
	got := f.settle(t, "implementer")
	if len(got) != 1 || !strings.Contains(got[0].Message, "(src/new.go)") {
		t.Fatalf("warnings=%#v, want one naming the staged src/new.go", got)
	}
}

// TestSoh826StagedChangeAfterDispatchWarns is the E4 staged-vs-unstaged
// sweep: an owned file was unstaged-dirty at dispatch (` M` in the
// snapshot) and staged after it (`M ` now) — the content is the same but
// the status changed form.
func TestSoh826StagedChangeAfterDispatchWarns(t *testing.T) {
	f := soh826Repo(t)
	f.brief(t, f.wt, "src/a.go")
	f.touchMain(t, "src/a.go", time.Now())
	f.dispatch(t)
	if entry := f.snapshot(t).Entries["src/a.go"]; entry.Status != " M" {
		t.Fatalf("snapshot entry=%#v, want the unstaged form", entry)
	}
	f.git(t, "add", "src/a.go")
	got := f.settle(t, "implementer")
	if len(got) != 1 || !strings.Contains(got[0].Message, "(src/a.go)") {
		t.Fatalf("warnings=%#v, want one naming the restaged src/a.go", got)
	}
}

// TestSoh826DeletedOwnedFileAfterDispatchWarns is the E4 sweep's deleted
// form: a tracked owned file deleted after the dispatch is listed now
// (` D`) and was not then — the snapshot comparison catches what the
// mtime clock abstained on.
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

// TestSoh826RenameOwnedSideWarns is the E4 sweep's rename form over a
// post-dispatch `git mv`: both sides are listed now and were not then, so
// the owned sides warn and the neither-owned case stays quiet.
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

// TestSoh826AMFormContentEditWarns is the E4 sweep's AM form over real
// git: a staged new file modified again after the dispatch is `AM` in the
// snapshot, and the post-dispatch edit changes its content under the same
// status.
func TestSoh826AMFormContentEditWarns(t *testing.T) {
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
	if entry := f.snapshot(t).Entries["src/new.go"]; entry.Status != "AM" {
		t.Fatalf("snapshot entry=%#v, want the AM form", entry)
	}
	f.touchMain(t, "src/new.go", time.Now())
	got := f.settle(t, "implementer")
	if len(got) != 1 || !strings.Contains(got[0].Message, "(src/new.go)") {
		t.Fatalf("warnings=%#v, want one naming the edited src/new.go", got)
	}
}

// TestSoh826CopyFormParses is the E4 sweep's copy form: plain `git
// status` porcelain never emits `C` (copy detection is a diff option, not
// a status one), so the form is exercised through the pure parser with the
// exact `-z` shape Git emits — the snapshot records both sides with the
// entry's status, like a rename.
func TestSoh826CopyFormParses(t *testing.T) {
	f := soh826Repo(t)
	f.brief(t, f.wt, "src/a.go", "src/copy.go")
	f.dispatch(t)
	out := "C  src/copy.go\x00src/a.go\x00"
	entries := parseEscapeStatusOutput(out)
	byPath := map[string]string{}
	for _, e := range entries {
		byPath[e.path] = e.status
	}
	if byPath["src/copy.go"] != "C " || byPath["src/a.go"] != "C " || len(entries) != 2 {
		t.Fatalf("copy entries=%#v, want both sides with status 'C '", entries)
	}
	// The same comparison a real C listing would drive: the copied path is
	// listed now and was not then.
	f.touchMain(t, "src/copy.go", time.Now())
	got := f.settle(t, "implementer")
	if len(got) != 1 || !strings.Contains(got[0].Message, "(src/copy.go)") {
		t.Fatalf("warnings=%#v, want one naming the copied src/copy.go", got)
	}
}

// TestSoh826StatusFormSweep pins the E4 forms through the pure parser,
// in the exact `-z` shapes real git emits: a rename, copy, RM (staged
// rename, worktree-modified) and AM (staged add, worktree-modified) carry
// their second path as the bare field after the destination's; the M,
// D, ??, UU and T forms are single paths.
func TestSoh826StatusFormSweep(t *testing.T) {
	out := " M src/a.go\x00M  src/b.go\x00AM src/c.go\x00RM src/d.go\x00src/d-old.go\x00 D src/e.go\x00A  src/f.go\x00?? src/g.go\x00UU src/h.go\x00T  src/i.go\x00R  src/j.go\x00src/j-old.go\x00C  src/l.go\x00src/l-old.go\x00"
	want := map[string]string{
		"src/a.go": " M", "src/b.go": "M ", "src/c.go": "AM", "src/d.go": "RM",
		"src/d-old.go": "RM", "src/e.go": " D", "src/f.go": "A ", "src/g.go": "??",
		"src/h.go": "UU", "src/i.go": "T ", "src/j.go": "R ", "src/j-old.go": "R ",
		"src/l.go": "C ", "src/l-old.go": "C ",
	}
	seen := map[string]string{}
	for _, e := range parseEscapeStatusOutput(out) {
		if _, dup := seen[e.path]; dup {
			t.Fatalf("path %s listed twice in %#v", e.path, e)
		}
		seen[e.path] = e.status
	}
	for path, status := range want {
		if seen[path] != status {
			t.Fatalf("%s: status=%q, want %q (all: %#v)", path, seen[path], status, seen)
		}
	}
}

// TestSoh826UntrackedDirectoryOwnedFileWarns: the owned file sits in a
// wholly untracked directory, which `git status --untracked-files=normal`
// collapses to `newdir/`. The file existed before the dispatch and was
// edited after it: `--untracked-files=all` lets the exact owned path
// match, its content hash differs, and settle warns on the file.
func TestSoh826UntrackedDirectoryOwnedFileWarns(t *testing.T) {
	f := soh826Repo(t)
	f.brief(t, f.wt, "newdir/a.go")
	dir := filepath.Join(f.main, "newdir")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(dir, "a.go")
	if err := os.WriteFile(file, []byte("package newdir\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	f.dispatch(t)
	f.touchMain(t, "newdir/a.go", time.Now().Add(time.Second))
	got := f.settle(t, "implementer")
	if len(got) != 1 || !strings.Contains(got[0].Message, "(newdir/a.go)") {
		t.Fatalf("warnings=%#v, want one naming newdir/a.go", got)
	}
}

// TestSoh826UntrackedDirectoryPatternWarns: the owned pattern is the
// directory `newdir/` and the wholly untracked directory holds the edited
// file. The directory entry alone must not match: the file is matched by
// its own path and its own content.
func TestSoh826UntrackedDirectoryPatternWarns(t *testing.T) {
	f := soh826Repo(t)
	f.brief(t, f.wt, "newdir/")
	dir := filepath.Join(f.main, "newdir")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(dir, "a.go")
	if err := os.WriteFile(file, []byte("package newdir\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	f.dispatch(t)
	f.touchMain(t, "newdir/a.go", time.Now().Add(time.Second))
	got := f.settle(t, "implementer")
	if len(got) != 1 || !strings.Contains(got[0].Message, "(newdir/a.go)") {
		t.Fatalf("warnings=%#v, want one naming newdir/a.go", got)
	}
}

// TestSoh826RenameSourceDirRemovedWarns: the post-dispatch rename moved a
// file out of `sub/` and that directory is gone. The owned source is
// listed now and was not then; the missing parent no longer plays any
// role — the listing, not a directory clock, decides.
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
	f.pinMtime(t, "src/x.go", time.Now().Add(-2*time.Hour))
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
// two paths sit at the checkout root: both sides are listed now and were
// not then, and the owned source warns.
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

// TestSoh826TypeChangeOwnedFileWarns is the E4 sweep's type-change form:
// replacing the owned regular file with a symlink gives `T src/b.go`, a
// single path listed now and not then.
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

// TestSoh826UnmergedOwnedFileWarns is the E4 sweep's unmerged form: a
// conflicted merge in the main checkout after the dispatch lists
// `UU src/a.go`, a single path listed now and not then.
func TestSoh826UnmergedOwnedFileWarns(t *testing.T) {
	f := soh826Repo(t)
	f.brief(t, f.wt, "src/a.go")
	branch := f.git(t, "rev-parse", "--abbrev-ref", "HEAD")
	f.touchMain(t, "src/a.go", time.Now())
	f.git(t, "add", "src/a.go")
	f.git(t, "commit", "-qm", "main change")
	f.git(t, "checkout", "-b", "side", "HEAD~1")
	if err := os.WriteFile(filepath.Join(f.main, "src", "a.go"), []byte("package src\n// side\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	f.git(t, "add", "src/a.go")
	f.git(t, "commit", "-qm", "side change")
	f.git(t, "checkout", branch)
	f.dispatch(t)
	cmd := exec.Command("git", "-C", f.main, "merge", "side")
	cmd.Env = f.env.Clone().List()
	if out, err := cmd.CombinedOutput(); err == nil {
		t.Fatalf("merge unexpectedly succeeded: %s", out)
	}
	status := f.git(t, "status", "--porcelain", "-z")
	if !strings.Contains(status, "UU src/a.go") {
		t.Fatalf("status=%q, want an unmerged src/a.go", status)
	}
	got := f.settle(t, "implementer")
	if len(got) != 1 || !strings.Contains(got[0].Message, "(src/a.go)") {
		t.Fatalf("warnings=%#v, want one naming src/a.go", got)
	}
}

// TestSoh826ModeChangeOwnedFileWarns is the E4 sweep's mode-change form:
// `chmod +x` after the dispatch shows as ` M` with the same content — a
// path listed now and not then — which the mtime clock abstained on and
// the snapshot comparison catches.
func TestSoh826ModeChangeOwnedFileWarns(t *testing.T) {
	f := soh826Repo(t)
	f.brief(t, f.wt, "src/c.go")
	f.dispatch(t)
	p := filepath.Join(f.main, "src", "c.go")
	if err := os.Chmod(p, 0o700); err != nil {
		t.Skipf("chmod is unavailable: %v", err)
	}
	status := f.git(t, "status", "--porcelain")
	if !strings.Contains(status, "src/c.go") {
		t.Skipf("git does not report the mode change: %q", status)
	}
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
// task warns — the snapshot's clean baseline (status `  `, mode, content
// hash) is what catches it; a status-only listing saw nothing after the
// commit cleaned the path. The control is the same commit over dirt
// recorded at dispatch.
func TestSoh826F11CleanOwnedFileEditCommitWarns(t *testing.T) {
	t.Run("clean at dispatch then edited and committed", func(t *testing.T) {
		f := soh826Repo(t)
		f.brief(t, f.wt, "src/a.go")
		f.dispatch(t)
		if entry := f.snapshot(t).Entries["src/a.go"]; entry.Status != "  " {
			t.Fatalf("snapshot entry=%#v, want the clean baseline", entry)
		}
		f.touchMain(t, "src/a.go", time.Now())
		f.git(t, "add", "src/a.go")
		f.git(t, "commit", "-qm", "main checkout edit")
		got := f.settle(t, "implementer")
		if len(got) != 1 || !strings.Contains(got[0].Message, "changed 1 owned file(s) during the task (src/a.go)") {
			t.Fatalf("warnings=%#v, want one for the committed post-dispatch edit", got)
		}
	})
	t.Run("dirty at dispatch then committed control", func(t *testing.T) {
		f := soh826Repo(t)
		f.brief(t, f.wt, "src/a.go")
		f.touchMain(t, "src/a.go", time.Now())
		f.dispatch(t)
		f.git(t, "add", "src/a.go")
		f.git(t, "commit", "-qm", "main checkout edit")
		got := f.settle(t, "implementer")
		if len(got) != 1 || !strings.Contains(got[0].Message, "(src/a.go)") {
			t.Fatalf("warnings=%#v, want one for the post-dispatch commit of recorded dirt", got)
		}
	})
}

// TestSoh826F12CommittedVariantsWarn is class variant F1.2: a clean owned
// file renamed, deleted or mode-changed during the task warns. The mode
// variants are the mode field's discriminating cases: the dirty one keeps
// the same status and content before and after the chmod, so only the
// recorded mode catches it.
func TestSoh826F12CommittedVariantsWarn(t *testing.T) {
	t.Run("rename committed", func(t *testing.T) {
		f := soh826Repo(t)
		f.brief(t, f.wt, "src/a.go")
		f.dispatch(t)
		if entry := f.snapshot(t).Entries["src/a.go"]; entry.Status != "  " {
			t.Fatalf("snapshot entry=%#v, want the clean baseline", entry)
		}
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
	t.Run("mode change on recorded dirt keeps status and content", func(t *testing.T) {
		f := soh826Repo(t)
		f.brief(t, f.wt, "src/c.go")
		f.touchMain(t, "src/c.go", time.Now())
		f.dispatch(t)
		p := filepath.Join(f.main, "src", "c.go")
		before := f.snapshot(t).Entries["src/c.go"]
		if before.Status != " M" || before.Mode == "0700" {
			t.Fatalf("snapshot entry=%#v, want the dirty form at mode 0600", before)
		}
		if err := os.Chmod(p, 0o700); err != nil {
			t.Skipf("chmod is unavailable: %v", err)
		}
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
		if err := os.Chmod(p, 0o700); err != nil {
			t.Skipf("chmod is unavailable: %v", err)
		}
		got := f.settle(t, "implementer")
		if len(got) != 1 || !strings.Contains(got[0].Message, "(src/c.go)") {
			t.Fatalf("warnings=%#v, want one for the post-dispatch mode change", got)
		}
	})
}

// TestSoh826F13NewOwnedFileCreateCommitWarns is class variant F1.3: a new
// owned file created during the task and committed warns — the snapshot
// never carried it (it did not exist at dispatch), and the settle listing
// still carries it once it is tracked.
func TestSoh826F13NewOwnedFileCreateCommitWarns(t *testing.T) {
	f := soh826Repo(t)
	f.brief(t, f.wt, "src/new.go")
	f.dispatch(t)
	if _, listed := f.snapshot(t).Entries["src/new.go"]; listed {
		t.Fatal("a not-yet-existing owned file must not be recorded")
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

// SOH-826b review round 2: the class variants of findings F1 (raw Git
// path bytes) and F2 (symlink identity). The fixtures are real Git
// repositories like the ones above; the edge-whitespace paths and the
// symlinks go through the same `git add`/`commit` a worker's escape
// would, and settle must warn on the real path's real change.

// TestSoh826R2F11TrailingSpaceOwnedCommittedEditWarns is class variant
// F1.1: an owned path with a trailing space is snapshotted under its raw
// bytes (the NUL-delimited ls-files field is never trimmed), so the
// committed edit during the task is compared under the real name and
// warns. The control is the snapshot entry itself: keyed by the raw path
// with the real content hash, not the trimmed name with `absent`.
func TestSoh826R2F11TrailingSpaceOwnedCommittedEditWarns(t *testing.T) {
	f := soh826Repo(t)
	const rel = "src/space.go "
	if err := os.WriteFile(filepath.Join(f.main, filepath.FromSlash(rel)), []byte("package src\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	f.git(t, "add", "--all")
	f.git(t, "commit", "-qm", "add trailing space file")
	f.brief(t, f.wt, "src")
	f.dispatch(t)
	sum := sha256.Sum256([]byte("package src\n"))
	if entry := f.snapshot(t).Entries[rel]; entry.Status != "  " || entry.Mode != "0600" || entry.Content != hex.EncodeToString(sum[:]) {
		t.Fatalf("snapshot entry=%#v, want the raw path %q with the clean status, mode 0600 and the content SHA-256", entry, rel)
	}
	f.touchMain(t, rel, time.Now())
	f.git(t, "add", "--all")
	f.git(t, "commit", "-qm", "edit trailing space file")
	got := f.settle(t, "implementer")
	if len(got) != 1 || !strings.Contains(got[0].Message, "("+rel+")") {
		t.Fatalf("warnings=%#v, want one naming %q", got, rel)
	}
}

// TestSoh826R2F12LeadingSpaceOwnedCommittedEditWarns is class variant
// F1.2: the same at a leading space, at the checkout root, where the
// trimmed name would collide with nothing and warn nothing.
func TestSoh826R2F12LeadingSpaceOwnedCommittedEditWarns(t *testing.T) {
	f := soh826Repo(t)
	const rel = " space.go"
	if err := os.WriteFile(filepath.Join(f.main, rel), []byte("package main\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	f.git(t, "add", "--all")
	f.git(t, "commit", "-qm", "add root leading space file")
	f.brief(t, f.wt, "*")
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

// TestSoh826R2F21SymlinkReplacedByRegularFileWarns is class variant F2.1:
// a clean owned symlink is recorded by its own Lstat identity — mode and
// `link:` target text, never the followed file — and a regular file
// carrying the target's content replaced by commit warns on the identity
// change even though the content hash would be the same.
func TestSoh826R2F21SymlinkReplacedByRegularFileWarns(t *testing.T) {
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
	if entry := f.snapshot(t).Entries["src/c.go"]; entry.Status != "  " || entry.Content != "link:a.go" {
		t.Fatalf("snapshot entry=%#v, want the clean status and the link target text, not the followed file", entry)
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

// TestSoh826R2F22SymlinkRetargetedWarns is class variant F2.2: a symlink
// retargeted to another file with the same content keeps status, mode and
// the followed content, so only the recorded link target text tells the
// two apart — and it warns.
func TestSoh826R2F22SymlinkRetargetedWarns(t *testing.T) {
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

// TestSoh826R2F23SymlinkOutsideCheckoutRecordsTargetOnly is class variant
// F2.3: a symlink pointing outside the main checkout is recorded by its
// target text and never read through — the snapshot holds the `link:`
// marker, and editing the outside file the link points at changes
// nothing the snapshot or settle ever read, so settle stays quiet.
func TestSoh826R2F23SymlinkOutsideCheckoutRecordsTargetOnly(t *testing.T) {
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

// TestSoh826PointIgnoredOwnedFileEditWarns is the point fix of review
// round 3 F2(a): an owned file the checkout's ignore rules hide is still
// recorded, so an edit of it in the main checkout warns.
func TestSoh826PointIgnoredOwnedFileEditWarns(t *testing.T) {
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

// TestSoh826PointSnapshotOverOneMiBReads is the point fix of review round
// 3 F6: a valid snapshot over the old 1 MiB read cap is read, not
// abstained on.
func TestSoh826PointSnapshotOverOneMiBReads(t *testing.T) {
	f := soh826Repo(t)
	entries := map[string]escapeSnapshotEntry{}
	for i := 0; i < escapeSnapshotMaxPaths; i++ {
		name := fmt.Sprintf("src/%04d-%s.go", i, strings.Repeat("x", 1200))
		entries[name] = escapeSnapshotEntry{Status: escapeCleanStatus, Mode: "0644", Content: strings.Repeat("a", 64)}
	}
	data, err := json.Marshal(escapeSnapshot{Version: 2, Report: f.report, Main: f.main, Patterns: []string{"src/"}, Entries: entries})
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
	if !ok || len(snap.Entries) != escapeSnapshotMaxPaths {
		t.Fatalf("read ok=%v entries=%d, want ok with %d entries", ok, len(snapshotEntriesOrNil(snap)), escapeSnapshotMaxPaths)
	}
}

// TestSoh826PointSnapshotOverReadCapWritesOverflow proves the writer side
// of F6: a snapshot whose encoding would exceed the read cap is written
// as an overflow record, never as a file the settle read refuses.
func TestSoh826PointSnapshotOverReadCapWritesOverflow(t *testing.T) {
	f := soh826Repo(t)
	f.brief(t, f.wt, "src/a.go", "src/b.go")
	saved := escapeSnapshotReadCap
	escapeSnapshotReadCap = 64
	defer func() { escapeSnapshotReadCap = saved }()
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
