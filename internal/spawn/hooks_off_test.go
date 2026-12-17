package spawn

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/testutil/fakecli"
)

// baseProgram is filepath.Base without a .exe suffix (any case): on
// Windows the fixture binaries are env.EXE/pi.EXE, so the argv[0] checks
// below compare program names portably (SOH-760).
func baseProgram(path string) string {
	base := filepath.Base(path)
	if strings.HasSuffix(strings.ToLower(base), ".exe") {
		return base[:len(base)-len(".exe")]
	}
	return base
}

// terminalRunArgv returns the first terminal.run argv of a spawn conn.
func terminalRunArgv(t *testing.T, conn *fakeSpawnRPCConn) []string {
	t.Helper()
	runs := parseAllTerminalRunReqs(t, conn.getWritten())
	if len(runs) != 1 {
		t.Fatalf("terminal.run requests=%d, want 1", len(runs))
	}
	params, ok := runs[0]["params"].(map[string]any)
	if !ok {
		t.Fatalf("params missing in %v", runs[0])
	}
	raw, ok := params["argv"].([]any)
	if !ok {
		t.Fatalf("argv missing in params %v", params)
	}
	argv := make([]string, 0, len(raw))
	for _, item := range raw {
		s, ok := item.(string)
		if !ok {
			t.Fatalf("argv element %v is not a string", item)
		}
		argv = append(argv, s)
	}
	return argv
}

func TestSoh633HooksOffWrapper(t *testing.T) {
	for _, tc := range []struct {
		name     string
		entries  map[string]core.ConfigEntry
		wantWrap bool
	}{
		{name: "worker key", entries: map[string]core.ConfigEntry{"worker_hooks_off": {Value: "checklist"}}, wantWrap: true},
		{name: "role key wins", entries: map[string]core.ConfigEntry{"worker_hooks_off": {Value: "feedback"}, "role_worker_hooks_off": {Value: "all"}}, wantWrap: true},
		{name: "absent", entries: map[string]core.ConfigEntry{}, wantWrap: false},
		{name: "invalid value", entries: map[string]core.ConfigEntry{"worker_hooks_off": {Value: "bogus"}}, wantWrap: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cwd, bin, _, env, ctx := hcSpawnFixture(t, "worker", "pi")
			ctx.Entries = tc.entries
			if _, err := fakecli.Install(t, bin, "env", nil); err != nil {
				t.Fatal(err)
			}
			// SOH-779: the screen carries the pi footer so the fresh hc pi
			// proves readiness at once.
			payload, _ := json.Marshal(map[string]any{"text": "ready\nmodel • unavailable\n", "complete": true})
			rules := append(hcFixtureRules(),
				fakecli.Rule{Argv: []string{"get", "t7", "--json"}, Stdout: hcReadyWorker},
				fakecli.Rule{Argv: []string{"read", "t7", "--lines", "0", "--json"}, Stdout: string(payload)},
			)
			if _, err := fakecli.Install(t, bin, "hc", rules); err != nil {
				t.Fatal(err)
			}
			conn := newFakeSpawnRPCConn()
			exit, out, stderr, _ := spawnHcExitWithConn(t, bin, []string{"worker"}, ctx, env, cwd, conn)
			if exit != nil || !spawnJSONHasField(t, out.String(), `"status": "ready"`) {
				t.Fatalf("exit=%+v out=%q stderr=%q", exit, out, stderr)
			}
			argv := terminalRunArgv(t, conn)
			joined := strings.Join(argv, " ")
			if tc.wantWrap {
				wantValue := tc.entries["worker_hooks_off"].Value
				if tc.name == "role key wins" {
					wantValue = "all"
				}
				want := "SOHO_HOOKS_OFF=" + wantValue
				if len(argv) < 3 || baseProgram(argv[0]) != "env" || argv[1] != want || baseProgram(argv[2]) != "pi" {
					t.Fatalf("argv=%q, want env %s <pi> …", argv, want)
				}
			} else {
				if strings.Contains(joined, "SOHO_HOOKS_OFF") {
					t.Fatalf("argv=%q, want no SOHO_HOOKS_OFF", argv)
				}
				if baseProgram(argv[0]) != "pi" {
					t.Fatalf("argv[0]=%q, want the pi program", argv[0])
				}
			}
		})
	}
}

