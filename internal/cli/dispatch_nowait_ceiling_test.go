package cli

// SOH-421: --no-wait must keep its promise to free the orchestrator's turn.
// These fixtures use one- and two-second configured budgets and fake workers
// that never settle or never prove a submission; no test sleeps for a role
// timeout.

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/djalmajr/soho/internal/hc"
	"github.com/djalmajr/soho/internal/hcbackend"
	"github.com/djalmajr/soho/internal/jsonjs"
	"github.com/djalmajr/soho/internal/kinds"
	"github.com/djalmajr/soho/internal/ompevents"
	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/taskreport"
	"github.com/djalmajr/soho/internal/testutil/fakecli"
	"github.com/djalmajr/soho/internal/transport"
)

func assertNoWaitCeilingLine(t *testing.T, stderr, seconds, phase, inspect string) {
	t.Helper()
	want := fmt.Sprintf("soho: dispatch: --no-wait gave up after %s s waiting for %s; inspect with: %s\n", seconds, phase, inspect)
	if !strings.Contains(stderr, want) {
		t.Fatalf("stderr=%q; want it to contain %q", stderr, want)
	}
}

func assertWithinCeiling(t *testing.T, started time.Time, ceiling, margin time.Duration) {
	t.Helper()
	if elapsed := time.Since(started); elapsed > ceiling+margin {
		t.Fatalf("dispatch took %s; want at most the %s ceiling plus %s margin", elapsed, ceiling, margin)
	}
}

// observedModelRequest is a model request a running dispatch published,
// captured with its own write stamp: the published deadline is judged
// against that stamp, so no wall time before the publication matters.
type observedModelRequest struct {
	raw     []byte
	wroteAt time.Time
}

// These guard fixtures zero the fixed margin so the shared ceiling binds in a
// short run. The production margin and its effect on bounded waits are
// asserted separately in TestDispatchCeilingTotalIncludesFixedMargin.
func zeroCeilingMargin(t *testing.T) {
	t.Helper()
	old := dispatchCeilingMargin
	dispatchCeilingMargin = 0
	t.Cleanup(func() { dispatchCeilingMargin = old })
}

// The fixed margin belongs to the published ceiling, not to any wait's own
// budget: every configured window is still measured from its own start.
func TestDispatchCeilingTotalIncludesFixedMargin(t *testing.T) {
	budget := newDispatchWaitBudget(20, 15, "worker", platform.Env{})
	if budget.total != 45*time.Second {
		t.Fatalf("total=%s, want 45 s for 20 + 15 + 10", budget.total)
	}
	zero := newDispatchWaitBudget(0, 0, "worker", platform.Env{})
	if zero.total != 10*time.Second {
		t.Fatalf("zero-budget total=%s, want 10 s", zero.total)
	}
	if w := budget.window(15*time.Second, "prompt arrival", 15); w.bounded {
		t.Fatal("a 15 s arrival window inside a 45 s ceiling must keep its own budget")
	}
	spent := newDispatchWaitBudget(0, 0, "worker", platform.Env{})
	spent.deadline = time.Now().Add(-time.Second)
	if w := spent.window(15*time.Second, "prompt arrival", 15); !w.bounded {
		t.Fatal("a wait whose own deadline is past the ceiling must be bounded")
	}
}

