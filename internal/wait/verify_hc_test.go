package wait

// SOH-587 stage b2: the Core verify path tests. The child runs `soho gate`
// (the orchestrator's decision of the second correction): the fake ChildRunner
// records the ChildRun it receives and simulates the gate's evidence files at
// the prefix the Args carry; the fake Runtime records the Close targets.

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/djalmajr/soho/internal/briefverify"
	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/jsonjs"
	"github.com/djalmajr/soho/internal/platform"
	queuepkg "github.com/djalmajr/soho/internal/queue"
	"github.com/djalmajr/soho/internal/transport"
)

// fakeVerifyRunner is the fake ChildRunner of the Core verify tests: it
// records every ChildRun it receives and writes the gate's evidence files at
// the prefix the Args carry — the names the real gate would use for item n.
// The record model of the cleanup race: `held` marks the name as held by a
// record — RunChild refuses a held name with FailureConflict, and an
// accepted RemoveFinishedChild releases it. `removeScript` scripts the
// RemoveFinishedChild replies in call order; the last entry repeats once the
// script runs out, and the empty script accepts on the first call.
type fakeVerifyRunner struct {
	mu            sync.Mutex
	runs          []transport.ChildRun
	removed       []string
	closed        []transport.Target
	address       string
	runErr        *transport.Failure
	resultExit    int
	resultStart   string
	resultExpired bool
	stdout        string
	stderr        string
	noResult      bool
	held          bool
	removeScript  []transport.Reply[bool]
}

