package spawn

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/kinds"
	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/testutil/fakecli"
)

// SOH-785 stage b: the fx gateway key warning. [E1] covers the pre-launch
// key check (absent from the snapshot and the Core -> one warning naming
// the --env-from remedy; present in either -> silent, and the key value
// never reaches any output) and [E2] the post-launch sign-in screen
// warning; [compat] the spawn status and exit code stay unchanged on every
// path. The screen fixtures are the fx 0.0.20 capture kept beside this
// slice's report (soh785b-impl-20261217T130727.probe.fx-screen.txt),
// captured from the installed fx 0.0.20 in a pristine HOME/FX_HOME; the
// composer screen is the same capture without the menu block.
//
// The Core key probe is piKeyProbeCore, the existing SOH-662 probe: the
// Core-present and absent-from-both cases below drive it through the real
// hc launch with a scripted exec answer. An end-to-end fx launch that
// carries an --env-from snapshot is refused by the hc backend's fx profile
// validator (the same boundary TestSoh785FxEnvFromDeliversSnapshot pins at
// the starter seam), so the snapshot case calls the check directly under
// the package's stubPiKeyProbe convention.

const fxSignInScreen785 = `𝒇x v0.0.20 · Run /help for commands

┃
────────────────────────────────────────────────────────────────────────────────────────────────────
   Welcome to fx

   fx can access AI models with an account, subscription, or API key.
   Choose a sign-in option below, or add your own API key.

   You can change this anytime with /provider.

   Get started
   › Sign in with Vercel
     Sign in with Google (AI Ultra)
     Gemini API key
     Sign in with Codex
     Sign in with Grok
     Add an API key
   ⚠︎ Note: fx is experimental and defaults to auto mode. Learn more


   esc to set up later · explore all commands with /help


────────────────────────────────────────────────────────────────────────────────────────────────────
auto · gemini-4-neon`

const fxComposerScreen785 = `𝒇x v0.0.20 · Run /help for commands

┃
────────────────────────────────────────────────────────────────────────────────────────────────────


────────────────────────────────────────────────────────────────────────────────────────────────────
auto · gemini-4-neon`

// fxGatewayKeyFixture is the fake key value the tests hand fx; it is never
// a real secret and must never reach any output.
const fxGatewayKeyFixture = "FAKE fixture gateway key"

// fxGatewayKeyWarning785 and fxSignInWarning785 pin the two warning lines
// literally: deriving them from the production helpers would make the tests
// tautological.
const fxGatewayKeyWarning785 = "soho: warning: spawn: fx worker 'fx' has no AI_GATEWAY_API_KEY; pass --env-from AI_GATEWAY_API_KEY or it opens on the fx sign-in screen"
const fxSignInWarning785 = "soho: warning: spawn: fx worker 'fx' is on the fx sign-in screen; pass --env-from AI_GATEWAY_API_KEY to open past it, or complete sign-in in the worker terminal"

// fxReadRule785 answers the post-launch visible screen read with the given
// screen text, the way the hc backend reads it (read <addr> --lines 0
// --json).
func fxReadRule785(t *testing.T, screen string) fakecli.Rule {
	t.Helper()
	raw, err := json.Marshal(map[string]any{"text": screen, "complete": true})
	if err != nil {
		t.Fatal(err)
	}
	return fakecli.Rule{Argv: []string{"read", "t7", "--lines", "0", "--json"}, Stdout: string(raw)}
}

// fxCoreProbeRule785 answers the Core key probe (hc exec --timeout 5
// sh -c …, the piKeyProbeCore shape) with the given exit code: 97 is the
// probe's absent exit, 0 is present.
func fxCoreProbeRule785(code int) fakecli.Rule {
	return fakecli.Rule{Argv: []string{"exec", "--timeout", "5", "sh", "-c"}, ArgvPrefix: true, Code: code}
}

