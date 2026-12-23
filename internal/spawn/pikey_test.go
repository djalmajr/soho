package spawn

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/testutil/fakecli"
)

const soh662Secret = "sk-soh662-do-not-print"

// stubPiKeyProbe replaces the Core-environment probe for one test and
// counts its calls through *calls.
func stubPiKeyProbe(t *testing.T, present bool, calls *int) {
	t.Helper()
	old := piKeyProbeCore
	piKeyProbeCore = func(platform.Env, string) bool {
		*calls++
		return present
	}
	t.Cleanup(func() { piKeyProbeCore = old })
}

// pinPiKeyWindowsHome points USERPROFILE at the fixture home too: on
// Windows platform.HomeDir reads USERPROFILE, not the fixture's HOME, so
// models.json would be read from the real user home, the key declaration
// would never be found and the core probe would never run (SOH-760; the
// legacy fixture in spawn_cases_test.go already sets both).
func pinPiKeyWindowsHome(env platform.Env, cwd string) {
	env["USERPROFILE"] = filepath.Dir(cwd)
}

// writePiKeyModels writes a models.json under the fixture HOME (root is the
// parent of the fixture cwd).
func writePiKeyModels(t *testing.T, cwd, body string) {
	t.Helper()
	dir := filepath.Join(filepath.Dir(cwd), ".pi", "agent")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "models.json"), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func piKeyModelsBody(apiKey string) string {
	b, _ := json.Marshal(map[string]any{
		"providers": map[string]any{
			"opencode-go": map[string]any{"apiKey": apiKey},
		},
	})
	return string(b)
}

// piKeySpawnRules is the ready-path rule set of TestHcPiKeyStartup with a
// clean screen: the pi 1.8 shape that used to say ready with no key.
func piKeySpawnRules() []fakecli.Rule {
	payload, _ := json.Marshal(map[string]any{"text": "ready\nmodel • unavailable\n", "complete": true})
	return append(hcFixtureRules(),
		fakecli.Rule{Argv: []string{"get", "t7", "--json"}, Stdout: hcReadyWorker},
		fakecli.Rule{Argv: []string{"read", "t7", "--lines", "0", "--json"}, Stdout: string(payload)},
		fakecli.Rule{Argv: []string{"kill", "t7", "--json"}, Stdout: `{"address":"t7","state":"finished"}`},
		fakecli.Rule{Argv: []string{"rm", "t7", "--json"}, Stdout: `{"address":"t7"}`},
	)
}

func TestSoh662RefusesPiKeyAbsentFromWorkerEnv(t *testing.T) {
	for _, apiKey := range []string{"$OPENCODE_API_KEY", "!printenv OPENCODE_API_KEY", "!  printenv   OPENCODE_API_KEY  "} {
		t.Run(apiKey, func(t *testing.T) {
			cwd, bin, _, env, ctx := hcSpawnFixture(t, "worker", "pi")
			pinPiKeyWindowsHome(env, cwd)
			writePiKeyModels(t, cwd, piKeyModelsBody(apiKey))
			// The caller's own environment carries the key: under
			// transport=hc that proves nothing about the worker, and
			// the value must never be printed.
			env["OPENCODE_API_KEY"] = soh662Secret
			calls := 0
			stubPiKeyProbe(t, false, &calls)
			if _, err := fakecli.Install(t, bin, "hc", piKeySpawnRules()); err != nil {
				t.Fatal(err)
			}
			conn := newFakeSpawnRPCConn()
			exit, out, stderr, _ := spawnHcExitWithConn(t, bin, []string{"worker", "--model", "opencode-go/subq-savant-1.4-free"}, ctx, env, cwd, conn)
			if exit == nil || exit.Code != 7 {
				t.Fatalf("exit=%+v out=%q stderr=%q", exit, out, stderr)
			}
			for _, want := range []string{"opencode-go", "OPENCODE_API_KEY", "release --close", "visible to the Herdr Core", "login_shell=on", "login shell's profile"} {
				if !strings.Contains(stderr.String(), want) {
					t.Errorf("refusal missing %q: %s", want, stderr)
				}
			}
			if strings.Contains(stderr.String(), "--env-from") {
				t.Errorf("refusal must not remedy with --env-from (never forward API keys): %s", stderr)
			}
			if strings.Contains(out.String()+stderr.String(), soh662Secret) {
				t.Errorf("key value leaked: out=%q stderr=%q", out, stderr)
			}
			if calls != 1 {
				t.Errorf("core probe calls=%d, want 1", calls)
			}
			if runs := parseAllTerminalRunReqs(t, conn.getWritten()); len(runs) != 0 {
				t.Errorf("terminal.run requests=%d, want 0 (refused before start)", len(runs))
			}
		})
	}
}

