package main

// The wake model's own tests (SOH-823 stage 2, correction round 1): the fake
// core's wake-shaped terminal.run through the real built fakehc binary, the
// model's invariants through checkWake (the function the check handler
// calls), the planted bug's drop, the arm-line parse, the handler wiring of
// the second test, the trial's scrubbed environment, the kill/rm supervisor
// wait and the arm expectations (the F1–F4 corrections). Every child
// environment here is built through testutil.CleanEnv (the
// internal/archtest environment boundary).

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/testutil"
)

// runFakehcCore is runFakehc with the persistent core directory the wake
// tests need.
func runFakehcCore(t *testing.T, bin, logPath, coreDir, stdin string, argv ...string) (int, string, string) {
	t.Helper()
	cmd := fakehcCmd(t, bin, logPath, coreDir, argv...)
	if stdin != "" {
		cmd.Stdin = strings.NewReader(stdin)
	}
	var stdout, stderr strings.Builder
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	code := 0
	if cmd.ProcessState != nil {
		code = cmd.ProcessState.ExitCode()
	}
	if err != nil && code == 0 {
		t.Fatalf("fakehc %v: %v", argv, err)
	}
	return code, stdout.String(), stderr.String()
}

// fakehcExtraEnv carries the environment one test adds to every fakehc
// launch (the spawn-registration knob, the system trial's): the test sets it
// and clears it in its cleanup, so the fake's child environment stays built
// through fakehcChildEnv plus what this test names.
var fakehcExtraEnv []string

// fakehcChildEnv is the environment every direct fakehc launch in this
// package's tests gets (review F1, round 2): testutil.CleanEnv plus the
// launch's own fake-core paths and the test's deliberate knobs — and never
// an inherited FAKEHC_*/FAKECORE_ key, so a knob in the runner's environment
// cannot leak into a child that was not given it. The scrub is the trial
// environment's own predicate (isFakehcVar in main.go), reused here; a knob
// a test sets on purpose arrives through the `own` assignments or
// fakehcExtraEnv, appended after the scrub.
func fakehcChildEnv(t *testing.T, own ...string) []string {
	t.Helper()
	env := []string{}
	for _, kv := range testutil.CleanEnv(t) {
		name, _, _ := strings.Cut(kv, "=")
		if isFakehcVar(name) {
			continue
		}
		env = append(env, kv)
	}
	return append(env, own...)
}

func fakehcCmd(t *testing.T, bin, logPath, coreDir string, argv ...string) *exec.Cmd {
	t.Helper()
	cmd := exec.Command(bin, argv...)
	cmd.Dir = t.TempDir()
	cmd.Env = append(fakehcChildEnv(t, "FAKEHC_LOG="+logPath, "FAKECORE_DIR="+coreDir), fakehcExtraEnv...)
	return cmd
}

// waitFor polls cond until it holds or the deadline passes.
func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

func connectFrame(id int, method string, params string) string {
	if params == "" {
		return `{"id":` + itoa(id) + `,"method":"` + method + `"}` + "\n"
	}
	return `{"id":` + itoa(id) + `,"method":"` + method + `","params":` + params + "}\n"
}

func itoa(n int) string { return strconv.Itoa(n) }

// TestFakehcWakeChildLifecycle drives the wake-shaped run through the real
// fakehc binary: the child really starts and its output is captured, the
// name is taken while the child lives, kill ends it (the record turns
// finished with its exit note), rm removes the record and a second rm is the
// not-found exit.
func TestFakehcWakeChildLifecycle(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the fake core's child runs /bin/sh; Windows has no such shell here (SOH-848)")
	}
	// The spawn shape registers its name only under the knob (the system
	// trial's): this test proves both halves — the registration and the
	// conflict it feeds — so it adds the knob to its fakehc launches.
	fakehcExtraEnv = []string{"FAKEHC_REGISTER_SPAWNS=1"}
	t.Cleanup(func() { fakehcExtraEnv = nil })
	bin := buildFakehc(t)
	log := filepath.Join(t.TempDir(), "fakehc.log")
	core := t.TempDir()
	argv := []string{"/bin/sh", "-c", "echo child-ran; sleep 30"}
	stdin := connectFrame(1, "hello", "") +
		connectFrame(2, "terminal.run", wakeRunParamsRaw(t, "wake-w0", argv))
	code, stdout, _ := runFakehcCore(t, bin, log, core, stdin, "connect", "--json")
	if code != 0 {
		t.Fatalf("connect exited %d", code)
	}
	if !strings.Contains(stdout, `"address":"wake-w0"`) {
		t.Fatalf("terminal.run answer = %q, want the address", stdout)
	}
	// The child really runs: its output lands in the capture file.
	waitFor(t, "the child's output", func() bool {
		data, err := os.ReadFile(filepath.Join(core, "terminals", "wake-w0.out"))
		return err == nil && strings.Contains(string(data), "child-ran")
	})
	rec, ok := coreRecordOf(core, "wake-w0")
	if !ok || rec.State != "live" || rec.Parent != "t-caller" {
		t.Fatalf("record = %+v ok=%v, want a live record of t-caller", rec, ok)
	}
	// The same live name is taken: hc's name_taken error.
	stdin = connectFrame(1, "hello", "") + connectFrame(2, "terminal.run", wakeRunParamsRaw(t, "wake-w0", argv))
	_, stdout, _ = runFakehcCore(t, bin, log, core, stdin, "connect", "--json")
	if !strings.Contains(stdout, `"kind":"name_taken"`) {
		t.Fatalf("second run answer = %q, want name_taken", stdout)
	}
	// The spawn shape stays fictional but registers its name: the record
	// holds the name live (the core allocates names machine-wide), while no
	// program, capture or supervisor ever stands behind it.
	spawnParams, _ := json.Marshal(map[string]any{
		"argv": []string{"/bin/sh", "-c", "echo worker"}, "caller": "t-caller", "cwd": os.TempDir(),
		"env": map[string]string{"SOHO_TRANSPORT": "hc"}, "labels": map[string]string{"soho.session": "tear-fake-session"},
		"name": "soh823-w9", "no_notify": true, "outlive_parent": true, "wait": false,
	})
	stdin = connectFrame(1, "hello", "") + connectFrame(2, "terminal.run", string(spawnParams))
	_, stdout, _ = runFakehcCore(t, bin, log, core, stdin, "connect", "--json")
	if !strings.Contains(stdout, `"address":"soh823-w9"`) {
		t.Fatalf("spawn answer = %q, want the address", stdout)
	}
	spawnRec, ok := coreRecordOf(core, "soh823-w9")
	if !ok || spawnRec.State != "live" || spawnRec.Parent != "t-caller" {
		t.Fatalf("record = %+v ok=%v, want the live fictional record of t-caller", spawnRec, ok)
	}
	if _, err := os.Stat(filepath.Join(core, "terminals", "soh823-w9.out")); err == nil {
		t.Fatal("the spawn shape captured output; only the wake child's run is real")
	}
	if _, err := os.Stat(filepath.Join(core, "terminals", "soh823-w9.sup")); err == nil {
		t.Fatal("the spawn shape started a supervisor; only the wake child's run is real")
	}
	// get answers the fictional worker shape, with the derived status state.
	_, stdout, _ = runFakehcCore(t, bin, log, core, "", "get", "soh823-w9", "--json")
	if !strings.Contains(stdout, `"argv":["pi"`) || !strings.Contains(stdout, `"state":"live"`) {
		t.Fatalf("get = %q, want the fictional worker record", stdout)
	}
	// The taken name is a conflict: a second run of it answers name_taken,
	// the error soho's spawn suffix rename reads.
	stdin = connectFrame(1, "hello", "") + connectFrame(2, "terminal.run", string(spawnParams))
	_, stdout, _ = runFakehcCore(t, bin, log, core, stdin, "connect", "--json")
	if !strings.Contains(stdout, `"kind":"name_taken"`) {
		t.Fatalf("second spawn answer = %q, want name_taken", stdout)
	}
	// kill ends the fictional record at once — finished with its note, no
	// supervisor wait — and rm removes it.
	code, stdout, _ = runFakehcCore(t, bin, log, core, "", "kill", "soh823-w9", "--json")
	if code != 0 || !strings.Contains(stdout, `"state":"finished"`) {
		t.Fatalf("kill exited %d stdout %q", code, stdout)
	}
	// F1.1: get on the killed fictional worker answers the finished record —
	// the real hc answers an ended terminal as ended, never as live (SOH-823
	// stage 4 correction, F1).
	code, stdout, _ = runFakehcCore(t, bin, log, core, "", "get", "soh823-w9", "--json")
	if code != 0 || !strings.Contains(stdout, `"state":"finished"`) {
		t.Fatalf("get after kill exited %d stdout %q, want the finished record", code, stdout)
	}
	if strings.Contains(stdout, `"state":"live"`) {
		t.Fatalf("get after kill = %q, want finished, never live", stdout)
	}
	// F1.3: ls after kill still lists the record, finished.
	_, stdout, _ = runFakehcCore(t, bin, log, core, "", "ls", "--json")
	if !strings.Contains(stdout, "soh823-w9") || !strings.Contains(stdout, `"state":"finished"`) {
		t.Fatalf("ls after kill = %q, want the finished record listed", stdout)
	}
	code, _, _ = runFakehcCore(t, bin, log, core, "", "rm", "soh823-w9", "--json")
	if code != 0 {
		t.Fatalf("rm exited %d, want 0 with the record present", code)
	}
	if _, ok := coreRecordOf(core, "soh823-w9"); ok {
		t.Fatal("the fictional record survived rm")
	}
	// F1.2: the removed registered name answers the real hc's not-found —
	// the client observes gone, never a worker still live (internal/hcbackend
	// backend.go Get: notFound maps to State "gone").
	code, _, _ = runFakehcCore(t, bin, log, core, "", "get", "soh823-w9", "--json")
	if code != 3 {
		t.Fatalf("get after rm exited %d, want 3 (not-found)", code)
	}
	// A name this core never registered keeps the stage-1 fallback even under
	// the knob: the tombstone belongs to the removed registration alone.
	code, stdout, _ = runFakehcCore(t, bin, log, core, "", "get", "soh823-unregistered", "--json")
	if code != 0 || !strings.Contains(stdout, `"argv":["pi"`) || !strings.Contains(stdout, `"state":"live"`) {
		t.Fatalf("get of an unregistered name = %d %q, want the stage-1 fallback", code, stdout)
	}
	// kill ends the child: the answer is the finished record, and the
	// supervisor leaves the finished record and its exit note behind.
	code, stdout, _ = runFakehcCore(t, bin, log, core, "", "kill", "wake-w0", "--json")
	if code != 0 || !strings.Contains(stdout, `"state":"finished"`) {
		t.Fatalf("kill exited %d stdout %q", code, stdout)
	}
	waitFor(t, "the finished record", func() bool {
		rec, ok := coreRecordOf(core, "wake-w0")
		return ok && rec.State == "finished"
	})
	if _, err := os.Stat(filepath.Join(core, "notes", "wake-w0.note")); err != nil {
		t.Fatalf("the finished wake left no exit note: %v", err)
	}
	// The listing answers the record, the label filter keeps it.
	_, stdout, _ = runFakehcCore(t, bin, log, core, "", "ls", "--json")
	if !strings.Contains(stdout, "wake-w0") {
		t.Fatalf("ls = %q, want the record", stdout)
	}
	_, stdout, _ = runFakehcCore(t, bin, log, core, "", "ls", "--label", "soho.session=tear-fake-session", "--json")
	if !strings.Contains(stdout, "wake-w0") {
		t.Fatalf("labelled ls = %q, want the record", stdout)
	}
	_, stdout, _ = runFakehcCore(t, bin, log, core, "", "ls", "--label", "soho.session=other", "--json")
	if strings.Contains(stdout, "wake-w0") {
		t.Fatalf("labelled ls of another session = %q, want no record", stdout)
	}
	// rm removes the record; a second rm is the not-found exit.
	code, _, _ = runFakehcCore(t, bin, log, core, "", "rm", "wake-w0", "--json")
	if code != 0 {
		t.Fatalf("rm exited %d, want 0 with the record present", code)
	}
	if _, ok := coreRecordOf(core, "wake-w0"); ok {
		t.Fatal("the record survived rm")
	}
	code, _, _ = runFakehcCore(t, bin, log, core, "", "rm", "wake-w0", "--json")
	if code != 3 {
		t.Fatalf("second rm exited %d, want 3", code)
	}
	// get of a removed name falls back to the fictional worker record.
	_, stdout, _ = runFakehcCore(t, bin, log, core, "", "get", "wake-w0", "--json")
	if !strings.Contains(stdout, `"argv":["pi"`) {
		t.Fatalf("get = %q, want the fictional worker record", stdout)
	}
}

// wakeRunParamsRaw builds the wake-shaped params with a real argv.
func wakeRunParamsRaw(t *testing.T, name string, argv []string) string {
	t.Helper()
	params, err := json.Marshal(map[string]any{
		"argv":           argv,
		"caller":         "t-caller",
		"cwd":            t.TempDir(),
		"env":            map[string]string{"SOHO_TRANSPORT": "hc", "SOHO_STATE_DIR": t.TempDir()},
		"labels":         map[string]string{"soho.session": "tear-fake-session"},
		"name":           name,
		"no_notify":      false,
		"outlive_parent": false,
		"wait":           false,
	})
	if err != nil {
		t.Fatal(err)
	}
	return string(params)
}

