// The system model test (SOH-823 stage 4): two orchestrators — two caller
// terminals, each with its own soho session state — interleaving work on one
// project and one fake core, modelled through the real soho binary.
//
// The two callers are the identities the wake model already carries: this
// trial's callerTerminal ("tear-host-terminal") and wakeOtherCaller
// ("tear-host-terminal-2"). Every action names the caller that runs it
// (the Other flag arms the second one): spawn a worker, release (plain and
// --close), arm a wake (plain, --any and --add), a worker reports done, a
// foreground settle (`soho wait <agent>`), and the wake child's fire (its
// watched agent settles) followed by the same caller's next plain --wake.
//
// One project, two session state dirs: each caller's soho runs resolve their
// own SOHO_STATE_DIR under the trial directory (roster, wakes/ records, owner
// sidecars and report pointers per caller — the state each orchestrator owns),
// over the one shared fake core (the terminal names and the wake children).
// The invariants are the ones docs/formal/README.md maps to the code, checked
// at every quiet step, both directions, against the real state soho writes
// and the fake core's records:
//
//   - UniqueLiveRoster (docs/formal/README.md, startHcAgentUsingServices and
//     RosterAppend): no live worker name is held twice across the two
//     sessions and the core — a second caller spawning a taken name meets
//     the core's name_taken conflict and moves to the next free suffix, so
//     the roster never holds the name twice;
//   - OwnedCloseOnly (internal/cli/release.go, cmdReleaseWithExpectedRow): a
//     caller's release, --close or wake re-arm never ends, removes or
//     replaces the other caller's worker or wake child — every arm and
//     release guards the other caller's live set (roster row and live wake
//     children, read from the state and the core around the act) and the
//     check holds it unchanged;
//   - the SOH-814 fired-record carry (internal/wait/wake.go, cmdWake's carry
//     and stopPreviousWakes' fired path): after a caller's wake fired with
//     agents still pending, that caller's next plain --wake carries those
//     still-rostered pending agents in recorded order; it never carries
//     agents from the other caller's fired wake (the owner sidecar gates the
//     carry), and --add carries nothing;
//   - the wake invariants of the wake test (records, replaced/carried
//     accuracy, one live wake per agent, child ends, settle completes).
//
// The cross-caller `wake-<agent>` name collision follows the product's
// free-suffix rule (SOH-852, internal/wait/wake.go wakeChildArm): another
// caller's live child of the derived name never blocks this caller's arm —
// the child goes under the next free suffix (`wake-<agent>-2`, …), the
// arming line names it, and the model expects that name from the core's live
// records before the run; `already-armed` stays the answer of this caller's
// own recorded live wake. The model never stops, reads or writes the other
// caller's terminal.
//
// The planted bug "cross-carry": the observe adds one agent of the other
// caller's fired wake to one of this caller's carried lists, so the carried
// invariant fails and Tear finds, shrinks and replays it with a tpbt1_
// token. A trial with no other-caller fired wake loses nothing.
package main

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"
)

const (
	// systemTestID is the system model test's identity in tear's report.
	systemTestID = "system"
	// systemBugName is the system test's planted bug: the observe adds one
	// agent of the other caller's fired wake to a carried list.
	systemBugName = "cross-carry"
	// systemMaxSteps bounds one system trial.
	systemMaxSteps = 20
)

// systemCaller is one orchestrator of the trial: its terminal identity, the
// session state dir its soho runs resolve, and the roster it holds.
type systemCaller struct {
	terminal string
	stateDir string
	live     []string
	released []string
}

// systemFiredWake is one wake whose child ended (the core no longer reports
// its record live): the model keeps it after the wake records' own
// reconciliation drops it, so the fired carry and the planted bug read the
// fired wake's agents and owner later.
type systemFiredWake struct {
	Name   string
	Owner  string
	Agents []string
	// Gen stamps the wake generation the record belongs to — the act number
	// of its arm (wakeArmed): a re-arm of the same wake name is a new
	// generation whose agents replace the old record's, never inherit them
	// (SOH-855).
	Gen int
}

// systemGuardEvent is one mutating act (arm or release) with the other
// caller's live set read around it: its roster rows and its live wake
// children (the fake core's records parented to it). OwnedCloseOnly holds
// both sets unchanged by the act.
type systemGuardEvent struct {
	Op    string // arm | release
	Owner string
	Name  string
	Close bool
	Exit  int
	// At is the act number the guard was read in (the model's act count):
	// a close justifies retiring a wake only after the wake's own arm —
	// an earlier generation's close never reaches a re-armed wake.
	At                 int
	OtherWorkersBefore []string
	OtherWorkersAfter  []string
	OtherWakesBefore   []string
	OtherWakesAfter    []string
}

// systemSettleEvent is one foreground settle the model ran: the caller, the
// agent and whether the wait printed its done line.
type systemSettleEvent struct {
	Owner string
	Name  string
	Done  bool
}

// systemModel is the system trial's own record over the shared wake model:
// the two callers and their rosters, the ownership guards, the settles with
// their caller, the fired-wake history and the fired-carry count. The report
// pointers and the monotonic report record key by caller: the two callers
// resolve two session state dirs, and the same name in two generations (A
// released w3, B spawned w3) is two agents — a wake child reads its own
// owner's session, so its end follows the owner's pointers alone.
type systemModel struct {
	callers [2]*systemCaller
	wake    *wakeModel
	guards  []systemGuardEvent
	settles []systemSettleEvent
	// retiredWakes holds the retired wakes aside: their records still stand
	// in the session's wakes/ until the owner's next arm, and the product's
	// carry reads them — the expectation must include their pending agents
	// exactly like the product does, while checkWake's child list (the live
	// wakes) no longer holds them.
	retiredWakes []wakeRec
	// actN counts the trial's acts; wakeArmed stamps the act number of each
	// wake name's current generation (every successful arm), so a close guard
	// belongs to exactly the generation it followed — the stale-generation
	// rule of round 2's fix.
	actN      int
	wakeArmed map[string]int
	// retired keys "owner\x00wake name": the wakes whose child ended on a
	// verified gone release (the worker's terminal closed, the record
	// finished with its note). The record stays in the session's wakes/
	// until the owner's next arm, and both the model and the observe drop
	// it from there on. The key carries the owner: the same wake name in
	// two sessions is two wakes, and a re-arm of the name lifts the key —
	// the new generation is never dropped.
	retired      map[string]bool
	fired        []systemFiredWake
	firedCarries int
	pointered    map[string]map[string]bool
	reported     map[string]map[string]bool
}

