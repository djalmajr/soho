package spawn

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/hc"
	backend "github.com/djalmajr/soho/internal/hcbackend"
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
	// SOH-571: retries off, so this proves the single-attempt deadline
	// refusal (the retry itself is proven in spawn_soh571_retry_test.go).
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
	ctx.Entries["spawn_retries"] = core.ConfigEntry{Value: "0", Source: "user"}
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
	ctx.Entries["spawn_retries"] = core.ConfigEntry{Value: "0", Source: "user"} // SOH-571: single-attempt refusal proof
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
	ctx.Entries["spawn_retries"] = core.ConfigEntry{Value: "0", Source: "user"} // SOH-571: retries off keeps the immediate single refusal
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

// launchCall is one hc CLI launch a spawn made, with the deadline of the
// context the consumer handed to the transport. hcbackend derives that context
// from the consumer's own (a 30s backend default at most), so a shorter
// deadline is exactly the budget the consumer gave the call.
type launchCall struct {
	argv        []string
	at          time.Time
	deadline    time.Time
	hasDeadline bool
}

// spawnHcObserving runs one spawn like spawnHcExitWithLaunch and records every
// hc CLI launch with its context deadline. onLaunch runs in-process before the
// fake CLI, so a fixture event (such as publishing a receipt) can be anchored
// on an exact call instead of a sleep.
func spawnHcObserving(t *testing.T, bin string, argv []string, ctx *core.Config, env platform.Env, cwd string, conn *fakeSpawnRPCConn, onLaunch func(launchCall)) (exit *platform.ExitError, out, stderr *bytes.Buffer, calls []fakecli.Call, launches []launchCall) {
	t.Helper()
	oldOut, oldErr := platform.Stdout, platform.Stderr
	out, stderr = &bytes.Buffer{}, &bytes.Buffer{}
	platform.Stdout, platform.Stderr = out, stderr
	t.Cleanup(func() { platform.Stdout, platform.Stderr = oldOut, oldErr })

	client := hc.New(env)
	client.Connect = conn.Connect
	origLaunch := client.Launch
	client.Launch = func(callCtx context.Context, callEnv platform.Env, args ...string) platform.RunResult {
		call := launchCall{argv: append([]string(nil), args...), at: time.Now()}
		call.deadline, call.hasDeadline = callCtx.Deadline()
		launches = append(launches, call)
		if onLaunch != nil {
			onLaunch(call)
		}
		if len(args) > 0 && (args[0] == "run" || args[0] == "connect") {
			t.Fatalf("unexpected CLI %s call: %v", args[0], args)
		}
		return origLaunch(callCtx, callEnv, args...)
	}
	func() {
		defer func() {
			if value := recover(); value != nil {
				if e, ok := value.(*platform.ExitError); ok {
					exit = e
				} else {
					panic(value)
				}
			}
		}()
		cmdSpawnWithHcStarter(argv, ctx, env, cwd, func(c *core.Config, o *spawnOptions, k string, e platform.Env, a []string) {
			svc := backend.NewWithClient(e, client)
			startHcAgentUsingServices(c, o, k, e, a, svc)
		})
	}()
	return exit, out, stderr, hcCallLog(t, bin), launches
}

// firstJoinGet is the join's first fresh Core read: the first `get t7` launch
// after the model verification's screen reads. Its deadline carries the
// worker-exit budget the join consumer really received.
func firstJoinGet(t *testing.T, launches []launchCall) launchCall {
	t.Helper()
	read := false
	for _, call := range launches {
		if len(call.argv) == 0 {
			continue
		}
		if call.argv[0] == "read" {
			read = true
			continue
		}
		if read && call.argv[0] == "get" && len(call.argv) > 1 && call.argv[1] == "t7" {
			return call
		}
	}
	t.Fatal("the worker-exit join never read the terminal")
	return launchCall{}
}

