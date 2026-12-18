package cli

// SOH-826b: the dispatch side of the escape snapshot. `soho dispatch`
// writes `<state>/escape-snapshot-<agent>.json` right after the
// last-report marker when the composed brief declares a linked worktree,
// and `soho release` removes it next to the marker. The fixtures are real
// temporary Git repositories, hermetic like the wait package's: a fixture
// HOME, GIT_CONFIG_NOSYSTEM and the host git on the harness PATH.

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/testutil"
	"github.com/djalmajr/soho/internal/wait"
)

// soh826bRepo builds a real repository with one commit, a linked worktree
// of it and an owned file dirtied in the main checkout, with the hermetic
// git environment the fixture's commands need.
func soh826bRepo(t *testing.T) (main, wt, home string) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not installed")
	}
	main = t.TempDir()
	home = t.TempDir()
	git := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", main}, args...)...)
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
	src := filepath.Join(main, "src")
	if err := os.MkdirAll(src, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, "a.go"), []byte("package src\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	git("init", "-q")
	git("add", "--all")
	git("commit", "-qm", "init")
	wt = filepath.Join(t.TempDir(), "wt")
	git("worktree", "add", "-q", "--detach", wt)
	// The owned dirt: present at dispatch, like a worker's earlier edit.
	if err := os.WriteFile(filepath.Join(src, "a.go"), []byte("package src\n// dirty\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return main, wt, home
}

// TestSoh826DispatchWritesEscapeSnapshot is E1 over the real dispatch:
// the brief declares a linked worktree, the dispatch succeeds, and the
// snapshot stands next to the last-report marker holding this dispatch's
// report path, the main checkout and the owned path's status and content
// hash.
func TestSoh826DispatchWritesEscapeSnapshot(t *testing.T) {
	main, wt, _ := soh826bRepo(t)
	briefText := "# Brief — SOH-826b\n\nType: backend\n\nWorktree: " + wt + "\n\n# Owned files\n- src/a.go\n\n# Forbidden\nNo commit/push.\n\n# Report\nWrite a report.\n"
	h := newTM3bHarness(t, briefText)
	// The dispatch's own git reads need the real git beside the fake CLI.
	h.env["PATH"] = h.env["PATH"] + string(filepath.ListSeparator) + testutil.HostPath()
	h.env["GIT_CONFIG_NOSYSTEM"] = "1"
	if code, out, stderr := h.run(t, "build", h.brief, "--no-wait"); code != 0 {
		t.Fatalf("dispatch code=%d out=%q stderr=%q", code, out, stderr)
	}
	marker, err := os.ReadFile(filepath.Join(h.ws, "last-report-build"))
	if err != nil {
		t.Fatal(err)
	}
	report := strings.TrimSpace(string(marker))
	raw, err := os.ReadFile(wait.EscapeSnapshotPath(h.ws, "build"))
	if err != nil {
		t.Fatalf("no escape snapshot next to the marker: %v", err)
	}
	var snap struct {
		Version  int    `json:"version"`
		Report   string `json:"report"`
		Main     string `json:"main"`
		Overflow bool   `json:"overflow"`
		Entries  map[string]struct {
			Status  string `json:"status"`
			Content string `json:"content"`
		} `json:"entries"`
	}
	if err := json.Unmarshal(raw, &snap); err != nil {
		t.Fatalf("snapshot %q: %v", raw, err)
	}
	if snap.Version != 1 || snap.Report != report {
		t.Fatalf("snapshot=%#v, want version 1 for report %s", snap, report)
	}
	if snap.Overflow {
		t.Fatal("small snapshot must not overflow")
	}
	resolvedMain, err := filepath.EvalSymlinks(main)
	if err != nil {
		resolvedMain = main
	}
	if snap.Main != resolvedMain {
		t.Fatalf("snapshot main=%q, want %q", snap.Main, resolvedMain)
	}
	entry, ok := snap.Entries["src/a.go"]
	if !ok {
		t.Fatalf("snapshot misses the owned dirty path: %s", raw)
	}
	if entry.Status != " M" {
		t.Fatalf("entry status=%q, want the unstaged modification form", entry.Status)
	}
	sum := sha256.Sum256([]byte("package src\n// dirty\n"))
	if entry.Content != hex.EncodeToString(sum[:]) {
		t.Fatalf("entry content=%q, want the content SHA-256", entry.Content)
	}
}

// TestSoh826DispatchNoSnapshotWithoutWorktree: a brief without the
// Worktree: declaration dispatches as usual and writes no snapshot.
func TestSoh826DispatchNoSnapshotWithoutWorktree(t *testing.T) {
	h := newTM3bHarness(t, tm3bFullBrief())
	if code, out, stderr := h.run(t, "build", h.brief, "--no-wait"); code != 0 {
		t.Fatalf("dispatch code=%d out=%q stderr=%q", code, out, stderr)
	}
	if _, err := os.Stat(wait.EscapeSnapshotPath(h.ws, "build")); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("a brief without Worktree: must write no snapshot: %v", err)
	}
}

// TestSoh826ReleaseRemovesEscapeSnapshot is E3: release drops the
// snapshot next to the marker, like the marker itself.
func TestSoh826ReleaseRemovesEscapeSnapshot(t *testing.T) {
	f := newReleaseFixture(t, "idle", "")
	addReleaseReport(t, f.state, "worker", false)
	snapshot := wait.EscapeSnapshotPath(f.state, "worker")
	if err := os.WriteFile(snapshot, []byte(`{"version":1}`), 0o600); err != nil {
		t.Fatal(err)
	}
	r := f.run(t, "worker")
	if r.code != 0 {
		t.Fatalf("release code=%d stderr=%q", r.code, r.stderr)
	}
	if _, err := os.Stat(snapshot); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("release kept the escape snapshot: %v", err)
	}
	if _, err := os.Stat(core.LastReportPath(f.state, "worker")); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("release kept the last-report marker: %v", err)
	}
}
