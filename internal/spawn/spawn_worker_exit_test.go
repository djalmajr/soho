package spawn

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/testutil/fakecli"
	"github.com/djalmajr/soho/internal/workerexit"
)

const workerExitPID = int64(54449)

// managedCoreRecord is the exact live Core observation a managed join needs:
// address, name, workspace, creation time and native PID. Renamed workers use
// a different address and name, so both are parameters rather than literals.
func managedCoreRecord(address, name, app, state string) string {
	return fmt.Sprintf(`{"address":%q,"name":%q,"state":"live","reported":true,"parent":"t1","created_ms":1795828533311,"labels":{"soho.session":"sX"},"status":{"state":%q,"app":%q},"pid":54449}`, address, name, state, app)
}

func workerExitRecord(app, state string) string {
	return managedCoreRecord("t7", "worker", app, state)
}

// seedWorkerExitReceipt writes the private receipt at the terminal.run seam,
// using the root this spawn actually placed in the wrapper argv and the PID
// from the exact Core record. Only bytes this launch could own are written.
// cleanupWorkerExitRoot removes the fixture root the wrapper argv carried, and
// only a real directory named /tmp/wx-*, never a symlink or any other path.
func cleanupWorkerExitRoot(t *testing.T, root string) {
	t.Helper()
	t.Cleanup(func() {
		if !strings.HasPrefix(root, "/tmp/wx-") {
			return
		}
		if info, err := os.Lstat(root); err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
			return
		}
		_ = os.RemoveAll(root)
	})
}

func seedWorkerExitReceipt(t *testing.T, conn *fakeSpawnRPCConn) {
	seedWorkerExitReceiptAt(t, conn, "t7")
}

// seedWorkerExitReceiptAt binds the receipt to a specific terminal address,
// for fixtures whose managed worker lands on a new address such as t8.
func seedWorkerExitReceiptAt(t *testing.T, conn *fakeSpawnRPCConn, address string) {
	conn.beforeRead = func(req []byte) {
		written := string(req)
		if !strings.Contains(written, "terminal.run") || !strings.Contains(written, workerexit.Mode) {
			return
		}
		var envelope map[string]any
		if json.Unmarshal([]byte(written[:strings.Index(written, "\n")]), &envelope) != nil {
			return
		}
		params, _ := envelope["params"].(map[string]any)
		argv, _ := params["argv"].([]any)
		tokens := make([]string, 0, len(argv))
		for _, token := range argv {
			tokens = append(tokens, fmt.Sprint(token))
		}
		for i, token := range tokens {
			if token != workerexit.Mode {
				continue
			}
			if i+3 >= len(tokens) || tokens[i+1] != "--root" {
				return
			}
			programAt := i + 3
			if tokens[i+3] == "--adapter" {
				programAt = i + 5
			}
			if programAt >= len(tokens) || tokens[programAt] != "--" || programAt+1 >= len(tokens) {
				return
			}
			receipt := workerexit.Receipt{Version: workerexit.Version, Identity: workerexit.Identity{
				Terminal: address, Nonce: "0123456789abcdef0123456789abcdef",
				SupervisorPID: int(workerExitPID), ChildPID: int(workerExitPID) + 1,
			}}
			cleanupWorkerExitRoot(t, tokens[i+2])
			body, _ := json.Marshal(receipt)
			_ = os.WriteFile(filepath.Join(tokens[i+2], workerexit.ReceiptFile), append(body, '\n'), 0o600)
			return
		}
	}
}

// soh578DeadPID returns a PID proved not running: it spawns a short-lived
// child (the test binary running no test), waits for it to exit, and returns
// its PID, retrying while the PID collides with the fixture supervisor PID
// or with PID 1 (always running).
func soh578DeadPID(t *testing.T) int {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for attempt := 0; attempt < 100; attempt++ {
		cmd := exec.Command(exe, "-test.run=^$", "-test.timeout=60s")
		if err := cmd.Run(); err != nil {
			t.Fatalf("dead-pid child: %v", err)
		}
		if pid := cmd.Process.Pid; pid > 1 && pid != int(workerExitPID) {
			return pid
		}
	}
	t.Fatal("no dead PID distinct from the fixture supervisor PID")
	return 0
}

