package hcbackend

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/djalmajr/soho/internal/hc"
	"github.com/djalmajr/soho/internal/testutil/fakecli"
	"github.com/djalmajr/soho/internal/transport"
)

// ExecWorker is the native transport's worker-context execution: one
// `hc exec --json --cwd <cwd> --timeout <s> -- <argv...>`, which runs the
// program in the environment the core gives a worker of this session, so the
// program answers for the worker's profile and not the caller's. hc exec prints
// one record carrying the program's own exit code and its base64 output, and it
// exits with that same code, so the record is read from the raw launch rather
// than the client's Run (which treats a non-zero exit as a failure). A missing
// core, a deadline, or a record the backend cannot read stays inconclusive for
// the caller.

func execRecord(t *testing.T, code int, stdout string, truncated bool) string {
	t.Helper()
	body, err := json.Marshal(map[string]any{
		"code":      code,
		"stdout":    base64.StdEncoding.EncodeToString([]byte(stdout)),
		"stderr":    base64.StdEncoding.EncodeToString([]byte("")),
		"truncated": truncated,
	})
	if err != nil {
		t.Fatal(err)
	}
	return string(body) + "\n"
}

func TestExecWorker(t *testing.T) {
	argv := []string{"/bin/soho", "--soho-grok-catalog-probe", "--cwd", "/worker", "--timeout-ms", "3000"}
	reply := `{"jsonrpc":"2.0","id":1,"result":{}}` + "\n"
	t.Run("the argv, cwd and timeout reach hc exec, and the record's code and output come back", func(t *testing.T) {
		env, calls := fakeHc(t, []fakecli.Rule{
			{ArgvPrefix: true, Argv: []string{"exec"}, Stdout: execRecord(t, 0, reply, false)},
		})
		svc := New(env)
		exec := svc.Runtime.(transport.WorkerExec)
		got := exec.ExecWorker(context.Background(), transport.WorkerExecRequest{
			Cwd: "/worker", Argv: argv, Timeout: 5 * time.Second,
		}, transport.Call{Timeout: 10 * time.Second})
		if got.Err != nil || !got.Valid {
			t.Fatalf("got=%#v", got)
		}
		if got.Value.Status == nil || *got.Value.Status != 0 {
			t.Fatalf("the record's exit code did not reach the caller: %#v", got.Value)
		}
		if got.Value.Stdout != reply || got.Value.Truncated {
			t.Fatalf("the record's output did not reach the caller: %#v", got.Value)
		}
		recorded := calls()
		var execArgv []string
		for _, c := range recorded {
			if len(c.Argv) > 0 && c.Argv[0] == "exec" {
				execArgv = c.Argv
			}
		}
		if execArgv == nil {
			t.Fatalf("no exec call in %#v", recorded)
		}
		joined := "\x00" + strings.Join(execArgv, "\x00") + "\x00"
		for _, want := range []string{"\x00exec\x00--json\x00--cwd\x00/worker\x00--timeout\x005\x00--\x00", "\x00" + argv[0] + "\x00" + strings.Join(argv[1:], "\x00") + "\x00"} {
			if !strings.Contains(joined, want) {
				t.Fatalf("exec argv=%q, want %q in it", execArgv, want)
			}
		}
	})
	t.Run("the program's non-zero exit is evidence, not a failure", func(t *testing.T) {
		env, _ := fakeHc(t, []fakecli.Rule{
			{ArgvPrefix: true, Argv: []string{"exec"}, Stdout: execRecord(t, 1, reply, false), Code: 1},
		})
		exec := New(env).Runtime.(transport.WorkerExec)
		got := exec.ExecWorker(context.Background(), transport.WorkerExecRequest{
			Cwd: "/worker", Argv: argv, Timeout: 5 * time.Second,
		}, transport.Call{Timeout: 10 * time.Second})
		if got.Err != nil || !got.Valid {
			t.Fatalf("a non-zero program exit must still answer the question: %#v", got)
		}
		if got.Value.Status == nil || *got.Value.Status != 1 || got.Value.Stdout != reply {
			t.Fatalf("got=%#v", got.Value)
		}
	})
	t.Run("a truncated record is reported as truncated", func(t *testing.T) {
		env, _ := fakeHc(t, []fakecli.Rule{
			{ArgvPrefix: true, Argv: []string{"exec"}, Stdout: execRecord(t, 0, reply, true)},
		})
		exec := New(env).Runtime.(transport.WorkerExec)
		got := exec.ExecWorker(context.Background(), transport.WorkerExecRequest{
			Cwd: "/worker", Argv: argv, Timeout: 5 * time.Second,
		}, transport.Call{Timeout: 10 * time.Second})
		if got.Err != nil || !got.Value.Truncated || got.Value.Status == nil || *got.Value.Status != 0 {
			t.Fatalf("got=%#v", got)
		}
	})
	for _, tc := range []struct {
		name  string
		rules []fakecli.Rule
		kind  transport.FailureKind
		want  string
	}{
		{
			name:  "a body that is not an exec record",
			rules: []fakecli.Rule{{ArgvPrefix: true, Argv: []string{"exec"}, Stdout: "not json\n"}},
			kind:  transport.FailureProtocol, want: "no usable exec record",
		},
		{
			name:  "output that is not base64",
			rules: []fakecli.Rule{{ArgvPrefix: true, Argv: []string{"exec"}, Stdout: `{"code":0,"stdout":"!!!not base64!!!","stderr":""}` + "\n"}},
			kind:  transport.FailureProtocol, want: "no usable exec record",
		},
		{
			// The exit code is the whole point of the record; a record without
			// one cannot distinguish a successful query from a failed one.
			name:  "a record that names no exit code",
			rules: []fakecli.Rule{{ArgvPrefix: true, Argv: []string{"exec"}, Stdout: `{"stdout":"", "stderr":""}` + "\n"}},
			kind:  transport.FailureProtocol, want: "no exit code",
		},
		{
			name:  "no program to run",
			rules: []fakecli.Rule{{ArgvPrefix: true, Argv: []string{"exec"}}},
			kind:  transport.FailureCommand, want: "names no program",
		},
	} {
		t.Run("inconclusive: "+tc.name, func(t *testing.T) {
			env, _ := fakeHc(t, tc.rules)
			exec := New(env).Runtime.(transport.WorkerExec)
			req := transport.WorkerExecRequest{Cwd: "/worker", Argv: argv, Timeout: 5 * time.Second}
			if tc.name == "no program to run" {
				req.Argv = nil
			}
			got := exec.ExecWorker(context.Background(), req, transport.Call{Timeout: 10 * time.Second})
			if got.Err == nil || got.Err.Kind != tc.kind || !strings.Contains(got.Err.Message, tc.want) {
				t.Fatalf("got=%#v, want a %s failure naming %q", got, tc.kind, tc.want)
			}
			if got.Value.Status != nil {
				t.Fatalf("an unreadable record reported an exit code: %#v", got.Value)
			}
		})
	}
	t.Run("a missing core reports the worker context as unreachable", func(t *testing.T) {
		env, _ := fakeHcNoCaller(t, nil)
		env["PATH"] = t.TempDir()
		exec := NewWithClient(env, hc.New(env)).Runtime.(transport.WorkerExec)
		got := exec.ExecWorker(context.Background(), transport.WorkerExecRequest{
			Cwd: "/worker", Argv: argv, Timeout: 5 * time.Second,
		}, transport.Call{Timeout: 10 * time.Second})
		if got.Err == nil || got.Err.Kind != transport.FailureUnavailable {
			t.Fatalf("got=%#v", got)
		}
	})
	t.Run("the timeout the call needs is what hc is told, rounded up and capped", func(t *testing.T) {
		for _, tc := range []struct {
			name    string
			timeout time.Duration
			want    string
		}{
			{"a whole number of seconds", 5 * time.Second, "--timeout\x005"},
			{"a partial second rounds up", 4500*time.Millisecond + 1, "--timeout\x005"},
			{"the cap holds", 900 * time.Second, "--timeout\x00600"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				env, calls := fakeHc(t, []fakecli.Rule{{ArgvPrefix: true, Argv: []string{"exec"}, Stdout: execRecord(t, 0, reply, false)}})
				exec := New(env).Runtime.(transport.WorkerExec)
				got := exec.ExecWorker(context.Background(), transport.WorkerExecRequest{
					Cwd: "/worker", Argv: argv, Timeout: tc.timeout,
				}, transport.Call{})
				if got.Err != nil {
					t.Fatalf("got=%#v", got)
				}
				found := false
				for _, c := range calls() {
					for i := range c.Argv {
						if i+1 < len(c.Argv) && c.Argv[i] == "--timeout" && strings.Contains(tc.want, c.Argv[i]) && c.Argv[i+1] == strings.SplitN(tc.want, "\x00", 2)[1] {
							found = true
						}
					}
				}
				if !found {
					t.Fatalf("no exec call carried %q: %#v", tc.want, calls())
				}
			})
		}
	})
	t.Run("a deadline that ends the program is inconclusive", func(t *testing.T) {
		// The core reports the overrun in its own record; the backend must not
		// read a timed-out run as a successful query.
		env, _ := fakeHc(t, []fakecli.Rule{{ArgvPrefix: true, Argv: []string{"exec"}, Stdout: `{"code":0,"stdout":"","stderr":"","timed_out":true}` + "\n"}})
		exec := New(env).Runtime.(transport.WorkerExec)
		got := exec.ExecWorker(context.Background(), transport.WorkerExecRequest{
			Cwd: "/worker", Argv: argv, Timeout: 200 * time.Millisecond,
		}, transport.Call{})
		if got.Err == nil {
			t.Fatalf("a timed-out exec answered the question: %#v", got)
		}
		if !got.Value.TimedOut && !got.Process.TimedOut {
			t.Fatalf("the timeout was not named: %#v", got)
		}
	})
}
