package spawn

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/testutil/fakecli"
	"github.com/djalmajr/soho/internal/workerexit"
)

// soh571ShrinkRetryDelays zeroes the production 2s/5s retry waits (SOH-571).
func soh571ShrinkRetryDelays(t *testing.T) {
	t.Helper()
	old := spawnRetryDelays
	spawnRetryDelays = []time.Duration{0, 0}
	t.Cleanup(func() { spawnRetryDelays = old })
}

// soh571StubSwapUnavailable keeps the final spawn message free of a memory
// pressure clause unless a test stubs a reading itself.
func soh571StubSwapUnavailable(t *testing.T) {
	t.Helper()
	old := platform.SwapUsage
	platform.SwapUsage = func(platform.Env) (int64, int64, bool) { return 0, 0, false }
	t.Cleanup(func() { platform.SwapUsage = old })
}

// soh571Run is one scripted claude spawn: succeedOnRun is the terminal.run
// attempt whose launch gets a valid receipt (0 = never), mode "mismatch"
// writes a receipt naming another supervisor on attempt 1, mode "other-name"
// answers every worker read with another terminal's name, and retries, when
// non-nil, sets spawn_retries.
type soh571Run struct {
	exit   *platform.ExitError
	out    string
	stderr string
	runs   int
	roots  []string
}

func runSoh571ClaudeSpawn(t *testing.T, succeedOnRun int, mode string, retries *int, model string) soh571Run {
	t.Helper()
	skipUnlessWorkerExitSupervisorBuilt(t)
	soh571ShrinkRetryDelays(t)
	soh571StubSwapUnavailable(t)
	cwd, bin, _, env, ctx := hcSpawnFixture(t, "worker", "claude")
	if retries != nil {
		ctx.Entries["spawn_retries"] = core.ConfigEntry{Value: fmt.Sprint(*retries), Source: "user"}
	}
	rules := hcFixtureRules()
	if mode == "name-exhausted" {
		// Every worker-<n> candidate nextHcName may try is already live, so
		// the retry after the first before-receipt failure finds no free
		// name and stops with the final message after one terminal.run.
		var live []string
		for i := 2; i <= 2+hcNameCandidates; i++ {
			live = append(live, fmt.Sprintf(`{"address":"t%d","name":"worker-%d","state":"live","labels":{"soho.session":"sX"}}`, 100+i, i))
		}
		for i := range rules {
			if len(rules[i].Argv) > 0 && rules[i].Argv[0] == "ls" {
				rules[i].Stdout = `{"terminals":[` + strings.Join(live, ",") + `]}`
			}
		}
	}
	rules = append(rules,
		fakecli.Rule{Argv: []string{"get", "t7", "--json"}, ArgvPrefix: true, Stdout: managedCoreRecord("t7", "worker", "claude", "idle")},
	)
	if _, err := fakecli.Install(t, bin, "hc", rules); err != nil {
		t.Fatal(err)
	}
	res := soh571Run{}
	conn := newFakeSpawnRPCConn(rpcHelloSuccess + "\n" + rpcRunSuccess + "\n")
	conn.beforeRead = func(req []byte) {
		root := receiptRootOf(req)
		if root == "" {
			return
		}
		res.runs++
		res.roots = append(res.roots, root)
		cleanupWorkerExitRoot(t, root)
		seed := mode == "mismatch" && res.runs == 1
		if res.runs == succeedOnRun {
			seed = true
		}
		if !seed {
			return
		}
		pid := int64(workerExitPID)
		if mode == "mismatch" {
			pid = 1
		}
		receipt := workerexit.Receipt{Version: workerexit.Version, Identity: workerexit.Identity{
			Terminal: "t7", Nonce: "0123456789abcdef0123456789abcdef",
			SupervisorPID: int(pid), ChildPID: int(workerExitPID) + 1,
		}}
		body, _ := json.Marshal(receipt)
		_ = os.WriteFile(filepath.Join(root, workerexit.ReceiptFile), append(body, '\n'), 0o600)
	}
	adjust := func(args []string, result platform.RunResult) platform.RunResult {
		if len(args) >= 2 && args[0] == "get" && args[1] == "t7" {
			name := "worker"
			if res.runs > 1 {
				name = fmt.Sprintf("worker-%d", res.runs)
			}
			if mode == "other-name" {
				name = "someone-else"
			}
			if mode == "departed" {
				// The worker exits during startup, before any receipt:
				// readiness sees the finished record at once.
				result.Stdout = fmt.Sprintf(`{"address":"t7","name":%q,"state":"finished","reason":"exited","exit_code":125,"signal":null,"parent":"t1","created_ms":1795828533311,"labels":{"soho.session":"sX"},"status":{"state":"done","app":"claude"},"pid":54449}`, name)
			} else {
				result.Stdout = managedCoreRecord("t7", name, "claude", "idle")
			}
		}
		return result
	}
	argv := []string{"worker", "--model", model}
	exit, out, stderr, _ := spawnHcExitWithLaunch(t, bin, argv, ctx, env, cwd, conn, adjust)
	res.exit, res.out, res.stderr = exit, out.String(), stderr.String()
	return res
}