func TestSpawnNativeClaudeUsesOwnedSupervisor(t *testing.T) {
	skipUnlessWorkerExitSupervisorBuilt(t) // the owned supervisor wrapper is built only where worker-exit supervision is built
	cwd, bin, state, env, ctx := hcSpawnFixture(t, "worker", "claude")
	rules := append(hcFixtureRules(),
		fakecli.Rule{Argv: []string{"get", "t7", "--json"}, Call: 1, Stdout: workerExitRecord("claude", "idle")},
		fakecli.Rule{Argv: []string{"get", "t7", "--json"}, Call: 2, Stdout: workerExitRecord("claude", "idle")},
		fakecli.Rule{Argv: []string{"get", "t7", "--json"}, Call: 3, Stdout: workerExitRecord("claude", "idle")},
	)
	if _, err := fakecli.Install(t, bin, "hc", rules); err != nil {
		t.Fatal(err)
	}
	conn := newFakeSpawnRPCConn(rpcHelloSuccess + "\n" + rpcRunSuccess + "\n")
	seedWorkerExitReceipt(t, conn)
	out, _, calls := spawnHcWithConn(t, bin, []string{"worker", "--model", "provider/model"}, ctx, env, cwd, conn)
	assertHcOnlyReads(t, bin, calls)
	if !spawnJSONHasField(t, out.String(), `"status": "ready"`) || !spawnJSONHasField(t, out.String(), `"pane_id": "t7"`) {
		t.Fatalf("spawn result %s", out.String())
	}
	_, params := parseTerminalRunReq(t, conn.getWritten())
	argv, _ := params["argv"].([]any)
	tokens := make([]string, 0, len(argv))
	for _, token := range argv {
		tokens = append(tokens, fmt.Sprint(token))
	}
	marker := -1
	for i, token := range tokens {
		if token == workerexit.Mode {
			marker = i
		}
	}
	if marker < 0 || tokens[marker+1] != "--root" || !workerexit.ValidRoot(tokens[marker+2]) || tokens[marker+3] != "--" {
		t.Fatalf("wrapper argv %q", tokens)
	}
	if !strings.Contains(strings.Join(tokens, "\x00"), "--model\x00provider/model") {
		t.Fatalf("assistant argv changed: %q", tokens)
	}
	session, err := workerexit.LookupLaunch(filepath.Join(state, "sX"), "t7")
	if err != nil || session.Kind != "claude" || session.Workspace != "sX" || session.Root != tokens[marker+2] {
		t.Fatalf("index %+v err=%v", session, err)
	}
}

func TestSpawnNativeGrokUsesOwnedSupervisor(t *testing.T) {
	skipUnlessWorkerExitSupervisorBuilt(t) // the launch index only exists where the managed supervisor is built
	cwd, bin, state, env, ctx := hcSpawnFixture(t, "worker", "grok")
	rules := append(hcFixtureRules(),
		fakecli.Rule{Argv: []string{"get", "t7", "--json"}, Call: 1, Stdout: workerExitRecord("grok", "idle")},
		fakecli.Rule{Argv: []string{"get", "t7", "--json"}, Call: 2, Stdout: workerExitRecord("grok", "idle")},
		fakecli.Rule{Argv: []string{"get", "t7", "--json"}, Call: 3, Stdout: workerExitRecord("grok", "idle")},
	)
	if _, err := fakecli.Install(t, bin, "hc", rules); err != nil {
		t.Fatal(err)
	}
	conn := newFakeSpawnRPCConn(rpcHelloSuccess + "\n" + rpcRunSuccess + "\n")
	seedWorkerExitReceipt(t, conn)
	out, _, _ := spawnHcWithConn(t, bin, []string{"worker", "--model", "provider/model"}, ctx, env, cwd, conn)
	if !spawnJSONHasField(t, out.String(), `"status": "ready"`) {
		t.Fatalf("spawn result %s", out.String())
	}
	session, err := workerexit.LookupLaunch(filepath.Join(state, "sX"), "t7")
	if err != nil || session.Kind != "grok" {
		t.Fatalf("index %+v err=%v", session, err)
	}
}

