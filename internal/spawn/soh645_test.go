package spawn

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/djalmajr/soho/internal/kinds"
	"github.com/djalmajr/soho/internal/testutil/fakecli"
)

// soh645OpencodeCalls reads the calls the fake opencode recorded (none
// when it never ran).
func soh645OpencodeCalls(t *testing.T, bin string) []fakecli.Call {
	t.Helper()
	calls, err := fakecli.ReadCalls(filepath.Join(bin, "opencode.calls.jsonl"))
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		t.Fatal(err)
	}
	return calls
}

func soh645SawVersionProbe(calls []fakecli.Call) bool {
	for _, call := range calls {
		for _, arg := range call.Argv {
			if arg == "--version" {
				return true
			}
		}
	}
	return false
}

// soh645LegacyFixture is a legacy-transport spawn fixture whose worker
// role runs opencode; the fake opencode answers --version with rule and
// lists the requested model for the pre-spawn listing guard.
func soh645LegacyFixture(t *testing.T, versionRule fakecli.Rule) spawnFixture {
	t.Helper()
	f := newSpawnFixture(t, freshSpawnRules())
	configureSpawnFixture(t, &f)
	if err := os.WriteFile(filepath.Join(f.root, "roles", "worker.md"), []byte("---\nkind: opencode\napprovals: ask\n---\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	rules := []fakecli.Rule{versionRule, {Argv: []string{"models"}, Stdout: "provider/model\n"}}
	if _, err := fakecli.Install(t, f.bin, "opencode", rules); err != nil {
		t.Fatal(err)
	}
	f.env["HERDR_PANE_ID"] = "p1"
	f.roster(t)
	return f
}

func soh645LegacyArgs(withModel bool) []string {
	args := []string{"worker", "--pane", "w0test:p0a", "--name", "worker"}
	if withModel {
		args = append(args, "--model", "provider/model")
	}
	return args
}

// TestSoh645LegacyOpenCode2RefusesModelBeforePane is E1: a fake opencode
// reporting 2.x with an explicit model under the legacy TUI profile
// refuses exit 2 with the settled message and opens no pane.
func TestSoh645LegacyOpenCode2RefusesModelBeforePane(t *testing.T) {
	for _, tc := range []struct{ name, stdout, version string }{
		{name: "plain 2.5.1", stdout: "opencode 2.5.1\n", version: "2.5.1"},
		{name: "v-prefixed", stdout: "opencode v2.5.1\n", version: "2.5.1"},
		{name: "beta suffix", stdout: "opencode 2.0.0-beta\n", version: "2.0.0"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := soh645LegacyFixture(t, fakecli.Rule{Argv: []string{"--version"}, Stdout: tc.stdout})
			code, message, _, _, calls := runCmdSpawnWithExitMessage(t, f, soh645LegacyArgs(true))
			want := "opencode " + tc.version + " rejects --model on the legacy launch; set opencode_tui_profile=v2 (soho config set opencode_tui_profile v2) or drop the model"
			if code != 2 || message != want {
				t.Fatalf("code=%d message=%q, want exit 2 %q", code, message, want)
			}
			assertNoTerminalOpened(t, calls)
			oc := soh645OpencodeCalls(t, f.bin)
			if len(oc) != 1 || strings.Join(oc[0].Argv, " ") != "--version" {
				t.Fatalf("opencode calls=%v, want one --version probe", oc)
			}
		})
	}
}

// TestSoh645ReopenPreflightRefusesOpenCode2 is the reopen half of E1:
// PreflightFreshSpawnReopen runs before reopen closes the old worker,
// so it must refuse exit 2 there too, through the same freshSpawnArgs
// gate the real spawn reaches.
func TestSoh645ReopenPreflightRefusesOpenCode2(t *testing.T) {
	f := soh645LegacyFixture(t, fakecli.Rule{Argv: []string{"--version"}, Stdout: "opencode 2.5.1\n"})
	code, message := configuredExit(func() {
		PreflightFreshSpawnReopen([]string{"worker", "--model", "provider/model"}, f.ctx, f.env, f.cwd)
	})
	want := "opencode 2.5.1 rejects --model on the legacy launch; set opencode_tui_profile=v2 (soho config set opencode_tui_profile v2) or drop the model"
	if code != 2 || message != want {
		t.Fatalf("code=%d message=%q, want exit 2 %q", code, message, want)
	}
}

// TestSoh645LegacyOpenCodeLaunchesWithoutRefusal is the E2 legacy
// controls: 1.x launches, and a spawn without a model never probes.
func TestSoh645LegacyOpenCodeLaunchesWithoutRefusal(t *testing.T) {
	t.Run("version 1.x launches", func(t *testing.T) {
		f := soh645LegacyFixture(t, fakecli.Rule{Argv: []string{"--version"}, Stdout: "opencode 1.14.25\n"})
		code, stdout, stderr, calls := runCmdSpawn(t, f, soh645LegacyArgs(true))
		if code != 0 {
			t.Fatalf("code=%d stdout=%q stderr=%q", code, stdout, stderr)
		}
		if !spawnJSONHasField(t, stdout, `"status": "ready"`) {
			t.Fatalf("stdout=%q, want ready", stdout)
		}
		started := false
		for _, call := range calls {
			if len(call.Argv) >= 2 && call.Argv[0] == "agent" && call.Argv[1] == "start" {
				started = true
			}
		}
		if !started {
			t.Fatalf("no agent start in calls=%v", calls)
		}
		if !soh645SawVersionProbe(soh645OpencodeCalls(t, f.bin)) {
			t.Fatal("the 1.x legacy spawn never probed --version")
		}
	})
	t.Run("no model never probes", func(t *testing.T) {
		f := soh645LegacyFixture(t, fakecli.Rule{Argv: []string{"--version"}, Stdout: "opencode 2.5.1\n"})
		code, stdout, stderr, _ := runCmdSpawn(t, f, soh645LegacyArgs(false))
		if code != 0 {
			t.Fatalf("code=%d stdout=%q stderr=%q", code, stdout, stderr)
		}
		if calls := soh645OpencodeCalls(t, f.bin); soh645SawVersionProbe(calls) {
			t.Fatalf("opencode calls=%v, want no --version probe without a model", calls)
		}
	})
}

// TestSoh645LegacyOpenCodeProbeFailureWarnsAndLaunches is E3: a probe
// that fails or prints garbage warns once and launches as before.
func TestSoh645LegacyOpenCodeProbeFailureWarnsAndLaunches(t *testing.T) {
	for _, tc := range []struct {
		name string
		rule fakecli.Rule
	}{
		{name: "nonzero exit", rule: fakecli.Rule{Argv: []string{"--version"}, Code: 3, Stderr: "boom"}},
		{name: "garbage output", rule: fakecli.Rule{Argv: []string{"--version"}, Stdout: "no version here\n"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := soh645LegacyFixture(t, tc.rule)
			code, stdout, stderr, _ := runCmdSpawn(t, f, soh645LegacyArgs(true))
			if code != 0 {
				t.Fatalf("code=%d stdout=%q stderr=%q", code, stdout, stderr)
			}
			if !spawnJSONHasField(t, stdout, `"status": "ready"`) {
				t.Fatalf("stdout=%q, want ready", stdout)
			}
			if n := strings.Count(stderr, "could not read the opencode version"); n != 1 {
				t.Fatalf("warning count=%d stderr=%q, want exactly one", n, stderr)
			}
		})
	}
}

// TestSoh645OpenCodeV2ProfileNeverProbes is the E2 v2 control: the v2
// TUI profile launches through the configured path without probing.
func TestSoh645OpenCodeV2ProfileNeverProbes(t *testing.T) {
	body := `{"id":"configured-start","result":{"type":"agent_configured_started","agent":{"name":"worker","agent":"opencode","pane_id":"p-target","terminal_id":"actual-terminal","agent_status":"idle","interactive_ready":true,"launch_profile":"opencode-primary-v2"}}}`
	f := configuredFixture(t, []fakecli.Rule{
		{Argv: []string{"status", "server", "--json"}, Stdout: spawnCapability},
		{Argv: []string{"agent", "start-configured"}, ArgvPrefix: true, Stdout: body},
	})
	for _, name := range []string{"opencode", "opencode.exe"} {
		_ = os.Remove(filepath.Join(f.bin, name))
	}
	if _, err := fakecli.Install(t, f.bin, "opencode", []fakecli.Rule{{Argv: []string{"--version"}, Stdout: "opencode 2.5.1\n"}}); err != nil {
		t.Fatal(err)
	}
	code, stdout, stderr, _ := runCmdSpawn(t, f, configuredArgs("p-target"))
	if code != 0 {
		t.Fatalf("code=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
	if !spawnJSONHasField(t, stdout, `"status": "ready"`) {
		t.Fatalf("stdout=%q, want ready", stdout)
	}
	if calls := soh645OpencodeCalls(t, f.bin); soh645SawVersionProbe(calls) {
		t.Fatalf("opencode calls=%v, want no --version probe under the v2 profile", calls)
	}
}

// TestSoh645HcOpenCodeNeverProbes is the E2 hc control: the native
// transport launches without probing, even though the fake would
// report 2.5.1.
func TestSoh645HcOpenCodeNeverProbes(t *testing.T) {
	cwd, bin, _, env, ctx := hcSpawnFixture(t, "writer", "opencode")
	rules := append(hcFixtureRules(),
		fakecli.Rule{Argv: []string{"get", "t7", "--json"}, Stdout: opencodePrimaryRecord("t7")},
		opencodeInputReadyRead(),
	)
	if _, err := fakecli.Install(t, bin, "hc", rules); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"opencode", "opencode.exe"} {
		_ = os.Remove(filepath.Join(bin, name))
	}
	if _, err := fakecli.Install(t, bin, "opencode", []fakecli.Rule{
		{Argv: []string{"--version"}, Stdout: "opencode 2.5.1\n"},
		{Argv: []string{"models"}, ArgvPrefix: true, Stdout: "testprovider/test-model\n"},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := fakecli.Install(t, bin, "sqlite3", []fakecli.Rule{{Argv: []string{"-readonly"}, ArgvPrefix: true, Stdout: `{"id":"test-model","providerID":"testprovider"}` + "\n"}}); err != nil {
		t.Fatal(err)
	}
	exit, out, stderr, _ := spawnHcExitWithConn(t, bin, []string{"writer", "--model", "testprovider/test-model", "--approvals", "full"}, ctx, env, cwd, seededPrimaryConn(t, rpcHelloSuccess+"\n"+rpcRunSuccess+"\n"))
	if exit != nil {
		t.Fatalf("exit=%+v out=%q stderr=%q", exit, out, stderr)
	}
	if !spawnJSONHasField(t, out.String(), `"status": "ready"`) {
		t.Fatalf("out=%q, want ready", out.String())
	}
	if calls := soh645OpencodeCalls(t, bin); soh645SawVersionProbe(calls) {
		t.Fatalf("opencode calls=%v, want no --version probe on transport=hc", calls)
	}
}

// TestSoh645OpenCodeVersionProbeBoundAndParse pins the shared probe's
// bound and lifetime (a delayed fake is cut at the timeout and reports
// unreadable) and the major-version parse over the boundary shapes.
func TestSoh645OpenCodeVersionProbeBoundAndParse(t *testing.T) {
	if kinds.OpenCodeVersionProbeTimeoutMs != 10000 {
		t.Fatalf("production probe timeout=%dms, want the doctor 10000ms bound", kinds.OpenCodeVersionProbeTimeoutMs)
	}
	for _, tc := range []struct {
		version string
		major   int
		ok      bool
	}{
		{version: "2.5.1", major: 2, ok: true},
		{version: "2.0.0", major: 2, ok: true},
		{version: "1.14.25", major: 1, ok: true},
		{version: "10.2.3", major: 10, ok: true},
		{version: "0.9.9", major: 0, ok: true},
		{version: "", ok: false},
		{version: "garbage", ok: false},
		{version: "v2.5.1", ok: false},
		{version: "-1.2.3", ok: false},
	} {
		major, ok := kinds.OpenCodeMajorVersion(tc.version)
		if ok != tc.ok || (ok && major != tc.major) {
			t.Errorf("OpenCodeMajorVersion(%q)=%d,%v want %d,%v", tc.version, major, ok, tc.major, tc.ok)
		}
	}
	_, env, bin := modelEnvFixture(t, false, "", 0)
	if _, err := fakecli.Install(t, bin, "opencode", []fakecli.Rule{{Argv: []string{"--version"}, Delay: 5000, Stdout: "opencode 2.5.1\n"}}); err != nil {
		t.Fatal(err)
	}
	started := time.Now()
	version, ok := kinds.ProbeOpenCodeVersion(env, 300)
	if ok || version != "" {
		t.Fatalf("delayed probe=%q,%v, want unreadable", version, ok)
	}
	if elapsed := time.Since(started); elapsed > 4*time.Second {
		t.Fatalf("delayed probe took %s, want it cut near the 300ms timeout", elapsed)
	}
}
