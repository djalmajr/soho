package wait

// SOH-852: terminal names are global on Core, so a wake another orchestrator
// armed under the same derived name (`wake-<agent>`, or `wake-` plus eight hex
// digits) must not block this caller's own wake: the child goes under the next
// free suffixed name, while `already-armed` and the `--add` skip stay the
// answer of this caller's own recorded live wakes.
//
// These tests drive CmdWait — the command entry point — with the fake hc and a
// fake terminal.run connection behind the real hc backend, never a real Core
// terminal. The connection answers each run from a queue, so the first name can
// be taken and the suffixed one free, exactly as Core's global name table
// would.

import (
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/testutil/fakecli"
)

// wakeNameSeqConn is a wakeRPCConn whose terminal.run answers come from a
// queue: the answer of run n is answers[n], and the last one repeats, so a
// caller that keeps trying meets the same taken answer forever. Each request's
// params stay readable through runs(), which is what the tests assert on.
func wakeNameSeqConn(answers ...string) *wakeRPCConn {
	conn := &wakeRPCConn{response: wakeRPCHello + "\n" + answers[0] + "\n"}
	rest := append([]string{}, answers[1:]...)
	next := 0
	conn.onRun = func() {
		if next >= len(rest) {
			return
		}
		conn.response = wakeRPCHello + "\n" + rest[next] + "\n"
		next++
	}
	return conn
}

// wakeRunNamed is the terminal.run reply that starts a child at address.
func wakeRunNamed(address string) string {
	return `{"jsonrpc":"2.0","id":2,"result":{"address":"` + address + `"}}`
}

// wakeLive is one live terminal of a Core listing.
func wakeLive(address, name, parent string) string {
	return `{"address":"` + address + `","name":"` + name + `","state":"live","parent":"` + parent + `"}`
}

// wakeHcArgvsThatNames reports whether any fake hc call mentions the address,
// which is how the tests prove another caller's terminal was never stopped,
// read or written.
func wakeHcArgvsThatNames(t *testing.T, f *wakeFixture, address string) []string {
	t.Helper()
	var found []string
	for _, argv := range f.hcArgvs(t) {
		for _, arg := range argv {
			if arg == address {
				found = append(found, strings.Join(argv, " "))
				break
			}
		}
	}
	return found
}

// Acceptance (a): the derived name held by another caller's live terminal
// moves this caller's wake to `wake-w0-2`; the other terminal is untouched and
// the arming line names the name the child landed on.
func TestWakeNameTakenByAnotherCallerArmsTheNextFreeSuffix(t *testing.T) {
	conn := wakeNameSeqConn(wakeRPCTaken, wakeRunNamed("t10"))
	// t7 is the other orchestrator's live wake of the same name.
	f := newWakeFixture(t, conn, []string{"w0"},
		fakecli.Rule{Argv: []string{"ls", "--json"}, Stdout: `{"terminals":[` + wakeLive("t7", "wake-w0", "t-other") + `]}`},
		notFoundRule("wake-w0"))
	code, msg, out, stderr := f.cmd(t, "w0", "--wake", "--timeout", "600000")
	if code != 0 || msg != "" {
		t.Fatalf("code=%d msg=%q stderr=%q, want exit 0", code, msg, stderr)
	}
	arm := wakeJSON(t, out)
	if arm["wake"] != "armed" {
		t.Fatalf("line %v, want the arming line", arm)
	}
	if arm["name"] != "wake-w0-2" {
		t.Fatalf("name=%v, want wake-w0-2 (the next free suffix of a name t7 holds)", arm)
	}
	if got := stringsOf(arm["agents"]); !reflect.DeepEqual(got, []string{"w0"}) {
		t.Fatalf("agents=%v, want [w0]", got)
	}
	runs := conn.runs(t)
	if len(runs) != 2 {
		t.Fatalf("runs=%d %v, want the taken name then the suffixed one", len(runs), runs)
	}
	if runs[0]["name"] != "wake-w0" || runs[1]["name"] != "wake-w0-2" {
		t.Fatalf("run names=%v %v, want wake-w0 then wake-w0-2", runs[0]["name"], runs[1]["name"])
	}
	if got := stringsOf(runs[1]["argv"]); !reflect.DeepEqual(got, []string{platform.LauncherPath(f.env), "wait", "w0", "--timeout", "600000", "--observe"}) {
		t.Fatalf("suffixed child argv=%q", got)
	}
	// The record of the armed wake is the new child's, and t7 keeps its own.
	if data, err := os.ReadFile(filepath.Join(f.sd, "wakes", "t10")); err != nil || string(data) != "w0\n" {
		t.Fatalf("record=%q err=%v, want the new child's record", data, err)
	}
	if argvs := wakeHcArgvsThatNames(t, f, "t7"); len(argvs) != 0 {
		t.Fatalf("the other caller's terminal was touched: %v", argvs)
	}
}

