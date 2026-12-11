package spawn

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/testutil/fakecli"
)

const legacyPiStartupPane = "p-new"
const legacyPiSession = "/sessions/worker.jsonl"
const legacyPiGone = `{"error":{"code":"agent_not_found","message":"no agent"}}`
const legacyPiGoneRecord = `{"result":{"agent":{"name":"worker","pane_id":"p-new","agent":"pi","agent_status":"gone"}}}`

var legacyPiGetArgv = []string{"agent", "get", "worker"}

func legacyPiIdentityRule(call int, pane, session string) fakecli.Rule {
	rule := piHerdrIdentityRule("worker", pane, session)
	rule.Call = call
	return rule
}

func newLegacyPiStartupFixture(t *testing.T, overrides ...fakecli.Rule) spawnFixture {
	t.Helper()
	// The --no-mcp path spends call 1 on the state observation (before the
	// visible screen) and calls 2 and 3 on the startup identity reads. The
	// ordinary path (#360) spends exactly one lookup: call 1, the identity
	// replacement run after the visible screen. A failure injected at call 3
	// leaves both earlier observations and the visible screen successful.
	observation := idleHerdrRule("worker")
	observation.Call = 1
	rules := append(overrides,
		observation,
		legacyPiIdentityRule(2, legacyPiStartupPane, legacyPiSession),
		legacyPiIdentityRule(3, legacyPiStartupPane, legacyPiSession),
		fakecli.Rule{Argv: []string{"agent", "read", "worker", "--source", "visible"}, ArgvPrefix: true, Stdout: "model • high\n"},
	)
	f := newSpawnFixture(t, freshSpawnRules(rules...))
	configureSpawnFixture(t, &f)
	f.env["SOHO_LAYOUT"] = "tab"
	f.roster(t, spawnRosterRow("other", "worker", "old-model", "ask", ""))
	return f
}

