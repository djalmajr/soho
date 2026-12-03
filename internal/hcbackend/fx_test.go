package hcbackend

import (
	"context"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/launchprofile"
	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/testutil/fakecli"
	"github.com/djalmajr/soho/internal/transport"
)

// fxResolvedExecutable reports whether the resolved first argv names the
// fixture's fx executable. Anywhere but Windows the path must match exactly.
// Windows filesystems and path lookups are case-insensitive and the resolved
// path may come back with the casing the platform holds (the native suite
// saw the installed fx.exe reported as fx.EXE with the same directory and
// stem), so there the contract is the same path compared case-insensitively
// against the candidate the fixture really installed: another executable,
// another directory or another stem still fails.
func fxResolvedExecutable(got, want string) bool {
	if runtime.GOOS == "windows" {
		return strings.EqualFold(got, want)
	}
	return got == want
}

func fxStart(t *testing.T, home string) transport.Start {
	t.Helper()
	return transport.Start{
		Name:          "w7",
		Kind:          "fx",
		Timeout:       "3000",
		LaunchProfile: launchprofile.FxNativeProfile,
		Args:          []string{"--permission-mode", "auto", "--model", "vercel/gpt-5", "--effort", "high"},
		EnvOverrides:  map[string]string{"FX_HOME": home},
	}
}

func fxReadyRecord(app, profileLabel, statusState string) string {
	labels := `"soho.session":"sX"`
	if profileLabel != "" {
		labels += `,"soho.launch_profile":"` + profileLabel + `"`
	}
	return `{"address":"t7","name":"w7","state":"live","reported":true,"labels":{` + labels +
		`},"status":{"state":"` + statusState + `","app":"` + app + `"},"pid":54449}`
}

func fxEnv(t *testing.T, record string) (platform.Env, *fakeRPCConn, func() []fakecli.Call, string) {
	t.Helper()
	env, conn, calls := startEnv(t, []fakecli.Rule{{Argv: []string{"get", "t7", "--json"}, Call: 1, Stdout: record}})
	dir := filepath.Join(t.TempDir(), "fx bin")
	exePath := installFakeAgentExecutable(t, dir, "fx")
	env["PATH"] = dir + string(filepath.ListSeparator) + env["PATH"]
	return env, conn, calls, exePath
}