func newSystemModel(wake *wakeModel, stateDirA, stateDirB string) *systemModel {
	return &systemModel{
		callers: [2]*systemCaller{
			{terminal: callerTerminal, stateDir: stateDirA},
			{terminal: wakeOtherCaller, stateDir: stateDirB},
		},
		wake:      wake,
		pointered: map[string]map[string]bool{},
		reported:  map[string]map[string]bool{},
		retired:   map[string]bool{},
		wakeArmed: map[string]int{},
	}
}

// pointeredOf reports one caller's pointer for one agent: the report the
// caller's worker wrote in the caller's own session.
func (m *systemModel) pointeredOf(owner, agent string) bool {
	return m.pointered[owner][agent]
}

// reportedOf reports whether one caller's agent ever carried a complete
// report (monotonic: a release after the end does not un-end it).
func (m *systemModel) reportedOf(owner, agent string) bool {
	return m.reported[owner][agent]
}

// closedAgents names the wake's watched agents the owner closed-released in
// the wake's current generation (exit 0, after the arm that created it): the
// worker's terminal is gone, so the wake child's wait observes it gone. A
// close of an earlier generation never reaches this wake — a re-arm (or any
// later act of the name) stamps a newer arm number, and the old guard stays
// behind it.
func (m *systemModel) closedAgents(w wakeRec) map[string]bool {
	closed := map[string]bool{}
	armed := m.wakeArmed[retiredKey(w.Owner, w.Name)]
	for _, g := range m.guards {
		if g.Op != "release" || !g.Close || g.Exit != 0 || g.Owner != w.Owner {
			continue
		}
		if g.At <= armed {
			continue
		}
		if slices.Contains(w.Agents, g.Name) {
			closed[g.Name] = true
		}
	}
	return closed
}

// closedGeneration reports whether the wake's own generation was closed: the
// owner released one of the wake's watched agents with --close (exit 0) in an
// act after this wake's arm — the worker's terminal is gone, so the wake
// child's wait observes it gone and ends, a legitimate end (the real
// product's answer when a released worker had a watcher).
func (m *systemModel) closedGeneration(w wakeRec) bool {
	return len(m.closedAgents(w)) > 0
}

// goneEndJustified reports whether a gone observation the owner's
// current-generation close produced ends this wake's child under the
// product's termination rule: `--any` ends on the first settled watched
// agent, every other wake only when each watched agent is settled — its
// pointer in place or the close that ended it. A non-`--any` wake with a
// watched agent still working is not pending-to-end: the product keeps that
// child live, and no act waits for an end that cannot land.
func (m *systemModel) goneEndJustified(w wakeRec, view map[string]bool) bool {
	closed := m.closedAgents(w)
	if len(closed) == 0 {
		return false
	}
	return wakeEndJustified(w, func(agent string) bool {
		return view[agent] || closed[agent]
	})
}

// retiredKey is the retired map's key: the wake's owner and name.
func retiredKey(owner, name string) string { return owner + "\x00" + name }

// retireGone retires the wakes whose child ended on a verified gone release:
// the fake core holds the finished record with its exit note. The record
// stays in the session's wakes/ until the owner's next arm; the model and the
// observe both drop it, so the check holds the gone end and nothing else — a
// finished child with no verified gone release stays in the list, and
// checkWake's child-ends-when-settled fails on it. A child that has not
// ended yet stays too (the pointer is gone by then, so "live" holds).
func (t *trial) retireGone() {
	m := t.system
	if m == nil {
		return
	}
	kept := []wakeRec{}
	for _, w := range m.wake.wakes {
		if m.retired[retiredKey(w.Owner, w.Name)] {
			continue
		}
		rec, ok := coreRecordOf(t.coreDir, w.Name)
		// The same termination rule checkWake and the quiescence apply
		// (SOH-880): a non-`--any` wake whose watched peer is still working
		// is not retired by one closed agent; checkWake then judges its end.
		if !ok || rec.State != "finished" || !noteExists(t.coreDir, w.Name) || !m.goneEndJustified(w, m.pointerView(w.Owner)) {
			kept = append(kept, w)
			continue
		}
		m.retired[retiredKey(w.Owner, w.Name)] = true
		m.retiredWakes = append(m.retiredWakes, w)
	}
	m.wake.wakes = kept
}

// pointerView is one caller's pointers as the flat map a wake expectation
// reads: the acting caller's session only — the carry filter and the
// already-complete check judge by the pointers the arm's own session holds.
func (m *systemModel) pointerView(owner string) map[string]bool {
	out := map[string]bool{}
	for agent, ok := range m.pointered[owner] {
		if ok {
			out[agent] = true
		}
	}
	return out
}

// caller returns the caller with one terminal identity.
func (m *systemModel) caller(terminal string) *systemCaller {
	if m.callers[1].terminal == terminal {
		return m.callers[1]
	}
	return m.callers[0]
}

// other returns the caller that is not one terminal identity.
func (m *systemModel) other(terminal string) *systemCaller {
	if m.callers[0].terminal == terminal {
		return m.callers[1]
	}
	return m.callers[0]
}

// ownerWakes names the wakes one caller owns, in model order: the wakes in
// the model plus the caller's retired gone-end wakes — their records still
// stand in the session's wakes/ until the owner's next arm, and the
// product's carry reads them, so the expectation they feed carries their
// pending agents exactly like the product does.
func (m *systemModel) ownerWakes(owner string) []wakeRec {
	out := []wakeRec{}
	for _, w := range m.wake.wakes {
		if w.Owner == owner {
			out = append(out, w)
		}
	}
	for _, w := range m.retiredWakes {
		if w.Owner == owner {
			out = append(out, w)
		}
	}
	return out
}

// hasWakes reports whether one caller holds a wake record or a fired wake.
func (m *systemModel) hasWakes(owner string) bool {
	if len(m.ownerWakes(owner)) > 0 {
		return true
	}
	for _, f := range m.fired {
		if f.Owner == owner {
			return true
		}
	}
	return false
}