// [E1] A worker-exit that fails before the receipt twice and succeeds the
// third time: the spawn succeeds and the two failed terminals are named as
// left for inspection, with their roots preserved (never closed/removed).
func TestSoh571RetriesBeforeReceiptThenSucceeds(t *testing.T) {
	res := runSoh571ClaudeSpawn(t, 3, "", nil, "provider/model")
	if res.exit != nil {
		t.Fatalf("exit=%+v stderr=%s", res.exit, res.stderr)
	}
	if !spawnJSONHasField(t, res.out, `"status": "ready"`) {
		t.Fatalf("spawn result %s", res.out)
	}
	if res.runs != 3 {
		t.Fatalf("terminal.run attempts=%d, want 3", res.runs)
	}
	if got := strings.Count(res.stderr, "left for inspection: t7"); got < 2 {
		t.Fatalf("failed terminals named %d times in %q, want at least 2", got, res.stderr)
	}
	if len(res.roots) != 3 || res.roots[0] == res.roots[1] || res.roots[1] == res.roots[2] {
		t.Fatalf("attempt roots %v, want three distinct roots", res.roots)
	}
	for i, root := range res.roots[:2] {
		if info, err := os.Stat(root); err != nil || !info.IsDir() {
			t.Fatalf("failed attempt %d root %s was removed: %v", i+1, root, err)
		}
	}
}

// [E2] A worker-exit that always fails before the receipt: three attempts,
// then the final message with the step, the fallback command and today's
// exit code (4).
func TestSoh571ExhaustsRetriesWithStepAndFallback(t *testing.T) {
	res := runSoh571ClaudeSpawn(t, 0, "", nil, "provider/model")
	if res.exit == nil || res.exit.Code != 4 {
		t.Fatalf("exit=%+v want code 4", res.exit)
	}
	if res.runs != 3 {
		t.Fatalf("terminal.run attempts=%d, want 3", res.runs)
	}
	for _, want := range []string{
		"the exact launch receipt is unavailable",
		"step reached: the worker-exit socket was not created",
		"attempts: 3",
		"left for inspection: t7",
		"fallback inside the roster: soho spawn worker --kind pi --model provider/model",
	} {
		if !strings.Contains(res.exit.Msg, want) {
			t.Fatalf("final message %q lacks %q", res.exit.Msg, want)
		}
	}
	if strings.Contains(res.exit.Msg, "memory pressure") {
		t.Fatalf("final message names memory pressure without a high reading: %q", res.exit.Msg)
	}
}

