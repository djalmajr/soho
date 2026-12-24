// The comeback model (SOH-998 stage 1): a worker released without --close
// keeps its terminal, `soho dispatch` and `soho reopen` bring it back, and it
// never acts on itself, over the real soho binary and the fake core.
//
// One trial runs one orchestrator and up to three requested names in a build
// lane the trial sizes itself (comebackLane), so a comeback also meets a full
// lane. Two names share a role; the third has another role, and each has its
// own folder, so a row that came back with another worker's fields shows.
//
// Every action carries its caller: the orchestrator, or the worker's own
// terminal (caller "self"), which only release, reopen and accept of itself
// use. The fake core gives a worker's terminal its name as address, so the
// same terminal is the address plus the core's registration count of the name.
//
// The model keeps one record per worker (live, released or closed, its task
// and what it was opened with) and compares it with the files soho writes. The
// exit codes it expects are the documented ones (skills/soho/references/
// commands.md, feature-map.md and docs/guide.md). An exit no invariant below
// owns fails the act by name (act-<op>-exit).
//
//   - never-on-itself: a self action is refused and leaves the roster, the
//     released list, the terminal and the accepted record as they were;
//   - one-row: a live terminal has one row at most over the roster and the
//     released list, and no two live rows share a name;
//   - comeback-keeps-the-worker: a dispatch that brings a worker back rosters
//     the same terminal, with the whole row it had at the release;
//   - closed-stays-closed: the terminal of a closed worker is gone at every
//     step, and a dispatch never brings the worker back.
//
// The planted bug "kept-released-row": the observe reports the released row of
// a worker that came back as if it were still there.
//
// Limits of the fake core: a worker released in the middle of a task reads
// idle there, so the "not idle" refusal of a comeback is not reached. A failed
// replacement in reopen (SOH-857) belongs to the reopen test.
package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
)

const (
	// comebackTestID is the comeback model test's identity in tear's report.
	comebackTestID = "comeback"
	// comebackBugName is the comeback test's planted bug.
	comebackBugName = "kept-released-row"
	// comebackMaxSteps bounds one comeback trial.
	comebackMaxSteps = 14
	// comebackLane is the size the trial gives the build lane.
	comebackLane = 2
	// comebackSelf is the caller of a self action: the worker's own terminal.
	comebackSelf = "self"
	// comebackKind is the assistant of every worker (the fake pi).
	comebackKind = "pi"
)

// The documented exit codes of the actions.
const (
	comebackSelfExit     = 2  // release, reopen or accept of the terminal it runs in
	comebackUnknownExit  = 3  // the name is not in the roster
	comebackWorkingExit  = 3  // a close of a working worker with no report
	comebackNoReportExit = 9  // accept without a complete report
	comebackBusyExit     = 10 // a new brief over an open task, or a full lane
)

// comebackRequest is one name the trial asks spawn for.
type comebackRequest struct{ Name, Role, Folder string }

// comebackPool holds two workers of one role (F1.2) and one of another.
var comebackPool = []comebackRequest{
	{"soh998-c0", "implementer", "a"},
	{"soh998-c1", "implementer", "b"},
	{"soh998-c2", "scouter", "c"},
}

// Worker states.
const (
	comebackLive     = "live"
	comebackReleased = "released"
	comebackClosed   = "closed"
)

// comebackWorker is the model's record of one worker.
type comebackWorker struct {
	Name     string
	State    string
	Task     string // "", taskOpen or taskReported
	Terminal string
	Gen      int // the core's registration count of the name at its opening
	Role     string
	Folder   string
	Back     bool   // it came back after its last release
	Row      string // its roster row as the last release without --close found it
}

// comebackAction is one action tear selected; Caller is "" for the
// orchestrator and comebackSelf for the worker's own terminal.
type comebackAction struct {
	Op     string `json:"op"` // spawn | release | dispatch | reopen | report | accept
	Name   string `json:"name"`
	Close  bool   `json:"close,omitempty"`
	Caller string `json:"caller,omitempty"`
}