// A legacy worker that never leaves working must not consume the role's
// --when-idle timeout when --no-wait caps the wait. Nothing is sent.
func TestDispatchNoWaitCeilingLegacyNeverIdle(t *testing.T) {
	zeroCeilingMargin(t)
	f := newDispatchArrivalFixture(t, "working", 5, 5, "", "1")
	started := time.Now()
	code, out, stderr := f.run(t, "worker", f.brief, "--when-idle", "--no-wait")
	assertWithinCeiling(t, started, 2*time.Second, 4*time.Second)
	if code != 10 || out != "" {
		t.Fatalf("code=%d out=%q stderr=%q", code, out, stderr)
	}
	assertNoWaitCeilingLine(t, stderr, "2", "worker to become idle", "herdr agent get worker && herdr agent read worker")
	calls, err := fakecli.ReadCalls(filepath.Join(f.bin, "herdr.calls.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	if n := countDispatchCalls(calls, "prompt"); n != 0 {
		t.Fatalf("prompt calls=%d, want none after the ceiling: %#v", n, calls)
	}
}

func TestDispatchNoWaitCeilingLegacySubmissionNeverProves(t *testing.T) {
	for _, tc := range []struct {
		name         string
		expireOnRead bool
		wantEnters   int
	}{
		{name: "exact draft before the ceiling", wantEnters: 1},
		{name: "exact draft read reaches the ceiling", expireOnRead: true, wantEnters: 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			zeroCeilingMargin(t)
			base := time.Date(2026, 9, 29, 0, 0, 0, 0, time.UTC)
			briefName := "worker-" + base.Format("20060102T150405") + ".md"
			draft := "Read the file " + filepath.Join("$ROOT", "state", "ws", "briefs", briefName) + " in full and execute it."
			screen := "SECRET_SCREEN_MARKER\n› " + draft + "\n"
			visible := []string{"agent", "read", "worker", "--source", "visible"}
			enter := []string{"agent", "send-keys", "worker", "enter"}
			f := newDispatchArrivalFixture(t, "idle", 1, 1, "old output\n", "0",
				fakecli.Rule{Argv: visible, Call: 1, Stdout: "boot\n"},
				fakecli.Rule{Argv: visible, Stdout: screen},
				fakecli.Rule{Argv: enter},
			)
			f.env["SOHO_PROMPT_SETTLE_SECONDS"] = "1"
			f.env["SOHO_PROMPT_CHECK_SECONDS"] = "2"
			readCalls := func() []fakecli.Call {
				calls, err := fakecli.ReadCalls(filepath.Join(f.bin, "herdr.calls.jsonl"))
				if err != nil && !os.IsNotExist(err) {
					t.Fatal(err)
				}
				return calls
			}
			isPrompt := func(c fakecli.Call) bool {
				return len(c.Argv) == 4 && slices.Equal(c.Argv[:3], []string{"agent", "prompt", "worker"})
			}
			postPrompt := func(calls []fakecli.Call) []fakecli.Call {
				i := slices.IndexFunc(calls, isPrompt)
				if i < 0 {
					return nil
				}
				return calls[i+1:]
			}
			isGet := func(c fakecli.Call) bool {
				return slices.Equal(c.Argv, []string{"agent", "get", "worker"})
			}
			isVisible := func(c fakecli.Call) bool { return slices.Equal(c.Argv, visible) }
			isEnter := func(c fakecli.Call) bool { return slices.Equal(c.Argv, enter) }

			// Keep the composed stamp fixed. Expire the first arrival window
			// after an actual worker poll. The shared clock still has room for
			// the composer read, then reaches 3 s at the selected milestone.
			oldNow, oldCeilingNow := platform.Now, dispatchCeilingNow
			t.Cleanup(func() { platform.Now, dispatchCeilingNow = oldNow, oldCeilingNow })
			platform.Now = func() time.Time {
				if slices.ContainsFunc(postPrompt(readCalls()), isGet) {
					return base.Add(2 * time.Second)
				}
				return base
			}
			dispatchCeilingNow = func() time.Time {
				tail := postPrompt(readCalls())
				switch {
				case slices.ContainsFunc(tail, isEnter), tc.expireOnRead && slices.ContainsFunc(tail, isVisible):
					return base.Add(3 * time.Second)
				case slices.ContainsFunc(tail, isGet):
					return base.Add(2500 * time.Millisecond)
				default:
					return base
				}
			}

			started := time.Now()
			code, out, stderr := f.run(t, "worker", f.brief, "--no-wait")
			assertWithinCeiling(t, started, 3*time.Second, 4*time.Second)
			if code != 15 || dispatchOutputStatus(t, out) != "not-received" {
				t.Fatalf("code=%d out=%q stderr=%q", code, out, stderr)
			}
			assertNoWaitCeilingLine(t, stderr, "3", "prompt arrival", "herdr agent get worker && herdr agent read worker")
			if strings.Count(stderr, "--no-wait gave up after") != 1 || strings.Contains(out+stderr, "SECRET_SCREEN_MARKER") {
				t.Fatalf("want one ceiling line and no echoed screen: out=%q stderr=%q", out, stderr)
			}
			calls := readCalls()
			prompt := slices.IndexFunc(calls, isPrompt)
			if n := countDispatchCalls(calls, "prompt"); n != 1 || prompt < 0 ||
				!strings.Contains(calls[prompt].Argv[3], strings.ReplaceAll(draft, "$ROOT", f.root)) {
				t.Fatalf("prompt calls=%d, want the original composed draft only: %#v", n, calls)
			}
			tail := calls[prompt+1:]
			get, read, key := slices.IndexFunc(tail, isGet), slices.IndexFunc(tail, isVisible), slices.IndexFunc(tail, isEnter)
			if get < 0 || read <= get || (tc.wantEnters == 1 && key <= read) {
				t.Fatalf("want prompt, poll, composer read, then any Enter: %#v", calls)
			}
			if n := countDispatchCalls(calls, "send-keys"); n != tc.wantEnters {
				t.Fatalf("send-keys calls=%d, want %d corrective Enter commands: %#v", n, tc.wantEnters, calls)
			}
		})
	}
}

// Under hc a busy worker's guarded send is refused and the idle retry must
// stop at the shared ceiling rather than the role timeout. Only the first
// send was ever attempted.
func TestDispatchNoWaitCeilingHcNeverIdle(t *testing.T) {
	zeroCeilingMargin(t)
	f := newDispatchHcFixture(t, append(guardProbeRules(), []fakecli.Rule{
		{Argv: []string{"get", "worker", "--json"}, ArgvPrefix: true, Stdout: hcWorkerGet(7, "working")},
		{Argv: []string{"send", "--if", "idle", "--json", "--", "worker"}, ArgvPrefix: true, Code: 10, Stderr: `{"error":{"kind":"status_mismatch","message":"the terminal is working"}}`},
	}...))
	f.env["SOHO_PROMPT_SETTLE_SECONDS"] = "1"
	f.env["SOHO_PROMPT_CHECK_SECONDS"] = "1"
	started := time.Now()
	code, out, stderr := f.run(t, "worker", f.brief, "--no-wait")
	assertWithinCeiling(t, started, 2*time.Second, 4*time.Second)
	if code != 10 || out != "" {
		t.Fatalf("code=%d out=%s stderr=%s", code, out, stderr)
	}
	assertNoWaitCeilingLine(t, stderr, "2", "worker to become idle", "hc get worker && hc read worker")
	if sends := hcSends(f.hcCalls(t)); len(sends) != 1 {
		t.Fatalf("sends=%d, want only the refused first send: %#v", len(sends), sends)
	}
	f.assertHcNeverTouchedHerdr(t)
}

// A delayed hc send leaves no started proof; the arrival wait reaches the
// ceiling and returns 15 with the phase and the hc inspect command. No second
// send follows it.
func TestDispatchNoWaitCeilingHcSubmissionUnproven(t *testing.T) {
	zeroCeilingMargin(t)
	f := newDispatchHcFixture(t, append(guardProbeRules(), []fakecli.Rule{
		{Argv: []string{"get", "worker", "--json"}, ArgvPrefix: true, Stdout: hcWorkerGet(7, "idle")},
		{Argv: []string{"send", "--if", "idle", "--json", "--", "worker"}, ArgvPrefix: true, Delay: 2500, Stdout: `{"turn":7,"started":false}`},
	}...))
	f.env["SOHO_PROMPT_SETTLE_SECONDS"] = "1"
	f.env["SOHO_PROMPT_CHECK_SECONDS"] = "1"
	started := time.Now()
	code, out, stderr := f.run(t, "worker", f.brief, "--no-wait")
	assertWithinCeiling(t, started, 2*time.Second, 4*time.Second)
	if code != 15 || dispatchHcOutputStatus(t, out) != "not-received" {
		t.Fatalf("code=%d out=%s stderr=%s", code, out, stderr)
	}
	assertNoWaitCeilingLine(t, stderr, "2", "prompt arrival", "hc get worker && hc read worker")
	if sends := hcSends(f.hcCalls(t)); len(sends) != 1 {
		t.Fatalf("sends=%d, want one: %#v", len(sends), sends)
	}
	f.assertHcNeverTouchedHerdr(t)
}