// TestFakehcWakeShapeNeedsCoreDir fails loudly when the wake-shaped run has
// no core directory to record in: an RPC error, never a silent stand-in.
func TestFakehcWakeShapeNeedsCoreDir(t *testing.T) {
	bin := buildFakehc(t)
	log := filepath.Join(t.TempDir(), "fakehc.log")
	argv := []string{"/bin/sh", "-c", "true"}
	stdin := connectFrame(1, "hello", "") + connectFrame(2, "terminal.run", wakeRunParamsRaw(t, "wake-w0", argv))
	code, stdout, _ := runFakehcCore(t, bin, log, "", stdin, "connect", "--json")
	if code != 0 {
		t.Fatalf("connect exited %d", code)
	}
	if !strings.Contains(stdout, "fakehc-no-core-dir") {
		t.Fatalf("answer = %q, want the no-core-dir error", stdout)
	}
}

// TestFakehcUnregisteredGetFallback holds the stage-1 stateless answer with
// the knob off (F1.4): a name the core holds no record for answers the
// fictional live worker record — the shape the roster, wake and settle models
// were built against — untouched by the registered-name corrections.
func TestFakehcUnregisteredGetFallback(t *testing.T) {
	bin := buildFakehc(t)
	log := filepath.Join(t.TempDir(), "fakehc.log")
	core := t.TempDir()
	code, stdout, _ := runFakehcCore(t, bin, log, core, "", "get", "soh823-w9", "--json")
	if code != 0 || !strings.Contains(stdout, `"argv":["pi"`) || !strings.Contains(stdout, `"state":"live"`) || !strings.Contains(stdout, `"reported":true`) {
		t.Fatalf("get with no record = %d %q, want the stage-1 fictional live worker record", code, stdout)
	}
}

// TestFakehcSuperviseWithoutLaunchRequest fails loudly on a launch request
// that was never written.
func TestFakehcSuperviseWithoutLaunchRequest(t *testing.T) {
	bin := buildFakehc(t)
	log := filepath.Join(t.TempDir(), "fakehc.log")
	code, _, stderr := runFakehcCore(t, bin, log, t.TempDir(), "", "supervise", t.TempDir(), "wake-never")
	if code == 0 {
		t.Fatal("supervise without a launch request exited 0")
	}
	if !strings.Contains(stderr, "no launch request") {
		t.Fatalf("stderr = %q, want the missing launch request", stderr)
	}
}

// ---------------------------------------------------------------------------------------------
// The model's invariants, through checkWake — the function the check handler
// calls.

// wakeFactBuilder assembles wakeFacts over a temporary fake core.
type wakeFactBuilder struct {
	facts wakeFacts
	dir   string
}

func newWakeFacts(t *testing.T) *wakeFactBuilder {
	t.Helper()
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "terminals"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "notes"), 0o700); err != nil {
		t.Fatal(err)
	}
	b := &wakeFactBuilder{dir: dir}
	b.facts = wakeFacts{
		Snap:      &wakeSnap{Roster: []string{}, Wakes: []wakeSnapRec{}},
		Reported:  map[string]bool{},
		Pointered: map[string]bool{},
		Live:      []string{},
		CoreDir:   dir,
	}
	return b
}