// firedPending names the agents the caller's fired wakes still watch that the
// caller's roster holds and no report closed: the pending carry a next plain
// --wake must answer with (SOH-814). The choices raise the re-arm over it.
func (m *systemModel) firedPending(owner string, c *systemCaller) []string {
	live := map[string]bool{}
	for _, n := range c.live {
		live[n] = true
	}
	out := []string{}
	for _, f := range m.fired {
		if f.Owner != owner {
			continue
		}
		for _, agent := range f.Agents {
			if live[agent] && !m.pointeredOf(owner, agent) && !slices.Contains(out, agent) {
				out = append(out, agent)
			}
		}
	}
	return out
}

// liveNames is the union of the two callers' rosters, spawn order.
func (m *systemModel) liveNames() []string {
	out := append([]string{}, m.callers[0].live...)
	return append(out, m.callers[1].live...)
}

// recordFired moves every wake whose core record is no longer live (fired or
// gone) into the fired history, once per wake: the reconciliation drops fired
// records from the wake list, and the carry and the planted bug read them
// after. The entry is keyed by the wake's generation as well as its name and
// owner (SOH-855): a re-arm of the same name is a new generation, and its
// fired record replaces the old one instead of keeping the old agents — the
// product's re-arm dropped the old session record with them.
func (m *systemModel) recordFired(coreDir string, wakes []wakeRec) {
	for _, w := range wakes {
		rec, ok := coreRecordOf(coreDir, w.Name)
		if ok && rec.State == "live" {
			continue
		}
		gen := m.wakeArmed[retiredKey(w.Owner, w.Name)]
		known := -1
		for i, f := range m.fired {
			if f.Name == w.Name && f.Owner == w.Owner {
				known = i
				break
			}
		}
		switch {
		case known < 0:
			m.fired = append(m.fired, systemFiredWake{Name: w.Name, Owner: w.Owner, Agents: slices.Clone(w.Agents), Gen: gen})
		case m.fired[known].Gen != gen:
			m.fired[known] = systemFiredWake{Name: w.Name, Owner: w.Owner, Agents: slices.Clone(w.Agents), Gen: gen}
		}
	}
}

// ---------------------------------------------------------------------------------------------
// The session readers: each caller's state dir holds its own session.

// sessDirUnder is sessDir over one state root: the session directory soho
// itself resolves under it — the one holding agents.tsv — or "" before the
// first spawn there.
func sessDirUnder(stateDir string) (string, error) {
	entries, err := os.ReadDir(stateDir)
	if err != nil {
		if os.IsNotExist(err) {
			return "", nil
		}
		return "", err
	}
	session := ""
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		candidate := filepath.Join(stateDir, e.Name(), "agents.tsv")
		if _, err := os.Stat(candidate); err == nil {
			if session != "" {
				return "", fmt.Errorf("state dir holds two session dirs (%s and %s)", session, e.Name())
			}
			session = e.Name()
		}
	}
	if session == "" {
		return "", nil
	}
	return filepath.Join(stateDir, session), nil
}

// wakesDirOrderIn is wakesDirOrder over one state root: the wake record names
// under the session's wakes/ in directory order (the order stopPreviousWakes
// reads), or nil with no session yet.
func (t *trial) wakesDirOrderIn(stateDir string) []string {
	sess, err := sessDirUnder(stateDir)
	if err != nil || sess == "" {
		return nil
	}
	f, err := os.Open(filepath.Join(sess, "wakes"))
	if err != nil {
		return nil
	}
	defer f.Close()
	entries, err := f.ReadDir(-1)
	if err != nil {
		return nil
	}
	out := []string{}
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		out = append(out, e.Name())
	}
	return out
}

// ---------------------------------------------------------------------------------------------
// The actions.

// systemAction is one system action tear selected: the op, the caller that
// runs it (Other arms the second orchestrator) and what it names.
type systemAction struct {
	Op    string   `json:"op"` // spawn | release | arm | report | settle
	Name  string   `json:"name"`
	Names []string `json:"names"`
	Any   bool     `json:"any"`
	Add   bool     `json:"add"`
	Close bool     `json:"close"`
	Other bool     `json:"other"`
}

// owner is the caller identity the action runs as.
func (a systemAction) owner() string {
	if a.Other {
		return wakeOtherCaller
	}
	return callerTerminal
}

// systemAct performs one system action against the real soho.
func (t *trial) systemAct(id int, a systemAction) (*Reply, error) {
	t.logTrialEvent("act", map[string]any{"action": a, "wakes": t.wake.wakes, "live": t.system.liveNames()})
	// Quiescence first: an end a bounded wait gave up on lands after the act
	// that triggered it returned, so the guard windows and the reconciliation
	// below read settled records — never a child mid-transition. Every
	// bounded wait the act runs shares the one act-wide deadline, so their
	// stack stays under Tear's 10 s answer bound.
	deadline := time.Now().Add(wakeActWaitBudget)
	t.waitWakeEndsQuiescent(deadline)
	t.system.recordFired(t.coreDir, t.wake.wakes)
	t.retireGone()
	t.system.actN++
	switch a.Op {
	case "spawn":
		return t.systemSpawn(id, a)
	case "release":
		return t.systemRelease(id, a, deadline)
	case "arm":
		return t.systemArm(id, a, deadline)
	case "report":
		return t.systemReport(id, a.Name, deadline)
	case "settle":
		return t.systemSettle(id, a)
	default:
		return newReply(id, nil).failDefect("unknown system action op: " + a.Op), nil
	}
}

// systemOverrides is the environment one caller's soho runs carry: its own
// session state dir and its terminal identity (the trial environment holds
// the first caller's pair; the second overrides both, never duplicating a
// key).
func systemOverrides(c *systemCaller) []string {
	overrides := []string{"SOHO_STATE_DIR=" + c.stateDir}
	if c.terminal != callerTerminal {
		overrides = append(overrides, "HC_TERMINAL_ID="+c.terminal)
	}
	return overrides
}

