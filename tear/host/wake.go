// The wake model test (SOH-823 stage 2): `soho wait <agents>... --wake` on
// the native Core, modelled through the real soho binary against the fake hc.
//
// One wake trial arms wake children, re-arms them (`replaced` stops only the
// caller's own recorded live wakes; `carried` re-watches the agents they
// still watched that remain in the roster), adds to a wake (`--add` skips
// covered agents), takes the next free suffix when a live child of the
// derived name is another caller's (SOH-852: `already-armed` stays the answer
// of the caller's own recorded live wake), meets `already-complete` when the
// requested report is already complete, and watches the wake child end once
// every watched agent settled (or, with `--any`, once one did) or once one
// watched agent's closing release left it gone. The semantics live in
// internal/wait (cmdWake, stopPreviousWakes, uncoveredWakeAgents,
// unwatchedWakeAgents, wakeChildArm); this file models their observable
// outcomes and never copies their guards.
//
// The planted bug "drop-carry": the observe (settle) loses one carried agent
// from the wake records it reports, so the carried/carry invariants fail and
// Tear finds, shrinks and replays it.
package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
)

const (
	// wakeTestID is the wake model test's identity in tear's report.
	wakeTestID = "wake"
	// wakeBugName is the wake test's planted bug: the observe loses one
	// carried agent from the wake records it reports.
	wakeBugName = "drop-carry"
	// wakeMaxSteps bounds one wake trial.
	wakeMaxSteps = 16
	// wakeArmTimeoutMs is the --timeout the armed wake child runs with: far
	// beyond any trial, so a child ends only when its agents settle (the
	// model kills the rest at close) and the child-state invariants stay
	// deterministic.
	wakeArmTimeoutMs = 300000
	// wakeSettleTimeoutMs bounds the foreground settle wait: tear gives the
	// host 10 s to answer an act, and a reported agent settles within two
	// polls, so the wait stays under that bound and a stuck settle fails fast.
	wakeSettleTimeoutMs = 8000
	// wakeOtherCaller is the second orchestrator's terminal identity: wakes
	// it arms are another caller's and are never replaced by this trial's.
	wakeOtherCaller = "tear-host-terminal-2"
	wakeChildPoll   = 150 * time.Millisecond
)

// wakeRec is one wake the model armed: the terminal name, the agents it
// watches in arm order, whose caller owns it, whether it was armed --any, the
// agents carried into it at arm time, and the generation's act stamp.
type wakeRec struct {
	Name    string
	Agents  []string
	Owner   string
	Any     bool
	Carried []string
	// Gen stamps the act number of the arm that created this wake generation
	// (the system model's act count; 0 in the wake trial's single session,
	// whose guards never read it). The gone attribution binds the close
	// guards to it: a close of an earlier generation never justifies this
	// generation's end (SOH-855's rule, the stale-generation fix's).
	Gen int
}

// armEvent is one arming run the model recorded: what it asked for, what the
// command answered, and the expectations computed from the model state
// before the run — the replaced terminals and the carried agents the real
// cmdWake must name.
type armEvent struct {
	Owner     string
	Requested []string
	Kind      string // armed | already-armed | not-armed | covered | already-complete
	Name      string
	Agents    []string
	Replaced  []string
	Carried   []string
	// ExpectReplaced/ExpectCarried are computed before the run from the
	// model's own wakes and roster: the check holds the answer to these.
	ExpectReplaced []string
	ExpectCarried  []string
	// ExpectName is the name the arm must land on, computed before the run
	// from the core's live records: the first free name of the suffix walk
	// over the final armed set (SOH-852). Empty when the run arms no child.
	ExpectName string
	// ReportedAtArm is the model's report-pointer set when the run started —
	// the set soho's already-complete check reads: an agent already complete
	// then is never armed, whatever the run answered.
	ReportedAtArm map[string]bool
}

// settleEvent is one foreground settle the model ran: the agent and whether
// the wait printed its done line.
type settleEvent struct {
	Name string
	Done bool
}

// wakeModel is the wake trial's own record: the wakes armed so far, the
// arming runs with their pre-arm expectations, the settled agents and the
// foreground settles.
type wakeModel struct {
	wakes   []wakeRec
	events  []armEvent
	settles []settleEvent
	// reported names the agents whose report the model wrote at least once:
	// monotonic, because a wake child that ended on a complete report stays
	// ended even when a later release drops the pointer.
	reported map[string]bool
	// pointered names the agents whose report pointer exists right now: the
	// set soho's already-complete check reads, and the one the settle and
	// arm choices judge by.
	pointered map[string]bool
}

func newWakeModel() *wakeModel {
	return &wakeModel{reported: map[string]bool{}, pointered: map[string]bool{}, wakes: []wakeRec{}, events: []armEvent{}, settles: []settleEvent{}}
}

// watchOf names the wake records watching one agent, in model order.
func (m *wakeModel) watchOf(agent string) []wakeRec {
	out := []wakeRec{}
	for _, w := range m.wakes {
		if slices.Contains(w.Agents, agent) {
			out = append(out, w)
		}
	}
	return out
}

// ---------------------------------------------------------------------------------------------
// The fake core's records, as the host reads them.

// coreRecord is one terminal record of the fake core (terminals/<name>.json).
// Fictional marks a worker spawn's registration: the name is allocated in the
// core, but no terminal, program or supervisor stands behind it.
type coreRecord struct {
	Name      string
	State     string
	Parent    string
	Pid       int
	Fictional bool
}

func readCoreRecords(dir string) []coreRecord {
	entries, err := os.ReadDir(filepath.Join(dir, "terminals"))
	if err != nil {
		return nil
	}
	out := []coreRecord{}
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".json") {
			continue
		}
		data, err := os.ReadFile(filepath.Join(dir, "terminals", entry.Name()))
		if err != nil {
			continue
		}
		var rec struct {
			Name      string `json:"name"`
			State     string `json:"state"`
			Parent    string `json:"parent"`
			Pid       int    `json:"pid"`
			Fictional bool   `json:"fictional"`
		}
		if err := json.Unmarshal(data, &rec); err != nil || rec.Name == "" {
			continue
		}
		out = append(out, coreRecord{Name: rec.Name, State: rec.State, Parent: rec.Parent, Pid: rec.Pid, Fictional: rec.Fictional})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// coreRecordOf reads one terminal record by name.
func coreRecordOf(dir, name string) (coreRecord, bool) {
	for _, rec := range readCoreRecords(dir) {
		if rec.Name == name {
			return rec, true
		}
	}
	return coreRecord{}, false
}