func (f *fakeVerifyRunner) RunChild(ctx context.Context, run transport.ChildRun, call transport.Call) transport.Reply[string] {
	f.mu.Lock()
	f.runs = append(f.runs, run)
	f.mu.Unlock()
	// The child runs the gate and writes the evidence at the prefix the Args
	// carry; the files come before the reply even when the reply is the
	// unknown outcome (the child may have run).
	if !f.noResult && len(run.Args) >= 2 {
		prefix := run.Args[1]
		_ = os.WriteFile(prefix+".result.json", []byte(f.resultJSON()), 0o600)
		_ = os.WriteFile(prefix+".stdout", []byte(f.stdout), 0o600)
		_ = os.WriteFile(prefix+".stderr", []byte(f.stderr), 0o600)
	}
	if f.runErr != nil {
		return transport.Reply[string]{Err: f.runErr}
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.held {
		return transport.Reply[string]{Err: &transport.Failure{Kind: transport.FailureConflict, Message: "name taken"}}
	}
	f.held = true
	return transport.Reply[string]{Value: f.address, Valid: true}
}

func (f *fakeVerifyRunner) resultJSON() string {
	return fmt.Sprintf(`{"pid":4242,"started":"2026-12-06T00:00:00Z","completed":"2026-12-06T00:00:00Z","execution_bound":"30s","native_exit":%d,"signal":"","context_expired":%t,"wait_joined":true,"wait_error":"","start_error":"%s"}`, f.resultExit, f.resultExpired, f.resultStart)
}

func (f *fakeVerifyRunner) RemoveFinishedChild(ctx context.Context, name string, call transport.Call) transport.Reply[bool] {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.removed = append(f.removed, name)
	var rep transport.Reply[bool]
	switch {
	case len(f.removeScript) == 0:
		rep = transport.Reply[bool]{Value: true, Valid: true}
	default:
		i := len(f.removed) - 1
		if i >= len(f.removeScript) {
			i = len(f.removeScript) - 1
		}
		rep = f.removeScript[i]
	}
	if rep.Err == nil && rep.Value {
		f.held = false
	}
	return rep
}

// fakeVerifyRuntime is the fake Runtime of the Core verify tests: it records
// the Close targets. The verify path never calls the other methods; each
// stub panics so an unexpected call fails the test loudly.
type fakeVerifyRuntime struct {
	runner *fakeVerifyRunner
}

func (r *fakeVerifyRuntime) Close(ctx context.Context, target transport.Target, call transport.Call) transport.Reply[bool] {
	r.runner.mu.Lock()
	r.runner.closed = append(r.runner.closed, target)
	r.runner.mu.Unlock()
	return transport.Reply[bool]{Value: true, Valid: true}
}

func (r *fakeVerifyRuntime) Caller() transport.Caller { panic("verify does not call Caller") }

func (r *fakeVerifyRuntime) Current(ctx context.Context, call transport.Call) transport.Reply[transport.Caller] {
	panic("verify does not call Current")
}

func (r *fakeVerifyRuntime) CheckCaller(ctx context.Context, call transport.Call) transport.Reply[transport.CallerCheck] {
	panic("verify does not call CheckCaller")
}

func (r *fakeVerifyRuntime) List(ctx context.Context, scope transport.Scope, call transport.Call) transport.Reply[[]transport.Terminal] {
	panic("verify does not call List")
}

func (r *fakeVerifyRuntime) Get(ctx context.Context, target transport.Target, call transport.Call) transport.Reply[transport.Terminal] {
	panic("verify does not call Get")
}

func (r *fakeVerifyRuntime) Send(ctx context.Context, target transport.Target, send transport.Send, call transport.Call) transport.Reply[string] {
	panic("verify does not call Send")
}

func (r *fakeVerifyRuntime) Keys(ctx context.Context, target transport.Target, keys string, pane bool, call transport.Call) transport.Reply[bool] {
	panic("verify does not call Keys")
}

func (r *fakeVerifyRuntime) Read(ctx context.Context, target transport.Target, read transport.Read, call transport.Call) transport.Reply[string] {
	panic("verify does not call Read")
}

func (r *fakeVerifyRuntime) Start(ctx context.Context, start transport.Start, call transport.Call) transport.Reply[string] {
	panic("verify does not call Start")
}

func (r *fakeVerifyRuntime) CallerAgentName(ctx context.Context, call transport.Call) transport.Reply[string] {
	panic("verify does not call CallerAgentName")
}

func (r *fakeVerifyRuntime) SendText(ctx context.Context, target transport.Target, text string, call transport.Call) transport.Reply[bool] {
	panic("verify does not call SendText")
}

func (r *fakeVerifyRuntime) GetGone(ctx context.Context, target transport.Target, call transport.Call) transport.Reply[bool] {
	panic("verify does not call GetGone")
}

// The real hc backend implements Transport, Runtime and ChildRunner on one
// object; the fake delegates the child capability to the recording runner so
// the services type assertion finds it.
func (r *fakeVerifyRuntime) RunChild(ctx context.Context, run transport.ChildRun, call transport.Call) transport.Reply[string] {
	return r.runner.RunChild(ctx, run, call)
}

func (r *fakeVerifyRuntime) RemoveFinishedChild(ctx context.Context, name string, call transport.Call) transport.Reply[bool] {
	return r.runner.RemoveFinishedChild(ctx, name, call)
}

// installVerifyCoreServices replaces the services seam with the fake runner
// on both Runtime and Terminal, the way the wake tests replace wakeServices.
func installVerifyCoreServices(t *testing.T, runner *fakeVerifyRunner) {
	t.Helper()
	runtime := &fakeVerifyRuntime{runner: runner}
	svc := transport.Services{Runtime: runtime, Terminal: runtime}
	old := verifyHcServices
	verifyHcServices = func(platform.Env) transport.Services { return svc }
	t.Cleanup(func() { verifyHcServices = old })
}

// shortenVerifyCoreGrace trims the result-poll grace for the tests that run
// the no-result paths; production keeps the 10s margin of the gate's
// termination sequence.
func shortenVerifyCoreGrace(t *testing.T) {
	t.Helper()
	old := verifyCoreGrace
	verifyCoreGrace = 300 * time.Millisecond
	t.Cleanup(func() { verifyCoreGrace = old })
}

// verifyItemFields reads an item's status and reason.
func verifyItemFields(t *testing.T, item *jsonjs.Object) (string, string) {
	t.Helper()
	status, _ := item.Get("status")
	reason, hasReason := item.Get("reason")
	if !hasReason {
		reason = ""
	}
	return fmt.Sprint(status), fmt.Sprint(reason)
}

func verifyCoreEnv() platform.Env { return platform.Env{"HC_TERMINAL_ID": "t1"} }

func verifyCoreCtx() *core.Config { return &core.Config{Entries: map[string]core.ConfigEntry{}} }

func TestVerifyCoreChildRunShape(t *testing.T) { // mutation: the ChildRun loses the gate Args, the launcher or the flags
	resetVerifyConfigWarned(t)
	dir := t.TempDir()
	logDir := t.TempDir()
	runner := &fakeVerifyRunner{address: "addr-1"}
	installVerifyCoreServices(t, runner)
	env := verifyCoreEnv()
	v := briefverify.Verify{Line: 7, Command: "echo it's", Expect: "exit", ExitCode: 0}
	item := runVerifyItem(dir, logDir, "worker", 2, v, 30*time.Second, verifyCorePath(verifyCoreCtx(), env))
	status, reason := verifyItemFields(t, item)
	if status != "verified" || reason != "" {
		t.Fatalf("status=%q reason=%q, want verified", status, reason)
	}
	runner.mu.Lock()
	runs := runner.runs
	runner.mu.Unlock()
	if len(runs) != 1 {
		t.Fatalf("%d ChildRuns recorded, want 1", len(runs))
	}
	run := runs[0]
	if run.Name != "verify-worker-2" {
		t.Fatalf("Name = %q, want verify-worker-2", run.Name)
	}
	// The child runs the soho launcher, like the wake arming.
	if want := platform.LauncherPath(env); run.Program != want {
		t.Fatalf("Program = %q, want the launcher %q", run.Program, want)
	}
	// The exact Args of the gate command: gate, the evidence prefix, the
	// bound, the separator and the command's fields.
	wantArgs := []string{"gate", filepath.Join(logDir, "2"), "30s", "--", "echo", "it's"}
	if len(run.Args) != len(wantArgs) {
		t.Fatalf("Args = %q, want %q", run.Args, wantArgs)
	}
	for i := range wantArgs {
		if run.Args[i] != wantArgs[i] {
			t.Fatalf("Args[%d] = %q, want %q", i, run.Args[i], wantArgs[i])
		}
	}
	if run.Cwd != dir {
		t.Fatalf("Cwd = %q, want %q", run.Cwd, dir)
	}
	if run.NotifyCaller {
		t.Fatal("NotifyCaller = true, want false")
	}
	if run.OutliveCaller {
		t.Fatal("OutliveCaller = true, want false")
	}
	if run.StateDir != "" {
		t.Fatalf("StateDir = %q, want the empty root of an unset SOHO_DIR", run.StateDir)
	}
}

// SOH-694: the verify child inherits the daemon's environment, so it
// receives exactly the wait's PATH entry — and nothing when that is empty.
func TestVerifyCoreChildEnvPath(t *testing.T) { // mutation: no Env passed (E1), or PATH passed even when empty (E2)
	resetVerifyConfigWarned(t)
	dir := t.TempDir()
	v := briefverify.Verify{Line: 7, Command: "true", Expect: "exit", ExitCode: 0}
	t.Run("wait PATH forwarded as the only entry", func(t *testing.T) {
		logDir := t.TempDir()
		runner := &fakeVerifyRunner{address: "addr-1"}
		installVerifyCoreServices(t, runner)
		env := verifyCoreEnv()
		env["PATH"] = "/fixture/caller-bin:/fixture/sys-bin"
		item := runVerifyItem(dir, logDir, "worker", 1, v, 30*time.Second, verifyCorePath(verifyCoreCtx(), env))
		status, reason := verifyItemFields(t, item)
		if status != "verified" || reason != "" {
			t.Fatalf("status=%q reason=%q, want verified", status, reason)
		}
		runner.mu.Lock()
		runs := runner.runs
		runner.mu.Unlock()
		if len(runs) != 1 {
			t.Fatalf("%d ChildRuns recorded, want 1", len(runs))
		}
		want := map[string]string{"PATH": "/fixture/caller-bin:/fixture/sys-bin"}
		if !reflect.DeepEqual(runs[0].Env, want) {
			t.Fatalf("Env = %v, want exactly %v", runs[0].Env, want)
		}
	})
	t.Run("empty wait PATH adds no entry", func(t *testing.T) {
		logDir := t.TempDir()
		runner := &fakeVerifyRunner{address: "addr-1"}
		installVerifyCoreServices(t, runner)
		item := runVerifyItem(dir, logDir, "worker", 1, v, 30*time.Second, verifyCorePath(verifyCoreCtx(), verifyCoreEnv()))
		status, reason := verifyItemFields(t, item)
		if status != "verified" || reason != "" {
			t.Fatalf("status=%q reason=%q, want verified", status, reason)
		}
		runner.mu.Lock()
		runs := runner.runs
		runner.mu.Unlock()
		if len(runs) != 1 {
			t.Fatalf("%d ChildRuns recorded, want 1", len(runs))
		}
		if len(runs[0].Env) != 0 {
			t.Fatalf("Env = %v, want empty for an empty wait PATH", runs[0].Env)
		}
	})
}

// SOH-696 (E3): a PATH that is not valid UTF-8 must not reach the Verify
// child (Core refuses the child and every Verify item is lost). The child
// runs without PATH, exactly one warning prints, and it never contains the
// raw value; the Verify items still run.
func TestVerifyCoreChildEnvPathInvalidUTF8(t *testing.T) { // mutation: the invalid PATH is passed through
	resetVerifyConfigWarned(t)
	stderr := captureNudgeStderr(t)
	dir := t.TempDir()
	logDir := t.TempDir()
	runner := &fakeVerifyRunner{address: "addr-1"}
	installVerifyCoreServices(t, runner)
	env := verifyCoreEnv()
	raw := string([]byte{'/', 'f', 'i', 'x', 0xff, 0xfe, 'b', 'i', 'n'})
	env["PATH"] = raw
	v := briefverify.Verify{Line: 7, Command: "true", Expect: "exit", ExitCode: 0}
	item := runVerifyItem(dir, logDir, "worker", 1, v, 30*time.Second, verifyCorePath(verifyCoreCtx(), env))
	status, reason := verifyItemFields(t, item)
	if status != "verified" || reason != "" {
		t.Fatalf("status=%q reason=%q, want verified: the Verify items still run without the invalid PATH", status, reason)
	}
	runner.mu.Lock()
	runs := runner.runs
	runner.mu.Unlock()
	if len(runs) != 1 {
		t.Fatalf("%d ChildRuns recorded, want 1", len(runs))
	}
	if _, present := runs[0].Env["PATH"]; present {
		t.Fatalf("child Env = %v, want no PATH entry for a non-UTF-8 PATH", runs[0].Env)
	}
	const want = "verify: PATH is not valid UTF-8; the Verify child runs without it"
	if n := strings.Count(stderr.String(), want); n != 1 {
		t.Fatalf("the non-UTF-8 warning fired %d times, want exactly once: stderr=%q", n, stderr.String())
	}
	if strings.Contains(stderr.String(), raw) {
		t.Fatalf("stderr=%q leaks the raw invalid PATH value", stderr.String())
	}
}

func TestVerifyCoreExitExpectations(t *testing.T) { // mutation: the exit comparison is dropped
	resetVerifyConfigWarned(t)
	dir := t.TempDir()
	v := briefverify.Verify{Line: 7, Command: "true", Expect: "exit", ExitCode: 0}
	for _, tc := range []struct {
		name       string
		exit       int
		wantStatus string
		wantReason string
	}{
		{"exit-0", 0, "verified", ""},
		{"exit-1", 1, "failed", "exit 1, expected 0"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			logDir := t.TempDir()
			runner := &fakeVerifyRunner{address: "addr-1", resultExit: tc.exit}
			installVerifyCoreServices(t, runner)
			item := runVerifyItem(dir, logDir, "worker", 1, v, 30*time.Second, verifyCorePath(verifyCoreCtx(), verifyCoreEnv()))
			status, reason := verifyItemFields(t, item)
			if status != tc.wantStatus || reason != tc.wantReason {
				t.Fatalf("status=%q reason=%q, want %q %q", status, reason, tc.wantStatus, tc.wantReason)
			}
			runner.mu.Lock()
			removed := runner.removed
			runner.mu.Unlock()
			if len(removed) != 1 || removed[0] != "verify-worker-1" {
				t.Fatalf("removed = %v, want [verify-worker-1]", removed)
			}
		})
	}
}

