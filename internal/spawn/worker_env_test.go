package spawn

// SOH-860: worker.env.<NAME> entries reach a native Core worker's own
// environment at exec. These tests run the real spawn against the package's
// fake Core and a fake git whose only answer is the resolver's exact
// top-level probe of the worker's cwd: the carried map is read from the
// captured transport.Start and from the terminal.run the real hc backend
// submits, the git call is asserted to be the resolver's own, the refusals
// are proven before any connection to Core exists, and the legacy transport
// warns once that the family is not applied and starts normally. Windows
// applies the family: the simulated platform carries it without a warning.

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/testutil/fakecli"
)

// workerEnvFixture is the hc pi implementer fixture with the fake hc
// installed, plus a fake git whose only answer is the resolver's exact
// top-level probe of cwd: it names the repository root fakeGitRoot reports.
func workerEnvFixture(t *testing.T, fakeGitRoot string) (cwd, bin string, env platform.Env, ctx *core.Config) {
	t.Helper()
	cwd, bin, _, env, ctx = hcSpawnFixture(t, "implementer", "pi")
	rules := append(hcFixtureRules(),
		fakecli.Rule{Argv: []string{"get", "t7", "--json"}, Stdout: hcReadyWorker},
		fakecli.Rule{Argv: []string{"read", "t7", "--lines", "0", "--json"}, Stdout: soh779ScreenJSON(t, "ready\nmodel • unavailable\n")},
	)
	if _, err := fakecli.Install(t, bin, "hc", rules); err != nil {
		t.Fatal(err)
	}
	if _, err := fakecli.Install(t, bin, "git", []fakecli.Rule{
		{Argv: []string{"-C", cwd, "rev-parse", "--show-toplevel"}, Stdout: fakeGitRoot + "\n"},
	}); err != nil {
		t.Fatal(err)
	}
	return cwd, bin, env, ctx
}

// workerEnvGitCalls reads the fake git call log; a missing log means the
// resolver never ran git for this spawn. The platform's own root lookups
// (ProjectRoot on the state and roster paths) also run git in any spawn,
// so callers filter the log for the resolver's probe argv.
func workerEnvGitCalls(t *testing.T, bin string) []fakecli.Call {
	t.Helper()
	calls, err := fakecli.ReadCalls(filepath.Join(bin, "git.calls.jsonl"))
	if err != nil {
		return nil
	}
	return calls
}

// workerEnvProbeCalls counts the fake git calls whose argv is exactly the
// resolver's top-level probe of cwd.
func workerEnvProbeCalls(t *testing.T, calls []fakecli.Call, cwd string) int {
	t.Helper()
	want := strings.Join([]string{"-C", cwd, "rev-parse", "--show-toplevel"}, "\x00")
	n := 0
	for _, call := range calls {
		if strings.Join(call.Argv, "\x00") == want {
			n++
		}
	}
	return n
}

// TestWorkerEnvSpawnCarriesTheKeyIntoStart is E2's spawn side: a spawn with
// worker.env.OPPI_OUTPUT_DIR={repo_root}/.tmp/oppi-output carries the entry
// in transport.Start.WorkerEnv with the placeholder expanded to the git
// top-level of the worker's cwd — the resolver's own probe, asserted call by
// call against the worker's cwd.
func TestWorkerEnvSpawnCarriesTheKeyIntoStart(t *testing.T) {
	// Mutations: (carry) dropping WorkerEnv from the Start literal;
	// (expand) skipping the {repo_root} expansion or probing a directory
	// other than the worker's cwd.
	root := filepath.Join(t.TempDir(), "fake-repo")
	cwd, bin, env, ctx := workerEnvFixture(t, root)
	ctx.Entries["worker_env_OPPI_OUTPUT_DIR"] = core.ConfigEntry{Value: "{repo_root}/.tmp/oppi-output", Source: "project"}
	start, _ := captureSpawn(t, bin, env, ctx, cwd, []string{"implementer"})
	want := filepath.Join(root, ".tmp", "oppi-output")
	if got := start.WorkerEnv["OPPI_OUTPUT_DIR"]; got != want {
		t.Fatalf("Start.WorkerEnv[OPPI_OUTPUT_DIR]=%q, want %q (map %v)", got, want, start.WorkerEnv)
	}
	if len(start.WorkerEnv) != 1 {
		t.Fatalf("Start.WorkerEnv=%v, want exactly the one configured entry", start.WorkerEnv)
	}
	probe := workerEnvProbeCalls(t, workerEnvGitCalls(t, bin), cwd)
	if probe != 1 {
		t.Fatalf("the resolver's top-level probe of %q ran %d time(s), want once", cwd, probe)
	}
}