// comebackState is what a self action must leave as it was, read whole.
type comebackState struct{ Roster, Released, Terminal, Accepted string }

// comebackRosterRow is one roster row's identity fields.
type comebackRosterRow struct {
	Terminal string `json:"terminal"`
	Gen      int    `json:"gen"`
	Role     string `json:"role"`
	Kind     string `json:"kind"`
	Folder   string `json:"folder"`
	Live     bool   `json:"live"`
	// Line is the whole row. It holds a path and a stamp, so it stays off the
	// wire and out of every message.
	Line string `json:"-"`
}

// comebackEvent is one action a check judges: a self action, or a dispatch of
// a worker that was out of the roster.
type comebackEvent struct {
	Action        comebackAction
	Worker        comebackWorker // the record before the run
	Exit, Want    int
	Before, After comebackState       // self actions
	Rows          []comebackRosterRow // dispatch: the roster rows of the name after it
	TerminalLive  bool                // dispatch: a live terminal has the name after it
}

// comebackModel is the trial's record.
type comebackModel struct {
	workers []*comebackWorker // in opening order, one per final name
	events  []comebackEvent
	briefs  int
	reach   map[string]int // the actions of the trial, per comebackReachKey
}

func newComebackModel() *comebackModel { return &comebackModel{reach: map[string]int{}} }

func (m *comebackModel) worker(name string) *comebackWorker {
	for _, w := range m.workers {
		if w.Name == name {
			return w
		}
	}
	return nil
}

// laneFull reports whether the workers in the team fill the trial's lane.
func (m *comebackModel) laneFull() bool {
	n := 0
	for _, w := range m.workers {
		if w.State == comebackLive {
			n++
		}
	}
	return n >= comebackLane
}

// ---------------------------------------------------------------------------------------------
// The choices.

// choices offers what the record allows, in pool and opening order: the same
// quiet state always offers the same list.
func (m *comebackModel) choices() []any {
	out := []any{}
	add := func(weight int, a comebackAction) {
		out = append(out, map[string]any{"weight": weight, "action": a})
	}
	for _, r := range comebackPool {
		// A released name stays taken in the core: its spawn opens a second
		// worker under the next free name.
		if w := m.worker(r.Name); w == nil || w.State == comebackClosed {
			add(5, comebackAction{Op: "spawn", Name: r.Name})
		} else if w.State == comebackReleased {
			add(1, comebackAction{Op: "spawn", Name: r.Name})
		}
	}
	for _, w := range m.workers {
		n := w.Name
		switch w.State {
		case comebackLive:
			add(4, comebackAction{Op: "release", Name: n})
			add(2, comebackAction{Op: "release", Name: n, Close: true})
			add(1, comebackAction{Op: "reopen", Name: n})
			if w.Task == taskOpen {
				add(7, comebackAction{Op: "report", Name: n})
				add(1, comebackAction{Op: "dispatch", Name: n})
			} else {
				add(3, comebackAction{Op: "dispatch", Name: n})
			}
			if w.Task == taskReported {
				add(8, comebackAction{Op: "accept", Name: n})
			} else {
				add(1, comebackAction{Op: "accept", Name: n})
			}
		case comebackReleased:
			add(6, comebackAction{Op: "dispatch", Name: n})
			add(3, comebackAction{Op: "reopen", Name: n})
			add(2, comebackAction{Op: "release", Name: n, Close: true})
		case comebackClosed:
			add(2, comebackAction{Op: "dispatch", Name: n})
		}
		if w.State != comebackClosed {
			add(1, comebackAction{Op: "release", Name: n, Caller: comebackSelf})
			add(1, comebackAction{Op: "release", Name: n, Close: true, Caller: comebackSelf})
			add(1, comebackAction{Op: "reopen", Name: n, Caller: comebackSelf})
			add(1, comebackAction{Op: "accept", Name: n, Caller: comebackSelf})
		}
	}
	return out
}

// ---------------------------------------------------------------------------------------------
// The actions.

