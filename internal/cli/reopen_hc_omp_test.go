package cli

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/ompevents"
	"github.com/djalmajr/soho/internal/spawn"
	"github.com/djalmajr/soho/internal/testutil/fakecli"
)

const (
	reopenOldSession = "01a21fa3-33c9-73f4-aa43-802b06cf8dae"
	reopenNewSession = "01a21fbe-cbc2-76e7-96fa-fc4f482d8988"
	reopenOldPID     = int64(54449)
	reopenNewPID     = int64(60011)
	reopenOldGen     = "aaaaaabbbbbbcccccccddddddeeeeeee"
	reopenNewAddress = "t2"
)

type nativeReopenFixture struct {
	*reopenHcFixture
	policy, oldEvents string
}

func reopenRecord(address string, pid int64, policy, observer, state string) string {
	argv := []string{"/bin/omp", "--approval-mode", "always-ask", "--model", "fixture/model",
		"--thinking", "high", "--config", policy, "-e", observer}
	encoded, _ := json.Marshal(argv)
	return `{"address":"` + address + `","name":"worker","state":"live","reported":true,` +
		`"labels":{"soho.session":"sX","soho.launch_profile":"omp-native-managed-v1"},` +
		`"status":{"state":"` + state + `","app":"omp"},"pid":` + jsonNumber(pid) + `,"parent":"t1","argv":` + string(encoded) + `}`
}

func jsonNumber(n int64) string {
	b, _ := json.Marshal(n)
	return string(b)
}

