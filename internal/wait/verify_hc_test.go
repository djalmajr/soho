package wait

// SOH-587 stage b2: the Core verify path tests. The fake ChildRunner records
// the ChildRun it receives and writes the exit file the real child's script
// would write; the fake Runtime records the Close targets. The host-bash
// test runs the generated script for real, without hc.

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/djalmajr/soho/internal/briefverify"
	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/jsonjs"
	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/transport"
)

// fakeVerifyRunner is the fake ChildRunner of the Core verify tests: it
// records every ChildRun it receives and writes the exit file (and, when
// asked, the log) at the paths the test provides — the names the real
// child's script would use for item n. The record model of F2/P3: `held`
// marks the name as held by a record — RunChild refuses a held name with
// FailureConflict, and an accepted RemoveFinishedChild releases it.
// `removeScript` scripts the RemoveFinishedChild replies in call order; the
// last entry repeats once the script runs out, and the empty script accepts
// on the first call.
type fakeVerifyRunner struct {
	mu           sync.Mutex
	runs         []transport.ChildRun
	removed      []string
	closed       []transport.Target
	address      string
	runErr       *transport.Failure
	exitFile     string
	exitLine     string
	noExit       bool
	logFile      string
	logText      string
	held         bool
	removeScript []transport.Reply[bool]
}

