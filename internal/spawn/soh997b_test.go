package spawn

import (
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/kinds"
	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/testutil/fakecli"
)

// The checks before the start, part 2 of SOH-997: they read the account that
// the worker will get, --env-drop included.

// startCase is one way a variable reaches a worker, or does not.
type startCase struct {
	name                 string
	caller, sent, legacy bool
	drop, login          bool
	want                 string // which folder the check reads
}

var startCases = []startCase{
	{name: "only the caller has it", caller: true, want: "default"},
	{name: "worker.env sends it", caller: true, sent: true, want: "sent"},
	{name: "sent and dropped", caller: true, sent: true, drop: true, want: "default"},
	{name: "legacy transport", caller: true, legacy: true, want: "caller"},
	{name: "login shell", caller: true, login: true, want: "caller"},
	{name: "login shell, dropped after the profile", caller: true, login: true, drop: true, want: "default"},
}

func (c startCase) options(variable string, folder func(string) string, base platform.Env) (*spawnOptions, platform.Env) {
	env := base.Clone()
	o := &spawnOptions{name: "w", role: "worker", mcp: "inherit"}
	if !c.legacy {
		env["SOHO_TRANSPORT"] = "hc"
	}
	if c.caller {
		env[variable] = folder("caller")
	}
	if c.sent {
		o.workerEnv = map[string]string{variable: folder("sent")}
	}
	if c.drop {
		o.envDrop = []string{variable}
	}
	if c.login {
		o.loginShell = "/bin/sh"
	}
	return o, env
}

func silentStderr(t *testing.T) *strings.Builder {
	t.Helper()
	old, stderr := platform.Stderr, &strings.Builder{}
	platform.Stderr = stderr
	t.Cleanup(func() { platform.Stderr = old })
	return stderr
}

// Pi: the declaration of the model and the variable of its key.
func TestSoh997PiDeclarationsOfTheAccount(t *testing.T) {
	root := t.TempDir()
	home := filepath.Join(root, "home")
	folder := func(name string) string {
		if name == "default" {
			return filepath.Join(home, ".pi", "agent")
		}
		return filepath.Join(root, name)
	}
	oldProbe := piKeyProbeCore
	t.Cleanup(func() { piKeyProbeCore = oldProbe })
	piKeyProbeCore = func(platform.Env, string) bool { return false }
	base := platform.Env{"HOME": home, "USERPROFILE": home, "HC_TERMINAL_ID": "t1", "SOHO_DIR": filepath.Join(root, "state"), "SOHO_NOWRITE": "1"}
	ctx := &core.Config{Entries: map[string]core.ConfigEntry{}}
	for _, tc := range startCases {
		t.Run(tc.name, func(t *testing.T) {
			silentStderr(t)
			o, env := tc.options("PI_CODING_AGENT_DIR", folder, base)
			o.model = "p/m"
			// Only the folder that must be read declares the model and a key
			// variable that the worker lacks.
			for _, name := range []string{"default", "caller", "sent"} {
				body := `{"providers":{"p":{"apiKey":"$PRESENT","models":[]}}}`
				if name == tc.want {
					body = `{"providers":{"p":{"apiKey":"$ABSENT","models":[{"id":"m","reasoning":true}]}}}`
				}
				writeAccountFile(t, filepath.Join(folder(name), "models.json"), body)
			}
			o.envSnapshot = map[string]string{"PRESENT": "value"}
			warned := 0
			warnPiModelsJSON(o, ctx, env, root, false, func(string, *core.Config, platform.Env, string) { warned++ })
			if warned != 0 {
				t.Error("the declaration was read from another folder")
			}
			var exit *platform.ExitError
			func() {
				defer func() { exit, _ = recover().(*platform.ExitError) }()
				enforcePiKeyPresent(o, env)
			}()
			if tc.login {
				if exit != nil {
					t.Errorf("exit=%+v, the profile can load the key", exit)
				}
				return
			}
			if exit == nil || exit.Code != 7 {
				t.Errorf("exit=%+v, want 7 for the key of the account", exit)
			}
		})
	}
}

