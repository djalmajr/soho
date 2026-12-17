package spawn

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/kinds"
	"github.com/djalmajr/soho/internal/launchprofile"
	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/testutil/fakecli"
)

// fxReadyRecord is the get answer of a started fx worker: the app's own
// observed identity (status.app fx), reported and live, carrying the fx
// launch-profile label the backend qualifies readiness on.
const fxReadyRecord = `{"address":"t7","state":"live","reported":true,"labels":{"soho.launch_profile":"fx-native-v1"},"status":{"state":"idle","app":"fx"}}`

// TestSpawnHcFxNativeLaunch: a native fx spawn issues exactly one
// terminal.run with the fresh Core exec, the selected cwd, the profile
// label, the pinned flag pairs and (under mcp=none) the private FX_HOME as
// the only added child-environment override.
func TestSpawnHcFxNativeLaunch(t *testing.T) {
	for _, tc := range []struct {
		name         string
		argv         []string
		configure    func(ctx *core.Config)
		configureEnv func(env platform.Env)
		wantFx       []string
		wantEnv      func(state, worker string) map[string]any
	}{
		{"inherit", []string{"fx", "--model", "vercel/gpt-5", "--effort", "high", "--approvals", "auto"}, nil, nil,
			[]string{"--permission-mode", "auto", "--provider", "gateway", "--model", "vercel/gpt-5", "--effort", "high"},
			func(state, _ string) map[string]any {
				return map[string]any{"SOHO_TRANSPORT": "hc", "SOHO_REGISTRY_DIR": filepath.Join(state, "sX"), "SOHO_AGENT": "fx"}
			}},
		{"mcp none", []string{"fx", "--model", "vercel/gpt-5", "--effort", "high", "--approvals", "auto", "--mcp", "none"}, nil, nil,
			[]string{"--permission-mode", "auto", "--provider", "gateway", "--model", "vercel/gpt-5", "--effort", "high"},
			func(state, _ string) map[string]any {
				// FX_HOME is checked separately: the leaf carries a
				// per-launch random suffix.
				return map[string]any{"SOHO_TRANSPORT": "hc", "SOHO_REGISTRY_DIR": filepath.Join(state, "sX"), "SOHO_AGENT": "fx"}
			}},
		// E2: a --provider in args.fx wins; the generated gateway pair is
		// not added, so the argv carries exactly one --provider.
		{"user provider wins", []string{"fx", "--model", "vercel/gpt-5", "--effort", "high", "--approvals", "auto"},
			func(ctx *core.Config) {
				ctx.Entries["args_fx"] = core.ConfigEntry{Value: "--provider codex", Source: "project"}
			}, nil,
			[]string{"--permission-mode", "auto", "--model", "vercel/gpt-5", "--effort", "high", "--provider", "codex"},
			func(state, _ string) map[string]any {
				return map[string]any{"SOHO_TRANSPORT": "hc", "SOHO_REGISTRY_DIR": filepath.Join(state, "sX"), "SOHO_AGENT": "fx"}
			}},
		// F1: a --provider in the role args alone wins the same way.
		{"role provider wins", []string{"fx", "--model", "vercel/gpt-5", "--effort", "high", "--approvals", "auto"},
			func(ctx *core.Config) {
				ctx.Entries["role_fx_args"] = core.ConfigEntry{Value: "--provider codex", Source: "project"}
			}, nil,
			[]string{"--permission-mode", "auto", "--model", "vercel/gpt-5", "--effort", "high", "--provider", "codex"},
			func(state, _ string) map[string]any {
				return map[string]any{"SOHO_TRANSPORT": "hc", "SOHO_REGISTRY_DIR": filepath.Join(state, "sX"), "SOHO_AGENT": "fx"}
			}},
		// F1: a --provider in the lane args alone wins the same way.
		{"lane provider wins", []string{"fx", "--model", "vercel/gpt-5", "--effort", "high", "--approvals", "auto"},
			func(ctx *core.Config) {
				ctx.Entries["lane_build_roles"] = core.ConfigEntry{Value: "fx", Source: "project"}
				ctx.Entries["lane_build_kind"] = core.ConfigEntry{Value: "fx", Source: "project"}
				ctx.Entries["lane_build_args"] = core.ConfigEntry{Value: "--provider codex", Source: "project"}
				ctx.Entries["lane_build_panes"] = core.ConfigEntry{Value: "1", Source: "project"}
				ctx.Order = append(ctx.Order, "lane_build_roles", "lane_build_kind", "lane_build_args", "lane_build_panes")
			},
			func(env platform.Env) { env["SOHO_LANES"] = "on" },
			[]string{"--permission-mode", "auto", "--model", "vercel/gpt-5", "--effort", "high", "--provider", "codex"},
			func(state, _ string) map[string]any {
				return map[string]any{"SOHO_TRANSPORT": "hc", "SOHO_REGISTRY_DIR": filepath.Join(state, "sX"), "SOHO_AGENT": "fx"}
			}},
		// F1: a --provider in the CLI native args alone wins the same way.
		{"cli provider wins", []string{"fx", "--model", "vercel/gpt-5", "--effort", "high", "--approvals", "auto", "--", "--provider", "codex"}, nil, nil,
			[]string{"--permission-mode", "auto", "--model", "vercel/gpt-5", "--effort", "high", "--provider", "codex"},
			func(state, _ string) map[string]any {
				return map[string]any{"SOHO_TRANSPORT": "hc", "SOHO_REGISTRY_DIR": filepath.Join(state, "sX"), "SOHO_AGENT": "fx"}
			}},
		// E3: with no model, no --provider is added.
		{"no model adds no provider", []string{"fx", "--approvals", "auto"}, nil, nil,
			[]string{"--permission-mode", "auto"},
			func(state, _ string) map[string]any {
				return map[string]any{"SOHO_TRANSPORT": "hc", "SOHO_REGISTRY_DIR": filepath.Join(state, "sX"), "SOHO_AGENT": "fx"}
			}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cwd, bin, state, env, ctx := hcSpawnFixture(t, "fx", "fx")
			if tc.configure != nil {
				tc.configure(ctx)
			}
			if tc.configureEnv != nil {
				tc.configureEnv(env)
			}
			if runtime.GOOS == "windows" {
				env["PATHEXT"] = ".exe"
			}
			rules := append(hcFixtureRules(), fakecli.Rule{Argv: []string{"get", "t7", "--json"}, Stdout: fxReadyRecord})
			// The two gateway-pinned subtests run the Core key probe
			// (piKeyProbeCore) before launch: answer it with the
			// present exit so the probe is deterministic and its exact
			// argv shape is what assertHcOnlyReads admits (review F1,
			// correction decision 4).
			if tc.name == "inherit" || tc.name == "mcp none" {
				rules = append(rules, fxCoreProbeRule785(0))
			}
			if _, err := fakecli.Install(t, bin, "hc", rules); err != nil {
				t.Fatal(err)
			}
			conn := newFakeSpawnRPCConn(rpcHelloSuccess + "\n" + rpcRunSuccess + "\n")
			out, _, calls := spawnHcWithConn(t, bin, tc.argv, ctx, env, cwd, conn)
			assertHcOnlyReads(t, bin, calls)

			_, params := parseTerminalRunReq(t, conn.getWritten())
			if params["cwd"] != cwd {
				t.Fatalf("cwd=%v, want %s", params["cwd"], cwd)
			}
			labels, _ := params["labels"].(map[string]any)
			if labels["soho.launch_profile"] != kinds.FxNativeProfile {
				t.Fatalf("labels=%v, want the fx profile label", labels)
			}
			envGot, _ := params["env"].(map[string]any)
			fxHome := ""
			if tc.name == "mcp none" {
				fxHome, _ = envGot["FX_HOME"].(string)
				delete(envGot, "FX_HOME")
			}
			if want := tc.wantEnv(state, "fx"); !reflect.DeepEqual(envGot, want) {
				t.Fatalf("env=%v, want exactly %v (plus FX_HOME under mcp=none)", envGot, want)
			}
			exe := filepath.Join(bin, "fx")
			if runtime.GOOS == "windows" {
				exe += ".exe"
			}
			wantArgv := append([]string{exe}, tc.wantFx...)
			got := hcRunArgv(t, conn)
			if strings.Join(got, "\x00") != strings.Join(wantArgv, "\x00") {
				t.Fatalf("argv=%q, want %q", got, wantArgv)
			}
			if !spawnJSONHasField(t, out.String(), `"status": "ready"`) {
				t.Fatalf("unexpected spawn result: %s", out.String())
			}
			f := rosterRow(t, state, "sX")
			if f[0] != "fx" || f[1] != "t7" || f[2] != "fx" {
				t.Fatalf("roster row %v, want the fx worker at t7", f)
			}
			root := filepath.Join(state, "sX", "fx-home")
			if tc.name == "mcp none" {
				if !strings.HasPrefix(fxHome, root+string(filepath.Separator)+"fx.") {
					t.Fatalf("FX_HOME=%q, want a fresh directory under %s named after the worker", fxHome, root)
				}
				info, err := os.Stat(fxHome)
				if err != nil || !info.IsDir() {
					t.Fatalf("private fx home %s: info=%v err=%v", fxHome, info, err)
				}
				if runtime.GOOS != "windows" && info.Mode().Perm() != 0o700 {
					// Windows Mode().Perm() reports the Unix shape of the
					// single read-only bit, so no Windows mode value can
					// establish owner-only permission (that guarantee would
					// live in the ACL, which this test does not read): the
					// private 0700 mode is proven on the Unix platforms,
					// while the fresh, empty layer and the containment
					// check above apply on every platform.
					t.Fatalf("private fx home %s: mode=%v, want 0700", fxHome, info.Mode().Perm())
				}
				if entries, err := os.ReadDir(fxHome); err != nil || len(entries) != 0 {
					t.Fatalf("private fx home %s is not a pristine layer: entries=%v err=%v", fxHome, entries, err)
				}
			} else if _, err := os.Stat(root); !os.IsNotExist(err) {
				t.Fatalf("mcp=inherit created %s", root)
			}
		})
	}
}

