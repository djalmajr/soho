package cli

// Native reopen under hc: the CLI's own fake-hc runner (fakecli on PATH with
// SOHO_FAKECLI_CONFIG) serves the read/close/send calls and a Go RPC bridge
// answers terminal.run. The binary is re-executed as `hc connect --json`, so
// this init runs before fakecli's dispatcher and speaks the real handshake.
import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/ompevents"
	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/taskreport"
	"github.com/djalmajr/soho/internal/testutil"
	"github.com/djalmajr/soho/internal/testutil/fakecli"
	"github.com/djalmajr/soho/internal/workerexit"
)

func init() {
	frame := os.Getenv("SOHO_REOPEN_RPC_FRAME")
	request := os.Getenv("SOHO_REOPEN_RPC_REQUEST")
	if frame == "" || request == "" || len(os.Args) != 3 || os.Args[1] != "connect" || os.Args[2] != "--json" {
		return
	}
	decoder := json.NewDecoder(os.Stdin)
	var hello struct {
		Method string `json:"method"`
	}
	if decoder.Decode(&hello) != nil || hello.Method != "hello" {
		os.Exit(90)
	}
	fmt.Fprintln(os.Stdout, `{"jsonrpc":"2.0","id":1,"result":{"generation":1}}`)
	var run map[string]any
	if decoder.Decode(&run) != nil || run["method"] != "terminal.run" {
		os.Exit(91)
	}
	data, err := json.Marshal(run)
	if err != nil || os.WriteFile(request, data, 0o600) != nil {
		os.Exit(92)
	}
	// A managed Claude/Grok launch writes its private receipt at the
	// terminal.run seam from the root this launch placed in the wrapper argv.
	if strings.Contains(string(data), workerexit.Mode) {
		seedReopenWorkerExitReceipt(string(data), os.Getenv("SOHO_REOPEN_RPC_FRAME"))
	}
	// A managed native OMP replacement needs its anchored opening record at
	// the terminal.run seam. The state path and session are passed explicitly
	// by the fixture; no other command or environment is read.
	if stateDir, session := os.Getenv("SOHO_REOPEN_OMP_STATE"), os.Getenv("SOHO_REOPEN_OMP_SESSION"); stateDir != "" && session != "" {
		if binding, err := os.ReadFile(filepath.Join(stateDir, "omp-events", "worker.json")); err == nil {
			var bound ompevents.LaunchState
			if json.Unmarshal(binding, &bound) == nil && bound.EventFile != "" {
				pid, _ := strconv.ParseInt(os.Getenv("SOHO_REOPEN_OMP_PID"), 10, 64)
				rec := ompevents.Record{V: 1, Type: "session_start", PID: pid, Session: session,
					Terminal: os.Getenv("SOHO_REOPEN_OMP_TERMINAL"), Generation: bound.Generation, TS: 100}
				if line, err := json.Marshal(rec); err == nil {
					_ = os.WriteFile(bound.EventFile, append(line, '\n'), 0o600)
				}
			}
		}
	}
	fmt.Fprintln(os.Stdout, frame)
	os.Exit(0)
}

func reopenWorkerExitRecordAt(address, state, app string) string {
	return fmt.Sprintf(`{"address":%q,"name":"worker","state":"live","reported":true,"parent":"t1","created_ms":1795828533311,"labels":{"soho.session":"sX"},"status":{"state":%q,"app":%q},"pid":54449}`, address, state, app)
}

func reopenWorkerExitRecord(state, app string) string {
	return reopenWorkerExitRecordAt("t7", state, app)
}

