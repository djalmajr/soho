package spawn

// SOH-793: on the native transport (transport=hc) a codex spawn or reopen
// whose effective native args carry a codex profile flag is refused with
// exit 2 before any terminal opens, any roster row or state write. The
// legacy transport keeps passing -p through. The fixtures never touch a real
// state dir, Herdr/Core or repository outside t.TempDir(): every run uses
// hcSpawnFixture or newSpawnFixture with fake agent, hc and herdr binaries.

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/testutil/fakecli"
)

// soh793Refusal is the exact one-line refusal text of the card's decision 2,
// spelled out here so the gate proves the text and not only the constant.
const soh793Refusal = "spawn: codex -p/--profile is not supported on transport=hc: the worker's own app-server cannot load a profile; pass the provider as -c model_provider=... and -c model_providers.<id>={...}, or use --config-dir with a CODEX_HOME whose config.toml defines it"

func TestSoh793RefusesProfileFlagFormsOnHc(t *testing.T) {
	for _, tc := range []struct {
		name       string
		configured string
		entryKey   string
		tail       []string
	}{
		{name: "tail -p name", tail: []string{"-p", "prof"}},
		{name: "tail --profile name", tail: []string{"--profile", "prof"}},
		{name: "tail --profile=name", tail: []string{"--profile=prof"}},
		{name: "tail attached -pname", tail: []string{"-pprof"}},
		{name: "tail bare -p", tail: []string{"-p"}},
		{name: "configured args.codex", entryKey: "args_codex", configured: "-p prof"},
		{name: "configured role args", entryKey: "role_worker_args", configured: "--profile prof"},
	} {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			cwd, bin, state, env, ctx := hcSpawnFixture(t, "worker", "codex")
			if tc.entryKey != "" {
				ctx.Entries[tc.entryKey] = core.ConfigEntry{Value: tc.configured, Source: "project"}
			}
			if _, err := fakecli.Install(t, bin, "hc", hcFixtureRules()); err != nil {
				t.Fatal(err)
			}
			conn := newFakeSpawnRPCConn(rpcHelloSuccess + "\n" + rpcRunSuccess + "\n")
			argv := []string{"worker"}
			if len(tc.tail) > 0 {
				argv = append([]string{"worker", "--"}, tc.tail...)
			}
			exit, _, stderr, calls := spawnHcExitWithConn(t, bin, argv, ctx, env, cwd, conn)
			if exit == nil || exit.Code != 2 {
				t.Fatalf("exit=%+v stderr=%s, want exit 2", exit, stderr.String())
			}
			if exit.Msg != soh793Refusal {
				t.Fatalf("message=%q, want %q", exit.Msg, soh793Refusal)
			}
			// Refused before any effect: no terminal.run, no herdr call,
			// no roster row.
			for _, c := range calls {
				if len(c.Argv) > 0 && c.Argv[0] == "run" {
					t.Fatalf("hc run call before the refusal: %v", c.Argv)
				}
			}
			if herdr, err := fakecli.ReadCalls(filepath.Join(bin, "herdr.calls.jsonl")); err == nil && len(herdr) != 0 {
				t.Fatalf("herdr was called: %v", herdr)
			} else if err != nil && !os.IsNotExist(err) {
				t.Fatal(err)
			}
			if _, err := os.Stat(filepath.Join(state, "sX", "agents.tsv")); err == nil {
				t.Fatalf("roster row written before the refusal: %s", state)
			} else if !os.IsNotExist(err) {
				t.Fatal(err)
			}
		})
	}
}

func TestSoh793ReopenPreflightRefusesProfileFlagOnHc(t *testing.T) {
	// Risk marker [shared]: reopen goes through the same cmdSpawnPrepared,
	// so the admission-only reopen preflight refuses the profile flag before
	// it retires the worker. PreflightFreshSpawnReopen is the reopen entry.
	cwd, bin, state, env, ctx := hcSpawnFixture(t, "worker", "codex")
	if _, err := fakecli.Install(t, bin, "hc", hcFixtureRules()); err != nil {
		t.Fatal(err)
	}
	oldOut, oldErr := platform.Stdout, platform.Stderr
	out, stderr := &bytes.Buffer{}, &bytes.Buffer{}
	platform.Stdout, platform.Stderr = out, stderr
	t.Cleanup(func() { platform.Stdout, platform.Stderr = oldOut, oldErr })
	var exit *platform.ExitError
	func() {
		defer func() {
			if value := recover(); value != nil {
				if e, ok := value.(*platform.ExitError); ok {
					exit = e
					return
				}
				panic(value)
			}
		}()
		PreflightFreshSpawnReopen([]string{"worker", "--", "-p", "prof"}, ctx, env, cwd)
	}()
	if exit == nil || exit.Code != 2 {
		t.Fatalf("exit=%+v stderr=%s, want exit 2", exit, stderr.String())
	}
	if exit.Msg != soh793Refusal {
		t.Fatalf("message=%q, want %q", exit.Msg, soh793Refusal)
	}
	for _, c := range hcCallLog(t, bin) {
		if len(c.Argv) > 0 && c.Argv[0] == "run" {
			t.Fatalf("hc run call before the reopen refusal: %v", c.Argv)
		}
	}
	if _, err := os.Stat(filepath.Join(state, "sX", "agents.tsv")); err == nil {
		t.Fatalf("roster row written before the reopen refusal: %s", state)
	} else if !os.IsNotExist(err) {
		t.Fatal(err)
	}
}