// The search has no fixed count of candidates: ten other live terminals hold
// the derived name and its first nine suffixes, and the free eleventh suffix
// arms the child instead of the search answering already-armed on -10
// (review F1, class suffix-search-bound). The held names are answered by
// another caller's live terminals only; none of them is stopped, read or
// written.
func TestWakeNameSearchTakesTheFreeEleventhSuffix(t *testing.T) {
	taken := []string{"wake-w0"}
	for i := 2; i <= 10; i++ {
		taken = append(taken, fmt.Sprintf("wake-w0-%d", i))
	}
	answers := make([]string, 0, len(taken)+1)
	for range taken {
		answers = append(answers, wakeRPCTaken)
	}
	answers = append(answers, wakeRunNamed("t10"))
	conn := wakeNameSeqConn(answers...)
	// One listing per held-name check: the first ls is the plain arm's
	// snapshot of no wakes, then every taken candidate meets another caller's
	// live terminal; the free eleventh meets the fixture's empty default.
	rules := []fakecli.Rule{{Argv: []string{"ls", "--json"}, Call: 1, Stdout: `{"terminals":[]}`}}
	for i, name := range taken {
		holder := fmt.Sprintf("t%d", 20+i)
		record := wakeLive(holder, name, "t-other")
		rules = append(rules,
			fakecli.Rule{Argv: []string{"ls", "--json"}, Call: i + 2, Stdout: `{"terminals":[` + record + `]}`},
			fakecli.Rule{Argv: []string{"get", name, "--json"}, Stdout: record})
	}
	rules = append(rules, notFoundRule("wake-w0-11"))
	f := newWakeFixture(t, conn, []string{"w0"}, rules...)
	code, msg, out, stderr := f.cmd(t, "w0", "--wake", "--timeout", "600000")
	if code != 0 || msg != "" {
		t.Fatalf("code=%d msg=%q stderr=%q, want exit 0", code, msg, stderr)
	}
	arm := wakeJSON(t, out)
	if arm["wake"] != "armed" || arm["name"] != "wake-w0-11" {
		t.Fatalf("line %v, want armed under the free wake-w0-11", arm)
	}
	runs := conn.runs(t)
	want := append(append([]string{}, taken...), "wake-w0-11")
	if len(runs) != len(want) {
		t.Fatalf("runs=%d %v, want the %d candidates base..-11", len(runs), runs, len(want))
	}
	for i, run := range runs {
		if run["name"] != want[i] {
			t.Fatalf("run %d name=%v, want %s", i, run["name"], want[i])
		}
	}
	if data, err := os.ReadFile(filepath.Join(f.sd, "wakes", "t10")); err != nil || string(data) != "w0\n" {
		t.Fatalf("record=%q err=%v, want the new child's record", data, err)
	}
	for i := range taken {
		if argvs := wakeHcArgvsThatNames(t, f, fmt.Sprintf("t%d", 20+i)); len(argvs) != 0 {
			t.Fatalf("the other caller's terminal was touched: %v", argvs)
		}
	}
}