func seedReopenWorkerExitReceipt(payload, frameLine string) {
	terminal := "t7"
	var frame map[string]any
	if json.Unmarshal([]byte(frameLine), &frame) == nil {
		if result, ok := frame["result"].(map[string]any); ok {
			if address, ok := result["address"].(string); ok && address != "" {
				terminal = address
			}
		}
	}
	first := strings.SplitN(payload, "\n", 2)[0]
	var envelope map[string]any
	if json.Unmarshal([]byte(first), &envelope) != nil {
		return
	}
	params, _ := envelope["params"].(map[string]any)
	argv, _ := params["argv"].([]any)
	tokens := make([]string, 0, len(argv))
	for _, token := range argv {
		tokens = append(tokens, fmt.Sprint(token))
	}
	for i, token := range tokens {
		if token != workerexit.Mode || i+3 >= len(tokens) || tokens[i+1] != "--root" {
			continue
		}
		receipt := workerexit.Receipt{Version: workerexit.Version, Identity: workerexit.Identity{
			Terminal: terminal, Nonce: "0123456789abcdef0123456789abcdef",
			SupervisorPID: 54449, ChildPID: 54450,
		}}
		body, err := json.Marshal(receipt)
		if err == nil {
			_ = os.WriteFile(filepath.Join(tokens[i+2], workerexit.ReceiptFile), append(body, '\n'), 0o600)
		}
		// The spawn under test created this root; list it so the fixture's
		// cleanup removes it.
		// The fixture creates the list in its root, the fake's working
		// directory; the fake only appends to a list that already exists, so
		// it reads nothing from the environment outside the test boundary.
		if _, err := os.Stat(reopenWxRootsFile); err == nil {
			if f, err := os.OpenFile(reopenWxRootsFile, os.O_APPEND|os.O_WRONLY, 0o600); err == nil {
				fmt.Fprintln(f, tokens[i+2])
				_ = f.Close()
			}
		}
		return
	}
}

// reopenWxRootsFile lists, in the fixture root, the worker-exit roots the
// spawn under test created, so the fixture's cleanup removes them.
const reopenWxRootsFile = "wx-roots.txt"

type reopenHcFixture struct {
	root, cwd, state, sd, bin, rpcRequest string
	env                                   platform.Env
}

