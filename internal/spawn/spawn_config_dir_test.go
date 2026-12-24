package spawn

import (
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/kinds"
	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/testutil/fakecli"
)

// SOH-727: a claude/codex worker pointed at its own profile directory via
// --config-dir or role/lane config_dir, on native Core only.

func configDirFixtureDir(t *testing.T) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "profile")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestConfigDirFlagClaudeHc(t *testing.T) {
	skipUnlessWorkerExitSupervisorBuilt(t)
	cwd, bin, state, env, ctx := hcSpawnFixture(t, "worker", "claude")
	dir := configDirFixtureDir(t)
	rules := append(hcFixtureRules(),
		fakecli.Rule{Argv: []string{"get", "t7", "--json"}, ArgvPrefix: true, Stdout: workerExitRecord("claude", "idle")},
	)
	if _, err := fakecli.Install(t, bin, "hc", rules); err != nil {
		t.Fatal(err)
	}
	conn := newFakeSpawnRPCConn(rpcHelloSuccess + "\n" + rpcRunSuccess + "\n")
	seedWorkerExitReceipt(t, conn)
	out, _, _ := spawnHcWithConn(t, bin, []string{"worker", "--config-dir", dir}, ctx, env, cwd, conn)
	_, params := parseTerminalRunReq(t, conn.getWritten())
	wantEnv := map[string]any{"SOHO_TRANSPORT": "hc", "SOHO_REGISTRY_DIR": filepath.Join(state, "sX"), "SOHO_AGENT": "worker", "CLAUDE_CONFIG_DIR": dir}
	if !reflect.DeepEqual(params["env"], wantEnv) {
		t.Fatalf("env=%v, want exactly %v", params["env"], wantEnv)
	}
	if !spawnJSONHasField(t, out.String(), `"config_dir": "`+dir+`"`) || !spawnJSONHasField(t, out.String(), `"config_dir_from": "flag"`) {
		t.Fatalf("spawn JSON missing config_dir fields: %s", out.String())
	}
	f := rosterRow(t, state, "sX")
	if len(f) != 24 || f[configDirColumn] != configDirPrefix+dir {
		t.Fatalf("roster row=%q, want %q at column %d", f, configDirPrefix+dir, configDirColumn)
	}
}

func TestConfigDirLaneCodexHc(t *testing.T) {
	cwd, bin, state, env, ctx := hcSpawnFixture(t, "reviewer", "codex")
	dir := configDirFixtureDir(t)
	env["SOHO_LANES"] = "on"
	env["SOHO_LANE_REVIEW_ROLES"] = "reviewer"
	env["SOHO_LANE_REVIEW_KIND"] = "codex"
	env["SOHO_LANE_REVIEW_PANES"] = "2"
	env["SOHO_LANE_REVIEW_CONFIG_DIR"] = dir
	conn := newFakeSpawnRPCConn(rpcHelloSuccess + "\n" + rpcRunSuccess + "\n")
	seedWorkerExitReceipt(t, conn)
	rules := append(hcFixtureRules(),
		fakecli.Rule{Argv: []string{"get", "t7", "--json"}, Stdout: managedCoreRecord("t7", "reviewer", "codex", "idle")},
	)
	if _, err := fakecli.Install(t, bin, "hc", rules); err != nil {
		t.Fatal(err)
	}
	out, _, _ := spawnHcWithConn(t, bin, []string{"reviewer"}, ctx, env, cwd, conn)
	_, params := parseTerminalRunReq(t, conn.getWritten())
	envGot, _ := params["env"].(map[string]any)
	if envGot["CODEX_HOME"] != dir {
		t.Fatalf("env=%v, want CODEX_HOME=%q", envGot, dir)
	}
	if _, leaked := envGot["CLAUDE_CONFIG_DIR"]; leaked {
		t.Fatalf("env=%v must not carry CLAUDE_CONFIG_DIR for a codex worker", envGot)
	}
	if !spawnJSONHasField(t, out.String(), `"config_dir_from": "lane.review.config_dir"`) {
		t.Fatalf("spawn JSON missing lane origin: %s", out.String())
	}
	f := rosterRow(t, state, "sX")
	if len(f) != 24 || f[configDirColumn] != configDirPrefix+dir {
		t.Fatalf("roster row=%q, want marker at column %d", f, configDirColumn)
	}
}