// child writes one fake core record (and, when finished, its exit note).
func (b *wakeFactBuilder) child(t *testing.T, name, state, parent string, agents []string, note bool) {
	t.Helper()
	rec := map[string]any{"name": name, "state": state, "parent": parent, "pid": 4242}
	data, _ := json.Marshal(rec)
	if err := os.WriteFile(filepath.Join(b.dir, "terminals", name+".json"), data, 0o600); err != nil {
		t.Fatal(err)
	}
	if agents != nil {
		// The snapshot's owner is the record's sidecar: the caller that
		// armed it — the same caller the core record carries as parent.
		b.facts.Snap.Wakes = append(b.facts.Snap.Wakes, wakeSnapRec{Name: name, Agents: agents, Owner: parent})
	}
	if note {
		if err := os.WriteFile(filepath.Join(b.dir, "notes", name+".note"), []byte("{}"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	b.facts.Core = readCoreRecords(b.dir)
}

func (b *wakeFactBuilder) wake(name string, agents ...string) {
	b.facts.Wakes = append(b.facts.Wakes, wakeRec{Name: name, Agents: agents, Owner: callerTerminal})
}

func assertWakeFails(t *testing.T, b *wakeFactBuilder, wantName string) {
	t.Helper()
	name, message, _, _ := checkWake(b.facts)
	if name != wantName {
		t.Fatalf("checkWake failed with %q (%s), want %q", name, message, wantName)
	}
	if message == "" {
		t.Fatalf("the %s failure carries no message", wantName)
	}
}

func assertWakePasses(t *testing.T, b *wakeFactBuilder) {
	t.Helper()
	if name, message, _, _ := checkWake(b.facts); name != "" {
		t.Fatalf("checkWake failed with %q: %s, want the invariants to hold", name, message)
	}
}

func TestWakeInvariantOneLiveWakePerAgent(t *testing.T) {
	// Two live wakes of one caller watching the same agent: refused.
	b := newWakeFacts(t)
	b.wake("wake-w0", "w0")
	b.wake("wake-w1", "w0")
	b.child(t, "wake-w0", "live", callerTerminal, []string{"w0"}, false)
	b.child(t, "wake-w1", "live", callerTerminal, []string{"w0"}, false)
	assertWakeFails(t, b, "one-live-wake-per-agent")
	// One live wake per agent: held.
	b = newWakeFacts(t)
	b.wake("wake-w0", "w0")
	b.child(t, "wake-w0", "live", callerTerminal, []string{"w0"}, false)
	assertWakePasses(t, b)
	// Another caller's live wake over the same agent is not this caller's:
	// held (the obligation is per owner).
	b = newWakeFacts(t)
	b.wake("wake-w0", "w0")
	b.child(t, "wake-w0", "live", "t-other", []string{"w0"}, false)
	b.facts.Wakes[0].Owner = "t-other"
	assertWakePasses(t, b)
}

func TestWakeInvariantNoOrphanWakeChild(t *testing.T) {
	b := newWakeFacts(t)
	// A live child with no wake record: an orphan.
	b.child(t, "wake-lost", "live", callerTerminal, nil, false)
	assertWakeFails(t, b, "no-orphan-wake-child")
}

func TestWakeInvariantRecordsMatch(t *testing.T) {
	// The model armed a wake the observe does not report: refused.
	b := newWakeFacts(t)
	b.wake("wake-w0", "w0")
	b.child(t, "wake-w0", "live", callerTerminal, nil, false)
	b.facts.Snap.Wakes = nil
	assertWakeFails(t, b, "wake-records-match")
	// The observe reports a wake the model never armed: refused.
	b = newWakeFacts(t)
	b.child(t, "wake-w0", "live", callerTerminal, []string{"w0"}, false)
	assertWakeFails(t, b, "wake-records-match")
	// The observe reports different agents: refused.
	b = newWakeFacts(t)
	b.wake("wake-w0", "w0", "w1")
	b.child(t, "wake-w0", "live", callerTerminal, []string{"w0"}, false)
	assertWakeFails(t, b, "wake-records-match")
	// The matching record: held.
	b = newWakeFacts(t)
	b.wake("wake-w0", "w0")
	b.child(t, "wake-w0", "live", callerTerminal, []string{"w0"}, false)
	assertWakePasses(t, b)
}

func TestWakeInvariantReplacedAndCarried(t *testing.T) {
	// An arm that replaced the wrong wakes: refused.
	b := newWakeFacts(t)
	b.facts.Events = []armEvent{{Kind: "armed", Requested: []string{"w1"}, Replaced: []string{"wake-w9"}, ExpectReplaced: []string{"wake-w0"}}}
	assertWakeFails(t, b, "replaced-accurate")
	// An arm that carried the wrong agents: refused.
	b = newWakeFacts(t)
	b.facts.Events = []armEvent{{Kind: "armed", Requested: []string{"w1"}, Carried: []string{"w3"}, ExpectCarried: []string{"w0"}}}
	assertWakeFails(t, b, "carried-accurate")
	// An arm that carried an agent whose report was already complete: the
	// expectation excludes it, so answering with it is refused.
	b = newWakeFacts(t)
	b.facts.Events = []armEvent{{Kind: "armed", Requested: []string{"w1"}, Carried: []string{"w0"}, ExpectCarried: []string{}}}
	b.facts.Reported["w0"] = true
	b.facts.Pointered["w0"] = true
	assertWakeFails(t, b, "carried-accurate")
	// The exact answers: held.
	b = newWakeFacts(t)
	b.facts.Events = []armEvent{{Kind: "armed", Requested: []string{"w1"}, Replaced: []string{"wake-w0"}, Carried: []string{"w0"}, ExpectReplaced: []string{"wake-w0"}, ExpectCarried: []string{"w0"}}}
	assertWakePasses(t, b)
	// A not-armed event answers nothing and is held as it stands.
	b = newWakeFacts(t)
	b.facts.Events = []armEvent{{Kind: "not-armed"}}
	assertWakePasses(t, b)
}

func TestWakeInvariantNoArmWhenComplete(t *testing.T) {
	// An arm that armed an agent whose report was already complete: refused.
	b := newWakeFacts(t)
	b.facts.Events = []armEvent{{Kind: "armed", Requested: []string{"w0"}, Agents: []string{"w0"}, ReportedAtArm: map[string]bool{"w0": true}}}
	assertWakeFails(t, b, "no-arm-when-complete")
	// An all-complete request that armed a wake anyway: refused.
	b = newWakeFacts(t)
	b.facts.Events = []armEvent{{Kind: "armed", Requested: []string{"w0", "w1"}, Agents: []string{"w2"}, ReportedAtArm: map[string]bool{"w0": true, "w1": true}}}
	assertWakeFails(t, b, "no-arm-when-complete")
	// The complete agent excluded, the wake armed over the rest: held.
	b = newWakeFacts(t)
	b.facts.Events = []armEvent{{Kind: "armed", Requested: []string{"w0", "w1"}, Agents: []string{"w1"}, ReportedAtArm: map[string]bool{"w0": true}}}
	assertWakePasses(t, b)
	// A wake armed before its agent reported keeps watching it: held.
	b = newWakeFacts(t)
	b.wake("wake-w0", "w0")
	b.child(t, "wake-w0", "finished", callerTerminal, []string{"w0"}, true)
	b.facts.Reported["w0"] = true
	b.facts.Pointered["w0"] = true
	assertWakePasses(t, b)
}

func TestWakeInvariantChildEndsWhenSettled(t *testing.T) {
	// Every watched agent settled and the child still lives: refused.
	b := newWakeFacts(t)
	b.wake("wake-w0", "w0")
	b.child(t, "wake-w0", "live", callerTerminal, []string{"w0"}, false)
	b.facts.Reported["w0"] = true
	b.facts.Pointered["w0"] = true
	assertWakeFails(t, b, "child-ends-when-settled")
	// The --any wake ends once one agent settled: refused while it lives.
	b = newWakeFacts(t)
	b.facts.Wakes = []wakeRec{{Name: "wake-any", Agents: []string{"w0", "w1"}, Owner: callerTerminal, Any: true}}
	b.child(t, "wake-any", "live", callerTerminal, []string{"w0", "w1"}, false)
	b.facts.Reported["w0"] = true
	b.facts.Pointered["w0"] = true
	assertWakeFails(t, b, "child-ends-when-settled")
	// A finished child without its exit note: refused.
	b = newWakeFacts(t)
	b.wake("wake-w0", "w0")
	b.child(t, "wake-w0", "finished", callerTerminal, []string{"w0"}, false)
	b.facts.Reported["w0"] = true
	b.facts.Pointered["w0"] = true
	assertWakeFails(t, b, "child-ends-when-settled")
	// A finished child no watched agent ever reported: refused — the child
	// ended for no reason the model knows.
	b = newWakeFacts(t)
	b.wake("wake-w0", "w0")
	b.child(t, "wake-w0", "finished", callerTerminal, []string{"w0"}, true)
	assertWakeFails(t, b, "child-ends-when-settled")
	// Nor does a child that did not find its live agent in the roster: this
	// trial releases nobody, so the child read a wrong state directory.
	if err := os.WriteFile(filepath.Join(b.facts.CoreDir, "terminals", "wake-w0.out"), []byte("soho: agent 'w0' is not in the roster (state dir: /wrong)\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	assertWakeFails(t, b, "child-ends-when-settled")
	// The settled wake ended with its note: held.
	b = newWakeFacts(t)
	b.wake("wake-w0", "w0")
	b.child(t, "wake-w0", "finished", callerTerminal, []string{"w0"}, true)
	b.facts.Reported["w0"] = true
	b.facts.Pointered["w0"] = true
	assertWakePasses(t, b)
	// A released agent has no pointer now, however its report ended earlier:
	// the live child of the re-armed wake is held.
	b = newWakeFacts(t)
	b.wake("wake-w0", "w0")
	b.child(t, "wake-w0", "live", callerTerminal, []string{"w0"}, false)
	b.facts.Reported["w0"] = true
	assertWakePasses(t, b)
	// A wake whose record the observe still reports but the fake core no
	// longer holds: refused.
	b = newWakeFacts(t)
	b.wake("wake-gone", "w0")
	b.facts.Snap.Wakes = append(b.facts.Snap.Wakes, wakeSnapRec{Name: "wake-gone", Agents: []string{"w0"}, Owner: callerTerminal})
	assertWakeFails(t, b, "child-ends-when-settled")
}

func TestWakeInvariantSettleCompletes(t *testing.T) {
	b := newWakeFacts(t)
	b.facts.Settles = []settleEvent{{Name: "w0", Done: false}}
	assertWakeFails(t, b, "settle-completes")
	b = newWakeFacts(t)
	b.facts.Settles = []settleEvent{{Name: "w0", Done: true}}
	assertWakePasses(t, b)
}

func TestWakeInvariantRosterBothDirections(t *testing.T) {
	// A live worker missing from the roster: refused.
	b := newWakeFacts(t)
	b.facts.Live = []string{"w0"}
	assertWakeFails(t, b, "spawned-present")
	// A released worker the roster still holds: refused.
	b = newWakeFacts(t)
	b.facts.Live = nil
	b.facts.Snap.Roster = []string{"w0"}
	assertWakeFails(t, b, "released-absent")
	// A name the roster holds twice: refused.
	b = newWakeFacts(t)
	b.facts.Live = []string{"w0"}
	b.facts.Snap.Roster = []string{"w0", "w0"}
	assertWakeFails(t, b, "no-duplicates")
}

// TestWakeDropCarryPlantsTheBug checks the planted bug: the observe loses
// exactly one carried agent — the last carried one of the wake with the most
// agents — and nothing else; a carried-free snapshot loses nothing; two runs
// over the same facts drop the same agent.
func TestWakeDropCarryPlantsTheBug(t *testing.T) {
	model := newWakeModel()
	model.wakes = []wakeRec{
		{Name: "wake-a", Agents: []string{"w0", "w1"}, Owner: callerTerminal, Carried: []string{"w1"}},
		{Name: "wake-b", Agents: []string{"w2"}, Owner: callerTerminal},
	}
	snap := &wakeSnap{Roster: []string{"w0", "w1", "w2"}, Wakes: []wakeSnapRec{
		{Name: "wake-a", Agents: []string{"w0", "w1"}, Owner: callerTerminal, Carried: []string{"w1"}},
		{Name: "wake-b", Agents: []string{"w2"}, Owner: callerTerminal},
	}}
	applyDropCarry(snap, model)
	if len(snap.Wakes[0].Agents) != 1 || snap.Wakes[0].Agents[0] != "w0" {
		t.Fatalf("the bug dropped %v from wake-a, want [w0] (the carried w1 gone)", snap.Wakes[0].Agents)
	}
	if !slicesEqualUnordered(snap.Wakes[1].Agents, []string{"w2"}) {
		t.Fatalf("wake-b changed: %v", snap.Wakes[1].Agents)
	}
	// The same facts drop the same agent.
	again := &wakeSnap{Roster: snap.Roster, Wakes: []wakeSnapRec{
		{Name: "wake-a", Agents: []string{"w0", "w1"}, Owner: callerTerminal, Carried: []string{"w1"}},
		{Name: "wake-b", Agents: []string{"w2"}, Owner: callerTerminal},
	}}
	applyDropCarry(again, model)
	if !slicesEqualUnordered(again.Wakes[0].Agents, snap.Wakes[0].Agents) {
		t.Fatalf("two runs dropped differently: %v vs %v", again.Wakes[0].Agents, snap.Wakes[0].Agents)
	}
	// No carried wake anywhere: nothing is dropped.
	plain := &wakeSnap{Wakes: []wakeSnapRec{{Name: "wake-b", Agents: []string{"w2"}}}}
	applyDropCarry(plain, newWakeModel())
	if !slicesEqualUnordered(plain.Wakes[0].Agents, []string{"w2"}) {
		t.Fatalf("the carried-free snapshot changed: %v", plain.Wakes[0].Agents)
	}
}

func TestWakeShouldExit(t *testing.T) {
	reported := map[string]bool{"w0": true}
	if !wakeShouldExit(wakeRec{Agents: []string{"w0"}, Any: true}, reported) {
		t.Fatal("the --any wake should end once one agent settled")
	}
	if wakeShouldExit(wakeRec{Agents: []string{"w0", "w1"}, Any: true}, reported) != true {
		t.Fatal("the --any wake should end once one of two settled")
	}
	if wakeShouldExit(wakeRec{Agents: []string{"w0", "w1"}}, reported) {
		t.Fatal("a non-any wake must wait for every agent")
	}
	if !wakeShouldExit(wakeRec{Agents: []string{"w0", "w1"}}, map[string]bool{"w0": true, "w1": true}) {
		t.Fatal("a non-any wake ends when every agent settled")
	}
	if wakeShouldExit(wakeRec{Agents: nil}, reported) {
		t.Fatal("an empty wake ends on nothing")
	}
}

func TestParseArmOut(t *testing.T) {
	kind, name, agents, replaced, carried := parseArmOut(`{"wake":"armed","agents":["w1","w0"],"terminal":"wake-x","name":"wake-x","timeout_ms":300000,"replaced":["wake-old"],"carried":["w0"]}` + "\n")
	if kind != "armed" || name != "wake-x" || !slicesEqualUnordered(agents, []string{"w1", "w0"}) ||
		!slicesEqualUnordered(replaced, []string{"wake-old"}) || !slicesEqualUnordered(carried, []string{"w0"}) {
		t.Fatalf("armed line parsed as %q %v %v %v %v", kind, name, agents, replaced, carried)
	}
	kind, _, _, _, _ = parseArmOut(`{"agent":"w1","status":"already-complete","report":"/x"}` + "\n" + `{"wake":"not-armed","reason":"every agent already has a complete report"}`)
	if kind != "not-armed" {
		t.Fatalf("complete+not-armed parsed as %q, want not-armed", kind)
	}
	kind, _, _, _, _ = parseArmOut(`{"agent":"w1","status":"already-complete"}`)
	if kind != "already-complete" {
		t.Fatalf("agent line parsed as %q, want already-complete", kind)
	}
	kind, name, _, _, _ = parseArmOut(`{"wake":"already-armed","agents":["w1"],"name":"wake-w1"}`)
	if kind != "already-armed" || name != "wake-w1" {
		t.Fatalf("already-armed parsed as %q %q", kind, name)
	}
	kind, _, _, _, _ = parseArmOut("soho: wait: a wake for 'w1' is already armed (t9)\n")
	if kind != "" {
		t.Fatalf("non-JSON stdout parsed as %q, want no event", kind)
	}
}

// ---------------------------------------------------------------------------------------------
// The handler wiring of the second test.

func TestHostServesBothTests(t *testing.T) {
	h := &host{}
	reply, err := h.handle(Request{ID: 1, Op: "describe", Raw: map[string]json.RawMessage{}})
	if err != nil {
		t.Fatal(err)
	}
	tests, ok := reply.Result.(map[string]any)["tests"].([]any)
	if !ok || len(tests) != 8 {
		t.Fatalf("describe result = %v, want eight tests", reply.Result)
	}
	ids := []string{}
	bugs := map[string]string{}
	for _, item := range tests {
		m := item.(map[string]any)
		ids = append(ids, m["id"].(string))
		if bug, ok := m["bug"].(string); ok {
			bugs[m["id"].(string)] = bug
		}
	}
	if !slicesEqualUnordered(ids, []string{testID, wakeTestID, settleTestID, systemTestID, reopenTestID, comebackTestID, copiesTestID, verifyTestID}) {
		t.Fatalf("describe ids = %v", ids)
	}
	if bugs[testID] != bugName || bugs[wakeTestID] != wakeBugName || bugs[settleTestID] != settleBugName || bugs[systemTestID] != systemBugName || bugs[comebackTestID] != comebackBugName || bugs[copiesTestID] != copiesBugName || bugs[verifyTestID] != verifyBugName {
		t.Fatalf("describe bugs = %v, want %s, %s, %s, %s, %s, %s and %s", bugs, bugName, wakeBugName, settleBugName, systemBugName, comebackBugName, copiesBugName, verifyBugName)
	}
	// The reopen test plants no bug: NoReopenGap is the declared known bug
	// SOH-857, not a planted one (SOH-823 stage 5b).
	if _, ok := bugs[reopenTestID]; ok {
		t.Fatalf("describe bugs = %v, want the reopen test to declare none", bugs)
	}
}

func TestHostOpenWakeTrial(t *testing.T) {
	h := &host{tmp: t.TempDir()}
	// The wake trial opens with its own bug only.
	reply, _ := h.handle(Request{ID: 2, Op: "open", Raw: map[string]json.RawMessage{
		"test": json.RawMessage(`"wake"`), "bug": json.RawMessage(`"drop-carry"`),
	}})
	if !reply.OK {
		t.Fatalf("wake open refused: %v", reply.Error)
	}
	if h.trial == nil || h.trial.kind != wakeTestID || h.trial.wake == nil {
		t.Fatalf("open did not build the wake trial: %+v", h.trial)
	}
	if _, err := os.Stat(h.trial.coreDir); err != nil {
		t.Fatalf("the wake trial has no fake core dir: %v", err)
	}
	// The roster test's bug on the wake test is a defect, as is an unknown test.
	h.trial = nil
	reply, _ = h.handle(Request{ID: 3, Op: "open", Raw: map[string]json.RawMessage{
		"test": json.RawMessage(`"wake"`), "bug": json.RawMessage(`"stale-roster"`),
	}})
	if reply.OK || reply.Error == nil || reply.Error.Kind != "defect" {
		t.Fatalf("wake open with the roster bug answered %+v, want a defect", reply)
	}
	h.trial = nil
	reply, _ = h.handle(Request{ID: 4, Op: "open", Raw: map[string]json.RawMessage{
		"test": json.RawMessage(`"nonsense"`),
	}})
	if reply.OK || reply.Error == nil || reply.Error.Kind != "defect" {
		t.Fatalf("open with an unknown test answered %+v, want a defect", reply)
	}
	h.trial = nil
	// The wake trial's settle and check are quiet before any action.
	if reply, err := h.handle(Request{ID: 5, Op: "open", Raw: map[string]json.RawMessage{"test": json.RawMessage(`"wake"`)}}); err != nil || !reply.OK {
		t.Fatalf("wake open refused: %v %+v", err, reply)
	}
	if reply, _ := h.handle(Request{ID: 6, Op: "settle", Raw: map[string]json.RawMessage{}}); !reply.OK {
		t.Fatalf("wake settle refused: %v", reply.Error)
	}
	if reply, _ := h.handle(Request{ID: 7, Op: "check", Raw: map[string]json.RawMessage{}}); !reply.OK {
		t.Fatalf("wake check refused: %v", reply.Error)
	}
	// The wake trial's choices name the pool actions and nothing else.
	reply, _ = h.handle(Request{ID: 8, Op: "choices", Raw: map[string]json.RawMessage{}})
	if !reply.OK {
		t.Fatalf("wake choices refused: %v", reply.Error)
	}
	choices, _ := reply.Result.(map[string]any)["choices"].([]any)
	if len(choices) == 0 {
		t.Fatal("the empty wake trial offers no choices")
	}
	for _, item := range choices {
		m := item.(map[string]any)
		action := m["action"].(map[string]any)
		if action["op"] != "spawn" {
			t.Fatalf("the empty wake trial offers %v, want only spawns", action)
		}
	}
}

// TestExpectedCarriedAgents holds the carry filter both directions: the
// requested agents, the already-complete ones and the ones the roster no
// longer holds are never carried; the rest are, in record order.
func TestExpectedCarriedAgents(t *testing.T) {
	pointered := map[string]bool{"w-complete": true}
	got := expectedCarriedAgents(
		[]string{"w0", "w-requested", "w-complete", "w-released"},
		[]string{"w-requested"},
		[]string{"w0", "w-complete"},
		pointered,
	)
	if !slicesEqualUnordered(got, []string{"w0"}) {
		t.Fatalf("carried = %v, want exactly [w0]", got)
	}
	// An empty watched set carries nothing, and a full roster carries all of
	// the unrequested, incomplete ones.
	if got := expectedCarriedAgents(nil, []string{"w0"}, []string{"w0"}, pointered); len(got) != 0 {
		t.Fatalf("empty watched set carried %v", got)
	}
	got = expectedCarriedAgents([]string{"w1", "w2"}, []string{"w1"}, []string{"w1", "w2"}, pointered)
	if !slicesEqualUnordered(got, []string{"w2"}) {
		t.Fatalf("carried = %v, want exactly [w2]", got)
	}
}

// ---------------------------------------------------------------------------------------------
// The F1–F4 corrections (stage 2, correction round 1).

// TestTrialEnvScrubbedOfSessionOverrides holds F1 through the production
// path — trial.env, what sohoAs hands every soho run of the trial: the host's
// session-family overrides never reach the child. SOHO_BIN above all (F1.1,
// the launcher override that would point the wake child at another binary
// than the one built from this tree), another SOHO_* setting (F1.2) and the
// HC_TERMINAL_ID / HERDR_* the host inherited (F1.3); the child gets exactly
// the trial's own settings, and its terminal identity once.
func TestTrialEnvScrubbedOfSessionOverrides(t *testing.T) {
	root := t.TempDir()
	previous := theHost
	theHost = &host{root: root, tmp: filepath.Join(root, ".tmp", "soh823")}
	defer func() { theHost = previous }()
	if err := os.MkdirAll(filepath.Join(theHost.tmp, "bin"), 0o755); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(theHost.tmp, "state-fixture")
	trial := &trial{
		n: 1, dir: dir,
		stateDir: filepath.Join(dir, "state"), coreDir: filepath.Join(dir, "fakecore"),
		homeDir: filepath.Join(dir, "home"), tmpHome: filepath.Join(dir, "tmp"),
		projDir: filepath.Join(dir, "proj"), kind: wakeTestID,
	}
	// Contaminate the host environment with the overrides a live soho session
	// exports; t.Setenv restores them after the test.
	t.Setenv("SOHO_BIN", "/usr/bin/true")
	t.Setenv("SOHO_SKILL_DIR", filepath.Join(root, "skill"))
	t.Setenv("SOHO_REGISTRY_DIR", filepath.Join(root, "registry"))
	t.Setenv("HERDR_SOHO_DIR", filepath.Join(root, "herdr-state"))
	t.Setenv("HERDR_WORKSPACE_ID", "w-real")
	t.Setenv("HC_TERMINAL_ID", "terminal-from-host")
	t.Setenv("CLAUDE_CODE_SESSION_ID", "s-real")
	env := trial.env()
	// No session-family variable survives; the trial's own soho keys are the
	// only session family the child holds.
	allowedSession := map[string]bool{
		"SOHO_TRANSPORT": true, "SOHO_STATE_DIR": true, "SOHO_WAIT_POLL_MS": true, "HC_TERMINAL_ID": true,
	}
	terminals := 0
	for _, kv := range env {
		name, _, _ := strings.Cut(kv, "=")
		if name == "HC_TERMINAL_ID" {
			terminals++
		}
		if testutil.IsSessionVar(name) && !allowedSession[name] {
			t.Fatalf("the trial env holds the session override %s", name)
		}
	}
	// F1.3: the host's terminal identity is replaced, never joined.
	if terminals != 1 {
		t.Fatalf("the trial env holds %d HC_TERMINAL_ID entries, want 1", terminals)
	}
	// The explicit settings are exactly the trial's.
	want := map[string]string{
		"HOME": trial.homeDir, "TMPDIR": trial.tmpHome, "FAKECORE_DIR": trial.coreDir,
		"SOHO_TRANSPORT": "hc", "SOHO_STATE_DIR": trial.stateDir, "HC_TERMINAL_ID": callerTerminal,
	}
	for name, value := range want {
		found := ""
		for _, kv := range env {
			if key, val, _ := strings.Cut(kv, "="); key == name {
				found = val
			}
		}
		if found != value {
			t.Fatalf("the trial env holds %s=%q, want %q", name, found, value)
		}
	}
	// The XDG roots live under the trial directory, and the fake binaries
	// lead PATH (the last PATH entry wins: os/exec deduplicates keeping the
	// latest, the inherited one rides along first).
	for _, name := range []string{"XDG_CONFIG_HOME", "XDG_CACHE_HOME", "XDG_STATE_HOME", "XDG_DATA_HOME"} {
		for _, kv := range env {
			if key, val, _ := strings.Cut(kv, "="); key == name && !strings.HasPrefix(val, dir+string(os.PathSeparator)) {
				t.Fatalf("the trial env holds %s=%q, want it under %s", name, val, dir)
			}
		}
	}
	path := ""
	for _, kv := range env {
		if key, val, _ := strings.Cut(kv, "="); key == "PATH" {
			path = val
		}
	}
	if !strings.HasPrefix(path, filepath.Join(theHost.tmp, "bin")+string(os.PathListSeparator)) {
		t.Fatalf("the last PATH does not lead with the trial bin dir: %q", path)
	}
}

// supervisorSidecarPid reads the supervisor pid the fake core's sidecar
// names for one terminal, failing the test when there is none to read.
func supervisorSidecarPid(t *testing.T, core, name string) int {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(core, "terminals", name+".sup"))
	if err != nil {
		t.Fatalf("no supervisor sidecar for %s: %v", name, err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(data)))
	if err != nil || pid <= 0 {
		t.Fatalf("supervisor sidecar for %s = %q", name, data)
	}
	return pid
}

// TestFakehcKillWaitsForSupervisor holds F2.1: kill answers only once the
// supervisor finished — the record marked finished and the exit note written
// — so Close's rm never runs while the program may still live. The child is
// a long sleeper: without the wait, kill answers while the record is still
// live and the supervisor still running.
func TestFakehcKillWaitsForSupervisor(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the fake core's child runs /bin/sh; Windows has no such shell here (SOH-848)")
	}
	bin := buildFakehc(t)
	log := filepath.Join(t.TempDir(), "fakehc.log")
	core := t.TempDir()
	argv := []string{"/bin/sh", "-c", "echo child-ran; sleep 30"}
	stdin := connectFrame(1, "hello", "") + connectFrame(2, "terminal.run", wakeRunParamsRaw(t, "wake-w0", argv))
	code, _, _ := runFakehcCore(t, bin, log, core, stdin, "connect", "--json")
	if code != 0 {
		t.Fatalf("connect exited %d", code)
	}
	waitFor(t, "the child's output", func() bool {
		data, err := os.ReadFile(filepath.Join(core, "terminals", "wake-w0.out"))
		return err == nil && strings.Contains(string(data), "child-ran")
	})
	code, stdout, _ := runFakehcCore(t, bin, log, core, "", "kill", "wake-w0", "--json")
	if code != 0 || !strings.Contains(stdout, `"state":"finished"`) {
		t.Fatalf("kill exited %d stdout %q", code, stdout)
	}
	// When kill answers, the record is already finished and the note down —
	// no wait of the caller's can precede the supervisor's end.
	rec, ok := coreRecordOf(core, "wake-w0")
	if !ok || rec.State != "finished" {
		t.Fatalf("kill answered while the record is %+v (ok=%v): the supervisor had not finished", rec, ok)
	}
	if _, err := os.Stat(filepath.Join(core, "notes", "wake-w0.note")); err != nil {
		t.Fatalf("kill answered with no exit note: %v", err)
	}
	// The supervisor process itself is gone once the record is finished.
	supPid := supervisorSidecarPid(t, core, "wake-w0")
	waitFor(t, "the supervisor to exit", func() bool { return !processAlive(supPid) })
}

// TestFakehcKillWaitsForSupervisorProcess holds F2.1 at the process level:
// the check is immediate, not a bounded wait — when kill answers, the
// supervisor pid the sidecar named is already out of the process table, so
// no wait of the caller's can precede the supervisor's end. A kill that
// answered on the record's markers alone would leave the process alive here.
func TestFakehcKillWaitsForSupervisorProcess(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the fake core's child runs /bin/sh; Windows has no such shell here (SOH-848)")
	}
	bin := buildFakehc(t)
	log := filepath.Join(t.TempDir(), "fakehc.log")
	core := t.TempDir()
	argv := []string{"/bin/sh", "-c", "echo child-ran; sleep 30"}
	stdin := connectFrame(1, "hello", "") + connectFrame(2, "terminal.run", wakeRunParamsRaw(t, "wake-w0", argv))
	code, _, _ := runFakehcCore(t, bin, log, core, stdin, "connect", "--json")
	if code != 0 {
		t.Fatalf("connect exited %d", code)
	}
	waitFor(t, "the child's output", func() bool {
		data, err := os.ReadFile(filepath.Join(core, "terminals", "wake-w0.out"))
		return err == nil && strings.Contains(string(data), "child-ran")
	})
	supPid := supervisorSidecarPid(t, core, "wake-w0")
	code, stdout, _ := runFakehcCore(t, bin, log, core, "", "kill", "wake-w0", "--json")
	if code != 0 || !strings.Contains(stdout, `"state":"finished"`) {
		t.Fatalf("kill exited %d stdout %q", code, stdout)
	}
	if processAlive(supPid) {
		t.Fatalf("kill answered while the supervisor (pid %d) was still alive: the record's markers answered in the process's place", supPid)
	}
}

// TestFakehcRmWaitsForSupervisor holds F2.2: rm alone on a live record
// removes it only once the supervisor finished — the child ends on its own
// and the exit evidence is down when rm answers. Without the wait, rm
// removes the record while the supervisor still runs and the note is not
// yet written.
func TestFakehcRmWaitsForSupervisor(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the fake core's child runs /bin/sh; Windows has no such shell here (SOH-848)")
	}
	bin := buildFakehc(t)
	log := filepath.Join(t.TempDir(), "fakehc.log")
	core := t.TempDir()
	argv := []string{"/bin/sh", "-c", "echo child-ran; sleep 3"}
	stdin := connectFrame(1, "hello", "") + connectFrame(2, "terminal.run", wakeRunParamsRaw(t, "wake-w0", argv))
	code, _, _ := runFakehcCore(t, bin, log, core, stdin, "connect", "--json")
	if code != 0 {
		t.Fatalf("connect exited %d", code)
	}
	waitFor(t, "the child's output", func() bool {
		data, err := os.ReadFile(filepath.Join(core, "terminals", "wake-w0.out"))
		return err == nil && strings.Contains(string(data), "child-ran")
	})
	// rm while the child still lives (it sleeps three seconds): it must
	// block until the supervisor finished, then remove the record — the
	// exit note and code stay as the evidence the record carried.
	code, _, _ = runFakehcCore(t, bin, log, core, "", "rm", "wake-w0", "--json")
	if code != 0 {
		t.Fatalf("rm exited %d, want 0", code)
	}
	if _, ok := coreRecordOf(core, "wake-w0"); ok {
		t.Fatal("the record survived rm")
	}
	if _, err := os.Stat(filepath.Join(core, "notes", "wake-w0.note")); err != nil {
		t.Fatalf("rm removed the record before the supervisor finished: no exit note (%v)", err)
	}
	if _, err := os.Stat(filepath.Join(core, "terminals", "wake-w0.exit")); err != nil {
		t.Fatalf("rm removed the record before the supervisor finished: no exit code (%v)", err)
	}
}

// TestFakehcRmWaitsForSupervisorProcess holds F2.2 at the process level: rm
// alone on a live record removes the record and the supervisor's identity
// only once the supervisor's process itself is gone — the child ends on its
// own and the exit evidence is down. Without the wait, rm removes the record
// and the sidecar while the supervisor still runs after its finished record,
// and the closer has no pid left to signal.
func TestFakehcRmWaitsForSupervisorProcess(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the fake core's child runs /bin/sh; Windows has no such shell here (SOH-848)")
	}
	bin := buildFakehc(t)
	log := filepath.Join(t.TempDir(), "fakehc.log")
	core := t.TempDir()
	argv := []string{"/bin/sh", "-c", "echo child-ran; sleep 3"}
	stdin := connectFrame(1, "hello", "") + connectFrame(2, "terminal.run", wakeRunParamsRaw(t, "wake-w0", argv))
	code, _, _ := runFakehcCore(t, bin, log, core, stdin, "connect", "--json")
	if code != 0 {
		t.Fatalf("connect exited %d", code)
	}
	waitFor(t, "the child's output", func() bool {
		data, err := os.ReadFile(filepath.Join(core, "terminals", "wake-w0.out"))
		return err == nil && strings.Contains(string(data), "child-ran")
	})
	// The supervisor's identity, read before rm removes it.
	supPid := supervisorSidecarPid(t, core, "wake-w0")
	// rm while the child still lives (it sleeps three seconds): it must
	// block until the supervisor's process is gone, then remove the record.
	code, _, _ = runFakehcCore(t, bin, log, core, "", "rm", "wake-w0", "--json")
	if code != 0 {
		t.Fatalf("rm exited %d, want 0", code)
	}
	if _, ok := coreRecordOf(core, "wake-w0"); ok {
		t.Fatal("the record survived rm")
	}
	if processAlive(supPid) {
		t.Fatalf("rm answered while the supervisor (pid %d) was still alive: the record left out from under a live supervisor", supPid)
	}
}

