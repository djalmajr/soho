package herdr

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/testutil/fakecli"
	"github.com/djalmajr/soho/internal/transport"
)

// ExecWorker is the legacy transport's worker-context execution: one
// `pane run <pane> <argv...> --receipt <path>` written into the pane's own
// shell (so the program resolves the worker's environment and answers for the
// worker's profile), then the receipt the program publishes, read within the
// call's timeout, as the only channel that carries the program's outcome out of
// a pane. A refusal happens before anything is dispatched, and a run whose
// receipt never arrives is a failure the caller keeps as "this context cannot
// be confirmed".

// workerExecReceiptFile publishes a receipt the shape the catalog helper
// publishes: the program's exit code and its captured output.
func workerExecReceiptFile(t *testing.T, exit int, stdout string) string {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "grok-catalog-1.json")
	body, err := json.Marshal(map[string]any{"exit": exit, "stdout": stdout, "truncated": false})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, body, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestBackendExecWorker(t *testing.T) {
	argv := []string{"/bin/soho", "--soho-grok-catalog-probe", "--cwd", "/worker"}
	t.Run("the program and its receipt path are typed into the pane's shell", func(t *testing.T) {
		body := `{"result":{"pane":"w1:p2"}}`
		receipt := workerExecReceiptFile(t, 0, `{"jsonrpc":"2.0","id":1,"result":{}}`+"\n")
		want := append([]string{"pane", "run", "w1:p2"}, append(append([]string{}, argv...), "--receipt", receipt)...)
		env := newFake(t, "herdr", []fakecli.Rule{{Argv: want, Stdout: body}})
		readyProbe(t, env)
		svc := New(env)
		exec := svc.Runtime.(transport.WorkerExec)
		got := exec.ExecWorker(context.Background(), transport.WorkerExecRequest{
			PaneID: "w1:p2", Cwd: "/worker", Argv: argv, Receipt: receipt,
			Timeout: fakeTimeout(5 * time.Second),
		}, transport.Call{Timeout: fakeTimeout(5 * time.Second)})
		if got.Err != nil || !got.Valid {
			t.Fatalf("got=%#v", got)
		}
		if string(got.Value.Receipt) == "" {
			t.Fatalf("the receipt the program published did not reach the caller: %#v", got)
		}
		if got.Value.Status != nil {
			t.Fatalf("a pane run reports no exit status of its own, got %v", *got.Value.Status)
		}
		wantArgv(t, backendCalls(t, env), [][]string{want})
	})
	for _, tc := range []struct {
		name      string
		req       transport.WorkerExecRequest
		wantError string
	}{
		{
			name:      "an unsafe pane id",
			req:       transport.WorkerExecRequest{PaneID: "p1; rm -rf /", Argv: argv, Receipt: "/tmp/r.json"},
			wantError: "pane run refused an unsafe pane id",
		},
		{
			name:      "an unsafe argument",
			req:       transport.WorkerExecRequest{PaneID: "w1:p2", Argv: append(append([]string{}, argv...), "--cwd $(whoami)"), Receipt: "/tmp/r.json"},
			wantError: "pane run refused an unsafe argument",
		},
		{
			name:      "a program with no argv",
			req:       transport.WorkerExecRequest{PaneID: "w1:p2", Receipt: "/tmp/r.json"},
			wantError: "worker exec needs a program and a receipt path",
		},
		{
			name:      "a request with no receipt path",
			req:       transport.WorkerExecRequest{PaneID: "w1:p2", Argv: argv},
			wantError: "worker exec needs a program and a receipt path",
		},
	} {
		t.Run("refused before dispatch: "+tc.name, func(t *testing.T) {
			env := newFake(t, "herdr", nil)
			readyProbe(t, env)
			svc := New(env)
			exec := svc.Runtime.(transport.WorkerExec)
			got := exec.ExecWorker(context.Background(), tc.req, transport.Call{Timeout: fakeTimeout(time.Second)})
			if got.Err == nil || got.Err.Message != tc.wantError {
				t.Fatalf("got=%#v, want the refusal %q", got, tc.wantError)
			}
			// Nothing reached the pane: no command was written.
			if calls := backendCalls(t, env); len(calls) != 0 {
				t.Fatalf("a refused request still dispatched: %#v", calls)
			}
		})
	}
	t.Run("a pane run that fails is reported with its process result", func(t *testing.T) {
		env := newFake(t, "herdr", []fakecli.Rule{
			{ArgvPrefix: true, Argv: []string{"pane", "run"}, Code: 1, Stderr: `{"error":{"code":"pane_not_found"}}`},
		})
		readyProbe(t, env)
		svc := New(env)
		exec := svc.Runtime.(transport.WorkerExec)
		got := exec.ExecWorker(context.Background(), transport.WorkerExecRequest{
			PaneID: "w1:p2", Argv: argv, Receipt: "/tmp/nope.json", Timeout: fakeTimeout(5 * time.Second),
		}, transport.Call{Timeout: fakeTimeout(5 * time.Second)})
		if got.Err == nil || got.Err.Kind != transport.FailureCommand || !strings.Contains(got.Err.Message, "pane run failed") {
			t.Fatalf("got=%#v", got)
		}
		if got.Process.Status == nil || *got.Process.Status != 1 {
			t.Fatalf("the pane run's exit status did not reach the caller: %#v", got.Process)
		}
	})
	t.Run("a receipt that never arrives is inconclusive", func(t *testing.T) {
		env := newFake(t, "herdr", []fakecli.Rule{{ArgvPrefix: true, Argv: []string{"pane", "run"}}})
		readyProbe(t, env)
		svc := New(env)
		exec := svc.Runtime.(transport.WorkerExec)
		started := time.Now()
		got := exec.ExecWorker(context.Background(), transport.WorkerExecRequest{
			PaneID: "w1:p2", Argv: argv, Receipt: filepath.Join(t.TempDir(), "missing.json"),
			Timeout: fakeTimeout(200 * time.Millisecond),
		}, transport.Call{Timeout: fakeTimeout(200 * time.Millisecond)})
		if got.Err == nil || !strings.Contains(got.Err.Message, "published no receipt") {
			t.Fatalf("got=%#v", got)
		}
		if !got.Value.TimedOut || !errors.Is(got.Err.Cause, context.DeadlineExceeded) || !errors.Is(got.Err.Cause, os.ErrNotExist) {
			t.Fatalf("missing receipt: timedOut=%v cause=%v", got.Value.TimedOut, got.Err.Cause)
		}
		if elapsed := time.Since(started); elapsed < 100*time.Millisecond {
			t.Fatalf("the receipt window was not waited out: %s", elapsed)
		}
	})
	t.Run("a missing herdr binary reports the lookup failure", func(t *testing.T) {
		env := platform.Env{"PATH": t.TempDir(), "TMPDIR": t.TempDir()}
		svc := New(env)
		exec := svc.Runtime.(transport.WorkerExec)
		got := exec.ExecWorker(context.Background(), transport.WorkerExecRequest{
			PaneID: "w1:p2", Argv: argv, Receipt: "/tmp/nope.json", Timeout: fakeTimeout(time.Second),
		}, transport.Call{Timeout: fakeTimeout(time.Second)})
		if got.Err == nil || !got.Process.NotFound {
			t.Fatalf("got=%#v", got)
		}
	})
}