// systemSpawn spawns one pool worker as the caller and records the name the
// roster actually holds: a name the other caller's live worker already holds
// in the core takes the suffix rename (UniqueLiveRoster's answer), so the
// model reads the final name from the roster it finds after the run, never
// from the request.
func (t *trial) systemSpawn(id int, a systemAction) (*Reply, error) {
	c := t.system.caller(a.owner())
	if !slices.Contains(names, a.Name) {
		return newReply(id, nil).failDefect("spawn action names a worker outside the pool: " + a.Name), nil
	}
	before, err := rosterIn(c.stateDir)
	if err != nil {
		return newReply(id, nil).failDefect(err.Error()), nil
	}
	out, errs, code, err := t.sohoStreams([]string{"spawn", "implementer", "--kind", "pi", "--name", a.Name}, systemOverrides(c)...)
	if err != nil {
		return newReply(id, nil).failDefect(err.Error()), nil
	}
	// A spawn the model expects to succeed that failed is a plain
	// assertion (review F1.6): a failed spawn adds no roster row, and the
	// roster-diff record would simply hold nothing — vacuously green. The
	// lane-full refusal (exit 10 with the busy status line) is expected.
	if assertName := actSpawnVerdict(code, out); assertName != "" {
		return newReply(id, []string{nodeName}).failAssert(assertName, actFailureMessage("spawn", a.Name, code, out+errs), 0, code), nil
	}
	after, err := rosterIn(c.stateDir)
	if err != nil {
		return newReply(id, nil).failDefect(err.Error()), nil
	}
	for _, name := range systemNewNames(before, after) {
		if !slices.Contains(c.live, name) {
			c.live = append(c.live, name)
		}
	}
	return newReply(id, []string{nodeName}).okResult(actResult(code, out)), nil
}

// systemNewNames names the roster rows the run added, in roster order: the
// spawned worker under its final (possibly suffixed) name.
func systemNewNames(before, after []string) []string {
	out := []string{}
	for _, name := range after {
		if !slices.Contains(before, name) && !slices.Contains(out, name) {
			out = append(out, name)
		}
	}
	return out
}

// systemRelease runs one release form as the caller, guarding the other
// caller's live set around it (OwnedCloseOnly).
func (t *trial) systemRelease(id int, a systemAction, deadline time.Time) (*Reply, error) {
	c := t.system.caller(a.owner())
	if !slices.Contains(c.live, a.Name) {
		return newReply(id, nil).failDefect("release names a worker outside the caller's roster: " + a.Name), nil
	}
	guard := t.systemGuard("release", a.owner(), a.Name, a.Close)
	args := []string{"release", a.Name}
	if a.Close {
		args = append(args, "--close")
	}
	out, errs, code, err := t.sohoStreams(args, systemOverrides(c)...)
	if err != nil {
		return newReply(id, nil).failDefect(err.Error()), nil
	}
	// A release the model expects to succeed that failed is a plain
	// assertion (review F1.7); the product's working refusal of the
	// closing form (exit 3, internal/cli/release.go:359-364) is the one
	// expected nonzero: the name stays live and the guard's other-worker
	// set unchanged, which owned-close-only checks.
	if assertName := actReleaseVerdict(a.Close, code); assertName != "" {
		return newReply(id, []string{nodeName}).failAssert(assertName, actFailureMessage("release", a.Name, code, out+errs), 0, code), nil
	}
	if code == 0 && a.Close {
		// The closed worker is gone: every wake watching it ends on the gone
		// observation — the ones the product's termination rule ends (a
		// non-`--any` wake with a pending peer keeps its child live and is
		// never waited for). Wait for the ends — the trial's next act must
		// not race a child turning finished mid-window (the guards read both
		// sides around the act).
		t.waitGoneEnds(a.Name, deadline)
	}
	guard.OtherWorkersAfter, guard.OtherWakesAfter = t.otherLiveSet(a.owner())
	guard.Exit = code
	guard.At = t.system.actN
	t.system.guards = append(t.system.guards, guard)
	// The guard is on file: retire the gone ends it justifies now, so this
	// act's own settled records never reach the observe and check as wakes
	// whose end no report explains (the bounded wait above landed them).
	t.retireGone()
	if code == 0 {
		c.released = append(c.released, a.Name)
		c.live = slices.DeleteFunc(c.live, func(n string) bool { return n == a.Name })
		// The release dropped the agent's report pointer in the caller's own
		// session: a later spawn of the same name starts without a report,
		// never with a stale one. The monotonic "wrote a report" record stays,
		// and the other caller's pointers are the other session's business.
		if t.system.pointered[a.owner()] != nil {
			delete(t.system.pointered[a.owner()], a.Name)
		}
	}
	return newReply(id, []string{nodeName}).okResult(actResult(code, out)), nil
}