// toolFolders runs check with a fake kind that records variable, and returns
// its value in each call whose first argument is verb.
func toolFolders(t *testing.T, kind, variable, verb string, rules []fakecli.Rule, check func(bin string)) []string {
	t.Helper()
	bin := t.TempDir()
	if _, err := fakecli.InstallWithOptions(t, bin, kind, rules, fakecli.InstallOptions{CaptureEnv: []string{variable}}); err != nil {
		t.Fatal(err)
	}
	check(bin)
	calls, err := fakecli.ReadCalls(filepath.Join(bin, kind+".calls.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	var folders []string
	for _, call := range calls {
		if len(call.Argv) > 0 && call.Argv[0] == verb {
			folders = append(folders, call.Env[variable])
		}
	}
	return folders
}

// The tools that soho runs before the start get the variable as the worker
// does: the MCP list of pi and the model list of OpenCode.
func TestSoh997ToolsBeforeTheStartRunInTheAccount(t *testing.T) {
	root := t.TempDir()
	folder := func(name string) string { return filepath.Join(root, name) }
	ctx := &core.Config{Entries: map[string]core.ConfigEntry{}}
	for _, tool := range []struct {
		kind, variable, verb string
		rules                []fakecli.Rule
		check                func(o *spawnOptions, env platform.Env)
	}{
		{"pi", "PI_CODING_AGENT_DIR", "mcp", []fakecli.Rule{{Argv: []string{"mcp", "list", "--json"}, Stdout: `{"servers":[]}`}}, func(o *spawnOptions, env platform.Env) {
			o.kind, o.mcp = "pi", "srv"
			freshSpawnArgs(*o, "", "pi", ctx, env, root, core.RoleSettings{Kind: "pi"}, false)
		}},
		{"opencode", "XDG_DATA_HOME", "models", []fakecli.Rule{{Argv: []string{"models"}, Stdout: "p/m\n"}}, func(o *spawnOptions, env platform.Env) {
			o.kind, o.model = "opencode", "p/m"
			guardOpenCodeListedModel(o, ctx, env, "opencode")
		}},
		{"opencode", "XDG_CONFIG_HOME", "models", []fakecli.Rule{{Argv: []string{"models"}, Stdout: "p/m\n"}}, func(o *spawnOptions, env platform.Env) {
			o.kind, o.model = "opencode", "p/m"
			guardOpenCodeListedModel(o, ctx, env, "opencode")
		}},
	} {
		for _, tc := range startCases {
			t.Run(tool.kind+" "+tool.variable+" "+tc.name, func(t *testing.T) {
				silentStderr(t)
				want := ""
				if tc.want != "default" {
					want = folder(tc.want)
				}
				got := toolFolders(t, tool.kind, tool.variable, tool.verb, tool.rules, func(bin string) {
					o, env := tc.options(tool.variable, folder, platform.Env{"PATH": bin, "HOME": root, "USERPROFILE": root, "SOHO_FAKECLI_CONFIG": bin, "HC_TERMINAL_ID": "t1", "SOHO_DIR": filepath.Join(root, "state"), "SOHO_NOWRITE": "1"})
					o.cwd = root
					tool.check(o, env)
				})
				if !slices.Equal(got, []string{want}) {
					t.Fatalf("ran with %s=%q, want %q once", tool.variable, got, want)
				}
			})
		}
	}
}

// The hook warning of Grok: only the folder of the worker turns the hooks off,
// and settings that only the caller has do not count on native Core.
func TestSoh997GrokHooksOfTheAccount(t *testing.T) {
	root := t.TempDir()
	home := filepath.Join(root, "home")
	folder := func(name string) string {
		if name == "default" {
			return filepath.Join(home, ".grok")
		}
		return filepath.Join(root, name)
	}
	writeAccountFile(t, filepath.Join(home, ".claude", "settings.json"), `{"hooks":{"Stop":[{"hooks":[{"type":"command","command":"x"}]}]}}`)
	warned := false
	oldOnce := warnOnce
	warnOnce = func(_, message string, _ *core.Config, _ platform.Env, _ string, _ bool, _ func(string, *core.Config, platform.Env, string)) {
		warned = warned || message == kinds.GrokClaudeHooksWarningText
	}
	t.Cleanup(func() { warnOnce = oldOnce })
	ctx := &core.Config{Entries: map[string]core.ConfigEntry{}}
	base := platform.Env{"HOME": home, "USERPROFILE": home, "PATH": root, "HC_TERMINAL_ID": "t1", "SOHO_DIR": filepath.Join(root, "state"), "SOHO_NOWRITE": "1"}
	warns := func(t *testing.T, o *spawnOptions, env platform.Env) bool {
		silentStderr(t)
		warned = false
		o.kind, o.cwd, o.approvals = "grok", root, "auto"
		freshSpawnArgs(*o, "", "grok", ctx, env, root, core.RoleSettings{Kind: "grok"}, false)
		return warned
	}
	for _, tc := range startCases {
		t.Run(tc.name, func(t *testing.T) {
			for _, off := range []string{"default", "caller", "sent"} {
				for _, name := range []string{"default", "caller", "sent"} {
					writeAccountFile(t, filepath.Join(folder(name), "config.toml"), "[compat.claude]\nhooks = "+map[bool]string{true: "false", false: "true"}[name == off]+"\n")
				}
				o, env := tc.options("GROK_HOME", folder, base)
				if got := warns(t, o, env); got != (off != tc.want) {
					t.Errorf("hooks off in %s: warned=%v, want the folder %s", off, got, tc.want)
				}
			}
		})
	}
	writeAccountFile(t, filepath.Join(folder("default"), "config.toml"), "")
	for name, value := range map[string]string{"GROK_CLAUDE_HOOKS_ENABLED": "0", "GROK_CONFIG": "x", "GROK_CONFIG_PATH": "/x"} {
		for _, tc := range startCases {
			t.Run(name+" "+tc.name, func(t *testing.T) {
				o, env := tc.options(name, func(string) string { return value }, base)
				if got := warns(t, o, env); got != (tc.want == "default") {
					t.Errorf("warned=%v", got)
				}
			})
		}
	}
}

// A whole native pi spawn: every run of pi before the start has the folder of
// the worker, the capability probe included.
func TestSoh997PiRunsBeforeTheStartHonorEnvDrop(t *testing.T) {
	if runtime.GOOS != "darwin" && runtime.GOOS != "linux" {
		t.Skip("the managed pi launch probes pi on macOS and Linux only")
	}
	for _, dropped := range []bool{false, true} {
		cwd, bin, _, env, ctx := hcSpawnFixture(t, "implementer", "pi")
		if err := os.Remove(filepath.Join(bin, "pi")); err != nil {
			t.Fatal(err)
		}
		if _, err := fakecli.InstallWithOptions(t, bin, "pi", []fakecli.Rule{
			{Argv: []string{"mcp", "list", "--json"}, Stdout: `{"servers":[{"name":"s1"}]}`},
			{Argv: []string{"--help"}, Stdout: "--no-mcp\n-e, --extension\n--exclude-tools\n"},
		}, fakecli.InstallOptions{CaptureEnv: []string{"PI_CODING_AGENT_DIR"}}); err != nil {
			t.Fatal(err)
		}
		rules := append(hcFixtureRules(),
			fakecli.Rule{Argv: []string{"get", "t7", "--json"}, Stdout: managedCoreRecord("t7", "implementer", "pi", "idle")},
			fakecli.Rule{Argv: []string{"read", "t7", "--lines", "0", "--json"}, Stdout: "ready\n"})
		if _, err := fakecli.Install(t, bin, "hc", rules); err != nil {
			t.Fatal(err)
		}
		env["SOHO_PI_READY_TIMEOUT_MS"] = "0"
		sent := filepath.Join(filepath.Dir(bin), "sent")
		setWorkerEnv(ctx, "PI_CODING_AGENT_DIR", sent)
		args, want := []string{"implementer", "--fresh", "--mcp", "s1"}, sent
		if dropped {
			args, want = append(args, "--env-drop", "PI_CODING_AGENT_DIR"), ""
		}
		conn := newFakeSpawnRPCConn(rpcHelloSuccess + "\n" + rpcRunSuccess + "\n")
		seedWorkerExitReceipt(t, conn)
		exit, _, stderr, _ := spawnHcExitWithConn(t, bin, args, ctx, env, cwd, conn)
		calls, err := fakecli.ReadCalls(filepath.Join(bin, "pi.calls.jsonl"))
		if err != nil {
			t.Fatalf("%v; exit=%+v stderr=%s", err, exit, stderr)
		}
		verbs := map[string]bool{}
		for _, call := range calls {
			verbs[call.Argv[0]] = true
			if got := call.Env["PI_CODING_AGENT_DIR"]; got != want {
				t.Errorf("dropped=%v: pi %q ran with %q, want %q", dropped, call.Argv, got, want)
			}
		}
		if !verbs["mcp"] || !verbs["--help"] {
			t.Errorf("dropped=%v: want the MCP list and the capability probe, got %v", dropped, verbs)
		}
	}
}

// On Windows a name has no case: a sent or dropped variable is the same one in
// any spelling.
func TestSoh997LaunchEnvironmentWindowsNames(t *testing.T) {
	env := platform.Env{"SOHO_TRANSPORT": "hc", "Codex_Home": `C:\caller`, "KEEP": "1"}
	for _, tc := range []struct {
		name, goos string
		sent, drop string
		want       platform.Env
	}{
		{"the caller's alone does not count", "win32", "", "", platform.Env{"KEEP": "1"}},
		{"sent in lower case", "win32", "codex_home", "", platform.Env{"KEEP": "1", "CODEX_HOME": "sent"}},
		{"sent and dropped in another case", "win32", "codex_home", "codex_HOME", platform.Env{"KEEP": "1"}},
		{"two names on Unix", "linux", "codex_home", "", platform.Env{"KEEP": "1", "codex_home": "sent", "Codex_Home": `C:\caller`}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			o := &spawnOptions{}
			if tc.sent != "" {
				o.workerEnv = map[string]string{tc.sent: "sent"}
			}
			if tc.drop != "" {
				o.envDrop = []string{tc.drop}
			}
			got := workerLaunchEnvOn(tc.goos, o, "codex", env)
			delete(got, "SOHO_TRANSPORT")
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("env=%v want %v", got, tc.want)
			}
		})
	}
}