func TestConfigDirRefusalsBeforeTerminal(t *testing.T) {
	for _, tc := range []struct {
		name    string
		kind    string
		argv    func(dir string) []string
		dir     func(t *testing.T) string
		prepare func(env platform.Env)
		wantMsg string
		// windowsMsg, when set, replaces wantMsg on Windows.
		windowsMsg string
	}{
		{
			name:    "pi kind",
			kind:    "pi",
			argv:    func(dir string) []string { return []string{"worker", "--config-dir", dir} },
			dir:     func(t *testing.T) string { return configDirFixtureDir(t) },
			wantMsg: "spawn: config_dir is not supported for kind 'pi' (claude and codex only)",
		},
		{
			name: "legacy transport",
			kind: "claude",
			argv: func(dir string) []string { return []string{"worker", "--config-dir", dir} },
			dir:  func(t *testing.T) string { return configDirFixtureDir(t) },
			prepare: func(env platform.Env) {
				env["SOHO_TRANSPORT"] = "herdr"
				env["SOHO_CALLER_CHECK"] = "off"
			},
			wantMsg: "spawn: config_dir needs transport=hc",
		},
		{
			name:    "relative path",
			kind:    "claude",
			argv:    func(string) []string { return []string{"worker", "--config-dir", "relative/profile"} },
			dir:     func(t *testing.T) string { return configDirFixtureDir(t) },
			wantMsg: ": not absolute",
		},
		{
			name: "missing directory",
			kind: "claude",
			argv: func(dir string) []string { return []string{"worker", "--config-dir", dir} },
			dir: func(t *testing.T) string {
				return filepath.Join(t.TempDir(), "gone")
			},
			wantMsg: ": not a directory",
		},
		{
			name: "file instead of directory",
			kind: "codex",
			argv: func(dir string) []string { return []string{"worker", "--config-dir", dir} },
			dir: func(t *testing.T) string {
				file := filepath.Join(t.TempDir(), "profile-file")
				if err := os.WriteFile(file, []byte("x"), 0o600); err != nil {
					t.Fatal(err)
				}
				return file
			},
			wantMsg: ": not a directory",
		},
		{
			name: "env-drop conflict",
			kind: "claude",
			argv: func(dir string) []string {
				return []string{"worker", "--fresh", "--env-drop", "CLAUDE_CONFIG_DIR", "--config-dir", dir}
			},
			dir:     func(t *testing.T) string { return configDirFixtureDir(t) },
			wantMsg: "spawn: config_dir conflicts with --env-drop",
			// --env-drop exists only on macOS and Linux, so Windows refuses
			// the flag itself first: still exit 2 before any terminal.
			windowsMsg: "spawn: --env-drop requires native Core on macOS or Linux",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cwd, bin, state, env, ctx := hcSpawnFixture(t, "worker", tc.kind)
			if _, err := fakecli.Install(t, bin, "hc", hcFixtureRules()); err != nil {
				t.Fatal(err)
			}
			if tc.prepare != nil {
				tc.prepare(env)
			}
			dir := tc.dir(t)
			conn := newFakeSpawnRPCConn()
			exit, out, _, _ := spawnHcExitWithConn(t, bin, tc.argv(dir), ctx, env, cwd, conn)
			wantMsg := tc.wantMsg
			if runtime.GOOS == "windows" && tc.windowsMsg != "" {
				wantMsg = tc.windowsMsg
			}
			if exit == nil || exit.Code != 2 || !strings.Contains(exit.Msg, wantMsg) {
				t.Fatalf("exit=%+v out=%s, want code 2 containing %q", exit, out.String(), wantMsg)
			}
			if conn.getConnectCount() != 0 || len(conn.getWritten()) != 0 {
				t.Fatal("refusal started a terminal")
			}
			if line := rosterRowMaybe(t, state); strings.Contains(line, "worker") {
				t.Fatalf("refusal wrote a roster row: %q", line)
			}
		})
	}
}

