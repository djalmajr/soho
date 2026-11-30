package cli

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/ompevents"
	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/spawn"
	"github.com/djalmajr/soho/internal/testutil/fakecli"
)

const (
	ompCloseGeneration = "abcdef0123456789abcdef0123456789"
	ompCloseSession    = "01a21f47-1491-71d6-88da-04729910c367"
	ompCloseWorkspace  = "sX"
	ompClosePID        = int64(54449)
)

type ompCloseFixture struct {
	*releaseHcFixture
	observer, eventFile, shutdown, genDir string
	argv                                  []string
	live, finished                        string
}

func ompCloseRecord(argv []string, state, reason string, code *int) string {
	encoded, _ := json.Marshal(argv)
	exit := "null"
	signal := "null"
	if code != nil {
		exit = fmt.Sprint(*code)
	}
	if state == "live" {
		return fmt.Sprintf(`{"address":"t7","name":"worker","state":"live","reported":true,"parent":"t1","created_ms":1795828533311,"labels":{"soho.session":%q,"soho.launch_profile":"omp-native-managed-v1"},"status":{"state":"idle","app":"omp"},"pid":%d,"argv":%s}`,
			ompCloseWorkspace, ompClosePID, encoded)
	}
	return fmt.Sprintf(`{"address":"t7","name":"worker","state":"finished","reason":%q,"exit_code":%s,"signal":%s,"reported":true,"parent":"t1","created_ms":1795828533311,"labels":{"soho.session":%q,"soho.launch_profile":"omp-native-managed-v1"},"status":{"state":"done","app":"omp"},"pid":%d,"argv":%s}`,
		reason, exit, signal, ompCloseWorkspace, ompClosePID, encoded)
}