// With the production margin the configured arrival window keeps its own
// budget: an unproven hc send ends in the ordinary 15 before the 11 s ceiling,
// with no ceiling line and no extra probe past the one-second window.
func TestDispatchNoWaitKeepsConfiguredWindowInsideMargin(t *testing.T) {
	f := newDispatchHcFixture(t, append(guardProbeRules(), []fakecli.Rule{
		{Argv: []string{"get", "worker", "--json"}, ArgvPrefix: true, Stdout: hcWorkerGet(7, "idle")},
		{Argv: []string{"send", "--if", "idle", "--json", "--", "worker"}, ArgvPrefix: true, Stdout: `{"turn":7,"started":false}`},
	}...))
	f.env["SOHO_PROMPT_SETTLE_SECONDS"] = "0"
	started := time.Now()
	code, out, stderr := f.run(t, "worker", f.brief, "--no-wait")
	assertWithinCeiling(t, started, time.Second, 4*time.Second)
	if code != 15 || dispatchHcOutputStatus(t, out) != "not-received" {
		t.Fatalf("code=%d out=%s stderr=%s", code, out, stderr)
	}
	if strings.Contains(stderr, "gave up after") {
		t.Fatalf("the configured window was shortened by the shared ceiling: %s", stderr)
	}
}

// A worker idle at the first read is unaffected by a zero ceiling: no wait
// starts, so no ceiling line is printed and the prompt is accepted.
func TestDispatchNoWaitCeilingZeroBudgetsIdleWorker(t *testing.T) {
	f := newDispatchHcFixture(t, append(guardProbeRules(), []fakecli.Rule{
		{Argv: []string{"get", "worker", "--json"}, ArgvPrefix: true, Stdout: hcWorkerGet(7, "idle")},
		{Argv: []string{"send", "--if", "idle", "--json", "--", "worker"}, ArgvPrefix: true, Stdout: `{"turn":8,"started":true}`},
	}...))
	f.env["SOHO_PROMPT_SETTLE_SECONDS"] = "0"
	f.env["SOHO_PROMPT_CHECK_SECONDS"] = "0"
	code, out, stderr := f.run(t, "worker", f.brief, "--no-wait")
	if code != 0 || dispatchHcOutputStatus(t, out) != "submitted" || strings.Contains(stderr, "--no-wait gave up") {
		t.Fatalf("code=%d out=%s stderr=%s", code, out, stderr)
	}
	if sends := hcSends(f.hcCalls(t)); len(sends) != 1 {
		t.Fatalf("sends=%d, want one: %#v", len(sends), sends)
	}
}

// The task state of an unsubmitted busy dispatch is restored: the orchestrator
// must not find a pointer to a report no worker will write.
func TestDispatchNoWaitCeilingRestoresUnsubmittedTask(t *testing.T) {
	f := newDispatchArrivalFixture(t, "working", 5, 5, "", "1")
	code, _, stderr := f.run(t, "worker", f.brief, "--when-idle", "--no-wait")
	if code != 10 {
		t.Fatalf("code=%d stderr=%q", code, stderr)
	}
	pointer := filepath.Join(f.state, "ws", "task-report-worker.json")
	if _, err := os.Stat(pointer); !os.IsNotExist(err) {
		t.Fatalf("task pointer survived the ceiling: %v", err)
	}
}

// newHcAmendCeilingFixture removes only the fixed margin (a test seam) so an
// hc amendment reaches its guarded-send ceiling in about a second. The prior
// report, pointer and task title stand for the open task an amendment needs.
func newHcAmendCeilingFixture(t *testing.T, rules []fakecli.Rule) (*dispatchHcFixture, string, []byte, string) {
	t.Helper()
	return newHcAmendCeilingFixtureWithProbes(t, guardProbeRules(), rules)
}