// The safe root counts the home the worker will see and the one of the
// operating system, whichever variable is left.
func TestTrustRootChecksBothHomes(t *testing.T) {
	for _, tc := range []struct {
		name          string
		home, profile string // "" is a variable the worker lacks
		system        string // "" is a system without a home for the user
		refused       string
	}{
		{"neither home is the root", "home", "", "system", ""},
		{"HOME is the root", "repo", "", "system", "repository root is home or an ancestor of home"},
		{"HOME is another folder and the system's is the root", "home", "", "repo", "repository root is home or an ancestor of home"},
		{"HOME dropped, USERPROFILE is the root", "", "repo", "system", "repository root is home or an ancestor of home"},
		{"HOME dropped, USERPROFILE is another folder and the system's is the root", "", "home", "repo", "repository root is home or an ancestor of home"},
		{"HOME dropped, neither is the root", "", "home", "system", ""},
		{"no variable, the system's is the root", "", "", "repo", "repository root is home or an ancestor of home"},
		{"no variable, the system's is another folder", "", "", "system", ""},
		{"the system has no home", "home", "", "", ""},
		{"no home at all", "", "", "", "cannot resolve home directory"},
		{"the root is in the jobs folder of the system's home", "home", "", "parent", "repository root is inside the jobs directory"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			base, env := trustTestEnv(t)
			name := "repo"
			if tc.system == "parent" {
				name = filepath.Join("parent", ".herdr-jobs", "repo")
			}
			repo := trustRepo(t, base, name)
			if err := os.MkdirAll(filepath.Join(base, "system"), 0o700); err != nil {
				t.Fatal(err)
			}
			delete(env, "HOME")
			delete(env, "USERPROFILE")
			if tc.home != "" {
				env["HOME"] = filepath.Join(base, tc.home)
			}
			if tc.profile != "" {
				env["USERPROFILE"] = filepath.Join(base, tc.profile)
			}
			t.Cleanup(platform.SetCurrentUserHomeForTest(func() (string, error) {
				if tc.system == "" {
					return "", os.ErrNotExist
				}
				return filepath.Join(base, tc.system), nil
			}))
			root, reason := trustRootEnv(repo, env, trustOwned)
			if reason != tc.refused || (root != "") != (tc.refused == "") {
				t.Fatalf("root=%q reason=%q, want reason %q", root, reason, tc.refused)
			}
		})
	}
}