func rosterRowMaybe(t *testing.T, state string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(state, "sX", "agents.tsv"))
	if err != nil {
		return ""
	}
	return string(data)
}

func TestConfigDirConflictsWithEnvFromAndLaunchProfile(t *testing.T) {
	dir := configDirFixtureDir(t)
	env := platform.Env{"SOHO_TRANSPORT": "hc"}

	code, msg := configuredExit(func() {
		preflightSpawnConfigDir(spawnOptions{configDir: dir, envFrom: []string{"CLAUDE_CONFIG_DIR"}}, "claude", kinds.LaunchProfile{}, env)
	})
	if code != 2 || msg != "spawn: config_dir conflicts with --env-from" {
		t.Fatalf("env-from conflict: code=%d msg=%q", code, msg)
	}

	code, msg = configuredExit(func() {
		profile := kinds.LaunchProfile{Name: "profiled", EnvOverrides: map[string]string{"CODEX_HOME": "/elsewhere"}}
		preflightSpawnConfigDir(spawnOptions{configDir: dir}, "codex", profile, env)
	})
	if code != 2 || msg != "spawn: config_dir conflicts with a launch profile environment override" {
		t.Fatalf("launch profile conflict: code=%d msg=%q", code, msg)
	}
}

func TestConfigDirReuseNever(t *testing.T) {
	dir := configDirFixtureDir(t)
	markerRow := make([]string, 22)
	copy(markerRow, []string{"worker", "t7", "codex", "reviewer", "openai", "1", dir, "now", "", "auto", "reviewer", "review", "", "", "high", "inherit"})
	markerRow[configDirColumn] = configDirPrefix + dir
	line := strings.Join(markerRow, "\t")
	env := platform.Env{"SOHO_TRANSPORT": "hc"}

	if emitReuse(t.TempDir(), line, "reviewer", "codex", "", "default", env, nil) {
		t.Fatal("emitReuse reused a config-dir worker")
	}

	code, msg := configuredExit(func() {
		gateConfiguredReuse(nil, line, spawnOptions{}, "codex", nil, env)
	})
	if code != 2 || !strings.Contains(msg, "config directory") {
		t.Fatalf("gateConfiguredReuse on a marked row: code=%d msg=%q", code, msg)
	}

	code, msg = configuredExit(func() {
		gateConfiguredReuse(nil, strings.Join(markerRow[:16], "\t"), spawnOptions{configDir: dir}, "codex", nil, env)
	})
	if code != 2 || !strings.Contains(msg, "config directory") {
		t.Fatalf("gateConfiguredReuse for a config-dir request: code=%d msg=%q", code, msg)
	}
}

func TestConfigDirSpawnDoesNotReuseIdlePlainOrMarked(t *testing.T) {
	for _, tc := range []struct {
		name       string
		markIdle   bool
		withConfig bool
	}{
		{name: "plain spawn skips a marked idle worker", markIdle: true},
		{name: "config-dir spawn skips a plain idle worker", withConfig: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cwd, bin, state, env, ctx := hcReuseFixture(t, "2")
			dir := configDirFixtureDir(t)
			roster := filepath.Join(state, "sX", "agents.tsv")
			body, err := os.ReadFile(roster)
			if err != nil {
				t.Fatal(err)
			}
			if tc.markIdle {
				lines := strings.Split(strings.TrimSuffix(string(body), "\n"), "\n")
				fields := strings.Split(lines[len(lines)-1], "\t")
				for len(fields) < configDirColumn {
					fields = append(fields, "")
				}
				fields = append(fields, configDirPrefix+dir)
				lines[len(lines)-1] = strings.Join(fields, "\t")
				body = []byte(strings.Join(lines, "\n") + "\n")
				if err := os.WriteFile(roster, body, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			conn := newFakeSpawnRPCConn(rpcHelloSuccess + "\n" + rpcRunNewWorker + "\n")
			seedWorkerExitReceiptAt(t, conn, "t8")
			argv := []string{"reviewer", "--name", "b"}
			if tc.withConfig {
				argv = append(argv, "--config-dir", dir)
			}
			out, _, _ := spawnHcWithConn(t, bin, argv, ctx, env, cwd, conn)
			if spawnJSONHasField(t, out.String(), `"reused": true`) {
				t.Fatalf("spawn reused the idle worker: %s", out.String())
			}
			if len(parseAllTerminalRunReqs(t, conn.getWritten())) != 1 {
				t.Fatalf("want exactly one fresh terminal.run: %s", conn.getWritten())
			}
			if coreRosterLine(t, state, "a") == "" || coreRosterLine(t, state, "b") == "" {
				t.Fatal("roster must keep the idle worker and add the fresh one")
			}
		})
	}
}

func coreRosterLine(t *testing.T, state, name string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(state, "sX", "agents.tsv"))
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range strings.Split(string(data), "\n") {
		if strings.HasPrefix(line, name+"\t") {
			return line
		}
	}
	return ""
}

