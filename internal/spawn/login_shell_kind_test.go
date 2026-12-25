package spawn

// login_shell.<kind>: the assistant's own key decides before login_shell, and
// a general login_shell=on that an assistant cannot use only warns. These tests
// run the real spawn with configuration files loaded by core.LoadConfig.

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/hc"
	backend "github.com/djalmajr/soho/internal/hcbackend"
	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/testutil/fakecli"
)

type loginShellKindFixture struct {
	cwd, bin, shell      string
	userFile, projectCfg string
	env                  platform.Env
}

// newLoginShellKindFixture is a native fixture whose role "writer" runs kind,
// with a valid login shell. hcRules replace the default answers of the fake
// Core about the worker's terminal.
func newLoginShellKindFixture(t *testing.T, kind string, hcRules ...fakecli.Rule) *loginShellKindFixture {
	t.Helper()
	cwd, bin, _, env, _ := hcSpawnFixture(t, "writer", kind)
	home := filepath.Join(filepath.Dir(cwd), "home")
	env["HOME"], env["USERPROFILE"], env["XDG_CONFIG_HOME"] = home, home, filepath.Join(home, ".config")
	f := &loginShellKindFixture{cwd: cwd, bin: bin, env: env,
		shell:      filepath.Join(filepath.Dir(bin), "shells", "zsh"),
		userFile:   platform.UserConfigPath(platform.Current(), env),
		projectCfg: filepath.Join(cwd, ".agents", "soho.conf"),
	}
	for _, dir := range []string{filepath.Dir(f.shell), filepath.Dir(f.userFile), filepath.Dir(f.projectCfg)} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	writeShell(t, f.shell, 0o700)
	env["SHELL"] = f.shell
	screen := soh779ScreenJSON(t, "ready\nmodel • unavailable\n")
	record := hcReadyWorker
	if kind == "opencode" {
		record = opencodePrimaryRecord("t7")
		payload, err := json.Marshal(map[string]any{"text": modelFooterMatch, "complete": true})
		if err != nil {
			t.Fatal(err)
		}
		screen = string(payload)
		if _, err := fakecli.Install(t, bin, "sqlite3", []fakecli.Rule{{Argv: []string{"-readonly"}, ArgvPrefix: true, Code: 1}}); err != nil {
			t.Fatal(err)
		}
	}
	if hcRules == nil {
		hcRules = []fakecli.Rule{
			{Argv: []string{"get", "t7", "--json"}, Stdout: record},
			{Argv: []string{"read", "t7", "--lines", "0", "--json"}, Stdout: screen},
		}
	}
	if _, err := fakecli.Install(t, bin, "hc", append(hcFixtureRules(), hcRules...)); err != nil {
		t.Fatal(err)
	}
	return f
}

