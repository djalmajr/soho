// The settle model test (SOH-823 stage 3): how a worker's dispatched task
// settles, and what a forced release leaves held, modelled through the real
// soho binary against the fake hc.
//
// One trial spawns workers, dispatches a minimal task to each with the real
// `soho dispatch <agent> <brief> --no-wait`, has the worker write its report
// the way a worker does (the report file at the path the task-report pointer
// soho wrote), settles with the foreground `soho wait <agent>`, accepts with
// `soho accept <agent>` and releases with the plain `soho release <agent>`,
// `release --close` and `release --force` forms.
//
// The invariants are the ones docs/formal/worker_lifecycle.tla states and
// docs/formal/README.md maps to the code, checked at every quiet step, both
// directions, against the real state soho writes:
//
//   - WaitHasReport (worker_lifecycle.tla:384; README maps it to probeAgent,
//     internal/wait/wait.go): a settle answers done only with a complete
//     report on disk, never before;
//   - NoStaleSettlement (worker_lifecycle.tla:406; README maps it to
//     waitFor's report-time recheck): a settlement marker belongs to the
//     current task's report — the report-settled identity names it, and the
//     settled-at marker a new dispatch cleared (dispatchWaitFiles,
//     internal/cli/dispatch.go:48) never settles the new task;
//   - the acceptance record (internal/cli/accept.go:145): `soho accept`
//     writes <state>/accepted/<agent> only for a done, settled report, and
//     never for a report that is not complete;
//   - the SOH-434 warning (internal/cli/release.go:555, releaseOpenTask
//     :1241): `release --force` with an open task prints it naming the agent
//     exactly once; a release with no open task, and every release without
//     --force, never prints it;
//   - the roster invariants of the roster test (spawned-present,
//     released-absent, no-duplicates).
//
// The planted bug "stale-settle": the observe reports the previous task's
// settlement as the current one, so after a new dispatch (or a release that
// retired the settled task) the snapshot claims a settlement the model's own
// record does not have; the check catches it and Tear finds, shrinks and
// replays it with a tpbt1_ token.
package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
)

const (
	// settleTestID is the settle model test's identity in tear's report.
	settleTestID = "settle"
	// settleBugName is the settle test's planted bug: the observe reports the
	// previous task's settlement as the current one.
	settleBugName = "stale-settle"
	// settleMaxSteps bounds one settle trial.
	settleMaxSteps = 16
	// settleWaitTimeoutMs bounds the foreground settle wait: tear gives the
	// host 10 s to answer an act, a reported agent settles within two polls
	// (SOHO_WAIT_POLL_MS=500), and the timeout path exits 9 inside the bound.
	settleWaitTimeoutMs = 4000
	// settleWarnLine is the SOH-434 warning's shape, as the product prints it
	// on the release's stderr (internal/cli/release.go:555): the model counts
	// this line, naming the agent, on every release it runs.
	settleWarnLine = "soho: release: '%s' had an open task; anything it took outside soho (a lock, a lease, a queue ticket) is still held — check the project's holders"
)

// settleNames is the settle trial's worker pool: two names, so one trial's
// 16 steps carry full task chains (dispatch, report, settle, a second
// dispatch) densely enough for the planted bug's window to appear.
var settleNames = []string{"soh823-s0", "soh823-s1"}

// settleTask is one dispatched task: the brief the model wrote, the report
// path the task-report pointer soho named, and the state the model's own
// actions moved it through (open → reported → settled, retired by a release
// or an accepted close). WasSettled keeps the settled fact after a retire:
// the stale-settle bug reports the settlement of a task that was settled and
// is gone, so the memory outlives the state.
type settleTask struct {
	Agent      string
	Brief      string
	Report     string
	State      string // open | reported | settled | retired
	WasSettled bool
}

// Task states.
const (
	taskOpen     = "open"
	taskReported = "reported"
	taskSettled  = "settled"
	taskRetired  = "retired"
)

// settleActEvent is one action the model ran, with the expectations computed
// from the real state before the run and what the run answered. The wire
// carries no report path or timestamp: the events stay in the process, so a
// replay's exchanges never diverge on wall clock.
type settleActEvent struct {
	Op    string // dispatch | report | settle | accept | release
	Agent string
	Exit  int
	// StateBefore is the model's task state when the run started ("" for a
	// worker with no task).
	StateBefore string
	// dispatch: the task the run opened, and whether the settled-at marker
	// dispatchWaitFiles clears was really gone right after it.
	Task             int
	SettledAtCleared bool
	// settle and accept: the report-complete expectation from disk before the
	// run, and what the run answered (the done line's report path stays here,
	// never on the wire).
	ExpectDone bool
	Done       bool
	DoneReport string
	// accept: the accepted record's content before the run and whether it was
	// untouched when the run refused.
	AcceptedBefore    string
	AcceptedUnchanged bool
	// AcceptedAfter and AcceptedAfterOK hold the accepted record this accept
	// left, read right after it: a later accept of the same name rewrites the
	// file, so each event is checked against its own record.
	AcceptedAfter   string
	AcceptedAfterOK bool
	// release: the form, whether the task was open before the run (the
	// releaseOpenTask read) and the SOH-434 warning's occurrences.
	Force          bool
	Close          bool
	OpenTaskBefore bool
	WarnCount      int
}