// want is the documented exit of one action over the record. A plain release
// or an accept a released worker runs on itself names a worker that is not in
// the roster, and gets that refusal: commands.md gives the self refusal of a
// released terminal to reopen and release --close.
func (m *comebackModel) want(a comebackAction, w *comebackWorker) int {
	if a.Op == "spawn" {
		if m.laneFull() {
			return comebackBusyExit
		}
		return 0
	}
	if a.Caller == comebackSelf {
		if w.State == comebackReleased && (a.Op == "accept" || a.Op == "release" && !a.Close) {
			return comebackUnknownExit
		}
		return comebackSelfExit
	}
	switch {
	case w.State == comebackClosed:
		return comebackUnknownExit
	case w.State == comebackReleased && a.Op == "release":
		return 0
	case w.State == comebackReleased:
		if m.laneFull() {
			return comebackBusyExit
		}
		return 0
	case a.Op == "dispatch" && w.Task == taskOpen:
		return comebackBusyExit
	case a.Op == "accept" && w.Task != taskReported:
		return comebackNoReportExit
	case w.Task == taskOpen && (a.Op == "reopen" || a.Op == "release" && a.Close):
		return comebackWorkingExit
	}
	return 0
}

// comebackReachKey names one action by its caller, its form and the state it
// met: the count of a run is kept per key.
func comebackReachKey(a comebackAction, w comebackWorker, exit int) string {
	key := a.Op
	if a.Close {
		key += "--close"
	}
	if a.Caller == comebackSelf {
		key = "self:" + key
	}
	if w.State != "" {
		key += "/" + w.State
	}
	return key + "=" + strconv.Itoa(exit)
}