func TestVerifyCoreTextExpectation(t *testing.T) { // mutation: the text comparison reads the wrong file or ignores the streams
	resetVerifyConfigWarned(t)
	dir := t.TempDir()
	for _, tc := range []struct {
		name       string
		text       string
		wantStatus string
		wantReason string
	}{
		{"found", "hello", "verified", ""},
		{"missing", "goodbye", "failed", "output lacks goodbye"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			logDir := t.TempDir()
			runner := &fakeVerifyRunner{address: "addr-1", stdout: "hello there\n"}
			installVerifyCoreServices(t, runner)
			v := briefverify.Verify{Line: 7, Command: "echo hello", Expect: "text", Text: tc.text}
			item := runVerifyItem(dir, logDir, "worker", 1, v, 30*time.Second, verifyCorePath(verifyCoreCtx(), verifyCoreEnv()))
			status, reason := verifyItemFields(t, item)
			if status != tc.wantStatus || reason != tc.wantReason {
				t.Fatalf("status=%q reason=%q, want %q %q", status, reason, tc.wantStatus, tc.wantReason)
			}
		})
	}
}

func TestVerifyCoreStartErrorNotRun(t *testing.T) { // mutation: the start_error classification is dropped
	resetVerifyConfigWarned(t)
	dir := t.TempDir()
	logDir := t.TempDir()
	// The gate inside the child classifies a real start failure through
	// start_error: the fake scripts the result the gate writes for a missing
	// interpreter, and the item is not-run, never compared as an exit.
	runner := &fakeVerifyRunner{address: "addr-1", resultStart: "fork/exec ./no-such-prog: no such file or directory"}
	installVerifyCoreServices(t, runner)
	v := briefverify.Verify{Line: 7, Command: "./no-such-prog", Expect: "exit", ExitCode: 126}
	item := runVerifyItem(dir, logDir, "worker", 1, v, 30*time.Second, verifyCorePath(verifyCoreCtx(), verifyCoreEnv()))
	status, reason := verifyItemFields(t, item)
	want := "start failed: fork/exec ./no-such-prog: no such file or directory"
	if status != "not-run" || reason != want {
		t.Fatalf("status=%q reason=%q, want not-run %q", status, reason, want)
	}
	// A program that ran and exited 126 keeps its legitimate exit: the gate
	// separates the start failure through start_error, not the exit number.
	legitDir := t.TempDir()
	legitRunner := &fakeVerifyRunner{address: "addr-1", resultExit: 126}
	installVerifyCoreServices(t, legitRunner)
	legit := briefverify.Verify{Line: 7, Command: "awk BEGIN{exit(126)}", Expect: "exit", ExitCode: 126}
	legitItem := runVerifyItem(dir, legitDir, "worker", 1, legit, 30*time.Second, verifyCorePath(verifyCoreCtx(), verifyCoreEnv()))
	legitStatus, legitReason := verifyItemFields(t, legitItem)
	if legitStatus != "verified" || legitReason != "" {
		t.Fatalf("legitimate 126: status=%q reason=%q, want verified", legitStatus, legitReason)
	}
}

