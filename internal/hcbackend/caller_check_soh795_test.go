package hcbackend

// SOH-795: a Core restart restores a keep=true terminal with its old
// created_ms while its process is born now, so the caller check's start
// window misses by construction. The check accepts the terminal only when
// the terminal's process is a direct child of the running Core named by
// `hc server status --json` and started at or after that Core; every
// failure of that proof keeps today's CallerReasonReusedPID mismatch.

import (
	"context"
	"testing"

	"github.com/djalmajr/soho/internal/hc"
	"github.com/djalmajr/soho/internal/testutil/fakecli"
	"github.com/djalmajr/soho/internal/transport"
)

// The declared terminal is restored with its old created_ms (100000,
// before the Core starts): its process (pid 4242) started at 200000, the
// running Core (pid 7777) at 150000, so the window [95000, 160000] misses
// the start but the restored proof holds.
const soh795DeclaredRecord = `{"address":"t1","name":"orch","state":"live","pid":4242,"created_ms":100000,"status":{"state":"working","app":"codex"}}`

var soh795StatusArgv = []string{"server", "status", "--json"}

// soh795Backend is the SOH-224 fake backend over a restored terminal, with
// the server status rule(s) the case under test supplies. It also returns
// the recorded-calls reader.
func soh795Backend(t *testing.T, chain []int, starts map[int]int64, statusRules ...fakecli.Rule) (*backend, func() []fakecli.Call) {
	t.Helper()
	rules := []fakecli.Rule{
		{Argv: []string{"get", "t1", "--json"}, Stdout: soh795DeclaredRecord},
		{Argv: []string{"ls", "--json"}, Stdout: `{"terminals":[` + soh795DeclaredRecord + `]}`},
	}
	rules = append(rules, statusRules...)
	env, calls := fakeHc(t, rules)
	b := &backend{env: env, client: hc.New(env)}
	b.caller.pidFn = func() int { return 9000 }
	b.caller.ancestorsFn = func(pid int) ([]int, error) { return chain, nil }
	b.caller.startMSFn = func(pid int) (int64, bool) { start, ok := starts[pid]; return start, ok }
	return b, calls
}

// soh795RestoredStarts is the healthy restored-terminal process table:
// the terminal process (4242) started at 200000, the running Core (7777)
// at 150000.
var soh795RestoredStarts = map[int]int64{4242: 200000, 7777: 150000}

// TestSoh795RestoredTerminalVerified is E1: the record's created_ms
// predates the Core start, the terminal pid's parent is the current holder
// pid and the terminal started after the Core, so the caller is verified
// with the restored reason.
func TestSoh795RestoredTerminalVerified(t *testing.T) {
	t.Run("top-level holder", func(t *testing.T) {
		b, _ := soh795Backend(t, []int{9000, 4242, 7777, 1}, soh795RestoredStarts,
			fakecli.Rule{Argv: soh795StatusArgv, Stdout: `{"holder":{"pid":7777,"current":true},"holders":[{"pid":7777,"current":true}]}`})
		rep := b.CheckCaller(context.Background(), transport.Call{})
		if rep.Err != nil || !rep.Valid {
			t.Fatalf("rep=%+v", rep)
		}
		if rep.Value.State != "verified" || rep.Value.Pane != "t1" || rep.Value.ShellPID != 4242 {
			t.Fatalf("value=%+v, want verified t1/4242", rep.Value)
		}
		if want := "restored terminal: its process is a child of the running Core and started after it"; rep.Value.Reason != want {
			t.Fatalf("reason=%q, want %q", rep.Value.Reason, want)
		}
	})
	t.Run("holders array", func(t *testing.T) {
		b, _ := soh795Backend(t, []int{9000, 4242, 7777, 1}, soh795RestoredStarts,
			fakecli.Rule{Argv: soh795StatusArgv, Stdout: `{"holders":[{"pid":8888,"current":false},{"pid":7777,"current":true}]}`})
		rep := b.CheckCaller(context.Background(), transport.Call{})
		if rep.Value.State != "verified" || rep.Value.Reason != CallerReasonRestoredTerminal {
			t.Fatalf("value=%+v, want verified with the restored reason via the holders array", rep.Value)
		}
	})
}

// TestSoh795RefusesWhenServerStatusUnreadable is E2 condition 1 failing
// alone: `hc server status --json` exits non-zero, so the proof fails and
// the reused-pid mismatch stands.
func TestSoh795RefusesWhenServerStatusUnreadable(t *testing.T) {
	b, _ := soh795Backend(t, []int{9000, 4242, 7777, 1}, soh795RestoredStarts,
		fakecli.Rule{Argv: soh795StatusArgv, Code: 1, Stderr: "core exploded"})
	rep := b.CheckCaller(context.Background(), transport.Call{})
	if rep.Value.State != "mismatch" || rep.Value.Reason != CallerReasonReusedPID {
		t.Fatalf("value=%+v, want the reused-pid mismatch", rep.Value)
	}
}