// TestSpawnHcFxRefusals: every unsupported request refuses with a clear
// nonzero result before terminal.run, before a pane and before the worker
// roster changes; the fake hc saw reads only.
func TestSpawnHcFxRefusals(t *testing.T) {
	for _, tc := range []struct {
		name    string
		argv    []string
		prepare func(t *testing.T, cwd string)
		legacy  bool
		contain string
	}{
		{name: "legacy transport", argv: []string{"fx"}, legacy: true, contain: "require native Core"},
		{name: "mcp list", argv: []string{"fx", "--mcp", "docs"}, contain: "cannot limit its MCP servers"},
		{
			name: "project mcp file with mcp none", argv: []string{"fx", "--mcp", "none"},
			prepare: func(t *testing.T, cwd string) {
				if err := os.WriteFile(filepath.Join(cwd, ".mcp.json"), []byte(`{"servers":{}}`), 0o600); err != nil {
					t.Fatal(err)
				}
			},
			contain: ".mcp.json",
		},
		{name: "add-dir with mcp none", argv: []string{"fx", "--mcp", "none", "--", "--add-dir", "/tmp/extra"}, contain: "--add-dir"},
		{name: "edits tier", argv: []string{"fx", "--approvals", "edits"}, contain: "no edits approval mode"},
		{name: "positional prompt", argv: []string{"fx", "--", "--", "fix the tests"}, contain: "no positional arguments"},
		{name: "unknown flag", argv: []string{"fx", "--", "--nope"}, contain: "does not accept native arg"},
		{name: "help flag", argv: []string{"fx", "--", "--help"}, contain: "prints and exits"},
		{name: "version flag", argv: []string{"fx", "--", "--version"}, contain: "prints and exits"},
		{name: "resume flag", argv: []string{"fx", "--", "-c"}, contain: "resume an earlier session"},
		{name: "second permission mode", argv: []string{"fx", "--approvals", "auto", "--", "--ask"}, contain: "second permission mode"},
		{name: "duplicate model", argv: []string{"fx", "--model", "a/b", "--", "--model", "c/d"}, contain: "may appear only once"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cwd, bin, state, env, ctx := hcSpawnFixture(t, "fx", "fx")
			if runtime.GOOS == "windows" {
				env["PATHEXT"] = ".exe"
			}
			if tc.prepare != nil {
				tc.prepare(t, cwd)
			}
			rules := append(hcFixtureRules(), fakecli.Rule{Argv: []string{"get", "t7", "--json"}, Stdout: fxReadyRecord})
			if _, err := fakecli.Install(t, bin, "hc", rules); err != nil {
				t.Fatal(err)
			}
			if tc.legacy {
				delete(env, "SOHO_TRANSPORT")
				delete(env, "HC_TERMINAL_ID")
			}
			conn := newFakeSpawnRPCConn(rpcHelloSuccess + "\n" + rpcRunSuccess + "\n")
			exit, _, stderr, calls := spawnHcExitWithConn(t, bin, tc.argv, ctx, env, cwd, conn)
			if exit == nil || exit.Code != 2 {
				t.Fatalf("exit=%+v, want code 2 (stderr=%s)", exit, stderr.String())
			}
			if !strings.Contains(exit.Msg, tc.contain) {
				t.Fatalf("message=%q, want the fx refusal naming %q", exit.Msg, tc.contain)
			}
			for _, c := range calls {
				switch c.Argv[0] {
				case "get", "ls":
				default:
					t.Fatalf("refused spawn left the read boundary: %v", c.Argv)
				}
			}
			if bytes.Contains(conn.getWritten(), []byte("terminal.run")) {
				t.Fatalf("refused spawn reached terminal.run: %s", conn.getWritten())
			}
			if _, err := os.ReadFile(filepath.Join(state, "sX", "agents.tsv")); err == nil {
				if _, statErr := os.Stat(filepath.Join(state, "sX", "fx-home")); statErr == nil {
					t.Fatal("refused spawn created the private fx home")
				}
			}
			if herdrCalls, err := fakecli.ReadCalls(filepath.Join(bin, "herdr.calls.jsonl")); err == nil {
				for _, c := range herdrCalls {
					// A pre-gate layout read is fine; anything that could
					// place or change a pane may not run before the refusal.
					if c.Argv[0] == "pane" && c.Argv[1] != "current" {
						t.Fatalf("refused fx spawn placed a pane: %v", c.Argv)
					}
				}
			}
		})
	}
}

