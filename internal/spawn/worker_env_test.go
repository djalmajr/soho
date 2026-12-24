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
	"encoding/base64"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/kinds"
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
		{Argv: []string{"-C", cwd, "rev-parse", "--show-toplevel"}, Stdout: gitTopLevel(fakeGitRoot) + "\n"},
	}); err != nil {
		t.Fatal(err)
	}
	return cwd, bin, env, ctx
}

// gitTopLevel spells a repository root the way `git rev-parse
// --show-toplevel` prints it: with forward slashes on every system, Windows
// included. It is the identity on macOS and Linux.
func gitTopLevel(root string) string { return filepath.ToSlash(root) }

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
	want := gitTopLevel(root) + "/.tmp/oppi-output"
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
	want := gitTopLevel(root) + "/.tmp/oppi-output"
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
	want := gitTopLevel(root) + "/a/" + gitTopLevel(root) + " {notaroot} {"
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

// --- correction round 1 (SOH-860 review): E1-E5 named tests ---

// TestWorkerEnvJailPreflightRefusesBeforeStaging is E1 (F1): the jail
// preflight builds its Start with the same resolved family the final start
// carries, so a worker.env entry the jail admission refuses (a name that
// pre-empts the session directory) refuses in the preflight — exit 2 with
// the fixed value-free message — before any reports/<name> staging and
// before a reopen could release the old worker.
func TestWorkerEnvJailPreflightRefusesBeforeStaging(t *testing.T) {
	// Mutations: dropping WorkerEnv (or its merge into the preflight's
	// EnvOverrides view) admits the preflight, stages the report directory
	// and refuses only at the final launch.
	f := newJailSpawnFixture(t, "claude")
	f.hc(t)
	other := filepath.Join(filepath.Dir(f.cwd), "other-session")
	if err := os.MkdirAll(other, 0o700); err != nil {
		t.Fatal(err)
	}
	f.ctx.Entries["worker_env_CLAUDE_CONFIG_DIR"] = core.ConfigEntry{Value: other, Source: "project"}
	conn := newFakeSpawnRPCConn(rpcHelloSuccess + "\n" + rpcRunSuccess + "\n")
	seedWorkerExitReceipt(t, conn)
	exit, _, stderr, calls := spawnHcExitWithConn(t, f.bin, []string{"worker", "--fresh", "--name", "w1", "--ai-jail", f.session}, f.ctx, f.env, f.cwd, conn)
	if exit == nil {
		t.Fatalf("spawn unexpectedly succeeded; stderr=%s", stderr.String())
	}
	assertRefusedBeforeTerminal(t, exit, "spawn: worker jail launch is invalid", conn, calls, stderr.String())
	if strings.Contains(stderr.String(), other) {
		t.Fatalf("the refusal printed the value: %s", stderr.String())
	}
	if _, err := os.Lstat(filepath.Join(f.sd, "reports", "w1")); !os.IsNotExist(err) {
		t.Fatalf("report directory was staged before the jail admission refused: %v", err)
	}
}

// TestWorkerEnvRefusesRawFileNames is E2 (F2): the loader normalizes keys
// before the family validates, so the resolver validates the raw spelling
// the loader preserved (ConfigEntry.Original): FOO-BAR, FOO.BAR, FOO@BAR
// and the empty worker.env. are refused with exit 2 naming the key as
// written — never silently renamed — at the resolver, the spawn and the
// environment layer alike.
func TestWorkerEnvRefusesRawFileNames(t *testing.T) {
	// Mutations: validating the normalized stored key instead of the raw
	// Original applies the reshaped name (FOO_BAR) instead of refusing.
	for _, raw := range []string{"worker.env.FOO-BAR=/from-file", "worker.env.FOO.BAR=/from-file", "worker.env.FOO@BAR=/from-file", "worker.env.= /from-file"} {
		t.Run(raw, func(t *testing.T) {
			ctx := &core.Config{Entries: make(map[string]core.ConfigEntry)}
			for _, pair := range core.ConfigTextPairs([]byte(raw + "\n")) {
				ctx.Entries[pair.Key] = core.ConfigEntry{Value: pair.Value, Source: "project", Original: pair.Original}
			}
			var refusal string
			func() {
				defer func() {
					if value := recover(); value != nil {
						refusal = value.(*platform.ExitError).Msg
					}
				}()
				resolveWorkerEnv(ctx, platform.Env{"SOHO_TRANSPORT": "hc"}, "", func(string, *core.Config, platform.Env, string) {})
			}()
			name, _, _ := strings.Cut(raw, "=")
			want := "spawn: " + name + " is not a valid key: NAME must match ^[A-Z_][A-Z0-9_]*$"
			if refusal != want {
				t.Fatalf("refusal=%q, want %q", refusal, want)
			}
		})
	}
	// The spawn path: the loader's stored shape (normalized key, raw
	// Original) refuses before any terminal.
	cwd, bin, env, ctx := workerEnvFixture(t, "/fake-repo-root")
	ctx.Entries["worker_env_FOO_BAR"] = core.ConfigEntry{Value: "/from-file", Source: "project", Original: "worker.env.FOO-BAR"}
	conn := newFakeSpawnRPCConn(rpcHelloSuccess + "\n" + rpcRunSuccess + "\n")
	exit, _, stderr, calls := spawnHcExitWithConn(t, bin, []string{"implementer"}, ctx, env, cwd, conn)
	assertRefusedBeforeTerminal(t, exit, "spawn: worker.env.FOO-BAR is not a valid key: NAME must match ^[A-Z_][A-Z0-9_]*$", conn, calls, stderr.String())
}