// noteExists reports whether the fake core wrote the exit note of one
// terminal (the stand-in for the core's exit note to the caller).
func noteExists(dir, name string) bool {
	_, err := os.Stat(filepath.Join(dir, "notes", name+".note"))
	return err == nil
}

// ---------------------------------------------------------------------------------------------
// The observe (settle) snapshot.

// wakeSnapRec is one wake record of the snapshot: the recorded agents and
// the owner the sidecar proves.
type wakeSnapRec struct {
	Name    string   `json:"name"`
	Agents  []string `json:"agents"`
	Owner   string   `json:"owner"`
	Carried []string `json:"carried"`
}

// wakeSnap is the wake trial's observe: the roster rows and the wake records
// of the state dir. No wall-clock field rides along, so --twice stays
// deterministic.
type wakeSnap struct {
	Roster []string      `json:"roster"`
	Wakes  []wakeSnapRec `json:"wakes"`
}

// sessDir is the session state directory soho itself resolves: the one under
// the state root holding agents.tsv, the wakes/ records, the wake-owners
// sidecars and the last-report pointers. Before the first spawn there is no
// session yet and the empty string comes back.
func (t *trial) sessDir() (string, error) {
	entries, err := os.ReadDir(t.stateDir)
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
		candidate := filepath.Join(t.stateDir, e.Name(), "agents.tsv")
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
	return filepath.Join(t.stateDir, session), nil
}