func TestSoh793HcAcceptsProviderOverrideAndPromptData(t *testing.T) {
	t.Run("-c model_provider=x is not refused", func(t *testing.T) {
		cwd, bin, state, env, ctx := hcSpawnFixture(t, "worker", "codex")
		conn := newFakeSpawnRPCConn(rpcHelloSuccess + "\n" + rpcRunSuccess + "\n")
		seedWorkerExitReceipt(t, conn)
		rules := append(hcFixtureRules(), fakecli.Rule{Argv: []string{"get", "t7", "--json"}, Stdout: managedCoreRecord("t7", "worker", "codex", "idle")})
		if _, err := fakecli.Install(t, bin, "hc", rules); err != nil {
			t.Fatal(err)
		}
		exit, _, stderr, _ := spawnHcExitWithConn(t, bin, []string{"worker", "--", "-c", "model_provider=x"}, ctx, env, cwd, conn)
		if exit != nil {
			t.Fatalf("unexpected exit: %+v stderr: %s", exit, stderr.String())
		}
		if strings.Contains(stderr.String(), "-p/--profile") {
			t.Fatalf("SOH-793 refusal leaked into stderr: %s", stderr.String())
		}
		// The terminal opened: one terminal.run JSON-RPC request on the conn,
		// carrying the provider override.
		req, params := parseTerminalRunReq(t, conn.getWritten())
		if req["method"] != "terminal.run" {
			t.Fatalf("unexpected method: %v", req)
		}
		gotArgv, _ := params["argv"].([]any)
		joined := make([]string, 0, len(gotArgv))
		for _, a := range gotArgv {
			joined = append(joined, fmt.Sprint(a))
		}
		if !strings.Contains("\x00"+strings.Join(joined, "\x00"), "\x00model_provider=x") {
			t.Fatalf("argv lacks the provider override: %q", joined)
		}
		rosterRow(t, state, "sX")
	})
	t.Run("-p after the prompt delimiter is not refused", func(t *testing.T) {
		cwd, bin, state, env, ctx := hcSpawnFixture(t, "worker", "codex")
		conn := newFakeSpawnRPCConn(rpcHelloSuccess + "\n" + rpcRunSuccess + "\n")
		seedWorkerExitReceipt(t, conn)
		rules := append(hcFixtureRules(), fakecli.Rule{Argv: []string{"get", "t7", "--json"}, Stdout: managedCoreRecord("t7", "worker", "codex", "idle")})
		if _, err := fakecli.Install(t, bin, "hc", rules); err != nil {
			t.Fatal(err)
		}
		// The first "--" splits the spawn options from the native args; the
		// second is codex's prompt delimiter, so "-p prof" after it is prompt
		// data and never a profile flag.
		exit, _, stderr, _ := spawnHcExitWithConn(t, bin, []string{"worker", "--", "--", "-p", "prof"}, ctx, env, cwd, conn)
		if exit != nil {
			t.Fatalf("unexpected exit: %+v stderr: %s", exit, stderr.String())
		}
		if strings.Contains(stderr.String(), "-p/--profile") {
			t.Fatalf("SOH-793 refusal leaked into stderr: %s", stderr.String())
		}
		req, _ := parseTerminalRunReq(t, conn.getWritten())
		if req["method"] != "terminal.run" {
			t.Fatalf("unexpected method: %v", req)
		}
		rosterRow(t, state, "sX")
	})
}