// comebackAct runs one action against the real soho and moves the record.
func (t *trial) comebackAct(id int, a comebackAction) (*Reply, error) {
	m := t.comeback
	t.logTrialEvent("act", a)
	defect := func(message string) (*Reply, error) { return newReply(id, nil).failDefect(message), nil }
	if a.Caller != "" && a.Caller != comebackSelf {
		return defect("unknown caller: " + a.Caller)
	}
	w := m.worker(a.Name)
	var request comebackRequest
	switch a.Op {
	case "spawn":
		for _, r := range comebackPool {
			if r.Name == a.Name {
				request = r
			}
		}
		if request.Name == "" || a.Caller != "" {
			return defect("spawn is the orchestrator's, of a pool name: " + a.Name)
		}
	case "release", "reopen", "accept":
		if w == nil || a.Caller == comebackSelf && w.State == comebackClosed {
			return defect(a.Op + " names no worker that can take it: " + a.Name)
		}
	case "dispatch", "report":
		if w == nil || a.Caller != "" {
			return defect(a.Op + " is the orchestrator's, of a worker of the trial: " + a.Name)
		}
	default:
		return defect("unknown comeback action op: " + a.Op)
	}

	before := comebackWorker{}
	if w != nil && a.Op != "spawn" {
		before = *w
	}
	if a.Op == "report" {
		if err := t.comebackReport(w); err != nil {
			return defect(err.Error())
		}
		m.reach[comebackReachKey(a, before, 0)]++
		return newReply(id, []string{nodeName}).okResult(map[string]any{"reported": a.Name}), nil
	}

	args := []string{a.Op, a.Name}
	switch {
	case a.Op == "spawn":
		// --fresh: every spawn opens a worker of its own and never reuses one.
		args = []string{"spawn", request.Role, "--kind", comebackKind, "--name", a.Name, "--cwd", filepath.Join(t.projDir, request.Folder), "--fresh"}
	case a.Op == "dispatch":
		m.briefs++
		brief := filepath.Join(t.dir, "briefs", strconv.Itoa(m.briefs)+".md")
		if err := os.WriteFile(brief, []byte(settleBrief(m.briefs)), 0o600); err != nil {
			return defect(err.Error())
		}
		args = append(args, brief, "--no-wait")
	case a.Close:
		args = append(args, "--close")
	}

	ev := comebackEvent{Action: a, Worker: before, Want: m.want(a, w)}
	// The size of the lane is the trial's own setting, and no dispatch arms a
	// wake observer: this model starts no child of its own.
	env := []string{"FAKEHC_REGISTER_SPAWNS=1", "SOHO_DISPATCH_WAKE=off", "SOHO_LANES=on", "SOHO_LANE_BUILD_PANES=" + strconv.Itoa(comebackLane)}
	var err error
	if a.Caller == comebackSelf {
		env = append(env, "HC_TERMINAL_ID="+w.Terminal)
		if ev.Before, err = t.comebackState(a.Name); err != nil {
			return defect(err.Error())
		}
	}
	stored := ""
	if a.Op == "release" && before.State == comebackLive {
		rows, err := t.comebackRosterRows(a.Name)
		if err != nil {
			return defect(err.Error())
		}
		if len(rows) == 1 {
			stored = rows[0].Line
		}
	}
	out, errs, code, err := t.sohoStreams(args, env...)
	if err != nil {
		return defect(err.Error())
	}
	ev.Exit = code
	m.reach[comebackReachKey(a, before, code)]++
	// No output goes on the wire: it holds paths and stamps a replay changes.
	reply := newReply(id, []string{nodeName}).okResult(map[string]any{"exit": code})

	if a.Caller == comebackSelf {
		if ev.After, err = t.comebackState(a.Name); err != nil {
			return defect(err.Error())
		}
		m.events = append(m.events, ev) // checkNeverOnItself judges it
		return reply, nil
	}
	if a.Op == "dispatch" && before.State != comebackLive {
		if ev.Rows, err = t.comebackRosterRows(a.Name); err != nil {
			return defect(err.Error())
		}
		rec, ok := coreRecordOf(t.coreDir, a.Name)
		ev.TerminalLive = ok && rec.State == "live"
		m.events = append(m.events, ev)
		if before.State == comebackClosed {
			return reply, nil // checkClosedStaysClosed judges it
		}
	}
	if code != ev.Want {
		return newReply(id, []string{nodeName}).failAssert("act-"+a.Op+"-exit", actFailureMessage(a.Op, a.Name, code, out+errs), ev.Want, code), nil
	}
	if code != 0 {
		return reply, nil // a documented refusal: the record stays
	}
	switch a.Op {
	case "spawn":
		name := comebackSpawnedName(out)
		if name == "" {
			return defect("the spawn printed no worker name: " + first4KiB(out))
		}
		if w = m.worker(name); w == nil {
			w = &comebackWorker{Name: name}
			m.workers = append(m.workers, w)
		}
		*w = comebackWorker{Name: name, State: comebackLive, Terminal: name, Gen: reopenSpawnCount(t.coreDir, name), Role: request.Role, Folder: request.Folder}
	case "release":
		w.State, w.Task, w.Back, w.Row = comebackReleased, "", false, stored
		if a.Close {
			w.State = comebackClosed
		}
	case "accept":
		w.State, w.Task, w.Back = comebackClosed, "", false
	case "dispatch":
		w.Back = w.Back || before.State == comebackReleased
		w.State, w.Task = comebackLive, taskOpen
	case "reopen":
		w.Back = w.Back || before.State == comebackReleased
		gen := reopenSpawnCount(t.coreDir, a.Name)
		if gen <= before.Gen {
			return newReply(id, []string{nodeName}).failAssert("act-reopen-replacement", fmt.Sprintf("the reopen of the %s '%s' exited 0 and opened no new terminal", before.State, a.Name), before.Gen+1, gen), nil
		}
		w.State, w.Task, w.Gen = comebackLive, "", gen
	}
	return reply, nil
}

// comebackSpawnedName reads the worker's final name from the spawn's line.
func comebackSpawnedName(out string) string {
	for _, line := range strings.Split(out, "\n") {
		var row struct {
			Name string `json:"name"`
		}
		if json.Unmarshal([]byte(line), &row) == nil && row.Name != "" {
			return row.Name
		}
	}
	return ""
}