func newHcAmendCeilingFixtureWithProbes(t *testing.T, probes, rules []fakecli.Rule) (*dispatchHcFixture, string, []byte, string) {
	t.Helper()
	oldMargin := dispatchCeilingMargin
	dispatchCeilingMargin = 0
	t.Cleanup(func() { dispatchCeilingMargin = oldMargin })
	f := newDispatchHcFixture(t, append(probes, rules...))
	f.env["SOHO_PROMPT_SETTLE_SECONDS"] = "0"
	f.env["SOHO_PROMPT_CHECK_SECONDS"] = "1"
	old := filepath.Join(f.sd, "reports", "worker-previous.md")
	pointer := []byte(fmt.Sprintf(`{"version":1,"task_report":%q,"current":%q,"history":[],"role":"implementer","pane":"t7"}`+"\n", old, old))
	pointerPath := taskreport.TaskReportPointerPath(f.sd, "worker")
	if err := os.WriteFile(pointerPath, pointer, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.sd, "last-report-worker"), []byte(old+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	title := "implementer: Earlier task\n"
	if err := os.WriteFile(filepath.Join(f.sd, "task-worker"), []byte(title), 0o600); err != nil {
		t.Fatal(err)
	}
	return f, pointerPath, pointer, title
}

// Two individually timely probes exceed their shared guarded-send bound.
// The schema launch is cancelled before any input can be sent.
func TestDispatchNoWaitCeilingAmendGuardProbeAbortDoesNotSend(t *testing.T) {
	probes := guardProbeRules()
	probes[0].Delay, probes[1].Delay = 600, 600
	f, _, _, _ := newHcAmendCeilingFixtureWithProbes(t, probes, []fakecli.Rule{
		{Argv: []string{"get", "worker", "--json"}, ArgvPrefix: true, Stdout: hcWorkerGet(7, "idle")},
		{Argv: []string{"send", "--if", "idle", "--json", "--", "worker"}, ArgvPrefix: true, Code: 10, Stderr: `{"error":{"kind":"status_mismatch","message":"busy"}}`},
	})
	f.scriptDispatchHc(t)
	code, out, stderr := f.run(t, "worker", f.brief, "--amend", "--no-wait")
	if code != 15 || dispatchHcOutputStatus(t, out) != "not-received" {
		t.Fatalf("code=%d out=%s stderr=%s", code, out, stderr)
	}
	assertNoWaitCeilingLine(t, stderr, "1", "send to be accepted", "hc get worker && hc read worker")
	calls := f.hcCalls(t)
	var launchedProbes []string
	for _, call := range calls {
		if slices.Equal(call.Argv, probes[0].Argv) || slices.Equal(call.Argv, probes[1].Argv) {
			launchedProbes = append(launchedProbes, strings.Join(call.Argv, " "))
		}
	}
	if !slices.Equal(launchedProbes, []string{"send --help", "schema --json"}) || len(hcSends(calls)) != 0 {
		t.Fatalf("probes=%v sends=%v, want two probes and no input", launchedProbes, hcSends(calls))
	}
}

// F2: an hc amendment whose unproven send reaches the ceiling leaves exactly
// the state of any other not-received: one JSON line, the wait marker, an
// accepted/not-received sidecar and an untouched open task. The bare exit 15
// left none of these.
func TestDispatchNoWaitCeilingAmendSendAbortKeepsOrdinaryNotReceived(t *testing.T) {
	f, pointerPath, _, title := newHcAmendCeilingFixture(t, []fakecli.Rule{
		{Argv: []string{"get", "worker", "--json"}, ArgvPrefix: true, Stdout: hcWorkerGet(7, "idle")},
		{Argv: []string{"send"}, ArgvPrefix: true, Delay: 1300, Code: 1, Stderr: "send did not finish\n"},
	})
	code, out, stderr := f.run(t, "worker", f.brief, "--amend", "--no-wait")
	if code != 15 || dispatchHcOutputStatus(t, out) != "not-received" {
		t.Fatalf("code=%d out=%s stderr=%s", code, out, stderr)
	}
	assertNoWaitCeilingLine(t, stderr, "1", "send to be accepted", "hc get worker && hc read worker")
	if !strings.Contains(out, `"wait_status":"not-received"`) || !strings.Contains(stderr, "was not received") {
		t.Fatalf("ordinary not-received JSON or warning missing: out=%s stderr=%s", out, stderr)
	}
	marker, err := os.ReadFile(filepath.Join(f.sd, "wait", "worker.not-received"))
	if err != nil {
		t.Fatalf("not-received marker missing: %v", err)
	}
	fields := strings.Fields(string(marker))
	if len(fields) != 2 || fields[1] != "7" {
		t.Fatalf("marker=%q, want the pre-send sequence 7", marker)
	}
	sidecars, err := filepath.Glob(filepath.Join(f.sd, "briefs", "worker-*.dispatch.json"))
	if err != nil || len(sidecars) != 1 {
		t.Fatalf("sidecars=%v err=%v", sidecars, err)
	}
	side := mustRead(t, sidecars[0])
	if !strings.Contains(side, `"submission":"accepted"`) || !strings.Contains(side, `"arrival":"not-received"`) {
		t.Fatalf("sidecar=%s", side)
	}
	// The amend's stamp comes from the composed artifact, not a timed guess:
	// the amendment composes exactly one brief, the sidecar must carry that
	// same name, and every expectation below is built from it. The old
	// fixture hardcoded one second ahead and failed whenever pre-composition
	// work crossed the pinned second.
	stamp := composedStampOf(f, t)
	if want := filepath.Join(f.sd, "briefs", "worker-"+stamp+".dispatch.json"); sidecars[0] != want {
		t.Fatalf("sidecar=%s, want the composed brief's own %s", sidecars[0], want)
	}
	afterPointer, err := os.ReadFile(pointerPath)
	newReport := filepath.Join(f.sd, "reports", "worker-"+stamp+".md")
	if err != nil || !strings.Contains(string(afterPointer), fmt.Sprintf(`"current":%q`, newReport)) || !strings.Contains(string(afterPointer), fmt.Sprintf(`"history":[%q]`, filepath.Join(f.sd, "reports", "worker-previous.md"))) {
		t.Fatalf("pointer=%q, want the ordinary amend 15 state err=%v", afterPointer, err)
	}
	if last, err := os.ReadFile(filepath.Join(f.sd, "last-report-worker")); err != nil || strings.TrimSpace(string(last)) != newReport {
		t.Fatalf("last-report=%q, want %q err=%v", last, newReport, err)
	}
	if task, err := os.ReadFile(filepath.Join(f.sd, "task-worker")); err != nil || string(task) != title {
		t.Fatalf("task title changed: %q err=%v", task, err)
	}
	if _, err := os.Stat(filepath.Join(f.sd, "wait", "worker.submit-failed")); !os.IsNotExist(err) {
		t.Fatalf("an uncertain send wrote submit-failed: %v", err)
	}
	if sends := hcSends(f.hcCalls(t)); len(sends) != 1 {
		t.Fatalf("sends=%d, want one: %#v", len(sends), sends)
	}
}

// Control for F2: a reply that proves a started turn after the ceiling is not
// downgraded to 15. The slow pre-send read consumes the margin, not the send.
func TestDispatchNoWaitCeilingAmendProvenSendBeatsCeiling(t *testing.T) {
	f, _, _, _ := newHcAmendCeilingFixture(t, []fakecli.Rule{
		{Argv: []string{"get", "worker", "--json"}, Call: 1, Delay: 1300, Stdout: hcWorkerGet(7, "idle")},
		{Argv: []string{"get", "worker", "--json"}, ArgvPrefix: true, Stdout: hcWorkerGet(7, "idle")},
		{Argv: []string{"send"}, ArgvPrefix: true, Stdout: `{"turn":8,"started":true}`},
	})
	code, out, stderr := f.run(t, "worker", f.brief, "--amend", "--no-wait")
	if code != 0 || dispatchHcOutputStatus(t, out) != "submitted" {
		t.Fatalf("proven send code=%d out=%s stderr=%s", code, out, stderr)
	}
	if strings.Contains(stderr, "gave up after") {
		t.Fatalf("a proven send reported the ceiling: %s", stderr)
	}
	if _, err := os.Stat(filepath.Join(f.sd, "wait", "worker.not-received")); !os.IsNotExist(err) {
		t.Fatalf("a proven send wrote a not-received marker: %v", err)
	}
	if sends := hcSends(f.hcCalls(t)); len(sends) != 1 {
		t.Fatalf("sends=%d, want one: %#v", len(sends), sends)
	}
}

// TestDispatchNoWaitCeilingManagedOMPRecoveryExpires is GitHub #62 review
// F1: the recovery binding reads, the model sample and its confirmation run
// under the remaining shared --no-wait budget, and an expired budget before
// any input takes the ceiling exit 10 with the shared diagnostic instead of
// overshooting it or masquerading as an identity change. The ceiling clock
// is driven by deterministic milestones, never by sleeps: each scenario
// hands the step it bounds the room its semantics define (200 ms to the
// silent sample, strictly below the one-second sample cap; 500 ms to the
// in-flight pre-send recheck), and the budget is exhausted at the sample
// completion (a silent responder), at the receipt arming (after a captured
// recovery), at the late pre-send recheck (after the task writes), and mid-
// and end-of-recheck, giving the checkpoint, the arming and the recheck
// their own ceiling phases. In every case nothing is sent and the previous
// task state stands.
func TestDispatchNoWaitCeilingManagedOMPRecoveryExpires(t *testing.T) {
	skipUnlessManagedOMPEvidence(t)
	const warnFragment = "could not be sampled"
	for _, tc := range []struct {
		name      string
		answer    bool // a model responder confirms the capture
		expire    string
		wantPhase string
		wantMark  bool // the retryable mark survives
		wantBase  bool // the captured baseline persisted
		prior     bool // an open task with a prior report pointer stands
		successor bool // a successor publishes right after the lock release
	}{
		{name: "silent sample exhausts the budget at the checkpoint", expire: "friction", wantPhase: "first-use recovery model sample", wantMark: true},
		{name: "captured recovery expires the budget at the receipt arming", answer: true, expire: "probe", wantPhase: "worker identity reconfirm before the send", wantBase: true},
		{name: "captured recovery expires the budget at the late recheck", answer: true, expire: "composed", wantPhase: "worker identity reconfirm before the send", wantBase: true},
		{name: "expiry while the recovery binding read runs stops at that phase", expire: "readbinding", wantPhase: "first-use recovery binding read", wantMark: true},
		{name: "captured recovery expires the budget while the late recheck read runs", answer: true, expire: "latemid", wantPhase: "worker identity reconfirm before the send", wantBase: true},
		{name: "captured recovery succeeds the late recheck exactly as the budget ends", answer: true, expire: "latemidsuccess", wantPhase: "worker identity reconfirm before the send", wantBase: true},
		{name: "an expired late recheck restores the prior task under the lifecycle lock", answer: true, expire: "composed", wantPhase: "worker identity reconfirm before the send", wantBase: true, prior: true, successor: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			zeroCeilingMargin(t)
			f := newOMPCoreFixture(t)
			f.env["SOHO_PROMPT_SETTLE_SECONDS"] = "0"
			f.env["SOHO_PROMPT_CHECK_SECONDS"] = "1"
			// Every subcase keeps the original one-second ceiling and the
			// one-second wall margin. Determinism on loaded runners comes
			// from answering the fake hc in-process: the re-executed fake
			// process's own startup — never the bounded call itself — was
			// what raced the pre-milestone reads against the fixture-
			// simulated budget on the Linux ARM64 receipts (round 3). The
			// in-process answer removes that setup cost while the rule
			// order, call counters, streams, exit codes, wait files and
			// the hc.calls.jsonl record stay fakecli's semantics; the
			// round-4 reproduction with the re-executed fake under load
			// is in the report's mutation log.
			ceilingDur, ceilingSeconds, wallMargin := time.Second, "1", time.Second
			f.useInProcessHcFake(t)
			getRecord := ompCoreGetArgv("sX", "live", "idle", ompCorePID, kinds.OMPNativeManagedProfile, f.argvWithDecision())
			lateRelease := filepath.Join(f.bin, "late-release")
			if tc.expire == "latemid" {
				// The pane's get series is the captured sample's observer
				// read, the receipt arming join and the pre-send recheck:
				// the third read is the recheck. Its rule waits for a
				// release file this fixture never writes, so the
				// observation call starts inside the budget and is
				// cancelled in flight by its own deadline (the failed-read
				// control). The success subcase needs no special rule: the
				// scripted join answers immediately, the clock's crossing
				// below is a synchronous function of that call's own
				// record, and the outcome oracle below proves the reply
				// completed rather than cancelled (GitHub #62 review
				// gh62-rev-8-20261204T132338 F1: no sleep races the
				// scheduler here).
				f.setGetRecordsWaitedSecond(t, getRecord, getRecord, 3, lateRelease)
			} else {
				f.setGetRecord(t, getRecord)
			}
			f.bindRecoveryPending(t)
			if tc.answer {
				watchOMPCoreModel(t, f.sd, ompCoreGeneration, "fixture/model", "reported", "high", []string{"low", "high"})
			}
			var readBinding atomic.Bool
			if tc.expire == "readbinding" {
				oldProbe := ompRecoveryBindingProbe
				t.Cleanup(func() { ompRecoveryBindingProbe = oldProbe })
				ompRecoveryBindingProbe = func() { readBinding.Store(true) }
			}
			if tc.prior {
				prior := jsonjs.O("version", 1, "task_report", filepath.Join(f.sd, "reports", "worker-prev.md"),
					"current", "previous task", "history", []any{})
				if err := taskreport.WriteTaskReportPointer(f.sd, "worker", prior); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(f.sd, "last-report-worker"), []byte("task-report-worker-prev.md\n"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			if tc.successor {
				oldUnlock := dispatchLifecycleUnlocked
				t.Cleanup(func() { dispatchLifecycleUnlocked = oldUnlock })
				// The seam runs the moment this dispatch releases the
				// worker's lifecycle lock: whatever a successor publishes
				// there must stand. A rollback that still runs after the
				// unlock overwrites it with the prior pointer.
				dispatchLifecycleUnlocked = func(sd, agent string) {
					successor := jsonjs.O("version", 1, "task_report", filepath.Join(sd, "reports", "worker-next.md"),
						"current", "successor task", "history", []any{})
					if err := taskreport.WriteTaskReportPointer(sd, agent, successor); err != nil {
						t.Error(err)
					}
				}
			}
			friction := filepath.Join(f.sd, "friction.log")
			composed := filepath.Join(f.sd, "briefs")
			callsPath := filepath.Join(f.bin, "hc.calls.jsonl")
			editorRead := []string{"read", ompCoreAddress, "--lines", "0", "--json"}
			base := time.Now()
			oldCeiling := dispatchCeilingNow
			t.Cleanup(func() { dispatchCeilingNow = oldCeiling })
			dispatchCeilingNow = func() time.Time {
				calls, _ := fakecli.ReadCalls(callsPath)
				indexOf := func(want []string) int {
					for i, call := range calls {
						if len(call.Argv) >= len(want) && slices.Equal(call.Argv[:len(want)], want) {
							return i
						}
					}
					return -1
				}
				seen := func(want []string) bool { return indexOf(want) >= 0 }
				countGets := func() int {
					gets := 0
					for _, call := range calls {
						if len(call.Argv) >= 3 && slices.Equal(call.Argv[:3], []string{"get", ompCoreAddress, "--json"}) {
							gets++
						}
					}
					return gets
				}
				expired := false
				switch tc.expire {
				case "friction":
					if body, err := os.ReadFile(friction); err == nil && strings.Contains(string(body), warnFragment) {
						expired = true
					}
				case "readbinding":
					// The probe fired between the editor checkpoint and
					// this clock read: the deadline passed while the first
					// recovery binding read ran.
					expired = readBinding.Load()
				case "latemid", "latemidsuccess":
					// The crossing is a synchronous function of fixture
					// state: the recheck's own call record (the in-process
					// fake logs every call before it answers or waits)
					// plus the composed task file, which this flow wrote
					// before the recheck. Once the third addressed get is
					// logged, the budget is spent for both the answered
					// and the cancelled return, whatever the scheduler
					// does in between — no marker file and no releasing
					// goroutine are involved (review F1: a slow schedule
					// can no longer silently turn the success case into a
					// cancellation that shares the failure case's public
					// result).
					if countGets() >= 3 {
						if matches, err := filepath.Glob(filepath.Join(composed, "worker-*.md")); err == nil && len(matches) > 0 {
							expired = true
						}
					}
				case "probe":
					// The arming's own rejoin is the first get after the
					// editor read; the admission's earlier get must not
					// expire the budget before the screen proof is taken.
					if at := indexOf(editorRead); at >= 0 {
						for _, call := range calls[at+1:] {
							if len(call.Argv) >= 2 && slices.Equal(call.Argv[:2], []string{"get", "worker"}) {
								expired = true
								break
							}
						}
					}
				case "composed":
					if matches, err := filepath.Glob(filepath.Join(composed, "worker-*.md")); err == nil && len(matches) > 0 {
						expired = true
					}
				}
				if expired {
					// Past the whole budget in fixture time, whatever
					// wall budget this fixture carries.
					return base.Add(2 * ceilingDur)
				}
				// Before the expiry milestone, reads are bounded against the
				// full budget on the base clock, except where the scenario's
				// own semantics need a partly spent budget: the in-flight
				// recheck cases narrow only once the arming rejoin (the
				// second get) has answered, so the pre-send recheck — the
				// next call — runs with the remaining half second while a
				// loaded runner can never turn the arming read itself into
				// a fake identity drift (GitHub #62 round-3, Linux
				// receipts). The silent case must publish its model request
				// with a clearly partial budget for the public deadline
				// oracle (friction: 200 ms left). No wall assertion is
				// widened by this.
				switch tc.expire {
				case "friction":
					if seen(editorRead) {
						return base.Add(800 * time.Millisecond)
					}
				case "latemid", "latemidsuccess":
					if countGets() >= 2 {
						return base.Add(500 * time.Millisecond)
					}
				}
				return base
			}
			var requestSnap observedModelRequest
			requests := make(chan observedModelRequest, 1)
			if tc.expire == "friction" {
				// GitHub #62 round-3 review F2: the public silent case
				// must bind the query to the caller's remaining budget.
				// The request the sampler publishes carries its effective
				// deadline; the file's own write stamp anchors it, so no
				// wall time before the publication matters. The fixture's
				// clock leaves 200 ms of the one-second ceiling at the
				// sample, while a background parent at the dispatch call
				// site would publish the sampler's full one-second cap.
				requestPath := filepath.Join(filepath.Dir(f.eventFile), ompevents.ModelRequestFile)
				go func() {
					waitDeadline := time.Now().Add(5 * time.Second)
					for time.Now().Before(waitDeadline) {
						if raw, err := os.ReadFile(requestPath); err == nil {
							if info, err := os.Stat(requestPath); err == nil {
								requests <- observedModelRequest{raw: raw, wroteAt: info.ModTime()}
								return
							}
						}
						time.Sleep(2 * time.Millisecond)
					}
					requests <- observedModelRequest{}
				}()
			}
			started := time.Now()
			code, out, stderr := f.run(t, "worker", f.brief, "--no-wait")
			if code != 10 || out != "" {
				t.Fatalf("code=%d out=%q stderr=%q, want the pre-send ceiling exit before any input", code, out, stderr)
			}
			assertWithinCeiling(t, started, ceilingDur, wallMargin)
			assertNoWaitCeilingLine(t, stderr, ceilingSeconds, tc.wantPhase, "hc get worker && hc read worker")
			if tc.expire == "latemid" || tc.expire == "latemidsuccess" {
				// The fixture-side oracle that makes the two in-flight
				// returns discriminating (review F1): the public exit and
				// phase are identical for an answered and a cancelled
				// recheck, so the fake's own outcome log carries the
				// difference. The third get of the address is the pre-send
				// identity recheck; the clock's synchronous crossing
				// includes that call's own record, so a completed reply is
				// necessarily after the deadline passed. Exit, phase, zero
				// sends, rollback and state assertions stay as they are.
				outcomes := readFakeCallOutcomes(t, callsPath+".outcomes")
				var recheck *fakeCallOutcome
				for i, outcome := range outcomes {
					if outcome.Call == 3 && len(outcome.Argv) >= 3 && slices.Equal(outcome.Argv[:3], []string{"get", ompCoreAddress, "--json"}) {
						recheck = &outcomes[i]
					}
				}
				if recheck == nil {
					t.Fatal("the pre-send identity recheck recorded no fake call outcome")
				}
				if recheck.Started == 0 || recheck.At < recheck.Started {
					t.Fatalf("the recheck outcome stamps are not ordered: %+v", *recheck)
				}
				switch tc.expire {
				case "latemidsuccess":
					if recheck.Result != "answered" || recheck.Code != 0 {
						t.Fatalf("the late identity recheck ended %q (code %d, reason %q): the success subcase ran as a cancelled read, whose public exit and phase are identical", recheck.Result, recheck.Code, recheck.Reason)
					}
				case "latemid":
					if recheck.Result != "cancelled" || !strings.Contains(recheck.Reason, "deadline") {
						t.Fatalf("the in-flight failed-read control ended %q (reason %q): the recheck must be cancelled by its own budget deadline while in flight", recheck.Result, recheck.Reason)
					}
				}
			}
			if tc.expire == "friction" {
				requestSnap = <-requests
				if len(requestSnap.raw) == 0 {
					t.Fatal("the silent sample published no model request to inspect")
				}
				var req struct {
					DeadlineMS int64 `json:"deadline_ms"`
				}
				if err := json.Unmarshal(requestSnap.raw, &req); err != nil {
					t.Fatalf("model request %q: %v", requestSnap.raw, err)
				}
				if slack := req.DeadlineMS - requestSnap.wroteAt.UnixMilli(); req.DeadlineMS <= 0 || slack > 700 {
					t.Fatalf("published deadline_ms=%d sits %d ms after its own write: the silent sample ran on the sampler's one-second cap, not the caller's 200 ms remaining budget", req.DeadlineMS, slack)
				}
			}
			if sends := hcSends(f.hcCalls(t)); len(sends) != 0 {
				t.Fatalf("sends=%d want zero (the ceiling stops before the send): %#v", len(sends), sends)
			}
			pointerBody, pointerErr := os.ReadFile(taskreport.TaskReportPointerPath(f.sd, "worker"))
			if tc.prior {
				// The rollback must stand while the lifecycle lock is held:
				// the prior pointer and the prior last-report file survive,
				// and whatever the successor published right after the
				// release is not overwritten by this dispatch.
				var pointer map[string]any
				if err := json.Unmarshal(pointerBody, &pointer); err != nil {
					t.Fatalf("pointer after rollback unreadable: %v (%s)", err, pointerBody)
				}
				report, _ := pointer["task_report"].(string)
				if want := "worker-next.md"; !tc.successor || !strings.HasSuffix(report, want) {
					t.Fatalf("task_report=%q want the successor's report %q (rollback must precede the lock release)", report, want)
				}
				last, err := os.ReadFile(filepath.Join(f.sd, "last-report-worker"))
				if err != nil || string(last) != "task-report-worker-prev.md\n" {
					t.Fatalf("last-report after rollback=%q err=%v want the prior file unchanged", last, err)
				}
			} else if !os.IsNotExist(pointerErr) {
				t.Fatalf("task pointer written or not restored: %v", pointerErr)
			}
			state := ompCoreBinding(t, f.sd)
			if state.RecoveryPending != tc.wantMark {
				t.Fatalf("recovery mark=%v want %v", state.RecoveryPending, tc.wantMark)
			}
			if tc.wantMark && (state.LaunchModel != "" || state.ModelState != "" || state.EffectiveAtLaunch != "") {
				t.Fatalf("the expired sample attached model state anyway: %+v", state)
			}
			if tc.wantBase && (state.LaunchModel != "fixture/model" || state.ModelState != "reported" || state.EffectiveAtLaunch != "high") {
				t.Fatalf("the confirmed recovery did not persist its baseline across the ceiling: %+v", state)
			}
		})
	}
}

// useInProcessHcFake answers this fixture's hc calls in-process from the
// fakecli script recorded beside it (GitHub #62 round-4, Linux receipts:
// fakecli's fake is a re-execution of the test binary, and on a loaded
// runner that process startup — not the bounded call itself — consumed the
// real wall window a fixture-simulated budget gave the pre-milestone
// reads). The real hc client, capability parsing and hc backend stay on the
// path, and the rule semantics mirror fakecli.Main: ordered exact or prefix
// matches, one counter per identical argv, stdout and stderr bytes, exit
// codes and wait files bounded by the call context. The call is logged,
// with its start stamp, before any wait, so clocks, call counters and send
// inspections keep the same view as with re-executed fakes. Every call
// also appends one fakeCallOutcome line (answered, cancelled or capped)
// to <call-log>.outcomes, which the in-flight oracle below reads. The script
// reloads on every call because the fixture's setGetRecords rewrites it
// between install and dispatch, exactly as the re-executed fake reads it
// at each process start.
func (f *ompCoreFixture) useInProcessHcFake(t *testing.T) {
	t.Helper()
	body, err := os.ReadFile(filepath.Join(f.bin, "hc.json"))
	if err != nil {
		t.Fatal(err)
	}
	var cfg struct {
		Log   string         `json:"log"`
		Rules []fakecli.Rule `json:"rules"`
	}
	if err := json.Unmarshal(body, &cfg); err != nil || cfg.Log == "" {
		t.Fatalf("fake hc script unreadable: %v", err)
	}
	for _, rule := range cfg.Rules {
		if rule.AnyArgs || rule.Signal != "" || rule.Delay > 0 {
			t.Fatalf("unsupported in-process hc rule: %+v", rule)
		}
	}
	logFile, err := os.OpenFile(cfg.Log, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	starts, err := os.OpenFile(cfg.Log+".starts", os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	outcomes, err := os.OpenFile(cfg.Log+".outcomes", os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	numbers := map[string]int{}
	loadRules := func() []fakecli.Rule {
		body, err := os.ReadFile(filepath.Join(f.bin, "hc.json"))
		if err != nil {
			t.Fatal(err)
		}
		var current struct {
			Log   string         `json:"log"`
			Rules []fakecli.Rule `json:"rules"`
		}
		// The fixture scripts rewrites (setGetRecords) replace the config
		// between install and dispatch, so the rules reload per call; the
		// call-log path never moves.
		if err := json.Unmarshal(body, &current); err != nil || current.Log != cfg.Log {
			t.Fatal("fake hc script rewritten incompatibly")
		}
		for _, rule := range current.Rules {
			if rule.AnyArgs || rule.Signal != "" || rule.Delay > 0 {
				t.Fatalf("unsupported in-process hc rule: %+v", rule)
			}
		}
		return current.Rules
	}
	oldServices := newDispatchServices
	t.Cleanup(func() {
		newDispatchServices = oldServices
		_ = logFile.Close()
		_ = starts.Close()
		_ = outcomes.Close()
	})
	newDispatchServices = func(env platform.Env) transport.Services {
		if env.Get("SOHO_TRANSPORT") != "hc" {
			t.Fatal("the in-process hc fake requires transport=hc")
		}
		client := hc.New(env)
		client.Launch = func(ctx context.Context, _ platform.Env, argv ...string) platform.RunResult {
			mu.Lock()
			line, err := json.Marshal(fakecli.Call{Argv: argv, Cwd: f.root})
			if err != nil {
				mu.Unlock()
				t.Fatal(err)
			}
			if _, err := logFile.Write(append(line, '\n')); err != nil {
				mu.Unlock()
				t.Fatal(err)
			}
			started := time.Now().UnixNano()
			fmt.Fprintf(starts, "%d\n", started)
			numbers[strings.Join(argv, "\x00")]++
			call := numbers[strings.Join(argv, "\x00")]
			writeOutcome := func(result, reason string, code int) {
				body, err := json.Marshal(fakeCallOutcome{Argv: append([]string(nil), argv...), Call: call, Started: started, At: time.Now().UnixNano(), Result: result, Reason: reason, Code: code})
				mu.Lock()
				defer mu.Unlock()
				if err == nil {
					_, err = outcomes.Write(append(body, '\n'))
				}
				if err != nil {
					t.Errorf("in-process fake hc outcome log: %v", err)
				}
			}
			// Like a re-executed fake, the call is recorded before any
			// answer; a caller whose context already ran out kills the
			// child, so the answer is lost and the result is a timeout —
			// a timed-out call still shows up in the call log the fixture
			// clock and the call-index gates read.
			expired := ctx.Err() != nil
			rules := loadRules()
			var matched *fakecli.Rule
			for i, rule := range rules {
				prefixed := rule.ArgvPrefix && len(argv) >= len(rule.Argv) && slices.Equal(argv[:len(rule.Argv)], rule.Argv)
				if (prefixed || slices.Equal(argv, rule.Argv)) && (rule.Call == 0 || rule.Call == call) {
					matched = &rules[i]
					break
				}
			}
			code, stdout, stderr, waitFile := 127, "", "fakecli: no rule\n", ""
			if matched != nil {
				code = matched.Code
				stdout = matched.Stdout + string(matched.StdoutBytes)
				stderr = matched.Stderr + string(matched.StderrBytes)
				waitFile = matched.WaitFile
			}
			mu.Unlock()
			if expired {
				writeOutcome("cancelled", ctx.Err().Error(), 0)
				return platform.RunResult{TimedOut: errors.Is(ctx.Err(), context.DeadlineExceeded), Error: ctx.Err().Error()}
			}
			if waitFile != "" {
				cap := time.NewTimer(60 * time.Second) // fakecli's wait-file cap
				defer cap.Stop()
				tick := time.NewTicker(2 * time.Millisecond)
				defer tick.Stop()
			waiting:
				for {
					if _, err := os.Stat(waitFile); err == nil {
						break waiting
					}
					select {
					case <-ctx.Done():
						writeOutcome("cancelled", ctx.Err().Error(), 0)
						return platform.RunResult{TimedOut: errors.Is(ctx.Err(), context.DeadlineExceeded), Error: ctx.Err().Error()}
					case <-cap.C:
						gone := 124
						writeOutcome("capped", "wait-file cap", gone)
						return platform.RunResult{Status: &gone, Stderr: fmt.Sprintf("fakecli: wait file %s: timeout\n", waitFile)}
					case <-tick.C:
					}
				}
			}
			writeOutcome("answered", "", code)
			return platform.RunResult{Status: &code, Stdout: stdout, Stderr: stderr}
		}
		return hcbackend.NewWithClient(env, client)
	}
}

// fakeCallOutcome is one line of the in-process fake's outcome log written
// beside its call log: how a call it took ended (answered, cancelled by the
// caller's context, or capped by the wait-file limit), the per-argv call
// number, and the call's start and end stamps in ns. The ceiling fixture's
// in-flight oracle uses it to distinguish the answered late identity reply
// from a cancellation that produced the same public result (GitHub #62
// review gh62-rev-8-20261204T132338 F1).
type fakeCallOutcome struct {
	Argv    []string `json:"argv"`
	Call    int      `json:"call"`
	Started int64    `json:"started_ns"`
	At      int64    `json:"at_ns"`
	Result  string   `json:"result"`
	Reason  string   `json:"reason,omitempty"`
	Code    int      `json:"code"`
}

func readFakeCallOutcomes(t *testing.T, path string) []fakeCallOutcome {
	t.Helper()
	file, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	var out []fakeCallOutcome
	scanner := bufio.NewScanner(file)
	for scanner.Scan() {
		var outcome fakeCallOutcome
		if err := json.Unmarshal(scanner.Bytes(), &outcome); err != nil {
			t.Fatalf("fake hc outcome %q: %v", scanner.Text(), err)
		}
		out = append(out, outcome)
	}
	if err := scanner.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}