func (f *loginShellKindFixture) write(t *testing.T, file, body string) {
	t.Helper()
	if err := os.WriteFile(file, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func (f *loginShellKindFixture) args(kind string) []string {
	if kind == "opencode" {
		return []string{"writer", "--model", "testprovider/test-model", "--approvals", "full"}
	}
	return []string{"writer"}
}

func (f *loginShellKindFixture) conn(t *testing.T, kind string) *fakeSpawnRPCConn {
	if kind == "opencode" {
		return seededPrimaryConn(t, rpcHelloSuccess+"\n"+rpcRunSuccess+"\n")
	}
	return newFakeSpawnRPCConn(rpcHelloSuccess + "\n" + rpcRunSuccess + "\n")
}

// start spawns the role and reports whether the worker's program is the login
// shell, with the spawn's stderr.
func (f *loginShellKindFixture) start(t *testing.T, kind string, extra ...string) (wrapped bool, stderr string) {
	t.Helper()
	ctx := core.LoadConfig(f.env, f.cwd)
	conn := f.conn(t, kind)
	exit, _, errOut, _ := spawnHcExitWithConn(t, f.bin, append(f.args(kind), extra...), &ctx, f.env, f.cwd, conn)
	if exit != nil {
		t.Fatalf("unexpected exit: %+v\nstderr: %s", exit, errOut)
	}
	_, params := parseTerminalRunReq(t, conn.getWritten())
	return runArgv(t, params)[0] == f.shell, errOut.String()
}

// [E1] [E4] Each assistant follows its own key, and login_shell when it has none.
func TestSpawnLoginShellKindKeyDecides(t *testing.T) {
	skipLoginShellOnWindows(t)
	for _, tc := range []struct {
		name, kind, project string
		wrapped             bool
	}{
		{"pi keeps the general on", "pi", "login_shell=on\nlogin_shell.opencode=off\n", true},
		{"opencode has its own off", "opencode", "login_shell=on\nlogin_shell.opencode=off\n", false},
		{"pi alone is on", "pi", "login_shell=off\nlogin_shell.pi=on\n", true},
		{"opencode stays off beside pi", "opencode", "login_shell=off\nlogin_shell.pi=on\n", false},
		{"pi alone is off", "pi", "login_shell=on\nlogin_shell.pi=off\n", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newLoginShellKindFixture(t, tc.kind)
			f.write(t, f.projectCfg, tc.project)
			wrapped, stderr := f.start(t, tc.kind)
			if wrapped != tc.wrapped {
				t.Errorf("through the login shell=%t, want %t", wrapped, tc.wrapped)
			}
			if strings.Contains(stderr, "login_shell") {
				t.Errorf("unexpected login_shell warning: %s", stderr)
			}
		})
	}
}

// [E2] The general key does not stop opencode: one warning names the layer and
// file of login_shell, where the kind came from and the line that ends it.
func TestSpawnLoginShellGeneralOnWarnsForOpencode(t *testing.T) {
	for _, tc := range []struct {
		name       string
		setup      func(t *testing.T, f *loginShellKindFixture)
		extra      []string
		setBy      func(f *loginShellKindFixture) string
		kindOrigin func(f *loginShellKindFixture) string
	}{
		{name: "role file", setup: func(t *testing.T, f *loginShellKindFixture) { f.write(t, f.projectCfg, "login_shell=on\n") },
			setBy: func(f *loginShellKindFixture) string { return "project, " + f.projectCfg },
			kindOrigin: func(f *loginShellKindFixture) string {
				return "role file (" + filepath.Join(f.env["SOHO_ROLES"], "writer.md") + ")"
			}},
		{name: "role key in another layer", setup: func(t *testing.T, f *loginShellKindFixture) {
			f.write(t, f.userFile, "login_shell=on\n")
			f.write(t, f.projectCfg, "role.writer.kind=opencode\n")
		},
			setBy: func(f *loginShellKindFixture) string {
				return "user, ~/" + strings.TrimPrefix(filepath.ToSlash(f.userFile), filepath.ToSlash(f.env["HOME"])+"/")
			},
			kindOrigin: func(f *loginShellKindFixture) string { return "role.writer.kind (project, " + f.projectCfg + ")" }},
		{name: "lane key", setup: func(t *testing.T, f *loginShellKindFixture) {
			f.env["SOHO_LANES"] = "on"
			f.write(t, f.userFile, "lane.build.kind=opencode\n")
			f.write(t, f.projectCfg, "login_shell=on\nlane.build.roles=writer\n")
		},
			setBy: func(f *loginShellKindFixture) string { return "project, " + f.projectCfg },
			kindOrigin: func(f *loginShellKindFixture) string {
				return "lane.build.kind (user, ~/" + strings.TrimPrefix(filepath.ToSlash(f.userFile), filepath.ToSlash(f.env["HOME"])+"/") + ")"
			}},
		{name: "flag", setup: func(t *testing.T, f *loginShellKindFixture) { f.env["SOHO_LOGIN_SHELL"] = "on" },
			extra:      []string{"--kind", "opencode"},
			setBy:      func(*loginShellKindFixture) string { return "env, SOHO_LOGIN_SHELL" },
			kindOrigin: func(*loginShellKindFixture) string { return "--kind" }},
		{name: "windows", setup: func(t *testing.T, f *loginShellKindFixture) {
			setStartupPlatform(t, "win32")
			f.write(t, f.projectCfg, "login_shell=on\n")
		},
			setBy: func(f *loginShellKindFixture) string { return "project, " + f.projectCfg },
			kindOrigin: func(f *loginShellKindFixture) string {
				return "role file (" + filepath.Join(f.env["SOHO_ROLES"], "writer.md") + ")"
			}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newLoginShellKindFixture(t, "opencode")
			tc.setup(t, f)
			wrapped, stderr := f.start(t, "opencode", tc.extra...)
			if wrapped {
				t.Error("opencode started through the login shell")
			}
			want := "soho: warning: spawn: login_shell=on (" + tc.setBy(f) + ") does not apply to opencode workers (kind from " + tc.kindOrigin(f) +
				"); the worker starts without the login shell, so keys and PATH entries that only the shell profile sets do not reach it. Set login_shell.opencode=off to end this warning\n"
			if strings.Count(stderr, want) != 1 || strings.Count(stderr, "does not apply to opencode workers") != 1 {
				t.Errorf("stderr=%q\nwant once %q", stderr, want)
			}
		})
	}
}