// fxAssertReadsAndProbe pins the hc call boundary of a key-checking spawn:
// the session reads, the roster listing, the screen reads and the Core key
// probe only — no run, connect, pane, tab, focus, keys or send verb, and no
// herdr call.
func fxAssertReadsAndProbe(t *testing.T, bin string, calls []fakecli.Call) {
	t.Helper()
	for _, c := range calls {
		switch c.Argv[0] {
		case "get", "ls", "kill", "rm", "read", "exec":
		default:
			t.Fatalf("hc call outside reads, cleanup and the key probe: %q", c.Argv)
		}
	}
	if herdr, err := fakecli.ReadCalls(filepath.Join(bin, "herdr.calls.jsonl")); err == nil {
		if len(herdr) != 0 {
			t.Fatalf("herdr was called under transport=hc: %v", herdr)
		}
	} else if !os.IsNotExist(err) {
		t.Fatal(err)
	}
}

// fxProbeCalls counts the Core key probe calls in the call log.
func fxProbeCalls(t *testing.T, bin string) int {
	t.Helper()
	n := 0
	for _, c := range hcCallLog(t, bin) {
		if len(c.Argv) > 0 && c.Argv[0] == "exec" {
			n++
		}
	}
	return n
}

// fxReadCount785 counts the visible screen reads in the call log; every
// read must target the worker's terminal address.
func fxReadCount785(t *testing.T, bin string) int {
	t.Helper()
	n := 0
	for _, c := range hcCallLog(t, bin) {
		if len(c.Argv) > 0 && c.Argv[0] == "read" {
			if len(c.Argv) < 2 || c.Argv[1] != "t7" {
				t.Fatalf("screen read %v does not target address t7", c.Argv)
			}
			n++
		}
	}
	return n
}

func TestSoh785WarnsGatewayKeyAbsentFromBoth(t *testing.T) {
	// [E1] the key is in neither the --env-from snapshot (none given) nor
	// the Core environment (the probe answers 97): one pre-launch warning
	// naming the remedy, and the spawn still opens ready — a warning never
	// refuses.
	cwd, bin, _, env, ctx := hcSpawnFixture(t, "fx", "fx")
	if _, ok := env["AI_GATEWAY_API_KEY"]; ok {
		t.Fatal("the fixture environment already carries the gateway key")
	}
	if runtime.GOOS == "windows" {
		env["PATHEXT"] = ".exe"
	}
	rules := append(hcFixtureRules(),
		fakecli.Rule{Argv: []string{"get", "t7", "--json"}, Stdout: fxReadyRecord},
		fxCoreProbeRule785(97),
		fxReadRule785(t, fxComposerScreen785),
	)
	if _, err := fakecli.Install(t, bin, "hc", rules); err != nil {
		t.Fatal(err)
	}
	conn := newFakeSpawnRPCConn(rpcHelloSuccess + "\n" + rpcRunSuccess + "\n")
	out, stderr, calls := spawnHcWithConn(t, bin, []string{"fx", "--mcp", "none", "--model", "vercel/gpt-5", "--approvals", "auto"}, ctx, env, cwd, conn)
	fxAssertReadsAndProbe(t, bin, calls)
	if !strings.Contains(stderr.String(), fxGatewayKeyWarning785) {
		t.Fatalf("stderr=%q, want the pre-launch key warning %q", stderr.String(), fxGatewayKeyWarning785)
	}
	if n := strings.Count(stderr.String(), "has no AI_GATEWAY_API_KEY"); n != 1 {
		t.Fatalf("stderr=%q, want exactly one key warning, got %d", stderr.String(), n)
	}
	if strings.Contains(stderr.String(), fxSignInWarning785) {
		t.Fatalf("stderr=%q, want no sign-in warning under a composer screen", stderr.String())
	}
	if n := fxProbeCalls(t, bin); n != 1 {
		t.Fatalf("Core probe calls=%d, want exactly one", n)
	}
	// [compat] the warning changes no status and no exit code.
	if !spawnJSONHasField(t, out.String(), `"status": "ready"`) {
		t.Fatalf("unexpected spawn result: %s", out.String())
	}
}

