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

// startCase is one way a variable reaches a worker, or does not. core is what
// Core has in it: "set", "absent", "empty" or "" for no answer.
type startCase struct {
	name                 string
	core                 string
	caller, sent, legacy bool
	drop, login          bool
	want                 string // which folder the check reads
	row                  string // what the row keeps: a folder, "-" or "" for nothing
	asked                int
}

var startCases = []startCase{
	{name: "Core has a folder", core: "set", caller: true, want: "core", row: "core", asked: 1},
	{name: "only Core has a folder", core: "set", want: "core", row: "core", asked: 1},
	{name: "only the caller has it", core: "absent", caller: true, want: "default", row: "-", asked: 1},
	{name: "Core has it empty", core: "empty", caller: true, want: "default", row: "-", asked: 1},
	{name: "Core does not answer", caller: true, want: "caller", asked: 1},
	{name: "worker.env sends it", core: "set", caller: true, sent: true, want: "sent", row: "sent"},
	{name: "sent and dropped", core: "set", caller: true, sent: true, drop: true, want: "default", row: "-"},
	{name: "dropped", core: "set", caller: true, drop: true, want: "default", row: "-"},
	{name: "legacy transport", core: "set", caller: true, legacy: true, want: "caller"},
	{name: "login shell", core: "set", caller: true, login: true, want: "caller"},
	{name: "login shell with a sent folder", core: "set", caller: true, sent: true, login: true, want: "sent", row: "sent"},
	{name: "login shell, dropped after the profile", core: "set", caller: true, login: true, drop: true, want: "default", row: "-"},
}

// options is the request of the case. The stand-in for Core goes first on the
// PATH of base, and asked counts its questions.
func (c startCase) options(t *testing.T, variable string, folder func(string) string, base platform.Env) (o *spawnOptions, env platform.Env, asked func() int) {
	t.Helper()
	env = base.Clone()
	vars := map[string]map[string]string{"": nil, "absent": {}, "empty": {variable: ""}, "set": {variable: folder("core")}}[c.core]
	asked = standInCore(t, env, vars)
	if path := base["PATH"]; path != "" {
		env["PATH"] += string(os.PathListSeparator) + path
	}
	o = &spawnOptions{name: "w", role: "worker", mcp: "inherit"}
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
	return o, env, asked
}