// systemArm runs `soho wait <names>... --wake` (with --any/--add as asked)
// as the caller, with the expectations the check holds computed from the
// model's own state before the run — the caller's wakes only, in the caller's
// session record order (the SOH-814 carry: live stops first, the caller's own
// fired records after, --add carries nothing).
func (t *trial) systemArm(id int, a systemAction, deadline time.Time) (*Reply, error) {
	c := t.system.caller(a.owner())
	if len(a.Names) == 0 {
		return newReply(id, nil).failDefect("arm action names no agent"), nil
	}
	for _, n := range a.Names {
		if !slices.Contains(c.live, n) {
			return newReply(id, nil).failDefect("arm action names a worker outside the caller's roster: " + n), nil
		}
	}
	ownerWakes := t.system.ownerWakes(a.owner())
	rosterBefore := slices.Clone(c.live)
	sort.Strings(rosterBefore)
	plain := wakeAction{Op: "arm", Names: a.Names, Add: a.Add}
	expectReplaced, expectCarried := t.wakeArmExpectations(plain, ownerWakes, rosterBefore, t.system.pointerView(a.owner()), t.wakesDirOrderIn(c.stateDir))
	// SOH-852: settle the final set's derived name's other-caller holder
	// before the guard and the expectation read it (the handoff window a
	// closing release leaves), then take the name the suffix walk leaves free.
	if final := t.wakeArmFinalAgents(plain, t.system.pointerView(a.owner()), expectCarried, ownerWakes); len(final) > 0 {
		t.waitWakeNameFree(wakeBaseName(final), a.owner(), deadline)
	}
	expectName := t.wakeArmNameExpectation(a.owner(), plain, t.system.pointerView(a.owner()), expectCarried, ownerWakes)
	guard := t.systemGuard("arm", a.owner(), strings.Join(a.Names, ","), false)
	args := append([]string{"wait"}, a.Names...)
	args = append(args, "--wake")
	if a.Any {
		args = append(args, "--any")
	}
	if a.Add {
		args = append(args, "--add")
	}
	args = append(args, "--timeout", fmt.Sprintf("%d", wakeArmTimeoutMs))
	out, code, err := t.sohoAs(args, systemOverrides(c)...)
	if err != nil {
		return newReply(id, nil).failDefect(err.Error()), nil
	}
	if code != 0 {
		return newReply(id, nil).failDefect(fmt.Sprintf("soho wait %v exited %d: %s", args, code, first4KiB(out))), nil
	}
	kind, name, agents, replaced, carried := parseArmOut(out)
	if kind == "" {
		// A fully covered --add answers on stderr and prints no line; a
		// plain arm always prints one, so an empty stdout without --add is a
		// defect, never a silent stand-in.
		if !a.Add {
			return newReply(id, nil).failDefect("the wake arming printed no readable line: " + first4KiB(out)), nil
		}
		kind = "covered"
	}
	event := armEvent{
		Owner: a.owner(), Requested: slices.Clone(a.Names), Kind: kind, Name: name,
		Agents: agents, Replaced: replaced, Carried: carried,
		ExpectReplaced: expectReplaced, ExpectCarried: expectCarried,
		ExpectName:    expectName,
		ReportedAtArm: t.system.pointerView(a.owner()),
	}
	t.wake.events = append(t.wake.events, event)
	guard.OtherWorkersAfter, guard.OtherWakesAfter = t.otherLiveSet(a.owner())
	guard.Exit = code
	guard.At = t.system.actN
	t.system.guards = append(t.system.guards, guard)
	// The reconciliation this caller's arm runs over the model: a plain arm
	// stops the caller's previous wakes and drops the caller's own fired
	// records (its session's product path reads and drops them), an --add
	// stops nothing but drops the caller's own fired records too, and another
	// caller's records — fired or live — live in the other session's
	// directory this arm never touches: the model keeps them, and the
	// observe keeps reporting them until their owner arms again.
	if kind == "armed" || kind == "already-armed" || kind == "covered" {
		t.wake.wakes = slices.DeleteFunc(t.wake.wakes, func(w wakeRec) bool {
			return t.systemWakeRecordDropped(w, a, kind, replaced)
		})
		if kind == "armed" {
			t.wake.wakes = append(t.wake.wakes, wakeRec{Name: name, Agents: agents, Owner: a.owner(), Any: a.Any, Carried: carried, Gen: t.system.actN})
			// The name is a new generation: a gone-end retirement of the old
			// wake never drops this record (the observe filters by the key),
			// and the old wake's carry obligation ends with its replaced
			// record — the new one is in the model.
			delete(t.system.retired, retiredKey(a.owner(), name))
			// The generation stamp: a close guard from before this arm never
			// justifies retiring this wake (round 2's stale-generation fix),
			// and the record carries it for the gone attribution's binding.
			t.system.wakeArmed[retiredKey(a.owner(), name)] = t.system.actN
		}
		// Every path past the listing drops the caller's fired records: the
		// retired gone-end wakes stand in the session's wakes/ as fired
		// records, and this arm read and dropped them — the carry they fed was
		// expected above, from the records still on disk (roster and
		// already-complete filters included), exactly as the product read them.
		t.system.retiredWakes = slices.DeleteFunc(t.system.retiredWakes, func(w wakeRec) bool {
			return w.Owner == a.owner()
		})
	}
	if kind == "armed" && !a.Add && firedCarryReached(carried, t.system.fired, a.owner()) {
		t.system.firedCarries++
		// The carry is answered (SOH-855): the fired records' obligation ends
		// with the arm that carried them, so the model consumes the matching
		// entries — a later arm carrying the same agent again rides the live
		// wake's own carry, never another fired carry. The other caller's
		// entries stay: its session's product path reads them, and this arm
		// never touched them.
		t.system.fired = consumeFiredCarry(t.system.fired, carried, a.owner())
		t.logTrialEvent("fired-carry", map[string]any{"owner": a.owner(), "carried": carried, "expect": expectCarried})
	}
	return newReply(id, []string{nodeName}).okResult(actResult(code, out)), nil
}

// consumeFiredCarry removes the owner's fired wakes the carry answered:
// every entry of the owner holding at least one agent of the carried list.
// An entry no carried agent names stands — its pending carry is still owed.
func consumeFiredCarry(fired []systemFiredWake, carried []string, owner string) []systemFiredWake {
	return slices.DeleteFunc(fired, func(f systemFiredWake) bool {
		if f.Owner != owner {
			return false
		}
		for _, agent := range carried {
			if slices.Contains(f.Agents, agent) {
				return true
			}
		}
		return false
	})
}

// systemWakeRecordDropped reports whether the reconciliation after one
// system arm drops the model's wake w: the arm replaced it, it is the acting
// caller's own fired record (the arm's session product path read and dropped
// it — the wake model's rule, scoped to the session the arm runs in), or it
// is the acting caller's and the arm ran the reconciliation (a plain arm
// stops all of the caller's live wakes). Another caller's fired record stays
// in the model: its session's wakes/ directory still holds it, and this arm
// never touched it; another caller's live wake never drops here.
func (t *trial) systemWakeRecordDropped(w wakeRec, a systemAction, kind string, replaced []string) bool {
	if slices.Contains(replaced, w.Name) {
		return true
	}
	rec, ok := coreRecordOf(t.coreDir, w.Name)
	if !ok || rec.State != "live" {
		return w.Owner == a.owner()
	}
	return !a.Add && kind != "covered" && w.Owner == a.owner()
}

// firedCarryReached reports whether one carried list holds an agent of the
// owner's own fired wakes: the SOH-814 case the trial must reach — the wake
// fired with agents still pending and the next plain --wake carried them.
func firedCarryReached(carried []string, fired []systemFiredWake, owner string) bool {
	for _, agent := range carried {
		for _, f := range fired {
			if f.Owner == owner && slices.Contains(f.Agents, agent) {
				return true
			}
		}
	}
	return false
}

// systemGuard reads the other caller's live set before one act: its roster
// rows (the state soho holds) and its live wake children (the fake core's
// records parented to it — ownership by recorded caller address, never by
// name).
func (t *trial) systemGuard(op, owner, name string, close bool) systemGuardEvent {
	g := systemGuardEvent{Op: op, Owner: owner, Name: name, Close: close}
	g.OtherWorkersBefore, g.OtherWakesBefore = t.otherLiveSet(owner)
	return g
}

// otherLiveSet reads the other caller's live set: its roster rows and its
// live wake children's names.
func (t *trial) otherLiveSet(owner string) (workers, wakes []string) {
	other := t.system.other(owner)
	roster, err := rosterIn(other.stateDir)
	if err != nil {
		roster = nil
	}
	workers = roster
	wakes = []string{}
	for _, rec := range readCoreRecords(t.coreDir) {
		if rec.State == "live" && rec.Parent == other.terminal {
			wakes = append(wakes, rec.Name)
		}
	}
	sort.Strings(workers)
	sort.Strings(wakes)
	return workers, wakes
}

