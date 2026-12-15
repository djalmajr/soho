package hcbackend

import (
	"bytes"
	"context"
	"fmt"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/launchprofile"
	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/testutil/fakecli"
	"github.com/djalmajr/soho/internal/transport"
	"github.com/djalmajr/soho/internal/workerexit"
)

// SOH-749: worker.hooks_off reaches the worker as
// `env SOHO_HOOKS_OFF=<value> <program> <args…>` at the backend wrap point
// (after profile validation, the worker-exit supervisor and the jail,
// before the login shell), for every native launch type. These tests drive
// the real backend.Start against the fake Core and assert the
// terminal.run argv token by token.

func hooksRunTokens(t *testing.T, conn *fakeRPCConn) []string {
	t.Helper()
	_, params := parseTerminalRunReq(t, conn.getWritten())
	argv, ok := params["argv"].([]any)
	if !ok {
		t.Fatalf("argv %v is not a token list", params["argv"])
	}
	tokens := make([]string, 0, len(argv))
	for _, token := range argv {
		tokens = append(tokens, fmt.Sprint(token))
	}
	return tokens
}

// hooksOffFixture installs the agent executable and a fake `env` program in
// one directory and puts that directory first on the fixture PATH, so the
// backend resolves both programs there.
func hooksOffFixture(t *testing.T, agent string) (env platform.Env, conn *fakeRPCConn, agentExe, envExe string) {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "bin")
	agentExe = installFakeAgentExecutable(t, dir, agent)
	envExe = installFakeAgentExecutable(t, dir, "env")
	env, conn, _ = startEnv(t, []fakecli.Rule{
		{Argv: []string{"get", "t7", "--json"}, Call: 1, Stdout: startReadyIdle},
	})
	env["PATH"] = dir + string(filepath.ListSeparator) + env["PATH"]
	if runtime.GOOS == "windows" {
		env["PATHEXT"] = ".exe"
	}
	return env, conn, agentExe, envExe
}

func TestSoh749HooksOffPlainLaunch(t *testing.T) {
	env, conn, exe, envExe := hooksOffFixture(t, "claude")
	rep := newBackend(env, conn).Start(context.Background(), transport.Start{
		Name: "w7", Kind: "claude", Timeout: "3000",
		Args: []string{"--model", "m"}, HooksOff: "all",
	}, transport.Call{})
	if rep.Err != nil || !rep.Valid || rep.Value != "t7" {
		t.Fatalf("Start = %+v, want ready t7", rep)
	}
	want := []string{envExe, "SOHO_HOOKS_OFF=all", exe, "--model", "m"}
	if got := hooksRunTokens(t, conn); !reflect.DeepEqual(got, want) {
		t.Fatalf("terminal.run argv = %q, want %q", got, want)
	}
}

func TestSoh749HooksOffProfileLaunch(t *testing.T) {
	// E1: the launch-profile validation reads the unwrapped argv; the wrap
	// rides after it, so the validated opencode args stay exact inside.
	dir := filepath.Join(t.TempDir(), "bin")
	exe := installFakeAgentExecutable(t, dir, "opencode")
	envExe := installFakeAgentExecutable(t, dir, "env")
	env, conn, _ := startEnv(t, []fakecli.Rule{
		{Argv: []string{"get", "t7", "--json"}, Call: 1, Stdout: `{"address":"t7","state":"live","reported":true,"labels":{"soho.launch_profile":"opencode-primary-v2"},"status":{"state":"idle","app":"opencode"}}`},
		{Argv: []string{"read", "t7", "--lines", "0", "--json"}, Stdout: openCodeInteractiveBarRead},
	})
	env["PATH"] = dir + string(filepath.ListSeparator) + env["PATH"]
	if runtime.GOOS == "windows" {
		env["PATHEXT"] = ".exe"
	}
	profile, err := launchprofile.ResolveOpenCode("provider/model", "", "")
	if err != nil {
		t.Fatal(err)
	}
	rep := newBackend(env, conn).Start(context.Background(), transport.Start{
		Name: "w7", Kind: "opencode", Timeout: "3000",
		LaunchProfile: launchprofile.OpenCodePrimaryProfile,
		Args:          []string{"--standalone"},
		EnvOverrides:  profile.EnvOverrides,
		HooksOff:      "checklist",
	}, transport.Call{})
	if rep.Err != nil || !rep.Valid || rep.Value != "t7" {
		t.Fatalf("Start = %+v, want ready t7", rep)
	}
	want := []string{envExe, "SOHO_HOOKS_OFF=checklist", exe, "--standalone"}
	if got := hooksRunTokens(t, conn); !reflect.DeepEqual(got, want) {
		t.Fatalf("terminal.run argv = %q, want %q", got, want)
	}
}

