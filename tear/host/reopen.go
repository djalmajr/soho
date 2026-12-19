// The reopen model (SOH-823 stage 5b): `soho reopen <name>` over the real
// binary, holding the NoReopenGap property of docs/formal/README.md as a
// declared known bug (SOH-857) while the defect stands.
//
// cmdReopen (internal/cli/reopen.go) completes the release half — the old
// roster row retired, the old terminal closed — before the replacement
// spawn runs (internal/cli/reopen.go cmdReopen). At that boundary neither
// address holds a roster row; when the replacement spawn fails (or is
// uncertain) the failed spawnReopenedWorker prints the recovery command and
// re-raises, leaving that situation in place: the name is rostered by
// neither row. The model drives exactly that interleaving: a reopen whose
// replacement spawn the fake core refuses (FAKEHC_FAIL_REOPEN_SPAWN, set on
// the reopen invocation only) must leave the name rostered — the old row
// kept or a replacement row present — and today it does not. That failure
// is the known defect: the check raises it as a known bug named
// NoReopenGap with issue SOH-857, so tear masks the trial (--masks skip,
// the default) and the suite stays green while the defect stands. When the
// product keeps the row across the window (SOH-857 fixed), the same run no
// longer finds the gap and the test passes plainly: the masked summary line
// is the "still present" report, its absence the "fixed" one.
//
// The trial's worker spawns register their name in the fake core
// (FAKEHC_REGISTER_SPAWNS, the system trial's knob), so the replacement is
// matched by name and a new terminal: the fake core counts every
// registration per name (spawns/<name>), and the record turns live again
// only when a replacement really spawned.
package main

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

const (
	// reopenTestID is the reopen model test's identity in tear's report.
	reopenTestID = "reopen"
	// reopenMaxSteps bounds one reopen trial.
	reopenMaxSteps = 12
	// reopenKnownBug is the invariant the known defect breaks: after a
	// reopen of a rostered worker the name stays rostered.
	reopenKnownBug = "NoReopenGap"
	// reopenKnownIssue is the ticket the known bug is declared with.
	reopenKnownIssue = "SOH-857"
	// reopenRefusedExit is the exit the product gives a reopen of a name
	// the roster does not hold (internal/cli/reopen.go cmdReopen:
	// "agent '<name>' is not in the roster", DieFriction code 3).
	reopenRefusedExit = 3
)

// reopenNames is the worker-name pool of the reopen trial: three names, so
// a trial reopens, releases and refuses within its step budget.
var reopenNames = []string{"soh823-r0", "soh823-r1", "soh823-r2"}

// reopenAction is one action tear chose: spawn, release or reopen one
// pool name. Fail marks the reopen's replacement-spawn failure injection
// (the fake core refuses the replacement's terminal.run while
// FAKEHC_FAIL_REOPEN_SPAWN is set on that invocation).
type reopenAction struct {
	Op   string `json:"op"`
	Name string `json:"name"`
	Fail bool   `json:"fail,omitempty"`
}

// reopenEvent is one completed action's evidence, read from soho's real
// state and the fake core's records right after the command returned: the
// roster boundary of a reopen is judged here, never against a later step.
type reopenEvent struct {
	Name string // the worker the action named
	Op   string // "spawn", "release" or "reopen"
	Exit int    // the soho exit code
	// Refusal reports the reopen of a name the roster did not hold: the
	// product refused it (exit 3) and nothing changed.
	Refusal bool
	// ReplacementFailed reports a reopen whose release half completed but
	// whose replacement spawn failed (the warning line
	// "no replacement was spawned" on stderr — internal/cli/reopen.go
	// spawnReopenedWorker).
	ReplacementFailed bool
	RosterAfter       []string // the roster rows right after the action
	SpawnsAfter       int      // the fake core's registration count for the name
	CoreLive          bool     // the fake core still holds a live terminal for the name
}

// reopenModel is the reopen trial's record: every completed action's
// evidence, in order.
type reopenModel struct {
	events []reopenEvent
}

func newReopenModel() *reopenModel { return &reopenModel{} }