func assertLegacyPiStartupCalls(t *testing.T, f spawnFixture, wantGets int, wantArgs []string) {
	t.Helper()
	calls, err := fakecli.ReadCalls(filepath.Join(f.bin, "herdr.calls.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	var getIndices []int
	start, observeScreen := -1, -1
	for i, call := range calls {
		switch {
		case slices.Equal(call.Argv, legacyPiGetArgv):
			getIndices = append(getIndices, i)
		case slices.Equal(call.Argv, []string{"agent", "read", "worker", "--source", "visible", "--lines", "40"}):
			observeScreen = i
		case len(call.Argv) >= 2 && slices.Equal(call.Argv[:2], []string{"agent", "start"}):
			if start >= 0 {
				t.Fatalf("spawn launched twice: %v", calls)
			}
			start = i
			delimiter := slices.Index(call.Argv, "--")
			if delimiter != 9 ||
				!slices.Equal(call.Argv[:7], []string{"agent", "start", "worker", "--kind", "pi", "--pane", legacyPiStartupPane}) ||
				!slices.Equal(call.Argv[delimiter+1:], wantArgs) {
				t.Fatalf("launch argv=%q, want worker in %s with assistant argv %q", call.Argv, legacyPiStartupPane, wantArgs)
			}
		case len(call.Argv) >= 2 && (slices.Equal(call.Argv[:2], []string{"pane", "close"}) ||
			slices.Equal(call.Argv[:2], []string{"agent", "kill"}) ||
			slices.Equal(call.Argv[:2], []string{"agent", "stop"}) ||
			slices.Equal(call.Argv[:2], []string{"agent", "prompt"})):
			t.Fatalf("spawn called %q", call.Argv)
		}
	}
	if len(getIndices) != wantGets || start < 0 || getIndices[0] <= start || observeScreen < 0 {
		t.Fatalf("start=%d get=%v visible=%d, want launch, then %d gets and a visible read; calls=%v",
			start, getIndices, observeScreen, wantGets, calls)
	}
	if wantGets == 1 {
		// #360: the ordinary path's single lookup is the replacement for
		// the state read and must land after the visible screen read.
		if observeScreen > getIndices[0] {
			t.Fatalf("start=%d get=%v visible=%d, want the ordinary replacement lookup after the visible read; calls=%v",
				start, getIndices, observeScreen, calls)
		}
	} else if observeScreen <= getIndices[0] || getIndices[1] <= observeScreen {
		// The --no-mcp path keeps the state read before the visible screen
		// and reads the startup identity only after the observation.
		t.Fatalf("start=%d get=%v visible=%d, want launch, first get and visible read, then %d identity gets; calls=%v",
			start, getIndices, observeScreen, wantGets-1, calls)
	}
}

func assertLegacyPiSpawnResult(t *testing.T, f spawnFixture, stdout string, ready bool, mcp string) {
	t.Helper()
	other := spawnRosterRow("other", "worker", "old-model", "ask", "")
	roster := core.RosterRows(filepath.Join(f.state, "ws"))
	if !ready {
		if stdout != "" || !slices.Equal(roster, []string{other}) {
			t.Fatalf("refused spawn wrote stdout=%q or changed the roster=%q", stdout, roster)
		}
		return
	}
	obj := parseOneSpawnJSONLine(t, stdout)
	spawnOneLineField(t, obj, "status", "ready")
	spawnOneLineField(t, obj, "name", "worker")
	spawnOneLineField(t, obj, "kind", "pi")
	spawnOneLineField(t, obj, "pane_id", legacyPiStartupPane)
	spawnOneLineField(t, obj, "created_pane", true)
	if len(roster) != 2 || roster[0] != other {
		t.Fatalf("roster=%q, want the original row and the worker", roster)
	}
	fields := strings.Split(roster[1], "\t")
	if len(fields) < 16 || !slices.Equal(fields[:4], []string{"worker", legacyPiStartupPane, "pi", "worker"}) || fields[15] != mcp {
		t.Fatalf("worker row=%q, want worker in %s with mcp=%s", roster[1], legacyPiStartupPane, mcp)
	}
}

func TestLegacyPiNoMcpStartupIdentity(t *testing.T) {
	goneStderr := fakecli.Rule{Argv: legacyPiGetArgv, Call: 3, Stderr: legacyPiGone, Code: 1}
	for _, tc := range []struct {
		name, wantError string
		policy          bool
		override        fakecli.Rule
		wantGets        int
	}{
		{name: "explicit mcp none then gone", override: goneStderr, wantGets: 3, wantError: "exited right after start; last screen lines: model • high"},
		{name: "role policy then gone", policy: true, override: goneStderr, wantGets: 3, wantError: "exited right after start; last screen lines: model • high"},
		{name: "gone on raw stdout", override: fakecli.Rule{Argv: legacyPiGetArgv, Call: 3, Stdout: legacyPiGone, Code: 1}, wantGets: 3, wantError: "exited right after start"},
		{name: "gone record without a session", override: fakecli.Rule{Argv: legacyPiGetArgv, Call: 3, Stdout: legacyPiGoneRecord}, wantGets: 3, wantError: "exited right after start"},
		{name: "other transport error mentions gone", override: fakecli.Rule{Argv: legacyPiGetArgv, Call: 3, Stderr: `{"error":{"code":"unavailable","message":"no agent_not_found response"}}`, Code: 1},
			wantGets: 3, wantError: "could not be confirmed after start in pane p-new (unavailable)"},
		{name: "wrong pane", override: legacyPiIdentityRule(2, "p-other", legacyPiSession), wantGets: 2, wantError: "could not be confirmed after start in pane p-new (mismatch)"},
		{name: "session changes", override: legacyPiIdentityRule(3, legacyPiStartupPane, "/sessions/replacement.jsonl"), wantGets: 3, wantError: "the worker identity changed"},
		{name: "ready metadata without session identity", override: fakecli.Rule{Argv: legacyPiGetArgv,
			Stdout: `{"result":{"agent":{"name":"worker","pane_id":"p-new","terminal_id":"term_pane","agent":"pi","agent_status":"idle","interactive_ready":true,"state_change_seq":42}}}`},
			wantGets: 2, wantError: "Herdr reported no Pi session identity. Load the Herdr Pi integration and retry. Install it with 'herdr integration install pi' if needed"},
		{name: "no reported session identity", override: legacyPiIdentityRule(3, legacyPiStartupPane, ""), wantGets: 3, wantError: "Herdr reported no Pi session identity. Load the Herdr Pi integration and retry. Install it with 'herdr integration install pi' if needed"},
		{name: "valid continued liveness", wantGets: 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var overrides []fakecli.Rule
			if len(tc.override.Argv) != 0 {
				overrides = append(overrides, tc.override)
			}
			f := newLegacyPiStartupFixture(t, overrides...)
			args := []string{"worker", "--kind", "pi", "--effort", "high"}
			if tc.policy {
				f.ctx.Entries["role_worker_mcp"] = core.ConfigEntry{Value: "none", Source: "project"}
			} else {
				args = append(args, "--mcp", "none")
			}
			code, message, stdout, stderr, _ := runCmdSpawnWithExitMessage(t, f, args)
			ready := tc.wantError == ""
			wantCode := 4
			if ready {
				wantCode = 0
			}
			if code != wantCode || !strings.Contains(message, tc.wantError) {
				t.Fatalf("exit=%d want=%d message=%q want=%q stdout=%q stderr=%q", code, wantCode, message, tc.wantError, stdout, stderr)
			}
			assertLegacyPiStartupCalls(t, f, tc.wantGets, []string{"--thinking", "high", "--no-mcp"})
			assertLegacyPiSpawnResult(t, f, stdout, ready, "none")
		})
	}
}

// gh541 F3: a transport-confirmed blocked startup is a managed result (JSON
// blocked_at_startup, live roster row, exit 7, pane left open). The ready-only
// Pi identity check must not replace it with the exit-4 refusal when the
// blocked Pi has not published a session identifier yet.
func TestLegacyPiBlockedStartupKeepsManagedResult(t *testing.T) {
	for _, tc := range []struct {
		name, mcp, session string
		wantArgs           []string
	}{
		{name: "inherited MCP without a session", mcp: "inherit", wantArgs: []string{"--thinking", "high"}},
		{name: "MCP off without a session", mcp: "none", wantArgs: []string{"--thinking", "high", "--no-mcp"}},
		{name: "MCP off with a session", mcp: "none", session: legacyPiSession, wantArgs: []string{"--thinking", "high", "--no-mcp"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newLegacyPiStartupFixture(t,
				fakecli.Rule{Argv: []string{"agent", "start", "worker"}, ArgvPrefix: true,
					Code: 1, Stderr: `{"error":{"code":"agent_not_ready"}}`},
				piHerdrIdentityRule("worker", legacyPiStartupPane, tc.session),
				fakecli.Rule{Argv: []string{"agent", "read", "worker"}, ArgvPrefix: true, Stdout: "Trust this workspace?\n"},
			)
			code, message, stdout, stderr, calls := runCmdSpawnWithExitMessage(t, f,
				[]string{"worker", "--kind", "pi", "--effort", "high", "--mcp", tc.mcp})
			if code != 7 || message != "" || !strings.Contains(stdout, `"status":"blocked_at_startup"`) {
				t.Fatalf("exit=%d message=%q stdout=%q stderr=%q", code, message, stdout, stderr)
			}
			other := spawnRosterRow("other", "worker", "old-model", "ask", "")
			roster := core.RosterRows(filepath.Join(f.state, "ws"))
			if len(roster) != 2 || roster[0] != other {
				t.Fatalf("roster=%q, want the original row and the managed blocked worker", roster)
			}
			fields := strings.Split(roster[1], "\t")
			if len(fields) < 16 || !slices.Equal(fields[:4], []string{"worker", legacyPiStartupPane, "pi", "worker"}) || fields[15] != tc.mcp {
				t.Fatalf("blocked row=%q, want worker in %s with mcp=%s", roster[1], legacyPiStartupPane, tc.mcp)
			}
			starts := 0
			for _, call := range calls {
				if len(call.Argv) >= 2 && slices.Equal(call.Argv[:2], []string{"agent", "start"}) {
					starts++
					delimiter := slices.Index(call.Argv, "--")
					if delimiter < 0 || !slices.Equal(call.Argv[delimiter+1:], tc.wantArgs) {
						t.Fatalf("launch argv=%q, want assistant argv %q", call.Argv, tc.wantArgs)
					}
				}
				if len(call.Argv) > 1 && slices.Contains([]string{"pane", "agent"}, call.Argv[0]) &&
					slices.Contains([]string{"close", "kill", "stop", "prompt"}, call.Argv[1]) {
					t.Fatalf("blocked target was acted on: %q", call.Argv)
				}
			}
			if starts != 1 {
				t.Fatalf("launched %d times, want 1; calls=%v", starts, calls)
			}
		})
	}
}

func TestLegacyPiNativeArgFlagIsNotStartupGate(t *testing.T) {
	// Soho consumes the first delimiter. The second is Pi's delimiter.
	// #360: the spawn is an ordinary Pi, so its single replacement lookup
	// reads the worker after the screen observation, but the stronger
	// identity gate must not apply. The discriminating lookup carries no
	// session identity: the --no-mcp gate would refuse it with exit 4, the
	// ordinary lookup accepts it, and exactly one get follows the
	// observation.
	f := newLegacyPiStartupFixture(t, fakecli.Rule{Argv: legacyPiGetArgv, Call: 1,
		Stdout: `{"result":{"agent":{"name":"worker","pane_id":"p-new","agent":"pi","agent_status":"idle"}}}`})
	args := []string{"worker", "--kind", "pi", "--effort", "high", "--mcp", "inherit", "--", "--", "--no-mcp"}
	code, message, stdout, stderr, _ := runCmdSpawnWithExitMessage(t, f, args)
	if code != 0 {
		t.Fatalf("exit=%d message=%q stdout=%q stderr=%q", code, message, stdout, stderr)
	}
	assertLegacyPiStartupCalls(t, f, 1, []string{"--thinking", "high", "--", "--no-mcp"})
	assertLegacyPiSpawnResult(t, f, stdout, true, "inherit")
}

// TestLegacyPiOrdinaryStartupDepartureRecheck (#360): a fresh ordinary
// legacy Pi (no effective --no-mcp) can exit after its first observed
// screen and before registration. Through cmdSpawn and the fake legacy
// transport, the single replacement lookup — run after the screen
// observation and replacing the plain state read — reports a structured
// gone by refusing with the existing startup exit 4: no ready JSON, no
// new roster row, no close, kill, prompt or relaunch. A healthy worker
// (with or without a session identity) and an unavailable or inconclusive
// read keep the prior behavior; the session-identity requirement stays
// exclusive to the stronger --no-mcp gate.
func TestLegacyPiOrdinaryStartupDepartureRecheck(t *testing.T) {
	for _, tc := range []struct {
		name      string
		override  fakecli.Rule
		wantError string
	}{
		{name: "departed after the screen observation", override: fakecli.Rule{Argv: legacyPiGetArgv, Call: 1, Stderr: legacyPiGone, Code: 1},
			wantError: "exited right after start; last screen lines: model • high"},
		{name: "gone on raw stdout", override: fakecli.Rule{Argv: legacyPiGetArgv, Call: 1, Stdout: legacyPiGone, Code: 1},
			wantError: "exited right after start"},
		{name: "gone record without a session", override: fakecli.Rule{Argv: legacyPiGetArgv, Call: 1, Stdout: legacyPiGoneRecord},
			wantError: "exited right after start"},
		{name: "gone record for another pane is inconclusive", override: fakecli.Rule{Argv: legacyPiGetArgv, Call: 1,
			Stdout: strings.Replace(legacyPiGoneRecord, "p-new", "p-other", 1)}},
		{name: "healthy without a session identity", override: fakecli.Rule{Argv: legacyPiGetArgv, Call: 1,
			Stdout: `{"result":{"agent":{"name":"worker","pane_id":"p-new","agent":"pi","agent_status":"idle"}}}`}},
		{name: "unavailable observation keeps the legacy accept", override: fakecli.Rule{Argv: legacyPiGetArgv, Call: 1,
			Stderr: `{"error":{"code":"transport_unavailable","message":"herdr busy"}}`, Code: 1}},
		{name: "inconclusive error text mentions gone", override: fakecli.Rule{Argv: legacyPiGetArgv, Call: 1,
			Stderr: `{"error":{"code":"transport_unavailable","message":"stale agent_not_found cache"}}`, Code: 1}},
		{name: "non-envelope failure is inconclusive", override: fakecli.Rule{Argv: legacyPiGetArgv, Call: 1,
			Stderr: "herdr: socket closed\n", Code: 1}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newLegacyPiStartupFixture(t, tc.override)
			code, message, stdout, stderr, _ := runCmdSpawnWithExitMessage(t, f,
				[]string{"worker", "--kind", "pi", "--effort", "high", "--mcp", "inherit"})
			ready := tc.wantError == ""
			wantCode := 4
			if ready {
				wantCode = 0
			}
			if code != wantCode || !strings.Contains(message, tc.wantError) {
				t.Fatalf("exit=%d want=%d message=%q want=%q stdout=%q stderr=%q", code, wantCode, message, tc.wantError, stdout, stderr)
			}
			assertLegacyPiStartupCalls(t, f, 1, []string{"--thinking", "high"})
			assertLegacyPiSpawnResult(t, f, stdout, ready, "inherit")
		})
	}
}

