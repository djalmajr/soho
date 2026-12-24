package spawn

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/testutil/fakecli"
)

// SOH-811: the first-run screens of claude and agy block the spawn the way
// the pi login selector does (SOH-685): blocked_at_startup, exit 7, one
// fixed next-step line, no input ever sent and the worker's terminal left
// open for the operator. These tests wire the detectors at the spawn
// gates; the anchor behavior itself is pinned in internal/startup
// (claude_test.go, agy_test.go).

// soh811ClaudeAPIKeyScreen is the real capture shape (scout E1, screen 2):
// the welcome banner, the two rules and the API-key question block owning
// the frame tail. The dummy key text stays as captured.
const soh811ClaudeAPIKeyScreen = `Welcome to Claude Code v2.1.352
..........................................................

────────────────────────────────────────────────────────────────────────────────────────────────────────────────────────────────────────────────────────
  Detected a custom API key in your environment

  ANTHROPIC_API_KEY: sk-ant-...sk-ant-dummy-soh811

  Do you want to use this API key?

    Yes
  ❯ No (recommended)

  enter to confirm · esc to cancel
`

// soh811ClaudeThemeScreen is the real capture shape (scout E1, screen 1):
// the welcome banner, the onboarding theme dialog with all seven style
// options, the preview diff and the navigate/continue hint owning the
// frame tail. The whole block must parse — the strict matcher of
// SOH-811b E1 writes every block from the capture.
const soh811ClaudeThemeScreen = `Welcome to Claude Code v2.1.352

 Let's get started.

 Choose the text style that looks best with your terminal
 To change this later, run /theme

 ❯ ✔ Auto (match terminal)
     Dark mode
     Light mode
     Dark mode (colorblind-friendly)
     Light mode (colorblind-friendly)
     Dark mode (ANSI colors only)
     Light mode (ANSI colors only)

 ╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌
  1  function greet() {
  2 -  console.log("Hello, World!");
  2 +  console.log("Hello, Claude!");
  3  }
 ╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌
 
 ↑/↓ to navigate · enter to continue · ctrl+t to disable highlighting
`

const soh811AgyTrustScreen = `Accessing workspace:

/work/project

Do you trust the contents of this project?

Antigravity CLI requires permission to read, edit, and execute files here.

> Yes, I trust this folder
  No, exit

  ↑/↓ Navigate · enter Confirm
`

const soh811ClaudeComposerScreen = `Claude Code v2.1.352

❯ Try "add a feature" or describe a task

? for shortcuts · ← for agents
`

// TestSoh811HcClaudeFirstRun pins E1/E3 for claude on hc: the API-key
// question blocks with sign-in-required and the theme screen with
// first-use-wizard, both through the existing blocked path; the key value
// the screen shows never reaches the output; a composer screen stays ready.
func TestSoh811HcClaudeFirstRun(t *testing.T) {
	for _, tc := range []struct {
		name, screen, reason, want string
		wantKeyAbsent              bool
	}{
		{
			name: "api key question", screen: soh811ClaudeAPIKeyScreen,
			reason: "sign-in-required",
			want:   "claude is asking whether to use ANTHROPIC_API_KEY from the environment; unset ANTHROPIC_API_KEY (or ANTHROPIC_AUTH_TOKEN) for this worker, or answer the question once in a manual claude session",
			// F1.1: the key text from the screen is absent from the output.
			wantKeyAbsent: true,
		},
		{
			name: "onboarding theme", screen: soh811ClaudeThemeScreen,
			reason: "first-use-wizard",
			want:   "claude has not finished its first-run setup for this config dir; run claude once in a terminal with the same config dir, then spawn again",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cwd, bin, _, env, cfg := hcSpawnFixture(t, "reviewer", "claude")
			body, _ := json.Marshal(map[string]string{"text": tc.screen})
			conn := newFakeSpawnRPCConn()
			seedWorkerExitReceipt(t, conn)
			rules := append(hcFixtureRules(),
				fakecli.Rule{Argv: []string{"get", "t7", "--json"}, Stdout: managedCoreRecord("t7", "reviewer", "claude", "idle")},
				fakecli.Rule{Argv: []string{"read", "t7", "--lines", "0", "--json"}, Stdout: string(body)},
				fakecli.Rule{Argv: []string{"read", "t7", "--lines", "40", "--json"}, Stdout: string(body)},
			)
			if _, err := fakecli.Install(t, bin, "hc", rules); err != nil {
				t.Fatal(err)
			}
			exit, out, stderr, calls := spawnHcExitWithLaunch(t, bin, []string{"reviewer", "--timeout", "60000"}, cfg, env, cwd, conn, nil)
			code := 0
			if exit != nil {
				code = exit.Code
			}
			if code != 7 {
				t.Fatalf("exit=%d want=7 stderr=%s out=%s", code, stderr, out)
			}
			if !spawnJSONHasField(t, out.String(), `"status": "blocked_at_startup"`) {
				t.Fatalf("missing blocked status: %s", out)
			}
			if !spawnJSONHasField(t, out.String(), `"reason": "`+tc.reason+`"`) {
				t.Fatalf("missing startup_evidence reason %s: %s", tc.reason, out)
			}
			if !strings.Contains(stderr.String(), tc.want) {
				t.Fatalf("missing next-step line %q: %s", tc.want, stderr)
			}
			if !strings.Contains(stderr.String(), "the worker's terminal is left open for you") {
				t.Fatalf("next step does not tell the operator the terminal is left open: %s", stderr)
			}
			// SOH-811b F4.1: the hc path never types, so the blocked
			// message keeps the "no input was sent" claim.
			if !strings.Contains(stderr.String(), "no input was sent") {
				t.Fatalf("hc block lost the no-input claim: %s", stderr)
			}
			if tc.wantKeyAbsent && (strings.Contains(out.String(), "sk-ant-dummy-soh811") || strings.Contains(stderr.String(), "sk-ant-dummy-soh811")) {
				t.Fatalf("the screen's key value reached the output: %s", out.String())
			}
			for _, call := range calls {
				switch call.Argv[0] {
				case "send", "keys":
					t.Fatalf("unexpected call (the first-run screen must never be answered): %v", call.Argv)
				}
			}
		})
	}
}