func (f *fakeVerifyRunner) RunChild(ctx context.Context, run transport.ChildRun, call transport.Call) transport.Reply[string] {
	f.mu.Lock()
	f.runs = append(f.runs, run)
	f.mu.Unlock()
	// The child may run and write its files even when the reply to the
	// caller is the unknown outcome (F2): the files come first.
	if !f.noExit {
		if f.exitFile != "" {
			_ = os.WriteFile(f.exitFile, []byte(f.exitLine+"\n"), 0o600)
		}
		if f.logFile != "" {
			_ = os.WriteFile(f.logFile, []byte(f.logText), 0o600)
		}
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

func TestVerifyCoreChildRunShape(t *testing.T) { // mutation: the ChildRun loses the bash script, the flags or the cwd
	resetVerifyConfigWarned(t)
	dir := t.TempDir()
	logDir := t.TempDir()
	logPath := filepath.Join(logDir, "2.log")
	exitPath := filepath.Join(logDir, "2.exit")
	runner := &fakeVerifyRunner{address: "addr-1", exitFile: exitPath, exitLine: "soho-verify-exit=0"}
	installVerifyCoreServices(t, runner)
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("no bash on this host")
	}
	v := briefverify.Verify{Line: 7, Command: "echo it's", Expect: "exit", ExitCode: 0}
	item := runVerifyItem(dir, logDir, "worker", 2, v, 30*time.Second, verifyCorePath(verifyCoreCtx(), verifyCoreEnv()))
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
	if run.Program != bash {
		t.Fatalf("Program = %q, want %q", run.Program, bash)
	}
	// The exact script of decision 3, with the field's inner quote escaped:
	// the hand-written expectation, not a call into the builder.
	wantScript := "( 'echo' 'it'\\''s' ) 2>&1 | tee '" + logPath + "'; echo \"soho-verify-exit=$?\" > '" + exitPath + "'"
	wantArgs := []string{"-o", "pipefail", "-c", wantScript}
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

func TestVerifyCoreExitExpectations(t *testing.T) { // mutation: the exit comparison is dropped
	resetVerifyConfigWarned(t)
	dir := t.TempDir()
	v := briefverify.Verify{Line: 7, Command: "true", Expect: "exit", ExitCode: 0}
	for _, tc := range []struct {
		name       string
		exitLine   string
		wantStatus string
		wantReason string
	}{
		{"exit-0", "soho-verify-exit=0", "verified", ""},
		{"exit-1", "soho-verify-exit=1", "failed", "exit 1, expected 0"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			logDir := t.TempDir()
			runner := &fakeVerifyRunner{address: "addr-1", exitFile: filepath.Join(logDir, "1.exit"), exitLine: tc.exitLine}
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

func TestVerifyCoreTextExpectation(t *testing.T) { // mutation: the text comparison reads the wrong file or ignores the log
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
			logPath := filepath.Join(logDir, "1.log")
			runner := &fakeVerifyRunner{
				address:  "addr-1",
				exitFile: filepath.Join(logDir, "1.exit"),
				exitLine: "soho-verify-exit=0",
				logFile:  logPath,
				logText:  "hello there\n",
			}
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

func TestVerifyCoreTimeoutClosesTheChild(t *testing.T) { // mutation: the timeout neither closes the child nor refuses the item
	resetVerifyConfigWarned(t)
	dir := t.TempDir()
	logDir := t.TempDir()
	// The fake never writes the exit file: the poll runs until the bound, and
	// the child is live — every name-based removal refuses, so the cleanup
	// retries and ends in the address-based Close.
	runner := &fakeVerifyRunner{
		address:      "addr-9",
		noExit:       true,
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
	if len(removed) != 1 || removed[0] != "verify-worker-1" {
		t.Fatalf("removed = %v, want [verify-worker-1]", removed)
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
		runner := &fakeVerifyRunner{address: "addr-1", exitFile: "/never/written"}
		installVerifyCoreServices(t, runner)
		dir := t.TempDir()
		logDir := t.TempDir()
		item := runVerifyItem(dir, logDir, "worker", 1, v, 30*time.Second, verifyCorePath(verifyCoreCtx(), platform.Env{}))
		status, reason := verifyItemFields(t, item)
		if status != "verified" || reason != "" {
			t.Fatalf("status=%q reason=%q, want the gate path verified", status, reason)
		}
		runner.mu.Lock()
		runs := runner.runs
		runner.mu.Unlock()
		if len(runs) != 0 {
			t.Fatalf("%d ChildRuns recorded, want none", len(runs))
		}
	})
	// HC_TERMINAL_ID but a backend without the ChildRunner capability.
	t.Run("no-child-runner", func(t *testing.T) {
		old := verifyHcServices
		verifyHcServices = func(platform.Env) transport.Services { return transport.Services{} }
		t.Cleanup(func() { verifyHcServices = old })
		dir := t.TempDir()
		logDir := t.TempDir()
		item := runVerifyItem(dir, logDir, "worker", 1, v, 30*time.Second, verifyCorePath(verifyCoreCtx(), verifyCoreEnv()))
		status, reason := verifyItemFields(t, item)
		if status != "verified" || reason != "" {
			t.Fatalf("status=%q reason=%q, want the gate path verified", status, reason)
		}
	})
	// HC_TERMINAL_ID and a ChildRunner, but no bash on the host (decision 2).
	t.Run("no-bash", func(t *testing.T) {
		runner := &fakeVerifyRunner{address: "addr-1", exitFile: "/never/written"}
		installVerifyCoreServices(t, runner)
		old := verifyBashLookup
		verifyBashLookup = func(string) (string, error) { return "", exec.ErrNotFound }
		t.Cleanup(func() { verifyBashLookup = old })
		dir := t.TempDir()
		logDir := t.TempDir()
		item := runVerifyItem(dir, logDir, "worker", 1, v, 30*time.Second, verifyCorePath(verifyCoreCtx(), verifyCoreEnv()))
		status, reason := verifyItemFields(t, item)
		if status != "verified" || reason != "" {
			t.Fatalf("status=%q reason=%q, want the gate path verified", status, reason)
		}
		runner.mu.Lock()
		runs := runner.runs
		runner.mu.Unlock()
		if len(runs) != 0 {
			t.Fatalf("%d ChildRuns recorded, want none", len(runs))
		}
	})
}

func TestVerifyCoreScriptRunsOnHostBash(t *testing.T) { // mutation: the script's quoting or the exit line breaks
	verifyPOSIXOnly(t)
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("no bash on this host")
	}
	for _, tc := range []struct {
		name    string
		command string
		exit    int
		logHas  string
	}{
		// The quote case of the brief: a field holding an inner single quote
		// survives the script's quoting and reaches the program verbatim.
		{"quote", "echo it's", 0, "it's"},
		{"failure", "false", 1, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			logPath := filepath.Join(dir, "1.log")
			exitPath := filepath.Join(dir, "1.exit")
			script := verifyCoreScript(tc.command, logPath, exitPath)
			cmd := exec.Command(bash, "-o", "pipefail", "-c", script)
			cmd.Dir = dir
			out, err := cmd.CombinedOutput()
			if err != nil {
				t.Fatalf("bash run: %v output=%q", err, out)
			}
			exit, ok := readVerifyExit(exitPath)
			if !ok {
				data, _ := os.ReadFile(exitPath)
				t.Fatalf("exit file lacks the line: %q", data)
			}
			if exit != tc.exit {
				t.Fatalf("exit = %d, want %d", exit, tc.exit)
			}
			data, err := os.ReadFile(logPath)
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(string(data), tc.logHas) {
				t.Fatalf("log %q lacks %q", data, tc.logHas)
			}
		})
	}
}

func TestVerifyCoreMissingProgramNotRun(t *testing.T) { // mutation: the child launches without resolving the program
	resetVerifyConfigWarned(t)
	verifyPOSIXOnly(t)
	dir := t.TempDir()
	missing := "soho-nonexistent-s587b1-f1-test"
	v := briefverify.Verify{Line: 7, Command: missing, Expect: "exit", ExitCode: 127}
	// Core path: the program does not resolve, so no child is launched.
	logDir := t.TempDir()
	runner := &fakeVerifyRunner{address: "addr-1", exitFile: filepath.Join(logDir, "1.exit"), exitLine: "soho-verify-exit=127"}
	installVerifyCoreServices(t, runner)
	coreItem := runVerifyItem(dir, logDir, "worker", 1, v, 30*time.Second, verifyCorePath(verifyCoreCtx(), verifyCoreEnv()))
	coreStatus, coreReason := verifyItemFields(t, coreItem)
	if coreStatus != "not-run" || !strings.HasPrefix(coreReason, "start failed: ") {
		t.Fatalf("status=%q reason=%q, want not-run with a start failed reason", coreStatus, coreReason)
	}
	runner.mu.Lock()
	runs := len(runner.runs)
	runner.mu.Unlock()
	if runs != 0 {
		t.Fatalf("%d ChildRuns recorded, want none", runs)
	}
	// Gate path: the same refusal text, because the gate fails to start the
	// same program the same way.
	gateItem := runVerifyItem(t.TempDir(), t.TempDir(), "worker", 1, v, 30*time.Second, nil)
	gateStatus, gateReason := verifyItemFields(t, gateItem)
	if gateStatus != "not-run" {
		t.Fatalf("gate status=%q reason=%q, want not-run", gateStatus, gateReason)
	}
	if coreReason != gateReason {
		t.Fatalf("the two paths disagree: core=%q gate=%q", coreReason, gateReason)
	}
	// A separator name resolves relative to the item's directory: the same
	// agreement holds for the gate's fork/exec text.
	sep := briefverify.Verify{Line: 7, Command: "./no-such-prog-s587b1-f1", Expect: "exit", ExitCode: 127}
	sepCore := runVerifyItem(dir, t.TempDir(), "worker", 1, sep, 30*time.Second, verifyCorePath(verifyCoreCtx(), verifyCoreEnv()))
	sepCoreStatus, sepCoreReason := verifyItemFields(t, sepCore)
	sepGate := runVerifyItem(dir, t.TempDir(), "worker", 1, sep, 30*time.Second, nil)
	sepGateStatus, sepGateReason := verifyItemFields(t, sepGate)
	if sepCoreStatus != "not-run" || sepGateStatus != "not-run" || sepCoreReason != sepGateReason {
		t.Fatalf("separator name: core=%q/%q gate=%q/%q, want both not-run with the same text", sepCoreStatus, sepCoreReason, sepGateStatus, sepGateReason)
	}
	// A program that exists and exits 127 keeps its legitimate exit: the
	// resolution does not refuse it, on either path.
	awk := briefverify.Verify{Line: 7, Command: "awk BEGIN{exit(127)}", Expect: "exit", ExitCode: 127}
	awkRunner := &fakeVerifyRunner{address: "addr-1", exitFile: filepath.Join(logDir, "2.exit"), exitLine: "soho-verify-exit=127"}
	installVerifyCoreServices(t, awkRunner)
	awkCore := runVerifyItem(dir, logDir, "worker", 2, awk, 30*time.Second, verifyCorePath(verifyCoreCtx(), verifyCoreEnv()))
	awkCoreStatus, awkCoreReason := verifyItemFields(t, awkCore)
	if awkCoreStatus != "verified" || awkCoreReason != "" {
		t.Fatalf("core awk: status=%q reason=%q, want verified (the legitimate exit 127)", awkCoreStatus, awkCoreReason)
	}
	awkGate := runVerifyItem(dir, t.TempDir(), "worker", 1, awk, 30*time.Second, nil)
	awkGateStatus, awkGateReason := verifyItemFields(t, awkGate)
	if awkGateStatus != "verified" || awkGateReason != "" {
		t.Fatalf("gate awk: status=%q reason=%q, want verified (the legitimate exit 127)", awkGateStatus, awkGateReason)
	}
}

func TestVerifyCoreUnknownOutcome(t *testing.T) { // mutation: the unknown outcome gives up at once
	resetVerifyConfigWarned(t)
	dir := t.TempDir()
	v := briefverify.Verify{Line: 7, Command: "true", Expect: "exit", ExitCode: 0}
	unknown := &transport.Failure{Kind: transport.FailureRunOutcomeUnknown, Message: "outcome unknown"}
	// The exit file carries the result even though the launch reply was the
	// unknown outcome: the child ran, and the wait kept polling.
	t.Run("exit-file-gives-the-result", func(t *testing.T) {
		logDir := t.TempDir()
		runner := &fakeVerifyRunner{address: "", runErr: unknown, exitFile: filepath.Join(logDir, "1.exit"), exitLine: "soho-verify-exit=0"}
		installVerifyCoreServices(t, runner)
		item := runVerifyItem(dir, logDir, "worker", 1, v, 30*time.Second, verifyCorePath(verifyCoreCtx(), verifyCoreEnv()))
		status, reason := verifyItemFields(t, item)
		if status != "verified" || reason != "" {
			t.Fatalf("status=%q reason=%q, want the exit file's result verified", status, reason)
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
	// Without the exit file the outcome stays unknown after the poll: the
	// wait never gave up early, and there is no address to close.
	t.Run("no-exit-file-is-child-outcome-unknown", func(t *testing.T) {
		logDir := t.TempDir()
		runner := &fakeVerifyRunner{address: "", runErr: unknown, noExit: true, removeScript: []transport.Reply[bool]{{Valid: true}}}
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
	// The review's order, fixed: the exit file appears while the backend has
	// not yet marked the child finished — the first removal refuses, the
	// bounded retry accepts. The next report reuses the same name (same agent
	// and index) and must not meet name_taken.
	runner := &fakeVerifyRunner{
		address:  "addr-1",
		exitFile: filepath.Join(logDir, "1.exit"),
		exitLine: "soho-verify-exit=0",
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