// TestSpawnAuthBehindUntrustedStreamLog: an unproven stream-like last log
// must not mask the earlier auth diagnosis at the spawn admission boundary.
func TestSpawnAuthBehindUntrustedStreamLog(t *testing.T) {
	const auth = "Error: 401 Unauthorized: Incorrect API key provided token=sk_test_fakestartup1\n"
	const stream = "Error: The response stopped arriving.\n"
	for _, tc := range []struct{ name, screen string }{
		{"auth before stream log", auth + stream},
		{"auth after stream log", stream + auth},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rules := []fakecli.Rule{
				{Argv: []string{"agent", "list"}, Stdout: `{"result":{"agents":[]}}`},
				{Argv: []string{"agent", "start"}, ArgvPrefix: true, Stderr: "agent_not_ready: login prompt\n", Code: 0},
				{Argv: []string{"agent", "get"}, ArgvPrefix: true, Stdout: `{"result":{"agent":{"agent_status":"gone"}}}`},
				{Argv: []string{"agent", "read"}, ArgvPrefix: true, Stdout: tc.screen},
			}
			f := newSpawnFixture(t, rules)
			configureSpawnFixture(t, &f)
			code, stdout, stderr, calls := runCmdSpawn(t, f, []string{"worker", "--name", "worker", "--pane", "w0test:p0a"})
			if code != 14 || strings.Contains(stdout, `"status": "ready"`) {
				t.Fatalf("exit=%d stdout=%q stderr=%q, want the auth refusal", code, stdout, stderr)
			}
			if strings.Contains(stderr, "sk_test_fakestartup1") {
				t.Fatalf("secret was not redacted: %q", stderr)
			}
			for _, call := range calls {
				if len(call.Argv) >= 2 && call.Argv[0] == "pane" && call.Argv[1] == "close" {
					t.Fatalf("auth pane was closed: %#v", calls)
				}
			}
		})
	}
}