// publishOpenCodeReceipt writes the private receipt a matching supervisor
// would publish for the fixture's launch: the exact terminal t7 record's
// supervisor PID and a positive child PID. It mirrors workerexit.writeReceipt
// (a complete sibling file renamed onto the leaf).
func publishOpenCodeReceipt(t *testing.T, root string) {
	t.Helper()
	if root == "" {
		t.Error("terminal.run did not expose the private receipt root")
		return
	}
	receipt := workerexit.Receipt{Version: workerexit.Version, Identity: workerexit.Identity{
		Terminal: "t7", Nonce: "0123456789abcdef0123456789abcdef",
		SupervisorPID: 54449, ChildPID: 54450,
	}}
	body, err := json.Marshal(receipt)
	if err != nil {
		t.Errorf("serialize fixture receipt: %v", err)
		return
	}
	if err := platform.AtomicWrite(filepath.Join(root, workerexit.ReceiptFile), string(append(body, '\n'))); err != nil {
		t.Errorf("publish fixture receipt: %v", err)
	}
}

// openCodeJoinFixture is one managed OpenCode Core launch whose effective-model
// verification spends a known part of the startup allowance and finishes
// inconclusive: the fixture PATH has no sqlite3, so the database is unreadable
// at once, and the footer never names a model, so the check retries until its
// retry window ends.
type openCodeJoinFixture struct {
	cwd     string
	bin     string
	state   string
	session string
	env     platform.Env
	ctx     *core.Config
	conn    *fakeSpawnRPCConn
	runAt   time.Time // when terminal.run reached the RPC connection
	root    string    // the private receipt root the wrapper argv carries
}

