package cli

// SOH-854: soho release run from a cwd inside another repository resolves
// its session from that cwd and must refuse with the usual not-found code
// and a message naming the state dir it read, the cwd rule and — under hc,
// for a live terminal the caller spawned and still holds open — that
// terminal's working directory as the place to run release. The refusal
// never reads or writes another project's state and never closes, signals
// or types into a terminal. The fake-hc technique is the release hc
// fixture's: fakecli.Install on PATH plus SOHO_FAKECLI_CONFIG, a fake herdr
// that fails the test if ever called, and no SOHO_DIR so the state root
// resolves from the cwd exactly like a real run from another repository.

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/testutil"
	"github.com/djalmajr/soho/internal/testutil/fakecli"
	"github.com/djalmajr/soho/internal/transport"
)

const foreignCwdCaller = `{"address":"t1","state":"live","labels":{"soho.session":"sX"}}`

type foreignCwdFixture struct {
	root    string
	spawned string // the project that spawned the worker (A)
	foreign string // the foreign repository the release runs from (B)
	sdA     string // A's state dir, holding the worker roster row
	sdB     string // the state dir B resolves (missing unless a test creates it)
	bin     string
	env     platform.Env
}

// newForeignCwdFixture builds the two-project setup: A holds the worker
// roster row under .soho/sX; B is a bare directory with no state at all.
// The caller terminal is t1 of session sX; the fake hc answers the session
// read and the rules the test names, and the fake herdr fails the test on
// any call.
func newForeignCwdFixture(t *testing.T, rules []fakecli.Rule) *foreignCwdFixture {
	t.Helper()
	root := t.TempDir()
	spawned := filepath.Join(root, "project-a")
	foreign := filepath.Join(root, "project-b")
	bin, home, conf := filepath.Join(root, "bin"), filepath.Join(root, "home"), filepath.Join(root, "conf")
	sdA := filepath.Join(spawned, ".soho", "sX")
	for _, dir := range []string{spawned, sdA, filepath.Join(sdA, "wait"), foreign, home, conf, bin} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	roster := "# name\tpane\tkind\trole\tfamily\tcreated_pane\tcwd\tstarted\tmodel\tapprovals\troles\tlane\tmode\targs\teffort\n" +
		"worker\tt7\tcodex\timplementer\topenai\t1\t" + spawned + "\tnow\tgpt-5\ttask\timplementer\t\t\t--no-daemon\thigh\n"
	if err := os.WriteFile(filepath.Join(sdA, "agents.tsv"), []byte(roster), 0o600); err != nil {
		t.Fatal(err)
	}
	all := append([]fakecli.Rule{
		{Argv: []string{"get", "t1", "--json"}, ArgvPrefix: true, Stdout: foreignCwdCaller},
	}, rules...)
	if _, err := fakecli.Install(t, bin, "hc", all); err != nil {
		t.Fatal(err)
	}
	if _, err := fakecli.Install(t, bin, "herdr", nil); err != nil {
		t.Fatal(err)
	}
	env := platform.Env{
		"PATH": bin, "HOME": home, "USERPROFILE": home, "XDG_CONFIG_HOME": conf,
		"TMPDIR": root, "SOHO_FAKECLI_CONFIG": bin,
		// The fake hc/herdr binaries are re-executions of this test binary.
		"GORACE": fakecli.RaceOptions([]string{"GORACE=" + testutil.HostRaceOptions()}),
		// No SOHO_DIR: the state root resolves from the cwd, the way a real
		// run from another repository does.
		"SOHO_TRANSPORT": "hc", "HC_TERMINAL_ID": "t1",
		"SOHO_LANES": "off", "SOHO_WAIT_POLL_MS": "50",
	}
	return &foreignCwdFixture{
		root: root, spawned: spawned, foreign: foreign, sdA: sdA,
		sdB: filepath.Join(foreign, ".soho", "sX"), bin: bin, env: env,
	}
}

func (f *foreignCwdFixture) run(t *testing.T, args ...string) (int, string, string) {
	t.Helper()
	oldOut, oldErr := platform.Stdout, platform.Stderr
	var out, stderr strings.Builder
	platform.Stdout, platform.Stderr = &out, &stderr
	code := func() int {
		defer func() { platform.Stdout, platform.Stderr = oldOut, oldErr }()
		return Run(append([]string{"release"}, args...), f.env)
	}()
	return code, out.String(), stderr.String()
}

