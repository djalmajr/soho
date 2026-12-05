package spawn

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/testutil/fakecli"
	"github.com/djalmajr/soho/internal/workerexit"
)

// receiptRootOf reads the owned root from the actual terminal.run argv, the
// same place a real supervisor would publish its receipt.
func receiptRootOf(req []byte) string {
	written := string(req)
	if !strings.Contains(written, "terminal.run") || !strings.Contains(written, workerexit.Mode) {
		return ""
	}
	line := written[:strings.Index(written, "\n")]
	var envelope map[string]any
	if json.Unmarshal([]byte(line), &envelope) != nil {
		return ""
	}
	params, _ := envelope["params"].(map[string]any)
	argv, _ := params["argv"].([]any)
	for i, token := range argv {
		if fmt.Sprint(token) != workerexit.Mode || i+2 >= len(argv) {
			continue
		}
		for j := i + 1; j+1 < len(argv); j++ {
			if fmt.Sprint(argv[j]) == "--root" {
				return fmt.Sprint(argv[j+1])
			}
		}
	}
	return ""
}

// scheduleReceipt publishes the observed receipt from a goroutine once the
// fake Core sees terminal.run. The publish mirrors the real supervisor
// (workerexit writeReceipt): serialize the body, write a complete private
// sibling file, rename it onto the final leaf. Publishing straight onto the
// observed leaf would let the poll in joinWorkerExit read a half-written file
// (its Lstat has passed) and refuse the launch as malformed. The goroutine is
// joined from a cleanup registered here, which runs before the fixture's own
// cleanups, and a serialization or write failure fails the test.
func scheduleReceipt(t *testing.T, conn *fakeSpawnRPCConn, delay time.Duration, mutate func(*workerexit.Receipt)) {
	var pending sync.WaitGroup
	t.Cleanup(pending.Wait)
	conn.beforeRead = func(req []byte) {
		root := receiptRootOf(req)
		if root == "" {
			return
		}
		// Cleanups run last-registered first: join the publisher before the
		// root it writes into is removed.
		cleanupWorkerExitRoot(t, root)
		t.Cleanup(pending.Wait)
		pending.Add(1)
		go func() {
			defer pending.Done()
			time.Sleep(delay)
			receipt := workerexit.Receipt{Version: workerexit.Version, Identity: workerexit.Identity{
				Terminal: "t7", Nonce: "0123456789abcdef0123456789abcdef",
				SupervisorPID: 54449, ChildPID: 54450,
			}}
			if mutate != nil {
				mutate(&receipt)
			}
			body, err := json.Marshal(receipt)
			if err != nil {
				t.Errorf("serialize fixture receipt: %v", err)
				return
			}
			if err := platform.AtomicWrite(filepath.Join(root, workerexit.ReceiptFile), string(append(body, '\n'))); err != nil {
				t.Errorf("publish fixture receipt: %v", err)
			}
		}()
	}
}

func lateReceiptFixture(t *testing.T, rules []fakecli.Rule) (string, string, platform.Env, *core.Config) {
	t.Helper()
	cwd, bin, _, env, ctx := hcSpawnFixture(t, "worker", "opencode")
	all := append(hcFixtureRules(), rules...)
	if _, err := fakecli.Install(t, bin, "hc", all); err != nil {
		t.Fatal(err)
	}
	return cwd, bin, env, ctx
}

func receiptRules(stdout string) []fakecli.Rule {
	return []fakecli.Rule{
		{Argv: []string{"get", "t7", "--json"}, ArgvPrefix: true, Stdout: stdout},
		opencodeInputReadyRead(),
	}
}