// TestCloseEndsLiveWakeChildren holds F2.3 at the trial level: a close over
// a live wake child ends the child and its supervisor — nothing outlives
// close, and the pids close signals are the ones the core named for the live
// record. The child carries a thirty-second bound of its own — far beyond
// the wait's fifteen — so a close that signalled nothing fails here instead
// of passing on the child's own timeout, and even a failed close leaves no
// process behind the test.
func TestCloseEndsLiveWakeChildren(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the fake core's child runs /bin/sh; Windows has no such shell here (SOH-848)")
	}
	bin := buildFakehc(t)
	log := filepath.Join(t.TempDir(), "fakehc.log")
	core := t.TempDir()
	argv := []string{"/bin/sh", "-c", "echo child-ran; sleep 30"}
	stdin := connectFrame(1, "hello", "") + connectFrame(2, "terminal.run", wakeRunParamsRaw(t, "wake-w0", argv))
	code, _, _ := runFakehcCore(t, bin, log, core, stdin, "connect", "--json")
	if code != 0 {
		t.Fatalf("connect exited %d", code)
	}
	waitFor(t, "the child's output", func() bool {
		data, err := os.ReadFile(filepath.Join(core, "terminals", "wake-w0.out"))
		return err == nil && strings.Contains(string(data), "child-ran")
	})
	rec, ok := coreRecordOf(core, "wake-w0")
	if !ok || rec.State != "live" || rec.Pid <= 0 {
		t.Fatalf("record = %+v ok=%v, want a live record with its child's pid", rec, ok)
	}
	supPid := supervisorSidecarPid(t, core, "wake-w0")
	h := &host{}
	h.trial = &trial{coreDir: core}
	h.closeTrial()
	waitFor(t, "the wake child to end at close", func() bool { return !processAlive(rec.Pid) })
	waitFor(t, "the supervisor to end at close", func() bool { return !processAlive(supPid) })
}