// settleModel is the settle trial's own record: the tasks dispatched so far
// and the actions run over them.
type settleModel struct {
	tasks  []settleTask
	events []settleActEvent
}

func newSettleModel() *settleModel {
	return &settleModel{tasks: []settleTask{}, events: []settleActEvent{}}
}

// currentTask indexes the agent's current task: the last one a release or an
// accepted close has not retired, or -1 when it holds none.
func (m *settleModel) currentTask(agent string) int {
	for i := len(m.tasks) - 1; i >= 0; i-- {
		if m.tasks[i].Agent == agent && m.tasks[i].State != taskRetired {
			return i
		}
	}
	return -1
}

// stateBefore reads the agent's current task state ("" for none).
func (m *settleModel) stateBefore(agent string) string {
	if idx := m.currentTask(agent); idx >= 0 {
		return m.tasks[idx].State
	}
	return ""
}

// lastSettled indexes the agent's most recently settled task — settled and
// still held, or settled and retired (WasSettled outlives the retire): the
// settlement the stale-settle bug reports as current.
func (m *settleModel) lastSettled(agent string) (int, bool) {
	for i := len(m.tasks) - 1; i >= 0; i-- {
		if m.tasks[i].Agent == agent && m.tasks[i].WasSettled {
			return i, true
		}
	}
	return -1, false
}

// claim is the observe's settlement claim for one agent: whether its current
// task is settled, and by which task (the index, never the report path — a
// replay must not carry a wall-clock stamp).
type claim struct {
	Settled bool
	Task    int
}

// oracleClaim is the claim the model's own record holds: the current task is
// settled exactly when it exists and a done settle answered for it.
func (m *settleModel) oracleClaim(agent string) claim {
	if idx := m.currentTask(agent); idx >= 0 && m.tasks[idx].State == taskSettled {
		return claim{Settled: true, Task: idx}
	}
	return claim{Task: -1}
}

// ---------------------------------------------------------------------------------------------
// The actions.

// settleAction is one settle action tear selected: the op plus the worker it
// names and the release form (close, force).
type settleAction struct {
	Op    string `json:"op"`
	Name  string `json:"name"`
	Close bool   `json:"close"`
	Force bool   `json:"force"`
}

// settleAct performs one settle action against the real soho.
func (t *trial) settleAct(id int, a settleAction) (*Reply, error) {
	t.logTrialEvent("act", map[string]any{"action": a, "tasks": t.settle.tasks})
	switch a.Op {
	case "spawn":
		return t.actSpawn(id, a.Name)
	case "dispatch":
		return t.settleDispatch(id, a.Name)
	case "report":
		return t.settleReport(id, a.Name)
	case "settle":
		return t.settleSettle(id, a.Name)
	case "accept":
		return t.settleAccept(id, a.Name)
	case "release":
		return t.settleRelease(id, a)
	default:
		return newReply(id, nil).failDefect("unknown settle action op: " + a.Op), nil
	}
}

// settleDispatch writes a minimal brief and runs the real
// `soho dispatch <agent> <brief> --no-wait`: the task soho opens is the task
// the pointer's current names, and the settled-at marker dispatchWaitFiles
// clears is read back right after the run (NoStaleSettlement's anchor: a new
// dispatch never keeps the previous task's marker).
func (t *trial) settleDispatch(id int, name string) (*Reply, error) {
	m := t.settle
	if !slices.Contains(t.live, name) {
		return newReply(id, nil).failDefect("dispatch names a worker outside the roster: " + name), nil
	}
	brief := filepath.Join(t.dir, "briefs", name+"-"+strconv.Itoa(len(m.tasks)+1)+".md")
	if err := os.MkdirAll(filepath.Dir(brief), 0o700); err != nil {
		return newReply(id, nil).failDefect(err.Error()), nil
	}
	if err := os.WriteFile(brief, []byte(settleBrief(len(m.tasks)+1)), 0o600); err != nil {
		return newReply(id, nil).failDefect(err.Error()), nil
	}
	// SOH-920: on hc a --no-wait dispatch arms a wake observer by default.
	// This model settles only through the foreground wait, so the dispatch
	// runs with dispatch_wake=off: an observer would probe the report and
	// write its report-settled marker before the model's own settle.
	out, code, err := t.sohoAs([]string{"dispatch", name, brief, "--no-wait"}, "SOHO_DISPATCH_WAKE=off")
	if err != nil {
		return newReply(id, nil).failDefect(err.Error()), nil
	}
	if code != 0 {
		return newReply(id, nil).failDefect(fmt.Sprintf("soho dispatch %s exited %d: %s", name, code, first4KiB(out))), nil
	}
	sess, err := t.sessDir()
	if err != nil || sess == "" {
		return newReply(id, nil).failDefect("dispatch left no session state dir"), nil
	}
	report, ok := settlePointerCurrent(sess, name)
	if !ok || report == "" {
		return newReply(id, nil).failDefect("the dispatch left no task-report pointer naming a current report for " + name), nil
	}
	m.tasks = append(m.tasks, settleTask{Agent: name, Brief: brief, Report: report, State: taskOpen})
	_, settledAtThere := settleReadWaitMarker(sess, name, "settled-at")
	m.events = append(m.events, settleActEvent{
		Op: "dispatch", Agent: name, Exit: code, StateBefore: "",
		Task: len(m.tasks) - 1, SettledAtCleared: !settledAtThere,
	})
	return newReply(id, []string{nodeName}).okResult(dispatchWireResult(code, out)), nil
}

