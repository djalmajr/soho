package spawn

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/testutil/fakecli"
)

// SOH-785: --env-from admits the kinds whose environment key source soho
// can prove (pi, fx) and refuses every other kind by name. These tests pin
// the admission gate, the kind-named refusal, the FX_HOME ownership refusal
// and the unchanged pi path; the fx delivery itself is proven end to end by
// TestSoh785FxEnvFromEndToEndHc here and by TestSoh785FxEndToEndEnvFrom in
// internal/hcbackend, and TestSpawnHcFxNativeLaunch keeps the fx native
// launch contract green.

// TestSoh785FxEnvFromDeliversSnapshot [E1]: an fx spawn with --env-from is
// admitted by the gate and the admitted variable rides the spawn snapshot.
// For fx the snapshot travels as transport.Start.EnvFrom, its own channel
// beside the launch profile's EnvOverrides (the private FX_HOME an --mcp
// none launch arms), so the profile validation keeps seeing only the
// profile channel; the merged delivery is proven by
// TestSoh785FxEnvFromEndToEndHc and TestSoh785FxEndToEndEnvFrom.
func TestSoh785FxEnvFromDeliversSnapshot(t *testing.T) {
	cwd, bin, _, env, ctx := hcSpawnFixture(t, "fx", "fx")
	env["USERPROFILE"], env["XDG_CONFIG_HOME"] = env["HOME"], env["HOME"]
	env["SELECTED_CANARY"] = "FAKE admitted value"
	rules := append(hcFixtureRules(), fakecli.Rule{Argv: []string{"get", "t7", "--json"}, Stdout: fxReadyRecord})
	if _, err := fakecli.Install(t, bin, "hc", rules); err != nil {
		t.Fatal(err)
	}
	var snapshot map[string]string
	started := false
	code, message := configuredExit(func() {
		cmdSpawnWithHcStarter([]string{"fx", "--fresh", "--env-from", "SELECTED_CANARY"}, ctx, env, cwd, func(c *core.Config, o *spawnOptions, k string, e platform.Env, a []string) {
			started = true
			snapshot = o.envSnapshot
		})
	})
	if code != 0 || message != "" {
		t.Fatalf("fx spawn with --env-from refused: %d %s", code, message)
	}
	if !started {
		t.Fatal("the starter never ran")
	}
	if snapshot["SELECTED_CANARY"] != "FAKE admitted value" || len(snapshot) != 1 {
		t.Fatalf("snapshot = %v, want exactly the admitted canary", snapshot)
	}
}

// TestSoh785RefusesUnadmittedKinds [E2]: codex, claude, opencode, omp,
// crush and an unknown kind refuse --env-from with the fixed message
// naming the kind and the admitted kinds, exit 2, before any effect: no
// output, no transport connect or terminal.run, no backend or TUI call, no
// persisted state change, and the refused variable never appears in the
// message.
func TestSoh785RefusesUnadmittedKinds(t *testing.T) {
	for _, kind := range []string{"codex", "claude", "opencode", "omp", "crush", "bogus"} {
		t.Run(kind, func(t *testing.T) {
			cwd, bin, state, env, ctx := hcSpawnFixture(t, "worker", "pi")
			env["USERPROFILE"], env["XDG_CONFIG_HOME"] = env["HOME"], env["HOME"]
			env["SELECTED_CANARY"] = "FAKE private canary"
			args := []string{"worker", "--fresh", "--env-from", "SELECTED_CANARY", "--kind", kind}
			before := envFixtureState(t, state)
			conn := newFakeSpawnRPCConn()
			exit, out, stderr, calls := spawnHcExitWithConn(t, bin, args, ctx, env, cwd, conn)
			// The decision-2 message pinned literally: deriving it from the
			// production helper would make this test tautological.
			want := "spawn: --env-from is not supported for kind '" + kind + "' (supported: pi, fx)"
			if exit == nil || exit.Code != 2 || exit.Msg != want || exit.Friction {
				t.Fatalf("incorrect kind refusal: %+v (want code 2, msg %q, no friction)", exit, want)
			}
			if strings.Contains(exit.Msg, env["SELECTED_CANARY"]) {
				t.Fatal("refusal message carries the refused variable")
			}
			if out.Len() != 0 || stderr.Len() != 0 {
				t.Fatal("refusal performed output")
			}
			if len(calls) != 0 || conn.getConnectCount() != 0 || len(conn.getWritten()) != 0 {
				t.Fatal("refusal performed transport effects")
			}
			if !reflect.DeepEqual(before, envFixtureState(t, state)) {
				t.Fatal("refusal changed persisted state")
			}
			herdrCalls, err := fakecli.ReadCalls(filepath.Join(bin, "herdr.calls.jsonl"))
			if err != nil && !os.IsNotExist(err) {
				t.Fatal(err)
			}
			if len(herdrCalls) != 0 {
				t.Fatal("refusal invoked TUI backend")
			}
		})
	}
}

