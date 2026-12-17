package hcbackend

import (
	"context"
	"reflect"
	"testing"

	"github.com/djalmajr/soho/internal/launchprofile"
	"github.com/djalmajr/soho/internal/transport"
)

// TestSoh785FxEndToEndEnvFrom: SOH-785 correction (F1). A native fx launch
// carrying the --env-from snapshot on Start.EnvFrom beside the private
// FX_HOME override an --mcp none launch arms through the profile channel
// (fxStart's EnvOverrides) is not refused: the profile validates against
// EnvOverrides alone, and the merged child environment carries both the
// snapshot variable and the profile's FX_HOME. Before the correction the
// snapshot replaced EnvOverrides and the fx validator refused the launch.
func TestSoh785FxEndToEndEnvFrom(t *testing.T) {
	home := t.TempDir()

	t.Run("snapshot and profile override both reach the child", func(t *testing.T) {
		env, conn, _, _ := fxEnv(t, fxReadyRecord("fx", launchprofile.FxNativeProfile, "idle"))
		start := fxStart(t, home)
		start.EnvFrom = map[string]string{"SELECTED_CANARY": "FAKE admitted value"}
		b := newBackend(env, conn)
		rep := b.Start(context.Background(), start, transport.Call{})
		if rep.Err != nil || !rep.Valid || rep.Value != "t7" {
			t.Fatalf("fx launch with EnvFrom refused or failed: %+v", rep)
		}
		_, params := parseTerminalRunReq(t, conn.getWritten())
		want := map[string]any{"SOHO_TRANSPORT": "hc", "FX_HOME": home, "SELECTED_CANARY": "FAKE admitted value"}
		if !reflect.DeepEqual(params["env"], want) {
			t.Fatalf("env: %#v, want the marker plus the profile FX_HOME plus the snapshot variable", params["env"])
		}
	})

	t.Run("profile wins on a shared name", func(t *testing.T) {
		env, conn, _, _ := fxEnv(t, fxReadyRecord("fx", launchprofile.FxNativeProfile, "idle"))
		start := fxStart(t, home)
		start.EnvFrom = map[string]string{"FX_HOME": "/not-the-profile-home"}
		b := newBackend(env, conn)
		rep := b.Start(context.Background(), start, transport.Call{})
		if rep.Err != nil || !rep.Valid || rep.Value != "t7" {
			t.Fatalf("fx launch with a shared name refused or failed: %+v", rep)
		}
		_, params := parseTerminalRunReq(t, conn.getWritten())
		envMap, _ := params["env"].(map[string]any)
		if envMap["FX_HOME"] != home {
			t.Fatalf("env FX_HOME = %v, want the profile's %q to win over the snapshot", envMap["FX_HOME"], home)
		}
		if _, carried := envMap["SELECTED_CANARY"]; carried {
			t.Fatal("a name the snapshot did not carry appeared in the child environment")
		}
	})

	t.Run("the profile channel proof stays intact", func(t *testing.T) {
		env, conn, _, _ := fxEnv(t, "")
		start := fxStart(t, home)
		start.EnvOverrides["HOME"] = "/Users/x"
		start.EnvFrom = map[string]string{"SELECTED_CANARY": "FAKE admitted value"}
		b := newBackend(env, conn)
		rep := b.Start(context.Background(), start, transport.Call{})
		if rep.Err == nil || rep.Err.Kind != transport.FailureCommand ||
			rep.Err.Message != "native launch profile is invalid" {
			t.Fatalf("rep: %+v, want the fixed profile refusal", rep)
		}
		if conn.getConnectCount() != 0 {
			t.Fatal("refused fx launch reached terminal.run")
		}
	})
}