func TestVerifyCoreExpiredResult(t *testing.T) { // mutation: the context_expired classification is dropped
	resetVerifyConfigWarned(t)
	dir := t.TempDir()
	logDir := t.TempDir()
	runner := &fakeVerifyRunner{address: "addr-1", resultExpired: true}
	installVerifyCoreServices(t, runner)
	v := briefverify.Verify{Line: 7, Command: "sleep 30", Expect: "exit", ExitCode: 0}
	item := runVerifyItem(dir, logDir, "worker", 1, v, 30*time.Second, verifyCorePath(verifyCoreCtx(), verifyCoreEnv()))
	status, reason := verifyItemFields(t, item)
	if status != "not-run" || reason != "timeout" {
		t.Fatalf("status=%q reason=%q, want not-run timeout", status, reason)
	}
}

func TestVerifyCoreTimeoutClosesTheChild(t *testing.T) { // mutation: the timeout neither closes the child nor refuses the item
	resetVerifyConfigWarned(t)
	shortenVerifyCoreGrace(t)
	dir := t.TempDir()
	logDir := t.TempDir()
	// The fake never writes the result: the poll runs until the bound, and
	// the child is live — every name-based removal refuses, so the cleanup
	// retries and ends in the address-based Close.
	runner := &fakeVerifyRunner{
		address:      "addr-9",
		noResult:     true,
		removeScript: []transport.Reply[bool]{{Valid: true}},
	}
	installVerifyCoreServices(t, runner)
	v := briefverify.Verify{Line: 7, Command: "sleep 30", Expect: "exit", ExitCode: 0}
	item := runVerifyItem(dir, logDir, "worker", 1, v, 1*time.Second, verifyCorePath(verifyCoreCtx(), verifyCoreEnv()))
	status, reason := verifyItemFields(t, item)
	if status != "not-run" || reason != "timeout" {
		t.Fatalf("status=%q reason=%q, want not-run timeout", status, reason)
	}
	runner.mu.Lock()
	closed := runner.closed
	removed := len(runner.removed)
	runner.mu.Unlock()
	if len(closed) != 1 || closed[0].ID != "addr-9" {
		t.Fatalf("closed = %v, want one Close with the RunChild address addr-9", closed)
	}
	if removed < 2 {
		t.Fatalf("the name-based removal was tried %d times, want the bounded retry", removed)
	}
}