// [E3] spawn_retries=0 turns the retry off: one attempt only.
func TestSoh571RetriesOffRunsOneAttempt(t *testing.T) {
	zero := 0
	res := runSoh571ClaudeSpawn(t, 0, "", &zero, "provider/model")
	if res.exit == nil || res.exit.Code != 4 {
		t.Fatalf("exit=%+v want code 4", res.exit)
	}
	if res.runs != 1 {
		t.Fatalf("terminal.run attempts=%d, want 1 with spawn_retries=0", res.runs)
	}
	if !strings.Contains(res.exit.Msg, "attempts: 1") {
		t.Fatalf("final message %q lacks attempts: 1", res.exit.Msg)
	}
}

// [F2.1] spawn_retries=1 end to end: two attempts, then the final message
// naming attempts: 2.
func TestSoh571RetriesOneRunsTwoAttempts(t *testing.T) {
	one := 1
	res := runSoh571ClaudeSpawn(t, 0, "", &one, "provider/model")
	if res.exit == nil || res.exit.Code != 4 {
		t.Fatalf("exit=%+v want code 4", res.exit)
	}
	if res.runs != 2 {
		t.Fatalf("terminal.run attempts=%d, want 2 with spawn_retries=1", res.runs)
	}
	if !strings.Contains(res.exit.Msg, "attempts: 2") {
		t.Fatalf("final message %q lacks attempts: 2", res.exit.Msg)
	}
}

// [F2.2] spawn_retries=3 (the cap) end to end: four attempts, then the final
// message naming attempts: 4.
func TestSoh571RetriesCapThreeRunsFourAttempts(t *testing.T) {
	three := 3
	res := runSoh571ClaudeSpawn(t, 0, "", &three, "provider/model")
	if res.exit == nil || res.exit.Code != 4 {
		t.Fatalf("exit=%+v want code 4", res.exit)
	}
	if res.runs != 4 {
		t.Fatalf("terminal.run attempts=%d, want 4 with spawn_retries=3", res.runs)
	}
	if !strings.Contains(res.exit.Msg, "attempts: 4") {
		t.Fatalf("final message %q lacks attempts: 4", res.exit.Msg)
	}
}

// [F2.3] When the retry finds no free hc name (every worker-<n> candidate
// is live), the spawn stops after the single attempted terminal.run and
// the final message names attempts: 1, not the configured retries+1.
func TestSoh571RetryNextHcNameExhaustedAttemptCount(t *testing.T) {
	two := 2
	res := runSoh571ClaudeSpawn(t, 0, "name-exhausted", &two, "provider/model")
	if res.exit == nil || res.exit.Code != 4 {
		t.Fatalf("exit=%+v want code 4; stderr=%s", res.exit, res.stderr)
	}
	if res.runs != 1 {
		t.Fatalf("terminal.run attempts=%d, want 1 when nextHcName finds no free name", res.runs)
	}
	if !strings.Contains(res.exit.Msg, "attempts: 1") {
		t.Fatalf("final message %q lacks attempts: 1", res.exit.Msg)
	}
	if !strings.Contains(res.exit.Msg, "left for inspection: t7") {
		t.Fatalf("final message %q lacks the failed terminal", res.exit.Msg)
	}
}

// [F1] The memory-pressure clause follows the configured limit exactly:
// above the limit it emits, at the limit it does not, limit 0 (the off
// switch, mirroring core's pressure guard) never emits at any percentage,
// an invalid raw value falls back to the default 80, and a limit above
// 100 emits nothing at a reachable percentage.
func TestSoh571MemoryPressureLimitZero(t *testing.T) {
	old := platform.SwapUsage
	t.Cleanup(func() { platform.SwapUsage = old })
	cases := []struct {
		name string
		raw  string
		used int64
		want string
	}{
		{"limit80_above_emits", "80", 85, "memory pressure: swap 85% used"},
		{"limit80_at_emits_nothing", "80", 80, ""},
		{"limit0_low_emits_nothing", "0", 10, ""},
		{"limit0_high_emits_nothing", "0", 85, ""},
		{"invalid_raw_falls_back_to_default", "x", 85, "memory pressure: swap 85% used"},
		{"limit_above_100_emits_nothing", "150", 85, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctx := &core.Config{Entries: map[string]core.ConfigEntry{"pressure_swap_percent": {Value: tc.raw, Source: "user"}}}
			platform.SwapUsage = func(platform.Env) (int64, int64, bool) { return tc.used, 100, true }
			if got := workerExitMemoryPressure(ctx, platform.Env{}); got != tc.want {
				t.Fatalf("pressure_swap_percent=%q swap=%d%% clause=%q, want %q", tc.raw, tc.used, got, tc.want)
			}
		})
	}
}