// TestWakeChoicesOfferAddForUnwatchedAndCrossCallerArm holds F3.1 and F3.2
// through the production path — the choices handler over the model state: an
// unwatched, unreported agent takes --add (the product arms it without
// stopping or carrying anything), an agent only the other caller watches
// takes a plain arm (the product leaves the other wake alone and takes the
// next free suffix for this caller's child when the wake name is taken by
// the other's live child — SOH-852), and the --add over the
// caller's own watched agent stays.
func TestWakeChoicesOfferAddForUnwatchedAndCrossCallerArm(t *testing.T) {
	h := &host{tmp: t.TempDir()}
	reply, err := h.handle(Request{ID: 1, Op: "open", Raw: map[string]json.RawMessage{"test": json.RawMessage(`"wake"`)}})
	if err != nil || !reply.OK {
		t.Fatalf("wake open: %v %+v", err, reply)
	}
	tr := h.trial
	tr.live = []string{names[0], names[1], names[2]}
	tr.wake.wakes = []wakeRec{
		{Name: "wake-" + names[0], Agents: []string{names[0]}, Owner: callerTerminal},
		{Name: "wake-" + names[1], Agents: []string{names[1]}, Owner: wakeOtherCaller},
	}
	reply, err = h.handle(Request{ID: 2, Op: "choices", Raw: map[string]json.RawMessage{}})
	if err != nil || !reply.OK {
		t.Fatalf("choices: %v %+v", err, reply)
	}
	choices, _ := reply.Result.(map[string]any)["choices"].([]any)
	keys := []string{}
	for _, item := range choices {
		m := item.(map[string]any)
		keys = append(keys, choiceKey(m["action"].(map[string]any)))
	}
	// F3.1: --add over the unwatched, unreported agent.
	if !slices.Contains(keys, "arm|"+names[2]+"|add") {
		t.Fatalf("no --add choice for the unwatched %s: %v", names[2], keys)
	}
	// F3.2: a plain arm of the agent only the other caller watches — and no
	// --add for it (the product's coverage is the caller's own wakes only,
	// and the brief offers the arm here).
	if !slices.Contains(keys, "arm|"+names[1]) {
		t.Fatalf("no arm choice for the other-caller-watched %s: %v", names[1], keys)
	}
	if slices.Contains(keys, "arm|"+names[1]+"|add") {
		t.Fatalf("an --add choice for the other-caller-watched %s: %v", names[1], keys)
	}
	// The --add over the caller's own watched agent stays.
	if !slices.Contains(keys, "arm|"+names[0]+"|add") {
		t.Fatalf("no --add choice for the watched %s: %v", names[0], keys)
	}
	// The unspawned name only spawns.
	for _, key := range keys {
		if strings.Contains(key, names[3]) && !strings.HasPrefix(key, "spawn|") {
			t.Fatalf("the unspawned %s offered %q", names[3], key)
		}
	}
}

// choiceKey renders one choice action for the choice assertions above.
func choiceKey(action map[string]any) string {
	key, _ := action["op"].(string)
	key += "|" + strings.Join(actionNames(action["names"]), ",")
	if name, ok := action["name"].(string); ok {
		key += "|" + name
	}
	if any, _ := action["any"].(bool); any {
		key += "|any"
	}
	if add, _ := action["add"].(bool); add {
		key += "|add"
	}
	if other, _ := action["other"].(bool); other {
		key += "|other"
	}
	return key
}

// actionNames reads one action's names whether they arrived as the model
// built them ([]string) or through the wire codec ([]any).
func actionNames(v any) []string {
	switch values := v.(type) {
	case []string:
		return values
	case []any:
		return stringList(values)
	}
	return nil
}