func TestSpawnOpenCodeWaitsForLateReceipt(t *testing.T) {
	skipUnlessWorkerExitSupervisorBuilt(t) // the receipt wait runs inside the managed worker-exit join, armed only where supervision is built
	cwd, bin, env, ctx := lateReceiptFixture(t, receiptRules(opencodeWorkerRecord("idle")))
	conn := newFakeSpawnRPCConn(rpcHelloSuccess + "\n" + rpcRunSuccess + "\n")
	scheduleReceipt(t, conn, 800*time.Millisecond, nil)
	start := time.Now()
	out, _, calls := spawnHcWithConn(t, bin, []string{"worker", "--model", "provider/model", "--timeout", "2s"}, ctx, env, cwd, conn)
	if elapsed := time.Since(start); elapsed < 700*time.Millisecond {
		t.Fatalf("registration completed without waiting for the late receipt: %s", elapsed)
	}
	assertHcOnlyReads(t, bin, calls)
	if !spawnJSONHasField(t, out.String(), `"status": "ready"`) {
		t.Fatalf("spawn result %s", out.String())
	}
}

// TestSpawnOpenCodeJoinBudgetFloorsShortTimeout fails against a join that
// budgets only the remaining caller allowance: with --timeout 500ms the old
// budget refuses at ~500ms, but the receipt floor keeps the join alive and
// the receipt published at 1s binds the launch. The floor is shrunk to 2s so
// the test never waits out the production 45s floor.
func TestSpawnOpenCodeJoinBudgetFloorsShortTimeout(t *testing.T) {
	skipUnlessWorkerExitSupervisorBuilt(t) // the floored budget is the managed worker-exit join
	oldFloor := openCodeReceiptFloor
	openCodeReceiptFloor = 2 * time.Second
	t.Cleanup(func() { openCodeReceiptFloor = oldFloor })
	cwd, bin, env, ctx := lateReceiptFixture(t, receiptRules(opencodeWorkerRecord("idle")))
	conn := newFakeSpawnRPCConn(rpcHelloSuccess + "\n" + rpcRunSuccess + "\n")
	scheduleReceipt(t, conn, 1*time.Second, nil)
	start := time.Now()
	out, _, calls := spawnHcWithConn(t, bin, []string{"worker", "--model", "provider/model", "--timeout", "500ms"}, ctx, env, cwd, conn)
	if elapsed := time.Since(start); elapsed < 900*time.Millisecond {
		t.Fatalf("join gave up before the receipt floor: %s", elapsed)
	}
	assertHcOnlyReads(t, bin, calls)
	if !spawnJSONHasField(t, out.String(), `"status": "ready"`) {
		t.Fatalf("spawn result %s", out.String())
	}
}

// TestOpenCodeJoinBudgetKeepsLargerAllowance pins the floor's two directions:
// an allowance below the floor is raised to it, and one above it is kept
// whole, so the floor never cuts a larger budget (hostile --timeout markers).
func TestOpenCodeJoinBudgetKeepsLargerAllowance(t *testing.T) {
	oldFloor := openCodeReceiptFloor
	openCodeReceiptFloor = 2 * time.Second
	t.Cleanup(func() { openCodeReceiptFloor = oldFloor })
	if got := openCodeJoinBudget(time.Millisecond); got != 2*time.Second {
		t.Fatalf("tiny allowance %s, want the floor 2s", got)
	}
	if got := openCodeJoinBudget(2 * time.Second); got != 2*time.Second {
		t.Fatalf("equal allowance %s, want the floor 2s", got)
	}
	if got := openCodeJoinBudget(5 * time.Second); got != 5*time.Second {
		t.Fatalf("larger allowance %s, want it kept whole", got)
	}
}