// dispatchWireResult keeps the dispatch's answer free of every wall-clock
// path (the composed brief and report names carry the dispatch stamp): the
// wire carries the result fields only.
func dispatchWireResult(code int, out string) map[string]any {
	res := map[string]any{"exit": code}
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "{") {
			continue
		}
		var m map[string]any
		if err := json.Unmarshal([]byte(line), &m); err != nil {
			continue
		}
		if status, _ := m["wait_status"].(string); status != "" {
			res["wait_status"] = status
		}
		for _, key := range []string{"agent", "kind", "role"} {
			if v, _ := m[key].(string); v != "" {
				res[key] = v
			}
		}
	}
	return res
}

// hardVerifyExit is soho's exit code for a done report whose Hard verify:
// check did not pass (SOH-944): settled, never accepted.
const hardVerifyExit = 16

// settleBrief is the minimal task brief: every section the dispatch lint
// names, so a clean trial's stderr stays clean and deterministic.
func settleBrief(n int) string {
	return "# Brief — settle model task " + strconv.Itoa(n) + "\n\n" +
		"## Goal\nOne bounded probe task of the SOH-823 settle model: take the brief and write the report.\n\n" +
		"## Expected result\n- [E1] The report exists at the path the dispatch line names.\n\n" +
		"## Owned files\n- none (probe task)\n\n" +
		"## Forbidden\n- no commit/push\n\n" +
		"## Test layers\n- model: n/a (probe task)\n\n" +
		"## Checklist\n- [x] nothing to do\n\n" +
		"## Report\nWrite the report to the path named in the dispatch line.\n"
}

// settleReport writes the worker's report at the path the task-report pointer
// soho recorded — the identity rule: the settlement is matched to the task by
// the report path soho writes, never by the agent name alone.
func (t *trial) settleReport(id int, name string) (*Reply, error) {
	m := t.settle
	idx := m.currentTask(name)
	if idx < 0 || m.tasks[idx].State != taskOpen {
		return newReply(id, nil).failDefect("report for " + name + " with no open task"), nil
	}
	report := m.tasks[idx].Report
	if err := os.MkdirAll(filepath.Dir(report), 0o700); err != nil {
		return newReply(id, nil).failDefect(err.Error()), nil
	}
	body := "# " + name + " report\n\n## Files changed\n\n- fixture report of the SOH-823 settle model trial.\n\n<!-- soho:report-complete -->\n"
	if err := os.WriteFile(report, []byte(body), 0o600); err != nil {
		return newReply(id, nil).failDefect(err.Error()), nil
	}
	m.tasks[idx].State = taskReported
	m.events = append(m.events, settleActEvent{Op: "report", Agent: name, Exit: 0, StateBefore: taskOpen, Task: idx})
	return newReply(id, []string{nodeName}).okResult(map[string]any{"reported": name}), nil
}

// settleSettle runs the foreground `soho wait <agent>` and records whether it
// answered done — and, from the disk before the run, whether a complete
// report was there to answer it with (WaitHasReport's both directions).
func (t *trial) settleSettle(id int, name string) (*Reply, error) {
	m := t.settle
	idx := m.currentTask(name)
	report := ""
	if idx >= 0 {
		report = m.tasks[idx].Report
	}
	expectDone := settleReportOnDisk(report)
	stateBefore := m.stateBefore(name)
	args := []string{"wait", name, "--timeout", strconv.Itoa(settleWaitTimeoutMs)}
	out, code, err := t.soho(args)
	if err != nil {
		return newReply(id, nil).failDefect(err.Error()), nil
	}
	done, doneReport, status := parseWaitLine(out, name)
	if (code == 0 || code == hardVerifyExit) && !done {
		return newReply(id, nil).failDefect("soho wait " + name + " exited " + strconv.Itoa(code) + " without a done line: " + first4KiB(out)), nil
	}
	if done && idx >= 0 {
		m.tasks[idx].State = taskSettled
		m.tasks[idx].WasSettled = true
	}
	m.events = append(m.events, settleActEvent{
		Op: "settle", Agent: name, Exit: code, StateBefore: stateBefore,
		Task: idx, ExpectDone: expectDone, Done: done, DoneReport: doneReport,
	})
	return newReply(id, []string{nodeName}).okResult(map[string]any{"exit": code, "status": status}), nil
}