// TestSoh811HcClaudeComposerStaysReady guards the gate against false
// positives: a fresh claude on its composer keeps the existing ready
// result and gains no block.
func TestSoh811HcClaudeComposerStaysReady(t *testing.T) {
	cwd, bin, _, env, cfg := hcSpawnFixture(t, "reviewer", "claude")
	body, _ := json.Marshal(map[string]string{"text": soh811ClaudeComposerScreen})
	conn := newFakeSpawnRPCConn()
	seedWorkerExitReceipt(t, conn)
	rules := append(hcFixtureRules(),
		fakecli.Rule{Argv: []string{"get", "t7", "--json"}, Stdout: managedCoreRecord("t7", "reviewer", "claude", "idle")},
		fakecli.Rule{Argv: []string{"read", "t7", "--lines", "0", "--json"}, Stdout: string(body)},
		fakecli.Rule{Argv: []string{"read", "t7", "--lines", "40", "--json"}, Stdout: string(body)},
	)
	if _, err := fakecli.Install(t, bin, "hc", rules); err != nil {
		t.Fatal(err)
	}
	exit, out, stderr, _ := spawnHcExitWithLaunch(t, bin, []string{"reviewer", "--timeout", "60000"}, cfg, env, cwd, conn, nil)
	if exit != nil {
		t.Fatalf("exit=%d want=0 stderr=%s", exit.Code, stderr)
	}
	if !spawnJSONHasField(t, out.String(), `"status": "ready"`) {
		t.Fatalf("not ready: %s", out)
	}
}

// TestSoh811HcAgyTrustBlocked pins E2/E3 on hc (F1.4): the folder-trust
// screen blocks through the same path, and the next step names the
// worker's cwd — never anything else the screen showed.
func TestSoh811HcAgyTrustBlocked(t *testing.T) {
	cwd, bin, _, env, cfg := hcSpawnFixture(t, "reviewer", "agy")
	body, _ := json.Marshal(map[string]string{"text": soh811AgyTrustScreen})
	conn := newFakeSpawnRPCConn()
	seedWorkerExitReceipt(t, conn)
	rules := append(hcFixtureRules(),
		fakecli.Rule{Argv: []string{"get", "t7", "--json"}, Stdout: managedCoreRecord("t7", "reviewer", "agy", "idle")},
		fakecli.Rule{Argv: []string{"read", "t7", "--lines", "0", "--json"}, Stdout: string(body)},
		fakecli.Rule{Argv: []string{"read", "t7", "--lines", "40", "--json"}, Stdout: string(body)},
	)
	if _, err := fakecli.Install(t, bin, "hc", rules); err != nil {
		t.Fatal(err)
	}
	exit, out, stderr, calls := spawnHcExitWithLaunch(t, bin, []string{"reviewer", "--timeout", "60000"}, cfg, env, cwd, conn, nil)
	code := 0
	if exit != nil {
		code = exit.Code
	}
	if code != 7 {
		t.Fatalf("exit=%d want=7 stderr=%s out=%s", code, stderr, out)
	}
	if !spawnJSONHasField(t, out.String(), `"status": "blocked_at_startup"`) {
		t.Fatalf("missing blocked status: %s", out)
	}
	if !spawnJSONHasField(t, out.String(), `"reason": "workspace-trust"`) {
		t.Fatalf("missing workspace-trust reason: %s", out)
	}
	// SOH-955: the fixture folder is no repository, so the safe-root rule
	// refuses it and the next step is the operator's own Enter.
	want := "agy is asking to trust " + cwd + "; cannot resolve repository common directory, no input was sent; check it with 'hc read t7', accept it with 'hc keys t7 enter', then dispatch"
	if !strings.Contains(stderr.String(), want) {
		t.Fatalf("missing next-step line %q: %s", want, stderr)
	}
	if !strings.Contains(stderr.String(), "the worker's terminal is left open for you") {
		t.Fatalf("next step does not tell the operator the terminal is left open: %s", stderr)
	}
	// SOH-811b F4.1: the hc path never types, so the blocked message
	// keeps the "no input was sent" claim.
	if !strings.Contains(stderr.String(), "no input was sent") {
		t.Fatalf("hc block lost the no-input claim: %s", stderr)
	}
	for _, call := range calls {
		switch call.Argv[0] {
		case "send", "keys":
			t.Fatalf("unexpected call (the trust screen must never be answered): %v", call.Argv)
		}
	}
}