// TestWorkerEnvSpawnReachesTheTerminalRunEnv is E2's backend side through
// the real spawn and the real hc backend: the merged child environment the
// terminal.run request carries holds the expanded entry beside the transport
// marker — no real worker, the fake RPC conn answers the run.
func TestWorkerEnvSpawnReachesTheTerminalRunEnv(t *testing.T) {
	root := filepath.Join(t.TempDir(), "fake-repo")
	cwd, bin, env, ctx := workerEnvFixture(t, root)
	ctx.Entries["worker_env_OPPI_OUTPUT_DIR"] = core.ConfigEntry{Value: "{repo_root}/.tmp/oppi-output", Source: "project"}
	conn := newFakeSpawnRPCConn(rpcHelloSuccess + "\n" + rpcRunSuccess + "\n")
	_, stderr, _ := spawnHcWithConn(t, bin, []string{"implementer"}, ctx, env, cwd, conn)
	if strings.Contains(stderr.String(), "worker.env") {
		t.Fatalf("a valid family warned: %q", stderr.String())
	}
	_, params := parseTerminalRunReq(t, conn.getWritten())
	envMap, ok := params["env"].(map[string]any)
	if !ok {
		t.Fatalf("terminal.run env is not a map: %#v", params["env"])
	}
	if envMap["SOHO_TRANSPORT"] != "hc" {
		t.Fatalf("terminal.run env lost the transport marker: %v", envMap)
	}
	want := filepath.Join(root, ".tmp", "oppi-output")
	if envMap["OPPI_OUTPUT_DIR"] != want {
		t.Fatalf("terminal.run env[OPPI_OUTPUT_DIR]=%v, want %q", envMap["OPPI_OUTPUT_DIR"], want)
	}
}

// TestWorkerEnvPlaceholderGrammar: the placeholder expands at every
// occurrence, no other placeholder exists and a literal "{" elsewhere in a
// value is kept as is; a value without the placeholder never runs git.
func TestWorkerEnvPlaceholderGrammar(t *testing.T) {
	root := filepath.Join(filepath.Dir(t.TempDir()), "fake-repo")
	cwd, bin, env, ctx := workerEnvFixture(t, root)
	value := "{repo_root}/a/{repo_root} {notaroot} {"
	ctx.Entries["worker_env_MIXED"] = core.ConfigEntry{Value: value, Source: "project"}
	start, _ := captureSpawn(t, bin, env, ctx, cwd, []string{"implementer"})
	want := root + "/a/" + root + " {notaroot} {"
	if got := start.WorkerEnv["MIXED"]; got != want {
		t.Fatalf("MIXED=%q, want %q", got, want)
	}

	// The no-placeholder control: the value travels verbatim and the
	// resolver never runs the top-level probe (the platform's own root
	// lookups still run git, as in any spawn).
	cwd2, bin2, env2, ctx2 := workerEnvFixture(t, root)
	ctx2.Entries["worker_env_PLAIN"] = core.ConfigEntry{Value: "/literal/{brace} value", Source: "project"}
	start2, _ := captureSpawn(t, bin2, env2, ctx2, cwd2, []string{"implementer"})
	if got := start2.WorkerEnv["PLAIN"]; got != "/literal/{brace} value" {
		t.Fatalf("PLAIN=%q, want the verbatim value", got)
	}
	if n := workerEnvProbeCalls(t, workerEnvGitCalls(t, bin2), cwd2); n != 0 {
		t.Fatalf("a value without the placeholder ran the top-level probe %d time(s)", n)
	}
}

