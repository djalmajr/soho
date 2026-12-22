package wait

// SOH-588: the bounded push of a stopped worker. One test per row of the
// card's "Input and response" table, on the hcWakeFixture pattern (roster,
// fake hc, fake clock, the send argv and text asserted on hcCalls), with
// collabFixture for the active-collaboration guard.

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/djalmajr/soho/internal/collaboration"
	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/testutil/fakecli"
	"github.com/djalmajr/soho/internal/transport"
)

const (
	// hcNudgeScreen is the screen the fixture's hc read rules return; the
	// stable-screen marker the tests pre-write hashes it.
	hcNudgeScreen = "command output"
	// hcNudgeSendOK is the started SendResult the fake hc answers a push.
	hcNudgeSendOK = `{"turn":8,"started":true}`
)

// nudgeGuardRules are the read-only capability probes the hc backend runs
// before a guarded send — the same fixtures wait_hc_test.go keeps.
func nudgeGuardRules() []fakecli.Rule {
	return []fakecli.Rule{
		{Argv: []string{"send", "--help"}, Stdout: hcWaitGuardHelp},
		{Argv: []string{"schema", "--json"}, Stdout: hcWaitGuardSchema},
	}
}

// nudgeSendRule is the terminal send the push goes through — to the roster
// row's terminal address (p0a in the fixture), never to the agent name (the
// 1st-review fix F1).
func nudgeSendRule() fakecli.Rule {
	return fakecli.Rule{Argv: []string{"send", "--if", "idle", "--json", "--", "p0a"}, ArgvPrefix: true, Stdout: hcNudgeSendOK}
}

// newNudgeFixture is the hcWakeFixture the push tests share: reportMode
// "pointer" (the report path known, the file absent), the active task marker
// dispatch writes, and the stable-screen and idle-since markers a working
// poll leaves behind — with a `since` old enough for the default
// nudge_idle_seconds at the first idle poll. The tests install the fake hc
// themselves (installNudgeHc), so their rules can name the report path.
func newNudgeFixture(t *testing.T) *hcWakeFixture {
	t.Helper()
	f := newHcWakeFixture(t, "1", "pointer")
	if err := os.WriteFile(filepath.Join(f.sd, "task-worker"), []byte("implementer: SOH-588 nudge\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	hash := strconv.FormatUint(uint64(CksumField(hcNudgeScreen)), 10)
	since := time.Unix(1700000000, 0).Add(-2 * time.Minute).Unix()
	if err := os.WriteFile(filepath.Join(f.sd, "wait", "worker.screen"), []byte(hash+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.sd, "wait", "worker.since"), []byte(strconv.FormatInt(since, 10)+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return f
}

// installNudgeHc installs the fixture's fake hc: the read-only guard probes,
// the test's rules and the wake rule.
func (f *hcWakeFixture) installNudgeHc(t *testing.T, rules ...fakecli.Rule) {
	t.Helper()
	all := append(nudgeGuardRules(), rules...)
	all = append(all, fakecli.Rule{Argv: []string{"wait", "worker"}, ArgvPrefix: true, Stdout: hcWakeWaitTurn(7)})
	f.installHc(t, all...)
}

// nudgeSends returns the terminal send calls in order — the read-only
// `send --help` capability probe excluded.
func nudgeSends(t *testing.T, f *hcWakeFixture) []fakecli.Call {
	t.Helper()
	var sends []fakecli.Call
	for _, c := range f.hcCalls(t) {
		if len(c.Argv) > 1 && c.Argv[0] == "send" && c.Argv[1] != "--help" {
			sends = append(sends, c)
		}
	}
	return sends
}

func nudgeFriction(t *testing.T, f *hcWakeFixture) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(f.base, "friction.log"))
	if err != nil {
		if os.IsNotExist(err) {
			return ""
		}
		t.Fatal(err)
	}
	return string(data)
}

func nudgeCounter(t *testing.T, f *hcWakeFixture) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(f.sd, "wait", "worker.nudges"))
	if err != nil {
		if os.IsNotExist(err) {
			return ""
		}
		t.Fatal(err)
	}
	return string(data)
}

// nudgeCounterFields reads the per-task wait-file record: the task key, the
// accepted count, the once-per-task refusal flag and the unix second of the
// last accepted send (amendment 1).
func nudgeCounterFields(t *testing.T, f *hcWakeFixture) (task string, count int, refused string, lastSend int64) {
	t.Helper()
	raw := nudgeCounter(t, f)
	if raw == "" {
		t.Fatal("the nudges wait-file is absent")
	}
	parts := strings.Split(strings.TrimRight(raw, "\n"), "\t")
	if len(parts) != 4 {
		t.Fatalf("nudges marker %q, want the task, count, refusal flag and last-send fields", raw)
	}
	n, err := strconv.Atoi(parts[1])
	if err != nil {
		t.Fatalf("nudges count %q: %v", parts[1], err)
	}
	seconds, err := strconv.ParseInt(parts[3], 10, 64)
	if err != nil {
		t.Fatalf("nudges last-send %q: %v", parts[3], err)
	}
	return parts[0], n, parts[2], seconds
}

// nudgeSendFakeSeconds returns the fake-clock second of each terminal send:
// the fixture's clock advances one fake second per `get worker` call, so the
// second of a send is the number of those calls that precede it. The
// read-only `send --help` capability probe is not terminal input.
func nudgeSendFakeSeconds(t *testing.T, f *hcWakeFixture) []int {
	t.Helper()
	var seconds []int
	gets := 0
	for _, c := range f.hcCalls(t) {
		if len(c.Argv) == 3 && c.Argv[0] == "get" && c.Argv[1] == "worker" && c.Argv[2] == "--json" {
			gets++
			continue
		}
		if len(c.Argv) > 1 && c.Argv[0] == "send" && c.Argv[1] != "--help" {
			seconds = append(seconds, gets)
		}
	}
	return seconds
}

// writeReportAfterSend writes the report once the fake hc's call log shows
// the push send: the deterministic stand-in for the worker answering the
// nudge and delivering. The next probe's state read waits on the file, so
// the delivery is ordered against the loop without racing it.
func (f *hcWakeFixture) writeReportAfterSend(t *testing.T) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if calls, err := fakecli.ReadCalls(filepath.Join(f.bin, "hc.calls.jsonl")); err == nil {
			for _, c := range calls {
				if len(c.Argv) > 1 && c.Argv[0] == "send" && c.Argv[1] != "--help" {
					if err := os.MkdirAll(filepath.Dir(f.report), 0o700); err != nil {
						t.Error(err)
					}
					if err := os.WriteFile(f.report, []byte("Done: the work is done.\n"), 0o600); err != nil {
						t.Error(err)
					}
					return
				}
			}
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Error("the report writer never saw the push send")
}