// Review F2 (class finished-candidate-cleanup): the first arm lands on -2
// because another caller holds the base; that child finishes while the base
// stays held, and the plain re-arm visits the suffix candidate too — it
// removes the finished record of the caller's own child first (get, then the
// caller-parented Close the removal rule allows), so the wake arms again
// instead of the suffix staying stuck. The fake scripts Core's name table
// after that removal: the suffix run answers free once the arm has removed
// the finished record, which is what Core's table does when the record goes
// (the reviewer's probe kept the suffix taken until the removal and saw the
// already-armed line: soh852-rev-20261219T212630.rearm-probe.log). The
// assertions pin the mechanism: exactly the caller's own finished child is
// closed, nothing else. The other caller's terminal is never touched.
func TestWakeFinishedSuffixRecordIsRemovedOnRearm(t *testing.T) {
	conn := wakeNameSeqConn(wakeRPCTaken, wakeRunNamed("t10"), wakeRPCTaken, wakeRunNamed("t11"))
	other := wakeLive("t7", "wake-w0", "t-other")
	finished := `{"address":"t10","name":"wake-w0-2","state":"finished","parent":"t1"}`
	rules := []fakecli.Rule{
		{Argv: []string{"ls", "--json"}, Call: 1, Stdout: `{"terminals":[]}`},
		{Argv: []string{"ls", "--json"}, Call: 2, Stdout: `{"terminals":[` + other + `]}`},
		{Argv: []string{"ls", "--json"}, Call: 3, Stdout: `{"terminals":[` + other + `]}`},
		{Argv: []string{"ls", "--json"}, Call: 4, Stdout: `{"terminals":[` + other + `]}`},
		{Argv: []string{"get", "wake-w0", "--json"}, Stdout: other},
		{Argv: []string{"get", "t10", "--json"}, Stdout: finished},
		// The suffix candidate's removal step: nothing holds -2 in the first
		// arm (the child is not armed yet), the finished child in the re-arm.
		{Argv: []string{"get", "wake-w0-2", "--json"}, Call: 1, Code: 3, Stderr: wakeNotFound},
		{Argv: []string{"get", "wake-w0-2", "--json"}, Call: 2, Stdout: finished},
	}
	f := newWakeFixture(t, conn, []string{"w0"}, append(rules, hcCloseRules("t10")...)...)
	code, msg, out, stderr := f.cmd(t, "w0", "--wake", "--timeout", "600000")
	if code != 0 || msg != "" {
		t.Fatalf("first arm: code=%d msg=%q stderr=%q, want exit 0", code, msg, stderr)
	}
	if arm := wakeJSON(t, out); arm["wake"] != "armed" || arm["name"] != "wake-w0-2" || arm["terminal"] != "t10" {
		t.Fatalf("first line %v, want armed under wake-w0-2 at t10", arm)
	}
	code, msg, out, stderr = f.cmd(t, "w0", "--wake", "--timeout", "600000")
	if code != 0 || msg != "" {
		t.Fatalf("re-arm: code=%d msg=%q stderr=%q, want exit 0", code, msg, stderr)
	}
	arm := wakeJSON(t, out)
	if arm["wake"] != "armed" || arm["name"] != "wake-w0-2" || arm["terminal"] != "t11" {
		t.Fatalf("re-arm line %v, want armed again under wake-w0-2 at t11", arm)
	}
	if got := stringsOf(arm["replaced"]); len(got) != 0 {
		t.Fatalf("replaced=%v, want none: the finished child is removed, not replaced", got)
	}
	runs := conn.runs(t)
	if len(runs) != 4 || runs[2]["name"] != "wake-w0" || runs[3]["name"] != "wake-w0-2" {
		t.Fatalf("runs=%v, want base taken, -2 armed, base taken, -2 armed again", runs)
	}
	if _, err := os.Stat(filepath.Join(f.sd, "wakes", "t10")); !os.IsNotExist(err) {
		t.Fatalf("the finished child's record remains: %v", err)
	}
	if data, err := os.ReadFile(filepath.Join(f.sd, "wakes", "t11")); err != nil || string(data) != "w0\n" {
		t.Fatalf("record=%q err=%v, want the new child's record", data, err)
	}
	var closed []string
	for _, argv := range f.hcArgvs(t) {
		if argv[0] == "kill" || argv[0] == "rm" {
			closed = append(closed, strings.Join(argv, " "))
		}
	}
	wantClosed := []string{"kill t10 --json", "rm t10 --json"}
	if !reflect.DeepEqual(closed, wantClosed) {
		t.Fatalf("closed=%v, want only the caller's own finished child t10", closed)
	}
	if argvs := wakeHcArgvsThatNames(t, f, "t7"); len(argvs) != 0 {
		t.Fatalf("the other caller's terminal was touched: %v", argvs)
	}
}

