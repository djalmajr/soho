package spawn

// SOH-781: worker.path_prepend is a colon-separated list of absolute
// directories a native Core worker gets prepended to its own PATH at exec.
// These tests run the real spawn against the package's fake Core: the
// resolved directories are read from the captured transport.Start, the
// wrapped argv from the terminal.run params, and the refusals are asserted
// before any connection to Core exists. The legacy transport and Windows
// warn once that the key is not applied and start normally.

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/testutil/fakecli"
)

// soh781Fixture is the hc pi implementer fixture with the fake hc installed.
func soh781Fixture(t *testing.T) (cwd, bin, state string, env platform.Env, ctx *core.Config) {
	t.Helper()
	cwd, bin, state, env, ctx = hcSpawnFixture(t, "implementer", "pi")
	rules := append(hcFixtureRules(),
		fakecli.Rule{Argv: []string{"get", "t7", "--json"}, Stdout: hcReadyWorker},
		// SOH-779: the fresh hc pi proves readiness through the pi footer on
		// its own screen; the fixture answers the start read with it.
		fakecli.Rule{Argv: []string{"read", "t7", "--lines", "0", "--json"}, Stdout: soh779ScreenJSON(t, "ready\nmodel • unavailable\n")},
	)
	if _, err := fakecli.Install(t, bin, "hc", rules); err != nil {
		t.Fatal(err)
	}
	return cwd, bin, state, env, ctx
}

func skipSoh781OnWindows(t *testing.T) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("worker.path_prepend warns on Windows; TestSoh781WarnsOnWindows covers it")
	}
}

// TestSoh781SpawnCarriesPathPrependAndWrapsTheLaunch: a spawn with the key
// carries the resolved directories in transport.Start.PathPrepend — the
// ~/ entry expanded against the caller's HOME at spawn — and the launch
// argv wraps with the prepend, the agent's own args and the resolved
// executable travelling after the fixed script.
func TestSoh781SpawnCarriesPathPrependAndWrapsTheLaunch(t *testing.T) {
	// Mutations: (carry) dropping PathPrepend from the Start literal;
	// (expand) skipping the ~/ expansion against the caller's HOME;
	// (wrap) changing the fixed script or its position in the argv.
	skipSoh781OnWindows(t)
	cwd, bin, _, env, ctx := soh781Fixture(t)
	rootDir := filepath.Dir(cwd)
	d1 := filepath.Join(rootDir, "bin")
	d2 := filepath.Join(rootDir, "tool")
	for _, dir := range []string{d1, d2} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	env["SOHO_WORKER_PATH_PREPEND"] = d1 + ":~/tool"

	// The Start carries the resolved directories: the absolute entry and
	// the ~ entry expanded against the caller's HOME at spawn.
	start, _ := captureSpawn(t, bin, env, ctx, cwd, []string{"implementer"})
	if got, want := strings.Join(start.PathPrepend, "\x00"), strings.Join([]string{d1, d2}, "\x00"); got != want {
		t.Fatalf("Start.PathPrepend=%q, want %q", got, want)
	}

	// The launch argv wraps with the prepend; the agent's own args and
	// the resolved executable travel after the fixed script. A fresh
	// fixture: the first spawn wrote its roster row, and a second spawn
	// over the same state would take the reuse path instead.
	cwd2, bin2, _, env2, ctx2 := soh781Fixture(t)
	// Absolute entries here: the ~/ expansion is proved by the carry
	// assertion above, and this fixture's HOME is its own root.
	env2["SOHO_WORKER_PATH_PREPEND"] = d1 + ":" + d2
	res := core.ResolveRoleSettings("implementer", ctx2, env2, cwd2, core.RoleFlags{})
	agent := hcAgentArgs(t, "implementer", res, ctx2, env2, cwd2)
	conn := newFakeSpawnRPCConn(rpcHelloSuccess + "\n" + rpcRunSuccess + "\n")
	spawnHcWithConn(t, bin2, []string{"implementer"}, ctx2, env2, cwd2, conn)
	_, params := parseTerminalRunReq(t, conn.getWritten())
	got := runArgv(t, params)
	script := `PATH='` + d1 + `':'` + d2 + `':$PATH; export PATH; exec "$0" "$@"`
	want := append([]string{"/bin/sh", "-c", script, filepath.Join(bin2, "pi")}, agent...)
	if strings.Join(got, "\x00") != strings.Join(want, "\x00") {
		t.Fatalf("argv=%q, want %q", got, want)
	}
}