// reopenChoices offers the trial's actions from the model's own record of
// what is rostered now: spawns of any pool name, releases of a live one,
// reopens of a rostered one with the replacement spawn succeeding or
// failing, and a reopen of a name the roster does not hold (the refusal
// the product gives — E3.2 and the not-in-the-roster boundary).
func (m *reopenModel) choices(live []string) []any {
	choices := []any{}
	for _, n := range reopenNames {
		choices = append(choices, map[string]any{"weight": 3, "action": map[string]any{"op": "spawn", "name": n}})
		if slices.Contains(live, n) {
			choices = append(choices, map[string]any{"weight": 2, "action": map[string]any{"op": "release", "name": n}})
			choices = append(choices, map[string]any{"weight": 3, "action": map[string]any{"op": "reopen", "name": n, "fail": false}})
			choices = append(choices, map[string]any{"weight": 3, "action": map[string]any{"op": "reopen", "name": n, "fail": true}})
		} else {
			choices = append(choices, map[string]any{"weight": 1, "action": map[string]any{"op": "reopen", "name": n}})
		}
	}
	return choices
}

// reopenObserve is the trial's settle: the roster rows of the state dir,
// the same snapshot the roster test reports (names only, deterministic).
func (t *trial) reopenObserve() (map[string]any, error) {
	look, err := t.observe()
	if err != nil {
		return nil, err
	}
	return map[string]any{"names": look, "count": len(look)}, nil
}

// reopenAct performs one action against the real soho and records its
// boundary evidence. The reopen's replacement-failure injection rides the
// one invocation as an environment override: the fake core refuses the
// replacement's terminal.run while FAKEHC_FAIL_REOPEN_SPAWN is set, and
// every other invocation of the trial (and every other test) runs without
// it.
func (t *trial) reopenAct(id int, a reopenAction) (*Reply, error) {
	switch a.Op {
	case "spawn":
		out, _, code, err := t.sohoStreams([]string{"spawn", "implementer", "--kind", "pi", "--name", a.Name})
		if err != nil {
			return newReply(id, nil).failDefect(err.Error()), nil
		}
		if assertName := reopenActVerdict("spawn", true, code, false); assertName != "" {
			return newReply(id, []string{nodeName}).failAssert(assertName, actFailureMessage("spawn", a.Name, code, out), 0, code), nil
		}
		t.addReopenEvent(t.reopenEvent(a, code))
		return newReply(id, []string{nodeName}).okResult(actResult(code, out)), nil
	case "release":
		out, _, code, err := t.sohoStreams([]string{"release", a.Name, "--close"})
		if err != nil {
			return newReply(id, nil).failDefect(err.Error()), nil
		}
		// The release act answers by the same rule the roster, settle and
		// system trials use (the review's follow-up): the product refuses a
		// still working worker with no report on disk — the closing form of a
		// freshly spawned worker — with exit 3 (internal/cli/release.go:358-
		// 364), the expected reply the model keeps, and every other nonzero
		// is the plain assertion. The roster trial's missing-state answer
		// (exit 4 before any session state exists, main.go actRelease) cannot
		// occur here: a release rides a spawn, so the session state stands.
		if assertName := actReleaseVerdict(true, code); assertName != "" {
			return newReply(id, []string{nodeName}).failAssert(assertName, actFailureMessage("release", a.Name, code, out), 0, code), nil
		}
		t.addReopenEvent(t.reopenEvent(a, code))
		return newReply(id, []string{nodeName}).okResult(actResult(code, out)), nil
	case "reopen":
		before, err := t.observe()
		if err != nil {
			return newReply(id, nil).failDefect(err.Error()), nil
		}
		rostered := slices.Contains(before, a.Name)
		args := []string{"reopen", a.Name}
		var out, errs string
		var code int
		if a.Fail {
			// The failure injection rides this invocation alone: the fake
			// core refuses the replacement's terminal.run while
			// FAKEHC_FAIL_REOPEN_SPAWN is set on the soho process.
			out, errs, code, err = t.sohoStreams(args, "FAKEHC_FAIL_REOPEN_SPAWN=1")
		} else {
			out, errs, code, err = t.sohoStreams(args)
		}
		if err != nil {
			return newReply(id, nil).failDefect(err.Error()), nil
		}
		ev := t.reopenEvent(a, code)
		if !rostered {
			// The refusal path (E3.2 and the boundary): the product refuses
			// a name the roster does not hold and changes nothing. The
			// check holds the refusal's exit code.
			ev.Refusal = true
		} else if code != 0 && strings.Contains(errs, "no replacement was spawned") {
			// The release half completed and the replacement spawn failed:
			// the SOH-857 boundary, recorded as the event's evidence.
			ev.ReplacementFailed = true
		}
		if assertName := reopenActVerdict("reopen", rostered, code, ev.ReplacementFailed); assertName != "" {
			// A rostered reopen that failed outside the declared known-bug
			// boundary (the release half itself failed, or an unexpected
			// refusal): a plain assertion, never an OK reply.
			return newReply(id, []string{nodeName}).failAssert(assertName, actFailureMessage("reopen", a.Name, code, out+errs), 0, code), nil
		}
		t.addReopenEvent(ev)
		return newReply(id, []string{nodeName}).okResult(actResult(code, out)), nil
	default:
		return newReply(id, nil).failDefect("unknown action op: " + a.Op), nil
	}
}