// settleAccept runs `soho accept <agent>`: the product settles the report
// through the same wait entry, writes <state>/accepted/<agent> for a done,
// settled report and closes the worker — or exits 9 before writing anything
// when the report is not complete (internal/cli/accept.go:60-64).
func (t *trial) settleAccept(id int, name string) (*Reply, error) {
	m := t.settle
	idx := m.currentTask(name)
	report := ""
	if idx >= 0 {
		report = m.tasks[idx].Report
	}
	expectDone := settleReportOnDisk(report)
	stateBefore := m.stateBefore(name)
	sess, err := t.sessDir()
	if err != nil {
		return newReply(id, nil).failDefect(err.Error()), nil
	}
	before, _ := settleReadFile(filepath.Join(sess, "accepted", name))
	out, code, err := t.soho([]string{"accept", name})
	if err != nil {
		return newReply(id, nil).failDefect(err.Error()), nil
	}
	done, doneReport, _ := parseWaitLine(out, name)
	after, afterOK := settleReadFile(filepath.Join(sess, "accepted", name))
	if code == 0 {
		// The accepted close ends the generation like a release: every task
		// of the name retires (WasSettled outlives the retire for the bug).
		for i := range m.tasks {
			if m.tasks[i].Agent == name && m.tasks[i].State != taskRetired {
				m.tasks[i].State = taskRetired
			}
		}
		t.live = slices.DeleteFunc(t.live, func(n string) bool { return n == name })
		t.released = append(t.released, name)
	}
	if code == hardVerifyExit && done && idx >= 0 {
		m.tasks[idx].State = taskSettled
		m.tasks[idx].WasSettled = true
	}
	m.events = append(m.events, settleActEvent{
		Op: "accept", Agent: name, Exit: code, StateBefore: stateBefore,
		Task: idx, ExpectDone: expectDone, Done: done, DoneReport: doneReport,
		AcceptedBefore: before, AcceptedUnchanged: before == after && (before != "" || !afterOK),
		AcceptedAfter: after, AcceptedAfterOK: afterOK,
	})
	return newReply(id, []string{nodeName}).okResult(map[string]any{"exit": code, "accepted": code == 0 && afterOK}), nil
}

// settleRelease runs one release form. The open-task capture mirrors
// releaseOpenTask (internal/cli/release.go:1241) from the state soho wrote
// before the run, and the SOH-434 warning is counted on the streams after it.
func (t *trial) settleRelease(id int, a settleAction) (*Reply, error) {
	m := t.settle
	if !slices.Contains(t.live, a.Name) {
		return newReply(id, nil).failDefect("release names a worker outside the roster: " + a.Name), nil
	}
	sess, err := t.sessDir()
	if err != nil || sess == "" {
		return newReply(id, nil).failDefect("release with no session state dir"), nil
	}
	openBefore := settleOpenTask(sess, a.Name)
	stateBefore := m.stateBefore(a.Name)
	args := []string{"release", a.Name}
	if a.Close {
		args = append(args, "--close")
	}
	if a.Force {
		args = append(args, "--force")
	}
	stdout, stderr, code, err := t.sohoStreams(args)
	if err != nil {
		return newReply(id, nil).failDefect(err.Error()), nil
	}
	// A release the model expects to succeed that failed is a plain
	// assertion (review F1.5); the product's own working refusal of the
	// closing form (exit 3, internal/cli/release.go:359-364) is the one
	// expected nonzero: the name stays live and the task as it was, which
	// the roster and settlement invariants check.
	if assertName := actReleaseVerdict(a.Close, code); assertName != "" {
		return newReply(id, []string{nodeName}).failAssert(assertName, actFailureMessage("release", a.Name, code, stdout+stderr), 0, code), nil
	}
	warn := fmt.Sprintf(settleWarnLine, a.Name)
	warnCount := strings.Count(stdout, warn) + strings.Count(stderr, warn)
	if code == 0 {
		// The released worker's generation ends: every task of the name retires
		// (the identity rule — a later spawn of the name is a new generation
		// that starts without the old tasks, never with their reports).
		for i := range m.tasks {
			if m.tasks[i].Agent == a.Name && m.tasks[i].State != taskRetired {
				m.tasks[i].State = taskRetired
			}
		}
		t.live = slices.DeleteFunc(t.live, func(n string) bool { return n == a.Name })
		t.released = append(t.released, a.Name)
	}
	m.events = append(m.events, settleActEvent{
		Op: "release", Agent: a.Name, Exit: code, StateBefore: stateBefore,
		Force: a.Force, Close: a.Close, OpenTaskBefore: openBefore, WarnCount: warnCount,
	})
	return newReply(id, []string{nodeName}).okResult(map[string]any{"exit": code, "warned": warnCount > 0}), nil
}

