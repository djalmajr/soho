package spawn

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/testutil/fakecli"
)

// readoptFixture builds a spawn fixture whose fake transport lists one
// released grok worker, build-2 in pane ws:p2, with the given live state,
// agent kind and cwd. The registry already holds the release row.
func readoptFixture(t *testing.T, liveState, agentKind, liveCwd string) spawnFixture {
	t.Helper()
	f := newSpawnFixture(t, nil)
	if liveCwd == "" {
		liveCwd = f.cwd
	}
	rules := append([]fakecli.Rule{}, freshSpawnRules()...)
	live := fmt.Sprintf(`{"result":{"agents":[{"name":"build-2","pane_id":"ws:p2","agent_status":%q,"agent":%q,"cwd":%q}]}}`, liveState, agentKind, liveCwd)
	for i := range rules {
		if len(rules[i].Argv) >= 2 && rules[i].Argv[0] == "agent" && rules[i].Argv[1] == "list" && !rules[i].ArgvPrefix {
			rules[i].Stdout = live
		}
	}
	rules = append(rules, fakecli.Rule{Argv: []string{"pane", "get", "ws:p2"}, Stdout: `{"result":{"pane":{"pane_id":"ws:p2"}}}`})
	installHerdrRules(t, f, rules)
	configureSpawnFixture(t, &f)
	f.env["HERDR_PANE_ID"] = "p1"
	f.roster(t)
	writeReleasedPanesFixture(t, &f, "build-2\tws:p2\tgrok\t20261001T000000")
	return f
}

// installHerdrRules (re)installs the fake herdr with rules that depend on
// the fixture cwd, which newSpawnFixture only reveals after its own install.
func installHerdrRules(t *testing.T, f spawnFixture, rules []fakecli.Rule) {
	t.Helper()
	for _, name := range []string{"herdr", "herdr.exe"} {
		_ = os.Remove(filepath.Join(f.bin, name))
	}
	if _, err := fakecli.Install(t, f.bin, "herdr", rules); err != nil {
		t.Fatal(err)
	}
}

func releasedRegistryBody(t *testing.T, f spawnFixture) string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(f.state, "ws", "released-panes.tsv"))
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func assertNoTerminalOpened(t *testing.T, calls []fakecli.Call) {
	t.Helper()
	for _, call := range calls {
		if len(call.Argv) >= 2 && ((call.Argv[0] == "agent" && call.Argv[1] == "start") || (call.Argv[0] == "pane" && call.Argv[1] == "split")) {
			t.Fatalf("a terminal was opened: %v", call.Argv)
		}
	}
}

func TestSpawnReadoptReleasedWorkerReusesIdleTerminal(t *testing.T) {
	// E1: a worker released without --close, idle, same cwd and kind is
	// re-adopted by spawn --reuse --name: no terminal opened, roster row
	// back, registry row gone, JSON readopted:true, and the roster lookup
	// dispatch performs finds the worker again.
	f := readoptFixture(t, "idle", "grok", "")
	code, stdout, stderr, calls := runCmdSpawn(t, f, []string{"worker", "--reuse", "--name", "build-2"})
	if code != 0 {
		t.Fatalf("exit=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
	for _, want := range []string{`"name": "build-2"`, `"pane_id": "ws:p2"`, `"reused": true`, `"readopted": true`, `"status": "reused"`} {
		if !spawnJSONHasField(t, stdout, want) {
			t.Fatalf("missing %s in spawn JSON:\n%s", want, stdout)
		}
	}
	if strings.Contains(stdout, `"created_pane": true`) {
		t.Fatalf("a new pane was reported:\n%s", stdout)
	}
	assertNoTerminalOpened(t, calls)
	rows := rosterRowsOf(t, f)
	if len(rows) != 1 {
		t.Fatalf("roster rows=%v", rows)
	}
	fields := strings.Split(rows[0], "\t")
	if len(fields) < 16 || fields[0] != "build-2" || fields[1] != "ws:p2" || fields[2] != "grok" || fields[3] != "worker" || fields[6] != f.cwd {
		t.Fatalf("roster row does not re-adopt build-2 in its pane: %q", rows[0])
	}
	if body := releasedRegistryBody(t, f); strings.Contains(body, "build-2") {
		t.Fatalf("the registry row survived the re-adopt: %q", body)
	}
}

func rosterRowsOf(t *testing.T, f spawnFixture) []string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(f.state, "ws", "agents.tsv"))
	if err != nil {
		t.Fatal(err)
	}
	var rows []string
	for _, line := range strings.Split(string(raw), "\n") {
		if line != "" && !strings.HasPrefix(line, "#") {
			rows = append(rows, line)
		}
	}
	return rows
}