// TestWorkerEnvRefusesInvalidEnvLayerNames is E2's environment side (F2):
// SOHO_WORKER_ENV_<NAME> with an invalid NAME is refused exactly like the
// file — one fixed exit-2 message naming the key, never ignored.
func TestWorkerEnvRefusesInvalidEnvLayerNames(t *testing.T) {
	for _, name := range []string{"SOHO_WORKER_ENV_FOO-BAR", "SOHO_WORKER_ENV_", "SOHO_WORKER_ENV_PATH"} {
		t.Run(name, func(t *testing.T) {
			cwd, bin, env, ctx := workerEnvFixture(t, "/fake-repo-root")
			env[name] = "/from-env"
			conn := newFakeSpawnRPCConn(rpcHelloSuccess + "\n" + rpcRunSuccess + "\n")
			exit, _, stderr, _ := spawnHcExitWithConn(t, bin, []string{"implementer"}, ctx, env, cwd, conn)
			if exit == nil {
				t.Fatalf("spawn unexpectedly succeeded; stderr=%s", stderr.String())
			}
			if exit.Code != 2 || !strings.HasPrefix(exit.Msg, "spawn: worker.env.") {
				t.Fatalf("exit=(%d, %q), want the exit-2 family refusal (stderr %q)", exit.Code, exit.Msg, stderr.String())
			}
		})
	}
}

// TestWorkerEnvEmptyValuesAreNoAssignment: an empty value — from the file
// or the environment layer — is no assignment, like every other config key;
// a family that carries only empty values resolves to nil.
func TestWorkerEnvEmptyValuesAreNoAssignment(t *testing.T) {
	// Mutations: assigning the empty value carries an empty entry to the
	// worker instead of leaving it absent.
	envCase := &core.Config{Entries: make(map[string]core.ConfigEntry)}
	got := resolveWorkerEnv(envCase, platform.Env{"SOHO_TRANSPORT": "hc", "SOHO_WORKER_ENV_EMPTY": ""}, "", func(string, *core.Config, platform.Env, string) {})
	if got != nil {
		t.Fatalf("empty environment value produced an assignment: %v", got)
	}
	ctx := &core.Config{Entries: make(map[string]core.ConfigEntry)}
	for _, pair := range core.ConfigTextPairs([]byte("worker.env.EMPTY=\nworker.env.FULL=/value\n")) {
		ctx.Entries[pair.Key] = core.ConfigEntry{Value: pair.Value, Source: "project", Original: pair.Original}
	}
	got = resolveWorkerEnv(ctx, platform.Env{"SOHO_TRANSPORT": "hc"}, "", func(string, *core.Config, platform.Env, string) {})
	if len(got) != 1 || got["FULL"] != "/value" {
		t.Fatalf("resolved=%v, want only the non-empty entry", got)
	}
}

// reviewProbeInitRepo is the fixture's git init: the system git, a restricted
// environment (PATH and HOME only), no inherited Git redirect.
func workerEnvProbeInitRepo(t *testing.T, dir string) {
	t.Helper()
	env := workerEnvProbeGitEnv(t)
	cmd := exec.Command("git", "init", "-q", dir)
	cmd.Env = []string{"PATH=" + env["PATH"], "HOME=" + env["HOME"]}
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git init %s: %v: %s", dir, err, out)
	}
}

// workerEnvProbeGitEnv is a restricted environment for the fixture's git: the
// directory of the git on PATH and a temporary HOME, without reading the
// caller's environment (the archtest test environment boundary).
func workerEnvProbeGitEnv(t *testing.T) platform.Env {
	t.Helper()
	git, err := exec.LookPath("git")
	if err != nil {
		t.Skip("git missing: real repository fixture unavailable")
	}
	return platform.Env{"PATH": filepath.Dir(git), "HOME": t.TempDir()}
}

func workerEnvProbeSamePath(a, b string) bool {
	aa, err := filepath.EvalSymlinks(a)
	if err != nil {
		aa = a
	}
	bb, err := filepath.EvalSymlinks(b)
	if err != nil {
		bb = b
	}
	// Git prints a root with "/" on Windows, where the letter case and the
	// separator do not tell two paths apart.
	return platform.CanonPath(aa, platform.Current()) == platform.CanonPath(bb, platform.Current())
}

// TestWorkerEnvRepoRootIgnoresRedirectedGitEnv is E4 (F4): the {repo_root}
// probe runs Git with the repository-local environment removed, so a caller
// holding GIT_DIR, GIT_WORK_TREE or any other redirect variable (a Git hook,
// a subshell) cannot move the probe into the caller's repository.
func TestWorkerEnvRepoRootIgnoresRedirectedGitEnv(t *testing.T) {
	// Mutations: passing the caller's environment unchanged lets each
	// redirect variable answer for the caller's repository.
	root := t.TempDir()
	worker := filepath.Join(root, "worker")
	other := filepath.Join(root, "other")
	workerEnvProbeInitRepo(t, worker)
	workerEnvProbeInitRepo(t, other)
	clean := workerEnvProbeGitEnv(t)
	if got := workerRepoRoot(clean, worker); !workerEnvProbeSamePath(got, worker) {
		t.Fatalf("clean control root = %q, want worker cwd root %q", got, worker)
	}
	for _, name := range append(append([]string{}, gitLocalEnvVarsProbe()...), gitDiscoveryEnvVarsProbe()...) {
		t.Run(name, func(t *testing.T) {
			redirected := clean.Clone()
			switch name {
			case "GIT_DIR":
				redirected[name] = filepath.Join(other, ".git")
			case "GIT_WORK_TREE":
				redirected[name] = other
			default:
				redirected[name] = other
			}
			if got := workerRepoRoot(redirected, worker); !workerEnvProbeSamePath(got, worker) {
				t.Fatalf("%s redirected the worker cwd root: got %q, want %q", name, got, worker)
			}
		})
	}
}

// gitLocalEnvVarsProbe/gitDiscoveryEnvVarsProbe name the cleaned variables
// through the production lists so the sweep stays one mutation away from the
// code it guards.
func gitLocalEnvVarsProbe() []string     { return append([]string{}, gitLocalEnvVars...) }
func gitDiscoveryEnvVarsProbe() []string { return append([]string{}, gitDiscoveryEnvVars...) }