func (f *foreignCwdFixture) hcCalls(t *testing.T) []fakecli.Call {
	t.Helper()
	calls, err := fakecli.ReadCalls(filepath.Join(f.bin, "hc.calls.jsonl"))
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		t.Fatal(err)
	}
	return calls
}

// assertReadOnlyHc fails when any recorded hc call is not one of the two
// reads the refusal may make (the session get and the machine listing):
// kill, rm, run, send, close and type all fail — the foreign-cwd path never
// acts on a terminal, and the hint is read-only metadata.
func (f *foreignCwdFixture) assertReadOnlyHc(t *testing.T) {
	t.Helper()
	for _, call := range f.hcCalls(t) {
		if len(call.Argv) == 0 || (call.Argv[0] != "get" && call.Argv[0] != "ls") {
			t.Fatalf("the refusal issued a non-read hc call: %+v", call)
		}
	}
}

// assertHerdrNeverCalled fails the test when the fake herdr recorded any
// call: under transport=hc the release must never reach herdr.
func (f *foreignCwdFixture) assertHerdrNeverCalled(t *testing.T) {
	t.Helper()
	if _, err := os.Stat(filepath.Join(f.bin, "herdr.calls.jsonl")); err == nil {
		calls, _ := fakecli.ReadCalls(filepath.Join(f.bin, "herdr.calls.jsonl"))
		t.Fatalf("herdr was called: %#v", calls)
	}
}

// appendHcRule adds one rule to the fixture's installed fake-hc script after
// the fixture exists, so a rule can name a path the fixture itself resolves
// (the spawned project's directory).
func appendHcRule(t *testing.T, f *foreignCwdFixture, rule fakecli.Rule) {
	t.Helper()
	path := filepath.Join(f.bin, "hc.json")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var script struct {
		Log   string         `json:"log"`
		Rules []fakecli.Rule `json:"rules"`
	}
	if err := json.Unmarshal(raw, &script); err != nil {
		t.Fatal(err)
	}
	script.Rules = append(script.Rules, rule)
	out, err := json.Marshal(script)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, out, 0o600); err != nil {
		t.Fatal(err)
	}
}

// liveWorkerTerminal is the machine-listing record of a live hc terminal of
// this name: parented to callerTerminal, working in dir.
func liveWorkerTerminal(pane, parent, dir string) string {
	record := `{"address":"` + pane + `","name":"worker","state":"live","parent":"` + parent + `"`
	if dir != "" {
		record += `,"cwd":"` + dir + `"`
	}
	return `{"terminals":[` + record + `,"labels":{"soho.session":"sX"},"status":{"state":"idle"}}]}`
}

// [E1a] A foreign cwd whose state does not exist: the usual not-found code
// 3, the state dir it read, the cwd rule and the spawning project — and no
// bare "no such file or directory" from the lifecycle lock, no state
// created in the foreign repository, and the spawning project's roster
// untouched.
func TestReleaseForeignCwdRefusalNamesStateDirAndCwdRule(t *testing.T) {
	f := newForeignCwdFixture(t, []fakecli.Rule{
		{Argv: []string{"ls"}, ArgvPrefix: true, Stdout: `{"terminals":[]}`},
	})
	t.Chdir(f.foreign)
	code, out, stderr := f.run(t, "worker")
	if code != 3 {
		t.Fatalf("code=%d out=%s stderr=%s; want the usual not-found code 3", code, out, stderr)
	}
	want := "soho: agent 'worker' is not in the roster (state dir: " + f.sdB +
		"); soho resolves the session from the current directory; run release from the project that spawned worker\n"
	if stderr != want {
		t.Fatalf("stderr=%q; want %q", stderr, want)
	}
	if strings.Contains(stderr, "no such file or directory") {
		t.Fatalf("stderr=%q still carries the bare OS error", stderr)
	}
	if out != "" {
		t.Fatalf("stdout=%q; want empty", out)
	}
	f.assertReadOnlyHc(t)
	f.assertHerdrNeverCalled(t)
	if _, err := os.Stat(filepath.Join(f.foreign, ".soho")); !os.IsNotExist(err) {
		t.Fatalf("the foreign cwd gained state: err=%v", err)
	}
	if core.RosterLine(f.sdA, "worker") == "" {
		t.Fatal("the spawning project's roster row disappeared")
	}
}

