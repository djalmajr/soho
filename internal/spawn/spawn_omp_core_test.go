package spawn

import (
	"context"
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
	managedOMPSessionA = "01a21f47-1491-71d6-88da-04729910c367"
	managedOMPSessionB = "01a21f47-1b84-74f3-b8d8-e034e5987ae9"
	managedOMPPID      = int64(54449)
)

// managedOMPFixture sets up a fresh hc spawn of an explicitly configured
// managed OMP worker with the exact packaged policy and observer assets. The
// private state root is <state>/sX, the session hc resolves from the caller.
func managedOMPFixture(t *testing.T) (cwd string, bin string, state string, env platform.Env, ctx *core.Config, sd string) {
	t.Helper()
	cwd, bin, state, env, ctx = hcSpawnFixture(t, "worker", "omp")
	templates := filepath.Join(env["SOHO_SKILL_DIR"], "templates")
	if err := os.MkdirAll(templates, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(templates, "omp-managed-v3.yml"), []byte(ompFixturePolicy), 0o600); err != nil {
		t.Fatal(err)
	}
	observer, err := os.ReadFile(filepath.Join("..", "..", "skills", "soho", "templates", ompevents.ObserverAsset))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(templates, ompevents.ObserverAsset), observer, 0o600); err != nil {
		t.Fatal(err)
	}
	shutdown, err := os.ReadFile(filepath.Join("..", "..", "skills", "soho", "templates", ompevents.ShutdownAsset))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(templates, ompevents.ShutdownAsset), shutdown, 0o600); err != nil {
		t.Fatal(err)
	}
	decision, err := os.ReadFile(filepath.Join("..", "..", "skills", "soho", "templates", ompevents.DecisionAsset))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(templates, ompevents.DecisionAsset), decision, 0o600); err != nil {
		t.Fatal(err)
	}
	return cwd, bin, state, env, ctx, filepath.Join(state, "sX")
}

func managedOMPRecord(address, name, session, nativeState, mappedState string, pid int64) string {
	return fmt.Sprintf(`{"address":%q,"name":%q,"state":%q,"reported":true,"labels":{"soho.session":%q,"soho.launch_profile":"omp-native-managed-v1"},"status":{"state":%q,"app":"omp"},"pid":%d}`,
		address, name, nativeState, session, mappedState, pid)
}

// managedOMPEvents injects an exact session_start and a properly linked
// session_switch into the private event file after MaterializeCore has run.
// The binding is read at the terminal.run seam, so the generation is the one
// this spawn actually minted; a foreign terminal label cannot join. A broken
// previous UUID makes the switch unlinked and the whole join fail closed.
func managedOMPEvents(sd, name, terminal string, brokenHistory bool) {
	binding, err := os.ReadFile(ompevents.StatePath(sd, name))
	if err != nil {
		return
	}
	var state ompevents.LaunchState
	if json.Unmarshal(binding, &state) != nil || state.Generation == "" {
		return
	}
	linked := managedOMPSessionA
	if brokenHistory {
		linked = managedOMPSessionB
	}
	makeLine := func(typ, sid, linked string, ts int64) string {
		r := ompevents.Record{V: 1, Type: typ, PID: managedOMPPID, Session: sid, Terminal: terminal, Generation: state.Generation, TS: ts, Prev: linked}
		body, err := json.Marshal(r)
		if err != nil {
			return ""
		}
		return string(body) + "\n"
	}
	if brokenHistory {
		// An unbound opening record cannot produce a receipt.
		bad := makeLine("session_start", linked, "", 100)
		bad = strings.Replace(bad, state.Generation, "ffffffffffffffffffffffffffffffff", 1)
		_ = os.WriteFile(state.EventFile, []byte(bad), 0o600)
		return
	}
	_ = os.WriteFile(state.EventFile, []byte(makeLine("session_start", managedOMPSessionA, "", 100)), 0o600)
}

// managedOMPReadEditor answers the first-use gate's visible read of t7
// with the live composer footer: the ordinary editor, no first-use
// evidence, so the managed start's ordinary success stands.
func managedOMPReadEditor() fakecli.Rule {
	return fakecli.Rule{Argv: []string{"read", "t7", "--lines", "0", "--json"},
		Stdout: `{"text":"π > ◔ Fixture Model > 🗑 work ▶── 22% ── 33K─\n╰─ ⇧⇥ to change thinking effort\n","complete":true,"how":"screen"}`}
}