// wakeObserve reads the roster and the wake records the session state dir
// holds: one record per file under wakes/, its agents one per line, its
// owner the wake-owners sidecar (the record itself stays in the baseline
// format and names no owner).
func (t *trial) wakeObserve() (*wakeSnap, error) {
	roster, err := t.observe()
	if err != nil {
		return nil, err
	}
	sess, err := t.sessDir()
	if err != nil {
		return nil, err
	}
	snap := &wakeSnap{Roster: roster, Wakes: []wakeSnapRec{}}
	if sess != "" {
		entries, err := os.ReadDir(filepath.Join(sess, "wakes"))
		if err != nil && !os.IsNotExist(err) {
			return nil, err
		}
		for _, entry := range entries {
			if entry.IsDir() {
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
	if t.bug == wakeBugName {
		applyDropCarry(snap, t.wake)
	}
	return snap, nil
}

// applyDropCarry plants the bug: the snapshot loses one carried agent. The
// drop is the last carried agent of the wake with the most agents among the
// wakes that carried one (the name breaks ties), so a replay of the same
// trial loses exactly the same agent; a wake that carried nothing and no
// carried wake at all lose nothing.
func applyDropCarry(snap *wakeSnap, m *wakeModel) {
	carriedOf := map[string][]string{}
	for _, w := range m.wakes {
		if len(w.Carried) > 0 {
			carriedOf[w.Name] = w.Carried
		}
	}
	best := -1
	bestName := ""
	for _, rec := range snap.Wakes {
		carried, ok := carriedOf[rec.Name]
		if !ok {
			continue
		}
		last := carried[len(carried)-1]
		if !slices.Contains(rec.Agents, last) {
			continue
		}
		if len(rec.Agents) > best {
			best, bestName = len(rec.Agents), rec.Name
		}
	}
	if bestName == "" {
		return
	}
	for i, rec := range snap.Wakes {
		if rec.Name != bestName {
			continue
		}
		carried := carriedOf[bestName]
		drop := carried[len(carried)-1]
		snap.Wakes[i].Agents = slices.DeleteFunc(slices.Clone(rec.Agents), func(a string) bool { return a == drop })
		return
	}
}

// ---------------------------------------------------------------------------------------------
// The actions.

// wakeAction is one wake action tear selected: the op plus what it names.
type wakeAction struct {
	Op    string   `json:"op"`
	Name  string   `json:"name"`
	Names []string `json:"names"`
	Any   bool     `json:"any"`
	Add   bool     `json:"add"`
	Other bool     `json:"other"`
}

// wakeOwner is the caller identity an action arms as.
func (a wakeAction) owner() string {
	if a.Other {
		return wakeOtherCaller
	}
	return callerTerminal
}

// wakeAct performs one wake action against the real soho.
func (t *trial) wakeAct(id int, a wakeAction) (*Reply, error) {
	// The trial's evidence of what tear chose, with the model's wake records
	// at that moment: the report counts the choices from it (the choices
	// handler records what was offered the same way).
	t.logTrialEvent("act", map[string]any{"action": a, "wakes": t.wake.wakes})
	// Quiescence: a wake child's end lands after the act that triggered it
	// (the child's poll, then the supervisor's record write), and a bounded
	// end wait that gave up leaves the end pending — a later act would read
	// the child mid-transition. Wait, bounded, for every justified end to
	// hold its finished record before this act reads or changes anything.
	// Every bounded wait the act runs shares the one act-wide deadline, so
	// their stack stays under Tear's 10 s answer bound.
	deadline := time.Now().Add(wakeActWaitBudget)
	t.waitWakeEndsQuiescent(deadline)
	switch a.Op {
	case "spawn":
		return t.actSpawn(id, a.Name)
	case "release":
		return t.actRelease(id, a.Name)
	case "arm":
		return t.wakeArm(id, a, deadline)
	case "report":
		return t.wakeReport(id, a.Name, deadline)
	case "settle":
		return t.wakeSettle(id, a.Name)
	default:
		return newReply(id, nil).failDefect("unknown wake action op: " + a.Op), nil
	}
}

// wakeArm runs `soho wait <names>... --wake` (with --any/--add as asked) and
// records what it answered. The expectations the check holds — the replaced
// terminals and the carried agents — are computed from the model's own state
// before the run.
func (t *trial) wakeArm(id int, a wakeAction, deadline time.Time) (*Reply, error) {
	m := t.wake
	if len(a.Names) == 0 {
		return newReply(id, nil).failDefect("arm action names no agent"), nil
	}
	for _, n := range a.Names {
		if !slices.Contains(names, n) {
			return newReply(id, nil).failDefect("arm action names a worker outside the pool: " + n), nil
		}
	}
	owner := a.owner()
	ownerWakes := []wakeRec{}
	for _, w := range m.wakes {
		if w.Owner == owner {
			ownerWakes = append(ownerWakes, w)
		}
	}
	rosterBefore := slices.Clone(t.live)
	sort.Strings(rosterBefore)
	expectReplaced, expectCarried := t.wakeArmExpectations(a, ownerWakes, rosterBefore, m.pointered, t.wakesDirOrder())
	// SOH-852: settle the final set's derived name's other-caller holder
	// before the expectation reads it — the handoff window a closing release
	// leaves, while the old child's gone end is still landing — so the
	// expectation and the product's suffix walk read the same settled state.
	if final := t.wakeArmFinalAgents(a, m.pointered, expectCarried, ownerWakes); len(final) > 0 {
		t.waitWakeNameFree(wakeBaseName(final), owner, deadline)
	}
	expectName := t.wakeArmNameExpectation(owner, a, m.pointered, expectCarried, ownerWakes)
	args := append([]string{"wait"}, a.Names...)
	args = append(args, "--wake")
	if a.Any {
		args = append(args, "--any")
	}
	if a.Add {
		args = append(args, "--add")
	}
	args = append(args, "--timeout", fmt.Sprintf("%d", wakeArmTimeoutMs))
	overrides := []string{}
	if owner != callerTerminal {
		overrides = append(overrides, "HC_TERMINAL_ID="+owner)
	}
	out, code, err := t.sohoAs(args, overrides...)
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
		Owner: owner, Requested: slices.Clone(a.Names), Kind: kind, Name: name,
		Agents: agents, Replaced: replaced, Carried: carried,
		ExpectReplaced: expectReplaced, ExpectCarried: expectCarried,
		ExpectName:    expectName,
		ReportedAtArm: maps.Clone(m.pointered),
	}
	m.events = append(m.events, event)
	// An arm that touched the records reconciles the model with what the
	// state dir actually holds: a plain arm stops the caller's previous
	// wakes, an --add stops nothing, and every path past the listing —
	// already-armed and a covered --add included — drops the fired records
	// of any caller.
	if kind == "armed" || kind == "already-armed" || kind == "covered" {
		m.wakes = slices.DeleteFunc(m.wakes, func(w wakeRec) bool {
			return t.wakeRecordDropped(w, a, kind, replaced, owner)
		})
		if kind == "armed" {
			m.wakes = append(m.wakes, wakeRec{Name: name, Agents: agents, Owner: owner, Any: a.Any, Carried: carried})
		}
	}
	return newReply(id, []string{nodeName}).okResult(actResult(code, out)), nil
}

// wakeRecordDropped reports whether the reconciliation after one arm drops
// the model's wake w: the arm replaced it (its record and child gone), the
// fake core no longer reports its record live (fired or gone — the product
// drops those records on every arm past the listing, this caller's or
// another's), or it is this caller's and the arm ran the reconciliation
// (a plain arm stops all of the caller's live wakes). An --add — covered or
// armed, already-armed included — stops nothing, so the caller's live wakes
// stay; another caller's still-live wake never drops here.
func (t *trial) wakeRecordDropped(w wakeRec, a wakeAction, kind string, replaced []string, owner string) bool {
	if slices.Contains(replaced, w.Name) {
		return true
	}
	rec, ok := coreRecordOf(t.coreDir, w.Name)
	if !ok || rec.State != "live" {
		return true
	}
	return !a.Add && kind != "covered" && w.Owner == owner
}

// parseArmOut reads the JSON lines a wake arming printed: the armed line
// (agents, name, replaced, carried), the already-armed and not-armed events
// and the already-complete agent lines. The first match by priority wins.
func parseArmOut(out string) (kind, name string, agents, replaced, carried []string) {
	kindRank := map[string]int{"armed": 3, "already-armed": 2, "not-armed": 1, "": 0}
	best := ""
	sawAgentLine := false
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || !strings.HasPrefix(line, "{") {
			continue
		}
		var m map[string]any
		if err := json.Unmarshal([]byte(line), &m); err != nil {
			continue
		}
		wake, _ := m["wake"].(string)
		switch {
		case wake == "armed":
			if kindRank["armed"] > kindRank[best] {
				best = "armed"
				name, _ = m["name"].(string)
				agents = stringList(m["agents"])
				replaced = stringList(m["replaced"])
				carried = stringList(m["carried"])
			}
		case wake == "already-armed", wake == "not-armed":
			if kindRank[wake] > kindRank[best] {
				best = wake
				name, _ = m["name"].(string)
				agents = stringList(m["agents"])
			}
		}
		if status, _ := m["status"].(string); status == "already-complete" {
			sawAgentLine = true
		}
	}
	if best == "" && sawAgentLine {
		best = "already-complete"
	}
	return best, name, agents, replaced, carried
}

func stringList(v any) []string {
	values, ok := v.([]any)
	if !ok {
		return nil
	}
	out := make([]string, 0, len(values))
	for _, item := range values {
		if s, ok := item.(string); ok {
			out = append(out, s)
		}
	}
	return out
}

// wakeReport writes one worker's report the way a worker does — the report
// file under the state dir's reports tree and the last-report pointer — and
// then waits, bounded, for the wake children its settlement should end.
func (t *trial) wakeReport(id int, name string, deadline time.Time) (*Reply, error) {
	if !t.wake.pointered[name] {
		sess, err := t.sessDir()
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
		body := "# " + name + " report\n\n## Files changed\n\n- fixture report of the SOH-823 wake model trial.\n\n<!-- soho:report-complete -->\n"
		if err := os.WriteFile(report, []byte(body), 0o600); err != nil {
			return newReply(id, nil).failDefect(err.Error()), nil
		}
		if err := os.WriteFile(filepath.Join(sess, "last-report-"+name), []byte(report+"\n"), 0o600); err != nil {
			return newReply(id, nil).failDefect(err.Error()), nil
		}
		t.wake.reported[name] = true
		t.wake.pointered[name] = true
	}
	t.waitWakeChildrenEnd(deadline)
	return newReply(id, []string{nodeName}).okResult(map[string]any{"reported": name}), nil
}

// wakeShouldExit reports whether one wake's child should have ended by now:
// every watched agent's pointer is in place, or — the --any arm — one of
// them. The set handed in is the model's current pointers: a released agent
// has none, however its report ended earlier.
func wakeShouldExit(w wakeRec, reported map[string]bool) bool {
	return wakeEndJustified(w, func(agent string) bool { return reported[agent] })
}

// wakeEndJustified reports whether the product's termination rule ends one
// wake's child given which of its watched agents are settled: an `--any` wake
// ends on the first settled agent, every other wake only when all of them are
// (internal/wait/wait.go — `--any` answers the pass on the first settled
// agent; the plain pass ends only when no worker is pending). This is the one
// rule the model's end waits and the check's gone attribution both read: a
// gone line for one agent of a plain multi-agent wake ends nothing while the
// rest still work.
func wakeEndJustified(w wakeRec, settled func(agent string) bool) bool {
	if len(w.Agents) == 0 {
		return false
	}
	answered := 0
	for _, agent := range w.Agents {
		if settled(agent) {
			answered++
		}
	}
	if w.Any {
		return answered > 0
	}
	return answered == len(w.Agents)
}

// waitWakeChildrenEnd blocks until every justified wake end holds a finished
// record in the fake core — the one justified-end predicate wakeEndPending
// reads, so a gone-justified end (the product's termination rule over the
// owner's current-generation close) waits like a report end — and the check
// then reads the same records, so a child that never ends fails the child
// invariant instead of leaving the snapshot to chance. The deadline is the
// act-wide one every bounded wait of the act shares.
func (t *trial) waitWakeChildrenEnd(deadline time.Time) {
	for {
		pending := false
		for _, w := range t.wake.wakes {
			if t.wakeEndPending(w) {
				pending = true
			}
		}
		if !pending || time.Now().After(deadline) {
			return
		}
		time.Sleep(wakeChildPoll)
	}
}

// pointeredFor resolves one wake owner's pointer for one agent: the system
// model keys its pointers by caller (the two session state dirs); the wake
// model's single session holds the flat map.
func (t *trial) pointeredFor(owner, agent string) bool {
	if t.system != nil {
		return t.system.pointeredOf(owner, agent)
	}
	return t.wake.pointered[agent]
}

// wakeActWaitBudget is the one deadline every bounded wait one act runs
// shares — the start-of-act quiescence, the arm's name-free settle, the
// close release's gone ends and the report's child ends — so their stack
// stays under Tear's 10 s act answer bound with a second of margin (the act
// also runs the soho command itself). A wait that gives up at the deadline
// leaves the end landing after the act — the case the next act's
// quiescence settles. The individual bounds below clamp each wait within
// the budget; none is raised.
const wakeActWaitBudget = 9 * time.Second

// wakeQuiescentBound bounds the start-of-act quiescence wait within the
// act-wide budget: shorter than the acts' own end waits, because it only
// ever finds an end a bounded wait gave up on — the end itself lands within
// the child's poll — so the quiescence answers at once in the common case
// and never eats the budget the act's other waits need.
const wakeQuiescentBound = 3 * time.Second

// waitWakeEndsQuiescent waits, bounded, for every wake child end the model
// can justify to hold its finished record: a wake whose watched agents
// settled (the owner's pointers are in place) or whose owner closed-released
// a watched agent (the gone end the guards justify). An end a bounded wait
// gave up on lands after the act that triggered it returned, so a later act
// would read the child mid-transition — its guard window open on a name that
// vanishes on its own, the check reading a finished record no report explains.
// This wait settles those ends before the act reads or changes anything; with
// nothing pending it answers at once.
func (t *trial) waitWakeEndsQuiescent(deadline time.Time) {
	if t.wake == nil {
		return
	}
	// The quiescence keeps its own shorter bound within the act-wide
	// deadline: it only ever finds an end a bounded wait gave up on, and it
	// never eats the budget the act's other waits need.
	bound := time.Now().Add(wakeQuiescentBound)
	if bound.After(deadline) {
		bound = deadline
	}
	for {
		pending := false
		for _, w := range t.wake.wakes {
			if t.wakeEndPending(w) {
				pending = true
			}
		}
		if !pending || time.Now().After(bound) {
			return
		}
		time.Sleep(wakeChildPoll)
	}
}

// wakeEndPending reports whether one wake's justified end has not landed yet:
// the child should have ended (the owner's pointers cover it, `--any`
// included), or the product's termination rule justifies the gone end of the
// owner's current-generation closing release (a non-`--any` wake with a
// watched agent still working is not pending-to-end — the product keeps that
// child live and no act waits for an end that cannot land), and the core
// record is not finished.
func (t *trial) wakeEndPending(w wakeRec) bool {
	view := map[string]bool{}
	for _, agent := range w.Agents {
		view[agent] = t.pointeredFor(w.Owner, agent)
	}
	should := wakeShouldExit(w, view)
	if !should && t.system != nil {
		should = t.system.goneEndJustified(w, view)
	}
	if !should {
		return false
	}
	rec, ok := coreRecordOf(t.coreDir, w.Name)
	return !ok || rec.State != "finished"
}

// waitGoneEnds blocks until every wake watching one agent holds a finished
// record in the fake core: the gone end is the child's wait observing the
// removed worker, and the record turns finished a poll later. A non-`--any`
// wake whose other watched agents are not settled yet keeps its child live
// under the product's termination rule — it is skipped, never waited for,
// or the act burns its whole budget on an end that cannot land. The deadline
// is the act-wide one every bounded wait of the act shares.
//
// The system release act calls it — the wake trial's spawns stay stateless
// (no registration knob), so its children never see the gone observation.
func (t *trial) waitGoneEnds(agent string, deadline time.Time) {
	for {
		pending := false
		for _, w := range t.wake.wakes {
			if !slices.Contains(w.Agents, agent) {
				continue
			}
			if !w.Any {
				blocked := false
				for _, other := range w.Agents {
					if other != agent && !t.goneSettled(w, other) {
						blocked = true
					}
				}
				if blocked {
					continue
				}
			}
			rec, ok := coreRecordOf(t.coreDir, w.Name)
			if !ok || rec.State != "finished" {
				pending = true
			}
		}
		if !pending || time.Now().After(deadline) {
			return
		}
		time.Sleep(wakeChildPoll)
	}
}

// goneSettled reports whether one watched agent already reached a terminal
// state without the close now running: its report pointer is in place, or an
// earlier current-generation closing release already ended it gone.
func (t *trial) goneSettled(w wakeRec, agent string) bool {
	if t.pointeredFor(w.Owner, agent) {
		return true
	}
	if t.system == nil {
		return false
	}
	return t.system.closedAgents(w)[agent]
}

// wakeBaseName is the derived name the product arms `wait <agents> --wake`
// under, by the naming rule the product documents (skills/soho/references/
// feature-map.md: `wake-<agent>`, or `wake-` and eight hex digits for several
// agents): a single agent whose name fits the native terminal name rule takes
// `wake-<agent>`; every other set takes `wake-` plus the first 8 hex digits
// of the SHA-256 of the sorted agent names joined by ",". The model mirrors
// the documented convention so the suffix walk has its base; where the child
// lands is read from the core's live records, never from the arm's answer.
func wakeBaseName(agents []string) string {
	if len(agents) == 1 {
		if name := "wake-" + agents[0]; wakeNameFits(name) {
			return name
		}
	}
	sorted := slices.Clone(agents)
	slices.Sort(sorted)
	sum := sha256.Sum256([]byte(strings.Join(sorted, ",")))
	return "wake-" + hex.EncodeToString(sum[:])[:8]
}

// wakeNameFits reports whether one name satisfies the native terminal name
// rule (internal/transport/contracts.go:1035: 1 to 32 characters of lowercase
// letters, digits, hyphen and underscore) — the bound that ends the product's
// suffix walk too.
func wakeNameFits(name string) bool {
	if len(name) < 1 || len(name) > 32 {
		return false
	}
	for _, r := range name {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9', r == '-', r == '_':
		default:
			return false
		}
	}
	return true
}

