package cli

// SOH-847: a second `dispatch --queue` to a busy worker while its earlier
// queued prompt is still pending is refused (exit 10, the D25 busy family)
// before any write or send: the pending queued marker, task-<agent> and the
// send log stay untouched, and the refusal names the pending brief and says
// to wait for the worker (`soho wait <agent>`) before queueing the next
// brief. A stale marker (seq changed, worker idle) never blocks and the
// dispatch proceeds as today; an unreadable or malformed marker warns once
// and proceeds; an amendment is not a queue. Every case runs the production
// dispatch command against the fake hc / fake herdr fixtures — no real
// worker, no copied guard logic.

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/taskreport"
	"github.com/djalmajr/soho/internal/testutil/fakecli"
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
// records as today.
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

// Risk marker [boundary]: an unreadable or malformed queued marker warns
// once and proceeds — the dispatch never refuses on garbage.
func TestDispatchQueuePendingMalformedMarkerProceeds(t *testing.T) {
	run := func(t *testing.T, marker string) (int, string, string) {
		t.Helper()
		f := newQueuePendingHcFixture(t, "pi",
			append([]fakecli.Rule{hcWorkerGetRule(7, "working")}, hcQueueBusySends...)...)
		if err := os.WriteFile(queuePendingMarker(f), []byte(marker), 0o600); err != nil {
			t.Fatal(err)
		}
		return f.run(t, "worker", f.brief, "--queue", "--no-wait")
	}

	t.Run("malformed_content", func(t *testing.T) {
		code, out, stderr := run(t, "garbage\n")
		if code != 0 {
			t.Fatalf("a malformed marker must not refuse: code=%d out=%s stderr=%s", code, out, stderr)
		}
		if status := dispatchOutputStatus(t, out); status != "queued" {
			t.Fatalf("wait_status=%s out=%s; want the dispatch to proceed and queue as today", status, out)
		}
		if n := strings.Count(stderr, "queued marker"); n != 1 {
			t.Errorf("stderr=%q; want exactly one warning naming the marker", stderr)
		}
		if !strings.Contains(stderr, "soho: warning:") || !strings.Contains(stderr, "malformed") {
			t.Errorf("stderr=%q; want one warning that the marker is malformed", stderr)
		}
	})

	t.Run("unreadable_file", func(t *testing.T) {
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
	})
}