// settleOpenTask mirrors releaseOpenTask (internal/cli/release.go:1241)
// against the state soho wrote: a task-report pointer whose current report is
// set is the canonical signal; without a valid pointer, a task-<agent> file
// wait has not marked done counts.
func settleOpenTask(sess, agent string) bool {
	if current, ok := settlePointerCurrent(sess, agent); ok {
		return current != ""
	}
	text, ok := settleReadFile(filepath.Join(sess, "task-"+agent))
	if !ok {
		return false
	}
	text = strings.TrimSpace(text)
	return text != "" && !strings.HasSuffix(text, "✓")
}

// settlePointerCurrent reads the task-report pointer's current report path.
func settlePointerCurrent(sess, agent string) (string, bool) {
	data, ok := settleReadFile(filepath.Join(sess, "task-report-"+agent+".json"))
	if !ok {
		return "", false
	}
	var rec struct {
		Current string `json:"current"`
	}
	if err := json.Unmarshal([]byte(data), &rec); err != nil {
		return "", false
	}
	return rec.Current, true
}

// settleReportOnDisk is the model's report-complete predicate — the one the
// WaitHasReport expectation is computed from: the report path exists and is
// not empty (reportNonEmpty, internal/wait/wait.go).
func settleReportOnDisk(report string) bool {
	if report == "" {
		return false
	}
	info, err := os.Stat(report)
	return err == nil && !info.IsDir() && info.Size() > 0
}

// settleReadWaitMarker reads one wait marker's content and presence
// (<state>/wait/<agent>.<name>, internal/wait/wait.go readWaitFile).
func settleReadWaitMarker(sess, agent, name string) (string, bool) {
	return settleReadFile(filepath.Join(sess, "wait", agent+"."+name))
}

// settleReadFile reads one file's content, trimmed of the trailing newline.
func settleReadFile(path string) (string, bool) {
	data, err := os.ReadFile(path)
	if err != nil {
		return "", false
	}
	return strings.TrimRight(string(data), "\n"), true
}

// parseWaitLine reads the wait command's JSON line for one agent: the done
// line (status done, with the report path) or the timeout line's status.
func parseWaitLine(out, agent string) (done bool, report, status string) {
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "{") {
			continue
		}
		var m struct {
			Agent  string `json:"agent"`
			Status string `json:"status"`
			Report string `json:"report"`
		}
		if err := json.Unmarshal([]byte(line), &m); err != nil || m.Agent != agent {
			continue
		}
		if m.Status == "done" {
			return true, m.Report, "done"
		}
		if m.Status == "timeout" {
			status = "timeout"
		} else if status == "" {
			status = m.Status
		}
	}
	return false, "", status
}

// ---------------------------------------------------------------------------------------------
// The observe (settle) snapshot.

// settleAgentSnap is one worker's slice of the snapshot: the roster row's
// presence, the task and settlement facts read from the real state, and the
// settlement claim — the field the stale-settle bug corrupts.
type settleAgentSnap struct {
	Name     string `json:"name"`
	Roster   bool   `json:"roster"`
	TaskOpen bool   `json:"task_open"`
	// ReportOnDisk: the pointer's current report file exists and is not
	// empty. SettledAt and ReportSettledCurrent are the wait markers' truth.
	Accepted             bool `json:"accepted"`
	ClaimSettled         bool `json:"claim_settled"`
	ClaimTask            int  `json:"claim_task"`
	ReportOnDisk         bool `json:"report_on_disk"`
	SettledAt            bool `json:"settled_at"`
	ReportSettledCurrent bool `json:"report_settled_current"`
}

// settleSnap is the settle trial's observe: the roster rows and every pool
// worker's state facts. No wall-clock field rides along (the report paths and
// the marker identities stay in the process), so --twice stays deterministic.
type settleSnap struct {
	Roster []string          `json:"roster"`
	Agents []settleAgentSnap `json:"agents"`
}

// settleObserve reads the roster and the state dir's settlement facts for
// every pool worker. Under the planted bug the settlement claim reports the
// previous task's settlement as the current one.
func (t *trial) settleObserve() (*settleSnap, error) {
	roster, err := t.observe()
	if err != nil {
		return nil, err
	}
	sess, err := t.sessDir()
	if err != nil {
		return nil, err
	}
	live := map[string]bool{}
	for _, n := range t.live {
		live[n] = true
	}
	snap := &settleSnap{Roster: roster, Agents: []settleAgentSnap{}}
	for _, name := range settleNames {
		f := settleAgentSnap{Name: name, Roster: live[name], ClaimTask: -1}
		if sess != "" {
			current, hasPointer := settlePointerCurrent(sess, name)
			if hasPointer {
				f.TaskOpen = current != ""
				f.ReportOnDisk = settleReportOnDisk(current)
			}
			if _, present := settleReadWaitMarker(sess, name, "settled-at"); present {
				f.SettledAt = true
			}
			if identity, present := settleReadWaitMarker(sess, name, "report-settled"); present && hasPointer {
				f.ReportSettledCurrent = settleMarkerReport(identity) == current && current != ""
			}
			if _, present := settleReadFile(filepath.Join(sess, "accepted", name)); present {
				f.Accepted = true
			}
		}
		if c := t.settle.oracleClaim(name); c.Settled {
			f.ClaimSettled, f.ClaimTask = true, c.Task
		}
		snap.Agents = append(snap.Agents, f)
	}
	if t.bug == settleBugName {
		applyStaleSettle(snap, t.settle)
	}
	return snap, nil
}