// TestSoh785RefusesFxHomeSnapshot: the fx launch profile sets FX_HOME
// itself (the private home an --mcp none launch arms), so a snapshot
// carrying FX_HOME refuses at spawn before any effect: exit 2, the fixed
// message naming the variable and never its value, no output, no transport
// effect and no persisted state change.
func TestSoh785RefusesFxHomeSnapshot(t *testing.T) {
	cwd, bin, state, env, ctx := hcSpawnFixture(t, "fx", "fx")
	env["USERPROFILE"], env["XDG_CONFIG_HOME"] = env["HOME"], env["HOME"]
	env["FX_HOME"] = "FAKE private fx home"
	before := envFixtureState(t, state)
	conn := newFakeSpawnRPCConn()
	exit, out, stderr, calls := spawnHcExitWithConn(t, bin, []string{"fx", "--fresh", "--env-from", "FX_HOME"}, ctx, env, cwd, conn)
	// The decision-5 message pinned literally: deriving it from the
	// production helper would make this test tautological.
	want := "spawn: --env-from cannot hand off FX_HOME to an fx worker"
	if exit == nil || exit.Code != 2 || exit.Msg != want || exit.Friction {
		t.Fatalf("incorrect FX_HOME refusal: %+v (want code 2, msg %q, no friction)", exit, want)
	}
	if strings.Contains(exit.Msg, env["FX_HOME"]) {
		t.Fatal("refusal message carries the refused value")
	}
	if out.Len() != 0 || stderr.Len() != 0 {
		t.Fatal("refusal performed output")
	}
	if len(calls) != 0 || conn.getConnectCount() != 0 || len(conn.getWritten()) != 0 {
		t.Fatal("refusal performed transport effects")
	}
	if !reflect.DeepEqual(before, envFixtureState(t, state)) {
		t.Fatal("refusal changed persisted state")
	}
	herdrCalls, err := fakecli.ReadCalls(filepath.Join(bin, "herdr.calls.jsonl"))
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	if len(herdrCalls) != 0 {
		t.Fatal("refusal invoked TUI backend")
	}
}

// TestSoh785FxEnvFromEndToEndHc: the review's probe shape — an fx spawn
// with --env-from and --mcp none through the real hc backend validation
// over a fake connection. The launch is not refused, and the child
// environment carries both the admitted snapshot variable and the private
// FX_HOME the --mcp none launch arms through the profile channel.
func TestSoh785FxEnvFromEndToEndHc(t *testing.T) {
	cwd, bin, _, env, ctx := hcSpawnFixture(t, "fx", "fx")
	env["USERPROFILE"], env["XDG_CONFIG_HOME"] = env["HOME"], env["HOME"]
	env["SELECTED_CANARY"] = "FAKE admitted value"
	rules := append(hcFixtureRules(), fakecli.Rule{Argv: []string{"get", "t7", "--json"}, Stdout: fxReadyRecord})
	if _, err := fakecli.Install(t, bin, "hc", rules); err != nil {
		t.Fatal(err)
	}
	conn := newFakeSpawnRPCConn()
	exit, out, stderr, _ := spawnHcExitWithConn(t, bin, []string{"fx", "--fresh", "--mcp", "none", "--env-from", "SELECTED_CANARY"}, ctx, env, cwd, conn)
	if exit != nil {
		t.Fatalf("fx --env-from end to end failed: code=%d msg=%s (out=%q stderr=%q)", exit.Code, exit.Msg, out.String(), stderr.String())
	}
	_, params := parseTerminalRunReq(t, conn.getWritten())
	envMap, _ := params["env"].(map[string]any)
	if envMap["SELECTED_CANARY"] != "FAKE admitted value" {
		t.Fatalf("snapshot variable absent from terminal.run env: %v", params["env"])
	}
	fxHome, _ := envMap["FX_HOME"].(string)
	if !filepath.IsAbs(fxHome) || !strings.Contains(fxHome, "fx-home") {
		t.Fatalf("the private FX_HOME of the --mcp none launch is absent or not private: %v", envMap["FX_HOME"])
	}
}

// TestSoh785PiEnvFromUnchanged [E3]: the pi path through the new gate is
// unchanged — the admitted snapshot rides the same terminal.run environment
// as before the allowlist existed.
func TestSoh785PiEnvFromUnchanged(t *testing.T) {
	cwd, bin, state, env, ctx := hcSpawnFixture(t, "worker", "pi")
	env["USERPROFILE"], env["XDG_CONFIG_HOME"] = env["HOME"], env["HOME"]
	env["SELECTED_CANARY"] = "FAKE admitted value"
	rules := append(hcFixtureRules(),
		fakecli.Rule{Argv: []string{"get", "t7", "--json"}, Stdout: hcReadyWorker},
		// SOH-779: the fresh hc pi proves readiness through the pi footer on
		// its own screen; the fixture answers the start read with it.
		fakecli.Rule{Argv: []string{"read", "t7", "--lines", "0", "--json"}, Stdout: soh779ScreenJSON(t, "ready\nmodel • unavailable\n")},
	)
	if _, err := fakecli.Install(t, bin, "hc", rules); err != nil {
		t.Fatal(err)
	}
	conn := newFakeSpawnRPCConn()
	spawnHcWithConn(t, bin, []string{"worker", "--fresh", "--env-from", "SELECTED_CANARY"}, ctx, env, cwd, conn)
	_, params := parseTerminalRunReq(t, conn.getWritten())
	want := map[string]any{"SOHO_TRANSPORT": "hc", "SELECTED_CANARY": "FAKE admitted value", "SOHO_REGISTRY_DIR": filepath.Join(state, "sX"), "SOHO_AGENT": "worker"}
	if !reflect.DeepEqual(params["env"], want) {
		t.Fatalf("RPC environment differs from explicit snapshot: %v", params["env"])
	}
}