// comebackReport writes the worker's report where soho's task pointer names it.
func (t *trial) comebackReport(w *comebackWorker) error {
	sess, err := t.sessDir()
	if err != nil {
		return err
	}
	report, ok := settlePointerCurrent(sess, w.Name)
	if w.Task != taskOpen || !ok || report == "" {
		return fmt.Errorf("report for %s with no open task", w.Name)
	}
	if err := os.MkdirAll(filepath.Dir(report), 0o700); err != nil {
		return err
	}
	w.Task = taskReported
	return os.WriteFile(report, []byte("# "+w.Name+" report\n\n## Files changed\n\n- fixture report of the comeback model trial.\n\n<!-- soho:report-complete -->\n"), 0o600)
}

// openComeback prepares the trial's folders. The project is a git repository
// of its own, so no command reads the worktrees of the one around it.
func (t *trial) openComeback() error {
	t.comeback = newComebackModel()
	dirs := []string{filepath.Join(t.dir, "briefs")}
	for _, r := range comebackPool {
		dirs = append(dirs, filepath.Join(t.projDir, r.Folder))
	}
	for _, d := range dirs {
		if err := os.MkdirAll(d, 0o700); err != nil {
			return err
		}
	}
	return t.gitInit()
}

// gitInit makes the trial's project a git repository.
func (t *trial) gitInit() error {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", "init", "-q", t.projDir)
	cmd.Env = t.env()
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("git init of the trial's project: %w: %s", err, out)
	}
	return nil
}

// closeFolder ends what a trial leaves on disk, after closeTrial ended its
// processes, and prints the host's action count so far on stderr (tear shows
// it with --host-stderr).
func (h *host) closeFolder(t *trial, reach map[string]int) {
	if err := os.RemoveAll(t.dir); err != nil {
		fmt.Fprintln(os.Stderr, "tear-host: close left the trial's folder:", err)
	}
	if h.reach == nil {
		h.reach = map[string]int{}
	}
	for key, n := range reach {
		h.reach[key] += n
	}
	if data, err := json.Marshal(h.reach); err == nil {
		fmt.Fprintf(os.Stderr, "tear-host: %s reach %s\n", t.kind, data)
	}
}

// ---------------------------------------------------------------------------------------------
// The files.

// comebackFile reads one file of the session; a missing one is empty.
func (t *trial) comebackFile(elem ...string) (string, error) {
	sess, err := t.sessDir()
	if err != nil || sess == "" {
		return "", err
	}
	data, err := os.ReadFile(filepath.Join(append([]string{sess}, elem...)...))
	if os.IsNotExist(err) {
		return "", nil
	}
	return string(data), err
}

// comebackRows splits a state table into its rows' fields.
func comebackRows(data string) [][]string {
	rows := [][]string{}
	for _, line := range strings.Split(data, "\n") {
		if line = strings.TrimRight(line, "\r"); line != "" && !strings.HasPrefix(line, "#") {
			rows = append(rows, strings.Split(line, "\t"))
		}
	}
	return rows
}

// comebackState reads what a self action of name must leave as it was.
func (t *trial) comebackState(name string) (s comebackState, err error) {
	if s.Roster, err = t.comebackFile("agents.tsv"); err != nil {
		return s, err
	}
	if s.Released, err = t.comebackFile("released-panes.tsv"); err != nil {
		return s, err
	}
	if s.Accepted, err = t.comebackFile("accepted", name); err != nil {
		return s, err
	}
	rec, _ := settleReadFile(filepath.Join(t.coreDir, "terminals", name+".json"))
	s.Terminal = rec + "\n" + strconv.Itoa(reopenSpawnCount(t.coreDir, name))
	return s, nil
}

// comebackRosterRows reads the roster rows of one name. The folder is relative
// to the trial's project, so it is the same in a replay.
func (t *trial) comebackRosterRows(name string) ([]comebackRosterRow, error) {
	data, err := t.comebackFile("agents.tsv")
	if err != nil {
		return nil, err
	}
	rows := []comebackRosterRow{}
	for _, f := range comebackRows(data) {
		if f[0] != name {
			continue
		}
		if len(f) < 7 {
			return nil, fmt.Errorf("the roster row of %s has %d columns", name, len(f))
		}
		rec, ok := coreRecordOf(t.coreDir, f[1])
		rows = append(rows, comebackRosterRow{
			Terminal: f[1], Gen: reopenSpawnCount(t.coreDir, f[1]), Kind: f[2], Role: f[3],
			Folder: comebackFolder(t.projDir, f[6]), Live: ok && rec.State == "live",
			Line: strings.Join(f, "\t"),
		})
	}
	return rows, nil
}

