package main

// The system model's own tests (SOH-823 stage 4): the handler wiring of the
// fourth test, the invariants through checkSystem (the function the check
// handler calls), the arm expectations the system arm holds through the real
// wakeArmExpectations, the planted bug's cross-carry, the fired-wake history
// and the ownership guard's readers. Every fact builder assembles the same
// shapes the observe and the actions produce over the real state.

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// ---------------------------------------------------------------------------------------------
// The handler wiring of the fourth test.

// TestHostDescribesSystemTest holds the describe entry the tear CLI reads:
// the system test with its identity, its bounds, its single node and the
// cross-carry bug — the declaration the planted bug's mutation removes.
func TestHostDescribesSystemTest(t *testing.T) {
	h := &host{}
	reply, err := h.handle(Request{ID: 1, Op: "describe", Raw: map[string]json.RawMessage{}})
	if err != nil {
		t.Fatal(err)
	}
	tests, ok := reply.Result.(map[string]any)["tests"].([]any)
	if !ok {
		t.Fatalf("describe result = %v, want a tests list", reply.Result)
	}
	var system map[string]any
	for _, item := range tests {
		if m := item.(map[string]any); m["id"] == systemTestID {
			system = m
		}
	}
	if system == nil {
		t.Fatalf("describe lists %v tests, none of them %q", len(tests), systemTestID)
	}
	if system["bug"] != systemBugName {
		t.Fatalf("the system test plants %v, want %q", system["bug"], systemBugName)
	}
	if system["maxSteps"] != systemMaxSteps {
		t.Fatalf("maxSteps = %v, want %d", system["maxSteps"], systemMaxSteps)
	}
	if hosts, _ := system["hosts"].([]string); len(hosts) != 1 || hosts[0] != nodeName {
		t.Fatalf("hosts = %v, want [%s]", system["hosts"], nodeName)
	}
}

// TestHostOpenSystemTrial holds the open routing: the system trial builds its
// model over the two session state dirs (both created), its own bug only, and
// its settle and check are quiet before any action.
func TestHostOpenSystemTrial(t *testing.T) {
	h := &host{tmp: t.TempDir()}
	reply, _ := h.handle(Request{ID: 2, Op: "open", Raw: map[string]json.RawMessage{
		"test": json.RawMessage(`"system"`), "bug": json.RawMessage(`"cross-carry"`),
	}})
	if !reply.OK {
		t.Fatalf("system open refused: %v", reply.Error)
	}
	if h.trial == nil || h.trial.kind != systemTestID || h.trial.system == nil || h.trial.wake == nil {
		t.Fatalf("open did not build the system trial: %+v", h.trial)
	}
	if h.trial.stateDirB == "" || h.trial.system.callers[1].stateDir != h.trial.stateDirB {
		t.Fatalf("the second caller resolved %q, want the trial's state-b", h.trial.system.callers[1].stateDir)
	}
	for _, dir := range []string{h.trial.stateDir, h.trial.stateDirB, h.trial.coreDir} {
		if _, err := os.Stat(dir); err != nil {
			t.Fatalf("the system trial has no %s: %v", dir, err)
		}
	}
	if h.trial.system.callers[0].terminal != callerTerminal || h.trial.system.callers[1].terminal != wakeOtherCaller {
		t.Fatalf("callers = %q and %q, want the two orchestrator identities", h.trial.system.callers[0].terminal, h.trial.system.callers[1].terminal)
	}
	// Another test's bug on the system test is a defect, as is an unknown test.
	h.trial = nil
	reply, _ = h.handle(Request{ID: 3, Op: "open", Raw: map[string]json.RawMessage{
		"test": json.RawMessage(`"system"`), "bug": json.RawMessage(`"drop-carry"`),
	}})
	if reply.OK || reply.Error == nil || reply.Error.Kind != "defect" {
		t.Fatalf("system open with the wake bug answered %+v, want a defect", reply)
	}
	h.trial = nil
	// The system trial's settle and check are quiet before any action, and
	// the empty trial offers only spawns — one per caller.
	if reply, _ := h.handle(Request{ID: 4, Op: "open", Raw: map[string]json.RawMessage{"test": json.RawMessage(`"system"`)}}); !reply.OK {
		t.Fatalf("system open refused: %v", reply.Error)
	}
	if reply, _ := h.handle(Request{ID: 5, Op: "settle", Raw: map[string]json.RawMessage{}}); !reply.OK {
		t.Fatalf("system settle refused: %v", reply.Error)
	}
	if reply, _ := h.handle(Request{ID: 6, Op: "check", Raw: map[string]json.RawMessage{}}); !reply.OK {
		t.Fatalf("system check refused: %v", reply.Error)
	}
	reply, _ = h.handle(Request{ID: 7, Op: "choices", Raw: map[string]json.RawMessage{}})
	if !reply.OK {
		t.Fatalf("system choices refused: %v", reply.Error)
	}
	choices, _ := reply.Result.(map[string]any)["choices"].([]any)
	if len(choices) != 2*len(names) {
		t.Fatalf("the empty system trial offers %d choices, want one spawn per caller per name", len(choices))
	}
	other := map[bool]bool{}
	for _, item := range choices {
		action := item.(map[string]any)["action"].(map[string]any)
		if action["op"] != "spawn" {
			t.Fatalf("the empty system trial offers %v, want only spawns", action)
		}
		other[action["other"].(bool)] = true
	}
	if !other[false] || !other[true] {
		t.Fatalf("the empty system trial offers callers %v, want both", other)
	}
}

// TestHostSystemActDefects holds the act routing's refusals — the paths that
// answer a defect before any soho run.
func TestHostSystemActDefects(t *testing.T) {
	h := &host{tmp: t.TempDir()}
	if reply, _ := h.handle(Request{ID: 1, Op: "open", Raw: map[string]json.RawMessage{"test": json.RawMessage(`"system"`)}}); !reply.OK {
		t.Fatalf("system open refused: %v", reply.Error)
	}
	act := func(id int, action string) *Reply {
		reply, err := h.handle(Request{ID: id, Op: "act", Raw: map[string]json.RawMessage{"action": json.RawMessage(action)}})
		if err != nil {
			t.Fatal(err)
		}
		return reply
	}
	if reply := act(2, `{"op":"nonsense","name":"soh823-w0"}`); reply.OK || reply.Error == nil || reply.Error.Kind != "defect" {
		t.Fatalf("unknown op answered %+v, want a defect", reply)
	}
	if reply := act(3, `{"op":"spawn","name":"outside"}`); reply.OK || reply.Error == nil || reply.Error.Kind != "defect" {
		t.Fatalf("spawn outside the pool answered %+v, want a defect", reply)
	}
	if reply := act(4, `{"op":"release","name":"soh823-w0"}`); reply.OK || reply.Error == nil || reply.Error.Kind != "defect" {
		t.Fatalf("release of a worker nobody spawned answered %+v, want a defect", reply)
	}
	if reply := act(5, `{"op":"arm","names":[]}`); reply.OK || reply.Error == nil || reply.Error.Kind != "defect" {
		t.Fatalf("arm naming no agent answered %+v, want a defect", reply)
	}
	if reply := act(6, `{"op":"arm","names":["soh823-w0"],"other":true}`); reply.OK || reply.Error == nil || reply.Error.Kind != "defect" {
		t.Fatalf("arm over a roster the second caller does not hold answered %+v, want a defect", reply)
	}
}

// ---------------------------------------------------------------------------------------------
// The invariants, through checkSystem — the function the check handler calls.

// systemFactBuilder assembles systemFacts over a temporary fake core, the way
// wakeFactBuilder does for the wake model.
type systemFactBuilder struct {
	facts systemFacts
	dir   string
}

