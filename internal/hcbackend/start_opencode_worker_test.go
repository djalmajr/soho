package hcbackend

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/launchprofile"
	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/testutil/fakecli"
	"github.com/djalmajr/soho/internal/transport"
	"github.com/djalmajr/soho/internal/workerexit"
)

func opencodeWorkerStart(t *testing.T, root string, args []string) transport.Start {
	t.Helper()
	profile, err := launchprofile.ResolveOpenCode("provider/model", "", "")
	if err != nil {
		t.Fatal(err)
	}
	return transport.Start{
		Name: "w7", Kind: "opencode", Timeout: "3000",
		LaunchProfile: "opencode-primary-v2",
		Args:          args,
		EnvOverrides:  profile.EnvOverrides,
		WorkerExit:    &transport.WorkerExitLaunch{Root: root, Adapter: workerexit.OpenCodeAdapter},
	}
}

func opencodeWorkerBackend(t *testing.T) (platform.Env, *fakeRPCConn) {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "oc bin")
	installFakeAgentExecutable(t, dir, "opencode")
	env, conn, _ := startEnv(t, []fakecli.Rule{
		{Argv: []string{"get", "t7", "--json"}, Stdout: `{"address":"t7","state":"live","reported":true,"labels":{"soho.launch_profile":"opencode-primary-v2"},"status":{"state":"idle","app":"opencode"}}`},
		{Argv: []string{"read", "t7", "--lines", "0", "--json"}, Stdout: openCodeInteractiveBarRead},
	})
	env["PATH"] = dir + string(filepath.ListSeparator) + env["PATH"]
	return env, conn
}

func TestStartOpenCodeOwnedAdapterReplacesStandalone(t *testing.T) {
	skipUnlessWorkerExitSupervisorBuilt(t)
	env, conn := opencodeWorkerBackend(t)
	b := newBackend(env, conn)
	rep := b.Start(context.Background(), opencodeWorkerStart(t, "/tmp/wx-0123456789abcdef", []string{"--standalone"}), transport.Call{})
	if rep.Err != nil || !rep.Valid || rep.Value != "t7" {
		t.Fatalf("rep: %+v", rep)
	}
	_, params := parseTerminalRunReq(t, conn.getWritten())
	argv, _ := params["argv"].([]any)
	tokens := make([]string, 0, len(argv))
	for _, token := range argv {
		tokens = append(tokens, fmt.Sprint(token))
	}
	joined := strings.Join(tokens, "\x00")
	if !strings.Contains(joined, workerexit.Mode+"\x00--root\x00/tmp/wx-0123456789abcdef\x00--adapter\x00opencode\x00--") {
		t.Fatalf("adapter wrapper argv %q", joined)
	}
	if strings.Contains(joined, "--standalone") {
		t.Fatalf("managed --standalone was passed to the owned runtime: %q", joined)
	}
}

func TestStartOpenCodeOwnedAdapterRefusesForeignArgs(t *testing.T) {
	for _, args := range [][]string{
		{"--standalone", "--server", "http://127.0.0.1:1234"},
		{"--standalone", "--hostname", "0.0.0.0"},
		{"--standalone", "--port", "1"},
		{"--standalone", "--auto", "--auto"},
	} {
		env, conn := opencodeWorkerBackend(t)
		b := newBackend(env, conn)
		rep := b.Start(context.Background(), opencodeWorkerStart(t, "/tmp/wx-0123456789abcdef", args), transport.Call{})
		if rep.Err == nil || rep.Err.Kind != transport.FailureCommand {
			t.Fatalf("args %v rep: %+v", args, rep)
		}
		if conn.getConnectCount() != 0 {
			t.Fatalf("foreign args reached terminal.run: %v", args)
		}
	}
}

// TestStartOpenCodeWorkerInjectsTabsOffCLIConfig proves the managed opencode
// worker launch carries the canonical tabs-off CLI configuration: the
// captured terminal.run env has exactly the canonical value for the key, and
// the profile's own overrides survive untouched next to it.
func TestStartOpenCodeWorkerInjectsTabsOffCLIConfig(t *testing.T) {
	skipUnlessWorkerExitSupervisorBuilt(t)
	env, conn := opencodeWorkerBackend(t)
	b := newBackend(env, conn)
	rep := b.Start(context.Background(), opencodeWorkerStart(t, "/tmp/wx-0123456789abcdef", []string{"--standalone"}), transport.Call{})
	if rep.Err != nil || !rep.Valid || rep.Value != "t7" {
		t.Fatalf("rep: %+v", rep)
	}
	_, params := parseTerminalRunReq(t, conn.getWritten())
	envParams, ok := params["env"].(map[string]any)
	if !ok {
		t.Fatalf("env: %v", params["env"])
	}
	// Independent literals, not the implementation's constants: the variable
	// name is the one opencode 2.x reads and the value the one that turns the
	// TUI tabs off, so a drift in either constant fails here.
	const wantName, wantValue = "OPENCODE_CLI_CONFIG_CONTENT", `{"tabs":{"mode":"off"}}`
	got, isString := envParams[wantName].(string)
	if !isString || got != wantValue {
		t.Fatalf("terminal.run env %s = %v, want %q", wantName, envParams[wantName], wantValue)
	}
	if envParams["OPENCODE_DISABLE_AUTOUPDATE"] != "1" {
		t.Fatalf("terminal.run env lost the profile autoupdate override: %v", envParams)
	}
	if _, present := envParams["OPENCODE_CONFIG_CONTENT"]; !present {
		t.Fatalf("terminal.run env lost the profile config override: %v", envParams)
	}
}