// wakeNameCandidate is the try-th name of the suffix walk: the derived name
// itself for try 0, then `<name>-2`, `<name>-3`, … — the documented free
// suffix rule the product's arm search walks (the spawn collision's rename
// uses the same shape). It reports false once the candidate stops satisfying
// the native terminal name rule.
func wakeNameCandidate(base string, try int) (string, bool) {
	name := base
	if try > 0 {
		name = fmt.Sprintf("%s-%d", base, try+1)
	}
	if !wakeNameFits(name) {
		return "", false
	}
	return name, true
}

// wakeNameExpectation names the child the arm lands on, read from the core's
// live records before the run: the first name of the suffix walk that no live
// terminal of another caller holds (SOH-852 — another caller's live child
// never blocks the arm and the arm never lands on a taken name). The
// caller's own live wake is stopped by its plain arm before the run, and a
// finished record never holds a name (the product removes its own finished
// child first), so neither blocks. No trial state reaches the walk's name-rule
// bound; the base answers should it ever.
func (t *trial) wakeNameExpectation(owner, base string) string {
	for try := 0; ; try++ {
		candidate, ok := wakeNameCandidate(base, try)
		if !ok {
			return base
		}
		if !t.nameHeldLive(candidate, owner) {
			return candidate
		}
	}
}

