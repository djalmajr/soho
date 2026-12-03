package spawn

// Issue 565 consumer proofs through the fake Core: an mcp=none crush worker
// starts with exactly the profile argv (approval flag, private --data-dir,
// no run-syntax model or effort flag anywhere), the two CRUSH_GLOBAL_* env
// overrides and the crush profile label; every refusal happens before
// terminal.run; the legacy transport opens no pane. The readiness record
// self-reports app=crush, the identity the backend qualifies.

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/testutil/fakecli"
)

func crushSpawnRecord(state string) string {
	return fmt.Sprintf(`{"address":"t7","name":"worker","state":"live","reported":true,"parent":"t1","created_ms":1795828533311,"labels":{"soho.session":"sX","soho.launch_profile":"crush-native-v1"},"status":{"state":%q,"app":"crush"},"pid":54449}`, state)
}

// crushSpawnFixture is the hc fixture with the system config layer pointed
// out of the way and the fake hc answering the caller, the roster and the
// worker's readiness.
func crushSpawnFixture(t *testing.T, extraRules []fakecli.Rule) (cwd, bin, state string, env platform.Env, ctx *core.Config) {
	t.Helper()
	cwd, bin, state, env, ctx = hcSpawnFixture(t, "worker", "crush")
	crushUseTestSystemConfig(t, filepath.Join(t.TempDir(), "absent-crush.json"))
	rules := append(hcFixtureRules(), extraRules...)
	if _, err := fakecli.Install(t, bin, "hc", rules); err != nil {
		t.Fatal(err)
	}
	return cwd, bin, state, env, ctx
}

func argvTokens(params map[string]any) []string {
	raw, _ := params["argv"].([]any)
	out := make([]string, 0, len(raw))
	for _, token := range raw {
		out = append(out, fmt.Sprint(token))
	}
	return out
}