func TestConfigDirRosterCodecAndOverridesCopy(t *testing.T) {
	dir := configDirFixtureDir(t)
	for _, cols := range []int{0, 8, 16, 20} {
		fields := make([]string, cols)
		got, err := RosterConfigDir(fields)
		if got != "" || err != nil {
			t.Fatalf("%d-column row: got=%q err=%v, want empty control", cols, got, err)
		}
	}
	fields := make([]string, 22)
	fields[20] = "ai-jail:v1:/somewhere/private"
	fields[21] = configDirPrefix + dir
	got, err := RosterConfigDir(fields)
	if got != dir || err != nil {
		t.Fatalf("round trip: got=%q err=%v", got, err)
	}
	for _, bad := range []string{
		"config-dir:v2:" + dir,
		configDirPrefix + "relative/profile",
		configDirPrefix + dir + "\textra",
		configDirPrefix,
		"other:" + dir,
	} {
		fields[21] = bad
		if _, err := RosterConfigDir(fields); err == nil {
			t.Fatalf("malformed marker %q accepted", bad)
		}
	}

	base := map[string]string{"EXISTING": "1"}
	o := spawnOptions{configDir: dir}
	out := configDirOverrides(o, "claude", base)
	if out["CLAUDE_CONFIG_DIR"] != dir || out["EXISTING"] != "1" {
		t.Fatalf("overrides=%v", out)
	}
	if _, mutated := base["CLAUDE_CONFIG_DIR"]; mutated {
		t.Fatalf("base map was mutated: %v", base)
	}
	if untouched := configDirOverrides(spawnOptions{}, "claude", base); len(untouched) != 1 {
		t.Fatalf("no-config overrides=%v, want the base untouched", untouched)
	}
}

func TestConfigDirControlWithoutConfigDir(t *testing.T) {
	cwd, bin, state, env, ctx := hcSpawnFixture(t, "reviewer", "codex")
	conn := newFakeSpawnRPCConn(rpcHelloSuccess + "\n" + rpcRunSuccess + "\n")
	seedWorkerExitReceipt(t, conn)
	rules := append(hcFixtureRules(),
		fakecli.Rule{Argv: []string{"get", "t7", "--json"}, Stdout: managedCoreRecord("t7", "reviewer", "codex", "idle")},
	)
	if _, err := fakecli.Install(t, bin, "hc", rules); err != nil {
		t.Fatal(err)
	}
	out, _, _ := spawnHcWithConn(t, bin, []string{"reviewer"}, ctx, env, cwd, conn)
	_, params := parseTerminalRunReq(t, conn.getWritten())
	wantEnv := map[string]any{"SOHO_TRANSPORT": "hc", "SOHO_REGISTRY_DIR": filepath.Join(state, "sX"), "SOHO_AGENT": "reviewer"}
	if !reflect.DeepEqual(params["env"], wantEnv) {
		t.Fatalf("control env=%v, want exactly %v", params["env"], wantEnv)
	}
	if strings.Contains(out.String(), "config_dir") {
		t.Fatalf("control JSON carries config_dir: %s", out.String())
	}
	f := rosterRow(t, state, "sX")
	if len(f) != 24 || f[configDirColumn] != "" || f[23] != "account:v1:CODEX_HOME-" {
		t.Fatalf("control roster row has %d columns, want no config_dir and the account in the last one: %q", len(f), f)
	}
}