// [E1b] SOH-854 round 2 F2, adapted from the review probe
// TestReviewRound2InvalidNameNeedsCwdRule: an invalid name keeps its
// invalid-name reason and ends with the cwd rule too — every not-found
// refusal carries it — but not the spawning-project advice: spawn never
// opened the name, so no project spawned it.
func TestReleaseForeignCwdInvalidNameEndsWithCwdRule(t *testing.T) {
	newFixture := func(t *testing.T, withState bool) *foreignCwdFixture {
		t.Helper()
		f := newForeignCwdFixture(t, []fakecli.Rule{
			{Argv: []string{"ls"}, ArgvPrefix: true, Stdout: `{"terminals":[]}`},
		})
		if withState {
			if err := os.MkdirAll(f.sdB, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(f.sdB, "agents.tsv"), []byte("# name\tpane\tkind\trole\tfamily\tcreated_pane\tcwd\tstarted\tmodel\tapprovals\troles\tlane\tmode\targs\teffort\n"), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		return f
	}
	for _, tc := range []struct {
		name      string
		withState bool
	}{
		{name: "missing-state"},
		{name: "existing-state", withState: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t, tc.withState)
			t.Chdir(f.foreign)
			code, out, stderr := f.run(t, "Worker")
			want := "soho: agent 'Worker' is not in the roster (state dir: " + f.sdB +
				"); 'Worker' is not a valid agent name (must start with a lowercase letter), so spawn never opened it; soho resolves the session from the current directory\n"
			if code != 3 || out != "" || stderr != want {
				t.Fatalf("code=%d stdout=%q stderr=%q; want 3 %q", code, out, stderr, want)
			}
			f.assertReadOnlyHc(t)
			f.assertHerdrNeverCalled(t)
		})
	}
}

// [E2] The foreign cwd with a live terminal of that name parented to the
// caller: the refusal also names that terminal's working directory as the
// place to run release. Nothing is closed, signalled or removed, and the
// spawning project's roster row survives the wrong-project refusal.
func TestReleaseForeignCwdNamesLiveChildTerminalCwd(t *testing.T) {
	f := newForeignCwdFixture(t, nil)
	appendHcRule(t, f, fakecli.Rule{Argv: []string{"ls"}, ArgvPrefix: true, Stdout: liveWorkerTerminal("t7", "t1", f.spawned)})
	t.Chdir(f.foreign)
	code, out, stderr := f.run(t, "worker")
	if code != 3 {
		t.Fatalf("code=%d out=%s stderr=%s; want the usual not-found code 3", code, out, stderr)
	}
	want := "soho: agent 'worker' is not in the roster (state dir: " + f.sdB +
		"); soho resolves the session from the current directory; terminal t7 named 'worker' is still live in " +
		f.spawned + "; run release from that directory\n"
	if stderr != want {
		t.Fatalf("stderr=%q; want %q", stderr, want)
	}
	if out != "" {
		t.Fatalf("stdout=%q; want empty", out)
	}
	f.assertReadOnlyHc(t)
	f.assertHerdrNeverCalled(t)
	if core.RosterLine(f.sdA, "worker") == "" {
		t.Fatal("the spawning project's roster row disappeared")
	}
}