// applyStaleSettle plants the bug: the snapshot's claim reports the most
// recently settled task as the current one even when the agent's current task
// is another (a second dispatch) or none (the settled task retired) — the
// previous task's settlement answered as current. An agent that never settled
// keeps the truth, so a trial without a settlement loses nothing (the
// drop-carry rule).
func applyStaleSettle(snap *settleSnap, m *settleModel) {
	for i, f := range snap.Agents {
		idx, ok := m.lastSettled(f.Name)
		if !ok {
			continue
		}
		if current := m.currentTask(f.Name); current == idx {
			continue
		}
		snap.Agents[i].ClaimSettled = true
		snap.Agents[i].ClaimTask = idx
	}
}

// settleMarkerReport reads the report path out of a report-settled identity
// (size, modtime and the quoted path — reportIdentity,
// internal/wait/wait.go:564; only the quoted path is read, the modtime is
// wall clock and stays out of every snapshot).
func settleMarkerReport(identity string) string {
	parts := strings.Split(identity, "\t")
	if len(parts) < 3 {
		return ""
	}
	quoted, err := strconv.Unquote(parts[2])
	if err != nil {
		return ""
	}
	return quoted
}

// ---------------------------------------------------------------------------------------------
// The choices.

// settleChoices offers the state-aware action set over the two-name pool:
// spawn what is not up, dispatch what holds no open task (a settled task
// takes a second dispatch — the stale-settle window), report the open task,
// settle it (before or after the report), accept it, and release it in the
// plain, --close and --force forms. The order is the pool's, so the same
// quiet state always offers the same choices.
func (t *trial) settleChoices() []any {
	m := t.settle
	choices := []any{}
	live := map[string]bool{}
	for _, n := range t.live {
		live[n] = true
	}
	for _, n := range settleNames {
		if !live[n] {
			choices = append(choices, map[string]any{"weight": 3, "action": map[string]any{"op": "spawn", "name": n}})
			continue
		}
		switch m.stateBefore(n) {
		case "":
			// The boundary: a worker with no task takes its first dispatch.
			choices = append(choices, map[string]any{"weight": 4, "action": map[string]any{"op": "dispatch", "name": n}})
		case taskOpen:
			choices = append(choices, map[string]any{"weight": 4, "action": map[string]any{"op": "report", "name": n}})
			choices = append(choices, map[string]any{"weight": 2, "action": map[string]any{"op": "settle", "name": n}})
			choices = append(choices, map[string]any{"weight": 1, "action": map[string]any{"op": "accept", "name": n}})
		case taskReported:
			choices = append(choices, map[string]any{"weight": 4, "action": map[string]any{"op": "settle", "name": n}})
			choices = append(choices, map[string]any{"weight": 2, "action": map[string]any{"op": "accept", "name": n}})
		case taskSettled:
			// The second dispatch over a settled task: the old markers stay
			// on disk and must never settle the new task (F1.3).
			choices = append(choices, map[string]any{"weight": 3, "action": map[string]any{"op": "dispatch", "name": n}})
			choices = append(choices, map[string]any{"weight": 2, "action": map[string]any{"op": "settle", "name": n}})
			choices = append(choices, map[string]any{"weight": 2, "action": map[string]any{"op": "accept", "name": n}})
		}
		if m.stateBefore(n) != "" {
			choices = append(choices, map[string]any{"weight": 2, "action": map[string]any{"op": "release", "name": n}})
			choices = append(choices, map[string]any{"weight": 2, "action": map[string]any{"op": "release", "name": n, "close": true}})
			choices = append(choices, map[string]any{"weight": 2, "action": map[string]any{"op": "release", "name": n, "force": true}})
		}
	}
	return choices
}

// ---------------------------------------------------------------------------------------------
// The check.

// settleFacts is everything the settle check reads: the snapshot the observe
// reported (bug included), the model's own tasks and events, the roster and
// the session state dir the markers, pointers and records live in.
type settleFacts struct {
	Snap    *settleSnap
	Tasks   []settleTask
	Events  []settleActEvent
	Live    []string
	SessDir string
}