func TestSpawnOpenCodeReceiptMissingUntilDeadline(t *testing.T) {
	skipUnlessWorkerExitSupervisorBuilt(t) // the missing-receipt deadline refusal is the managed worker-exit join
	// The receipt floor would otherwise hold this 500ms-allowance launch for
	// the production 45s floor before refusing; shrink it so the deadline
	// refusal stays prompt while still proving the floored budget expires.
	oldFloor := openCodeReceiptFloor
	openCodeReceiptFloor = 700 * time.Millisecond
	t.Cleanup(func() { openCodeReceiptFloor = oldFloor })
	cwd, bin, state, env, ctx := func() (string, string, string, platform.Env, *core.Config) {
		cwd, bin, _, env, ctx := hcSpawnFixture(t, "worker", "opencode")
		all := append(hcFixtureRules(), receiptRules(opencodeWorkerRecord("idle"))...)
		if _, err := fakecli.Install(t, bin, "hc", all); err != nil {
			t.Fatal(err)
		}
		return cwd, bin, filepath.Join(env["SOHO_DIR"], "sX"), env, ctx
	}()
	conn := newFakeSpawnRPCConn(rpcHelloSuccess + "\n" + rpcRunSuccess + "\n")
	exit, _, _, _ := spawnHcExitWithConn(t, bin, []string{"worker", "--model", "provider/model", "--timeout", "500ms"}, ctx, env, cwd, conn)
	if exit == nil || exit.Code != 4 || !strings.Contains(exit.Msg, "launch allowance elapsed") {
		t.Fatalf("exit=%v", exit)
	}
	if core.RosterLine(state, "worker") != "" {
		t.Fatal("missing receipt still registered the worker")
	}
}

func TestSpawnOpenCodeRefusesContradictoryReceipt(t *testing.T) {
	skipUnlessWorkerExitSupervisorBuilt(t) // the contradictory-receipt refusal is the managed worker-exit join
	cwd, bin, env, ctx := lateReceiptFixture(t, receiptRules(opencodeWorkerRecord("idle")))
	conn := newFakeSpawnRPCConn(rpcHelloSuccess + "\n" + rpcRunSuccess + "\n")
	scheduleReceipt(t, conn, 100*time.Millisecond, func(r *workerexit.Receipt) { r.SupervisorPID = 1 })
	exit, _, _, _ := spawnHcExitWithConn(t, bin, []string{"worker", "--model", "provider/model", "--timeout", "2s"}, ctx, env, cwd, conn)
	if exit == nil || exit.Code != 4 || !strings.Contains(exit.Msg, "receipt does not name this terminal and supervisor") {
		t.Fatalf("exit=%v", exit)
	}
}

func TestSpawnOpenCodeRefusesDepartedWorkerBeforeReceipt(t *testing.T) {
	skipUnlessWorkerExitSupervisorBuilt(t) // the departed-before-receipt refusal is the managed worker-exit join
	cwd, bin, _, env, ctx := hcSpawnFixture(t, "worker", "opencode")
	rules := []fakecli.Rule{
		{Argv: []string{"get", "t7", "--json"}, ArgvPrefix: true, Call: 1, Stdout: opencodeWorkerRecord("idle")},
		{Argv: []string{"get", "t7", "--json"}, ArgvPrefix: true, Call: 2, Stdout: opencodeWorkerRecord("idle")},
		{Argv: []string{"get", "t7", "--json"}, ArgvPrefix: true, Call: 3, Stdout: `{"address":"t7","state":"finished","reason":"exited","exit_code":0,"signal":null,"parent":"t1","created_ms":1795828533311,"labels":{"soho.session":"sX","soho.launch_profile":"opencode-primary-v2"},"status":{"state":"done","app":"opencode"},"pid":54449}`},
		{Argv: []string{"get", "t7", "--json"}, ArgvPrefix: true, Stdout: `{"address":"t7","state":"finished","reason":"exited","exit_code":0,"signal":null,"parent":"t1","created_ms":1795828533311,"labels":{"soho.session":"sX","soho.launch_profile":"opencode-primary-v2"},"status":{"state":"done","app":"opencode"},"pid":54449}`},
		opencodeInputReadyRead(),
	}
	all := append(hcFixtureRules(), rules...)
	if _, err := fakecli.Install(t, bin, "hc", all); err != nil {
		t.Fatal(err)
	}
	exit, _, _, _ := spawnHcExitWithConn(t, bin, []string{"worker", "--model", "provider/model", "--timeout", "2s"}, ctx, env, cwd, newFakeSpawnRPCConn(rpcHelloSuccess+"\n"+rpcRunSuccess+"\n"))
	if exit == nil || exit.Code != 4 || !strings.Contains(exit.Msg, "departed before its launch receipt was published") {
		t.Fatalf("exit=%v", exit)
	}
}