// F1: --ai-jail delivers its session directory through CLAUDE_CONFIG_DIR, so
// a claude spawn with both options refuses before any terminal or state.
func TestConfigDirAiJailRefusal(t *testing.T) {
	cwd, bin, state, env, ctx := hcSpawnFixture(t, "worker", "claude")
	if _, err := fakecli.Install(t, bin, "hc", hcFixtureRules()); err != nil {
		t.Fatal(err)
	}
	dir := configDirFixtureDir(t)
	jailDir := configDirFixtureDir(t)
	conn := newFakeSpawnRPCConn()
	exit, out, _, _ := spawnHcExitWithConn(t, bin, []string{"worker", "--config-dir", dir, "--ai-jail", jailDir}, ctx, env, cwd, conn)
	want := "spawn: config_dir and --ai-jail both set CLAUDE_CONFIG_DIR; choose one"
	if exit == nil || exit.Code != 2 || exit.Msg != want {
		t.Fatalf("exit=%+v out=%s, want code 2 %q", exit, out.String(), want)
	}
	if conn.getConnectCount() != 0 || len(conn.getWritten()) != 0 {
		t.Fatal("refusal started a terminal")
	}
	if line := rosterRowMaybe(t, state); strings.Contains(line, "worker") {
		t.Fatalf("refusal wrote a roster row: %q", line)
	}
}

// F3: every `codex mcp list` call of a spawn with a config dir runs with
// CODEX_HOME=<config dir>; without one, no CODEX_HOME is added.
func TestConfigDirCodexMcpListEnv(t *testing.T) {
	for _, tc := range []struct {
		name       string
		withConfig bool
	}{
		{name: "with config dir", withConfig: true},
		{name: "without config dir", withConfig: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cwd, bin, _, env, ctx := hcSpawnFixture(t, "reviewer", "codex")
			dir := configDirFixtureDir(t)
			for _, stub := range []string{"codex", "codex.exe"} {
				_ = os.Remove(filepath.Join(bin, stub))
			}
			if _, err := fakecli.InstallWithOptions(t, bin, "codex", []fakecli.Rule{
				{Argv: []string{"mcp", "list", "--json"}, Stdout: `[{"name":"alpha","enabled":true}]`},
				{AnyArgs: true},
			}, fakecli.InstallOptions{CaptureEnv: []string{"CODEX_HOME"}}); err != nil {
				t.Fatal(err)
			}
			conn := newFakeSpawnRPCConn(rpcHelloSuccess + "\n" + rpcRunSuccess + "\n")
			seedWorkerExitReceipt(t, conn)
			rules := append(hcFixtureRules(),
				fakecli.Rule{Argv: []string{"get", "t7", "--json"}, Stdout: managedCoreRecord("t7", "reviewer", "codex", "idle")},
			)
			if _, err := fakecli.Install(t, bin, "hc", rules); err != nil {
				t.Fatal(err)
			}
			argv := []string{"reviewer", "--mcp", "none"}
			if tc.withConfig {
				argv = append(argv, "--config-dir", dir)
			}
			out, _, _ := spawnHcWithConn(t, bin, argv, ctx, env, cwd, conn)
			if !spawnJSONHasField(t, out.String(), `"status": "ready"`) {
				t.Fatalf("spawn not ready: %s", out.String())
			}
			calls, err := fakecli.ReadCalls(filepath.Join(bin, "codex.calls.jsonl"))
			if err != nil {
				t.Fatal(err)
			}
			listCalls := 0
			for _, call := range calls {
				joined := strings.Join(call.Argv, " ")
				if !strings.Contains(joined, "mcp list") {
					continue
				}
				listCalls++
				value, present := call.Env["CODEX_HOME"]
				if tc.withConfig && (!present || value != dir) {
					t.Fatalf("codex mcp list call %v saw CODEX_HOME=%q present=%v, want %q", call.Argv, value, present, dir)
				}
				if !tc.withConfig && present {
					t.Fatalf("codex mcp list call %v unexpectedly saw CODEX_HOME=%q", call.Argv, value)
				}
			}
			if listCalls == 0 {
				t.Fatalf("no codex mcp list call recorded in %v", calls)
			}
			if _, present := env["CODEX_HOME"]; present {
				t.Fatal("the spawn mutated the caller's environment")
			}
		})
	}
}