// TestWakeArmExpectations holds the model's pre-arm expectations through the
// function wakeArm runs: a plain arm expects the caller's live wakes replaced
// and the agents carried in record order — the directory order, live stops
// first and the caller's fired records after (SOH-814) — and --add expects
// nothing at all: the product's --add stops nothing and carries nothing
// (F3.3), whatever the caller holds.
func TestWakeArmExpectations(t *testing.T) {
	dir := t.TempDir()
	coreDir := filepath.Join(dir, "core")
	if err := os.MkdirAll(filepath.Join(coreDir, "terminals"), 0o700); err != nil {
		t.Fatal(err)
	}
	writeCore := func(name, state string) {
		t.Helper()
		data, _ := json.Marshal(map[string]any{"name": name, "state": state, "pid": 4242})
		if err := os.WriteFile(filepath.Join(coreDir, "terminals", name+".json"), data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	writeCore("wake-a", "live")
	writeCore("wake-b", "live")
	tr := &trial{coreDir: coreDir}
	plain := wakeAction{Op: "arm", Names: []string{"w2"}}
	roster := []string{"w0", "w1", "w2"}
	// Arm order wake-b then wake-a; the directory order wake-a, wake-b: the
	// record order is the directory's, not the arm's.
	ownerWakes := []wakeRec{
		{Name: "wake-b", Agents: []string{"w1"}, Owner: callerTerminal},
		{Name: "wake-a", Agents: []string{"w0"}, Owner: callerTerminal},
	}
	replaced, carried := tr.wakeArmExpectations(plain, ownerWakes, roster, map[string]bool{}, []string{"wake-a", "wake-b"})
	if !slices.Equal(replaced, []string{"wake-a", "wake-b"}) {
		t.Fatalf("replaced = %v, want the record order [wake-a wake-b]", replaced)
	}
	if !slices.Equal(carried, []string{"w0", "w1"}) {
		t.Fatalf("carried = %v, want the record order [w0 w1]", carried)
	}
	// F3.3: --add over the same state expects no replaced wake and no carry.
	add := wakeAction{Op: "arm", Names: []string{"w2"}, Add: true}
	replaced, carried = tr.wakeArmExpectations(add, ownerWakes, roster, map[string]bool{}, []string{"wake-a", "wake-b"})
	if len(replaced) != 0 || len(carried) != 0 {
		t.Fatalf("--add expected replaced %v carried %v, want both empty", replaced, carried)
	}
	// The directory order beats the name order too: both wakes live, the
	// directory wake-b first, the arm order wake-a first.
	replaced, carried = tr.wakeArmExpectations(plain, ownerWakes, roster, map[string]bool{}, []string{"wake-b", "wake-a"})
	if !slices.Equal(replaced, []string{"wake-b", "wake-a"}) {
		t.Fatalf("replaced = %v, want the directory order [wake-b wake-a]", replaced)
	}
	if !slices.Equal(carried, []string{"w1", "w0"}) {
		t.Fatalf("carried = %v, want the directory order [w1 w0]", carried)
	}
	// A wake the directory does not name keeps the arm order at the end of
	// its group.
	replaced, carried = tr.wakeArmExpectations(plain, ownerWakes, roster, map[string]bool{}, []string{"wake-a"})
	if !slices.Equal(replaced, []string{"wake-a", "wake-b"}) {
		t.Fatalf("replaced = %v, want the named wake first [wake-a wake-b]", replaced)
	}
	// Live stops first, the caller's fired record after, whatever the arm
	// order: wake-b finished (fired), wake-a live, the arm order wake-b
	// first — the carry still names the live group's agent first.
	writeCore("wake-b", "finished")
	firedFirst := []wakeRec{
		{Name: "wake-b", Agents: []string{"w1"}, Owner: callerTerminal},
		{Name: "wake-a", Agents: []string{"w0"}, Owner: callerTerminal},
	}
	replaced, carried = tr.wakeArmExpectations(plain, firedFirst, roster, map[string]bool{}, []string{"wake-b", "wake-a"})
	if !slices.Equal(replaced, []string{"wake-a"}) {
		t.Fatalf("replaced = %v, want only the live wake-a (the fired record is dropped, not replaced)", replaced)
	}
	if !slices.Equal(carried, []string{"w0", "w1"}) {
		t.Fatalf("carried = %v, want the live group first [w0 w1], not the arm order", carried)
	}
	// The requested and already-complete agents never carry, in any order.
	replaced, carried = tr.wakeArmExpectations(plain, firedFirst, []string{"w0", "w1"}, map[string]bool{"w1": true}, []string{"wake-b", "wake-a"})
	if !slices.Equal(carried, []string{"w0"}) {
		t.Fatalf("carried = %v, want only the unrequested, unreported [w0]", carried)
	}
}

// TestWakesDirOrder holds the directory-order reader the expectation uses:
// it names the wake records in the order os.File.ReadDir reports — the
// order stopPreviousWakes reads, never a name sort — skipping
// subdirectories, and returns nil with no session yet.
func TestWakesDirOrder(t *testing.T) {
	dir := t.TempDir()
	tr := &trial{stateDir: dir}
	if got := tr.wakesDirOrder(); got != nil {
		t.Fatalf("wakesDirOrder with no session = %v, want nil", got)
	}
	sess := filepath.Join(dir, "s1")
	if err := os.MkdirAll(filepath.Join(sess, "wakes"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sess, "agents.tsv"), []byte("w0\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, n := range []string{"wake-b", "wake-a", "wake-c"} {
		if err := os.WriteFile(filepath.Join(sess, "wakes", n), []byte(n+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.MkdirAll(filepath.Join(sess, "wakes", "wake-dir"), 0o700); err != nil {
		t.Fatal(err)
	}
	// The same order a direct read of the directory reports.
	f, err := os.Open(filepath.Join(sess, "wakes"))
	if err != nil {
		t.Fatal(err)
	}
	entries, err := f.ReadDir(-1)
	_ = f.Close()
	if err != nil {
		t.Fatal(err)
	}
	want := []string{}
	for _, e := range entries {
		if !e.IsDir() {
			want = append(want, e.Name())
		}
	}
	got := tr.wakesDirOrder()
	if !slices.Equal(got, want) {
		t.Fatalf("wakesDirOrder = %v, want the directory order %v", got, want)
	}
	if slices.Contains(got, "wake-dir") {
		t.Fatalf("wakesDirOrder holds a subdirectory: %v", got)
	}
}

// TestWakeInvariantCarriedOrder holds F4: the product records carried agents
// in record order, so a carry answering the same agents reversed fails
// carried-accurate, while the record order itself holds.
func TestWakeInvariantCarriedOrder(t *testing.T) {
	// The two carried agents reversed: refused.
	b := newWakeFacts(t)
	b.facts.Events = []armEvent{{Kind: "armed", Requested: []string{"w2"}, Carried: []string{"w1", "w0"}, ExpectCarried: []string{"w0", "w1"}}}
	assertWakeFails(t, b, "carried-accurate")
	// The record order itself: held.
	b = newWakeFacts(t)
	b.facts.Events = []armEvent{{Kind: "armed", Requested: []string{"w2"}, Carried: []string{"w0", "w1"}, ExpectCarried: []string{"w0", "w1"}}}
	assertWakePasses(t, b)
}

// TestWakeRecordDroppedAddKeepsCallerWakes holds the reconciliation the
// --add arm must not run: an --add — covered, armed or already-armed — stops
// nothing, so the caller's other live wakes stay in the model (the tear run
// that first offered --add over an unwatched agent caught the model dropping
// its earlier wake); a plain arm that ran the reconciliation drops them, a
// fired or replaced record drops for any caller, and another caller's live
// wake never drops here.
func TestWakeRecordDroppedAddKeepsCallerWakes(t *testing.T) {
	dir := t.TempDir()
	coreDir := filepath.Join(dir, "core")
	if err := os.MkdirAll(filepath.Join(coreDir, "terminals"), 0o700); err != nil {
		t.Fatal(err)
	}
	writeCore := func(name, state string) {
		t.Helper()
		data, _ := json.Marshal(map[string]any{"name": name, "state": state, "pid": 4242})
		if err := os.WriteFile(filepath.Join(coreDir, "terminals", name+".json"), data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	writeCore("wake-mine", "live")
	writeCore("wake-other", "live")
	writeCore("wake-fired", "finished")
	tr := &trial{coreDir: coreDir}
	mine := wakeRec{Name: "wake-mine", Agents: []string{"w0"}, Owner: callerTerminal}
	other := wakeRec{Name: "wake-other", Agents: []string{"w1"}, Owner: wakeOtherCaller}
	fired := wakeRec{Name: "wake-fired", Agents: []string{"w2"}, Owner: callerTerminal}
	add := wakeAction{Op: "arm", Names: []string{"w3"}, Add: true}
	plain := wakeAction{Op: "arm", Names: []string{"w3"}}
	// An --add that armed keeps the caller's other live wakes.
	if tr.wakeRecordDropped(mine, add, "armed", nil, callerTerminal) {
		t.Fatal("the --add arm dropped the caller's live wake; it stops nothing")
	}
	// An --add that answered covered or already-armed keeps them too.
	if tr.wakeRecordDropped(mine, add, "covered", nil, callerTerminal) {
		t.Fatal("a covered --add dropped the caller's live wake")
	}
	if tr.wakeRecordDropped(mine, add, "already-armed", nil, callerTerminal) {
		t.Fatal("an already-armed --add dropped the caller's live wake")
	}
	// The plain arm that ran the reconciliation drops them.
	if !tr.wakeRecordDropped(mine, plain, "armed", nil, callerTerminal) {
		t.Fatal("the plain arm kept the caller's live wake it stopped")
	}
	if !tr.wakeRecordDropped(mine, plain, "already-armed", []string{"wake-mine"}, callerTerminal) {
		t.Fatal("the replaced wake stayed in the model")
	}
	// A fired record drops for any caller; another caller's live wake never.
	if !tr.wakeRecordDropped(fired, add, "armed", nil, callerTerminal) {
		t.Fatal("the fired record of the caller stayed in the model")
	}
	if tr.wakeRecordDropped(other, plain, "armed", nil, callerTerminal) {
		t.Fatal("the reconciliation dropped another caller's live wake")
	}
	if tr.wakeRecordDropped(other, add, "armed", nil, wakeOtherCaller) {
		t.Fatal("the --add dropped another caller's live wake")
	}
	// A record the fake core no longer holds drops.
	gone := wakeRec{Name: "wake-gone", Agents: []string{"w4"}, Owner: callerTerminal}
	if !tr.wakeRecordDropped(gone, add, "armed", nil, callerTerminal) {
		t.Fatal("the wake with no record stayed in the model")
	}
}

// runFakehcCoreDelayed is runFakehcCore with the supervisor held alive for
// delayMs after its finished record and note (FAKEHC_EXIT_DELAY_MS).
func runFakehcCoreDelayed(t *testing.T, bin, logPath, coreDir, stdin string, delayMs int, argv ...string) int {
	t.Helper()
	cmd := fakehcCmd(t, bin, logPath, coreDir, argv...)
	cmd.Env = append(cmd.Env, "FAKEHC_EXIT_DELAY_MS="+strconv.Itoa(delayMs))
	if stdin != "" {
		cmd.Stdin = strings.NewReader(stdin)
	}
	_ = cmd.Run()
	if cmd.ProcessState == nil {
		t.Fatalf("fakehc %v did not run", argv)
	}
	return cmd.ProcessState.ExitCode()
}

// startFinishedLingering starts a wake child that exits at once under a
// supervisor held alive 1.5 s after its finished record, and returns once
// the record reads finished, with the supervisor's pid.
func startFinishedLingering(t *testing.T, bin, log, core string) int {
	t.Helper()
	argv := []string{"/bin/sh", "-c", "echo child-ran"}
	stdin := connectFrame(1, "hello", "") + connectFrame(2, "terminal.run", wakeRunParamsRaw(t, "wake-w0", argv))
	if code := runFakehcCoreDelayed(t, bin, log, core, stdin, 1500, "connect", "--json"); code != 0 {
		t.Fatalf("connect exited %d", code)
	}
	waitFor(t, "the finished record", func() bool {
		rec, ok := coreRecordOf(core, "wake-w0")
		return ok && rec.State == "finished"
	})
	supPid := supervisorSidecarPid(t, core, "wake-w0")
	if !processAlive(supPid) {
		t.Fatalf("the supervisor (pid %d) already exited: the lingering window was not reproduced", supPid)
	}
	return supPid
}

// TestFakehcFinishedRecordWaitsForSupervisorExit holds round 3's F1 for the
// fake core: a finished record does not mean a gone supervisor, so kill and
// rm over a finished record answer only once its process has exited.
func TestFakehcFinishedRecordWaitsForSupervisorExit(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the fake core's child runs /bin/sh; Windows has no such shell here (SOH-848)")
	}
	bin := buildFakehc(t)
	for _, op := range []string{"kill", "rm"} {
		t.Run(op, func(t *testing.T) {
			log := filepath.Join(t.TempDir(), "fakehc.log")
			core := t.TempDir()
			supPid := startFinishedLingering(t, bin, log, core)
			code, _, _ := runFakehcCore(t, bin, log, core, "", op, "wake-w0", "--json")
			if code != 0 {
				t.Fatalf("%s exited %d, want 0", op, code)
			}
			if processAlive(supPid) {
				t.Fatalf("%s answered over a finished record while its supervisor (pid %d) was still alive", op, supPid)
			}
		})
	}
}

// TestCloseWaitsForWakeSupervisors holds round 3's F1 for closeTrial: close
// returns only with every wake child and supervisor of the trial gone, for a
// live record and for a finished record whose supervisor is still exiting.
func TestCloseWaitsForWakeSupervisors(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the fake core's child runs /bin/sh; Windows has no such shell here (SOH-848)")
	}
	bin := buildFakehc(t)
	t.Run("live", func(t *testing.T) {
		log := filepath.Join(t.TempDir(), "fakehc.log")
		core := t.TempDir()
		argv := []string{"/bin/sh", "-c", "echo child-ran; sleep 30"}
		stdin := connectFrame(1, "hello", "") + connectFrame(2, "terminal.run", wakeRunParamsRaw(t, "wake-w0", argv))
		if code := runFakehcCoreDelayed(t, bin, log, core, stdin, 1500, "connect", "--json"); code != 0 {
			t.Fatalf("connect exited %d", code)
		}
		waitFor(t, "the child's pid", func() bool {
			rec, ok := coreRecordOf(core, "wake-w0")
			return ok && rec.State == "live" && rec.Pid > 0
		})
		rec, _ := coreRecordOf(core, "wake-w0")
		supPid := supervisorSidecarPid(t, core, "wake-w0")
		h := &host{hcBin: bin}
		h.trial = &trial{coreDir: core}
		h.closeTrial()
		if processAlive(rec.Pid) || processAlive(supPid) {
			t.Fatalf("close returned with child alive=%v supervisor alive=%v", processAlive(rec.Pid), processAlive(supPid))
		}
	})
	t.Run("finished", func(t *testing.T) {
		log := filepath.Join(t.TempDir(), "fakehc.log")
		core := t.TempDir()
		supPid := startFinishedLingering(t, bin, log, core)
		h := &host{hcBin: bin}
		h.trial = &trial{coreDir: core}
		h.closeTrial()
		if processAlive(supPid) {
			t.Fatalf("close returned while the finished record's supervisor (pid %d) was alive", supPid)
		}
	})
}

// fakeSohoSpec is what the stand-in for the soho binary does: it prints Out
// and exits Code. With SpawnFirst a spawn succeeds instead and writes the
// session's roster row, and a release that exits 0 drops the row.
type fakeSohoSpec struct {
	Code       int
	Out        string
	SpawnFirst bool
}

// fakeSohoSource is the stand-in's program. A built program runs on every
// system the host runs on; a shell script does not run on Windows. It reads
// its spec from the file beside it, because the trial's environment carries
// no variable of the test.
const fakeSohoSource = `package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

func check(err error) {
	if err != nil {
		fmt.Fprintln(os.Stderr, "fake soho:", err)
		os.Exit(99)
	}
}

func main() {
	self, err := os.Executable()
	check(err)
	data, err := os.ReadFile(self + ".json")
	check(err)
	var spec struct {
		Code       int
		Out        string
		SpawnFirst bool
	}
	check(json.Unmarshal(data, &spec))
	args := os.Args[1:]
	if spec.SpawnFirst {
		dir := filepath.Join(os.Getenv("SOHO_STATE_DIR"), "fake-session")
		roster := filepath.Join(dir, "agents.tsv")
		rows, _ := os.ReadFile(roster)
		switch {
		case args[0] == "spawn":
			check(os.MkdirAll(dir, 0o755))
			check(os.WriteFile(roster, append(rows, args[5]+"\n"...), 0o600))
			return
		case args[0] == "release" && spec.Code == 0 && len(rows) > 0:
			kept := ""
			for _, row := range strings.SplitAfter(string(rows), "\n") {
				if strings.TrimSuffix(row, "\n") != args[1] {
					kept += row
				}
			}
			check(os.WriteFile(roster, []byte(kept), 0o600))
		}
	}
	fmt.Print(spec.Out)
	os.Exit(spec.Code)
}
`

// fakeSohoProgram keeps the built stand-in for the whole test process.
var fakeSohoProgram []byte

// writeFakeSoho puts the stand-in with its spec into dir and returns its path.
func writeFakeSoho(t *testing.T, dir string, spec fakeSohoSpec) string {
	t.Helper()
	if fakeSohoProgram == nil {
		src := t.TempDir()
		if err := os.WriteFile(filepath.Join(src, "main.go"), []byte(fakeSohoSource), 0o600); err != nil {
			t.Fatal(err)
		}
		built := filepath.Join(src, programName("fake-soho", runtime.GOOS))
		cmd := exec.Command("go", "build", "-o", built, "main.go")
		cmd.Dir = src
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("go build the soho stand-in: %v\n%s", err, out)
		}
		data, err := os.ReadFile(built)
		if err != nil {
			t.Fatal(err)
		}
		fakeSohoProgram = data
	}
	bin := filepath.Join(dir, programName("fake-soho", runtime.GOOS))
	if err := os.WriteFile(bin, fakeSohoProgram, 0o700); err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(spec)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(bin+".json", data, 0o600); err != nil {
		t.Fatal(err)
	}
	return bin
}

// fakeSohoHost is a host whose soho binary is a stand-in exiting code: the
// acts run through the real handler path (open → act → sohoStreams) with a
// failing dependency, so a test proves the site's wiring, never a copied
// decision.
func fakeSohoHost(t *testing.T, code int) *host {
	t.Helper()
	return fakeSohoHostOut(t, code, "fake-soho-refusing\n")
}

// fakeSohoHostOut is fakeSohoHost with the stand-in's stdout: the lane-full
// refusal's {"status":"busy",…} line is the product's expected spawn answer
// (internal/spawn/spawn.go busyLane), so a test can feed it.
func fakeSohoHostOut(t *testing.T, code int, out string) *host {
	t.Helper()
	h := &host{tmp: t.TempDir()}
	h.sohoBin = writeFakeSoho(t, h.tmp, fakeSohoSpec{Code: code, Out: out})
	previous := theHost
	theHost = h
	t.Cleanup(func() { theHost = previous })
	return h
}

// TestRosterSpawnFailureIsPlainAssertion holds F1.4: a roster spawn (the
// handler path the roster and settle trials share) that exits nonzero is a
// plain named assertion, never an OK reply — a failed spawn leaves no roster
// row and the roster invariants do not require it, so accepting the code
// would pass the trial vacuously. Exit 0 stays OK and rosters the name. The
// suppression mutant (accept any code again) turns the failing case's reply
// OK and this test fails.
func TestRosterSpawnFailureIsPlainAssertion(t *testing.T) {
	busy := "{\"status\":\"busy\",\"lane\":\"build\",\"name\":\"soh823-w0\"}\n"
	for _, tc := range []struct {
		code    int
		out     string
		want    string
		refused bool
	}{{4, "fake-soho-refusing\n", "act-spawn-failed", false}, {25, "fake-soho-refusing\n", "act-spawn-failed", false}, {10, busy, "", true}, {0, "fake-soho-refusing\n", "", false}} {
		h := fakeSohoHostOut(t, tc.code, tc.out)
		if _, err := h.handle(Request{ID: 1, Op: "open", Raw: map[string]json.RawMessage{
			"test": json.RawMessage(`"roster"`),
		}}); err != nil {
			t.Fatal(err)
		}
		action, _ := json.Marshal(map[string]any{"op": "spawn", "name": "soh823-w0"})
		reply, _ := h.handle(Request{ID: 2, Op: "act", Raw: map[string]json.RawMessage{
			"node":   json.RawMessage(`"soho"`),
			"action": action,
		}})
		switch {
		case tc.want != "":
			if reply.OK || reply.Error == nil || reply.Error.Failure == nil || reply.Error.Failure.Name != tc.want {
				t.Fatalf("spawn exit %d = %+v, want the %q assertion", tc.code, reply, tc.want)
			}
		case tc.refused:
			// The product's lane-full refusal: an expected OK reply, and
			// nothing rostered by it.
			if !reply.OK || slices.Contains(h.trial.live, "soh823-w0") {
				t.Fatalf("lane-full spawn = %+v live=%v, want OK and nothing rostered", reply, h.trial.live)
			}
		default:
			if !reply.OK || !slices.Contains(h.trial.live, "soh823-w0") {
				t.Fatalf("exit 0 spawn = %+v live=%v, want OK and the name rostered", reply, h.trial.live)
			}
		}
		h.closeTrial()
	}
}

// TestFakehcLaunchEnvDropsInheritedKnobs is E2 (review F1, round 2): with
// the fake core's knobs in the runner's environment, neither direct launch
// helper passes them to the child — the worker spawn is not refused and
// nothing registers under the inherited core dir — while a knob the test
// sets on purpose through fakehcExtraEnv still reaches the child (the
// boundary). One subtest per helper: the mutant that drops the scrub at
// either helper fails its subtest (fakehcCmd leaks the refusal knob;
// runFakehc leaks the registration knob into the inherited dir).
func TestFakehcLaunchEnvDropsInheritedKnobs(t *testing.T) {
	inherited := t.TempDir()
	t.Setenv("FAKEHC_FAIL_REOPEN_SPAWN", "1")
	t.Setenv("FAKEHC_REGISTER_SPAWNS", "1")
	t.Setenv("FAKEHC_EXIT_DELAY_MS", "9")
	t.Setenv("FAKECORE_DIR", inherited)
	t.Setenv("FAKEHC_LOG", filepath.Join(t.TempDir(), "inherited.log"))
	bin := buildFakehc(t)
	params, err := json.Marshal(map[string]any{
		"argv": []string{"/bin/sh", "-c", "echo worker"}, "caller": "t-caller", "cwd": t.TempDir(),
		"env": map[string]string{"SOHO_TRANSPORT": "hc"}, "labels": map[string]string{"soho.session": "tear-fake-session"},
		"name": "soh823-r9", "no_notify": true, "outlive_parent": true, "wait": false,
	})
	if err != nil {
		t.Fatal(err)
	}
	stdin := connectFrame(1, "hello", "") + connectFrame(2, "terminal.run", string(params))
	registered := func(dir string) bool {
		_, ok := coreRecordOf(dir, "soh823-r9")
		return ok
	}
	t.Run("fakehcCmd", func(t *testing.T) {
		core := t.TempDir()
		_, stdout, _ := runFakehcCore(t, bin, filepath.Join(t.TempDir(), "fakehc.log"), core, stdin, "connect", "--json")
		if strings.Contains(stdout, "fakehc-spawn-failed") || !strings.Contains(stdout, `"address":"soh823-r9"`) {
			t.Fatalf("spawn answer = %q, want the address and no refusal (the inherited fail knob must not reach the child)", stdout)
		}
		if registered(core) || registered(inherited) {
			t.Fatal("the inherited registration knob reached the child")
		}
	})
	t.Run("runFakehc", func(t *testing.T) {
		_, stdout, _ := runFakehc(t, bin, filepath.Join(t.TempDir(), "fakehc.log"), stdin, "connect", "--json")
		if strings.Contains(stdout, "fakehc-spawn-failed") || !strings.Contains(stdout, `"address":"soh823-r9"`) {
			t.Fatalf("spawn answer = %q, want the address and no refusal", stdout)
		}
		if registered(inherited) {
			t.Fatal("the inherited core dir took a record: the knob reached the child")
		}
	})
	t.Run("deliberate_knob_still_reaches_the_child", func(t *testing.T) {
		fakehcExtraEnv = []string{"FAKEHC_REGISTER_SPAWNS=1"}
		t.Cleanup(func() { fakehcExtraEnv = nil })
		core := t.TempDir()
		_, stdout, _ := runFakehcCore(t, bin, filepath.Join(t.TempDir(), "fakehc.log"), core, stdin, "connect", "--json")
		if !strings.Contains(stdout, `"address":"soh823-r9"`) || !registered(core) {
			t.Fatalf("the deliberate knob did not take effect: stdout %q record %v", stdout, registered(core))
		}
	})
}

// ---------------------------------------------------------------------------------------------
// SOH-872 and SOH-876: the gone end's attribution and the free-suffix name.

// TestWakeInvariantGoneEndAttribution is SOH-872's invariant-level
// reproduction: a wake child ended on a watched agent's gone observation —
// the closing release of a released worker — holds a finished record with no
// report behind it. The child's own captured output carries the gone status
// it observed; the check attributes the end to it and holds. Without the
// gone line the finished child has no known end and the failure stands (the
// pre-fix reading, which failed the system trial whenever a bounded end wait
// gave up and the end landed between the observe and the check).
func TestWakeInvariantGoneEndAttribution(t *testing.T) {
	// The gone end: the child's output records the observation.
	b := newWakeFacts(t)
	b.wake("wake-w0", "w0")
	b.child(t, "wake-w0", "finished", callerTerminal, []string{"w0"}, true)
	if err := os.WriteFile(filepath.Join(b.dir, "terminals", "wake-w0.out"), []byte("{\"agent\":\"w0\",\"status\":\"gone\",\"report\":\"\"}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	assertWakePasses(t, b)
	// No gone line and no report: the end has no known reason — refused.
	b = newWakeFacts(t)
	b.wake("wake-w0", "w0")
	b.child(t, "wake-w0", "finished", callerTerminal, []string{"w0"}, true)
	if err := os.WriteFile(filepath.Join(b.dir, "terminals", "wake-w0.out"), []byte("{\"agent\":\"w0\",\"status\":\"working\"}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	assertWakeFails(t, b, "child-ends-when-settled")
	// No captured output at all: proves nothing — refused.
	b = newWakeFacts(t)
	b.wake("wake-w0", "w0")
	b.child(t, "wake-w0", "finished", callerTerminal, []string{"w0"}, true)
	assertWakeFails(t, b, "child-ends-when-settled")
}

// TestWakeInvariantArmedNameAccurate holds the SOH-852 name obligation of
// checkWake: an armed child landed on the name the model expected from the
// core's live records before the run — the first free name of the suffix
// walk. Landing on a taken name fails; the expected free suffix passes; an
// event carrying no expectation (no armed name computed) leaves the name
// unheld.
func TestWakeInvariantArmedNameAccurate(t *testing.T) {
	// The child landed on the base name although another caller holds it:
	// refused.
	b := newWakeFacts(t)
	b.wake("wake-w0-2", "w0")
	b.child(t, "wake-w0-2", "live", callerTerminal, []string{"w0"}, false)
	b.facts.Events = []armEvent{{
		Owner: callerTerminal, Requested: []string{"w0"}, Kind: "armed",
		Name: "wake-w0", Agents: []string{"w0"}, ExpectName: "wake-w0-2",
		ReportedAtArm: map[string]bool{},
	}}
	assertWakeFails(t, b, "armed-name-accurate")
	// The child landed on the expected free suffix: held.
	b = newWakeFacts(t)
	b.wake("wake-w0-2", "w0")
	b.child(t, "wake-w0-2", "live", callerTerminal, []string{"w0"}, false)
	b.facts.Events = []armEvent{{
		Owner: callerTerminal, Requested: []string{"w0"}, Kind: "armed",
		Name: "wake-w0-2", Agents: []string{"w0"}, ExpectName: "wake-w0-2",
		ReportedAtArm: map[string]bool{},
	}}
	assertWakePasses(t, b)
	// No expectation computed: the name stays unheld.
	b = newWakeFacts(t)
	b.wake("wake-w0", "w0")
	b.child(t, "wake-w0", "live", callerTerminal, []string{"w0"}, false)
	b.facts.Events = []armEvent{{
		Owner: callerTerminal, Requested: []string{"w0"}, Kind: "armed",
		Name: "wake-w0", Agents: []string{"w0"},
		ReportedAtArm: map[string]bool{},
	}}
	assertWakePasses(t, b)
}

// writeCoreRecParented writes one fake core record carrying its parent and
// address — the shape the transport's listing maps (a record without an
// address is refused: "hc ls returned a terminal without an address").
func writeCoreRecParented(t *testing.T, coreDir, name, state, parent string) {
	t.Helper()
	data, _ := json.Marshal(map[string]any{"address": name, "name": name, "state": state, "parent": parent, "pid": 4242})
	// Replace the record atomically, as the fake core does: a reader polling
	// the record (waitWakeNameFree) must never see a truncated file between
	// the truncate and the write — it reads as no record, which is not live,
	// and ends the wait before the new state lands.
	final := filepath.Join(coreDir, "terminals", name+".json")
	tmp := final + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		t.Error(err)
		return
	}
	if err := platform.RenameReplacing(tmp, final); err != nil {
		t.Error(err)
	}
}

// TestWakeNameExpectationSuffixWalk holds the SOH-876 expectation through the
// real expectation function: the arm lands on the first name of the suffix
// walk no other caller's live child holds — the derived name when free,
// `wake-<agent>-2` when the other caller holds the base, the next suffix when
// the suffix is held too. The caller's own live child is stopped by its plain
// arm before the run and never blocks; a finished record never holds a name;
// the multi-agent set's hashed base takes the suffixes the same way.
func TestWakeNameExpectationSuffixWalk(t *testing.T) {
	tr, _ := systemTrial(t)
	base := wakeBaseName([]string{names[0]})
	if base != "wake-"+names[0] {
		t.Fatalf("the single-agent base = %q, want wake-%s", base, names[0])
	}
	// Free: the derived name itself.
	if got := tr.wakeNameExpectation(callerTerminal, base); got != base {
		t.Fatalf("the free base expectation = %q, want %q", got, base)
	}
	// Another caller's live child holds the base: the next free suffix —
	// the SOH-876 named expectation, armed on wake-<agent>-2.
	writeCoreRecParented(t, tr.coreDir, base, "live", wakeOtherCaller)
	if got := tr.wakeNameExpectation(callerTerminal, base); got != base+"-2" {
		t.Fatalf("the held-base expectation = %q, want %q", got, base+"-2")
	}
	// The suffix held too: the walk continues.
	writeCoreRecParented(t, tr.coreDir, base+"-2", "live", wakeOtherCaller)
	if got := tr.wakeNameExpectation(callerTerminal, base); got != base+"-3" {
		t.Fatalf("the held-suffix expectation = %q, want %q", got, base+"-3")
	}
	// The caller's own live child: stopped by its plain arm before the run —
	// not a blocker.
	writeCoreRecParented(t, tr.coreDir, base+"-3", "live", callerTerminal)
	if got := tr.wakeNameExpectation(callerTerminal, base); got != base+"-3" {
		t.Fatalf("the own-live expectation = %q, want %q", got, base+"-3")
	}
	// A finished record never holds a name (the product removes its own
	// finished child first).
	writeCoreRecParented(t, tr.coreDir, base+"-4", "finished", wakeOtherCaller)
	if got := tr.wakeNameExpectation(callerTerminal, base+"-4"); got != base+"-4" {
		t.Fatalf("the finished-record expectation = %q, want %q", got, base+"-4")
	}
	// The multi-agent set: the hashed base, suffixes riding the same walk.
	// The base is the literal the independent oracle computes (F3): the first
	// 8 hex digits of the SHA-256 of the sorted names joined by "," —
	// `printf '%s' 'soh823-w0,soh823-w1' | shasum -a 256 | cut -c1-8` →
	// 22d964bb — never derived from the function under test.
	const hashed = "wake-22d964bb"
	writeCoreRecParented(t, tr.coreDir, hashed, "live", wakeOtherCaller)
	if got := tr.wakeNameExpectation(callerTerminal, hashed); got != hashed+"-2" {
		t.Fatalf("the held hashed base expectation = %q, want %q", got, hashed+"-2")
	}
}

// TestWaitWakeNameFreeSettlesHolder holds the arm's quiescence of the derived
// name: with nothing held it answers at once; with another caller's live
// holder it returns when the record stops being live — the end landing — so
// the expectation and the product's suffix walk read the same settled state.
func TestWaitWakeNameFreeSettlesHolder(t *testing.T) {
	tr, _ := systemTrial(t)
	base := wakeBaseName([]string{names[0]})
	start := time.Now()
	tr.waitWakeNameFree(base, callerTerminal, time.Now().Add(wakeActWaitBudget))
	if time.Since(start) > time.Second {
		t.Fatalf("waitWakeNameFree waited %v with nothing held", time.Since(start))
	}
	writeCoreRecParented(t, tr.coreDir, base, "live", wakeOtherCaller)
	go func() {
		time.Sleep(300 * time.Millisecond)
		writeCoreRecParented(t, tr.coreDir, base, "finished", wakeOtherCaller)
	}()
	tr.waitWakeNameFree(base, callerTerminal, time.Now().Add(wakeActWaitBudget))
	if rec, ok := coreRecordOf(tr.coreDir, base); !ok || rec.State != "finished" {
		t.Fatalf("waitWakeNameFree returned with the holder still live: %+v ok=%v", rec, ok)
	}
}

// ---------------------------------------------------------------------------------------------
// SOH-872 round 2: the gone end's product termination rule, the act-wide
// wait budget and the independent hash oracle (review F1, F2, F3).

// writeWakeOut writes one wake child's captured output into the fixture core.
func writeWakeOut(t *testing.T, dir, name, content string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, "terminals", name+".out"), []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

// newWaitTrial assembles the bare trial the act-wait tests read: one fake
// core, the wake model and the system model over two session dirs.
func newWaitTrial(t *testing.T) *trial {
	t.Helper()
	core := t.TempDir()
	if err := os.MkdirAll(filepath.Join(core, "terminals"), 0o700); err != nil {
		t.Fatal(err)
	}
	tr := &trial{coreDir: core, wake: newWakeModel()}
	tr.system = newSystemModel(tr.wake, t.TempDir(), t.TempDir())
	return tr
}

// TestWakeGoneEndIgnoresUnwatchedAgentLine adapts review finding F1's first
// probe through checkWake: a finished child's output carries a gone line for
// an agent the wake does not watch — another caller's worker — and a line
// that is not the child's JSON. Neither is this child's end; the failure
// stands. The watched agent's own gone line still ends it (the control).
func TestWakeGoneEndIgnoresUnwatchedAgentLine(t *testing.T) {
	b := newWakeFacts(t)
	b.wake("wake-w0", "w0")
	b.child(t, "wake-w0", "finished", callerTerminal, []string{"w0"}, true)
	writeWakeOut(t, b.dir, "wake-w0", "{\"agent\":\"w1\",\"status\":\"gone\",\"report\":\"\"}\n")
	assertWakeFails(t, b, "child-ends-when-settled")
	// A gone line inside prose is not the child's parsed observation, and a
	// line that does not parse proves nothing either.
	b = newWakeFacts(t)
	b.wake("wake-w0", "w0")
	b.child(t, "wake-w0", "finished", callerTerminal, []string{"w0"}, true)
	writeWakeOut(t, b.dir, "wake-w0", "warning: {\"agent\":\"w0\",\"status\":\"gone\"}\nnonsense\n")
	assertWakeFails(t, b, "child-ends-when-settled")
	// Control: the watched agent's own gone line ends the child.
	writeWakeOut(t, b.dir, "wake-w0", "{\"agent\":\"w0\",\"status\":\"gone\",\"report\":\"\"}\n")
	assertWakePasses(t, b)
}

// TestWakeGoneEndRejectsPendingPeer adapts review finding F1's second probe
// through checkWake: a non-`--any` wake watching w0 and w1 holds a finished
// child whose output records w1 gone while w0 never reported — the product
// keeps that child live (the plain pass ends only when no worker is pending),
// so the end has no known reason and the failure stands. Both watched agents
// gone ends it; `--any` ends on the first (the controls).
func TestWakeGoneEndRejectsPendingPeer(t *testing.T) {
	b := newWakeFacts(t)
	b.wake("wake-w0", "w0", "w1")
	b.child(t, "wake-w0", "finished", callerTerminal, []string{"w0", "w1"}, true)
	writeWakeOut(t, b.dir, "wake-w0", "{\"agent\":\"w1\",\"status\":\"gone\",\"report\":\"\"}\n")
	assertWakeFails(t, b, "child-ends-when-settled")
	// Control: every watched agent settled — both gone — the end holds.
	writeWakeOut(t, b.dir, "wake-w0", "{\"agent\":\"w0\",\"status\":\"gone\",\"report\":\"\"}\n{\"agent\":\"w1\",\"status\":\"gone\",\"report\":\"\"}\n")
	assertWakePasses(t, b)
	// Control: `--any` ends on the first settled watched agent.
	b = newWakeFacts(t)
	b.wake("wake-w0", "w0", "w1")
	b.facts.Wakes[0].Any = true
	b.child(t, "wake-w0", "finished", callerTerminal, []string{"w0", "w1"}, true)
	writeWakeOut(t, b.dir, "wake-w0", "{\"agent\":\"w1\",\"status\":\"gone\",\"report\":\"\"}\n")
	assertWakePasses(t, b)
}

// TestWakeGoneEndRejectsStaleGenerationClose holds the generation binding of
// the gone attribution: the observations belong to the current child
// generation. A close guard of an earlier generation (at or before the wake's
// arm stamp — a re-arm lifts it) never justifies this generation's end, and a
// close of another owner never binds; a close after the stamp does (the
// control).
func TestWakeGoneEndRejectsStaleGenerationClose(t *testing.T) {
	b := newWakeFacts(t)
	b.wake("wake-w0", "w0")
	b.facts.Wakes[0].Gen = 5
	b.child(t, "wake-w0", "finished", callerTerminal, []string{"w0"}, true)
	writeWakeOut(t, b.dir, "wake-w0", "{\"agent\":\"w0\",\"status\":\"gone\",\"report\":\"\"}\n")
	b.facts.Guards = []systemGuardEvent{{Op: "release", Owner: callerTerminal, Name: "w0", Close: true, Exit: 0, At: 3}}
	assertWakeFails(t, b, "child-ends-when-settled")
	b.facts.Guards[0].At = 6
	assertWakePasses(t, b)
	b.facts.Guards[0].Owner = "t-other"
	assertWakeFails(t, b, "child-ends-when-settled")
}

// TestWakeBaseNameHashOracle holds the naming rule against literal expected
// names computed independently of wakeBaseName — review finding F3's oracle:
// the expected hash was derived from the function under test, so a wrong hash
// input stayed green. Each literal below was computed outside the code under
// test in the shell, with the command named in the comment.
func TestWakeBaseNameHashOracle(t *testing.T) {
	// Two-agent set: `wake-` plus the first 8 hex digits of the SHA-256 of
	// the sorted names joined by ",":
	//   printf '%s' 'soh823-w0,soh823-w1' | shasum -a 256 | cut -c1-8  → 22d964bb
	if got := wakeBaseName([]string{names[0], names[1]}); got != "wake-22d964bb" {
		t.Fatalf("the two-agent base = %q, want wake-22d964bb", got)
	}
	// The sort is the rule's, not the arm's: the same set reversed keeps the
	// same base.
	if got := wakeBaseName([]string{names[1], names[0]}); got != "wake-22d964bb" {
		t.Fatalf("the reversed two-agent base = %q, want wake-22d964bb", got)
	}
	// A single agent whose wake-<agent> exceeds the 32-character name rule
	// takes the hash path too — this 35-character agent gives a 40-character
	// name, past the bound:
	//   printf '%s' 'soh823-worker-with-a-very-long-name' | shasum -a 256 | cut -c1-8  → 253b5de3
	long := "soh823-worker-with-a-very-long-name"
	if len("wake-"+long) <= 32 {
		t.Fatalf("the fixture agent does not exceed the name rule: %d", len("wake-"+long))
	}
	if got := wakeBaseName([]string{long}); got != "wake-253b5de3" {
		t.Fatalf("the over-length single-agent base = %q, want wake-253b5de3", got)
	}
	// The name-length boundary: a 27-character agent gives wake-<agent> = 32
	// characters — the longest fitting name, taken as is.
	fits := "abcdefghijklmnopqrstuvwxyz0"
	if len(fits) != 27 {
		t.Fatalf("the boundary fixture agent = %d characters, want 27", len(fits))
	}
	if got := wakeBaseName([]string{fits}); got != "wake-"+fits {
		t.Fatalf("the longest-fitting base = %q, want %q", got, "wake-"+fits)
	}
	// One past the bound — 28 characters, a 33-character name — takes the
	// hash path:
	//   printf '%s' 'abcdefghijklmnopqrstuvwxyz01' | shasum -a 256 | cut -c1-8  → 2d0d6388
	if got := wakeBaseName([]string{fits + "1"}); got != "wake-2d0d6388" {
		t.Fatalf("the one-past-bound base = %q, want wake-2d0d6388", got)
	}
}

// TestWakeEndPendingSkipsNonAnyWakeWithPendingPeer adapts review finding F2's
// probe: the owner closed-released one watched agent of a non-`--any` wake
// while another watched agent still works — the product keeps that child
// live, so the end is not pending-to-end and the act does not wait for it
// (the pre-fix reading waited the full quiescence bound on an end that
// cannot land).
func TestWakeEndPendingSkipsNonAnyWakeWithPendingPeer(t *testing.T) {
	tr := newWaitTrial(t)
	tr.wake.wakes = []wakeRec{{Name: "wake-x", Agents: []string{"w0", "w1"}, Owner: callerTerminal, Gen: 1}}
	tr.system.wakeArmed[retiredKey(callerTerminal, "wake-x")] = 1
	tr.system.guards = []systemGuardEvent{{Op: "release", Owner: callerTerminal, Name: "w1", Close: true, Exit: 0, At: 2}}
	writeCoreRecParented(t, tr.coreDir, "wake-x", "live", callerTerminal)
	start := time.Now()
	tr.waitWakeEndsQuiescent(time.Now().Add(wakeActWaitBudget))
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("the quiescence waited %v for an end the product does not end (non-`--any` wake, w0 still working)", elapsed)
	}
	if rec, ok := coreRecordOf(tr.coreDir, "wake-x"); !ok || rec.State != "live" {
		t.Fatalf("the record = %+v ok=%v, want live — the child the product keeps", rec, ok)
	}
}

// TestWakeEndPendingWaitsJustifiedGoneEnds holds the same rule in its other
// direction: a justified gone end is waited for — `--any` on the first
// settled watched agent, and a non-`--any` wake once every watched agent is
// settled (the peer's pointer in place). The quiescence holds until the end
// lands (the controls against a wait that never happens).
func TestWakeEndPendingWaitsJustifiedGoneEnds(t *testing.T) {
	// `--any`: the close ends the child on the first settled watched agent.
	tr := newWaitTrial(t)
	tr.wake.wakes = []wakeRec{{Name: "wake-x", Agents: []string{"w0", "w1"}, Owner: callerTerminal, Any: true, Gen: 1}}
	tr.system.wakeArmed[retiredKey(callerTerminal, "wake-x")] = 1
	tr.system.guards = []systemGuardEvent{{Op: "release", Owner: callerTerminal, Name: "w1", Close: true, Exit: 0, At: 2}}
	writeCoreRecParented(t, tr.coreDir, "wake-x", "live", callerTerminal)
	go func() {
		time.Sleep(300 * time.Millisecond)
		writeCoreRecParented(t, tr.coreDir, "wake-x", "finished", callerTerminal)
	}()
	start := time.Now()
	tr.waitWakeEndsQuiescent(time.Now().Add(2 * time.Second))
	if time.Since(start) < 300*time.Millisecond {
		t.Fatalf("the quiescence answered at once, before the justified gone end landed: %v", time.Since(start))
	}
	if rec, ok := coreRecordOf(tr.coreDir, "wake-x"); !ok || rec.State != "finished" {
		t.Fatalf("the quiescence returned with the record %+v ok=%v, want finished", rec, ok)
	}
	// Non-`--any`, every watched agent settled: the peer reported.
	tr = newWaitTrial(t)
	tr.wake.wakes = []wakeRec{{Name: "wake-x", Agents: []string{"w0", "w1"}, Owner: callerTerminal, Gen: 1}}
	tr.system.wakeArmed[retiredKey(callerTerminal, "wake-x")] = 1
	tr.system.guards = []systemGuardEvent{{Op: "release", Owner: callerTerminal, Name: "w1", Close: true, Exit: 0, At: 2}}
	tr.system.pointered[callerTerminal] = map[string]bool{"w0": true}
	writeCoreRecParented(t, tr.coreDir, "wake-x", "live", callerTerminal)
	go func() {
		time.Sleep(300 * time.Millisecond)
		writeCoreRecParented(t, tr.coreDir, "wake-x", "finished", callerTerminal)
	}()
	start = time.Now()
	tr.waitWakeEndsQuiescent(time.Now().Add(2 * time.Second))
	if time.Since(start) < 300*time.Millisecond {
		t.Fatalf("the quiescence answered at once, before the justified gone end landed: %v", time.Since(start))
	}
	if rec, ok := coreRecordOf(tr.coreDir, "wake-x"); !ok || rec.State != "finished" {
		t.Fatalf("the quiescence returned with the record %+v ok=%v, want finished", rec, ok)
	}
}

// TestActWaitsStayUnderOneActBound adapts review finding F2's stack probe:
// two callers hold the same hashed wake's base and suffix, A's non-`--any`
// child has a justified gone end still landing (the peer reported, the other
// watched agent closed this generation) and the act's name holder is live —
// the quiescence spends its 3 s clamp on the pending end and the name-free
// settle the remaining budget under the one act-wide deadline, so the two
// waits together stay under Tear's 10 s act answer bound (the pre-fix pair
// of independent deadlines stacked 3 s + 8 s = 11 s).
func TestActWaitsStayUnderOneActBound(t *testing.T) {
	tr := newWaitTrial(t)
	agents := []string{"w0", "w1"}
	base := wakeBaseName(agents)
	aName := base + "-2"
	tr.wake.wakes = []wakeRec{
		{Name: aName, Agents: agents, Owner: callerTerminal, Gen: 1},
		{Name: base, Agents: agents, Owner: wakeOtherCaller},
	}
	tr.system.wakeArmed[retiredKey(callerTerminal, aName)] = 1
	tr.system.guards = []systemGuardEvent{{Op: "release", Owner: callerTerminal, Name: "w1", Close: true, Exit: 0, At: 2}}
	// The justified gone end still landing: the quiescence waits it out.
	tr.system.pointered[callerTerminal] = map[string]bool{"w0": true}
	writeCoreRecParented(t, tr.coreDir, aName, "live", callerTerminal)
	writeCoreRecParented(t, tr.coreDir, base, "live", wakeOtherCaller)
	start := time.Now()
	deadline := start.Add(wakeActWaitBudget)
	tr.waitWakeEndsQuiescent(deadline)
	quiescent := time.Since(start)
	tr.waitWakeNameFree(base, callerTerminal, deadline)
	elapsed := time.Since(start)
	t.Logf("the act's waits stacked to %v (quiescence %v)", elapsed, quiescent)
	if quiescent < 2500*time.Millisecond {
		t.Fatalf("the quiescence answered in %v, without waiting its justified pending end", quiescent)
	}
	if elapsed > 10*time.Second {
		t.Fatalf("one act's quiescence and name wait stacked to %v", elapsed)
	}
}

// TestWaitGoneEndsSkipsWakeTheProductKeepsAlive holds the close release's end
// wait on the same termination rule: a non-`--any` wake with a pending peer
// keeps its child live — it is skipped, never waited for, or the act burns
// its budget on an end that cannot land. The peer settled, the close ends
// the child and the wait holds for the end (the control).
func TestWaitGoneEndsSkipsWakeTheProductKeepsAlive(t *testing.T) {
	tr := newWaitTrial(t)
	tr.wake.wakes = []wakeRec{{Name: "wake-x", Agents: []string{"w0", "w1"}, Owner: callerTerminal}}
	writeCoreRecParented(t, tr.coreDir, "wake-x", "live", callerTerminal)
	start := time.Now()
	tr.waitGoneEnds("w1", time.Now().Add(2*time.Second))
	if elapsed := time.Since(start); elapsed > 500*time.Millisecond {
		t.Fatalf("waitGoneEnds waited %v for a child the product keeps live", elapsed)
	}
	// Control: the peer settled — the wait holds for the end.
	tr.system.pointered[callerTerminal] = map[string]bool{"w0": true}
	go func() {
		time.Sleep(300 * time.Millisecond)
		writeCoreRecParented(t, tr.coreDir, "wake-x", "finished", callerTerminal)
	}()
	tr.waitGoneEnds("w1", time.Now().Add(2*time.Second))
	if rec, ok := coreRecordOf(tr.coreDir, "wake-x"); !ok || rec.State != "finished" {
		t.Fatalf("waitGoneEnds returned with the record %+v ok=%v, want finished", rec, ok)
	}
}

// TestWaitWakeChildrenEndWaitsJustifiedGoneEnd holds the report act's end
// wait on the one justified-end predicate: a gone-justified end (the peer
// reported, the watched agent closed this generation) waits like a report
// end — the record holds finished when the wait returns.
func TestWaitWakeChildrenEndWaitsJustifiedGoneEnd(t *testing.T) {
	tr := newWaitTrial(t)
	tr.wake.wakes = []wakeRec{{Name: "wake-x", Agents: []string{"w0", "w1"}, Owner: callerTerminal, Gen: 1}}
	tr.system.wakeArmed[retiredKey(callerTerminal, "wake-x")] = 1
	tr.system.guards = []systemGuardEvent{{Op: "release", Owner: callerTerminal, Name: "w1", Close: true, Exit: 0, At: 2}}
	tr.system.pointered[callerTerminal] = map[string]bool{"w0": true}
	writeCoreRecParented(t, tr.coreDir, "wake-x", "live", callerTerminal)
	go func() {
		time.Sleep(300 * time.Millisecond)
		writeCoreRecParented(t, tr.coreDir, "wake-x", "finished", callerTerminal)
	}()
	tr.waitWakeChildrenEnd(time.Now().Add(2 * time.Second))
	if rec, ok := coreRecordOf(tr.coreDir, "wake-x"); !ok || rec.State != "finished" {
		t.Fatalf("waitWakeChildrenEnd returned with the record %+v ok=%v, want finished", rec, ok)
	}
}