func opencodeRecordAt(pid int64, created string) string {
	return fmt.Sprintf(`{"address":"t7","name":"worker","state":"live","reported":true,"parent":"t1","created_ms":%s,"labels":{"soho.session":"sX","soho.launch_profile":"opencode-primary-v2"},"status":{"state":"idle","app":"opencode"},"pid":%d}`, created, pid)
}

func TestSpawnOpenCodeRefusesReplacedTerminalWithOwnReceipt(t *testing.T) {
	skipUnlessWorkerExitSupervisorBuilt(t) // both subtests exercise the managed worker-exit join's pinned-record recheck
	t.Run("original PID published", func(t *testing.T) {
		testSpawnOpenCodeRefusesReplacement(t, 54449)
	})
	t.Run("original PID not yet published", func(t *testing.T) {
		testSpawnOpenCodeRefusesReplacement(t, 0)
	})
}

func testSpawnOpenCodeRefusesReplacement(t *testing.T, originalPID int64) {
	t.Helper()
	cwd, bin, _, env, ctx := hcSpawnFixture(t, "worker", "opencode")
	first := opencodeRecordAt(originalPID, "1795828533311")
	replacement := opencodeRecordAt(54449, "1795828533312")
	// Start readiness (1) and the first join observation (Get 2, Departure 3)
	// see the original launch. Publish the replacement's receipt when the
	// second observation starts, after the startup code has pinned the first
	// record. The fake clock and subprocess scheduling cannot reorder this.
	rules := []fakecli.Rule{
		{Argv: []string{"get", "t7", "--json"}, ArgvPrefix: true, Call: 1, Stdout: first},
		{Argv: []string{"get", "t7", "--json"}, ArgvPrefix: true, Call: 2, Stdout: first},
		{Argv: []string{"get", "t7", "--json"}, ArgvPrefix: true, Call: 3, Stdout: first},
		{Argv: []string{"get", "t7", "--json"}, ArgvPrefix: true, Stdout: replacement},
		opencodeInputReadyRead(),
	}
	all := append(hcFixtureRules(), rules...)
	if _, err := fakecli.Install(t, bin, "hc", all); err != nil {
		t.Fatal(err)
	}
	conn := newFakeSpawnRPCConn()
	seedWorkerExitReceipt(t, conn)
	publish := conn.beforeRead
	var launchFrame []byte
	conn.beforeRead = func(frame []byte) {
		if receiptRootOf(frame) != "" {
			launchFrame = append([]byte(nil), frame...)
		}
	}
	gets := 0
	adjust := func(args []string, result platform.RunResult) platform.RunResult {
		if len(args) >= 2 && args[0] == "get" && args[1] == "t7" {
			gets++
			if gets == 4 {
				if len(launchFrame) == 0 {
					t.Fatal("terminal.run did not capture the private launch root")
				}
				publish(launchFrame)
			}
		}
		return result
	}
	exit, _, _, _ := spawnHcExitWithLaunch(t, bin, []string{"worker", "--model", "provider/model", "--timeout", "2s"}, ctx, env, cwd, conn, adjust)
	if gets != 5 {
		t.Fatalf("read %d terminal records, want the original and replacement observations", gets)
	}
	if exit == nil || exit.Code != 4 || !strings.Contains(exit.Msg, "exact Core record changed during startup") {
		t.Fatalf("exit=%v want a pinned-identity refusal", exit)
	}
}