// wakeArmFinalAgents names the agents the product arms for one arm request:
// the requested agents minus the already-complete ones (the pointers in
// place at arm time — soho excludes them before anything is stopped or
// armed), plus the carried agents the expectations named (the plain arm;
// they exclude the complete). --add keeps the older reconciliation instead:
// it drops the agents the caller's own live wakes cover and carries nothing.
// An empty set arms nothing (not-armed, or the covered answer) and no name
// is derived for it.
func (t *trial) wakeArmFinalAgents(a wakeAction, pointered map[string]bool, expectCarried []string, ownerWakes []wakeRec) []string {
	out := []string{}
	if a.Add {
		covered := map[string]bool{}
		for _, w := range ownerWakes {
			if rec, ok := coreRecordOf(t.coreDir, w.Name); ok && rec.State == "live" {
				for _, agent := range w.Agents {
					covered[agent] = true
				}
			}
		}
		for _, n := range a.Names {
			if !covered[n] && !pointered[n] {
				out = append(out, n)
			}
		}
		return out
	}
	for _, n := range a.Names {
		if !pointered[n] {
			out = append(out, n)
		}
	}
	return append(out, expectCarried...)
}

// wakeArmNameExpectation names the child the arm lands on: the product
// derives the name from the final armed set — not the bare request — and
// walks the suffixes until a live record leaves one free (SOH-852). An empty
// final set arms nothing and carries no expectation.
func (t *trial) wakeArmNameExpectation(owner string, a wakeAction, pointered map[string]bool, expectCarried []string, ownerWakes []wakeRec) string {
	final := t.wakeArmFinalAgents(a, pointered, expectCarried, ownerWakes)
	if len(final) == 0 {
		return ""
	}
	return t.wakeNameExpectation(owner, wakeBaseName(final))
}

// nameHeldLive reports whether a live core record of the name belongs to
// another caller.
func (t *trial) nameHeldLive(name, owner string) bool {
	rec, ok := coreRecordOf(t.coreDir, name)
	return ok && rec.State == "live" && rec.Parent != owner
}

// waitWakeNameFree waits, bounded, for the derived name's other-caller live
// holder to stop being live: the handoff window a closing release leaves,
// while the old child's gone end is still landing. The expectation must read
// the state the product's suffix walk reads moments later, or the two read
// different sides of the end. The only holder this walk meets is one the end
// lands on (a plain-released agent's orphan child sits under a renamed
// spawn's name, never this base); nothing held answers at once. The deadline
// is the act-wide one every bounded wait of the act shares.
func (t *trial) waitWakeNameFree(base, owner string, deadline time.Time) {
	for t.nameHeldLive(base, owner) && time.Now().Before(deadline) {
		time.Sleep(wakeChildPoll)
	}
}

// wakeSettle runs the foreground `soho wait <name>` that settles the agent
// and records whether it printed its done line.
func (t *trial) wakeSettle(id int, name string) (*Reply, error) {
	args := []string{"wait", name, "--timeout", fmt.Sprintf("%d", wakeSettleTimeoutMs)}
	out, code, err := t.soho(args)
	if err != nil {
		return newReply(id, nil).failDefect(err.Error()), nil
	}
	if code != 0 && code != hardVerifyExit {
		return newReply(id, nil).failDefect(fmt.Sprintf("soho wait %s exited %d: %s", name, code, first4KiB(out))), nil
	}
	done := false
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "{") {
			continue
		}
		var m map[string]any
		if err := json.Unmarshal([]byte(line), &m); err != nil {
			continue
		}
		if agent, _ := m["agent"].(string); agent == name {
			if status, _ := m["status"].(string); status == "done" {
				done = true
			}
		}
	}
	if code == hardVerifyExit && !done {
		return newReply(id, nil).failDefect(fmt.Sprintf("soho wait %s exited %d without a done line: %s", name, code, first4KiB(out))), nil
	}
	t.wake.settles = append(t.wake.settles, settleEvent{Name: name, Done: done})
	return newReply(id, []string{nodeName}).okResult(actResult(code, out)), nil
}

// ---------------------------------------------------------------------------------------------
// The choices.

