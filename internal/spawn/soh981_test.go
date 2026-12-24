package spawn

import (
	"bytes"
	"context"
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
	"github.com/djalmajr/soho/internal/transport"
)

// SOH-981: every reader of a file of the worker's account follows the account
// the worker gets, not the one of the orchestrator.

// writeCodexCatalog makes dir a codex home whose catalog lists model with one
// top effort level.
func writeCodexCatalog(t *testing.T, dir, model, top string) string {
	t.Helper()
	writeAccountFile(t, filepath.Join(dir, "models_cache.json"), `{"models":[{"slug":"`+model+`","supported_reasoning_levels":[{"effort":"low"},{"effort":"`+top+`"}]}]}`)
	return dir
}

func writeAccountFile(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func setWorkerEnv(ctx *core.Config, name, value string) {
	ctx.Entries["worker_env_"+name] = core.ConfigEntry{Value: value, Source: "project", Original: "worker.env." + name}
}

// TestWorkerEnvCodexCatalogOfTheAccount spawns a codex worker asking for the
// model "gpt-shared", which every account lists with its own top level, so the
// recorded effort says which catalog was read.
func TestWorkerEnvCodexCatalogOfTheAccount(t *testing.T) {
	for _, tc := range []struct {
		name                             string
		caller, workerEnv, flag, dropped bool
		want                             string
	}{
		{name: "no account key reads the home", want: "xhigh"},
		{name: "worker.env", workerEnv: true, want: "medium"},
		{name: "worker.env over the caller", caller: true, workerEnv: true, want: "medium"},
		{name: "config_dir over worker.env and the caller", caller: true, workerEnv: true, flag: true, want: "low"},
		{name: "the caller's own is not sent", caller: true, want: "xhigh"},
		{name: "the caller's own is dropped", caller: true, dropped: true, want: "xhigh"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.dropped && runtime.GOOS == "windows" {
				t.Skip("--env-drop requires native Core on macOS or Linux")
			}
			cwd, bin, _, env, ctx := hcSpawnFixture(t, "reviewer", "codex")
			root := t.TempDir()
			writeCodexCatalog(t, filepath.Join(env["HOME"], ".codex"), "gpt-shared", "xhigh")
			args := []string{"reviewer", "--fresh", "--model", "gpt-shared", "--effort", "max"}
			if tc.caller {
				env["CODEX_HOME"] = writeCodexCatalog(t, filepath.Join(root, "caller"), "gpt-shared", "high")
			}
			if tc.workerEnv {
				setWorkerEnv(ctx, "CODEX_HOME", writeCodexCatalog(t, filepath.Join(root, "worker"), "gpt-shared", "medium"))
			}
			if tc.flag {
				args = append(args, "--config-dir", writeCodexCatalog(t, filepath.Join(root, "flag"), "gpt-shared", "low"))
			}
			if tc.dropped {
				args = append(args, "--env-drop", "CODEX_HOME")
			}
			before := env.Clone()
			rules := append(hcFixtureRules(), coreAccountRule("CODEX_HOME"), fakecli.Rule{Argv: []string{"get", "t7", "--json"}, Stdout: managedCoreRecord("t7", "reviewer", "codex", "idle")})
			if _, err := fakecli.Install(t, bin, "hc", rules); err != nil {
				t.Fatal(err)
			}
			conn := newFakeSpawnRPCConn(rpcHelloSuccess + "\n" + rpcRunSuccess + "\n")
			seedWorkerExitReceipt(t, conn)
			out, stderr, _ := spawnHcWithConn(t, bin, args, ctx, env, cwd, conn)
			if !spawnJSONHasField(t, out.String(), `"effort": "`+tc.want+`"`) || !spawnJSONHasField(t, out.String(), `"model": "gpt-shared"`) {
				t.Fatalf("want effort %s from the worker's catalog: %s\n%s", tc.want, out.String(), stderr.String())
			}
			if !reflect.DeepEqual(env, before) {
				t.Fatal("the spawn changed the caller's environment")
			}
		})
	}
}

// The message about an unlisted model names the catalog that was read.
func TestConfigDirCodexUnlistedModelNamesTheCatalog(t *testing.T) {
	folders := map[string]string{"account": "account"}
	if runtime.GOOS != "windows" {
		folders["a\x1b[31mb"] = `a\x1b[31mb`
	}
	for name, shown := range folders {
		t.Run(shown, func(t *testing.T) { codexUnlistedModelLine(t, name, shown) })
	}
}