// Review F3 (class ownership-parent-fallback): the wake records cannot be
// read (wakes/ is refused) and an unrecorded live child of the caller holds
// the derived name. Ownership comes from the records only, so the holder is
// not treated as the caller's own: the wake takes the next suffix instead of
// answering already-armed, and the unrecorded child is never touched.
func TestWakeStorageUnavailableDoesNotTreatALiveHolderAsOwn(t *testing.T) {
	conn := wakeNameSeqConn(wakeRPCTaken, wakeRunNamed("t10"))
	f := newWakeFixture(t, conn, []string{"w0"},
		fakecli.Rule{Argv: []string{"ls", "--json"}, Stdout: `{"terminals":[` + wakeLive("t8", "wake-w0", "t1") + `]}`},
		notFoundRule("wake-w0"), notFoundRule("wake-w0-2"))
	if err := os.Symlink(t.TempDir(), filepath.Join(f.sd, "wakes")); err != nil {
		t.Fatal(err)
	}
	code, msg, out, stderr := f.cmd(t, "w0", "--wake", "--timeout", "600000")
	if code != 0 || msg != "" {
		t.Fatalf("code=%d msg=%q, want exit 0", code, msg)
	}
	if !strings.Contains(stderr, "wake storage unavailable") {
		t.Fatalf("stderr=%q, want the storage-unavailable warning", stderr)
	}
	arm := wakeJSON(t, out)
	if arm["wake"] != "armed" || arm["name"] != "wake-w0-2" {
		t.Fatalf("line %v, want armed under wake-w0-2 (ownership comes from the records)", arm)
	}
	runs := conn.runs(t)
	if len(runs) != 2 || runs[0]["name"] != "wake-w0" || runs[1]["name"] != "wake-w0-2" {
		t.Fatalf("runs=%v, want the taken name then the suffix", runs)
	}
	if argvs := wakeHcArgvsThatNames(t, f, "t8"); len(argvs) != 0 {
		t.Fatalf("the unrecorded live child was touched: %v", argvs)
	}
}

// Acceptance (b): a name the caller's own recorded live wake holds keeps
// answering already-armed on the derived name, with one terminal.run only. The
// record watches another agent, so --add arms this one and meets its own wake's
// name.
func TestWakeNameOfOwnRecordedWakeStaysAlreadyArmed(t *testing.T) {
	conn := wakeNameSeqConn(wakeRPCTaken)
	f := newWakeFixture(t, conn, []string{"w0"},
		fakecli.Rule{Argv: []string{"ls", "--json"}, Stdout: `{"terminals":[` + wakeLive("t9", "wake-w0", "t1") + `]}`},
		notFoundRule("wake-w0"))
	writeWakeRecord(t, f, "t9", "w1\n")
	code, msg, out, _ := f.cmd(t, "w0", "--wake", "--add", "--timeout", "600000")
	if code != 0 || msg != "" {
		t.Fatalf("code=%d msg=%q, want exit 0", code, msg)
	}
	want := map[string]any{"wake": "already-armed", "agents": []any{"w0"}, "name": "wake-w0"}
	if got := wakeJSON(t, out); !reflect.DeepEqual(got, want) {
		t.Fatalf("line %v, want %v (the caller's own wake holds the name)", got, want)
	}
	if runs := conn.runs(t); len(runs) != 1 {
		t.Fatalf("runs=%v, want exactly one rejected run and no suffixed retry", runs)
	}
}