// comebackFolder is dir relative to the project, symlinks resolved.
func comebackFolder(project, dir string) string {
	resolve := func(p string) string {
		if r, err := filepath.EvalSymlinks(p); err == nil {
			return r
		}
		return p
	}
	rel, err := filepath.Rel(resolve(project), resolve(dir))
	if err != nil {
		return "outside the project"
	}
	return filepath.ToSlash(rel)
}

// ---------------------------------------------------------------------------------------------
// The observe (settle) snapshot.

// comebackSnapRow is one row of the roster or of the released list.
type comebackSnapRow struct {
	Name     string `json:"name"`
	Terminal string `json:"terminal"`
	List     string `json:"list"` // roster | released | closed
	Live     bool   `json:"live"`
}

// comebackObserve reads the rows of both lists, and one "closed" row per worker
// the model closed, which no soho file has: its terminal must be gone. Under the planted bug it adds
// the released row of every worker that came back and is still in the team.
func (t *trial) comebackObserve() ([]comebackSnapRow, error) {
	rows := []comebackSnapRow{}
	for _, list := range []struct{ name, file string }{{"roster", "agents.tsv"}, {"released", "released-panes.tsv"}} {
		data, err := t.comebackFile(list.file)
		if err != nil {
			return nil, err
		}
		for _, f := range comebackRows(data) {
			if len(f) < 2 {
				return nil, fmt.Errorf("%s has a row of %d columns", list.file, len(f))
			}
			rec, ok := coreRecordOf(t.coreDir, f[1])
			rows = append(rows, comebackSnapRow{Name: f[0], Terminal: f[1], List: list.name, Live: ok && rec.State == "live"})
		}
	}
	for _, w := range t.comeback.workers {
		if w.State == comebackClosed {
			rec, ok := coreRecordOf(t.coreDir, w.Terminal)
			rows = append(rows, comebackSnapRow{Name: w.Name, Terminal: w.Terminal, List: comebackClosed, Live: ok && rec.State == "live"})
		}
	}
	if t.bug == comebackBugName {
		rows = append(rows, keptReleasedRows(t.comeback)...)
	}
	return rows, nil
}

func keptReleasedRows(m *comebackModel) []comebackSnapRow {
	rows := []comebackSnapRow{}
	for _, w := range m.workers {
		if w.Back && w.State == comebackLive {
			rows = append(rows, comebackSnapRow{Name: w.Name, Terminal: w.Terminal, List: "released", Live: true})
		}
	}
	return rows
}

// ---------------------------------------------------------------------------------------------
// The check.

// checkComeback reports the first broken invariant (an empty name when all
// hold). No message carries a path or a stamp: a replay repeats it.
func checkComeback(rows []comebackSnapRow, events []comebackEvent) (name, message string, expected, observed any) {
	for _, ev := range events {
		switch {
		case ev.Action.Caller == comebackSelf:
			name, message, expected, observed = checkNeverOnItself(ev)
		case ev.Worker.State == comebackReleased && ev.Exit == 0:
			name, message, expected, observed = checkKeepsTheWorker(ev)
		case ev.Worker.State == comebackClosed:
			name, message, expected, observed = checkClosedStaysClosed(ev)
		}
		if name != "" {
			return name, message, expected, observed
		}
	}
	for _, r := range rows {
		if r.List == comebackClosed && r.Live {
			return "closed-stays-closed", fmt.Sprintf("the terminal of the closed '%s' is live", r.Name), "gone", "live"
		}
	}
	return checkOneRow(rows)
}