func TestSpawnReadoptRefusesBusyReleasedWorker(t *testing.T) {
	// E2: the released terminal is working -> exit 2 naming busy, nothing
	// opened, registry untouched.
	f := readoptFixture(t, "working", "grok", "")
	code, message, calls := runCmdSpawnExpectError(t, f, []string{"worker", "--reuse", "--name", "build-2"})
	if code != 2 {
		t.Fatalf("exit=%d message=%q", code, message)
	}
	want := "spawn: released worker 'build-2' cannot be re-adopted: busy; release it with --close or pick another name"
	if message != want {
		t.Fatalf("message=%q want %q", message, want)
	}
	assertNoTerminalOpened(t, calls)
	if body := releasedRegistryBody(t, f); !strings.Contains(body, "build-2") {
		t.Fatalf("the registry row was touched by the refusal: %q", body)
	}
	if rows := rosterRowsOf(t, f); len(rows) != 0 {
		t.Fatalf("a roster row was written by the refusal: %v", rows)
	}
}

func TestSpawnReadoptRefusesDifferentCwd(t *testing.T) {
	// E3: the live terminal runs in another directory -> exit 2 naming
	// both cwds.
	f := readoptFixture(t, "idle", "grok", "/tmp/readopt-elsewhere")
	code, message, calls := runCmdSpawnExpectError(t, f, []string{"worker", "--reuse", "--name", "build-2"})
	if code != 2 {
		t.Fatalf("exit=%d message=%q", code, message)
	}
	want := fmt.Sprintf("spawn: released worker 'build-2' cannot be re-adopted: cwd differs (/tmp/readopt-elsewhere vs %s); release it with --close or pick another name", f.cwd)
	if message != want {
		t.Fatalf("message=%q want %q", message, want)
	}
	assertNoTerminalOpened(t, calls)
	if body := releasedRegistryBody(t, f); !strings.Contains(body, "build-2") {
		t.Fatalf("the registry row was touched by the refusal: %q", body)
	}
}

func TestSpawnReadoptRefusesDifferentKind(t *testing.T) {
	// E4: the live terminal runs another kind -> exit 2 naming both kinds.
	f := readoptFixture(t, "idle", "codex", "")
	code, message, calls := runCmdSpawnExpectError(t, f, []string{"worker", "--reuse", "--name", "build-2"})
	if code != 2 {
		t.Fatalf("exit=%d message=%q", code, message)
	}
	want := "spawn: released worker 'build-2' cannot be re-adopted: kind differs (codex vs grok); release it with --close or pick another name"
	if message != want {
		t.Fatalf("message=%q want %q", message, want)
	}
	assertNoTerminalOpened(t, calls)
	if body := releasedRegistryBody(t, f); !strings.Contains(body, "build-2") {
		t.Fatalf("the registry row was touched by the refusal: %q", body)
	}
}