// [E3] An explicit login_shell.opencode=on, and an on that Windows or SHELL
// cannot honor, exits 2 before any terminal and names the key and its file.
func TestSpawnLoginShellKindRefusalsNameTheFile(t *testing.T) {
	for _, tc := range []struct {
		name, kind, project, want string
		windows, badShell         bool
	}{
		{name: "opencode", kind: "opencode", project: "login_shell.opencode=on\n", want: "spawn: login_shell.opencode=on is not supported for opencode workers; set by project, "},
		{name: "opencode over a general off", kind: "opencode", project: "login_shell=off\nlogin_shell.opencode=on\n", want: "spawn: login_shell.opencode=on is not supported for opencode workers; set by project, "},
		{name: "windows", kind: "pi", project: "login_shell.pi=on\n", windows: true, want: "spawn: login_shell.pi=on is not supported on Windows; set by project, "},
		{name: "SHELL", kind: "pi", project: "login_shell=on\n", badShell: true, want: "spawn: login_shell=on needs SHELL to be an absolute path to zsh, bash, ksh or sh; set by project, "},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.windows {
				setStartupPlatform(t, "win32")
			} else if tc.kind != "opencode" {
				skipLoginShellOnWindows(t)
			}
			f := newLoginShellKindFixture(t, tc.kind)
			f.write(t, f.projectCfg, tc.project)
			if tc.badShell {
				f.env["SHELL"] = "zsh"
			}
			ctx := core.LoadConfig(f.env, f.cwd)
			conn := f.conn(t, tc.kind)
			exit, _, stderr, calls := spawnHcExitWithConn(t, f.bin, f.args(tc.kind), &ctx, f.env, f.cwd, conn)
			assertRefusedBeforeTerminal(t, exit, tc.want+f.projectCfg, conn, calls, stderr.String())
		})
	}
}

// reopen resolves the key again: the configuration in effect decides, whatever
// the first worker started with, and the preflight does not repeat the warning.
func TestSpawnLoginShellKindReopenReadsTheKeyAgain(t *testing.T) {
	skipLoginShellOnWindows(t)
	reopen := func(t *testing.T, f *loginShellKindFixture, kind string) (string, string) {
		t.Helper()
		ctx := core.LoadConfig(f.env, f.cwd)
		_, errOut := loginShellCapture(t)
		argv := append(f.args(kind), "--fresh", "--kind", kind)
		PreflightFreshSpawnReopen(argv, &ctx, f.env, f.cwd)
		if strings.Contains(errOut.String(), "login_shell") {
			t.Fatalf("the reopen preflight warned: %s", errOut)
		}
		capture := &captureStartRuntime{t: t}
		client := hc.New(f.env)
		cmdSpawnPrepared(argv, &ctx, f.env, f.cwd, func(c *core.Config, o *spawnOptions, k string, e platform.Env, a []string) {
			svc := backend.NewWithClient(e, client)
			svc.Terminal = capture
			startHcAgentUsingServices(c, o, k, e, a, svc)
		}, false, true, false)
		return capture.start.LoginShell, errOut.String()
	}
	t.Run("pi", func(t *testing.T) {
		f := newLoginShellKindFixture(t, "pi")
		for _, step := range []struct{ value, want string }{{"on", f.shell}, {"off", ""}, {"on", f.shell}} {
			f.write(t, f.projectCfg, "login_shell.pi="+step.value+"\n")
			if got, _ := reopen(t, f, "pi"); got != step.want {
				t.Errorf("login_shell.pi=%s: reopened through %q, want %q", step.value, got, step.want)
			}
		}
	})
	t.Run("opencode", func(t *testing.T) {
		f := newLoginShellKindFixture(t, "opencode")
		f.write(t, f.projectCfg, "login_shell=on\n")
		got, stderr := reopen(t, f, "opencode")
		if got != "" || strings.Count(stderr, "does not apply to opencode workers (kind from the reopened worker)") != 1 {
			t.Errorf("reopened through %q, stderr=%q", got, stderr)
		}
	})
}

func loginShellCapture(t *testing.T) (out, errOut *strings.Builder) {
	t.Helper()
	out, errOut = &strings.Builder{}, &strings.Builder{}
	oldOut, oldErr := platform.Stdout, platform.Stderr
	platform.Stdout, platform.Stderr = out, errOut
	t.Cleanup(func() { platform.Stdout, platform.Stderr = oldOut, oldErr })
	return out, errOut
}

// A role file can spell the kind in another case: it is still an assistant that
// cannot use the login shell.
func TestSpawnLoginShellKindIgnoresTheCaseOfTheKind(t *testing.T) {
	f := newLoginShellKindFixture(t, "opencode")
	f.write(t, f.projectCfg, "login_shell=on\n")
	ctx := core.LoadConfig(f.env, f.cwd)
	shell, warning, _ := resolveLoginShell(&ctx, f.env, "OpenCode", func() string { return "role file" })
	if shell != "" || !strings.Contains(warning, "Set login_shell.opencode=off to end this warning") {
		t.Errorf("shell=%q warning=%q", shell, warning)
	}
	f.write(t, f.projectCfg, "login_shell=on\nlogin_shell.opencode=off\n")
	ctx = core.LoadConfig(f.env, f.cwd)
	if shell, warning, _ = resolveLoginShell(&ctx, f.env, "OpenCode", nil); shell != "" || warning != "" {
		t.Errorf("with the key off: shell=%q warning=%q", shell, warning)
	}
}