// [E4] A failure after the receipt (a receipt naming another supervisor) is
// not retried and keeps today's message.
func TestSoh571AfterReceiptFailureNotRetried(t *testing.T) {
	res := runSoh571ClaudeSpawn(t, 0, "mismatch", nil, "provider/model")
	if res.exit == nil || res.exit.Code != 4 || !strings.Contains(res.exit.Msg, "receipt does not name this terminal and supervisor") {
		t.Fatalf("exit=%+v", res.exit)
	}
	if res.runs != 1 {
		t.Fatalf("terminal.run attempts=%d, want 1 (no retry after the receipt)", res.runs)
	}
	if strings.Contains(res.exit.Msg, "fallback inside the roster") {
		t.Fatalf("after-receipt refusal gained a retry suffix: %q", res.exit.Msg)
	}
}

// [E4] A failure of another kind (the fresh read naming another terminal)
// is not retried either.
func TestSoh571OtherFailureNotRetried(t *testing.T) {
	res := runSoh571ClaudeSpawn(t, 0, "other-name", nil, "provider/model")
	if res.exit == nil || res.exit.Code != 4 || !strings.Contains(res.exit.Msg, "names another terminal") {
		t.Fatalf("exit=%+v", res.exit)
	}
	if res.runs != 1 {
		t.Fatalf("terminal.run attempts=%d, want 1", res.runs)
	}
}

// [E6] Control: a successful first attempt prints nothing new (no retry or
// left-for-inspection noise) and runs once.
func TestSoh571ControlFirstSuccessSilent(t *testing.T) {
	res := runSoh571ClaudeSpawn(t, 1, "", nil, "provider/model")
	if res.exit != nil {
		t.Fatalf("exit=%+v stderr=%s", res.exit, res.stderr)
	}
	if res.runs != 1 {
		t.Fatalf("terminal.run attempts=%d, want 1", res.runs)
	}
	for _, unwanted := range []string{"left for inspection", "retrying with a new terminal", "fallback inside the roster"} {
		if strings.Contains(res.stderr, unwanted) || strings.Contains(res.out, unwanted) {
			t.Fatalf("successful first attempt printed %q: stderr=%q out=%q", unwanted, res.stderr, res.out)
		}
	}
}