// wakeChoices offers the state-aware action set: spawn what is not up, arm
// and report what is, re-arm (the carry path), add to a watched agent, settle
// and release what reported, and arm under the other caller. Two watch states
// the reconciliation must answer get their arms too: an unwatched agent takes
// --add (the product arms it without stopping or carrying anything), and an
// agent only the other caller watches takes a plain arm (the product leaves
// the other wake alone and takes the next free suffix for this caller's child
// when the wake name is taken by the other's live child — SOH-852). The order
// is the name pool's, so the same quiet state always offers the same choices.
func (t *trial) wakeChoices() []any {
	m := t.wake
	choices := []any{}
	live := map[string]bool{}
	for _, n := range t.live {
		live[n] = true
	}
	watchedBy := map[string][]string{}
	for _, w := range m.wakes {
		for _, agent := range w.Agents {
			watchedBy[agent] = append(watchedBy[agent], w.Owner)
		}
	}
	addChoice := func(weight int, n string) {
		choices = append(choices, map[string]any{"weight": weight, "action": map[string]any{"op": "arm", "names": []string{n}, "add": true}})
	}
	for _, n := range names {
		if !live[n] {
			choices = append(choices, map[string]any{"weight": 3, "action": map[string]any{"op": "spawn", "name": n}})
			continue
		}
		callerWatches := slices.Contains(watchedBy[n], callerTerminal)
		if m.pointered[n] {
			choices = append(choices, map[string]any{"weight": 2, "action": map[string]any{"op": "settle", "name": n}})
			// Arming an agent whose report is complete answers
			// already-complete and arms nothing (F1.5).
			choices = append(choices, map[string]any{"weight": 1, "action": map[string]any{"op": "arm", "names": []string{n}, "any": true}})
		} else {
			switch {
			case len(watchedBy[n]) == 0:
				choices = append(choices, map[string]any{"weight": 3, "action": map[string]any{"op": "arm", "names": []string{n}, "any": true}})
				// The re-arm: a plain wake over the caller's live wakes,
				// which it replaces and carries (F1.3).
				if len(m.wakes) > 0 {
					choices = append(choices, map[string]any{"weight": 3, "action": map[string]any{"op": "arm", "names": []string{n}}})
				}
				choices = append(choices, map[string]any{"weight": 1, "action": map[string]any{"op": "arm", "names": []string{n}, "other": true}})
			case !callerWatches:
				// The arm of an agent only the other caller watches (F3.2):
				// the product stops nothing of the other caller's and takes
				// the next free suffix for this caller's child when the wake
				// name is taken by its live child (SOH-852).
				choices = append(choices, map[string]any{"weight": 3, "action": map[string]any{"op": "arm", "names": []string{n}}})
			}
			choices = append(choices, map[string]any{"weight": 3, "action": map[string]any{"op": "report", "name": n}})
		}
		// --add: over an agent this caller watches (the covered path) and
		// over an unwatched, unreported one — the product arms the latter
		// without stopping or carrying anything (F3.1).
		if callerWatches || (!m.pointered[n] && len(watchedBy[n]) == 0) {
			addChoice(2, n)
		}
		choices = append(choices, map[string]any{"weight": 1, "action": map[string]any{"op": "release", "name": n}})
	}
	// A pair arm: the two first unreported, unwatched names of the pool —
	// the wake whose name hashes over both agents.
	unwatched := []string{}
	for _, n := range names {
		if live[n] && !m.pointered[n] && len(watchedBy[n]) == 0 {
			unwatched = append(unwatched, n)
		}
		if len(unwatched) == 2 {
			break
		}
	}
	if len(unwatched) == 2 {
		choices = append(choices, map[string]any{"weight": 2, "action": map[string]any{"op": "arm", "names": []string{unwatched[0], unwatched[1]}}})
	}
	return choices
}

// expectedCarriedAgents is the carry the model holds an arm to: the watched
// agents of the caller's previous wakes, minus the requested ones, minus the
// agents whose report pointer is already in place (soho excludes them
// already-complete), minus the ones the roster no longer holds (soho's carry
// filter accepts a name while the roster line exists). Record order is kept.
func expectedCarriedAgents(watched, requested, roster []string, pointered map[string]bool) []string {
	requestedSet := map[string]bool{}
	for _, agent := range requested {
		requestedSet[agent] = true
	}
	out := []string{}
	for _, agent := range watched {
		if requestedSet[agent] || pointered[agent] || !slices.Contains(roster, agent) {
			continue
		}
		out = append(out, agent)
	}
	return out
}