func TestVerifyCoreRunChildFailure(t *testing.T) { // mutation: a RunChild failure is verified anyway
	resetVerifyConfigWarned(t)
	dir := t.TempDir()
	logDir := t.TempDir()
	runner := &fakeVerifyRunner{runErr: &transport.Failure{Kind: transport.FailureConflict, Message: "name taken"}}
	installVerifyCoreServices(t, runner)
	v := briefverify.Verify{Line: 7, Command: "true", Expect: "exit", ExitCode: 0}
	item := runVerifyItem(dir, logDir, "worker", 1, v, 30*time.Second, verifyCorePath(verifyCoreCtx(), verifyCoreEnv()))
	status, reason := verifyItemFields(t, item)
	if status != "not-run" || reason != "child failed: name taken" {
		t.Fatalf("status=%q reason=%q, want not-run 'child failed: name taken'", status, reason)
	}
	runner.mu.Lock()
	removed := runner.removed
	runner.mu.Unlock()
	// The holder of the first name, then the second name (SOH-996).
	if len(removed) != 2 || removed[0] != "verify-worker-1" || len(runner.runs) != 2 || removed[1] != runner.runs[1].Name {
		t.Fatalf("removed = %v, want verify-worker-1 and the second name", removed)
	}
}

func TestVerifyCoreUnknownOutcome(t *testing.T) { // mutation: the unknown outcome gives up at once
	resetVerifyConfigWarned(t)
	shortenVerifyCoreGrace(t)
	dir := t.TempDir()
	v := briefverify.Verify{Line: 7, Command: "true", Expect: "exit", ExitCode: 0}
	unknown := &transport.Failure{Kind: transport.FailureRunOutcomeUnknown, Message: "outcome unknown"}
	// The result file carries the outcome even though the launch reply was
	// the unknown one: the child ran, and the wait kept polling.
	t.Run("result-file-gives-the-result", func(t *testing.T) {
		logDir := t.TempDir()
		runner := &fakeVerifyRunner{address: "", runErr: unknown, resultExit: 0}
		installVerifyCoreServices(t, runner)
		item := runVerifyItem(dir, logDir, "worker", 1, v, 30*time.Second, verifyCorePath(verifyCoreCtx(), verifyCoreEnv()))
		status, reason := verifyItemFields(t, item)
		if status != "verified" || reason != "" {
			t.Fatalf("status=%q reason=%q, want the result file verified", status, reason)
		}
		runner.mu.Lock()
		closed := len(runner.closed)
		removed := runner.removed
		runner.mu.Unlock()
		if closed != 0 {
			t.Fatalf("%d Close calls without an address, want none", closed)
		}
		if len(removed) != 1 || removed[0] != "verify-worker-1" {
			t.Fatalf("removed = %v, want [verify-worker-1]", removed)
		}
	})
	// Without the result file the outcome stays unknown after the poll: the
	// wait never gave up early, and the child ends by itself through the
	// gate's own bound — there is no address to close and no API closes a
	// live child by name.
	t.Run("no-result-file-is-child-outcome-unknown", func(t *testing.T) {
		logDir := t.TempDir()
		runner := &fakeVerifyRunner{address: "", runErr: unknown, noResult: true, removeScript: []transport.Reply[bool]{{Valid: true}}}
		installVerifyCoreServices(t, runner)
		item := runVerifyItem(dir, logDir, "worker", 1, v, 1*time.Second, verifyCorePath(verifyCoreCtx(), verifyCoreEnv()))
		status, reason := verifyItemFields(t, item)
		if status != "not-run" || reason != "child outcome unknown" {
			t.Fatalf("status=%q reason=%q, want not-run child outcome unknown", status, reason)
		}
		runner.mu.Lock()
		closed := len(runner.closed)
		removed := len(runner.removed)
		runner.mu.Unlock()
		if closed != 0 {
			t.Fatalf("%d Close calls without an address, want none", closed)
		}
		if removed < 2 {
			t.Fatalf("the name-based removal was tried %d times, want the bounded retry", removed)
		}
	})
}

