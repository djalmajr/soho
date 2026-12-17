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
// the admission gate, the kind-named refusal and the unchanged pi path;
// the delivery mechanism itself is already covered by TestSpawnEnvRPC and
// TestSpawnHcFxNativeLaunch.

// TestSoh785FxEnvFromDeliversSnapshot [E1]: an fx spawn with --env-from is
// admitted by the gate and the admitted variable rides the spawn snapshot —
// the map spawn.go copies into transport.Start.EnvOverrides for any kind
// (the kind-agnostic copy itself is proven end to end for pi by
// TestSpawnEnvSnapshotBeforeStarter). This test stops at the starter seam:
// the hc backend's fx launch-profile validator refuses any fx launch whose
// environment carries keys other than the private FX_HOME, so the end-to
// end delivery of a handed-off variable to fx is blocked outside this
// slice's owned files (see the report's blocked-by-scope item).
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

// TestSoh785RefusesUnadmittedKinds [E2]: codex, claude and an unknown kind
// refuse --env-from with the fixed message naming the kind and the admitted
// kinds, exit 2, before any effect: no output, no transport connect or
// terminal.run, no backend or TUI call, no persisted state change, and the
// refused variable never appears in the message.
func TestSoh785RefusesUnadmittedKinds(t *testing.T) {
	for _, kind := range []string{"codex", "claude", "bogus"} {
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

// TestSoh785PiEnvFromUnchanged [E3]: the pi path through the new gate is
// unchanged — the admitted snapshot rides the same terminal.run environment
// as before the allowlist existed.
func TestSoh785PiEnvFromUnchanged(t *testing.T) {
	cwd, bin, state, env, ctx := hcSpawnFixture(t, "worker", "pi")
	env["USERPROFILE"], env["XDG_CONFIG_HOME"] = env["HOME"], env["HOME"]
	env["SELECTED_CANARY"] = "FAKE admitted value"
	rules := append(hcFixtureRules(), fakecli.Rule{Argv: []string{"get", "t7", "--json"}, Stdout: hcReadyWorker})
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
