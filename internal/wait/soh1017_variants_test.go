package wait

// SOH-1017 class variants: the present report a settle read comes from
// the protected mirror (F1.1) or the renamed form (F1.2), and a wait
// ending with 16 still marked the report as read (F1.5).

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/platform"
)

func TestReadReportMirrorPresentReportIsRead(t *testing.T) {
	// The state dir's last element is the workspace id the mirror
	// check matches against (settledWorkspaceID).
	sd := filepath.Join(t.TempDir(), "sW")
	if err := os.MkdirAll(filepath.Join(sd, "wait"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(sd, "reports"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sd, "agents.tsv"), []byte("worker\tp0a\tclaude\timplementer\t\t\t\t\t\t\t\t\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	// Scratch report gone; the protected mirror under sd/reports stands.
	root := filepath.Join(t.TempDir(), "soho", "sW")
	scratch := filepath.Join(root, "reports", "worker-20261230T062915.md")
	if err := os.MkdirAll(filepath.Dir(scratch), 0o700); err != nil {
		t.Fatal(err)
	}
	mirror := filepath.Join(sd, "reports", "worker-20261230T062915.md")
	if err := os.WriteFile(mirror, []byte(readReportPortuguese), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sd, "last-report-worker"), []byte(scratch+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	id, ok := ReportIdentity(sd, "worker", mirror)
	if !ok {
		t.Fatal("ReportIdentity failed for mirror")
	}
	writeWaitFile(sd, "worker", reportReadMarker, mirror+"\t"+id+"\n")
	ctx := &core.Config{Entries: map[string]core.ConfigEntry{}}
	env := platform.Env{"SOHO_TRANSPORT": "hc", "HERDR_WORKSPACE_ID": "sW"}
	report, read, complete := alreadyCompleteReportRead(sd, "worker", ctx, func() platform.Env { return env })
	if !complete || !read || report != mirror {
		t.Fatalf("mirror present report = %q read=%v complete=%v, want the mirror, read and complete", report, read, complete)
	}
}

func TestReadReportRenamedPresentReportIsRead(t *testing.T) {
	sd := t.TempDir()
	if err := os.MkdirAll(filepath.Join(sd, "wait"), 0o700); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(sd, "reports")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sd, "agents.tsv"), []byte("worker\tp0a\tclaude\timplementer\t\t\t\t\t\t\t\t\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	pointer := filepath.Join(dir, "worker-20261230T062900.md")
	renamed := filepath.Join(dir, "worker-20261230T062915.md")
	if err := os.WriteFile(renamed, []byte(readReportPortuguese), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sd, "last-report-worker"), []byte(pointer+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	// The pointer is older than the renamed candidate, the dispatch
	// order resolveRenamedReport requires.
	old := time.Now().Add(-time.Hour)
	if err := os.Chtimes(filepath.Join(sd, "last-report-worker"), old, old); err != nil {
		t.Fatal(err)
	}
	id, ok := ReportIdentity(sd, "worker", renamed)
	if !ok {
		t.Fatal("ReportIdentity failed for renamed report")
	}
	writeWaitFile(sd, "worker", reportReadMarker, renamed+"\t"+id+"\n")
	ctx := &core.Config{Entries: map[string]core.ConfigEntry{}}
	env := platform.Env{"SOHO_TRANSPORT": "hc"}
	report, read, complete := alreadyCompleteReportRead(sd, "worker", ctx, func() platform.Env { return env })
	if !complete || !read || report != renamed {
		t.Fatalf("renamed present report = %q read=%v complete=%v, want the renamed file, read and complete", report, read, complete)
	}
}

func TestReadReportHardVerifyExitStillMarksRead(t *testing.T) {
	o := newObserveFixture(t)
	if err := os.WriteFile(o.report, []byte(readReportPortuguese), 0o600); err != nil {
		t.Fatal(err)
	}
	brief := filepath.Join(filepath.Dir(o.sidecar), o.stem+".md")
	text, err := os.ReadFile(brief)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(brief, []byte(string(text)+"Hard verify: false → ok\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	code, msg, _, _ := o.cmd(t, "worker", "--timeout", "5000")
	if code != HardVerifyExit {
		t.Fatalf("code=%d msg=%q, want HardVerifyExit %d", code, msg, HardVerifyExit)
	}
	if _, err := os.Stat(filepath.Join(o.sd, "wait", "worker."+reportReadMarker)); err != nil {
		t.Fatalf("exit 16 settle wrote no read mark: %v", err)
	}
	if !strings.Contains(readFileString(t, filepath.Join(o.sd, "wait", "worker."+reportReadMarker)), o.report+"\t") {
		t.Fatal("mark does not name the settled report")
	}
}

func readFileString(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}