// reopenActVerdict is the plain-assertion contract of the reopen trial's
// spawn and reopen acts (review F1): an act the model expects to succeed
// that exits nonzero is a named assertion failure, never an OK reply — with
// every spawn failing, the trial fails instead of passing vacuously. Two
// nonzero exits stay OK replies because the model expects them: the
// product's own refusal of an unrostered reopen (exit 3, the E3.2 boundary)
// and the rostered reopen whose replacement spawn failed — the SOH-857
// known-bug boundary, which the check raises as the known bug and tear
// masks. The release act no longer routes here: it answers by
// actReleaseVerdict, whose expected refusal of the closing form (exit 3,
// the working worker with no report) the trial reaches for real.
func reopenActVerdict(op string, rostered bool, code int, replacementFailed bool) string {
	if code == 0 {
		return ""
	}
	switch op {
	case "reopen":
		if !rostered || replacementFailed {
			return ""
		}
		return "act-reopen-failed"
	case "spawn":
		return "act-spawn-failed"
	default:
		return "act-release-failed"
	}
}

// actFailureMessage names the command, the worker, the exit and the output
// of a failed act — the assertion's identity evidence.
func actFailureMessage(op, name string, code int, out string) string {
	return fmt.Sprintf("soho %s %s exited %d: %s", op, name, code, first4KiB(out))
}

// reopenEvent builds one action's evidence: the exit, the roster right
// after the command, and the fake core's records for the name (the
// registration count and whether a terminal is still live). The caller
// stamps the event's verdict (Refusal, ReplacementFailed) and hands it to
// addReopenEvent, which records it — the evidence is complete before it
// reaches the model's record.
func (t *trial) reopenEvent(a reopenAction, code int) *reopenEvent {
	after, err := rosterIn(t.stateDir)
	if err != nil {
		after = nil
	}
	ev := &reopenEvent{
		Name:        a.Name,
		Op:          a.Op,
		Exit:        code,
		RosterAfter: after,
		SpawnsAfter: reopenSpawnCount(t.coreDir, a.Name),
	}
	if rec, ok := coreRecordOf(t.coreDir, a.Name); ok {
		ev.CoreLive = rec.State == "live"
	}
	return ev
}

// addReopenEvent records one completed event: the model's live set follows
// the real roster (the choices offer releases and reopens of what the state
// dir holds now).
func (t *trial) addReopenEvent(ev *reopenEvent) {
	t.live = slices.Clone(ev.RosterAfter)
	t.reopen.events = append(t.reopen.events, *ev)
}

// reopenSpawnCount reads the fake core's registration count for one name:
// the terminal the core allocated for the name, counted up per registration
// (fakehc spawns/<name>). No record, no count.
func reopenSpawnCount(coreDir, name string) int {
	data, err := os.ReadFile(filepath.Join(coreDir, "spawns", name))
	if err != nil {
		return 0
	}
	n, err := strconv.Atoi(strings.TrimSpace(string(data)))
	if err != nil || n < 0 {
		return 0
	}
	return n
}

// reopenFacts is what checkReopen judges: the trial's action evidence,
// each event's roster and core records read from the real state right
// after its command returned.
type reopenFacts struct {
	Events []reopenEvent
}