func TestSpawnCrushMcpNoneIsolatedStart(t *testing.T) {
	cwd, bin, state, env, ctx := crushSpawnFixture(t, []fakecli.Rule{
		{Argv: []string{"get", "t7", "--json"}, Stdout: crushSpawnRecord("idle")},
	})
	// Harness policy fixture: an inherited workspace data layer populated
	// with MCP settings sits in the worker's own directory. It must not
	// refuse (it is pinned over, not a project config), and a launch that
	// dropped the private --data-dir would read it.
	if err := os.MkdirAll(filepath.Join(cwd, ".crush"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cwd, ".crush", "crush.json"), []byte(`{"mcpServers":{"kept-by-crush":{}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	conn := newFakeSpawnRPCConn(rpcHelloSuccess + "\n" + rpcRunSuccess + "\n")
	out, _, calls := spawnHcWithConn(t, bin, []string{"worker", "--mcp", "none", "--model", "openai/gpt-5", "--effort", "medium"}, ctx, env, cwd, conn)
	assertHcOnlyReads(t, bin, calls)
	if !spawnJSONHasField(t, out.String(), `"launch_profile": "crush-native-v1"`) || !spawnJSONHasField(t, out.String(), `"status": "ready"`) {
		t.Fatalf("spawn result %s", out.String())
	}
	_, params := parseTerminalRunReq(t, conn.getWritten())
	tokens := argvTokens(params)
	exe := filepath.Join(bin, "crush")
	if runtime.GOOS == "windows" {
		exe += ".exe"
	}
	// The resolver may hand back the executable with the Windows casing of
	// the extension (.EXE): the comparison folds case only there, so argv
	// identity stays a per-token assertion on every platform.
	exeOK := len(tokens) > 0 && (tokens[0] == exe ||
		(runtime.GOOS == "windows" && strings.EqualFold(tokens[0], exe)))
	if len(tokens) != 4 || !exeOK || tokens[1] != "-y" || tokens[2] != "--data-dir" {
		t.Fatalf("argv %q want [%s -y --data-dir <ws>]", tokens, exe)
	}
	ws := tokens[3]
	if ws == filepath.Join(cwd, ".crush") || !filepath.IsAbs(ws) {
		t.Fatalf("--data-dir must be the private layer, not the inherited one: %q", ws)
	}
	for _, forbidden := range []string{"-m", "--model", "--reasoning-effort"} {
		for _, token := range tokens {
			if token == forbidden {
				t.Fatalf("run-syntax flag %s reached the interactive TUI: %q", forbidden, tokens)
			}
		}
	}
	envs, _ := params["env"].(map[string]any)
	configDir, _ := envs["CRUSH_GLOBAL_CONFIG"].(string)
	dataDir, _ := envs["CRUSH_GLOBAL_DATA"].(string)
	if configDir == "" || dataDir == "" {
		t.Fatalf("crush env pins missing: %v", envs)
	}
	base := filepath.Dir(ws)
	if configDir != filepath.Join(base, "config") || dataDir != filepath.Join(base, "data") {
		t.Fatalf("layer layout out of one base: ws=%q config=%q data=%q", ws, configDir, dataDir)
	}
	wantEnv := map[string]any{
		"SOHO_TRANSPORT":      "hc",
		"SOHO_REGISTRY_DIR":   filepath.Join(state, "sX"),
		"SOHO_AGENT":          "worker",
		"CRUSH_GLOBAL_CONFIG": configDir,
		"CRUSH_GLOBAL_DATA":   dataDir,
	}
	if !reflect.DeepEqual(envs, wantEnv) {
		t.Fatalf("env=%v want exactly %v", envs, wantEnv)
	}
	labels, _ := params["labels"].(map[string]any)
	if labels["soho.launch_profile"] != "crush-native-v1" {
		t.Fatalf("labels=%v", labels)
	}
	for _, dir := range []string{configDir, dataDir, ws} {
		info, err := os.Stat(dir)
		if err != nil || !info.IsDir() {
			t.Fatalf("isolated layer %s: %v", dir, err)
		}
	}
	pinBytes, err := os.ReadFile(filepath.Join(configDir, "crush.json"))
	if err != nil {
		t.Fatal(err)
	}
	var pin struct {
		Models map[string]map[string]string `json:"models"`
	}
	if err := json.Unmarshal(pinBytes, &pin); err != nil {
		t.Fatalf("pin %s: %v", pinBytes, err)
	}
	large := pin.Models["large"]
	if large["model"] != "gpt-5" || large["provider"] != "openai" || large["reasoning_effort"] != "medium" {
		t.Fatalf("pin %s", pinBytes)
	}
}

func TestSpawnCrushDefaultRoleEffortLaunchesUnpinned(t *testing.T) {
	// The smoke regression: the shipped role file carries an effort for
	// another assistant (xhigh). A plain spawn without --model/--effort
	// must start, isolated, without a pin and with a warning.
	cwd, bin, _, env, ctx := crushSpawnFixture(t, []fakecli.Rule{
		{Argv: []string{"get", "t7", "--json"}, Stdout: crushSpawnRecord("idle")},
	})
	if err := os.WriteFile(filepath.Join(filepath.Dir(cwd), "roles", "worker.md"), []byte("---\nkind: crush\neffort: xhigh\n---\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	conn := newFakeSpawnRPCConn(rpcHelloSuccess + "\n" + rpcRunSuccess + "\n")
	_, stderr, calls := spawnHcWithConn(t, bin, []string{"worker", "--mcp", "none"}, ctx, env, cwd, conn)
	assertHcOnlyReads(t, bin, calls)
	if !strings.Contains(stderr.String(), "inherited SoHo default") {
		t.Fatalf("stderr must note the unpinned inherited effort: %s", stderr.String())
	}
	_, params := parseTerminalRunReq(t, conn.getWritten())
	tokens := argvTokens(params)
	if len(tokens) != 4 || tokens[2] != "--data-dir" {
		t.Fatalf("isolation must survive an unpinned selection: %q", tokens)
	}
	envs, _ := params["env"].(map[string]any)
	configDir, _ := envs["CRUSH_GLOBAL_CONFIG"].(string)
	if _, err := os.Stat(filepath.Join(configDir, "crush.json")); !os.IsNotExist(err) {
		t.Fatalf("no pin file for an inexpressible inherited effort: %v", err)
	}
}

func TestSpawnCrushRefusesBeforeStart(t *testing.T) {
	for _, tc := range []struct {
		name    string
		plant   func(t *testing.T, cwd string)
		argv    []string
		wantErr string
	}{
		{name: "project config", plant: func(t *testing.T, cwd string) {
			if err := os.WriteFile(filepath.Join(cwd, ".crush.json"), []byte("{}"), 0o600); err != nil {
				t.Fatal(err)
			}
		}, argv: []string{"worker", "--mcp", "none"}, wantErr: "project config .crush.json"},
		{name: "mcp list", argv: []string{"worker", "--mcp", "context7"}, wantErr: "name list"},
		{name: "explicit model on inherit", argv: []string{"worker", "--mcp", "inherit", "--model", "openai/gpt-5"}, wantErr: "requires mcp=none"},
		{name: "explicit effort on inherit", argv: []string{"worker", "--mcp", "inherit", "--effort", "low"}, wantErr: "requires mcp=none"},
		{name: "explicit effort without model", argv: []string{"worker", "--mcp", "none", "--effort", "low"}, wantErr: "every other combination is refused"},
		{name: "explicit xhigh effort", argv: []string{"worker", "--mcp", "none", "--model", "openai/gpt-5", "--effort", "xhigh"}, wantErr: "every other combination is refused"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cwd, bin, _, env, ctx := crushSpawnFixture(t, nil)
			if tc.plant != nil {
				tc.plant(t, cwd)
			}
			conn := newFakeSpawnRPCConn(rpcHelloSuccess + "\n" + rpcRunSuccess + "\n")
			exit, _, stderr, calls := spawnHcExitWithConn(t, bin, tc.argv, ctx, env, cwd, conn)
			assertHcOnlyReads(t, bin, calls)
			if exit == nil || exit.Code != 2 {
				t.Fatalf("exit=%+v stderr=%s", exit, stderr.String())
			}
			if !strings.Contains(exit.Msg, tc.wantErr) {
				t.Fatalf("exit msg %q want %q", exit.Msg, tc.wantErr)
			}
			// Refusal before the child: no terminal.run was ever written.
			if strings.Contains(string(conn.getWritten()), "terminal.run") {
				t.Fatalf("refusal launched a terminal: %s", conn.getWritten())
			}
		})
	}
}

func TestSpawnCrushSystemConfigRefusesBeforeStart(t *testing.T) {
	cwd, bin, _, env, ctx := crushSpawnFixture(t, nil)
	systemPath := filepath.Join(t.TempDir(), "etc", "crush", "crush.json")
	crushUseTestSystemConfig(t, systemPath)
	if err := os.MkdirAll(filepath.Dir(systemPath), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(systemPath, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	conn := newFakeSpawnRPCConn(rpcHelloSuccess + "\n" + rpcRunSuccess + "\n")
	exit, _, stderr, calls := spawnHcExitWithConn(t, bin, []string{"worker", "--mcp", "none"}, ctx, env, cwd, conn)
	assertHcOnlyReads(t, bin, calls)
	if exit == nil || exit.Code != 2 || !strings.Contains(exit.Msg, "system config") {
		t.Fatalf("exit=%+v stderr=%s", exit, stderr.String())
	}
	if strings.Contains(string(conn.getWritten()), "terminal.run") {
		t.Fatal("system config refusal still issued terminal.run")
	}
}

func TestSpawnCrushLegacyOpensNoPane(t *testing.T) {
	cwd, bin, _, env, ctx := crushSpawnFixture(t, nil)
	env["SOHO_TRANSPORT"] = "herdr"
	conn := newFakeSpawnRPCConn(rpcHelloSuccess + "\n" + rpcRunSuccess + "\n")
	exit, _, stderr, _ := spawnHcExitWithConn(t, bin, []string{"worker", "--mcp", "none"}, ctx, env, cwd, conn)
	if exit == nil || exit.Code != 2 || !strings.Contains(exit.Msg, "transport=hc") {
		t.Fatalf("exit=%+v stderr=%s", exit, stderr.String())
	}
	if strings.Contains(string(conn.getWritten()), "terminal.run") {
		t.Fatal("legacy refusal issued terminal.run")
	}
	// No pane work: the refusal may read state (pane current) but must
	// never split, open or focus a pane on an unverified contract.
	if herdrCalls, err := fakecli.ReadCalls(filepath.Join(bin, "herdr.calls.jsonl")); err == nil {
		for _, c := range herdrCalls {
			joined := strings.Join(c.Argv, " ")
			if strings.Contains(joined, "split") || strings.Contains(joined, "new") || strings.Contains(joined, "focus") {
				t.Fatalf("legacy crush refusal opened pane work: %v", c.Argv)
			}
		}
	}
	_ = filepath.Join
}

func TestSpawnCrushRosterCarriesNativeProfile(t *testing.T) {
	cwd, bin, state, env, ctx := crushSpawnFixture(t, []fakecli.Rule{
		{Argv: []string{"get", "t7", "--json"}, Stdout: crushSpawnRecord("idle")},
	})
	conn := newFakeSpawnRPCConn(rpcHelloSuccess + "\n" + rpcRunSuccess + "\n")
	spawnHcWithConn(t, bin, []string{"worker", "--mcp", "inherit"}, ctx, env, cwd, conn)
	row := rosterRow(t, state, "sX")
	if row[2] != "crush" {
		t.Fatalf("roster kind %q", row[2])
	}
	// The returned address is the pane column; the mcp column records the
	// inherit choice the bare profile rode; approvals keep the auto default
	// crush maps to -y.
	if row[1] != "t7" {
		t.Fatalf("roster pane column %q", row[1])
	}
	if row[15] != "inherit" {
		t.Fatalf("roster mcp column %q", row[15])
	}
	if row[9] != "auto" {
		t.Fatalf("roster approvals column %q", row[9])
	}
}