// [E2][F1.1] A startup timeout while answering an approval dialog is
// attempted once even with spawn_retries=2: the worker is still live at
// the dialog, so no before-receipt worker-exit failure happened. Mirrors
// TestSpawnHcCodexHooksStalledRedrawDeadline (which must pass unchanged)
// and pins the retry count, not only the key count.
func TestSoh571StartupTimeoutAttemptedOnce(t *testing.T) {
	if raceDetector {
		t.Skip("needs a screen read inside stalledRedrawTimeoutMS")
	}
	soh571ShrinkRetryDelays(t)
	menu := "Hooks need review\n3 hooks are new or changed.\n\u203a 1. Review hooks\n  2. Trust all and continue\n  3. Continue without trusting\nenter confirm \u00b7 esc skip\n"
	cwd, bin, _, env, cfg := hcSpawnFixture(t, "reviewer", "codex")
	cfg.Entries["hooks_review"] = core.ConfigEntry{Value: "trust"}
	cfg.Entries["spawn_retries"] = core.ConfigEntry{Value: "2", Source: "user"}
	env["SOHO_WAIT_POLL_MS"] = stalledRedrawPollMS
	body, _ := json.Marshal(map[string]string{"text": menu})
	rules := append(hcFixtureRules(),
		fakecli.Rule{Argv: []string{"get", "t7", "--json"}, Stdout: `{"address":"t7","state":"live","reported":true,"status":{"state":"working"}}`},
		fakecli.Rule{Argv: []string{"read", "t7", "--lines", "0", "--json"}, Stdout: string(body)},
		fakecli.Rule{Argv: []string{"keys", "t7", "down", "--json"}},
		fakecli.Rule{Argv: []string{"kill", "t7", "--json"}},
		fakecli.Rule{Argv: []string{"rm", "t7", "--json"}},
	)
	if _, err := fakecli.Install(t, bin, "hc", rules); err != nil {
		t.Fatal(err)
	}
	conn := newFakeSpawnRPCConn()
	exit, _, stderr, calls := spawnHcExitWithLaunch(t, bin, []string{"reviewer", "--timeout", stalledRedrawTimeoutMS}, cfg, env, cwd, conn, nil)
	if exit == nil || exit.Code != 4 {
		t.Fatalf("exit=%v calls=%v stderr=%s", exit, calls, stderr)
	}
	if runs := parseAllTerminalRunReqs(t, conn.getWritten()); len(runs) != 1 {
		t.Fatalf("terminal.run attempts=%d with spawn_retries=2, want 1 on a startup timeout", len(runs))
	}
	var keys []string
	for _, c := range calls {
		if c.Argv[0] == "keys" {
			keys = append(keys, c.Argv[2])
		}
	}
	if len(keys) != 1 || keys[0] != "down" {
		t.Fatalf("keys=%v, want exactly one down", keys)
	}
	if strings.Contains(stderr.String(), "retrying with a new terminal") {
		t.Fatalf("startup timeout was retried: stderr=%s", stderr)
	}
}

// [F1.4] The departed-before-receipt failure still retries: a worker that
// exits during startup (the finished record) on every attempt runs three
// attempts with the default retries, then the final message.
func TestSoh571DepartedBeforeReceiptRetried(t *testing.T) {
	res := runSoh571ClaudeSpawn(t, 0, "departed", nil, "provider/model")
	if res.exit == nil || res.exit.Code != 4 {
		t.Fatalf("exit=%+v want code 4", res.exit)
	}
	if res.runs != 3 {
		t.Fatalf("terminal.run attempts=%d, want 3 for departed-before-receipt", res.runs)
	}
	for _, want := range []string{"was left for inspection", "attempts: 3"} {
		if !strings.Contains(res.exit.Msg, want) {
			t.Fatalf("final message %q lacks %q", res.exit.Msg, want)
		}
	}
}

// [F1.2] A blocked dialog (exit 7) is attempted once with
// spawn_retries=2: the blocked start finalizes, it never reaches a retry.
func TestSoh571BlockedDialogAttemptedOnce(t *testing.T) {
	skipUnlessWorkerExitSupervisorBuilt(t)
	soh571ShrinkRetryDelays(t)
	cwd, bin, _, env, ctx := hcSpawnFixture(t, "worker", "claude")
	ctx.Entries["spawn_retries"] = core.ConfigEntry{Value: "2", Source: "user"}
	rules := append(hcFixtureRules(),
		fakecli.Rule{Argv: []string{"get", "t7", "--json"}, Stdout: `{"address":"t7","state":"live","reported":true,"status":{"state":"blocked","msg":"permission: write to file"}}`},
		fakecli.Rule{Argv: []string{"read", "t7", "--lines", "0", "--json"}, Stdout: `{"text":"Permission prompt on screen\n"}`},
	)
	if _, err := fakecli.Install(t, bin, "hc", rules); err != nil {
		t.Fatal(err)
	}
	conn := newFakeSpawnRPCConn(rpcHelloSuccess + "\n" + rpcRunSuccess + "\n")
	exit, _, stderr, _ := spawnHcExitWithConn(t, bin, []string{"worker"}, ctx, env, cwd, conn)
	if exit == nil || exit.Code != 7 {
		t.Fatalf("exit=%v, want exit 7; stderr=%s", exit, stderr)
	}
	if runs := parseAllTerminalRunReqs(t, conn.getWritten()); len(runs) != 1 {
		t.Fatalf("terminal.run attempts=%d with spawn_retries=2, want 1 on a blocked dialog", len(runs))
	}
	if strings.Contains(stderr.String(), "retrying with a new terminal") {
		t.Fatalf("blocked dialog was retried: stderr=%s", stderr)
	}
}