func TestSpawnManagedOMPNativeCore(t *testing.T) {
	args := []string{"worker", "--mcp", "inherit", "--approvals", "ask", "--model", ompFixtureModel, "--effort", "high"}
	ready := func() []fakecli.Rule {
		return []fakecli.Rule{
			{Argv: []string{"get", "t7", "--json"}, Call: 1, Stdout: managedOMPRecord("t7", "worker", "sX", "live", "idle", managedOMPPID)},
			{Argv: []string{"get", "t7", "--json"}, Call: 2, Stdout: managedOMPRecord("t7", "worker", "sX", "live", "idle", managedOMPPID)},
			{Argv: []string{"get", "t7", "--json"}, Stdout: managedOMPRecord("t7", "worker", "sX", "live", "idle", managedOMPPID)},
			managedOMPReadEditor(),
		}
	}

	t.Run("fresh launch registers with the exact binding", func(t *testing.T) {
		skipUnlessManagedOMPEvidence(t) // armOMPEventsCore writes and re-reads the private binding through the no-follow open
		cwd, bin, state, env, ctx, sd := managedOMPFixture(t)
		rules := append(hcFixtureRules(), ready()...)
		if _, err := fakecli.Install(t, bin, "hc", rules); err != nil {
			t.Fatal(err)
		}
		watchModelQueryFor(t, sd, "worker", ompFixtureModel, "reported", "low", []string{"low", "high"})
		conn := newFakeSpawnRPCConn(rpcHelloSuccess + "\n" + rpcRunSuccess + "\n")
		conn.beforeRead = func(req []byte) {
			if strings.Contains(string(req), "terminal.run") {
				managedOMPEvents(sd, "worker", "t7", false)
			}
		}
		out, _, calls := spawnHcWithConn(t, bin, args, ctx, env, cwd, conn)
		assertHcOnlyReads(t, bin, calls)
		if !spawnJSONHasField(t, out.String(), `"status": "ready"`) || !spawnJSONHasField(t, out.String(), `"pane_id": "t7"`) {
			t.Fatalf("spawn result: %s", out.String())
		}
		for _, field := range []string{`"launch_model": "`, `"effective_effort_at_launch": "low"`, `"effective_effort_state": "reported"`} {
			if !spawnJSONHasField(t, out.String(), field) {
				t.Fatalf("spawn result missing %s: %s", field, out.String())
			}
		}
		row := rosterRow(t, state, "sX")
		if row[0] != "worker" || row[1] != "t7" || row[2] != "omp" {
			t.Fatalf("roster row %v", row)
		}
		binding, err := os.ReadFile(ompevents.StatePath(sd, "worker"))
		if err != nil {
			t.Fatal(err)
		}
		var bound ompevents.LaunchState
		if json.Unmarshal(binding, &bound) != nil || bound.Terminal != "t7" || bound.Generation == "" {
			t.Fatalf("binding %s", binding)
		}
		_, params := parseTerminalRunReq(t, conn.getWritten())
		labels, _ := params["labels"].(map[string]any)
		if labels["soho.launch_profile"] != "omp-native-managed-v1" {
			t.Fatalf("labels %v", labels)
		}
		argv, _ := params["argv"].([]any)
		if len(argv) != 15 || fmt.Sprint(argv[9]) != "-e" || !strings.HasSuffix(fmt.Sprint(argv[10]), "observer-v1.ts") ||
			fmt.Sprint(argv[11]) != "-e" || !strings.HasSuffix(fmt.Sprint(argv[12]), ompevents.ShutdownAsset) ||
			fmt.Sprint(argv[13]) != "-e" || !strings.HasSuffix(fmt.Sprint(argv[14]), ompevents.DecisionAsset) {
			t.Fatalf("argv %v", argv)
		}
		genDir := filepath.Dir(bound.EventFile)
		decisionPath := filepath.Join(genDir, ompevents.DecisionAsset)
		body, err := os.ReadFile(decisionPath)
		if err != nil || !strings.Contains(string(body), bound.Generation) ||
			strings.Contains(string(body), "__SOHO_DECISION_FILE__") {
			t.Fatalf("decision asset was not materialized in the bound generation: %q err=%v", body, err)
		}
	})

	t.Run("absent model sample keeps the requested effort and null effective", func(t *testing.T) {
		skipUnlessManagedOMPEvidence(t) // the launch arms the private binding before the join reads the model sample
		cwd, bin, _, env, ctx, sd := managedOMPFixture(t)
		rules := append(hcFixtureRules(), ready()...)
		if _, err := fakecli.Install(t, bin, "hc", rules); err != nil {
			t.Fatal(err)
		}
		conn := newFakeSpawnRPCConn(rpcHelloSuccess + "\n" + rpcRunSuccess + "\n")
		conn.beforeRead = func(req []byte) {
			if strings.Contains(string(req), "terminal.run") {
				managedOMPEvents(sd, "worker", "t7", false)
			}
		}
		out, _, _ := spawnHcWithConn(t, bin, args, ctx, env, cwd, conn)
		for _, want := range []string{`"effort": "high"`, `"effective_effort_at_launch": null`, `"effective_effort_state": "unknown"`} {
			if !spawnJSONHasField(t, out.String(), want) {
				t.Fatalf("spawn result missing %s: %s", want, out.String())
			}
		}
	})

	t.Run("foreign decision bytes refuse before any terminal", func(t *testing.T) {
		skipUnlessManagedOMPEvidence(t) // armOMPEventsCore refuses the unsupported platform before it ever reads the decision asset (SOH-760)
		cwd, bin, _, env, ctx, _ := managedOMPFixture(t)
		asset := filepath.Join(env["SOHO_SKILL_DIR"], "templates", ompevents.DecisionAsset)
		if err := os.WriteFile(asset, []byte("foreign decision observer\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		rules := append(hcFixtureRules(), ready()...)
		if _, err := fakecli.Install(t, bin, "hc", rules); err != nil {
			t.Fatal(err)
		}
		exit, _, _, calls := spawnHcExitWithConn(t, bin, args, ctx, env, cwd, newFakeSpawnRPCConn(rpcHelloSuccess+"\n"+rpcRunSuccess+"\n"))
		if exit == nil || exit.Code != 4 || !strings.Contains(exit.Msg, "decision extension is unavailable") {
			t.Fatalf("exit=%v", exit)
		}
		for _, call := range calls {
			if strings.Contains(strings.Join(call.Argv, " "), "terminal.run") {
				t.Fatalf("terminal.run was attempted: %#v", calls)
			}
		}
	})

	t.Run("absent evidence refuses without a roster row and keeps the terminal", func(t *testing.T) {
		skipUnlessManagedOMPEvidence(t) // the join that refuses for absent evidence runs only after the private binding is armed
		cwd, bin, _, env, ctx, sd := managedOMPFixture(t)
		rules := append(hcFixtureRules(), ready()...)
		if _, err := fakecli.Install(t, bin, "hc", rules); err != nil {
			t.Fatal(err)
		}
		exit, _, _, calls := spawnHcExitWithConn(t, bin, args, ctx, env, cwd, newFakeSpawnRPCConn(rpcHelloSuccess+"\n"+rpcRunSuccess+"\n"))
		if exit == nil || exit.Code != 4 || !strings.Contains(exit.Msg, "no anchored opening session") {
			t.Fatalf("exit=%v", exit)
		}
		if row := core.RosterLine(sd, "worker"); row != "" {
			t.Fatalf("refused launch left a roster row: %q", row)
		}
		if bound, ok := ompevents.ReadLaunchState(context.Background(), sd, "worker"); !ok || bound.Generation == "" || bound.Terminal != "" {
			t.Fatalf("refused launch lost its owned generation: %+v, %v", bound, ok)
		}
		for _, call := range calls {
			if (call.Argv[0] == "kill" || call.Argv[0] == "rm") && len(call.Argv) > 1 && call.Argv[1] == "t7" {
				t.Fatalf("refused launch removed an unconfirmed Core terminal: %v", call.Argv)
			}
		}
	})

	t.Run("foreign evidence is refused", func(t *testing.T) {
		skipUnlessManagedOMPEvidence(t) // the join that reads the private event evidence runs only after the binding is armed
		cwd, bin, _, env, ctx, sd := managedOMPFixture(t)
		rules := append(hcFixtureRules(), ready()...)
		if _, err := fakecli.Install(t, bin, "hc", rules); err != nil {
			t.Fatal(err)
		}
		conn := newFakeSpawnRPCConn(rpcHelloSuccess + "\n" + rpcRunSuccess + "\n")
		conn.beforeRead = func(req []byte) {
			if strings.Contains(string(req), "terminal.run") {
				managedOMPEvents(sd, "worker", "t9", false)
			}
		}
		exit, _, _, _ := spawnHcExitWithConn(t, bin, args, ctx, env, cwd, conn)
		if exit == nil || exit.Code != 4 || !strings.Contains(exit.Msg, "no anchored opening session") {
			t.Fatalf("exit=%v", exit)
		}
		if row := core.RosterLine(sd, "worker"); row != "" {
			t.Fatalf("refused launch left a roster row: %q", row)
		}
	})

	t.Run("a fresh Get of another address is refused", func(t *testing.T) {
		skipUnlessManagedOMPEvidence(t) // the fresh-Get join runs only after the launch armed its private binding
		cwd, bin, _, env, ctx, sd := managedOMPFixture(t)
		rules := append(hcFixtureRules(),
			fakecli.Rule{Argv: []string{"get", "t7", "--json"}, Call: 1, Stdout: managedOMPRecord("t7", "worker", "sX", "live", "idle", managedOMPPID)},
			fakecli.Rule{Argv: []string{"get", "t7", "--json"}, Call: 2, Stdout: managedOMPRecord("t8", "worker", "sX", "live", "idle", managedOMPPID)},
			managedOMPReadEditor(),
		)
		if _, err := fakecli.Install(t, bin, "hc", rules); err != nil {
			t.Fatal(err)
		}
		conn := newFakeSpawnRPCConn(rpcHelloSuccess + "\n" + rpcRunSuccess + "\n")
		conn.beforeRead = func(req []byte) {
			if strings.Contains(string(req), "terminal.run") {
				managedOMPEvents(sd, "worker", "t7", false)
			}
		}
		exit, _, _, _ := spawnHcExitWithConn(t, bin, args, ctx, env, cwd, conn)
		if exit == nil || exit.Code != 4 || !strings.Contains(exit.Msg, "names another terminal") {
			t.Fatalf("exit=%v", exit)
		}
	})

	t.Run("a fresh Get with another PID is refused", func(t *testing.T) {
		skipUnlessManagedOMPEvidence(t) // the fresh-Get join runs only after the launch armed its private binding
		cwd, bin, _, env, ctx, sd := managedOMPFixture(t)
		rules := append(hcFixtureRules(),
			fakecli.Rule{Argv: []string{"get", "t7", "--json"}, Call: 1, Stdout: managedOMPRecord("t7", "worker", "sX", "live", "idle", managedOMPPID)},
			fakecli.Rule{Argv: []string{"get", "t7", "--json"}, Call: 2, Stdout: managedOMPRecord("t7", "worker", "sX", "live", "idle", 0)},
			managedOMPReadEditor(),
		)
		if _, err := fakecli.Install(t, bin, "hc", rules); err != nil {
			t.Fatal(err)
		}
		conn := newFakeSpawnRPCConn(rpcHelloSuccess + "\n" + rpcRunSuccess + "\n")
		conn.beforeRead = func(req []byte) {
			if strings.Contains(string(req), "terminal.run") {
				managedOMPEvents(sd, "worker", "t7", false)
			}
		}
		exit, _, _, _ := spawnHcExitWithConn(t, bin, args, ctx, env, cwd, conn)
		if exit == nil || exit.Code != 4 || !strings.Contains(exit.Msg, "no positive Core PID") {
			t.Fatalf("exit=%v", exit)
		}
	})

	t.Run("broken session history is refused", func(t *testing.T) {
		skipUnlessManagedOMPEvidence(t) // the join that validates the anchored session history runs only after the binding is armed
		cwd, bin, _, env, ctx, sd := managedOMPFixture(t)
		rules := append(hcFixtureRules(), ready()...)
		if _, err := fakecli.Install(t, bin, "hc", rules); err != nil {
			t.Fatal(err)
		}
		conn := newFakeSpawnRPCConn(rpcHelloSuccess + "\n" + rpcRunSuccess + "\n")
		conn.beforeRead = func(req []byte) {
			if strings.Contains(string(req), "terminal.run") {
				managedOMPEvents(sd, "worker", "t7", true)
			}
		}
		exit, _, _, _ := spawnHcExitWithConn(t, bin, args, ctx, env, cwd, conn)
		if exit == nil || exit.Code != 4 || !strings.Contains(exit.Msg, "no anchored opening session") {
			t.Fatalf("exit=%v", exit)
		}
		if bound, err := os.ReadFile(ompevents.StatePath(sd, "worker")); err != nil || !strings.Contains(string(bound), `"generation"`) {
			t.Fatalf("generation was discarded after a refused join: %q err=%v", bound, err)
		}
	})

	t.Run("a live Core name conflict is refused before terminal.run", func(t *testing.T) {
		cwd, bin, _, env, ctx, _ := managedOMPFixture(t)
		rules := []fakecli.Rule{
			{Argv: []string{"get", "t1", "--json"}, Stdout: hcCallerTerminal},
			{Argv: []string{"ls", "--label", "soho.session=sX", "--json"}, Stdout: `{"terminals":[{"address":"t7","name":"worker","state":"live","status":{"state":"idle"}}]}`},
		}
		if _, err := fakecli.Install(t, bin, "hc", rules); err != nil {
			t.Fatal(err)
		}
		conn := newFakeSpawnRPCConn(rpcHelloSuccess + "\n" + rpcRunSuccess + "\n")
		exit, _, _, _ := spawnHcExitWithConn(t, bin, args, ctx, env, cwd, conn)
		if exit == nil || exit.Code != 4 || !strings.Contains(exit.Msg, "already in use") {
			t.Fatalf("exit=%v", exit)
		}
		if conn.getConnectCount() != 0 {
			t.Fatal("terminal.run happened despite a live name conflict")
		}
	})

	t.Run("a missing observer asset refuses before terminal.run", func(t *testing.T) {
		cwd, bin, _, env, ctx, _ := managedOMPFixture(t)
		if err := os.Remove(filepath.Join(env["SOHO_SKILL_DIR"], "templates", ompevents.ObserverAsset)); err != nil {
			t.Fatal(err)
		}
		if _, err := fakecli.Install(t, bin, "hc", hcFixtureRules()); err != nil {
			t.Fatal(err)
		}
		conn := newFakeSpawnRPCConn(rpcHelloSuccess + "\n" + rpcRunSuccess + "\n")
		exit, _, _, _ := spawnHcExitWithConn(t, bin, args, ctx, env, cwd, conn)
		if exit == nil || exit.Code != 4 || !strings.Contains(exit.Msg, "nothing was launched") {
			t.Fatalf("exit=%v", exit)
		}
		if conn.getConnectCount() != 0 {
			t.Fatal("terminal.run happened although the observer asset was missing")
		}
	})

	t.Run("an existing roster row is refused before any mutation", func(t *testing.T) {
		cwd, bin, _, env, ctx, sd := managedOMPFixture(t)
		rules := append(hcFixtureRules(),
			fakecli.Rule{Argv: []string{"get", "worker", "--json"}, Stdout: hcReadyWorker},
			fakecli.Rule{Argv: []string{"get", "p2", "--json"}, Stdout: hcReadyWorker})
		if _, err := fakecli.Install(t, bin, "hc", rules); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(sd, 0o700); err != nil {
			t.Fatal(err)
		}
		row := strings.Join([]string{"worker", "p2", "omp", "worker", "anthropic", "1", cwd, "now", ompFixtureModel, "ask", "worker", "", "false", "", "high", "inherit"}, "\t")
		if err := os.WriteFile(filepath.Join(sd, "agents.tsv"), []byte("#name\tpane\n"+row+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		exit, _, _, _ := spawnHcExitWithConn(t, bin, args, ctx, env, cwd, newFakeSpawnRPCConn(rpcHelloSuccess+"\n"+rpcRunSuccess+"\n"))
		if exit == nil || exit.Code != 4 || !strings.Contains(exit.Msg, "already has a roster row") {
			t.Fatalf("exit=%v", exit)
		}
	})
}

func TestSpawnManagedOMPRefusesWhileSameNameLifecycleIsLocked(t *testing.T) {
	cwd, bin, _, env, ctx, sd := managedOMPFixture(t)
	if _, err := fakecli.Install(t, bin, "hc", hcFixtureRules()); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(sd, 0o700); err != nil {
		t.Fatal(err)
	}
	unlock, err := core.TryLockWorkerLifecycle(sd, "worker")
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()
	args := []string{"worker", "--fresh", "--mcp", "inherit", "--approvals", "ask", "--model", ompFixtureModel, "--effort", "high"}
	conn := newFakeSpawnRPCConn(rpcHelloSuccess + "\n" + rpcRunSuccess + "\n")

	exit, _, _, calls := spawnHcExitWithConn(t, bin, args, ctx, env, cwd, conn)
	if exit == nil || exit.Code != 4 || !strings.Contains(exit.Msg, "cannot reserve managed OMP worker 'worker'") {
		t.Fatalf("exit=%v", exit)
	}
	if _, err := os.Stat(ompevents.StatePath(sd, "worker")); !os.IsNotExist(err) {
		t.Fatalf("refusal published a binding: %v", err)
	}
	if row := core.RosterLine(sd, "worker"); row != "" {
		t.Fatalf("refusal published a roster row: %q", row)
	}
	if strings.Contains(string(conn.getWritten()), "terminal.run") {
		t.Fatalf("refusal requested terminal.run")
	}
	assertHcOnlyReads(t, bin, calls)
}

// TestSpawnManagedOMPBlockedStartBindsRetainedOpening is the GitHub #62
// F2 regression: a managed OMP start that the first-use gate blocks (exit
// 7, blocked_at_startup) is a retained live worker, and dispatch admits
// only on the bound address. The spawn must run the same post-start join a
// successful start runs, so the retained roster row already carries the
// terminal binding the operator's later dispatch requires. Without the
// join the row keeps an anchored opening and an empty binding, and the
// first dispatch after the wizard refuses forever.
func TestSpawnManagedOMPBlockedStartBindsRetainedOpening(t *testing.T) {
	skipUnlessManagedOMPEvidence(t) // the join reads the private binding through the no-follow open
	cwd, bin, state, env, ctx, sd := managedOMPFixture(t)
	wizard, err := os.ReadFile(filepath.Join("..", "startup", "testdata", "omp-wizard-captured.txt"))
	if err != nil {
		t.Fatal(err)
	}
	wizardBody, err := json.Marshal(map[string]any{"text": string(wizard), "complete": true, "how": "screen"})
	if err != nil {
		t.Fatal(err)
	}
	rules := append(hcFixtureRules(),
		fakecli.Rule{Argv: []string{"get", "t7", "--json"}, Stdout: managedOMPRecord("t7", "worker", "sX", "live", "idle", managedOMPPID)},
		fakecli.Rule{Argv: []string{"read", "t7", "--lines", "0", "--json"}, Call: 1, Stdout: string(wizardBody)},
		managedOMPReadEditor(),
	)
	if _, err := fakecli.Install(t, bin, "hc", rules); err != nil {
		t.Fatal(err)
	}
	conn := newFakeSpawnRPCConn(rpcHelloSuccess + "\n" + rpcRunSuccess + "\n")
	conn.beforeRead = func(req []byte) {
		if strings.Contains(string(req), "terminal.run") {
			managedOMPEvents(sd, "worker", "t7", false)
		}
	}
	exit, out, stderr, calls := spawnHcExitWithConn(t, bin,
		[]string{"worker", "--mcp", "inherit", "--approvals", "ask", "--model", ompFixtureModel, "--effort", "high"}, ctx, env, cwd, conn)
	if exit == nil || exit.Code != 7 {
		t.Fatalf("exit=%+v, want exit 7 for the blocked managed start", exit)
	}
	if !spawnJSONHasField(t, out.String(), `"status": "blocked_at_startup"`) || !spawnJSONHasField(t, out.String(), `"pane_id": "t7"`) {
		t.Fatalf("spawn result: %s", out.String())
	}
	row := rosterRow(t, state, "sX")
	if row[0] != "worker" || row[1] != "t7" || row[2] != "omp" {
		t.Fatalf("roster row %v, want the retained live row for t7", row)
	}
	bound, ok := ompevents.ReadLaunchState(context.Background(), sd, "worker")
	if !ok || bound.Generation == "" || bound.Terminal != "t7" {
		t.Fatalf("blocked start left the retained opening unbound: %+v ok=%v; dispatch can never join it", bound, ok)
	}
	if !bound.RecoveryPending {
		t.Fatal("blocked start must mark the bound launch pending first-use recovery; independent compact would type into the wizard")
	}
	msg := stderr.String()
	for _, want := range []string{"first-use setup wizard", "Escape", "dispatch"} {
		if !strings.Contains(msg, want) {
			t.Fatalf("stderr = %q, want the operator guidance naming %q", msg, want)
		}
	}
	for _, c := range calls {
		if (c.Argv[0] == "kill" || c.Argv[0] == "rm") && len(c.Argv) > 1 && c.Argv[1] == "t7" {
			t.Fatalf("the blocked start cleaned up the retained terminal: %v", c.Argv)
		}
	}
}

// TestSpawnOMPStartupOneSidedFooterKeepsLegacyReady is the GitHub #62
// review F2 differential, ported from the reviewer's control: the captured
// gate frame shades the skip hint on one side only, a frame the legacy
// spawn observation window admitted before the managed gate existed. The
// legacy window must still admit it immediately — no animation polling —
// while the managed path holds the same frame through its artwork rule.
// The inset both-sided hint keeps the animation path it always had and
// resolves on the settled wizard.
func TestSpawnOMPStartupOneSidedFooterKeepsLegacyReady(t *testing.T) {
	frame, err := os.ReadFile("../startup/testdata/omp-splash-gate.txt")
	if err != nil {
		t.Fatal(err)
	}
	oneSided := string(frame)
	lines := strings.Split(oneSided, "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		if strings.Contains(lines[i], "press ⏎ to skip") {
			lines[i] = "░░ press ⏎ to skip ░░"
			break
		}
	}
	bothSided := strings.Join(lines, "\n")
	for _, tc := range []struct {
		name, frame string
		reads       int
		code        int
	}{
		{"one-sided footer admits immediately", oneSided, 1, 0},
		// The inset hint keeps the animation path: the window polls, the
		// settled wizard answers the second read, and the legacy window
		// blocks on the wizard exactly as it did before the managed gate.
		{"inset both-sided footer polls the animation", bothSided, 2, 7},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const pane = "w1:p2"
			rules := []fakecli.Rule{{
				Argv: []string{"agent", "read", pane, "--source", "visible"},
				Call: 2, Stdout: ompWizardScreen,
			}}
			f := newOMPSpawnFixture(t, append(append([]fakecli.Rule{}, rules...), ompStartupRules(pane, tc.frame)...)...)
			code, _, _, _, calls := runLaneModelSpawn(t, f, ompStartupArgs(pane))
			observed := ompStartupCalls(t, calls, pane)
			t.Logf("legacy_spawn_exit=%d observations=%v", code, observed)
			if code != tc.code {
				t.Fatalf("legacy spawn must preserve the prior %s behavior, got exit %d want %d", tc.name, code, tc.code)
			}
			reads := 0
			for _, command := range observed {
				if command == "read" {
					reads++
				}
			}
			if reads != tc.reads {
				t.Fatalf("observation reads=%d want %d: %v", reads, tc.reads, observed)
			}
			if tc.reads == 1 && strings.Join(observed, " ") != "start get read get" {
				t.Fatalf("the admitted frame must not trigger animation polling: %v", observed)
			}
		})
	}
}