// TestWorkerEnvAbsentSpawnIsUnchanged is the compatibility control: no
// family entry leaves Start.WorkerEnv nil and warns nothing.
func TestWorkerEnvAbsentSpawnIsUnchanged(t *testing.T) {
	root := filepath.Join(t.TempDir(), "fake-repo")
	cwd, bin, env, ctx := workerEnvFixture(t, root)
	start, _ := captureSpawn(t, bin, env, ctx, cwd, []string{"implementer"})
	if start.WorkerEnv != nil {
		t.Fatalf("Start.WorkerEnv=%v, want nil", start.WorkerEnv)
	}
}

// TestWorkerEnvReadsTheEnvironmentLayer: the environment layer enumerates
// like every other key — SOHO_WORKER_ENV_<NAME> carries a name no file
// entry has — and for a name both carry it wins exactly as core.Cfg decides.
func TestWorkerEnvReadsTheEnvironmentLayer(t *testing.T) {
	root := filepath.Join(t.TempDir(), "fake-repo")
	cwd, bin, env, ctx := workerEnvFixture(t, root)
	env["SOHO_WORKER_ENV_EXTRA"] = "/env/value"
	ctx.Entries["worker_env_OPPI_OUTPUT_DIR"] = core.ConfigEntry{Value: "/file/value", Source: "project"}
	env["SOHO_WORKER_ENV_OPPI_OUTPUT_DIR"] = "/env/value"
	start, _ := captureSpawn(t, bin, env, ctx, cwd, []string{"implementer"})
	if got := start.WorkerEnv["EXTRA"]; got != "/env/value" {
		t.Fatalf("EXTRA=%q, want the environment-only name carried", got)
	}
	if got := start.WorkerEnv["OPPI_OUTPUT_DIR"]; got != "/env/value" {
		t.Fatalf("OPPI_OUTPUT_DIR=%q, want the environment layer over the file value", got)
	}
}

// TestWorkerEnvRefusesReservedNamesBeforeAnyTerminal: a reserved stored
// name — the identity and routing names and the credential suffixes — ends
// the spawn with exit 2 and the fixed message naming the key, before any
// terminal exists.
func TestWorkerEnvRefusesReservedNamesBeforeAnyTerminal(t *testing.T) {
	// Mutations: dropping the reserved-name check lets the name through to
	// a terminal.
	for _, name := range []string{"PATH", "HOME", "SHELL", "USER", "TMPDIR", "SOHO_TRANSPORT", "HC_TERMINAL_ID", "HERDR_ENV", "OPENAI_API_KEY", "GITHUB_TOKEN", "DEPLOY_SECRET", "DB_PASSWORD"} {
		t.Run(name, func(t *testing.T) {
			cwd, bin, env, ctx := workerEnvFixture(t, "/fake-repo-root")
			ctx.Entries["worker_env_"+name] = core.ConfigEntry{Value: "/fixture/value", Source: "project"}
			conn := newFakeSpawnRPCConn(rpcHelloSuccess + "\n" + rpcRunSuccess + "\n")
			exit, _, stderr, calls := spawnHcExitWithConn(t, bin, []string{"implementer"}, ctx, env, cwd, conn)
			assertRefusedBeforeTerminal(t, exit, "spawn: worker.env."+name+" is a reserved name", conn, calls, stderr.String())
		})
	}
}

// TestWorkerEnvRefusesMalformedStoredNames: a hand-edited file entry whose
// NAME fails the grammar cannot reach a worker environment either: the same
// exit-2 refusal, naming the key.
func TestWorkerEnvRefusesMalformedStoredNames(t *testing.T) {
	root := filepath.Join(t.TempDir(), "fake-repo")
	cwd, bin, env, ctx := workerEnvFixture(t, root)
	ctx.Entries["worker_env_foo"] = core.ConfigEntry{Value: "/fixture/value", Source: "project"}
	conn := newFakeSpawnRPCConn(rpcHelloSuccess + "\n" + rpcRunSuccess + "\n")
	exit, _, stderr, calls := spawnHcExitWithConn(t, bin, []string{"implementer"}, ctx, env, cwd, conn)
	assertRefusedBeforeTerminal(t, exit, "spawn: worker.env.foo is not a valid key: NAME must match ^[A-Z_][A-Z0-9_]*$", conn, calls, stderr.String())
}