// checkSettle runs the settle invariants over the facts and reports the
// first broken one: name, message, expected and observed (nil when all
// hold). Every message names agents, task indices and words only — never a
// report path or a timestamp — so a replay's failing exchange stays
// identical.
func checkSettle(f settleFacts) (name, message string, expected, observed any) {
	want := slices.Clone(f.Live)
	sort.Strings(want)
	got := slices.Clone(f.Snap.Roster)
	sort.Strings(got)
	if n, msg, exp, obs := rosterFailure(want, got); n != "" {
		return n, msg, exp, obs
	}
	m := &settleModel{tasks: f.Tasks, events: f.Events}
	if n, msg, exp, obs := checkWaitHasReport(f); n != "" {
		return n, msg, exp, obs
	}
	if n, msg, exp, obs := checkNoStaleSettlement(f, m); n != "" {
		return n, msg, exp, obs
	}
	if n, msg, exp, obs := checkAcceptRecord(f); n != "" {
		return n, msg, exp, obs
	}
	if n, msg, exp, obs := checkForceWarning(f, m); n != "" {
		return n, msg, exp, obs
	}
	return "", "", nil, nil
}

// checkWaitHasReport holds WaitHasReport (docs/formal/worker_lifecycle.tla:384):
// every settle answered done exactly when a complete report was on disk
// before it ran, and every done line names the report the model's own task
// recorded — the settlement matched to the task by the report path, never by
// the agent name alone.
func checkWaitHasReport(f settleFacts) (name, message string, expected, observed any) {
	for _, ev := range f.Events {
		if ev.Op != "settle" {
			continue
		}
		if ev.Done != ev.ExpectDone {
			if ev.Done {
				return "wait-has-report", "the settle of " + ev.Agent + " (task " + strconv.Itoa(ev.Task) + ") answered done with no complete report on disk", "not done", ev
			}
			return "wait-has-report", "the settle of " + ev.Agent + " (task " + strconv.Itoa(ev.Task) + ") stayed pending although a complete report was on disk", "done", ev
		}
		if !ev.Done {
			continue
		}
		if !settleReportOnDisk(ev.DoneReport) {
			return "wait-has-report", "the done line of " + ev.Agent + " names a report that is not on disk (or empty)", "a complete report", nil
		}
		if ev.Task < 0 || ev.Task >= len(f.Tasks) || f.Tasks[ev.Task].Report != ev.DoneReport {
			return "wait-has-report", "the done line of " + ev.Agent + " names a report outside its own task's recorded report", "the task's report", ev
		}
	}
	return "", "", nil, nil
}

// checkNoStaleSettlement holds NoStaleSettlement
// (docs/formal/worker_lifecycle.tla:406): the observe's settlement claim is
// the model's own record — the previous task's settlement is never reported
// as current after a new dispatch or a retired task — and the disk facts the
// snapshot reports agree with the state soho wrote: the settled-at a dispatch
// cleared is gone, the report-settled identity names a report of that agent's
// own tasks, a marker naming the current report only stands for a task the
// model settled, and the accepted flag matches the record on disk.
func checkNoStaleSettlement(f settleFacts, m *settleModel) (name, message string, expected, observed any) {
	for _, snap := range f.Snap.Agents {
		agent := snap.Name
		// The claim against the model's record: the planted bug's divergence.
		want := m.oracleClaim(agent)
		got := claim{Settled: snap.ClaimSettled, Task: snap.ClaimTask}
		if got.Settled != want.Settled || (want.Settled && got.Task != want.Task) {
			current := m.currentTask(agent)
			state := "none"
			if current >= 0 {
				state = f.Tasks[current].State
			}
			return "no-stale-settlement", "the observe claims task " + strconv.Itoa(got.Task) + " settled " + agent + ", but its current task (" + strconv.Itoa(current) + ", " + state + ") is not settled", want, got
		}
		if f.SessDir == "" {
			continue
		}
		current, hasPointer := settlePointerCurrent(f.SessDir, agent)
		if hasPointer {
			if snap.TaskOpen != (current != "") {
				return "no-stale-settlement", "the observe's task_open for " + agent + " disagrees with the task-report pointer on disk", current != "", snap.TaskOpen
			}
			if snap.ReportOnDisk != settleReportOnDisk(current) {
				return "no-stale-settlement", "the observe's report_on_disk for " + agent + " disagrees with the pointer's current report on disk", settleReportOnDisk(current), snap.ReportOnDisk
			}
		} else if snap.TaskOpen || snap.ReportOnDisk {
			return "no-stale-settlement", "the observe claims an open task for " + agent + " with no task-report pointer on disk", "no pointer", snap
		}
		if _, present := settleReadWaitMarker(f.SessDir, agent, "settled-at"); present {
			return "no-stale-settlement", "the settled-at marker of " + agent + " stands: a dispatch clears it (dispatchWaitFiles) and no settle of this model reports settled-no-report", "absent", "present"
		}
		if identity, present := settleReadWaitMarker(f.SessDir, agent, "report-settled"); present {
			named := settleMarkerReport(identity)
			if !taskReportOf(f.Tasks, agent, named) {
				return "no-stale-settlement", "the report-settled marker of " + agent + " names a report outside its own tasks'", "a task's report", named != ""
			}
			if named == current && current != "" {
				idx := m.currentTask(agent)
				if idx < 0 || f.Tasks[idx].State != taskSettled {
					return "no-stale-settlement", "the report-settled marker of " + agent + " names its current report although the model never settled that task", "settled", "marker"
				}
			}
			if snap.ReportSettledCurrent != (named == current && current != "") {
				return "no-stale-settlement", "the observe's report_settled_current for " + agent + " disagrees with the marker on disk", named == current && current != "", snap.ReportSettledCurrent
			}
		}
		if _, present := settleReadFile(filepath.Join(f.SessDir, "accepted", agent)); present != snap.Accepted {
			return "no-stale-settlement", "the observe's accepted flag for " + agent + " disagrees with the accepted record on disk", present, snap.Accepted
		}
	}
	return "", "", nil, nil
}