// F4: a marked idle worker is the only occupant of a one-slot lane, so a
// plain unnamed spawn reports lane-busy instead of reusing it.
func TestConfigDirLaneOneSlotMarkedBusy(t *testing.T) {
	cwd, bin, state, env, ctx := hcReuseFixture(t, "1")
	dir := configDirFixtureDir(t)
	roster := filepath.Join(state, "sX", "agents.tsv")
	body, err := os.ReadFile(roster)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSuffix(string(body), "\n"), "\n")
	fields := strings.Split(lines[len(lines)-1], "\t")
	for len(fields) < configDirColumn {
		fields = append(fields, "")
	}
	fields = append(fields, configDirPrefix+dir)
	lines[len(lines)-1] = strings.Join(fields, "\t")
	marked := []byte(strings.Join(lines, "\n") + "\n")
	if err := os.WriteFile(roster, marked, 0o600); err != nil {
		t.Fatal(err)
	}
	conn := newFakeSpawnRPCConn()
	exit, out, stderr, _ := spawnHcExitWithConn(t, bin, []string{"reviewer"}, ctx, env, cwd, conn)
	if exit == nil || exit.Code != 10 {
		t.Fatalf("exit=%+v stdout=%q stderr=%q, want lane-busy exit 10", exit, out.String(), stderr.String())
	}
	if !strings.Contains(out.String(), `"status":"busy"`) || !strings.Contains(out.String(), `"lane":"review"`) || !strings.Contains(out.String(), `"name":"a"`) {
		t.Fatalf("want the busy JSON for the lane occupant: %q", out.String())
	}
	if strings.Contains(stderr.String(), "reusing idle") {
		t.Fatalf("the marked worker was reused: %q", stderr.String())
	}
	if len(conn.getWritten()) != 0 || conn.getConnectCount() != 0 {
		t.Fatal("busy refusal started a terminal")
	}
	if after, err := os.ReadFile(roster); err != nil || string(after) != string(marked) {
		t.Fatalf("the refusal changed the roster: %q (%v)", after, err)
	}
}

// F5: a config-dir spawn into a full lane gets the config-dir busy hint;
// the suggestion never names --fresh, a flag the user did not pass.
func TestConfigDirLaneBusyHint(t *testing.T) {
	cwd, bin, _, env, ctx := hcReuseFixture(t, "1")
	dir := configDirFixtureDir(t)
	conn := newFakeSpawnRPCConn()
	exit, out, stderr, _ := spawnHcExitWithConn(t, bin, []string{"reviewer", "--config-dir", dir}, ctx, env, cwd, conn)
	if exit == nil || exit.Code != 10 {
		t.Fatalf("exit=%+v stdout=%q stderr=%q, want lane-busy exit 10", exit, out.String(), stderr.String())
	}
	want := "lane 'review' already has idle worker 'a', and a spawn with a config dir never reuses a worker. Release it, then spawn again."
	if !strings.Contains(stderr.String(), want) {
		t.Fatalf("stderr=%q, want the config-dir busy hint %q", stderr.String(), want)
	}
	if strings.Contains(stderr.String(), "before --fresh") {
		t.Fatalf("the hint names --fresh, which the user did not pass: %q", stderr.String())
	}
	if !strings.Contains(out.String(), `"status":"busy"`) {
		t.Fatalf("want the busy JSON: %q", out.String())
	}
	if len(conn.getWritten()) != 0 || conn.getConnectCount() != 0 {
		t.Fatal("busy refusal started a terminal")
	}
}