// TestSoh662ReopenPreflightRefusesPiKeyAbsent is the SOH-662 F1 probe:
// PreflightFreshSpawnReopen runs before reopen release --close, so it must
// refuse (exit 7) a pi worker whose declared key variable is absent from
// the worker's effective environment while the old worker is still open.
func TestSoh662ReopenPreflightRefusesPiKeyAbsent(t *testing.T) {
	cwd, bin, _, env, ctx := hcSpawnFixture(t, "worker", "pi")
	pinPiKeyWindowsHome(env, cwd)
	writePiKeyModels(t, cwd, piKeyModelsBody("$OPENCODE_API_KEY"))
	env["OPENCODE_API_KEY"] = soh662Secret
	calls := 0
	stubPiKeyProbe(t, false, &calls)
	if _, err := fakecli.Install(t, bin, "hc", piKeySpawnRules()); err != nil {
		t.Fatal(err)
	}
	var stderr bytes.Buffer
	oldStdout, oldStderr := platform.Stdout, platform.Stderr
	platform.Stdout, platform.Stderr = &stderr, &stderr
	t.Cleanup(func() { platform.Stdout, platform.Stderr = oldStdout, oldStderr })
	var recovered any
	func() {
		defer func() { recovered = recover() }()
		PreflightFreshSpawnReopen([]string{"worker", "--model", "opencode-go/subq-savant-1.4-free"}, ctx, env, cwd)
	}()
	platform.Stdout, platform.Stderr = oldStdout, oldStderr
	if recovered == nil {
		t.Fatalf("preflight did not refuse missing pi key (probe calls=%d); reopen would close old worker first", calls)
	}
	exit, ok := recovered.(*platform.ExitError)
	if !ok || exit.Code != 7 {
		t.Fatalf("preflight refusal=%#v, want exit 7", recovered)
	}
	for _, want := range []string{"OPENCODE_API_KEY", "release --close"} {
		if !strings.Contains(stderr.String(), want) {
			t.Errorf("preflight refusal missing %q: %s", want, stderr.String())
		}
	}
	if strings.Contains(stderr.String(), "--env-from") {
		t.Errorf("preflight refusal must not remedy with --env-from: %s", stderr.String())
	}
	if strings.Contains(stderr.String(), soh662Secret) {
		t.Errorf("key value leaked in refusal: %s", stderr.String())
	}
	if calls != 1 {
		t.Errorf("core probe calls=%d, want 1", calls)
	}
}