// Without HOME and USERPROFILE, soho does not know which file claude reads: it
// writes none and says why. With USERPROFILE left, that one is seeded.
func TestTrustClaudeWithoutHome(t *testing.T) {
	for _, profile := range []bool{false, true} {
		base, env := trustTestEnv(t)
		repo := trustRepo(t, base, "repo")
		system := filepath.Join(base, "system")
		files := map[string]string{"system": filepath.Join(system, ".claude.json"), "profile": filepath.Join(env["USERPROFILE"], ".claude.json"), "home": filepath.Join(env["HOME"], ".claude.json")}
		for _, file := range files {
			writeAccountFile(t, file, "{}")
		}
		t.Cleanup(platform.SetCurrentUserHomeForTest(func() (string, error) { return system, nil }))
		env["SOHO_TRANSPORT"] = "hc"
		if !profile {
			delete(env, "USERPROFILE")
		}
		stderr := silentStderr(t)
		seedClaudeTrustCwd(spawnOptions{name: "w", cwd: repo, kind: "claude", envDrop: []string{"HOME"}}, env)
		for name, file := range files {
			body, err := os.ReadFile(file)
			if err != nil {
				t.Fatal(err)
			}
			if seeded := strings.Contains(string(body), "hasTrustDialogAccepted"); seeded != (profile && name == "profile") {
				t.Errorf("USERPROFILE=%v: the %s file seeded=%v", profile, name, seeded)
			}
		}
		const why = "spawn: trust_cwd: the worker has no HOME, and soho cannot confirm which .claude.json claude reads then; 'w' starts without a trust seed"
		if strings.Contains(stderr.String(), why) == profile {
			t.Errorf("USERPROFILE=%v: stderr=%q", profile, stderr)
		}
	}
}

// A row says that the worker came through the login shell only when a variable
// that the assistant reads was left open.
func TestSoh997RowOfALoginShellWorker(t *testing.T) {
	for _, tc := range []struct {
		name, field, kind, mcp string
		want                   bool
	}{
		{"nothing sent, login shell", "account:v1:", "claude", "", true},
		{"no login shell", "account:v1:CLAUDE_CONFIG_DIR-", "claude", "", false},
		{"a folder was sent", "account:v1:CLAUDE_CONFIG_DIR=%2Fa", "claude", "", false},
		{"one of three variables left open", "account:v1:XDG_CONFIG_HOME=%2Fa,XDG_STATE_HOME-", "opencode", "", true},
		{"older row", "", "claude", "", false},
		{"fx with a private folder", "account:v1:", "fx", "none", false},
		{"fx of the login shell", "account:v1:", "fx", "inherit", true},
		{"a kind without a variable of its own", "account:v1:", "agy", "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			account, err := RosterWorkerAccount(accountRow(tc.field))
			if err != nil {
				t.Fatal(err)
			}
			if got := account.FromLoginShell(tc.kind, tc.mcp); got != tc.want {
				t.Fatalf("FromLoginShell=%v want %v", got, tc.want)
			}
		})
	}
}
