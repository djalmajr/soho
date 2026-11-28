package wait

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/ompevents"
	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/testutil/fakecli"
)

const (
	approvalGen     = "b731418f1b17e63ad4dfe5fb1c0b9f0d"
	approvalSession = "01a22091-b393-709e-9dec-948c20d4ab2b"
	approvalPID     = int64(85520)
	approvalCall    = "9f2c1a3d4e5b6078899aabbccddeeff0"
)

type approvalFixture struct {
	sd, bin string
	env     platform.Env
	ctx     *core.Config
	dir     string
}

func newApprovalFixture(t *testing.T, facts string) *approvalFixture {
	t.Helper()
	base := t.TempDir()
	f := &approvalFixture{sd: filepath.Join(base, "state", "sX"), bin: filepath.Join(base, "bin"),
		ctx: &core.Config{Entries: map[string]core.ConfigEntry{}}}
	if err := os.MkdirAll(filepath.Join(f.sd, "wait"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.sd, "agents.tsv"),
		[]byte("# name\tpane\tkind\trole\tfamily\tcreated_pane\tcwd\tstarted\tmodel\tapprovals\troles\tlane\nworker\tt7\tomp\timplementer\t\t1\t\t\t\t\t\t\t\t\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	genDir := filepath.Join(f.sd, "omp-events", approvalGen)
	if err := os.MkdirAll(genDir, 0o700); err != nil {
		t.Fatal(err)
	}
	f.dir = genDir
	eventFile := filepath.Join(genDir, "events.jsonl")
	line, _ := json.Marshal(ompevents.Record{V: 1, Type: "session_start", PID: approvalPID,
		Session: approvalSession, Terminal: "t7", Generation: approvalGen, TS: 100})
	if err := os.WriteFile(eventFile, append(line, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
	binding, _ := json.Marshal(ompevents.LaunchState{Generation: approvalGen, EventFile: eventFile, Terminal: "t7"})
	if err := os.WriteFile(ompevents.StatePath(f.sd, "worker"), append(binding, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
	if facts != "" {
		if err := os.WriteFile(ompevents.DecisionsPath(f.sd, approvalGen), []byte(facts), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	record := fmt.Sprintf(`{"address":"t7","name":"worker","state":"live","reported":true,"labels":{"soho.session":%q,"soho.launch_profile":"omp-native-managed-v1"},"status":{"state":"idle","app":"omp"},"pid":%d,"argv":[]}`, approvalSession, approvalPID)
	rules := []fakecli.Rule{
		{Argv: []string{"get", "t1", "--json"}, Stdout: `{"address":"t1","state":"live","labels":{"soho.session":"sX"}}`},
		{Argv: []string{"get", "worker", "--json"}, Stdout: `{"address":"t7","state":"live","status":{"state":"blocked"}}`},
		{Argv: []string{"get", "t7", "--json"}, Stdout: record},
		{Argv: []string{"read", "worker", "--source", "visible", "--lines", "40"}, Stdout: "Allow tool: write\n"},
		{Argv: []string{"read", "worker", "--source", "recent-unwrapped", "--lines", "40"}, Stdout: "Allow tool: write\n"},
	}
	if _, err := fakecli.Install(t, f.bin, "hc", rules); err != nil {
		t.Fatal(err)
	}
	f.env = platform.Env{"PATH": f.bin, "SOHO_FAKECLI_CONFIG": f.bin, "SOHO_TRANSPORT": "hc",
		"HC_TERMINAL_ID": "t1", "SOHO_DIR": filepath.Join(base, "state"), "SOHO_WAIT_POLL_MS": "1",
		"GORACE": "atexit_sleep_ms=0"}
	return f
}

func approvalLine(kind, session, tool string) string {
	base := map[string]any{"v": 1, "type": kind, "pid": approvalPID, "session": session,
		"terminal": "t7", "generation": approvalGen, "ts": int64(1795842754258),
		"tool": tool, "call": approvalCall}
	if kind == "approval_requested" {
		base["mode"] = "always-ask"
	} else {
		base["approved"] = false
	}
	body, _ := json.Marshal(base)
	return string(body) + "\n"
}

func TestManagedApprovalWaitObservation(t *testing.T) {
	t.Run("pending names an allowlisted tool and sends no input", func(t *testing.T) {
		f := newApprovalFixture(t, approvalLine("approval_requested", approvalSession, "write"))
		got := ProbeAgent(f.sd, "worker", "", f.ctx, f.env)
		if got != "blocked" {
			t.Fatalf("wait result=%q", got)
		}
		tool, ok := readWaitFile(f.sd, "worker", "approval-tool")
		if !ok || strings.TrimSpace(tool) != "write" {
			t.Fatalf("approval tool marker=%q ok=%v", tool, ok)
		}
		for _, call := range f.calls(t) {
			if len(call.Argv) > 0 && (call.Argv[0] == "send" || call.Argv[0] == "keys" || call.Argv[0] == "send-keys") {
				t.Fatalf("approval observation sent input: %#v", call)
			}
		}
	})
	t.Run("resolved fact clears the pending observation", func(t *testing.T) {
		facts := approvalLine("approval_requested", approvalSession, "write") + approvalLine("approval_resolved", approvalSession, "write")
		f := newApprovalFixture(t, facts)
		_ = ProbeAgent(f.sd, "worker", "", f.ctx, f.env)
		if _, ok := readWaitFile(f.sd, "worker", "approval-tool"); ok {
			t.Fatal("resolved fact still produced a pending approval")
		}
	})
	t.Run("foreign session is not positive evidence", func(t *testing.T) {
		f := newApprovalFixture(t, approvalLine("approval_requested", "01a21f47-1b84-74f3-b8d8-e034e5987ae9", "write"))
		_ = ProbeAgent(f.sd, "worker", "", f.ctx, f.env)
		if _, ok := readWaitFile(f.sd, "worker", "approval-tool"); ok {
			t.Fatal("foreign session produced a pending approval")
		}
	})
	t.Run("absent facts are not positive evidence", func(t *testing.T) {
		f := newApprovalFixture(t, "")
		_ = ProbeAgent(f.sd, "worker", "", f.ctx, f.env)
		if _, ok := readWaitFile(f.sd, "worker", "approval-tool"); ok {
			t.Fatal("absent sidecar produced a pending approval")
		}
	})
}

func (f *approvalFixture) calls(t *testing.T) []fakecli.Call {
	t.Helper()
	calls, err := fakecli.ReadCalls(filepath.Join(f.bin, "hc.calls.jsonl"))
	if err != nil {
		return nil
	}
	return calls
}