func TestSoh662PiKeyReadyWhenPresentOrUndeclared(t *testing.T) {
	for _, tc := range []struct {
		name    string
		body    string
		present bool
		argv    []string
		env     map[string]string
	}{
		{name: "probe present", body: piKeyModelsBody("$OPENCODE_API_KEY"), present: true, argv: []string{"worker", "--model", "opencode-go/subq-savant-1.4-free"}},
		{name: "env-from present", body: piKeyModelsBody("$OPENCODE_API_KEY"), present: false, argv: []string{"worker", "--fresh", "--model", "opencode-go/subq-savant-1.4-free", "--env-from", "OPENCODE_API_KEY"}, env: map[string]string{"OPENCODE_API_KEY": soh662Secret}},
		{name: "login shell", body: piKeyModelsBody("$OPENCODE_API_KEY"), present: false, argv: []string{"worker", "--model", "opencode-go/subq-savant-1.4-free"}, env: map[string]string{"SOHO_LOGIN_SHELL": "on", "SHELL": "/bin/sh"}},
		{name: "provider without apiKey", body: `{"providers":{"opencode-go":{}}}`, present: false, argv: []string{"worker", "--model", "opencode-go/subq-savant-1.4-free"}},
		{name: "unknown provider", body: piKeyModelsBody("$OPENCODE_API_KEY"), present: false, argv: []string{"worker", "--model", "other-provider/model-1"}},
		{name: "profile-loading command", body: piKeyModelsBody("!/usr/bin/env -u ZDOTDIR /bin/zsh -c 'printenv OPENCODE_API_KEY'"), present: false, argv: []string{"worker", "--model", "opencode-go/subq-savant-1.4-free"}},
		{name: "malformed models.json", body: `{not json`, present: false, argv: []string{"worker", "--model", "opencode-go/subq-savant-1.4-free"}},
		{name: "no models.json", present: false, argv: []string{"worker", "--model", "opencode-go/subq-savant-1.4-free"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.name == "login shell" && runtime.GOOS == "windows" {
				t.Skip("login_shell=on is not supported on Windows")
			}
			cwd, bin, _, env, ctx := hcSpawnFixture(t, "worker", "pi")
			pinPiKeyWindowsHome(env, cwd)
			if tc.body != "" {
				writePiKeyModels(t, cwd, tc.body)
			}
			for key, value := range tc.env {
				env[key] = value
			}
			calls := 0
			stubPiKeyProbe(t, tc.present, &calls)
			if _, err := fakecli.Install(t, bin, "hc", piKeySpawnRules()); err != nil {
				t.Fatal(err)
			}
			conn := newFakeSpawnRPCConn()
			exit, out, stderr, _ := spawnHcExitWithConn(t, bin, tc.argv, ctx, env, cwd, conn)
			if exit != nil || !spawnJSONHasField(t, out.String(), `"status": "ready"`) {
				t.Fatalf("exit=%+v out=%q stderr=%q", exit, out, stderr)
			}
			if strings.Contains(out.String()+stderr.String(), soh662Secret) {
				t.Errorf("key value leaked: out=%q stderr=%q", out, stderr)
			}
			// Only the declared-and-probed path may spend a probe: the
			// env-from snapshot, the login shell and every undeclared
			// shape decide without one.
			wantCalls := 0
			if tc.name == "probe present" {
				wantCalls = 1
			}
			if calls != wantCalls {
				t.Errorf("core probe calls=%d, want %d", calls, wantCalls)
			}
		})
	}
}