func codexUnlistedModelLine(t *testing.T, name, shown string) {
	t.Helper()
	cwd, bin, _, env, ctx := hcSpawnFixture(t, "reviewer", "codex")
	writeCodexCatalog(t, filepath.Join(env["HOME"], ".codex"), "gpt-home", "max")
	root := t.TempDir()
	dir := writeCodexCatalog(t, filepath.Join(root, name), "gpt-other", "max")
	rules := append(hcFixtureRules(), coreAccountRule("CODEX_HOME"), fakecli.Rule{Argv: []string{"get", "t7", "--json"}, Stdout: managedCoreRecord("t7", "reviewer", "codex", "idle")})
	if _, err := fakecli.Install(t, bin, "hc", rules); err != nil {
		t.Fatal(err)
	}
	conn := newFakeSpawnRPCConn(rpcHelloSuccess + "\n" + rpcRunSuccess + "\n")
	seedWorkerExitReceipt(t, conn)
	_, stderr, _ := spawnHcWithConn(t, bin, []string{"reviewer", "--config-dir", dir, "--model", "gpt-home", "--effort", "max"}, ctx, env, cwd, conn)
	if want := "codex model gpt-home is not in " + filepath.Join(root, shown, "models_cache.json") + "; effort 'max' clamped to 'xhigh'"; !strings.Contains(stderr.String(), want) || strings.Contains(stderr.String(), "\x1b") {
		t.Fatalf("stderr=%q want %q", stderr.String(), want)
	}
}

// The model cap counts the model the worker's own catalog resolves the
// request to.
func TestWorkerEnvCodexModelCapUsesTheAccountCatalog(t *testing.T) {
	cwd, _, state, env, ctx := hcSpawnFixture(t, "reviewer", "codex")
	env["SOHO_MODEL_CAP"] = "1"
	row := strings.Join([]string{"other", "t8", "codex", "worker", "openai", "0", cwd, "now", "gpt-worker-one", "full"}, "\t")
	writeAccountFile(t, filepath.Join(state, "sX", "agents.tsv"), row+"\n")
	account := env.Clone()
	account["CODEX_HOME"] = writeCodexCatalog(t, filepath.Join(t.TempDir(), "worker"), "gpt-worker-one", "high")
	writeCodexCatalog(t, filepath.Join(env["HOME"], ".codex"), "gpt-home-one", "high")
	for _, tc := range []struct {
		name    string
		catalog platform.Env
		want    int
	}{{"worker's catalog", account, 1}, {"another catalog", env, 0}} {
		t.Run(tc.name, func(t *testing.T) {
			var warnings []string
			chooseSpawnModel("one", core.RoleSettings{ModelSpec: "one"}, ctx, env, tc.catalog, cwd, "codex", "high", func(message string, _ *core.Config, _ platform.Env, _ string) {
				warnings = append(warnings, message)
			})
			if len(warnings) != tc.want || tc.want == 1 && !strings.Contains(warnings[0], "model 'gpt-worker-one' already has 1 live workers") {
				t.Fatalf("warnings=%q, want %d", warnings, tc.want)
			}
		})
	}
}

// TestReuseCodexWorkerOfTheRequestedAccount: the request is compared with an
// idle worker after its model and effort are resolved with the catalog of the
// account it asks for. The two accounts resolve "shared" to different models.
func TestReuseCodexWorkerOfTheRequestedAccount(t *testing.T) {
	for _, tc := range []struct {
		name, lanes, models, recorded string
		workerEnv                     bool
	}{
		{name: "lane, worker.env account", lanes: "on", workerEnv: true, recorded: "medium"},
		{name: "lane list, worker.env account", lanes: "on", models: "absent,shared", workerEnv: true, recorded: "medium"},
		{name: "no lanes, worker.env account", lanes: "off", workerEnv: true, recorded: "medium"},
		{name: "lane, caller's account", lanes: "on", recorded: "high"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cwd, bin, state, env, ctx := hcSpawnFixture(t, "reviewer", "codex")
			env["SOHO_LANES"] = tc.lanes
			set := func(key, value string) {
				ctx.Entries[key] = core.ConfigEntry{Value: value, Source: "project"}
				ctx.Order = append(ctx.Order, key)
			}
			set("lane_review_roles", "reviewer")
			set("lane_review_kind", "codex")
			set("lane_review_panes", "1")
			args := []string{"reviewer", "--reuse", "--effort", "high", "--approvals", "full"}
			if tc.models != "" {
				set("lane_review_models", tc.models)
			} else {
				args = append(args, "--model", "shared")
			}
			model := "gpt-9-shared"
			env["USERPROFILE"] = env["HOME"]
			writeCodexCatalog(t, filepath.Join(env["HOME"], ".codex"), model, "high")
			if tc.workerEnv {
				model = "gpt-5-shared"
				setWorkerEnv(ctx, "CODEX_HOME", writeCodexCatalog(t, filepath.Join(t.TempDir(), "worker"), model, "medium"))
			}
			row := strings.Join([]string{"review", "t7", "codex", "reviewer", "openai", "0", cwd, "now", model, "full", "reviewer", "review", "", "", tc.recorded}, "\t")
			writeAccountFile(t, filepath.Join(state, "sX", "agents.tsv"), row+"\n")
			if _, err := fakecli.Install(t, bin, "hc", []fakecli.Rule{
				{Argv: []string{"get", "t1", "--json"}, Stdout: hcCallerTerminal},
				{Argv: []string{"get", "review", "--json"}, Stdout: `{"address":"t7","state":"live","status":{"state":"idle","app":"codex"}}`},
				{Argv: []string{"ls", "--label", "soho.session=sX", "--json"}, Stdout: `{"terminals":[{"address":"t7","name":"review","state":"live","status":{"state":"idle","app":"codex"}}]}`},
			}); err != nil {
				t.Fatal(err)
			}
			conn := newFakeSpawnRPCConn()
			exit, out, stderr, _ := spawnHcExitWithConn(t, bin, args, ctx, env, cwd, conn)
			if exit != nil || !spawnJSONHasField(t, out.String(), `"reused": true`) || conn.getConnectCount() != 0 {
				t.Fatalf("the idle worker of the same account was not reused: exit=%+v out=%s stderr=%s", exit, out.String(), stderr.String())
			}
		})
	}
}