// [E2b] The child-terminal hint's discriminating cases: a terminal of the
// name parented elsewhere, a finished terminal, and one whose record reports
// no working directory all keep the plain foreign-cwd refusal — the hint
// names only a live terminal this caller spawned and can place.
func TestReleaseForeignCwdChildHintConditions(t *testing.T) {
	base := "soho: agent 'worker' is not in the roster (state dir: "
	plain := "; soho resolves the session from the current directory; run release from the project that spawned worker\n"
	for _, tc := range []struct {
		name string
		list string
	}{
		{name: "parent-elsewhere", list: liveWorkerTerminal("t7", "t9", "/spawned/project")},
		{name: "finished-terminal", list: `{"terminals":[{"address":"t7","name":"worker","state":"finished","parent":"t1","cwd":"/somewhere","status":{"state":"finished"}}]}`},
		{name: "no-cwd-record", list: liveWorkerTerminal("t7", "t1", "")},
		{name: "no-state-record", list: `{"terminals":[{"address":"t7","name":"worker","parent":"t1","cwd":"/spawned/project"}]}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newForeignCwdFixture(t, []fakecli.Rule{
				{Argv: []string{"ls"}, ArgvPrefix: true, Stdout: tc.list},
			})
			t.Chdir(f.foreign)
			code, _, stderr := f.run(t, "worker")
			if code != 3 || stderr != base+f.sdB+")"+plain {
				t.Fatalf("code=%d stderr=%q; want 3 %q", code, stderr, base+f.sdB+")"+plain)
			}
			f.assertReadOnlyHc(t)
		})
	}
	// A terminal the released-panes registry already names keeps the
	// existing close hint alone: the same fact twice would read as two
	// instructions, so the foreign-cwd live-child sentence stays out. Here
	// the cwd-resolved state exists (an empty roster), so the close hint of
	// waitpkg.RosterRefusalHint fires; the cwd rule tail is appended like
	// every not-found refusal (SOH-854 F1).
	t.Run("registered-terminal-keeps-close-hint", func(t *testing.T) {
		f := newForeignCwdFixture(t, nil)
		appendHcRule(t, f, fakecli.Rule{Argv: []string{"ls"}, ArgvPrefix: true, Stdout: liveWorkerTerminal("t7", "t1", f.spawned)})
		if err := os.MkdirAll(f.sdB, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(f.sdB, "agents.tsv"), []byte("# name\tpane\tkind\trole\tfamily\tcreated_pane\tcwd\tstarted\tmodel\tapprovals\troles\tlane\tmode\targs\teffort\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		registry := "# name\tpane\tkind\treleased\nworker\tt7\tcodex\tnow\n"
		if err := os.WriteFile(filepath.Join(f.sdB, "released-panes.tsv"), []byte(registry), 0o600); err != nil {
			t.Fatal(err)
		}
		t.Chdir(f.foreign)
		code, _, stderr := f.run(t, "worker")
		want := "soho: agent 'worker' is not in the roster (state dir: " + f.sdB +
			"); terminal t7 named 'worker' is still open outside the roster (released without --close); close it with: soho release worker --close" +
			"; soho resolves the session from the current directory; run release from the project that spawned worker\n"
		if code != 3 || stderr != want {
			t.Fatalf("code=%d stderr=%q; want 3 %q", code, stderr, want)
		}
		f.assertReadOnlyHc(t)
	})
}

// [E3] The spawning project: the release is unchanged — the idle worker with
// its report is released, the stays-open line still prints, no cwd-rule text
// appears anywhere, and the roster row is gone.
func TestReleaseFromSpawnedProjectIsUnchanged(t *testing.T) {
	f := newForeignCwdFixture(t, nil)
	t.Chdir(f.spawned)
	report := filepath.Join(f.sdA, "reports", "worker.md")
	if err := os.MkdirAll(filepath.Dir(report), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(report, []byte("done\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(core.LastReportPath(f.sdA, "worker"), []byte(report+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	code, out, stderr := f.run(t, "worker")
	if code != 0 {
		t.Fatalf("code=%d out=%s stderr=%s; want a successful release", code, out, stderr)
	}
	if !strings.Contains(out, "released worker\n") {
		t.Fatalf("stdout=%q; want the released line", out)
	}
	if !strings.Contains(stderr, "terminal t7 stays open outside the roster; close it later with: soho release worker --close") {
		t.Fatalf("stderr=%q; want the existing stays-open line", stderr)
	}
	if strings.Contains(stderr, "current directory") || strings.Contains(stderr, "still live in") {
		t.Fatalf("stderr=%q; the refusal tail leaked into a successful release", stderr)
	}
	if core.RosterLine(f.sdA, "worker") != "" {
		t.Fatal("roster row kept after a successful release")
	}
	f.assertReadOnlyHc(t)
	f.assertHerdrNeverCalled(t)
}

// [E1c] SOH-854 F1, adapted from the review probe
// TestReviewProbeExistingStateNoAgentNeedsCwdRule: a foreign cwd whose state
// exists but whose roster holds no such agent refuses with the same
// not-found code and ends with the cwd rule, exactly like the missing-state
// refusal — the tail does not tell a foreign cwd from the project that
// spawned the worker, and no attempt is made to.
func TestReleaseForeignCwdExistingStateNoAgentEndsWithCwdRule(t *testing.T) {
	f := newForeignCwdFixture(t, []fakecli.Rule{
		{Argv: []string{"ls"}, ArgvPrefix: true, Stdout: `{"terminals":[]}`},
	})
	if err := os.MkdirAll(f.sdB, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.sdB, "agents.tsv"), []byte("# name\tpane\tkind\trole\tfamily\tcreated_pane\tcwd\tstarted\tmodel\tapprovals\troles\tlane\tmode\targs\teffort\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Chdir(f.foreign)
	code, out, stderr := f.run(t, "worker")
	want := "soho: agent 'worker' is not in the roster (state dir: " + f.sdB +
		"); soho resolves the session from the current directory; run release from the project that spawned worker\n"
	if code != 3 || out != "" || stderr != want {
		t.Fatalf("code=%d out=%q stderr=%q; want 3 %q", code, out, stderr, want)
	}
	f.assertReadOnlyHc(t)
	f.assertHerdrNeverCalled(t)
}

// [E1d] SOH-854 F1, adapted from the review probe
// TestReviewProbeExistingStateLiveChildNeedsCwdRule: the existing-state
// refusal with a live child terminal carries the cwd rule before it names
// the terminal's working directory as the place to run release.
func TestReleaseForeignCwdExistingStateLiveChildEndsWithCwdRule(t *testing.T) {
	f := newForeignCwdFixture(t, nil)
	appendHcRule(t, f, fakecli.Rule{Argv: []string{"ls"}, ArgvPrefix: true, Stdout: liveWorkerTerminal("t7", "t1", f.spawned)})
	if err := os.MkdirAll(f.sdB, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.sdB, "agents.tsv"), []byte("# name\tpane\tkind\trole\tfamily\tcreated_pane\tcwd\tstarted\tmodel\tapprovals\troles\tlane\tmode\targs\teffort\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Chdir(f.foreign)
	code, out, stderr := f.run(t, "worker")
	want := "soho: agent 'worker' is not in the roster (state dir: " + f.sdB +
		"); soho resolves the session from the current directory; terminal t7 named 'worker' is still live in " +
		f.spawned + "; run release from that directory\n"
	if code != 3 || out != "" || stderr != want {
		t.Fatalf("code=%d out=%q stderr=%q; want 3 %q", code, out, stderr, want)
	}
	f.assertReadOnlyHc(t)
	f.assertHerdrNeverCalled(t)
}

// [E4] SOH-854 F3, adapted from the review probe
// TestReviewProbeHangingListingBound: with a hanging Core transport the
// refusal spends exactly one `ls` and stays inside one 1500 ms budget — the
// foreign-cwd hint reuses the wait hint's listing instead of taking a second
// one, so a hanging transport bounds the refusal at one timeout, not two.
func TestReleaseForeignCwdHangingListingStaysInOneBudget(t *testing.T) {
	f := newForeignCwdFixture(t, []fakecli.Rule{
		{Argv: []string{"ls"}, ArgvPrefix: true, Stdout: `{"terminals":[]}`, Delay: 10000},
	})
	t.Chdir(f.foreign)
	start := time.Now()
	code, _, stderr := f.run(t, "worker")
	elapsed := time.Since(start)
	if code != 3 {
		t.Fatalf("code=%d stderr=%q elapsed=%s; want 3", code, stderr, elapsed)
	}
	listings := 0
	for _, call := range f.hcCalls(t) {
		if len(call.Argv) > 0 && call.Argv[0] == "ls" {
			listings++
		}
	}
	if listings != 1 {
		t.Fatalf("the refusal spent %d terminal listings; want the wait hint's single listing reused", listings)
	}
	if elapsed > 2500*time.Millisecond {
		t.Fatalf("elapsed=%s; the refusal exceeded one 1500 ms listing budget", elapsed)
	}
	want := "soho: agent 'worker' is not in the roster (state dir: " + f.sdB +
		"); soho resolves the session from the current directory; run release from the project that spawned worker\n"
	if stderr != want {
		t.Fatalf("stderr=%q; want %q", stderr, want)
	}
	f.assertReadOnlyHc(t)
}

// [E5] SOH-854 F2: the state dir appears inside the window between the
// existence check and the roster read — the seam makes the check's answer
// stale while spawn's dir and row appear — and the refusal still happens at
// once: exit 3 with the usual message, the appended row survives (nothing is
// removed) and no lifecycle lock is taken or left behind.
func TestReleaseStateDirAppearingAfterCheckRefusesWithoutRemoval(t *testing.T) {
	f := newForeignCwdFixture(t, []fakecli.Rule{
		{Argv: []string{"ls"}, ArgvPrefix: true, Stdout: `{"terminals":[]}`},
	})
	row := "# name\tpane\tkind\trole\tfamily\tcreated_pane\tcwd\tstarted\tmodel\tapprovals\troles\tlane\tmode\targs\teffort\n" +
		"worker\tt7\tcodex\timplementer\topenai\t1\t" + f.spawned + "\tnow\tgpt-5\ttask\timplementer\t\t\t--no-daemon\thigh\n"
	oldMissing, oldLock := releaseStateDirMissing, workerLifecycleLock
	t.Cleanup(func() { releaseStateDirMissing, workerLifecycleLock = oldMissing, oldLock })
	checks, locks := 0, 0
	releaseStateDirMissing = func(sd string) bool {
		checks++
		if checks == 1 {
			// The spawn append inside the window: by the time the check's
			// answer is used, the dir and the row exist.
			if err := os.MkdirAll(f.sdB, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(f.sdB, "agents.tsv"), []byte(row), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		return true // the check answers "missing": its answer is already stale
	}
	workerLifecycleLock = func(sd, agent string) (func(), error) {
		locks++
		return func() {}, nil
	}
	t.Chdir(f.foreign)
	code, _, stderr := f.run(t, "worker")
	want := "soho: agent 'worker' is not in the roster (state dir: " + f.sdB +
		"); soho resolves the session from the current directory; run release from the project that spawned worker\n"
	if code != 3 || stderr != want {
		t.Fatalf("code=%d stderr=%q; want 3 %q", code, stderr, want)
	}
	if core.RosterLine(f.sdB, "worker") == "" {
		t.Fatal("the refusal removed a roster row it never locked")
	}
	if locks != 0 {
		t.Fatalf("the refusal took the lifecycle lock %d time(s); it must refuse at once", locks)
	}
	entries, err := os.ReadDir(f.sdB)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), "worker-") {
			t.Fatalf("a lifecycle lock file was left behind: %s", entry.Name())
		}
	}
	f.assertReadOnlyHc(t)
}

// emptyRosterHeader is the header-only agents.tsv the existing-state sweep
// fixtures write: the state dir exists, the roster holds no agent.
const emptyRosterHeader = "# name\tpane\tkind\trole\tfamily\tcreated_pane\tcwd\tstarted\tmodel\tapprovals\troles\tlane\tmode\targs\teffort\n"

// countListings counts the `ls` calls the fake hc recorded.
func countListings(t *testing.T, f *foreignCwdFixture) int {
	t.Helper()
	listings := 0
	for _, call := range f.hcCalls(t) {
		if len(call.Argv) > 0 && call.Argv[0] == "ls" {
			listings++
		}
	}
	return listings
}

// [E6] SOH-854 round 2 F1, adapted from the review probe
// TestReviewRound2CloseHangingListings: the --close orphan path under a
// hanging Core spends exactly one `ls` — the snapshot the lookup and the
// refusal hint share — and stays inside one 1500 ms budget, where the two
// FindOrphan session listings plus the hint's own listing spent three.
func TestReleaseForeignCwdCloseHangingListingsStayInOneBudget(t *testing.T) {
	f := newForeignCwdFixture(t, []fakecli.Rule{
		{Argv: []string{"ls"}, ArgvPrefix: true, Stdout: `{"terminals":[]}`, Delay: 2000},
	})
	if err := os.MkdirAll(f.sdB, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.sdB, "agents.tsv"), []byte(emptyRosterHeader), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Chdir(f.foreign)
	start := time.Now()
	code, out, stderr := f.run(t, "worker", "--close")
	elapsed := time.Since(start)
	want := "soho: agent 'worker' is not in the roster (state dir: " + f.sdB +
		"); soho resolves the session from the current directory; run release from the project that spawned worker\n"
	if code != 3 || out != "" || stderr != want {
		t.Fatalf("code=%d stdout=%q stderr=%q elapsed=%s; want 3 %q", code, out, stderr, elapsed, want)
	}
	if listings := countListings(t, f); listings != 1 {
		t.Fatalf("the --close refusal spent %d terminal listings; want the one shared snapshot", listings)
	}
	if elapsed > 2500*time.Millisecond {
		t.Fatalf("elapsed=%s; the refusal exceeded one 1500 ms listing budget", elapsed)
	}
	f.assertReadOnlyHc(t)
	f.assertHerdrNeverCalled(t)
}

// [E7] SOH-854 sweep: every release not-found refusal path bounds itself at
// the one 1500 ms listing budget under a hanging Core — plain, --close,
// --force, --keep-copies, existing and missing state, valid and invalid
// names — each spending exactly one `ls` (the missing-state fast path and
// the invalid-name hint spend none of their own when the snapshot already
// covered the lookup, and the plain path's hint spends the one list).
func TestReleaseForeignCwdHangingListingSweep(t *testing.T) {
	for _, tc := range []struct {
		name   string
		exists bool
		args   []string
	}{
		{name: "plain-existing", exists: true, args: []string{"worker"}},
		{name: "plain-missing", args: []string{"worker"}},
		{name: "close-existing", exists: true, args: []string{"worker", "--close"}},
		{name: "close-missing", args: []string{"worker", "--close"}},
		{name: "force-close-existing", exists: true, args: []string{"worker", "--close", "--force"}},
		{name: "keep-copies-existing", exists: true, args: []string{"worker", "--keep-copies"}},
		{name: "close-invalid-existing", exists: true, args: []string{"Worker", "--close"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newForeignCwdFixture(t, []fakecli.Rule{
				{Argv: []string{"ls"}, ArgvPrefix: true, Stdout: `{"terminals":[]}`, Delay: 2000},
			})
			if tc.exists {
				if err := os.MkdirAll(f.sdB, 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(f.sdB, "agents.tsv"), []byte(emptyRosterHeader), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			t.Chdir(f.foreign)
			start := time.Now()
			code, _, stderr := f.run(t, tc.args...)
			elapsed := time.Since(start)
			if code != 3 {
				t.Fatalf("code=%d stderr=%q elapsed=%s; want 3", code, stderr, elapsed)
			}
			if listings := countListings(t, f); listings != 1 {
				t.Fatalf("%s refusal spent %d terminal listings; want one", tc.name, listings)
			}
			if elapsed > 2500*time.Millisecond {
				t.Fatalf("%s elapsed=%s; the refusal exceeded one 1500 ms listing budget", tc.name, elapsed)
			}
			if strings.Contains(stderr, "Worker' is not a valid agent name") != (tc.args[0] == "Worker") {
				t.Fatalf("%s stderr=%q; the invalid-name reason does not match the name", tc.name, stderr)
			}
			if !strings.Contains(stderr, "soho resolves the session from the current directory") {
				t.Fatalf("%s stderr=%q; the refusal lacks the cwd rule", tc.name, stderr)
			}
			f.assertReadOnlyHc(t)
		})
	}
}

// [E8] SOH-854 round 2 F1: the snapshot classification the shared --close
// lookup runs — the invariants the session listing still leaves open, each
// with a registry row that only that invariant stops: the caller's own
// pane, a released name in another pane, a terminal release never
// registered, an empty snapshot and an unresolvable caller session.
func TestReleaseCloseSnapshotClassification(t *testing.T) {
	f := newForeignCwdFixture(t, nil)
	if err := os.MkdirAll(f.sdB, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.sdB, "agents.tsv"), []byte(emptyRosterHeader), 0o600); err != nil {
		t.Fatal(err)
	}
	registry := "# name\tpane\tkind\treleased\n" +
		"worker\tt7\tcodex\tnow\north\tt1\tcodex\tnow\n"
	if err := os.WriteFile(filepath.Join(f.sdB, "released-panes.tsv"), []byte(registry), 0o600); err != nil {
		t.Fatal(err)
	}
	ctx := &core.Config{Entries: map[string]core.ConfigEntry{}}
	caller := transport.Caller{Inside: true, PaneID: "t1", WorkspaceID: "sX"}
	terminals := []transport.Terminal{
		{PaneID: "t1", Name: "orch", NativeState: "live", State: "idle"},
		{PaneID: "t7", Name: "worker", NativeState: "live", State: "idle"},
		{PaneID: "t8", Name: "worker", NativeState: "live", State: "idle"},
		{PaneID: "t5", Name: "stray", NativeState: "live", State: "idle"},
	}
	orphan, ok := core.FindOrphanInSnapshot("worker", ctx, f.env, f.foreign, caller, terminals)
	if !ok || orphan.Pane != "t7" || orphan.State != "idle" {
		t.Fatalf("FindOrphanInSnapshot(worker)=%#v ok=%v; want the released pane t7", orphan, ok)
	}
	if _, ok := core.FindOrphanInSnapshot("orch", ctx, f.env, f.foreign, caller, terminals); ok {
		t.Fatal("the caller's own pane counted as an orphan")
	}
	otherPane := []transport.Terminal{
		{PaneID: "t8", Name: "worker", NativeState: "live", State: "idle"},
	}
	if _, ok := core.FindOrphanInSnapshot("worker", ctx, f.env, f.foreign, caller, otherPane); ok {
		t.Fatal("the released name in another pane is not the live agent")
	}
	if _, ok := core.FindOrphanInSnapshot("stray", ctx, f.env, f.foreign, caller, terminals); ok {
		t.Fatal("a terminal release never registered counted as an orphan")
	}
	if _, ok := core.FindOrphanInSnapshot("worker", ctx, f.env, f.foreign, caller, nil); ok {
		t.Fatal("an empty snapshot found an orphan")
	}
	noSession := transport.Caller{Inside: true, PaneID: "t1"}
	if _, ok := core.FindOrphanInSnapshot("worker", ctx, f.env, f.foreign, noSession, terminals); ok {
		t.Fatal("an unresolvable caller session found an orphan")
	}
}

// [E9] SOH-854 round 2 F3, adapted from the review probe
// TestReviewRound2ExpectedRowMissingState: cmdReleaseWithExpectedRow with a
// non-empty expected row and a missing state dir exits 4 with the reopen
// retry — the identity guard runs before the missing-state refusal — while
// the same missing state with no expected row stays the ordinary not-found
// refusal (exit 3).
func TestReleaseForeignCwdExpectedRowMissingStateRefusesWithRetry(t *testing.T) {
	run := func(t *testing.T, row string) (int, string) {
		t.Helper()
		f := newForeignCwdFixture(t, []fakecli.Rule{
			{Argv: []string{"ls"}, ArgvPrefix: true, Stdout: `{"terminals":[]}`},
		})
		t.Chdir(f.foreign)
		oldOut, oldErr := platform.Stdout, platform.Stderr
		var out, stderr strings.Builder
		platform.Stdout, platform.Stderr = &out, &stderr
		ctx := &core.Config{Entries: map[string]core.ConfigEntry{}}
		code, message := 0, ""
		func() {
			defer func() {
				if value := recover(); value != nil {
					exit, ok := value.(*platform.ExitError)
					if !ok {
						panic(value)
					}
					code, message = exit.Code, exit.Msg
				}
			}()
			code = cmdReleaseWithExpectedRow([]string{"worker", "--close"}, ctx, f.env, f.foreign, releaseTarget{stateDir: f.sdB, row: row})
		}()
		platform.Stdout, platform.Stderr = oldOut, oldErr
		if code == 0 {
			t.Fatal("the expected-row release returned without a refusal")
		}
		if message == "" {
			message = stderr.String()
		}
		return code, message
	}
	t.Run("expected-row", func(t *testing.T) {
		code, message := run(t, "worker-row")
		if code != 4 || !strings.Contains(message, "reopen: worker roster changed after preflight; retry") {
			t.Fatalf("code=%d message=%q; want 4 with the reopen retry", code, message)
		}
	})
	t.Run("no-expected-row", func(t *testing.T) {
		code, message := run(t, "")
		if code != 3 || !strings.Contains(message, "is not in the roster") {
			t.Fatalf("code=%d message=%q; want the ordinary not-found refusal 3", code, message)
		}
		if strings.Contains(message, "roster changed after preflight") {
			t.Fatalf("message=%q; the guard fired without an expected row", message)
		}
	})
}