// SOH-728: a codex spawn with --config-dir resolves the model and the
// effort ceiling from the config dir's models cache (CODEX_HOME=<dir>),
// not the orchestrator's home cache, and the caller's env is not mutated.
func TestConfigDirCodexModelFromConfigDirCache(t *testing.T) {
	cwd, bin, _, env, ctx := hcSpawnFixture(t, "reviewer", "codex")
	dir := configDirFixtureDir(t)
	// The config dir's cache lists the model with levels up to medium; the
	// home cache (HOME=root in the fixture) lists only another model, so a
	// resolution against the home cache warns that nothing matches.
	cache := `{"models":[{"slug":"gpt-cfgdir","supported_reasoning_levels":[{"effort":"low"},{"effort":"medium"}]}]}`
	if err := os.WriteFile(filepath.Join(dir, "models_cache.json"), []byte(cache), 0o600); err != nil {
		t.Fatal(err)
	}
	homeCodex := filepath.Join(env["HOME"], ".codex")
	if err := os.MkdirAll(homeCodex, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(homeCodex, "models_cache.json"), []byte(`{"models":[{"slug":"gpt-home","supported_reasoning_levels":[{"effort":"max"}]}]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	conn := newFakeSpawnRPCConn(rpcHelloSuccess + "\n" + rpcRunSuccess + "\n")
	seedWorkerExitReceipt(t, conn)
	rules := append(hcFixtureRules(),
		fakecli.Rule{Argv: []string{"get", "t7", "--json"}, Stdout: managedCoreRecord("t7", "reviewer", "codex", "idle")},
	)
	if _, err := fakecli.Install(t, bin, "hc", rules); err != nil {
		t.Fatal(err)
	}
	out, stderr, _ := spawnHcWithConn(t, bin, []string{"reviewer", "--config-dir", dir, "--model", "gpt-cfgdir", "--effort", "high"}, ctx, env, cwd, conn)
	if !spawnJSONHasField(t, out.String(), `"status": "ready"`) {
		t.Fatalf("spawn not ready: %s", out.String())
	}
	if strings.Contains(stderr.String(), "no codex model matches 'gpt-cfgdir'") {
		t.Fatalf("model was not resolved from the config dir cache: %s", stderr.String())
	}
	wantWarn := "codex model gpt-cfgdir supports up to 'medium'; effort 'high' clamped"
	if !strings.Contains(stderr.String(), wantWarn) {
		t.Fatalf("stderr=%q, want the ceiling clamp %q from the config dir cache", stderr.String(), wantWarn)
	}
	if _, present := env["CODEX_HOME"]; present {
		t.Fatal("the spawn mutated the caller's environment with CODEX_HOME")
	}
}

func TestConfigDirPreflightRejectsMalformedPaths(t *testing.T) {
	dir := configDirFixtureDir(t)
	unclean := dir + string(filepath.Separator) + "."
	longPath := filepath.Join(t.TempDir(), strings.Repeat("a", configDirMarkerSize))
	for _, tc := range []struct {
		name       string
		path       string
		want       string
		wantSuffix string
	}{
		{name: "invalid character", path: dir + "\x00", want: "spawn: config_dir " + dir + ": invalid characters"},
		{name: "unclean path", path: unclean, want: "spawn: config_dir " + unclean + ": invalid characters"},
		{name: "overlong marker", path: longPath, wantSuffix: ": invalid characters"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			code, msg := configuredExit(func() {
				preflightSpawnConfigDir(spawnOptions{configDir: tc.path}, "claude", kinds.LaunchProfile{}, platform.Env{"SOHO_TRANSPORT": "hc"})
			})
			if code != 2 {
				t.Fatalf("code=%d msg=%q, want exit 2", code, msg)
			}
			if tc.want != "" && msg != tc.want {
				t.Fatalf("msg=%q, want %q", msg, tc.want)
			}
			if tc.wantSuffix != "" && !strings.HasSuffix(msg, tc.wantSuffix) {
				t.Fatalf("msg=%q, want suffix %q", msg, tc.wantSuffix)
			}
		})
	}
}