// TestReuseConfigDirEffortLimitOfTheRecordedAccount covers the live rule for
// the effort of a recorded worker: its own catalog when the row has a
// config_dir, the caller's otherwise.
func TestReuseConfigDirEffortLimitOfTheRecordedAccount(t *testing.T) {
	_, _, _, env, ctx := hcSpawnFixture(t, "reviewer", "codex")
	env["SOHO_EFFORT_CODEX"] = "max"
	env["CODEX_HOME"] = writeCodexCatalog(t, filepath.Join(t.TempDir(), "caller"), "gpt-shared", "high")
	dir := writeCodexCatalog(t, filepath.Join(t.TempDir(), "worker"), "gpt-shared", "medium")
	row := make([]string, configDirColumn+1)
	row[2], row[8] = "codex", "gpt-shared"
	for marker, want := range map[string]string{"": "high", configDirPrefix + dir: "medium", "config-dir:v9:" + dir: "high"} {
		row[configDirColumn] = marker
		if got := legacyLaneSessionEffort("reviewer", "", "codex", 0, ctx, env, t.TempDir(), "gpt-shared", row); got != want {
			t.Errorf("marker %q: effort=%s want %s", marker, got, want)
		}
	}
}

// TestTrustCodexRootReadsTheWorkerHome: without HOME the worker's home is
// USERPROFILE, here the repository itself, so the root is refused although the
// caller's home is another folder.
func TestTrustCodexRootReadsTheWorkerHome(t *testing.T) {
	base, env := trustTestEnv(t)
	repo := trustRepo(t, base, "repo")
	ctx := &core.Config{Entries: map[string]core.ConfigEntry{}}
	env["SOHO_TRUST_CWD"], env["SOHO_NOWRITE"], env["USERPROFILE"] = "on", "1", repo
	stubCodexHelp(t, false)
	args := func(o spawnOptions) string {
		o.name, o.role, o.cwd, o.kind, o.approvals, o.mcp = "w", "worker", repo, "codex", "auto", "inherit"
		old := platform.Stderr
		platform.Stderr = &strings.Builder{}
		defer func() { platform.Stderr = old }()
		_, argv := freshSpawnArgs(o, "", "codex", ctx, env, repo, core.RoleSettings{Kind: "codex"}, false)
		return strings.Join(argv, " ")
	}
	if got := args(spawnOptions{}); !strings.Contains(got, "trust_level='trusted'") {
		t.Fatalf("control: the root is not trusted: %s", got)
	}
	if got := args(spawnOptions{envDrop: []string{"HOME"}}); strings.Contains(got, "trust_level") {
		t.Fatalf("the worker's own home was trusted: %s", got)
	}
	// A dropped PATH does not take git away from soho.
	if got := args(spawnOptions{envDrop: []string{"PATH"}}); !strings.Contains(got, "trust_level='trusted'") {
		t.Fatalf("--env-drop PATH stopped the root probe: %s", got)
	}
}

