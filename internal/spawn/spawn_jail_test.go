package spawn

// SOH-560: --ai-jail through the spawn lifecycle. The opt-in must appear
// in the launch spec and in the optional roster column, refuse every
// unsupported mode before any terminal or state change, and never touch a
// plain no-flag spawn. The ai-jail tool is a fixture-local hard link of
// this test binary answering the real capabilities query through fakecli,
// so the probe runs for real without any external tool.

import (
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/testutil/fakecli"
	"github.com/djalmajr/soho/internal/workerexit"
)

const jailSpawnCapabilitiesOK = `{"version":"3.6.0","schema_version":1,"request_kinds":["private_host","host","env","secret","agent_state","map"]}`

// jailSpawnFixture is a managed native Claude spawn fixture: a worktree
// with a .git directory, a prepared private session directory, the state
// session directory standing (so the CLI preflight runs the backend pass
// too), and an ai-jail executable that answers the real capabilities
// query. Paths speak the platform alias the fixture's TempDir returns;
// canon renders the physical coordinates the jail grants carry.
type jailSpawnFixture struct {
	cwd, bin, state, sd, session, aiJail string
	env                                  platform.Env
	ctx                                  *core.Config
	canon                                func(string) string
}

func newJailSpawnFixture(t *testing.T, kind string) *jailSpawnFixture {
	t.Helper()
	if runtime.GOOS != "darwin" {
		t.Skip("worker jail: the backend admits the launch only on macOS")
	}
	cwd, bin, state, env, ctx := hcSpawnFixture(t, "worker", kind)
	root := filepath.Dir(cwd)
	base, err := filepath.EvalSymlinks(root)
	if err != nil {
		t.Fatal(err)
	}
	canon := func(path string) string {
		rel, err := filepath.Rel(root, path)
		if err != nil {
			t.Fatalf("path %q outside fixture root %q: %v", path, root, err)
		}
		return filepath.Join(base, rel)
	}
	f := &jailSpawnFixture{
		cwd: cwd, bin: bin, state: state, session: filepath.Join(root, "session"),
		env: env, ctx: ctx, canon: canon,
	}
	f.sd = filepath.Join(state, "sX")
	for _, dir := range []string{f.sd, filepath.Join(cwd, ".git"), f.session} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	f.aiJail = jailSpawnHardlink(t, bin, "ai-jail", []fakecli.Rule{
		{Argv: []string{"capabilities", "--json"}, Stdout: jailSpawnCapabilitiesOK},
	})
	// The assistant launcher also stays inside the fixture, so the grant
	// set is exactly the fixture's directories: the fixture's fakecli
	// symlink is replaced by a fixture-local hard link of the test binary.
	for _, name := range []string{"claude", "claude.exe"} {
		_ = os.Remove(filepath.Join(bin, name))
	}
	jailSpawnHardlink(t, bin, "claude", nil)
	t.Setenv("SOHO_FAKECLI_CONFIG", bin)
	return f
}

