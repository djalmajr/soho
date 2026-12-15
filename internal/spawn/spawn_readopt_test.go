package spawn

import (
	"encoding/base64"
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
	writeStoredReleasedRow(t, &f, readoptStoredFields(liveCwd))
	return f
}

// readoptStoredFields is the roster row release kept for build-2: model
// grok-model, approvals auto, effort high, mcp inherit.
func readoptStoredFields(cwd string) []string {
	f := make([]string, 16)
	f[0], f[1], f[2], f[3], f[4], f[5] = "build-2", "ws:p2", "grok", "worker", "xai", "0"
	f[6], f[7], f[8], f[9], f[10] = cwd, "20261001T000000", "grok-model", "auto", "worker"
	f[14], f[15] = "high", "inherit"
	return f
}

// releasedRegistryLine renders one registry row carrying the stored roster
// row as its base64 fifth column.
func releasedRegistryLine(name, pane, kind, row string) string {
	return name + "\t" + pane + "\t" + kind + "\t20261001T000000\t" + base64.StdEncoding.EncodeToString([]byte(row))
}

func writeStoredReleasedRow(t *testing.T, f *spawnFixture, fields []string) {
	t.Helper()
	writeReleasedPanesFixture(t, f, releasedRegistryLine(fields[0], fields[1], fields[2], strings.Join(fields, "\t")))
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
	for _, want := range []string{`"name": "build-2"`, `"pane_id": "ws:p2"`, `"reused": true`, `"readopted": true`, `"status": "reused"`, `"model": "grok-model"`, `"effort": "high"`, `"approvals": "auto"`, `"mcp": "inherit"`} {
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
	if want := strings.Join(readoptStoredFields(f.cwd), "\t"); rows[0] != want {
		t.Fatalf("roster row=%q want the stored row byte-for-byte %q", rows[0], want)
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
	want := "spawn: released worker 'build-2' (ws:p2) is gone; ignoring its registry row"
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

func TestSpawnReadoptRefusesModelMismatch(t *testing.T) {
	// F1.1: an explicit --model different from the stored row's model is
	// refused naming both values; nothing is opened or rostered.
	f := readoptFixture(t, "idle", "grok", "")
	code, message, calls := runCmdSpawnExpectError(t, f, []string{"worker", "--reuse", "--name", "build-2", "--model", "grok-other-model"})
	if code != 2 {
		t.Fatalf("exit=%d message=%q", code, message)
	}
	want := "spawn: released worker 'build-2' cannot be re-adopted: model differs (grok-model vs grok-other-model); release it with --close or pick another name"
	if message != want {
		t.Fatalf("message=%q want %q", message, want)
	}
	assertNoTerminalOpened(t, calls)
	if rows := rosterRowsOf(t, f); len(rows) != 0 {
		t.Fatalf("a roster row was written by the refusal: %v", rows)
	}
	if body := releasedRegistryBody(t, f); !strings.Contains(body, "build-2") {
		t.Fatalf("the registry row was touched by the refusal: %q", body)
	}
}

func TestSpawnReadoptAdoptsEffortMatchingStoredRow(t *testing.T) {
	// F1.2: an explicit --effort equal to the stored row's effort adopts,
	// and the restored row is the stored row byte-for-byte.
	f := readoptFixture(t, "idle", "grok", "")
	code, stdout, stderr, _ := runCmdSpawn(t, f, []string{"worker", "--reuse", "--name", "build-2", "--effort", "high"})
	if code != 0 {
		t.Fatalf("exit=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
	if !spawnJSONHasField(t, stdout, `"readopted": true`) || !spawnJSONHasField(t, stdout, `"effort": "high"`) {
		t.Fatalf("the spawn did not re-adopt with the stored effort:\n%s", stdout)
	}
	rows := rosterRowsOf(t, f)
	if len(rows) != 1 || rows[0] != strings.Join(readoptStoredFields(f.cwd), "\t") {
		t.Fatalf("roster rows=%v, want the stored row", rows)
	}
}

func TestSpawnReadoptRefusesUserArgs(t *testing.T) {
	// F1.3: user args after -- are never adopted (the running worker did
	// not launch with them).
	f := readoptFixture(t, "idle", "grok", "")
	code, message, calls := runCmdSpawnExpectError(t, f, []string{"worker", "--reuse", "--name", "build-2", "--", "hello"})
	if code != 2 || !strings.Contains(message, "args differs") {
		t.Fatalf("exit=%d message=%q, want an args refusal", code, message)
	}
	assertNoTerminalOpened(t, calls)
	if rows := rosterRowsOf(t, f); len(rows) != 0 {
		t.Fatalf("a roster row was written by the refusal: %v", rows)
	}
}

func TestSpawnReadoptRefusesApprovalsMismatch(t *testing.T) {
	f := readoptFixture(t, "idle", "grok", "")
	code, message, _ := runCmdSpawnExpectError(t, f, []string{"worker", "--reuse", "--name", "build-2", "--approvals", "full"})
	want := "spawn: released worker 'build-2' cannot be re-adopted: approvals differs (auto vs full); release it with --close or pick another name"
	if code != 2 || message != want {
		t.Fatalf("exit=%d message=%q want %q", code, message, want)
	}
}

func TestSpawnReadoptRefusesMcpMismatch(t *testing.T) {
	f := readoptFixture(t, "idle", "grok", "")
	code, message, _ := runCmdSpawnExpectError(t, f, []string{"worker", "--reuse", "--name", "build-2", "--mcp", "none"})
	want := "spawn: released worker 'build-2' cannot be re-adopted: mcp differs (inherit vs none); release it with --close or pick another name"
	if code != 2 || message != want {
		t.Fatalf("exit=%d message=%q want %q", code, message, want)
	}
}

func TestSpawnReadoptRefusesRowWithoutStoredSettings(t *testing.T) {
	// E2: a registry row released by an older soho (no stored roster line)
	// cannot prove its opening settings and is refused.
	f := readoptFixture(t, "idle", "grok", "")
	writeReleasedPanesFixture(t, &f, "build-2\tws:p2\tgrok\t20261001T000000")
	code, message, calls := runCmdSpawnExpectError(t, f, []string{"worker", "--reuse", "--name", "build-2"})
	want := "spawn: released worker 'build-2' cannot be re-adopted: released before its settings were kept; release it with --close or pick another name"
	if code != 2 || message != want {
		t.Fatalf("exit=%d message=%q want %q", code, message, want)
	}
	assertNoTerminalOpened(t, calls)
	if rows := rosterRowsOf(t, f); len(rows) != 0 {
		t.Fatalf("a roster row was written by the refusal: %v", rows)
	}
	if body := releasedRegistryBody(t, f); !strings.Contains(body, "build-2\tws:p2") {
		t.Fatalf("the registry row was touched by the refusal: %q", body)
	}
}

func TestSpawnReadoptRefusesUndecodableStoredRow(t *testing.T) {
	// E2 (boundary): a fifth column that is not base64 reads as no stored
	// row and is refused the same way.
	f := readoptFixture(t, "idle", "grok", "")
	writeReleasedPanesFixture(t, &f, "build-2\tws:p2\tgrok\t20261001T000000\t!!!not-base64!!!")
	code, message, _ := runCmdSpawnExpectError(t, f, []string{"worker", "--reuse", "--name", "build-2"})
	want := "spawn: released worker 'build-2' cannot be re-adopted: released before its settings were kept; release it with --close or pick another name"
	if code != 2 || message != want {
		t.Fatalf("exit=%d message=%q want %q", code, message, want)
	}
}

func TestSpawnReadoptRefusesStoredRowForAnotherPane(t *testing.T) {
	// Hostile: the stored row decodes to a different pane than its registry
	// columns claim; it is never restored.
	f := readoptFixture(t, "idle", "grok", "")
	fields := readoptStoredFields(f.cwd)
	fields[1] = "ws:p9"
	writeReleasedPanesFixture(t, &f, releasedRegistryLine("build-2", "ws:p2", "grok", strings.Join(fields, "\t")))
	code, message, calls := runCmdSpawnExpectError(t, f, []string{"worker", "--reuse", "--name", "build-2"})
	if code != 2 || !strings.Contains(message, "stored row identity differs") {
		t.Fatalf("exit=%d message=%q, want a stored-row identity refusal", code, message)
	}
	assertNoTerminalOpened(t, calls)
	if rows := rosterRowsOf(t, f); len(rows) != 0 {
		t.Fatalf("a roster row was written by the refusal: %v", rows)
	}
}

func TestSpawnReadoptKeepsJailAndConfigDirMarkers(t *testing.T) {
	// F2.1: a stored row carrying the jail (column 20) and config-dir
	// (column 21) markers keeps them byte-for-byte after re-adopt.
	f := readoptFixture(t, "idle", "grok", "")
	fields := append(readoptStoredFields(f.cwd), "", "", "", "", "", "")
	fields[jailRowColumn] = jailMarkerPrefix + "/tmp/jail-session"
	fields[configDirColumn] = configDirPrefix + "/tmp/config-dir"
	writeStoredReleasedRow(t, &f, fields)
	code, stdout, stderr, _ := runCmdSpawn(t, f, []string{"worker", "--reuse", "--name", "build-2"})
	if code != 0 {
		t.Fatalf("exit=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
	rows := rosterRowsOf(t, f)
	if len(rows) != 1 || rows[0] != strings.Join(fields, "\t") {
		t.Fatalf("roster rows=%v, want the stored row with markers %q", rows, strings.Join(fields, "\t"))
	}
	parsed := strings.Split(rows[0], "\t")
	if jailMarker(parsed) != fields[jailRowColumn] || configDirMarker(parsed) != fields[configDirColumn] {
		t.Fatalf("markers lost: jail=%q config=%q", jailMarker(parsed), configDirMarker(parsed))
	}
}

func TestSpawnReadoptKeepsOMPReceiptColumn(t *testing.T) {
	// F2.2: an OMP row keeps its receipt column (19) after re-adopt, so the
	// next ordinary reuse still verifies its identity.
	f := readoptFixture(t, "idle", "omp", "")
	templates := filepath.Join(f.root, "skill", "templates")
	if err := os.MkdirAll(templates, 0o700); err != nil {
		t.Fatal(err)
	}
	policy := "retry:\n  modelFallback: false\ncontextPromotion:\n  enabled: false\ntask:\n  maxRecursionDepth: 0\n"
	if err := os.WriteFile(filepath.Join(templates, "omp-managed-v3.yml"), []byte(policy), 0o600); err != nil {
		t.Fatal(err)
	}
	fields := append(readoptStoredFields(f.cwd), "", "", "", "")
	fields[2] = "omp"
	fields[8] = "provider/omp-model"
	fields[19] = "omp-receipt:v1:abc123"
	writeStoredReleasedRow(t, &f, fields)
	code, message, _ := runCmdSpawnExpectError(t, f, []string{"worker", "--reuse", "--name", "build-2", "--kind", "omp", "--model", "provider/omp-model", "--effort", "high", "--mcp", "inherit"})
	if code != 0 {
		t.Fatalf("exit=%d message=%q", code, message)
	}
	rows := rosterRowsOf(t, f)
	if len(rows) != 1 || rows[0] != strings.Join(fields, "\t") {
		t.Fatalf("roster rows=%v, want the stored OMP row %q", rows, strings.Join(fields, "\t"))
	}
}

func TestSpawnReadoptAdoptsSecondRowWhenFirstIsRenamed(t *testing.T) {
	// F3.1: the first registry row's pane now carries another agent; it is
	// dropped with the gone warning and the live second row is adopted.
	f := newSpawnFixture(t, nil)
	rules := append([]fakecli.Rule{}, freshSpawnRules()...)
	live := fmt.Sprintf(`{"result":{"agents":[{"name":"renamed-1","pane_id":"ws:p2","agent_status":"idle","agent":"grok","cwd":%q},{"name":"build-2","pane_id":"ws:p3","agent_status":"idle","agent":"grok","cwd":%q}]}}`, f.cwd, f.cwd)
	for i := range rules {
		if len(rules[i].Argv) >= 2 && rules[i].Argv[0] == "agent" && rules[i].Argv[1] == "list" && !rules[i].ArgvPrefix {
			rules[i].Stdout = live
		}
	}
	rules = append(rules,
		fakecli.Rule{Argv: []string{"pane", "get", "ws:p2"}, Stdout: `{"result":{"pane":{"pane_id":"ws:p2"}}}`},
		fakecli.Rule{Argv: []string{"pane", "get", "ws:p3"}, Stdout: `{"result":{"pane":{"pane_id":"ws:p3"}}}`},
	)
	installHerdrRules(t, f, rules)
	configureSpawnFixture(t, &f)
	f.env["HERDR_PANE_ID"] = "p1"
	f.roster(t)
	first := readoptStoredFields(f.cwd)
	second := readoptStoredFields(f.cwd)
	second[1] = "ws:p3"
	writeReleasedPanesFixture(t, &f,
		releasedRegistryLine("build-2", "ws:p2", "grok", strings.Join(first, "\t")),
		releasedRegistryLine("build-2", "ws:p3", "grok", strings.Join(second, "\t")),
	)
	code, stdout, stderr, _ := runCmdSpawn(t, f, []string{"worker", "--reuse", "--name", "build-2"})
	if code != 0 {
		t.Fatalf("exit=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
	if !spawnJSONHasField(t, stdout, `"readopted": true`) || !spawnJSONHasField(t, stdout, `"pane_id": "ws:p3"`) {
		t.Fatalf("the live second row was not adopted:\n%s", stdout)
	}
	want := "spawn: released worker 'build-2' (ws:p2) is gone; ignoring its registry row"
	if strings.Count(stderr, want) != 1 {
		t.Fatalf("the gone warning for the first row was not printed exactly once:\n%s", stderr)
	}
	rows := rosterRowsOf(t, f)
	if len(rows) != 1 || rows[0] != strings.Join(second, "\t") {
		t.Fatalf("roster rows=%v, want the second stored row %q", rows, strings.Join(second, "\t"))
	}
	if body := releasedRegistryBody(t, f); strings.Contains(body, "build-2") {
		t.Fatalf("a registry row for build-2 survived: %q", body)
	}
}

func TestSpawnReadoptRenamedPaneIsNotAdopted(t *testing.T) {
	// F4.2: the released pane now carries another agent name; it is treated
	// as gone (row dropped, fresh spawn) and never adopted.
	f := newSpawnFixture(t, nil)
	rules := append([]fakecli.Rule{}, freshSpawnRules()...)
	live := fmt.Sprintf(`{"result":{"agents":[{"name":"renamed-1","pane_id":"ws:p2","agent_status":"idle","agent":"grok","cwd":%q}]}}`, f.cwd)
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
	writeStoredReleasedRow(t, &f, readoptStoredFields(f.cwd))
	code, stdout, stderr, _ := runCmdSpawn(t, f, []string{"worker", "--reuse", "--name", "build-2"})
	if code != 0 {
		t.Fatalf("exit=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
	if strings.Contains(stdout, `"readopted": true`) || !spawnJSONHasField(t, stdout, `"created_pane": true`) {
		t.Fatalf("the renamed pane was adopted or no fresh worker opened:\n%s", stdout)
	}
	want := "spawn: released worker 'build-2' (ws:p2) is gone; ignoring its registry row"
	if !strings.Contains(stderr, want) {
		t.Fatalf("missing the gone warning %q in:\n%s", want, stderr)
	}
	rows := rosterRowsOf(t, f)
	if len(rows) != 1 || strings.Split(rows[0], "\t")[1] == "ws:p2" {
		t.Fatalf("roster rows=%v, want a fresh worker outside ws:p2", rows)
	}
	if body := releasedRegistryBody(t, f); strings.Contains(body, "build-2") {
		t.Fatalf("the renamed pane's registry row survived: %q", body)
	}
}

func TestSpawnReadoptNativePositive(t *testing.T) {
	// F4.1: on native Core a released terminal whose parent is the caller
	// is adopted, restoring the stored row byte-for-byte.
	cwd, bin, state, env, ctx := hcSpawnFixture(t, "worker", "grok")
	sessionDir := filepath.Join(state, "sX")
	if err := os.MkdirAll(sessionDir, 0o700); err != nil {
		t.Fatal(err)
	}
	term := fmt.Sprintf(`{"address":"t7","name":"build-2","state":"live","parent":"t1","cwd":%q,"status":{"state":"idle","app":"grok"},"labels":{"soho.session":"sX"}}`, cwd)
	all := fmt.Sprintf(`{"terminals":[%s]}`, term)
	rules := append(hcFixtureRules(),
		fakecli.Rule{Argv: []string{"ls", "--json"}, Stdout: all},
		fakecli.Rule{Argv: []string{"get", "t7", "--json"}, Stdout: term},
	)
	if _, err := fakecli.Install(t, bin, "hc", rules); err != nil {
		t.Fatal(err)
	}
	fields := readoptStoredFields(cwd)
	fields[1] = "t7"
	line := releasedRegistryLine("build-2", "t7", "grok", strings.Join(fields, "\t"))
	if err := os.WriteFile(filepath.Join(sessionDir, "released-panes.tsv"), []byte("# name\tpane\tkind\treleased\n"+line+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	out, _, _ := spawnHc(t, bin, []string{"worker", "--reuse", "--name", "build-2"}, ctx, env, cwd)
	if !strings.Contains(out.String(), `"readopted":true`) {
		t.Fatalf("the native positive path did not re-adopt; out=%s", out.String())
	}
	raw, err := os.ReadFile(filepath.Join(sessionDir, "agents.tsv"))
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.TrimSpace(string(raw)); !strings.HasSuffix(got, strings.Join(fields, "\t")) {
		t.Fatalf("roster=%q want the stored row %q", got, strings.Join(fields, "\t"))
	}
	reg, _ := os.ReadFile(filepath.Join(sessionDir, "released-panes.tsv"))
	if strings.Contains(string(reg), "build-2") {
		t.Fatalf("the registry row survived the re-adopt: %s", reg)
	}
}

// An explicit flag equal to the role's default still counts: the stored
// worker opened with approvals full, effort low and mcp none, and the caller
// names the defaults (auto, high, inherit) explicitly. Each is refused.
func TestSpawnReadoptRefusesExplicitDefaultThatDiffersFromStored(t *testing.T) {
	for _, tc := range []struct {
		flag, value, want string
	}{
		{"--approvals", "auto", "approvals differs (full vs auto)"},
		{"--effort", "high", "effort differs (low vs high)"},
		{"--mcp", "inherit", "mcp differs (none vs inherit)"},
	} {
		t.Run(tc.flag, func(t *testing.T) {
			f := readoptFixture(t, "idle", "grok", "")
			stored := readoptStoredFields(f.cwd)
			stored[9], stored[14], stored[15] = "full", "low", "none"
			writeStoredReleasedRow(t, &f, stored)
			code, message, calls := runCmdSpawnExpectError(t, f, []string{"worker", "--reuse", "--name", "build-2", tc.flag, tc.value})
			if code != 2 || !strings.Contains(message, tc.want) {
				t.Fatalf("exit=%d message=%q, want %q", code, message, tc.want)
			}
			assertNoTerminalOpened(t, calls)
		})
	}
}

// Review round 2 F1: a re-adopt under another role is refused; the restored
// row keeps the released worker's role, so the spawn would print a role the
// roster contradicts.
func TestSpawnReadoptRefusesRoleMismatch(t *testing.T) {
	f := readoptFixture(t, "idle", "grok", "")
	code, message, calls := runCmdSpawnExpectError(t, f, []string{"implementer", "--reuse", "--name", "build-2"})
	if code != 2 || !strings.Contains(message, "role differs (worker vs implementer)") {
		t.Fatalf("exit=%d message=%q, want a role refusal", code, message)
	}
	assertNoTerminalOpened(t, calls)
	if rows := rosterRowsOf(t, f); len(rows) != 0 {
		t.Fatalf("a roster row was written by the refusal: %v", rows)
	}
}

// Review round 2 F3: a stored row whose kind differs from the live terminal's
// kind (a corrupt or hostile registry row) is refused.
func TestSpawnReadoptRefusesStoredKindDifferentFromLive(t *testing.T) {
	f := readoptFixture(t, "idle", "grok", "")
	stored := readoptStoredFields(f.cwd)
	stored[2] = "codex"
	writeReleasedPanesFixture(t, &f, releasedRegistryLine(stored[0], stored[1], "grok", strings.Join(stored, "\t")))
	code, message, calls := runCmdSpawnExpectError(t, f, []string{"worker", "--reuse", "--name", "build-2"})
	if code != 2 || !strings.Contains(message, "kind differs (codex vs grok)") {
		t.Fatalf("exit=%d message=%q, want a stored-kind refusal", code, message)
	}
	assertNoTerminalOpened(t, calls)
	if rows := rosterRowsOf(t, f); len(rows) != 0 {
		t.Fatalf("a roster row was written by the refusal: %v", rows)
	}
}