func newOpenCodeJoinFixture(t *testing.T) *openCodeJoinFixture {
	t.Helper()
	f := &openCodeJoinFixture{}
	f.cwd, f.bin, f.state, f.env, f.ctx = hcSpawnFixture(t, "worker", "opencode")
	f.session = filepath.Join(f.state, "sX")
	payload := func(text string) string {
		b, err := json.Marshal(map[string]any{"text": text, "complete": true})
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	rules := append(hcFixtureRules(),
		fakecli.Rule{Argv: []string{"get", "t7", "--json"}, ArgvPrefix: true, Stdout: opencodeWorkerRecord("idle")},
		// The readiness read answers the interactive bar; every later read is
		// the model check's footer, which never becomes usable.
		fakecli.Rule{Argv: []string{"read", "t7", "--lines", "0"}, ArgvPrefix: true, Call: 1, Stdout: payload("/repo  3.2K (1%)  ctrl+p commands\n")},
		fakecli.Rule{Argv: []string{"read", "t7", "--lines", "0"}, ArgvPrefix: true, Stdout: payload("hello\n")},
	)
	if _, err := fakecli.Install(t, f.bin, "hc", rules); err != nil {
		t.Fatal(err)
	}
	f.conn = newFakeSpawnRPCConn(rpcHelloSuccess + "\n" + rpcRunSuccess + "\n")
	f.conn.beforeRead = func(frame []byte) {
		if !strings.Contains(string(frame), "terminal.run") {
			return
		}
		if f.runAt.IsZero() {
			f.runAt = time.Now()
		}
		if root := receiptRootOf(frame); root != "" {
			f.root = root
			cleanupWorkerExitRoot(t, root)
		}
	}
	return f
}

// TestSpawnOpenCodeJoinUsesPostVerificationAllowance proves the Core join
// consumer of SOH-644 F2 through the normal managed OpenCode spawn: the
// effective-model verification spends a known part of the startup allowance
// (its whole footer retry window) and finishes inconclusive, and the
// worker-exit join that follows consumes what is left.
func TestSpawnOpenCodeJoinUsesPostVerificationAllowance(t *testing.T) {
	skipUnlessWorkerExitSupervisorBuilt(t) // the worker-exit join is the managed supervisor path
	const callerTimeout = 4 * time.Second
	// This fixture shrinks the verification window to two seconds, so the
	// verification spends about two seconds of the four-second allowance, and
	// a join that kept the pre-verification allowance would wait about two
	// seconds longer. The floor is shrunk below the remainder: at its
	// production 45 s it would raise both budgets to the same value and hide
	// the stale-budget negative control.
	oldWindow := openCodeModelRetryWindow
	openCodeModelRetryWindow = 2 * time.Second
	t.Cleanup(func() { openCodeModelRetryWindow = oldWindow })
	oldFloor := openCodeReceiptFloor
	openCodeReceiptFloor = 250 * time.Millisecond
	t.Cleanup(func() { openCodeReceiptFloor = oldFloor })
	argv := []string{"worker", "--model", "provider/model", "--timeout", "4s"}

	t.Run("refusal at the post-verification deadline keeps the terminal and root", func(t *testing.T) {
		f := newOpenCodeJoinFixture(t)
		f.ctx.Entries["spawn_retries"] = core.ConfigEntry{Value: "0", Source: "user"} // SOH-571: single attempt; the enriched final message follows
		exit, _, stderr, calls, launches := spawnHcObserving(t, f.bin, argv, f.ctx, f.env, f.cwd, f.conn, nil)
		join := firstJoinGet(t, launches)
		spent := join.at.Sub(f.runAt)
		if spent < 1500*time.Millisecond {
			t.Fatalf("the model verification spent only %s before the join; the fixture must spend a known part of the allowance", spent)
		}
		if !strings.Contains(stderr.String(), "could not read the effective model") {
			t.Fatalf("the model verification did not finish inconclusive: %s", stderr)
		}
		if !join.hasDeadline {
			t.Fatal("the join's Get ran without a deadline")
		}
		if got := join.deadline.Sub(f.runAt); got < callerTimeout-500*time.Millisecond || got > callerTimeout+750*time.Millisecond {
			t.Fatalf("join Get deadline is %s after terminal.run (verification spent %s), want the %s startup allowance minus that verification; a pre-verification allowance would be %s", got, spent, callerTimeout, callerTimeout+spent)
		}
		want := fmt.Sprintf("spawn: managed worker-exit terminal 't7' is not registered for this launch: the remaining launch allowance elapsed before the launch receipt was published; the terminal and its private root at %s are preserved for inspection; nothing was registered", f.root)
		if exit == nil || exit.Code != 4 {
			t.Fatalf("exit=%v want exit 4", exit)
		}
		if !strings.Contains(exit.Msg, want) || !strings.Contains(exit.Msg, "fallback inside the roster: soho spawn worker --kind pi --model provider/model") {
			t.Fatalf("diagnostic=%q want prefix %q plus the SOH-571 fallback", exit.Msg, want)
		}
		if core.RosterLine(f.session, "worker") != "" {
			t.Fatal("the refused join registered the worker")
		}
		for _, call := range calls {
			if len(call.Argv) > 0 && (call.Argv[0] == "kill" || call.Argv[0] == "rm") {
				t.Fatalf("the refused join closed the terminal: %v", call.Argv)
			}
		}
		if _, err := os.Lstat(filepath.Join(f.root, workerexit.ReceiptFile)); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("the refused join left a receipt in the root: %v", err)
		}
		if info, err := os.Stat(f.root); err != nil || !info.IsDir() {
			t.Fatalf("the refused join removed the receipt root: %v", err)
		}
	})

	t.Run("matching receipt inside the allowance registers", func(t *testing.T) {
		f := newOpenCodeJoinFixture(t)
		sawRead, published := false, false
		onLaunch := func(call launchCall) {
			if len(call.argv) == 0 {
				return
			}
			if call.argv[0] == "read" {
				sawRead = true
				return
			}
			if published || !sawRead || call.argv[0] != "get" || len(call.argv) < 2 || call.argv[1] != "t7" {
				return
			}
			published = true
			publishOpenCodeReceipt(t, f.root)
		}
		exit, out, stderr, _, _ := spawnHcObserving(t, f.bin, argv, f.ctx, f.env, f.cwd, f.conn, onLaunch)
		if exit != nil {
			t.Fatalf("exit=%+v stderr=%s", exit, stderr)
		}
		if !published {
			t.Fatal("the join never started; no receipt was published")
		}
		if !spawnJSONHasField(t, out.String(), `"status": "ready"`) || !spawnJSONHasField(t, out.String(), `"model_verified": false`) {
			t.Fatalf("spawn result %s", out.String())
		}
		if core.RosterLine(f.session, "worker") == "" {
			t.Fatal("a matching receipt inside the allowance did not register the worker")
		}
	})
}
