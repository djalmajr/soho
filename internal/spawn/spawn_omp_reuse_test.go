package spawn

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
	reuseGeneration = "abcdef0123456789abcdef0123456789"
	reuseAddress    = "t7"
	reusePID        = int64(54449)
)

type nativeReuseFixture struct {
	cwd, bin, state string
	env             platform.Env
	ctx             *core.Config
	sd              string
	policy          string
	eventFile       string
	row             []string
	conn            *fakeSpawnRPCConn
}

func nativeReuseArgv(policy, observer string) []string {
	return []string{"/bin/omp", "--approval-mode", "always-ask", "--model", ompFixtureModel,
		"--thinking", "high", "--config", policy, "-e", observer}
}

func nativeReuseRecordArgv(session string, pid int64, state, parent string, argv []string) string {
	encoded, _ := json.Marshal(argv)
	return fmt.Sprintf(`{"address":"t7","name":"worker","state":"live","reported":true,"labels":{"soho.session":"sX","soho.launch_profile":"omp-native-managed-v1"},"status":{"state":%q,"app":"omp"},"pid":%d,"parent":%q,"argv":%s}`,
		state, pid, parent, string(encoded))
}

func nativeReuseRecord(session string, pid int64, policy, observer, state string, parent string) string {
	return nativeReuseRecordArgv(session, pid, state, parent, nativeReuseArgv(policy, observer))
}