func TestSoh785SilentWhenCoreHasGatewayKey(t *testing.T) {
	// [E1] the Core environment carries the key (the probe answers 0):
	// silent, and the probe is what proved it.
	cwd, bin, _, env, ctx := hcSpawnFixture(t, "fx", "fx")
	if _, ok := env["AI_GATEWAY_API_KEY"]; ok {
		t.Fatal("the fixture environment already carries the gateway key")
	}
	rules := append(hcFixtureRules(),
		fakecli.Rule{Argv: []string{"get", "t7", "--json"}, Stdout: fxReadyRecord},
		fxCoreProbeRule785(0),
		fxReadRule785(t, fxComposerScreen785),
	)
	if _, err := fakecli.Install(t, bin, "hc", rules); err != nil {
		t.Fatal(err)
	}
	conn := newFakeSpawnRPCConn(rpcHelloSuccess + "\n" + rpcRunSuccess + "\n")
	out, stderr, calls := spawnHcWithConn(t, bin, []string{"fx", "--mcp", "none", "--model", "vercel/gpt-5", "--approvals", "auto"}, ctx, env, cwd, conn)
	fxAssertReadsAndProbe(t, bin, calls)
	if strings.Contains(stderr.String(), "AI_GATEWAY_API_KEY") {
		t.Fatalf("stderr=%q, want silence under a Core-present key", stderr.String())
	}
	if n := fxProbeCalls(t, bin); n != 1 {
		t.Fatalf("Core probe calls=%d, want exactly one", n)
	}
	if !spawnJSONHasField(t, out.String(), `"status": "ready"`) {
		t.Fatalf("unexpected spawn result: %s", out.String())
	}
}

func TestSoh785SilentWhenSnapshotHasGatewayKey(t *testing.T) {
	// [E1] the key rides the --env-from snapshot: the check stays silent
	// and the Core probe never runs. The end-to-end path is outside this
	// slice (the hc backend's fx profile validator refuses a launch whose
	// environment carries keys other than the private FX_HOME — the
	// boundary TestSoh785FxEnvFromDeliversSnapshot pins), so the case
	// calls warnFxGatewayKeyAbsent directly. The control run — the same
	// call with an empty snapshot and an absent Core — proves the very
	// call path warns when the key is not there. The fixture environment
	// keeps the check's friction log (Warn resolves the hc session) inside
	// the test's temporary state.
	_, bin, _, env, ctx := hcSpawnFixture(t, "fx", "fx")
	if _, ok := env["AI_GATEWAY_API_KEY"]; ok {
		t.Fatal("the fixture environment already carries the gateway key")
	}
	if _, err := fakecli.Install(t, bin, "hc", hcFixtureRules()); err != nil {
		t.Fatal(err)
	}
	args := []string{"--permission-mode", "auto", "--provider", "gateway", "--model", "vercel/gpt-5"}
	home := &spawnOptions{name: "fx", launchProfile: kinds.LaunchProfile{Name: kinds.FxNativeProfile, EnvOverrides: map[string]string{"FX_HOME": t.TempDir()}}}

	stubbed := 0
	stubPiKeyProbe(t, true, &stubbed)
	withSnapshot := *home
	withSnapshot.envSnapshot = map[string]string{"AI_GATEWAY_API_KEY": fxGatewayKeyFixture}
	stderr := runFxKeyCheckCaptured(t, &withSnapshot, ctx, env, args)
	if stderr != "" {
		t.Fatalf("snapshot-present check warned: %q", stderr)
	}
	if stubbed != 0 {
		t.Fatalf("Core probe ran %d times although the snapshot carries the key", stubbed)
	}

	stubbed = 0
	stubPiKeyProbe(t, false, &stubbed)
	control := runFxKeyCheckCaptured(t, home, ctx, env, args)
	if control != fxGatewayKeyWarning785+"\n" {
		t.Fatalf("control stderr=%q, want exactly the key warning", control)
	}
	if strings.Contains(control, fxGatewayKeyFixture) {
		t.Fatalf("control warning carries a key value: %q", control)
	}
	if stubbed != 1 {
		t.Fatalf("Core probe ran %d times in the control, want once", stubbed)
	}
}