func newOMPCloseFixture(t *testing.T, finished string) *ompCloseFixture {
	t.Helper()
	f := newReleaseHcFixture(t, nil)
	setReleaseHcKind(t, f, "omp")
	addReleaseHcReport(t, f, false)
	f.env["SOHO_OMP_CLOSE_DEADLINE_MS"] = "1000"
	f.env["SOHO_OMP_CLOSE_POLL_MS"] = "10"
	observer, eventFile := writeOMPEventGeneration(t, f.sd, ompCloseGeneration)
	dir := filepath.Dir(observer)
	shutdown := filepath.Join(dir, ompevents.ShutdownAsset)
	if err := os.WriteFile(shutdown, []byte("private shutdown extension\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	decision := filepath.Join(dir, ompevents.DecisionAsset)
	if err := os.WriteFile(decision, []byte("private decision observer\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	line, err := json.Marshal(ompevents.Record{V: 1, Type: "session_start", PID: ompClosePID,
		Session: ompCloseSession, Terminal: "t7", Generation: ompCloseGeneration, TS: 100})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(eventFile, append(line, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(ompevents.StatePath(f.sd, "worker"),
		[]byte(fmt.Sprintf(`{"generation":%q,"event_file":%q,"terminal":"t7"}`+"\n", ompCloseGeneration, eventFile)), 0o600); err != nil {
		t.Fatal(err)
	}
	policy, err := spawn.OMPManagedPolicy(f.env, f.root, "implementer")
	if err != nil {
		t.Fatal(err)
	}
	argv := []string{"/bin/omp", "--approval-mode", "always-ask", "--model", "fixture/model",
		"--thinking", "high", "--config", policy, "-e", observer, "-e", shutdown, "-e", decision}
	live := ompCloseRecord(argv, "live", "", nil)
	rules := []fakecli.Rule{
		{Argv: []string{"get", "t1", "--json"}, ArgvPrefix: true, Stdout: hcReleaseCaller},
		{Argv: []string{"get", "worker", "--json"}, ArgvPrefix: true, Stdout: hcReleaseWorkerLive},
		{Argv: []string{"get", "t7", "--json"}, ArgvPrefix: true, Call: 1, Stdout: live},
		{Argv: []string{"get", "t7", "--json"}, ArgvPrefix: true, Call: 2, Stdout: live},
		{Argv: []string{"get", "t7", "--json"}, ArgvPrefix: true, Call: 3, Stdout: finished},
		{Argv: []string{"get", "t7", "--json"}, ArgvPrefix: true, Stdout: finished},
		{Argv: []string{"kill", "t7", "--json"}, ArgvPrefix: true, Stdout: `{"address":"t7","state":"finished"}`},
		{Argv: []string{"rm", "t7", "--json"}, ArgvPrefix: true, Stdout: `{"removed":"t7"}`},
	}
	writeLifecycleRules(t, f.bin, rules)
	return &ompCloseFixture{releaseHcFixture: f, observer: observer, eventFile: eventFile,
		shutdown: shutdown, genDir: dir, argv: argv, live: live, finished: finished}
}

func rewriteOMPCloseRules(t *testing.T, f *ompCloseFixture, finished string) {
	t.Helper()
	rules := []fakecli.Rule{
		{Argv: []string{"get", "t1", "--json"}, ArgvPrefix: true, Stdout: hcReleaseCaller},
		{Argv: []string{"get", "worker", "--json"}, ArgvPrefix: true, Stdout: hcReleaseWorkerLive},
		{Argv: []string{"get", "t7", "--json"}, ArgvPrefix: true, Call: 1, Stdout: f.live},
		{Argv: []string{"get", "t7", "--json"}, ArgvPrefix: true, Call: 2, Stdout: f.live},
		{Argv: []string{"get", "t7", "--json"}, ArgvPrefix: true, Call: 3, Stdout: finished},
		{Argv: []string{"get", "t7", "--json"}, ArgvPrefix: true, Stdout: finished},
		{Argv: []string{"kill", "t7", "--json"}, ArgvPrefix: true, Stdout: `{"address":"t7","state":"finished"}`},
		{Argv: []string{"rm", "t7", "--json"}, ArgvPrefix: true, Stdout: `{"removed":"t7"}`},
	}
	writeLifecycleRules(t, f.bin, rules)
}

func setOMPCloseArgv(t *testing.T, f *ompCloseFixture, argv []string) {
	t.Helper()
	f.argv = argv
	f.live = ompCloseRecord(argv, "live", "", nil)
	rewriteOMPCloseRules(t, f, f.finished)
}

func writeOMPCloseRulesWithGet(t *testing.T, f *ompCloseFixture, get2, finished string) {
	t.Helper()
	rules := []fakecli.Rule{
		{Argv: []string{"get", "t1", "--json"}, ArgvPrefix: true, Stdout: hcReleaseCaller},
		{Argv: []string{"ls", "--label", "soho.session=sX", "--json"}, ArgvPrefix: true, Stdout: `{"terminals":[{"address":"t7","name":"worker","state":"live","reported":true,"status":{"state":"idle"}}]}`},
		{Argv: []string{"get", "worker", "--json"}, ArgvPrefix: true, Stdout: hcReleaseWorkerLive},
		{Argv: []string{"get", "t7", "--json"}, ArgvPrefix: true, Call: 1, Stdout: f.live},
		{Argv: []string{"get", "t7", "--json"}, ArgvPrefix: true, Call: 2, Stdout: get2},
		{Argv: []string{"get", "t7", "--json"}, ArgvPrefix: true, Call: 3, Stdout: finished},
		{Argv: []string{"get", "t7", "--json"}, ArgvPrefix: true, Stdout: finished},
		{Argv: []string{"kill", "t7", "--json"}, ArgvPrefix: true, Stdout: `{"address":"t7","state":"finished"}`},
		{Argv: []string{"rm", "t7", "--json"}, ArgvPrefix: true, Stdout: `{"removed":"t7"}`},
	}
	writeLifecycleRules(t, f.bin, rules)
}

func writeOMPCloseRulesAllGet(t *testing.T, f *ompCloseFixture, record string) {
	t.Helper()
	rules := []fakecli.Rule{
		{Argv: []string{"get", "t1", "--json"}, ArgvPrefix: true, Stdout: hcReleaseCaller},
		{Argv: []string{"get", "worker", "--json"}, ArgvPrefix: true, Stdout: hcReleaseWorkerLive},
		{Argv: []string{"get", "t7", "--json"}, ArgvPrefix: true, Stdout: record},
		{Argv: []string{"kill", "t7", "--json"}, ArgvPrefix: true, Stdout: `{"address":"t7","state":"finished"}`},
		{Argv: []string{"rm", "t7", "--json"}, ArgvPrefix: true, Stdout: `{"removed":"t7"}`},
	}
	writeLifecycleRules(t, f.bin, rules)
}

// answerOMPShutdown watches only this fixture's private request and replies
// with a matching bounded receipt. The goroutine is always stopped by the
// fixture cleanup, including when an assertion fails.
func answerOMPShutdown(t *testing.T, f *ompCloseFixture, state, reason string, capture chan<- ompevents.ShutdownRequest, mutate func(*ompevents.ShutdownReceipt)) {
	t.Helper()
	stop := make(chan struct{})
	done := make(chan struct{})
	request := filepath.Join(f.genDir, "shutdown-request.json")
	go func() {
		defer close(done)
		ticker := time.NewTicker(5 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-stop:
				return
			case <-ticker.C:
			}
			body, err := os.ReadFile(request)
			if err != nil || len(body) > 4096 {
				continue
			}
			var req ompevents.ShutdownRequest
			if json.Unmarshal(body, &req) != nil || req.RequestID == "" {
				continue
			}
			decision := ompevents.ShutdownReceipt{V: 1, Generation: req.Generation,
				Terminal: req.Terminal, Session: req.Session, PID: req.PID,
				RequestID: req.RequestID, State: state, Reason: reason}
			if mutate != nil {
				mutate(&decision)
			}
			receipt, err := json.Marshal(decision)
			if err != nil {
				return
			}
			if capture != nil {
				select {
				case capture <- req:
				default:
				}
			}
			_ = os.WriteFile(filepath.Join(f.genDir, "shutdown-receipt.json"), append(receipt, '\n'), 0o600)
			return
		}
	}()
	t.Cleanup(func() { close(stop); <-done })
}

func TestReleaseHcManagedOMPClosesCooperatively(t *testing.T) {
	skipUnlessManagedOMPEvidence(t)
	ok := 0
	f := newOMPCloseFixture(t, "")
	finished := ompCloseRecord(f.argv, "finished", "exited", &ok)
	f.finished = finished
	rewriteOMPCloseRules(t, f, finished)
	answerOMPShutdown(t, f, "accepted", "", nil, nil)
	code, out, stderr := f.run(t, "worker", "--close")
	if code != 0 || !strings.Contains(out, "closed terminal t7\n") {
		t.Fatalf("exit=%d stdout=%q stderr=%q", code, out, stderr)
	}
	calls := f.hcCalls(t)
	if len(callsTo(calls, "kill", "t7", "--json")) != 0 || len(callsTo(calls, "rm", "t7", "--json")) != 1 {
		t.Fatalf("cooperative close used hard teardown: %#v", calls)
	}
	if core.RosterLine(f.sd, "worker") != "" {
		t.Fatal("roster row kept after cooperative close")
	}
	for _, path := range []string{f.genDir, ompevents.StatePath(f.sd, "worker")} {
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Fatalf("owned OMP state was not cleaned: %s (%v)", path, err)
		}
	}
}

func TestReleaseHcManagedOMPBusyRefusalKeepsEverything(t *testing.T) {
	skipUnlessManagedOMPEvidence(t)
	f := newOMPCloseFixture(t, "")
	answerOMPShutdown(t, f, "refused", "busy", nil, nil)
	code, out, stderr := f.run(t, "worker", "--close")
	if code != 4 || out != "" || !strings.Contains(stderr, "was busy; retry release --close") {
		t.Fatalf("exit=%d stdout=%q stderr=%q", code, out, stderr)
	}
	calls := f.hcCalls(t)
	if len(callsTo(calls, "kill", "t7", "--json")) != 0 || len(callsTo(calls, "rm", "t7", "--json")) != 0 {
		t.Fatalf("busy refusal used hard teardown: %#v", calls)
	}
	if core.RosterLine(f.sd, "worker") == "" {
		t.Fatal("busy refusal removed the roster row")
	}
	if _, err := os.Stat(f.genDir); err != nil {
		t.Fatalf("busy refusal removed the generation: %v", err)
	}
	if _, err := os.Stat(filepath.Join(f.genDir, "shutdown-request.json")); !os.IsNotExist(err) {
		t.Fatalf("busy refusal left its request: %v", err)
	}
}

func TestReleaseHcManagedOMPTimeoutThenFinishedRetryRemoves(t *testing.T) {
	skipUnlessManagedOMPEvidence(t)
	f := newOMPCloseFixture(t, "")
	rewriteOMPCloseRules(t, f, f.live)
	code, out, stderr := f.run(t, "worker", "--close")
	if code != 4 || !strings.Contains(stderr, "acknowledgement for terminal t7 did not arrive") {
		t.Fatalf("first exit=%d stdout=%q stderr=%q", code, out, stderr)
	}
	if core.RosterLine(f.sd, "worker") == "" {
		t.Fatal("timeout removed the roster row")
	}
	if err := os.Remove(filepath.Join(f.bin, "hc.calls.jsonl")); err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	ok := 0
	finished := ompCloseRecord(f.argv, "finished", "exited", &ok)
	writeOMPCloseRulesAllGet(t, f, finished)
	code, out, stderr = f.run(t, "worker", "--close")
	if code != 0 || !strings.Contains(out, "closed terminal t7\n") {
		t.Fatalf("retry exit=%d stdout=%q stderr=%q", code, out, stderr)
	}
	if len(callsTo(f.hcCalls(t), "rm", "t7", "--json")) != 1 {
		t.Fatalf("retry did not remove the exact record once: %#v", f.hcCalls(t))
	}
}

func TestReleaseHcManagedOMPAbnormalExitIsPermanent(t *testing.T) {
	code143 := 143
	f := newOMPCloseFixture(t, ompCloseRecord(nil, "finished", "exited", &code143))
	rewriteOMPCloseRules(t, f, ompCloseRecord(f.argv, "finished", "exited", &code143))
	answerOMPShutdown(t, f, "accepted", "", nil, nil)
	code, out, stderr := f.run(t, "worker", "--close")
	if code != 4 || !strings.Contains(stderr, "inspect it, then release --close --force") {
		t.Fatalf("exit=%d stdout=%q stderr=%q", code, out, stderr)
	}
	if len(callsTo(f.hcCalls(t), "rm", "t7", "--json")) != 0 || core.RosterLine(f.sd, "worker") == "" {
		t.Fatalf("abnormal exit was removed or hard-closed: %#v", f.hcCalls(t))
	}
	if _, err := os.Stat(f.genDir); err != nil {
		t.Fatalf("abnormal exit removed the generation: %v", err)
	}
}

func TestReleaseHcManagedOMPSessionPIDAndGenerationDriftRefuse(t *testing.T) {
	skipUnlessManagedOMPEvidence(t)
	t.Run("pid", func(t *testing.T) {
		ok := 0
		finished := ompCloseRecord(nil, "finished", "exited", &ok)
		f := newOMPCloseFixture(t, finished)
		drifted := strings.Replace(f.live, `"pid":54449`, `"pid":1`, 1)
		if drifted == f.live {
			t.Fatal("fixture did not contain the expected PID")
		}
		writeOMPCloseRulesWithGet(t, f, drifted, finished)
		code, _, stderr := f.run(t, "worker", "--close")
		if code != 4 || !strings.Contains(stderr, "no longer matches the managed OMP launch") {
			t.Fatalf("exit=%d stderr=%q", code, stderr)
		}
		if len(callsTo(f.hcCalls(t), "kill", "t7", "--json")) != 0 {
			t.Fatalf("PID drift was hard-closed: %#v", f.hcCalls(t))
		}
	})
	t.Run("generation", func(t *testing.T) {
		ok := 0
		finished := ompCloseRecord(nil, "finished", "exited", &ok)
		f := newOMPCloseFixture(t, finished)
		drifted := append([]string(nil), f.argv...)
		drifted[len(drifted)-1] = filepath.Join(filepath.Dir(f.shutdown), "11111111111111111111111111111111", ompevents.ShutdownAsset)
		setOMPCloseArgv(t, f, drifted)
		code, _, stderr := f.run(t, "worker", "--close")
		if code != 4 || !strings.Contains(stderr, "no matching managed OMP binding") {
			t.Fatalf("exit=%d stderr=%q", code, stderr)
		}
		if len(callsTo(f.hcCalls(t), "kill", "t7", "--json")) != 0 {
			t.Fatalf("generation drift was hard-closed: %#v", f.hcCalls(t))
		}
	})
}

func TestReleaseHcManagedOMPOrphanClosesCooperatively(t *testing.T) {
	skipUnlessManagedOMPEvidence(t)
	ok := 0
	f := newOMPCloseFixture(t, "")
	finished := ompCloseRecord(f.argv, "finished", "exited", &ok)
	writeOMPCloseRulesWithGet(t, f, f.live, finished)
	if err := os.WriteFile(filepath.Join(f.sd, "agents.tsv"), []byte("# name\tpane\tkind\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	row := strings.Replace(releasedRow("worker", "t7"), "\tgrok\t", "\tomp\t", 1)
	if err := os.WriteFile(filepath.Join(f.sd, "released-panes.tsv"), []byte("# name\tpane\tkind\treleased\n"+row+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	answerOMPShutdown(t, f, "accepted", "", nil, nil)
	code, out, stderr := f.run(t, "worker", "--close")
	if code != 0 || !strings.Contains(out, "released worker (terminal t7 closed") {
		t.Fatalf("exit=%d stdout=%q stderr=%q", code, out, stderr)
	}
	if len(callsTo(f.hcCalls(t), "kill", "t7", "--json")) != 0 || len(callsTo(f.hcCalls(t), "rm", "t7", "--json")) != 1 {
		t.Fatalf("orphan cooperative close used hard teardown: %#v", f.hcCalls(t))
	}
}

func TestReleaseHcManagedOMPPostsControllerDeadline(t *testing.T) {
	skipUnlessManagedOMPEvidence(t)
	f := newOMPCloseFixture(t, "")
	rewriteOMPCloseRules(t, f, f.live)
	capture := make(chan ompevents.ShutdownRequest, 1)
	answerOMPShutdown(t, f, "refused", "busy", capture, nil)
	start := time.Now()
	code, _, _ := f.run(t, "worker", "--close")
	if code != 4 {
		t.Fatalf("exit=%d", code)
	}
	select {
	case request := <-capture:
		lower := start.Add(900 * time.Millisecond).UnixMilli()
		upper := start.Add(2 * time.Second).UnixMilli()
		if request.DeadlineMS < lower || request.DeadlineMS > upper {
			t.Fatalf("posted deadline=%d, want the controller deadline in [%d,%d]", request.DeadlineMS, lower, upper)
		}
	default:
		t.Fatal("no request was captured")
	}
}

func TestReleaseHcManagedOMPRefusesWrongSessionReceipt(t *testing.T) {
	skipUnlessManagedOMPEvidence(t)
	f := newOMPCloseFixture(t, "")
	answerOMPShutdown(t, f, "accepted", "", nil, func(receipt *ompevents.ShutdownReceipt) {
		receipt.Session = "01a21f47-1b84-74f3-b8d8-e034e5987ae9"
	})
	code, out, stderr := f.run(t, "worker", "--close")
	if code != 4 || out != "" || !strings.Contains(stderr, "acknowledgement for terminal t7 did not arrive") {
		t.Fatalf("exit=%d stdout=%q stderr=%q", code, out, stderr)
	}
	if len(callsTo(f.hcCalls(t), "kill", "t7", "--json")) != 0 || len(callsTo(f.hcCalls(t), "rm", "t7", "--json")) != 0 {
		t.Fatalf("wrong-session receipt caused hard teardown: %#v", f.hcCalls(t))
	}
	if core.RosterLine(f.sd, "worker") == "" {
		t.Fatal("wrong-session receipt removed the roster row")
	}
}

// ompCloseNativeFinishedRecord mirrors the observed native typed normal exit:
// same immutable identity and argv, status null, no reporter status object.
func ompCloseNativeFinishedRecord(argv []string) string {
	encoded, _ := json.Marshal(argv)
	return fmt.Sprintf(`{"address":"t7","name":"worker","state":"finished","reason":"exited","exit_code":0,"signal":null,"reported":true,"parent":"t1","created_ms":1795828533311,"labels":{"soho.session":%q,"soho.launch_profile":"omp-native-managed-v1"},"status":null,"pid":%d,"cwd":"/fixture/worktree","argv":%s}`,
		ompCloseWorkspace, ompClosePID, encoded)
}

func TestReleaseHcManagedOMPRetryReconcilesTypedFinished(t *testing.T) {
	skipUnlessManagedOMPEvidence(t)
	f := newOMPCloseFixture(t, "")
	writeOMPCloseRulesAllGet(t, f, f.live)
	code, _, stderr := f.run(t, "worker", "--close")
	if code != 4 || !strings.Contains(stderr, "acknowledgement for terminal t7 did not arrive") {
		t.Fatalf("first exit=%d stderr=%q", code, stderr)
	}
	if err := os.Remove(filepath.Join(f.bin, "hc.calls.jsonl")); err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	finished := ompCloseNativeFinishedRecord(f.argv)
	writeOMPCloseRulesAllGet(t, f, finished)
	code, out, stderr := f.run(t, "worker", "--close")
	if code != 0 || !strings.Contains(out, "closed terminal t7\n") {
		t.Fatalf("retry exit=%d stdout=%q stderr=%q", code, out, stderr)
	}
	calls := f.hcCalls(t)
	if len(callsTo(calls, "kill", "t7", "--json")) != 0 || len(callsTo(calls, "rm", "t7", "--json")) != 1 {
		t.Fatalf("retry did not do one scoped removal: %#v", calls)
	}
	for _, call := range calls {
		if len(call.Argv) > 0 && (call.Argv[0] == "send" || call.Argv[0] == "keys") {
			t.Fatalf("reconciliation wrote to the worker: %#v", call)
		}
	}
	if _, err := os.Stat(filepath.Join(f.genDir, "shutdown-request.json")); !os.IsNotExist(err) {
		t.Fatalf("reconciliation wrote a request: %v", err)
	}
	if core.RosterLine(f.sd, "worker") != "" {
		t.Fatal("roster row kept after typed finished reconciliation")
	}
}

func TestOMPCloseBoundsAreShortenOnly(t *testing.T) {
	deadline, poll := ompCloseBounds(platform.Env{
		"SOHO_OMP_CLOSE_DEADLINE_MS": "20000",
		"SOHO_OMP_CLOSE_POLL_MS":     "6000",
	})
	if deadline != 15*time.Second || poll >= deadline {
		t.Fatalf("deadline=%s poll=%s; production ceiling must stay 15s", deadline, poll)
	}
	deadline, poll = ompCloseBounds(platform.Env{
		"SOHO_OMP_CLOSE_DEADLINE_MS": "1000",
		"SOHO_OMP_CLOSE_POLL_MS":     "10",
	})
	if deadline != time.Second || poll != 10*time.Millisecond {
		t.Fatalf("shortening override ignored: deadline=%s poll=%s", deadline, poll)
	}
}

func TestReleaseHcManagedOMPFinishedReconciliationKeepsConflictingState(t *testing.T) {
	cases := []struct {
		name   string
		change func(t *testing.T, f *ompCloseFixture, finished string) string
	}{
		{"wrong pid", func(t *testing.T, f *ompCloseFixture, finished string) string {
			out := strings.Replace(finished, `"pid":54449`, `"pid":1`, 1)
			if out == finished {
				t.Fatal("fixture missing PID")
			}
			return out
		}},
		{"wrong parent", func(t *testing.T, f *ompCloseFixture, finished string) string {
			out := strings.Replace(finished, `"parent":"t1"`, `"parent":"t9"`, 1)
			if out == finished {
				t.Fatal("fixture missing parent")
			}
			return out
		}},
		{"wrong workspace", func(t *testing.T, f *ompCloseFixture, finished string) string {
			out := strings.Replace(finished, `"soho.session":"sX"`, `"soho.session":"other"`, 1)
			if out == finished {
				t.Fatal("fixture missing workspace")
			}
			return out
		}},
		{"drifted shutdown asset", func(t *testing.T, f *ompCloseFixture, finished string) string {
			drifted := append([]string(nil), f.argv...)
			drifted[len(drifted)-1] = filepath.Join(filepath.Dir(f.shutdown), "11111111111111111111111111111111", ompevents.ShutdownAsset)
			setOMPCloseArgv(t, f, drifted)
			return ompCloseNativeFinishedRecord(f.argv)
		}},
		{"missing binding", func(t *testing.T, f *ompCloseFixture, finished string) string {
			if err := os.Remove(ompevents.StatePath(f.sd, "worker")); err != nil {
				t.Fatal(err)
			}
			return finished
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newOMPCloseFixture(t, "")
			finished := tc.change(t, f, ompCloseNativeFinishedRecord(f.argv))
			writeOMPCloseRulesAllGet(t, f, finished)
			code, out, stderr := f.run(t, "worker", "--close")
			if code != 4 {
				t.Fatalf("exit=%d stdout=%q stderr=%q", code, out, stderr)
			}
			if len(callsTo(f.hcCalls(t), "rm", "t7", "--json")) != 0 || core.RosterLine(f.sd, "worker") == "" {
				t.Fatalf("conflicting finished record was removed: %#v", f.hcCalls(t))
			}
			for _, call := range f.hcCalls(t) {
				if len(call.Argv) > 0 && (call.Argv[0] == "send" || call.Argv[0] == "keys") {
					t.Fatalf("conflicting finished record wrote to the worker: %#v", call)
				}
			}
		})
	}
}

func writeOMPCloseRulesAbsent(t *testing.T, f *ompCloseFixture) {
	t.Helper()
	absent := fakecli.Rule{Argv: []string{"get", "t7", "--json"}, ArgvPrefix: true, Code: 3,
		Stderr: `{"error":{"kind":"not_found","message":"no such terminal"}}`}
	rules := []fakecli.Rule{
		{Argv: []string{"get", "t1", "--json"}, ArgvPrefix: true, Stdout: hcReleaseCaller},
		{Argv: []string{"get", "worker", "--json"}, ArgvPrefix: true, Stdout: hcReleaseWorkerLive},
		{Argv: []string{"get", "t7", "--json"}, ArgvPrefix: true, Call: 1, Stdout: f.live},
		{Argv: []string{"get", "t7", "--json"}, ArgvPrefix: true, Call: 2, Stdout: f.live},
		{Argv: []string{"get", "t7", "--json"}, ArgvPrefix: true, Call: 3, Stdout: absent.Stdout, Code: absent.Code, Stderr: absent.Stderr},
		absent,
		{Argv: []string{"kill", "t7", "--json"}, ArgvPrefix: true, Stdout: `{"address":"t7","state":"finished"}`},
		{Argv: []string{"rm", "t7", "--json"}, ArgvPrefix: true, Stdout: `{"removed":"t7"}`},
	}
	writeLifecycleRules(t, f.bin, rules)
}

func TestReleaseHcManagedOMPAbsentRecordAfterAcceptIsTransient(t *testing.T) {
	skipUnlessManagedOMPEvidence(t)
	f := newOMPCloseFixture(t, "")
	writeOMPCloseRulesAbsent(t, f)
	answerOMPShutdown(t, f, "accepted", "", nil, nil)
	code, out, stderr := f.run(t, "worker", "--close")
	if code != 4 || out != "" || !strings.Contains(stderr, "disappeared before a normal OMP exit was proved") {
		t.Fatalf("exit=%d stdout=%q stderr=%q", code, out, stderr)
	}
	if len(callsTo(f.hcCalls(t), "rm", "t7", "--json")) != 0 || core.RosterLine(f.sd, "worker") == "" {
		t.Fatalf("absent record was treated as a replacement: %#v", f.hcCalls(t))
	}
	if _, err := os.Stat(filepath.Join(f.genDir, "shutdown-request.json")); !os.IsNotExist(err) {
		t.Fatalf("absent-record branch left its request: %v", err)
	}
}

func TestReleaseHcManagedOMPIdentityChangeAfterAcceptKeepsState(t *testing.T) {
	skipUnlessManagedOMPEvidence(t)
	f := newOMPCloseFixture(t, "")
	drifted := strings.Replace(f.live, `"created_ms":1795828533311`, `"created_ms":1795828533312`, 1)
	if drifted == f.live {
		t.Fatal("fixture missing created_ms")
	}
	writeOMPCloseRulesWithGet(t, f, drifted, drifted)
	answerOMPShutdown(t, f, "accepted", "", nil, nil)
	code, _, stderr := f.run(t, "worker", "--close")
	if code != 4 || !strings.Contains(stderr, "changed identity during the managed OMP close") {
		t.Fatalf("exit=%d stderr=%q", code, stderr)
	}
	if len(callsTo(f.hcCalls(t), "rm", "t7", "--json")) != 0 || core.RosterLine(f.sd, "worker") == "" {
		t.Fatalf("identity change was removed: %#v", f.hcCalls(t))
	}
	if _, err := os.Stat(filepath.Join(f.genDir, "shutdown-request.json")); !os.IsNotExist(err) {
		t.Fatalf("identity change left its request: %v", err)
	}
}

func TestReleaseHcManagedOMPAdvertisedWithoutBindingRefuses(t *testing.T) {
	f := newOMPCloseFixture(t, "")
	if err := os.Remove(ompevents.StatePath(f.sd, "worker")); err != nil {
		t.Fatal(err)
	}
	code, _, stderr := f.run(t, "worker", "--close")
	if code != 4 || !strings.Contains(stderr, "no matching managed OMP binding") {
		t.Fatalf("exit=%d stderr=%q", code, stderr)
	}
	if len(callsTo(f.hcCalls(t), "rm", "t7", "--json")) != 0 {
		t.Fatalf("unbound advertised worker was hard-closed: %#v", f.hcCalls(t))
	}
}

func TestReleaseHcManagedOMPAdvertisedWithInvalidArgsRefuses(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func([]string, *ompCloseFixture) []string
	}{
		{"trailing extension", func(argv []string, f *ompCloseFixture) []string {
			return append(argv, "-e", filepath.Join(f.genDir, "unproven.ts"))
		}},
		{"reordered extension pairs", func(argv []string, _ *ompCloseFixture) []string {
			argv[10], argv[12] = argv[12], argv[10]
			return argv
		}},
		{"observer outside the bound generation", func(argv []string, f *ompCloseFixture) []string {
			argv[10] = filepath.Join(filepath.Dir(f.genDir), "other-generation", filepath.Base(f.observer))
			return argv
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newOMPCloseFixture(t, "")
			args := tc.change(append([]string(nil), f.argv...), f)
			f.finished = ompCloseNativeFinishedRecord(args)
			setOMPCloseArgv(t, f, args)
			requests := make(chan ompevents.ShutdownRequest, 1)
			answerOMPShutdown(t, f, "accepted", "", requests, nil)

			code, out, stderr := f.run(t, "worker", "--close")
			if code != 4 || out != "" || !strings.Contains(stderr, "no matching managed OMP binding") {
				t.Errorf("exit=%d stdout=%q stderr=%q", code, out, stderr)
			}
			calls := f.hcCalls(t)
			if len(callsTo(calls, "kill", "t7", "--json")) != 0 ||
				len(callsTo(calls, "rm", "t7", "--json")) != 0 || core.RosterLine(f.sd, "worker") == "" {
				t.Error("unproven managed launch was closed or forgotten")
			}
			select {
			case <-requests:
				t.Error("unproven managed launch received a shutdown request")
			default:
			}
		})
	}
}