// TestSoh781SpawnWithoutTheKeyIsByteIdentical: the compatibility control —
// an absent key leaves the launch exactly as before SOH-781: no
// PathPrepend, the plain argv, and no warning. An empty value is the same
// as absent.
func TestSoh781SpawnWithoutTheKeyIsByteIdentical(t *testing.T) {
	// Mutation: treating an unset/empty key as present wraps the argv or
	// warns.
	skipSoh781OnWindows(t)
	for _, tc := range []struct {
		name string
		set  bool
	}{
		{"unset", false},
		{"empty", true},
	} {
		t.Run("SOHO_WORKER_PATH_PREPEND="+tc.name, func(t *testing.T) {
			// A fresh fixture per spawn: each spawn writes its roster row,
			// and a second spawn over the same state would take the reuse
			// path instead of launching.
			cwd, bin, _, env, ctx := soh781Fixture(t)
			if tc.set {
				// The empty value stays absent: Cfg skips empty env values.
				env["SOHO_WORKER_PATH_PREPEND"] = ""
			}
			start, _ := captureSpawn(t, bin, env, ctx, cwd, []string{"implementer"})
			if start.PathPrepend != nil {
				t.Fatalf("Start.PathPrepend=%v, want nil", start.PathPrepend)
			}
			res := core.ResolveRoleSettings("implementer", ctx, env, cwd, core.RoleFlags{})
			agent := hcAgentArgs(t, "implementer", res, ctx, env, cwd)
			cwd2, bin2, _, env2, ctx2 := soh781Fixture(t)
			if tc.set {
				env2["SOHO_WORKER_PATH_PREPEND"] = ""
			}
			conn := newFakeSpawnRPCConn(rpcHelloSuccess + "\n" + rpcRunSuccess + "\n")
			_, stderr, _ := spawnHcWithConn(t, bin2, []string{"implementer"}, ctx2, env2, cwd2, conn)
			_, params := parseTerminalRunReq(t, conn.getWritten())
			got := runArgv(t, params)
			want := append([]string{filepath.Join(bin2, "pi")}, agent...)
			if strings.Join(got, "\x00") != strings.Join(want, "\x00") {
				t.Fatalf("argv=%q, want the unwrapped %q", got, want)
			}
			if strings.Contains(stderr.String(), "path_prepend") {
				t.Fatalf("an absent or empty key warned: %q", stderr.String())
			}
		})
	}
}

// TestSoh781SpawnReadsTheProjectLayer: the key resolves through the
// loader's layers like any other key — a project entry carries the same
// directories the environment layer would.
func TestSoh781SpawnReadsTheProjectLayer(t *testing.T) {
	skipSoh781OnWindows(t)
	cwd, bin, _, env, ctx := soh781Fixture(t)
	dir := filepath.Join(filepath.Dir(cwd), "bin")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	ctx.Entries["worker_path_prepend"] = core.ConfigEntry{Value: dir, Source: "project"}
	start, _ := captureSpawn(t, bin, env, ctx, cwd, []string{"implementer"})
	if got, want := strings.Join(start.PathPrepend, "\x00"), dir; got != want {
		t.Fatalf("Start.PathPrepend=%q, want %q", got, want)
	}
}