// systemReport writes one worker's report the way its owner caller's worker
// does — the report file and the last-report pointer under that caller's
// session state dir — and then waits, bounded, for the wake children its
// settlement should end (either caller's: the fake core and the pointers are
// shared facts).
func (t *trial) systemReport(id int, name string, deadline time.Time) (*Reply, error) {
	c := t.system.ownerOf(name)
	if c == nil {
		return newReply(id, nil).failDefect("report names a worker no caller holds: " + name), nil
	}
	if !t.system.pointeredOf(c.terminal, name) {
		sess, err := sessDirUnder(c.stateDir)
		if err != nil {
			return newReply(id, nil).failDefect(err.Error()), nil
		}
		if sess == "" {
			return newReply(id, nil).failDefect("report before any spawn: the session state dir does not exist yet"), nil
		}
		repDir := filepath.Join(sess, "reports", name)
		if err := os.MkdirAll(repDir, 0o700); err != nil {
			return newReply(id, nil).failDefect(err.Error()), nil
		}
		report := filepath.Join(repDir, "report.md")
		body := "# " + name + " report\n\n## Files changed\n\n- fixture report of the SOH-823 system model trial.\n\n<!-- soho:report-complete -->\n"
		if err := os.WriteFile(report, []byte(body), 0o600); err != nil {
			return newReply(id, nil).failDefect(err.Error()), nil
		}
		if err := os.WriteFile(filepath.Join(sess, "last-report-"+name), []byte(report+"\n"), 0o600); err != nil {
			return newReply(id, nil).failDefect(err.Error()), nil
		}
		if t.system.reported[c.terminal] == nil {
			t.system.reported[c.terminal] = map[string]bool{}
		}
		if t.system.pointered[c.terminal] == nil {
			t.system.pointered[c.terminal] = map[string]bool{}
		}
		t.system.reported[c.terminal][name] = true
		t.system.pointered[c.terminal][name] = true
	}
	t.waitWakeChildrenEnd(deadline)
	t.system.recordFired(t.coreDir, t.wake.wakes)
	return newReply(id, []string{nodeName}).okResult(map[string]any{"reported": name}), nil
}

// ownerOf names the caller whose roster holds one agent.
func (m *systemModel) ownerOf(agent string) *systemCaller {
	for _, c := range m.callers {
		if slices.Contains(c.live, agent) {
			return c
		}
	}
	return nil
}

// systemSettle runs the foreground `soho wait <name>` as the caller that
// holds the agent and records whether it printed its done line.
func (t *trial) systemSettle(id int, a systemAction) (*Reply, error) {
	c := t.system.caller(a.owner())
	if !slices.Contains(c.live, a.Name) {
		return newReply(id, nil).failDefect("settle names a worker outside the caller's roster: " + a.Name), nil
	}
	args := []string{"wait", a.Name, "--timeout", fmt.Sprintf("%d", wakeSettleTimeoutMs)}
	out, code, err := t.sohoAs(args, systemOverrides(c)...)
	if err != nil {
		return newReply(id, nil).failDefect(err.Error()), nil
	}
	if code != 0 && code != hardVerifyExit {
		return newReply(id, nil).failDefect(fmt.Sprintf("soho wait %s exited %d: %s", a.Name, code, first4KiB(out))), nil
	}
	done, _, status := parseWaitLine(out, a.Name)
	if code == hardVerifyExit && !done {
		return newReply(id, nil).failDefect(fmt.Sprintf("soho wait %s exited %d without a done line: %s", a.Name, code, first4KiB(out))), nil
	}
	t.wake.settles = append(t.wake.settles, settleEvent{Name: a.Name, Done: done})
	t.system.settles = append(t.system.settles, systemSettleEvent{Owner: a.owner(), Name: a.Name, Done: done})
	return newReply(id, []string{nodeName}).okResult(map[string]any{"exit": code, "status": status}), nil
}

// ---------------------------------------------------------------------------------------------
// The choices.

