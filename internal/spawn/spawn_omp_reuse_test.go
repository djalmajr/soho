package spawn

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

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

func nativeReuseArgvWithDecision(policy, observer string) []string {
	dir := filepath.Dir(observer)
	return append(nativeReuseArgv(policy, observer),
		"-e", filepath.Join(dir, ompevents.ShutdownAsset),
		"-e", filepath.Join(dir, ompevents.DecisionAsset))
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
	decision := filepath.Join(dir, ompevents.DecisionAsset)
	if err := os.WriteFile(decision, []byte("private decision observer\n"), 0o600); err != nil {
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
	if err := os.WriteFile(filepath.Join(env["SOHO_ROLES"], "implementer.md"), []byte("---\nkind: omp\n---\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	f := &nativeReuseFixture{cwd: cwd, bin: bin, state: state, env: env, ctx: ctx, sd: sd,
		policy: policy, eventFile: eventFile}
	f.writeRow(t, receipt)
	if _, err := fakecli.Install(t, bin, "hc", nil); err != nil {
		t.Fatal(err)
	}
	f.installCoreGets(t, nil)
	return f
}

func (f *nativeReuseFixture) writeRow(t *testing.T, receipt string) {
	t.Helper()
	row := []string{"worker", reuseAddress, "omp", "implementer", "unknown", "1", f.cwd, "now",
		ompFixtureModel, "ask", "implementer", "", "", "", "high", "inherit", "", "--approval-mode always-ask"}
	if receipt != "" {
		row = append(row, "", receipt)
	}
	header := "# name\tpane\tkind\trole\tfamily\tcreated_pane\tcwd\tstarted\tmodel\tapprovals\troles\tlane\tmode\targs\teffort\tmcp\te2e\tmpapproval\treceipt\n"
	if err := os.WriteFile(filepath.Join(f.sd, "agents.tsv"), []byte(header+strings.Join(row, "\t")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	f.row = row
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
	skipUnlessManagedOMPEvidence(t) // reuse admission reads the private binding back through the no-follow open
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
	skipUnlessManagedOMPEvidence(t) // refuseOMPReuse names the unsupported platform before the identity refusal on Windows (SOH-760)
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
			a := nativeReuseArgvWithDecision(policy, observer)
			a[4] = "openrouter/anthropic/claude-other"
			return a
		}},
		{name: "drifted effort", pid: reusePID, state: "idle", argv: func(policy, observer string) []string {
			a := nativeReuseArgvWithDecision(policy, observer)
			a[6] = "low"
			return a
		}},
		{name: "reordered argv", pid: reusePID, state: "idle", argv: func(policy, observer string) []string {
			a := nativeReuseArgvWithDecision(policy, observer)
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
			argv := nativeReuseArgvWithDecision(f.policy, observer)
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

func TestSpawnNativeOMPReuseOlderRowWithoutReceipt(t *testing.T) {
	skipUnlessManagedOMPEvidence(t) // the reuse success path requires the private binding read to pass
	f := newNativeReuseFixture(t, managedOMPSessionA)
	f.writeRow(t, "") // exact 18-column older native shape
	eventsBefore := mustRead(t, f.eventFile)
	if len(f.row) != 18 || f.row[17] != "--approval-mode always-ask" {
		t.Fatalf("not the older shape: %#v", f.row)
	}
	exit, out, stderr := f.runSpawn(t)
	if exit != nil {
		t.Fatalf("unexpected exit=%+v stderr=%s", exit, stderr)
	}
	if !spawnJSONHasField(t, out, `"reused": true`) || !spawnJSONHasField(t, out, `"pane_id": "t7"`) {
		t.Fatalf("reuse result=%s", out)
	}
	f.assertUnchanged(t, eventsBefore)
}

func TestSpawnNativeOMPReuseMalformedReceiptRefuses(t *testing.T) {
	skipUnlessManagedOMPEvidence(t) // refuseOMPReuse names the unsupported platform before the receipt refusal on Windows (SOH-760)
	f := newNativeReuseFixture(t, managedOMPSessionA)
	f.writeRow(t, "omp-policy:v3:deadbeefdeadbeefdeadbeefdeadbeefdeadbeefdeadbeefdeadbeefdeadbeef")
	eventsBefore := mustRead(t, f.eventFile)
	exit, out, stderr := f.runSpawn(t)
	if exit == nil || exit.Code != 2 || out != "" || !strings.Contains(exit.Error(), "no matching verified managed OMP launch") {
		t.Fatalf("exit=%+v stdout=%q stderr=%q, want value-free reuse refusal", exit, out, stderr)
	}
	f.assertUnchanged(t, eventsBefore)
}

func TestSpawnNativeOMPReuseUsesActualFreshRow(t *testing.T) {
	skipUnlessManagedOMPEvidence(t) // the fresh launch arms the private binding and the reuse reads it back through the no-follow open
	cwd, bin, state, env, ctx, sd := managedOMPFixture(t)
	rules := append(hcFixtureRules(), []fakecli.Rule{
		{Argv: []string{"get", "t7", "--json"}, Call: 1, Stdout: managedOMPRecord("t7", "worker", "sX", "live", "idle", managedOMPPID)},
		{Argv: []string{"get", "t7", "--json"}, Call: 2, Stdout: managedOMPRecord("t7", "worker", "sX", "live", "idle", managedOMPPID)},
		managedOMPReadEditor(),
	}...)
	if _, err := fakecli.Install(t, bin, "hc", rules); err != nil {
		t.Fatal(err)
	}
	freshConn := newFakeSpawnRPCConn(rpcHelloSuccess + "\n" + rpcRunSuccess + "\n")
	freshConn.beforeRead = func(req []byte) {
		if strings.Contains(string(req), "terminal.run") {
			managedOMPEvents(sd, "worker", "t7", false)
		}
	}
	args := []string{"worker", "--mcp", "inherit", "--approvals", "ask", "--model", ompFixtureModel, "--effort", "high"}
	freshOut, _, freshCalls := spawnHcWithConn(t, bin, args, ctx, env, cwd, freshConn)
	assertHcOnlyReadsAndRun(t, bin, freshCalls)
	if !spawnJSONHasField(t, freshOut.String(), `"status": "ready"`) {
		t.Fatalf("fresh result=%s", freshOut.String())
	}
	row := rosterRow(t, state, "sX")
	if len(row) != 20 || !strings.HasPrefix(row[19], "omp-policy:v3:") {
		t.Fatalf("fresh row did not carry the anchored receipt: %#v", row)
	}
	bindingBefore, err := os.ReadFile(ompevents.StatePath(sd, "worker"))
	if err != nil {
		t.Fatal(err)
	}
	eventsBefore := mustRead(t, filepath.Join(filepath.Dir(stringBindingPath(bindingBefore)), "events.jsonl"))

	policy, err := managedOMPPolicy(env, cwd, "worker")
	if err != nil {
		t.Fatal(err)
	}
	observer := filepath.Join(filepath.Dir(stringBindingPath(bindingBefore)), "observer-v1.ts")
	reuseGet := nativeReuseRecord(managedOMPSessionA, managedOMPPID, policy, observer, "idle", "t1")
	reuseRules := append(hcFixtureRules(), []fakecli.Rule{
		{Argv: []string{"get", "t7", "--json"}, ArgvPrefix: true, Stdout: reuseGet},
		{Argv: []string{"get", "worker", "--json"}, Stdout: hcReadyWorker},
	}...)
	config, err := json.Marshal(struct {
		Log   string         `json:"log"`
		Rules []fakecli.Rule `json:"rules"`
	}{Log: filepath.Join(bin, "hc.calls.jsonl"), Rules: reuseRules})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bin, "hc.json"), config, 0o600); err != nil {
		t.Fatal(err)
	}
	reuseConn := newFakeSpawnRPCConn(rpcHelloSuccess + "\n" + rpcRunSuccess + "\n")
	out, _, calls := spawnHcWithConn(t, bin, args, ctx, env, cwd, reuseConn)
	assertHcOnlyReads(t, bin, calls)
	if !spawnJSONHasField(t, out.String(), `"reused": true`) || !spawnJSONHasField(t, out.String(), `"pane_id": "t7"`) {
		t.Fatalf("reuse result=%s", out.String())
	}
	if reuseConn.getConnectCount() != 0 || len(reuseConn.getWritten()) != 0 {
		t.Fatalf("reuse started a terminal: connects=%d written=%d", reuseConn.getConnectCount(), len(reuseConn.getWritten()))
	}
	after := rosterRow(t, state, "sX")
	if len(after) != 20 || after[19] != row[19] || after[1] != row[1] || after[2] != "omp" {
		t.Fatalf("roster identity changed: %#v -> %#v", row, after)
	}
	bindingAfter, err := os.ReadFile(ompevents.StatePath(sd, "worker"))
	if err != nil || string(bindingAfter) != string(bindingBefore) {
		t.Fatalf("binding changed: %q err=%v", bindingAfter, err)
	}
	if eventsAfter := mustRead(t, filepath.Join(filepath.Dir(stringBindingPath(bindingBefore)), "events.jsonl")); eventsAfter != eventsBefore {
		t.Fatalf("opening session changed: %q -> %q", eventsBefore, eventsAfter)
	}
}

func stringBindingPath(raw []byte) string {
	var state ompevents.LaunchState
	if json.Unmarshal(raw, &state) != nil {
		return ""
	}
	return state.EventFile
}

// watchModelQuery answers this generation's one model request with a bounded
// receipt built from the exact request identity.
func watchModelQueryFor(t *testing.T, stateDir, name, model, thinking, effective string, levels []string) {
	t.Helper()
	stop := make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		tick := time.NewTicker(5 * time.Millisecond)
		defer tick.Stop()
		for {
			select {
			case <-stop:
				return
			case <-tick.C:
			}
			raw, err := os.ReadFile(ompevents.StatePath(stateDir, name))
			if err != nil {
				continue
			}
			var binding ompevents.LaunchState
			if json.Unmarshal(raw, &binding) != nil || binding.Generation == "" {
				continue
			}
			watchModelQuery(t, filepath.Join(stateDir, "omp-events", binding.Generation), model, thinking, effective, levels)
			return
		}
	}()
	t.Cleanup(func() { close(stop); <-done })
}

func watchModelQuery(t *testing.T, genDir, model, thinking, effective string, levels []string) {
	t.Helper()
	stop := make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		tick := time.NewTicker(5 * time.Millisecond)
		defer tick.Stop()
		for {
			select {
			case <-stop:
				return
			case <-tick.C:
			}
			raw, err := os.ReadFile(filepath.Join(genDir, ompevents.ModelRequestFile))
			if err != nil {
				continue
			}
			var req map[string]any
			if json.Unmarshal(raw, &req) != nil {
				continue
			}
			receipt := map[string]any{"v": 1, "generation": req["generation"], "terminal": req["terminal"],
				"session": req["session"], "pid": req["pid"], "request_id": req["request_id"],
				"model": model, "thinking": thinking, "effective": effective}
			if thinking == "reported" {
				receipt["levels"] = levels
				if effective != "off" {
					found := false
					for _, level := range levels {
						if level == effective {
							found = true
						}
					}
					if !found {
						return
					}
				}
			} else {
				receipt["effective"] = nil
			}
			body, _ := json.Marshal(receipt)
			_ = os.WriteFile(filepath.Join(genDir, ompevents.ModelReceiptFile), append(body, '\n'), 0o600)
		}
	}()
	t.Cleanup(func() { close(stop); <-done })
}

func (f *nativeReuseFixture) enableModelCapability(t *testing.T) {
	t.Helper()
	observer := filepath.Join(filepath.Dir(f.eventFile), "observer-v1.ts")
	binding, err := os.ReadFile(ompevents.StatePath(f.sd, "worker"))
	if err != nil {
		t.Fatal(err)
	}
	var state ompevents.LaunchState
	if json.Unmarshal(binding, &state) != nil {
		t.Fatal("bad binding")
	}
	state.LaunchModel = ompFixtureModel
	state.EffectiveAtLaunch = "low"
	state.ModelState = "reported"
	body, _ := json.Marshal(state)
	if err := os.WriteFile(ompevents.StatePath(f.sd, "worker"), append(body, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
	record := nativeReuseRecordArgv(managedOMPSessionA, reusePID, "idle", "t1", nativeReuseArgvWithDecision(f.policy, observer))
	f.installCoreGets(t, []fakecli.Rule{{Argv: []string{"get", reuseAddress, "--json"}, ArgvPrefix: true, Stdout: record}})
}

func TestSpawnNativeOMPReuseModelIdentity(t *testing.T) {
	t.Run("matching model and effort reuse", func(t *testing.T) {
		skipUnlessManagedOMPEvidence(t) // the reuse success path reads the private binding through the no-follow open
		f := newNativeReuseFixture(t, managedOMPSessionA)
		f.enableModelCapability(t)
		watchModelQuery(t, filepath.Join(f.sd, "omp-events", reuseGeneration), ompFixtureModel, "reported", "low", []string{"low", "high"})
		exit, out, stderr := f.runSpawn(t)
		if exit != nil || !spawnJSONHasField(t, out, `"reused": true`) {
			t.Fatalf("reuse refused: exit=%+v out=%s stderr=%s", exit, out, stderr)
		}
	})
	t.Run("drifted active model refuses reuse", func(t *testing.T) {
		skipUnlessManagedOMPEvidence(t) // refuseOMPReuse names the unsupported platform before the model-identity refusal on Windows (SOH-760)
		f := newNativeReuseFixture(t, managedOMPSessionA)
		f.enableModelCapability(t)
		watchModelQuery(t, filepath.Join(f.sd, "omp-events", reuseGeneration), "fixture-beta/shared", "reported", "low", []string{"low", "high"})
		exit, out, stderr := f.runSpawn(t)
		if exit == nil || !strings.Contains(exit.Msg, "no matching verified managed OMP launch") {
			t.Fatalf("drifted model was not refused: exit=%+v out=%s stderr=%s", exit, out, stderr)
		}
	})
	t.Run("absent model receipt refuses reuse", func(t *testing.T) {
		skipUnlessManagedOMPEvidence(t) // refuseOMPReuse names the unsupported platform before the absent-receipt refusal on Windows (SOH-760)
		f := newNativeReuseFixture(t, managedOMPSessionA)
		f.enableModelCapability(t)
		exit, out, stderr := f.runSpawn(t)
		if exit == nil || !strings.Contains(exit.Msg, "no matching verified managed OMP launch") {
			t.Fatalf("absent sample was not refused: exit=%+v out=%s stderr=%s", exit, out, stderr)
		}
	})
}

// TestSpawnNativeOMPReuseAfterRecoveryCapture proves the review F2
// composition through the normal reuse entry: the launch a blocked start
// retained (mark set, no baseline) takes its model baseline exactly the
// way the recovering dispatch captures it (ompevents.CaptureRecoveryModel),
// and the compatible spawn then reuses this same identity with matching
// model and effort. Its second subtest keeps the reuse gate closed on the
// inconclusive variant: no baseline was taken, so the reuse still refuses.
func TestSpawnNativeOMPReuseAfterRecoveryCapture(t *testing.T) {
	skipUnlessManagedOMPEvidence(t) // the reuse success path reads the private binding through the no-follow open
	for _, tc := range []struct {
		name        string
		answerQuery bool
	}{
		{name: "captured baseline keeps the recovered worker reusable", answerQuery: true},
		{name: "inconclusive capture leaves reuse refused", answerQuery: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newNativeReuseFixture(t, managedOMPSessionA)
			observer := filepath.Join(filepath.Dir(f.eventFile), "observer-v1.ts")
			record := nativeReuseRecordArgv(managedOMPSessionA, reusePID, "idle", "t1", nativeReuseArgvWithDecision(f.policy, observer))
			f.installCoreGets(t, []fakecli.Rule{{Argv: []string{"get", reuseAddress, "--json"}, ArgvPrefix: true, Stdout: record}})
			if !ompevents.MarkStartupRecovery(context.Background(), f.sd, "worker") {
				t.Fatal("could not mark the fixture binding as pending first-use recovery")
			}
			if tc.answerQuery {
				watchModelQuery(t, filepath.Join(f.sd, "omp-events", reuseGeneration), ompFixtureModel, "reported", "low", []string{"low", "high"})
			}
			outcome := ompevents.CaptureRecoveryModel(context.Background(), f.sd, "worker", ompevents.DecisionExpectation{
				Generation: reuseGeneration, Terminal: reuseAddress, Session: managedOMPSessionA, PID: reusePID,
			})
			eventsBefore := mustRead(t, f.eventFile)
			var bindingBefore string
			if !tc.answerQuery {
				// Review F3: the inconclusive capture runs with no responder
				// at all; the matching responder starts only afterwards, so
				// the reuse request is answered (the probe really ran) with
				// the captured launch's model and effort. The refusal then
				// comes from the empty baseline the inconclusive capture
				// left behind, not from an unanswered query.
				bindingBefore = mustRead(t, ompevents.StatePath(f.sd, "worker"))
				watchModelQuery(t, filepath.Join(f.sd, "omp-events", reuseGeneration), ompFixtureModel, "reported", "low", []string{"low", "high"})
			}
			exit, out, stderr := f.runSpawn(t)
			if tc.answerQuery {
				if outcome != ompevents.RecoveryCaptured {
					t.Fatalf("capture outcome = %v, want captured with the responder active", outcome)
				}
				if exit != nil || !spawnJSONHasField(t, out, `"reused": true`) {
					t.Fatalf("reuse after the recovery capture was refused: exit=%+v out=%s stderr=%s", exit, out, stderr)
				}
				f.assertUnchanged(t, eventsBefore)
				return
			}
			if outcome != ompevents.RecoveryCaptureInconclusive {
				t.Fatalf("capture outcome = %v, want inconclusive with no responder", outcome)
			}
			if exit == nil || !strings.Contains(exit.Msg, "no matching verified managed OMP launch") {
				t.Fatalf("reuse proceeded without a baseline: exit=%+v out=%s stderr=%s", exit, out, stderr)
			}
			f.assertUnchanged(t, eventsBefore)
			if after := mustRead(t, ompevents.StatePath(f.sd, "worker")); after != bindingBefore {
				t.Fatalf("the refused reuse changed the recovery binding:\nbefore=%s\nafter=%s", bindingBefore, after)
			}
		})
	}
}