// TestWorkerEnvRefusesRepoRootOutsideRepository is E4's spawn side: a
// {repo_root} value whose worker cwd sits outside a git repository refuses
// the spawn with exit 2 naming the key, before any terminal exists.
func TestWorkerEnvRefusesRepoRootOutsideRepository(t *testing.T) {
	// Mutations: skipping the outside-repo refusal lets an empty repository
	// root into the value and opens a terminal.
	cwd, bin, _, env, ctx := hcSpawnFixture(t, "implementer", "pi")
	rules := append(hcFixtureRules(),
		fakecli.Rule{Argv: []string{"get", "t7", "--json"}, Stdout: hcReadyWorker},
	)
	if _, err := fakecli.Install(t, bin, "hc", rules); err != nil {
		t.Fatal(err)
	}
	if _, err := fakecli.Install(t, bin, "git", []fakecli.Rule{
		{Argv: []string{"-C", cwd, "rev-parse", "--show-toplevel"}, Code: 128, Stderr: "fatal: not a git repository"},
	}); err != nil {
		t.Fatal(err)
	}
	ctx.Entries["worker_env_OPPI_OUTPUT_DIR"] = core.ConfigEntry{Value: "{repo_root}/.tmp/oppi-output", Source: "project"}
	conn := newFakeSpawnRPCConn(rpcHelloSuccess + "\n" + rpcRunSuccess + "\n")
	exit, _, stderr, calls := spawnHcExitWithConn(t, bin, []string{"implementer"}, ctx, env, cwd, conn)
	want := "spawn: worker.env.OPPI_OUTPUT_DIR uses {repo_root} but '" + cwd + "' is not inside a git repository"
	assertRefusedBeforeTerminal(t, exit, want, conn, calls, stderr.String())
}