// The legacy transport ignores both keys without a word, an explicit on for
// opencode included.
func TestSpawnLoginShellKindIgnoredOnTheLegacyTransport(t *testing.T) {
	f := newLoginShellKindFixture(t, "opencode")
	f.write(t, f.projectCfg, "login_shell=on\nlogin_shell.opencode=on\n")
	ctx := core.LoadConfig(f.env, f.cwd)
	for _, value := range []string{"", "herdr"} {
		f.env["SOHO_TRANSPORT"] = value
		shell, warning, _ := resolveLoginShell(&ctx, f.env, "opencode", func() string { return "" })
		if shell != "" || warning != "" {
			t.Errorf("transport %q: shell=%q warning=%q", value, shell, warning)
		}
	}
}

// [E7] The Grok catalog probe asks for the worker's menu only when the worker
// starts directly.
func TestSpawnLoginShellKindGrokProbeFollowsTheKey(t *testing.T) {
	skipLoginShellOnWindows(t)
	for _, tc := range []struct {
		project string
		probes  int
	}{
		{"login_shell=off\nlogin_shell.grok=on\n", 0},
		{"login_shell=on\nlogin_shell.grok=off\n", 1},
	} {
		t.Run(tc.project, func(t *testing.T) {
			f := newLoginShellKindFixture(t, "grok",
				fakecli.Rule{Argv: []string{"get", "t7", "--json"}, Stdout: managedCoreRecord("t7", "writer", "grok", "idle")},
				fakecli.Rule{Argv: []string{"exec"}, ArgvPrefix: true, Code: 1},
			)
			callerGrokListing(t, f.bin, "grok-4.6", "custom/x")
			f.write(t, f.projectCfg, tc.project)
			ctx := core.LoadConfig(f.env, f.cwd)
			conn := newFakeSpawnRPCConn(rpcHelloSuccess + "\n" + rpcRunSuccess + "\n")
			seedWorkerExitReceipt(t, conn)
			_, _, calls := spawnHcWithConn(t, f.bin, []string{"writer", "--model", "custom/x", "--effort", "xhigh"}, &ctx, f.env, f.cwd, conn)
			probes := 0
			for _, call := range calls {
				if call.Argv[0] == "exec" && !hcAccountProbeCall(call.Argv) {
					probes++
				}
			}
			if probes != tc.probes {
				t.Errorf("catalog probes=%d, want %d", probes, tc.probes)
			}
		})
	}
}

// [E7] The fx sign-in screen warning names the key that decides for fx.
func TestSpawnLoginShellKindFxKeyWarnings(t *testing.T) {
	skipLoginShellOnWindows(t)
	for _, tc := range []struct {
		name, project string
		screen        string
		want, not     []string
	}{
		{name: "fx on", project: "login_shell.fx=on\n", screen: fxComposerScreen785, not: []string{"has no AI_GATEWAY_API_KEY"}},
		{name: "fx off", project: "login_shell=on\nlogin_shell.fx=off\n", screen: fxSignInScreen785,
			want: []string{"has no AI_GATEWAY_API_KEY", "is on the fx sign-in screen", "login_shell.fx=on (soho config set login_shell.fx on, or --user)"},
			not:  []string{"login_shell=on", "set login_shell on"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newLoginShellKindFixture(t, "fx",
				fakecli.Rule{Argv: []string{"get", "t7", "--json"}, Stdout: fxReadyRecord},
				fxCoreProbeRule785(97), fxReadRule785(t, tc.screen))
			f.write(t, f.projectCfg, tc.project)
			ctx := core.LoadConfig(f.env, f.cwd)
			conn := newFakeSpawnRPCConn(rpcHelloSuccess + "\n" + rpcRunSuccess + "\n")
			_, stderr, _ := spawnHcWithConn(t, f.bin, []string{"writer", "--mcp", "none", "--model", "vercel/gpt-5", "--approvals", "auto"}, &ctx, f.env, f.cwd, conn)
			for _, want := range tc.want {
				if !strings.Contains(stderr.String(), want) {
					t.Errorf("missing %q in %s", want, stderr)
				}
			}
			for _, not := range tc.not {
				if strings.Contains(stderr.String(), not) {
					t.Errorf("unexpected %q in %s", not, stderr)
				}
			}
			if n := strings.Count(stderr.String(), "login_shell.fx on, or --user"); n != len(tc.want)-1 && len(tc.want) > 0 {
				t.Errorf("remedies naming login_shell.fx=%d, want 2: %s", n, stderr)
			}
		})
	}
}