func TestVerifyCoreCleanupRaceSecondReportNoNameTaken(t *testing.T) { // mutation: the single removal abandons the record
	resetVerifyConfigWarned(t)
	dir := t.TempDir()
	logDir := t.TempDir()
	// The review's order, fixed: the result file appears while the backend
	// has not yet marked the child finished — the first removal refuses, the
	// bounded retry accepts. The next report reuses the same name (same agent
	// and index) and must not meet name_taken.
	runner := &fakeVerifyRunner{
		address: "addr-1",
		removeScript: []transport.Reply[bool]{
			{Valid: true},              // the finished record is not visible yet
			{Value: true, Valid: true}, // the retry accepts and releases the name
		},
	}
	installVerifyCoreServices(t, runner)
	v := briefverify.Verify{Line: 7, Command: "true", Expect: "exit", ExitCode: 0}
	child := verifyCorePath(verifyCoreCtx(), verifyCoreEnv())
	first := runVerifyItem(dir, logDir, "worker", 1, v, 30*time.Second, child)
	firstStatus, firstReason := verifyItemFields(t, first)
	if firstStatus != "verified" || firstReason != "" {
		t.Fatalf("first: status=%q reason=%q, want verified", firstStatus, firstReason)
	}
	second := runVerifyItem(dir, logDir, "worker", 1, v, 30*time.Second, child)
	secondStatus, secondReason := verifyItemFields(t, second)
	if secondStatus != "verified" || secondReason != "" {
		t.Fatalf("second: status=%q reason=%q, want verified — the name was still held", secondStatus, secondReason)
	}
	runner.mu.Lock()
	runs := len(runner.runs)
	removed := runner.removed
	runner.mu.Unlock()
	if runs != 2 {
		t.Fatalf("%d ChildRuns recorded, want 2 (the second report launched)", runs)
	}
	for i, name := range removed {
		if name != "verify-worker-1" {
			t.Fatalf("removed[%d] = %q, want verify-worker-1", i, name)
		}
	}
	if len(removed) != 3 {
		t.Fatalf("%d removal calls, want 3 (two on the race, one accepted on the second report)", len(removed))
	}
}