// TestSoh781KeyResolvesLikeOtherConfigKeys: the key is registered like the
// other worker keys — config set/get/unset accept the dotted spelling, and
// the normalized stored key resolves through the layers exactly as
// `config get` prints it (cmdConfigGet's default branch: ConfigKeyOk on the
// raw argument, then Cfg over the normalized key).
func TestSoh781KeyResolvesLikeOtherConfigKeys(t *testing.T) {
	if !core.ConfigKeyOk("worker.path_prepend") {
		t.Fatal("config set/get refused worker.path_prepend")
	}
	dir := t.TempDir()
	key := core.NormalizeKey("worker.path_prepend")
	if key != "worker_path_prepend" {
		t.Fatalf("NormalizeKey=%q", key)
	}
	ctx := &core.Config{Entries: map[string]core.ConfigEntry{key: {Value: dir, Source: "project"}}}
	if got := core.Cfg(ctx, key, "", platform.Env{}); got != dir {
		t.Fatalf("Cfg=%q, want %q", got, dir)
	}
	if got := core.Cfg(ctx, key, "", platform.Env{"SOHO_WORKER_PATH_PREPEND": "/tmp/override"}); got != "/tmp/override" {
		t.Fatalf("Cfg env layer=%q, want /tmp/override", got)
	}
}

// TestSoh781RefusesBadEntriesBeforeAnyEffect: a relative entry, an entry
// that is not an existing directory and an empty entry end the spawn with
// exit 2 and the fixed one-line message naming the entry as written, before
// any terminal exists. The ~/ entry is refused by its expanded state but
// named as written.
func TestSoh781RefusesBadEntriesBeforeAnyEffect(t *testing.T) {
	// Mutations: dropping any of the three entry rules lets the matching
	// row through to a terminal.
	skipSoh781OnWindows(t)
	root := t.TempDir()
	file := filepath.Join(root, "afile")
	if err := os.WriteFile(file, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	d1 := filepath.Join(root, "bin")
	d2 := filepath.Join(root, "tool")
	for _, dir := range []string{d1, d2} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	missing := filepath.Join(root, "nope")
	for _, tc := range []struct {
		name  string
		value string
		want  string
	}{
		{"relative entry", "relative/bin", "spawn: worker.path_prepend: 'relative/bin' must be an absolute path"},
		{"bare ~", "~", "spawn: worker.path_prepend: '~' must be an absolute path"},
		{"empty entry", d1 + "::" + d2, "spawn: worker.path_prepend: '' must be an absolute path"},
		{"missing directory", missing, "spawn: worker.path_prepend: '" + missing + "' is not an existing directory"},
		{"a file, not a directory", file, "spawn: worker.path_prepend: '" + file + "' is not an existing directory"},
		{"~/ refused by its expanded state, named as written", "~/nope", "spawn: worker.path_prepend: '~/nope' is not an existing directory"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cwd, bin, _, env, ctx := soh781Fixture(t)
			env["SOHO_WORKER_PATH_PREPEND"] = tc.value
			conn := newFakeSpawnRPCConn(rpcHelloSuccess + "\n" + rpcRunSuccess + "\n")
			exit, _, stderr, calls := spawnHcExitWithConn(t, bin, []string{"implementer"}, ctx, env, cwd, conn)
			assertRefusedBeforeTerminal(t, exit, tc.want, conn, calls, stderr.String())
		})
	}
}

// TestSoh781RefusesColonEntry: the colon rule is the value grammar's own
// guard. The spawn splits the value on ':' before the entry rule sees it,
// so no key value can carry a colon into an entry; the rule itself is part
// of the contract and is pinned here, with a control entry that passes.
func TestSoh781RefusesColonEntry(t *testing.T) {
	dir := t.TempDir()
	if got, refusal := pathPrependEntry("/abs:with:colon", dir); got != "" || refusal != "'/abs:with:colon' must not contain ':'" {
		t.Fatalf("pathPrependEntry=%q, %q; want the empty result and the fixed colon refusal", got, refusal)
	}
	if runtime.GOOS == "windows" {
		// Every absolute Windows path carries a colon after its drive; the
		// spawn never reads the value there (TestSoh979PathPrependOnWindows).
		return
	}
	if got, refusal := pathPrependEntry(dir, dir); got != dir || refusal != "" {
		t.Fatalf("control pathPrependEntry=%q, %q; want the directory and no refusal", got, refusal)
	}
}