// TestWorkerEnvSpawnResolvesWorkerRepositoryUnderRedirectedGitEnv is E4's
// spawn side: with the caller's GIT_DIR/GIT_WORK_TREE aimed at another
// repository, a fresh native spawn still expands {repo_root} to the git
// top-level of the worker's own cwd.
func TestWorkerEnvSpawnResolvesWorkerRepositoryUnderRedirectedGitEnv(t *testing.T) {
	cwd, bin, _, env, ctx := hcSpawnFixture(t, "implementer", "pi")
	rules := append(hcFixtureRules(),
		fakecli.Rule{Argv: []string{"get", "t7", "--json"}, Stdout: hcReadyWorker},
		fakecli.Rule{Argv: []string{"read", "t7", "--lines", "0", "--json"}, Stdout: soh779ScreenJSON(t, "ready\nmodel • unavailable\n")},
	)
	if _, err := fakecli.Install(t, bin, "hc", rules); err != nil {
		t.Fatal(err)
	}
	other := filepath.Join(filepath.Dir(cwd), "other")
	workerEnvProbeInitRepo(t, cwd)
	workerEnvProbeInitRepo(t, other)
	gitBin, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	env["PATH"] = env["PATH"] + string(filepath.ListSeparator) + filepath.Dir(gitBin)
	env["GIT_DIR"] = filepath.Join(other, ".git")
	env["GIT_WORK_TREE"] = other
	ctx.Entries["worker_env_OPPI_OUTPUT_DIR"] = core.ConfigEntry{Value: "{repo_root}/.tmp/oppi-output", Source: "project"}
	cwdRoot, err := filepath.EvalSymlinks(cwd)
	if err != nil {
		t.Fatal(err)
	}
	start, _ := captureSpawn(t, bin, env, ctx, cwd, []string{"implementer"})
	if got := start.WorkerEnv["OPPI_OUTPUT_DIR"]; !workerEnvProbeSamePath(got, filepath.Join(cwdRoot, ".tmp", "oppi-output")) {
		t.Fatalf("OPPI_OUTPUT_DIR=%q, want the worker repository root, not the redirected %q", got, other)
	}
}

