package hcbackend

import (
	"context"
	"reflect"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/testutil/fakecli"
	"github.com/djalmajr/soho/internal/transport"
)

func TestInspectReadsOneTerminalRecord(t *testing.T) {
	env, calls := fakeHc(t, []fakecli.Rule{{Argv: []string{"get", "tshow", "--json"}, Stdout: `{"address":"tshow","state":"live","created_ms":1234,"status":{"app":"claude-code","state":"working"}}`}})
	info, err := Inspect(env, "tshow")
	if err != nil {
		t.Fatal(err)
	}
	if want := (TerminalInfo{Address: "tshow", State: "live", App: "claude-code", CreatedMS: 1234, Session: "hc-tshow"}); info != want {
		t.Fatalf("info: %+v want %+v", info, want)
	}
	if got := calls(); len(got) != 1 || !reflect.DeepEqual(got[0].Argv, []string{"get", "tshow", "--json"}) {
		t.Fatalf("calls: %+v", got)
	}
}

// TestInspectCarriesTheSessionResolution: the Session field is the record's
// soho session — the soho.session label when it names one, else the
// "hc-<address>" fallback.
func TestInspectCarriesTheSessionResolution(t *testing.T) {
	for name, tc := range map[string]struct {
		stdout string
		want   string
	}{
		"labeled":   {`{"address":"t1","state":"live","labels":{"soho.session":"sX"}}`, "sX"},
		"fallback":  {`{"address":"t1","state":"live"}`, "hc-t1"},
		"empty-tag": {`{"address":"t1","state":"live","labels":{"soho.session":""}}`, "hc-t1"},
	} {
		t.Run(name, func(t *testing.T) {
			env, _ := fakeHc(t, []fakecli.Rule{{Argv: []string{"get", "t1", "--json"}, Stdout: tc.stdout}})
			info, err := Inspect(env, "t1")
			if err != nil || info.Session != tc.want {
				t.Fatalf("session=%q err=%v want %q", info.Session, err, tc.want)
			}
		})
	}
}

func TestInspectKeepsStateAndMissingFieldsApart(t *testing.T) {
	for name, tc := range map[string]struct {
		stdout string
		want   TerminalInfo
	}{
		"finished":   {`{"address":"t1","state":"finished","created_ms":9}`, TerminalInfo{Address: "t1", State: "finished", CreatedMS: 9, Session: "hc-t1"}},
		"no-status":  {`{"address":"t1","state":"live","created_ms":9}`, TerminalInfo{Address: "t1", State: "live", CreatedMS: 9, Session: "hc-t1"}},
		"no-created": {`{"address":"t1","state":"live","status":{"app":"zsh"}}`, TerminalInfo{Address: "t1", State: "live", App: "zsh", Session: "hc-t1"}},
		"fractional": {`{"address":"t1","state":"live","created_ms":1.5}`, TerminalInfo{Address: "t1", State: "live", Session: "hc-t1"}},
		"string":     {`{"address":"t1","state":"live","created_ms":"9"}`, TerminalInfo{Address: "t1", State: "live", Session: "hc-t1"}},
	} {
		t.Run(name, func(t *testing.T) {
			env, _ := fakeHc(t, []fakecli.Rule{{Argv: []string{"get", "t1", "--json"}, Stdout: tc.stdout}})
			info, err := Inspect(env, "t1")
			if err != nil || info != tc.want {
				t.Fatalf("info=%+v err=%v want %+v", info, err, tc.want)
			}
		})
	}
}

func TestInspectRefusesWithoutTrustingTheAnswer(t *testing.T) {
	for name, tc := range map[string]struct {
		address string
		rule    fakecli.Rule
		calls   int
	}{
		"hostile-address":  {address: "t1; rm", rule: fakecli.Rule{Argv: []string{"get", "t1", "--json"}, Stdout: `{}`}},
		"traversal":        {address: "../../etc", rule: fakecli.Rule{Argv: []string{"get", "t1", "--json"}, Stdout: `{}`}},
		"another-terminal": {address: "t1", rule: fakecli.Rule{Argv: []string{"get", "t1", "--json"}, Stdout: `{"address":"t2","state":"live"}`}, calls: 1},
		"not-json":         {address: "t1", rule: fakecli.Rule{Argv: []string{"get", "t1", "--json"}, Stdout: `nope`}, calls: 1},
		"hc-failure":       {address: "t1", rule: fakecli.Rule{Argv: []string{"get", "t1", "--json"}, Code: 3}, calls: 1},
	} {
		t.Run(name, func(t *testing.T) {
			env, calls := fakeHc(t, []fakecli.Rule{tc.rule})
			if info, err := Inspect(env, tc.address); err == nil {
				t.Fatalf("expected a refusal, got %+v", info)
			}
			if len(calls()) != tc.calls {
				t.Fatalf("hc calls: %d want %d", len(calls()), tc.calls)
			}
		})
	}
}

// TestBoundIdentityReplacesInheritedOne: the identity the backend acts
// under is HC_TERMINAL_ID of the environment it is built over, so a bound
// job's environment (the bound terminal in place of the inherited one) makes
// terminal.run carry the bound terminal as caller and its session as label,
// and never reads the inherited terminal.
func TestBoundIdentityReplacesInheritedOne(t *testing.T) {
	env, calls := fakeHc(t, []fakecli.Rule{{Argv: []string{"get", "tshow", "--json"}, Stdout: `{"address":"tshow","state":"live","labels":{"soho.session":"sBound"}}`}})
	env["HC_TERMINAL_ID"] = "tshow" // what soho bind makes of the inherited t13ss
	conn := newFakeRPCConn(rpcHelloSuccess + "\n" + rpcRunSuccess + "\n")
	b := newBackend(env, conn)
	if caller := b.Caller(); caller.PaneID != "tshow" || caller.WorkspaceID != "sBound" {
		t.Fatalf("caller: %+v", caller)
	}
	rep := b.RunChild(context.Background(), transport.ChildRun{Name: "wake-w1", Program: "/opt/soho", Cwd: "/proj", NotifyCaller: true}, transport.Call{})
	if rep.Err != nil {
		t.Fatalf("RunChild: %v", rep.Err)
	}
	_, params := parseTerminalRunReq(t, conn.getWritten())
	if params["caller"] != "tshow" || !reflect.DeepEqual(params["labels"], map[string]any{"soho.session": "sBound"}) {
		t.Fatalf("terminal.run: caller=%v labels=%v", params["caller"], params["labels"])
	}
	for _, call := range calls() {
		if strings.Join(call.Argv, " ") != "get tshow --json" {
			t.Fatalf("an unexpected hc call: %v", call.Argv)
		}
	}
}