// runFxKeyCheckCaptured runs warnFxGatewayKeyAbsent against the given
// options and returns everything it wrote to stderr.
func runFxKeyCheckCaptured(t *testing.T, o *spawnOptions, ctx *core.Config, env platform.Env, args []string) string {
	t.Helper()
	oldOut, oldErr := platform.Stdout, platform.Stderr
	var buf strings.Builder
	platform.Stdout, platform.Stderr = &strings.Builder{}, &buf
	defer func() { platform.Stdout, platform.Stderr = oldOut, oldErr }()
	warnFxGatewayKeyAbsent(o, ctx, env, args)
	return buf.String()
}

func TestSoh785SilentForNonGatewayProvider(t *testing.T) {
	// The effective provider is not the gateway (the user's --provider
	// wins over the pin): the key check stays out, and the probe never
	// runs.
	cwd, bin, _, env, ctx := hcSpawnFixture(t, "fx", "fx")
	if _, ok := env["AI_GATEWAY_API_KEY"]; ok {
		t.Fatal("the fixture environment already carries the gateway key")
	}
	stubbed := 0
	stubPiKeyProbe(t, false, &stubbed)
	rules := append(hcFixtureRules(),
		fakecli.Rule{Argv: []string{"get", "t7", "--json"}, Stdout: fxReadyRecord},
		fxReadRule785(t, fxComposerScreen785),
	)
	if _, err := fakecli.Install(t, bin, "hc", rules); err != nil {
		t.Fatal(err)
	}
	conn := newFakeSpawnRPCConn(rpcHelloSuccess + "\n" + rpcRunSuccess + "\n")
	out, stderr, calls := spawnHcWithConn(t, bin, []string{"fx", "--mcp", "none", "--model", "vercel/gpt-5", "--approvals", "auto", "--", "--provider", "codex"}, ctx, env, cwd, conn)
	assertHcOnlyReads(t, bin, calls)
	if strings.Contains(stderr.String(), "AI_GATEWAY_API_KEY") {
		t.Fatalf("stderr=%q, want silence for a non-gateway provider", stderr.String())
	}
	if stubbed != 0 {
		t.Fatalf("Core probe ran %d times although the provider is not the gateway", stubbed)
	}
	if !spawnJSONHasField(t, out.String(), `"status": "ready"`) {
		t.Fatalf("unexpected spawn result: %s", out.String())
	}
}

func TestSoh785SilentWithoutPinnedProvider(t *testing.T) {
	// With no model the native profile pins no provider pair: fx's own
	// default provider stays the user's choice, which soho never reads,
	// and the key check stays silent.
	cwd, bin, _, env, ctx := hcSpawnFixture(t, "fx", "fx")
	if _, ok := env["AI_GATEWAY_API_KEY"]; ok {
		t.Fatal("the fixture environment already carries the gateway key")
	}
	stubbed := 0
	stubPiKeyProbe(t, false, &stubbed)
	rules := append(hcFixtureRules(),
		fakecli.Rule{Argv: []string{"get", "t7", "--json"}, Stdout: fxReadyRecord},
		fxReadRule785(t, fxComposerScreen785),
	)
	if _, err := fakecli.Install(t, bin, "hc", rules); err != nil {
		t.Fatal(err)
	}
	conn := newFakeSpawnRPCConn(rpcHelloSuccess + "\n" + rpcRunSuccess + "\n")
	out, stderr, calls := spawnHcWithConn(t, bin, []string{"fx", "--approvals", "auto"}, ctx, env, cwd, conn)
	assertHcOnlyReads(t, bin, calls)
	if strings.Contains(stderr.String(), "AI_GATEWAY_API_KEY") {
		t.Fatalf("stderr=%q, want silence without a pinned provider", stderr.String())
	}
	if stubbed != 0 {
		t.Fatalf("Core probe ran %d times although no provider is pinned", stubbed)
	}
	if !spawnJSONHasField(t, out.String(), `"status": "ready"`) {
		t.Fatalf("unexpected spawn result: %s", out.String())
	}
}