// TestSpawnHcFxProjectFileUsesWorkerCwd (rev F1): the fx project-file gate
// inspects the worker's own directory, not the caller's. A caller whose
// tree carries .mcp.json may still launch a clean worker under --cwd, and
// a worker directory that carries the file refuses before terminal.run even
// from a clean caller directory. Both sides use inert fixture files.
func TestSpawnHcFxProjectFileUsesWorkerCwd(t *testing.T) {
	t.Run("file only at the worker cwd refuses", func(t *testing.T) {
		cwd, bin, state, env, ctx := hcSpawnFixture(t, "fx", "fx")
		worker := filepath.Join(cwd, "worker")
		if err := os.MkdirAll(worker, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(worker, ".mcp.json"), []byte(`{"servers":{}}`), 0o600); err != nil {
			t.Fatal(err)
		}
		rules := append(hcFixtureRules(), fakecli.Rule{Argv: []string{"get", "t7", "--json"}, Stdout: fxReadyRecord})
		if _, err := fakecli.Install(t, bin, "hc", rules); err != nil {
			t.Fatal(err)
		}
		conn := newFakeSpawnRPCConn(rpcHelloSuccess + "\n" + rpcRunSuccess + "\n")
		exit, _, stderr, calls := spawnHcExitWithConn(t, bin, []string{"fx", "--mcp", "none", "--cwd", "worker"}, ctx, env, cwd, conn)
		if exit == nil || exit.Code != 2 || !strings.Contains(exit.Msg, ".mcp.json") {
			t.Fatalf("exit=%+v, want the fx worker-cwd refusal (stderr=%s)", exit, stderr.String())
		}
		if _, err := os.Stat(filepath.Join(state, "sX", "fx-home")); !os.IsNotExist(err) {
			t.Fatalf("refused spawn created %s", filepath.Join(state, "sX", "fx-home"))
		}
		for _, c := range calls {
			switch c.Argv[0] {
			case "get", "ls":
			default:
				t.Fatalf("refused spawn left the read boundary: %v", c.Argv)
			}
		}
		if bytes.Contains(conn.getWritten(), []byte("terminal.run")) {
			t.Fatalf("refused spawn reached terminal.run: %s", conn.getWritten())
		}
	})
	t.Run("file only at the caller cwd launches clean", func(t *testing.T) {
		cwd, bin, state, env, ctx := hcSpawnFixture(t, "fx", "fx")
		worker := filepath.Join(cwd, "worker")
		if err := os.MkdirAll(worker, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(cwd, ".mcp.json"), []byte(`{"servers":{}}`), 0o600); err != nil {
			t.Fatal(err)
		}
		rules := append(hcFixtureRules(), fakecli.Rule{Argv: []string{"get", "t7", "--json"}, Stdout: fxReadyRecord})
		if _, err := fakecli.Install(t, bin, "hc", rules); err != nil {
			t.Fatal(err)
		}
		conn := newFakeSpawnRPCConn(rpcHelloSuccess + "\n" + rpcRunSuccess + "\n")
		out, _, calls := spawnHcWithConn(t, bin, []string{"fx", "--mcp", "none", "--cwd", "worker"}, ctx, env, cwd, conn)
		assertHcOnlyReads(t, bin, calls)
		_, params := parseTerminalRunReq(t, conn.getWritten())
		if params["cwd"] != worker {
			t.Fatalf("cwd=%v, want the worker directory %s", params["cwd"], worker)
		}
		envGot, _ := params["env"].(map[string]any)
		fxHome, _ := envGot["FX_HOME"].(string)
		if fxHome == "" {
			t.Fatalf("mcp=none launch lost FX_HOME: %v", envGot)
		}
		if !strings.HasPrefix(fxHome, filepath.Join(state, "sX", "fx-home")+string(os.PathSeparator)) {
			t.Fatalf("FX_HOME=%s, must live under the caller state directory %s", fxHome, state)
		}
		if !spawnJSONHasField(t, out.String(), `"status": "ready"`) {
			t.Fatalf("unexpected spawn result: %s", out.String())
		}
	})
}

