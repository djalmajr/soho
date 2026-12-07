package wait

// DJA-605 stage 2c: under transport=hc the pause between polls is one
// `hc wait` on the first still-pending worker — bounded to 10 s and to the
// wait's remaining timeout, no-spin guarded, sleep on a wake error — while
// the report file stays the only completion signal and the herdr path is
// untouched. The fake herdr is a sentinel: any launch of it is a failure.

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/testutil"
	"github.com/djalmajr/soho/internal/testutil/fakecli"
)

func requireHcWaitReport(t *testing.T, out, wantStatus, wantReport string) string {
	t.Helper()
	// Map lookups enforce the output key spelling. A struct decoder also
	// matches differently cased JSON keys.
	var got map[string]any
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		t.Fatalf("decode wait result %q: %v", out, err)
	}
	if got["status"] != wantStatus || got["report"] != wantReport {
		t.Fatalf("wait result = %v, want status=%q report=%q", got, wantStatus, wantReport)
	}
	taskReport, _ := got["task_report"].(string)
	return taskReport
}

const (
	hcWakeCaller    = `{"address":"t1","state":"live","labels":{"soho.session":"sW"}}`
	hcWakeWorking5  = `{"address":"t7","name":"worker","state":"live","turn":5,"reported":true,"status":{"state":"working"}}`
	hcWakeWorking6  = `{"address":"t7","name":"worker","state":"live","turn":6,"reported":true,"status":{"state":"working"}}`
	hcWakeIdle7     = `{"address":"t7","name":"worker","state":"live","turn":7,"reported":true,"status":{"state":"idle"}}`
	hcWakeBlocked5  = `{"address":"t7","name":"worker","state":"live","turn":5,"reported":true,"status":{"state":"blocked"}}`
	hcWakeError5    = `{"address":"t7","name":"worker","state":"live","turn":5,"reported":true,"status":{"state":"error"}}`
	hcWakeError5Msg = `{"address":"t7","name":"worker","state":"live","turn":5,"reported":true,"status":{"state":"error","msg":"the model refused the request"}}`
)

// hcWakeWaitTurn is the hc wait news record: the turn ended.
func hcWakeWaitTurn(turn int) string {
	return `{"terminal":"worker","ended":true,"reason":"status","turn":` + fmt.Sprint(turn) + `,"children":[]}`
}

// hcWakeFixture is one wait probe for transport=hc: the caller terminal t1
// of session sW, the worker roster row, the fake hc (installed per test)
// and the sentinel fake herdr. reportMode controls the completion file:
// "none" leaves it absent, "pointer" writes last-report-worker without the
// file (it appears later, while a wake is in flight) and "file" writes
// both before the run.
type hcWakeFixture struct {
	base   string
	sd     string
	bin    string
	env    platform.Env
	ctx    *core.Config
	report string
}