func TestSoh785WarnsSignInScreenAfterLaunch(t *testing.T) {
	// [E2] the Core carries the key (the pre-launch check stays silent)
	// and the fresh screen owns the fx 0.0.20 sign-in menu: the
	// post-launch warning names the same remedy, and [compat] the spawn
	// stays ready with no exit-code change.
	cwd, bin, _, env, ctx := hcSpawnFixture(t, "fx", "fx")
	stubbed := 0
	stubPiKeyProbe(t, true, &stubbed)
	rules := append(hcFixtureRules(),
		fakecli.Rule{Argv: []string{"get", "t7", "--json"}, Stdout: fxReadyRecord},
		fxReadRule785(t, fxSignInScreen785),
	)
	if _, err := fakecli.Install(t, bin, "hc", rules); err != nil {
		t.Fatal(err)
	}
	conn := newFakeSpawnRPCConn(rpcHelloSuccess + "\n" + rpcRunSuccess + "\n")
	out, stderr, calls := spawnHcWithConn(t, bin, []string{"fx", "--mcp", "none", "--model", "vercel/gpt-5", "--approvals", "auto"}, ctx, env, cwd, conn)
	assertHcOnlyReads(t, bin, calls)
	if !strings.Contains(stderr.String(), fxSignInWarning785) {
		t.Fatalf("stderr=%q, want the sign-in screen warning %q", stderr.String(), fxSignInWarning785)
	}
	if n := strings.Count(stderr.String(), "fx sign-in screen"); n != 1 {
		t.Fatalf("stderr=%q, want exactly one sign-in warning, got %d", stderr.String(), n)
	}
	if strings.Contains(stderr.String(), "has no AI_GATEWAY_API_KEY") {
		t.Fatalf("stderr=%q, want no pre-launch warning under a present key", stderr.String())
	}
	if n := fxReadCount785(t, bin); n != 1 {
		t.Fatalf("screen reads=%d, want exactly one read of t7", n)
	}
	if !spawnJSONHasField(t, out.String(), `"status": "ready"`) {
		t.Fatalf("unexpected spawn result: %s", out.String())
	}
}

func TestSoh785SilentForFxComposerScreen(t *testing.T) {
	// [E2] the fresh screen is a composer (the same fx 0.0.20 capture
	// without the menu block): no warning of any kind.
	cwd, bin, _, env, ctx := hcSpawnFixture(t, "fx", "fx")
	stubbed := 0
	stubPiKeyProbe(t, true, &stubbed)
	rules := append(hcFixtureRules(),
		fakecli.Rule{Argv: []string{"get", "t7", "--json"}, Stdout: fxReadyRecord},
		fxReadRule785(t, fxComposerScreen785),
	)
	if _, err := fakecli.Install(t, bin, "hc", rules); err != nil {
		t.Fatal(err)
	}
	conn := newFakeSpawnRPCConn(rpcHelloSuccess + "\n" + rpcRunSuccess + "\n")
	out, stderr, calls := spawnHcWithConn(t, bin, []string{"fx", "--mcp", "none", "--model", "vercel/gpt-5", "--approvals", "auto"}, ctx, env, cwd, conn)
	assertHcOnlyReads(t, bin, calls)
	if strings.Contains(stderr.String(), "fx sign-in screen") || strings.Contains(stderr.String(), "has no AI_GATEWAY_API_KEY") {
		t.Fatalf("stderr=%q, want silence under a composer screen", stderr.String())
	}
	if !spawnJSONHasField(t, out.String(), `"status": "ready"`) {
		t.Fatalf("unexpected spawn result: %s", out.String())
	}
}
