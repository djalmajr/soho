package wait

// SOH-588: the bounded push of a stopped worker. One test per row of the
// card's "Input and response" table, on the hcWakeFixture pattern (roster,
// fake hc, fake clock, the send argv and text asserted on hcCalls), with
// collabFixture for the active-collaboration guard.

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/djalmajr/soho/internal/collaboration"
	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/testutil/fakecli"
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

// nudgeSendRule is the terminal send the push goes through.
func nudgeSendRule() fakecli.Rule {
	return fakecli.Rule{Argv: []string{"send", "--if", "idle", "--json", "--", "worker"}, ArgvPrefix: true, Stdout: hcNudgeSendOK}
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
	want := []string{"send", "--if", "idle", "--json", "--", "worker", nudgeMessage(f.report)}
	if !equalArgv(sends[0].Argv, want) {
		t.Fatalf("send argv %#v, want %#v (the fixed message with the report path)", sends[0].Argv, want)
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
				fakecli.Rule{Argv: []string{"send", "--if", "idle", "--json", "--", "worker"}, ArgvPrefix: true, Call: 1, Code: tc.code, Stderr: tc.stderr},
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
		fresh := time.Unix(1700000000, 0).Add(2*time.Minute - 30*time.Second)
		if err := os.Chtimes(part, fresh, fresh); err != nil {
			t.Fatal(err)
		}
		code, out, stderr := f.runWait(t, true, 0)
		if code != 6 || !strings.Contains(out, `"status":"settled-no-report"`) {
			t.Fatalf("code=%d out=%q stderr=%q, want today's settled-no-report exit 6", code, out, stderr)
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
	// The first wait (the foreground one): the push goes out once and the
	// wait keeps watching until its own timeout.
	code, out, stderr := f.runWait(t, true, 60*1000)
	if code != 9 {
		t.Fatalf("code=%d out=%q stderr=%q, want the keep-watching timeout exit 9", code, out, stderr)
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
	code, out, stderr = f.runWait(t, true, 60*1000)
	if code != 9 {
		t.Fatalf("code=%d out=%q stderr=%q, want the keep-watching timeout exit 9", code, out, stderr)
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