func TestVerifyCoreChildName(t *testing.T) { // mutation: an oversize name is sent invalid instead of hashed
	if got := verifyChildName("worker", 2); got != "verify-worker-2" {
		t.Fatalf("verifyChildName(worker, 2) = %q, want verify-worker-2", got)
	}
	long := verifyChildName(strings.Repeat("a", 30), 1)
	if !transport.ValidTerminalName(long) {
		t.Fatalf("hashed name %q does not satisfy ValidTerminalName", long)
	}
	if !strings.HasPrefix(long, "verify-") {
		t.Fatalf("hashed name %q lacks the verify- prefix", long)
	}
	suffix := strings.TrimPrefix(long, "verify-")
	if len(suffix) != 8 {
		t.Fatalf("hashed suffix %q has %d chars, want 8", suffix, len(suffix))
	}
	if long != verifyChildName(strings.Repeat("a", 30), 1) {
		t.Fatal("the hashed name is not deterministic")
	}
}

func TestVerifyCoreGateFallback(t *testing.T) { // mutation: the gate path runs even when the Core path resolved
	resetVerifyConfigWarned(t)
	verifyPOSIXOnly(t)
	v := briefverify.Verify{Line: 7, Command: "true", Expect: "exit", ExitCode: 0}
	// No HC_TERMINAL_ID: the b1 gate path runs.
	t.Run("no-hc-terminal-id", func(t *testing.T) {
		runner := &fakeVerifyRunner{address: "addr-1"}
		installVerifyCoreServices(t, runner)
		item := runVerifyItem(t.TempDir(), t.TempDir(), "worker", 1, v, 30*time.Second, verifyCorePath(verifyCoreCtx(), platform.Env{}))
		status, reason := verifyItemFields(t, item)
		if status != "verified" || reason != "" {
			t.Fatalf("status=%q reason=%q, want the gate path verified", status, reason)
		}
		runner.mu.Lock()
		runs := len(runner.runs)
		runner.mu.Unlock()
		if runs != 0 {
			t.Fatalf("%d ChildRuns recorded, want none", runs)
		}
	})
	// HC_TERMINAL_ID but a backend without the ChildRunner capability.
	t.Run("no-child-runner", func(t *testing.T) {
		old := verifyHcServices
		verifyHcServices = func(platform.Env) transport.Services { return transport.Services{} }
		t.Cleanup(func() { verifyHcServices = old })
		item := runVerifyItem(t.TempDir(), t.TempDir(), "worker", 1, v, 30*time.Second, verifyCorePath(verifyCoreCtx(), verifyCoreEnv()))
		status, reason := verifyItemFields(t, item)
		if status != "verified" || reason != "" {
			t.Fatalf("status=%q reason=%q, want the gate path verified", status, reason)
		}
	})
}