func TestSoh793LegacyTransportPassesProfileThrough(t *testing.T) {
	// Decision 3: the legacy transport is unchanged; -p stays in the launch
	// argv. codexSpawnLaunch fails the test unless the spawn exits 0, so a
	// refusal would fail here, not silently.
	stubCodexHelp(t, true)
	t.Run("configured", func(t *testing.T) {
		argv := codexSpawnLaunch(t, "-p myprofile", nil)
		if !codexLaunchHasProfileFlag(argv) {
			t.Fatalf("profile flag missing from launch argv: %q", argv)
		}
	})
	t.Run("tail", func(t *testing.T) {
		argv := codexSpawnLaunch(t, "", []string{"-p", "prof"})
		if !codexLaunchHasProfileFlag(argv) {
			t.Fatalf("profile flag missing from launch argv: %q", argv)
		}
	})
}

func codexLaunchHasProfileFlag(argv []string) bool {
	for i := 0; i < len(argv); i++ {
		switch argv[i] {
		case "-p", "--profile":
			return true
		}
		if strings.HasPrefix(argv[i], "-p") && len(argv[i]) > 2 {
			return true
		}
		if strings.HasPrefix(argv[i], "--profile=") {
			return true
		}
	}
	return false
}

func TestSoh793ProfileArgErrorScan(t *testing.T) {
	for _, tc := range []struct {
		name   string
		tokens []string
		want   string
	}{
		{name: "separate -p", tokens: []string{"-p", "prof"}, want: soh793Refusal},
		{name: "separate --profile", tokens: []string{"--profile", "prof"}, want: soh793Refusal},
		{name: "equals --profile", tokens: []string{"--profile=prof"}, want: soh793Refusal},
		{name: "attached -p", tokens: []string{"-pprof"}, want: soh793Refusal},
		{name: "bare -p", tokens: []string{"-p"}, want: soh793Refusal},
		{name: "after other option", tokens: []string{"--no-daemon", "-p", "prof"}, want: soh793Refusal},
		{name: "empty profile name", tokens: []string{"--profile="}, want: soh793Refusal},
		{name: "config value is not a flag", tokens: []string{"-c", "p=1"}, want: ""},
		{name: "config value skip", tokens: []string{"-c", "-p"}, want: ""},
		{name: "long config value skip", tokens: []string{"--config", "--profile"}, want: ""},
		{name: "model value skip", tokens: []string{"--model", "-pproof"}, want: ""},
		{name: "prompt delimiter stops", tokens: []string{"--", "-p", "prof"}, want: ""},
		{name: "prompt delimiter after options", tokens: []string{"--no-daemon", "--", "--profile"}, want: ""},
		{name: "provider override", tokens: []string{"-c", "model_provider=x"}, want: ""},
		{name: "plain words", tokens: []string{"hello", "p=1"}, want: ""},
		{name: "unrelated flags", tokens: []string{"--verbose", "--no-daemon"}, want: ""},
		{name: "empty", tokens: nil, want: ""},
	} {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			if got := codexProfileArgError(tc.tokens); got != tc.want {
				t.Fatalf("codexProfileArgError(%q)=%q, want %q", tc.tokens, got, tc.want)
			}
		})
	}
}

// TestSoh793RefusesLaneArgsProfileOnHc covers the third configured source of
// decision 1 (review F1): `-p` in `lane.<name>.args` is refused like
// `args.codex` and `role.<role>.args`. Dropping the lane from the
// ConfigNativeArgs call fails it.
func TestSoh793RefusesLaneArgsProfileOnHc(t *testing.T) {
	cwd, bin, _, env, ctx := hcSpawnFixture(t, "worker", "codex")
	ctx.Entries["lane_build_roles"] = core.ConfigEntry{Value: "worker", Source: "project"}
	ctx.Entries["lane_build_kind"] = core.ConfigEntry{Value: "codex", Source: "project"}
	ctx.Entries["lane_build_args"] = core.ConfigEntry{Value: "-p prof", Source: "project"}
	ctx.Entries["lane_build_panes"] = core.ConfigEntry{Value: "1", Source: "project"}
	ctx.Order = append(ctx.Order, "lane_build_roles", "lane_build_kind", "lane_build_args", "lane_build_panes")
	env["SOHO_LANES"] = "on"
	if _, err := fakecli.Install(t, bin, "hc", hcFixtureRules()); err != nil {
		t.Fatal(err)
	}
	conn := newFakeSpawnRPCConn(rpcHelloSuccess + "\n" + rpcRunSuccess + "\n")
	exit, _, stderr, _ := spawnHcExitWithConn(t, bin, []string{"worker"}, ctx, env, cwd, conn)
	if exit == nil || exit.Code != 2 || exit.Msg != soh793Refusal {
		t.Fatalf("exit=%+v stderr=%s", exit, stderr.String())
	}
}