// One answer of Core gives the environment of the checks and the row, in each
// line of the table and for each kind, and it is asked once.
func TestSoh997CheckAndRowUseOneFolder(t *testing.T) {
	folder := func(name string) string { return "/" + name }
	for kind, variable := range map[string]string{"codex": "CODEX_HOME", "claude": "CLAUDE_CONFIG_DIR", "pi": "PI_CODING_AGENT_DIR", "grok": "GROK_HOME", "opencode": "XDG_DATA_HOME"} {
		for _, tc := range startCases {
			if tc.legacy || kind == "opencode" && tc.login {
				continue // the legacy transport writes no row, and opencode has no login shell
			}
			t.Run(kind+" "+tc.name, func(t *testing.T) {
				o, env, asked := tc.options(t, variable, folder, platform.Env{"HOME": "/no-such-home"})
				check, set := workerLaunchEnv(o, kind, env)[variable]
				want, wantRow := "/"+tc.want, tc.row
				if tc.want == "default" {
					want = ""
				}
				if check != want || set != (want != "") {
					t.Errorf("the checks read %q, want %q", check, want)
				}
				item := map[string]string{"": "", "-": variable + "-"}
				marker, wantItem := accountRowMarker(o, kind, env), item[wantRow]
				if wantRow != "" && wantRow != "-" {
					wantItem = variable + "=%2F" + wantRow
				}
				items := strings.Split(strings.TrimPrefix(marker, accountPrefix), ",")
				if wantItem == "" && strings.Contains(marker, variable) || wantItem != "" && !slices.Contains(items, wantItem) {
					t.Errorf("row %q, want %q in it", marker, wantItem)
				}
				workerLaunchEnv(o, kind, env)
				wantAsked := tc.asked
				if wantAsked == 0 && !tc.login && (kind == "opencode" || kind == "grok") {
					wantAsked = 1 // the other variables of the kind
				}
				if got := asked(); got != wantAsked {
					t.Errorf("Core was asked %d times, want %d", got, wantAsked)
				}
			})
		}
	}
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
			o, env, _ := tc.options(t, "PI_CODING_AGENT_DIR", folder, base)
			o.model = "p/m"
			// Only the folder that must be read declares the model and a key
			// variable that the worker lacks.
			for _, name := range []string{"default", "caller", "sent", "core"} {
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
					o, env, _ := tc.options(t, tool.variable, folder, platform.Env{"PATH": bin, "HOME": root, "USERPROFILE": root, "SOHO_FAKECLI_CONFIG": bin, "HC_TERMINAL_ID": "t1", "SOHO_DIR": filepath.Join(root, "state"), "SOHO_NOWRITE": "1"})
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
			for _, off := range []string{"default", "caller", "sent", "core"} {
				for _, name := range []string{"default", "caller", "sent", "core"} {
					writeAccountFile(t, filepath.Join(folder(name), "config.toml"), "[compat.claude]\nhooks = "+map[bool]string{true: "false", false: "true"}[name == off]+"\n")
				}
				o, env, _ := tc.options(t, "GROK_HOME", folder, base)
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
				o, env, _ := tc.options(t, name, func(string) string { return value }, base)
				want := tc.want == "default"
				if name == "GROK_CLAUDE_HOOKS_ENABLED" && tc.core == "empty" {
					want = false // set to no Boolean: soho cannot tell, and says nothing
				}
				if got := warns(t, o, env); got != want {
					t.Errorf("warned=%v want %v", got, want)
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
			// Core has none of it.
			o := &spawnOptions{coreAccount: &coreAccountAnswer{asked: true, names: []string{"CODEX_HOME"}, values: map[string]string{}}}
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

// A row says that soho does not know the account only when a variable that the
// assistant reads was left open: by the login shell, or by a silent Core.
func TestSoh997RowWithAnOpenAccount(t *testing.T) {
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
			account, err := RosterWorkerAccount(accountRow(absoluteHere(tc.field)))
			if err != nil {
				t.Fatal(err)
			}
			if got := account.LeftOpen(tc.kind, tc.mcp); got != tc.want {
				t.Fatalf("LeftOpen=%v want %v", got, tc.want)
			}
		})
	}
}

// A whole codex spawn in each line of the table: the catalog decides the
// recorded effort, the row keeps the same folder, and Core is asked once.
func TestSoh997SpawnReadsAndRecordsOneFolder(t *testing.T) {
	levels := map[string]string{"default": "xhigh", "caller": "high", "core": "medium", "sent": "low"}
	for _, tc := range startCases {
		if tc.legacy || tc.login {
			continue // TestSpawnLoginShellCodexAccount has the login shell
		}
		t.Run(tc.name, func(t *testing.T) {
			if tc.drop && runtime.GOOS == "windows" {
				t.Skip("--env-drop requires native Core on macOS or Linux")
			}
			cwd, bin, state, env, ctx := hcSpawnFixture(t, "reviewer", "codex")
			root := t.TempDir()
			folders := map[string]string{"default": filepath.Join(env["HOME"], ".codex")}
			for _, name := range []string{"caller", "core", "sent"} {
				folders[name] = filepath.Join(root, name)
			}
			for name, level := range levels {
				writeCodexCatalog(t, folders[name], "gpt-shared", level)
			}
			answer := coreAccountRule(map[string]string{"set": "CODEX_HOME=" + folders["core"], "absent": "CODEX_HOME", "empty": "CODEX_HOME="}[tc.core])
			if tc.core == "" {
				answer.Code = 1
			}
			if _, err := fakecli.Install(t, bin, "hc", append(hcFixtureRules(), answer, fakecli.Rule{Argv: []string{"get", "t7", "--json"}, Stdout: managedCoreRecord("t7", "reviewer", "codex", "idle")})); err != nil {
				t.Fatal(err)
			}
			args := []string{"reviewer", "--fresh", "--model", "gpt-shared", "--effort", "max"}
			if tc.caller {
				env["CODEX_HOME"] = folders["caller"]
			}
			if tc.sent {
				setWorkerEnv(ctx, "CODEX_HOME", folders["sent"])
			}
			if tc.drop {
				args = append(args, "--env-drop", "CODEX_HOME")
			}
			conn := newFakeSpawnRPCConn(rpcHelloSuccess + "\n" + rpcRunSuccess + "\n")
			seedWorkerExitReceipt(t, conn)
			out, stderr, calls := spawnHcWithConn(t, bin, args, ctx, env, cwd, conn)
			if !spawnJSONHasField(t, out.String(), `"effort": "`+levels[tc.want]+`"`) {
				t.Errorf("want the catalog of %s: %s", tc.want, out)
			}
			want := "account:v1:"
			switch tc.row {
			case "":
			case "-":
				want += "CODEX_HOME-"
			default:
				want += "CODEX_HOME=" + urlFolder(folders[tc.row])
			}
			if row := strings.Split(coreRosterLine(t, state, "reviewer"), "\t"); row[len(row)-1] != want {
				t.Errorf("row ends with %q, want %q", row[len(row)-1], want)
			}
			if got := countExec(calls); got != tc.asked {
				t.Errorf("Core was asked %d times, want %d", got, tc.asked)
			}
			if strings.Contains(stderr.String(), "Core") {
				t.Errorf("a line about Core: %s", stderr)
			}
		})
	}
}

// The trust file of Claude follows the same answer.
func TestTrustClaudeFollowsCore(t *testing.T) {
	for _, tc := range []struct {
		name string
		core func(f *hcClaudeTrustFixture) fakecli.Rule
		want func(f *hcClaudeTrustFixture) string
	}{
		{"Core has a folder", func(f *hcClaudeTrustFixture) fakecli.Rule { return coreAccountRule("CLAUDE_CONFIG_DIR=" + f.workerDir) }, func(f *hcClaudeTrustFixture) string { return f.workerFile }},
		{"Core has none", func(f *hcClaudeTrustFixture) fakecli.Rule { return coreAccountRule("CLAUDE_CONFIG_DIR") }, func(f *hcClaudeTrustFixture) string { return f.homeFile }},
		{"no answer", func(f *hcClaudeTrustFixture) fakecli.Rule {
			rule := coreAccountRule("CLAUDE_CONFIG_DIR")
			rule.Code = 1
			return rule
		}, func(f *hcClaudeTrustFixture) string { return f.callerFile }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newHcClaudeTrustFixture(t)
			f.env["CLAUDE_CONFIG_DIR"] = f.callerDir
			f.core = tc.core(f)
			_, stderr, _ := f.run(t)
			soh980AssertOnlyTarget(t, f, tc.want(f))
			soh980AssertLine(t, stderr, f.root, tc.want(f), "")
		})
	}
}