// checkAcceptRecord holds the acceptance obligation: `soho accept` writes
// <state>/accepted/<agent> only for a done, settled report — an accept that
// ran without a complete report exits non-zero and leaves the record exactly
// as it was, and an accepted record always names the done line's report, the
// report of its agent's own task (internal/cli/accept.go:145).
func checkAcceptRecord(f settleFacts) (name, message string, expected, observed any) {
	for _, ev := range f.Events {
		if ev.Op != "accept" {
			continue
		}
		// A failed hard check settles a complete report without accepting it.
		notAccepted := ev.Exit == hardVerifyExit && ev.Done
		if (ev.Exit == 0 || notAccepted) != ev.ExpectDone {
			return "accept-record", "the accept of " + ev.Agent + " exited " + strconv.Itoa(ev.Exit) + " although its report-complete expectation was " + boolWord(ev.ExpectDone), "accept matches the report on disk", ev
		}
		if ev.Exit != 0 {
			if !ev.AcceptedUnchanged {
				return "accept-record", "the refused accept of " + ev.Agent + " changed the accepted record", ev.AcceptedBefore, "changed"
			}
			continue
		}
		record, ok := ev.AcceptedAfter, ev.AcceptedAfterOK
		if !ok {
			return "accept-record", "the accepted accept of " + ev.Agent + " left no accepted record", "a record", nil
		}
		report, _, _ := strings.Cut(record, "\t")
		if report != ev.DoneReport {
			return "accept-record", "the accepted record of " + ev.Agent + " names a report other than the done line's", "the done line's report", "another"
		}
		if ev.Task < 0 || ev.Task >= len(f.Tasks) || f.Tasks[ev.Task].Report != report {
			return "accept-record", "the accepted record of " + ev.Agent + " names a report outside its own task's recorded report", "the task's report", "another"
		}
	}
	return "", "", nil, nil
}

// checkForceWarning holds the SOH-434 obligation (internal/cli/release.go:555):
// `release --force` with an open task prints the warning naming the agent
// exactly once; a force with no open task, and every release without --force,
// never prints it. The open-task capture is cross-checked against the model's
// own task state, so a misread disk cannot hide behind a wrong expectation.
func checkForceWarning(f settleFacts, m *settleModel) (name, message string, expected, observed any) {
	for _, ev := range f.Events {
		if ev.Op != "release" {
			continue
		}
		if ev.Force {
			if ev.WarnCount != 0 && !ev.OpenTaskBefore {
				return "soh434-force-warning", "release --force of " + ev.Agent + " printed the open-task warning although no task was open", "no warning", ev.WarnCount
			}
			if ev.OpenTaskBefore && ev.WarnCount != 1 {
				return "soh434-force-warning", "release --force of " + ev.Agent + " printed the open-task warning " + strconv.Itoa(ev.WarnCount) + " times, want exactly once", 1, ev.WarnCount
			}
		} else if ev.WarnCount != 0 {
			return "soh434-force-warning", "a release of " + ev.Agent + " without --force printed the open-task warning", "no warning", ev.WarnCount
		}
		// The capture agrees with the model's task state: an open task is
		// exactly a task a release or an accepted close has not retired.
		if ev.OpenTaskBefore != (ev.StateBefore != "") {
			return "soh434-force-warning", "the open-task capture for " + ev.Agent + " disagrees with the model's task state", ev.StateBefore != "", ev.OpenTaskBefore
		}
	}
	return "", "", nil, nil
}

// taskReportOf reports whether named is one of the agent's task reports.
func taskReportOf(tasks []settleTask, agent, named string) bool {
	if named == "" {
		return false
	}
	for _, task := range tasks {
		if task.Agent == agent && task.Report == named {
			return true
		}
	}
	return false
}

func boolWord(b bool) string {
	if b {
		return "complete"
	}
	return "incomplete"
}