// newNativeReuseFixture sets up one already admitted managed native Core OMP
// worker: blank roster argv, byte-verified receipt, private binding and one
// anchored session_start with no switch.
func newNativeReuseFixture(t *testing.T, session string) *nativeReuseFixture {
	t.Helper()
	cwd, bin, state, env, ctx, sd := managedOMPFixture(t)
	policy, err := managedOMPPolicy(env, cwd, "implementer")
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(sd, "omp-events", reuseGeneration)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	eventFile := filepath.Join(dir, "events.jsonl")
	observer := filepath.Join(dir, "observer-v1.ts")
	if err := os.WriteFile(observer, []byte("private observer\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	binding, _ := json.Marshal(ompevents.LaunchState{Generation: reuseGeneration, EventFile: eventFile, Terminal: reuseAddress})
	if err := os.WriteFile(ompevents.StatePath(sd, "worker"), append(binding, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
	writeSessionEvents(t, eventFile, session, false)
	agent := ompStartupAgent{Name: "worker", Pane: reuseAddress, Kind: "omp", Terminal: reuseAddress,
		Session: ompAgentSession{Kind: "path", Source: "herdr:omp", Value: session}}
	receipt := ompPolicyReceipt(policy, "ask", agent)
	row := []string{"worker", reuseAddress, "omp", "implementer", "unknown", "1", cwd, "now",
		ompFixtureModel, "ask", "implementer", "", "", "", "high", "inherit", "", "--approval-mode always-ask", "", receipt}
	header := "# name\tpane\tkind\trole\tfamily\tcreated_pane\tcwd\tstarted\tmodel\tapprovals\troles\tlane\tmode\targs\teffort\tmcp\te2e\tmpapproval\treceipt\n"
	if err := os.WriteFile(filepath.Join(sd, "agents.tsv"), []byte(header+strings.Join(row, "\t")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(env["SOHO_ROLES"], "implementer.md"), []byte("---\nkind: omp\n---\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	f := &nativeReuseFixture{cwd: cwd, bin: bin, state: state, env: env, ctx: ctx, sd: sd,
		policy: policy, eventFile: eventFile, row: row}
	if _, err := fakecli.Install(t, bin, "hc", nil); err != nil {
		t.Fatal(err)
	}
	f.installCoreGets(t, nil)
	return f
}

func writeSessionEvents(t *testing.T, path, session string, switched bool) {
	t.Helper()
	line := func(typ, sid, prev string, ts int64) string {
		r := ompevents.Record{V: 1, Type: typ, PID: reusePID, Session: sid, Terminal: reuseAddress,
			Generation: reuseGeneration, TS: ts, Prev: prev}
		body, _ := json.Marshal(r)
		return string(body) + "\n"
	}
	data := line("session_start", session, "", 100)
	if switched {
		data += line("session_switch", managedOMPSessionB, session, 200)
	}
	if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
}

// installCoreGets scripts the exact Core reads for admission, selection and
// the final commit recheck. A nil custom list uses one catch-all record.
func (f *nativeReuseFixture) installCoreGets(t *testing.T, custom []fakecli.Rule) {
	t.Helper()
	observer := filepath.Join(filepath.Dir(f.eventFile), "observer-v1.ts")
	healthy := nativeReuseRecord(managedOMPSessionA, reusePID, f.policy, observer, "idle", "t1")
	gets := custom
	if len(gets) == 0 {
		gets = []fakecli.Rule{{Argv: []string{"get", reuseAddress, "--json"}, ArgvPrefix: true, Stdout: healthy}}
	}
	rules := append(hcFixtureRules(), gets...)
	rules = append(rules, fakecli.Rule{Argv: []string{"get", "worker", "--json"}, Stdout: hcReadyWorker})
	// The fake executable is already installed; rewrite only its script.
	body, err := json.Marshal(struct {
		Log   string         `json:"log"`
		Rules []fakecli.Rule `json:"rules"`
	}{Log: filepath.Join(f.bin, "hc.calls.jsonl"), Rules: rules})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.bin, "hc.json"), body, 0o600); err != nil {
		t.Fatal(err)
	}
}

func (f *nativeReuseFixture) runSpawn(t *testing.T, extra ...string) (*platform.ExitError, string, string) {
	t.Helper()
	f.conn = newFakeSpawnRPCConn(rpcHelloSuccess + "\n" + rpcRunSuccess + "\n")
	argv := []string{"implementer", "--name", "worker", "--kind", "omp", "--mcp", "inherit", "--approvals", "ask",
		"--model", ompFixtureModel, "--effort", "high"}
	argv = append(argv, extra...)
	exit, out, stderr, calls := spawnHcExitWithConn(t, f.bin, argv, f.ctx, f.env, f.cwd, f.conn)
	if strings.Contains(stderr.String(), "fakecli: no rule") {
		t.Fatalf("fake hc call failed: %s", stderr.String())
	}
	assertHcOnlyReads(t, f.bin, calls)
	return exit, out.String(), stderr.String()
}

func (f *nativeReuseFixture) assertUnchanged(t *testing.T, eventsBefore string) {
	t.Helper()
	if f.conn != nil && f.conn.getConnectCount() != 0 {
		t.Fatalf("Core terminal starts=%d, want zero", f.conn.getConnectCount())
	}
	row := strings.Split(strings.TrimSpace(mustRead(t, filepath.Join(f.sd, "agents.tsv"))), "\n")
	last := row[len(row)-1]
	if last != strings.Join(f.row, "\t") {
		t.Fatalf("roster row changed:\n got %s\nwant %s", last, strings.Join(f.row, "\t"))
	}
	binding, err := os.ReadFile(ompevents.StatePath(f.sd, "worker"))
	if err != nil || !strings.Contains(string(binding), reuseGeneration) || !strings.Contains(string(binding), fmt.Sprintf("%q", reuseAddress)) {
		t.Fatalf("binding changed: %s err=%v", binding, err)
	}
	events, err := os.ReadFile(f.eventFile)
	if err != nil || string(events) != eventsBefore {
		t.Fatalf("event history changed: %q err=%v", events, err)
	}
}

func mustRead(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func TestSpawnNativeOMPReuseSameRole(t *testing.T) {
	f := newNativeReuseFixture(t, managedOMPSessionA)
	exit, out, stderr := f.runSpawn(t)
	if exit != nil {
		t.Fatalf("unexpected exit=%+v stderr=%s", exit, stderr)
	}
	if !spawnJSONHasField(t, out, `"reused": true`) || !spawnJSONHasField(t, out, `"pane_id": "t7"`) ||
		!spawnJSONHasField(t, out, `"status": "ready"`) {
		t.Fatalf("reuse result=%s", out)
	}
	if f.conn != nil && f.conn.getConnectCount() != 0 {
		t.Fatalf("Core terminal starts=%d, want zero", f.conn.getConnectCount())
	}
}

func appendForeignSessionEvent(t *testing.T, path string) {
	t.Helper()
	r := ompevents.Record{V: 1, Type: "input", PID: reusePID,
		Session: "01a21f47-1b84-74f3-b8d8-e034e5987ae9", Terminal: reuseAddress,
		Generation: reuseGeneration, TS: 200}
	body, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	file, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := file.Write(append(body, '\n')); err != nil {
		t.Fatal(err)
	}
	_ = file.Close()
}

func TestSpawnNativeOMPReuseRefusesChangedIdentity(t *testing.T) {
	for _, tc := range []struct {
		name, session string
		pid           int64
		state         string
		switched      bool
		foreignEvent  bool
		argv          func(policy, observer string) []string
	}{
		{name: "busy", pid: reusePID, state: "working"},
		{name: "changed session", pid: reusePID, state: "idle", switched: true},
		{name: "changed pid", pid: reusePID + 1, state: "idle"},
		{name: "foreign opening session", pid: reusePID, state: "idle"},
		{name: "short trailing flag", pid: reusePID, state: "idle", argv: func(policy, observer string) []string {
			return []string{"/bin/omp", "--approval-mode", "always-ask", "--model", ompFixtureModel,
				"--thinking", "high", "--config", policy, "-e"}
		}},
		{name: "drifted model", pid: reusePID, state: "idle", argv: func(policy, observer string) []string {
			a := nativeReuseArgv(policy, observer)
			a[4] = "openrouter/anthropic/claude-other"
			return a
		}},
		{name: "drifted effort", pid: reusePID, state: "idle", argv: func(policy, observer string) []string {
			a := nativeReuseArgv(policy, observer)
			a[6] = "low"
			return a
		}},
		{name: "reordered argv", pid: reusePID, state: "idle", argv: func(policy, observer string) []string {
			a := nativeReuseArgv(policy, observer)
			a[2], a[4] = a[4], a[2]
			return a
		}},
		{name: "foreign valid uuid event", pid: reusePID, state: "idle", foreignEvent: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newNativeReuseFixture(t, managedOMPSessionA)
			if tc.name == "foreign opening session" {
				writeSessionEvents(t, f.eventFile, managedOMPSessionB, false)
			} else if tc.name == "changed session" {
				writeSessionEvents(t, f.eventFile, managedOMPSessionA, true)
			} else if tc.foreignEvent {
				appendForeignSessionEvent(t, f.eventFile)
			}
			observer := filepath.Join(filepath.Dir(f.eventFile), "observer-v1.ts")
			argv := nativeReuseArgv(f.policy, observer)
			if tc.argv != nil {
				argv = tc.argv(f.policy, observer)
			}
			f.installCoreGets(t, []fakecli.Rule{{Argv: []string{"get", reuseAddress, "--json"}, ArgvPrefix: true,
				Stdout: nativeReuseRecordArgv(managedOMPSessionA, tc.pid, tc.state, "t1", argv)}})
			eventsBefore := mustRead(t, f.eventFile)
			exit, out, stderr := f.runSpawn(t)
			if exit == nil || exit.Code != 2 || out != "" {
				t.Fatalf("exit=%+v stdout=%q stderr=%q, want 2 and empty stdout", exit, out, stderr)
			}
			if !strings.Contains(exit.Error(), "worker has no matching verified managed OMP launch") {
				t.Fatalf("wrong refusal: %q / %q", exit.Error(), stderr)
			}
			f.assertUnchanged(t, eventsBefore)
		})
	}
}

func TestSpawnNativeOMPReuseStaleFinalObservation(t *testing.T) {
	f := newNativeReuseFixture(t, managedOMPSessionA)
	observer := filepath.Join(filepath.Dir(f.eventFile), "observer-v1.ts")
	healthy := nativeReuseRecord(managedOMPSessionA, reusePID, f.policy, observer, "idle", "t1")
	stale := nativeReuseRecord(managedOMPSessionA, reusePID+1, f.policy, observer, "idle", "t1")
	f.installCoreGets(t, []fakecli.Rule{
		{Argv: []string{"get", reuseAddress, "--json"}, ArgvPrefix: true, Call: 1, Stdout: healthy},
		{Argv: []string{"get", reuseAddress, "--json"}, ArgvPrefix: true, Call: 2, Stdout: healthy},
		{Argv: []string{"get", reuseAddress, "--json"}, ArgvPrefix: true, Call: 3, Stdout: stale},
	})
	eventsBefore := mustRead(t, f.eventFile)
	exit, out, stderr := f.runSpawn(t)
	if exit == nil || exit.Code != 2 || out != "" {
		t.Fatalf("exit=%+v stdout=%q stderr=%q, want final recheck refusal", exit, out, stderr)
	}
	f.assertUnchanged(t, eventsBefore)
}

func TestSpawnNativeOMPReuseFreshConflictPreserved(t *testing.T) {
	f := newNativeReuseFixture(t, managedOMPSessionA)
	eventsBefore := mustRead(t, f.eventFile)
	exit, out, stderr := f.runSpawn(t, "--fresh")
	if exit == nil || out != "" || !strings.Contains(exit.Error(), "already has a roster row") {
		t.Fatalf("exit=%+v stdout=%q stderr=%q, want --fresh conflict", exit, out, stderr)
	}
	f.assertUnchanged(t, eventsBefore)
}
