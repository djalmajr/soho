package cli

// SOH-847: a second `dispatch --queue` to a busy worker while its earlier
// queued prompt is still pending is refused (exit 10, the D25 busy family)
// before any write or send: the pending queued marker, task-<agent> and the
// send log stay untouched, and the refusal names the pending brief and says
// to wait for the worker (`soho wait <agent>`) before queueing the next
// brief. The guard's pending decision is wait's own
// (waitpkg.QueuedMarkerPending): every marker shape wait keeps pending
// refuses — empty, whitespace-only, CRLF-only, overflowing epoch,
// multiline, non-numeric epoch, one field, the current three-field record
// and the legacy two-field record (whose brief comes from wait's
// last-report fallback), with the recorded path quoted byte for byte. Only
// a marker wait itself treats as not pending (its seq changed) and an
// unreadable marker warn once and proceed; an idle worker is not busy; a pi
// on its compaction border is busy like a working state; an amendment is
// not a queue. Every case runs the production dispatch command against the
// fake hc / fake herdr fixtures — no real worker, no copied guard logic.

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/taskreport"
	"github.com/djalmajr/soho/internal/testutil/fakecli"
	waitpkg "github.com/djalmajr/soho/internal/wait"
)

// hcQueueBusySends answers one guarded send with the busy refusal and the
// unguarded (queued) send with an accepted turn that did not start: the
// rule pair of TestDispatchHcBusyQueuedReceipts' pi/claude --queue cases.
var hcQueueBusySends = []fakecli.Rule{
	{Argv: []string{"send", "--if", "idle", "--json", "--", "worker"}, ArgvPrefix: true, Code: 10, Stderr: `{"error":{"kind":"status_mismatch","message":"busy"}}`},
	{Argv: []string{"send", "--json", "--", "worker"}, ArgvPrefix: true, Stdout: `{"turn":7,"started":false}`},
}