func TestVerifyInvalidLauncherLeavesNoClaim(t *testing.T) { // mutation: the Core path resolves after the claim
	resetVerifyConfigWarned(t)
	dir := t.TempDir()
	brief := verifyBrief(dir, "Verify: true → ok")
	f := newVerifyFixture(t, metricsImplementerRoster, metricsImplementerReport, brief)
	runner := &fakeVerifyRunner{address: "addr-1"}
	installVerifyCoreServices(t, runner)
	f.env["HC_TERMINAL_ID"] = "t1"
	// An invalid SOHO_BIN ends the run while the launcher resolves: the run
	// must end before the report is claimed, so fixing the configuration and
	// settling the same report again still verifies it.
	f.env["SOHO_BIN"] = "relative-soho"
	func() {
		defer func() {
			r := recover()
			if _, ok := r.(*platform.ExitError); !ok {
				t.Fatalf("invalid SOHO_BIN: recovered %v, want *platform.ExitError", r)
			}
		}()
		checkVerify(f.sd, "worker", f.report, "implementer", jsonjs.O("agent", "worker"), f.ctx, f.env)
	}()
	if _, err := os.Stat(verifyClaimFile(f.sd, "worker", f.report)); !os.IsNotExist(err) {
		t.Fatalf("claim after the launcher failure: stat err = %v, want not exist", err)
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	f.env["SOHO_BIN"] = exe
	obj := jsonjs.O("agent", "worker")
	checkVerify(f.sd, "worker", f.report, "implementer", obj, f.ctx, f.env)
	if _, ok := obj.Get("verify"); !ok {
		t.Fatalf("after fixing SOHO_BIN the report was not verified: %v", obj)
	}
}

// E5: the result poll keeps waiting while the turn file says
// `waiting` and restarts the deadline at `running`.
func TestWaitForVerifyResultMovesDeadlineWhileWaiting(t *testing.T) {
	dir := t.TempDir()
	prefix := filepath.Join(dir, "3")
	resultPath := prefix + ".result.json"
	go func() {
		_ = queuepkg.WriteTurnFile(prefix+".turn", queuepkg.TurnWaiting, time.Now())
		time.Sleep(450 * time.Millisecond)
		_ = queuepkg.WriteTurnFile(prefix+".turn", queuepkg.TurnRunning, time.Now())
		data, _ := json.Marshal(gateResult{NativeExit: 0})
		_ = os.WriteFile(resultPath, data, 0o600)
	}()
	start := time.Now()
	res, ok := waitForVerifyResult(resultPath, 200*time.Millisecond)
	if !ok || res.NativeExit != 0 {
		t.Fatalf("ok=%v res=%+v, want the result after the turn", ok, res)
	}
	if elapsed := time.Since(start); elapsed < 400*time.Millisecond {
		t.Fatalf("elapsed %v: the poll did not wait for the turn", elapsed)
	}
}

// A gate that died while it waited leaves `waiting` behind: the poll ends a
// grace after the limit of the wait.
func TestWaitForVerifyResultEndsForADeadGate(t *testing.T) {
	oldLimit, oldGrace := verifyQueueWaitLimit, verifyCoreGrace
	verifyQueueWaitLimit, verifyCoreGrace = 300*time.Millisecond, 50*time.Millisecond
	t.Cleanup(func() { verifyQueueWaitLimit, verifyCoreGrace = oldLimit, oldGrace })
	prefix := filepath.Join(t.TempDir(), "3")
	if err := queuepkg.WriteTurnFile(prefix+".turn", queuepkg.TurnWaiting, time.Now()); err != nil {
		t.Fatal(err)
	}
	ended := make(chan bool, 1)
	go func() {
		_, ok := waitForVerifyResult(prefix+".result.json", 100*time.Millisecond)
		ended <- ok
	}()
	select {
	case ok := <-ended:
		if ok {
			t.Fatal("waitForVerifyResult returned a result that does not exist")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the poll never ended for a gate that died while it waited")
	}
}

// E5: without a turn file the deadline is the bound.
func TestWaitForVerifyResultExpiresWithoutTurnFile(t *testing.T) {
	resultPath := filepath.Join(t.TempDir(), "3.result.json")
	start := time.Now()
	if _, ok := waitForVerifyResult(resultPath, 120*time.Millisecond); ok {
		t.Fatal("waitForVerifyResult returned a result that does not exist")
	}
	if elapsed := time.Since(start); elapsed < 100*time.Millisecond {
		t.Fatalf("elapsed %v, want the bound", elapsed)
	}
}

// Each line of the holder can wait for its own turn, one after the other.
func TestHardVerifyLockDeadlineIncludesQueueWait(t *testing.T) {
	now := time.Now()
	got := hardVerifyLockDeadline(now, 3, time.Minute)
	want := now.Add(3*time.Minute + 3*verifyQueueWaitLimit)
	if !got.Equal(want) {
		t.Fatalf("deadline = %v, want %v", got, want)
	}
}