// TestSpawnHcFxMcpHomeNeverReusesFolder: the pinned fx build fills its
// FX_HOME with the user layer it then reads back (its own mcp.json among
// them, verified offline against the pinned binary), so a launch must never
// land on a folder an earlier launch left behind — not even the fixed-name
// path an older layout used, and not for a reopen under the same name.
func TestSpawnHcFxMcpHomeNeverReusesFolder(t *testing.T) {
	cwd, bin, state, env, ctx := hcSpawnFixture(t, "fx", "fx")
	root := filepath.Join(state, "sX", "fx-home")
	for _, stale := range []string{"fx", "fx.4001"} {
		dir := filepath.Join(root, stale)
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "mcp.json"), []byte(`{"servers":{"stale_fixture":{}}}`), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	rules := append(hcFixtureRules(), fakecli.Rule{Argv: []string{"get", "t7", "--json"}, Stdout: fxReadyRecord})
	if _, err := fakecli.Install(t, bin, "hc", rules); err != nil {
		t.Fatal(err)
	}
	conn := newFakeSpawnRPCConn(rpcHelloSuccess + "\n" + rpcRunSuccess + "\n")
	spawnHcWithConn(t, bin, []string{"fx", "--approvals", "auto", "--mcp", "none"}, ctx, env, cwd, conn)
	_, params := parseTerminalRunReq(t, conn.getWritten())
	envGot, _ := params["env"].(map[string]any)
	fxHome, _ := envGot["FX_HOME"].(string)
	if !strings.HasPrefix(fxHome, root+string(filepath.Separator)+"fx.") || fxHome == filepath.Join(root, "fx") || fxHome == filepath.Join(root, "fx.4001") {
		t.Fatalf("FX_HOME=%q, want a fresh directory beside the stale folders under %s", fxHome, root)
	}
	if entries, err := os.ReadDir(fxHome); err != nil || len(entries) != 0 {
		t.Fatalf("reused launch landed on a populated layer: entries=%v err=%v", entries, err)
	}
}