func newHcWakeFixture(t *testing.T, pollMs, reportMode string) *hcWakeFixture {
	t.Helper()
	base := t.TempDir()
	sd := filepath.Join(base, "state", "sW")
	bin := filepath.Join(base, "bin")
	for _, dir := range []string{filepath.Join(sd, "wait"), filepath.Join(base, "home")} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(sd, "agents.tsv"), []byte("worker\tp0a\tclaude\timplementer\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	f := &hcWakeFixture{base: base, sd: sd, bin: bin, report: filepath.Join(sd, "reports", "worker.md")}
	switch reportMode {
	case "none":
	case "pointer":
		if err := os.WriteFile(filepath.Join(sd, "last-report-worker"), []byte(f.report+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	case "file":
		if err := os.MkdirAll(filepath.Dir(f.report), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(f.report, []byte("Done: the work is done.\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(sd, "last-report-worker"), []byte(f.report+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	default:
		t.Fatalf("reportMode %q", reportMode)
	}
	f.env = platform.Env{
		"PATH": f.bin, "HOME": filepath.Join(base, "home"), "USERPROFILE": filepath.Join(base, "home"),
		"TMPDIR": base, "XDG_CONFIG_HOME": filepath.Join(base, "home"),
		"SOHO_DIR": filepath.Join(base, "state"), "SOHO_FAKECLI_CONFIG": f.bin,
		"SOHO_TRANSPORT": "hc", "HC_TERMINAL_ID": "t1",
		"SOHO_WAIT_POLL_MS": pollMs, "FAKECLI_WAIT_FILE_TIMEOUT_MS": "15000",
		"GORACE": fakecli.RaceOptions([]string{"GORACE=" + testutil.HostRaceOptions()}),
	}
	f.ctx = &core.Config{Entries: map[string]core.ConfigEntry{"settled_grace": {Value: "0"}}}
	if _, err := fakecli.Install(t, f.bin, "herdr", nil); err != nil {
		t.Fatal(err)
	}
	return f
}

// installHc installs the fake hc: the session read, the three screen reads
// wait may issue, and the test's get/wait rules.
func (f *hcWakeFixture) installHc(t *testing.T, rules ...fakecli.Rule) {
	t.Helper()
	all := []fakecli.Rule{{Argv: []string{"get", "t1", "--json"}, Stdout: hcWakeCaller}}
	all = append(all, rules...)
	for _, argv := range [][]string{{"read", "worker", "--lines", "0", "--json"}, {"read", "worker", "--lines", "20", "--json"}, {"read", "worker", "--lines", "40", "--json"}} {
		all = append(all, fakecli.Rule{Argv: argv, Stdout: `{"text":"command output"}`})
	}
	if _, err := fakecli.Install(t, f.bin, "hc", all); err != nil {
		t.Fatal(err)
	}
}

func (f *hcWakeFixture) hcCalls(t *testing.T) []fakecli.Call {
	t.Helper()
	calls, err := fakecli.ReadCalls(filepath.Join(f.bin, "hc.calls.jsonl"))
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		t.Fatal(err)
	}
	return calls
}

// waitCalls is the subset of the recorded hc calls that are the wake.
func (f *hcWakeFixture) waitCalls(t *testing.T) []fakecli.Call {
	t.Helper()
	out := []fakecli.Call{}
	for _, c := range f.hcCalls(t) {
		if len(c.Argv) > 0 && c.Argv[0] == "wait" {
			out = append(out, c)
		}
	}
	return out
}

func (f *hcWakeFixture) getPolls(t *testing.T) int {
	t.Helper()
	polls := 0
	for _, c := range f.hcCalls(t) {
		if len(c.Argv) == 3 && c.Argv[0] == "get" && c.Argv[1] == "worker" && c.Argv[2] == "--json" {
			polls++
		}
	}
	return polls
}

func (f *hcWakeFixture) assertNoHerdr(t *testing.T) {
	t.Helper()
	if _, err := os.Stat(filepath.Join(f.bin, "herdr.calls.jsonl")); !os.IsNotExist(err) {
		calls, _ := fakecli.ReadCalls(filepath.Join(f.bin, "herdr.calls.jsonl"))
		t.Fatalf("herdr ran under transport=hc: %#v", calls)
	}
}

// runWait runs WaitFor with the fake writers. fakeClock advances one fake
// minute per worker state read and defaults to 100 fake minutes when no
// budget is supplied. Otherwise the given budget uses the real clock.
func (f *hcWakeFixture) runWait(t *testing.T, fakeClock bool, timeoutMs float64) (int, string, string) {
	t.Helper()
	var out, stderr bytes.Buffer
	oldNow, oldOut, oldErr, oldFriction := platform.Now, platform.Stdout, platform.Stderr, frictionLogFile
	friction := filepath.Join(f.base, "friction.log")
	platform.Stdout, platform.Stderr = &out, &stderr
	SetFrictionLogFile(friction)
	if fakeClock {
		platform.Now = func() time.Time {
			return time.Unix(1700000000, 0).Add(time.Duration(f.getPolls(t)) * time.Minute)
		}
	}
	t.Cleanup(func() {
		platform.Now, platform.Stdout, platform.Stderr = oldNow, oldOut, oldErr
		SetFrictionLogFile(oldFriction)
	})
	timeout := timeoutMs
	if fakeClock && timeout == 0 {
		timeout = float64((100 * time.Minute) / time.Millisecond)
	}
	code := WaitFor([]string{"worker"}, f.sd, f.ctx, f.env, timeout, false, f.base)
	platform.Stdout, platform.Stderr = oldOut, oldErr
	return code, out.String(), stderr.String()
}

// writeReportOnce records nothing; it writes the report file once the fake
// hc call log shows at least wantWaits wake calls (the log line is written
// before a wake rule blocks on WaitFile, so this unblocks a blocked wake
// without racing the loop's own report read).
func (f *hcWakeFixture) writeReportOnce(t *testing.T, wantWaits int) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if calls, err := fakecli.ReadCalls(filepath.Join(f.bin, "hc.calls.jsonl")); err == nil {
			n := 0
			for _, c := range calls {
				if len(c.Argv) > 0 && c.Argv[0] == "wait" {
					n++
				}
			}
			if n >= wantWaits {
				if err := os.MkdirAll(filepath.Dir(f.report), 0o700); err != nil {
					t.Error(err)
				}
				if err := os.WriteFile(f.report, []byte("Done: the work is done.\n"), 0o600); err != nil {
					t.Error(err)
				}
				return
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Errorf("the report writer saw fewer than %d wake calls", wantWaits)
}

// DJA-605 acceptance (a): a turn ends (the wake), the report appears, and
// the wait returns done — one hc wait per pause, each bounded to 10 s.
func TestWaitHcWakeTurnEndsThenReportDone(t *testing.T) {
	f := newHcWakeFixture(t, "1", "pointer")
	f.installHc(t,
		fakecli.Rule{Argv: []string{"get", "worker", "--json"}, Call: 1, Stdout: hcWakeWorking5},
		fakecli.Rule{Argv: []string{"get", "worker", "--json"}, Call: 2, Stdout: hcWakeWorking6},
		fakecli.Rule{Argv: []string{"get", "worker", "--json"}, Stdout: hcWakeIdle7},
		fakecli.Rule{Argv: []string{"wait", "worker", "--timeout", "10", "--json"}, Call: 1, Stdout: hcWakeWaitTurn(6)},
		fakecli.Rule{Argv: []string{"wait", "worker", "--timeout", "10", "--json"}, Call: 2, WaitFile: f.report, Stdout: hcWakeWaitTurn(7)},
		fakecli.Rule{Argv: []string{"wait", "worker", "--timeout", "10", "--json"}, Stdout: hcWakeWaitTurn(7)},
	)
	go f.writeReportOnce(t, 2)
	code, out, stderr := f.runWait(t, true, 0)
	if code != 0 {
		t.Fatalf("code=%d out=%q stderr=%q, want a done wait", code, out, stderr)
	}
	if !strings.Contains(out, `"status":"done"`) {
		t.Fatalf("out=%q, want the done line", out)
	}
	waits := f.waitCalls(t)
	if len(waits) != 3 {
		t.Fatalf("wakes=%d, want one per pause (three pauses): %#v", len(waits), waits)
	}
	for _, w := range waits {
		if want := []string{"wait", "worker", "--timeout", "10", "--json"}; !equalArgv(w.Argv, want) {
			t.Fatalf("wake argv %#v, want %#v (one bounded wait per pause)", w.Argv, want)
		}
	}
	f.assertNoHerdr(t)
}

// DJA-605 acceptance (b): a turn ends without a report — the existing
// no-report-yet outcome and exit, and the loop kept waking (each pause was
// a wake, not a sleep the test could not see).
func TestWaitHcWakeTurnEndsWithoutReport(t *testing.T) {
	f := newHcWakeFixture(t, "1", "none")
	f.installHc(t,
		fakecli.Rule{Argv: []string{"get", "worker", "--json"}, Call: 1, Stdout: hcWakeWorking5},
		fakecli.Rule{Argv: []string{"get", "worker", "--json"}, Stdout: hcWakeIdle7},
		fakecli.Rule{Argv: []string{"wait", "worker"}, ArgvPrefix: true, Stdout: hcWakeWaitTurn(6)},
	)
	code, out, stderr := f.runWait(t, true, 0)
	if code != 6 {
		t.Fatalf("code=%d out=%q stderr=%q, want the existing no-report-yet exit 6", code, out, stderr)
	}
	if !strings.Contains(out, `"status":"settled-no-report"`) {
		t.Fatalf("out=%q, want the settled-no-report line", out)
	}
	waits := f.waitCalls(t)
	if len(waits) != 1 {
		t.Fatalf("wakes=%d, want one (the wake between the working poll and the settling poll): %#v", len(waits), waits)
	}
	for _, w := range waits {
		if want := []string{"wait", "worker", "--timeout", "10", "--json"}; !equalArgv(w.Argv, want) {
			t.Fatalf("wake argv %#v, want %#v", w.Argv, want)
		}
	}
	f.assertNoHerdr(t)
}

// DJA-605 acceptance (c): a blocked worker surfaces as today — the
// blocked line, the existing exit, and the dialog's existing second-probe
// confirmation pause is a wake, not a sleep.
func TestWaitHcWakeBlockedSurfaces(t *testing.T) {
	f := newHcWakeFixture(t, "1", "none")
	f.installHc(t,
		fakecli.Rule{Argv: []string{"get", "worker", "--json"}, Stdout: hcWakeBlocked5},
	)
	code, out, stderr := f.runWait(t, true, 0)
	if code != 7 {
		t.Fatalf("code=%d out=%q stderr=%q, want the blocked exit 7", code, out, stderr)
	}
	if !strings.Contains(out, `"status":"blocked"`) {
		t.Fatalf("out=%q, want the blocked line", out)
	}
	if got := len(f.waitCalls(t)); got != 1 {
		t.Fatalf("wakes=%d, want one (the confirmation pause before the blocked line): %#v", got, f.waitCalls(t))
	}
	f.assertNoHerdr(t)
}

// DJA-605 amendment: an error-state worker takes wait's existing
// provider-error path — the provider-error line with the hc status
// message as its cause, the warning, and the existing provider-error
// exit (14) — one poll, no pause, no herdr.
func TestWaitHcWakeErrorStateSurfaces(t *testing.T) {
	f := newHcWakeFixture(t, "1", "none")
	f.installHc(t,
		fakecli.Rule{Argv: []string{"get", "worker", "--json"}, Stdout: hcWakeError5Msg},
	)
	code, out, stderr := f.runWait(t, true, 0)
	if code != 14 {
		t.Fatalf("code=%d out=%q stderr=%q, want the existing provider-error exit 14", code, out, stderr)
	}
	if !strings.Contains(out, `"status":"provider-error"`) {
		t.Fatalf("out=%q, want the provider-error line", out)
	}
	if !strings.Contains(out, `"cause":"the model refused the request"`) {
		t.Fatalf("out=%q, want the hc status message as the cause", out)
	}
	if !strings.Contains(stderr, "provider error: agent 'worker'") || !strings.Contains(stderr, ": the model refused the request") {
		t.Fatalf("stderr=%q, want the provider error warning with the message", stderr)
	}
	if cause, ok := readWaitFile(f.sd, "worker", "provider-cause"); !ok || cause != "the model refused the request" {
		t.Fatalf("provider-cause=%q ok=%v, want the hc status message", cause, ok)
	}
	if got := f.getPolls(t); got != 1 {
		t.Fatalf("polls=%d, want one (the error word decides on the first read)", got)
	}
	if got := len(f.waitCalls(t)); got != 0 {
		t.Fatalf("wakes=%d, want none (the provider-error worker leaves the loop before the pause)", got)
	}
	f.assertNoHerdr(t)
}

// DJA-605 acceptance (e): an exited worker (the terminal is gone) surfaces
// as today — the gone line, the existing exit, no pause.
func TestWaitHcWakeExitedWorkerIsGone(t *testing.T) {
	f := newHcWakeFixture(t, "1", "none")
	f.installHc(t,
		fakecli.Rule{Argv: []string{"get", "worker", "--json"}, Code: 3, Stderr: `{"error":{"kind":"not_found","message":"no such terminal"}}`},
	)
	code, out, stderr := f.runWait(t, true, 0)
	if code != 6 {
		t.Fatalf("code=%d out=%q stderr=%q, want the gone exit 6", code, out, stderr)
	}
	if !strings.Contains(out, `"status":"gone"`) {
		t.Fatalf("out=%q, want the gone line", out)
	}
	if got := len(f.waitCalls(t)); got != 0 {
		t.Fatalf("wakes=%d, want none (the gone worker leaves the loop before the pause)", got)
	}
	f.assertNoHerdr(t)
}

// DJA-605 acceptance (f) and decision 3: the no-spin guard. The fake hc
// wait returns at once on every call (an already-settled terminal), the
// real clock runs a 2 s budget with a 200 ms poll interval, and the polls
// in the window are at most window / PollIntervalMs + 1 — each pause takes
// at least the full poll interval (the wake plus the rest of it slept).
func TestWaitHcWakeNoSpinGuard(t *testing.T) {
	f := newHcWakeFixture(t, "200", "none")
	f.installHc(t,
		fakecli.Rule{Argv: []string{"get", "worker", "--json"}, Stdout: hcWakeWorking5},
		fakecli.Rule{Argv: []string{"wait", "worker"}, ArgvPrefix: true, Stdout: hcWakeWaitTurn(6)},
	)
	const budgetMs = 2000
	code, out, stderr := f.runWait(t, false, float64(budgetMs))
	if code != 9 {
		t.Fatalf("code=%d out=%q stderr=%q, want the timeout exit 9", code, out, stderr)
	}
	polls := f.getPolls(t)
	if max := budgetMs/200 + 1; polls > max {
		t.Fatalf("polls=%d in a %dms window, want at most %d (window / PollIntervalMs + 1)", polls, budgetMs, max)
	}
	// One wake per pause: the pause is the wake, so the wake count matches
	// the pause count (polls minus the last poll that left the loop).
	if wakes := len(f.waitCalls(t)); wakes < polls-1 || wakes > polls {
		t.Fatalf("wakes=%d for polls=%d, want one wake per pause", wakes, polls)
	}
	f.assertNoHerdr(t)
}

// DJA-605 acceptance (h) and decision 2: the bound never exceeds the
// wait's remaining timeout. The real clock runs a 2 s budget, so every
// wake's --timeout is at most the ceil of the whole budget (2) and at
// least 1 — never the 10 s cap.
func TestWaitHcWakeBoundStaysWithinTheRemainingTimeout(t *testing.T) {
	f := newHcWakeFixture(t, "200", "none")
	f.installHc(t,
		fakecli.Rule{Argv: []string{"get", "worker", "--json"}, Stdout: hcWakeWorking5},
		fakecli.Rule{Argv: []string{"wait", "worker"}, ArgvPrefix: true, Stdout: hcWakeWaitTurn(6)},
	)
	// An 8 s budget leaves room for the first poll under host load (a
	// budget already spent before the first pause rightly starts no
	// wake); every wake must still stay within what remains.
	code, out, stderr := f.runWait(t, false, 8000)
	if code != 9 {
		t.Fatalf("code=%d out=%q stderr=%q, want the timeout exit 9", code, out, stderr)
	}
	waits := f.waitCalls(t)
	if len(waits) == 0 {
		t.Fatal("no wake was issued; the pause is the wake under hc")
	}
	for _, w := range waits {
		joined := strings.Join(w.Argv, " ")
		if !strings.Contains(joined, "wait worker --timeout ") {
			t.Fatalf("wake argv %q, want wait worker --timeout <n> --json", joined)
		}
		sec := 0
		for i, part := range w.Argv {
			if part == "--timeout" && i+1 < len(w.Argv) {
				_, _ = fmt.Sscanf(w.Argv[i+1], "%d", &sec)
			}
		}
		if sec < 1 || sec > 8 {
			t.Fatalf("wake %q used --timeout %d, want within the remaining 8s budget (1..8)", joined, sec)
		}
	}
	f.assertNoHerdr(t)
}

// DJA-605 acceptance (g) and decision 4: a wake error falls back to the
// sleep and the loop goes on deciding as today — the report still ends it.
func TestWaitHcWakeErrorFallsBackToTheSleep(t *testing.T) {
	f := newHcWakeFixture(t, "1", "file")
	f.installHc(t,
		fakecli.Rule{Argv: []string{"get", "worker", "--json"}, Call: 1, Stdout: hcWakeWorking5},
		fakecli.Rule{Argv: []string{"get", "worker", "--json"}, Call: 2, Stdout: hcWakeWorking6},
		fakecli.Rule{Argv: []string{"get", "worker", "--json"}, Stdout: hcWakeIdle7},
		fakecli.Rule{Argv: []string{"wait", "worker"}, ArgvPrefix: true, Code: 1, Stderr: `{"error":{"kind":"internal","message":"boom"}}`},
	)
	code, out, stderr := f.runWait(t, true, 0)
	if code != 0 {
		t.Fatalf("code=%d out=%q stderr=%q, want a done wait", code, out, stderr)
	}
	if !strings.Contains(out, `"status":"done"`) {
		t.Fatalf("out=%q, want the done line", out)
	}
	if got := len(f.waitCalls(t)); got < 1 {
		t.Fatalf("wakes=%d, want the failed wakes that fell back to the sleep", got)
	}
	f.assertNoHerdr(t)
}

// equalArgv is an exact argv comparison for the report.
func equalArgv(got, want []string) bool {
	if len(got) != len(want) {
		return false
	}
	for i := range want {
		if got[i] != want[i] {
			return false
		}
	}
	return true
}

// GH-565: the atomic-report fast path. A pointer that records the atomic
// publication contract (taskreport.AtomicReportKey) lets the exact assigned
// report settle on the first poll that finds it finished, while every poll
// reports working: the rename already published the file, so no idle screen
// and no settled grace is needed. Finished means the shared completion
// marker as the final nonblank line outside any fence, plus the recorded
// role's shape where one is declared — an unshaped role (scouter) completes
// on the marker alone. The controls prove each gate: a pointer without the
// field, a field whose current names another path, the `.part` staging file
// alone, a missing, fenced, non-final or quoted marker, an unfinished shape,
// and a matching submit-failed marker.

const (
	atomicReportBody   = "# Report\n\nDone.\n\n## Files changed\n\n- src/a.go: changed\n\n<!-- soho:report-complete -->\n"
	atomicScoutBody    = "# Report\n\nScouted.\n\n<!-- soho:report-complete -->\n"
	atomicReportStable = "worker-run1.stable.md"
)

// writeAtomicPointer writes the worker pointer: the stable path is always
// the fixture reports dir, current, the contract field and (when named) the
// recorded role are the case; the role defaults to implementer.
func writeAtomicPointer(t *testing.T, f *hcWakeFixture, current, contract string, role ...string) string {
	t.Helper()
	recorded := "implementer"
	if len(role) != 0 {
		recorded = role[0]
	}
	stable := filepath.Join(f.sd, "reports", atomicReportStable)
	content := fmt.Sprintf(`{"version":1,"task_report":%q,"current":%q,"history":[],"role":%q,"pane":"p0a"%s}`+"\n", stable, current, recorded, contract)
	if err := os.WriteFile(filepath.Join(f.sd, "task-report-worker.json"), []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return stable
}

// assertOnlyPollingCalls proves the fast path never retires or interrupts
// the pane: the wait spoke to hc exactly once, the one state read, and a
// plain wait's settlement copies are file writes, not hc calls.
func assertOnlyPollingCalls(t *testing.T, f *hcWakeFixture) {
	t.Helper()
	calls := f.hcCalls(t)
	if len(calls) != 1 || len(calls[0].Argv) == 0 || calls[0].Argv[0] != "get" {
		t.Fatalf("calls=%v, want the single state read and no retire/interrupt call", callArgvs(calls))
	}
}

func callArgvs(calls []fakecli.Call) []string {
	out := make([]string, 0, len(calls))
	for _, c := range calls {
		out = append(out, strings.Join(c.Argv, " "))
	}
	return out
}

// installAlwaysWorking answers every worker poll with a working frame (no
// idle frame ever) and every pause with the ended turn.
func installAlwaysWorking(t *testing.T, f *hcWakeFixture) {
	t.Helper()
	f.installHc(t,
		fakecli.Rule{Argv: []string{"get", "worker", "--json"}, Stdout: hcWakeWorking5},
		fakecli.Rule{Argv: []string{"wait", "worker"}, ArgvPrefix: true, Stdout: hcWakeWaitTurn(6)},
	)
}

// TestWaitHcAtomicReportSettlesWhileWorking (GH-565): the pointer records
// the contract, the exact assigned report holds the recorded role's shape,
// and the pane reports working on every poll. The plain wait settles on the
// first poll with the existing done JSON and settlement (the task-report
// copy runs and the line names the stable path), never seeing an idle
// frame: the fake hc answers working on every get and is never asked again.
// The done line is the existing one: status done, the dispatched report,
// the task_report stable copy, no grace message on stderr.
func TestWaitHcAtomicReportSettlesWhileWorking(t *testing.T) {
	f := newHcWakeFixture(t, "1", "none")
	f.report = filepath.Join(f.sd, "reports", "worker-run1.md")
	if err := os.MkdirAll(filepath.Dir(f.report), 0o700); err != nil {
		t.Fatal(err)
	}
	stable := writeAtomicPointer(t, f, f.report, `,"atomic_report":1`)
	if err := os.WriteFile(f.report, []byte(atomicReportBody), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.sd, "last-report-worker"), []byte(f.report+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	installAlwaysWorking(t, f)
	code, out, stderr := f.runWait(t, true, 0)
	if code != 0 {
		t.Fatalf("code=%d out=%q stderr=%q, want the done exit on the first working poll", code, out, stderr)
	}
	if got := requireHcWaitReport(t, out, "done", f.report); got != stable {
		t.Fatalf("task_report=%q, want settlement copy %q", got, stable)
	}
	if copied, err := os.ReadFile(stable); err != nil || string(copied) != atomicReportBody {
		t.Fatalf("settlement copy=%q err=%v, want the report bytes", copied, err)
	}
	// The settlement happens on the loop's first pass: one state read, no
	// pause and no wake at all (the grace path pauses at least once between
	// its passes, and its state reads only start on the second pass).
	if got := f.getPolls(t); got != 1 {
		t.Fatalf("polls=%d, want one state read on the first working pass", got)
	}
	if waits := len(f.waitCalls(t)); waits != 0 {
		t.Fatalf("wakes=%d, want the fast path to leave the loop before any pause", waits)
	}
	assertOnlyPollingCalls(t, f)
	if strings.Contains(stderr, "complete report stable") || strings.Contains(stderr, "still working after") {
		t.Fatalf("stderr=%q, want no grace-ceiling line on the fast path", stderr)
	}
	statusFixture := statusViewFixture{ctx: f.ctx, env: f.env, cwd: f.base}
	statusCode, statusOut, statusErr := statusFixture.runStatus(t, []string{"worker"})
	fields := strings.Split(statusOut, "\t")
	if statusCode != 0 || len(fields) < 2 || fields[1] != "done" {
		t.Fatalf("status after atomic settlement: code=%d out=%q stderr=%q, want worker done while the pane is working", statusCode, statusOut, statusErr)
	}
	f.assertNoHerdr(t)
}

// TestWaitHcAtomicReportObserverSettlesWithoutSideEffects (GH-565): the
// `wait --wake` child runs the same loop under observe, so the same fast
// path prints the done observe line on the first working poll and leaves
// the report unsettled: no task-report copy, no settlement fields.
func TestWaitHcAtomicReportObserverSettlesWithoutSideEffects(t *testing.T) {
	f := newHcWakeFixture(t, "1", "none")
	f.report = filepath.Join(f.sd, "reports", "worker-run1.md")
	if err := os.MkdirAll(filepath.Dir(f.report), 0o700); err != nil {
		t.Fatal(err)
	}
	stable := writeAtomicPointer(t, f, f.report, `,"atomic_report":1`)
	if err := os.WriteFile(f.report, []byte(atomicReportBody), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.sd, "last-report-worker"), []byte(f.report+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	installAlwaysWorking(t, f)
	code, out, stderr := runObserveWait(t, f)
	if code != 0 {
		t.Fatalf("observer code=%d out=%q stderr=%q, want the done exit on the first working poll", code, out, stderr)
	}
	if !strings.Contains(out, `"status":"done"`) || !strings.Contains(out, `"observe":true`) {
		t.Fatalf("observer out=%q, want the observe done line", out)
	}
	if strings.Contains(out, `"task_report"`) {
		t.Fatalf("observer out=%q, want no settlement fields from the observer", out)
	}
	if _, err := os.Stat(stable); !os.IsNotExist(err) {
		t.Fatalf("the observer settled the task-report copy (stat err=%v)", err)
	}
	if got := f.getPolls(t); got != 1 {
		t.Fatalf("polls=%d, want one state read on the first working pass", got)
	}
	if waits := len(f.waitCalls(t)); waits != 0 {
		t.Fatalf("wakes=%d, want the observer to exit on the first pass", waits)
	}
	assertOnlyPollingCalls(t, f)
	f.assertNoHerdr(t)
}

// TestWaitHcAtomicReportOldPointerKeepsTheGracePath (GH-565 control): the
// same working pane and complete report, but the pointer has no contract
// field — the existing SOH-529 grace decides: not on the first poll, and
// the settling line names the complete-report grace. The absence of the
// discriminator, not the shape, is what keeps the old behavior.
func TestWaitHcAtomicReportOldPointerKeepsTheGracePath(t *testing.T) {
	f := newHcWakeFixture(t, "1", "none")
	f.report = filepath.Join(f.sd, "reports", "worker-run1.md")
	if err := os.MkdirAll(filepath.Dir(f.report), 0o700); err != nil {
		t.Fatal(err)
	}
	writeAtomicPointer(t, f, f.report, "")
	if err := os.WriteFile(f.report, []byte(atomicReportBody), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.sd, "last-report-worker"), []byte(f.report+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	installAlwaysWorking(t, f)
	code, out, stderr := f.runWait(t, true, 0)
	if code != 0 || !strings.Contains(out, `"status":"done"`) {
		t.Fatalf("code=%d out=%q stderr=%q, want the grace-path done", code, out, stderr)
	}
	if got := f.getPolls(t); got < 2 || len(f.waitCalls(t)) < 1 {
		t.Fatalf("polls=%d wakes=%d, want the old pointer to keep the multi-pass grace path (a pause between state reads)", got, len(f.waitCalls(t)))
	}
	if !strings.Contains(stderr, "complete report stable") {
		t.Fatalf("stderr=%q, want the complete-report grace line from the existing ceiling", stderr)
	}
	f.assertNoHerdr(t)
}

// TestWaitHcAtomicReportMismatchedPointerKeepsTheGracePath (GH-565
// control): the field is present but the pointer's current names the prior
// report path while the on-disk report is at another path — a prior or
// rescued report never takes the fast path.
func TestWaitHcAtomicReportMismatchedPointerKeepsTheGracePath(t *testing.T) {
	f := newHcWakeFixture(t, "1", "none")
	f.report = filepath.Join(f.sd, "reports", "worker-run1.md")
	prior := filepath.Join(f.sd, "reports", "worker-run0.md")
	if err := os.MkdirAll(filepath.Dir(f.report), 0o700); err != nil {
		t.Fatal(err)
	}
	writeAtomicPointer(t, f, prior, `,"atomic_report":1`)
	if err := os.WriteFile(f.report, []byte(atomicReportBody), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.sd, "last-report-worker"), []byte(f.report+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	installAlwaysWorking(t, f)
	code, out, stderr := f.runWait(t, true, 0)
	if code != 0 || !strings.Contains(out, `"status":"done"`) {
		t.Fatalf("code=%d out=%q stderr=%q, want the grace-path done", code, out, stderr)
	}
	if got := f.getPolls(t); got < 2 || len(f.waitCalls(t)) < 1 {
		t.Fatalf("polls=%d wakes=%d, want the mismatched pointer to keep the multi-pass grace path", got, len(f.waitCalls(t)))
	}
	f.assertNoHerdr(t)
}

// TestWaitHcAtomicReportStagedFileNeverTakesFastPath (GH-565 control): the
// contract is recorded but the exact path holds only the `.md.part`
// staging file, and every poll reports working: the wait stays pending and
// reaches the existing timeout (exit 9) — the staging file alone never
// settles, and the fast path adds no new completion signal.
func TestWaitHcAtomicReportStagedFileNeverTakesFastPath(t *testing.T) {
	f := newHcWakeFixture(t, "1", "none")
	f.report = filepath.Join(f.sd, "reports", "worker-run1.md")
	if err := os.MkdirAll(filepath.Dir(f.report), 0o700); err != nil {
		t.Fatal(err)
	}
	writeAtomicPointer(t, f, f.report, `,"atomic_report":1`)
	if err := os.WriteFile(f.report+".part", []byte(atomicReportBody), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.sd, "last-report-worker"), []byte(f.report+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	installAlwaysWorking(t, f)
	code, out, stderr := f.runWait(t, true, 30000)
	if code != 9 {
		t.Fatalf("code=%d out=%q stderr=%q, want the unchanged timeout exit while only the staging file exists", code, out, stderr)
	}
	if strings.Contains(out, `"status":"done"`) {
		t.Fatalf("out=%q, want no done line for the staging file", out)
	}
	if _, err := os.Stat(f.report + ".part"); err != nil {
		t.Fatalf("the staging file must survive the wait untouched: %v", err)
	}
	f.assertNoHerdr(t)
}

// TestWaitHcAtomicReportIncompleteFileNeverTakesFastPath (GH-565 control):
// the contract is recorded, the exact path exists and every poll reports
// working, the marker is in place, but the file does not hold the recorded
// role's complete shape (no Files changed section for an implementer): the
// established role-shape check still decides on this path — the fast path
// stays off and the wait reaches the unchanged timeout instead of settling
// a half-written report.
func TestWaitHcAtomicReportIncompleteFileNeverTakesFastPath(t *testing.T) {
	f := newHcWakeFixture(t, "1", "none")
	f.report = filepath.Join(f.sd, "reports", "worker-run1.md")
	if err := os.MkdirAll(filepath.Dir(f.report), 0o700); err != nil {
		t.Fatal(err)
	}
	writeAtomicPointer(t, f, f.report, `,"atomic_report":1`)
	if err := os.WriteFile(f.report, []byte("# Report\n\nWork in progress.\n\n<!-- soho:report-complete -->\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.sd, "last-report-worker"), []byte(f.report+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	installAlwaysWorking(t, f)
	code, out, stderr := f.runWait(t, true, 30000)
	if code != 9 {
		t.Fatalf("code=%d out=%q stderr=%q, want the unchanged timeout exit for an incomplete file", code, out, stderr)
	}
	if strings.Contains(out, `"status":"done"`) {
		t.Fatalf("out=%q, want no done line for an incomplete report", out)
	}
	f.assertNoHerdr(t)
}

// TestWaitHcAtomicReportPointerToStagedPathKeepsTheGracePath (GH-565
// control): a pointer whose current itself names a `.part` path (a rescued
// or hand-planted pointer — dispatch never assigns one) must not take the
// fast path even while the file at that path holds the complete shape: the
// staging suffix, not the shape, keeps the existing grace behavior.
func TestWaitHcAtomicReportPointerToStagedPathKeepsTheGracePath(t *testing.T) {
	f := newHcWakeFixture(t, "1", "none")
	staged := filepath.Join(f.sd, "reports", "worker-run1.md.part")
	f.report = staged
	if err := os.MkdirAll(filepath.Dir(f.report), 0o700); err != nil {
		t.Fatal(err)
	}
	writeAtomicPointer(t, f, staged, `,"atomic_report":1`)
	if err := os.WriteFile(staged, []byte(atomicReportBody), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.sd, "last-report-worker"), []byte(staged+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	installAlwaysWorking(t, f)
	code, out, stderr := f.runWait(t, true, 0)
	if code != 0 || !strings.Contains(out, `"status":"done"`) {
		t.Fatalf("code=%d out=%q stderr=%q, want the grace-path done", code, out, stderr)
	}
	if got := f.getPolls(t); got < 2 || len(f.waitCalls(t)) < 1 {
		t.Fatalf("polls=%d wakes=%d, want the staging suffix to keep the multi-pass grace path", got, len(f.waitCalls(t)))
	}
	f.assertNoHerdr(t)
}

// TestWaitHcAtomicReportSubmitFailureKeepsPrecedence (GH-565 control): a
// matching submit-failed marker for the contracted pointer means the exact
// report on disk belongs to the previous task: the wait answers the
// existing submission-failed line (exit 15) and the fast path never probes,
// so a failed submission cannot be settled away by a complete file.
func TestWaitHcAtomicReportSubmitFailureKeepsPrecedence(t *testing.T) {
	f := newHcWakeFixture(t, "1", "none")
	f.report = filepath.Join(f.sd, "reports", "worker-run1.md")
	if err := os.MkdirAll(filepath.Dir(f.report), 0o700); err != nil {
		t.Fatal(err)
	}
	stable := writeAtomicPointer(t, f, f.report, `,"atomic_report":1`)
	if err := os.WriteFile(f.report, []byte(atomicReportBody), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.sd, "last-report-worker"), []byte(f.report+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	marker := fmt.Sprintf("123 %s %s\n", strings.Repeat("a", 64), stable)
	if err := os.WriteFile(filepath.Join(f.sd, "wait", "worker.submit-failed"), []byte(marker), 0o600); err != nil {
		t.Fatal(err)
	}
	installAlwaysWorking(t, f)
	code, out, stderr := f.runWait(t, true, 30000)
	if code != 15 || !strings.Contains(out, `"cause":"submission-failed"`) {
		t.Fatalf("code=%d out=%q stderr=%q, want the existing submission-failed answer", code, out, stderr)
	}
	if strings.Contains(out, `"status":"done"`) {
		t.Fatalf("out=%q, want the fast path to never settle a failed submission", out)
	}
	f.assertNoHerdr(t)
}

// TestWaitHcAtomicScouterSettlesWhileWorking (GH-565): the reproduced host
// case — the assigned role is a scouter, whose contract names no checkable
// shape, so the role-shape map could never settle it and the working pane
// timed the wait out. The shared completion marker closes that hole: the
// marker-final report at the exact contracted path settles the plain wait
// on the first working poll, with the normal settlement, and the wait
// never retires or interrupts the still-working pane.
func TestWaitHcAtomicScouterSettlesWhileWorking(t *testing.T) {
	f := newHcWakeFixture(t, "1", "none")
	f.report = filepath.Join(f.sd, "reports", "worker-run1.md")
	if err := os.MkdirAll(filepath.Dir(f.report), 0o700); err != nil {
		t.Fatal(err)
	}
	stable := writeAtomicPointer(t, f, f.report, `,"atomic_report":1`, "scouter")
	if err := os.WriteFile(f.report, []byte(atomicScoutBody), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.sd, "last-report-worker"), []byte(f.report+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	installAlwaysWorking(t, f)
	code, out, stderr := f.runWait(t, true, 0)
	if code != 0 {
		t.Fatalf("code=%d out=%q stderr=%q, want the done exit for the unshaped role", code, out, stderr)
	}
	if got := requireHcWaitReport(t, out, "done", f.report); got != stable {
		t.Fatalf("task_report=%q, want settlement copy %q", got, stable)
	}
	if copied, err := os.ReadFile(stable); err != nil || string(copied) != atomicScoutBody {
		t.Fatalf("settlement copy=%q err=%v, want the report bytes", copied, err)
	}
	if got := f.getPolls(t); got != 1 {
		t.Fatalf("polls=%d, want one state read on the first working pass", got)
	}
	if waits := len(f.waitCalls(t)); waits != 0 {
		t.Fatalf("wakes=%d, want no pause before the settle", waits)
	}
	assertOnlyPollingCalls(t, f)
	if strings.Contains(stderr, "complete report stable") || strings.Contains(stderr, "still working after") {
		t.Fatalf("stderr=%q, want no grace-ceiling line on the fast path", stderr)
	}
	f.assertNoHerdr(t)
}

// TestWaitHcAtomicScouterObserverSettlesWithoutSideEffects (GH-565): the
// same unshaped-role report through the `wait --wake` observer: the done
// observe line on the first working poll, the stable task copy left absent
// (a later ordinary wait settles the receipt), and no hc call beyond the
// single state read — the observer never retires or interrupts the pane.
func TestWaitHcAtomicScouterObserverSettlesWithoutSideEffects(t *testing.T) {
	f := newHcWakeFixture(t, "1", "none")
	f.report = filepath.Join(f.sd, "reports", "worker-run1.md")
	if err := os.MkdirAll(filepath.Dir(f.report), 0o700); err != nil {
		t.Fatal(err)
	}
	stable := writeAtomicPointer(t, f, f.report, `,"atomic_report":1`, "scouter")
	if err := os.WriteFile(f.report, []byte(atomicScoutBody), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.sd, "last-report-worker"), []byte(f.report+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	installAlwaysWorking(t, f)
	code, out, stderr := runObserveWait(t, f)
	if code != 0 || !strings.Contains(out, `"status":"done"`) || !strings.Contains(out, `"observe":true`) {
		t.Fatalf("observer code=%d out=%q stderr=%q, want the observe done line for the unshaped role", code, out, stderr)
	}
	if strings.Contains(out, `"task_report"`) {
		t.Fatalf("observer out=%q, want no settlement fields from the observer", out)
	}
	if _, err := os.Stat(stable); !os.IsNotExist(err) {
		t.Fatalf("the observer settled the task-report copy (stat err=%v)", err)
	}
	if got := f.getPolls(t); got != 1 {
		t.Fatalf("polls=%d, want one state read", got)
	}
	assertOnlyPollingCalls(t, f)
	f.assertNoHerdr(t)
}

// TestWaitHcAtomicReportNoMarkerNeverTakesFastPath (GH-565 control): the
// contract is recorded and the implementer's report even holds its complete
// shape, but the completion marker was never appended: on the atomic path
// the marker is required, so the fast path stays off and the wait reaches
// the unchanged timeout instead of settling a report the worker did not
// finish.
func TestWaitHcAtomicReportNoMarkerNeverTakesFastPath(t *testing.T) {
	f := newHcWakeFixture(t, "1", "none")
	f.report = filepath.Join(f.sd, "reports", "worker-run1.md")
	if err := os.MkdirAll(filepath.Dir(f.report), 0o700); err != nil {
		t.Fatal(err)
	}
	writeAtomicPointer(t, f, f.report, `,"atomic_report":1`)
	if err := os.WriteFile(f.report, []byte("# Report\n\nDone.\n\n## Files changed\n\n- src/a.go: changed\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.sd, "last-report-worker"), []byte(f.report+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	installAlwaysWorking(t, f)
	code, out, stderr := f.runWait(t, true, 30000)
	if code != 9 {
		t.Fatalf("code=%d out=%q stderr=%q, want the unchanged timeout exit without the marker", code, out, stderr)
	}
	if strings.Contains(out, `"status":"done"`) {
		t.Fatalf("out=%q, want no done line without the marker", out)
	}
	f.assertNoHerdr(t)
}

// TestWaitHcAtomicScouterMarkerInFenceNeverTakesFastPath (GH-565 control):
// an unshaped role's report carries the marker inside a fenced block — a
// quoted example, not the worker's final line — and nothing outside the
// fence follows the fence: the fence grammar keeps the marker from counting
// and the timeout stands.
func TestWaitHcAtomicScouterMarkerInFenceNeverTakesFastPath(t *testing.T) {
	f := newHcWakeFixture(t, "1", "none")
	f.report = filepath.Join(f.sd, "reports", "worker-run1.md")
	if err := os.MkdirAll(filepath.Dir(f.report), 0o700); err != nil {
		t.Fatal(err)
	}
	writeAtomicPointer(t, f, f.report, `,"atomic_report":1`, "scouter")
	if err := os.WriteFile(f.report, []byte("# Report\n\nScouted.\n\n```text\n<!-- soho:report-complete -->\n```\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.sd, "last-report-worker"), []byte(f.report+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	installAlwaysWorking(t, f)
	code, out, stderr := f.runWait(t, true, 30000)
	if code != 9 || strings.Contains(out, `"status":"done"`) {
		t.Fatalf("code=%d out=%q stderr=%q, want the timeout for a fenced marker", code, out, stderr)
	}
	f.assertNoHerdr(t)
}

// TestWaitHcAtomicReportMarkerNotFinalNeverTakesFastPath (GH-565 control):
// the marker line is present and the shape holds, but the worker wrote more
// after it: the marker only says the report ended where it ended, so a
// non-final marker keeps the fast path off.
func TestWaitHcAtomicReportMarkerNotFinalNeverTakesFastPath(t *testing.T) {
	f := newHcWakeFixture(t, "1", "none")
	f.report = filepath.Join(f.sd, "reports", "worker-run1.md")
	if err := os.MkdirAll(filepath.Dir(f.report), 0o700); err != nil {
		t.Fatal(err)
	}
	writeAtomicPointer(t, f, f.report, `,"atomic_report":1`)
	if err := os.WriteFile(f.report, []byte("# Report\n\nDone.\n\n<!-- soho:report-complete -->\n\n## Files changed\n\n- src/a.go: changed\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.sd, "last-report-worker"), []byte(f.report+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	installAlwaysWorking(t, f)
	code, out, stderr := f.runWait(t, true, 30000)
	if code != 9 || strings.Contains(out, `"status":"done"`) {
		t.Fatalf("code=%d out=%q stderr=%q, want the timeout for a non-final marker", code, out, stderr)
	}
	f.assertNoHerdr(t)
}

// TestWaitHcAtomicReportQuotedMarkerIsContent (GH-565 control, hostile
// content): a scouter's report quotes the marker mid-sentence in prose, as
// any worker explaining the contract might: the quotation must not complete
// the report — only the exact final line does.
func TestWaitHcAtomicReportQuotedMarkerIsContent(t *testing.T) {
	f := newHcWakeFixture(t, "1", "none")
	f.report = filepath.Join(f.sd, "reports", "worker-run1.md")
	if err := os.MkdirAll(filepath.Dir(f.report), 0o700); err != nil {
		t.Fatal(err)
	}
	writeAtomicPointer(t, f, f.report, `,"atomic_report":1`, "scouter")
	if err := os.WriteFile(f.report, []byte("# Report\n\nScouted. The contract says to end with `<!-- soho:report-complete -->` after all proof.\n\nNotes.\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.sd, "last-report-worker"), []byte(f.report+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	installAlwaysWorking(t, f)
	code, out, stderr := f.runWait(t, true, 30000)
	if code != 9 || strings.Contains(out, `"status":"done"`) {
		t.Fatalf("code=%d out=%q stderr=%q, want the timeout for a quoted marker", code, out, stderr)
	}
	f.assertNoHerdr(t)
}

// TestWaitHcStagedReportPublishesOnlyOnRename (GH-565): a worker publishing
// atomically stages the report as the dispatched path plus a `.part` suffix.
// While only the staging file exists, the wait keeps the existing
// settled-no-report outcome and exit 6: the lookup wants the exact path, and
// the renamed-candidate rules accept only files ending in `.md` (the staging
// file is written after the pointer, so its mtime would qualify — the suffix
// alone rejects it). The rename is held until that observed wait call proves
// the staging file alone did not complete the job; after publishing to the
// exact dispatched path the wait returns done with the existing exit 0 and
// the dispatched path in report. Status fixtures: phase 1 shows a working
// poll and then idle (the settle point the wake exists between them), phase 2
// reports idle directly; both status rows carry reported=true.
func TestWaitHcStagedReportPublishesOnlyOnRename(t *testing.T) {
	f := newHcWakeFixture(t, "1", "none")
	f.report = filepath.Join(f.sd, "reports", "worker-run1.md")
	staged := f.report + ".part"
	if err := os.WriteFile(filepath.Join(f.sd, "last-report-worker"), []byte(f.report+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(f.report), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(staged, []byte("Done: the work is done.\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	// One fake install covers both waits: the call log is shared, so the
	// first worker poll answers working and every later poll (phase 1's
	// settling poll and phase 2's first poll alike) answers idle.
	f.installHc(t,
		fakecli.Rule{Argv: []string{"get", "worker", "--json"}, Call: 1, Stdout: hcWakeWorking5},
		fakecli.Rule{Argv: []string{"get", "worker", "--json"}, Stdout: hcWakeIdle7},
		fakecli.Rule{Argv: []string{"wait", "worker"}, ArgvPrefix: true, Stdout: hcWakeWaitTurn(6)},
	)
	code, out, stderr := f.runWait(t, true, 0)
	if code != 6 {
		t.Fatalf("phase 1: code=%d out=%q stderr=%q, want settled-no-report exit 6 while only the staging file exists", code, out, stderr)
	}
	requireHcWaitReport(t, out, "settled-no-report", f.report)
	if _, err := os.Stat(staged); err != nil {
		t.Fatalf("phase 1: the staging file must survive the wait untouched: %v", err)
	}
	if _, err := os.Stat(f.report); !os.IsNotExist(err) {
		t.Fatalf("phase 1: the wait published the report itself (stat err=%v)", err)
	}
	if err := os.Rename(staged, f.report); err != nil {
		t.Fatal(err)
	}
	code, out, stderr = f.runWait(t, true, 0)
	if code != 0 {
		t.Fatalf("phase 2: code=%d out=%q stderr=%q, want the done exit after the rename", code, out, stderr)
	}
	requireHcWaitReport(t, out, "done", f.report)
	f.assertNoHerdr(t)
}