// spawn_retries config (SOH-571 decision 1): key known, 0..3 accepted, the
// reader defaults to 2 and falls back to 2 on an out-of-range value.
func TestSoh571SpawnRetriesConfig(t *testing.T) {
	if !core.ConfigKeyOk("spawn_retries") {
		t.Fatal("spawn_retries is not a known config key")
	}
	for _, tc := range []struct {
		value string
		ok    bool
	}{
		{"0", true}, {"1", true}, {"2", true}, {"3", true},
		{"4", false}, {"-1", false}, {"x", false}, {"", false},
	} {
		if got := core.ConfigValueOk("spawn_retries", tc.value, platform.Env{}, ""); got != tc.ok {
			t.Fatalf("ConfigValueOk(spawn_retries=%q)=%v, want %v", tc.value, got, tc.ok)
		}
	}
	read := func(value string) int {
		ctx := &core.Config{Entries: map[string]core.ConfigEntry{}}
		if value != "" {
			ctx.Entries["spawn_retries"] = core.ConfigEntry{Value: value, Source: "user"}
		}
		old := platform.Stderr
		platform.Stderr = &bytes.Buffer{}
		t.Cleanup(func() { platform.Stderr = old })
		return core.SpawnRetries(ctx, platform.Env{})
	}
	if got := read(""); got != 2 {
		t.Fatalf("default spawn_retries=%d, want 2", got)
	}
	if got := read("0"); got != 0 {
		t.Fatalf("spawn_retries=0 resolves %d, want 0 (off)", got)
	}
	if got := read("3"); got != 3 {
		t.Fatalf("spawn_retries=3 resolves %d, want the cap 3", got)
	}
	if got := read("4"); got != 2 {
		t.Fatalf("spawn_retries=4 resolves %d, want the default 2", got)
	}
	// Production retry waits (decision 1: after 2 s and then 5 s).
	if len(spawnRetryDelays) != 2 || spawnRetryDelays[0] != 2*time.Second || spawnRetryDelays[1] != 5*time.Second {
		t.Fatalf("spawnRetryDelays=%v, want [2s 5s]", spawnRetryDelays)
	}
	if got := spawnRetryDelay(9); got != 5*time.Second {
		t.Fatalf("spawnRetryDelay(9)=%s, want the last wait 5s", got)
	}
}

