package wait

// SOH-826 (E1): the settle warning of edits that landed in the main
// checkout instead of the brief's declared worktree. The fixtures are real
// temporary Git repositories: a main checkout with one commit and a linked
// worktree of it, so the repository identity resolves through
// `git rev-parse --git-common-dir` exactly as production does — never a
// path guess. The dispatch time is the last-report marker's mtime, the
// clock reportDurationS (metrics.go) and the renamed-report lookup
// (report_lookup.go) already read.

import (
	"bytes"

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
	sd     string // the state dir (briefs and the last-report marker)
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

// dispatchTime pins the last-report marker — the dispatch clock — at when.
func (f soh826Fixture) dispatchTime(t *testing.T, when time.Time) {
	t.Helper()
	p := core.LastReportPath(f.sd, f.agent)
	if err := os.WriteFile(p, []byte(f.report+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(p, when, when); err != nil {
		t.Fatal(err)
	}
}

// touchMain rewrites one main-checkout file and pins its mtime, standing
// in for the worker's edit landing there.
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

// TestSoh826WorktreeCleanMainOwnedChangedWarns is F1.1: the worktree is
// clean, the main checkout changed an owned file after the dispatch, and
// settle warns once with the exact text — the count and the path.
func TestSoh826WorktreeCleanMainOwnedChangedWarns(t *testing.T) {
	f := soh826Repo(t)
	f.brief(t, f.wt, "src/a.go", "src/b.go")
	now := time.Now()
	f.dispatchTime(t, now.Add(-time.Hour))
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

// TestSoh826UntrackedOwnedChangedWarns: an untracked owned path in the
// main checkout counts as a change (E1: "modified or untracked").
func TestSoh826UntrackedOwnedChangedWarns(t *testing.T) {
	f := soh826Repo(t)
	f.brief(t, f.wt, "src/new.go")
	now := time.Now()
	f.dispatchTime(t, now.Add(-time.Hour))
	f.touchMain(t, "src/new.go", now)
	got := f.settle(t, "implementer")
	if len(got) != 1 || !strings.Contains(got[0].Message, "(src/new.go)") {
		t.Fatalf("warnings=%#v, want one naming src/new.go", got)
	}
}

// TestSoh826WorktreeDirtyNoWarning is F1.2: the worktree has a change, so
// the edits did not escape — no warning, even with the main checkout also
// changed after the dispatch.
func TestSoh826WorktreeDirtyNoWarning(t *testing.T) {
	f := soh826Repo(t)
	f.brief(t, f.wt, "src/a.go")
	now := time.Now()
	f.dispatchTime(t, now.Add(-time.Hour))
	f.touchMain(t, "src/a.go", now)
	p := filepath.Join(f.wt, "src", "a.go")
	if err := os.WriteFile(p, []byte("package src\n// worktree edit\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := f.settle(t, "implementer"); len(got) != 0 {
		t.Fatalf("warnings=%#v, want none for a dirty worktree", got)
	}
}

// TestSoh826OwnedChangedBeforeDispatchNoWarning is F1.3: the owned file
// changed before the dispatch (its mtime is older), so the change predates
// the task — no warning.
func TestSoh826OwnedChangedBeforeDispatchNoWarning(t *testing.T) {
	f := soh826Repo(t)
	f.brief(t, f.wt, "src/a.go")
	now := time.Now()
	f.dispatchTime(t, now)
	f.touchMain(t, "src/a.go", now.Add(-2*time.Hour))
	if got := f.settle(t, "implementer"); len(got) != 0 {
		t.Fatalf("warnings=%#v, want none for a pre-dispatch change", got)
	}
}

// TestSoh826NonOwnedChangedNoWarning is F1.4: the main checkout changed
// only a file the brief does not own — no warning.
func TestSoh826NonOwnedChangedNoWarning(t *testing.T) {
	f := soh826Repo(t)
	f.brief(t, f.wt, "src/a.go", "src/b.go")
	now := time.Now()
	f.dispatchTime(t, now.Add(-time.Hour))
	f.touchMain(t, "src/other.go", now)
	if got := f.settle(t, "implementer"); len(got) != 0 {
		t.Fatalf("warnings=%#v, want none for a non-owned change", got)
	}
}

// TestSoh826MainCheckoutDeclaredNoWarning is F1.5: the declared Worktree
// is the main checkout itself — nothing escaped it.
func TestSoh826MainCheckoutDeclaredNoWarning(t *testing.T) {
	f := soh826Repo(t)
	f.brief(t, f.main, "src/a.go")
	now := time.Now()
	f.dispatchTime(t, now.Add(-time.Hour))
	f.touchMain(t, "src/a.go", now)
	if got := f.settle(t, "implementer"); len(got) != 0 {
		t.Fatalf("warnings=%#v, want none when the main checkout is the declared tree", got)
	}
}

// TestSoh826ReadOnlyRoleNoWarning is F1.6: a read-only role (reviewer)
// never warns, even under the full F1.1 condition.
func TestSoh826ReadOnlyRoleNoWarning(t *testing.T) {
	f := soh826Repo(t)
	f.brief(t, f.wt, "src/a.go")
	now := time.Now()
	f.dispatchTime(t, now.Add(-time.Hour))
	f.touchMain(t, "src/a.go", now)
	for _, role := range []string{"reviewer", "security-reviewer", "scouter", "planner"} {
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
	f.dispatchTime(t, now.Add(-time.Hour))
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

// TestSoh826Abstains: every silent path — no Worktree: declaration, a
// missing dispatch marker, a worktree that is no repository, a worktree
// that does not exist, and a hostile owned pattern that escapes the tree.
func TestSoh826Abstains(t *testing.T) {
	now := time.Now()
	t.Run("no worktree line", func(t *testing.T) {
		f := soh826Repo(t)
		f.brief(t, "", "src/a.go")
		f.dispatchTime(t, now.Add(-time.Hour))
		f.touchMain(t, "src/a.go", now)
		if got := f.settle(t, "implementer"); len(got) != 0 {
			t.Fatalf("warnings=%#v, want none without a Worktree: line", got)
		}
	})
	t.Run("no dispatch marker", func(t *testing.T) {
		f := soh826Repo(t)
		f.brief(t, f.wt, "src/a.go")
		f.touchMain(t, "src/a.go", now)
		if got := f.settle(t, "implementer"); len(got) != 0 {
			t.Fatalf("warnings=%#v, want none without a recorded dispatch time", got)
		}
	})
	t.Run("worktree not a repository", func(t *testing.T) {
		f := soh826Repo(t)
		plain := t.TempDir()
		f.brief(t, plain, "src/a.go")
		f.dispatchTime(t, now.Add(-time.Hour))
		f.touchMain(t, "src/a.go", now)
		if got := f.settle(t, "implementer"); len(got) != 0 {
			t.Fatalf("warnings=%#v, want none for a non-repository tree", got)
		}
	})
	t.Run("worktree gone", func(t *testing.T) {
		f := soh826Repo(t)
		gone := filepath.Join(f.wt, "removed")
		f.brief(t, gone, "src/a.go")
		f.dispatchTime(t, now.Add(-time.Hour))
		f.touchMain(t, "src/a.go", now)
		if err := os.RemoveAll(f.wt); err != nil {
			t.Fatal(err)
		}
		if got := f.settle(t, "implementer"); len(got) != 0 {
			t.Fatalf("warnings=%#v, want none for a missing worktree", got)
		}
	})
	t.Run("hostile owned pattern", func(t *testing.T) {
		f := soh826Repo(t)
		f.brief(t, f.wt, "../evil", "/etc/passwd", "src/a.go")
		f.dispatchTime(t, now.Add(-time.Hour))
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
	f.dispatchTime(t, now.Add(-time.Hour))
	f.touchMain(t, "src/new.go", now)
	got := f.settle(t, "implementer")
	if len(got) != 1 || !strings.Contains(got[0].Message, "changed 1 owned file(s) during the task (src/new.go)") {
		t.Fatalf("warnings=%#v, want the directory pattern to cover src/new.go", got)
	}
}

// soh826Settle drives the real settle path — the same entry the
// slice-time tests use (WaitFor over the queued probe fixture, stdout and
// stderr captured) — with the linked-worktree git fixture, a brief
// declaring it, and the dispatch marker pinned an hour before the owned
// file's change in the main checkout. worktreeDirty stands in for F1.2:
// the worktree itself carries a change.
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
	now := time.Now()
	marker := core.LastReportPath(p.sd, "worker")
	if err := os.WriteFile(marker, []byte(report+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(marker, now.Add(-time.Hour), now.Add(-time.Hour)); err != nil {
		t.Fatal(err)
	}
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

// TestSoh826SettleDirtyWorktreeSilent is F1.2 over the real settle path:
// the worktree carries the change, so settle stays quiet about it.
func TestSoh826SettleDirtyWorktreeSilent(t *testing.T) {
	errText, out, code := soh826Settle(t, true)
	if code != 0 || !strings.Contains(out, `"status":"done"`) {
		t.Fatalf("code=%d out=%q", code, out)
	}
	if strings.Contains(errText, "declares Worktree") {
		t.Fatalf("a dirty worktree must stay silent: stderr=%q", errText)
	}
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

// TestSoh826UntrackedDirectoryOwnedFileWarns is correction F1.1: the
// owned file sits in a wholly untracked directory, which
// `git status --untracked-files=normal` collapses to `newdir/`. The file
// existed before the dispatch and was edited after it: the directory
// mtime stays before the dispatch while the file's is after, so only
// enumerating untracked files one by one (--untracked-files=all) lets
// the exact owned path match and warn on the file's own mtime.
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
	time.Sleep(20 * time.Millisecond)
	dispatch := time.Now()
	f.dispatchTime(t, dispatch)
	before, err := os.Stat(dir)
	if err != nil {
		t.Fatal(err)
	}
	if !before.ModTime().Before(dispatch) {
		t.Fatalf("directory mtime %s is not before dispatch %s", before.ModTime(), dispatch)
	}
	f.touchMain(t, "newdir/a.go", dispatch.Add(time.Second))
	after, err := os.Stat(dir)
	if err != nil {
		t.Fatal(err)
	}
	if !after.ModTime().Equal(before.ModTime()) {
		t.Fatalf("directory mtime changed: before=%s after=%s", before.ModTime(), after.ModTime())
	}
	got := f.settle(t, "implementer")
	if len(got) != 1 || !strings.Contains(got[0].Message, "(newdir/a.go)") {
		t.Fatalf("warnings=%#v, want one naming newdir/a.go", got)
	}
}

// TestSoh826UntrackedDirectoryPatternWarns is correction F1.2: the owned
// pattern is the directory `newdir/` and the wholly untracked directory
// holds the edited file. The directory entry alone must not match: the
// file is matched by its own path and its own post-dispatch mtime.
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
	time.Sleep(20 * time.Millisecond)
	dispatch := time.Now()
	f.dispatchTime(t, dispatch)
	f.touchMain(t, "newdir/a.go", dispatch.Add(time.Second))
	got := f.settle(t, "implementer")
	if len(got) != 1 || !strings.Contains(got[0].Message, "(newdir/a.go)") {
		t.Fatalf("warnings=%#v, want one naming newdir/a.go", got)
	}
}

// TestSoh826RenameOwnedSideWarns is correction F2: `git mv` in the main
// checkout stages `R  dest\0src\0`, and both paths count. The source no
// longer exists, so the owned source counts with the destination's
// mtime; the neither-owned case is the control.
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
			now := time.Now()
			f.dispatchTime(t, now.Add(-time.Hour))
			f.git(t, "mv", "src/a.go", "src/renamed.go")
			destination := filepath.Join(f.main, "src", "renamed.go")
			if err := os.Chtimes(destination, now, now); err != nil {
				t.Fatal(err)
			}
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

// TestSoh826DeletedOwnedFileAbstains is the E3 sweep's deleted form: a
// deleted owned path has no mtime, so the check cannot tell whether the
// deletion postdates the dispatch and abstains (the brief accepts the
// abstention); the pre-dispatch deletion control stays silent either way.
func TestSoh826DeletedOwnedFileAbstains(t *testing.T) {
	f := soh826Repo(t)
	f.brief(t, f.wt, "src/a.go")
	now := time.Now()
	f.dispatchTime(t, now.Add(-time.Hour))
	if err := os.Remove(filepath.Join(f.main, "src", "a.go")); err != nil {
		t.Fatal(err)
	}
	if got := f.settle(t, "implementer"); len(got) != 0 {
		t.Fatalf("warnings=%#v, want none: a deletion carries no mtime", got)
	}
}

// TestSoh826TypeChangeOwnedFileWarns is the E3 sweep's type-change form:
// replacing the owned regular file with a symlink gives `T src/b.go`, a
// single path like any other change; Lstat reads the symlink's own
// mtime without following it.
func TestSoh826TypeChangeOwnedFileWarns(t *testing.T) {
	f := soh826Repo(t)
	f.brief(t, f.wt, "src/b.go")
	now := time.Now()
	f.dispatchTime(t, now.Add(-time.Hour))
	p := filepath.Join(f.main, "src", "b.go")
	if err := os.Remove(p); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("a.go", p); err != nil {
		t.Skipf("symlinks are unavailable: %v", err)
	}
	if err := os.Chtimes(p, now, now); err != nil {
		t.Fatal(err)
	}
	got := f.settle(t, "implementer")
	if len(got) != 1 || !strings.Contains(got[0].Message, "(src/b.go)") {
		t.Fatalf("warnings=%#v, want one naming src/b.go", got)
	}
}

// TestSoh826UnmergedOwnedFileWarns is the E3 sweep's unmerged form: a
// conflicted merge in the main checkout lists `UU src/a.go`, a single
// path whose mtime is the merge's — after the dispatch — so the owned
// path counts like any other change.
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
	now := time.Now()
	f.dispatchTime(t, now.Add(-time.Hour))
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

// TestSoh826RenameSourceAfterDispatchWarnsWithPreservedMtime is
// correction F1.1: an owned rename source moved by `git mv` after the
// dispatch. Git keeps the moved file's own mtime, so the destination's is
// pinned two hours before the dispatch here: the clock that decides is the
// parent directory the rename removed and added its entry in.
func TestSoh826RenameSourceAfterDispatchWarnsWithPreservedMtime(t *testing.T) {
	f := soh826Repo(t)
	f.brief(t, f.wt, "src/a.go")
	now := time.Now()
	f.dispatchTime(t, now.Add(-time.Hour))
	f.git(t, "mv", "src/a.go", "src/renamed.go")
	f.pinMtime(t, "src/renamed.go", now.Add(-2*time.Hour))
	got := f.settle(t, "implementer")
	if len(got) != 1 || !strings.Contains(got[0].Message, "changed 1 owned file(s) during the task (src/a.go)") {
		t.Fatalf("warnings=%#v, want one naming the owned source src/a.go", got)
	}
}

// TestSoh826RenameDestinationAfterDispatchWarnsWithPreservedMtime is
// correction F1.2: the same preserved-mtime rename with the owned pattern
// on the destination instead of the source.
func TestSoh826RenameDestinationAfterDispatchWarnsWithPreservedMtime(t *testing.T) {
	f := soh826Repo(t)
	f.brief(t, f.wt, "src/renamed.go")
	now := time.Now()
	f.dispatchTime(t, now.Add(-time.Hour))
	f.git(t, "mv", "src/a.go", "src/renamed.go")
	f.pinMtime(t, "src/renamed.go", now.Add(-2*time.Hour))
	got := f.settle(t, "implementer")
	if len(got) != 1 || !strings.Contains(got[0].Message, "changed 1 owned file(s) during the task (src/renamed.go)") {
		t.Fatalf("warnings=%#v, want one naming the owned destination src/renamed.go", got)
	}
}

// TestSoh826RenameBeforeDispatchNoWarning is correction F1.3: the rename
// happened before the dispatch, so both parent directories are older than
// the dispatch marker and the moved file's own mtime is older too — the
// directory clock must not turn a pre-dispatch rename into a warning.
func TestSoh826RenameBeforeDispatchNoWarning(t *testing.T) {
	f := soh826Repo(t)
	f.brief(t, f.wt, "src/a.go", "src/renamed.go")
	f.git(t, "mv", "src/a.go", "src/renamed.go")
	time.Sleep(20 * time.Millisecond)
	now := time.Now()
	f.dispatchTime(t, now)
	f.pinDirMtime(t, "src", now.Add(-time.Hour))
	f.pinMtime(t, "src/renamed.go", now.Add(-2*time.Hour))
	info, err := os.Stat(filepath.Join(f.main, "src"))
	if err != nil {
		t.Fatal(err)
	}
	if !info.ModTime().Before(now) {
		t.Fatalf("the fixture is wrong: directory mtime %s is not before the dispatch %s", info.ModTime(), now)
	}
	if got := f.settle(t, "implementer"); len(got) != 0 {
		t.Fatalf("warnings=%#v, want none for a pre-dispatch rename", got)
	}
}

// TestSoh826RenameSourceDirRemovedDestinationDecides is correction F1.4:
// the rename moved a file out of `sub/`, and that directory is gone, so the
// missing parent is skipped and the destination's parent decides the clock.
// The owned path is the source, which no longer exists.
func TestSoh826RenameSourceDirRemovedDestinationDecides(t *testing.T) {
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
	now := time.Now()
	f.dispatchTime(t, now.Add(-time.Hour))
	f.git(t, "mv", "sub/x.go", "src/x.go")
	f.pinMtime(t, "src/x.go", now.Add(-2*time.Hour))
	if err := os.Remove(filepath.Join(f.main, "sub")); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(f.main, "sub")); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("the source parent is still there: %v", err)
	}
	got := f.settle(t, "implementer")
	if len(got) != 1 || !strings.Contains(got[0].Message, "changed 1 owned file(s) during the task (sub/x.go)") {
		t.Fatalf("warnings=%#v, want the destination parent to decide for sub/x.go", got)
	}
}

// TestSoh826RenameAtCheckoutRootWarns covers a rename whose two paths sit
// at the checkout root: their parent is ".", read through the checkout's
// os.Root, and the moved file's preserved mtime must not decide.
func TestSoh826RenameAtCheckoutRootWarns(t *testing.T) {
	f := soh826Repo(t)
	f.brief(t, f.wt, "top.go")
	if err := os.WriteFile(filepath.Join(f.main, "top.go"), []byte("package main\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	f.git(t, "add", "top.go")
	f.git(t, "commit", "-qm", "add top.go")
	now := time.Now()
	f.dispatchTime(t, now.Add(-time.Hour))
	f.git(t, "mv", "top.go", "top2.go")
	f.pinMtime(t, "top2.go", now.Add(-2*time.Hour))
	got := f.settle(t, "implementer")
	if len(got) != 1 || !strings.Contains(got[0].Message, "changed 1 owned file(s) during the task (top.go)") {
		t.Fatalf("warnings=%#v, want the checkout root to date the rename of top.go", got)
	}
}

// TestSoh826RenameDirsParentPair pins the directory clock's parents: the
// two in source-then-destination order, a shared parent listed once, and a
// root-level path standing for the checkout root.
func TestSoh826RenameDirsParentPair(t *testing.T) {
	for _, tc := range []struct {
		source, destination string
		want                []string
	}{
		{source: "src/a.go", destination: "src/b.go", want: []string{"src"}},
		{source: "sub/x.go", destination: "src/x.go", want: []string{"sub", "src"}},
		{source: "a.go", destination: "b.go", want: []string{"."}},
		{source: "a.go", destination: "src/b.go", want: []string{".", "src"}},
	} {
		got := worktreeEscapeRenameDirs(tc.source, tc.destination)
		if strings.Join(got, ",") != strings.Join(tc.want, ",") {
			t.Fatalf("%s -> %s: dirs=%#v, want %#v", tc.source, tc.destination, got, tc.want)
		}
	}
}

// TestSoh826ModeChangeOwnedFileAbstains is the E3 sweep's mode-change form:
// `chmod +x` moves neither the file's mtime nor its parent directory's, so
// no clock says the mode change postdates the dispatch and the check
// abstains. It is recorded next to the deletion abstention; a clock that
// carries it is not in what `git status` reports.
func TestSoh826ModeChangeOwnedFileAbstains(t *testing.T) {
	f := soh826Repo(t)
	f.brief(t, f.wt, "src/c.go")
	now := time.Now()
	f.dispatchTime(t, now.Add(-time.Hour))
	p := filepath.Join(f.main, "src", "c.go")
	if err := os.Chmod(p, 0o700); err != nil {
		t.Skipf("chmod is unavailable: %v", err)
	}
	f.pinMtime(t, "src/c.go", now.Add(-2*time.Hour))
	f.pinDirMtime(t, "src", now.Add(-2*time.Hour))
	status := f.git(t, "status", "--porcelain")
	if !strings.Contains(status, "src/c.go") {
		t.Skipf("git does not report the mode change: %q", status)
	}
	if got := f.settle(t, "implementer"); len(got) != 0 {
		t.Fatalf("warnings=%#v, want none: neither the file nor its directory carries the mode change", got)
	}
}