func newNativeReopenFixture(t *testing.T, switched bool) *nativeReopenFixture {
	t.Helper()
	f := newReopenHcFixture(t)
	skill := filepath.Join(f.root, "skill")
	templates := filepath.Join(skill, "templates")
	if err := os.MkdirAll(templates, 0o700); err != nil {
		t.Fatal(err)
	}
	_, sourceFile, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("cannot locate test source")
	}
	assetRoot := filepath.Join(filepath.Dir(sourceFile), "..", "..", "skills", "soho", "templates")
	for _, asset := range []string{"omp-managed-v3.yml", ompevents.ObserverAsset, ompevents.ShutdownAsset, ompevents.DecisionAsset} {
		body, err := os.ReadFile(filepath.Join(assetRoot, asset))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(templates, asset), body, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	f.env["SOHO_SKILL_DIR"] = skill
	policy, err := spawn.OMPManagedPolicy(f.env, f.root, "implementer")
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(f.sd, "omp-events", reopenOldGen)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	eventFile := filepath.Join(dir, "events.jsonl")
	observer := filepath.Join(dir, "observer-v1.ts")
	if err := os.WriteFile(observer, []byte("private observer\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	line := func(typ, session, prev string, ts int64) string {
		r := ompevents.Record{V: 1, Type: typ, PID: reopenOldPID, Session: session, Terminal: "t7",
			Generation: reopenOldGen, TS: ts, Prev: prev}
		body, _ := json.Marshal(r)
		return string(body) + "\n"
	}
	events := line("session_start", reopenOldSession, "", 100)
	if switched {
		events += line("session_switch", reopenNewSession, reopenOldSession, 200)
	}
	if err := os.WriteFile(eventFile, []byte(events), 0o600); err != nil {
		t.Fatal(err)
	}
	binding, _ := json.Marshal(ompevents.LaunchState{Generation: reopenOldGen, EventFile: eventFile, Terminal: "t7"})
	if err := os.WriteFile(ompevents.StatePath(f.sd, "worker"), append(binding, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
	fixture := &nativeReopenFixture{reopenHcFixture: f, policy: policy, oldEvents: eventFile}
	fixture.writeRow(t, "")

	oldRecord := reopenRecord("t7", reopenOldPID, policy, observer, "idle")
	newRecord := reopenRecord(reopenNewAddress, reopenNewPID, policy, filepath.Join(f.sd, "omp-events", "bbbbbccccccdddddeeeeeeffffff0", "observer-v1.ts"), "idle")
	rules := []fakecli.Rule{
		{Argv: []string{"get", "t1", "--json"}, Stdout: `{"address":"t1","state":"live","labels":{"soho.session":"sX"}}`},
		{Argv: []string{"get", "worker", "--json"}, Stdout: `{"address":"t7","name":"worker","state":"live","turn":5,"reported":true,"status":{"state":"idle"}}`},
		{Argv: []string{"get", "t7", "--json"}, Stdout: oldRecord},
		{Argv: []string{"get", reopenNewAddress, "--json"}, Stdout: newRecord},
		{Argv: []string{"kill", "t7", "--json"}, Stdout: `{"address":"t7","state":"finished"}`},
		{Argv: []string{"rm", "t7", "--json"}, Stdout: `{"removed":"t7"}`},
		{Argv: []string{"kill", reopenNewAddress, "--json"}, Stdout: `{"address":"t2","state":"finished"}`},
		{Argv: []string{"rm", reopenNewAddress, "--json"}, Stdout: `{"removed":"t2"}`},
		{Argv: []string{"ls", "--label", "soho.session=sX", "--json"}, Stdout: `{"terminals":[]}`},
		{Argv: []string{"read", "t7", "--lines", "0", "--json"}, Stdout: `{"text":"ready\n"}`},
		// The replacement launch's managed first-use gate reads the new
		// terminal's screen before reporting ready: the live composer footer
		// is the editor, so the reopen spawn completes.
		ompScreenReadAt(reopenNewAddress, ompEditorScreenText),
	}
	rules = append(rules, guardProbeRules()...)
	rules = append(rules, fakecli.Rule{Argv: []string{"send"}, ArgvPrefix: true, Stdout: `{"result":{"submitted":true}}`})
	config, err := json.Marshal(struct {
		Log   string         `json:"log"`
		Rules []fakecli.Rule `json:"rules"`
	}{Log: filepath.Join(f.bin, "hc.calls.jsonl"), Rules: rules})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.bin, "hc.json"), config, 0o600); err != nil {
		t.Fatal(err)
	}
	f.env["SOHO_REOPEN_RPC_FRAME"] = `{"jsonrpc":"2.0","id":2,"result":{"address":"t2"}}`
	f.env["SOHO_REOPEN_OMP_STATE"] = f.sd
	f.env["SOHO_REOPEN_OMP_SESSION"] = reopenNewSession
	f.env["SOHO_REOPEN_OMP_PID"] = "60011"
	f.env["SOHO_REOPEN_OMP_TERMINAL"] = reopenNewAddress
	return fixture
}

func reopenPolicyReceipt(policy, approvals, session string) string {
	key := fmt.Sprintf("%q", []string{policy, approvals, "worker", "omp", "t7", "t7", "path", "herdr:omp", session})
	return "omp-policy:v3:" + fmt.Sprintf("%x", sha256.Sum256([]byte(key)))
}

// writeRow emits the older 18-column shape when no receipt is given, or the
// exact freshly registered 20-column shape with a receipt for the given
// anchored opening session.
func (f *nativeReopenFixture) writeRow(t *testing.T, receipt string) {
	t.Helper()
	row := []string{"worker", "t7", "omp", "implementer", "unknown", "1", f.cwd, "now",
		"fixture/model", "ask", "implementer", "", "", "", "high", "inherit", "", "--approval-mode always-ask"}
	if receipt != "" {
		row = append(row, "", receipt)
	}
	if err := os.WriteFile(filepath.Join(f.sd, "agents.tsv"), []byte("# header\n"+strings.Join(row, "\t")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
}

func reopenCalls(t *testing.T, f *reopenHcFixture) []fakecli.Call {
	t.Helper()
	calls, err := fakecli.ReadCalls(filepath.Join(f.bin, "hc.calls.jsonl"))
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		t.Fatal(err)
	}
	return calls
}

func assertNoClose(t *testing.T, f *reopenHcFixture) {
	t.Helper()
	for _, c := range reopenCalls(t, f) {
		if len(c.Argv) > 0 && (c.Argv[0] == "kill" || c.Argv[0] == "rm") {
			t.Fatalf("destructive call before proof: %q", c.Argv)
		}
	}
	if _, err := os.Stat(f.rpcRequest); !os.IsNotExist(err) {
		t.Fatalf("reached terminal.run: %v", err)
	}
}

func TestReopenHcManagedOMPSuccess(t *testing.T) {
	skipUnlessManagedOMPEvidence(t)
	for _, tc := range []struct {
		name     string
		switched bool
	}{
		{name: "same role"},
		{name: "after native /new", switched: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newNativeReopenFixture(t, tc.switched)
			code, out, stderr := f.run(t, "reopen", "worker")
			if code != 0 {
				t.Fatalf("code=%d stdout=%q stderr=%q", code, out, stderr)
			}
			if !strings.Contains(out, `"name":"worker"`) || !strings.Contains(out, `"pane_id":"t2"`) ||
				!strings.Contains(out, `"status":"ready"`) {
				t.Fatalf("reopen result=%s", out)
			}
			row := core.RosterLine(f.sd, "worker")
			if !strings.Contains(row, "\tt2\t") || !strings.Contains(row, "\tomp\t") {
				t.Fatalf("roster not replaced: %q", row)
			}
			binding, err := os.ReadFile(ompevents.StatePath(f.sd, "worker"))
			if err != nil || !strings.Contains(string(binding), "t2") {
				t.Fatalf("new binding=%q err=%v", binding, err)
			}
			var bound ompevents.LaunchState
			if json.Unmarshal(binding, &bound) != nil || bound.Generation == reopenOldGen {
				t.Fatalf("generation not distinct: %s", binding)
			}
			if _, err := os.Stat(f.oldEvents); !os.IsNotExist(err) {
				t.Fatalf("old event file survived: %v", err)
			}
			var killedOld, removedOld int
			for _, c := range reopenCalls(t, f.reopenHcFixture) {
				if c.Argv[0] == "kill" && strings.Contains(strings.Join(c.Argv, " "), "t7") {
					killedOld++
				}
				if c.Argv[0] == "rm" && strings.Contains(strings.Join(c.Argv, " "), "t7") {
					removedOld++
				}
			}
			if killedOld != 1 || removedOld != 1 {
				t.Fatalf("old close=%d/%d, want exactly once", killedOld, removedOld)
			}
			request, err := os.ReadFile(f.rpcRequest)
			if err != nil {
				t.Fatalf("replacement did not start: %v", err)
			}
			var launch struct {
				Method string
				Params struct{ Argv []string }
			}
			if err := json.Unmarshal(request, &launch); err != nil {
				t.Fatal(err)
			}
			argv := launch.Params.Argv
			assets := filepath.Dir(bound.EventFile)
			if launch.Method != "terminal.run" || len(argv) != 15 ||
				argv[9] != "-e" || argv[10] != filepath.Join(assets, "observer-v1.ts") ||
				argv[11] != "-e" || argv[12] != filepath.Join(assets, ompevents.ShutdownAsset) ||
				argv[13] != "-e" || argv[14] != filepath.Join(assets, ompevents.DecisionAsset) {
				t.Fatalf("replacement launch does not carry the three bound extensions: %s", request)
			}
		})
	}
}

func TestReopenHcManagedOMPStaleRefusesBeforeClose(t *testing.T) {
	for _, tc := range []struct {
		name   string
		mutate func(*testing.T, *nativeReopenFixture)
	}{
		{name: "changed pid", mutate: func(t *testing.T, f *nativeReopenFixture) {
			rewriteReopenGet(t, f, reopenRecord("t7", reopenOldPID+1, f.policy, filepath.Join(f.sd, "omp-events", reopenOldGen, "observer-v1.ts"), "idle"))
		}},
		{name: "broken session history", mutate: func(t *testing.T, f *nativeReopenFixture) {
			bad := ompevents.Record{V: 1, Type: "session_switch", PID: reopenOldPID,
				Session: reopenNewSession, Terminal: "t7", Generation: reopenOldGen,
				TS: 200, Prev: "00000000-0000-0000-0000-000000000000"}
			line, err := json.Marshal(bad)
			if err != nil {
				t.Fatal(err)
			}
			file, err := os.OpenFile(f.oldEvents, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
			if err != nil {
				t.Fatal(err)
			}
			_, _ = file.Write(append(line, '\n'))
			_ = file.Close()
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newNativeReopenFixture(t, false)
			tc.mutate(t, f)
			code, out, stderr := f.run(t, "reopen", "worker")
			if code != 2 || out != "" || !strings.Contains(stderr, "no exact managed native OMP identity") {
				t.Fatalf("code=%d stdout=%q stderr=%q, want pre-close refusal", code, out, stderr)
			}
			assertNoClose(t, f.reopenHcFixture)
			if _, err := os.Stat(f.oldEvents); err != nil {
				t.Fatalf("old evidence removed: %v", err)
			}
		})
	}
}

func rewriteReopenGet(t *testing.T, f *nativeReopenFixture, record string) {
	t.Helper()
	cfgPath := filepath.Join(f.bin, "hc.json")
	data, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	var cfg struct {
		Log   string         `json:"log"`
		Rules []fakecli.Rule `json:"rules"`
	}
	if json.Unmarshal(data, &cfg) != nil {
		t.Fatal("bad hc config")
	}
	for i := range cfg.Rules {
		if len(cfg.Rules[i].Argv) > 1 && cfg.Rules[i].Argv[0] == "get" && cfg.Rules[i].Argv[1] == "t7" {
			cfg.Rules[i].Stdout = record
		}
	}
	out, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cfgPath, out, 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestReopenHcManagedOMPLockHeldByOther(t *testing.T) {
	f := newNativeReopenFixture(t, false)
	unlock, err := core.TryLockWorkerLifecycle(f.sd, "worker")
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()
	code, out, stderr := f.run(t, "reopen", "worker")
	if code != 4 || out != "" {
		t.Fatalf("code=%d stdout=%q stderr=%q, want busy refusal", code, out, stderr)
	}
	assertNoClose(t, f.reopenHcFixture)
}

func TestReopenHcManagedOMPWithOpeningReceipt(t *testing.T) {
	skipUnlessManagedOMPEvidence(t)
	for _, tc := range []struct {
		name     string
		switched bool
	}{
		{name: "anchored receipt"},
		{name: "receipt survives native /new", switched: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newNativeReopenFixture(t, tc.switched)
			f.writeRow(t, reopenPolicyReceipt(f.policy, "ask", reopenOldSession))
			code, out, stderr := f.run(t, "reopen", "worker")
			if code != 0 {
				t.Fatalf("code=%d stdout=%q stderr=%q", code, out, stderr)
			}
			if !strings.Contains(out, `"pane_id":"t2"`) || !strings.Contains(out, `"status":"ready"`) {
				t.Fatalf("reopen result=%s", out)
			}
			if _, err := os.Stat(f.rpcRequest); err != nil {
				t.Fatalf("no replacement: %v", err)
			}
		})
	}
}

func TestReopenHcManagedOMPRejectsWrongReceipt(t *testing.T) {
	f := newNativeReopenFixture(t, false)
	f.writeRow(t, reopenPolicyReceipt(f.policy, "ask", reopenNewSession))
	code, out, stderr := f.run(t, "reopen", "worker")
	if code != 2 || out != "" || !strings.Contains(stderr, "no exact managed native OMP identity") {
		t.Fatalf("code=%d stdout=%q stderr=%q, want receipt refusal", code, out, stderr)
	}
	assertNoClose(t, f.reopenHcFixture)
}

func TestReopenHcManagedOMPRefusesIdentityDriftDuringPreflight(t *testing.T) {
	skipUnlessManagedOMPEvidence(t)
	f := newNativeReopenFixture(t, false)
	healthy := reopenRecord("t7", reopenOldPID, f.policy,
		filepath.Join(f.sd, "omp-events", reopenOldGen, "observer-v1.ts"), "idle")
	drifted := reopenRecord("t7", reopenOldPID+7, f.policy,
		filepath.Join(f.sd, "omp-events", reopenOldGen, "observer-v1.ts"), "idle")
	rewriteReopenT7Gets(t, f, []fakecli.Rule{
		{Argv: []string{"get", "t7", "--json"}, Call: 1, Stdout: healthy},
		{Argv: []string{"get", "t7", "--json"}, Call: 2, Stdout: drifted},
		{Argv: []string{"get", "t7", "--json"}, Stdout: healthy},
	})
	code, out, stderr := f.run(t, "reopen", "worker")
	if code != 2 || out != "" || !strings.Contains(stderr, "identity changed before close") {
		t.Fatalf("code=%d stdout=%q stderr=%q, want boundary refusal", code, out, stderr)
	}
	assertNoClose(t, f.reopenHcFixture)
}

func TestReopenHcManagedOMPInvalidModelPreflight(t *testing.T) {
	skipUnlessManagedOMPEvidence(t)
	f := newNativeReopenFixture(t, false)
	code, out, stderr := f.run(t, "reopen", "worker", "--model", "not-a-provider-model")
	if code != 2 || out != "" {
		t.Fatalf("code=%d stdout=%q stderr=%q, want model preflight refusal", code, out, stderr)
	}
	if !strings.Contains(stderr, "model") {
		t.Fatalf("diagnosis does not name replacement model: %q", stderr)
	}
	assertNoClose(t, f.reopenHcFixture)
}

func rewriteReopenT7Gets(t *testing.T, f *nativeReopenFixture, gets []fakecli.Rule) {
	t.Helper()
	cfgPath := filepath.Join(f.bin, "hc.json")
	data, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	var cfg struct {
		Log   string         `json:"log"`
		Rules []fakecli.Rule `json:"rules"`
	}
	if json.Unmarshal(data, &cfg) != nil {
		t.Fatal("bad hc config")
	}
	kept := make([]fakecli.Rule, 0, len(cfg.Rules))
	for _, rule := range cfg.Rules {
		if len(rule.Argv) > 1 && rule.Argv[0] == "get" && rule.Argv[1] == "t7" {
			continue
		}
		kept = append(kept, rule)
	}
	cfg.Rules = append(kept, gets...)
	out, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cfgPath, out, 0o600); err != nil {
		t.Fatal(err)
	}
}

// TestReopenHcManagedOMPReplacementHoldsOnSetupSavedFrame proves the reopen
// replacement inherits the fresh managed start's admission rule (GitHub #62
// review F1): the replacement launch's first visible read answers the
// captured setup-saved transition frame — ordinary output with no composer
// — so the reopen spawn half must hold on it instead of reporting ready,
// and only the settled editor frame that follows completes the
// replacement. Without the inherited rule the first frame alone would
// report the replacement ready.
func TestReopenHcManagedOMPReplacementHoldsOnSetupSavedFrame(t *testing.T) {
	skipUnlessManagedOMPEvidence(t)
	setupSaved := ompCapturedScreen(t, "omp-setupsaved.txt")
	f := newNativeReopenFixture(t, false)
	rule := ompScreenReadAt(reopenNewAddress, setupSaved)
	rule.Call = 1
	cfgPath := filepath.Join(f.bin, "hc.json")
	data, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	var cfg struct {
		Log   string         `json:"log"`
		Rules []fakecli.Rule `json:"rules"`
	}
	if json.Unmarshal(data, &cfg) != nil {
		t.Fatal("bad hc config")
	}
	cfg.Rules = append([]fakecli.Rule{rule}, cfg.Rules...)
	body, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cfgPath, body, 0o600); err != nil {
		t.Fatal(err)
	}
	code, out, stderr := f.run(t, "reopen", "worker")
	if code != 0 {
		t.Fatalf("code=%d stdout=%q stderr=%q, want the replacement ready after the editor drew", code, out, stderr)
	}
	if !strings.Contains(out, `"pane_id":"t2"`) || !strings.Contains(out, `"status":"ready"`) {
		t.Fatalf("reopen result=%s", out)
	}
	reads := 0
	for _, c := range reopenCalls(t, f.reopenHcFixture) {
		if len(c.Argv) >= 2 && c.Argv[0] == "read" && c.Argv[1] == reopenNewAddress {
			reads++
		}
	}
	if reads < 2 {
		t.Fatalf("reads=%d, want the setup-saved frame held before the replacement's editor verified", reads)
	}
}