// A live child of the caller with no record here is not one of its recorded
// wakes, so the name is not the caller's by ownership: the wake moves to the
// next free suffix instead of answering already-armed.
func TestWakeUnrecordedLiveChildOfTheCallerDoesNotHoldTheName(t *testing.T) {
	conn := wakeNameSeqConn(wakeRPCTaken, wakeRunNamed("t10"))
	f := newWakeFixture(t, conn, []string{"w0"},
		fakecli.Rule{Argv: []string{"ls", "--json"}, Stdout: `{"terminals":[` + wakeLive("t8", "wake-w0", "t1") + `]}`},
		notFoundRule("wake-w0"))
	code, msg, out, _ := f.cmd(t, "w0", "--wake", "--timeout", "600000")
	if code != 0 || msg != "" {
		t.Fatalf("code=%d msg=%q, want exit 0", code, msg)
	}
	if line := wakeJSON(t, out); line["name"] != "wake-w0-2" {
		t.Fatalf("line %v, want the suffixed name (ownership comes from the records)", line)
	}
	if argvs := wakeHcArgvsThatNames(t, f, "t8"); len(argvs) != 0 {
		t.Fatalf("the unrecorded child was touched: %v", argvs)
	}
}

// Acceptance (b), --add: an agent covered by the caller's own live recorded
// wake is skipped and nothing is armed, exactly as before the naming change.
func TestWakeAddStillSkipsTheCallersOwnLiveWake(t *testing.T) {
	conn := wakeNameSeqConn(wakeRunNamed("t10"))
	f := newWakeFixture(t, conn, []string{"w0"},
		fakecli.Rule{Argv: []string{"ls", "--json"}, Stdout: `{"terminals":[` + wakeLive("t9", "wake-w0", "t1") + `]}`},
		notFoundRule("wake-w0"))
	writeWakeRecord(t, f, "t9", "w0\n")
	code, msg, out, stderr := f.cmd(t, "w0", "--wake", "--add", "--timeout", "600000")
	if code != 0 || msg != "" {
		t.Fatalf("code=%d msg=%q, want exit 0", code, msg)
	}
	if out != "" {
		t.Fatalf("stdout=%q, want no arming line for a covered agent", out)
	}
	if !strings.Contains(stderr, "already armed (t9)") {
		t.Fatalf("stderr=%q, want the covered-agent line naming t9", stderr)
	}
	if runs := conn.runs(t); len(runs) != 0 {
		t.Fatalf("runs=%v, want no child", runs)
	}
}

// Acceptance (c): a plain --wake still stops only the caller's own recorded
// wakes — a suffixed one it recorded earlier included — and leaves the other
// caller's live terminal of the same base name alone.
func TestWakePlainRearmStopsOwnSuffixedWakeAndNotTheOtherCallers(t *testing.T) {
	conn := wakeNameSeqConn(wakeRunNamed("t10"))
	rules := []fakecli.Rule{
		{Argv: []string{"ls", "--json"}, Stdout: `{"terminals":[` +
			wakeLive("t9", "wake-w0-2", "t1") + `,` + wakeLive("t7", "wake-w0", "t-other") + `]}`},
		notFoundRule("wake-w0"),
	}
	f := newWakeFixture(t, conn, []string{"w0"}, append(rules, hcCloseRules("t9")...)...)
	writeWakeRecord(t, f, "t9", "w0\n")
	code, msg, out, _ := f.cmd(t, "w0", "--wake", "--timeout", "600000")
	if code != 0 || msg != "" {
		t.Fatalf("code=%d msg=%q, want exit 0", code, msg)
	}
	arm := wakeJSON(t, out)
	if got := stringsOf(arm["replaced"]); !reflect.DeepEqual(got, []string{"t9"}) {
		t.Fatalf("replaced=%v, want [t9] (the caller's own suffixed wake)", got)
	}
	if arm["name"] != "wake-w0" {
		t.Fatalf("name=%v, want the derived name: t9 released it", arm)
	}
	if _, err := os.Stat(filepath.Join(f.sd, "wakes", "t9")); !os.IsNotExist(err) {
		t.Fatalf("the stopped wake's record remains: %v", err)
	}
	if argvs := wakeHcArgvsThatNames(t, f, "t7"); len(argvs) != 0 {
		t.Fatalf("the other caller's terminal was touched: %v", argvs)
	}
}

