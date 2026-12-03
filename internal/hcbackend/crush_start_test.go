package hcbackend

// Issue 565: the hc backend admits an interactive crush worker only under
// the crush native profile, launches exactly the profile's argv and env, and
// qualifies readiness on the crushing identity proof: the crush profile
// label, the record's own reported flag, and an app word of crush. A foreign
// reporter app is a protocol failure on the same record, never a pass.

import (
	"context"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/djalmajr/soho/internal/launchprofile"
	"github.com/djalmajr/soho/internal/testutil/fakecli"
	"github.com/djalmajr/soho/internal/transport"
)

const crushReadyIdle = `{"address":"t7","state":"live","reported":true,"labels":{"soho.session":"sX","soho.launch_profile":"crush-native-v1"},"status":{"state":"idle","app":"crush"}}`

func crushStart(name string, args []string, overrides map[string]string, profile string) transport.Start {
	return transport.Start{Name: name, Kind: "crush", Timeout: "3000", LaunchProfile: profile, Args: args, EnvOverrides: overrides}
}

func TestStartCrushNativeLaunch(t *testing.T) {
	// The profile pins are validated with filepath.IsAbs, so the fixture
	// paths must be absolute on the platform running the test: the old
	// /abs/... literals are absolute only on POSIX and made the profile
	// refuse the launch on Windows. Each pin gets its own independent
	// platform-native path; the expected argv and env below are these
	// fixture inputs verbatim, never derived from what the launch returned.
	dir := t.TempDir()
	ws := filepath.Join(dir, "ws")
	config := filepath.Join(dir, "config")
	data := filepath.Join(dir, "data")
	env, conn, calls := startEnv(t, []fakecli.Rule{
		{Argv: []string{"get", "t7", "--json"}, Stdout: crushReadyIdle},
	})
	b := newBackend(env, conn)
	rep := b.Start(context.Background(), crushStart("w7",
		[]string{"-y", "--data-dir", ws},
		map[string]string{"CRUSH_GLOBAL_CONFIG": config, "CRUSH_GLOBAL_DATA": data},
		launchprofile.CrushNativeProfile), transport.Call{})
	if rep.Err != nil || !rep.Valid || rep.Value != "t7" {
		t.Fatalf("Start: %+v", rep)
	}
	wantArgv(t, calls(), [][]string{{"get", "t1", "--json"}, {"get", "t7", "--json"}})
	_, params := parseTerminalRunReq(t, conn.getWritten())
	if !reflect.DeepEqual(params["argv"], []any{"crush", "-y", "--data-dir", ws}) {
		t.Fatalf("argv: %v", params["argv"])
	}
	wantEnv := map[string]any{"SOHO_TRANSPORT": "hc", "CRUSH_GLOBAL_CONFIG": config, "CRUSH_GLOBAL_DATA": data}
	if !reflect.DeepEqual(params["env"], wantEnv) {
		t.Fatalf("env: %v want %v", params["env"], wantEnv)
	}
	wantLabels := map[string]any{"soho.session": "sX", "soho.launch_profile": "crush-native-v1"}
	if !reflect.DeepEqual(params["labels"], wantLabels) {
		t.Fatalf("labels: %v want %v", params["labels"], wantLabels)
	}
}

func TestStartCrushAskKeepsBareArgv(t *testing.T) {
	// ask carries no flag: the verified interactive default posture is the
	// bare profile launch with no isolation pins.
	env, conn, _ := startEnv(t, []fakecli.Rule{
		{Argv: []string{"get", "t7", "--json"}, Stdout: crushReadyIdle},
	})
	b := newBackend(env, conn)
	rep := b.Start(context.Background(), crushStart("w7", nil, nil, launchprofile.CrushNativeProfile), transport.Call{})
	if rep.Err != nil || !rep.Valid {
		t.Fatalf("Start: %+v", rep)
	}
	_, params := parseTerminalRunReq(t, conn.getWritten())
	if !reflect.DeepEqual(params["argv"], []any{"crush"}) {
		t.Fatalf("argv: %v", params["argv"])
	}
	if !reflect.DeepEqual(params["env"], map[string]any{"SOHO_TRANSPORT": "hc"}) {
		t.Fatalf("env: %v", params["env"])
	}
}

func TestStartCrushRefusalsBeforeRun(t *testing.T) {
	// An empty-profile crush start refuses with the profile-carrying
	// message, and an argv the profile would never generate refuses as an
	// invalid profile. Neither may reach terminal.run.
	env, conn, calls := startEnv(t, nil)
	b := newBackend(env, conn)
	rep := b.Start(context.Background(), crushStart("w7", []string{"-y"}, nil, ""), transport.Call{})
	if rep.Err == nil || rep.Err.Kind != transport.FailureUnsupported || rep.Err.Message != "crush requires launch profile crush-native-v1 under transport=hc" {
		t.Fatalf("empty profile: %+v", rep.Err)
	}
	rep = b.Start(context.Background(), crushStart("w7", []string{"-m", "openai/gpt-5"}, nil, launchprofile.CrushNativeProfile), transport.Call{})
	if rep.Err == nil || rep.Err.Kind != transport.FailureCommand || rep.Err.Message != "native launch profile is invalid" {
		t.Fatalf("one-shot model flag: %+v", rep.Err)
	}
	// A lone CRUSH_GLOBAL_DATA (half an isolation pin) is invalid too.
	root := t.TempDir()
	rep = b.Start(context.Background(), crushStart("w7", []string{"--data-dir", filepath.Join(root, "ws")}, map[string]string{"CRUSH_GLOBAL_DATA": filepath.Join(root, "data")}, launchprofile.CrushNativeProfile), transport.Call{})
	if rep.Err == nil || rep.Err.Kind != transport.FailureCommand {
		t.Fatalf("half pin: %+v", rep.Err)
	}
	// Every refusal happens before the session read and before the run.
	wantArgv(t, calls(), [][]string{})
	if got := string(conn.getWritten()); got != "" {
		t.Fatalf("refusals still wrote a run request: %s", got)
	}
}

func TestStartCrushForeignAppIsProtocolMismatch(t *testing.T) {
	// The app word is the startup identity proof: a reporter that is not
	// crush fails the start on the deciding record, with the known address.
	env, conn, _ := startEnv(t, []fakecli.Rule{
		{Argv: []string{"get", "t7", "--json"}, Stdout: `{"address":"t7","state":"live","reported":true,"labels":{"soho.session":"sX","soho.launch_profile":"crush-native-v1"},"status":{"state":"idle","app":"someotheragent"}}`},
	})
	b := newBackend(env, conn)
	rep := b.Start(context.Background(), crushStart("w7", []string{"-y"}, nil, launchprofile.CrushNativeProfile), transport.Call{})
	if rep.Err == nil || rep.Err.Kind != transport.FailureProtocol || rep.Value != "t7" {
		t.Fatalf("foreign app: %+v", rep)
	}
	if rep.Err.Message != "native crush profile readiness metadata mismatch" {
		t.Fatalf("message: %q", rep.Err.Message)
	}
}