// TestHcPiAuthSelectorStartupBlocked is SOH-685 E2: an hc pi whose
// post-ready screen shows the authentication selector spawns as
// blocked_at_startup with the sign-in-required evidence and the one
// warning naming the Escape dismissal — never ready, never typed into,
// the terminal left open. The composer control keeps today's ready.
func TestHcPiAuthSelectorStartupBlocked(t *testing.T) {
	const selector = "Select authentication method for Radius:\n" +
		"→ Sign in with an account\n" +
		"  Sign in with an API key\n" +
		"  Sign in with Radius\n" +
		"↑↓ navigate  enter select  esc cancel\n" +
		"model • high\n"
	for _, tc := range []struct {
		name, screen string
		blocked      bool
	}{
		{name: "auth selector", screen: selector, blocked: true},
		{name: "composer", screen: "model • high\n❯ \n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cwd, bin, _, env, ctx := hcSpawnFixture(t, "worker", "pi")
			payload, err := json.Marshal(map[string]any{"text": tc.screen, "complete": true})
			if err != nil {
				t.Fatal(err)
			}
			rules := append(hcFixtureRules(),
				fakecli.Rule{Argv: []string{"get", "t7", "--json"}, Stdout: hcReadyWorker},
				fakecli.Rule{Argv: []string{"read", "t7", "--lines", "0", "--json"}, Stdout: string(payload)},
				fakecli.Rule{Argv: []string{"read", "t7", "--lines", "40", "--json"}, Stdout: string(payload)},
				fakecli.Rule{Argv: []string{"kill", "t7", "--json"}, Stdout: `{"address":"t7","state":"finished"}`},
				fakecli.Rule{Argv: []string{"rm", "t7", "--json"}, Stdout: `{"address":"t7"}`},
			)
			if _, err := fakecli.Install(t, bin, "hc", rules); err != nil {
				t.Fatal(err)
			}
			exit, out, stderr, calls := spawnHcExitWithConn(t, bin, []string{"worker"}, ctx, env, cwd, newFakeSpawnRPCConn())
			for _, c := range calls {
				if len(c.Argv) > 0 && slices.Contains([]string{"send", "keys", "kill", "rm"}, c.Argv[0]) {
					t.Fatalf("spawn acted on the terminal: %v", c.Argv)
				}
			}
			if tc.blocked {
				if exit == nil || exit.Code != 7 {
					t.Fatalf("exit=%+v out=%q stderr=%q", exit, out, stderr)
				}
				if !spawnJSONHasField(t, out.String(), `"status": "blocked_at_startup"`) ||
					!strings.Contains(out.String(), `"reason":"sign-in-required"`) ||
					!strings.Contains(out.String(), "Select authentication method for Radius:") ||
					!strings.Contains(out.String(), "Sign in with Radius") {
					t.Fatalf("blocked JSON or screen missing: %s", out)
				}
				want := "agent 'worker' (pi) startup is blocked: pi is asking how to sign in (authentication selector); no input was sent; press Escape in the worker terminal (hc keys t7 esc) to dismiss it, or sign in yourself, then dispatch again"
				if !strings.Contains(stderr.String(), want) {
					t.Fatalf("warning missing %q: %s", want, stderr)
				}
			} else {
				if exit != nil || !spawnJSONHasField(t, out.String(), `"status": "ready"`) {
					t.Fatalf("exit=%+v out=%q stderr=%q", exit, out, stderr)
				}
				if strings.Contains(out.String(), "startup_evidence") || strings.Contains(stderr.String(), "authentication selector") {
					t.Fatalf("composer spawn was refused: out=%s stderr=%s", out, stderr)
				}
			}
		})
	}
}

