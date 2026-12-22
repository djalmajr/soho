package wait

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/testutil"
)

func missingRosterWaitFixture(t *testing.T, body string) (*queuedProbeFixture, string) {
	t.Helper()
	f := newQueuedProbeFixture(t, "working", "5", "", nil)
	f.env["SOHO_DIR"] = filepath.Dir(f.sd)
	f.env["HERDR_WORKSPACE_ID"] = filepath.Base(f.sd)
	f.ctx.Entries["report_working_max"] = core.ConfigEntry{Value: "0"}
	report := filepath.Join(f.sd, "reports", "worker.md")
	if err := os.MkdirAll(filepath.Dir(report), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(report, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(core.LastReportPath(f.sd, "worker"), []byte(report+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	pointer, err := json.Marshal(map[string]any{
		"version": 1, "task_report": report, "current": report, "history": []string{}, "role": "implementer",
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.sd, "task-report-worker.json"), pointer, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.sd, "agents.tsv"), []byte("# name\tpane\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return f, report
}

func runMissingRosterWait(t *testing.T, f *queuedProbeFixture) (int, string, string) {
	t.Helper()
	oldOut, oldErr := platform.Stdout, platform.Stderr
	var out, errOut bytes.Buffer
	platform.Stdout, platform.Stderr = &out, &errOut
	code := 0
	func() {
		defer func() {
			if value := recover(); value != nil {
				exitErr, ok := value.(*platform.ExitError)
				if !ok {
					panic(value)
				}
				code = exitErr.Code
				if exitErr.Msg != "" {
					_, _ = fmt.Fprintf(platform.Stderr, "soho: %s\n", exitErr.Msg)
				}
			}
		}()
		code = CmdWait([]string{"worker", "--timeout", "100"}, f.ctx, f.env, "")
	}()
	platform.Stdout, platform.Stderr = oldOut, oldErr
	return code, out.String(), errOut.String()
}

func TestWaitMissingRosterSettlesCompleteTaskPointerReport(t *testing.T) {
	f, report := missingRosterWaitFixture(t, completeImplementerReport)
	code, out, errOut := runMissingRosterWait(t, f)
	quoted, err := json.Marshal(report)
	if err != nil {
		t.Fatal(err)
	}
	if code != 0 || !strings.Contains(out, `"status":"done"`) || !strings.Contains(out, `"report":`+string(quoted)) {
		t.Fatalf("wait exit=%d stdout=%q stderr=%q; want the complete task report settled without a roster row", code, out, errOut)
	}
}

func TestWaitMissingRosterStillRefusesIncompleteTaskPointerReport(t *testing.T) {
	f, _ := missingRosterWaitFixture(t, "work in progress\n")
	code, out, errOut := runMissingRosterWait(t, f)
	if code != 3 || !strings.Contains(errOut, "is not in the roster") || strings.Contains(out, `"status":"done"`) {
		t.Fatalf("wait exit=%d stdout=%q stderr=%q; an incomplete report must keep the roster refusal", code, out, errOut)
	}
}

func TestWaitMissingRosterRefusesAnotherWorkersFlatReport(t *testing.T) {
	f, _ := missingRosterWaitFixture(t, completeImplementerReport)
	other := filepath.Join(f.sd, "reports", "other.md")
	if err := os.WriteFile(other, []byte(completeImplementerReport), 0o600); err != nil {
		t.Fatal(err)
	}
	pointer, err := json.Marshal(map[string]any{
		"version": 1, "task_report": other, "current": other, "history": []string{}, "role": "implementer",
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.sd, "task-report-worker.json"), pointer, 0o600); err != nil {
		t.Fatal(err)
	}
	code, out, errOut := runMissingRosterWait(t, f)
	if code != 3 || strings.Contains(out, `"status":"done"`) || !strings.Contains(errOut, "is not in the roster") {
		t.Fatalf("wait exit=%d stdout=%q stderr=%q; another worker's report must not settle this worker", code, out, errOut)
	}
}

func TestWaitUnreadableRosterStillRefuses(t *testing.T) {
	f, _ := missingRosterWaitFixture(t, completeImplementerReport)
	path := filepath.Join(f.sd, "agents.tsv")
	row := "worker\tp-worker\tclaude\timplementer"
	if err := os.WriteFile(path, []byte("# name\tpane\n"+row+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	deny := testutil.DenyFileReads(t, path)
	code, out, errOut := runMissingRosterWait(t, f)
	deny()
	if code != 4 || strings.Contains(out, `"status":"done"`) || !strings.Contains(errOut, "roster is unreadable") {
		t.Fatalf("wait exit=%d stdout=%q stderr=%q; an unreadable roster must refuse instead of settling", code, out, errOut)
	}
}