// checkReopen runs the reopen invariants at every quiet step, over the
// evidence the actions recorded:
//
//   - NoReopenGap (the known bug, SOH-857): after a reopen of a rostered
//     worker the name is rostered — the old row kept or a replacement row
//     present, read from soho's real state right after the action. When the
//     replacement spawn failed, the gap is the declared known defect: the
//     failure comes back flagged as the known bug NoReopenGap (issue
//     SOH-857) and tear masks it. A gap with the replacement succeeding is
//     not the known defect: it fails plainly.
//   - reopen-refusal: a reopen of a name the roster did not hold is refused
//     by the product (exit 3, nothing rostered by it).
//   - reopen-replacement (the identity): a reopen whose replacement
//     succeeded spawns a new terminal under the name — the fake core's
//     registration count rose and its record is live again.
//   - reopen-no-live-behind (the lifetime): a failed replacement leaves no
//     live fake terminal behind the name — checked before the known-bug
//     return and independently of it, so a live terminal behind the gap is
//     a plain failure even when the known bug also applies (review F3).
func checkReopen(f reopenFacts) (name, message string, expected, observed any, knownBug bool, issue string) {
	for _, ev := range f.Events {
		if ev.Op != "reopen" {
			continue
		}
		if ev.Refusal {
			if ev.Exit != reopenRefusedExit {
				return "reopen-refusal", fmt.Sprintf("reopen of the unrostered '%s' exited %d, want the product's refusal %d", ev.Name, ev.Exit, reopenRefusedExit), reopenRefusedExit, ev.Exit, false, ""
			}
			if slices.Contains(ev.RosterAfter, ev.Name) {
				return "reopen-refusal", fmt.Sprintf("the refused reopen of '%s' rostered it anyway", ev.Name), "not rostered", ev.RosterAfter, false, ""
			}
			continue
		}
		rostered := slices.Contains(ev.RosterAfter, ev.Name)
		if !rostered {
			if ev.CoreLive {
				// A live terminal behind the lost name is the lifetime
				// violation on its own — checked before the known-bug
				// return, so a live terminal behind the gap is never
				// masked (review F3).
				return "reopen-no-live-behind", fmt.Sprintf("the reopened '%s' left a live fake terminal behind a lost name", ev.Name), "no live terminal", ev.CoreLive, false, ""
			}
			if ev.ReplacementFailed {
				// The SOH-857 boundary: the release half completed, the
				// replacement failed, and neither row holds the name.
				return reopenKnownBug, fmt.Sprintf("reopen of '%s' with a failed replacement left the name rostered by neither row (SOH-857)", ev.Name), "rostered (old row kept or replacement row present)", ev.RosterAfter, true, reopenKnownIssue
			}
			return "no-reopen-gap", fmt.Sprintf("reopen of '%s' lost the name with the replacement succeeding", ev.Name), "rostered (replacement row present)", ev.RosterAfter, false, ""
		}
		if ev.ReplacementFailed {
			// The name stayed rostered (the fixed product keeps the row
			// across the window): NoReopenGap holds. A live terminal
			// behind a failed replacement is still the lifetime
			// violation, checked independently of the known bug.
			if ev.CoreLive {
				return "reopen-no-live-behind", fmt.Sprintf("the failed replacement of '%s' left a live fake terminal behind", ev.Name), "no live terminal", ev.CoreLive, false, ""
			}
			continue
		}
		if !ev.ReplacementFailed && ev.Exit == 0 {
			// The replacement succeeded: the name is rostered by the new
			// row, allocated as a new terminal under the name.
			if ev.SpawnsAfter < 2 {
				return "reopen-replacement", fmt.Sprintf("the reopened '%s' shows %d core registrations, want the replacement's own (2 or more)", ev.Name, ev.SpawnsAfter), ">= 2", ev.SpawnsAfter, false, ""
			}
			if !ev.CoreLive {
				return "reopen-replacement", fmt.Sprintf("the reopened '%s' holds no live terminal in the fake core", ev.Name), "live", ev.CoreLive, false, ""
			}
		}
	}
	return "", "", nil, nil, false, ""
}

// failKnownBug completes a reply as a failed check the host declares a
// known bug: the failure wire carries knownBug true and the issue, the
// reference's fields (the reference's knownBug wire field), so tear masks
// the trial per --masks instead of failing the run.
func (r *Reply) failKnownBug(name, message, issue string, expected, observed any) *Reply {
	r.OK = false
	r.Error = &ErrorBody{
		Kind:    "assert",
		Message: message,
		Failure: &Failure{Name: name, Message: message, Expected: expected, Observed: observed, KnownBug: true, Issue: issue},
	}
	return r
}
