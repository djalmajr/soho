package cli

// SOH-547: the duplicate re-dispatch sends nothing, so it never reports
// wait_status=submitted — it reports wait_status=duplicate with the
// nothing-was-sent stderr line. And when wait's own persisted observation
// already records the open task settled without a report (the stable-screen
// sidecars past settled_grace), the dispatch refuses before anything else
// happens, exit 2: only an explicit --resend starts that task again.

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/dispatch"
	"github.com/djalmajr/soho/internal/platform"
)

// seedWaitSettlement writes what wait records for a settled worker with no
// report: the stable-screen hash plus a grace clock settled_grace has long
// passed. It is the record wait itself consults when it reports
// settled-no-report; the duplicate guard consults the same record, reading
// only state wait already wrote.
func seedWaitSettlement(t *testing.T, f *dispatchArrivalFixture) {
	t.Helper()
	for name, value := range map[string]string{"screen": "1234567890\n", "since": "1\n"} {
		if err := os.WriteFile(filepath.Join(f.state, "ws", "wait", "worker."+name), []byte(value), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

// taskFileSnapshot is every task file the dispatch could write: the composed
// briefs, the reports, the pointer and the sidecars. The wait/ directory and
// the friction log are excluded (the seed and the friction log live there).
func taskFileSnapshot(t *testing.T, f *dispatchArrivalFixture) map[string]string {
	t.Helper()
	snap := map[string]string{}
	root := filepath.Join(f.state, "ws")
	err := filepath.Walk(root, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		rel, rerr := filepath.Rel(root, path)
		if rerr != nil {
			return rerr
		}
		if info.IsDir() {
			if rel == "wait" || rel == "states" {
				return filepath.SkipDir
			}
			return nil
		}
		if strings.HasSuffix(rel, ".log") {
			return nil
		}
		data, rerr := os.ReadFile(path)
		if rerr != nil {
			return rerr
		}
		snap[rel] = string(data)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return snap
}

func equalSnapshots(a, b map[string]string) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if b[k] != v {
			return false
		}
	}
	return true
}

func TestDispatchDuplicateReportsDuplicateNotSubmitted(t *testing.T) {
	f := newDispatchArrivalFixture(t, "idle", 1, 2, "", "0")
	original, firstReport := firstDispatch(t, f)
	sidecarPath := dispatch.DispatchSidecar(original)
	sidecarBefore, err := os.ReadFile(sidecarPath)
	if err != nil {
		t.Fatal(err)
	}
	before := taskFileSnapshot(t, f)
	code, out, errText := f.run(t, "worker", f.brief, "--no-wait")
	if code != 0 || dispatchOutputStatus(t, out) != "duplicate" {
		t.Fatalf("code=%d out=%s stderr=%s, want exit 0 with wait_status=duplicate", code, out, errText)
	}
	if dup, _ := dispatchOutputField(t, out, "duplicate_of"); dup != original {
		t.Fatalf("duplicate_of=%q, want %q: %s", dup, original, out)
	}
	if report, _ := dispatchOutputField(t, out, "report"); report != firstReport {
		t.Fatalf("report=%q, want the open task's %q: %s", report, firstReport, out)
	}
	want := "soho: dispatch: 'worker' already has this brief open; nothing was sent (use --resend to send it again)"
	if strings.Count(errText, want+"\n") != 1 {
		t.Fatalf("stderr=%q, want exactly the nothing-was-sent line %q", errText, want)
	}
	if got := countDispatchCalls(mustCalls(t, f), "prompt"); got != 1 {
		t.Fatalf("agent prompt calls=%d, want 1 (the duplicate sends nothing): %v", got, mustCalls(t, f))
	}
	if after := taskFileSnapshot(t, f); !equalSnapshots(before, after) {
		t.Fatalf("the duplicate changed task files: before=%d after=%d files", len(before), len(after))
	}
	sidecarAfter, err := os.ReadFile(sidecarPath)
	if err != nil || !bytes.Equal(sidecarBefore, sidecarAfter) {
		t.Fatalf("the duplicate changed the task sidecar (err=%v)", err)
	}
}

func TestDispatchSettledTaskRefusesDuplicate(t *testing.T) {
	t.Run("no-wait: exit 2, exact line, nothing sent or written", func(t *testing.T) {
		f := newDispatchArrivalFixture(t, "idle", 1, 2, "", "0")
		original, _ := firstDispatch(t, f)
		before := taskFileSnapshot(t, f)
		seedWaitSettlement(t, f)
		code, out, errText := f.run(t, "worker", f.brief, "--no-wait")
		want := "soho: dispatch: the open task of 'worker' settled without a report; nothing was sent; run: soho dispatch worker <brief> --resend\n"
		if code != 2 || errText != want {
			t.Fatalf("code=%d stderr=%q, want exit 2 and exactly %q (nothing sent)", code, errText, want)
		}
		if out != "" {
			t.Fatalf("stdout=%q, want the refusal to print no dispatch JSON", out)
		}
		if strings.Contains(errText, "already has this brief") {
			t.Fatalf("the settled task must refuse, not take the duplicate path: %s", errText)
		}
		if got := countDispatchCalls(mustCalls(t, f), "prompt"); got != 1 {
			t.Fatalf("agent prompt calls=%d, want 1: %v", got, mustCalls(t, f))
		}
		if after := taskFileSnapshot(t, f); !equalSnapshots(before, after) {
			t.Fatalf("the refusal wrote task files: before=%d after=%d files (original composed %s)", len(before), len(after), original)
		}
		if _, err := os.Stat(filepath.Join(f.state, "ws", "friction.log")); err != nil {
			t.Fatalf("the refusal must record its friction: %v", err)
		}
	})
	t.Run("default-wait: refused before the wait starts", func(t *testing.T) {
		f := newDispatchArrivalFixture(t, "idle", 1, 2, "", "0")
		firstDispatch(t, f)
		seedWaitSettlement(t, f)
		waitCalls := 0
		saved := dispatchWaitFor
		t.Cleanup(func() { dispatchWaitFor = saved })
		dispatchWaitFor = func([]string, string, *core.Config, platform.Env, float64, bool, string) int {
			waitCalls++
			return 0
		}
		code, out, errText := f.run(t, "worker", f.brief, "--timeout", "15000")
		if code != 2 || waitCalls != 0 {
			t.Fatalf("code=%d waitCalls=%d out=%q stderr=%q, want exit 2 with no wait", code, waitCalls, out, errText)
		}
		if got := countDispatchCalls(mustCalls(t, f), "prompt"); got != 1 {
			t.Fatalf("agent prompt calls=%d, want 1: %v", got, mustCalls(t, f))
		}
	})
}

func TestDispatchSettledTaskResendStillSends(t *testing.T) {
	f := newDispatchArrivalFixture(t, "idle", 1, 2, "", "0")
	firstDispatch(t, f)
	seedWaitSettlement(t, f)
	code, out, errText := f.run(t, "worker", f.brief, "--resend", "--no-wait")
	if code != 0 || dispatchOutputStatus(t, out) != "submitted" {
		t.Fatalf("code=%d out=%q stderr=%q, want --resend to send as before", code, out, errText)
	}
	if strings.Contains(errText, "settled without a report") || strings.Contains(errText, "already has this brief") {
		t.Fatalf("--resend must not report the refusal or a duplicate: %s", errText)
	}
	var fields map[string]any
	if err := json.Unmarshal([]byte(strings.TrimSpace(out)), &fields); err != nil {
		t.Fatalf("dispatch JSON %q: %v", out, err)
	}
	if _, present := fields["duplicate_of"]; present {
		t.Fatalf("--resend output carries duplicate_of: %s", out)
	}
	if got := countDispatchCalls(mustCalls(t, f), "prompt"); got != 2 {
		t.Fatalf("agent prompt calls=%d, want 2 (the resend sends): %v", got, mustCalls(t, f))
	}
}

// TestEmitDuplicateDispatchResultWithoutWaitStatusSaysDuplicate pins the
// awaited duplicate's fallback: when the wait produced no status line, the
// duplicate must never claim a submission it did not make.
func TestEmitDuplicateDispatchResultWithoutWaitStatusSaysDuplicate(t *testing.T) {
	dup := &dispatchDuplicate{
		composed:    filepath.Join(t.TempDir(), "worker-1.md"),
		report:      filepath.Join(t.TempDir(), "worker-1.md"),
		duplicateOf: filepath.Join(t.TempDir(), "worker-1.md"),
		taskReport:  filepath.Join(t.TempDir(), "task.md"),
	}
	old := platform.Stdout
	var buf bytes.Buffer
	platform.Stdout = &buf
	t.Cleanup(func() { platform.Stdout = old })
	code := emitDuplicateDispatchResult("worker", "implementer", "codex", dup, nil, 0, t.TempDir())
	if code != 0 {
		t.Fatalf("code=%d out=%q, want the duplicate exit 0", code, buf.String())
	}
	if status := dispatchOutputStatus(t, buf.String()); status != "duplicate" {
		t.Fatalf("wait_status=%q, want duplicate: %q", status, buf.String())
	}
}