// systemChoices offers, for each caller, the state-aware action set over the
// shared pool: spawn what the caller's roster does not hold (a name the other
// caller's live worker holds in the core takes the suffix rename — F1.1),
// report and arm what is up, re-arm over the caller's wakes (the carry path,
// plain and --any), add to a watched agent, settle what reported, and release
// in the plain and --close forms. The order is the pool's then the callers',
// so the same quiet state always offers the same choices.
func (t *trial) systemChoices() []any {
	m := t.system
	choices := []any{}
	watchedBy := map[string][]string{}
	for _, w := range m.wake.wakes {
		for _, agent := range w.Agents {
			watchedBy[agent] = append(watchedBy[agent], w.Owner)
		}
	}
	for _, c := range m.callers {
		live := map[string]bool{}
		for _, n := range c.live {
			live[n] = true
		}
		firedPending := m.firedPending(c.terminal, c)
		// The fire window: a live --any wake of the caller's watching two or
		// more agents with at least one still pending — reporting a watched
		// pending agent fires the child and leaves the rest to carry.
		fireWindow := false
		for _, w := range m.ownerWakes(c.terminal) {
			if !w.Any || len(w.Agents) < 2 {
				continue
			}
			rec, ok := coreRecordOf(t.coreDir, w.Name)
			if !ok || rec.State != "live" {
				continue
			}
			for _, agent := range w.Agents {
				if live[agent] && !m.pointeredOf(c.terminal, agent) {
					fireWindow = true
				}
			}
		}
		for _, n := range names {
			if !live[n] {
				// While a pending carry stands, a further name gives the
				// re-arm somewhere to lead over.
				spawnWeight := 3
				if len(firedPending) > 0 {
					spawnWeight = 6
				}
				choices = append(choices, map[string]any{"weight": spawnWeight, "action": map[string]any{"op": "spawn", "name": n, "other": c.terminal == wakeOtherCaller}})
				continue
			}
			ownerWatches := slices.Contains(watchedBy[n], c.terminal)
			if m.pointeredOf(c.terminal, n) {
				choices = append(choices, map[string]any{"weight": 2, "action": map[string]any{"op": "settle", "name": n, "other": c.terminal == wakeOtherCaller}})
				// Arming an agent whose report is complete answers
				// already-complete and arms nothing.
				choices = append(choices, map[string]any{"weight": 1, "action": map[string]any{"op": "arm", "names": []string{n}, "any": true, "other": c.terminal == wakeOtherCaller}})
			} else {
				reportWeight := 3
				switch {
				case fireWindow && ownerWatches:
					// The fire window: reporting a watched pending agent
					// fires the --any child with the rest still pending.
					reportWeight = 7
				case slices.Contains(firedPending, n):
					// The carry window stands: the pending agent stays
					// unreported while the re-arm over another name leads.
					reportWeight = 1
				}
				choices = append(choices, map[string]any{"weight": reportWeight, "action": map[string]any{"op": "report", "name": n, "other": c.terminal == wakeOtherCaller}})
				switch {
				case len(watchedBy[n]) == 0:
					choices = append(choices, map[string]any{"weight": 3, "action": map[string]any{"op": "arm", "names": []string{n}, "any": true, "other": c.terminal == wakeOtherCaller}})
				case !ownerWatches:
					// The arm of an agent another caller's wake watches:
					// the product stops nothing of the other caller's and
					// takes the next free suffix for this caller's child
					// when the wake name is taken by its live child
					// (SOH-852).
					choices = append(choices, map[string]any{"weight": 3, "action": map[string]any{"op": "arm", "names": []string{n}, "other": c.terminal == wakeOtherCaller}})
				}
				// The re-arm: a plain wake over the caller's wakes, which it
				// replaces and carries (F1.4). While the caller's fired wake
				// still watches a pending agent, the re-arm over another
				// name is the SOH-814 case the trial must reach — the next
				// plain --wake after the fire — so it leads; over the fired
				// agent itself the request covers it and nothing carries, so
				// it stays at a low weight.
				if m.hasWakes(c.terminal) {
					weight := 4
					switch {
					case slices.Contains(firedPending, n):
						weight = 1
					case len(firedPending) > 0:
						// The next plain --wake after the fire (SOH-814):
						// the re-arm over a name the fired wake does not
						// hold leads while the pending carry stands.
						weight = 12
					}
					choices = append(choices, map[string]any{"weight": weight, "action": map[string]any{"op": "arm", "names": []string{n}, "other": c.terminal == wakeOtherCaller}})
				}
				// --add: over an agent this caller watches (the covered
				// path) and over an unwatched, unreported one.
				if ownerWatches || len(watchedBy[n]) == 0 {
					choices = append(choices, map[string]any{"weight": 2, "action": map[string]any{"op": "arm", "names": []string{n}, "add": true, "other": c.terminal == wakeOtherCaller}})
				}
			}
			choices = append(choices, map[string]any{"weight": 1, "action": map[string]any{"op": "release", "name": n, "other": c.terminal == wakeOtherCaller}})
			choices = append(choices, map[string]any{"weight": 2, "action": map[string]any{"op": "release", "name": n, "close": true, "other": c.terminal == wakeOtherCaller}})
		}
		// A pair arm --any: the caller's two first unreported, unwatched
		// names — the wake that fires on the first report with the second
		// still pending (the fired-carry case). The weight leads while the
		// caller's roster holds two such names.
		unwatched := []string{}
		for _, n := range names {
			if live[n] && !m.pointeredOf(c.terminal, n) && len(watchedBy[n]) == 0 {
				unwatched = append(unwatched, n)
			}
			if len(unwatched) == 2 {
				break
			}
		}
		if len(unwatched) == 2 {
			choices = append(choices, map[string]any{"weight": 10, "action": map[string]any{"op": "arm", "names": []string{unwatched[0], unwatched[1]}, "any": true, "other": c.terminal == wakeOtherCaller}})
		}
	}
	return choices
}

// ---------------------------------------------------------------------------------------------
// The observe (settle) snapshot.

// systemObserve reads both callers' rosters and both sessions' wake records
// (one record per file under wakes/, its agents one per line, its owner the
// wake-owners sidecar) over the one fake core. No wall-clock field rides
// along, so --twice stays deterministic.
func (t *trial) systemObserve() (*wakeSnap, error) {
	t.retireGone()
	rosterA, err := rosterIn(t.stateDir)
	if err != nil {
		return nil, err
	}
	rosterB, err := rosterIn(t.system.callers[1].stateDir)
	if err != nil {
		return nil, err
	}
	snap := &wakeSnap{Roster: append(slices.Clone(rosterA), rosterB...), Wakes: []wakeSnapRec{}}
	for _, c := range t.system.callers {
		sess, err := sessDirUnder(c.stateDir)
		if err != nil {
			return nil, err
		}
		if sess == "" {
			continue
		}
		entries, err := os.ReadDir(filepath.Join(sess, "wakes"))
		if err != nil && !os.IsNotExist(err) {
			return nil, err
		}
		for _, entry := range entries {
			if entry.IsDir() {
				continue
			}
			if t.system.retired[retiredKey(c.terminal, entry.Name())] {
				// The gone-ended wake the model retired: the record stands in
				// the session until the owner's next arm, and the observe
				// drops it with the model's own list (wake-records-match
				// holds both sides). The key carries the session: another
				// caller's same-named wake is not this retirement's.
				continue
			}
			data, err := os.ReadFile(filepath.Join(sess, "wakes", entry.Name()))
			if err != nil {
				return nil, err
			}
			agents := []string{}
			for _, line := range strings.Split(string(data), "\n") {
				if line = strings.TrimRight(line, "\r"); line != "" {
					agents = append(agents, line)
				}
			}
			owner := ""
			if side, err := os.ReadFile(filepath.Join(sess, "wake-owners", entry.Name())); err == nil {
				owner = strings.TrimRight(string(side), "\n")
			}
			snap.Wakes = append(snap.Wakes, wakeSnapRec{Name: entry.Name(), Agents: agents, Owner: owner})
		}
	}
	sort.Slice(snap.Wakes, func(i, j int) bool { return snap.Wakes[i].Name < snap.Wakes[j].Name })
	// The carried agents ride from the model's arm records (the record file
	// itself keeps the baseline bytes and names no carry).
	byName := map[string]wakeRec{}
	for _, w := range t.wake.wakes {
		byName[w.Name] = w
	}
	for i := range snap.Wakes {
		if w, ok := byName[snap.Wakes[i].Name]; ok {
			snap.Wakes[i].Carried = w.Carried
		}
	}
	if t.bug == systemBugName {
		applyCrossCarry(snap, t.system)
	}
	return snap, nil
}