// wakesDirOrder names the wake records under the session's wakes/ directory
// in directory order — the unsorted order os.File.ReadDir reports, the same
// order stopPreviousWakes reads (never a name sort). It returns nil with no
// session yet or an unreadable directory; the expectation then keeps the
// model's arm order.
func (t *trial) wakesDirOrder() []string {
	sess, err := t.sessDir()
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

// wakeArmExpectations computes, before the run, the two answers the check
// holds an arming to: the caller's live wakes a plain arm replaces, and the
// agents it carries. The product reads the wake records in the wakes/
// directory order (stopPreviousWakes' single pass), stops the caller's live
// wakes first and carries the still-pending agents of the caller's fired
// records after them (SOH-814), each group in that order — so the expectation
// orders the owner's wakes the same way: live records first, fired or gone
// records after, each group in the directory order handed in, wakes the
// directory does not name keeping the model's arm order at the end of their
// group. --add keeps the older reconciliation: it stops nothing and carries
// nothing, so both expectations are empty whatever the caller holds.
func (t *trial) wakeArmExpectations(a wakeAction, ownerWakes []wakeRec, rosterBefore []string, pointered map[string]bool, dirOrder []string) (replaced, carried []string) {
	if a.Add {
		return []string{}, []string{}
	}
	pos := make(map[string]int, len(dirOrder))
	for i, name := range dirOrder {
		pos[name] = i
	}
	live := []wakeRec{}
	fired := []wakeRec{}
	for _, w := range ownerWakes {
		if rec, ok := coreRecordOf(t.coreDir, w.Name); ok && rec.State == "live" {
			live = append(live, w)
		} else {
			fired = append(fired, w)
		}
	}
	byRecord := func(group []wakeRec) {
		sort.SliceStable(group, func(i, j int) bool {
			pi, oki := pos[group[i].Name]
			pj, okj := pos[group[j].Name]
			if !oki {
				return false
			}
			if !okj {
				return true
			}
			return pi < pj
		})
	}
	byRecord(live)
	byRecord(fired)
	replaced = []string{}
	watched := []string{}
	seen := map[string]bool{}
	for _, group := range [][]wakeRec{live, fired} {
		for _, w := range group {
			if rec, ok := coreRecordOf(t.coreDir, w.Name); ok && rec.State == "live" {
				replaced = append(replaced, w.Name)
			}
			for _, agent := range w.Agents {
				if !seen[agent] {
					seen[agent] = true
					watched = append(watched, agent)
				}
			}
		}
	}
	carried = expectedCarriedAgents(watched, a.Names, rosterBefore, pointered)
	return replaced, carried
}

// ---------------------------------------------------------------------------------------------
// The check.

// wakeFacts is everything the wake check reads: the snapshot the observe
// reported (bug included), the model's own record, and the fake core's truth
// about the children.
type wakeFacts struct {
	Snap      *wakeSnap
	Wakes     []wakeRec
	Events    []armEvent
	Settles   []settleEvent
	Reported  map[string]bool
	Pointered map[string]bool
	Live      []string
	Core      []coreRecord
	CoreDir   string
	// PointerOf and ReportedOf resolve the report facts per wake owner where
	// the model keys them by caller (the system model's two session state
	// dirs); nil falls back to the flat maps — the wake model's one session.
	PointerOf  func(owner, agent string) bool
	ReportedOf func(owner, agent string) bool
	// Guards are the system trial's guard events: the gone attribution binds
	// them to the wake's generation — a close guard after the wake's arm
	// stamp closed a watched agent the child observed gone. Nil in the wake
	// trial, whose stateless spawns never see a real gone observation and
	// whose model holds exactly the current generation.
	Guards []systemGuardEvent
}

// checkWake runs the wake invariants over the facts and reports the first
// broken one: name, message, expected and observed (nil when all hold). The
// obligations go both directions — a wake that must be there is, and one
// that must not is not.
func checkWake(f wakeFacts) (name, message string, expected, observed any) {
	want := slices.Clone(f.Live)
	sort.Strings(want)
	got := slices.Clone(f.Snap.Roster)
	sort.Strings(got)
	if n, msg, exp, obs := rosterFailure(want, got); n != "" {
		return n, msg, exp, obs
	}
	// wake-records-match: the observe's wake records are exactly the wakes
	// the model armed, with the agents each watches (both directions).
	expectedWakes := []wakeSnapRec{}
	for _, w := range f.Wakes {
		expectedWakes = append(expectedWakes, wakeSnapRec{Name: w.Name, Agents: slices.Clone(w.Agents), Owner: w.Owner, Carried: slices.Clone(w.Carried)})
	}
	sort.Slice(expectedWakes, func(i, j int) bool { return expectedWakes[i].Name < expectedWakes[j].Name })
	observedWakes := slices.Clone(f.Snap.Wakes)
	expectedByName := map[string]wakeSnapRec{}
	for _, rec := range expectedWakes {
		expectedByName[rec.Name] = rec
	}
	observedByName := map[string]wakeSnapRec{}
	for _, rec := range observedWakes {
		observedByName[rec.Name] = rec
	}
	problems := []string{}
	for name, w := range expectedByName {
		rec, ok := observedByName[name]
		if !ok {
			problems = append(problems, name+" missing from the observe")
			continue
		}
		if !slices.Equal(w.Agents, rec.Agents) {
			problems = append(problems, fmt.Sprintf("%s watches %v in the model but the observe reports %v", name, w.Agents, rec.Agents))
		}
		if rec.Owner != w.Owner {
			problems = append(problems, fmt.Sprintf("%s owner %q, observe reports %q", name, w.Owner, rec.Owner))
		}
	}
	for name := range observedByName {
		if _, ok := expectedByName[name]; !ok {
			problems = append(problems, name+" observed but never armed by the model")
		}
	}
	if len(problems) > 0 {
		return "wake-records-match", strings.Join(problems, "; "), expectedWakes, observedWakes
	}
	// one-live-wake-per-agent: at most one live wake child of one caller
	// watches any agent, and every live child of a caller has its record
	// (no orphan child). A worker spawn's fictional registration is no wake
	// child: the name is allocated, nothing runs, and the wake checks pass
	// it by.
	recordAgents := map[string][]string{}
	for _, rec := range f.Snap.Wakes {
		recordAgents[rec.Name] = rec.Agents
	}
	liveByOwnerAgent := map[string][]string{}
	for _, rec := range f.Core {
		if rec.State != "live" || rec.Fictional {
			continue
		}
		agents, ok := recordAgents[rec.Name]
		if !ok {
			return "no-orphan-wake-child", "the fake core holds a live wake child with no wake record: " + rec.Name, f.Core, rec
		}
		for _, agent := range agents {
			key := rec.Parent + " " + agent
			liveByOwnerAgent[key] = append(liveByOwnerAgent[key], rec.Name)
		}
	}
	for key, wakes := range liveByOwnerAgent {
		if len(wakes) > 1 {
			return "one-live-wake-per-agent", fmt.Sprintf("more than one live wake child watches %s: %s", key, strings.Join(wakes, ", ")), 1, len(wakes)
		}
	}
	// replaced-accurate and carried-accurate: every arming the model ran
	// named exactly the wakes and agents the model held before it.
	for _, ev := range f.Events {
		if ev.Kind != "armed" {
			continue
		}
		if !slicesEqualUnordered(ev.Replaced, ev.ExpectReplaced) {
			return "replaced-accurate", fmt.Sprintf("the arm for %v replaced %v, want exactly %v", ev.Requested, ev.Replaced, ev.ExpectReplaced), ev.ExpectReplaced, ev.Replaced
		}
		// The product records carried agents in record order (the wakes it
		// stopped, live stops first and fired records after, each group in
		// the records' order), so the comparison keeps that order: a carry
		// answering the same agents reversed fails (F4).
		if !slices.Equal(ev.Carried, ev.ExpectCarried) {
			return "carried-accurate", fmt.Sprintf("the arm for %v carried %v, want exactly %v", ev.Requested, ev.Carried, ev.ExpectCarried), ev.ExpectCarried, ev.Carried
		}
		// armed-name-accurate (SOH-852): the child landed on the name the
		// model expected from the core's live records before the run — the
		// first free name of the suffix walk. Another caller's live child of
		// the derived name never blocks the arm, and the arm never lands on
		// a taken name; the old already-armed answer belongs to this
		// caller's own recorded live wake, which a plain arm stops first.
		if ev.ExpectName != "" && ev.Name != ev.ExpectName {
			return "armed-name-accurate", fmt.Sprintf("the arm for %v landed on %s, want the free suffix name %s", ev.Requested, ev.Name, ev.ExpectName), ev.ExpectName, ev.Name
		}
	}
	// no-arm-when-complete: an agent whose report was already complete when
	// an arming ran is never armed by it — not requested, not carried — and
	// an all-complete request arms nothing at all. A wake armed before its
	// agent reported keeps watching it (that is the normal flow; the child
	// ends once the report lands).
	for _, ev := range f.Events {
		if ev.Kind != "armed" {
			continue
		}
		for _, agent := range ev.Agents {
			if ev.ReportedAtArm[agent] {
				return "no-arm-when-complete", fmt.Sprintf("the arm for %v armed %s, whose report was already complete", ev.Requested, agent), nil, ev
			}
		}
		allComplete := len(ev.Requested) > 0
		for _, agent := range ev.Requested {
			if !ev.ReportedAtArm[agent] {
				allComplete = false
			}
		}
		if allComplete {
			return "no-arm-when-complete", fmt.Sprintf("the arm for %v armed a wake although every requested report was already complete", ev.Requested), "not-armed", ev.Kind
		}
	}
	// child-ends-when-settled: a wake whose watched agents are settled right
	// now holds a finished record, and a finished child always ended on a
	// report some watched agent carried (the monotonic set: a release after
	// the end does not un-end it). The report facts resolve per wake owner
	// where the model keys them by caller.
	for _, w := range f.Wakes {
		rec, ok := coreRecordOf(f.CoreDir, w.Name)
		if !ok {
			return "child-ends-when-settled", "the wake " + w.Name + " holds no terminal record in the fake core", "a record", nil
		}
		view := map[string]bool{}
		for _, agent := range w.Agents {
			if f.PointerOf != nil {
				view[agent] = f.PointerOf(w.Owner, agent)
			} else {
				view[agent] = f.Pointered[agent]
			}
		}
		if wakeShouldExit(w, view) && rec.State != "finished" {
			return "child-ends-when-settled", fmt.Sprintf("the wake %s watches settled agents but its child is still %s", w.Name, rec.State), "finished", rec.State
		}
		if rec.State == "finished" {
			if !noteExists(f.CoreDir, w.Name) {
				return "child-ends-when-settled", "the finished wake " + w.Name + " left no exit note", "a note", nil
			}
			reportedOf := func(agent string) bool {
				reported := f.Reported[agent]
				if f.ReportedOf != nil {
					reported = f.ReportedOf(w.Owner, agent)
				}
				return reported
			}
			settledAny := false
			for _, agent := range w.Agents {
				if reportedOf(agent) {
					settledAny = true
				}
			}
			// The gone end: a closing release of a watched agent ends the
			// child on the gone observation exactly as a settled report ends
			// it, and the child's own captured output records the status it
			// observed. The end holds only under the product's own termination
			// rule — an `--any` wake on the first settled watched agent, every
			// other wake only when each watched agent is settled (report or
			// gone) — and the observations belong to the child's current
			// generation: the system trial's guards bind a close guard after
			// the wake's arm stamp to a watched agent the child observed gone.
			// A finished child with none of these ended for a reason the model
			// does not know — the failure stands.
			if !settledAny {
				gone := wakeGoneObservations(f.CoreDir, w, f.Guards != nil)
				justified := len(gone) > 0 && wakeEndJustified(w, func(agent string) bool {
					return reportedOf(agent) || gone[agent]
				})
				if justified && f.Guards != nil {
					justified = false
					for _, g := range f.Guards {
						if g.Op != "release" || !g.Close || g.Exit != 0 || g.Owner != w.Owner || g.At <= w.Gen {
							continue
						}
						if slices.Contains(w.Agents, g.Name) && gone[g.Name] {
							justified = true
							break
						}
					}
				}
				if !justified {
					return "child-ends-when-settled", fmt.Sprintf("the wake %s ended although no watched agent ever carried a complete report", w.Name), "a settled agent", w.Agents
				}
			}
		}
	}
	// settle-completes: every foreground settle the model ran printed its
	// done line.
	for _, ev := range f.Settles {
		if !ev.Done {
			return "settle-completes", "the foreground wait for " + ev.Name + " printed no done line", "done", ev
		}
	}
	return "", "", nil, nil
}

// wakeGoneObservations names the watched agents the wake child's own captured
// output records gone: the fake core captures the child's output under the
// trial's core directory (terminals/<name>.out), and the child's wait prints
// the status it observed per poll — a closing release of a watched agent ends
// the wait on `gone` exactly as a settled report ends it on `done`. Every
// line is parsed as that JSON (never a substring match): a line that does not
// parse proves nothing, and an agent the wake does not watch never counts — a
// gone line for another caller's worker is not this child's end. An unreadable
// output proves nothing and answers empty: the failure stands.
//
// A child that starts slowly can read the roster only after the release took
// the row away. It then ends at once and names the agent in one stderr line,
// which is read by its whole start and never by a part of it. The line counts
// only with lateStart, where guards tell a real release: a child that read a
// wrong state directory ends with the same line.
func wakeGoneObservations(coreDir string, w wakeRec, lateStart bool) map[string]bool {
	data, err := os.ReadFile(filepath.Join(coreDir, "terminals", w.Name+".out"))
	if err != nil {
		return nil
	}
	gone := map[string]bool{}
	for _, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(line)
		if rest, late := strings.CutPrefix(line, "soho: agent '"); late && lateStart {
			agent, _, late := strings.Cut(rest, "' is not in the roster (state dir: ")
			if late && slices.Contains(w.Agents, agent) {
				gone[agent] = true
			}
			continue
		}
		if !strings.HasPrefix(line, "{") {
			continue
		}
		var obs struct {
			Agent  string `json:"agent"`
			Status string `json:"status"`
		}
		if err := json.Unmarshal([]byte(line), &obs); err != nil {
			continue
		}
		if obs.Status == "gone" && slices.Contains(w.Agents, obs.Agent) {
			gone[obs.Agent] = true
		}
	}
	return gone
}