// soh781LegacyRunner builds the legacy fixture and returns one spawn over it:
// the agent start argv and the stderr of a spawn with the given
// worker.path_prepend value ("" leaves the key unset).
func soh781LegacyRunner(t *testing.T) func(pathPrepend string) ([]string, string) {
	t.Helper()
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
	return func(pathPrepend string) ([]string, string) {
		env := platform.Env{
			"PATH": bin, "HOME": root, "TMPDIR": root, "SOHO_FAKECLI_CONFIG": bin,
			"SOHO_SKILL_DIR": filepath.Join(root, "skill"), "SOHO_ROLES": roles,
			"SOHO_DIR": state, "HERDR_WORKSPACE_ID": "ws", "HERDR_ENV": "1",
			"HERDR_PANE_ID": "p1", "SOHO_LANES": "off", "SOHO_LAYOUT": "split",
			"SOHO_REGRID": "off", "SOHO_WAIT_POLL_MS": "1",
			"SOHO_REUSE_WORKERS": "off",
		}
		if pathPrepend != "" {
			env["SOHO_WORKER_PATH_PREPEND"] = pathPrepend
		}
		ctx := &core.Config{Entries: map[string]core.ConfigEntry{}}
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
		t.Fatalf("no agent start call (path_prepend=%q); stderr %q", pathPrepend, stderr.String())
		return nil, stderr.String()
	}
}

// TestSoh781WarnsOnLegacyTransport: the legacy transport cannot apply the
// key — the agent start argv stays plain and the spawn warns once that the
// key is not applied.
func TestSoh781WarnsOnLegacyTransport(t *testing.T) {
	// Mutation: dropping the transport condition silences the warning or
	// changes the legacy start argv.
	run := soh781LegacyRunner(t)
	dir := t.TempDir()
	plain, plainErr := run("")
	if len(plain) == 0 || plain[len(plain)-1] != "two words" {
		t.Fatalf("plain agent start argv=%q", plain)
	}
	if strings.Contains(plainErr, "path_prepend") {
		t.Fatalf("the absent key warned: %q", plainErr)
	}
	got, gotErr := run(dir)
	if strings.Join(got, "\x00") != strings.Join(plain, "\x00") {
		t.Fatalf("worker.path_prepend changed the legacy agent start argv: got %q, want %q", got, plain)
	}
	if !strings.Contains(gotErr, "worker.path_prepend is not applied on the legacy transport") {
		t.Fatalf("the legacy transport did not warn: %q", gotErr)
	}
}

// soh781Program is the fixture's pi as spawn resolves it: a Windows host adds
// the extension that PATHEXT names.
func soh781Program(bin string) string {
	if runtime.GOOS == "windows" {
		return filepath.Join(bin, "pi.EXE")
	}
	return filepath.Join(bin, "pi")
}