// Doctor and the probe of setup ask once for all their kinds, and only when a
// worker without a choice needs the answer.
func TestSoh997ConfiguredAccountsAskOnce(t *testing.T) {
	env := platform.Env{"HOME": "/no-such-home", "SOHO_TRANSPORT": "hc", "CODEX_HOME": "/caller"}
	asked := standInCore(t, env, map[string]string{"CODEX_HOME": "/core", "PI_CODING_AGENT_DIR": "relative"})
	ctx := &core.Config{Entries: map[string]core.ConfigEntry{}}
	accounts := NewConfiguredAccounts(ctx, env, "/", "codex", "pi")
	if got := accounts.Of("codex", "/chosen"); got.Env["CODEX_HOME"] != "/chosen" || got.Key != "" || asked() != 0 {
		t.Fatalf("a chosen account: %q %q, asked %d times", got.Env["CODEX_HOME"], got.Key, asked())
	}
	for range 2 {
		if got := accounts.Of("codex", ""); got.Env["CODEX_HOME"] != "/core" || got.Key != "CODEX_HOME of Herdr Core" || got.Unusable != "" {
			t.Fatalf("codex: %q %+v", got.Env["CODEX_HOME"], got.Key)
		}
		if got := accounts.Of("pi", ""); got.Key != "" || got.Unusable != "PI_CODING_AGENT_DIR of Herdr Core" {
			t.Fatalf("pi: key=%q unusable=%q", got.Key, got.Unusable)
		}
		// A kind outside the question: the caller's value never stands for it.
		if got := accounts.Of("claude", ""); got.Key != "" || got.Env["CLAUDE_CONFIG_DIR"] != "" {
			t.Fatalf("claude: %+v", got.Key)
		}
	}
	if got := asked(); got != 1 {
		t.Fatalf("Core was asked %d times", got)
	}
}

// A variable that the one question did not have is not known: it is never
// taken for absent.
func TestSoh997CoreAnswerOnlyCoversItsQuestion(t *testing.T) {
	env := platform.Env{"HOME": "/no-such-home", "SOHO_TRANSPORT": "hc"}
	asked := standInCore(t, env, map[string]string{"CODEX_HOME": "/core", "GROK_HOME": "/core"})
	o := &spawnOptions{}
	if value, set, answered := o.coreValue(env, []string{"CODEX_HOME"}, "CODEX_HOME"); value != "/core" || !set || !answered {
		t.Fatalf("CODEX_HOME: %q set=%v answered=%v", value, set, answered)
	}
	if value, set, answered := o.coreValue(env, []string{"GROK_HOME"}, "GROK_HOME"); value != "" || set || answered || asked() != 1 {
		t.Fatalf("GROK_HOME: %q set=%v answered=%v, asked %d times", value, set, answered, asked())
	}
}