func checkNeverOnItself(ev comebackEvent) (name, message string, expected, observed any) {
	who := fmt.Sprintf("the %s of '%s' from its own terminal", ev.Action.Op, ev.Action.Name)
	if ev.Exit != ev.Want {
		return "never-on-itself", fmt.Sprintf("%s exited %d, want the refusal %d", who, ev.Exit, ev.Want), ev.Want, ev.Exit
	}
	for _, part := range []struct{ what, before, after string }{
		{"the roster", ev.Before.Roster, ev.After.Roster},
		{"the released list", ev.Before.Released, ev.After.Released},
		{"the terminal", ev.Before.Terminal, ev.After.Terminal},
		{"the accepted record", ev.Before.Accepted, ev.After.Accepted},
	} {
		if part.before != part.after {
			return "never-on-itself", who + " changed " + part.what, part.what + " unchanged", "changed"
		}
	}
	return "", "", nil, nil
}

func checkKeepsTheWorker(ev comebackEvent) (name, message string, expected, observed any) {
	w := ev.Worker
	want := comebackRosterRow{Terminal: w.Terminal, Gen: w.Gen, Role: w.Role, Kind: comebackKind, Folder: w.Folder, Live: true, Line: w.Row}
	if len(ev.Rows) == 1 {
		got := ev.Rows[0]
		got.Line = w.Row
		if got == want && ev.Rows[0] != want {
			return "comeback-keeps-the-worker", fmt.Sprintf("the dispatch that brought '%s' back changed column %s of its row", w.Name, changedColumns(w.Row, ev.Rows[0].Line)), "the row it had at the release", "another row"
		}
	}
	if len(ev.Rows) != 1 || ev.Rows[0] != want {
		return "comeback-keeps-the-worker", fmt.Sprintf("the dispatch that brought '%s' back left %+v in the roster, want %+v", w.Name, comebackShown(ev.Rows), comebackShown([]comebackRosterRow{want})), want, ev.Rows
	}
	return "", "", nil, nil
}

// comebackShown is rows without their whole line, for a message.
func comebackShown(rows []comebackRosterRow) []comebackRosterRow {
	out := make([]comebackRosterRow, len(rows))
	for i, r := range rows {
		r.Line = ""
		out[i] = r
	}
	return out
}

// changedColumns names the columns, from 1, in which two rows differ.
func changedColumns(a, b string) string {
	left, right := strings.Split(a, "\t"), strings.Split(b, "\t")
	out := []string{}
	for i := 0; i < max(len(left), len(right)); i++ {
		if i >= len(left) || i >= len(right) || left[i] != right[i] {
			out = append(out, strconv.Itoa(i+1))
		}
	}
	return strings.Join(out, ", ")
}

func checkClosedStaysClosed(ev comebackEvent) (name, message string, expected, observed any) {
	if ev.Exit != ev.Want {
		return "closed-stays-closed", fmt.Sprintf("the dispatch of the closed '%s' exited %d, want the refusal %d", ev.Worker.Name, ev.Exit, ev.Want), ev.Want, ev.Exit
	}
	if len(ev.Rows) != 0 || ev.TerminalLive {
		return "closed-stays-closed", fmt.Sprintf("the dispatch brought the closed '%s' back: %d roster rows, live terminal %v", ev.Worker.Name, len(ev.Rows), ev.TerminalLive), "no row and no live terminal", ev.Rows
	}
	return "", "", nil, nil
}

func checkOneRow(rows []comebackSnapRow) (name, message string, expected, observed any) {
	for _, by := range []struct {
		what string
		key  func(comebackSnapRow) string
	}{
		{"terminal", func(r comebackSnapRow) string { return r.Terminal }},
		{"name", func(r comebackSnapRow) string { return r.Name }},
	} {
		lists := map[string][]string{}
		for _, r := range rows {
			if r.Live {
				lists[by.key(r)] = append(lists[by.key(r)], r.List)
			}
		}
		keys := []string{}
		for k := range lists {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			if len(lists[k]) > 1 {
				return "one-row", fmt.Sprintf("the live %s '%s' has %d rows (%s)", by.what, k, len(lists[k]), strings.Join(lists[k], ", ")), 1, len(lists[k])
			}
		}
	}
	return "", "", nil, nil
}