// jailSpawnHardlink installs a fake CLI as a fixture-local hard link (a
// copy where links fail) of the test binary: fakecli routes by argv[0]'s
// base name and the jail canonicalizes every grant, so the executable
// must resolve to a file inside the fixture.
func jailSpawnHardlink(t *testing.T, dir, name string, rules []fakecli.Rule) string {
	t.Helper()
	target, err := fakecli.Install(t, dir, name, rules)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(target); err != nil {
		t.Fatal(err)
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Link(exe, target); err != nil {
		data, readErr := os.ReadFile(exe)
		if readErr != nil {
			t.Fatal(readErr)
		}
		if err := os.WriteFile(target, data, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	return target
}

func (f *jailSpawnFixture) hc(t *testing.T) {
	t.Helper()
	rules := append(hcFixtureRules(),
		fakecli.Rule{Argv: []string{"get", "t7", "--json"}, Call: 1, Stdout: managedCoreRecord("t7", "w1", "claude", "idle")},
		fakecli.Rule{Argv: []string{"get", "t7", "--json"}, Call: 2, Stdout: managedCoreRecord("t7", "w1", "claude", "idle")},
		fakecli.Rule{Argv: []string{"get", "t7", "--json"}, Call: 3, Stdout: managedCoreRecord("t7", "w1", "claude", "idle")},
	)
	if _, err := fakecli.Install(t, f.bin, "hc", rules); err != nil {
		t.Fatal(err)
	}
}

func (f *jailSpawnFixture) rosterBytes() []byte {
	body, err := os.ReadFile(filepath.Join(f.sd, "agents.tsv"))
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		panic(err)
	}
	return body
}

func jailProbeCalls(t *testing.T, bin string) []fakecli.Call {
	t.Helper()
	calls, err := fakecli.ReadCalls(filepath.Join(bin, "ai-jail.calls.jsonl"))
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		t.Fatal(err)
	}
	return calls
}

func TestSpawnHcAiJailLaunchesJailedAndPersistsTheChoice(t *testing.T) {
	f := newJailSpawnFixture(t, "claude")
	f.hc(t)
	reportDir := filepath.Join(f.sd, "reports", "w1")
	if err := os.MkdirAll(reportDir, 0o700); err != nil {
		t.Fatal(err)
	}
	oldReport := filepath.Join(reportDir, "old.md")
	if err := os.WriteFile(oldReport, []byte("# prior task\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	res := core.ResolveRoleSettings("worker", f.ctx, f.env, f.cwd, core.RoleFlags{})
	agent := hcAgentArgs(t, "worker", res, f.ctx, f.env, f.cwd)
	conn := newFakeSpawnRPCConn(rpcHelloSuccess + "\n" + rpcRunSuccess + "\n")
	seedWorkerExitReceipt(t, conn)
	out, stderr, calls := spawnHcWithConn(t, f.bin, []string{"worker", "--fresh", "--name", "w1", "--ai-jail", f.session}, f.ctx, f.env, f.cwd, conn)
	assertHcOnlyReads(t, f.bin, calls)
	if !spawnJSONHasField(t, out.String(), `"status": "ready"`) {
		t.Fatalf("spawn result %s stderr %s", out.String(), stderr.String())
	}
	_, params := parseTerminalRunReq(t, conn.getWritten())
	tokens := make([]string, 0, 64)
	if argv, ok := params["argv"].([]any); ok {
		for _, token := range argv {
			tokens = append(tokens, fmt.Sprint(token))
		}
	}
	wantTail := []string{f.canon(f.aiJail)}
	wantTail = append(wantTail, "--clean", "--no-mise", "--no-worktree", "--no-agent-state", "--no-status-bar", "--terminal-passthrough", "--no-network")
	wantTail = append(wantTail,
		"--map", f.canon(f.bin), "--map", f.canon(filepath.Join(f.sd, "briefs")),
		"--map", f.canon(filepath.Join(f.cwd, ".git")),
		"--rw-map", f.canon(f.cwd), "--rw-map", f.canon(f.session), "--rw-map", f.canon(reportDir),
		"--env", "TERM_PROGRAM", "--env", "TERM_PROGRAM_VERSION", "--env", "CLAUDE_CONFIG_DIR",
		"--", filepath.Join(f.bin, "claude"))
	wantTail = append(wantTail, agent...)
	marker := -1
	for i := range tokens {
		if tokens[i] == f.canon(f.aiJail) {
			if marker >= 0 {
				t.Fatalf("the jail program appears twice: %q", tokens)
			}
			marker = i
		}
	}
	if marker < 0 {
		t.Fatalf("no jail in the launch argv: %q", tokens)
	}
	if before := tokens[:marker]; len(before) < 3 || !strings.Contains(strings.Join(before, "\x00"), "\x00"+workerexit.Mode+"\x00--root\x00") {
		t.Fatalf("the jail is not the supervised child: %q", tokens)
	}
	if got := tokens[marker:]; !reflect.DeepEqual(got, wantTail) {
		t.Fatalf("jail argv wrong:\n got %q\nwant %q", got, wantTail)
	}
	childEnv, _ := params["env"].(map[string]any)
	if childEnv["CLAUDE_CONFIG_DIR"] != f.canon(f.session) {
		t.Fatalf("private session directory did not reach the child env: %v", childEnv)
	}
	if got, _ := params["cwd"].(string); got != f.canon(f.cwd) {
		t.Fatalf("jailed launch cwd=%q, want %q", got, f.canon(f.cwd))
	}
	row := rosterRow(t, f.state, "sX")
	if len(row) != 21 {
		t.Fatalf("roster row = %d columns: %q", len(row), row)
	}
	if row[20] != "ai-jail:v1:"+f.session {
		t.Fatalf("stored choice = %q, want the exact caller directory with the v1 marker", row[20])
	}
	for _, prior := range []string{reportDir, oldReport} {
		if _, err := os.Lstat(prior); err != nil {
			t.Fatalf("report tree lost %s: %v", prior, err)
		}
	}
	probes := jailProbeCalls(t, f.bin)
	if len(probes) != 2 {
		t.Fatalf("capabilities probe calls = %d, want one preflight and one launch admission", len(probes))
	}
	for _, call := range probes {
		if !reflect.DeepEqual(call.Argv, []string{"capabilities", "--json"}) {
			t.Fatalf("ai-jail ran with %q, only the capabilities query is allowed", call.Argv)
		}
	}
}

func TestSpawnHcAiJailRefusesBeforeAnyLaunchOrState(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("worker jail: the backend admits the launch only on macOS")
	}
	for _, tc := range []struct {
		name     string
		argv     func(f *jailSpawnFixture) []string
		skipTool bool
		backend  bool // the refusal happens in the backend pass, after its probe
		want     string
	}{
		{"kind", func(f *jailSpawnFixture) []string {
			return []string{"worker", "--fresh", "--kind", "grok", "--name", "w1", "--ai-jail", f.session}
		}, false, false, "--ai-jail is unsupported for this launch"},
		{"reuse", func(f *jailSpawnFixture) []string {
			return []string{"worker", "--name", "w1", "--ai-jail", f.session}
		}, false, false, "--ai-jail is unsupported for this launch"},
		{"pane", func(f *jailSpawnFixture) []string {
			return []string{"worker", "--fresh", "--pane", "p9", "--name", "w1", "--ai-jail", f.session}
		}, false, false, "--ai-jail is unsupported for this launch"},
		{"session missing", func(f *jailSpawnFixture) []string {
			return []string{"worker", "--fresh", "--name", "w1", "--ai-jail", filepath.Join(filepath.Dir(f.cwd), "nowhere")}
		}, false, false, "--ai-jail names a session directory that is not a prepared private directory"},
		{"session symlink", func(f *jailSpawnFixture) []string {
			link := filepath.Join(filepath.Dir(f.cwd), "session-link")
			if err := os.Symlink(f.session, link); err != nil {
				t.Fatal(err)
			}
			return []string{"worker", "--fresh", "--name", "w1", "--ai-jail", link}
		}, false, false, "--ai-jail names a session directory that is not a prepared private directory"},
		{"session carries a line break", func(f *jailSpawnFixture) []string {
			// A directory name may legally carry a newline, so only the
			// marker-syntax rule can refuse it: the choice travels in one
			// TSV field and must never embed a row separator.
			linebreak := filepath.Join(filepath.Dir(f.cwd), "session\nbreak")
			if err := os.MkdirAll(linebreak, 0o700); err != nil {
				t.Fatal(err)
			}
			return []string{"worker", "--fresh", "--name", "w1", "--ai-jail", linebreak}
		}, false, false, "--ai-jail names a session directory that is not a prepared private directory"},
		{"session outgrows the marker", func(f *jailSpawnFixture) []string {
			return []string{"worker", "--fresh", "--name", "w1", "--ai-jail", "/nowhere/" + strings.Repeat("s", jailMarkerMaxSize)}
		}, false, false, "--ai-jail names a session directory that is not a prepared private directory"},
		{"session is the user home", func(f *jailSpawnFixture) []string {
			return []string{"worker", "--fresh", "--name", "w1", "--ai-jail", f.env["HOME"]}
		}, false, false, "--ai-jail names a session directory that is not a prepared private directory"},
		{"session is the default claude directory", func(f *jailSpawnFixture) []string {
			def := filepath.Join(f.env["HOME"], ".claude")
			if err := os.MkdirAll(def, 0o700); err != nil {
				t.Fatal(err)
			}
			return []string{"worker", "--fresh", "--name", "w1", "--ai-jail", def}
		}, false, false, "--ai-jail names a session directory that is not a prepared private directory"},
		{"session aliases the default claude directory", func(f *jailSpawnFixture) []string {
			// The refusal compares resolved directories: a platform alias in
			// front of the default Claude directory is the same directory.
			real := filepath.Join(filepath.Dir(f.cwd), "moved-claude")
			if err := os.MkdirAll(real, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(real, filepath.Join(f.env["HOME"], ".claude")); err != nil {
				t.Fatal(err)
			}
			return []string{"worker", "--fresh", "--name", "w1", "--ai-jail", real}
		}, false, false, "--ai-jail names a session directory that is not a prepared private directory"},
		{"tool absent", func(f *jailSpawnFixture) []string {
			return []string{"worker", "--fresh", "--name", "w1", "--ai-jail", f.session}
		}, true, false, "worker jail executable is unavailable"},
		{"report path is a file", func(f *jailSpawnFixture) []string {
			if err := os.MkdirAll(filepath.Join(f.sd, "reports"), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(f.sd, "reports", "w1"), []byte("taken"), 0o600); err != nil {
				t.Fatal(err)
			}
			return []string{"worker", "--fresh", "--name", "w1", "--ai-jail", f.session}
		}, false, true, "worker jail launch is invalid"},
		{"report path is a symlink", func(f *jailSpawnFixture) []string {
			elsewhere := filepath.Join(filepath.Dir(f.cwd), "elsewhere")
			if err := os.MkdirAll(filepath.Join(f.sd, "reports"), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.MkdirAll(elsewhere, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(elsewhere, filepath.Join(f.sd, "reports", "w1")); err != nil {
				t.Fatal(err)
			}
			return []string{"worker", "--fresh", "--name", "w1", "--ai-jail", f.session}
		}, false, true, "worker jail launch is invalid"},
	} {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			f := newJailSpawnFixture(t, "claude")
			f.hc(t)
			if tc.skipTool {
				if err := os.Remove(f.aiJail); err != nil {
					t.Fatal(err)
				}
			}
			before := f.rosterBytes()
			conn := newFakeSpawnRPCConn()
			exit, _, stderr, _ := spawnHcExitWithConn(t, f.bin, tc.argv(f), f.ctx, f.env, f.cwd, conn)
			if exit == nil || exit.Code != 2 {
				t.Fatalf("exit = %+v, want code 2 (stderr %s)", exit, stderr.String())
			}
			if exit.Msg != "spawn: "+tc.want {
				t.Fatalf("refusal = %q, want %q (stderr %q)", exit.Msg, "spawn: "+tc.want, stderr.String())
			}
			if conn.getConnectCount() != 0 {
				t.Fatalf("a refused jail request still opened terminal.run: %d connects", conn.getConnectCount())
			}
			if after := f.rosterBytes(); !reflect.DeepEqual(before, after) {
				t.Fatalf("the refusal changed the roster: before %q after %q", before, after)
			}
			// The spawn machinery may create the shared reports tree; the
			// refused request must not touch this worker's own directory.
			_, err := os.Lstat(filepath.Join(f.sd, "reports", "w1"))
			if tc.name == "report path is a file" || tc.name == "report path is a symlink" {
				if err != nil {
					t.Fatalf("the fixture's report-path stand-in vanished: %v", err)
				}
			} else if err == nil {
				t.Fatalf("a refused jail request staged the worker's report directory")
			}
			if probes := jailProbeCalls(t, f.bin); !tc.backend && len(probes) != 0 {
				t.Fatalf("ai-jail ran despite the refusal: %v", probes)
			}
		})
	}
}

func TestSpawnHcClaudeWithoutAiJailKeepsPlainChain(t *testing.T) {
	f := newJailSpawnFixture(t, "claude")
	f.hc(t)
	conn := newFakeSpawnRPCConn(rpcHelloSuccess + "\n" + rpcRunSuccess + "\n")
	seedWorkerExitReceipt(t, conn)
	spawnHcWithConn(t, f.bin, []string{"worker", "--fresh", "--name", "w1"}, f.ctx, f.env, f.cwd, conn)
	if probes := jailProbeCalls(t, f.bin); probes != nil {
		t.Fatalf("a plain spawn probed ai-jail: %v", probes)
	}
	_, params := parseTerminalRunReq(t, conn.getWritten())
	argv, _ := params["argv"].([]any)
	for _, token := range argv {
		if strings.HasPrefix(fmt.Sprint(token), "--rw-map") || fmt.Sprint(token) == "--rw-map" {
			t.Fatalf("a plain spawn gained a jail mapping: %v", argv)
		}
	}
	row := rosterRow(t, f.state, "sX")
	if got := fieldAt(row, jailRowColumn); got != "" {
		t.Fatalf("a plain spawn wrote the jail column: %q", got)
	}
	if _, err := os.Lstat(filepath.Join(f.sd, "reports", "w1")); err == nil {
		t.Fatalf("a plain spawn staged the worker's jail report directory")
	}
}

func TestRosterAIJailRoundTrip(t *testing.T) {
	base := make([]string, 16)
	for i := range base {
		base[i] = fmt.Sprint("f", i)
	}
	with := func(extra ...string) []string {
		row := append(append([]string(nil), base...), extra...)
		for len(row) < jailRowColumn {
			row = append(row, "")
		}
		return row
	}
	// A stored choice must be a native absolute cleaned path: the same
	// fixture works on both path grammars, unlike a Unix-only literal.
	prepared := filepath.Join(t.TempDir(), "prepared", "session")
	sep := string(filepath.Separator)
	for _, tc := range []struct {
		name string
		row  []string
		dir  string
		bad  bool
	}{
		{"old sixteen-column row", base, "", false},
		{"row with other optional columns", with("", "", "env-drop:v1:MY"), "", false},
		{"row with empty jail column", with("", "", "", ""), "", false},
		{"stored choice", append(with("", "", "", ""), "ai-jail:v1:"+prepared), prepared, false},
		{"unknown marker", append(with("", "", "", ""), "ai-jail:v2:"+prepared), "", true},
		{"empty value", append(with("", "", "", ""), "ai-jail:v1:"), "", true},
		{"relative value", append(with("", "", "", ""), "ai-jail:v1:session"), "", true},
		{"unclean value", append(with("", "", "", ""), "ai-jail:v1:"+prepared+sep+".."+sep+"session"), "", true},
		{"tab in value", append(with("", "", "", ""), "ai-jail:v1:"+prepared+sep+"two\tsession"), "", true},
	} {
		dir, err := RosterAIJail(tc.row)
		if tc.bad && err == nil {
			t.Fatalf("%s: accepted %q", tc.name, tc.row)
		}
		if !tc.bad {
			if err != nil {
				t.Fatalf("%s: %v", tc.name, err)
			}
			if dir != tc.dir {
				t.Fatalf("%s: dir = %q, want %q", tc.name, dir, tc.dir)
			}
		}
	}
}

func TestStageWorkerJailRefusesAdoptionAndKeepsPriorReports(t *testing.T) {
	root := t.TempDir()
	sd := filepath.Join(root, "sX")
	for _, dir := range []string{sd, filepath.Join(sd, "reports")} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	o := spawnOptions{aiJail: filepath.Join(root, "session"), registryDir: sd, name: "w1"}
	// A file at the report path is never adopted or replaced.
	if err := os.WriteFile(filepath.Join(sd, "reports", "w1"), []byte("taken"), 0o600); err != nil {
		t.Fatal(err)
	}
	if spec := stageWorkerJailMustDie(t, &o); spec != "" {
		t.Fatalf("file adoption returned %+v", spec)
	}
	if err := os.Remove(filepath.Join(sd, "reports", "w1")); err != nil {
		t.Fatal(err)
	}
	elsewhere := filepath.Join(root, "elsewhere")
	if err := os.MkdirAll(elsewhere, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(elsewhere, filepath.Join(sd, "reports", "w1")); err != nil {
		t.Fatal(err)
	}
	if spec := stageWorkerJailMustDie(t, &o); spec != "" {
		t.Fatalf("symlink adoption returned %+v", spec)
	}
	if err := os.Remove(filepath.Join(sd, "reports", "w1")); err != nil {
		t.Fatal(err)
	}
	// An existing directory is kept whole, files inside included.
	prior := filepath.Join(sd, "reports", "w1")
	if err := os.MkdirAll(prior, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(prior, "old.md"), []byte("# prior\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	spec := stageWorkerJail(&o)
	if spec == nil || spec.SessionDir != o.aiJail || spec.ReportDir != prior {
		t.Fatalf("staged spec = %+v", spec)
	}
	if _, err := os.Lstat(filepath.Join(prior, "old.md")); err != nil {
		t.Fatalf("staging lost a prior report: %v", err)
	}
	// A missing tree is created.
	o2 := spawnOptions{aiJail: filepath.Join(root, "session"), registryDir: sd, name: "w2"}
	spec = stageWorkerJail(&o2)
	if spec == nil || spec.ReportDir != filepath.Join(sd, "reports", "w2") {
		t.Fatalf("staged spec = %+v", spec)
	}
	if info, err := os.Lstat(spec.ReportDir); err != nil || !info.IsDir() {
		t.Fatalf("report directory not staged: %v", err)
	}
}

func stageWorkerJailMustDie(t *testing.T, o *spawnOptions) string {
	t.Helper()
	defer func() {
		value := recover()
		exit, ok := value.(*platform.ExitError)
		if !ok {
			t.Fatalf("staging did not refuse: %v", value)
		}
		if exit.Code != 4 || !strings.Contains(exit.Msg, "worker jail report directory could not be prepared") {
			t.Fatalf("staging refusal = %+v", exit)
		}
	}()
	return fmt.Sprint(stageWorkerJail(o))
}

// A symlink standing at the registry's shared `reports` component would
// redirect MkdirAll outside the registry: both report components are
// checked against the opened registry root before anything is created, the
// refusal holds with the leaf absent and with the leaf present, and no
// directory appears outside the worker registry. The legitimate shapes — a
// real reports tree with the leaf missing or present — stay admitted.
func TestStageWorkerJailRefusesLinkedReportsAncestor(t *testing.T) {
	root := t.TempDir()
	sd := filepath.Join(root, "sX")
	elsewhere := filepath.Join(root, "elsewhere")
	for _, dir := range []string{sd, elsewhere} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(elsewhere, filepath.Join(sd, "reports")); err != nil {
		t.Fatal(err)
	}
	o := spawnOptions{aiJail: filepath.Join(root, "session"), registryDir: sd, name: "w1"}
	// Leaf absent: staging must refuse, and may not create the leaf through
	// the symlink — nothing may appear outside the registry.
	if spec := stageWorkerJailMustDie(t, &o); spec != "" {
		t.Fatalf("linked ancestor returned %+v", spec)
	}
	if entries, err := os.ReadDir(elsewhere); err != nil || len(entries) != 0 {
		t.Fatalf("staging created %d entries outside the registry (want 0): %v, %v", len(entries), entries, err)
	}
	// Leaf present inside the redirected tree: still refused, and the tree
	// keeps its files.
	prior := filepath.Join(elsewhere, "w1")
	if err := os.MkdirAll(prior, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(prior, "old.md"), []byte("# prior\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if spec := stageWorkerJailMustDie(t, &o); spec != "" {
		t.Fatalf("linked ancestor with a leaf returned %+v", spec)
	}
	if _, err := os.Lstat(filepath.Join(prior, "old.md")); err != nil {
		t.Fatalf("the refusal touched the redirected tree: %v", err)
	}
	// Control: a real reports directory keeps both legitimate shapes.
	if err := os.Remove(filepath.Join(sd, "reports")); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(sd, "reports"), 0o700); err != nil {
		t.Fatal(err)
	}
	spec := stageWorkerJail(&o)
	if spec == nil || spec.ReportDir != filepath.Join(sd, "reports", "w1") {
		t.Fatalf("staged spec = %+v", spec)
	}
	if info, err := os.Lstat(spec.ReportDir); err != nil || !info.IsDir() {
		t.Fatalf("leaf not staged inside the registry: %v", err)
	}
	if spec := stageWorkerJail(&o); spec == nil {
		t.Fatal("re-staging an existing leaf refused")
	}
}

// A jail request whose name is finalized later (auto-naming) defers the
// backend pass to the launch, so staging is its first jail-aware step. It
// runs before the short-lived worker-exit root is prepared, so the refusal
// leaves no orphaned supervisor directory behind.
func TestSpawnHcAiJailStagingRefusalLeavesNoSupervisorRoot(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("worker jail: the backend admits the launch only on macOS")
	}
	f := newJailSpawnFixture(t, "claude")
	f.hc(t)
	elsewhere := filepath.Join(filepath.Dir(f.cwd), "elsewhere")
	if err := os.MkdirAll(elsewhere, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(elsewhere, filepath.Join(f.sd, "reports")); err != nil {
		t.Fatal(err)
	}
	conn := newFakeSpawnRPCConn()
	exit, _, stderr, _ := spawnHcExitWithConn(t, f.bin, []string{"worker", "--fresh", "--ai-jail", f.session}, f.ctx, f.env, f.cwd, conn)
	if exit == nil || exit.Code != 4 {
		t.Fatalf("exit = %+v, want code 4 (stderr %s)", exit, stderr.String())
	}
	if !strings.Contains(exit.Msg, "worker jail report directory could not be prepared") {
		t.Fatalf("refusal = %q", exit.Msg)
	}
	if conn.getConnectCount() != 0 {
		t.Fatalf("a staging refusal still opened terminal.run: %d connects", conn.getConnectCount())
	}
	if _, err := os.Lstat(filepath.Join(f.sd, "workerexit")); !os.IsNotExist(err) {
		t.Fatalf("the staging refusal orphaned the supervisor index: %v", err)
	}
	if info, err := os.Lstat(filepath.Join(f.sd, "reports")); err != nil || info.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("staging replaced the fixture's symlink: %v %+v", err, info)
	}
	if entries, err := os.ReadDir(elsewhere); err != nil || len(entries) != 0 {
		t.Fatalf("staging wrote outside the registry: %v %v", entries, err)
	}
}