// Step naming and fallback command (SOH-571 decision 3) from the leaves the
// private root holds, and the memory-pressure clause only when the swap
// reading is available and high.
func TestSoh571StepFallbackAndMemoryPressure(t *testing.T) {
	root := t.TempDir()
	session := &workerexit.Session{Root: root}
	if got := workerExitStepReached("claude", session); got != "the worker-exit socket was not created" {
		t.Fatalf("empty root step=%q", got)
	}
	if err := os.WriteFile(filepath.Join(root, workerexit.SocketFile), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if got := workerExitStepReached("claude", session); !strings.Contains(got, "socket was created but the launch receipt was not published") {
		t.Fatalf("socket root step=%q", got)
	}
	if got := workerExitStepReached("opencode", session); !strings.Contains(got, "plugin/TUI did not become ready") {
		t.Fatalf("opencode socket root step=%q", got)
	}
	if err := os.WriteFile(filepath.Join(root, workerexit.ReceiptFile), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if got := workerExitStepReached("claude", session); got != "the launch receipt was published" {
		t.Fatalf("receipt root step=%q", got)
	}
	if got := spawnRetryFallback("worker", "provider/model"); got != "soho spawn worker --kind pi --model provider/model" {
		t.Fatalf("provider/model fallback=%q", got)
	}
	if got := spawnRetryFallback("worker", "model"); got != "soho spawn worker --kind claude" {
		t.Fatalf("plain model fallback=%q", got)
	}
	ctx := &core.Config{Entries: map[string]core.ConfigEntry{}}
	old := platform.SwapUsage
	t.Cleanup(func() { platform.SwapUsage = old })
	platform.SwapUsage = func(platform.Env) (int64, int64, bool) { return 85, 100, true }
	if got := workerExitMemoryPressure(ctx, platform.Env{}); got != "memory pressure: swap 85% used" {
		t.Fatalf("high swap clause=%q", got)
	}
	platform.SwapUsage = func(platform.Env) (int64, int64, bool) { return 10, 100, true }
	if got := workerExitMemoryPressure(ctx, platform.Env{}); got != "" {
		t.Fatalf("low swap clause=%q, want none", got)
	}
}

// [E5] The Windows unsupervised notice prints once per session state
// directory; a second spawn in the same state dir does not repeat it, and
// other platforms print nothing.
func TestSoh549WindowsUnsupervisedNoticeOncePerStateDir(t *testing.T) {
	stateDir := t.TempDir()
	env := platform.Env{"SOHO_TRANSPORT": "hc"}
	oldStderr := platform.Stderr
	var errBuf bytes.Buffer
	platform.Stderr = &errBuf
	t.Cleanup(func() { platform.Stderr = oldStderr })
	warnWindowsUnsupervised("windows", "claude", env, stateDir)
	warnWindowsUnsupervised("windows", "claude", env, stateDir)
	if got := strings.Count(errBuf.String(), "without worker-exit supervision"); got != 1 {
		t.Fatalf("windows notice printed %d times (%q), want once per state dir", got, errBuf.String())
	}
	// A different state dir warns again; darwin never does.
	warnWindowsUnsupervised("windows", "opencode", env, t.TempDir())
	if got := strings.Count(errBuf.String(), "without worker-exit supervision"); got != 2 {
		t.Fatalf("second state dir notice count=%d (%q), want 2", got, errBuf.String())
	}
	before := errBuf.Len()
	warnWindowsUnsupervised("darwin", "claude", env, t.TempDir())
	warnWindowsUnsupervised("windows", "pi", env, t.TempDir())
	if errBuf.Len() != before {
		t.Fatalf("darwin/pi printed %q, want silence", errBuf.String()[before:])
	}
}

// [E5] On a platform without the no-follow open, the managed OMP refusals
// name the platform (spawn_omp_policy.go); on a supported platform the
// generic reuse refusal is unchanged.
func TestSoh549OMPRefusalNamesPlatform(t *testing.T) {
	old := ompNoFollowOpenSupported
	t.Cleanup(func() { ompNoFollowOpenSupported = old })
	capture := func(fn func()) *platform.ExitError {
		var exit *platform.ExitError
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
			fn()
		}()
		return exit
	}
	ompNoFollowOpenSupported = func() bool { return false }
	exit := capture(func() { refuseOMPReuse() })
	if exit == nil || exit.Code != 2 || exit.Msg != "spawn: managed OMP is not supported on this platform" {
		t.Fatalf("reuse refusal exit=%+v", exit)
	}
	exit = capture(func() {
		armOMPEventsCore(&spawnOptions{ompPolicyPath: "policy.yml"}, platform.Env{"SOHO_TRANSPORT": "hc"}, t.TempDir(), t.TempDir(), nil)
	})
	want := "spawn: cannot confirm the managed native OMP observer before launch: managed OMP is not supported on this platform; nothing was launched"
	if exit == nil || exit.Code != 4 || exit.Msg != want {
		t.Fatalf("arm refusal exit=%+v, want code 4 %q", exit, want)
	}
	ompNoFollowOpenSupported = func() bool { return true }
	exit = capture(func() { refuseOMPReuse() })
	if exit == nil || !strings.Contains(exit.Msg, "no matching verified managed OMP launch") {
		t.Fatalf("supported reuse refusal exit=%+v, want the generic text", exit)
	}
}
