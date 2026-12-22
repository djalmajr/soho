package cli

// SOH-826c: the dispatch side of the escape snapshot. `soho dispatch`
// writes `<state>/escape-snapshot-<agent>.json` right after the
// last-report marker when the composed brief declares a linked worktree
// and a literal owned path, and `soho release` removes it next to the
// marker. The fixtures are real temporary Git repositories, hermetic like
// the wait package's: a fixture HOME, GIT_CONFIG_NOSYSTEM and the host git
// on the harness PATH.

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/testutil"
	"github.com/djalmajr/soho/internal/testutil/fakecli"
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
// report path, the main checkout and the literal owned path's mode and
// content hash.
func TestSoh826DispatchWritesEscapeSnapshot(t *testing.T) {
	main, wt, _ := soh826bRepo(t)
	briefText := "# Brief — SOH-826c\n\nType: backend\n\nWorktree: " + wt + "\n\n# Owned files\n- src/a.go\n\n# Forbidden\nNo commit/push.\n\n# Report\nWrite a report.\n"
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
		Version  int      `json:"version"`
		Report   string   `json:"report"`
		Main     string   `json:"main"`
		Paths    []string `json:"paths"`
		Overflow bool     `json:"overflow"`
		Entries  map[string]struct {
			Mode    string `json:"mode"`
			Content string `json:"content"`
		} `json:"entries"`
	}
	if err := json.Unmarshal(raw, &snap); err != nil {
		t.Fatalf("snapshot %q: %v", raw, err)
	}
	if snap.Version != 3 || snap.Report != report {
		t.Fatalf("snapshot=%#v, want version 3 for report %s", snap, report)
	}
	if snap.Overflow {
		t.Fatal("small snapshot must not overflow")
	}
	if len(snap.Paths) != 1 || snap.Paths[0] != "src/a.go" {
		t.Fatalf("paths=%v, want the one literal owned path", snap.Paths)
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
	wantMode := "600"
	if runtime.GOOS == "windows" {
		wantMode = "666" // no owner, group and other bits there
	}
	if entry.Mode != wantMode {
		t.Fatalf("entry mode=%q, want '%s'", entry.Mode, wantMode)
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

// soh826bDispatchHarness dispatches the brief over the real git fixture
// and returns the harness with the host git on its PATH, as the escape
// snapshot's own Git reads need.
func soh826bDispatchHarness(t *testing.T, briefText string) tm3bHarness {
	t.Helper()
	h := newTM3bHarness(t, briefText)
	h.env["PATH"] = h.env["PATH"] + string(filepath.ListSeparator) + testutil.HostPath()
	h.env["GIT_CONFIG_NOSYSTEM"] = "1"
	return h
}

// soh826bSnapshot reads the agent's escape snapshot back.
func soh826bSnapshot(t *testing.T, sd, agent string) map[string]any {
	t.Helper()
	raw, err := os.ReadFile(wait.EscapeSnapshotPath(sd, agent))
	if err != nil {
		t.Fatal(err)
	}
	var snap map[string]any
	if err := json.Unmarshal(raw, &snap); err != nil {
		t.Fatal(err)
	}
	return snap
}

// TestSoh826F21AmendmentKeepsOwnedScope is class variant F2.1: an
// amendment after a dispatch with Owned files keeps the original's owned
// scope — the composed amendment carries it, the dispatch snapshot records
// it as a literal owned path, and an owned main-checkout edit after the
// amendment warns at settle.
func TestSoh826F21AmendmentKeepsOwnedScope(t *testing.T) {
	main, wt, _ := soh826bRepo(t)
	brief := "# Brief — one\nType: backend\nWorktree: " + wt + "\n# Goal\none\n# Expected result\none\n# Owned files\n- src/a.go\n# Forbidden\nNo commit/push.\n# Report\nWrite a report.\n"
	h := soh826bDispatchHarness(t, brief)
	if code, out, stderr := h.run(t, "build", h.brief, "--no-wait"); code != 0 {
		t.Fatalf("first dispatch code=%d out=%q stderr=%q", code, out, stderr)
	}
	amend := filepath.Join(h.root, "amend.md")
	if err := os.WriteFile(amend, []byte("# Amend — delta\nDo it.\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if code, out, stderr := h.run(t, "build", amend, "--amend", "--no-wait"); code != 0 {
		t.Fatalf("amend dispatch code=%d out=%q stderr=%q", code, out, stderr)
	}
	marker := filepath.Join(h.ws, "last-report-build")
	rawReport, err := os.ReadFile(marker)
	if err != nil {
		t.Fatal(err)
	}
	report := strings.TrimSpace(string(rawReport))
	snap := soh826bSnapshot(t, h.ws, "build")
	if snap["report"] != report {
		t.Fatalf("snapshot report=%v, want the amendment's report %s", snap["report"], report)
	}
	entries, _ := snap["entries"].(map[string]any)
	if _, ok := entries["src/a.go"]; !ok {
		t.Fatalf("amendment snapshot lost the original's owned scope: %v", snap["entries"])
	}
	// The owned main-checkout edit after the amendment is the escape.
	if err := os.WriteFile(filepath.Join(main, "src", "a.go"), []byte("package src\n// amendment escape\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(report, []byte("# Report\n\n- [done] amendment\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := wait.SettledWorktreeEscapeWarnings("build", "implementer", h.ws, report, h.env); len(got) != 1 {
		t.Fatalf("warnings=%#v, want one for the amended task's owned main-checkout edit", got)
	}
}

// TestSoh826F22AmendmentOwnPatternsUnion is E2's union: the amendment's
// own Owned files ride beside the original's, so both scopes warn — an
// edit of the original's file and of the amendment's file each count.
func TestSoh826F22AmendmentOwnPatternsUnion(t *testing.T) {
	main, wt, _ := soh826bRepo(t)
	brief := "# Brief — one\nType: backend\nWorktree: " + wt + "\n# Goal\none\n# Expected result\none\n# Owned files\n- src/a.go\n# Forbidden\nNo commit/push.\n# Report\nWrite a report.\n"
	h := soh826bDispatchHarness(t, brief)
	if code, out, stderr := h.run(t, "build", h.brief, "--no-wait"); code != 0 {
		t.Fatalf("first dispatch code=%d out=%q stderr=%q", code, out, stderr)
	}
	amend := filepath.Join(h.root, "amend.md")
	amendText := "# Amend — delta\nDo it.\n# Owned files\n- src/b.go\n"
	if err := os.WriteFile(filepath.Join(main, "src", "b.go"), []byte("package src\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(amend, []byte(amendText), 0o600); err != nil {
		t.Fatal(err)
	}
	if code, out, stderr := h.run(t, "build", amend, "--amend", "--no-wait"); code != 0 {
		t.Fatalf("amend dispatch code=%d out=%q stderr=%q", code, out, stderr)
	}
	marker := filepath.Join(h.ws, "last-report-build")
	rawReport, err := os.ReadFile(marker)
	if err != nil {
		t.Fatal(err)
	}
	report := strings.TrimSpace(string(rawReport))
	entries, _ := soh826bSnapshot(t, h.ws, "build")["entries"].(map[string]any)
	for _, owned := range []string{"src/a.go", "src/b.go"} {
		if _, ok := entries[owned]; !ok {
			t.Fatalf("amendment snapshot misses %s of the union: %v", owned, entries)
		}
	}
	// Both owned files edited in the main checkout after the amendment.
	if err := os.WriteFile(filepath.Join(main, "src", "a.go"), []byte("package src\n// amendment escape\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(main, "src", "b.go"), []byte("package src\n// amendment escape\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(report, []byte("# Report\n\n- [done] amendment\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	got := wait.SettledWorktreeEscapeWarnings("build", "implementer", h.ws, report, h.env)
	if len(got) != 1 || !strings.Contains(got[0].Message, "changed 2 owned file(s) during the task (src/a.go, src/b.go)") {
		t.Fatalf("warnings=%#v, want one naming both union scopes", got)
	}
}

// TestSoh826F31FailedDispatchRestoresPreviousSnapshot is class variant
// F3.1: a send failure after the snapshot write restores the previous
// task's snapshot bytes with the pointer and the marker, and the previous
// task's settle still warns on an owned main-checkout edit.
func TestSoh826F31FailedDispatchRestoresPreviousSnapshot(t *testing.T) {
	_, wt, _ := soh826bRepo(t)
	brief := "# Brief — one\nType: backend\nWorktree: " + wt + "\n# Goal\none\n# Expected result\none\n# Owned files\n- src/a.go\n# Forbidden\nNo commit/push.\n# Report\nWrite a report.\n"
	h := soh826bDispatchHarness(t, brief)
	if code, out, stderr := h.run(t, "build", h.brief, "--no-wait"); code != 0 {
		t.Fatalf("first dispatch code=%d out=%q stderr=%q", code, out, stderr)
	}
	marker := filepath.Join(h.ws, "last-report-build")
	firstReportBytes, err := os.ReadFile(marker)
	if err != nil {
		t.Fatal(err)
	}
	firstReport := strings.TrimSpace(string(firstReportBytes))
	snapshotPath := wait.EscapeSnapshotPath(h.ws, "build")
	firstSnapshot, err := os.ReadFile(snapshotPath)
	if err != nil {
		t.Fatal(err)
	}
	second := filepath.Join(h.root, "second.md")
	secondBrief := strings.Replace(brief, "one", "two", 1)
	if err := os.WriteFile(second, []byte(secondBrief), 0o600); err != nil {
		t.Fatal(err)
	}
	config := struct {
		Log   string         `json:"log"`
		Rules []fakecli.Rule `json:"rules"`
	}{
		Log: filepath.Join(h.root, "bin", "herdr.calls.jsonl"),
		Rules: []fakecli.Rule{
			{Argv: []string{"agent", "prompt"}, ArgvPrefix: true, Stderr: "send failed", Code: 1},
			{AnyArgs: true, Stdout: `{"result":{"agents":[],"sent":true}}`},
		},
	}
	data, err := json.Marshal(config)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(h.root, "bin", "herdr.json"), data, 0o600); err != nil {
		t.Fatal(err)
	}
	if code, out, stderr := h.run(t, "build", second, "--no-wait"); code == 0 {
		t.Fatalf("second dispatch unexpectedly succeeded: out=%q stderr=%q", out, stderr)
	}
	restored, err := os.ReadFile(marker)
	if err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(string(restored)) != firstReport {
		t.Fatalf("marker=%q, want restored %q", restored, firstReport)
	}
	nowSnapshot, err := os.ReadFile(snapshotPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(nowSnapshot) != string(firstSnapshot) {
		t.Fatalf("snapshot after the failed dispatch differs from the previous task's:\n%s\nwant:\n%s", nowSnapshot, firstSnapshot)
	}
	// The previous task keeps its own escape detection: its report settles
	// and an owned main-checkout edit warns.
	if err := os.WriteFile(firstReport, []byte("# Report\n\n- [done] first task\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	var snap struct {
		Report string `json:"report"`
		Main   string `json:"main"`
	}
	if err := json.Unmarshal(firstSnapshot, &snap); err != nil {
		t.Fatal(err)
	}
	if snap.Report != firstReport {
		t.Fatalf("restored snapshot report=%q, want %q", snap.Report, firstReport)
	}
	if err := os.WriteFile(filepath.Join(snap.Main, "src", "a.go"), []byte("package src\n// edit after failed dispatch\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	got := wait.SettledWorktreeEscapeWarnings("build", "implementer", h.ws, firstReport, h.env)
	if len(got) != 1 || !strings.Contains(got[0].Message, "(src/a.go)") {
		t.Fatalf("warnings=%#v, want the previous task's escape warning after its snapshot was restored", got)
	}
}

// TestSoh826cR1RestoreDoesNotFollowSymlink is class variant F4.1 of the
// SOH-826c review round 1: the refused-send restore writes through the
// same no-follow writer as the dispatch, so a symlink swapped in at the
// snapshot path is replaced — never written through. The link target
// keeps its bytes (different from the restored record, so the write
// through is observable), and the snapshot path stands as a regular file
// with the previous task's bytes. The entry point is the restore itself,
// as the review's probe ran it: the production swap window is between
// the dispatch's own write and the refused send.
func TestSoh826cR1RestoreDoesNotFollowSymlink(t *testing.T) {
	sd := t.TempDir()
	target := filepath.Join(t.TempDir(), "planted.txt")
	if err := os.WriteFile(target, []byte("planted content\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	snapshot := wait.EscapeSnapshotPath(sd, "worker")
	if err := os.Symlink(target, snapshot); err != nil {
		t.Skipf("symlinks are unavailable: %v", err)
	}
	last := filepath.Join(sd, "last-report-worker")
	if err := restoreTaskDispatch(sd, "worker", last, nil, nil, []byte("restored snapshot\n")); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(target)
	if err != nil {
		t.Fatal(err)
	}
	if string(raw) != "planted content\n" {
		t.Fatalf("restore wrote through the snapshot symlink: target=%q", raw)
	}
	info, err := os.Lstat(snapshot)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode()&os.ModeSymlink != 0 {
		t.Fatalf("snapshot path is still a symlink after the restore: %v", info.Mode())
	}
	restored, err := os.ReadFile(snapshot)
	if err != nil {
		t.Fatal(err)
	}
	if string(restored) != "restored snapshot\n" {
		t.Fatalf("snapshot=%q, want the previous task's bytes", restored)
	}
}

// TestSoh826cR2FailedRestoreWriteLeavesNoStaleSnapshot is class variant
// F2.2 of the SOH-826c review round 2: the refused-send restore shares
// the writer and its rule — when the restore write fails (an empty
// directory stands where the snapshot belongs, so the rename fails),
// what stood at the snapshot path is removed instead of left stale, and
// no temporary file is littered in the state dir.
func TestSoh826cR2FailedRestoreWriteLeavesNoStaleSnapshot(t *testing.T) {
	sd := t.TempDir()
	snapshot := wait.EscapeSnapshotPath(sd, "worker")
	if err := os.Mkdir(snapshot, 0o700); err != nil {
		t.Fatal(err)
	}
	last := filepath.Join(sd, "last-report-worker")
	if err := restoreTaskDispatch(sd, "worker", last, nil, nil, []byte("stale snapshot\n")); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(snapshot); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("a failed restore write left something at the snapshot path: %v", err)
	}
	entries, err := os.ReadDir(sd)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".escape-snapshot-") {
			t.Fatalf("temporary snapshot file left behind: %s", e.Name())
		}
	}
}