// newQueuePendingHcFixture is the busy hc fixture of
// TestDispatchHcBusyQueuedReceipts for the queue-pending guard: the caller
// get and session ls, the case's rules (the worker state reads and the send
// rules), the arrival screen read and the guard capability probes. The fake
// herdr is not installed: under transport=hc every call must go through hc.
func newQueuePendingHcFixture(t *testing.T, kind string, rules ...fakecli.Rule) *dispatchHcFixture {
	t.Helper()
	f := newDispatchHcFixture(t, nil)
	f.setKind(t, kind)
	old := filepath.Join(f.sd, "reports", "previous.md")
	pointer := []byte(fmt.Sprintf(`{"version":1,"task_report":%q,"current":%q,"history":[],"role":"implementer","pane":"t7"}`, old, old) + "\n")
	if err := os.WriteFile(taskreport.TaskReportPointerPath(f.sd, "worker"), pointer, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.sd, "last-report-worker"), []byte(old+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	all := []fakecli.Rule{
		{Argv: []string{"get", "t1", "--json"}, ArgvPrefix: true, Stdout: hcDispatchCaller},
		{Argv: []string{"ls", "--label", "soho.session=sX", "--json"}, ArgvPrefix: true, Stdout: hcDispatchSessionLS},
	}
	all = append(all, rules...)
	all = append(all, fakecli.Rule{Argv: []string{"read", "worker", "--lines", "0", "--json"}, Stdout: `{"text":"unrelated"}`})
	all = append(all, guardProbeRules()...)
	f.bin = t.TempDir()
	f.env["PATH"], f.env["SOHO_FAKECLI_CONFIG"] = f.bin, f.bin
	if _, err := fakecli.Install(t, f.bin, "hc", all); err != nil {
		t.Fatal(err)
	}
	return f
}

// hcWorkerGetRule is the worker state read answering the given turn and
// state word for every call.
func hcWorkerGetRule(turn int, state string) fakecli.Rule {
	return fakecli.Rule{Argv: []string{"get", "worker", "--json"}, ArgvPrefix: true, Stdout: hcWorkerGet(turn, state)}
}

func queuePendingMarker(f *dispatchHcFixture) string {
	return filepath.Join(f.sd, "wait", "worker.queued")
}

func queuePendingTaskFile(f *dispatchHcFixture) string {
	return filepath.Join(f.sd, "task-worker")
}

// secondBrief is the second half of a split slice: a different brief, so the
// one-send-once duplicate guard does not fire before the queue-pending guard.
func secondBrief(t *testing.T, root string) string {
	t.Helper()
	path := filepath.Join(root, "second-half.md")
	if err := os.WriteFile(path, []byte("# Goal\n\nSecond half of the split slice.\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// pendingBriefFromMarker names the brief the pending marker holds (its third
// field, the composed brief path): the name the refusal must quote.
func pendingBriefFromMarker(t *testing.T, marker []byte) string {
	t.Helper()
	parts := strings.Fields(string(marker))
	if len(parts) < 3 {
		t.Fatalf("marker %q carries no pending brief field", marker)
	}
	return strings.Join(parts[2:], " ")
}

// assertTreeUnchangedExceptFriction proves the refusal wrote and deleted
// nothing in the state dir: every file keeps its bytes and no new file
// appears, friction.log (the refusal's own friction line) excepted.
func assertTreeUnchangedExceptFriction(t *testing.T, before map[string]string, root string) {
	t.Helper()
	after := snapshotTree(t, root)
	for rel, sum := range before {
		if after[rel] != sum {
			t.Fatalf("the refusal changed the state file %s", rel)
		}
	}
	for rel := range after {
		if _, ok := before[rel]; ok || rel == "friction.log" {
			continue
		}
		t.Fatalf("the refusal wrote a new state file %s", rel)
	}
}

// E1/F1.1/F1.2: the first --queue records a pending queued task on the busy
// hc worker; the second --queue refuses with exit 10, names the pending
// brief and `soho wait`, sends nothing, and leaves the marker, the task file
// and the whole state dir byte-identical.
func TestDispatchQueuePendingRefusesSecondQueue(t *testing.T) {
	for _, kind := range []string{"pi", "claude"} {
		t.Run(kind, func(t *testing.T) {
			f := newQueuePendingHcFixture(t, kind,
				append([]fakecli.Rule{hcWorkerGetRule(7, "working")}, hcQueueBusySends...)...)
			marker, taskFile := queuePendingMarker(f), queuePendingTaskFile(f)

			code, out, stderr := f.run(t, "worker", f.brief, "--queue", "--no-wait")
			if code != 0 {
				t.Fatalf("first --queue: code=%d out=%s stderr=%s", code, out, stderr)
			}
			if status := dispatchOutputStatus(t, out); status != "queued" {
				t.Fatalf("wait_status=%s out=%s", status, out)
			}
			markerBefore, err := os.ReadFile(marker)
			if err != nil {
				t.Fatalf("the first --queue left no queued marker: %v", err)
			}
			taskBefore, err := os.ReadFile(taskFile)
			if err != nil {
				t.Fatalf("the first --queue left no task file: %v", err)
			}
			sendsBefore := len(hcSends(f.hcCalls(t)))
			if sendsBefore == 0 {
				t.Fatal("the first --queue sent nothing to the worker")
			}
			snapBefore := snapshotTree(t, f.sd)

			code, out, stderr = f.run(t, "worker", secondBrief(t, f.root), "--queue", "--no-wait")
			if code != 10 {
				t.Fatalf("the second --queue exited %d; want 10 (out=%s stderr=%s)", code, out, stderr)
			}
			if out != "" {
				t.Fatalf("stdout must be empty on the refusal, got %q", out)
			}
			if brief := pendingBriefFromMarker(t, markerBefore); !strings.Contains(stderr, brief) {
				t.Errorf("stderr=%q; want it to name the pending brief %s", stderr, brief)
			}
			if !strings.Contains(stderr, "soho wait worker") {
				t.Errorf("stderr=%q; want it to say to wait for the worker (soho wait worker) before queueing the next brief", stderr)
			}
			markerAfter, err := os.ReadFile(marker)
			if err != nil || !bytes.Equal(markerAfter, markerBefore) {
				t.Errorf("the refusal changed the queued marker: %q (was %q), err=%v", markerAfter, markerBefore, err)
			}
			taskAfter, err := os.ReadFile(taskFile)
			if err != nil || !bytes.Equal(taskAfter, taskBefore) {
				t.Errorf("the refusal changed the task file: %q (was %q), err=%v", taskAfter, taskBefore, err)
			}
			if sends := len(hcSends(f.hcCalls(t))); sends != sendsBefore {
				t.Errorf("the second dispatch made %d hc sends; want the %d of the first dispatch (nothing sent)", sends, sendsBefore)
			}
			assertTreeUnchangedExceptFriction(t, snapBefore, f.sd)
			f.assertHcNeverTouchedHerdr(t)
		})
	}
}

// E3/F1.3: the legacy (herdr) busy fixture refuses the second --queue before
// any typing: exactly one `agent prompt` (the first dispatch's), the pending
// marker and task file byte-identical, and no state write beyond friction.log.
func TestDispatchQueuePendingLegacyRefusesBeforeTyping(t *testing.T) {
	f := newBusyDispatchFixture(t)
	f.openPointer(t)
	f.env["SOHO_PROMPT_CHECK_SECONDS"] = "1"
	f.install(t, f.queuedRules())
	marker := filepath.Join(f.stateDir, "wait", "worker.queued")
	taskFile := filepath.Join(f.stateDir, "task-worker")

	code, out, stderr := f.run(t, "worker", f.brief, "--queue", "--no-wait")
	if code != 0 {
		t.Fatalf("first --queue: code=%d out=%s stderr=%s", code, out, stderr)
	}
	if status := dispatchOutputStatus(t, out); status != "queued" {
		t.Fatalf("wait_status=%s out=%s", status, out)
	}
	markerBefore, err := os.ReadFile(marker)
	if err != nil {
		t.Fatalf("the first --queue left no queued marker: %v", err)
	}
	taskBefore, err := os.ReadFile(taskFile)
	if err != nil {
		t.Fatalf("the first --queue left no task file: %v", err)
	}
	if n := countArgvPrefix(f.calls(t), []string{"agent", "prompt"}); n != 1 {
		t.Fatalf("the first --queue typed %d prompt(s); want 1", n)
	}
	snapBefore := snapshotTree(t, f.stateDir)

	code, out, stderr = f.run(t, "worker", secondBrief(t, f.root), "--queue", "--no-wait")
	if code != 10 {
		t.Fatalf("the second --queue exited %d; want 10 (out=%s stderr=%s)", code, out, stderr)
	}
	if out != "" {
		t.Fatalf("stdout must be empty on the refusal, got %q", out)
	}
	if brief := pendingBriefFromMarker(t, markerBefore); !strings.Contains(stderr, brief) {
		t.Errorf("stderr=%q; want it to name the pending brief %s", stderr, brief)
	}
	if !strings.Contains(stderr, "soho wait worker") {
		t.Errorf("stderr=%q; want it to say to wait for the worker (soho wait worker) before queueing the next brief", stderr)
	}
	if n := countArgvPrefix(f.calls(t), []string{"agent", "prompt"}); n != 1 {
		t.Fatalf("the refusal typed %d prompt(s) in total; want the first dispatch's 1 (nothing typed)", n)
	}
	markerAfter, err := os.ReadFile(marker)
	if err != nil || !bytes.Equal(markerAfter, markerBefore) {
		t.Errorf("the refusal changed the queued marker: %q (was %q), err=%v", markerAfter, markerBefore, err)
	}
	taskAfter, err := os.ReadFile(taskFile)
	if err != nil || !bytes.Equal(taskAfter, taskBefore) {
		t.Errorf("the refusal changed the task file: %q (was %q), err=%v", taskAfter, taskBefore, err)
	}
	assertTreeUnchangedExceptFriction(t, snapBefore, f.stateDir)
}

// E2/F1.4/F1.5: a stale marker never blocks. The worker consumed the queued
// prompt into a new turn (the marker's seq no longer matches the state
// read), or the worker went idle: the second --queue proceeds and takes the
// records as today. (The F1.2 three-field control of the guard is
// TestDispatchQueuePendingRefusesSecondQueue above.)
func TestDispatchQueuePendingStaleMarkerProceeds(t *testing.T) {
	t.Run("seq_changed", func(t *testing.T) {
		// The first dispatch's pre-send read (the first `get worker` call) answers
		// turn 8, so the marker records seq 8; the second dispatch's pre-send
		// read (the third call; fakecli counts Call numbers 1-based per
		// identical argv, and the dispatch also reads the worker state once
		// inside its guarded send) answers turn 9 — the prompt was consumed,
		// wait's staleness test says the marker is stale, the dispatch proceeds.
		f := newQueuePendingHcFixture(t, "pi",
			append([]fakecli.Rule{
				{Argv: []string{"get", "worker", "--json"}, ArgvPrefix: true, Call: 1, Stdout: hcWorkerGet(8, "working")},
				{Argv: []string{"get", "worker", "--json"}, ArgvPrefix: true, Call: 3, Stdout: hcWorkerGet(9, "working")},
				{Argv: []string{"get", "worker", "--json"}, ArgvPrefix: true, Call: 4, Stdout: hcWorkerGet(9, "working")},
				hcWorkerGetRule(7, "working"),
			}, hcQueueBusySends...)...)
		marker := queuePendingMarker(f)

		code, out, stderr := f.run(t, "worker", f.brief, "--queue", "--no-wait")
		if code != 0 {
			t.Fatalf("first --queue: code=%d out=%s stderr=%s", code, out, stderr)
		}
		if status := dispatchOutputStatus(t, out); status != "queued" {
			t.Fatalf("first --queue: wait_status=%s out=%s", status, out)
		}
		markerBefore, err := os.ReadFile(marker)
		if err != nil {
			t.Fatalf("the first --queue left no queued marker: %v", err)
		}
		if seq := strings.Fields(string(markerBefore))[1]; seq != "8" {
			t.Fatalf("marker seq=%s; want 8 (the first dispatch's pre-send turn)", seq)
		}

		code, out, stderr = f.run(t, "worker", secondBrief(t, f.root), "--queue", "--no-wait")
		if code != 0 {
			t.Fatalf("a stale marker must not block: code=%d out=%s stderr=%s", code, out, stderr)
		}
		if status := dispatchOutputStatus(t, out); status != "queued" {
			t.Fatalf("wait_status=%s out=%s (the stale-marker dispatch proceeds and queues as today)", status, out)
		}
		if strings.Contains(stderr, "already has a queued prompt pending") {
			t.Fatalf("the stale marker refused: %s", stderr)
		}
		// Round 2: the only marker wait itself treats as not pending is the
		// consumed one, and the guard warns once before proceeding with it.
		if n := strings.Count(stderr, "queued marker"); n != 1 {
			t.Errorf("stderr=%q; want exactly one warning naming the marker", stderr)
		}
		if !strings.Contains(stderr, "soho: warning:") || !strings.Contains(stderr, "no longer pending") {
			t.Errorf("stderr=%q; want one warning that the marker is no longer pending", stderr)
		}
		markerAfter, err := os.ReadFile(marker)
		if err != nil {
			t.Fatalf("the queued marker is gone: %v", err)
		}
		if bytes.Equal(markerAfter, markerBefore) || strings.Fields(string(markerAfter))[1] == "8" {
			t.Errorf("the second dispatch did not replace the stale marker as today: %q", markerAfter)
		}
	})

	t.Run("idle_worker", func(t *testing.T) {
		// The first dispatch queues on the working worker; the worker then
		// settles with the marker still on disk. The second --queue proceeds:
		// the dispatch records submitted and the stale marker is cleared as
		// today. fakecli counts Call numbers 1-based per identical argv, and
		// the two dispatches' sends carry different prompt texts: the worker
		// reads are run 1's pre-send and guarded-send reads (calls 1-2,
		// working), run 2's pre-send read (call 3, idle — the guard's own
		// staleness test sees a worker that is not working), and run 2's
		// settle and guarded-send reads (calls 4-5, done — the guarded send
		// over a done worker is the unguarded send hc documents). The
		// unguarded sends answer per call: the first dispatch's queue re-send
		// (call 1 of its argv) starts:false so the prompt queues, the second
		// dispatch's (call 0 of its different argv) starts:true so it submits.
		f := newQueuePendingHcFixture(t, "pi",
			fakecli.Rule{Argv: []string{"send", "--json", "--", "worker"}, ArgvPrefix: true, Call: 1, Stdout: `{"turn":7,"started":false}`},
			fakecli.Rule{Argv: []string{"send", "--json", "--", "worker"}, ArgvPrefix: true, Stdout: `{"turn":8,"started":true}`},
			fakecli.Rule{Argv: []string{"send", "--if", "idle", "--json", "--", "worker"}, ArgvPrefix: true, Code: 10, Stderr: `{"error":{"kind":"status_mismatch","message":"busy"}}`},
			fakecli.Rule{Argv: []string{"get", "worker", "--json"}, ArgvPrefix: true, Call: 3, Stdout: hcWorkerGet(7, "idle")},
			fakecli.Rule{Argv: []string{"get", "worker", "--json"}, ArgvPrefix: true, Call: 4, Stdout: hcWorkerGet(7, "done")},
			fakecli.Rule{Argv: []string{"get", "worker", "--json"}, ArgvPrefix: true, Call: 5, Stdout: hcWorkerGet(7, "done")},
			hcWorkerGetRule(7, "working"))
		marker := queuePendingMarker(f)

		code, out, stderr := f.run(t, "worker", f.brief, "--queue", "--no-wait")
		if code != 0 {
			t.Fatalf("first --queue: code=%d out=%s stderr=%s", code, out, stderr)
		}
		if status := dispatchOutputStatus(t, out); status != "queued" {
			t.Fatalf("first --queue: wait_status=%s out=%s", status, out)
		}
		if _, err := os.Stat(marker); err != nil {
			t.Fatalf("the first --queue left no queued marker: %v", err)
		}

		code, out, stderr = f.run(t, "worker", secondBrief(t, f.root), "--queue", "--no-wait")
		if code != 0 {
			t.Fatalf("an idle worker with an old marker must not block: code=%d out=%s stderr=%s", code, out, stderr)
		}
		if strings.Contains(stderr, "already has a queued prompt pending") {
			t.Fatalf("the idle-worker dispatch refused: %s", stderr)
		}
		if status := dispatchOutputStatus(t, out); status != "submitted" {
			t.Errorf("the idle worker took the prompt: wait_status=%s out=%s", status, out)
		}
		if _, err := os.Stat(marker); !os.IsNotExist(err) {
			t.Errorf("the stale marker survived the dispatch (err=%v); want it cleared as today", err)
		}
	})
}

// F1.6: an amendment is not a queue — with a pending marker it keeps today's
// behavior (it is sent and records its own queued task) on both transports.
func TestDispatchQueuePendingAmendProceeds(t *testing.T) {
	amendBrief := func(t *testing.T, root string) string {
		t.Helper()
		path := filepath.Join(root, "amend.md")
		if err := os.WriteFile(path, []byte("# Amendment\n\nFix the report path.\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}

	t.Run("hc", func(t *testing.T) {
		f := newQueuePendingHcFixture(t, "pi",
			append([]fakecli.Rule{hcWorkerGetRule(7, "working")}, hcQueueBusySends...)...)
		marker := queuePendingMarker(f)

		code, out, stderr := f.run(t, "worker", f.brief, "--queue", "--no-wait")
		if code != 0 {
			t.Fatalf("first --queue: code=%d out=%s stderr=%s", code, out, stderr)
		}
		if status := dispatchOutputStatus(t, out); status != "queued" {
			t.Fatalf("first --queue: wait_status=%s out=%s", status, out)
		}
		markerBefore, err := os.ReadFile(marker)
		if err != nil {
			t.Fatalf("the first --queue left no queued marker: %v", err)
		}

		code, out, stderr = f.run(t, "worker", amendBrief(t, f.root), "--amend", "--no-wait")
		if code != 0 {
			t.Fatalf("an amendment with a pending marker must not be refused: code=%d out=%s stderr=%s", code, out, stderr)
		}
		if strings.Contains(stderr, "already has a queued prompt pending") {
			t.Fatalf("the amendment was refused as a queue: %s", stderr)
		}
		if status := dispatchOutputStatus(t, out); status != "queued" {
			t.Fatalf("wait_status=%s out=%s; want the amendment queued as today", status, out)
		}
		markerAfter, err := os.ReadFile(marker)
		if err != nil {
			t.Fatalf("the queued marker is gone: %v", err)
		}
		if bytes.Equal(markerAfter, markerBefore) {
			t.Errorf("the amendment did not replace the marker as today: %q", markerAfter)
		}
	})

	t.Run("hc_amend_with_queue_flags", func(t *testing.T) {
		// --amend --queue together is still an amendment: the guard's queue
		// exemption keeps it out of the refusal even with a pending marker.
		f := newQueuePendingHcFixture(t, "pi",
			append([]fakecli.Rule{hcWorkerGetRule(7, "working")}, hcQueueBusySends...)...)
		marker := queuePendingMarker(f)

		code, out, stderr := f.run(t, "worker", f.brief, "--queue", "--no-wait")
		if code != 0 {
			t.Fatalf("first --queue: code=%d out=%s stderr=%s", code, out, stderr)
		}
		if status := dispatchOutputStatus(t, out); status != "queued" {
			t.Fatalf("first --queue: wait_status=%s out=%s", status, out)
		}
		if _, err := os.Stat(marker); err != nil {
			t.Fatalf("the first --queue left no queued marker: %v", err)
		}

		code, out, stderr = f.run(t, "worker", amendBrief(t, f.root), "--amend", "--queue", "--no-wait")
		if code != 0 {
			t.Fatalf("--amend --queue with a pending marker must not be refused: code=%d out=%s stderr=%s", code, out, stderr)
		}
		if strings.Contains(stderr, "already has a queued prompt pending") {
			t.Fatalf("--amend --queue was refused as a queue: %s", stderr)
		}
		if status := dispatchOutputStatus(t, out); status != "queued" {
			t.Fatalf("wait_status=%s out=%s; want the amendment queued as today", status, out)
		}
	})

	t.Run("legacy", func(t *testing.T) {
		f := newBusyDispatchFixture(t)
		f.openPointer(t)
		if err := os.WriteFile(filepath.Join(f.stateDir, "last-report-worker"), []byte(f.openReport+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		f.install(t, f.queuedRules())
		// A pending marker in the shape writeQueuedMarker writes (epoch, seq,
		// composed brief path): the guard reads it, the amendment ignores it.
		marker := filepath.Join(f.stateDir, "wait", "worker.queued")
		if err := os.WriteFile(marker, []byte("1790640000 1 "+f.composedPath()+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}

		code, out, stderr := f.run(t, "worker", amendBrief(t, f.root), "--amend", "--no-wait")
		if code != 0 {
			t.Fatalf("an amendment with a pending marker must not be refused: code=%d out=%s stderr=%s", code, out, stderr)
		}
		if strings.Contains(stderr, "already has a queued prompt pending") {
			t.Fatalf("the amendment was refused as a queue: %s", stderr)
		}
		if status := dispatchOutputStatus(t, out); status != "queued" {
			t.Fatalf("wait_status=%s out=%s err=%q; want the amendment queued as today", status, out, stderr)
		}
		if _, err := os.Stat(marker); err != nil {
			t.Errorf("the amendment's queued marker is missing: %v", err)
		}
	})
}

// Risk marker [boundary]: an unreadable queued marker warns once and
// proceeds — the dispatch never refuses on a read failure. The marker
// shapes that used to warn as malformed here (empty, multiline,
// non-numeric epoch, one field) are records wait keeps pending on an
// unchanged seq: round 2 refuses them through wait's own decision
// (TestDispatchQueuePendingWaitPendingShapesRefuse and the E1
// differential TestDispatchQueuePendingDecisionMatchesWait).
func TestDispatchQueuePendingUnreadableMarkerProceeds(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows does not enforce the 0o000 mode bit the unreadable marker needs")
	}
	if os.Geteuid() == 0 {
		t.Skip("root reads a 0o000-mode marker anyway")
	}
	f := newQueuePendingHcFixture(t, "pi",
		append([]fakecli.Rule{hcWorkerGetRule(7, "working")}, hcQueueBusySends...)...)
	marker := queuePendingMarker(f)
	if err := os.WriteFile(marker, []byte("1790640000 7 /somewhere/worker-stamp.md\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(marker, 0o000); err != nil {
		t.Fatal(err)
	}
	if _, err := os.ReadFile(marker); err == nil {
		t.Skip("this environment reads a 0o000-mode marker anyway")
	}
	code, out, stderr := f.run(t, "worker", f.brief, "--queue", "--no-wait")
	if code != 0 {
		t.Fatalf("an unreadable marker must not refuse: code=%d out=%s stderr=%s", code, out, stderr)
	}
	if status := dispatchOutputStatus(t, out); status != "queued" {
		t.Fatalf("wait_status=%s out=%s; want the dispatch to proceed and queue as today", status, out)
	}
	if n := strings.Count(stderr, "queued marker"); n != 1 {
		t.Errorf("stderr=%q; want exactly one warning naming the marker", stderr)
	}
	if !strings.Contains(stderr, "soho: warning:") || !strings.Contains(stderr, "unreadable") {
		t.Errorf("stderr=%q; want one warning that the marker is unreadable", stderr)
	}
}

// E2 (round 2 F1, class wait-pending-marker-rejected): the shapes wait
// keeps pending — empty, whitespace-only, CRLF-only and an overflowing
// epoch — refuse the second --queue with exit 10 on a busy worker with an
// unchanged seq: the refusal names the brief wait resolves (the
// last-report fallback for the blank shapes, the recorded field for the
// overflowing epoch), sends nothing, and writes and deletes nothing.
func TestDispatchQueuePendingWaitPendingShapesRefuse(t *testing.T) {
	for _, shape := range []struct{ id, name, marker, wantPath string }{
		{"F1.1", "empty_marker", "", ""},
		{"F1.2", "whitespace_only_marker", " \t  \n", ""},
		{"F1.3", "crlf_only_marker", "\r\n", ""},
		{"F1.4", "overflowing_epoch_marker", "99999999999999999999999 7 /tmp/pending.md\n", "/tmp/pending.md"},
	} {
		t.Run(shape.name, func(t *testing.T) {
			f := newQueuePendingHcFixture(t, "pi",
				append([]fakecli.Rule{hcWorkerGetRule(7, "working")}, hcQueueBusySends...)...)
			marker := queuePendingMarker(f)
			if err := os.WriteFile(marker, []byte(shape.marker), 0o600); err != nil {
				t.Fatal(err)
			}
			// The blank shapes carry no path field: wait's last-report
			// fallback resolves the pending brief (the fixture's pointer
			// names reports/previous.md).
			fallback := filepath.Join(f.sd, "briefs", "previous.md")
			if err := os.WriteFile(fallback, []byte("brief"), 0o600); err != nil {
				t.Fatal(err)
			}
			want := shape.wantPath
			if want == "" {
				want = fallback
			}
			snapBefore := snapshotTree(t, f.sd)

			code, out, stderr := f.run(t, "worker", secondBrief(t, f.root), "--queue", "--no-wait")
			if code != 10 {
				t.Fatalf("a wait-pending %s marker must refuse: code=%d out=%s stderr=%s", shape.id, code, out, stderr)
			}
			if out != "" {
				t.Fatalf("stdout must be empty on the refusal, got %q", out)
			}
			if !strings.Contains(stderr, want) {
				t.Errorf("stderr=%q; want it to name the pending brief %s", stderr, want)
			}
			if !strings.Contains(stderr, "soho wait worker") {
				t.Errorf("stderr=%q; want it to say to wait for the worker (soho wait worker) before queueing the next brief", stderr)
			}
			markerAfter, err := os.ReadFile(marker)
			if err != nil || !bytes.Equal(markerAfter, []byte(shape.marker)) {
				t.Errorf("the refusal changed the queued marker: %q (was %q, err=%v)", markerAfter, shape.marker, err)
			}
			if sends := len(hcSends(f.hcCalls(t))); sends != 0 {
				t.Errorf("the refusal made %d hc sends; want none", sends)
			}
			assertTreeUnchangedExceptFriction(t, snapBefore, f.sd)
			f.assertHcNeverTouchedHerdr(t)
		})
	}
}

// E1 (round 2, class sweep): the differential table — for every marker
// shape and both busy-worker states (unchanged seq, seq changed by one),
// the production guard's decision (refuse with 10 vs proceed and queue)
// equals wait's decision, computed by calling wait's own decision function
// on the same marker text, the busy state and the same seq. The guard adds
// no shape test of its own: re-add one and a cell diverges — a shape wait
// keeps pending refuses whatever the worker's seq says when the marker
// carries none.
func TestDispatchQueuePendingDecisionMatchesWait(t *testing.T) {
	shapes := []struct{ id, name, marker string }{
		{"F1.1", "empty_marker", ""},
		{"F1.2", "whitespace_only_marker", " \t  \n"},
		{"F1.3", "crlf_only_marker", "\r\n"},
		{"F1.4", "overflowing_epoch_marker", "99999999999999999999999 7 /tmp/pending.md\n"},
		{"F1.5", "legacy_two_field_marker", "1790640000 7\n"},
		{"F1.6", "current_three_field_marker", "1790640000 7 /tmp/brief  with  spaces.md\n"},
		{"F1.7", "multiline_marker", "1790640000 7 /tmp/pending.md\njunk\n"},
		{"F1.8", "nonnumeric_epoch_marker", "17abc 7 /tmp/pending.md\n"},
		{"F1.9", "one_field_marker", "garbage\n"},
	}
	states := []struct {
		name string
		turn int
	}{
		{"busy_unchanged_seq", 7},
		{"busy_changed_seq", 8},
	}
	for _, shape := range shapes {
		for _, st := range states {
			t.Run(shape.id+"/"+shape.name+"/"+st.name, func(t *testing.T) {
				f := newQueuePendingHcFixture(t, "pi",
					append([]fakecli.Rule{hcWorkerGetRule(st.turn, "working")}, hcQueueBusySends...)...)
				if err := os.WriteFile(queuePendingMarker(f), []byte(shape.marker), 0o600); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(f.sd, "briefs", "previous.md"), []byte("brief"), 0o600); err != nil {
					t.Fatal(err)
				}

				code, out, stderr := f.run(t, "worker", secondBrief(t, f.root), "--queue", "--no-wait")
				wantPending := waitpkg.QueuedMarkerPending(shape.marker, "working", strconv.Itoa(st.turn))
				if wantPending {
					if code != 10 {
						t.Fatalf("wait keeps the marker pending, so the guard must refuse: code=%d out=%s stderr=%s", code, out, stderr)
					}
					if !strings.Contains(stderr, "already has a queued prompt pending") {
						t.Errorf("stderr=%q; want the queue-pending refusal", stderr)
					}
				} else {
					if code != 0 {
						t.Fatalf("wait treats the marker as not pending, so the guard must proceed: code=%d out=%s stderr=%s", code, out, stderr)
					}
					if status := dispatchOutputStatus(t, out); status != "queued" {
						t.Fatalf("wait_status=%s out=%s; want the dispatch to proceed and queue as today", status, out)
					}
					if strings.Contains(stderr, "already has a queued prompt pending") {
						t.Errorf("stderr=%q; want the consumed marker to proceed", stderr)
					}
				}
				t.Logf("%s %s: wait_pending=%t guard_refused=%t", shape.id, st.name, wantPending, code == 10)
			})
		}
	}
}

// E1/F1.1: the legacy two-field marker (herdr-era `<epoch> <seq>`, no path
// field) is a pending record wait still honors: the second --queue refuses
// with exit 10, names the brief wait's last-report fallback resolves, sends
// nothing, and leaves the marker and the whole state dir byte-identical.
// The F1.2 three-field control is TestDispatchQueuePendingRefusesSecondQueue.
func TestDispatchQueuePendingLegacyTwoFieldMarkerRefuses(t *testing.T) {
	f := newQueuePendingHcFixture(t, "pi",
		append([]fakecli.Rule{hcWorkerGetRule(7, "working")}, hcQueueBusySends...)...)
	marker := queuePendingMarker(f)
	// The fixture's last-report-worker points at reports/previous.md, so
	// wait's fallback resolves the briefs/previous.md state brief.
	fallback := filepath.Join(f.sd, "briefs", "previous.md")
	if err := os.WriteFile(fallback, []byte("brief"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(marker, []byte("1790640000 7\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	snapBefore := snapshotTree(t, f.sd)

	code, out, stderr := f.run(t, "worker", secondBrief(t, f.root), "--queue", "--no-wait")
	if code != 10 {
		t.Fatalf("the legacy two-field pending marker must refuse: code=%d out=%s stderr=%s", code, out, stderr)
	}
	if out != "" {
		t.Fatalf("stdout must be empty on the refusal, got %q", out)
	}
	if !strings.Contains(stderr, fallback) {
		t.Errorf("stderr=%q; want it to name the fallback-resolved pending brief %s", stderr, fallback)
	}
	if !strings.Contains(stderr, "soho wait worker") {
		t.Errorf("stderr=%q; want it to say to wait for the worker (soho wait worker) before queueing the next brief", stderr)
	}
	markerAfter, err := os.ReadFile(marker)
	if err != nil || string(markerAfter) != "1790640000 7\n" {
		t.Errorf("the refusal changed the queued marker: %q (err=%v)", markerAfter, err)
	}
	if sends := len(hcSends(f.hcCalls(t))); sends != 0 {
		t.Errorf("the refusal made %d hc sends; want none", sends)
	}
	assertTreeUnchangedExceptFriction(t, snapBefore, f.sd)
	f.assertHcNeverTouchedHerdr(t)
}

// E3/F3.1: the refusal names the pending brief path exactly as recorded —
// repeated spaces survive byte-identical, never collapsed by a field rebuild.
func TestDispatchQueuePendingRefusalPreservesMarkerPath(t *testing.T) {
	f := newQueuePendingHcFixture(t, "pi",
		append([]fakecli.Rule{hcWorkerGetRule(7, "working")}, hcQueueBusySends...)...)
	marker := queuePendingMarker(f)
	recorded := "/tmp/brief  with  spaces.md"
	if err := os.WriteFile(marker, []byte("1790640000 7 "+recorded+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	code, out, stderr := f.run(t, "worker", secondBrief(t, f.root), "--queue", "--no-wait")
	if code != 10 {
		t.Fatalf("the pending marker must refuse: code=%d out=%s stderr=%s", code, out, stderr)
	}
	if !strings.Contains(stderr, recorded) {
		t.Errorf("stderr=%q; want the recorded path %q byte-identical", stderr, recorded)
	}
	if strings.Contains(stderr, "/tmp/brief with spaces.md") {
		t.Errorf("stderr=%q; the refusal collapsed the repeated spaces", stderr)
	}
	markerAfter, err := os.ReadFile(marker)
	if err != nil || string(markerAfter) != "1790640000 7 "+recorded+"\n" {
		t.Errorf("the refusal changed the queued marker: %q (err=%v)", markerAfter, err)
	}
}

// E4/F4.1: a legacy pi whose state reads idle while its input border shows
// the auto-compaction label is busy (the dispatch's own piCompacting()
// predicate); with a pending marker the second --queue refuses before any
// typing. F4.2 is the control: a pi the state read calls working refuses
// through the unchanged working branch.
func TestDispatchQueuePendingPiCompactingRefuses(t *testing.T) {
	assertRefusal := func(t *testing.T, f *busyDispatchFixture, code int, out, stderr string) {
		t.Helper()
		if code != 10 || out != "" {
			t.Fatalf("code=%d out=%q stderr=%q; want the refusal (exit 10, empty stdout)", code, out, stderr)
		}
		if !strings.Contains(stderr, "soho wait worker") {
			t.Fatalf("stderr=%q; want it to say to wait for the worker before queueing the next brief", stderr)
		}
		for _, c := range f.calls(t) {
			if len(c.Argv) >= 2 && c.Argv[0] == "agent" && (c.Argv[1] == "prompt" || c.Argv[1] == "send-keys") {
				t.Fatalf("the refusal typed into the worker: %v", c.Argv)
			}
		}
		markerAfter, err := os.ReadFile(filepath.Join(f.stateDir, "wait", "worker.queued"))
		if err != nil || !strings.Contains(string(markerAfter), "worker-20261003T152648.md") {
			t.Errorf("the refusal changed the queued marker: %q (err=%v)", markerAfter, err)
		}
	}

	t.Run("compacting_border", func(t *testing.T) {
		f := newBusyDispatchFixture(t)
		f.openPointer(t)
		makePiWorker(t, f)
		f.install(t, []fakecli.Rule{
			{Argv: []string{"agent", "list"}, ArgvPrefix: true, Stdout: `{"result":{"agents":[]}}`},
			{Argv: []string{"agent", "get", "worker"}, Call: 1, Stdout: busyStateJSON("idle", 1)},
			{Argv: []string{"agent", "read", "worker", "--source", "visible"}, ArgvPrefix: true, Stdout: "idle screen\n"},
			{Argv: []string{"agent", "read", "worker", "--source", "recent-unwrapped"}, ArgvPrefix: true, Stdout: piCompactingDispatchScreen},
			{Argv: []string{"agent", "prompt", "worker"}, ArgvPrefix: true, Stdout: `{"result":{"sent":true}}`},
		})
		marker := filepath.Join(f.stateDir, "wait", "worker.queued")
		if err := os.WriteFile(marker, []byte("1790640000 1 "+f.composedPath()+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		snapBefore := snapshotTree(t, f.stateDir)
		code, out, stderr := f.run(t, "worker", secondBrief(t, f.root), "--queue", "--no-wait")
		assertRefusal(t, f, code, out, stderr)
		markerAfter, _ := os.ReadFile(marker)
		if string(markerAfter) != "1790640000 1 "+f.composedPath()+"\n" {
			t.Errorf("the refusal changed the queued marker: %q", markerAfter)
		}
		assertTreeUnchangedExceptFriction(t, snapBefore, f.stateDir)
	})

	t.Run("working_control", func(t *testing.T) {
		f := newBusyDispatchFixture(t)
		f.openPointer(t)
		makePiWorker(t, f)
		f.install(t, []fakecli.Rule{
			{Argv: []string{"agent", "list"}, ArgvPrefix: true, Stdout: `{"result":{"agents":[]}}`},
			{Argv: []string{"agent", "get", "worker"}, Call: 1, Stdout: busyStateJSON("working", 1)},
			{Argv: []string{"agent", "read", "worker", "--source", "visible"}, ArgvPrefix: true, Stdout: "idle screen\n"},
			{Argv: []string{"agent", "read", "worker", "--source", "recent-unwrapped"}, ArgvPrefix: true, Stdout: "idle screen\n"},
			{Argv: []string{"agent", "prompt", "worker"}, ArgvPrefix: true, Stdout: `{"result":{"sent":true}}`},
		})
		marker := filepath.Join(f.stateDir, "wait", "worker.queued")
		if err := os.WriteFile(marker, []byte("1790640000 1 "+f.composedPath()+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		code, out, stderr := f.run(t, "worker", secondBrief(t, f.root), "--queue", "--no-wait")
		assertRefusal(t, f, code, out, stderr)
	})
}

// E5/F5: with prompt_check_seconds=0 the guard still runs before any send.
// F5.1: the first dispatch leaves a marker whose seq is `-` (the check-
// disabled dispatch reads no state) on a busy worker; the second --queue
// refuses from the guard's own pre-send read. F5.2: the same configuration
// with an idle worker proceeds and takes the records as today.
func TestDispatchQueuePendingCheckDisabled(t *testing.T) {
	t.Run("busy_worker_refuses", func(t *testing.T) {
		f := newQueuePendingHcFixture(t, "pi",
			append([]fakecli.Rule{hcWorkerGetRule(7, "working")}, hcQueueBusySends...)...)
		f.env["SOHO_PROMPT_CHECK_SECONDS"] = "0"
		marker := queuePendingMarker(f)

		code, out, stderr := f.run(t, "worker", f.brief, "--queue", "--no-wait")
		if code != 0 {
			t.Fatalf("first --queue: code=%d out=%s stderr=%s", code, out, stderr)
		}
		if status := dispatchOutputStatus(t, out); status != "queued" {
			t.Fatalf("wait_status=%s out=%s", status, out)
		}
		markerBefore, err := os.ReadFile(marker)
		if err != nil {
			t.Fatalf("the first --queue left no queued marker: %v", err)
		}
		if seq := strings.Fields(string(markerBefore))[1]; seq != "-" {
			t.Fatalf("marker seq=%s; want - (the check-disabled dispatch reads no state)", seq)
		}
		taskBefore, err := os.ReadFile(queuePendingTaskFile(f))
		if err != nil {
			t.Fatalf("the first --queue left no task file: %v", err)
		}
		sendsBefore := len(hcSends(f.hcCalls(t)))
		snapBefore := snapshotTree(t, f.sd)

		code, out, stderr = f.run(t, "worker", secondBrief(t, f.root), "--queue", "--no-wait")
		if code != 10 {
			t.Fatalf("the second --queue must refuse with the check disabled: code=%d out=%s stderr=%s", code, out, stderr)
		}
		if out != "" {
			t.Fatalf("stdout must be empty on the refusal, got %q", out)
		}
		if brief := pendingBriefFromMarker(t, markerBefore); !strings.Contains(stderr, brief) {
			t.Errorf("stderr=%q; want it to name the pending brief %s", stderr, brief)
		}
		if !strings.Contains(stderr, "soho wait worker") {
			t.Errorf("stderr=%q; want it to say to wait for the worker (soho wait worker) before queueing the next brief", stderr)
		}
		markerAfter, err := os.ReadFile(marker)
		if err != nil || !bytes.Equal(markerAfter, markerBefore) {
			t.Errorf("the refusal changed the queued marker: %q (was %q), err=%v", markerAfter, markerBefore, err)
		}
		taskAfter, err := os.ReadFile(queuePendingTaskFile(f))
		if err != nil || !bytes.Equal(taskAfter, taskBefore) {
			t.Errorf("the refusal changed the task file: %q (was %q), err=%v", taskAfter, taskBefore, err)
		}
		if sends := len(hcSends(f.hcCalls(t))); sends != sendsBefore {
			t.Errorf("the second dispatch made %d hc sends; want the %d of the first dispatch (nothing sent)", sends, sendsBefore)
		}
		assertTreeUnchangedExceptFriction(t, snapBefore, f.sd)
		f.assertHcNeverTouchedHerdr(t)
	})

	t.Run("idle_worker_proceeds", func(t *testing.T) {
		// The pending marker in the check-disabled shape (seq `-`, what the
		// first dispatch leaves): the guard's own pre-send read sees an idle
		// worker, so the dispatch proceeds — the prompt submits and the
		// marker is cleared as today. (fakecli counts calls per identical
		// argv, prompt text included, so the second dispatch's send is its
		// own first call; one dispatch keeps the send rules unambiguous.)
		f := newQueuePendingHcFixture(t, "pi",
			[]fakecli.Rule{
				hcWorkerGetRule(7, "idle"),
				{Argv: []string{"send", "--if", "idle", "--json", "--", "worker"}, ArgvPrefix: true, Stdout: `{"turn":8,"started":true}`},
			}...)
		f.env["SOHO_PROMPT_CHECK_SECONDS"] = "0"
		marker := queuePendingMarker(f)
		if err := os.WriteFile(marker, []byte("1790640000 - /tmp/pending.md\n"), 0o600); err != nil {
			t.Fatal(err)
		}

		code, out, stderr := f.run(t, "worker", f.brief, "--queue", "--no-wait")
		if code != 0 {
			t.Fatalf("an idle worker with the check disabled must not block: code=%d out=%s stderr=%s", code, out, stderr)
		}
		if strings.Contains(stderr, "already has a queued prompt pending") {
			t.Fatalf("the idle check-disabled dispatch refused: %s", stderr)
		}
		if status := dispatchOutputStatus(t, out); status != "submitted" {
			t.Errorf("the idle worker took the prompt: wait_status=%s out=%s", status, out)
		}
		if _, err := os.Stat(marker); !os.IsNotExist(err) {
			t.Errorf("the marker survived the dispatch (err=%v); want it cleared as today", err)
		}
	})

	t.Run("no_marker_probes_nothing", func(t *testing.T) {
		// The ported 0-dispatch probes nothing: with the check disabled and
		// no queued marker, the guard must not take a pre-send state read
		// (the legacy herdr fixture shows it as an `agent get worker` call).
		f := newBusyDispatchFixture(t)
		f.openPointer(t)
		f.env["SOHO_PROMPT_CHECK_SECONDS"] = "0"
		f.install(t, []fakecli.Rule{
			{Argv: []string{"agent", "list"}, ArgvPrefix: true, Stdout: `{"result":{"agents":[]}}`},
			{Argv: []string{"agent", "get", "worker"}, Stdout: busyStateJSON("idle", 1)},
			{Argv: []string{"agent", "read", "worker", "--source", "visible"}, ArgvPrefix: true, Stdout: "idle screen\n"},
			{Argv: []string{"agent", "read", "worker", "--source", "recent-unwrapped"}, ArgvPrefix: true, Stdout: "idle screen\n"},
			{Argv: []string{"agent", "prompt", "worker"}, ArgvPrefix: true, Stdout: `{"result":{"sent":true}}`},
		})
		code, out, stderr := f.run(t, "worker", f.brief, "--queue", "--no-wait")
		if code != 0 {
			t.Fatalf("a check-disabled queue with no pending marker must proceed: code=%d out=%s stderr=%s", code, out, stderr)
		}
		if status := dispatchOutputStatus(t, out); status != "submitted" {
			t.Errorf("wait_status=%s out=%s; want the idle worker to take the prompt", status, out)
		}
		if n := countArgvPrefix(f.calls(t), []string{"agent", "get", "worker"}); n != 0 {
			t.Errorf("the guard made %d state read(s) with no pending marker; want the ported 0-dispatch to probe nothing", n)
		}
	})
}