// applyCrossCarry plants the bug: the snapshot adds one agent of another
// caller's fired wake to one carried list — the first wake record of this
// trial's caller (name order), taking the first agent (fired order) of the
// earliest-fired foreign wake that its list does not already hold. The pick
// is deterministic, so a replay loses… gains exactly the same agent; a
// trial with no foreign fired wake, or with no record of this caller's, gains
// nothing (the drop-carry rule).
func applyCrossCarry(snap *wakeSnap, m *systemModel) {
	target := -1
	for i, rec := range snap.Wakes {
		if rec.Owner == callerTerminal {
			target = i
			break
		}
	}
	if target < 0 {
		return
	}
	held := map[string]bool{}
	for _, agent := range snap.Wakes[target].Carried {
		held[agent] = true
	}
	for _, f := range m.fired {
		if f.Owner == snap.Wakes[target].Owner {
			continue
		}
		for _, agent := range f.Agents {
			if !held[agent] {
				snap.Wakes[target].Carried = append(slices.Clone(snap.Wakes[target].Carried), agent)
				return
			}
		}
	}
}

// ---------------------------------------------------------------------------------------------
// The check.

// systemFacts is everything the system check reads: the snapshot the observe
// reported (bug included), the two callers' rosters, the model's wake record,
// the ownership guards and the fired history.
type systemFacts struct {
	Snap      *wakeSnap
	LiveA     []string
	LiveB     []string
	Wakes     []wakeRec
	Events    []armEvent
	Settles   []settleEvent
	Reported  map[string]bool
	Pointered map[string]bool
	Core      []coreRecord
	CoreDir   string
	Guards    []systemGuardEvent
	Fired     []systemFiredWake
	// PointerOf and ReportedOf resolve the report facts per wake owner (the
	// two session state dirs); wakeFacts carries them on.
	PointerOf  func(owner, agent string) bool
	ReportedOf func(owner, agent string) bool
}

// checkSystem runs the system invariants over the facts and reports the first
// broken one: name, message, expected and observed (nil when all hold). The
// obligations go both directions — what must be there is, and what must not
// is not.
func checkSystem(f systemFacts) (name, message string, expected, observed any) {
	if n, msg, exp, obs := checkUniqueLiveRoster(f); n != "" {
		return n, msg, exp, obs
	}
	if n, msg, exp, obs := checkOwnedCloseOnly(f); n != "" {
		return n, msg, exp, obs
	}
	if n, msg, exp, obs := checkCarriedObserve(f); n != "" {
		return n, msg, exp, obs
	}
	merged := append(slices.Clone(f.LiveA), f.LiveB...)
	wakeFacts := wakeFacts{
		Snap:       f.Snap,
		Wakes:      f.Wakes,
		Events:     f.Events,
		Settles:    f.Settles,
		Reported:   f.Reported,
		Pointered:  f.Pointered,
		Live:       merged,
		Core:       f.Core,
		CoreDir:    f.CoreDir,
		PointerOf:  f.PointerOf,
		ReportedOf: f.ReportedOf,
		Guards:     f.Guards,
	}
	return checkWake(wakeFacts)
}

// checkUniqueLiveRoster holds UniqueLiveRoster (docs/formal/README.md) across
// the two sessions and the core: no live worker name is held twice — once by
// each caller's roster, or twice among the core's live records (the roster's
// own duplicate direction the merged roster check in checkWake holds).
func checkUniqueLiveRoster(f systemFacts) (name, message string, expected, observed any) {
	shared := []string{}
	for _, a := range f.LiveA {
		if slices.Contains(f.LiveB, a) {
			shared = append(shared, a)
		}
	}
	if len(shared) > 0 {
		return "unique-live-roster", "both callers hold a live worker name: " + strings.Join(shared, ", "), "one caller per name", f.LiveA
	}
	live := map[string]int{}
	for _, rec := range f.Core {
		if rec.State == "live" {
			live[rec.Name]++
		}
	}
	for _, n := range sortedKeys(live) {
		if live[n] > 1 {
			return "unique-live-roster", "the core holds a live name twice: " + n, 1, live[n]
		}
	}
	return "", "", nil, nil
}

// checkOwnedCloseOnly holds OwnedCloseOnly (internal/cli/release.go): every
// arm and release the model ran left the other caller's live set — its
// roster rows and its live wake children — exactly as it found it. A caller's
// release, --close or wake re-arm never ends, removes or replaces the other
// caller's worker or wake child; the guard reads both sets around the act
// from the real state and the core's records, so the check fails in both
// directions (a name lost and a name gained).
func checkOwnedCloseOnly(f systemFacts) (name, message string, expected, observed any) {
	for _, g := range f.Guards {
		who := "the other caller's workers"
		before, after := g.OtherWorkersBefore, g.OtherWorkersAfter
		if !slicesEqualUnordered(before, after) {
			return "owned-close-only", fmt.Sprintf("the %s of %s by %s changed %s: %v became %v", g.Op, g.Name, g.Owner, who, before, after), before, after
		}
		who = "the other caller's wake children"
		before, after = g.OtherWakesBefore, g.OtherWakesAfter
		if !slicesEqualUnordered(before, after) {
			return "owned-close-only", fmt.Sprintf("the %s of %s by %s changed: %v became %v", who, g.Name, g.Owner, before, after), before, after
		}
	}
	return "", "", nil, nil
}

// checkCarriedObserve holds the carried lists' observe direction: every wake
// record the snapshot reports carries exactly the agents the model's arm
// record holds — the planted cross-carry's added foreign agent fails here,
// in the direction the wake records themselves cannot show.
func checkCarriedObserve(f systemFacts) (name, message string, expected, observed any) {
	byName := map[string]wakeRec{}
	for _, w := range f.Wakes {
		byName[w.Name] = w
	}
	for _, rec := range f.Snap.Wakes {
		w, ok := byName[rec.Name]
		if !ok {
			continue // wake-records-match (checkWake) owns a record the model never armed
		}
		if !slices.Equal(rec.Carried, w.Carried) {
			return "carried-observe", fmt.Sprintf("the observe reports %s carrying %v, the model armed it carrying %v", rec.Name, rec.Carried, w.Carried), w.Carried, rec.Carried
		}
	}
	return "", "", nil, nil
}