func TestSoh749HooksOffSupervisorLaunch(t *testing.T) {
	// E2: the supervisor derives its child argv from the unwrapped agent
	// argv; the env wrap goes around the supervisor program afterwards.
	skipUnlessWorkerExitSupervisorBuilt(t)
	const root = "/tmp/wx-0123456789abcdef"
	env, conn, exe, envExe := hooksOffFixture(t, "claude")
	rep := newBackend(env, conn).Start(context.Background(), transport.Start{
		Name: "w7", Kind: "claude", Timeout: "3000",
		Args:       []string{"--model", "provider/model"},
		WorkerExit: &transport.WorkerExitLaunch{Root: root},
		HooksOff:   "feedback",
	}, transport.Call{})
	if rep.Err != nil || !rep.Valid || rep.Value != "t7" {
		t.Fatalf("Start = %+v, want ready t7", rep)
	}
	got := hooksRunTokens(t, conn)
	wantTail := []string{workerexit.Mode, "--root", root, "--", exe, "--model", "provider/model"}
	if len(got) != 3+len(wantTail) || got[0] != envExe || got[1] != "SOHO_HOOKS_OFF=feedback" || got[2] == "" ||
		!reflect.DeepEqual(got[3:], wantTail) {
		t.Fatalf("terminal.run argv = %q, want env SOHO_HOOKS_OFF=feedback <supervisor> %q", got, wantTail)
	}
}

func TestSoh749HooksOffJailLaunch(t *testing.T) {
	// E3: the jail derives its argv from the unwrapped agent argv; the env
	// wrap goes around the supervisor that wraps the jail.
	skipUnlessDarwinJail(t)
	skipUnlessWorkerExitSupervisorBuilt(t)
	const root = "/tmp/wx-0123456789abcdef"
	f := newJailFixture(t)
	envExe := installJailExecutable(t, f.binDir, "env")
	_, probedExe := stubJailCapabilities(t, func() ([]byte, error) { return []byte(jailCapabilitiesOK), nil })
	env, conn := f.readyEnv(t)
	start := jailStart(f)
	start.WorkerExit.Root = root
	start.HooksOff = "all"
	rep := newBackend(env, conn).Start(context.Background(), start, transport.Call{})
	if rep.Err != nil || !rep.Valid || rep.Value != "t7" {
		t.Fatalf("Start = %+v, want ready t7", rep)
	}
	if probedExe == nil || *probedExe != f.aiJail {
		t.Fatalf("capabilities probe exe = %q, want %q", *probedExe, f.aiJail)
	}
	got := hooksRunTokens(t, conn)
	wantJail := append([]string{}, jailFixedFlags...)
	wantJail = append(wantJail, "--map", f.binDir, "--map", f.gitDir)
	wantJail = append(wantJail, "--rw-map", f.worktree, "--rw-map", f.session, "--rw-map", f.report)
	wantJail = append(wantJail, "--env", "TERM_PROGRAM", "--env", "TERM_PROGRAM_VERSION", "--env", "CLAUDE_CONFIG_DIR", "--env", "SOHO_HOOKS_OFF")
	wantJail = append(wantJail, "--", f.claude, "--model", "provider/model")
	wantTail := append([]string{workerexit.Mode, "--root", root, "--", f.aiJail}, wantJail...)
	if len(got) != 3+len(wantTail) || got[0] != envExe || got[1] != "SOHO_HOOKS_OFF=all" || got[2] == "" ||
		!reflect.DeepEqual(got[3:], wantTail) {
		t.Fatalf("terminal.run argv = %q, want env SOHO_HOOKS_OFF=all <supervisor> %q", got, wantTail)
	}
}

func TestSoh749HooksOffUnsetKeepsArgv(t *testing.T) {
	// E6 (native types): with the key unset — or carrying an invalid value
	// the backend re-check rejects — every launch argv is byte-identical
	// to the pre-slice argv and no assignment token appears.
	for _, tc := range []struct {
		name     string
		hooksOff string
	}{
		{name: "unset", hooksOff: ""},
		{name: "invalid ignored", hooksOff: "bogus"},
	} {
		t.Run(tc.name+"/plain", func(t *testing.T) {
			env, conn, exe, _ := hooksOffFixture(t, "claude")
			rep := newBackend(env, conn).Start(context.Background(), transport.Start{
				Name: "w7", Kind: "claude", Timeout: "3000",
				Args: []string{"--model", "m"}, HooksOff: tc.hooksOff,
			}, transport.Call{})
			if rep.Err != nil || !rep.Valid {
				t.Fatalf("Start = %+v, want ready t7", rep)
			}
			want := []string{exe, "--model", "m"}
			if got := hooksRunTokens(t, conn); !reflect.DeepEqual(got, want) {
				t.Fatalf("terminal.run argv = %q, want unchanged %q", got, want)
			}
		})
		t.Run(tc.name+"/supervisor", func(t *testing.T) {
			skipUnlessWorkerExitSupervisorBuilt(t)
			const root = "/tmp/wx-0123456789abcdef"
			env, conn, exe, _ := hooksOffFixture(t, "claude")
			rep := newBackend(env, conn).Start(context.Background(), transport.Start{
				Name: "w7", Kind: "claude", Timeout: "3000",
				Args:       []string{"--model", "provider/model"},
				WorkerExit: &transport.WorkerExitLaunch{Root: root},
				HooksOff:   tc.hooksOff,
			}, transport.Call{})
			if rep.Err != nil || !rep.Valid {
				t.Fatalf("Start = %+v, want ready t7", rep)
			}
			got := hooksRunTokens(t, conn)
			wantTail := []string{workerexit.Mode, "--root", root, "--", exe, "--model", "provider/model"}
			if len(got) != 1+len(wantTail) || got[0] == "" || !reflect.DeepEqual(got[1:], wantTail) ||
				strings.Contains(strings.Join(got, " "), "SOHO_HOOKS_OFF") {
				t.Fatalf("terminal.run argv = %q, want unchanged supervisor tail %q", got, wantTail)
			}
		})
	}
}