// TestWorkerEnvCodexMcpListOfTheAccount: the MCP listing runs with the codex
// home the launch sends; the caller's own is not sent on native Core.
func TestWorkerEnvCodexMcpListOfTheAccount(t *testing.T) {
	root := t.TempDir()
	bin := filepath.Join(root, "bin")
	if err := os.MkdirAll(bin, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := fakecli.InstallWithOptions(t, bin, "codex", []fakecli.Rule{{Argv: []string{"mcp", "list", "--json"}, Stdout: "[]\n"}}, fakecli.InstallOptions{CaptureEnv: []string{"CODEX_HOME"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := fakecli.Install(t, bin, "hc", []fakecli.Rule{coreAccountRule("CODEX_HOME")}); err != nil {
		t.Fatal(err)
	}
	stubCodexHelp(t, false)
	env := platform.Env{"PATH": bin, "HOME": root, "USERPROFILE": root, "SOHO_TRANSPORT": "hc", "SOHO_TRUST_CWD": "off", "SOHO_NOWRITE": "1", "SOHO_FAKECLI_CONFIG": bin, "CODEX_HOME": "/caller"}
	ctx := &core.Config{Entries: map[string]core.ConfigEntry{}}
	for _, workerEnv := range []map[string]string{nil, {"CODEX_HOME": "/worker"}} {
		o := spawnOptions{name: "w", role: "worker", cwd: root, kind: "codex", approvals: "auto", mcp: "none", workerEnv: workerEnv}
		freshSpawnArgs(o, "", "codex", ctx, env, root, core.RoleSettings{Kind: "codex"}, false)
	}
	calls, err := fakecli.ReadCalls(filepath.Join(bin, "codex.calls.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	if len(calls) != 2 || calls[0].Env["CODEX_HOME"] != "" || calls[1].Env["CODEX_HOME"] != "/worker" {
		t.Fatalf("listings=%+v, want one without CODEX_HOME and one with /worker", calls)
	}
}

// TestSpawnLoginShellCodexAccount: through the login shell the shell profile
// sets the caller's CODEX_HOME again, so the model, the effort limit and the
// MCP arguments come from that account and one line says so. Every case where
// the account is known has no line. Each account has its own model, top effort
// and MCP server.
func TestSpawnLoginShellCodexAccount(t *testing.T) {
	skipLoginShellOnWindows(t)
	type account struct{ model, effort, server string }
	callerAccount := account{"gpt-9-shared", "max", "callersrv"}
	homeAccount := account{"gpt-5-shared", "high", "homesrv"}
	sentAccount := account{"gpt-7-shared", "medium", "sentsrv"}
	const noteHead = "spawn: codex account: soho reads "
	for _, tc := range []struct {
		name, general, codex string
		noCaller, sent, flag bool
		drop                 []string
		want                 account
		noteKey              string
	}{
		{name: "general on", general: "on", want: callerAccount, noteKey: "login_shell"},
		{name: "codex on", codex: "on", want: callerAccount, noteKey: "login_shell.codex"},
		{name: "off", general: "off", want: homeAccount},
		{name: "codex off over general on", general: "on", codex: "off", want: homeAccount},
		{name: "worker.env sends it", general: "on", sent: true, want: sentAccount},
		{name: "config_dir sends it", general: "on", flag: true, want: sentAccount},
		{name: "dropped", general: "on", drop: []string{"CODEX_HOME"}, want: homeAccount},
		{name: "HOME and CODEX_HOME dropped", general: "on", drop: []string{"HOME", "CODEX_HOME"}, want: homeAccount},
		{name: "caller without the variable", general: "on", noCaller: true, want: homeAccount},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cwd, bin, _, env, ctx := hcSpawnFixture(t, "reviewer", "codex")
			root, home := t.TempDir(), env["HOME"]
			t.Cleanup(platform.SetCurrentUserHomeForTest(func() (string, error) { return home, nil }))
			folders := map[string]account{filepath.Join(root, "caller"): callerAccount, filepath.Join(home, ".codex"): homeAccount, filepath.Join(root, "sent"): sentAccount}
			// The real PATH lookup is not needed: the script uses only builtins.
			script := "#!/bin/sh\ncase \"$*\" in *'mcp list'*) ;; *) exit 0;; esac\ncase \"$CODEX_HOME\" in\n"
			for folder, a := range folders {
				writeCodexCatalog(t, folder, a.model, a.effort)
				pattern := "'" + folder + "'"
				if a == homeAccount {
					pattern = "''"
				}
				script += pattern + `) echo '[{"name":"` + a.server + `","enabled":true}]';;` + "\n"
			}
			codex := filepath.Join(bin, "codex")
			if err := os.Remove(codex); err != nil {
				t.Fatal(err)
			}
			writeAccountFile(t, codex, script+"esac\n")
			if err := os.Chmod(codex, 0o700); err != nil {
				t.Fatal(err)
			}
			env["SHELL"] = "/bin/sh"
			if tc.general != "" {
				env["SOHO_LOGIN_SHELL"] = tc.general
			}
			if tc.codex != "" {
				env["SOHO_LOGIN_SHELL_CODEX"] = tc.codex
			}
			if !tc.noCaller {
				env["CODEX_HOME"] = filepath.Join(root, "caller")
			}
			args := []string{"reviewer", "--fresh", "--model", "shared", "--effort", "max", "--mcp", "none"}
			if tc.sent {
				setWorkerEnv(ctx, "CODEX_HOME", filepath.Join(root, "sent"))
			}
			if tc.flag {
				args = append(args, "--config-dir", filepath.Join(root, "sent"))
			}
			for _, name := range tc.drop {
				args = append(args, "--env-drop", name)
			}
			rules := append(hcFixtureRules(), coreAccountRule("CODEX_HOME"), fakecli.Rule{Argv: []string{"get", "t7", "--json"}, Stdout: managedCoreRecord("t7", "reviewer", "codex", "idle")})
			if _, err := fakecli.Install(t, bin, "hc", rules); err != nil {
				t.Fatal(err)
			}
			conn := newFakeSpawnRPCConn(rpcHelloSuccess + "\n" + rpcRunSuccess + "\n")
			seedWorkerExitReceipt(t, conn)
			out, stderr, _ := spawnHcWithConn(t, bin, args, ctx, env, cwd, conn)
			if !spawnJSONHasField(t, out.String(), `"model": "`+tc.want.model+`"`) {
				t.Errorf("model: want %s: %s", tc.want.model, out)
			}
			if !spawnJSONHasField(t, out.String(), `"effort": "`+tc.want.effort+`"`) {
				t.Errorf("effort: want %s: %s", tc.want.effort, out)
			}
			_, params := parseTerminalRunReq(t, conn.getWritten())
			argv := strings.Join(runArgv(t, params), " ")
			if !strings.Contains(argv, "mcp_servers."+tc.want.server+".enabled=false") || strings.Count(argv, "mcp_servers.") != 1 {
				t.Errorf("MCP arguments: want only %s off: %s", tc.want.server, argv)
			}
			wantNote := ""
			if tc.noteKey != "" {
				wantNote = noteHead + env["CODEX_HOME"] + " for 'reviewer'; " + tc.noteKey + "=on: the shell profile decides, and one that does not set CODEX_HOME to this folder makes the worker read another one\n"
			}
			if got := strings.Count(stderr.String(), noteHead); wantNote == "" && got != 0 || wantNote != "" && (got != 1 || !strings.Contains(stderr.String(), wantNote)) {
				t.Errorf("note: want %q once: %s", wantNote, stderr)
			}
		})
	}
}

// TestTrustCodexRootWithoutHome: --env-drop HOME keeps the trust argument. The
// home of the operating system's user then decides which roots are refused.
func TestTrustCodexRootWithoutHome(t *testing.T) {
	for _, tc := range []struct {
		name     string
		drop     []string
		userHome string // "" is an operating system without a home for the user
		trusted  bool
	}{
		{"HOME dropped", []string{"HOME"}, "home", true},
		{"HOME and CODEX_HOME dropped", []string{"HOME", "CODEX_HOME"}, "home", true},
		{"the root is the user's home", []string{"HOME"}, "repo", false},
		{"no home at all", []string{"HOME"}, "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			base, env := trustTestEnv(t)
			repo := trustRepo(t, base, "repo")
			delete(env, "USERPROFILE")
			env["SOHO_TRUST_CWD"], env["SOHO_NOWRITE"], env["CODEX_HOME"] = "on", "1", filepath.Join(base, "account")
			t.Cleanup(platform.SetCurrentUserHomeForTest(func() (string, error) {
				if tc.userHome == "" {
					return "", os.ErrNotExist
				}
				return filepath.Join(base, tc.userHome), nil
			}))
			stubCodexHelp(t, false)
			old, stderr := platform.Stderr, &strings.Builder{}
			platform.Stderr = stderr
			defer func() { platform.Stderr = old }()
			o := spawnOptions{name: "w", role: "worker", cwd: repo, kind: "codex", approvals: "auto", mcp: "inherit", envDrop: tc.drop}
			_, argv := freshSpawnArgs(o, "", "codex", &core.Config{Entries: map[string]core.ConfigEntry{}}, env, repo, core.RoleSettings{Kind: "codex"}, false)
			trusted := strings.Contains(strings.Join(argv, " "), "trust_level='trusted'")
			if trusted != tc.trusted || strings.Contains(stderr.String(), "trust_cwd:") == tc.trusted {
				t.Fatalf("trusted=%v want %v: %s", trusted, tc.trusted, stderr)
			}
		})
	}
}

// TestWorkerEnvGrokHooksReadTheAccount: the hook warning follows the grok
// configuration of the worker.
func TestWorkerEnvGrokHooksReadTheAccount(t *testing.T) {
	root := t.TempDir()
	home, worker := filepath.Join(root, "home"), filepath.Join(root, "worker")
	writeAccountFile(t, filepath.Join(home, ".claude", "settings.json"), `{"hooks":{"Stop":[{"hooks":[{"type":"command","command":"x"}]}]}}`)
	writeAccountFile(t, filepath.Join(worker, "config.toml"), "[compat.claude]\nhooks = false\n")
	env := platform.Env{"HOME": home, "USERPROFILE": home, "PATH": root, "HERDR_ENV": "1", "HERDR_WORKSPACE_ID": "ws", "SOHO_DIR": filepath.Join(root, "state"), "SOHO_NOWRITE": "1"}
	// The once-per-session gate is not the subject; the message is.
	oldOnce := warnOnce
	warnOnce = func(_, message string, ctx *core.Config, env platform.Env, _ string, _ bool, warn func(string, *core.Config, platform.Env, string)) {
		warn(message, ctx, env, "spawn")
	}
	t.Cleanup(func() { warnOnce = oldOnce })
	ctx := &core.Config{Entries: map[string]core.ConfigEntry{}}
	for _, tc := range []struct {
		name      string
		workerEnv map[string]string
		want      bool
	}{{"caller's account", nil, true}, {"worker's account turns them off", map[string]string{"GROK_HOME": worker}, false}} {
		t.Run(tc.name, func(t *testing.T) {
			old, stderr := platform.Stderr, &strings.Builder{}
			platform.Stderr = stderr
			defer func() { platform.Stderr = old }()
			o := spawnOptions{name: "w", role: "worker", cwd: root, kind: "grok", approvals: "auto", mcp: "inherit", workerEnv: tc.workerEnv}
			freshSpawnArgs(o, "", "grok", ctx, env, root, core.RoleSettings{Kind: "grok"}, false)
			if got := strings.Contains(stderr.String(), kinds.GrokClaudeHooksWarningText); got != tc.want {
				t.Fatalf("warned=%v want %v: %s", got, tc.want, stderr)
			}
		})
	}
}

// TestWorkerEnvGrokProbeSendsOnlyTheChannels: the backend merges the request
// over the environment Core has, so the caller's variables stay out of it.
func TestWorkerEnvGrokProbeSendsOnlyTheChannels(t *testing.T) {
	for _, tc := range []struct {
		name string
		want map[string]string
	}{{"no channel", nil}, {"worker.env", map[string]string{"GROK_HOME": "/worker-profile"}}} {
		t.Run(tc.name, func(t *testing.T) {
			cwd, bin, _, env, ctx := hcSpawnFixture(t, "implementer", "grok")
			env["ONLY_THE_CALLER"] = "caller"
			for name, value := range tc.want {
				setWorkerEnv(ctx, name, value)
			}
			rules := append(hcFixtureRules(), fakecli.Rule{Argv: []string{"get", "t7", "--json"}, Stdout: managedCoreRecord("t7", "implementer", "grok", "idle")})
			if _, err := fakecli.Install(t, bin, "hc", rules); err != nil {
				t.Fatal(err)
			}
			callerGrokListing(t, bin, "custom/x")
			var requests []transport.WorkerExecRequest
			old := grokWorkerExec
			grokWorkerExec = func(_ context.Context, _ transport.WorkerExec, req transport.WorkerExecRequest, _ transport.Call) transport.Reply[transport.WorkerExecResult] {
				requests = append(requests, req)
				return transport.Reply[transport.WorkerExecResult]{Err: &transport.Failure{Kind: transport.FailureUnavailable}}
			}
			t.Cleanup(func() { grokWorkerExec = old })
			conn := newFakeSpawnRPCConn(rpcHelloSuccess + "\n" + rpcRunSuccess + "\n")
			seedWorkerExitReceipt(t, conn)
			spawnHcWithConn(t, bin, []string{"implementer", "--model", "custom/x", "--effort", "xhigh"}, ctx, env, cwd, conn)
			if len(requests) != 1 || len(requests[0].Env) != len(tc.want) || len(tc.want) != 0 && !reflect.DeepEqual(requests[0].Env, tc.want) {
				t.Fatalf("requests=%d, want one with exactly %v", len(requests), tc.want)
			}
		})
	}
}

// TestWorkerEnvOpenCodeStartReadsTheAccount: the model check after the start
// reads the session database of the worker and names its recents file.
func TestWorkerEnvOpenCodeStartReadsTheAccount(t *testing.T) {
	cwd, bin, _, env, ctx := hcSpawnFixture(t, "worker", "opencode")
	root := t.TempDir()
	callerDB := filepath.Join(root, "caller", "opencode", "opencode.db")
	workerDB := filepath.Join(root, "worker", "opencode", "opencode.db")
	env["XDG_DATA_HOME"], env["XDG_STATE_HOME"] = filepath.Join(root, "caller"), filepath.Join(root, "caller-state")
	setWorkerEnv(ctx, "XDG_DATA_HOME", filepath.Join(root, "worker"))
	setWorkerEnv(ctx, "XDG_STATE_HOME", filepath.Join(root, "worker-state"))
	row := func(id string) string { return `{"id":"` + id + `","providerID":"testprovider"}` + "\n" }
	if _, err := fakecli.Install(t, bin, "sqlite3", []fakecli.Rule{
		{Argv: []string{"-readonly", callerDB}, ArgvPrefix: true, Stdout: row("test-model")},
		{Argv: []string{"-readonly", workerDB}, ArgvPrefix: true, Stdout: row("other-model")},
	}); err != nil {
		t.Fatal(err)
	}
	rules := append(hcFixtureRules(),
		fakecli.Rule{Argv: []string{"get", "t7", "--json"}, ArgvPrefix: true, Stdout: opencodeWorkerRecord("idle")},
		fakecli.Rule{Argv: []string{"read", "t7", "--lines", "0"}, ArgvPrefix: true, Stdout: `{"text":"/repo  3.2K (1%)  ctrl+p commands\n","complete":true}`},
		fakecli.Rule{Argv: []string{"kill", "t7"}, ArgvPrefix: true, Stdout: "{}\n"},
	)
	if _, err := fakecli.Install(t, bin, "hc", rules); err != nil {
		t.Fatal(err)
	}
	conn := newFakeSpawnRPCConn(rpcHelloSuccess + "\n" + rpcRunSuccess + "\n")
	seedWorkerExitReceipt(t, conn)
	exit, out, stderr, _ := spawnHcExitWithConn(t, bin, []string{"worker", "--model", "testprovider/test-model"}, ctx, env, cwd, conn)
	if exit == nil || exit.Code != 7 {
		t.Fatalf("the worker's database names another model, want exit 7: exit=%+v out=%s stderr=%s", exit, out, stderr)
	}
	recents := filepath.Join(root, "worker-state", "opencode", "model.json")
	if !strings.Contains(stderr.String(), "opened model 'testprovider/other-model'") || !strings.Contains(stderr.String(), recents) {
		t.Fatalf("stderr does not name the worker's model and recents file %s: %s", recents, stderr)
	}
}

// TestWorkerEnvOpenCodeUnreadableNamesTheAccount: the unverified warning
// names the database of the worker.
func TestWorkerEnvOpenCodeUnreadableNamesTheAccount(t *testing.T) {
	skipUnlessWorkerExitSupervisorBuilt(t)
	f := newSQLiteHcSubprocessFixture(t, sqliteChildHoldMS, sqliteSubprocessRow)
	setWorkerEnv(f.ctx, "XDG_DATA_HOME", f.env["XDG_DATA_HOME"])
	f.env["XDG_DATA_HOME"] = filepath.Join(t.TempDir(), "caller")
	exit, _, _, stderr, _ := runSQLiteHcSubprocess(t, f)
	if exit != nil || !strings.Contains(stderr, "could not read the effective model") || !strings.Contains(stderr, f.dbPath) {
		t.Fatalf("exit=%+v; stderr does not name %s: %s", exit, f.dbPath, stderr)
	}
}

// TestWorkerEnvDropComparesLikeTheFinalFilter: a name in another case removes
// nothing on Unix, and the same variable on Windows.
func TestWorkerEnvDropComparesLikeTheFinalFilter(t *testing.T) {
	for _, tc := range []struct {
		goos, name string
		want       bool
	}{
		{"linux", "HOME", true}, {"linux", "home", false}, {"darwin", "home", false},
		{"win32", "home", true}, {"win32", "HOMEDRIVE", false},
	} {
		if got := envDropRemoves([]string{tc.name}, "HOME", tc.goos); got != tc.want {
			t.Errorf("%s: --env-drop %s removes HOME=%v, want %v", tc.goos, tc.name, got, tc.want)
		}
	}
	env := platform.Env{"HOME": "/caller", "PATH": "/bin", "KEEP": "1"}
	o := &spawnOptions{envDrop: []string{"HOME", "PATH"}}
	if got := workerLaunchEnv(o, "claude", env); !reflect.DeepEqual(got, platform.Env{"PATH": "/bin", "KEEP": "1"}) {
		t.Fatalf("drop HOME and PATH: %v", got)
	}
}

// TestSpawnHcClaudeTrustEnvDropOtherCaseKeepsTheAccount runs the seed with
// --env-drop home: HOME stays, and so does the file it selects.
func TestSpawnHcClaudeTrustEnvDropOtherCaseKeepsTheAccount(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("--env-drop requires native Core on macOS or Linux")
	}
	f := newHcClaudeTrustFixture(t)
	f.env["USERPROFILE"] = f.callerDir
	setWorkerEnv(f.ctx, "CLAUDE_CONFIG_DIR", f.workerDir)
	_, stderr, _ := f.run(t, "--fresh", "--env-drop", "home", "--env-drop", "claude_config_dir")
	assertClaudeTrustFileSeeded(t, f.workerFile, f.root)
	for _, path := range []string{f.homeFile, f.callerFile} {
		assertClaudeTrustFileUnchanged(t, path)
	}
	f = newHcClaudeTrustFixture(t)
	f.env["USERPROFILE"] = f.callerDir
	_, stderr, _ = f.run(t, "--fresh", "--env-drop", "home")
	assertClaudeTrustFileSeeded(t, f.homeFile, f.root)
	if want := claudeTrustLine(f.root, f.homeFile, "reviewer"); !strings.Contains(stderr, want) {
		t.Fatalf("stderr=%q want %q", stderr, want)
	}
}

// TestConfigDirCodexHelpAnswerIsPerAccount: one account's answer never serves
// another, and each account is asked once.
func TestConfigDirCodexHelpAnswerIsPerAccount(t *testing.T) {
	stubCodexHelp(t, false)
	var asked []string
	codexHelp = func(env platform.Env, _ string) platform.RunResult {
		asked = append(asked, env.Get("CODEX_HOME"))
		code, help := 0, "old codex"
		if env.Get("CODEX_HOME") == "/new" {
			help = "Usage: codex --no-daemon"
		}
		return platform.RunResult{Status: &code, Stdout: help}
	}
	for range 2 {
		for home, want := range map[string]bool{"": false, "/new": true, "/old": false} {
			if got := CodexSupportsNoDaemon(platform.Env{"CODEX_HOME": home}, ""); got != want {
				t.Errorf("account %q: %v, want %v", home, got, want)
			}
		}
	}
	slices.Sort(asked)
	if !slices.Equal(asked, []string{"", "/new", "/old"}) {
		t.Fatalf("asked %q, want each account once", asked)
	}
}

// TestConfigDirLiveWorkerEnv: the recorded folder wins over the caller's, and
// nothing else changes.
func TestConfigDirLiveWorkerEnv(t *testing.T) {
	env := platform.Env{"CODEX_HOME": "/caller", "CLAUDE_CONFIG_DIR": "/caller-claude", "HOME": "/home"}
	row := make([]string, configDirColumn+1)
	row[configDirColumn] = configDirPrefix + filepath.Join(t.TempDir(), "worker")
	dir := strings.TrimPrefix(row[configDirColumn], configDirPrefix)
	for _, tc := range []struct {
		kind string
		row  []string
		want platform.Env
	}{
		{"codex", row, platform.Env{"CODEX_HOME": dir, "CLAUDE_CONFIG_DIR": "/caller-claude", "HOME": "/home"}},
		{"claude", row, platform.Env{"CODEX_HOME": "/caller", "CLAUDE_CONFIG_DIR": dir, "HOME": "/home"}},
		{"pi", row, env},
		{"codex", row[:configDirColumn], env},
	} {
		if got := LiveWorkerEnv(env, tc.kind, tc.row); !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%s: %v, want %v", tc.kind, got, tc.want)
		}
	}
	if env["CODEX_HOME"] != "/caller" {
		t.Fatal("the caller's environment changed")
	}
}