func TestSpawnReadoptRefusesTerminalOfAnotherParent(t *testing.T) {
	// E5 (native Core): the released terminal's parent is another terminal
	// -> exit 2 "not a child of this terminal"; a terminal of another
	// orchestrator is never adopted.
	cwd, bin, state, env, ctx := hcSpawnFixture(t, "worker", "grok")
	sessionDir := filepath.Join(state, "sX")
	if err := os.MkdirAll(sessionDir, 0o700); err != nil {
		t.Fatal(err)
	}
	all := fmt.Sprintf(`{"terminals":[{"address":"t7","name":"build-2","state":"live","parent":"t2","cwd":%q,"status":{"state":"idle","app":"grok"},"labels":{"soho.session":"sX"}}]}`, cwd)
	rules := append(hcFixtureRules(),
		fakecli.Rule{Argv: []string{"ls", "--json"}, Stdout: all},
	)
	if _, err := fakecli.Install(t, bin, "hc", rules); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sessionDir, "released-panes.tsv"), []byte("# name\tpane\tkind\treleased\nbuild-2\tt7\tgrok\t20261001T000000\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	exit, _, _, calls := spawnHcExitWithConn(t, bin, []string{"worker", "--reuse", "--name", "build-2"}, ctx, env, cwd, newFakeSpawnRPCConn(rpcHelloSuccess+"\n"+rpcRunSuccess+"\n"))
	if exit == nil || exit.Code != 2 {
		t.Fatalf("exit=%+v, want 2", exit)
	}
	want := "spawn: released worker 'build-2' cannot be re-adopted: not a child of this terminal; release it with --close or pick another name"
	if exit.Msg != want {
		t.Fatalf("message=%q want %q", exit.Msg, want)
	}
	for _, call := range calls {
		if len(call.Argv) > 0 && (call.Argv[0] == "run" || call.Argv[0] == "connect") {
			t.Fatalf("a terminal was opened: %v", call.Argv)
		}
	}
	raw, err := os.ReadFile(filepath.Join(sessionDir, "released-panes.tsv"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), "build-2") {
		t.Fatalf("the registry row was touched by the refusal: %q", raw)
	}
	if raw, err := os.ReadFile(filepath.Join(sessionDir, "agents.tsv")); err == nil && strings.Contains(string(raw), "build-2") {
		t.Fatalf("a roster row was written by the refusal: %q", raw)
	}
}

func TestSpawnReadoptGonePaneDropsRowAndSpawns(t *testing.T) {
	// E6: the released pane is gone -> the registry row is dropped, one
	// warning, and the spawn proceeds normally.
	f := newSpawnFixture(t, nil)
	rules := append([]fakecli.Rule{}, freshSpawnRules()...)
	rules = append(rules, fakecli.Rule{Argv: []string{"pane", "get", "ws:p2"}, Stderr: `{"error":{"code":"pane_not_found","message":"gone"}}`, Code: 1})
	installHerdrRules(t, f, rules)
	configureSpawnFixture(t, &f)
	f.env["HERDR_PANE_ID"] = "p1"
	f.roster(t)
	writeReleasedPanesFixture(t, &f, "build-2\tws:p2\tgrok\t20261001T000000")
	code, stdout, stderr, _ := runCmdSpawn(t, f, []string{"worker", "--reuse", "--name", "build-2"})
	if code != 0 {
		t.Fatalf("exit=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
	if !spawnJSONHasField(t, stdout, `"created_pane": true`) {
		t.Fatalf("the spawn did not proceed to a new pane:\n%s", stdout)
	}
	want := "spawn: released worker 'build-2' (ws:p2) is gone; starting a new worker"
	if !strings.Contains(stderr, want) {
		t.Fatalf("missing the gone warning %q in:\n%s", want, stderr)
	}
	if strings.Count(stderr, want) != 1 {
		t.Fatalf("the gone warning was not printed exactly once:\n%s", stderr)
	}
	if body := releasedRegistryBody(t, f); strings.Contains(body, "build-2") {
		t.Fatalf("the gone registry row survived: %q", body)
	}
}

func TestSpawnNameWithoutReuseDoesNotReadopt(t *testing.T) {
	// E7 (control): spawn --name without --reuse behaves as today: the
	// live released worker keeps its name, the spawn opens a new terminal
	// under a suffixed name, and the registry row stays.
	f := readoptFixture(t, "idle", "grok", "")
	code, stdout, stderr, _ := runCmdSpawn(t, f, []string{"worker", "--name", "build-2"})
	if code != 0 {
		t.Fatalf("exit=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
	if !spawnJSONHasField(t, stdout, `"name": "build-2-2"`) || !spawnJSONHasField(t, stdout, `"created_pane": true`) {
		t.Fatalf("the control spawn did not open a new suffixed worker:\n%s", stdout)
	}
	if strings.Contains(stdout, `"readopted": true`) {
		t.Fatalf("the control spawn re-adopted:\n%s", stdout)
	}
	rows := rosterRowsOf(t, f)
	if len(rows) != 1 || !strings.HasPrefix(rows[0], "build-2-2\t") {
		t.Fatalf("roster rows=%v, want only the new build-2-2", rows)
	}
	if body := releasedRegistryBody(t, f); !strings.Contains(body, "build-2\tws:p2") {
		t.Fatalf("the registry row was touched by the control spawn: %q", body)
	}
}
