package hcbackend

// SOH-224: the native caller check against a fake Core and process table.

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/hc"
	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/testutil/fakecli"
	"github.com/djalmajr/soho/internal/transport"
)

const soh224DeclaredRecord = `{"address":"t1","name":"orch","state":"live","pid":4242,"created_ms":100000,"status":{"state":"working","app":"codex"}}`
const soh224OtherRecord = `{"address":"t2","name":"other","state":"live","pid":5252,"created_ms":100000,"status":{"state":"working","app":"codex"}}`

func soh224Backend(t *testing.T, chain []int, chainErr error, starts map[int]int64) *backend {
	t.Helper()
	env, _ := fakeHc(t, []fakecli.Rule{
		{Argv: []string{"get", "t1", "--json"}, Stdout: soh224DeclaredRecord},
		{Argv: []string{"ls", "--json"}, Stdout: `{"terminals":[` + soh224DeclaredRecord + `,` + soh224OtherRecord + `]}`},
	})
	b := &backend{env: env, client: hc.New(env)}
	b.caller.pidFn = func() int { return 9000 }
	b.caller.ancestorsFn = func(pid int) ([]int, error) { return chain, chainErr }
	b.caller.startMSFn = func(pid int) (int64, bool) {
		start, ok := starts[pid]
		return start, ok
	}
	return b
}

// TestSoh224ApprovesDeclaredTerminal is E1: the chain reaches the declared
// terminal's PID with the same start time.
func TestSoh224ApprovesDeclaredTerminal(t *testing.T) {
	b := soh224Backend(t, []int{9000, 4242, 1}, nil, map[int]int64{4242: 100000})
	rep := b.CheckCaller(context.Background(), transport.Call{})
	if rep.Err != nil || !rep.Valid {
		t.Fatalf("rep=%+v", rep)
	}
	if rep.Value.State != "verified" || rep.Value.Pane != "t1" || rep.Value.ShellPID != 4242 {
		t.Fatalf("value=%+v, want verified t1/4242", rep.Value)
	}
}

// TestSoh224RefusesOtherTerminal is E2: the chain reaches another live
// terminal's PID instead of the declared one.
func TestSoh224RefusesOtherTerminal(t *testing.T) {
	b := soh224Backend(t, []int{9000, 5252, 1}, nil, map[int]int64{5252: 100000, 4242: 100000})
	rep := b.CheckCaller(context.Background(), transport.Call{})
	if rep.Value.State != "mismatch" || rep.Value.Pane != "t1" || rep.Value.ShownIn != "t2" ||
		rep.Value.Reason != CallerReasonOtherTerminal {
		t.Fatalf("value=%+v, want mismatch naming t1 and t2", rep.Value)
	}
}

// TestSoh224RefusesReusedPID is E3: the chain reaches the declared PID,
// but the process behind it started at a different time.
func TestSoh224RefusesReusedPID(t *testing.T) {
	b := soh224Backend(t, []int{9000, 4242, 1}, nil, map[int]int64{4242: 999999})
	rep := b.CheckCaller(context.Background(), transport.Call{})
	if rep.Value.State != "mismatch" || rep.Value.Pane != "t1" || rep.Value.ShellPID != 4242 ||
		rep.Value.Reason == CallerReasonOtherTerminal {
		t.Fatalf("value=%+v, want mismatch on the declared pid's start time", rep.Value)
	}
}

// soh224BackendWith is soh224Backend over caller-supplied rules and env
// overrides, for the correction-round variants (F2, F3).
func soh224BackendWith(t *testing.T, rules []fakecli.Rule, envExtra map[string]string, chain []int, starts map[int]int64) *backend {
	t.Helper()
	env, _ := fakeHc(t, rules)
	for key, value := range envExtra {
		env[key] = value
	}
	b := &backend{env: env, client: hc.New(env)}
	b.caller.pidFn = func() int { return 9000 }
	b.caller.ancestorsFn = func(pid int) ([]int, error) { return chain, nil }
	b.caller.startMSFn = func(pid int) (int64, bool) { start, ok := starts[pid]; return start, ok }
	return b
}

// TestSoh224NameDeclaredHealthyChainApproved is F2a: HC_TERMINAL_ID names
// the terminal ("orch", as `soho bind` records it) while the record's
// address is t1; the chain reaches t1's pid with a matching start, so the
// caller is verified under the record address, never refused as its own
// "other terminal".
func TestSoh224NameDeclaredHealthyChainApproved(t *testing.T) {
	b := soh224BackendWith(t, []fakecli.Rule{
		{Argv: []string{"get", "orch", "--json"}, Stdout: soh224DeclaredRecord},
		{Argv: []string{"ls", "--json"}, Stdout: `{"terminals":[` + soh224DeclaredRecord + `,` + soh224OtherRecord + `]}`},
	}, map[string]string{"HC_TERMINAL_ID": "orch"}, []int{9000, 4242, 1}, map[int]int64{4242: 100000, 5252: 100000})
	rep := b.CheckCaller(context.Background(), transport.Call{})
	if rep.Value.State != "verified" || rep.Value.Pane != "t1" || rep.Value.ShellPID != 4242 {
		t.Fatalf("value=%+v, want verified t1/4242 by record address", rep.Value)
	}
}