// TestSoh795RefusesWhenNoCurrentHolder is E2 condition 1 failing alone in
// its shapes: the status answers without a holder marked current: true
// with a positive pid.
func TestSoh795RefusesWhenNoCurrentHolder(t *testing.T) {
	for _, tc := range []struct {
		name   string
		stdout string
	}{
		{"empty status", `{}`},
		{"holder not current", `{"holder":{"pid":7777,"current":false}}`},
		{"holder without pid", `{"holder":{"current":true}}`},
		{"holder pid zero", `{"holder":{"pid":0,"current":true}}`},
		{"malformed JSON", `not json`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b, _ := soh795Backend(t, []int{9000, 4242, 7777, 1}, soh795RestoredStarts,
				fakecli.Rule{Argv: soh795StatusArgv, Stdout: tc.stdout})
			rep := b.CheckCaller(context.Background(), transport.Call{})
			if rep.Value.State != "mismatch" || rep.Value.Reason != CallerReasonReusedPID {
				t.Fatalf("value=%+v, want the reused-pid mismatch", rep.Value)
			}
		})
	}
}

// TestSoh795RefusesWhenParentIsNotTheCore is E2 condition 2 failing alone:
// the element right after the terminal pid in the chain is not the current
// holder pid.
func TestSoh795RefusesWhenParentIsNotTheCore(t *testing.T) {
	for _, tc := range []struct {
		name  string
		chain []int
	}{
		{"parent is another pid", []int{9000, 4242, 8888, 7777, 1}},
		{"core pid in chain but not the parent", []int{9000, 7777, 4242, 1}},
		{"terminal pid is the last chain element", []int{9000, 4242}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b, _ := soh795Backend(t, tc.chain, soh795RestoredStarts,
				fakecli.Rule{Argv: soh795StatusArgv, Stdout: `{"holder":{"pid":7777,"current":true}}`})
			rep := b.CheckCaller(context.Background(), transport.Call{})
			if rep.Value.State != "mismatch" || rep.Value.Reason != CallerReasonReusedPID {
				t.Fatalf("value=%+v, want the reused-pid mismatch", rep.Value)
			}
		})
	}
}

// TestSoh795RefusesWhenTerminalOlderThanCore is E2 condition 3 failing
// alone: the terminal process started before the running Core, so it is
// not the Core's restored child.
func TestSoh795RefusesWhenTerminalOlderThanCore(t *testing.T) {
	starts := map[int]int64{4242: 200000, 7777: 300000}
	b, _ := soh795Backend(t, []int{9000, 4242, 7777, 1}, starts,
		fakecli.Rule{Argv: soh795StatusArgv, Stdout: `{"holder":{"pid":7777,"current":true}}`})
	rep := b.CheckCaller(context.Background(), transport.Call{})
	if rep.Value.State != "mismatch" || rep.Value.Reason != CallerReasonReusedPID {
		t.Fatalf("value=%+v, want the reused-pid mismatch", rep.Value)
	}
}

// TestSoh795RefusesWhenCoreStartUnreadable is E2 condition 3 failing on
// its read: the Core process start time cannot be read, so the ordering
// cannot be proved.
func TestSoh795RefusesWhenCoreStartUnreadable(t *testing.T) {
	starts := map[int]int64{4242: 200000} // no start for 7777
	b, _ := soh795Backend(t, []int{9000, 4242, 7777, 1}, starts,
		fakecli.Rule{Argv: soh795StatusArgv, Stdout: `{"holder":{"pid":7777,"current":true}}`})
	rep := b.CheckCaller(context.Background(), transport.Call{})
	if rep.Value.State != "mismatch" || rep.Value.Reason != CallerReasonReusedPID {
		t.Fatalf("value=%+v, want the reused-pid mismatch", rep.Value)
	}
}

// TestSoh795HealthyChainReadsNoServerStatus guards decision 2: the server
// status is read only on the reused-pid path. A healthy chain verifies
// through the normal path without any `server status` call.
func TestSoh795HealthyChainReadsNoServerStatus(t *testing.T) {
	b, calls := soh795Backend(t, []int{9000, 4242, 1}, map[int]int64{4242: 100000})
	rep := b.CheckCaller(context.Background(), transport.Call{})
	if rep.Value.State != "verified" || rep.Value.Reason != "tree reaches the caller terminal's process" {
		t.Fatalf("value=%+v, want the healthy-path verified result", rep.Value)
	}
	for _, call := range calls() {
		if len(call.Argv) > 0 && call.Argv[0] == "server" {
			t.Fatalf("healthy path read the server status: %v", call.Argv)
		}
	}
}

// TestSoh795RestoredTerminalSameStartAsCore pins the "at or after" boundary
// of condition (c) (soh795 review F1): a terminal process that started in
// the same millisecond as the Core is still a restored terminal.
func TestSoh795RestoredTerminalSameStartAsCore(t *testing.T) {
	b, _ := soh795Backend(t, []int{9000, 4242, 7777, 1}, map[int]int64{4242: 300000, 7777: 300000},
		fakecli.Rule{Argv: soh795StatusArgv, Stdout: `{"holder":{"pid":7777,"current":true},"holders":[{"pid":7777,"current":true}]}`})
	rep := b.CheckCaller(context.Background(), transport.Call{})
	if rep.Value.State != "verified" || rep.Value.Reason != CallerReasonRestoredTerminal {
		t.Fatalf("value=%+v, want verified with the restored reason when both started at the same time", rep.Value)
	}
}
