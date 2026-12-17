package cli

// SOH-547: the duplicate re-dispatch sends nothing, so it never reports
// wait_status=submitted — it reports wait_status=duplicate with the
// nothing-was-sent stderr line. And when wait recorded the open task
// settling without a report (the settled-at marker waitFor writes when it
// reports settled-no-report) and a fresh status read at dispatch time still
// shows the worker not working, the dispatch refuses before anything else
// happens, exit 2: only an explicit --resend starts that task again. The age
// of the stable-screen sidecars never decides: every working poll rewrites
// them, so a duplicate of a still-working worker is never refused.

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/dispatch"
	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/testutil/fakecli"
	waitpkg "github.com/djalmajr/soho/internal/wait"
)

// seedWaitSettlement writes what wait leaves behind for a settled worker with
// no report: the settled-at marker (settlement time and the screen hash the
// settlement was observed with) beside the stable-screen pair the settling
// probe wrote. The duplicate guard consults the marker and a fresh status
// read, never the pair's age.
func seedWaitSettlement(t *testing.T, f *dispatchArrivalFixture) {
	t.Helper()
	for name, value := range map[string]string{"screen": "1234567890\n", "since": "1\n", "settled-at": "1700000120 1234567890\n"} {
		if err := os.WriteFile(filepath.Join(f.state, "ws", "wait", "worker."+name), []byte(value), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

func settledAtSidecarPath(f *dispatchArrivalFixture) string {
	return filepath.Join(f.state, "ws", "wait", "worker.settled-at")
}

// taskFileSnapshot is every task file the dispatch could write: the composed
// briefs, the reports, the pointer and the sidecars. The wait/ directory and
// the friction log are excluded (the seed and the friction log live there),
// and so is refused/, where a refused dispatch records its refusal for wait
// (SOH-703): that record is not a task file.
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
			if rel == "wait" || rel == "states" || rel == "refused" {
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
		if _, err := os.Stat(filepath.Join(f.state, "ws", "refused", "worker.json")); err != nil {
			t.Fatalf("the refusal must leave its record for wait (SOH-703): %v", err)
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
	t.Run("blocked: falls to the duplicate path and the --resend hint works", func(t *testing.T) {
		// SOH-554 (E4): the fresh read at the duplicate check (agent get
		// call 1 of this dispatch) says blocked. A blocked worker is not in
		// the settled set, so the dispatch takes the duplicate path — exit
		// 0, wait_status=duplicate, the --resend hint — instead of the
		// settled-task refusal whose --resend then exited 10. Running the
		// hinted --resend reaches the ordinary dispatch and is accepted.
		f := newDispatchArrivalFixture(t, "idle", 1, 2, "", "0",
			fakecli.Rule{Argv: []string{"agent", "get", "worker"}, Call: 1, Stdout: `{"result":{"agent":{"agent_status":"blocked","state_change_seq":2}}}`})
		firstDispatch(t, f)
		seedWaitSettlement(t, f)
		code, out, errText := f.run(t, "worker", f.brief, "--no-wait")
		if code != 0 || dispatchOutputStatus(t, out) != "duplicate" {
			t.Fatalf("code=%d out=%s stderr=%s, want exit 0 with wait_status=duplicate for a blocked worker", code, out, errText)
		}
		if strings.Contains(errText, "settled without a report") {
			t.Fatalf("a blocked worker took the settled-task refusal: %s", errText)
		}
		want := "soho: dispatch: 'worker' already has this brief open; nothing was sent (use --resend to send it again)"
		if strings.Count(errText, want+"\n") != 1 {
			t.Fatalf("stderr=%q, want exactly the duplicate line %q", errText, want)
		}
		if got := countDispatchCalls(mustCalls(t, f), "prompt"); got != 1 {
			t.Fatalf("agent prompt calls=%d, want 1 (the duplicate sends nothing): %v", got, mustCalls(t, f))
		}
		// The printed hint, run: --resend is accepted by the ordinary
		// dispatch (the fixture's later reads are idle), never the settled
		// refusal or its exit 10.
		code, out, errText = f.run(t, "worker", f.brief, "--resend", "--no-wait")
		if code != 0 || dispatchOutputStatus(t, out) != "submitted" {
			t.Fatalf("the hinted --resend: code=%d out=%q stderr=%q, want exit 0 submitted", code, out, errText)
		}
		if got := countDispatchCalls(mustCalls(t, f), "prompt"); got != 2 {
			t.Fatalf("agent prompt calls=%d, want 2 (the resend sends): %v", got, mustCalls(t, f))
		}
	})
	t.Run("done: control, the settled-task refusal stands", func(t *testing.T) {
		// SOH-554 (E5): a done worker keeps today's behavior — the fresh
		// read says done, the settled set still holds it, and the dispatch
		// refuses with exit 2 and the --resend hint, sending nothing.
		f := newDispatchArrivalFixture(t, "idle", 1, 2, "", "0",
			fakecli.Rule{Argv: []string{"agent", "get", "worker"}, Call: 1, Stdout: `{"result":{"agent":{"agent_status":"done","state_change_seq":2}}}`})
		firstDispatch(t, f)
		seedWaitSettlement(t, f)
		code, out, errText := f.run(t, "worker", f.brief, "--no-wait")
		want := "soho: dispatch: the open task of 'worker' settled without a report; nothing was sent; run: soho dispatch worker <brief> --resend\n"
		if code != 2 || errText != want {
			t.Fatalf("code=%d stderr=%q, want exit 2 and exactly %q (nothing sent)", code, errText, want)
		}
		if out != "" {
			t.Fatalf("stdout=%q, want the refusal to print no dispatch JSON", out)
		}
	})
}

// SOH-547 F1 (the reviewer's scenario): one real wait whose last poll saw
// the worker working leaves the screen/since pair behind and ages past
// settled_grace while the worker keeps working. The duplicate re-dispatch of
// that worker is the ordinary duplicate — exit 0, wait_status=duplicate,
// nothing sent — never the settled-task refusal, because no wait ever
// recorded a settlement and the worker is working.
func TestDispatchDuplicateOfAWorkingWorkerIsNotRefused(t *testing.T) {
	f := newDispatchArrivalFixture(t, "working", 1, 2, "", "0")
	firstDispatch(t, f)
	sd := filepath.Join(f.state, "ws")
	base := time.Unix(1700000000, 0)
	began := time.Now()
	oldNow := platform.Now
	platform.Now = func() time.Time { return base.Add(time.Since(began)) }
	t.Cleanup(func() { platform.Now = oldNow })

	// One real wait against the fixture: the fake herdr reports the worker
	// working, so the probe writes the screen/since pair and the wait times
	// out with the worker still working. No settled-at marker is written.
	var waitOut, waitErr bytes.Buffer
	oldOut, oldErr := platform.Stdout, platform.Stderr
	platform.Stdout, platform.Stderr = &waitOut, &waitErr
	waitCode := waitpkg.WaitFor([]string{"worker"}, sd, f.config, f.env, 300, false, f.root)
	platform.Stdout, platform.Stderr = oldOut, oldErr
	if waitCode != 9 {
		t.Fatalf("wait code=%d out=%q, want the working timeout 9", waitCode, waitOut.String())
	}
	if _, err := os.Stat(filepath.Join(sd, "wait", "worker.since")); err != nil {
		t.Fatalf("the working poll did not write the since sidecar: %v", err)
	}
	if _, err := os.Stat(settledAtSidecarPath(f)); !os.IsNotExist(err) {
		t.Fatalf("a working poll recorded a settled-at marker (err=%v)", err)
	}

	// 100 s pass with no further poll (settled_grace default 45); the worker
	// is still working.
	platform.Now = func() time.Time { return base.Add(100 * time.Second) }
	code, out, errText := f.run(t, "worker", f.brief, "--no-wait")
	if code != 0 || dispatchOutputStatus(t, out) != "duplicate" {
		t.Fatalf("code=%d out=%s stderr=%s, want exit 0 with wait_status=duplicate", code, out, errText)
	}
	if strings.Contains(errText, "settled without a report") {
		t.Fatalf("a working worker was refused as settled without a report: %s", errText)
	}
	want := "soho: dispatch: 'worker' already has this brief open; nothing was sent (use --resend to send it again)"
	if strings.Count(errText, want+"\n") != 1 {
		t.Fatalf("stderr=%q, want exactly the nothing-was-sent line %q", errText, want)
	}
	if got := countDispatchCalls(mustCalls(t, f), "prompt"); got != 1 {
		t.Fatalf("agent prompt calls=%d, want 1 (the duplicate sends nothing): %v", got, mustCalls(t, f))
	}
}

// SOH-547 F1: even with the settled-at marker on disk, the refusal needs a
// fresh status read that is not working. Here the duplicate path's fresh
// agent get (call 1: the duplicate check runs before the pre-send read, and
// the arrival check is off) reports the worker working, so the re-dispatch
// takes the ordinary duplicate path.
func TestDispatchSettledTaskMarkerWithWorkingFreshReadIsDuplicate(t *testing.T) {
	f := newDispatchArrivalFixture(t, "idle", 1, 2, "", "0",
		fakecli.Rule{Argv: []string{"agent", "get", "worker"}, Call: 1, Stdout: `{"result":{"agent":{"agent_status":"working","state_change_seq":2}}}`})
	firstDispatch(t, f)
	before := taskFileSnapshot(t, f)
	seedWaitSettlement(t, f)
	code, out, errText := f.run(t, "worker", f.brief, "--no-wait")
	if code != 0 || dispatchOutputStatus(t, out) != "duplicate" {
		t.Fatalf("code=%d out=%s stderr=%s, want exit 0 with wait_status=duplicate (the fresh read says working)", code, out, errText)
	}
	if strings.Contains(errText, "settled without a report") {
		t.Fatalf("a working worker was refused as settled without a report: %s", errText)
	}
	if got := countDispatchCalls(mustCalls(t, f), "prompt"); got != 1 {
		t.Fatalf("agent prompt calls=%d, want 1 (the duplicate sends nothing): %v", got, mustCalls(t, f))
	}
	if after := taskFileSnapshot(t, f); !equalSnapshots(before, after) {
		t.Fatalf("the duplicate changed task files: before=%d after=%d files", len(before), len(after))
	}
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
	// The sending dispatch clears wait's record: a later duplicate of the
	// fresh send is decided by the new task, not by the old settlement.
	if _, err := os.Stat(settledAtSidecarPath(f)); !os.IsNotExist(err) {
		t.Fatalf("--resend left the settled-at marker behind (err=%v)", err)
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
	code := emitDuplicateDispatchResult("worker", "implementer", "codex", dup, nil, 0, t.TempDir(), dispatchWriter{})
	if code != 0 {
		t.Fatalf("code=%d out=%q, want the duplicate exit 0", code, buf.String())
	}
	if status := dispatchOutputStatus(t, buf.String()); status != "duplicate" {
		t.Fatalf("wait_status=%q, want duplicate: %q", status, buf.String())
	}
}