// TestSoh781WarnsOnWindows: on Windows the key cannot be applied — the
// spawn warns once that it is not applied and launches the plain argv
// (no /bin/sh wrap).
func TestSoh781WarnsOnWindows(t *testing.T) {
	// Mutation: dropping the platform check lets the Windows spawn wrap
	// with /bin/sh, or silence the warning.
	setStartupPlatform(t, "win32")
	cwd, bin, _, env, ctx := soh781Fixture(t)
	dir := filepath.Join(filepath.Dir(cwd), "bin")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	env["SOHO_WORKER_PATH_PREPEND"] = dir
	conn := newFakeSpawnRPCConn(rpcHelloSuccess + "\n" + rpcRunSuccess + "\n")
	exit, _, stderr, _ := spawnHcExitWithConn(t, bin, []string{"implementer"}, ctx, env, cwd, conn)
	if exit != nil {
		t.Fatalf("worker.path_prepend on Windows exited: %+v\nstderr: %s", exit, stderr.String())
	}
	if !strings.Contains(stderr.String(), "worker.path_prepend is not applied on Windows") {
		t.Fatalf("Windows did not warn: %q", stderr.String())
	}
	res := core.ResolveRoleSettings("implementer", ctx, env, cwd, core.RoleFlags{})
	agent := hcAgentArgs(t, "implementer", res, ctx, env, cwd)
	_, params := parseTerminalRunReq(t, conn.getWritten())
	got := runArgv(t, params)
	want := append([]string{soh781Program(bin)}, agent...)
	if strings.Join(got, "\x00") != strings.Join(want, "\x00") {
		t.Fatalf("argv=%q, want the unwrapped %q on Windows", got, want)
	}
}

// TestSoh979PathPrependOnWindows is class F2.1: on Windows the key is not
// applied on either transport, and no value of it can end the spawn, because
// the value is never parsed there: a drive's colon is not a list separator.
// The spawn warns exactly once and launches the plain argv; an empty value is
// an absent key and stays silent.
func TestSoh979PathPrependOnWindows(t *testing.T) {
	for _, tc := range []struct {
		name, value string
		warnings    int
	}{
		{"one path", `D:\tools\bin`, 1},
		{"two paths", `D:\tools\bin;E:\more\bin`, 1},
		{"two paths joined by a colon", `D:\tools\bin:E:\more\bin`, 1},
		{"invalid value", "relative/bin::~", 1},
		{"empty value", "", 0},
	} {
		t.Run("hc/"+tc.name, func(t *testing.T) {
			setStartupPlatform(t, "win32")
			cwd, bin, _, env, ctx := soh781Fixture(t)
			env["SOHO_WORKER_PATH_PREPEND"] = tc.value
			res := core.ResolveRoleSettings("implementer", ctx, env, cwd, core.RoleFlags{})
			agent := hcAgentArgs(t, "implementer", res, ctx, env, cwd)
			conn := newFakeSpawnRPCConn(rpcHelloSuccess + "\n" + rpcRunSuccess + "\n")
			exit, _, stderr, _ := spawnHcExitWithConn(t, bin, []string{"implementer"}, ctx, env, cwd, conn)
			if exit != nil {
				t.Fatalf("path_prepend=%q ended the spawn: %+v", tc.value, exit)
			}
			if got := strings.Count(stderr.String(), "worker.path_prepend is not applied on Windows"); got != tc.warnings {
				t.Fatalf("path_prepend=%q warned %d time(s), want %d: %q", tc.value, got, tc.warnings, stderr.String())
			}
			_, params := parseTerminalRunReq(t, conn.getWritten())
			want := append([]string{soh781Program(bin)}, agent...)
			if got := runArgv(t, params); strings.Join(got, "\x00") != strings.Join(want, "\x00") {
				t.Fatalf("argv=%q, want the unwrapped %q", got, want)
			}
		})
		t.Run("legacy/"+tc.name, func(t *testing.T) {
			setStartupPlatform(t, "win32")
			argv, stderr := soh781LegacyRunner(t)(tc.value)
			if len(argv) == 0 || argv[len(argv)-1] != "two words" {
				t.Fatalf("agent start argv=%q", argv)
			}
			if got := strings.Count(stderr, "worker.path_prepend is not applied on the legacy transport"); got != tc.warnings {
				t.Fatalf("path_prepend=%q warned %d time(s), want %d: %q", tc.value, got, tc.warnings, stderr)
			}
			if got := strings.Count(stderr, "worker.path_prepend"); got != tc.warnings {
				t.Fatalf("path_prepend=%q named the key %d time(s), want %d: %q", tc.value, got, tc.warnings, stderr)
			}
		})
	}
}