func TestSpawnNativeCodexUsesOwnedAdapter(t *testing.T) {
	skipUnlessWorkerExitSupervisorBuilt(t) // the owned codex adapter wrapper is built only where worker-exit supervision is built
	cwd, bin, state, env, ctx := hcSpawnFixture(t, "worker", "codex")
	rules := append(hcFixtureRules(),
		fakecli.Rule{Argv: []string{"get", "t7", "--json"}, Call: 1, Stdout: workerExitRecord("codex", "idle")},
		fakecli.Rule{Argv: []string{"get", "t7", "--json"}, Call: 2, Stdout: workerExitRecord("codex", "idle")},
		fakecli.Rule{Argv: []string{"get", "t7", "--json"}, Call: 3, Stdout: workerExitRecord("codex", "idle")},
	)
	if _, err := fakecli.Install(t, bin, "hc", rules); err != nil {
		t.Fatal(err)
	}
	conn := newFakeSpawnRPCConn(rpcHelloSuccess + "\n" + rpcRunSuccess + "\n")
	seedWorkerExitReceipt(t, conn)
	out, _, calls := spawnHcWithConn(t, bin, []string{"worker", "--model", "provider/model"}, ctx, env, cwd, conn)
	assertHcOnlyReads(t, bin, calls)
	if !spawnJSONHasField(t, out.String(), `"status": "ready"`) {
		t.Fatalf("spawn result %s", out.String())
	}
	_, params := parseTerminalRunReq(t, conn.getWritten())
	argv, _ := params["argv"].([]any)
	tokens := make([]string, 0, len(argv))
	for _, token := range argv {
		tokens = append(tokens, fmt.Sprint(token))
	}
	joined := strings.Join(tokens, "\x00")
	if !strings.Contains(joined, workerexit.Mode+"\x00--root") ||
		!strings.Contains(joined, "--adapter\x00codex") || !strings.Contains(joined, "--\x00") {
		t.Fatalf("codex adapter argv %q", joined)
	}
	if strings.Contains(joined, "--remote") {
		t.Fatalf("wrapper argv injected a shared-daemon remote: %q", joined)
	}
	// launchArgs decides the exact model/approval spellings; the adapter must
	// keep them byte for byte rather than invent its own flags.
	for _, want := range []string{"-m\x00provider/model", "--approve-for-me", "-c\x00check_for_update_on_startup=false"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("assistant flag %q missing from %q", want, joined)
		}
	}
	session, err := workerexit.LookupLaunch(filepath.Join(state, "sX"), "t7")
	if err != nil || session.Kind != "codex" || session.Workspace != "sX" {
		t.Fatalf("index %+v err=%v", session, err)
	}
}

func TestSpawnWorkerExitRefusesMismatchedReceipt(t *testing.T) {
	skipUnlessWorkerExitSupervisorBuilt(t) // the mismatched-receipt refusal is the managed worker-exit join
	cwd, bin, _, env, ctx := hcSpawnFixture(t, "worker", "claude")
	rules := append(hcFixtureRules(),
		fakecli.Rule{Argv: []string{"get", "t7", "--json"}, Call: 1, Stdout: workerExitRecord("claude", "idle")},
		fakecli.Rule{Argv: []string{"get", "t7", "--json"}, Call: 2, Stdout: workerExitRecord("claude", "idle")},
		fakecli.Rule{Argv: []string{"get", "t7", "--json"}, Call: 3, Stdout: workerExitRecord("claude", "idle")},
	)
	if _, err := fakecli.Install(t, bin, "hc", rules); err != nil {
		t.Fatal(err)
	}
	conn := newFakeSpawnRPCConn(rpcHelloSuccess + "\n" + rpcRunSuccess + "\n")
	// Seed a receipt that names a different supervisor PID.
	conn.beforeRead = func(req []byte) {
		if !strings.Contains(string(req), "terminal.run") {
			return
		}
		var envelope map[string]any
		written := string(req)
		_ = json.Unmarshal([]byte(written[:strings.Index(written, "\n")]), &envelope)
		params, _ := envelope["params"].(map[string]any)
		argv, _ := params["argv"].([]any)
		for i, token := range argv {
			if fmt.Sprint(token) != workerexit.Mode {
				continue
			}
			root := fmt.Sprint(argv[i+2])
			cleanupWorkerExitRoot(t, root)
			receipt := workerexit.Receipt{Version: workerexit.Version, Identity: workerexit.Identity{
				Terminal: "t7", Nonce: "0123456789abcdef0123456789abcdef",
				SupervisorPID: soh578DeadPID(t), ChildPID: int(workerExitPID) + 1,
			}}
			body, _ := json.Marshal(receipt)
			_ = os.WriteFile(filepath.Join(root, workerexit.ReceiptFile), append(body, '\n'), 0o600)
			return
		}
	}
	exit, _, _, calls := spawnHcExitWithConn(t, bin, []string{"worker", "--model", "provider/model"}, ctx, env, cwd, conn)
	if exit == nil || exit.Code != 4 || !strings.Contains(exit.Msg, "receipt does not name this terminal and supervisor") {
		t.Fatalf("exit=%v", exit)
	}
	for _, call := range calls {
		if (call.Argv[0] == "kill" || call.Argv[0] == "rm") && len(call.Argv) > 1 && call.Argv[1] == "t7" {
			t.Fatalf("refused launch removed the terminal: %v", call.Argv)
		}
	}
}
