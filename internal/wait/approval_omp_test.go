package wait

import (
	"encoding/json"
	"errors"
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
	record := fmt.Sprintf(`{"address":"t7","name":"worker","state":"live","reported":true,"labels":{"soho.session":%q,"soho.launch_profile":"omp-native-managed-v1"},"status":{"state":"blocked","app":"omp"},"pid":%d,"argv":[]}`, approvalSession, approvalPID)
	rules := []fakecli.Rule{
		{Argv: []string{"get", "t1", "--json"}, Stdout: fmt.Sprintf(`{"address":"t1","state":"live","labels":{"soho.session":%q}}`, approvalSession)},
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
	// The approval facts come from the OMP decision journal, read through
	// platform.OpenRegularFileNoFollow, which refuses with
	// errors.ErrUnsupported where the platform has no atomic no-follow open
	// (internal/platform/regular_open_other.go). The wait then observes no
	// approval and sends nothing — the fail-closed half that
	// TestManagedApprovalRejectsMismatchedObservation keeps proving here.
	probe := filepath.Join(t.TempDir(), "no-follow")
	if err := os.WriteFile(probe, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	file, err := platform.OpenRegularFileNoFollow(probe)
	if errors.Is(err, errors.ErrUnsupported) {
		t.Skip("managed approval observation over the OMP journal: unsupported on windows (no atomic no-follow open)")
	}
	if err != nil {
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	t.Run("pending names an allowlisted tool and sends no input", func(t *testing.T) {
		f := newApprovalFixture(t, approvalLine("approval_requested", approvalSession, "write"))
		got, approval := ProbeAgentApproval(f.sd, "worker", "", f.ctx, f.env)
		if got != "blocked" || approval != "write" {
			t.Fatalf("wait result=%q approval=%q", got, approval)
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
		_, approval := ProbeAgentApproval(f.sd, "worker", "", f.ctx, f.env)
		if approval != "" {
			t.Fatalf("resolved fact still produced approval %q", approval)
		}
	})
	t.Run("foreign session is not positive evidence", func(t *testing.T) {
		f := newApprovalFixture(t, approvalLine("approval_requested", "01a21f47-1b84-74f3-b8d8-e034e5987ae9", "write"))
		_, approval := ProbeAgentApproval(f.sd, "worker", "", f.ctx, f.env)
		if approval != "" {
			t.Fatalf("foreign session produced approval %q", approval)
		}
	})
	t.Run("absent facts are not positive evidence", func(t *testing.T) {
		f := newApprovalFixture(t, "")
		_, approval := ProbeAgentApproval(f.sd, "worker", "", f.ctx, f.env)
		if approval != "" {
			t.Fatalf("absent sidecar produced approval %q", approval)
		}
	})
}

func (f *approvalFixture) setRecord(t *testing.T, record string) {
	t.Helper()
	path := filepath.Join(f.bin, "hc.json")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var script map[string]json.RawMessage
	if json.Unmarshal(data, &script) != nil {
		t.Fatal("bad hc fixture config")
	}
	var rules []map[string]any
	if json.Unmarshal(script["rules"], &rules) != nil {
		t.Fatal("bad hc fixture rules")
	}
	for _, rule := range rules {
		argv, _ := rule["argv"].([]any)
		if len(argv) == 3 && argv[0] == "get" && argv[1] == "t7" {
			rule["stdout"] = record
		}
	}
	encoded, err := json.Marshal(rules)
	if err != nil {
		t.Fatal(err)
	}
	script["rules"] = encoded
	data, err = json.Marshal(script)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestManagedApprovalRejectsMismatchedObservation(t *testing.T) {
	t.Run("roster target differs from binding terminal", func(t *testing.T) {
		f := newApprovalFixture(t, approvalLine("approval_requested", approvalSession, "write"))
		row := filepath.Join(f.sd, "agents.tsv")
		body, err := os.ReadFile(row)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(row, []byte(strings.Replace(string(body), "worker\tt7\t", "worker\tt8\t", 1)), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, approval := ProbeAgentApproval(f.sd, "worker", "", f.ctx, f.env); approval != "" {
			t.Fatalf("roster mismatch produced approval %q", approval)
		}
	})
	t.Run("replaced Core record", func(t *testing.T) {
		f := newApprovalFixture(t, approvalLine("approval_requested", approvalSession, "write"))
		f.setRecord(t, fmt.Sprintf(`{"address":"t7","name":"worker","state":"live","reported":true,"labels":{"soho.session":%q,"soho.launch_profile":"omp-native-managed-v1"},"status":{"state":"blocked","app":"omp"},"pid":1,"argv":[]}`, approvalSession))
		if _, approval := ProbeAgentApproval(f.sd, "worker", "", f.ctx, f.env); approval != "" {
			t.Fatalf("replaced record produced approval %q", approval)
		}
	})
	t.Run("idle record with stale pending fact", func(t *testing.T) {
		f := newApprovalFixture(t, approvalLine("approval_requested", approvalSession, "write"))
		f.setRecord(t, fmt.Sprintf(`{"address":"t7","name":"worker","state":"live","reported":true,"labels":{"soho.session":%q,"soho.launch_profile":"omp-native-managed-v1"},"status":{"state":"idle","app":"omp"},"pid":%d,"argv":[]}`, approvalSession, approvalPID))
		if _, approval := ProbeAgentApproval(f.sd, "worker", "", f.ctx, f.env); approval != "" {
			t.Fatalf("idle record produced approval %q", approval)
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