func TestSoh633ConfigHooksOffRefused(t *testing.T) {
	// The dotted spelling is what `config set` validates; the normalized
	// stored spelling meets the same value gate (core soh633_test.go).
	for _, key := range []string{"worker.hooks_off", "role.implementer.hooks_off"} {
		if !core.ConfigKeyOk(key) {
			t.Fatalf("%s is not a known configuration key", key)
		}
		for _, value := range []string{"checklist", "feedback", "all"} {
			if !core.ConfigValueOk(key, value, platform.Env{}, "") {
				t.Fatalf("%s=%q must be accepted", key, value)
			}
		}
		for _, value := range []string{"", "bogus", "CHECKLIST", "checklist,feedback", "none", "off"} {
			if core.ConfigValueOk(key, value, platform.Env{}, "") {
				t.Fatalf("%s=%q must be refused by config set", key, value)
			}
		}
	}
	if got := core.WorkerHooksOff(&core.Config{Entries: map[string]core.ConfigEntry{"worker_hooks_off": {Value: "bogus"}}}, "implementer", platform.Env{}); got != "" {
		t.Fatalf("invalid value resolved to %q, want empty", got)
	}
}

func TestSoh633HooksOffResolver(t *testing.T) {
	env := platform.Env{}
	ctx := &core.Config{Entries: map[string]core.ConfigEntry{
		"worker_hooks_off":           {Value: "feedback"},
		"role_reviewer_hooks_off":    {Value: "bogus"},
		"role_implementer_hooks_off": {Value: "all"},
	}}
	if got := core.WorkerHooksOff(ctx, "implementer", env); got != "all" {
		t.Fatalf("implementer=%q, want all (role wins)", got)
	}
	if got := core.WorkerHooksOff(ctx, "reviewer", env); got != "feedback" {
		t.Fatalf("reviewer=%q, want feedback (invalid role value falls back)", got)
	}
	if got := core.WorkerHooksOff(ctx, "scouter", env); got != "feedback" {
		t.Fatalf("scouter=%q, want feedback (worker key)", got)
	}
	// The SOHO_* env override uses the normalized stored key, so it
	// resolves above the file value like every other Cfg key.
	if got := core.WorkerHooksOff(ctx, "implementer", platform.Env{"SOHO_ROLE_IMPLEMENTER_HOOKS_OFF": "feedback"}); got != "feedback" {
		t.Fatalf("env override=%q, want feedback", got)
	}
	if got := core.WorkerHooksOff(ctx, "critical-implementer", platform.Env{"SOHO_ROLE_CRITICAL_IMPLEMENTER_HOOKS_OFF": "all"}); got != "all" {
		t.Fatalf("dashed-role env override=%q, want all", got)
	}
	if got := hooksOffAssignment("checklist"); got != "SOHO_HOOKS_OFF=checklist" {
		t.Fatalf("assignment=%q", got)
	}
	wrapped := hooksOffWrappedArgs("SOHO_HOOKS_OFF=checklist", "/usr/bin/pi", []string{"--model", "m"})
	if strings.Join(wrapped, " ") != "SOHO_HOOKS_OFF=checklist /usr/bin/pi --model m" {
		t.Fatalf("wrapped=%q", wrapped)
	}
}

// TestSoh749HooksOffPlainNoOldWarning is E5+E7 at the spawn seam: the
// plain native launch still wraps (now in the backend), and neither old
// warning ("cannot be applied to this … launch" / "is not applied on the
// legacy transport") prints when the wrap applies.
func TestSoh749HooksOffPlainNoOldWarning(t *testing.T) {
	cwd, bin, _, env, ctx := hcSpawnFixture(t, "worker", "pi")
	ctx.Entries = map[string]core.ConfigEntry{"worker_hooks_off": {Value: "all"}}
	if _, err := fakecli.Install(t, bin, "env", nil); err != nil {
		t.Fatal(err)
	}
	// SOH-779: the screen carries the pi footer so the fresh hc pi
	// proves readiness at once.
	payload, _ := json.Marshal(map[string]any{"text": "ready\nmodel • unavailable\n", "complete": true})
	rules := append(hcFixtureRules(),
		fakecli.Rule{Argv: []string{"get", "t7", "--json"}, Stdout: hcReadyWorker},
		fakecli.Rule{Argv: []string{"read", "t7", "--lines", "0", "--json"}, Stdout: string(payload)},
	)
	if _, err := fakecli.Install(t, bin, "hc", rules); err != nil {
		t.Fatal(err)
	}
	conn := newFakeSpawnRPCConn()
	exit, out, stderr, _ := spawnHcExitWithConn(t, bin, []string{"worker"}, ctx, env, cwd, conn)
	if exit != nil || !spawnJSONHasField(t, out.String(), `"status": "ready"`) {
		t.Fatalf("exit=%+v out=%q stderr=%q", exit, out, stderr)
	}
	if strings.Contains(stderr.String(), "cannot be applied") || strings.Contains(stderr.String(), "is not applied on the legacy transport") {
		t.Fatalf("old hooks_off warning printed: stderr=%q", stderr.String())
	}
	argv := terminalRunArgv(t, conn)
	if len(argv) < 3 || baseProgram(argv[0]) != "env" || argv[1] != "SOHO_HOOKS_OFF=all" || baseProgram(argv[2]) != "pi" {
		t.Fatalf("argv=%q, want env SOHO_HOOKS_OFF=all <pi> …", argv)
	}
}

