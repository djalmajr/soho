package cli

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/testutil/fakecli"
)

func soh838File(t *testing.T, content string, parts ...string) string {
	t.Helper()
	file := filepath.Join(parts...)
	if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return file
}

func soh838Age(t *testing.T, paths ...string) {
	t.Helper()
	old := time.Now().Add(-30 * 24 * time.Hour)
	for _, path := range paths {
		if err := os.Chtimes(path, old, old); err != nil {
			t.Fatal(err)
		}
	}
}

func soh838Gone(t *testing.T, path string) bool {
	t.Helper()
	_, err := os.Lstat(path)
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	return err != nil
}

// E2, the whole round trip: wait keeps the cited log, release --close removes
// the copy, and the kept file still has the bytes and the hash of the index.
func TestSoh838EvidenceSurvivesRelease(t *testing.T) {
	f := newCopiesFixture(t, []fakecli.Rule{
		{Argv: []string{"pane", "list", "--workspace", "ws"}, Stdout: `{"result":{"panes":[]}}`},
		{Argv: []string{"pane", "close", "p-worker"}},
	})
	f.writeRoster(t, copiesRosterRow("worker", "p-worker"))
	state := filepath.Join(f.state, "ws")
	addReleaseReport(t, state, "worker", false)
	copyDir := filepath.Join(f.tmp, "soho-mutation-evidence")
	log := soh838File(t, "mutant killed\n", copyDir, "logs", "run.log")
	f.writeCopies(t, []core.CopyRow{{Path: copyDir, Owner: "worker", Pane: "p-worker", Created: "2026-01-01T00:00:00Z", Source: "-", Origin: "mutation-copy"}})
	soh838File(t, "# Report\n\n- [done] see `"+log+"`\n", state, "reports", "worker.md")

	code, out, stderr := f.run(t, f.env, "wait", "worker", "--timeout", "5000")
	if code != 0 || !strings.Contains(out, `"evidence_kept":1`) {
		t.Fatalf("wait exit=%d stdout=%q stderr=%q", code, out, stderr)
	}
	code, out, stderr = f.run(t, f.env, "release", "worker", "--close", "--keep-procs")
	if code != 0 || !soh838Gone(t, copyDir) {
		t.Fatalf("release exit=%d stdout=%q stderr=%q; want the copy removed", code, out, stderr)
	}
	folder := filepath.Join(state, "reports", "worker.evidence")
	kept, err := os.ReadFile(filepath.Join(folder, "logs", "run.log"))
	if err != nil || string(kept) != "mutant killed\n" {
		t.Fatalf("kept file = %q, err=%v", kept, err)
	}
	sum := sha256.Sum256(kept)
	index, err := os.ReadFile(filepath.Join(folder, "index.tsv"))
	if err != nil || string(index) != log+"\tlogs/run.log\t"+hex.EncodeToString(sum[:])+"\n" {
		t.Fatalf("index = %q, err=%v", index, err)
	}
}

// E6: clean removes the folder with its report, keeps it while the report
// stays, however old its files are, and removes an old folder without report.
func TestSoh838CleanTreatsTheFolderWithItsReport(t *testing.T) {
	env, state := newCleanWaitFixture(t)
	reports := filepath.Join(state, "reports")
	folder := func(name string, age bool) string {
		dir := filepath.Join(reports, name)
		files := []string{soh838File(t, "log", dir, "logs", "run.md"), soh838File(t, "index", dir, "index.tsv")}
		if age {
			soh838Age(t, append(files, filepath.Join(dir, "logs"), dir)...)
		}
		return dir
	}
	oldReport := soh838File(t, "# Report\n", reports, "old-20261101T100000.md")
	soh838Age(t, oldReport)
	oldFolder := folder("old-20261101T100000.evidence", false)
	newReport := soh838File(t, "# Report\n", reports, "new-20261224T100000.md")
	newFolder := folder("new-20261224T100000.evidence", true)
	oldOrphan, newOrphan := folder("gone-20261101T100000.evidence", true), folder("gone-20261224T100000.evidence", false)
	oldStage, newStage := folder(".soho-evidence-A.tmp", true), folder(".soho-evidence-B.tmp", false)
	nestedReport := soh838File(t, "# Report\n", reports, "old", "old-20261101T110000.md")
	soh838Age(t, nestedReport)
	nestedFolder := folder(filepath.Join("old", "old-20261101T110000.evidence"), false)

	code, out, stderr := runCommandOutput(t, []string{"clean", "--older-than", "7"}, env)
	if code != 0 {
		t.Fatalf("clean exit=%d stdout=%q stderr=%q", code, out, stderr)
	}
	for _, path := range []string{oldReport, oldFolder, oldOrphan, oldStage, nestedReport, nestedFolder} {
		if !soh838Gone(t, path) {
			t.Errorf("%s stayed", path)
		}
	}
	for _, path := range []string{newReport, newOrphan, newStage, filepath.Join(newFolder, "logs", "run.md"), filepath.Join(newFolder, "index.tsv")} {
		if soh838Gone(t, path) {
			t.Errorf("%s was removed", path)
		}
	}
	// Two reports, and two files in each of the four folders.
	if !strings.Contains(out, "removed 10 files older than 7 days") {
		t.Errorf("stdout=%q, want 10 files", out)
	}
}

// A link with the name of the folder never makes clean remove its target.
func TestSoh838CleanDoesNotFollowALink(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("a link needs a right that the runner does not have")
	}
	env, state := newCleanWaitFixture(t)
	outside := t.TempDir()
	secret := soh838File(t, "keep me", outside, "secret")
	report := soh838File(t, "# Report\n", state, "reports", "old-20261101T100000.md")
	soh838Age(t, report, secret)
	if err := os.Symlink(outside, filepath.Join(state, "reports", "old-20261101T100000.evidence")); err != nil {
		t.Fatal(err)
	}
	if code, out, stderr := runCommandOutput(t, []string{"clean"}, env); code != 0 || !soh838Gone(t, report) {
		t.Fatalf("clean exit=%d stdout=%q stderr=%q", code, out, stderr)
	}
	if soh838Gone(t, secret) {
		t.Fatal("clean followed the link")
	}
}