// Acceptance (d): the multi-agent hash name collides the same way — the other
// caller's live child of that name is left alone and the wake arms suffixed.
func TestWakeHashNameCollisionTakesTheNextFreeSuffix(t *testing.T) {
	base := WakeName([]string{"a1", "a2"})
	conn := wakeNameSeqConn(wakeRPCTaken, wakeRunNamed("t10"))
	f := newWakeFixture(t, conn, []string{"a1", "a2"},
		fakecli.Rule{Argv: []string{"ls", "--json"}, Stdout: `{"terminals":[` + wakeLive("t7", base, "t-other") + `]}`},
		notFoundRule(base))
	code, msg, out, _ := f.cmd(t, "a1", "a2", "--wake", "--timeout", "600000")
	if code != 0 || msg != "" {
		t.Fatalf("code=%d msg=%q, want exit 0", code, msg)
	}
	arm := wakeJSON(t, out)
	if arm["wake"] != "armed" || arm["name"] != base+"-2" {
		t.Fatalf("line %v, want armed under %s", arm, base+"-2")
	}
	runs := conn.runs(t)
	if len(runs) != 2 || runs[0]["name"] != base || runs[1]["name"] != base+"-2" {
		t.Fatalf("runs=%v, want %s then %s", runs, base, base+"-2")
	}
	if argvs := wakeHcArgvsThatNames(t, f, "t7"); len(argvs) != 0 {
		t.Fatalf("the other caller's terminal was touched: %v", argvs)
	}
}

// A listing that cannot place the name proves nothing, so the run keeps the
// baseline answer instead of arming a second wake.
func TestWakeNameTakenWithNoLiveHolderStaysAlreadyArmed(t *testing.T) {
	conn := wakeNameSeqConn(wakeRPCTaken)
	f := newWakeFixture(t, conn, []string{"w0"}, notFoundRule("wake-w0"))
	code, msg, out, _ := f.cmd(t, "w0", "--wake", "--timeout", "600000")
	if code != 0 || msg != "" {
		t.Fatalf("code=%d msg=%q, want exit 0", code, msg)
	}
	want := map[string]any{"wake": "already-armed", "agents": []any{"w0"}, "name": "wake-w0"}
	if got := wakeJSON(t, out); !reflect.DeepEqual(got, want) {
		t.Fatalf("line %v, want %v", got, want)
	}
	if runs := conn.runs(t); len(runs) != 1 {
		t.Fatalf("runs=%v, want one run and no suffix search", runs)
	}
}

// A failed listing proves nothing either: the run answers already-armed on the
// derived name rather than guessing at a suffix.
func TestWakeNameTakenWithAFailedListingStaysAlreadyArmed(t *testing.T) {
	conn := wakeNameSeqConn(wakeRPCTaken)
	failed := fakecli.Rule{Argv: []string{"ls", "--json"}, Code: 1, Stderr: `{"error":{"kind":"internal","message":"boom"}}`}
	f := newWakeFixture(t, conn, []string{"w0"},
		fakecli.Rule{Argv: []string{"ls", "--json"}, Call: 1, Stdout: `{"terminals":[]}`}, failed, failed,
		notFoundRule("wake-w0"))
	code, msg, out, _ := f.cmd(t, "w0", "--wake", "--timeout", "600000")
	if code != 0 || msg != "" {
		t.Fatalf("code=%d msg=%q, want exit 0", code, msg)
	}
	if line := wakeJSON(t, out); line["wake"] != "already-armed" || line["name"] != "wake-w0" {
		t.Fatalf("line %v, want already-armed on wake-w0", line)
	}
	if runs := conn.runs(t); len(runs) != 1 {
		t.Fatalf("runs=%v, want one run and no suffix search", runs)
	}
}