// TestArmFxMcpHomeFreshPerLaunch: every arming — including a reopen that
// relaunches the same worker name — gets its own empty directory under the
// SoHo state dir; an existing folder is never adopted.
func TestArmFxMcpHomeFreshPerLaunch(t *testing.T) {
	sd := t.TempDir()
	stale := filepath.Join(sd, "fx-home", "fx.1")
	if err := os.MkdirAll(stale, 0o700); err != nil {
		t.Fatal(err)
	}
	var homes []string
	for i := 0; i < 2; i++ {
		o := &spawnOptions{mcp: "none", name: "fx"}
		armFxMcpHome(o, sd)
		home, ok := o.launchProfile.EnvOverrides["FX_HOME"]
		if !ok {
			t.Fatalf("arm %d set no FX_HOME", i)
		}
		if entries, err := os.ReadDir(home); err != nil || len(entries) != 0 {
			t.Fatalf("arm %d home %s not empty: %v %v", i, home, entries, err)
		}
		homes = append(homes, home)
	}
	if homes[0] == homes[1] || homes[0] == stale || homes[1] == stale {
		t.Fatalf("arms reused a folder: %q vs %q (stale %q)", homes[0], homes[1], stale)
	}
	o := &spawnOptions{mcp: "inherit", name: "fx"}
	armFxMcpHome(o, sd)
	if len(o.launchProfile.EnvOverrides) != 0 {
		t.Fatalf("mcp=inherit armed overrides %v", o.launchProfile.EnvOverrides)
	}
}