// TestNudgePushesStoppedWorkerAndKeepsWatching is the table's first row: a
// worker stopped for nudge_idle_seconds with an active task and no report
// gets exactly one push — the fixed message through the hc idle-guarded
// send — and the wait keeps watching it instead of settling: the loop runs
// on until the wait's own timeout, on a worker back to working.
func TestNudgePushesStoppedWorkerAndKeepsWatching(t *testing.T) {
	f := newNudgeFixture(t)
	f.installNudgeHc(t,
		fakecli.Rule{Argv: []string{"get", "worker", "--json"}, Call: 1, Stdout: hcWakeIdle7},
		fakecli.Rule{Argv: []string{"get", "worker", "--json"}, Call: 2, Stdout: hcWakeIdle7},
		fakecli.Rule{Argv: []string{"get", "worker", "--json"}, Call: 3, Stdout: hcWakeIdle7},
		fakecli.Rule{Argv: []string{"get", "worker", "--json"}, Stdout: hcWakeWorking5},
		nudgeSendRule(),
	)
	code, out, stderr := f.runWait(t, true, 5*60*1000)
	sends := nudgeSends(t, f)
	if len(sends) != 1 {
		t.Fatalf("sends=%d (%#v), want exactly one push; out=%q stderr=%q", len(sends), sends, out, stderr)
	}
	// The 1st-review fix F1: the argv names the roster row's terminal
	// address (p0a), never the agent name.
	want := []string{"send", "--if", "idle", "--json", "--", "p0a", nudgeMessage(f.report)}
	if !equalArgv(sends[0].Argv, want) {
		t.Fatalf("send argv %#v, want %#v (the fixed message to the roster address with the report path)", sends[0].Argv, want)
	}
	if friction := nudgeFriction(t, f); !strings.Contains(friction, "nudged worker (1/2): no report at "+f.report) {
		t.Fatalf("friction log lacks the push warning: %q", friction)
	}
	if strings.Contains(out, `"status":"settled-no-report"`) {
		t.Fatalf("the wait settled instead of keeping the pushed worker watched: %q", out)
	}
	if code != 9 {
		t.Fatalf("code=%d, want the keep-watching timeout exit 9; out=%q", code, out)
	}
	task, count, refused, lastSend := nudgeCounterFields(t, f)
	if task != idleTask(f.sd, "worker", f.report) || count != 1 || refused != "0" || lastSend <= 0 {
		t.Fatalf("nudges record = (%q, %d, %q, %d), want the task key, count 1, no refusal and a last-send second", task, count, refused, lastSend)
	}
	f.assertNoHerdr(t)
}