func TestSpawnOpenCodeRefusesConflictingPositivePIDs(t *testing.T) {
	skipUnlessWorkerExitSupervisorBuilt(t) // the conflicting-PID refusal is the managed worker-exit join
	cwd, bin, _, env, ctx := hcSpawnFixture(t, "worker", "opencode")
	// Start readiness (1) and the join's Get (2) see PID 54449; the join's
	// Departure (3) reports a different positive PID for the same immutable
	// launch. That conflict must refuse instead of waiting as "not yet known".
	rules := []fakecli.Rule{
		{Argv: []string{"get", "t7", "--json"}, ArgvPrefix: true, Call: 1, Stdout: opencodeRecordAt(54449, "1795828533311")},
		{Argv: []string{"get", "t7", "--json"}, ArgvPrefix: true, Call: 2, Stdout: opencodeRecordAt(54449, "1795828533311")},
		{Argv: []string{"get", "t7", "--json"}, ArgvPrefix: true, Stdout: opencodeRecordAt(1, "1795828533311")},
		opencodeInputReadyRead(),
	}
	all := append(hcFixtureRules(), rules...)
	if _, err := fakecli.Install(t, bin, "hc", all); err != nil {
		t.Fatal(err)
	}
	exit, _, _, _ := spawnHcExitWithConn(t, bin, []string{"worker", "--model", "provider/model", "--timeout", "2s"}, ctx, env, cwd, newFakeSpawnRPCConn(rpcHelloSuccess+"\n"+rpcRunSuccess+"\n"))
	if exit == nil || exit.Code != 4 || !strings.Contains(exit.Msg, "two different supervisor PIDs") {
		t.Fatalf("exit=%v want a conflicting-PID refusal", exit)
	}
}

func TestSpawnOldKindDoesNotWaitForReceipt(t *testing.T) {
	// The old kind waits nothing, but the immediate refusal it proves is
	// printed by joinWorkerExit, which runs only for a managed launch:
	// workerExitManaged (internal/spawn/spawn_worker_exit.go) admits
	// darwin and linux only, so on Windows the claude launch has no
	// receipt phase to refuse at all and spawn reaches ready.
	skipUnlessWorkerExitSupervisorBuilt(t)
	cwd, bin, _, env, ctx := hcSpawnFixture(t, "worker", "claude")
	rules := append(hcFixtureRules(),
		fakecli.Rule{Argv: []string{"get", "t7", "--json"}, ArgvPrefix: true, Stdout: workerExitRecord("claude", "idle")},
	)
	if _, err := fakecli.Install(t, bin, "hc", rules); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	exit, _, _, _ := spawnHcExitWithConn(t, bin, []string{"worker", "--timeout", "2s"}, ctx, env, cwd, newFakeSpawnRPCConn(rpcHelloSuccess+"\n"+rpcRunSuccess+"\n"))
	if exit == nil || exit.Code != 4 || !strings.Contains(exit.Msg, "exact launch receipt is unavailable") {
		t.Fatalf("exit=%v want the old immediate refusal", exit)
	}
	if time.Since(start) > 1500*time.Millisecond {
		t.Fatal("old kind inherited the OpenCode receipt wait")
	}
}

// The production floor is the supervisor's startup limit plus the 5s margin,
// read before any test replaces it.
func TestOpenCodeReceiptFloorIsStartupLimitPlusMargin(t *testing.T) {
	if want := workerexit.OpenCodeStartupLimit + 5*time.Second; openCodeReceiptFloor != want {
		t.Fatalf("openCodeReceiptFloor = %s, want %s (startup limit plus 5s)", openCodeReceiptFloor, want)
	}
	if openCodeReceiptFloor != 45*time.Second {
		t.Fatalf("openCodeReceiptFloor = %s, want 45s with the default startup limit", openCodeReceiptFloor)
	}
}
