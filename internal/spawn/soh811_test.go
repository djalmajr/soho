package spawn

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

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

const soh811ClaudeThemeScreen = `Welcome to Claude Code v2.1.352

 Let's get started.

 Choose the text style that looks best with your terminal
 To change this later, run /theme

 ❯ ✔ Auto (match terminal)
     Dark mode
     Light mode

 ╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌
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
	want := "agy is asking to trust " + cwd + "; open agy once in that folder and accept, then spawn again"
	if !strings.Contains(stderr.String(), want) {
		t.Fatalf("missing next-step line %q: %s", want, stderr)
	}
	if !strings.Contains(stderr.String(), "the worker's terminal is left open for you") {
		t.Fatalf("next step does not tell the operator the terminal is left open: %s", stderr)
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