func newReopenHcFixture(t *testing.T) *reopenHcFixture {
	t.Helper()
	t.Setenv("SOHO_WORKEREXIT_TEST_PREFIX", "wx-test-")
	root := t.TempDir()
	cwd, state, bin, roles := filepath.Join(root, "repo"), filepath.Join(root, "state"), filepath.Join(root, "bin"), filepath.Join(root, "roles")
	sd, home, conf := filepath.Join(state, "sX"), filepath.Join(root, "home"), filepath.Join(root, "conf")
	for _, dir := range []string{cwd, state, sd, bin, roles, home, conf, filepath.Join(sd, "wait"), filepath.Join(sd, "briefs"), filepath.Join(sd, "reports")} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	t.Chdir(root)
	if err := os.WriteFile(filepath.Join(roles, "implementer.md"), []byte("---\n---\nRole body.\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	row := strings.Join([]string{"worker", "t7", "codex", "implementer", "openai", "1", cwd, "now", "gpt-5", "ask", "implementer", "", "", "--no-daemon", "high"}, "\t")
	if err := os.WriteFile(filepath.Join(sd, "agents.tsv"), []byte("# header\n"+row+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	base := "worker-20261119T210000"
	composed := filepath.Join(sd, "briefs", base+".md")
	if err := os.WriteFile(composed, []byte("# Role: implementer\n\n# Brief\n\n# Goal\n\nRedispatch this brief.\n\n# Report contract\n\nwrite it\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	report := filepath.Join(sd, "reports", base+".md")
	if err := os.WriteFile(report, []byte("# done\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(core.LastReportPath(sd, "worker"), []byte(report+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	pointer := fmt.Sprintf(`{"version":1,"task_report":%q,"current":%q,"history":[]}`, filepath.Join(sd, "reports", base+".current.md"), report)
	if err := os.WriteFile(taskreport.TaskReportPointerPath(sd, "worker"), []byte(pointer+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	rules := []fakecli.Rule{
		{Argv: []string{"get", "t1", "--json"}, Stdout: `{"address":"t1","state":"live","labels":{"soho.session":"sX"}}`},
		{Argv: []string{"get", "worker", "--json"}, Stdout: `{"address":"t7","name":"worker","state":"live","turn":5,"reported":true,"status":{"state":"idle"}}`},
		{Argv: []string{"get", "t7", "--json"}, Stdout: reopenWorkerExitRecord("idle", "claude")},
		{Argv: []string{"kill", "t7", "--json"}, Stdout: `{"address":"t7","state":"finished"}`},
		{Argv: []string{"rm", "t7", "--json"}, Stdout: `{"removed":"t7"}`},
		{Argv: []string{"ls", "--label", "soho.session=sX", "--json"}, Stdout: `{"terminals":[]}`},
		{Argv: []string{"read", "t7", "--lines", "0", "--json"}, Stdout: `{"text":"ready\n"}`},
	}
	rules = append(rules, guardProbeRules()...)
	rules = append(rules, fakecli.Rule{Argv: []string{"send"}, ArgvPrefix: true, Stdout: `{"result":{"submitted":true}}`})
	if _, err := fakecli.Install(t, bin, "hc", rules); err != nil {
		t.Fatal(err)
	}
	if _, err := fakecli.Install(t, bin, "herdr", []fakecli.Rule{{AnyArgs: true, Code: 99, Stderr: "legacy transport must not be called"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := fakecli.Install(t, bin, "claude", nil); err != nil {
		t.Fatal(err)
	}
	rpcRequest := filepath.Join(root, "rpc-request.json")
	wxRoots := filepath.Join(root, reopenWxRootsFile)
	if err := os.WriteFile(wxRoots, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		data, err := os.ReadFile(wxRoots)
		if err != nil {
			t.Errorf("expected fixture root list %s: %v", wxRoots, err)
			return
		}
		for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
			line = strings.TrimSpace(line)
			if line == "" {
				continue
			}
			if err := removeWxRootIfFixture(line); err != nil {
				t.Errorf("fixture root %s: %v", line, err)
				continue
			}
			if _, err := os.Lstat(line); err == nil {
				t.Errorf("fixture root %s still exists after cleanup", line)
			} else if !errors.Is(err, os.ErrNotExist) {
				t.Errorf("fixture root %s: %v", line, err)
			}
		}
	})
	env := platform.Env{
		"PATH": bin, "HOME": home, "USERPROFILE": home, "XDG_CONFIG_HOME": conf,
		"TMPDIR": root, "SOHO_FAKECLI_CONFIG": bin, "SOHO_DIR": state,
		"GORACE":         fakecli.RaceOptions([]string{"GORACE=" + testutil.HostRaceOptions()}),
		"SOHO_TRANSPORT": "hc", "HC_TERMINAL_ID": "t1", "SOHO_LANES": "off",
		"SOHO_ROLES": roles, "SOHO_PROMPT_CHECK_SECONDS": "0", "SOHO_WAIT_POLL_MS": "50",
		"SOHO_WORKEREXIT_TEST_PREFIX": "wx-test-",
		"SOHO_REOPEN_RPC_FRAME":       `{"jsonrpc":"2.0","id":2,"result":{"address":"t7"}}`,
		"SOHO_REOPEN_RPC_REQUEST":     rpcRequest,
	}
	return &reopenHcFixture{root: root, cwd: cwd, state: state, sd: sd, bin: bin, rpcRequest: rpcRequest, env: env}
}

func (f *reopenHcFixture) run(t *testing.T, args ...string) (int, string, string) {
	t.Helper()
	oldOut, oldErr := platform.Stdout, platform.Stderr
	var out, stderr bytes.Buffer
	platform.Stdout, platform.Stderr = &out, &stderr
	code := Run(args, f.env)
	platform.Stdout, platform.Stderr = oldOut, oldErr
	return code, out.String(), stderr.String()
}

func TestReopenRunsReleaseSpawnAndRedispatchUnderHc(t *testing.T) {
	f := newReopenHcFixture(t)
	code, out, errText := f.run(t, "reopen", "worker", "--kind", "claude", "--redispatch")
	if code != 0 {
		t.Fatalf("exit=%d stdout=%q stderr=%q", code, out, errText)
	}
	if strings.Contains(errText, hcRefusalLine) {
		t.Fatalf("the hc entry guard refused reopen: %q", errText)
	}
	for _, want := range []string{`"name": "worker"`, `"kind": "claude"`, `"created_pane": true`} {
		if !spawnJSONHasFieldCLI(t, out, want) {
			t.Fatalf("spawn output=%q, missing %s", out, want)
		}
	}
	lines := strings.Split(strings.TrimSuffix(out, "\n"), "\n")
	if len(lines) != 2 || !strings.Contains(lines[0], `"created_pane":true`) || !strings.Contains(lines[1], `"agent":"worker"`) {
		t.Fatalf("the dispatch JSON did not follow the one-line spawn JSON: %q", out)
	}
	want := "soho: reopen: 'worker' was a codex worker; its native args are not passed to claude\n"
	// Windows workers run without the worker-exit supervisor (SOH-549), so
	// the spawn allocates no root there and only the other platforms record one.
	if runtime.GOOS != "windows" {
		rootsData, err := os.ReadFile(filepath.Join(f.root, reopenWxRootsFile))
		if err != nil {
			t.Fatalf("expected %s after reopen spawn: %v", reopenWxRootsFile, err)
		}
		if strings.TrimSpace(string(rootsData)) == "" {
			t.Fatal("reopen fake recorded no worker-exit roots in " + reopenWxRootsFile)
		}
		for _, line := range strings.Split(strings.TrimSpace(string(rootsData)), "\n") {
			if line = strings.TrimSpace(line); line != "" && !strings.HasPrefix(line, "/tmp/wx-test-") {
				t.Fatalf("reopen root %s is not a /tmp/wx-test-* fixture root", line)
			}
		}
	}
	if strings.Count(errText, want) != 1 {
		t.Fatalf("stderr=%q, want exactly one %q", errText, want)
	}
	calls, err := fakecli.ReadCalls(filepath.Join(f.bin, "hc.calls.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	verbs := []string{}
	for _, call := range calls {
		verbs = append(verbs, strings.Join(call.Argv, " "))
	}
	for _, want := range []string{"get worker --json", "kill t7 --json", "rm t7 --json", "ls --label soho.session=sX --json"} {
		if !strings.Contains(strings.Join(verbs, "\n"), want) {
			t.Fatalf("hc calls=%q, missing %s", verbs, want)
		}
	}
	sent := false
	for _, call := range calls {
		if len(call.Argv) >= 2 && call.Argv[0] == "send" && call.Argv[1] != "--help" {
			sent = true
		}
	}
	if !sent {
		t.Fatalf("no prompt was sent under hc: %q", verbs)
	}
	if _, err := os.Stat(filepath.Join(f.bin, "herdr.calls.jsonl")); err == nil {
		t.Fatal("a legacy herdr call was made under hc")
	}
	request, err := os.ReadFile(f.rpcRequest)
	if err != nil {
		t.Fatalf("no terminal.run request: %v", err)
	}
	run := string(request)
	if !strings.Contains(run, "terminal.run") || strings.Contains(run, "--no-daemon") {
		t.Fatalf("terminal.run request=%s", run)
	}
	roster, err := os.ReadFile(filepath.Join(f.sd, "agents.tsv"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(roster), "worker\tt7\tclaude\timplementer") {
		t.Fatalf("roster=%q", roster)
	}
}

func TestReopenHcFailedSpawnPrintsRecoveryCommands(t *testing.T) {
	for _, tc := range []struct {
		name       string
		redispatch bool
	}{
		{"without redispatch", false},
		{"with redispatch", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newReopenHcFixture(t)
			f.env["SOHO_REOPEN_RPC_FRAME"] = `{"jsonrpc":"2.0","id":2,"error":{"code":-32000,"message":"start_failed","data":{"kind":"internal"}}}`
			args := []string{"reopen", "worker", "--kind", "claude"}
			if tc.redispatch {
				args = append(args, "--redispatch")
			}
			code, out, errText := f.run(t, args...)
			if code == 0 {
				t.Fatalf("a failed spawn returned 0: stdout=%q stderr=%q", out, errText)
			}
			want := "soho: reopen: to recover, run: soho spawn implementer --name worker --fresh --kind claude --cwd " + reopenShellQuote(f.cwd) + " --effort high\n"
			if !strings.Contains(errText, want) {
				t.Fatalf("stderr=%q, want the literal recovery line %q", errText, want)
			}
			if !tc.redispatch {
				if strings.Contains(errText, "then run: soho dispatch") {
					t.Fatalf("stderr=%q, want no dispatch recovery line", errText)
				}
			} else {
				dispatchPath := filepath.Join(f.sd, "briefs", "worker-20261119T210000.md")
				dispatchWant := "soho: reopen: then run: soho dispatch worker " + reopenShellQuote(dispatchPath) + "\n"
				if strings.Count(errText, dispatchWant) != 1 {
					t.Fatalf("stderr=%q, want exactly one %q", errText, dispatchWant)
				}
				if body, err := os.ReadFile(dispatchPath); err != nil || !strings.Contains(string(body), "Redispatch this brief.") {
					t.Fatalf("the printed brief path is not usable: %q err=%v", body, err)
				}
			}
			calls, err := fakecli.ReadCalls(filepath.Join(f.bin, "hc.calls.jsonl"))
			if err != nil {
				t.Fatal(err)
			}
			killed := false
			for _, call := range calls {
				if len(call.Argv) >= 2 && call.Argv[0] == "kill" {
					killed = true
				}
			}
			if !killed {
				t.Fatalf("the recovery lines printed without an hc close: %q", calls)
			}
			if _, err := os.Stat(filepath.Join(f.bin, "herdr.calls.jsonl")); err == nil {
				t.Fatal("a legacy herdr call was made under hc")
			}
		})
	}
}

func TestReopenStaysRefusedUnderNowriteOnHc(t *testing.T) {
	f := newReopenHcFixture(t)
	f.env["SOHO_NOWRITE"] = "1"
	before, err := os.ReadFile(filepath.Join(f.sd, "agents.tsv"))
	if err != nil {
		t.Fatal(err)
	}
	code, out, errText := f.run(t, "reopen", "worker", "--kind", "claude", "--redispatch")
	if code != 2 || out != "" || !strings.Contains(errText, "SOHO_NOWRITE=1 is read-only") {
		t.Fatalf("exit=%d stdout=%q stderr=%q", code, out, errText)
	}
	if strings.Contains(errText, hcRefusalLine) {
		t.Fatalf("the refusal came from the hc guard, not NOWRITE: %q", errText)
	}
	after, err := os.ReadFile(filepath.Join(f.sd, "agents.tsv"))
	if err != nil || !bytes.Equal(before, after) {
		t.Fatalf("NOWRITE changed the roster: before=%q after=%q err=%v", before, after, err)
	}
	if calls, err := fakecli.ReadCalls(filepath.Join(f.bin, "hc.calls.jsonl")); err == nil {
		for _, call := range calls {
			if len(call.Argv) > 0 && call.Argv[0] != "get" {
				t.Fatalf("NOWRITE reached a mutating hc call: %q", calls)
			}
		}
	}
	if _, err := os.Stat(f.rpcRequest); !os.IsNotExist(err) {
		t.Fatalf("NOWRITE started a worker: %v", err)
	}
}

func TestReopenHcOMPRefusesBeforeClosingWorker(t *testing.T) {
	for _, tc := range []struct {
		name, current string
		options       []string
	}{
		{name: "replace_omp", current: "omp", options: []string{"--kind", "claude", "--force"}},
		{name: "convert_to_omp", current: "codex", options: []string{"--kind", "omp", "--model", "fixture/model", "--force"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newReopenHcFixture(t)
			roster := filepath.Join(f.sd, "agents.tsv")
			fields := strings.Split(core.RosterLine(f.sd, "worker"), "\t")
			fields[2] = tc.current
			if tc.current == "omp" {
				fields[8], fields[13] = "fixture/model", ""
				fields = append(fields, "inherit")
			}
			before := []byte("# header\n" + strings.Join(fields, "\t") + "\n")
			if err := os.WriteFile(roster, before, 0o600); err != nil {
				t.Fatal(err)
			}
			pointer := taskreport.TaskReportPointerPath(f.sd, "worker")
			task, err := os.ReadFile(pointer)
			if err != nil {
				t.Fatal(err)
			}

			args := append([]string{"reopen", "worker"}, tc.options...)
			code, out, stderr := f.run(t, args...)
			const want = "soho: reopen: native Core OMP workers cannot be reopened yet\n"
			if code != 2 || out != "" || stderr != want {
				t.Fatalf("exit=%d stdout=%q stderr=%q", code, out, stderr)
			}
			for path, expected := range map[string][]byte{roster: before, pointer: task} {
				got, err := os.ReadFile(path)
				if err != nil || !bytes.Equal(got, expected) {
					t.Fatalf("refusal changed %s: %q (%v)", path, got, err)
				}
			}
			calls, err := fakecli.ReadCalls(filepath.Join(f.bin, "hc.calls.jsonl"))
			if err != nil && !os.IsNotExist(err) {
				t.Fatal(err)
			}
			for _, op := range []string{"kill", "rm", "connect", "send"} {
				if matches := hcCallIndexes(calls, []string{op}); len(matches) != 0 {
					t.Fatalf("refusal used %q: %#v", op, calls)
				}
			}
			if _, err := os.Stat(f.rpcRequest); !os.IsNotExist(err) {
				t.Fatalf("refusal reached terminal.run: %v", err)
			}
		})
	}
}