// TestCodexLoginShellNoteGuards: the admission check of a reopen prints no
// line, because the launch after it does; another kind has none; and the folder
// reaches the terminal escaped.
func TestCodexLoginShellNoteGuards(t *testing.T) {
	root := t.TempDir()
	stubCodexHelp(t, false)
	env := platform.Env{"PATH": root, "HOME": root, "USERPROFILE": root, "SOHO_TRANSPORT": "hc", "SOHO_TRUST_CWD": "off", "SOHO_NOWRITE": "1", "CODEX_HOME": "/caller\x1b[31m", "CLAUDE_CONFIG_DIR": "/caller-claude"}
	stderrOf := func(run func(o spawnOptions)) string {
		var stderr bytes.Buffer
		old := platform.Stderr
		platform.Stderr = &stderr
		defer func() { platform.Stderr = old }()
		run(spawnOptions{name: "w", role: "worker", cwd: root, approvals: "auto", loginShell: "/bin/sh"})
		return stderr.String()
	}
	launch := func(admissionOnly bool) string {
		return stderrOf(func(o spawnOptions) {
			o.kind = "codex"
			freshSpawnArgs(o, "", "codex", &core.Config{Entries: map[string]core.ConfigEntry{}}, env, root, core.RoleSettings{Kind: "codex"}, admissionOnly)
		})
	}
	const head = "spawn: codex account: soho reads "
	if got := launch(false); strings.Count(got, head) != 1 || strings.Contains(got, "\x1b") {
		t.Errorf("launch stderr=%q, want one line without a raw control character", got)
	}
	if got := launch(true); strings.Contains(got, head) {
		t.Errorf("admission stderr=%q, want no line", got)
	}
	if got := stderrOf(func(o spawnOptions) { noteCodexLoginShellAccount(&o, "claude", env) }); got != "" {
		t.Errorf("claude stderr=%q, want no line", got)
	}
}