func slicesEqualUnordered(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	seen := map[string]int{}
	for _, v := range a {
		seen[v]++
	}
	for _, v := range b {
		seen[v]--
		if seen[v] < 0 {
			return false
		}
	}
	return true
}

// rosterFailure holds the roster invariants both directions: every live name
// present, every released or never-spawned name absent, no name twice.
func rosterFailure(want, got []string) (name, message string, expected, observed any) {
	counts := map[string]int{}
	for _, n := range got {
		counts[n]++
	}
	dupes := []string{}
	for _, n := range sortedKeys(counts) {
		if counts[n] > 1 {
			dupes = append(dupes, n+" x"+strconv.Itoa(counts[n]))
		}
	}
	if len(dupes) > 0 {
		return "no-duplicates", "the roster holds a name more than once: " + strings.Join(dupes, ", "), "one row per name", got
	}
	missing := []string{}
	for _, n := range want {
		if counts[n] == 0 {
			missing = append(missing, n)
		}
	}
	if len(missing) > 0 {
		return "spawned-present", "the roster is missing a live worker: " + strings.Join(missing, ", "), want, got
	}
	extra := []string{}
	for _, n := range got {
		if !slices.Contains(want, n) {
			extra = append(extra, n)
		}
	}
	if len(extra) > 0 {
		return "released-absent", "the roster still holds a released or never-spawned worker: " + strings.Join(extra, ", "), want, got
	}
	return "", "", nil, nil
}