// TestStartFxNative: the only native fx admission is the fx profile. Start
// validates the pinned interactive argv and the exact FX_HOME override,
// labels the launch, sends the override through the child environment only,
// and qualifies readiness only on a get record reporting fx's own identity.
func TestStartFxNative(t *testing.T) {
	home := t.TempDir()

	t.Run("qualified ready start", func(t *testing.T) {
		env, conn, calls, exePath := fxEnv(t, fxReadyRecord("fx", launchprofile.FxNativeProfile, "idle"))
		b := newBackend(env, conn)
		rep := b.Start(context.Background(), fxStart(t, home), transport.Call{})
		if rep.Err != nil || !rep.Valid || rep.Value != "t7" {
			t.Fatalf("rep: %+v", rep)
		}
		wantArgv(t, calls(), [][]string{{"get", "t1", "--json"}, {"get", "t7", "--json"}})
		_, params := parseTerminalRunReq(t, conn.getWritten())
		labels, _ := params["labels"].(map[string]any)
		if labels["soho.launch_profile"] != launchprofile.FxNativeProfile || labels["soho.session"] != "sX" {
			t.Fatalf("labels %v", labels)
		}
		if !reflect.DeepEqual(params["env"], map[string]any{"SOHO_TRANSPORT": "hc", "FX_HOME": home}) {
			t.Fatalf("env: %#v, want the marker plus exactly FX_HOME", params["env"])
		}
		argv, _ := params["argv"].([]any)
		first := ""
		if len(argv) > 0 {
			first, _ = argv[0].(string)
		}
		if len(argv) == 0 || !fxResolvedExecutable(first, exePath) {
			t.Fatalf("argv: %#v, want the resolved fx executable %q first", argv, exePath)
		}
		if !reflect.DeepEqual(argv[1:], toAnySlice([]string{"--permission-mode", "auto", "--model", "vercel/gpt-5", "--effort", "high"})) {
			t.Fatalf("argv tail: %#v", argv[1:])
		}
	})

	t.Run("no override means inherit", func(t *testing.T) {
		env, conn, _, _ := fxEnv(t, fxReadyRecord("fx", launchprofile.FxNativeProfile, "idle"))
		start := fxStart(t, home)
		start.EnvOverrides = nil
		b := newBackend(env, conn)
		rep := b.Start(context.Background(), start, transport.Call{})
		if rep.Err != nil || !rep.Valid {
			t.Fatalf("rep: %+v", rep)
		}
		_, params := parseTerminalRunReq(t, conn.getWritten())
		if !reflect.DeepEqual(params["env"], map[string]any{"SOHO_TRANSPORT": "hc"}) {
			t.Fatalf("env: %#v, want no fx override on an inherited launch", params["env"])
		}
	})

	t.Run("generic fx start stays unsupported", func(t *testing.T) {
		env, conn, _, _ := fxEnv(t, "")
		start := fxStart(t, home)
		start.LaunchProfile = ""
		b := newBackend(env, conn)
		rep := b.Start(context.Background(), start, transport.Call{})
		if rep.Err == nil || rep.Err.Kind != transport.FailureUnsupported ||
			rep.Err.Message != "fx requires launch profile "+launchprofile.FxNativeProfile+" under transport=hc" {
			t.Fatalf("rep: %+v", rep)
		}
		if conn.getConnectCount() != 0 {
			t.Fatal("unsupported fx start reached terminal.run")
		}
	})

	t.Run("argv and override refusals before terminal.run", func(t *testing.T) {
		for _, tc := range []struct {
			name   string
			mutate func(*transport.Start)
		}{
			{"positional prompt", func(s *transport.Start) { s.Args = append(s.Args, "fix the tests") }},
			{"resume flag", func(s *transport.Start) { s.Args = append(s.Args, "-c") }},
			{"unknown flag", func(s *transport.Start) { s.Args = append(s.Args, "--yolo-mode") }},
			{"second permission mode", func(s *transport.Start) { s.Args = append(s.Args, "--auto") }},
			{"foreign override", func(s *transport.Start) { s.EnvOverrides["HOME"] = "/Users/x" }},
			{"relative FX_HOME", func(s *transport.Start) { s.EnvOverrides = map[string]string{"FX_HOME": "relative/dir"} }},
		} {
			t.Run(tc.name, func(t *testing.T) {
				env, conn, _, _ := fxEnv(t, "")
				start := fxStart(t, home)
				tc.mutate(&start)
				b := newBackend(env, conn)
				rep := b.Start(context.Background(), start, transport.Call{})
				if rep.Err == nil || rep.Err.Kind != transport.FailureCommand ||
					rep.Err.Message != "native launch profile is invalid" {
					t.Fatalf("rep: %+v", rep)
				}
				if conn.getConnectCount() != 0 {
					t.Fatal("refused fx launch reached terminal.run")
				}
			})
		}
	})

	t.Run("readiness qualification refusals", func(t *testing.T) {
		for _, tc := range []struct{ name, record string }{
			{"foreign app", fxReadyRecord("crush", launchprofile.FxNativeProfile, "idle")},
			{"no launch profile", fxReadyRecord("fx", "", "idle")},
			{"foreign profile", fxReadyRecord("fx", launchprofile.OpenCodePrimaryProfile, "idle")},
		} {
			t.Run(tc.name, func(t *testing.T) {
				env, conn, calls, _ := fxEnv(t, tc.record)
				b := newBackend(env, conn)
				rep := b.Start(context.Background(), fxStart(t, home), transport.Call{})
				if rep.Err == nil || rep.Err.Kind != transport.FailureProtocol ||
					rep.Err.Message != "native fx readiness metadata mismatch" {
					t.Fatalf("rep: %+v", rep)
				}
				if rep.Value != "t7" || rep.Valid {
					t.Fatalf("rep: %+v", rep)
				}
				wantArgv(t, calls(), [][]string{{"get", "t1", "--json"}, {"get", "t7", "--json"}})
			})
		}
	})
}