// TestWorkerEnvWarnsOnLegacyTransport is E4's legacy side: the family cannot
// be applied on the legacy transport — the agent start argv stays plain and
// the spawn warns once that it is not applied.
func TestWorkerEnvWarnsOnLegacyTransport(t *testing.T) {
	// Mutations: dropping the transport condition silences the warning or
	// changes the legacy start argv.
	root := t.TempDir()
	cwd := filepath.Join(root, "repo")
	state := filepath.Join(root, "state")
	roles := filepath.Join(root, "roles")
	bin := filepath.Join(root, "bin")
	for _, dir := range []string{cwd, state, roles, bin, filepath.Join(root, "skill", "roles")} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(roles, "worker.md"), []byte("---\nkind: grok\n---\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	rules := []fakecli.Rule{
		{Argv: []string{"agent", "list"}, Stdout: `{"result":{"agents":[]}}`},
		{Argv: []string{"agent", "start"}, ArgvPrefix: true, Stdout: `{"result":{"started":true}}`},
		{Argv: []string{"agent", "get"}, ArgvPrefix: true, Stdout: `{"result":{"agent":{"agent_status":"working"}}}`},
		{Argv: []string{"agent", "read"}, ArgvPrefix: true, Stdout: "ready\n"},
		{Argv: []string{"pane", "list"}, ArgvPrefix: true, Stdout: `{"result":{"panes":[]}}`},
		{Argv: []string{"pane", "layout"}, ArgvPrefix: true, Stdout: `{"result":{"layout":{"area":{"width":1000,"height":700},"panes":[{"pane_id":"p1","rect":{"x":0,"y":0,"width":1000,"height":700}}]}}`},
		{Argv: []string{"pane", "split"}, ArgvPrefix: true, Stdout: `{"result":{"pane":{"pane_id":"p2"}}}`},
	}
	if _, err := fakecli.Install(t, bin, "herdr", rules); err != nil {
		t.Fatal(err)
	}
	if _, err := fakecli.Install(t, bin, "grok", nil); err != nil {
		t.Fatal(err)
	}
	run := func(value string) ([]string, string) {
		env := platform.Env{
			"PATH": bin, "HOME": root, "TMPDIR": root, "SOHO_FAKECLI_CONFIG": bin,
			"SOHO_SKILL_DIR": filepath.Join(root, "skill"), "SOHO_ROLES": roles,
			"SOHO_DIR": state, "HERDR_WORKSPACE_ID": "ws", "HERDR_ENV": "1",
			"HERDR_PANE_ID": "p1", "SOHO_LANES": "off", "SOHO_LAYOUT": "split",
			"SOHO_REGRID": "off", "SOHO_WAIT_POLL_MS": "1",
			"SOHO_REUSE_WORKERS": "off",
		}
		ctx := &core.Config{Entries: map[string]core.ConfigEntry{}}
		if value != "" {
			ctx.Entries["worker_env_OPPI_OUTPUT_DIR"] = core.ConfigEntry{Value: value, Source: "project"}
		}
		oldOut, oldErr := platform.Stdout, platform.Stderr
		var out, stderr strings.Builder
		platform.Stdout, platform.Stderr = &out, &stderr
		defer func() { platform.Stdout, platform.Stderr = oldOut, oldErr }()
		before, _ := fakecli.ReadCalls(filepath.Join(bin, "herdr.calls.jsonl"))
		CmdSpawn([]string{"worker", "--", "--tail", "two words"}, ctx, env, cwd)
		calls, err := fakecli.ReadCalls(filepath.Join(bin, "herdr.calls.jsonl"))
		if err != nil {
			t.Fatal(err)
		}
		for _, call := range calls[len(before):] {
			if len(call.Argv) >= 2 && call.Argv[0] == "agent" && call.Argv[1] == "start" {
				return call.Argv, stderr.String()
			}
		}
		t.Fatalf("no agent start call (worker.env=%q); stderr %q", value, stderr.String())
		return nil, stderr.String()
	}
	plain, plainErr := run("")
	if len(plain) == 0 || plain[len(plain)-1] != "two words" {
		t.Fatalf("plain agent start argv=%q", plain)
	}
	if strings.Contains(plainErr, "worker.env") {
		t.Fatalf("the absent family warned: %q", plainErr)
	}
	got, gotErr := run("/fixture/value")
	if strings.Join(got, "\x00") != strings.Join(plain, "\x00") {
		t.Fatalf("worker.env changed the legacy agent start argv: got %q, want %q", got, plain)
	}
	if n := strings.Count(gotErr, "worker.env is not applied on the legacy transport"); n != 1 {
		t.Fatalf("the legacy transport warned %d times, want once: %q", n, gotErr)
	}
}

// TestWorkerEnvAppliesOnWindows: Windows applies the family — the entry is
// carried in Start and the spawn warns nothing (environment values carry no
// list separator there).
func TestWorkerEnvAppliesOnWindows(t *testing.T) {
	setStartupPlatform(t, "win32")
	root := filepath.Join(t.TempDir(), "fake-repo")
	cwd, bin, env, ctx := workerEnvFixture(t, root)
	ctx.Entries["worker_env_OPPI_OUTPUT_DIR"] = core.ConfigEntry{Value: "/fixture/value", Source: "project"}
	conn := newFakeSpawnRPCConn(rpcHelloSuccess + "\n" + rpcRunSuccess + "\n")
	_, stderr, _ := spawnHcWithConn(t, bin, []string{"implementer"}, ctx, env, cwd, conn)
	if strings.Contains(stderr.String(), "worker.env") {
		t.Fatalf("Windows warned about the family: %q", stderr.String())
	}
	_, params := parseTerminalRunReq(t, conn.getWritten())
	envMap, _ := params["env"].(map[string]any)
	if envMap["OPPI_OUTPUT_DIR"] != "/fixture/value" {
		t.Fatalf("Windows child env lost the entry: %v", envMap)
	}
}