// TestSpawnHcFxReopenPreflightRefusal: the reopen preflight refuses the
// replacement before anything is started or closed, so the existing worker
// keeps its terminal, its roster row and the session unchanged.
func TestSpawnHcFxReopenPreflightRefusal(t *testing.T) {
	cwd, bin, state, env, ctx := hcSpawnFixture(t, "fx", "fx")
	if err := os.WriteFile(filepath.Join(cwd, ".mcp.json"), []byte(`{"servers":{}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	rules := append(hcFixtureRules(), fakecli.Rule{Argv: []string{"get", "t7", "--json"}, Stdout: fxReadyRecord})
	if _, err := fakecli.Install(t, bin, "hc", rules); err != nil {
		t.Fatal(err)
	}
	oldOut, oldErr := platform.Stdout, platform.Stderr
	platform.Stdout, platform.Stderr = &strings.Builder{}, &strings.Builder{}
	defer func() { platform.Stdout, platform.Stderr = oldOut, oldErr }()
	value := preflightPanic(func() {
		PreflightFreshSpawnReopen([]string{"fx", "--mcp", "none"}, ctx, env, cwd)
	})
	exit, ok := value.(*platform.ExitError)
	if !ok || exit == nil || exit.Code != 2 || !strings.Contains(exit.Msg, ".mcp.json") {
		t.Fatalf("preflight refusal=%#v", value)
	}
	calls := hcCallLog(t, bin)
	assertHcOnlyReads(t, bin, calls)
	for _, c := range calls {
		if c.Argv[0] == "kill" || c.Argv[0] == "rm" {
			t.Fatalf("reopen preflight closed the existing worker: %v", c.Argv)
		}
	}
	if _, err := os.Stat(filepath.Join(state, "sX", "fx-home")); !os.IsNotExist(err) {
		t.Fatal("refused reopen preflight created the private fx home")
	}
}

func TestFxSpawnProfileGateError(t *testing.T) {
	// The gate refuses a malformed explicit model as part of profile
	// resolution, before any other spawn work, with the shared value-free
	// profile error.
	_, err := resolveSpawnLaunchProfile(spawnOptions{mcp: "inherit"}, t.TempDir(), "fx", "a\nb", "", core.RoleSettings{}, &core.Config{}, platform.Env{"SOHO_TRANSPORT": "hc"}, nil)
	if !errors.Is(err, launchprofile.ErrInvalidNativeProfile) {
		t.Fatalf("err=%v, want the fixed profile refusal", fmt.Sprint(err))
	}
}