func TestPiNoMcpCapabilityConsumer(t *testing.T) {
	f := newLegacyPiStartupFixture(t)
	if _, err := fakecli.Install(t, f.bin, "pi", []fakecli.Rule{
		{Argv: []string{"--help"}, Stdout: "Usage: pi [options]\n  --model <id>   Choose a model\n"},
	}); err != nil {
		t.Fatal(err)
	}
	// The caller's Pi help can differ from the pane's executable. Doctor's
	// advisory cannot suppress the launch flag or replace the worker lookup.
	code, message, stdout, stderr, _ := runCmdSpawnWithExitMessage(t, f,
		[]string{"worker", "--kind", "pi", "--effort", "high", "--mcp", "inherit", "--", "--no-mcp"})
	if code != 0 {
		t.Fatalf("exit=%d message=%q stdout=%q stderr=%q", code, message, stdout, stderr)
	}
	assertLegacyPiStartupCalls(t, f, 3, []string{"--thinking", "high", "--no-mcp"})
	assertLegacyPiSpawnResult(t, f, stdout, true, "inherit")
	if calls, err := fakecli.ReadCalls(filepath.Join(f.bin, "pi.calls.jsonl")); !os.IsNotExist(err) {
		t.Fatalf("spawn probed the caller's Pi: calls=%v err=%v", calls, err)
	}
}