// TestSoh811LegacyClaudeApiKeyBlocked pins E1 on the legacy transport: the
// start window's screen decides the gate (no new read), with the same
// blocked result and the same fixed next-step line.
func TestSoh811LegacyClaudeApiKeyBlocked(t *testing.T) {
	rules := []fakecli.Rule{{Argv: grokScreenRead("worker"), Stdout: soh811ClaudeAPIKeyScreen}}
	f := newSpawnFixture(t, append(rules, freshSpawnRules()...))
	configureSpawnFixture(t, &f)
	if err := os.WriteFile(filepath.Join(f.root, "roles", "worker.md"), []byte("---\nkind: claude\n---\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := fakecli.Install(t, f.bin, "claude", nil); err != nil {
		t.Fatal(err)
	}
	f.env["TMPDIR"] = f.root
	for _, key := range []string{"HOME", "USERPROFILE", "XDG_CONFIG_HOME", "TMPDIR", "PATH"} {
		t.Setenv(key, f.env[key])
	}
	code, out, stderr, calls := runCmdSpawn(t, f, []string{"worker"})
	if code != 7 {
		t.Fatalf("exit=%d want=7 stdout=%q stderr=%q", code, out, stderr)
	}
	if !strings.Contains(out, "blocked_at_startup") {
		t.Fatalf("missing blocked status: %s", out)
	}
	if !strings.Contains(stderr, "claude is asking whether to use ANTHROPIC_API_KEY from the environment") {
		t.Fatalf("missing next-step line: %s", stderr)
	}
	if !strings.Contains(stderr, "the worker's terminal is left open for you") {
		t.Fatalf("next step does not tell the operator the terminal is left open: %s", stderr)
	}
	if strings.Contains(out, "sk-ant-dummy-soh811") || strings.Contains(stderr, "sk-ant-dummy-soh811") {
		t.Fatalf("the screen's key value reached the output: %s", out)
	}
	// Correction F2/E1: the blocked path prints no screen text at all —
	// not even the fixed dialog title or the old redaction marker.
	if strings.Contains(out, "Detected a custom API key") || strings.Contains(out, "[redacted]") {
		t.Fatalf("screen text reached the output: %s", out)
	}
	// SOH-811b F4.1: a fresh legacy pane never types, so the blocked
	// message keeps the "no input was sent" claim.
	if !strings.Contains(stderr, "no input was sent") || strings.Contains(stderr, "clear-line") {
		t.Fatalf("fresh legacy pane lost the no-input claim: %s", stderr)
	}
	if got := sendKeysCalls(calls); len(got) != 0 {
		t.Fatalf("sent input: %#v", got)
	}
}

// soh811CloseRules are the fake hc close rules: Runtime.Close runs
// `hc kill` then `hc rm` on the terminal address (internal/hcbackend).
// The blocked path never closes, so the keep-open tests install these
// rules and assert the calls never happen — a restored close shows up as
// recorded calls instead of a fake missing its rule.
func soh811CloseRules(address string) []fakecli.Rule {
	return []fakecli.Rule{
		{Argv: []string{"kill", address, "--json"}, Stdout: `{"address":"` + address + `","state":"finished"}`},
		{Argv: []string{"rm", address, "--json"}, Stdout: `{"address":"` + address + `"}`},
	}
}

// assertSoh811TerminalKeptOpen pins the F2 contract on the observed fake
// calls: no input sent, no kill and no rm — the blocked path leaves the
// worker's terminal open for the operator, exactly like the pi login gate
// (SOH-685) and never closes a terminal it did not start.
func assertSoh811TerminalKeptOpen(t *testing.T, calls []fakecli.Call) {
	t.Helper()
	for _, call := range calls {
		switch call.Argv[0] {
		case "send", "keys", "kill", "rm":
			t.Fatalf("unexpected call (the terminal stays open and the screen is never answered): %v", call.Argv)
		}
	}
}

// TestSoh811HcClaudeBlockedKeepsTerminalOpen pins class variant F2.1: the
// hc claude API-key block exits 7 with the blocked receipt and leaves the
// worker's terminal open — no hc kill, no hc rm — and the next-step line
// tells the operator the terminal is left open for them.
func TestSoh811HcClaudeBlockedKeepsTerminalOpen(t *testing.T) {
	cwd, bin, _, env, cfg := hcSpawnFixture(t, "reviewer", "claude")
	body, _ := json.Marshal(map[string]string{"text": soh811ClaudeAPIKeyScreen})
	conn := newFakeSpawnRPCConn()
	seedWorkerExitReceipt(t, conn)
	rules := append(hcFixtureRules(),
		fakecli.Rule{Argv: []string{"get", "t7", "--json"}, Stdout: managedCoreRecord("t7", "reviewer", "claude", "idle")},
		fakecli.Rule{Argv: []string{"read", "t7", "--lines", "0", "--json"}, Stdout: string(body)},
		fakecli.Rule{Argv: []string{"read", "t7", "--lines", "40", "--json"}, Stdout: string(body)},
	)
	rules = append(rules, soh811CloseRules("t7")...)
	if _, err := fakecli.Install(t, bin, "hc", rules); err != nil {
		t.Fatal(err)
	}
	exit, out, stderr, calls := spawnHcExitWithLaunch(t, bin, []string{"reviewer", "--timeout", "60000"}, cfg, env, cwd, conn, nil)
	code := 0
	if exit != nil {
		code = exit.Code
	}
	if code != 7 {
		t.Fatalf("exit=%d want=7 stderr=%s out=%s", code, stderr, out)
	}
	if !spawnJSONHasField(t, out.String(), `"status": "blocked_at_startup"`) {
		t.Fatalf("missing blocked status: %s", out)
	}
	if !strings.Contains(stderr.String(), "the worker's terminal is left open for you") {
		t.Fatalf("next step does not tell the operator the terminal is left open: %s", stderr)
	}
	assertSoh811TerminalKeptOpen(t, calls)
}

// TestSoh811HcAgyTrustBlockedKeepsTerminalOpen pins the same contract for
// the hc agy folder-trust block: exit 7, terminal kept open, next step
// names the left-open terminal.
func TestSoh811HcAgyTrustBlockedKeepsTerminalOpen(t *testing.T) {
	cwd, bin, _, env, cfg := hcSpawnFixture(t, "reviewer", "agy")
	body, _ := json.Marshal(map[string]string{"text": soh811AgyTrustScreen})
	conn := newFakeSpawnRPCConn()
	seedWorkerExitReceipt(t, conn)
	rules := append(hcFixtureRules(),
		fakecli.Rule{Argv: []string{"get", "t7", "--json"}, Stdout: managedCoreRecord("t7", "reviewer", "agy", "idle")},
		fakecli.Rule{Argv: []string{"read", "t7", "--lines", "0", "--json"}, Stdout: string(body)},
		fakecli.Rule{Argv: []string{"read", "t7", "--lines", "40", "--json"}, Stdout: string(body)},
	)
	rules = append(rules, soh811CloseRules("t7")...)
	if _, err := fakecli.Install(t, bin, "hc", rules); err != nil {
		t.Fatal(err)
	}
	exit, out, stderr, calls := spawnHcExitWithLaunch(t, bin, []string{"reviewer", "--timeout", "60000"}, cfg, env, cwd, conn, nil)
	code := 0
	if exit != nil {
		code = exit.Code
	}
	if code != 7 {
		t.Fatalf("exit=%d want=7 stderr=%s out=%s", code, stderr, out)
	}
	if !spawnJSONHasField(t, out.String(), `"reason": "workspace-trust"`) {
		t.Fatalf("missing workspace-trust reason: %s", out)
	}
	if !strings.Contains(stderr.String(), "the worker's terminal is left open for you") {
		t.Fatalf("next step does not tell the operator the terminal is left open: %s", stderr)
	}
	assertSoh811TerminalKeptOpen(t, calls)
}

// TestSoh811LegacyHerdAdoptedRootNotClosed pins class variant F2.2: the
// legacy herd placement that adopts an existing empty tab root — the
// adoption sets created without running beforeCreate — blocks on the
// first-run screen but never issues `pane close`: neither the adopted root
// nor any other terminal is closed. The automatic placement and the
// explicit --tab-label herd both reproduce the review's adoption path.
func TestSoh811LegacyHerdAdoptedRootNotClosed(t *testing.T) {
	for _, tc := range []struct {
		name string
		args []string
	}{
		{"automatic herd placement", []string{"worker"}},
		{"explicit tab label herd", []string{"worker", "--tab-label", "herd"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rules := []fakecli.Rule{{Argv: grokScreenRead("worker"), Stdout: soh811ClaudeAPIKeyScreen}}
			rules = append(rules, freshSpawnRules()...)
			f := newSpawnFixture(t, rules)
			configureSpawnFixture(t, &f)
			if err := os.WriteFile(filepath.Join(f.root, "roles", "worker.md"), []byte("---\nkind: claude\n---\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			if _, err := fakecli.Install(t, f.bin, "claude", nil); err != nil {
				t.Fatal(err)
			}
			f.env["TMPDIR"] = f.root
			for _, key := range []string{"HOME", "USERPROFILE", "XDG_CONFIG_HOME", "TMPDIR", "PATH"} {
				t.Setenv(key, f.env[key])
			}
			f.env["SOHO_LAYOUT"] = "tab"
			sd := core.StateDir(f.ctx, f.env, f.cwd)
			if err := os.WriteFile(filepath.Join(sd, "herd-tab"), []byte("t-herd\therd	auto\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			code, out, stderr, calls := runCmdSpawn(t, f, tc.args)
			if code != 7 {
				t.Fatalf("exit=%d want=7 stdout=%q stderr=%q calls=%+v", code, out, stderr, calls)
			}
			if !spawnJSONHasField(t, out, `"pane_id": "p-root"`) || !spawnJSONHasField(t, out, `"status": "blocked_at_startup"`) {
				t.Fatalf("test did not reach the adopted-root blocked path: %s", out)
			}
			for _, call := range calls {
				if len(call.Argv) >= 2 && call.Argv[0] == "pane" && call.Argv[1] == "close" {
					t.Fatalf("adopted root was closed: %v; calls=%+v", call.Argv, calls)
				}
			}
		})
	}
}

// TestSoh811HcWrappedHintsBlock pins E1 end to end on hc: the reviewer's
// three narrow-terminal captures — the claude API-key hint, the claude
// theme hint and the agy navigate/confirm hint, each wrapped over two
// lines — block with the same receipt as their unwrapped screens, and the
// terminal stays open.
func TestSoh811HcWrappedHintsBlock(t *testing.T) {
	for _, tc := range []struct{ name, kind, screen string }{
		{"claude api key hint wrapped", "claude", strings.Replace(soh811ClaudeAPIKeyScreen, "enter to confirm · esc to cancel", "enter to confirm · esc to\ncancel", 1)},
		{"claude theme hint wrapped", "claude", strings.Replace(soh811ClaudeThemeScreen, "↑/↓ to navigate · enter to continue · ctrl+t to disable highlighting", "↑/↓ to navigate · enter to\ncontinue · ctrl+t to disable highlighting", 1)},
		{"agy hint wrapped", "agy", strings.Replace(soh811AgyTrustScreen, "↑/↓ Navigate · enter Confirm", "↑/↓ Navigate · enter\nConfirm", 1)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cwd, bin, _, env, cfg := hcSpawnFixture(t, "reviewer", tc.kind)
			body, _ := json.Marshal(map[string]string{"text": tc.screen})
			conn := newFakeSpawnRPCConn()
			seedWorkerExitReceipt(t, conn)
			rules := append(hcFixtureRules(),
				fakecli.Rule{Argv: []string{"get", "t7", "--json"}, Stdout: managedCoreRecord("t7", "reviewer", tc.kind, "idle")},
				fakecli.Rule{Argv: []string{"read", "t7", "--lines", "0", "--json"}, Stdout: string(body)},
				fakecli.Rule{Argv: []string{"read", "t7", "--lines", "40", "--json"}, Stdout: string(body)},
			)
			if _, err := fakecli.Install(t, bin, "hc", rules); err != nil {
				t.Fatal(err)
			}
			exit, out, stderr, calls := spawnHcExitWithLaunch(t, bin, []string{"reviewer", "--timeout", "60000"}, cfg, env, cwd, conn, nil)
			code := 0
			if exit != nil {
				code = exit.Code
			}
			if code != 7 {
				t.Fatalf("exit=%d want=7 stderr=%s out=%s", code, stderr, out)
			}
			if !spawnJSONHasField(t, out.String(), `"status": "blocked_at_startup"`) {
				t.Fatalf("missing blocked status: %s", out)
			}
			assertSoh811TerminalKeptOpen(t, calls)
		})
	}
}

// TestSoh811LegacyGivenPaneClearLineMessage pins class variant F4.1 on the
// legacy side: the given-pane path sends the legacy \x15 clear-line before
// the start (SOH-811 F4), so the blocked message must say that a clear-line
// character (Ctrl-U) was sent before the assistant started and nothing was
// typed into the dialog — and must not claim "no input was sent". The fake
// records the send, which the test asserts too.
func TestSoh811LegacyGivenPaneClearLineMessage(t *testing.T) {
	rules := []fakecli.Rule{
		{Argv: grokScreenRead("worker"), Stdout: soh811ClaudeAPIKeyScreen},
		{Argv: []string{"pane", "send-text"}, ArgvPrefix: true},
	}
	rules = append(rules, freshSpawnRules()...)
	f := newSpawnFixture(t, rules)
	configureSpawnFixture(t, &f)
	if err := os.WriteFile(filepath.Join(f.root, "roles", "worker.md"), []byte("---\nkind: claude\n---\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := fakecli.Install(t, f.bin, "claude", nil); err != nil {
		t.Fatal(err)
	}
	f.env["TMPDIR"] = f.root
	for _, key := range []string{"HOME", "USERPROFILE", "XDG_CONFIG_HOME", "TMPDIR", "PATH"} {
		t.Setenv(key, f.env[key])
	}
	code, out, stderr, calls := runCmdSpawn(t, f, []string{"worker", "--pane", "p-given"})
	if code != 7 {
		t.Fatalf("exit=%d want=7 stdout=%q stderr=%q", code, out, stderr)
	}
	// The spawn never sends the clear-line on Windows, so there the blocked
	// message says that no input was sent, and nothing was.
	clearLine := "a clear-line character (Ctrl-U) was sent before the assistant started and nothing was typed into the dialog"
	wantClaim, otherClaim := clearLine, "no input was sent"
	if runtime.GOOS == "windows" {
		wantClaim, otherClaim = otherClaim, clearLine
	}
	if !strings.Contains(stderr, wantClaim) {
		t.Fatalf("blocked message does not say %q: %s", wantClaim, stderr)
	}
	if strings.Contains(stderr, otherClaim) {
		t.Fatalf("blocked message claims %q: %s", otherClaim, stderr)
	}
	sent := false
	for _, call := range calls {
		if len(call.Argv) >= 4 && call.Argv[0] == "pane" && call.Argv[1] == "send-text" && call.Argv[2] == "p-given" && strings.Contains(call.Argv[3], "\x15") {
			sent = true
		}
	}
	if sent != (runtime.GOOS != "windows") {
		t.Fatalf("clear-line sent=%v on %s: %+v", sent, runtime.GOOS, calls)
	}
}

// TestSoh811LegacyBusyRetryClearLineMessage pins the busy-retry side of
// class variant F4.1: the retry re-sends the \x15 clear-line before the
// start, so the blocked message names the clear-line instead of claiming
// "no input was sent".
func TestSoh811LegacyBusyRetryClearLineMessage(t *testing.T) {
	rules := []fakecli.Rule{
		{Argv: grokScreenRead("worker"), Stdout: soh811ClaudeAPIKeyScreen},
		{Argv: []string{"pane", "send-text"}, ArgvPrefix: true},
		{Argv: []string{"agent", "start"}, ArgvPrefix: true, Call: 1, Stderr: `{"error":{"code":"agent_pane_busy","message":"busy"}}`, Code: 1},
		{Argv: []string{"agent", "start"}, ArgvPrefix: true, Call: 2, Stdout: `{"result":{"started":true}}`},
	}
	rules = append(rules, freshSpawnRules()...)
	f := newSpawnFixture(t, rules)
	configureSpawnFixture(t, &f)
	if err := os.WriteFile(filepath.Join(f.root, "roles", "worker.md"), []byte("---\nkind: claude\n---\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := fakecli.Install(t, f.bin, "claude", nil); err != nil {
		t.Fatal(err)
	}
	f.env["TMPDIR"] = f.root
	for _, key := range []string{"HOME", "USERPROFILE", "XDG_CONFIG_HOME", "TMPDIR", "PATH"} {
		t.Setenv(key, f.env[key])
	}
	code, out, stderr, calls := runCmdSpawn(t, f, []string{"worker"})
	if code != 7 {
		t.Fatalf("exit=%d want=7 stdout=%q stderr=%q", code, out, stderr)
	}
	// The spawn never sends the clear-line on Windows, so there the blocked
	// message says that no input was sent, and nothing was.
	clearLine := "a clear-line character (Ctrl-U) was sent before the assistant started and nothing was typed into the dialog"
	wantClaim, otherClaim := clearLine, "no input was sent"
	if runtime.GOOS == "windows" {
		wantClaim, otherClaim = otherClaim, clearLine
	}
	if !strings.Contains(stderr, wantClaim) {
		t.Fatalf("blocked message does not say %q: %s", wantClaim, stderr)
	}
	if strings.Contains(stderr, otherClaim) {
		t.Fatalf("blocked message claims %q: %s", otherClaim, stderr)
	}
	sent := false
	for _, call := range calls {
		if len(call.Argv) >= 4 && call.Argv[0] == "pane" && call.Argv[1] == "send-text" && strings.Contains(call.Argv[3], "\x15") {
			sent = true
		}
	}
	if sent != (runtime.GOOS != "windows") {
		t.Fatalf("clear-line sent by the retry=%v on %s: %+v", sent, runtime.GOOS, calls)
	}
}

// soh811ScreenRaceRules wires the fake hc reads for the F5.1 interleavings:
// the first `read t7 --lines 0` call answers `first`, every later one
// answers `second` (the gate's re-read is the second call; the fallback
// keeps any extra call on the latest screen).
func soh811ScreenRaceRules(kind, first, second string) []fakecli.Rule {
	read := []string{"read", "t7", "--lines", "0", "--json"}
	return append(hcFixtureRules(),
		fakecli.Rule{Argv: []string{"get", "t7", "--json"}, Stdout: managedCoreRecord("t7", "reviewer", kind, "idle")},
		fakecli.Rule{Argv: read, Call: 1, Stdout: first},
		fakecli.Rule{Argv: read, Call: 2, Stdout: second},
		fakecli.Rule{Argv: read, Stdout: second},
	)
}

// TestSoh811AgyScreenRaceDecidesOnSecondRead pins class variant F5.1: the
// hc agy gate takes a second read about firstRunReadWindow after the
// start-window read and decides on the second. First read empty, second the
// trust dialog → blocked; first the dialog, second a composer → ready. The
// delayed case also proves the gate waited the window.
func TestSoh811AgyScreenRaceDecidesOnSecondRead(t *testing.T) {
	for _, tc := range []struct {
		name, first, second string
		wantCode            int
		secondFails         bool
	}{
		{"delayed trust", "", soh811AgyTrustScreen, 7, false},
		{"dismissed trust", soh811AgyTrustScreen, "❯ describe a task\n", 0, false},
		// The first read is the fallback only when the second read fails.
		{"second read fails falls back to the first", soh811AgyTrustScreen, "", 7, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cwd, bin, _, env, cfg := hcSpawnFixture(t, "reviewer", "agy")
			first, _ := json.Marshal(map[string]string{"text": tc.first})
			second, _ := json.Marshal(map[string]string{"text": tc.second})
			conn := newFakeSpawnRPCConn()
			seedWorkerExitReceipt(t, conn)
			rules := soh811ScreenRaceRules("agy", string(first), string(second))
			if tc.secondFails {
				// The gate's re-read (call 2) fails; the start-window read
				// decides.
				rules = append(rules[:len(rules)-2], fakecli.Rule{Argv: []string{"read", "t7", "--lines", "0", "--json"}, Call: 2, Code: 1})
			}
			if _, err := fakecli.Install(t, bin, "hc", rules); err != nil {
				t.Fatal(err)
			}
			start := time.Now()
			exit, out, stderr, calls := spawnHcExitWithLaunch(t, bin, []string{"reviewer", "--timeout", "60000"}, cfg, env, cwd, conn, nil)
			elapsed := time.Since(start)
			code := 0
			if exit != nil {
				code = exit.Code
			}
			if code != tc.wantCode {
				t.Fatalf("exit=%d want=%d stderr=%s out=%s", code, tc.wantCode, stderr, out)
			}
			if tc.wantCode == 7 {
				if elapsed < firstRunReadWindow-100*time.Millisecond {
					t.Fatalf("gate decided without waiting the re-read window: %v", elapsed)
				}
				if !spawnJSONHasField(t, out.String(), `"status": "blocked_at_startup"`) {
					t.Fatalf("missing blocked status: %s", out)
				}
				if !spawnJSONHasField(t, out.String(), `"reason": "workspace-trust"`) {
					t.Fatalf("missing workspace-trust reason: %s", out)
				}
			} else if !spawnJSONHasField(t, out.String(), `"status": "ready"`) {
				t.Fatalf("not ready: %s", out)
			}
			assertSoh811TerminalKeptOpen(t, calls)
		})
	}
}

// TestSoh811HcClaudeScreenRaceDecidesOnSecondRead pins E2 for the hc claude
// gate: both reads belong to the gate, the second decides — an empty first
// read followed by the API-key dialog blocks, a dialog first followed by a
// composer stays ready.
func TestSoh811HcClaudeScreenRaceDecidesOnSecondRead(t *testing.T) {
	for _, tc := range []struct {
		name, first, second string
		wantCode            int
		secondFails         bool
	}{
		{"delayed dialog", "", soh811ClaudeAPIKeyScreen, 7, false},
		{"dismissed dialog", soh811ClaudeAPIKeyScreen, soh811ClaudeComposerScreen, 0, false},
		// The first read is the fallback only when the second read fails.
		{"second read fails falls back to the first", soh811ClaudeAPIKeyScreen, "", 7, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cwd, bin, _, env, cfg := hcSpawnFixture(t, "reviewer", "claude")
			first, _ := json.Marshal(map[string]string{"text": tc.first})
			second, _ := json.Marshal(map[string]string{"text": tc.second})
			conn := newFakeSpawnRPCConn()
			seedWorkerExitReceipt(t, conn)
			rules := soh811ScreenRaceRules("claude", string(first), string(second))
			if tc.secondFails {
				// The gate's re-read (call 2) fails; the first read decides.
				rules = append(rules[:len(rules)-2], fakecli.Rule{Argv: []string{"read", "t7", "--lines", "0", "--json"}, Call: 2, Code: 1})
			}
			if _, err := fakecli.Install(t, bin, "hc", rules); err != nil {
				t.Fatal(err)
			}
			exit, out, stderr, calls := spawnHcExitWithLaunch(t, bin, []string{"reviewer", "--timeout", "60000"}, cfg, env, cwd, conn, nil)
			code := 0
			if exit != nil {
				code = exit.Code
			}
			if code != tc.wantCode {
				t.Fatalf("exit=%d want=%d stderr=%s out=%s", code, tc.wantCode, stderr, out)
			}
			if tc.wantCode == 7 {
				if !spawnJSONHasField(t, out.String(), `"status": "blocked_at_startup"`) {
					t.Fatalf("missing blocked status: %s", out)
				}
				if !spawnJSONHasField(t, out.String(), `"reason": "sign-in-required"`) {
					t.Fatalf("missing sign-in-required reason: %s", out)
				}
			} else if !spawnJSONHasField(t, out.String(), `"status": "ready"`) {
				t.Fatalf("not ready: %s", out)
			}
			assertSoh811TerminalKeptOpen(t, calls)
		})
	}
}

// TestSoh811BlockedPrintsNoScreenText pins class variant F2.1 and the
// correction's no-screen contract (E1) on the hc gate: the SOH-811 blocked
// paths print no screen text at all. The API-key dialog wrapped after the
// colon and inside the variable name still blocks (the matchers are
// whitespace-free), and no byte of the key value — nor any other screen
// content — reaches stdout or stderr: the warning carries only the fixed
// text, the reason, the next step and the cwd. The reviewed redaction
// replaced only the line holding the whole variable name, so a wrapped
// echo leaked the key; printing nothing removes the leak class.
func TestSoh811BlockedPrintsNoScreenText(t *testing.T) {
	const key = "sk-ant-dummy-soh811"
	const echo = "ANTHROPIC_API_KEY: sk-ant-..." + key
	for _, tc := range []struct{ name, screen string }{
		{"key wrapped after the colon", strings.Replace(soh811ClaudeAPIKeyScreen, echo, "ANTHROPIC_API_KEY:\nsk-ant-..."+key, 1)},
		{"key wrapped inside the variable name", strings.Replace(soh811ClaudeAPIKeyScreen, echo, "ANTHROPIC_API_\nKEY: sk-ant-..."+key, 1)},
		{"key wrapped inside the value", strings.Replace(soh811ClaudeAPIKeyScreen, echo, "ANTHROPIC_API_KEY: sk-ant-...\n"+key, 1)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cwd, bin, _, env, cfg := hcSpawnFixture(t, "reviewer", "claude")
			body, _ := json.Marshal(map[string]string{"text": tc.screen})
			conn := newFakeSpawnRPCConn()
			seedWorkerExitReceipt(t, conn)
			rules := append(hcFixtureRules(),
				fakecli.Rule{Argv: []string{"get", "t7", "--json"}, Stdout: managedCoreRecord("t7", "reviewer", "claude", "idle")},
				fakecli.Rule{Argv: []string{"read", "t7", "--lines", "0", "--json"}, Stdout: string(body)},
				fakecli.Rule{Argv: []string{"read", "t7", "--lines", "40", "--json"}, Stdout: string(body)},
			)
			if _, err := fakecli.Install(t, bin, "hc", rules); err != nil {
				t.Fatal(err)
			}
			exit, out, stderr, calls := spawnHcExitWithLaunch(t, bin, []string{"reviewer", "--timeout", "60000"}, cfg, env, cwd, conn, nil)
			code := 0
			if exit != nil {
				code = exit.Code
			}
			if code != 7 {
				t.Fatalf("exit=%d want=7 stderr=%s out=%s", code, stderr, out)
			}
			if !spawnJSONHasField(t, out.String(), `"status": "blocked_at_startup"`) || !spawnJSONHasField(t, out.String(), `"reason": "sign-in-required"`) {
				t.Fatalf("missing blocked receipt: %s", out)
			}
			for _, text := range []string{key, "Detected a custom API key", "[redacted]"} {
				if strings.Contains(out.String(), text) || strings.Contains(stderr.String(), text) {
					t.Fatalf("screen text %q reached the output: stdout=%s stderr=%s", text, out.String(), stderr.String())
				}
			}
			assertSoh811TerminalKeptOpen(t, calls)
		})
	}
	t.Run("agy trust screen is never printed", func(t *testing.T) {
		cwd, bin, _, env, cfg := hcSpawnFixture(t, "reviewer", "agy")
		body, _ := json.Marshal(map[string]string{"text": soh811AgyTrustScreen})
		conn := newFakeSpawnRPCConn()
		seedWorkerExitReceipt(t, conn)
		rules := append(hcFixtureRules(),
			fakecli.Rule{Argv: []string{"get", "t7", "--json"}, Stdout: managedCoreRecord("t7", "reviewer", "agy", "idle")},
			fakecli.Rule{Argv: []string{"read", "t7", "--lines", "0", "--json"}, Stdout: string(body)},
			fakecli.Rule{Argv: []string{"read", "t7", "--lines", "40", "--json"}, Stdout: string(body)},
		)
		if _, err := fakecli.Install(t, bin, "hc", rules); err != nil {
			t.Fatal(err)
		}
		exit, out, stderr, calls := spawnHcExitWithLaunch(t, bin, []string{"reviewer", "--timeout", "60000"}, cfg, env, cwd, conn, nil)
		code := 0
		if exit != nil {
			code = exit.Code
		}
		if code != 7 {
			t.Fatalf("exit=%d want=7 stderr=%s out=%s", code, stderr, out)
		}
		for _, text := range []string{"Accessing workspace", "Yes, I trust this folder", "/work/project\n"} {
			if strings.Contains(out.String(), text) || strings.Contains(stderr.String(), text) {
				t.Fatalf("screen text %q reached the output: stdout=%s stderr=%s", text, out.String(), stderr.String())
			}
		}
		assertSoh811TerminalKeptOpen(t, calls)
	})
}