// TestSoh224BoundBackgroundJobVerifiedWithoutAncestry is F2b: a Claude
// Code background job (CLAUDE_JOB_DIR set) whose bound identity came from
// a `soho bind` record carrying pid 4242 is verified against that record;
// its daemon-spawned ancestry never reaches the bound terminal's pid, and
// that must not refuse it.
func TestSoh224BoundBackgroundJobVerifiedWithoutAncestry(t *testing.T) {
	b := soh224BackendWith(t, []fakecli.Rule{
		{Argv: []string{"get", "t1", "--json"}, Stdout: soh224DeclaredRecord},
		{Argv: []string{"ls", "--json"}, Stdout: `{"terminals":[` + soh224DeclaredRecord + `,` + soh224OtherRecord + `]}`},
	}, map[string]string{"CLAUDE_JOB_DIR": "/job"}, []int{9000, 7777, 1}, nil)
	rep := b.CheckCaller(context.Background(), transport.Call{})
	if rep.Value.State != "verified" || rep.Value.Pane != "t1" || rep.Value.ShellPID != 4242 {
		t.Fatalf("value=%+v, want verified t1/4242 from the binding record", rep.Value)
	}
}

// TestSoh224OtherTerminalFromLsForegroundShapeViaGet is F3: `hc ls`
// records carry foreground.pid and no top-level pid/created_ms (the
// repository's ls fixture shape); the other terminal's pid/created_ms
// come from one bounded `hc get` of its address, so the refusal still
// names both terminals.
func TestSoh224OtherTerminalFromLsForegroundShapeViaGet(t *testing.T) {
	lsShape := `{"terminals":[{"address":"t1","state":"live","foreground":{"pid":4242}},{"address":"t2","state":"live","foreground":{"pid":5252}}]}`
	b := soh224BackendWith(t, []fakecli.Rule{
		{Argv: []string{"get", "t1", "--json"}, Stdout: soh224DeclaredRecord},
		{Argv: []string{"ls", "--json"}, Stdout: lsShape},
		{Argv: []string{"get", "t2", "--json"}, Stdout: soh224OtherRecord},
	}, nil, []int{9000, 5252, 1}, map[int]int64{5252: 100000, 4242: 100000})
	rep := b.CheckCaller(context.Background(), transport.Call{})
	if rep.Value.State != "mismatch" || rep.Value.Pane != "t1" || rep.Value.ShownIn != "t2" || rep.Value.Reason != CallerReasonOtherTerminal {
		t.Fatalf("value=%+v, want mismatch naming t1 and t2 via the get fallback", rep.Value)
	}
}

// TestSoh224MissesDeclaredPIDReason and TestSoh224ReusedPIDReason pin the
// two generic native reasons (F1) the gate renders as HC_TERMINAL_ID text.
func TestSoh224MissesDeclaredPIDReason(t *testing.T) {
	b := soh224Backend(t, []int{9000, 1}, nil, map[int]int64{4242: 100000})
	rep := b.CheckCaller(context.Background(), transport.Call{})
	if rep.Value.State != "mismatch" || rep.Value.Reason != CallerReasonMissesDeclared {
		t.Fatalf("value=%+v, want mismatch with the misses-declared reason", rep.Value)
	}
}

func TestSoh224ReusedPIDReason(t *testing.T) {
	b := soh224Backend(t, []int{9000, 4242, 1}, nil, map[int]int64{4242: 999999})
	rep := b.CheckCaller(context.Background(), transport.Call{})
	if rep.Value.State != "mismatch" || rep.Value.Reason != CallerReasonReusedPID {
		t.Fatalf("value=%+v, want mismatch with the reused-pid reason", rep.Value)
	}
}

// TestSoh224UnreadableAncestryProceedsWithOneNotice is E4: ancestry cannot
// be read (error or cycle), so the check is unknown — commands proceed as
// before — and one notice says the check could not run.
func TestSoh224UnreadableAncestryProceedsWithOneNotice(t *testing.T) {
	for _, tc := range []struct {
		name  string
		chain []int
		err   error
	}{
		{"read error", nil, errors.New("ps failed")},
		{"cycle", []int{9000, 4242, 9000}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var stderr strings.Builder
			previous := platform.Stderr
			platform.Stderr = &stderr
			t.Cleanup(func() { platform.Stderr = previous })

			b := soh224Backend(t, tc.chain, tc.err, nil)
			for range 2 {
				rep := b.CheckCaller(context.Background(), transport.Call{})
				if rep.Err != nil || !rep.Valid || rep.Value.State != "unknown" {
					t.Fatalf("rep=%+v, want unknown with no error", rep)
				}
			}
			if got := strings.Count(stderr.String(), "could not run"); got != 1 {
				t.Fatalf("notices=%d, want exactly one; stderr=%q", got, stderr.String())
			}
		})
	}
}