// TestWorkerEnvOpenCodeCatalogSeesTheFamily is E5 (F5): the pre-spawn
// OpenCode catalog reader runs in the worker's effective environment — the
// resolved family over the caller's — so OPENCODE_CONFIG_DIR the worker
// receives decides which catalog the listing check reads.
func TestWorkerEnvOpenCodeCatalogSeesTheFamily(t *testing.T) {
	// Mutations: deriving the catalog env from the caller alone sees the
	// caller's config dir and judges the worker's model against it.
	root := t.TempDir()
	bin := filepath.Join(root, "bin")
	if err := os.MkdirAll(bin, 0o700); err != nil {
		t.Fatal(err)
	}
	env := platform.Env{"PATH": bin, "HOME": root, "SOHO_TRANSPORT": "hc", "SOHO_FAKECLI_CONFIG": bin}
	ctx := &core.Config{Entries: make(map[string]core.ConfigEntry)}
	o := spawnOptions{model: "p/m", name: "w", workerEnv: map[string]string{"OPENCODE_CONFIG_DIR": "/worker-config"}}
	if _, err := fakecli.InstallWithOptions(t, bin, "opencode", []fakecli.Rule{{Argv: []string{"models"}, Stdout: "p/m\n"}}, fakecli.InstallOptions{CaptureEnv: []string{"OPENCODE_CONFIG_DIR"}}); err != nil {
		t.Fatal(err)
	}
	guardOpenCodeListedModel(&o, ctx, env, "opencode")
	calls, err := fakecli.ReadCalls(filepath.Join(bin, "opencode.calls.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	if len(calls) != 1 {
		t.Fatalf("opencode calls=%d, want one", len(calls))
	}
	if got := calls[0].Env["OPENCODE_CONFIG_DIR"]; got != "/worker-config" {
		t.Fatalf("pre-spawn catalog OPENCODE_CONFIG_DIR=%q, want worker.env value /worker-config", got)
	}
}

// TestWorkerEnvGrokCatalogSeesTheFamily is E5's Grok side: the catalog probe
// the real spawn issues through the hc backend carries the family in the
// exec request's environment, so GROK_HOME the worker receives decides the
// menu the effort warning is judged against.
func TestWorkerEnvGrokCatalogSeesTheFamily(t *testing.T) {
	cwd, bin, _, env, ctx := hcSpawnFixture(t, "implementer", "grok")
	env["SOHO_MODELS_TIMEOUT"] = "3"
	ctx.Entries["worker_env_GROK_HOME"] = core.ConfigEntry{Value: "/worker-profile", Source: "project"}
	reply := grokReply(t, [][2]any{{"custom/x", []string{"high"}}})
	body, err := json.Marshal(map[string]any{
		"code":   0,
		"stdout": base64.StdEncoding.EncodeToString([]byte(reply + "\n")),
	})
	if err != nil {
		t.Fatal(err)
	}
	rules := append(hcFixtureRules(),
		fakecli.Rule{Argv: []string{"get", "t7", "--json"}, Stdout: managedCoreRecord("t7", "implementer", "grok", "idle")},
		fakecli.Rule{Argv: []string{"exec"}, ArgvPrefix: true, Stdout: string(body) + "\n"},
	)
	if _, err := fakecli.InstallWithOptions(t, bin, "hc", rules, fakecli.InstallOptions{CaptureEnv: []string{"GROK_HOME"}}); err != nil {
		t.Fatal(err)
	}
	callerGrokListing(t, bin, "grok-4.6", "custom/x")
	conn := newFakeSpawnRPCConn(rpcHelloSuccess + "\n" + rpcRunSuccess + "\n")
	seedWorkerExitReceipt(t, conn)
	_, _, calls := spawnHcWithConn(t, bin, []string{"implementer", "--model", "custom/x", "--effort", "xhigh"}, ctx, env, cwd, conn)
	for _, call := range calls {
		if len(call.Argv) > 0 && call.Argv[0] == "exec" && !hcAccountProbeCall(call.Argv) {
			if got := call.Env["GROK_HOME"]; got != "/worker-profile" {
				t.Fatalf("catalog probe environment GROK_HOME=%q, want worker.env value /worker-profile", got)
			}
			return
		}
	}
	t.Fatal("no catalog exec call")
}

// TestWorkerEnvPiModelsSeesTheFamily is E5's pi-models side: the models.json
// declaration reads the worker's effective environment, so a
// PI_CODING_AGENT_DIR the worker receives decides which catalog the warning
// is judged against — the caller's profile no longer warns.
func TestWorkerEnvPiModelsSeesTheFamily(t *testing.T) {
	root := t.TempDir()
	caller := filepath.Join(root, "caller")
	worker := filepath.Join(root, "worker")
	for _, dir := range []string{caller, worker} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(caller, "models.json"), []byte(`{"providers":{"p":{"models":[]}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(worker, "models.json"), []byte(`{"providers":{"p":{"models":[{"id":"m","reasoning":true}]}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	env := platform.Env{"SOHO_DIR": root, "SOHO_NOWRITE": "1", "PI_CODING_AGENT_DIR": caller, "HERDR_WORKSPACE_ID": "ws", "HERDR_ENV": "1"}
	ctx := &core.Config{Entries: make(map[string]core.ConfigEntry)}
	o := spawnOptions{model: "p/m", workerEnv: map[string]string{"PI_CODING_AGENT_DIR": worker}}
	warnings := 0
	warnPiModelsJSON(&o, ctx, env, root, false, func(string, *core.Config, platform.Env, string) { warnings++ })
	if warnings != 0 {
		t.Fatalf("pre-spawn Pi models warning used caller profile instead of worker.env profile: warnings=%d", warnings)
	}
}

// TestWorkerEnvPiKeySeesTheFamily is E5's pi-key side: a key the family
// configures counts in the worker's effective environment whatever the Core
// probe says about the inherited environment.
func TestWorkerEnvPiKeySeesTheFamily(t *testing.T) {
	old := piKeyProbeCore
	t.Cleanup(func() { piKeyProbeCore = old })
	piKeyProbeCore = func(platform.Env, string) bool { return false }
	o := spawnOptions{workerEnv: map[string]string{"CUSTOM_AUTH": "configured"}}
	if !piKeyVariablePresent(&o, platform.Env{"SOHO_TRANSPORT": "hc"}, "CUSTOM_AUTH") {
		t.Fatal("worker.env CUSTOM_AUTH was not counted in the worker's effective environment")
	}
}

// TestWorkerEnvPreSpawnEnvPrecedence pins the single effective-environment
// builder (SOH-860 round 2): the caller's environment, then the family,
// then the --env-from snapshot, then the launch-profile overrides — the
// final start's exact order. The overrides view keeps the caller's
// environment out (the jail admission and the exec request carry only the
// explicit channels), and an absent family leaves the caller's environment
// byte for byte.
func TestWorkerEnvPreSpawnEnvPrecedence(t *testing.T) {
	// Mutations: family above the snapshot flips SNAP; profile below the
	// snapshot flips SHARED; a caller key leaking into the overrides view
	// breaks the jail-admission parity.
	base := platform.Env{"SHARED": "caller", "CALLER_ONLY": "caller"}
	o := spawnOptions{
		workerEnv:     map[string]string{"SHARED": "family", "FAMILY_ONLY": "family", "SNAP": "family"},
		envSnapshot:   map[string]string{"SHARED": "snapshot", "SNAP": "snapshot"},
		launchProfile: kinds.LaunchProfile{EnvOverrides: map[string]string{"SHARED": "profile", "PROF_ONLY": "profile"}},
	}
	eff := workerLaunchEnv(&o, "pi", base)
	want := platform.Env{"SHARED": "profile", "CALLER_ONLY": "caller", "FAMILY_ONLY": "family", "SNAP": "snapshot", "PROF_ONLY": "profile"}
	if !reflect.DeepEqual(eff, want) {
		t.Fatalf("effective=%v, want %v", eff, want)
	}
	if base["SHARED"] != "caller" || len(base) != 2 {
		t.Fatalf("the caller's environment was mutated: %v", base)
	}
	layers := preSpawnEnvOverrides(&o)
	if layers["SHARED"] != "profile" || layers["SNAP"] != "snapshot" {
		t.Fatalf("overrides=%v, want the channels in the final order", layers)
	}
	if _, leaked := layers["CALLER_ONLY"]; leaked {
		t.Fatalf("the caller's environment leaked into the overrides view: %v", layers)
	}
	bare := spawnOptions{}
	if got := workerLaunchEnv(&bare, "pi", base); len(got) != 2 || got["SHARED"] != "caller" {
		t.Fatalf("absent channels changed the environment: %v", got)
	}
	if got := preSpawnEnvOverrides(&bare); got != nil {
		t.Fatalf("absent channels produced overrides: %v", got)
	}
}

// TestWorkerEnvPiReadersPreferSnapshotOverFamily is E1 (round 2, F1): with
// family and snapshot different, every pi pre-spawn reader sees the
// --env-from winner — the models declaration reads the snapshot's
// models.json, the MCP listing runs with the snapshot's value, and the key
// presence resolves the merged channels (a profile-empty override above a
// family value makes the key absent, exactly as the final start leaves it).
func TestWorkerEnvPiReadersPreferSnapshotOverFamily(t *testing.T) {
	// Mutations: family above the snapshot in the builder sends the models
	// reader to the family's directory and the MCP listing the family's
	// value; both fail here.
	root := t.TempDir()
	caller := filepath.Join(root, "caller")
	family := filepath.Join(root, "family")
	snapshot := filepath.Join(root, "snapshot")
	for _, dir := range []string{caller, family, snapshot} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	emptyModels := []byte(`{"providers":{"p":{"models":[]}}}`)
	listedModels := []byte(`{"providers":{"p":{"models":[{"id":"m","reasoning":true}]}}}`)
	for dir, body := range map[string][]byte{caller: listedModels, family: emptyModels, snapshot: listedModels} {
		if err := os.WriteFile(filepath.Join(dir, "models.json"), body, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	env := platform.Env{"SOHO_DIR": root, "SOHO_NOWRITE": "1", "PI_CODING_AGENT_DIR": caller, "HERDR_WORKSPACE_ID": "ws", "HERDR_ENV": "1"}
	ctx := &core.Config{Entries: make(map[string]core.ConfigEntry)}

	t.Run("models reader", func(t *testing.T) {
		// The family dir lists nothing: were the family used, the reader
		// would warn. The snapshot dir lists the model: no warning.
		o := spawnOptions{model: "p/m", workerEnv: map[string]string{"PI_CODING_AGENT_DIR": family}, envSnapshot: map[string]string{"PI_CODING_AGENT_DIR": snapshot}}
		warnings := 0
		warnPiModelsJSON(&o, ctx, env, root, false, func(string, *core.Config, platform.Env, string) { warnings++ })
		if warnings != 0 {
			t.Fatalf("pi models reader ignored the --env-from winner: warnings=%d", warnings)
		}
		// The converse control: the snapshot empty where the family lists —
		// the snapshot still wins, so the model is unlisted and warns.
		o2 := spawnOptions{model: "p/m", workerEnv: map[string]string{"PI_CODING_AGENT_DIR": caller}, envSnapshot: map[string]string{"PI_CODING_AGENT_DIR": family}}
		warnings2 := 0
		warnPiModelsJSON(&o2, ctx, env, root, false, func(string, *core.Config, platform.Env, string) { warnings2++ })
		if warnings2 != 1 {
			t.Fatalf("snapshot did not win over the family: warnings=%d, want 1", warnings2)
		}
	})

	t.Run("mcp reader", func(t *testing.T) {
		cwd, bin, menv, mctx := workerEnvToolFixture(t, "implementer", "pi", []fakecli.Rule{
			{Argv: []string{"mcp", "list", "--json"}, Stdout: `{"servers":[{"name":"s1"}]}`},
		})
		menv["CANARY_HOME"] = "snapshot"
		mctx.Entries["worker_env_CANARY_HOME"] = core.ConfigEntry{Value: "family", Source: "project"}
		spawnHcExitWithConn(t, bin, []string{"implementer", "--fresh", "--mcp", "s1", "--env-from", "CANARY_HOME"}, mctx, menv, cwd, newFakeSpawnRPCConn(rpcHelloSuccess+"\n"+rpcRunSuccess+"\n"))
		if got := toolCallEnv(t, bin, "pi", "mcp", "list", "--json")["CANARY_HOME"]; got != "snapshot" {
			t.Fatalf("pi MCP reader CANARY_HOME=%q, want the --env-from winner snapshot", got)
		}
	})

	t.Run("key presence resolves the merged channels", func(t *testing.T) {
		old := piKeyProbeCore
		t.Cleanup(func() { piKeyProbeCore = old })
		piKeyProbeCore = func(platform.Env, string) bool { return false }
		snapOnly := spawnOptions{envSnapshot: map[string]string{"CUSTOM_AUTH": "from-snapshot"}}
		if !piKeyVariablePresent(&snapOnly, platform.Env{"SOHO_TRANSPORT": "hc"}, "CUSTOM_AUTH") {
			t.Fatal("a snapshot-supplied key was not present")
		}
		emptyAbove := spawnOptions{
			workerEnv:     map[string]string{"CUSTOM_AUTH": "family"},
			launchProfile: kinds.LaunchProfile{EnvOverrides: map[string]string{"CUSTOM_AUTH": ""}},
		}
		if piKeyVariablePresent(&emptyAbove, platform.Env{"SOHO_TRANSPORT": "hc"}, "CUSTOM_AUTH") {
			t.Fatal("a profile-empty override above a family value must leave the key absent, as the final start leaves it")
		}
	})
}

// TestWorkerEnvPiProviderDeclarationReadsWorkerAgentDir is E2 (round 2,
// F2): the provider declaration is read through the worker's effective
// environment — worker.env.PI_CODING_AGENT_DIR decides which models.json
// declares the key — so the key check refuses on the worker's declaration
// and the control refuses on a caller-supplied directory.
func TestWorkerEnvPiProviderDeclarationReadsWorkerAgentDir(t *testing.T) {
	// Mutations: reading PiAgentDir from the caller again makes the worker
	// case refuse on the caller's declaration (MISSING_AUTH).
	root := t.TempDir()
	caller := filepath.Join(root, "caller")
	worker := filepath.Join(root, "worker")
	for _, dir := range []string{caller, worker} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(caller, "models.json"), []byte(`{"providers":{"p":{"apiKey":"$MISSING_AUTH","models":[{"id":"m"}]}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(worker, "models.json"), []byte(`{"providers":{"p":{"apiKey":"$CUSTOM_AUTH","models":[{"id":"m"}]}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	old := piKeyProbeCore
	t.Cleanup(func() { piKeyProbeCore = old })
	piKeyProbeCore = func(platform.Env, string) bool { return false }
	env := platform.Env{"SOHO_TRANSPORT": "hc", "SOHO_DIR": root, "SOHO_NOWRITE": "1", "PI_CODING_AGENT_DIR": caller, "HERDR_WORKSPACE_ID": "ws", "HERDR_ENV": "1"}

	t.Run("worker declaration governs", func(t *testing.T) {
		// CUSTOM_AUTH is set (worker.env); the caller's MISSING_AUTH is not.
		// Only the worker's declaration accepts this spawn.
		o := spawnOptions{model: "p/m", workerEnv: map[string]string{"PI_CODING_AGENT_DIR": worker, "CUSTOM_AUTH": "configured"}}
		var recovered any
		func() {
			defer func() { recovered = recover() }()
			enforcePiKeyPresent(&o, env)
		}()
		if recovered != nil {
			t.Fatalf("pi key check used the caller's declaration instead of worker.env: %v", recovered)
		}
	})
	t.Run("control refuses on the caller-supplied directory", func(t *testing.T) {
		o := spawnOptions{model: "p/m", workerEnv: map[string]string{"PI_CODING_AGENT_DIR": caller}}
		var exit *platform.ExitError
		func() {
			defer func() {
				if value := recover(); value != nil {
					exit = value.(*platform.ExitError)
				}
			}()
			enforcePiKeyPresent(&o, env)
		}()
		if exit == nil || exit.Code != 7 {
			t.Fatalf("exit=%+v, want the startup family's exit 7 on the caller's MISSING_AUTH declaration", exit)
		}
	})
}

// workerEnvToolFixture is the hc fixture with the worker's own executable
// installed with rules and environment capture: the pre-spawn readers that
// run the worker's tool are observed with the environment they ran in.
func workerEnvToolFixture(t *testing.T, role, kind string, rules []fakecli.Rule) (cwd, bin string, env platform.Env, ctx *core.Config) {
	t.Helper()
	t.Setenv("SOHO_WORKEREXIT_TEST_PREFIX", "wx-test-")
	root := t.TempDir()
	cwd = filepath.Join(root, "repo")
	state := filepath.Join(root, "state")
	roles := filepath.Join(root, "roles")
	bin = filepath.Join(root, "bin")
	for _, dir := range []string{cwd, state, roles, bin, filepath.Join(root, "skill", "roles")} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(roles, role+".md"), []byte("---\nkind: "+kind+"\n---\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := fakecli.InstallWithOptions(t, bin, kind, rules, fakecli.InstallOptions{CaptureEnv: []string{"CANARY_HOME"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := fakecli.Install(t, bin, "herdr", nil); err != nil {
		t.Fatal(err)
	}
	// The spawn reaches the readers only past the Core caller read and the
	// fresh worker's readiness answers.
	hcRules := append(hcFixtureRules(),
		fakecli.Rule{Argv: []string{"get", "t7", "--json"}, Stdout: hcReadyWorker},
		fakecli.Rule{Argv: []string{"read", "t7", "--lines", "0", "--json"}, Stdout: "ready\n"},
	)
	if _, err := fakecli.Install(t, bin, "hc", hcRules); err != nil {
		t.Fatal(err)
	}
	env = platform.Env{
		"PATH": bin, "HOME": root, "TMPDIR": root, "SOHO_FAKECLI_CONFIG": bin,
		"SOHO_SKILL_DIR": filepath.Join(root, "skill"), "SOHO_ROLES": roles,
		"SOHO_DIR": state, "SOHO_TRANSPORT": "hc", "HC_TERMINAL_ID": "t1",
		"SOHO_LANES": "off", "SOHO_NOWRITE": "0", "SOHO_WAIT_POLL_MS": "1",
		"SOHO_WORKEREXIT_TEST_PREFIX": "wx-test-",
	}
	ctx = &core.Config{Entries: map[string]core.ConfigEntry{}}
	return cwd, bin, env, ctx
}

// toolCallEnv returns the captured environment of the first call whose argv
// starts with the given program words, from the fake's call log.
func toolCallEnv(t *testing.T, bin, name string, head ...string) map[string]string {
	t.Helper()
	calls, err := fakecli.ReadCalls(filepath.Join(bin, name+".calls.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	for _, call := range calls {
		if len(call.Argv) >= len(head) && strings.Join(call.Argv[:len(head)], " ") == strings.Join(head, " ") {
			return call.Env
		}
	}
	t.Fatalf("no %s call %q in the log", name, strings.Join(head, " "))
	return nil
}

// TestWorkerEnvPreSpawnMcpAndPiProbesSeeTheFamily is the F5 sweep's three
// further readers that run the worker's tool before the spawn: the codex MCP
// listing, the pi MCP listing and the pi extension capability probe each run
// in the worker's effective environment — the family over the caller's.
func TestWorkerEnvPreSpawnMcpAndPiProbesSeeTheFamily(t *testing.T) {
	t.Run("codex mcp list", func(t *testing.T) {
		cwd, bin, env, ctx := workerEnvToolFixture(t, "implementer", "codex", []fakecli.Rule{
			{Argv: []string{"mcp", "list", "--json"}, Stdout: `[]`},
		})
		ctx.Entries["worker_env_CANARY_HOME"] = core.ConfigEntry{Value: "/worker-home", Source: "project"}
		spawnHcExitWithConn(t, bin, []string{"implementer", "--mcp", "none"}, ctx, env, cwd, newFakeSpawnRPCConn(rpcHelloSuccess+"\n"+rpcRunSuccess+"\n"))
		if got := toolCallEnv(t, bin, "codex", "mcp", "list", "--json")["CANARY_HOME"]; got != "/worker-home" {
			t.Fatalf("codex listing CANARY_HOME=%q, want worker.env value /worker-home", got)
		}
	})
	t.Run("pi mcp list", func(t *testing.T) {
		cwd, bin, env, ctx := workerEnvToolFixture(t, "implementer", "pi", []fakecli.Rule{
			{Argv: []string{"mcp", "list", "--json"}, Stdout: `{"servers":[{"name":"s1"}]}`},
		})
		ctx.Entries["worker_env_CANARY_HOME"] = core.ConfigEntry{Value: "/worker-home", Source: "project"}
		spawnHcExitWithConn(t, bin, []string{"implementer", "--mcp", "s1"}, ctx, env, cwd, newFakeSpawnRPCConn(rpcHelloSuccess+"\n"+rpcRunSuccess+"\n"))
		if got := toolCallEnv(t, bin, "pi", "mcp", "list", "--json")["CANARY_HOME"]; got != "/worker-home" {
			t.Fatalf("pi listing CANARY_HOME=%q, want worker.env value /worker-home", got)
		}
	})
	t.Run("pi extension capability probe", func(t *testing.T) {
		if runtime.GOOS == "windows" {
			t.Skip("spawn runs the pi --help probe on macOS and Linux only: the pi shutdown extension it admits does not exist on Windows")
		}
		cwd, bin, env, ctx := workerEnvToolFixture(t, "implementer", "pi", []fakecli.Rule{
			{Argv: []string{"--help"}, Stdout: "Usage: pi [options]\n  -e, --extensions <path>\n"},
		})
		ctx.Entries["worker_env_CANARY_HOME"] = core.ConfigEntry{Value: "/worker-home", Source: "project"}
		spawnHcExitWithConn(t, bin, []string{"implementer"}, ctx, env, cwd, newFakeSpawnRPCConn(rpcHelloSuccess+"\n"+rpcRunSuccess+"\n"))
		if got := toolCallEnv(t, bin, "pi", "--help")["CANARY_HOME"]; got != "/worker-home" {
			t.Fatalf("pi --help probe CANARY_HOME=%q, want worker.env value /worker-home", got)
		}
	})
}

// --- correction round 2 (SOH-860 review round 1): F1/F2 named tests ---

// workerEnvWrongPrefixRefusal is the family's fixed reason for a key the
// loader folds into the family without its own spelling (SOH-867).
const workerEnvWrongPrefixRefusal = " is not a worker.env key; the family is spelled worker.env.<NAME>"

// TestWorkerEnvRefusesWrongPrefixKeysOnHC is F2's native Core side
// (card SOH-867): a config-file key that NormalizeKey folds into the family
// without the dotted prefix — a wrong separator, the loader's own stored
// spelling — ends the spawn with exit 2 and that fixed reason before any
// terminal exists, instead of being applied under the reshaped name.
func TestWorkerEnvRefusesWrongPrefixKeysOnHC(t *testing.T) {
	// Mutations: dropping core.WorkerEnvKeyRefusal applies the entry under
	// the normalized NAME and opens a terminal.
	for _, raw := range []string{"worker-env.FOO", "worker_env_FOO", "worker  .env.FOO", "worker-env.PATH"} {
		t.Run(raw, func(t *testing.T) {
			ctx := &core.Config{Entries: make(map[string]core.ConfigEntry)}
			for _, pair := range core.ConfigTextPairs([]byte(raw + "=/fixture/value\n")) {
				ctx.Entries[pair.Key] = core.ConfigEntry{Value: pair.Value, Source: "project", Original: pair.Original}
			}
			cwd, bin, env, _ := workerEnvFixture(t, "/fake-repo-root")
			conn := newFakeSpawnRPCConn(rpcHelloSuccess + "\n" + rpcRunSuccess + "\n")
			exit, _, stderr, calls := spawnHcExitWithConn(t, bin, []string{"implementer"}, ctx, env, cwd, conn)
			assertRefusedBeforeTerminal(t, exit, "spawn: "+raw+workerEnvWrongPrefixRefusal, conn, calls, stderr.String())
			if strings.Contains(stderr.String(), "/fixture/value") {
				t.Fatalf("the refusal printed the value: %s", stderr.String())
			}
		})
	}
}

// TestWorkerEnvRefusesWrongPrefixKeysOnLegacy is F2's legacy side: the same
// refusal on the transport that never applies the family — the resolver
// judges the key before the transport branch, so a legacy spawn exits 2 with
// the same message and starts no agent.
func TestWorkerEnvRefusesWrongPrefixKeysOnLegacy(t *testing.T) {
	// Mutations: moving the spelling check below the transport branch lets
	// the legacy spawn warn "not applied" and start the agent.
	root := t.TempDir()
	cwd, state := filepath.Join(root, "repo"), filepath.Join(root, "state")
	roles, bin := filepath.Join(root, "roles"), filepath.Join(root, "bin")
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
	env := platform.Env{
		"PATH": bin, "HOME": root, "TMPDIR": root, "SOHO_FAKECLI_CONFIG": bin,
		"SOHO_SKILL_DIR": filepath.Join(root, "skill"), "SOHO_ROLES": roles,
		"SOHO_DIR": state, "HERDR_WORKSPACE_ID": "ws", "HERDR_ENV": "1",
		"HERDR_PANE_ID": "p1", "SOHO_LANES": "off", "SOHO_LAYOUT": "split",
		"SOHO_REGRID": "off", "SOHO_WAIT_POLL_MS": "1", "SOHO_REUSE_WORKERS": "off",
	}
	ctx := &core.Config{Entries: make(map[string]core.ConfigEntry)}
	for _, pair := range core.ConfigTextPairs([]byte("worker-env.FOO=/fixture/value\n")) {
		ctx.Entries[pair.Key] = core.ConfigEntry{Value: pair.Value, Source: "project", Original: pair.Original}
	}
	oldOut, oldErr := platform.Stdout, platform.Stderr
	var stderr strings.Builder
	platform.Stdout, platform.Stderr = &strings.Builder{}, &stderr
	t.Cleanup(func() { platform.Stdout, platform.Stderr = oldOut, oldErr })
	var exit *platform.ExitError
	func() {
		defer func() {
			if value := recover(); value != nil {
				exit, _ = value.(*platform.ExitError)
			}
		}()
		CmdSpawn([]string{"worker"}, ctx, env, cwd)
	}()
	if exit == nil {
		t.Fatalf("the legacy spawn did not refuse; stderr %q", stderr.String())
	}
	if exit.Code != 2 || exit.Msg != "spawn: worker-env.FOO"+workerEnvWrongPrefixRefusal {
		t.Fatalf("exit=(%d, %q), want the exit-2 family refusal (stderr %q)", exit.Code, exit.Msg, stderr.String())
	}
	if strings.Contains(stderr.String(), "worker.env is not applied on the legacy transport") {
		t.Fatalf("the legacy warn ran before the refusal: %q", stderr.String())
	}
	calls, err := fakecli.ReadCalls(filepath.Join(bin, "herdr.calls.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	for _, call := range calls {
		if len(call.Argv) >= 2 && call.Argv[0] == "agent" && call.Argv[1] == "start" {
			t.Fatalf("the legacy spawn started an agent: %v", call.Argv)
		}
	}
}

// TestWorkerEnvAppliesTheDottedSpellingIsUnchanged is the control for F2:
// the family's own spelling still resolves and reaches the worker, so the
// new rule refuses only the keys that are not the family's.
func TestWorkerEnvAppliesTheDottedSpellingIsUnchanged(t *testing.T) {
	root := filepath.Join(t.TempDir(), "fake-repo")
	cwd, bin, env, ctx := workerEnvFixture(t, root)
	ctx.Entries["worker_env_TOOL_OUTPUT_DIR"] = core.ConfigEntry{Value: "{repo_root}/.tmp/tool-output", Source: "project", Original: "worker.env.TOOL_OUTPUT_DIR"}
	conn := newFakeSpawnRPCConn(rpcHelloSuccess + "\n" + rpcRunSuccess + "\n")
	spawnHcExitWithConn(t, bin, []string{"implementer"}, ctx, env, cwd, conn)
	_, params := parseTerminalRunReq(t, conn.getWritten())
	envMap, _ := params["env"].(map[string]any)
	if envMap["TOOL_OUTPUT_DIR"] != gitTopLevel(root)+"/.tmp/tool-output" {
		t.Fatalf("dotted-spelling entry lost or unexpanded: %v", envMap)
	}
}

// TestWorkerEnvCredentialRuleIsTheSuffixRule is F4's named test: the
// credential rule of core.WorkerEnvNameRefusal is the underscore-suffixed
// suffix, so a name merely *about* a credential (PASSWORD, TOKEN, SECRET,
// KEY, a provider's own access-key name) is applied, while the suffixed
// names are refused. The documentation states exactly this.
func TestWorkerEnvCredentialRuleIsTheSuffixRule(t *testing.T) {
	// Mutations: matching the bare words instead of the suffixed names
	// refuses the applied ones (or widens the family's promise).
	for _, name := range []string{"PASSWORD", "TOKEN", "SECRET", "KEY", "AWS_ACCESS_KEY_ID"} {
		t.Run("applies/"+name, func(t *testing.T) {
			root := filepath.Join(t.TempDir(), "fake-repo")
			cwd, bin, env, ctx := workerEnvFixture(t, root)
			ctx.Entries["worker_env_"+name] = core.ConfigEntry{Value: "/fixture/value", Source: "project", Original: "worker.env." + name}
			conn := newFakeSpawnRPCConn(rpcHelloSuccess + "\n" + rpcRunSuccess + "\n")
			spawnHcExitWithConn(t, bin, []string{"implementer"}, ctx, env, cwd, conn)
			_, params := parseTerminalRunReq(t, conn.getWritten())
			envMap, _ := params["env"].(map[string]any)
			if envMap[name] != "/fixture/value" {
				t.Fatalf("worker.env.%s did not reach the worker: %v", name, envMap)
			}
		})
	}
	for _, name := range []string{"DB_PASSWORD", "GITHUB_TOKEN", "OPENAI_API_KEY", "MY_SECRET", "AWS_SECRET_ACCESS_KEY"} {
		t.Run("refuses/"+name, func(t *testing.T) {
			cwd, bin, env, ctx := workerEnvFixture(t, "/fake-repo-root")
			ctx.Entries["worker_env_"+name] = core.ConfigEntry{Value: "/fixture/value", Source: "project", Original: "worker.env." + name}
			conn := newFakeSpawnRPCConn(rpcHelloSuccess + "\n" + rpcRunSuccess + "\n")
			exit, _, stderr, calls := spawnHcExitWithConn(t, bin, []string{"implementer"}, ctx, env, cwd, conn)
			assertRefusedBeforeTerminal(t, exit, "spawn: worker.env."+name+" is a reserved name", conn, calls, stderr.String())
		})
	}
}

// TestWorkerEnvRefusalFollowsEarlierSpawnWarnings is F5's named test: the
// resolver is not the first thing a spawn does. On the legacy transport a
// worker.path_prepend warning is printed before the family's refusal, so the
// feature map must not claim the resolution precedes every warning.
func TestWorkerEnvRefusalFollowsEarlierSpawnWarnings(t *testing.T) {
	// Mutations: resolving the family before worker.path_prepend removes
	// the warning from a refused spawn.
	root := t.TempDir()
	cwd, state := filepath.Join(root, "repo"), filepath.Join(root, "state")
	roles, bin := filepath.Join(root, "roles"), filepath.Join(root, "bin")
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
	env := platform.Env{
		"PATH": bin, "HOME": root, "TMPDIR": root, "SOHO_FAKECLI_CONFIG": bin,
		"SOHO_SKILL_DIR": filepath.Join(root, "skill"), "SOHO_ROLES": roles,
		"SOHO_DIR": state, "HERDR_WORKSPACE_ID": "ws", "HERDR_ENV": "1",
		"HERDR_PANE_ID": "p1", "SOHO_LANES": "off", "SOHO_LAYOUT": "split",
		"SOHO_REGRID": "off", "SOHO_WAIT_POLL_MS": "1", "SOHO_REUSE_WORKERS": "off",
	}
	ctx := &core.Config{Entries: make(map[string]core.ConfigEntry), Order: []string{"worker_path_prepend", "worker_env_FOO"}}
	ctx.Entries["worker_path_prepend"] = core.ConfigEntry{Value: bin, Source: "project", Original: "worker.path_prepend"}
	ctx.Entries["worker_env_FOO"] = core.ConfigEntry{Value: "/fixture/value", Source: "project", Original: "worker-env.FOO"}
	oldOut, oldErr := platform.Stdout, platform.Stderr
	var stderr strings.Builder
	platform.Stdout, platform.Stderr = &strings.Builder{}, &stderr
	t.Cleanup(func() { platform.Stdout, platform.Stderr = oldOut, oldErr })
	var exit *platform.ExitError
	func() {
		defer func() {
			if value := recover(); value != nil {
				exit, _ = value.(*platform.ExitError)
			}
		}()
		CmdSpawn([]string{"worker"}, ctx, env, cwd)
	}()
	if exit == nil || exit.Code != 2 || !strings.HasPrefix(exit.Msg, "spawn: worker-env.FOO") {
		t.Fatalf("the spawn did not refuse the family key (exit %#v); stderr %q", exit, stderr.String())
	}
	if !strings.Contains(stderr.String(), "worker.path_prepend is not applied on the legacy transport") {
		t.Fatalf("the earlier warning is missing, so the ordering claim is unproven: %q", stderr.String())
	}
}