func TestSoh633HooksOffEnvMissingWarnsPlain(t *testing.T) {
	cwd, bin, _, env, ctx := hcSpawnFixture(t, "worker", "pi")
	ctx.Entries = map[string]core.ConfigEntry{"worker_hooks_off": {Value: "checklist"}}
	// No fake `env` is installed and PATH is the fixture bin only, so the
	// wrapper cannot resolve its program: the spawn must warn naming the
	// unset variable and launch the plain pi command, never a mangled one.
	// SOH-779: the screen carries the pi footer so the fresh hc pi
	// proves readiness at once.
	payload, _ := json.Marshal(map[string]any{"text": "ready\nmodel • unavailable\n", "complete": true})
	rules := append(hcFixtureRules(),
		fakecli.Rule{Argv: []string{"get", "t7", "--json"}, Stdout: hcReadyWorker},
		fakecli.Rule{Argv: []string{"read", "t7", "--lines", "0", "--json"}, Stdout: string(payload)},
	)
	if _, err := fakecli.Install(t, bin, "hc", rules); err != nil {
		t.Fatal(err)
	}
	conn := newFakeSpawnRPCConn()
	exit, out, stderr, _ := spawnHcExitWithConn(t, bin, []string{"worker"}, ctx, env, cwd, conn)
	if exit != nil || !spawnJSONHasField(t, out.String(), `"status": "ready"`) {
		t.Fatalf("exit=%+v out=%q stderr=%q", exit, out, stderr)
	}
	if !strings.Contains(stderr.String(), "worker.hooks_off=checklist cannot be applied") || !strings.Contains(stderr.String(), "SOHO_HOOKS_OFF is not set") {
		t.Fatalf("warning missing: stderr=%q", stderr.String())
	}
	argv := terminalRunArgv(t, conn)
	if baseProgram(argv[0]) != "pi" || strings.Contains(strings.Join(argv, " "), "SOHO_HOOKS_OFF") {
		t.Fatalf("argv=%q, want the plain pi program", argv)
	}
}

// TestSoh749HooksOffConfiguredLegacyWarnsOnce is F2 at the spawn seam: a
// legacy configured spawn (launch profile set, legacy transport) carries
// worker.hooks_off on its transport.Start, so the legacy backend warning
// fires exactly once. The request builder assertion also covers the
// configured preflight, which builds its request the same way.
func TestSoh749HooksOffConfiguredLegacyWarnsOnce(t *testing.T) {
	if got := configuredSpawnRequest(spawnOptions{name: "worker", hooksOff: "checklist"}, "opencode", nil); got.HooksOff != "checklist" {
		t.Fatalf("configuredSpawnRequest HooksOff = %q, want %q", got.HooksOff, "checklist")
	}
	body := `{"id":"configured-start","result":{"type":"agent_configured_started","agent":{"name":"worker","agent":"opencode","pane_id":"p-target","terminal_id":"actual-terminal","agent_status":"idle","interactive_ready":true,"launch_profile":"opencode-primary-v2"}}}`
	f := configuredFixture(t, []fakecli.Rule{
		{Argv: []string{"status", "server", "--json"}, Stdout: spawnCapability},
		{Argv: []string{"agent", "start-configured"}, ArgvPrefix: true, Stdout: body},
	})
	f.ctx.Entries["worker_hooks_off"] = core.ConfigEntry{Value: "all"}
	code, out, stderr, _ := runCmdSpawn(t, f, configuredArgs("p-target"))
	if code != 0 || !spawnJSONHasField(t, out, `"status": "ready"`) {
		t.Fatalf("exit=%d out=%q stderr=%q", code, out, stderr)
	}
	if n := strings.Count(stderr, "spawn: worker.hooks_off=all is not applied on the legacy transport"); n != 1 {
		t.Fatalf("legacy configured warning lines = %d, want exactly 1: stderr=%q", n, stderr)
	}
}