func newSystemFacts(t *testing.T) *systemFactBuilder {
	t.Helper()
	dir := t.TempDir()
	for _, sub := range []string{"terminals", "notes"} {
		if err := os.MkdirAll(filepath.Join(dir, sub), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	b := &systemFactBuilder{dir: dir}
	b.facts = systemFacts{
		Snap:      &wakeSnap{Roster: []string{}, Wakes: []wakeSnapRec{}},
		Reported:  map[string]bool{},
		Pointered: map[string]bool{},
		CoreDir:   dir,
	}
	return b
}

// child writes one fake core record (and, when it names agents, the snapshot
// wake record the observe reads — the owner the sidecar proves is the
// record's parent, the caller that armed it).
func (b *systemFactBuilder) child(t *testing.T, name, state, parent string, agents []string, note bool) {
	t.Helper()
	rec := map[string]any{"name": name, "state": state, "parent": parent, "pid": 4242}
	data, _ := json.Marshal(rec)
	if err := os.WriteFile(filepath.Join(b.dir, "terminals", name+".json"), data, 0o600); err != nil {
		t.Fatal(err)
	}
	if agents != nil {
		b.facts.Snap.Wakes = append(b.facts.Snap.Wakes, wakeSnapRec{Name: name, Agents: agents, Owner: parent})
	}
	if note {
		if err := os.WriteFile(filepath.Join(b.dir, "notes", name+".note"), []byte("{}"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	b.facts.Core = readCoreRecords(b.dir)
}

// worker writes one worker spawn's fictional core record: the name is
// registered live under its caller, with no wake behind it.
func (b *systemFactBuilder) worker(t *testing.T, name, parent string) {
	t.Helper()
	rec := map[string]any{"name": name, "state": "live", "parent": parent, "pid": 0, "fictional": true}
	data, _ := json.Marshal(rec)
	if err := os.WriteFile(filepath.Join(b.dir, "terminals", name+".json"), data, 0o600); err != nil {
		t.Fatal(err)
	}
	b.facts.Core = readCoreRecords(b.dir)
}

// wake adds one model wake record and the core record its child holds.
func (b *systemFactBuilder) wake(t *testing.T, name, owner, state string, agents ...string) {
	t.Helper()
	b.facts.Wakes = append(b.facts.Wakes, wakeRec{Name: name, Agents: agents, Owner: owner})
	b.child(t, name, state, owner, agents, state == "finished")
}

func assertSystemFails(t *testing.T, b *systemFactBuilder, wantName string) {
	t.Helper()
	name, message, _, _ := checkSystem(b.facts)
	if name != wantName {
		t.Fatalf("checkSystem failed with %q (%s), want %q", name, message, wantName)
	}
	if message == "" {
		t.Fatalf("the %s failure carries no message", wantName)
	}
}

func assertSystemPasses(t *testing.T, b *systemFactBuilder) {
	t.Helper()
	if name, message, _, _ := checkSystem(b.facts); name != "" {
		t.Fatalf("checkSystem failed with %q: %s, want the invariants to hold", name, message)
	}
}

// TestSystemUniqueLiveRoster holds UniqueLiveRoster across the two sessions:
// a name both callers hold is refused, a live name the core holds twice is
// refused, and one caller per name with the core's single record each holds.
func TestSystemUniqueLiveRoster(t *testing.T) {
	// Both callers hold w0: refused even before the roster merge.
	b := newSystemFacts(t)
	b.facts.LiveA = []string{"w0"}
	b.facts.LiveB = []string{"w0"}
	b.facts.Snap.Roster = []string{"w0", "w0"}
	assertSystemFails(t, b, "unique-live-roster")
	// The core holds a live name twice: refused.
	b = newSystemFacts(t)
	b.facts.LiveA = []string{"w0"}
	b.facts.LiveB = []string{"w1"}
	b.facts.Snap.Roster = []string{"w0", "w1"}
	b.facts.Core = []coreRecord{
		{Name: "w0", State: "live", Parent: callerTerminal, Fictional: true},
		{Name: "w0", State: "live", Parent: wakeOtherCaller, Fictional: true},
	}
	assertSystemFails(t, b, "unique-live-roster")
	// The suffix answer: A holds w0, B holds w0-2, one core record each —
	// held.
	b = newSystemFacts(t)
	b.facts.LiveA = []string{"w0"}
	b.facts.LiveB = []string{"w0-2"}
	b.facts.Snap.Roster = []string{"w0", "w0-2"}
	b.worker(t, "w0", callerTerminal)
	b.worker(t, "w0-2", wakeOtherCaller)
	assertSystemPasses(t, b)
}

// TestSystemSpawnRecordsRosterName holds F1.1's model side: the spawned name
// is read from the roster the run left, never from the request — the second
// caller's spawn of a taken name records the suffix the core allocated, and
// the rosters hold it exactly once.
func TestSystemSpawnRecordsRosterName(t *testing.T) {
	got := systemNewNames([]string{"w0"}, []string{"w0", "w0-2"})
	if !slices.Equal(got, []string{"w0-2"}) {
		t.Fatalf("systemNewNames = %v, want the suffixed name [w0-2]", got)
	}
	// A reuse leaves no new row: nothing is recorded.
	if got := systemNewNames([]string{"w0"}, []string{"w0"}); len(got) != 0 {
		t.Fatalf("systemNewNames over a reuse = %v, want none", got)
	}
	// The recorded rosters feed the merged roster check both directions: the
	// suffixed name present, a duplicate refused.
	b := newSystemFacts(t)
	b.facts.LiveA = []string{"w0", "w0-2"}
	b.facts.LiveB = nil
	b.facts.Snap.Roster = []string{"w0-2", "w0"}
	assertSystemPasses(t, b)
	b = newSystemFacts(t)
	b.facts.LiveA = []string{"w0", "w0-2"}
	b.facts.Snap.Roster = []string{"w0", "w0"}
	assertSystemFails(t, b, "no-duplicates")
}

// TestSystemOwnedCloseOnlyWorkers holds OwnedCloseOnly over the workers: A's
// release --close while B's similarly-named worker lives leaves B's row
// exactly as it was; a close that ended B's worker (or gained a row) fails.
func TestSystemOwnedCloseOnlyWorkers(t *testing.T) {
	guard := systemGuardEvent{
		Op: "release", Owner: callerTerminal, Name: "w0", Close: true,
		OtherWorkersBefore: []string{"w0-2"}, OtherWorkersAfter: []string{"w0-2"},
	}
	b := newSystemFacts(t)
	b.facts.LiveA = nil
	b.facts.LiveB = []string{"w0-2"}
	b.facts.Snap.Roster = []string{"w0-2"}
	b.facts.Guards = []systemGuardEvent{guard}
	assertSystemPasses(t, b)
	// A's close ended B's similarly-named worker: refused.
	b.facts.Guards = []systemGuardEvent{{
		Op: "release", Owner: callerTerminal, Name: "w0", Close: true,
		OtherWorkersBefore: []string{"w0-2"}, OtherWorkersAfter: nil,
	}}
	assertSystemFails(t, b, "owned-close-only")
	// A's close touched a row of its own into B's roster: refused the other
	// direction too.
	b.facts.Guards = []systemGuardEvent{{
		Op: "release", Owner: callerTerminal, Name: "w0", Close: true,
		OtherWorkersBefore: []string{"w0-2"}, OtherWorkersAfter: []string{"w0-2", "w0"},
	}}
	assertSystemFails(t, b, "owned-close-only")
}

// TestSystemOwnedCloseOnlyWakes holds OwnedCloseOnly over the wake children:
// A's re-arm while B's wake lives leaves B's live child exactly as it was; a
// re-arm that ended B's child (or the release that removed it) fails.
func TestSystemOwnedCloseOnlyWakes(t *testing.T) {
	b := newSystemFacts(t)
	b.wake(t, "wake-b", wakeOtherCaller, "live", "w1")
	b.facts.LiveB = []string{"w1"}
	b.facts.Snap.Roster = []string{"w1"}
	b.facts.Guards = []systemGuardEvent{{
		Op: "arm", Owner: callerTerminal, Name: "w2",
		OtherWakesBefore: []string{"wake-b"}, OtherWakesAfter: []string{"wake-b"},
	}}
	assertSystemPasses(t, b)
	// A's re-arm ended B's live wake child: refused.
	b.facts.Guards = []systemGuardEvent{{
		Op: "arm", Owner: callerTerminal, Name: "w2",
		OtherWakesBefore: []string{"wake-b"}, OtherWakesAfter: nil,
	}}
	assertSystemFails(t, b, "owned-close-only")
}

// TestSystemCarriedObserve holds the carried lists' observe direction: the
// snapshot reports exactly the carried agents the model's arm record holds —
// the planted cross-carry's added foreign agent fails here.
func TestSystemCarriedObserve(t *testing.T) {
	b := newSystemFacts(t)
	b.wake(t, "wake-a", callerTerminal, "live", "w1", "w2")
	b.facts.Wakes[0].Carried = []string{"w1"}
	b.facts.Snap.Wakes[0].Carried = []string{"w1"}
	assertSystemPasses(t, b)
	// The observe adds an agent of the other caller's fired wake: refused.
	b.facts.Snap.Wakes[0].Carried = []string{"w1", "w9"}
	assertSystemFails(t, b, "carried-observe")
	// The observe drops one of the model's own: refused the other direction.
	b.facts.Snap.Wakes[0].Carried = nil
	assertSystemFails(t, b, "carried-observe")
}

// TestSystemRetireGoneWakes holds the gone-end retirement: a wake whose
// child ended on a verified gone release (the model released a watched agent
// --close with exit 0, the record finished with its note) leaves the model,
// and the observe drops the record with it; a finished child with no verified
// gone release — no release, a plain release, a refused close, another
// caller's release, a live child — stays, and checkWake's
// child-ends-when-settled still fails on it.
func TestSystemRetireGoneWakes(t *testing.T) {
	tr, m := systemTrial(t)
	writeCoreRec(t, tr.coreDir, "wake-w0", "finished")
	noteDir := filepath.Join(tr.coreDir, "notes")
	if err := os.MkdirAll(noteDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(noteDir, "wake-w0.note"), []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	m.wake.wakes = []wakeRec{{Name: "wake-w0", Agents: []string{"w0"}, Owner: callerTerminal}}
	// No release: the end has no reason the model knows — stays.
	tr.retireGone()
	if len(m.wake.wakes) != 1 || m.retired[retiredKey(callerTerminal, "wake-w0")] {
		t.Fatal("a finished child with no release was retired")
	}
	// A plain release (no --close): stays — the worker terminal is not gone.
	m.guards = []systemGuardEvent{{Op: "release", Owner: callerTerminal, Name: "w0", Close: false, Exit: 0}}
	tr.retireGone()
	if len(m.wake.wakes) != 1 {
		t.Fatal("a plain release retired the gone end")
	}
	// A refused close: stays.
	m.guards = []systemGuardEvent{{Op: "release", Owner: callerTerminal, Name: "w0", Close: true, Exit: 3}}
	tr.retireGone()
	if len(m.wake.wakes) != 1 {
		t.Fatal("a refused close retired the gone end")
	}
	// Another caller's release: stays — the wake's owner released nothing.
	m.guards = []systemGuardEvent{{Op: "release", Owner: wakeOtherCaller, Name: "w0", Close: true, Exit: 0}}
	tr.retireGone()
	if len(m.wake.wakes) != 1 {
		t.Fatal("another caller's release retired the gone end")
	}
	// A release of a name the wake does not watch: stays.
	m.guards = []systemGuardEvent{{Op: "release", Owner: callerTerminal, Name: "w9", Close: true, Exit: 0}}
	tr.retireGone()
	if len(m.wake.wakes) != 1 {
		t.Fatal("an unwatched agent's release retired the gone end")
	}
	// The owner's successful --close over a watched agent, in an act after
	// the wake's arm: retired, once.
	m.actN = 2
	m.wakeArmed[retiredKey(callerTerminal, "wake-w0")] = 1
	m.guards = []systemGuardEvent{{Op: "release", Owner: callerTerminal, Name: "w0", Close: true, Exit: 0, At: 2}}
	tr.retireGone()
	if len(m.wake.wakes) != 0 || !m.retired[retiredKey(callerTerminal, "wake-w0")] {
		t.Fatalf("the verified gone end was not retired: wakes=%v retired=%v", m.wake.wakes, m.retired)
	}
	// The retired wake's record still stands in the session until the owner's
	// next arm, and the product's carry reads it: the caller's wake list for
	// the expectations keeps it.
	if len(m.ownerWakes(callerTerminal)) != 1 || m.ownerWakes(callerTerminal)[0].Name != "wake-w0" {
		t.Fatalf("ownerWakes lost the retired wake's carry obligation: %v", m.ownerWakes(callerTerminal))
	}
	tr.retireGone()
	if len(m.retired) != 1 {
		t.Fatal("the retirement did not hold once")
	}
	// A live child: stays — the pointer is gone by then, so "live" holds.
	writeCoreRec(t, tr.coreDir, "wake-w1", "live")
	m.wake.wakes = append(m.wake.wakes, wakeRec{Name: "wake-w1", Agents: []string{"w1"}, Owner: callerTerminal})
	tr.retireGone()
	if len(m.wake.wakes) != 1 || m.retired[retiredKey(callerTerminal, "wake-w1")] {
		t.Fatal("a live child was retired")
	}
	// The observe drops the retired record with the model's own list: the
	// record stands in the session's wakes/ until the owner's next arm.
	sess := filepath.Join(tr.stateDir, "tear-fake-session")
	if err := os.MkdirAll(filepath.Join(sess, "wakes"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sess, "agents.tsv"), []byte("w0\trow\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sess, "wakes", "wake-w0"), []byte("w0\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	snap, err := tr.systemObserve()
	if err != nil {
		t.Fatal(err)
	}
	for _, rec := range snap.Wakes {
		if rec.Name == "wake-w0" {
			t.Fatal("the observe reported the retired gone-end record")
		}
	}
	// The key carries the owner: the other session's same-named wake is not
	// this retirement's — its record stands in the observe.
	sessB := filepath.Join(m.callers[1].stateDir, "tear-fake-session")
	if err := os.MkdirAll(filepath.Join(sessB, "wakes"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(sessB, "wake-owners"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sessB, "agents.tsv"), []byte("w0-2\trow\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sessB, "wakes", "wake-w0"), []byte("w0-2\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sessB, "wake-owners", "wake-w0"), []byte(wakeOtherCaller+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	m.wake.wakes = append(m.wake.wakes, wakeRec{Name: "wake-w0", Agents: []string{"w0-2"}, Owner: wakeOtherCaller})
	snap, err = tr.systemObserve()
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, rec := range snap.Wakes {
		if rec.Name == "wake-w0" && rec.Owner == wakeOtherCaller {
			found = true
		}
	}
	if !found {
		t.Fatal("the other session's same-named wake was dropped by the retirement")
	}
	// The retired name is a new generation once re-armed: a live child under
	// the key is never re-retired while it lives.
	writeCoreRec(t, tr.coreDir, "wake-new", "live")
	m.wake.wakes = append(m.wake.wakes, wakeRec{Name: "wake-new", Agents: []string{"w0"}, Owner: callerTerminal})
	tr.retireGone()
	if len(m.wake.wakes) != 3 || m.retired[retiredKey(callerTerminal, "wake-new")] {
		t.Fatal("a live re-armed child was retired")
	}
}

// TestSystemReArmNotRetiredByOldCloseE2E holds round 2's F1 end to end,
// through the real handlers: spawn → arm → release --close → spawn → arm →
// report. The second wake's end was the report; the first generation's close
// guard must not retire it (the child-end check would lose it), so the model
// holds the new generation's wake.
func TestSystemReArmNotRetiredByOldCloseE2E(t *testing.T) {
	root, err := repoRoot()
	if err != nil {
		t.Fatal(err)
	}
	h := &host{root: root, tmp: t.TempDir()}
	if err := h.build(); err != nil {
		t.Fatalf("build: %v", err)
	}
	theHost = h
	// Ends what the trial still runs before its directory is removed:
	// Windows does not remove the file of a running program.
	t.Cleanup(func() { h.closeTrial() })
	if reply, err := h.handle(Request{ID: 1, Op: "open", Raw: map[string]json.RawMessage{"test": json.RawMessage(`"system"`)}}); err != nil || !reply.OK {
		t.Fatalf("open: %v %+v", err, reply)
	}
	act := func(id int, action map[string]any) {
		t.Helper()
		data, err := json.Marshal(action)
		if err != nil {
			t.Fatal(err)
		}
		reply, err := h.handle(Request{ID: id, Op: "act", Raw: map[string]json.RawMessage{"action": json.RawMessage(data)}})
		if err != nil {
			t.Fatalf("act %v: %v", action, err)
		}
		if !reply.OK {
			t.Fatalf("act %v refused: %+v", action, reply.Error)
		}
	}
	settle := func(id int) {
		t.Helper()
		if reply, err := h.handle(Request{ID: id, Op: "settle", Raw: map[string]json.RawMessage{}}); err != nil || !reply.OK {
			t.Fatalf("settle: %v %+v", err, reply)
		}
	}
	act(10, map[string]any{"op": "spawn", "name": "soh823-w0"})
	settle(11)
	act(12, map[string]any{"op": "arm", "names": []string{"soh823-w0"}})
	settle(13)
	act(14, map[string]any{"op": "release", "name": "soh823-w0", "close": true})
	settle(15)
	act(16, map[string]any{"op": "spawn", "name": "soh823-w0"})
	settle(17)
	act(18, map[string]any{"op": "arm", "names": []string{"soh823-w0"}})
	settle(19)
	act(20, map[string]any{"op": "report", "name": "soh823-w0"})
	settle(21)
	m := h.trial.system
	if len(m.wake.wakes) != 1 || m.wake.wakes[0].Name != "wake-soh823-w0" {
		t.Fatalf("the new generation was retired by the earlier close: wakes=%+v retired=%+v guards=%+v", m.wake.wakes, m.retired, m.guards)
	}
}

// TestSystemOldGuardDifferentNameDoesNotRetire holds F1.2: a close guard for
// one agent, still on file after it retired the wake that watched it, never
// retires another wake — a different name watching the same agent, armed
// after the close, keeps its place (its end has no verified gone reason of
// its own).
func TestSystemOldGuardDifferentNameDoesNotRetire(t *testing.T) {
	tr, m := systemTrial(t)
	noteDir := filepath.Join(tr.coreDir, "notes")
	if err := os.MkdirAll(noteDir, 0o700); err != nil {
		t.Fatal(err)
	}
	writeCoreRec(t, tr.coreDir, "wake-old", "finished")
	if err := os.WriteFile(filepath.Join(noteDir, "wake-old.note"), []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	writeCoreRec(t, tr.coreDir, "wake-new", "finished")
	if err := os.WriteFile(filepath.Join(noteDir, "wake-new.note"), []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	// The old generation: armed, then the close retires it.
	m.wake.wakes = []wakeRec{{Name: "wake-old", Agents: []string{"w0"}, Owner: callerTerminal}}
	m.wakeArmed[retiredKey(callerTerminal, "wake-old")] = 1
	m.actN = 2
	m.guards = []systemGuardEvent{{Op: "release", Owner: callerTerminal, Name: "w0", Close: true, Exit: 0, At: 2}}
	tr.retireGone()
	if len(m.wake.wakes) != 0 {
		t.Fatalf("the old gone end was not retired: %+v", m.wake.wakes)
	}
	// The new generation, a different name armed after the close: the guard
	// stays on file and must not reach it.
	m.wakeArmed[retiredKey(callerTerminal, "wake-new")] = 3
	m.wake.wakes = []wakeRec{{Name: "wake-new", Agents: []string{"w0"}, Owner: callerTerminal}}
	tr.retireGone()
	if len(m.wake.wakes) != 1 {
		t.Fatalf("the new generation was retired by the old close: wakes=%+v retired=%+v", m.wake.wakes, m.retired)
	}
}

// TestSystemSameNameKeyLiftedDoesNotRetire holds F1.3: the same wake name in
// a new generation — the arm's key lifted, a newer arm stamp — is never
// retired by the earlier generation's close guard, even though the name and
// the agent match exactly.
func TestSystemSameNameKeyLiftedDoesNotRetire(t *testing.T) {
	tr, m := systemTrial(t)
	noteDir := filepath.Join(tr.coreDir, "notes")
	if err := os.MkdirAll(noteDir, 0o700); err != nil {
		t.Fatal(err)
	}
	writeCoreRec(t, tr.coreDir, "wake-same", "finished")
	if err := os.WriteFile(filepath.Join(noteDir, "wake-same.note"), []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	// The old generation: armed, then the close retires it.
	m.wake.wakes = []wakeRec{{Name: "wake-same", Agents: []string{"w0"}, Owner: callerTerminal}}
	m.wakeArmed[retiredKey(callerTerminal, "wake-same")] = 1
	m.actN = 2
	m.guards = []systemGuardEvent{{Op: "release", Owner: callerTerminal, Name: "w0", Close: true, Exit: 0, At: 2}}
	tr.retireGone()
	if len(m.wake.wakes) != 0 {
		t.Fatalf("the old gone end was not retired: %+v", m.wake.wakes)
	}
	// The re-arm lifts the key and stamps a newer act: the guard must not be
	// reused for the new generation.
	delete(m.retired, retiredKey(callerTerminal, "wake-same"))
	m.wakeArmed[retiredKey(callerTerminal, "wake-same")] = 3
	m.wake.wakes = []wakeRec{{Name: "wake-same", Agents: []string{"w0"}, Owner: callerTerminal}}
	tr.retireGone()
	if len(m.wake.wakes) != 1 {
		t.Fatalf("the same-name new generation was retired by the old close: wakes=%+v retired=%+v", m.wake.wakes, m.retired)
	}
}

// TestSystemWakeRecordDroppedKeepsOtherFired holds the system arm's
// reconciliation scope: the acting caller's own fired record drops (its
// session's product path read and dropped it), another caller's fired record
// stays (the other session's directory this arm never touches — the observe
// keeps reporting it until its owner arms again), a replaced wake drops, and
// another caller's live wake never drops here.
func TestSystemWakeRecordDroppedKeepsOtherFired(t *testing.T) {
	tr, m := systemTrial(t)
	writeCoreRec(t, tr.coreDir, "wake-a", "finished") // A's fired
	writeCoreRec(t, tr.coreDir, "wake-b", "live")     // B's live
	writeCoreRec(t, tr.coreDir, "wake-c", "finished") // B's fired
	m.wake.wakes = []wakeRec{
		{Name: "wake-a", Agents: []string{"w0"}, Owner: callerTerminal},
		{Name: "wake-b", Agents: []string{"w1"}, Owner: wakeOtherCaller},
		{Name: "wake-c", Agents: []string{"w2"}, Owner: wakeOtherCaller},
	}
	bArms := systemAction{Op: "arm", Names: []string{"w3"}, Other: true}
	aArms := systemAction{Op: "arm", Names: []string{"w3"}}
	// B acts: its own fired and live wakes drop; A's fired record stays.
	if tr.systemWakeRecordDropped(m.wake.wakes[0], bArms, "armed", nil) {
		t.Fatal("B's arm dropped A's fired record — the other session keeps it")
	}
	if !tr.systemWakeRecordDropped(m.wake.wakes[1], bArms, "armed", nil) {
		t.Fatal("B's arm kept its own live wake — a plain arm stops it")
	}
	if !tr.systemWakeRecordDropped(m.wake.wakes[2], bArms, "armed", nil) {
		t.Fatal("B's arm kept its own fired record — its session dropped it")
	}
	// A acts: the rule mirrors — its own fired drops, B's live stays.
	if !tr.systemWakeRecordDropped(m.wake.wakes[0], aArms, "armed", nil) {
		t.Fatal("A's arm kept its own fired record")
	}
	if tr.systemWakeRecordDropped(m.wake.wakes[1], aArms, "armed", nil) {
		t.Fatal("A's arm dropped B's live wake")
	}
	// A replaced wake drops for any caller: the arm stopped it.
	if !tr.systemWakeRecordDropped(m.wake.wakes[1], bArms, "armed", []string{"wake-b"}) {
		t.Fatal("the replaced wake stayed in the model")
	}
	// An --add stops nothing of the caller's live wakes; its own fired still
	// drops (the listing path read it).
	add := systemAction{Op: "arm", Names: []string{"w3"}, Add: true, Other: true}
	if tr.systemWakeRecordDropped(m.wake.wakes[1], add, "armed", nil) {
		t.Fatal("B's --add dropped its own live wake")
	}
	if !tr.systemWakeRecordDropped(m.wake.wakes[2], add, "covered", nil) {
		t.Fatal("B's --add kept its own fired record")
	}
}

// TestSystemReportPointersKeyedByCaller holds the per-session pointer rule:
// the report sets the owner caller's pointer alone — another caller's view of
// the same name stays empty, the wake child's end follows the owner's
// pointers, and a second generation of the name starts without a stale one.
func TestSystemReportPointersKeyedByCaller(t *testing.T) {
	tr, m := systemTrial(t)
	for _, c := range m.callers {
		sess := filepath.Join(c.stateDir, "tear-fake-session")
		if err := os.MkdirAll(sess, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(sess, "agents.tsv"), []byte("w0\trow\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	m.callers[0].live = []string{"w0"}
	reply, err := tr.systemReport(1, "w0", time.Now().Add(wakeActWaitBudget))
	if err != nil {
		t.Fatal(err)
	}
	if !reply.OK {
		t.Fatalf("the report answered %+v, want ok", reply)
	}
	if !m.pointeredOf(callerTerminal, "w0") || !m.reportedOf(callerTerminal, "w0") {
		t.Fatal("the owner caller's pointer and report record did not take")
	}
	if m.pointeredOf(wakeOtherCaller, "w0") || m.reportedOf(wakeOtherCaller, "w0") {
		t.Fatal("the report set the other caller's pointers — its session holds none")
	}
	view := m.pointerView(callerTerminal)
	if !view["w0"] || m.pointerView(wakeOtherCaller)["w0"] {
		t.Fatal("the pointer views leaked across the sessions")
	}
	if !tr.pointeredFor(callerTerminal, "w0") || tr.pointeredFor(wakeOtherCaller, "w0") {
		t.Fatal("the trial's pointer resolver leaked across the sessions")
	}
}

// ---------------------------------------------------------------------------------------------
// The arm expectations the system arm holds, through the real
// wakeArmExpectations — the function systemArm calls.

// systemTrial builds the bare trial the expectation readers need: the fake
// core and the two session state dirs.
func systemTrial(t *testing.T) (*trial, *systemModel) {
	t.Helper()
	dir := t.TempDir()
	coreDir := filepath.Join(dir, "core")
	if err := os.MkdirAll(filepath.Join(coreDir, "terminals"), 0o700); err != nil {
		t.Fatal(err)
	}
	stateA := filepath.Join(dir, "state-a")
	stateB := filepath.Join(dir, "state-b")
	for _, d := range []string{stateA, stateB} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	wake := newWakeModel()
	tr := &trial{stateDir: stateA, coreDir: coreDir, wake: wake}
	tr.system = newSystemModel(wake, stateA, stateB)
	return tr, tr.system
}

func writeCoreRec(t *testing.T, coreDir, name, state string) {
	t.Helper()
	data, _ := json.Marshal(map[string]any{"name": name, "state": state, "pid": 4242})
	if err := os.WriteFile(filepath.Join(coreDir, "terminals", name+".json"), data, 0o600); err != nil {
		t.Fatal(err)
	}
}

// TestSystemFiredCarryOwn holds F1.4: A's wake fired with agents still
// pending, A re-arms — the carry names those still-rostered pending agents
// in record order (the live stops first, the fired record after).
func TestSystemFiredCarryOwn(t *testing.T) {
	tr, m := systemTrial(t)
	writeCoreRec(t, tr.coreDir, "wake-live", "live")
	writeCoreRec(t, tr.coreDir, "wake-fired", "finished")
	m.wake.wakes = []wakeRec{
		{Name: "wake-fired", Agents: []string{"w1"}, Owner: callerTerminal},
		{Name: "wake-live", Agents: []string{"w0"}, Owner: callerTerminal},
	}
	ownerWakes := m.ownerWakes(callerTerminal)
	roster := []string{"w0", "w1", "w2"}
	plain := wakeAction{Op: "arm", Names: []string{"w2"}}
	replaced, carried := tr.wakeArmExpectations(plain, ownerWakes, roster, map[string]bool{}, []string{"wake-live", "wake-fired"})
	if !slices.Equal(replaced, []string{"wake-live"}) {
		t.Fatalf("replaced = %v, want only the live wake [wake-live]", replaced)
	}
	if !slices.Equal(carried, []string{"w0", "w1"}) {
		t.Fatalf("carried = %v, want the live group first then the fired record's pending agent [w0 w1]", carried)
	}
}

// TestSystemFiredCarryNotFromOther holds F1.5: B's wake fired, A re-arms —
// A's carry names nothing of B's fired wake; the owner filter is the model's
// own (systemOwnerWakes), and the expectation built on it carries only A's.
func TestSystemFiredCarryNotFromOther(t *testing.T) {
	tr, m := systemTrial(t)
	writeCoreRec(t, tr.coreDir, "wake-a", "finished")
	writeCoreRec(t, tr.coreDir, "wake-b", "finished")
	m.wake.wakes = []wakeRec{
		{Name: "wake-a", Agents: []string{"w1"}, Owner: callerTerminal},
		{Name: "wake-b", Agents: []string{"w2"}, Owner: wakeOtherCaller},
	}
	ownerWakes := m.ownerWakes(callerTerminal)
	if len(ownerWakes) != 1 || ownerWakes[0].Name != "wake-a" {
		t.Fatalf("ownerWakes = %v, want only A's wake", ownerWakes)
	}
	roster := []string{"w1", "w2", "w3"}
	plain := wakeAction{Op: "arm", Names: []string{"w3"}}
	_, carried := tr.wakeArmExpectations(plain, ownerWakes, roster, map[string]bool{}, []string{"wake-a", "wake-b"})
	if !slices.Equal(carried, []string{"w1"}) {
		t.Fatalf("carried = %v, want only A's fired pending agent [w1], never B's [w2]", carried)
	}
	// The other caller's own expectation carries its own, not A's.
	_, carriedB := tr.wakeArmExpectations(plain, m.ownerWakes(wakeOtherCaller), roster, map[string]bool{}, []string{"wake-a", "wake-b"})
	if !slices.Equal(carriedB, []string{"w2"}) {
		t.Fatalf("B's carried = %v, want [w2]", carriedB)
	}
}

// TestSystemAddCarriesNothing holds F1.6: --add after a fired wake carries
// nothing — the older reconciliation stops nothing and carries nothing.
func TestSystemAddCarriesNothing(t *testing.T) {
	tr, m := systemTrial(t)
	writeCoreRec(t, tr.coreDir, "wake-fired", "finished")
	m.wake.wakes = []wakeRec{{Name: "wake-fired", Agents: []string{"w1", "w0"}, Owner: callerTerminal}}
	add := wakeAction{Op: "arm", Names: []string{"w2"}, Add: true}
	replaced, carried := tr.wakeArmExpectations(add, m.ownerWakes(callerTerminal), []string{"w0", "w1", "w2"}, map[string]bool{}, []string{"wake-fired"})
	if len(replaced) != 0 || len(carried) != 0 {
		t.Fatalf("--add expected replaced %v carried %v, want both empty", replaced, carried)
	}
}

// TestSystemFiredCarrySkipsReleased holds F1.7: a fired-wake agent released
// before the re-arm is not carried — the roster no longer holds it.
func TestSystemFiredCarrySkipsReleased(t *testing.T) {
	tr, m := systemTrial(t)
	writeCoreRec(t, tr.coreDir, "wake-fired", "finished")
	m.wake.wakes = []wakeRec{{Name: "wake-fired", Agents: []string{"w1", "w2"}, Owner: callerTerminal}}
	plain := wakeAction{Op: "arm", Names: []string{"w3"}}
	// w1 was released: the roster holds w2 and w3 only.
	_, carried := tr.wakeArmExpectations(plain, m.ownerWakes(callerTerminal), []string{"w2", "w3"}, map[string]bool{}, []string{"wake-fired"})
	if !slices.Equal(carried, []string{"w2"}) {
		t.Fatalf("carried = %v, want only the still-rostered [w2]", carried)
	}
	// The already-complete agent is excluded too.
	_, carried = tr.wakeArmExpectations(plain, m.ownerWakes(callerTerminal), []string{"w1", "w2"}, map[string]bool{"w2": true}, []string{"wake-fired"})
	if !slices.Equal(carried, []string{"w1"}) {
		t.Fatalf("carried = %v, want only the pending [w1]", carried)
	}
}

// TestSystemFiredCarryReached holds the trial's counter predicate: the case
// is reached when the carried list holds an agent of the owner's own fired
// wakes — never when it holds another caller's.
func TestSystemFiredCarryReached(t *testing.T) {
	fired := []systemFiredWake{
		{Name: "wake-a", Owner: callerTerminal, Agents: []string{"w1"}},
		{Name: "wake-b", Owner: wakeOtherCaller, Agents: []string{"w2"}},
	}
	if !firedCarryReached([]string{"w1"}, fired, callerTerminal) {
		t.Fatal("the own fired carry did not count as reached")
	}
	if firedCarryReached([]string{"w2"}, fired, callerTerminal) {
		t.Fatal("the other caller's fired carry counted as reached")
	}
	if firedCarryReached([]string{"w3"}, fired, callerTerminal) {
		t.Fatal("a carry with no fired agent counted as reached")
	}
	if firedCarryReached(nil, fired, wakeOtherCaller) {
		t.Fatal("an empty carried list counted as reached")
	}
}

// ---------------------------------------------------------------------------------------------
// The fired history and the planted bug.

// TestSystemRecordFired moves every wake whose core record is no longer live
// into the fired history, once per wake; a live wake stays out of it.
func TestSystemRecordFired(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "terminals"), 0o700); err != nil {
		t.Fatal(err)
	}
	writeCoreRec(t, dir, "wake-live", "live")
	writeCoreRec(t, dir, "wake-fired", "finished")
	m := newSystemModel(newWakeModel(), dir, dir)
	wakes := []wakeRec{
		{Name: "wake-live", Agents: []string{"w0"}, Owner: callerTerminal},
		{Name: "wake-fired", Agents: []string{"w1"}, Owner: callerTerminal},
		{Name: "wake-gone", Agents: []string{"w2"}, Owner: wakeOtherCaller},
	}
	m.recordFired(dir, wakes)
	m.recordFired(dir, wakes)
	if len(m.fired) != 2 {
		t.Fatalf("fired = %v, want the fired and the gone wake once each", m.fired)
	}
	for _, f := range m.fired {
		if f.Name == "wake-live" {
			t.Fatal("the live wake entered the fired history")
		}
	}
	fired := m.fired[0]
	if fired.Name != "wake-fired" || fired.Owner != callerTerminal || !slices.Equal(fired.Agents, []string{"w1"}) {
		t.Fatalf("fired record = %+v, want the fired wake with its owner and agents", fired)
	}
}

// TestSystemFiredSameNameNewGeneration holds SOH-855's reuse rule: a wake
// name re-armed is a new generation, and its fired record replaces the old
// one — the history never keeps the old generation's agents. The same
// generation records once (TestSystemRecordFired's rule) and never replaces
// itself, and the other caller's entry of the same name stands untouched:
// its session's product path reads it, and this caller's record never did.
func TestSystemFiredSameNameNewGeneration(t *testing.T) {
	tr, m := systemTrial(t)
	writeCoreRec(t, tr.coreDir, "wake-same", "finished")
	wakes := []wakeRec{
		{Name: "wake-same", Agents: []string{"w0"}, Owner: callerTerminal},
		{Name: "wake-same", Agents: []string{"w9"}, Owner: wakeOtherCaller},
	}
	// The generation stamp is the act number of each name's arm (the trial
	// stamps it on every successful arm); both callers armed at act 4.
	m.wakeArmed[retiredKey(callerTerminal, "wake-same")] = 4
	m.wakeArmed[retiredKey(wakeOtherCaller, "wake-same")] = 4
	m.recordFired(tr.coreDir, wakes)
	if len(m.fired) != 2 {
		t.Fatalf("fired = %+v, want one entry per caller", m.fired)
	}
	// The same generation records again without replacing itself.
	m.recordFired(tr.coreDir, wakes)
	if len(m.fired) != 2 || m.fired[0].Agents[0] != "w0" || m.fired[0].Gen != 4 {
		t.Fatalf("the same generation re-recorded: %+v", m.fired)
	}
	// The re-arm of the caller's name: a new generation watching other
	// agents. The entry replaces — the old generation's agents go with the
	// session record the product's re-arm dropped.
	m.wakeArmed[retiredKey(callerTerminal, "wake-same")] = 9
	wakes[0].Agents = []string{"w1"}
	m.recordFired(tr.coreDir, wakes)
	if len(m.fired) != 2 {
		t.Fatalf("the replacement lost an entry: %+v", m.fired)
	}
	if !slices.Equal(m.fired[0].Agents, []string{"w1"}) || m.fired[0].Gen != 9 {
		t.Fatalf("the reused name kept the old generation: %+v", m.fired)
	}
	if !slices.Equal(m.fired[1].Agents, []string{"w9"}) || m.fired[1].Owner != wakeOtherCaller {
		t.Fatalf("the other caller's same-name entry was disturbed: %+v", m.fired)
	}
}

// TestSystemFiredCarryCountedOnce holds SOH-855 end to end, through the real
// handlers: arm a pair (--any), report one agent — the child fires with the
// other pending — then re-arm plainly twice. Only the first re-arm carries a
// fired agent (the fired record the product read and dropped from the
// session); the second re-arm carries the live wake's own agents, and the
// fired-carry count stays one — the answered entry is consumed and never
// counts again.
func TestSystemFiredCarryCountedOnce(t *testing.T) {
	root, err := repoRoot()
	if err != nil {
		t.Fatal(err)
	}
	h := &host{root: root, tmp: t.TempDir()}
	if err := h.build(); err != nil {
		t.Fatalf("build: %v", err)
	}
	previous := theHost
	theHost = h
	t.Cleanup(func() { theHost = previous })
	if reply, err := h.handle(Request{ID: 1, Op: "open", Raw: map[string]json.RawMessage{"test": json.RawMessage(`"system"`)}}); err != nil || !reply.OK {
		t.Fatalf("open: %v %+v", err, reply)
	}
	act := func(id int, action map[string]any) {
		t.Helper()
		data, err := json.Marshal(action)
		if err != nil {
			t.Fatal(err)
		}
		reply, err := h.handle(Request{ID: id, Op: "act", Raw: map[string]json.RawMessage{"action": json.RawMessage(data)}})
		if err != nil {
			t.Fatalf("act %v: %v", action, err)
		}
		if !reply.OK {
			t.Fatalf("act %v refused: %+v", action, reply.Error)
		}
	}
	act(10, map[string]any{"op": "spawn", "name": "soh823-w0"})
	act(11, map[string]any{"op": "spawn", "name": "soh823-w1"})
	act(12, map[string]any{"op": "spawn", "name": "soh823-w2"})
	act(13, map[string]any{"op": "arm", "names": []string{"soh823-w0", "soh823-w1"}, "any": true})
	act(14, map[string]any{"op": "report", "name": "soh823-w0"})
	m := h.trial.system
	// The pair's wake fired with w1 still pending: the history holds it.
	if len(m.fired) != 1 || !slices.Contains(m.fired[0].Agents, "soh823-w1") {
		t.Fatalf("the fired pair wake was not recorded: %+v", m.fired)
	}
	// The first plain re-arm carries the pending agent over the fired
	// record: the fired carry, counted once, and the entry consumed.
	act(15, map[string]any{"op": "arm", "names": []string{"soh823-w2"}})
	if m.firedCarries != 1 {
		t.Fatalf("the first re-arm counted %d fired carries, want 1", m.firedCarries)
	}
	if len(m.fired) != 0 {
		t.Fatalf("the answered fired record was kept: %+v", m.fired)
	}
	// The second plain re-arm carries the live wake's own agents: no fired
	// record stands, and the count stays the one carry of the trial. The
	// released worker frees the lane the fourth spawn needs (the panes
	// preset holds three builder slots).
	act(16, map[string]any{"op": "release", "name": "soh823-w0"})
	act(17, map[string]any{"op": "spawn", "name": "soh823-w3"})
	act(18, map[string]any{"op": "arm", "names": []string{"soh823-w3"}})
	if m.firedCarries != 1 {
		t.Fatalf("the second re-arm counted %d fired carries, want exactly one for the trial", m.firedCarries)
	}
	h.closeTrial()
}

// TestSystemCrossCarryPlantsTheBug checks the planted bug: the observe adds
// exactly one agent of another caller's fired wake to this caller's first
// carried list (name order), deterministically; a trial with no foreign
// fired wake, or with no record of this caller's, gains nothing.
func TestSystemCrossCarryPlantsTheBug(t *testing.T) {
	m := newSystemModel(newWakeModel(), "", "")
	m.wake.wakes = []wakeRec{
		{Name: "wake-a", Agents: []string{"w1", "w2"}, Owner: callerTerminal, Carried: []string{"w1"}},
		{Name: "wake-b", Agents: []string{"w3"}, Owner: wakeOtherCaller},
	}
	m.fired = []systemFiredWake{{Name: "wake-b-fired", Owner: wakeOtherCaller, Agents: []string{"w9", "w8"}}}
	snap := &wakeSnap{Wakes: []wakeSnapRec{
		{Name: "wake-a", Agents: []string{"w1", "w2"}, Owner: callerTerminal, Carried: []string{"w1"}},
		{Name: "wake-b", Agents: []string{"w3"}, Owner: wakeOtherCaller},
	}}
	applyCrossCarry(snap, m)
	if !slices.Equal(snap.Wakes[0].Carried, []string{"w1", "w9"}) {
		t.Fatalf("the bug carried %v on wake-a, want [w1 w9] (the foreign fired agent added)", snap.Wakes[0].Carried)
	}
	if len(snap.Wakes[1].Carried) != 0 {
		t.Fatalf("the bug touched wake-b: %v", snap.Wakes[1].Carried)
	}
	// The same facts add the same agent.
	again := &wakeSnap{Wakes: []wakeSnapRec{
		{Name: "wake-a", Agents: []string{"w1", "w2"}, Owner: callerTerminal, Carried: []string{"w1"}},
		{Name: "wake-b", Agents: []string{"w3"}, Owner: wakeOtherCaller},
	}}
	applyCrossCarry(again, m)
	if !slices.Equal(again.Wakes[0].Carried, snap.Wakes[0].Carried) {
		t.Fatalf("two runs added differently: %v vs %v", again.Wakes[0].Carried, snap.Wakes[0].Carried)
	}
	// An agent the list already holds is not added twice: the next foreign
	// agent goes in instead.
	m.fired = []systemFiredWake{{Name: "wake-b-fired", Owner: wakeOtherCaller, Agents: []string{"w1", "w8"}}}
	holds := &wakeSnap{Wakes: []wakeSnapRec{
		{Name: "wake-a", Agents: []string{"w1", "w2"}, Owner: callerTerminal, Carried: []string{"w1"}},
	}}
	applyCrossCarry(holds, m)
	if !slices.Equal(holds.Wakes[0].Carried, []string{"w1", "w8"}) {
		t.Fatalf("the bug carried %v, want the held w1 skipped for w8", holds.Wakes[0].Carried)
	}
	// No foreign fired wake: nothing is added.
	noForeign := newSystemModel(newWakeModel(), "", "")
	noForeign.wake.wakes = m.wake.wakes
	plain := &wakeSnap{Wakes: []wakeSnapRec{
		{Name: "wake-a", Agents: []string{"w1", "w2"}, Owner: callerTerminal, Carried: []string{"w1"}},
	}}
	applyCrossCarry(plain, noForeign)
	if !slices.Equal(plain.Wakes[0].Carried, []string{"w1"}) {
		t.Fatalf("the carried-free snapshot changed: %v", plain.Wakes[0].Carried)
	}
	// No record of this caller's: nothing to add to.
	noMine := &wakeSnap{Wakes: []wakeSnapRec{
		{Name: "wake-b", Agents: []string{"w3"}, Owner: wakeOtherCaller},
	}}
	applyCrossCarry(noMine, m)
	if len(noMine.Wakes[0].Carried) != 0 {
		t.Fatalf("the foreign-only snapshot changed: %v", noMine.Wakes[0].Carried)
	}
}

// ---------------------------------------------------------------------------------------------
// The guard's and the observe's readers over the real state.

// TestSystemGuardReadsOtherLiveSet holds the ownership guard's readers: the
// other caller's live set is its roster rows and the core's live records
// parented to it — ownership by recorded caller address, never by name (a
// same-named record of this caller is not the other's).
func TestSystemGuardReadsOtherLiveSet(t *testing.T) {
	tr, m := systemTrial(t)
	sessB := filepath.Join(m.callers[1].stateDir, "tear-fake-session")
	if err := os.MkdirAll(sessB, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sessB, "agents.tsv"), []byte("w0-2\trow\nw1\trow\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	writeCoreRec(t, tr.coreDir, "wake-b", "live")
	data, _ := json.Marshal(map[string]any{"name": "wake-b", "state": "live", "parent": wakeOtherCaller, "pid": 4242})
	if err := os.WriteFile(filepath.Join(tr.coreDir, "terminals", "wake-b.json"), data, 0o600); err != nil {
		t.Fatal(err)
	}
	// A same-named record of A's own is not B's.
	data, _ = json.Marshal(map[string]any{"name": "wake-b", "state": "live", "parent": callerTerminal, "pid": 4243})
	if err := os.WriteFile(filepath.Join(tr.coreDir, "terminals", "wake-a.json"), data, 0o600); err != nil {
		t.Fatal(err)
	}
	workers, wakes := tr.otherLiveSet(callerTerminal)
	if !slices.Equal(workers, []string{"w0-2", "w1"}) {
		t.Fatalf("other workers = %v, want B's roster rows", workers)
	}
	if !slices.Equal(wakes, []string{"wake-b"}) {
		t.Fatalf("other wake children = %v, want only the record parented to B", wakes)
	}
	// The guard around one act records both sets before and after.
	g := tr.systemGuard("release", callerTerminal, "w0", true)
	g.OtherWorkersAfter, g.OtherWakesAfter = tr.otherLiveSet(callerTerminal)
	if !slices.Equal(g.OtherWorkersBefore, g.OtherWorkersAfter) || !slices.Equal(g.OtherWakesBefore, g.OtherWakesAfter) {
		t.Fatalf("the guard read the sets differently around a quiet act: %+v", g)
	}
}

// TestSystemObserveReadsBothSessions holds the observe: both callers' roster
// rows and both sessions' wake records — each record's agents from its file
// and its owner from the wake-owners sidecar — over the one fake core.
func TestSystemObserveReadsBothSessions(t *testing.T) {
	tr, m := systemTrial(t)
	for i, c := range m.callers {
		sess := filepath.Join(c.stateDir, "tear-fake-session")
		if err := os.MkdirAll(filepath.Join(sess, "wakes"), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Join(sess, "wake-owners"), 0o700); err != nil {
			t.Fatal(err)
		}
		name := []string{"w0", "w1"}[i]
		if err := os.WriteFile(filepath.Join(sess, "agents.tsv"), []byte(name+"\trow\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		wakeName := []string{"wake-w0", "wake-w1"}[i]
		if err := os.WriteFile(filepath.Join(sess, "wakes", wakeName), []byte(name+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(sess, "wake-owners", wakeName), []byte(c.terminal+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	m.wake.wakes = []wakeRec{
		{Name: "wake-w0", Agents: []string{"w0"}, Owner: callerTerminal, Carried: []string{"w7"}},
		{Name: "wake-w1", Agents: []string{"w1"}, Owner: wakeOtherCaller},
	}
	snap, err := tr.systemObserve()
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(snap.Roster, []string{"w0", "w1"}) {
		t.Fatalf("roster = %v, want both sessions' rows", snap.Roster)
	}
	if len(snap.Wakes) != 2 {
		t.Fatalf("wakes = %v, want both sessions' records", snap.Wakes)
	}
	for _, rec := range snap.Wakes {
		switch rec.Name {
		case "wake-w0":
			if rec.Owner != callerTerminal || !slices.Equal(rec.Agents, []string{"w0"}) || !slices.Equal(rec.Carried, []string{"w7"}) {
				t.Fatalf("wake-w0 = %+v, want A's record with the model's carry", rec)
			}
		case "wake-w1":
			if rec.Owner != wakeOtherCaller || !slices.Equal(rec.Agents, []string{"w1"}) {
				t.Fatalf("wake-w1 = %+v, want B's record with its sidecar owner", rec)
			}
		}
	}
	// The planted bug on the observe: the first A record gains the foreign
	// fired agent (none here — nothing to add, the snapshot stays whole).
	tr.bug = systemBugName
	m.fired = []systemFiredWake{{Name: "wake-b-fired", Owner: wakeOtherCaller, Agents: []string{"w9"}}}
	planted, err := tr.systemObserve()
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(planted.Wakes[0].Carried, []string{"w7", "w9"}) {
		t.Fatalf("the planted observe carried %v, want [w7 w9]", planted.Wakes[0].Carried)
	}
	if !slices.Equal(planted.Wakes[1].Carried, snap.Wakes[1].Carried) {
		t.Fatalf("the planted observe touched B's record: %v", planted.Wakes[1].Carried)
	}
}

// ---------------------------------------------------------------------------------------------
// The choices.

// TestSystemChoicesOfferBothCallersAndPaths holds the choice offering: each
// caller gets its own actions over the shared pool (spawn what its roster does
// not hold — the name the other caller holds takes the suffix rename), the
// report/arm/settle/release paths its state opens, the re-arm over the
// caller's wakes (the carry path), --add over a watched or unwatched agent,
// and the pair --any arm over two unwatched names (the wake that fires with
// one still pending).
func TestSystemChoicesOfferBothCallersAndPaths(t *testing.T) {
	tr, m := systemTrial(t)
	// The pool's own names: A holds w0, w1 and w3 (w1 reported), B holds
	// w2, and A's wake watches w0.
	w0, w1, w2, w3 := names[0], names[1], names[2], names[3]
	m.callers[0].live = []string{w0, w1, w3}
	m.callers[1].live = []string{w2}
	m.pointered[callerTerminal] = map[string]bool{w1: true}
	m.wake.wakes = []wakeRec{{Name: "wake-" + w0, Agents: []string{w0}, Owner: callerTerminal}}
	offered := systemChoiceKeys(tr.systemChoices())
	want := []systemAction{
		// A's spawns: the names its roster does not hold.
		{Op: "spawn", Name: w2},
		// B's spawns, including the name A holds (the suffix rename).
		{Op: "spawn", Name: w0, Other: true},
		{Op: "spawn", Name: w3, Other: true},
		// A's watched, unreported w0: report, --add, the re-arm over it
		// (it replaces that wake; nothing else pending carries), releases.
		{Op: "report", Name: w0},
		{Op: "arm", Names: []string{w0}, Add: true},
		{Op: "arm", Names: []string{w0}},
		{Op: "release", Name: w0},
		{Op: "release", Name: w0, Close: true},
		// A's reported w1: settle, the already-complete arm path, releases.
		{Op: "settle", Name: w1},
		{Op: "arm", Names: []string{w1}, Any: true},
		{Op: "release", Name: w1, Close: true},
		// A's unwatched w3: report, the --any arm, the re-arm (A holds a
		// wake), --add, releases.
		{Op: "report", Name: w3},
		{Op: "arm", Names: []string{w3}, Any: true},
		{Op: "arm", Names: []string{w3}},
		{Op: "arm", Names: []string{w3}, Add: true},
		{Op: "release", Name: w3},
		// B's w2: report, the --any arm, --add, releases — and no re-arm
		// (B holds no wake, fired or live).
		{Op: "report", Name: w2, Other: true},
		{Op: "arm", Names: []string{w2}, Any: true, Other: true},
		{Op: "arm", Names: []string{w2}, Add: true, Other: true},
		{Op: "release", Name: w2, Other: true},
		{Op: "release", Name: w2, Close: true, Other: true},
	}
	for _, w := range want {
		if !offered[systemActionKey(w)] {
			t.Fatalf("the choices do not offer %s", systemActionKey(w))
		}
	}
	// The refusals: no spawn over a held name, no re-arm for B (it holds no
	// wake, fired or live), no report over the reported w1.
	for _, unwanted := range []systemAction{
		{Op: "spawn", Name: w0},
		{Op: "spawn", Name: w2, Other: true},
		{Op: "arm", Names: []string{w2}, Other: true},
		{Op: "report", Name: w1},
	} {
		if offered[systemActionKey(unwanted)] {
			t.Fatalf("the choices offer %s, which the state does not open", systemActionKey(unwanted))
		}
	}
	// The pair --any arm: A's two unwatched, unreported names — with the
	// wake gone, w0 joins w3 and the pair opens.
	m.wake.wakes = nil
	offered = systemChoiceKeys(tr.systemChoices())
	if !offered[systemActionKey(systemAction{Op: "arm", Names: []string{w0, w3}, Any: true})] {
		t.Fatal("the choices do not offer the pair --any arm over A's two unwatched names")
	}
}

// systemChoiceKeys names the choices one canonical key per action.
func systemChoiceKeys(choices []any) map[string]bool {
	out := map[string]bool{}
	for _, item := range choices {
		action := item.(map[string]any)["action"].(map[string]any)
		var a systemAction
		data, err := json.Marshal(action)
		if err != nil {
			panic(err)
		}
		if err := json.Unmarshal(data, &a); err != nil {
			panic(err)
		}
		out[systemActionKey(a)] = true
	}
	return out
}

// systemActionKey is one action's canonical key.
func systemActionKey(a systemAction) string {
	names := strings.Join(a.Names, ",")
	return strings.Join([]string{a.Op, a.Name, names, boolKey(a.Any), boolKey(a.Add), boolKey(a.Close), boolKey(a.Other)}, "|")
}

func boolKey(b bool) string {
	if b {
		return "1"
	}
	return "0"
}

// TestSystemSpawnFailureIsPlainAssertion holds F1.6: a system spawn that
// exits nonzero is a plain named assertion through the real handler path —
// a failed spawn adds no roster row and the roster-diff record would simply
// hold nothing, vacuously green. Exit 0 stays OK.
func TestSystemSpawnFailureIsPlainAssertion(t *testing.T) {
	busy := "{\"status\":\"busy\",\"lane\":\"build\",\"name\":\"soh823-w0\"}\n"
	for _, tc := range []struct {
		code    int
		out     string
		want    string
		refused bool
	}{{1, "fake-soho-refusing\n", "act-spawn-failed", false}, {10, busy, "", true}, {0, "fake-soho-refusing\n", "", false}} {
		h := fakeSohoHostOut(t, tc.code, tc.out)
		if _, err := h.handle(Request{ID: 1, Op: "open", Raw: map[string]json.RawMessage{
			"test": json.RawMessage(`"system"`),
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
			if !reply.OK {
				t.Fatalf("lane-full spawn = %+v, want the expected OK reply", reply.Error)
			}
		default:
			if !reply.OK {
				t.Fatalf("exit 0 spawn = %+v, want OK", reply.Error)
			}
		}
		h.closeTrial()
	}
}

// TestSystemReleaseFailureContract holds F1.7: a system release that exits
// nonzero is a plain named assertion, with the product's working refusal of
// the closing form (exit 3, internal/cli/release.go:359-364) the one expected
// reply: the name stays live and the guard's other-worker set unchanged,
// which owned-close-only checks.
func TestSystemReleaseFailureContract(t *testing.T) {
	for _, tc := range []struct {
		close   bool
		code    int
		ok      bool
		refused bool
	}{{true, 3, true, true}, {false, 4, false, false}, {true, 0, true, false}} {
		h := fakeSohoHost(t, tc.code)
		if _, err := h.handle(Request{ID: 1, Op: "open", Raw: map[string]json.RawMessage{
			"test": json.RawMessage(`"system"`),
		}}); err != nil {
			t.Fatal(err)
		}
		h.trial.system.callers[0].live = []string{"soh823-w0"}
		action, _ := json.Marshal(map[string]any{"op": "release", "name": "soh823-w0", "close": tc.close})
		reply, _ := h.handle(Request{ID: 2, Op: "act", Raw: map[string]json.RawMessage{
			"node":   json.RawMessage(`"soho"`),
			"action": action,
		}})
		caller := h.trial.system.callers[0]
		if tc.ok {
			if !reply.OK {
				t.Fatalf("release close=%v exit %d = %+v, want OK", tc.close, tc.code, reply.Error)
			}
			if tc.refused && !slices.Contains(caller.live, "soh823-w0") {
				t.Fatal("the expected working refusal released the name")
			}
			if !tc.refused && slices.Contains(caller.live, "soh823-w0") {
				t.Fatalf("exit 0 release left the name live: %v", caller.live)
			}
		} else if reply.OK || reply.Error == nil || reply.Error.Failure == nil || reply.Error.Failure.Name != "act-release-failed" {
			t.Fatalf("release close=%v exit %d = %+v, want the act-release-failed assertion", tc.close, tc.code, reply)
		}
		h.closeTrial()
	}
}

// ---------------------------------------------------------------------------------------------
// SOH-872 and SOH-876 through the real handlers.

// systemE2EHost builds the host the end-to-end model tests drive (the same
// shape TestSystemReArmNotRetiredByOldCloseE2E uses) and opens a system
// trial; the trial is closed with the test.
func systemE2EHost(t *testing.T) (*host, *systemModel) {
	t.Helper()
	root, err := repoRoot()
	if err != nil {
		t.Fatal(err)
	}
	h := &host{root: root, tmp: t.TempDir()}
	if err := h.build(); err != nil {
		t.Fatalf("build: %v", err)
	}
	theHost = h
	t.Cleanup(func() { h.closeTrial() })
	if reply, err := h.handle(Request{ID: 1, Op: "open", Raw: map[string]json.RawMessage{"test": json.RawMessage(`"system"`)}}); err != nil || !reply.OK {
		t.Fatalf("open: %v %+v", err, reply)
	}
	return h, h.trial.system
}

// systemE2EAct runs one action through the act handler.
func systemE2EAct(t *testing.T, h *host, id int, action map[string]any) {
	t.Helper()
	data, err := json.Marshal(action)
	if err != nil {
		t.Fatal(err)
	}
	reply, err := h.handle(Request{ID: id, Op: "act", Raw: map[string]json.RawMessage{"action": json.RawMessage(data)}})
	if err != nil {
		t.Fatalf("act %v: %v", action, err)
	}
	if !reply.OK {
		t.Fatalf("act %v refused: %+v", action, reply.Error)
	}
}

// TestSystemArmTakesFreeSuffixOverOtherCaller is SOH-876's named test through
// the real arm handler: another caller holds `wake-<agent>` live, and the
// model expects `armed` on `wake-<agent>-2` — the first free name of the
// suffix walk — instead of the old already-armed answer, and the other
// caller's child stays untouched (owned-close-only). A mutant restoring the
// old expectation (the base name, or already-armed) fails this test: the
// arm's name no longer matches the expectation the check holds.
func TestSystemArmTakesFreeSuffixOverOtherCaller(t *testing.T) {
	h, m := systemE2EHost(t)
	systemE2EAct(t, h, 10, map[string]any{"op": "spawn", "name": names[0]})
	systemE2EAct(t, h, 11, map[string]any{"op": "spawn", "name": names[1], "other": true})
	// The other caller holds the derived name with a live child: the core
	// record and its session's wake record, constructed the way the handoff
	// window leaves it (the old child's gone end still landing). The holder
	// never ends here, so the arm's bounded name wait runs its full bound —
	// the expectation reads the held name either way.
	base := "wake-" + names[0]
	writeCoreRecParented(t, h.trial.coreDir, base, "live", wakeOtherCaller)
	sessB, err := sessDirUnder(m.callers[1].stateDir)
	if err != nil || sessB == "" {
		t.Fatalf("the second caller's session: %q %v", sessB, err)
	}
	if err := os.MkdirAll(filepath.Join(sessB, "wakes"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(sessB, "wake-owners"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sessB, "wakes", base), []byte(names[0]+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sessB, "wake-owners", base), []byte(wakeOtherCaller+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	m.wake.wakes = append(m.wake.wakes, wakeRec{Name: base, Agents: []string{names[0]}, Owner: wakeOtherCaller})
	// A arms over its own agent: the derived name is the other's, live.
	systemE2EAct(t, h, 12, map[string]any{"op": "arm", "names": []string{names[0]}})
	if len(m.wake.events) == 0 {
		t.Fatal("the arm recorded no event")
	}
	ev := m.wake.events[len(m.wake.events)-1]
	if ev.Kind != "armed" {
		t.Fatalf("the arm answered %q, want armed on the free suffix", ev.Kind)
	}
	if ev.Name != base+"-2" || ev.ExpectName != base+"-2" {
		t.Fatalf("the arm landed on %q (expected %q), want %q — the free suffix over the other caller's live child", ev.Name, ev.ExpectName, base+"-2")
	}
	// The other caller's child is untouched: the guard around the arm holds
	// its live set, the holder among it.
	if len(m.guards) == 0 {
		t.Fatal("the arm recorded no guard")
	}
	g := m.guards[len(m.guards)-1]
	if !slices.Contains(g.OtherWakesBefore, base) || !slices.Contains(g.OtherWakesAfter, base) {
		t.Fatalf("the arm changed the other caller's live set: %v became %v", g.OtherWakesBefore, g.OtherWakesAfter)
	}
	if reply, err := h.handle(Request{ID: 13, Op: "settle", Raw: map[string]json.RawMessage{}}); err != nil || !reply.OK {
		t.Fatalf("settle: %v %+v", err, reply)
	}
	if reply, err := h.handle(Request{ID: 14, Op: "check", Raw: map[string]json.RawMessage{}}); err != nil || !reply.OK {
		t.Fatalf("check after the suffixed arm refused: %+v", reply.Error)
	}
}

// TestSystemArmWaitsForPendingEndBeforeGuard is SOH-872's reproduction of
// the owned-close-only flake: the other caller's wake child ends on a report
// whose bounded end wait gave up (the end still landing), and this caller's
// next act opens its guard window on the child mid-transition — the child
// vanishes on its own inside the window and owned-close-only reads it as the
// act ending it. The start-of-act quiescence settles the end first, so the
// guard's before-read already excludes the finished child. Before the fix the
// before-read holds the live (pending) child and this test fails.
func TestSystemArmWaitsForPendingEndBeforeGuard(t *testing.T) {
	h, m := systemE2EHost(t)
	systemE2EAct(t, h, 10, map[string]any{"op": "spawn", "name": names[0]})
	systemE2EAct(t, h, 11, map[string]any{"op": "spawn", "name": names[1], "other": true})
	systemE2EAct(t, h, 12, map[string]any{"op": "arm", "names": []string{names[1]}, "other": true})
	wakeName := "wake-" + names[1]
	if rec, ok := coreRecordOf(h.trial.coreDir, wakeName); !ok || rec.State != "live" {
		t.Fatalf("the other caller's wake record = %+v ok=%v, want live", rec, ok)
	}
	// The other caller's report lands without the model's bounded wait — the
	// shape an expired end wait leaves: the pointer is in place, the child's
	// end still landing (its poll runs up to half a second out).
	sessB, err := sessDirUnder(m.callers[1].stateDir)
	if err != nil || sessB == "" {
		t.Fatalf("the second caller's session: %q %v", sessB, err)
	}
	repDir := filepath.Join(sessB, "reports", names[1])
	if err := os.MkdirAll(repDir, 0o700); err != nil {
		t.Fatal(err)
	}
	report := filepath.Join(repDir, "report.md")
	if err := os.WriteFile(report, []byte("# report\n\n<!-- soho:report-complete -->\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sessB, "last-report-"+names[1]), []byte(report+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if m.reported[wakeOtherCaller] == nil {
		m.reported[wakeOtherCaller] = map[string]bool{}
	}
	if m.pointered[wakeOtherCaller] == nil {
		m.pointered[wakeOtherCaller] = map[string]bool{}
	}
	m.reported[wakeOtherCaller][names[1]] = true
	m.pointered[wakeOtherCaller][names[1]] = true
	// This caller's act now: its guard window must open on settled records.
	systemE2EAct(t, h, 13, map[string]any{"op": "arm", "names": []string{names[0]}})
	if len(m.guards) == 0 {
		t.Fatal("the arm recorded no guard")
	}
	g := m.guards[len(m.guards)-1]
	if slices.Contains(g.OtherWakesBefore, wakeName) {
		t.Fatalf("the guard window opened on the other caller's child mid-transition: before %v", g.OtherWakesBefore)
	}
	if reply, err := h.handle(Request{ID: 14, Op: "settle", Raw: map[string]json.RawMessage{}}); err != nil || !reply.OK {
		t.Fatalf("settle: %v %+v", err, reply)
	}
	if reply, err := h.handle(Request{ID: 15, Op: "check", Raw: map[string]json.RawMessage{}}); err != nil || !reply.OK {
		t.Fatalf("check after the quiesced arm refused: %+v", reply.Error)
	}
}

// A child that starts after the release took the row ends with another line.
func TestWakeGoneObservationsOfALateChild(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "terminals"), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		line string
		want bool
	}{
		{"soho: agent 'w0' is not in the roster (state dir: /x)", true},
		{`{"agent":"w0","status":"gone"}`, true},
		{"soho: agent 'w9' is not in the roster (state dir: /x)", false},
		{"soho: warning: agent 'w0' is not in the roster (state dir: /x)", false},
		{"soho: agent 'w0' is busy", false},
	} {
		if err := os.WriteFile(filepath.Join(dir, "terminals", "wake-w0.out"), []byte(tc.line+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if got := wakeGoneObservations(dir, wakeRec{Name: "wake-w0", Agents: []string{"w0"}}, true)["w0"]; got != tc.want {
			t.Errorf("%s: gone=%v, want %v", tc.line, got, tc.want)
		}
	}
}

// TestSystemClosedReleaseEndsWatchers holds SOH-872's gone end end to end on
// the system trial, where the spawn registration makes the gone observation
// real: the closing release of a watched agent ends its wake child on the
// gone observation; the release act waits, bounded, for the ends, the guard
// on file retires them the same act, and the check holds — the finished
// child's end is the child's own gone observation (the attribution the check
// reads when an end lands between the observe and the check), not a missing
// report.
func TestSystemClosedReleaseEndsWatchers(t *testing.T) {
	h, m := systemE2EHost(t)
	systemE2EAct(t, h, 10, map[string]any{"op": "spawn", "name": names[0]})
	systemE2EAct(t, h, 11, map[string]any{"op": "arm", "names": []string{names[0]}})
	wakeName := "wake-" + names[0]
	if rec, ok := coreRecordOf(h.trial.coreDir, wakeName); !ok || rec.State != "live" {
		t.Fatalf("the armed wake's record = %+v ok=%v, want live", rec, ok)
	}
	systemE2EAct(t, h, 12, map[string]any{"op": "release", "name": names[0], "close": true})
	// The act returned with the gone end landed and retired: the record is
	// finished with its note, and the model dropped the wake (the record
	// stays in the session until the owner's next arm).
	rec, ok := coreRecordOf(h.trial.coreDir, wakeName)
	if !ok || rec.State != "finished" {
		t.Fatalf("the release act returned with the gone end pending: record = %+v ok=%v, want finished", rec, ok)
	}
	if !noteExists(h.trial.coreDir, wakeName) {
		t.Fatal("the finished wake left no exit note")
	}
	if len(m.wake.wakes) != 0 || !m.retired[retiredKey(callerTerminal, wakeName)] {
		t.Fatalf("the gone-ended wake was not retired: wakes=%+v retired=%v", m.wake.wakes, m.retired)
	}
	if len(wakeGoneObservations(h.trial.coreDir, wakeRec{Name: wakeName, Agents: []string{names[0]}}, true)) == 0 {
		t.Fatal("the child's output carries no gone observation")
	}
	if reply, err := h.handle(Request{ID: 13, Op: "settle", Raw: map[string]json.RawMessage{}}); err != nil || !reply.OK {
		t.Fatalf("settle: %v %+v", err, reply)
	}
	if reply, err := h.handle(Request{ID: 14, Op: "check", Raw: map[string]json.RawMessage{}}); err != nil || !reply.OK {
		t.Fatalf("check after the closing release refused: %+v", reply.Error)
	}
}

// TestRetireGoneKeepsNonAnyWakeWithPendingPeer (SOH-880, from the PR #911
// round-2 review probe): a non-`--any` wake watching w0 and w1 whose w1 was
// closed while w0 still works is not retired by the gone close; the
// any-control below retires the same shape when the wake is `--any`.
func TestRetireGoneKeepsNonAnyWakeWithPendingPeer(t *testing.T) {
	tr := newWaitTrial(t)
	w := wakeRec{Name: "wake-x", Agents: []string{"w0", "w1"}, Owner: callerTerminal, Gen: 1}
	tr.wake.wakes = []wakeRec{w}
	tr.system.wakeArmed[retiredKey(callerTerminal, "wake-x")] = 1
	tr.system.guards = []systemGuardEvent{{Op: "release", Owner: callerTerminal, Name: "w1", Close: true, Exit: 0, At: 2}}
	writeCoreRecParented(t, tr.coreDir, "wake-x", "finished", callerTerminal)
	if err := os.MkdirAll(filepath.Join(tr.coreDir, "notes"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(tr.coreDir, "notes", "wake-x.note"), []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	tr.retireGone()
	if len(tr.wake.wakes) != 1 {
		t.Fatalf("retireGone dropped a non-any wake whose peer is still pending: %+v", tr.wake.wakes)
	}
}

func TestRetireGoneRetiresAnyWakeOnOneClosedAgent(t *testing.T) {
	tr := newWaitTrial(t)
	w := wakeRec{Name: "wake-x", Agents: []string{"w0", "w1"}, Owner: callerTerminal, Gen: 1, Any: true}
	tr.wake.wakes = []wakeRec{w}
	tr.system.wakeArmed[retiredKey(callerTerminal, "wake-x")] = 1
	tr.system.guards = []systemGuardEvent{{Op: "release", Owner: callerTerminal, Name: "w1", Close: true, Exit: 0, At: 2}}
	writeCoreRecParented(t, tr.coreDir, "wake-x", "finished", callerTerminal)
	if err := os.MkdirAll(filepath.Join(tr.coreDir, "notes"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(tr.coreDir, "notes", "wake-x.note"), []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	tr.retireGone()
	if len(tr.wake.wakes) != 0 {
		t.Fatalf("retireGone kept an --any wake that one closed agent ended: %+v", tr.wake.wakes)
	}
}