// piReleasedRowFixture is the legacy-transport fixture of the reviewer's
// F1 probe: one released pi row for build-2 (ws:p2), whose pane now
// carries liveName, with the declared key variable absent.
func piReleasedRowFixture(t *testing.T, liveName string) spawnFixture {
	t.Helper()
	f := newSpawnFixture(t, nil)
	rules := append([]fakecli.Rule{}, freshSpawnRules()...)
	live := fmt.Sprintf(`{"result":{"agents":[{"name":%q,"pane_id":"ws:p2","agent_status":"idle","agent":"pi","cwd":%q}]}}`, liveName, f.cwd)
	for i := range rules {
		if len(rules[i].Argv) >= 2 && rules[i].Argv[0] == "agent" && rules[i].Argv[1] == "list" && !rules[i].ArgvPrefix {
			rules[i].Stdout = live
		}
	}
	rules = append(rules, fakecli.Rule{Argv: []string{"pane", "get", "ws:p2"}, Stdout: `{"result":{"pane":{"pane_id":"ws:p2"}}}`})
	installHerdrRules(t, f, rules)
	configureSpawnFixture(t, &f)
	if err := os.WriteFile(filepath.Join(f.root, "roles", "worker.md"), []byte("---\nkind: pi\nmodel: opencode-go/subq-savant-1.4-free\napprovals: ask\n---\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := fakecli.Install(t, f.bin, "pi", nil); err != nil {
		t.Fatal(err)
	}
	f.env["HERDR_PANE_ID"] = "p1"
	f.env["HOME"] = f.root
	delete(f.env, "OPENCODE_API_KEY")
	f.roster(t)
	writePiKeyModels(t, f.cwd, piKeyModelsBody("$OPENCODE_API_KEY"))
	fields := readoptStoredFields(f.cwd)
	fields[2] = "pi"
	fields[8] = "opencode-go/subq-savant-1.4-free"
	writeStoredReleasedRow(t, &f, fields)
	return f
}

// TestSoh662StaleReleasedRowFallsThroughToFreshPiKeyCheck is the F1
// probe: a stale released row (pane renamed/gone) is dropped by
// tryReadoptReleasedWorker and spawn falls through to a FRESH pi spawn.
// With the declared key variable absent, that fresh spawn must refuse
// exit 7 before any worker opens (legacy transport: the refusal names
// the worker's own environment, never a Herdr Core).
func TestSoh662StaleReleasedRowFallsThroughToFreshPiKeyCheck(t *testing.T) {
	f := piReleasedRowFixture(t, "renamed-1")
	code, stdout, stderr, calls := runCmdSpawn(t, f, []string{"worker", "--reuse", "--name", "build-2", "--model", "opencode-go/subq-savant-1.4-free"})
	if code != 7 {
		t.Fatalf("want exit 7 refusing missing pi key on the fresh fall-through, got code=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
	gone := "spawn: released worker 'build-2' (ws:p2) is gone; ignoring its registry row"
	if !strings.Contains(stderr, gone) {
		t.Errorf("missing the gone warning %q: %s", gone, stderr)
	}
	for _, want := range []string{"opencode-go", "OPENCODE_API_KEY", "visible to the worker's environment (export it in the environment that runs this spawn)", "release --close"} {
		if !strings.Contains(stderr, want) {
			t.Errorf("refusal missing %q: %s", want, stderr)
		}
	}
	if strings.Contains(stderr, "Herdr Core") {
		t.Errorf("legacy refusal must not name the Herdr Core: %s", stderr)
	}
	if strings.Contains(stdout, `"ready"`) || strings.Contains(stdout, `"created_pane": true`) {
		t.Errorf("fresh fall-through reported ready/created: %s", stdout)
	}
	assertNoTerminalOpened(t, calls)
	if rows := rosterRowsOf(t, f); len(rows) != 0 {
		t.Errorf("roster rows=%v, want none (refused before any worker opens)", rows)
	}
}

// TestSoh662LiveReleasedPiRowReadoptsWithoutKeyCheck is the F1 control:
// a live adoptable released pi worker is re-adopted inside
// tryReadoptReleasedWorker and never reaches fresh spawn, so it keeps
// skipping the pi-key check even with the declared variable absent.
func TestSoh662LiveReleasedPiRowReadoptsWithoutKeyCheck(t *testing.T) {
	f := piReleasedRowFixture(t, "build-2")
	code, stdout, stderr, calls := runCmdSpawn(t, f, []string{"worker", "--reuse", "--name", "build-2", "--model", "opencode-go/subq-savant-1.4-free"})
	if code != 0 {
		t.Fatalf("exit=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
	if !spawnJSONHasField(t, stdout, `"readopted": true`) || strings.Contains(stdout, `"created_pane": true`) {
		t.Fatalf("live released pi worker was not re-adopted: %s", stdout)
	}
	assertNoTerminalOpened(t, calls)
}

// TestSoh662PiKeyRefusalNamesTransportEnvironment pins both remedy
// texts of F2: the native transport names the Herdr Core, the legacy
// transport names the worker's own environment.
func TestSoh662PiKeyRefusalNamesTransportEnvironment(t *testing.T) {
	decl := piKeyDeclaration{provider: "opencode-go", variable: "OPENCODE_API_KEY"}
	o := &spawnOptions{}
	legacy := piKeyMissingRefusal(o, platform.Env{"HOME": t.TempDir()}, decl)
	for _, want := range []string{"visible to the worker's environment (export it in the environment that runs this spawn)"} {
		if !strings.Contains(legacy, want) {
			t.Errorf("legacy refusal missing %q: %s", want, legacy)
		}
	}
	if strings.Contains(legacy, "Herdr Core") {
		t.Errorf("legacy refusal must not name the Herdr Core: %s", legacy)
	}
	if strings.Contains(legacy, "login_shell=on") {
		t.Errorf("legacy refusal must not prescribe the hc login-shell remedy: %s", legacy)
	}
	hc := piKeyMissingRefusal(o, platform.Env{"HOME": t.TempDir(), "SOHO_TRANSPORT": "hc"}, decl)
	for _, want := range []string{"visible to the Herdr Core (export it in the environment where the Core starts)", "login_shell=on"} {
		if !strings.Contains(hc, want) {
			t.Errorf("hc refusal missing %q: %s", want, hc)
		}
	}
	if strings.Contains(hc, "worker's environment (export it in the environment that runs this spawn)") {
		t.Errorf("hc refusal must not name the legacy spawning environment: %s", hc)
	}
}

func TestSoh662PiKeyDeclarationForms(t *testing.T) {
	root := t.TempDir()
	env := platform.Env{"HOME": root, "USERPROFILE": root}
	dir := filepath.Join(root, ".pi", "agent")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, body, model, variable string
		ok                          bool
	}{
		{name: "dollar", body: piKeyModelsBody("$OPENCODE_API_KEY"), model: "opencode-go/m", variable: "OPENCODE_API_KEY", ok: true},
		{name: "printenv", body: piKeyModelsBody("!printenv OPENCODE_API_KEY"), model: "opencode-go/m", variable: "OPENCODE_API_KEY", ok: true},
		{name: "literal key", body: piKeyModelsBody(soh662Secret), model: "opencode-go/m", ok: false},
		{name: "dollar with suffix", body: piKeyModelsBody("$OPENCODE_API_KEY-extra"), model: "opencode-go/m", ok: false},
		{name: "printenv extra arg", body: piKeyModelsBody("!printenv OPENCODE_API_KEY OTHER"), model: "opencode-go/m", ok: false},
		{name: "no provider in model", body: piKeyModelsBody("$OPENCODE_API_KEY"), model: "plainmodel", ok: false},
		{name: "empty model", body: piKeyModelsBody("$OPENCODE_API_KEY"), model: "", ok: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := os.WriteFile(filepath.Join(dir, "models.json"), []byte(tc.body), 0o600); err != nil {
				t.Fatal(err)
			}
			decl, ok := piProviderKeyVariable(env, tc.model)
			if ok != tc.ok {
				t.Fatalf("ok=%v want %v (decl=%+v)", ok, tc.ok, decl)
			}
			if tc.ok && (decl.provider != "opencode-go" || decl.variable != tc.variable) {
				t.Fatalf("decl=%+v, want opencode-go/%s", decl, tc.variable)
			}
			if strings.Contains(decl.provider+decl.variable, soh662Secret) {
				t.Fatal("declaration carries a value")
			}
		})
	}
}

// TestSoh662PiKeyDroppedByEnvDropRefuses is the SOH-662 third-review F1
// point fix: a declared key that this spawn removes with --env-drop is
// absent from the worker even when the Core has it, so the spawn refuses
// (exit 7) before starting, without probing the Core.
func TestSoh662PiKeyDroppedByEnvDropRefuses(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("spawn: --env-drop requires native Core on macOS or Linux")
	}
	cwd, bin, _, env, ctx := hcSpawnFixture(t, "worker", "pi")
	pinPiKeyWindowsHome(env, cwd)
	writePiKeyModels(t, cwd, piKeyModelsBody("$OPENCODE_API_KEY"))
	calls := 0
	stubPiKeyProbe(t, true, &calls)
	if _, err := fakecli.Install(t, bin, "hc", piKeySpawnRules()); err != nil {
		t.Fatal(err)
	}
	conn := newFakeSpawnRPCConn()
	exit, out, stderr, _ := spawnHcExitWithConn(t, bin, []string{"worker", "--model", "opencode-go/subq-savant-1.4-free", "--fresh", "--env-drop", "OPENCODE_API_KEY"}, ctx, env, cwd, conn)
	if exit == nil || exit.Code != 7 {
		t.Fatalf("exit=%+v out=%q stderr=%q", exit, out, stderr)
	}
	if !strings.Contains(stderr.String(), "OPENCODE_API_KEY") {
		t.Errorf("refusal does not name the variable: %s", stderr)
	}
	if calls != 0 {
		t.Errorf("core probe calls=%d, want 0 (the drop decides)", calls)
	}
	if runs := parseAllTerminalRunReqs(t, conn.getWritten()); len(runs) != 0 {
		t.Errorf("terminal.run requests=%d, want 0 (refused before start)", len(runs))
	}
}

// login_shell.pi decides whether the login shell can supply the key: with on
// the spawn neither probes nor warns; with off it probes, and the remedy names
// login_shell.pi, because login_shell would not reach pi.
func TestPiKeyFollowsLoginShellPi(t *testing.T) {
	skipLoginShellOnWindows(t)
	for _, tc := range []struct {
		general, pi string
		probes      int
	}{
		{general: "off", pi: "on", probes: 0},
		{general: "on", pi: "off", probes: 1},
	} {
		t.Run("general "+tc.general+", pi "+tc.pi, func(t *testing.T) {
			cwd, bin, _, env, ctx := hcSpawnFixture(t, "worker", "pi")
			pinPiKeyWindowsHome(env, cwd)
			writePiKeyModels(t, cwd, piKeyModelsBody("$OPENCODE_API_KEY"))
			env["SHELL"], env["SOHO_LOGIN_SHELL"], env["SOHO_LOGIN_SHELL_PI"] = "/bin/sh", tc.general, tc.pi
			calls := 0
			stubPiKeyProbe(t, false, &calls)
			if _, err := fakecli.Install(t, bin, "hc", piKeySpawnRules()); err != nil {
				t.Fatal(err)
			}
			exit, _, stderr, _ := spawnHcExitWithConn(t, bin, []string{"worker", "--model", "opencode-go/subq-savant-1.4-free"}, ctx, env, cwd, newFakeSpawnRPCConn())
			if calls != tc.probes {
				t.Errorf("core probe calls=%d, want %d", calls, tc.probes)
			}
			if refused := exit != nil && exit.Code == 7; refused != (tc.probes == 1) {
				t.Fatalf("exit=%+v stderr=%q", exit, stderr)
			}
			if tc.probes == 1 {
				if got := stderr.String(); !strings.Contains(got, "set login_shell.pi=on (soho config set login_shell.pi on, or --user)") || strings.Contains(got, "login_shell=on") {
					t.Errorf("the remedy does not name login_shell.pi: %s", got)
				}
			}
		})
	}
}

// The post-start check names the key that kept the login shell off for pi.
func TestPiKeyStartupRefusalNamesLoginShellPi(t *testing.T) {
	cwd, bin, _, env, ctx := hcSpawnFixture(t, "worker", "pi")
	env["SOHO_LOGIN_SHELL"], env["SOHO_LOGIN_SHELL_PI"] = "on", "off"
	screen, err := json.Marshal(map[string]any{"text": "No API key found for provider\n", "complete": true})
	if err != nil {
		t.Fatal(err)
	}
	rules := append(hcFixtureRules(),
		fakecli.Rule{Argv: []string{"get", "t7", "--json"}, Stdout: hcReadyWorker},
		fakecli.Rule{Argv: []string{"read", "t7", "--lines", "0", "--json"}, Stdout: string(screen)},
		fakecli.Rule{Argv: []string{"kill", "t7", "--json"}, Stdout: `{"address":"t7","state":"finished"}`},
		fakecli.Rule{Argv: []string{"rm", "t7", "--json"}, Stdout: `{"address":"t7"}`})
	if _, err := fakecli.Install(t, bin, "hc", rules); err != nil {
		t.Fatal(err)
	}
	exit, _, stderr, _ := spawnHcExitWithConn(t, bin, []string{"worker"}, ctx, env, cwd, newFakeSpawnRPCConn())
	if exit == nil || exit.Code != 7 {
		t.Fatalf("exit=%+v stderr=%q", exit, stderr)
	}
	for _, want := range []string{"login_shell.pi=off is in effect", "soho config set login_shell.pi on (or --user)"} {
		if !strings.Contains(stderr.String(), want) {
			t.Errorf("missing %q in %s", want, stderr)
		}
	}
	if strings.Contains(stderr.String(), "SOHO_LOGIN_SHELL=off") {
		t.Errorf("the refusal blames SOHO_LOGIN_SHELL: %s", stderr)
	}
}