// TestNudgeWorkerRespondsAndDeliversNudgesOne is the second row: the worker
// answers the first push and delivers its report — the settle is the normal
// done, and both the wait line and the metrics line carry nudges: 1.
func TestNudgeWorkerRespondsAndDeliversNudgesOne(t *testing.T) {
	f := newNudgeFixture(t)
	f.installNudgeHc(t,
		fakecli.Rule{Argv: []string{"get", "worker", "--json"}, Call: 1, Stdout: hcWakeIdle7},
		fakecli.Rule{Argv: []string{"get", "worker", "--json"}, Call: 2, Stdout: hcWakeIdle7},
		fakecli.Rule{Argv: []string{"get", "worker", "--json"}, Call: 3, Stdout: hcWakeIdle7},
		fakecli.Rule{Argv: []string{"get", "worker", "--json"}, Call: 4, WaitFile: f.report, Stdout: hcWakeWorking5},
		fakecli.Rule{Argv: []string{"get", "worker", "--json"}, Stdout: hcWakeIdle7},
		nudgeSendRule(),
	)
	f.env["SOHO_METRICS"] = "on"
	go f.writeReportAfterSend(t)
	code, out, stderr := f.runWait(t, true, 0)
	if code != 0 {
		t.Fatalf("code=%d out=%q stderr=%q, want a done wait", code, out, stderr)
	}
	if !strings.Contains(out, `"status":"done"`) {
		t.Fatalf("out=%q, want the done line", out)
	}
	if len(nudgeSends(t, f)) != 1 {
		t.Fatalf("sends=%d, want the one accepted push", len(nudgeSends(t, f)))
	}
	var done map[string]any
	for _, line := range strings.Split(out, "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		var m map[string]any
		if err := json.Unmarshal([]byte(line), &m); err == nil && m["status"] == "done" {
			done = m
		}
	}
	if done == nil {
		t.Fatalf("no done line in %q", out)
	}
	if done["nudges"] != float64(1) {
		t.Fatalf("done line nudges=%v, want 1: %q", done["nudges"], out)
	}
	metrics, err := os.ReadFile(filepath.Join(f.sd, "metrics.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	var metric map[string]any
	if err := json.Unmarshal([]byte(strings.TrimSpace(string(metrics))), &metric); err != nil {
		t.Fatalf("decode metrics line %q: %v", metrics, err)
	}
	if metric["nudges"] != float64(1) {
		t.Fatalf("metrics line nudges=%v, want 1: %q", metric["nudges"], metrics)
	}
	f.assertNoHerdr(t)
}

// TestNudgeSpentBudgetSettlesStalledAfterTwoNudges is the third row: two
// accepted pushes and the worker stopped again — the same settled-no-report
// settlement and exit 6, with the stalled-after cause and the count.
func TestNudgeSpentBudgetSettlesStalledAfterTwoNudges(t *testing.T) {
	f := newNudgeFixture(t)
	f.installNudgeHc(t,
		fakecli.Rule{Argv: []string{"get", "worker", "--json"}, Stdout: hcWakeIdle7},
		nudgeSendRule(),
	)
	code, out, stderr := f.runWait(t, true, 0)
	if code != 6 {
		t.Fatalf("code=%d out=%q stderr=%q, want the settled-no-report exit 6", code, out, stderr)
	}
	if len(nudgeSends(t, f)) != 2 {
		t.Fatalf("sends=%d, want the two accepted pushes", len(nudgeSends(t, f)))
	}
	if !strings.Contains(out, `"cause":"stalled after 2 nudges"`) || !strings.Contains(out, `"nudges":2`) {
		t.Fatalf("out=%q, want the stalled-after cause and nudges: 2", out)
	}
	friction := nudgeFriction(t, f)
	for _, want := range []string{
		"nudged worker (1/2): no report at " + f.report,
		"nudged worker (2/2): no report at " + f.report,
		"'worker' stalled after 2 nudges: no report at " + f.report,
	} {
		if !strings.Contains(friction, want) {
			t.Fatalf("friction log lacks %q: %q", want, friction)
		}
	}
	task, count, refused, lastSend := nudgeCounterFields(t, f)
	if task != idleTask(f.sd, "worker", f.report) || count != 2 || refused != "0" || lastSend <= 0 {
		t.Fatalf("nudges record = (%q, %d, %q, %d), want the task key, count 2, no refusal and a last-send second", task, count, refused, lastSend)
	}
	f.assertNoHerdr(t)
}

// TestNudgeMaxZeroKeepsTodaySettledNoReport is the fourth row: nudge_max=0
// disables the push — today's settled-no-report, exit 6, no message, no
// counter, no cause.
func TestNudgeMaxZeroKeepsTodaySettledNoReport(t *testing.T) {
	f := newNudgeFixture(t)
	f.installNudgeHc(t,
		fakecli.Rule{Argv: []string{"get", "worker", "--json"}, Stdout: hcWakeIdle7},
		nudgeSendRule(),
	)
	f.env["SOHO_NUDGE_MAX"] = "0"
	code, out, stderr := f.runWait(t, true, 0)
	if code != 6 || !strings.Contains(out, `"status":"settled-no-report"`) {
		t.Fatalf("code=%d out=%q stderr=%q, want today's settled-no-report exit 6", code, out, stderr)
	}
	if strings.Contains(out, "nudges") || strings.Contains(out, "stalled after") {
		t.Fatalf("out=%q, want no nudge fields with nudge_max=0", out)
	}
	if sends := nudgeSends(t, f); len(sends) != 0 {
		t.Fatalf("sends=%d, want none with nudge_max=0", len(sends))
	}
	if got := nudgeCounter(t, f); got != "" {
		t.Fatalf("nudges counter = %q, want none with nudge_max=0", got)
	}
	if friction := nudgeFriction(t, f); strings.Contains(friction, "nudged") || strings.Contains(friction, "stalled after") {
		t.Fatalf("friction log has a nudge warning with nudge_max=0: %q", friction)
	}
	f.assertNoHerdr(t)
}

// TestNudgeWorkingWorkerNeverPushed is the fifth row and the first guard: a
// working worker never reaches the settled case — no push, no settlement,
// the wait simply keeps waiting until its own timeout.
func TestNudgeWorkingWorkerNeverPushed(t *testing.T) {
	f := newNudgeFixture(t)
	f.installNudgeHc(t,
		fakecli.Rule{Argv: []string{"get", "worker", "--json"}, Stdout: hcWakeWorking5},
		nudgeSendRule(),
	)
	code, out, stderr := f.runWait(t, true, 5*60*1000)
	if code != 9 {
		t.Fatalf("code=%d out=%q stderr=%q, want the keep-watching timeout exit 9", code, out, stderr)
	}
	if strings.Contains(out, `"status":"settled-no-report"`) {
		t.Fatalf("out=%q, a working worker never settles", out)
	}
	if sends := nudgeSends(t, f); len(sends) != 0 {
		t.Fatalf("sends=%d (%#v), a working worker is never pushed", len(sends), sends)
	}
	if got := nudgeCounter(t, f); got != "" {
		t.Fatalf("nudges counter = %q, want none for a working worker", got)
	}
	f.assertNoHerdr(t)
}

// TestNudgeActiveCollaborationNeverPushed is the sixth row and the third
// guard: an agent with an active collaboration is diverted before the probe,
// so it never reaches the settled case — no push while the pane is owned by
// the collaboration, with every nudge condition standing for the agent.
func TestNudgeActiveCollaborationNeverPushed(t *testing.T) {
	f := newCollabFixture(t, collabFixtureOptions{workspaceID: "ws", policyMode: "policy"})
	report := filepath.Join(f.sd, "reports", "author.md")
	if err := os.MkdirAll(filepath.Dir(report), 0o700); err != nil {
		t.Fatal(err)
	}
	// The nudge's report shape: the pointer known, the report absent — plus
	// the active task marker. The collaboration still diverts before the
	// probe ever runs.
	if err := os.WriteFile(filepath.Join(f.sd, "last-report-author"), []byte(report+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.sd, "task-author"), []byte("implementer: collab nudge\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	f.seedAssignment(t)
	f.setPhase(t, collaboration.AwaitingOrchestrator, "queued")
	code, out, stderr := f.runWait(t, []string{"author"}, 2000)
	if code != 10 || !strings.Contains(out, `awaiting-orchestrator`) {
		t.Fatalf("code=%d out=%q stderr=%q, want the actionable collaboration exit 10", code, out, stderr)
	}
	assertNoKeysSent(t, f)
	if strings.Contains(out, `"status":"settled-no-report"`) {
		t.Fatalf("out=%q, the collaboration diverts before the settled case", out)
	}
	if _, err := os.Stat(filepath.Join(f.sd, "wait", "author.nudges")); !os.IsNotExist(err) {
		t.Fatalf("the active collaboration pushed the agent: %v", err)
	}
}

// TestNudgeOutsideRosterNeverPushed is the seventh row and the second guard:
// an agent the session roster does not know is never pushed — the
// settled-no-report of today goes out untouched.
func TestNudgeOutsideRosterNeverPushed(t *testing.T) {
	f := newNudgeFixture(t)
	f.installNudgeHc(t,
		fakecli.Rule{Argv: []string{"get", "worker", "--json"}, Stdout: hcWakeIdle7},
		nudgeSendRule(),
	)
	// The worker row leaves the roster: the agent is outside the session.
	if err := os.WriteFile(filepath.Join(f.sd, "agents.tsv"), []byte("other\tp0b\tclaude\timplementer\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	code, out, stderr := f.runWait(t, true, 0)
	if code != 6 || !strings.Contains(out, `"status":"settled-no-report"`) {
		t.Fatalf("code=%d out=%q stderr=%q, want today's settled-no-report exit 6", code, out, stderr)
	}
	if sends := nudgeSends(t, f); len(sends) != 0 {
		t.Fatalf("sends=%d (%#v), an agent outside the roster is never pushed", len(sends), sends)
	}
	if got := nudgeCounter(t, f); got != "" {
		t.Fatalf("nudges counter = %q, want none outside the roster", got)
	}
	f.assertNoHerdr(t)
}

// TestNudgeRefusedSendDoesNotConsumeBudget is the eighth row: a refused hc
// send — busy (the idle guard found the worker working) or blocked (a
// person's prompt) — consumes no budget; the push is retried on the next
// round and the warning is recorded once per task.
func TestNudgeRefusedSendDoesNotConsumeBudget(t *testing.T) {
	for _, tc := range []struct {
		name        string
		code        int
		stderr      string
		refusalWant string
	}{
		{name: "busy", code: 10, stderr: `{"error":{"kind":"status_mismatch","message":"the terminal is working"}}`},
		{name: "blocked", code: 9, stderr: `{"error":{"kind":"blocked","message":"worker is blocked"}}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newNudgeFixture(t)
			f.installNudgeHc(t,
				fakecli.Rule{Argv: []string{"get", "worker", "--json"}, Stdout: hcWakeIdle7},
				fakecli.Rule{Argv: []string{"send", "--if", "idle", "--json", "--", "p0a"}, ArgvPrefix: true, Call: 1, Code: tc.code, Stderr: tc.stderr},
				nudgeSendRule(),
			)
			code, out, stderrOut := f.runWait(t, true, 0)
			if code != 6 {
				t.Fatalf("code=%d out=%q stderr=%q, want the settled-no-report exit 6", code, out, stderrOut)
			}
			sends := nudgeSends(t, f)
			if len(sends) != 3 {
				t.Fatalf("sends=%d, want the one refusal plus the two accepted pushes", len(sends))
			}
			friction := nudgeFriction(t, f)
			if !strings.Contains(friction, "nudge of 'worker' was refused") {
				t.Fatalf("friction log lacks the refusal warning: %q", friction)
			}
			if n := strings.Count(friction, "nudge of 'worker' was refused"); n != 1 {
				t.Fatalf("the refusal warning fired %d times, want once per task: %q", n, friction)
			}
			for _, want := range []string{
				"nudged worker (1/2): no report at " + f.report,
				"nudged worker (2/2): no report at " + f.report,
			} {
				if !strings.Contains(friction, want) {
					t.Fatalf("friction log lacks %q: %q", want, friction)
				}
			}
			if !strings.Contains(out, `"cause":"stalled after 2 nudges"`) {
				t.Fatalf("out=%q, want the stalled-after cause once the budget is spent", out)
			}
			task, count, refused, lastSend := nudgeCounterFields(t, f)
			if task != idleTask(f.sd, "worker", f.report) || count != 2 || refused != "1" || lastSend <= 0 {
				t.Fatalf("nudges record = (%q, %d, %q, %d), want the task key, the two accepted pushes, the once-per-task refusal flag and a last-send second", task, count, refused, lastSend)
			}
			f.assertNoHerdr(t)
		})
	}
}

// TestNudgeFreshPartStagingFileHoldsThePush is the ninth row: a .part
// staging file touched within nudge_idle_seconds is the worker writing its
// report — the push waits. The same push goes out once the .part is stale.
func TestNudgeFreshPartStagingFileHoldsThePush(t *testing.T) {
	t.Run("fresh part holds the push", func(t *testing.T) {
		f := newNudgeFixture(t)
		f.installNudgeHc(t,
			fakecli.Rule{Argv: []string{"get", "worker", "--json"}, Stdout: hcWakeIdle7},
			nudgeSendRule(),
		)
		// The settled case re-validates with the two state reads that
		// precede the push evaluation, so the fake clock stands at
		// base+2m there: a .part touched 30 s before it is fresh.
		part := f.report + ".part"
		if err := os.MkdirAll(filepath.Dir(part), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(part, []byte("# partial report\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		// The .part stays fresh for the whole run (its mtime is ahead of the
		// fake clock): the worker is still writing, so the wait keeps
		// watching with no push and ends at its timeout instead of reporting
		// the settlement (review of the simplified slice, F1: the hold lasts
		// until the push is due).
		fresh := time.Unix(1700000000, 0).Add(time.Hour)
		if err := os.Chtimes(part, fresh, fresh); err != nil {
			t.Fatal(err)
		}
		code, out, stderr := f.runWait(t, true, float64((10*time.Minute)/time.Millisecond))
		if code != 9 || strings.Contains(out, `"status":"settled-no-report"`) {
			t.Fatalf("code=%d out=%q stderr=%q, want the wait to keep watching until its timeout (exit 9)", code, out, stderr)
		}
		if sends := nudgeSends(t, f); len(sends) != 0 {
			t.Fatalf("sends=%d (%#v), a fresh .part holds the push", len(sends), sends)
		}
		if got := nudgeCounter(t, f); got != "" {
			t.Fatalf("nudges counter = %q, want none while the .part is fresh", got)
		}
	})
	t.Run("a stale part does not hold the push", func(t *testing.T) {
		f := newNudgeFixture(t)
		f.installNudgeHc(t,
			fakecli.Rule{Argv: []string{"get", "worker", "--json"}, Stdout: hcWakeIdle7},
			nudgeSendRule(),
		)
		f.env["SOHO_NUDGE_MAX"] = "1"
		part := f.report + ".part"
		if err := os.MkdirAll(filepath.Dir(part), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(part, []byte("# abandoned staging\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		stale := time.Unix(1700000000, 0)
		if err := os.Chtimes(part, stale, stale); err != nil {
			t.Fatal(err)
		}
		code, out, stderr := f.runWait(t, true, 0)
		if code != 6 {
			t.Fatalf("code=%d out=%q stderr=%q, want the settled-no-report exit 6", code, out, stderr)
		}
		if sends := nudgeSends(t, f); len(sends) != 1 {
			t.Fatalf("sends=%d, want the push: a .part older than nudge_idle_seconds proves nothing", len(sends))
		}
		if !strings.Contains(out, `"cause":"stalled after 1 nudges"`) {
			t.Fatalf("out=%q, want the stalled-after cause of the spent budget", out)
		}
	})
}

// TestNudgePersistedCounterSharedAcrossWaits is the tenth row and the
// lifetime marker: the counter is a persisted wait-file keyed by the task,
// so a second wait over the same stalled task does not push again — the
// budget is shared, not per wait — and a new task starts at zero.
func TestNudgePersistedCounterSharedAcrossWaits(t *testing.T) {
	f := newNudgeFixture(t)
	f.installNudgeHc(t,
		fakecli.Rule{Argv: []string{"get", "worker", "--json"}, Stdout: hcWakeIdle7},
		nudgeSendRule(),
	)
	f.env["SOHO_NUDGE_MAX"] = "1"
	// The first wait (the foreground one): the push goes out once and,
	// the budget spent, the next stop settles it stalled. The budget must
	// outlast the polls that reach the push (SOH-616): the fake clock
	// advances one minute per poll and the send is bounded by the
	// remaining budget, so a 60s budget would already be spent when the
	// push comes due.
	code, out, stderr := f.runWait(t, true, 10*60*1000)
	if code != 6 || !strings.Contains(out, `"cause":"stalled after 1 nudges"`) {
		t.Fatalf("code=%d out=%q stderr=%q, want the stalled settlement exit 6 after the one push", code, out, stderr)
	}
	if len(nudgeSends(t, f)) != 1 {
		t.Fatalf("sends=%d, want the one push of the first wait", len(nudgeSends(t, f)))
	}
	// The second wait (the observer's place): the persisted counter says the
	// budget is spent — no second push, the settlement names the first one.
	code, out, stderr = f.runWait(t, true, 2*60*1000)
	if code != 6 {
		t.Fatalf("code=%d out=%q stderr=%q, want the settled-no-report exit 6", code, out, stderr)
	}
	if sends := nudgeSends(t, f); len(sends) != 1 {
		t.Fatalf("sends=%d, want the observer to honour the persisted counter (no new push)", len(sends))
	}
	if !strings.Contains(out, `"cause":"stalled after 1 nudges"`) || !strings.Contains(out, `"nudges":1`) {
		t.Fatalf("out=%q, want the stalled-after cause of the shared budget", out)
	}
	// A new task zeroes the counter: the pointer and the report move, and
	// the next wait pushes the new task again.
	newReport := filepath.Join(f.sd, "reports", "worker-next.md")
	if err := os.MkdirAll(filepath.Dir(newReport), 0o700); err != nil {
		t.Fatal(err)
	}
	pointer := `{"version":1,"task_report":` + jsonQuote(newReport) + `,"current":` + jsonQuote(newReport) + `,"history":[]}` + "\n"
	if err := os.WriteFile(filepath.Join(f.sd, "task-report-worker.json"), []byte(pointer), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.sd, "last-report-worker"), []byte(newReport+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.sd, "task-worker"), []byte("implementer: SOH-588 next task\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	code, out, stderr = f.runWait(t, true, 10*60*1000)
	if code != 6 || !strings.Contains(out, `"cause":"stalled after 1 nudges"`) {
		t.Fatalf("code=%d out=%q stderr=%q, want the new task's push then its stalled settlement exit 6", code, out, stderr)
	}
	sends := nudgeSends(t, f)
	if len(sends) != 2 {
		t.Fatalf("sends=%d, want the new task to push again (the old counter must not gate it)", len(sends))
	}
	task, count, refused, lastSend := nudgeCounterFields(t, f)
	if task != newReport || count != 1 || refused != "0" || lastSend <= 0 {
		t.Fatalf("nudges record = (%q, %d, %q, %d), want the new task keyed at count 1 with a last-send second", task, count, refused, lastSend)
	}
	f.assertNoHerdr(t)
}

// TestNudgeSpacingHoldsTheSecondPush is the amendment's new test: after an
// accepted send the worker does not count as stopped again until
// nudge_idle_seconds pass from that send — a round with the terminal still
// settled inside the window sends nothing, and after the window the second
// push goes out. This fixture's clock advances one fake second per `get
// worker` call, so the spacing is measured in the calls between the sends:
// the default 90-second threshold spans dozens of hold rounds.
func TestNudgeSpacingHoldsTheSecondPush(t *testing.T) {
	f := newNudgeFixture(t)
	f.installNudgeHc(t,
		fakecli.Rule{Argv: []string{"get", "worker", "--json"}, Stdout: hcWakeIdle7},
		nudgeSendRule(),
	)
	base := time.Unix(1700000000, 0)
	oldNow, oldOut, oldErr, oldFriction := platform.Now, platform.Stdout, platform.Stderr, frictionLogFile
	var out, stderr bytes.Buffer
	platform.Stdout, platform.Stderr = &out, &stderr
	SetFrictionLogFile(filepath.Join(f.base, "friction.log"))
	platform.Now = func() time.Time {
		return base.Add(time.Duration(f.getPolls(t)) * time.Second)
	}
	t.Cleanup(func() {
		platform.Now, platform.Stdout, platform.Stderr = oldNow, oldOut, oldErr
		SetFrictionLogFile(oldFriction)
	})
	// The fixture's `since` marker (2 fake minutes before the start) is old
	// enough for the first push at the first poll. The 120-fake-second
	// budget ends the wait in the timeout: the second push lands around fake
	// second 94 and the spent budget's settlement would need the window after
	// it, which the budget never reaches.
	code := WaitFor([]string{"worker"}, f.sd, f.ctx, f.env, 120*1000, false, f.base)
	platform.Stdout, platform.Stderr = oldOut, oldErr
	if code != 9 {
		t.Fatalf("code=%d out=%q stderr=%q, want the keep-watching timeout exit 9", code, out.String(), stderr.String())
	}
	if len(nudgeSends(t, f)) != 2 {
		t.Fatalf("sends=%d, want the two accepted pushes spaced by nudge_idle_seconds", len(nudgeSends(t, f)))
	}
	seconds := nudgeSendFakeSeconds(t, f)
	if len(seconds) != 2 || seconds[1]-seconds[0] < 90 {
		t.Fatalf("send fake seconds = %v, want the second push at least nudge_idle_seconds (90) after the first — a round inside the window must send nothing", seconds)
	}
	if strings.Contains(out.String(), `"status":"settled-no-report"`) {
		t.Fatalf("out=%q, the spacing rounds must not settle: the budget is not spent", out.String())
	}
	friction := nudgeFriction(t, f)
	for _, want := range []string{
		"nudged worker (1/2): no report at " + f.report,
		"nudged worker (2/2): no report at " + f.report,
	} {
		if !strings.Contains(friction, want) {
			t.Fatalf("friction log lacks %q: %q", want, friction)
		}
	}
	f.assertNoHerdr(t)
}

// jsonQuote renders s as a JSON string literal for the hand-built pointer.
func jsonQuote(s string) string {
	data, err := json.Marshal(s)
	if err != nil {
		panic(err)
	}
	return string(data)
}

// TestNudgeAndCapacityContinueTargetTheRosterAddress is the 1st-review fix
// F1's test: both neutral sends wait makes — the stalled-worker push and the
// provider-capacity continue — go to the terminal address recorded in the
// roster row, never to the agent name. The nudge fixture records the worker
// at pane p0a; the capacity fixture records it at terminal t7. Every send
// argv must carry the row's address; the name is never the target.
func TestNudgeAndCapacityContinueTargetTheRosterAddress(t *testing.T) {
	t.Run("the nudge push", func(t *testing.T) {
		f := newNudgeFixture(t)
		f.installNudgeHc(t,
			fakecli.Rule{Argv: []string{"get", "worker", "--json"}, Stdout: hcWakeIdle7},
			nudgeSendRule(),
			// The name-target rule answers the pre-fix send so the argv
			// assertion below — never the fixture — decides the outcome.
			fakecli.Rule{Argv: []string{"send", "--if", "idle", "--json", "--", "worker"}, ArgvPrefix: true, Stdout: hcNudgeSendOK},
		)
		code, out, stderr := f.runWait(t, true, 0)
		if code != 6 {
			t.Fatalf("code=%d out=%q stderr=%q, want the settled-no-report exit 6", code, out, stderr)
		}
		sends := nudgeSends(t, f)
		if len(sends) != 2 {
			t.Fatalf("sends=%d, want the two accepted pushes", len(sends))
		}
		for i, s := range sends {
			if len(s.Argv) < 6 || s.Argv[5] != "p0a" {
				t.Fatalf("send %d argv %#v, want the roster address p0a as the target, never the name", i, s.Argv)
			}
		}
		f.assertNoHerdr(t)
	})
	t.Run("the capacity continue", func(t *testing.T) {
		base := t.TempDir()
		sd := filepath.Join(base, "state", "sX")
		bin := filepath.Join(base, "bin")
		for _, dir := range []string{filepath.Join(sd, "wait"), filepath.Join(base, "home")} {
			if err := os.MkdirAll(dir, 0o700); err != nil {
				t.Fatal(err)
			}
		}
		// The roster row records the worker at terminal t7 — the address
		// the continue must target, distinct from the agent name.
		if err := os.WriteFile(filepath.Join(sd, "agents.tsv"), []byte("# name\tpane\tkind\trole\tfamily\tcreated_pane\tcwd\tstarted\tmodel\tapprovals\troles\tlane\nworker\tt7\tcodex\timplementer\topenai\t1\t\t\tgpt-5\ttask\timplementer\t\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		report := filepath.Join(sd, "reports", "worker.md")
		if err := os.WriteFile(filepath.Join(sd, "last-report-worker"), []byte(report+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := fakecli.Install(t, bin, "hc", []fakecli.Rule{
			{Argv: []string{"get", "t1", "--json"}, ArgvPrefix: true, Stdout: hcWaitCaller},
			{Argv: []string{"get", "worker", "--json"}, ArgvPrefix: true, Stdout: hcWaitWorker},
			{Argv: []string{"read", "worker", "--lines", "0", "--json"}, ArgvPrefix: true, Stdout: hcWaitReadRecord},
			{Argv: []string{"read", "worker", "--lines", "40", "--json"}, ArgvPrefix: true, Stdout: hcWaitReadRecord},
			{Argv: []string{"send", "--help"}, Stdout: hcWaitGuardHelp},
			{Argv: []string{"schema", "--json"}, Stdout: hcWaitGuardSchema},
			{Argv: []string{"get", "t7", "--json"}, ArgvPrefix: true, Stdout: hcWaitWorker},
			{Argv: []string{"send", "--if", "idle", "--json", "--", "t7"}, ArgvPrefix: true, Stdout: hcNudgeSendOK},
			// The name-target rule answers the pre-fix send so the argv
			// assertion below — never the fixture — decides the outcome.
			{Argv: []string{"send", "--if", "idle", "--json", "--", "worker"}, ArgvPrefix: true, Stdout: hcNudgeSendOK},
		}); err != nil {
			t.Fatal(err)
		}
		if _, err := fakecli.Install(t, bin, "herdr", nil); err != nil {
			t.Fatal(err)
		}
		env := platform.Env{
			"PATH": bin, "HOME": filepath.Join(base, "home"), "USERPROFILE": filepath.Join(base, "home"),
			"TMPDIR": base, "SOHO_DIR": filepath.Join(base, "state"),
			"SOHO_FAKECLI_CONFIG": bin,
			"SOHO_TRANSPORT":      "hc", "HC_TERMINAL_ID": "t1",
			"SOHO_PROVIDER_RETRIES": "1", "SOHO_PROVIDER_RETRY_DELAY": "0",
		}
		ctx := &core.Config{Entries: map[string]core.ConfigEntry{}}
		fixed := time.Unix(2_000_000_000, 0)
		oldNow, oldOut, oldErr, oldFriction := platform.Now, platform.Stdout, platform.Stderr, frictionLogFile
		var out, stderr bytes.Buffer
		platform.Stdout, platform.Stderr = &out, &stderr
		SetFrictionLogFile(filepath.Join(base, "friction.log"))
		platform.Now = func() time.Time { return fixed }
		t.Cleanup(func() {
			platform.Now, platform.Stdout, platform.Stderr = oldNow, oldOut, oldErr
			SetFrictionLogFile(oldFriction)
		})
		// Probe 1 records the provider target, probe 2 the capacity-at
		// marker, probe 3 sends the continue (the wait_hc fixture's flow).
		for i := 0; i < 3; i++ {
			if got := ProbeAgent(sd, "worker", "", ctx, env); got != "working" {
				t.Fatalf("probe %d = %q, want working (provider marker, capacity-at marker, then the sent continue)", i+1, got)
			}
		}
		calls, err := fakecli.ReadCalls(filepath.Join(bin, "hc.calls.jsonl"))
		if err != nil {
			t.Fatal(err)
		}
		sends := 0
		for _, c := range calls {
			if len(c.Argv) > 1 && c.Argv[0] == "send" && c.Argv[1] != "--help" {
				sends++
				if len(c.Argv) < 6 || c.Argv[5] != "t7" {
					t.Fatalf("continue argv %#v, want the roster address t7 as the target, never the name", c.Argv)
				}
			}
		}
		if sends != 1 {
			t.Fatalf("sends=%d, want the one continue", sends)
		}
		if got, err := os.ReadFile(filepath.Join(sd, "wait", "worker.capacity-retries")); err != nil || string(got) != "1\n" {
			t.Fatalf("capacity-retries=%q err=%v, want the accepted continue counted", got, err)
		}
		if _, err := os.Stat(filepath.Join(bin, "herdr.calls.jsonl")); !os.IsNotExist(err) {
			t.Fatal("herdr was called under transport=hc")
		}
	})
}

// blockingNudgeRuntime is the fake transport of the concurrency test: Send
// signals its arrival on a buffered channel and then blocks until the test
// closes the proceed channel, so the test controls the interleaving — the
// first wait sits inside the push, holding the per-agent lock, while the
// second evaluates.
type blockingNudgeRuntime struct {
	transport.Transport
	arrived chan struct{}
	proceed chan struct{}
	mu      sync.Mutex
	targets []string
}

// Read answers the settlement's recent-screen read with an empty screen.
func (r *blockingNudgeRuntime) Read(context.Context, transport.Target, transport.Read, transport.Call) transport.Reply[string] {
	return transport.Reply[string]{Valid: true}
}

func (r *blockingNudgeRuntime) Send(_ context.Context, target transport.Target, _ transport.Send, _ transport.Call) transport.Reply[string] {
	r.arrived <- struct{}{}
	<-r.proceed
	r.mu.Lock()
	r.targets = append(r.targets, target.ID)
	r.mu.Unlock()
	return transport.Reply[string]{Valid: true}
}

// TestNudgeConcurrentWaitsSendExactlyOne is the 1st-review fix F2's test:
// two waits sharing the budget evaluate the same stalled worker together —
// the reviewer's TestReviewConcurrentNudge interleaving, with the barrier in
// the fake transport. The first wait holds <state>/wait/<agent>.nudges.lock
// from the counter read through the send and the write; the second finds the
// lock held, pushes nothing this round and keeps watching. Exactly one send
// goes out and the persisted counter carries it.
func TestNudgeConcurrentWaitsSendExactlyOne(t *testing.T) {
	sd := t.TempDir()
	if err := os.MkdirAll(filepath.Join(sd, "wait"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sd, "agents.tsv"), []byte("worker\tp0a\tclaude\timplementer\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sd, "task-worker"), []byte("implementer: SOH-588 nudge\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sd, "wait", "worker.since"), []byte(strconv.FormatInt(time.Now().Unix()-200, 10)+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	oldFriction := frictionLogFile
	SetFrictionLogFile(filepath.Join(t.TempDir(), "friction.log"))
	oldOut, oldErr := platform.Stdout, platform.Stderr
	var out, stderr bytes.Buffer
	platform.Stdout, platform.Stderr = &out, &stderr
	t.Cleanup(func() {
		SetFrictionLogFile(oldFriction)
		platform.Stdout, platform.Stderr = oldOut, oldErr
	})
	// The budget is one: the second wait must find it spent, never push.
	env := platform.Env{"SOHO_NUDGE_MAX": "1"}
	ctx := &core.Config{Entries: map[string]core.ConfigEntry{}}
	r := &blockingNudgeRuntime{arrived: make(chan struct{}, 2), proceed: make(chan struct{})}
	svc := transport.Services{Runtime: r}
	report := filepath.Join(sd, "report.md")
	type nudgeResult struct {
		push    bool
		stalled int
		hold    bool
	}
	doneA, doneB := make(chan nudgeResult, 1), make(chan nudgeResult, 1)
	// The first wait reads the counter, decides the push and enters Send —
	// holding the lock across the whole sequence.
	go func() {
		p, s, h, _ := nudgeAtSettlement(sd, "worker", report, "task", ctx, env, svc, time.Now().Add(time.Minute))
		doneA <- nudgeResult{p, s, h}
	}()
	<-r.arrived
	// The second wait evaluates while the first is mid-push.
	go func() {
		p, s, h, _ := nudgeAtSettlement(sd, "worker", report, "task", ctx, env, svc, time.Now().Add(time.Minute))
		doneB <- nudgeResult{p, s, h}
	}()
	// Its result is collected here: the lock turns it away at once, so
	// the receive fires without releasing the first wait.
	var resB nudgeResult
	bTimedOut := false
	select {
	case resB = <-doneB:
		// The lock turned the second wait away: no second read of the
		// counter, no second send.
	case <-time.After(10 * time.Second):
		// Without the lock the second wait would still be blocked inside
		// Send here, past the counter read — the assertions below catch
		// the duplicate push.
		bTimedOut = true
	}
	close(r.proceed)
	resA := <-doneA
	if bTimedOut {
		// The second wait was mid-Send when the run timed out; the
		// release above let it finish.
		resB = <-doneB
	}
	r.mu.Lock()
	targets := append([]string(nil), r.targets...)
	r.mu.Unlock()
	if len(targets) != 1 {
		t.Fatalf("sends=%d (%v), want exactly one send for the task before either wait wrote the counter", len(targets), targets)
	}
	if targets[0] != "p0a" {
		t.Fatalf("send target %q, want the roster address p0a", targets[0])
	}
	if !resA.push || resA.stalled != 0 || resA.hold {
		t.Fatalf("first wait = %+v, want the push (its send was accepted)", resA)
	}
	if resB.push || resB.stalled != 0 || !resB.hold {
		t.Fatalf("second wait = %+v, want hold (no push this round; it keeps watching)", resB)
	}
	count, refused, lastSend := nudgeState(sd, "worker", "task")
	if count != 1 || refused || lastSend <= 0 {
		t.Fatalf("nudges record = (%d, %v, %d), want count 1, no refusal and a last-send second", count, refused, lastSend)
	}
	// The lock is released with the push: the next wait can take it.
	if _, err := os.Stat(filepath.Join(sd, "wait", "worker.nudges.lock")); !os.IsNotExist(err) {
		t.Fatalf("the nudge lock outlived the push: %v", err)
	}
}

// TestNudgeInvalidConfigWarnsAndDefaults is the 1st-review fix F3's test on
// both config paths: an invalid nudge_max or nudge_idle_seconds value — from
// the project config file or from its SOHO_NUDGE_* environment variable,
// which core.Cfg reads first — warns once per wait run through core.Warn
// (friction log and stderr) and the default stands.
func TestNudgeInvalidConfigWarnsAndDefaults(t *testing.T) {
	t.Run("the config file", func(t *testing.T) {
		f := newNudgeFixture(t)
		f.installNudgeHc(t,
			fakecli.Rule{Argv: []string{"get", "worker", "--json"}, Stdout: hcWakeIdle7},
			nudgeSendRule(),
			// The name-target rule answers the pre-fix send so the warning
			// assertion below — never the fixture — decides the outcome.
			fakecli.Rule{Argv: []string{"send", "--if", "idle", "--json", "--", "worker"}, ArgvPrefix: true, Stdout: hcNudgeSendOK},
		)
		// The invalid value arrives through a real config file read by the
		// real loader: an empty skill dir keeps the defaults layer out and
		// the fixture env keeps the user layer empty.
		f.env["SOHO_SKILL_DIR"] = t.TempDir()
		root := t.TempDir()
		if err := os.MkdirAll(filepath.Join(root, ".agents"), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, ".agents", "soho.conf"), []byte("nudge_max=abc\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		loaded := core.LoadConfig(f.env, root)
		loaded.Entries["settled_grace"] = core.ConfigEntry{Value: "0", Source: "project"}
		f.ctx = &loaded
		// The warning is once per wait run; clearing the pair this test
		// uses keeps a re-run inside one process observable.
		delete(nudgeConfigWarned, "nudge_max\x00abc")
		code, out, stderrOut := f.runWait(t, true, 0)
		if code != 6 {
			t.Fatalf("code=%d out=%q stderr=%q, want the settled-no-report exit 6", code, out, stderrOut)
		}
		if sends := nudgeSends(t, f); len(sends) != 2 {
			t.Fatalf("sends=%d, want the two pushes the default nudge_max 2 allows", len(sends))
		}
		const want = "invalid value 'abc' for nudge_max; using the default 2"
		if n := strings.Count(nudgeFriction(t, f), want); n != 1 {
			t.Fatalf("the configuration warning fired %d times, want once per wait run: %q", n, nudgeFriction(t, f))
		}
		if !strings.Contains(stderrOut, "soho: warning: "+want) {
			t.Fatalf("stderr lacks the configuration warning: %q", stderrOut)
		}
	})
	t.Run("the environment variable", func(t *testing.T) {
		f := newNudgeFixture(t)
		f.installNudgeHc(t,
			fakecli.Rule{Argv: []string{"get", "worker", "--json"}, Stdout: hcWakeIdle7},
			nudgeSendRule(),
			// The name-target rule answers the pre-fix send so the warning
			// assertion below — never the fixture — decides the outcome.
			fakecli.Rule{Argv: []string{"send", "--if", "idle", "--json", "--", "worker"}, ArgvPrefix: true, Stdout: hcNudgeSendOK},
		)
		f.env["SOHO_NUDGE_IDLE_SECONDS"] = "abc"
		delete(nudgeConfigWarned, "nudge_idle_seconds\x00abc")
		code, out, stderrOut := f.runWait(t, true, 0)
		if code != 6 {
			t.Fatalf("code=%d out=%q stderr=%q, want the settled-no-report exit 6", code, out, stderrOut)
		}
		if sends := nudgeSends(t, f); len(sends) != 2 {
			t.Fatalf("sends=%d, want the two pushes the default nudge_idle_seconds 90 allows", len(sends))
		}
		const want = "invalid value 'abc' for nudge_idle_seconds; using the default 90"
		if n := strings.Count(nudgeFriction(t, f), want); n != 1 {
			t.Fatalf("the configuration warning fired %d times, want once per wait run: %q", n, nudgeFriction(t, f))
		}
		if !strings.Contains(stderrOut, "soho: warning: "+want) {
			t.Fatalf("stderr lacks the configuration warning: %q", stderrOut)
		}
	})
}

// TestNudgeConfigReadersMatchConfigValidation is the 2nd review's F1: the
// readers accept exactly what config set accepts, so "+0", "+1" and "01" take
// the default with the warning instead of disabling the push or setting a
// one-second threshold.
func TestNudgeConfigReadersMatchConfigValidation(t *testing.T) {
	for _, tc := range []struct {
		key, value string
		read       func(*core.Config, platform.Env) int64
		want       int64
	}{
		{"nudge_max", "+0", nudgeMax, nudgeMaxDefault},
		{"nudge_max", "01", nudgeMax, 1}, // config set accepts it too
		{"nudge_idle_seconds", "+1", nudgeIdleSeconds, nudgeIdleSecondsDefault},
		{"nudge_idle_seconds", "01", nudgeIdleSeconds, nudgeIdleSecondsDefault},
		{"nudge_max", "0", nudgeMax, 0},
		{"nudge_idle_seconds", "30", nudgeIdleSeconds, 30},
	} {
		t.Run(tc.key+"="+tc.value, func(t *testing.T) {
			env := platform.Env{"SOHO_" + strings.ToUpper(tc.key): tc.value}
			id := tc.key + "\x00" + tc.value
			delete(nudgeConfigWarned, id)
			stderr := captureNudgeStderr(t)
			if got := tc.read(&core.Config{Entries: map[string]core.ConfigEntry{}}, env); got != tc.want {
				t.Fatalf("%s=%q read %d, want %d", tc.key, tc.value, got, tc.want)
			}
			// A value config set refuses must also warn on stderr; an
			// accepted one never (the emitted line, not the internal map).
			refused := tc.want == nudgeMaxDefault && tc.key == "nudge_max" || tc.want == nudgeIdleSecondsDefault && tc.key == "nudge_idle_seconds"
			warned := strings.Contains(stderr.String(), fmt.Sprintf("invalid value '%s' for %s; using the default %d", tc.value, tc.key, tc.want))
			if warned != refused {
				t.Fatalf("%s=%q warned=%v, want %v; stderr=%q", tc.key, tc.value, warned, refused, stderr.String())
			}
		})
	}
}

// TestNudgeDisabledStillWarnsAnInvalidIdle: with nudge_max=0 the push is off,
// yet an invalid nudge_idle_seconds still warns in that run (2nd review F1).
func TestNudgeDisabledStillWarnsAnInvalidIdle(t *testing.T) {
	f := newNudgeFixture(t)
	f.installNudgeHc(t,
		fakecli.Rule{Argv: []string{"get", "worker", "--json"}, Stdout: hcWakeIdle7},
		nudgeSendRule(),
	)
	f.env["SOHO_NUDGE_MAX"] = "0"
	f.env["SOHO_NUDGE_IDLE_SECONDS"] = "bad"
	delete(nudgeConfigWarned, "nudge_idle_seconds\x00bad")
	_, _, stderrOut := f.runWait(t, true, 0)
	if sends := nudgeSends(t, f); len(sends) != 0 {
		t.Fatalf("sends=%d, want none with nudge_max=0", len(sends))
	}
	if !strings.Contains(stderrOut, "invalid value 'bad' for nudge_idle_seconds; using the default 90") {
		t.Fatalf("the invalid idle value was not warned with the push off: %q", stderrOut)
	}
}

// TestNudgeInvalidKeysWarnEvenWhenNoWorkerSettles: the keys are validated at
// the start of every wait run, so a run whose worker stays working until the
// timeout still warns (simplified SOH-588 slice).
func TestNudgeInvalidKeysWarnEvenWhenNoWorkerSettles(t *testing.T) {
	ctx := &core.Config{Entries: map[string]core.ConfigEntry{}}
	env := platform.Env{"SOHO_NUDGE_MAX": "bad-start-max", "SOHO_NUDGE_IDLE_SECONDS": "bad-start-idle"}
	delete(nudgeConfigWarned, "nudge_max\x00bad-start-max")
	delete(nudgeConfigWarned, "nudge_idle_seconds\x00bad-start-idle")
	stderr := captureNudgeStderr(t)
	waitFor(nil, t.TempDir(), ctx, env, 0, false, false, t.TempDir())
	for _, want := range []string{
		"invalid value 'bad-start-max' for nudge_max; using the default 2",
		"invalid value 'bad-start-idle' for nudge_idle_seconds; using the default 90",
	} {
		if !strings.Contains(stderr.String(), want) {
			t.Fatalf("a wait run must warn both invalid keys up front; missing %q in stderr=%q", want, stderr.String())
		}
	}
}

// TestNudgeHoldsUntilThePushIsDue is the review of the simplified slice, F1:
// a worker settles after settled_grace, long before nudge_idle_seconds; the
// wait must keep watching until the push is due instead of reporting the
// settlement first, or the first push could never go out with the shipped
// defaults (45 s and 90 s).
func TestNudgeHoldsUntilThePushIsDue(t *testing.T) {
	f := newNudgeFixture(t)
	f.installNudgeHc(t,
		fakecli.Rule{Argv: []string{"get", "worker", "--json"}, Stdout: hcWakeIdle7},
		nudgeSendRule(),
	)
	// The fake clock moves one minute per poll: a five-minute threshold is
	// still several polls away when the worker first settles.
	f.env["SOHO_NUDGE_IDLE_SECONDS"] = "300"
	f.env["SOHO_NUDGE_MAX"] = "1"
	code, out, stderr := f.runWait(t, true, 0)
	if sends := nudgeSends(t, f); len(sends) != 1 {
		t.Fatalf("sends=%d, want the one push once it came due; out=%q stderr=%q", len(sends), out, stderr)
	}
	if code != 6 || !strings.Contains(out, `"cause":"stalled after 1 nudges"`) {
		t.Fatalf("code=%d out=%q, want exit 6 stalled after the one push", code, out)
	}
}

// slowNudgeRuntime is the fake transport of the SOH-616 test: Send sleeps
// far longer than the wait's remaining time but honors the caller's
// context, the way the real transports run their CLI under it.
type slowNudgeRuntime struct {
	transport.Transport
	sawDeadline bool
}

// Read answers the settlement's recent-screen read with an empty screen.
func (r *slowNudgeRuntime) Read(context.Context, transport.Target, transport.Read, transport.Call) transport.Reply[string] {
	return transport.Reply[string]{Valid: true}
}

func (r *slowNudgeRuntime) Send(ctx context.Context, _ transport.Target, _ transport.Send, _ transport.Call) transport.Reply[string] {
	_, r.sawDeadline = ctx.Deadline()
	select {
	case <-ctx.Done():
		return transport.Reply[string]{Err: &transport.Failure{Kind: transport.FailureUnavailable, Message: "context deadline exceeded"}}
	case <-time.After(5 * time.Second):
		return transport.Reply[string]{Valid: true}
	}
}

// TestNudgeSendBoundedByTheWaitDeadline is SOH-616 (E2): the stalled-worker
// push must not run past the wait's timeout when sending is slow. The fake
// transport's send sleeps 5s unless its context expires; with 250ms of wait
// budget left the settlement evaluation returns promptly (the expired send
// reads as a refusal: push kept watching, no budget consumed), so the wait
// loop's own deadline check produces the normal timeout result right after.
func TestNudgeSendBoundedByTheWaitDeadline(t *testing.T) {
	sd := t.TempDir()
	if err := os.MkdirAll(filepath.Join(sd, "wait"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sd, "agents.tsv"), []byte("worker\tp0a\tclaude\timplementer\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sd, "task-worker"), []byte("implementer: SOH-616 nudge\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sd, "wait", "worker.since"), []byte(strconv.FormatInt(time.Now().Unix()-200, 10)+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	oldFriction := frictionLogFile
	SetFrictionLogFile(filepath.Join(t.TempDir(), "friction.log"))
	oldOut, oldErr := platform.Stdout, platform.Stderr
	var out, stderr bytes.Buffer
	platform.Stdout, platform.Stderr = &out, &stderr
	t.Cleanup(func() {
		SetFrictionLogFile(oldFriction)
		platform.Stdout, platform.Stderr = oldOut, oldErr
	})
	env := platform.Env{"SOHO_NUDGE_MAX": "1"}
	ctx := &core.Config{Entries: map[string]core.ConfigEntry{}}
	r := &slowNudgeRuntime{}
	svc := transport.Services{Runtime: r}
	report := filepath.Join(sd, "report.md")
	started := time.Now()
	push, stalled, hold, _ := nudgeAtSettlement(sd, "worker", report, "task", ctx, env, svc, time.Now().Add(250*time.Millisecond))
	elapsed := time.Since(started)
	if elapsed > 3*time.Second {
		t.Fatalf("the settlement evaluation took %v with 250ms of wait budget left, want it bounded by the wait deadline (timeout plus a small margin)", elapsed)
	}
	if !r.sawDeadline {
		t.Fatal("the send context carried no deadline; the nudge must be bounded by the wait's remaining time")
	}
	if !push || stalled != 0 || hold {
		t.Fatalf("nudgeAtSettlement = (%v, %d, %v), want the kept-watching push outcome of an expired send", push, stalled, hold)
	}
	if count, _, _ := nudgeState(sd, "worker", "task"); count != 0 {
		t.Fatalf("nudges count=%d, want 0: the expired send consumed no budget", count)
	}
}

// captureNudgeStderr points platform.Stderr and the friction log at test
// buffers for the rest of the test, so a warning is proven by the line
// sendWarning writes rather than by the once-per-run map (review of the
// simplified slice, F2).
func captureNudgeStderr(t *testing.T) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	oldErr, oldFriction := platform.Stderr, frictionLogFile
	platform.Stderr = &buf
	SetFrictionLogFile(filepath.Join(t.TempDir(), "friction.log"))
	t.Cleanup(func() {
		platform.Stderr = oldErr
		SetFrictionLogFile(oldFriction)
	})
	return &buf
}