func TestSoh749HooksOffJailForwardedNames(t *testing.T) {
	// F1 variants: a valid hooks_off value appends the name-only forward;
	// unset or invalid keeps the forwarded list (and thus the jail argv)
	// byte-identical.
	base := []string{"TERM_PROGRAM", "TERM_PROGRAM_VERSION", jailSessionEnvName}
	if got := jailForwardedNames(transport.Start{HooksOff: "all"}); !reflect.DeepEqual(got, append(append([]string(nil), base...), "SOHO_HOOKS_OFF")) {
		t.Fatalf("valid forwarded = %q, want base + SOHO_HOOKS_OFF", got)
	}
	for _, value := range []string{"", "bogus"} {
		if got := jailForwardedNames(transport.Start{HooksOff: value}); !reflect.DeepEqual(got, base) {
			t.Fatalf("forwarded for %q = %q, want unchanged %q", value, got, base)
		}
	}
}

func TestSoh749HooksOffEnvMissingWarnsPlain(t *testing.T) {
	// The env program cannot be resolved on this PATH: the start keeps the
	// plain command (no refusal) and warns that the variable is not set.
	dir := filepath.Join(t.TempDir(), "bin")
	exe := installFakeAgentExecutable(t, dir, "claude")
	env, conn, _ := startEnv(t, []fakecli.Rule{
		{Argv: []string{"get", "t7", "--json"}, Call: 1, Stdout: startReadyIdle},
	})
	env["PATH"] = dir + string(filepath.ListSeparator) + env["PATH"]
	if runtime.GOOS == "windows" {
		env["PATHEXT"] = ".exe"
	}
	var stderr bytes.Buffer
	previous := platform.Stderr
	platform.Stderr = &stderr
	t.Cleanup(func() { platform.Stderr = previous })
	rep := newBackend(env, conn).Start(context.Background(), transport.Start{
		Name: "w7", Kind: "claude", Timeout: "3000",
		Args: []string{"--model", "m"}, HooksOff: "checklist",
	}, transport.Call{})
	if rep.Err != nil || !rep.Valid || rep.Value != "t7" {
		t.Fatalf("Start = %+v, want ready t7 (warning, no refusal)", rep)
	}
	if !strings.Contains(stderr.String(), "worker.hooks_off=checklist") ||
		!strings.Contains(stderr.String(), "SOHO_HOOKS_OFF is not set") {
		t.Fatalf("warning missing: stderr=%q", stderr.String())
	}
	want := []string{exe, "--model", "m"}
	if got := hooksRunTokens(t, conn); !reflect.DeepEqual(got, want) {
		t.Fatalf("terminal.run argv = %q, want plain %q", got, want)
	}
}

func TestSoh749HooksOffWarningOncePerNameValuePerInstance(t *testing.T) {
	// F3 (native arm): two Start calls on the same backend instance with the
	// same (name, value) warn once; a different value warns again.
	dir := filepath.Join(t.TempDir(), "bin")
	installFakeAgentExecutable(t, dir, "claude")
	env, conn, _ := startEnv(t, []fakecli.Rule{
		{Argv: []string{"get", "t7", "--json"}, Stdout: startReadyIdle},
	})
	env["PATH"] = dir + string(filepath.ListSeparator) + env["PATH"]
	if runtime.GOOS == "windows" {
		env["PATHEXT"] = ".exe"
	}
	var stderr bytes.Buffer
	previous := platform.Stderr
	platform.Stderr = &stderr
	t.Cleanup(func() { platform.Stderr = previous })
	b := newBackend(env, conn)
	start := transport.Start{Name: "w7", Kind: "claude", Timeout: "3000", Args: []string{"--model", "m"}, HooksOff: "checklist"}
	for i := 0; i < 2; i++ {
		if rep := b.Start(context.Background(), start, transport.Call{}); rep.Err != nil || !rep.Valid {
			t.Fatalf("Start %d = %+v, want ready", i, rep)
		}
	}
	if n := strings.Count(stderr.String(), "worker.hooks_off=checklist"); n != 1 {
		t.Fatalf("warning lines for same (name,value) = %d, want 1: stderr=%q", n, stderr.String())
	}
	start.HooksOff = "all"
	if rep := b.Start(context.Background(), start, transport.Call{}); rep.Err != nil || !rep.Valid {
		t.Fatalf("Start different value = %+v, want ready", rep)
	}
	if n := strings.Count(stderr.String(), "worker.hooks_off="); n != 2 {
		t.Fatalf("warning lines after different value = %d, want 2: stderr=%q", n, stderr.String())
	}
}
