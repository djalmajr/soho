// The verify model (SOH-998 stage 3): the `Hard verify:` lines of a brief.
// Tear looks for orders of commands in which soho accepts a report whose line
// did not pass, or answers with the result of another report, over the real
// soho and the fake core.
//
// One trial runs one worker. Its brief has one or two lines, and the command of
// a line is verifyline, a small program of this host: it records its start,
// waits on a gate when the action asks for it, and ends with the code that the
// trial set. soho runs it as a child terminal (`soho gate …`), which the fake
// core really starts for this model only (FAKEHC_RUN_CHILDREN).
//
// No clock decides an order. To kill a wait while a line runs, the host asks
// the next run to stop at its gate, starts the wait, sees the start of the run
// in its file, and signals the wait. Only then does it open the gate, at once
// or in a later action ("later"), so the next commands also meet the line of a
// dead wait still running. Two commands at once share a held line as well.
//
// The truth is what the lines wrote: which runs started after the report got
// its present content, and how each ended. What soho says is its exit code, its
// output and the result it keeps, whose evidence names the run it came from.
// The invariants:
//
//   - failed-never-accepted: accept exits 0 only when the last run of each line
//     for the report as it is now passed;
//   - one-run-per-report: a line runs once for each report, plus at most once
//     for each wait that was killed after that wait had started the line;
//   - no-old-result: the result of a report comes from a run that started after
//     the report got its present content;
//   - waits-agree: two waits at once give the same result for each line;
//   - nothing-stays: with the waits ended and the gates open, no program of a
//     line is alive and no lock of a result is held.
//
// The planted bug "old-result": the observe gives the result of the report
// before.
//
// Left out on purpose: the legacy transport, where the lines run inside the
// wait and a killed wait leaves the command with no terminal and no name that
// the host could prove; a wait before the report is written, which the settle
// model has; and the bound of a line (verify_timeout_seconds), a clock.
//
// A wait that loses the lock of the result to an accept that passes
// answers gone (SOH-1013 E3): it starts no line and writes no record,
// also when the brief has a Worktree: line. Some briefs of this model do.
package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/platform"
)

const (
	// verifyTestID is the verify model test's identity in tear's report.
	verifyTestID = "verify"
	// verifyBugName is the verify test's planted bug.
	verifyBugName = "old-result"
	// verifyMaxSteps bounds one verify trial.
	verifyMaxSteps = 12
	// verifyWorker is the trial's only worker.
	verifyWorker = "soh998-v0"
	// verifyFailCode is how a line that fails ends.
	verifyFailCode = 3
	// verifyRunBound bounds the wait for a run to start or to end. It decides
	// no order: past it the step fails, under the 10 s that tear gives an act.
	verifyRunBound = 6 * time.Second
)

// verifySignals are the signals that a wait is killed with, by name.
var verifySignals = map[string]syscall.Signal{"TERM": syscall.SIGTERM, "KILL": syscall.SIGKILL}

// verifyAction is one action.
type verifyAction struct {
	Op       string `json:"op"` // spawn | dispatch | report | change | set | wait | kill | open | accept | release
	Lines    int    `json:"lines,omitempty"`
	Line     int    `json:"line,omitempty"`     // set, kill, change-while-held: the line, from 1
	Pass     bool   `json:"pass,omitempty"`     // set
	Signal   string `json:"signal,omitempty"`   // kill: TERM or KILL
	Later    bool   `json:"later,omitempty"`    // kill: the gate opens in a later action
	With     string `json:"with,omitempty"`     // "wait": a wait at the same time
	Worktree bool   `json:"worktree,omitempty"` // dispatch: the brief names the trial project
	Change   bool   `json:"change,omitempty"`   // wait, accept: rewrite the report while a line is held
}

// verifyAnswer is one result that soho gave: the run behind each line, by its
// number, or 0 when soho names none.
type verifyAnswer struct {
	runs []int
}

// verifyTask is the dispatched task and the report as it is now.
type verifyTask struct {
	report  string
	lines   int
	version int // 0: no report yet
	// base is how many runs each line had when the report got its content.
	base []int
	// kills counts, for each line, the killed waits that had started it.
	kills  []int
	answer *verifyAnswer // the last result for this content
}

// verifyEvent is what one command left to judge.
type verifyEvent struct {
	// a wait or an accept: its exit, and the one that the lines ask for.
	Op   string
	Want int
	// accept: the exit, and how the last run of each line ended.
	Accept bool
	Exit   int
	Ended  []string // "passed", "failed", "running" or "did not run"
	// two waits: the result of each.
	Pair          bool
	First, Second string
}

// verifyModel is the trial's record.
type verifyModel struct {
	rostered bool
	task     *verifyTask
	version  int // of the last report written, over the whole trial
	pass     []bool
	shut     []string // the gates that a killed wait left shut
	previous *verifyAnswer
	events   []verifyEvent
	reach    map[string]int
}

func newVerifyModel() *verifyModel {
	return &verifyModel{pass: []bool{true, true}, reach: map[string]int{}}
}

// ---------------------------------------------------------------------------------------------
// The choices.

// choices offers what the record allows, always in the same order.
func (m *verifyModel) choices() []any {
	out := []any{}
	add := func(weight int, a verifyAction) {
		out = append(out, map[string]any{"weight": weight, "action": a})
	}
	for i, pass := range m.pass {
		add(1, verifyAction{Op: "set", Line: i + 1, Pass: !pass})
	}
	if len(m.shut) > 0 {
		add(3, verifyAction{Op: "open"})
	}
	if !m.rostered {
		add(8, verifyAction{Op: "spawn"})
		return out
	}
	task := m.task
	if task == nil || task.version > 0 {
		weight := 1
		if task == nil {
			weight = 4
		}
		for lines := 1; lines <= len(m.pass); lines++ {
			add(weight, verifyAction{Op: "dispatch", Lines: lines})
			add(1, verifyAction{Op: "dispatch", Lines: lines, Worktree: true})
		}
		add(1, verifyAction{Op: "release"})
	}
	if task == nil {
		return out
	}
	if task.version == 0 {
		add(10, verifyAction{Op: "report"})
		return out
	}
	add(4, verifyAction{Op: "change"})
	add(3, verifyAction{Op: "wait"})
	add(3, verifyAction{Op: "wait", With: "wait"})
	add(2, verifyAction{Op: "accept"})
	add(2, verifyAction{Op: "accept", With: "wait"})
	if task.answer == nil {
		add(2, verifyAction{Op: "wait", Line: 1, Change: true})
		add(2, verifyAction{Op: "accept", Line: 1, Change: true})
	}
	if task.answer == nil {
		for line := 1; line <= task.lines; line++ {
			for _, signal := range []string{"TERM", "KILL"} {
				for _, later := range []bool{false, true} {
					add(1, verifyAction{Op: "kill", Line: line, Signal: signal, Later: later})
				}
			}
		}
	}
	return out
}

// verifyReachKey names an action by its form and by whether soho has a result
// for the report already.
func (m *verifyModel) reachKey(a verifyAction) string {
	key := a.Op
	switch a.Op {
	case "dispatch":
		key += ":" + strconv.Itoa(a.Lines) + "-line"
		if a.Worktree {
			key += "-worktree"
		}
	case "set":
		key += map[bool]string{true: ":pass", false: ":fail"}[a.Pass]
	case "kill":
		key = "wait killed:" + a.Signal + "/line-" + strconv.Itoa(a.Line)
		if a.Later {
			key += "/gate-later"
		}
	case "release":
		key += "--close"
	case "wait", "accept":
		if a.With != "" {
			key += " + " + a.With
		}
		if a.Change {
			key += ":changed-while-held"
		}
		key += map[bool]string{true: ":runs", false: ":kept"}[m.task.answer == nil]
	}
	if len(m.shut) > 0 && (a.Op == "wait" || a.Op == "accept" || a.Op == "kill") {
		key += " (a dead wait's line runs)"
	}
	return key
}

// ---------------------------------------------------------------------------------------------
// The files of the lines.

// verifyRun is one run of a line, as its program recorded it.
type verifyRun struct {
	pid      int
	identity string
	held     bool
	ended    bool
	code     int
}

// verifyPrefix is where the program of a line keeps its files.
func (t *trial) verifyPrefix(line int) string {
	return filepath.Join(t.dir, "lines", strconv.Itoa(line))
}

// verifyRuns reads the runs of one line, in the order they started.
func (t *trial) verifyRuns(line int) ([]verifyRun, error) {
	runs := []verifyRun{}
	rows, err := verifyRows(t.verifyPrefix(line)+".runs", 3)
	if err != nil {
		return nil, err
	}
	for _, row := range rows {
		pid, err := strconv.Atoi(row[0])
		if err != nil {
			return nil, err
		}
		runs = append(runs, verifyRun{pid: pid, identity: row[1], held: row[2] == "held"})
	}
	rows, err = verifyRows(t.verifyPrefix(line)+".ends", 2)
	if err != nil {
		return nil, err
	}
	for _, row := range rows {
		// The last run with the pid: the system may use a number again.
		for i := len(runs) - 1; i >= 0; i-- {
			if strconv.Itoa(runs[i].pid) == row[0] && !runs[i].ended {
				runs[i].ended = true
				if runs[i].code, err = strconv.Atoi(row[1]); err != nil {
					return nil, err
				}
				break
			}
		}
	}
	return runs, nil
}

// verifyRows reads the whole lines of one file, each with its columns.
func verifyRows(path string, columns int) ([][]string, error) {
	data, err := os.ReadFile(path)
	if err != nil && !os.IsNotExist(err) {
		return nil, err
	}
	rows := [][]string{}
	for _, line := range strings.Split(string(data), "\n") {
		if line == "" {
			continue
		}
		row := strings.Split(line, "\t")
		if len(row) != columns {
			return nil, fmt.Errorf("%s has a line of %d columns, want %d", filepath.Base(path), len(row), columns)
		}
		rows = append(rows, row)
	}
	return rows, nil
}

// alive reports whether the program of the run is this very process still.
func (r verifyRun) alive() bool {
	identity, _, live := platform.ProcStartIdentity(r.pid, platform.EnvFromOS())
	return live == platform.ProcRunning && platform.SameStarted(identity, r.identity)
}

// verifyCounts is how many runs each line has.
func (t *trial) verifyCounts() ([]int, error) {
	counts := []int{}
	for line := 1; line <= len(t.verify.pass); line++ {
		runs, err := t.verifyRuns(line)
		if err != nil {
			return nil, err
		}
		counts = append(counts, len(runs))
	}
	return counts, nil
}

func (t *trial) setVerifyCode(line int, pass bool) error {
	code := verifyFailCode
	if pass {
		code = 0
	}
	t.verify.pass[line-1] = pass
	return os.WriteFile(t.verifyPrefix(line)+".code", []byte(strconv.Itoa(code)+"\n"), 0o600)
}

// ---------------------------------------------------------------------------------------------
// The actions.

// verifyBrief is the brief of one task, with its lines. When worktree is
// set, the brief names the trial project as Worktree:, so the lines run
// there and a wait beside an accept has a folder left to run them in.
func verifyBrief(n, lines int, worktree string) string {
	brief := strings.Replace(settleBrief(n), "SOH-823 settle", "SOH-998 verify", 1)
	if worktree != "" {
		brief = strings.Replace(brief, "## Goal", "Worktree: "+worktree+"\n\n## Goal", 1)
	}
	for line := 1; line <= lines; line++ {
		brief += "\nHard verify: " + programName("verifyline", runtime.GOOS) + " " + filepath.Join("..", "lines", strconv.Itoa(line)) + " → ok\n"
	}
	return brief
}

// verifyAct runs one action and moves the record.
func (t *trial) verifyAct(id int, a verifyAction) (*Reply, error) {
	m := t.verify
	t.logTrialEvent("act", a)
	defect := func(err error) (*Reply, error) { return newReply(id, nil).failDefect(err.Error()), nil }
	ok := newReply(id, []string{nodeName}).okResult(map[string]any{"done": a.Op})
	refused := func(op string, c *copiesCommand, want int) (*Reply, error) {
		return newReply(id, []string{nodeName}).failAssert("act-"+op+"-exit", actFailureMessage(op, verifyWorker, c.code, c.out+c.errs), want, c.code), nil
	}
	reported := m.rostered && m.task != nil && m.task.version > 0
	allowed := map[string]bool{
		"spawn": !m.rostered, "dispatch": m.rostered && a.Lines >= 1 && a.Lines <= len(m.pass),
		"report": m.rostered && m.task != nil && !reported, "change": reported,
		"set": a.Line >= 1 && a.Line <= len(m.pass), "open": len(m.shut) > 0,
		"wait": reported, "accept": reported, "release": m.rostered,
		"kill": reported && m.task.answer == nil && a.Line >= 1 && a.Line <= m.task.lines && verifySignals[a.Signal] != 0,
	}
	if a.Change && (!reported || m.task.answer != nil) {
		return defect(fmt.Errorf("%s with a changed report is not possible now", a.Op))
	}
	if !allowed[a.Op] {
		return defect(fmt.Errorf("%s is not possible now", a.Op))
	}
	m.reach[m.reachKey(a)]++
	switch a.Op {
	case "set":
		if err := t.setVerifyCode(a.Line, a.Pass); err != nil {
			return defect(err)
		}
	case "open":
		if err := t.openVerifyGates(); err != nil {
			return defect(err)
		}
	case "spawn", "dispatch", "release":
		c := t.verifyCommand(a.Op, verifyWorker)
		switch a.Op {
		case "spawn":
			c.args = []string{"spawn", "implementer", "--kind", "pi", "--name", verifyWorker, "--fresh"}
		case "dispatch":
			brief := filepath.Join(t.dir, "briefs", strconv.Itoa(m.reach["dispatch:1-line"]+m.reach["dispatch:2-line"])+".md")
			worktree := ""
			if a.Worktree {
				worktree = t.projDir
			}
			if err := writeNew(brief, verifyBrief(1, a.Lines, worktree)); err != nil {
				return defect(err)
			}
			c.args = append(c.args, brief, "--no-wait")
		case "release":
			c.args = append(c.args, "--close")
		}
		if err := t.sohoTogether([]*copiesCommand{c}); err != nil {
			return defect(err)
		}
		if c.code != 0 {
			return refused(a.Op, c, 0)
		}
		m.rostered = a.Op != "release"
		if a.Op == "spawn" {
			m.dropTask()
			if name := comebackSpawnedName(c.out); name != verifyWorker {
				return defect(fmt.Errorf("the spawn opened %q, want %s", name, verifyWorker))
			}
			return ok, nil
		}
		m.dropTask()
		if a.Op == "dispatch" {
			report, found := settlePointerCurrent(t.copiesSession(), verifyWorker)
			if !found || report == "" {
				return defect(errors.New("the dispatch left no task pointer with a report"))
			}
			m.task = &verifyTask{report: report, lines: a.Lines}
		}
	case "report", "change":
		if err := t.verifyRewriteReport(); err != nil {
			return defect(err)
		}
	case "wait", "accept", "kill":
		commands := []*copiesCommand{}
		if a.Op == "accept" {
			commands = append(commands, t.verifyCommand("accept", verifyWorker))
		} else {
			commands = append(commands, t.verifyCommand("wait", verifyWorker))
		}
		if a.With != "" {
			commands = append(commands, t.verifyCommand("wait", verifyWorker))
		}
		killed, err := t.runVerify(a, commands)
		if err != nil {
			return defect(err)
		}
		if killed {
			return ok, nil
		}
		want, err := t.judgeVerify(a, commands)
		if err != nil {
			return defect(err)
		}
		for i, c := range commands {
			// A wait beside an accept that closed the worker may find it gone.
			if a.Op == "accept" && i == 1 && commands[0].code == 0 && verifyGone(c.code, c.out) {
				continue
			}
			if c.code != 0 && c.code != hardVerifyExit {
				return refused(c.args[0], c, want)
			}
			m.events = append(m.events, verifyEvent{Op: c.args[0], Exit: c.code, Want: want})
		}
		if a.Op == "accept" && commands[0].code == 0 {
			m.rostered = false
		}
	}
	return ok, nil
}

// verifyGone tells whether a wait may end so when the accept beside it closed
// the worker: 6 is the gone answer of a wait that lost the lock (SOH-1013
// E3), 3 the name that left the roster before it started. No other exit
// is acceptable beside a passing accept.
func verifyGone(code int, out string) bool {
	return code == 3 || code == 6
}

// verifyRewriteReport writes the next version of the present task's
// report and resets the record to it: the runs so far are the base of
// the new content, and no result of the new content exists yet.
func (t *trial) verifyRewriteReport() error {
	m := t.verify
	counts, err := t.verifyCounts()
	if err != nil {
		return err
	}
	m.version++
	body := "# " + verifyWorker + " report " + strconv.Itoa(m.version) + "\n\n## Files changed\n\n- fixture report of the SOH-998 verify model trial.\n\n<!-- soho:report-complete -->\n"
	if err := writeNew(m.task.report, body); err != nil {
		return err
	}
	lines, report := m.task.lines, m.task.report
	m.dropTask()
	m.task = &verifyTask{report: report, lines: lines, version: m.version, base: counts, kills: make([]int, lines)}
	return nil
}

// writeNew writes a file and its folder.
func writeNew(path, body string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	return os.WriteFile(path, []byte(body), 0o600)
}

func (t *trial) verifyCommand(args ...string) *copiesCommand {
	return &copiesCommand{args: args, env: []string{"FAKEHC_REGISTER_SPAWNS=1", "FAKEHC_RUN_CHILDREN=1", "SOHO_DISPATCH_WAKE=off"}}
}

// dropTask ends the present report; its last result becomes the one before.
func (m *verifyModel) dropTask() {
	if m.task != nil && m.task.answer != nil {
		m.previous = m.task.answer
	}
	m.task = nil
}

// runVerify runs the commands. When soho has no result for the report yet, a
// kill, a pair and a change-while-held hold a line: the host sees its start,
// rewrites the report when the action says so, and opens the gate.
func (t *trial) runVerify(a verifyAction, commands []*copiesCommand) (killed bool, err error) {
	m := t.verify
	if a.Op != "kill" && !a.Change && (a.With == "" || m.task.answer != nil) {
		return false, t.sohoTogether(commands)
	}
	line := max(a.Line, 1)
	before, err := t.verifyCounts()
	if err != nil {
		return false, err
	}
	hold := t.verifyPrefix(line) + ".hold"
	if err := os.WriteFile(hold, nil, 0o600); err != nil {
		return false, err
	}
	defer os.Remove(hold) // a run took it, unless none started
	err = t.sohoWatched(commands, func(ended func() bool) error {
		gate := ""
		for deadline := time.Now().Add(verifyRunBound); gate == "" && !ended(); time.Sleep(10 * time.Millisecond) {
			runs, err := t.verifyRuns(line)
			if err != nil {
				return err
			}
			for _, r := range runs[min(before[line-1], len(runs)):] {
				if r.held {
					gate = t.verifyPrefix(line) + ".open-" + strconv.Itoa(r.pid)
				}
			}
			if time.Now().After(deadline) {
				return fmt.Errorf("line %d did not start within %s", line, verifyRunBound)
			}
		}
		if gate == "" {
			return nil // the commands ended with no run: the check judges their answer
		}
		m.shut = append(m.shut, gate)
		if a.Change {
			// Rewrite the report while the line is held: the base of the
			// new content counts the held run, which started before it.
			if err := t.verifyRewriteReport(); err != nil {
				return err
			}
		}
		if a.Op != "kill" {
			return os.WriteFile(gate, nil, 0o600)
		}
		killed = true
		return t.procs[len(t.procs)-1].cmd.Process.Signal(verifySignals[a.Signal])
	})
	if err != nil {
		return killed, err
	}
	if killed {
		if commands[0].code == 0 {
			return killed, errors.New("the killed wait exited 0")
		}
		after, err := t.verifyCounts()
		if err != nil {
			return killed, err
		}
		for i := range m.task.kills {
			if after[i] > before[i] {
				m.task.kills[i]++
			}
		}
	}
	if !killed || !a.Later {
		return killed, t.openVerifyGates()
	}
	return killed, nil
}

// openVerifyGates opens every gate and waits until the runs behind them, and
// the child terminals that held them, have ended.
func (t *trial) openVerifyGates() error {
	for _, gate := range t.verify.shut {
		if err := os.WriteFile(gate, nil, 0o600); err != nil {
			return err
		}
	}
	t.verify.shut = nil
	for deadline := time.Now().Add(verifyRunBound); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		alive, err := t.verifyAlive()
		if err != nil {
			return err
		}
		live := slices.ContainsFunc(readCoreRecords(t.coreDir), func(r coreRecord) bool {
			return r.State == "live" && strings.HasPrefix(r.Name, "verify-")
		})
		if len(alive) == 0 && !live {
			return nil
		}
	}
	return nil // nothing-stays reports the programs that are left
}

// verifyAlive is every run whose program is alive.
func (t *trial) verifyAlive() ([]verifyRun, error) {
	alive := []verifyRun{}
	for line := 1; line <= len(t.verify.pass); line++ {
		runs, err := t.verifyRuns(line)
		if err != nil {
			return nil, err
		}
		for _, r := range runs {
			if r.alive() {
				alive = append(alive, r)
			}
		}
	}
	return alive, nil
}

// judgeVerify keeps what the commands answered, and returns the exit that the
// runs of the lines ask for.
func (t *trial) judgeVerify(a verifyAction, commands []*copiesCommand) (want int, err error) {
	m := t.verify
	ended := []string{}
	for line := 1; line <= m.task.lines; line++ {
		runs, err := t.verifyRuns(line)
		if err != nil {
			return 0, err
		}
		how := "did not run"
		if len(runs) > m.task.base[line-1] {
			switch last := runs[len(runs)-1]; {
			case !last.ended:
				how = "running"
			case last.code == 0:
				how = "passed"
			default:
				how = "failed"
			}
		}
		if how != "passed" {
			want = hardVerifyExit
		}
		ended = append(ended, how)
	}
	if a.Op == "accept" {
		m.events = append(m.events, verifyEvent{Accept: true, Exit: commands[0].code, Ended: ended})
	} else if a.With != "" {
		m.events = append(m.events, verifyEvent{Pair: true, First: verifyShown(commands[0]), Second: verifyShown(commands[1])})
	}
	if a.Change {
		// The report changed while a line was held: the wait (or the
		// accept's settle) does not pass, and the next wait runs the
		// lines for the new text. The kept record answers for the old
		// identity only, so the new task keeps no answer. The lines
		// the wait still ran after the rewrite answered the old
		// identity, so they become the base of the new content.
		counts, err := t.verifyCounts()
		if err != nil {
			return 0, err
		}
		m.task.base, m.task.kills, m.task.answer = counts, make([]int, len(counts)), nil
		return hardVerifyExit, nil
	}
	if a.Op == "accept" && commands[0].code == 0 {
		// The close took the kept result with the worker: the runs above are
		// all that an accepted report is judged by.
		return want, nil
	}
	m.task.answer, err = t.verifyKept()
	return want, err
}

// verifyShown is the result that one wait printed: its exit, and the lines that
// did not pass with their status.
func verifyShown(c *copiesCommand) string {
	shown := "exit " + strconv.Itoa(c.code)
	for _, row := range strings.Split(c.out, "\n") {
		var answer struct {
			Agent  string `json:"agent"`
			Status string `json:"status"`
			Failed []struct {
				Command string `json:"command"`
				Status  string `json:"status"`
			} `json:"hard_failed"`
		}
		if json.Unmarshal([]byte(row), &answer) != nil || answer.Agent != verifyWorker {
			continue
		}
		shown += " " + answer.Status
		for _, f := range answer.Failed {
			shown += ", line " + filepath.Base(f.Command) + " " + f.Status
		}
	}
	return shown
}

// verifyKept reads the result that soho keeps for the present report: the
// evidence folder of the record has the output of each line, which names the
// run it came from.
func (t *trial) verifyKept() (*verifyAnswer, error) {
	answer := &verifyAnswer{runs: make([]int, t.verify.task.lines)}
	// soho names the file by the report path (internal/wait/hard_verify.go).
	sum := sha256.Sum256([]byte(t.verify.task.report))
	data, err := os.ReadFile(filepath.Join(t.copiesSession(), "wait", verifyWorker+".hard-verify-"+hex.EncodeToString(sum[:])[:16]))
	if err != nil {
		if os.IsNotExist(err) {
			err = nil
		}
		return answer, err
	}
	var kept struct {
		State string `json:"state"`
		Log   string `json:"log"`
	}
	if err := json.Unmarshal(data, &kept); err != nil {
		return nil, err
	}
	if kept.State != "done" || kept.Log == "" {
		return answer, nil
	}
	outputs, err := filepath.Glob(filepath.Join(kept.Log, "*.stdout"))
	if err != nil {
		return nil, err
	}
	for _, path := range outputs {
		output, err := os.ReadFile(path)
		if err != nil {
			return nil, err
		}
		name, ok := strings.CutPrefix(strings.TrimSpace(string(output)), "run ")
		line, pid, _ := strings.Cut(name, " ")
		at, err := strconv.Atoi(line)
		if !ok || err != nil || at < 1 || at > len(answer.runs) {
			continue // a run that said nothing gave no result
		}
		runs, err := t.verifyRuns(at)
		if err != nil {
			return nil, err
		}
		for i, r := range runs {
			if strconv.Itoa(r.pid) == pid {
				answer.runs[at-1] = i + 1
			}
		}
	}
	return answer, nil
}

// openVerify prepares the trial: a project of its own and the files of the
// lines.
func (t *trial) openVerify() error {
	t.verify = newVerifyModel()
	if err := t.gitInit(); err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Join(t.dir, "lines"), 0o700); err != nil {
		return err
	}
	for i, pass := range t.verify.pass {
		if err := t.setVerifyCode(i+1, pass); err != nil {
			return err
		}
	}
	return nil
}

// endVerifyRuns ends the programs of the lines at a close, also the ones at a
// shut gate: each by the process that its own record proves, and none by name.
func (t *trial) endVerifyRuns() []leftover {
	alive, _ := t.verifyAlive()
	pids := []int{}
	for _, r := range alive {
		if r.alive() {
			signalRecordedPid(r.pid)
			pids = append(pids, r.pid)
		}
	}
	waitPidsGone(pids, closeExitWait)
	left := []leftover{}
	for _, r := range alive {
		if r.alive() {
			left = append(left, leftover{Name: verifyWorker, Role: "line", Pid: r.pid})
		}
	}
	return left
}

// ---------------------------------------------------------------------------------------------
// The observe (settle) snapshot.

// verifySnapLine is one line of the present task.
type verifySnapLine struct {
	Line int `json:"line"`
	// Base is how many runs the line had when the report got its content, Runs
	// how many it has, and Allowed how many it may have.
	Base    int `json:"base"`
	Runs    int `json:"runs"`
	Allowed int `json:"allowed"`
	// Answered: soho gave a result for this content, from the run Result (0
	// when it names none).
	Answered bool `json:"answered"`
	Result   int  `json:"result"`
}

// verifySnap is the verify trial's observe.
type verifySnap struct {
	Lines []verifySnapLine `json:"lines"`
	// Shut counts the gates that are still shut on purpose.
	Shut  int `json:"shut"`
	Alive int `json:"alive"` // programs of the lines
	Locks int `json:"locks"` // results whose lock is held
}

func (t *trial) verifyObserve() (*verifySnap, error) {
	m := t.verify
	snap := &verifySnap{Lines: []verifySnapLine{}, Shut: len(m.shut)}
	counts, err := t.verifyCounts()
	if err != nil {
		return nil, err
	}
	if task := m.task; task != nil && task.version > 0 {
		answer := task.answer
		if t.bug == verifyBugName && answer != nil && m.previous != nil {
			answer = m.previous
		}
		for i := range task.lines {
			row := verifySnapLine{Line: i + 1, Base: task.base[i], Runs: counts[i], Allowed: task.base[i] + 1 + task.kills[i]}
			if answer != nil {
				row.Answered = true
				if i < len(answer.runs) {
					row.Result = answer.runs[i]
				}
			}
			snap.Lines = append(snap.Lines, row)
		}
	}
	alive, err := t.verifyAlive()
	if err != nil {
		return nil, err
	}
	snap.Alive = len(alive)
	locks, err := filepath.Glob(filepath.Join(t.copiesSession(), "wait", "*.hard-verify-*.lock"))
	if err != nil {
		return nil, err
	}
	sort.Strings(locks)
	for _, lock := range locks {
		release, err := core.TryLockPath(lock)
		if errors.Is(err, core.ErrWorkerLifecycleBusy) {
			snap.Locks++
		} else if err != nil {
			return nil, err
		} else {
			release()
			// release removes the file. The look must leave what a dead wait
			// left: the next command has to cope with it.
			if err := os.WriteFile(lock, nil, 0o600); err != nil {
				return nil, err
			}
		}
	}
	return snap, nil
}

// ---------------------------------------------------------------------------------------------
// The check.

// checkVerify reports the first broken invariant (an empty name when all hold).
// No message carries a path or a pid: a replay repeats it.
func checkVerify(snap *verifySnap, events []verifyEvent) (name, message string, expected, observed any) {
	for _, check := range []func(*verifySnap, []verifyEvent) (string, string, any, any){
		checkFailedNeverAccepted, checkWaitsAgree, checkNoOldResult, checkOneRunPerReport, checkNothingStays,
		checkVerifyExits,
	} {
		if name, message, expected, observed = check(snap, events); name != "" {
			return name, message, expected, observed
		}
	}
	return "", "", nil, nil
}

func checkFailedNeverAccepted(_ *verifySnap, events []verifyEvent) (string, string, any, any) {
	for _, ev := range events {
		if !ev.Accept || ev.Exit != 0 {
			continue
		}
		for i, how := range ev.Ended {
			if how != "passed" {
				return "failed-never-accepted", fmt.Sprintf("accept exited 0, and the last run of line %d for this report: %s", i+1, how), "passed", how
			}
		}
	}
	return "", "", nil, nil
}

func checkWaitsAgree(_ *verifySnap, events []verifyEvent) (string, string, any, any) {
	for _, ev := range events {
		if ev.Pair && ev.First != ev.Second {
			return "waits-agree", "two waits at once gave two results", ev.First, ev.Second
		}
	}
	return "", "", nil, nil
}

func checkNoOldResult(snap *verifySnap, _ []verifyEvent) (string, string, any, any) {
	for _, l := range snap.Lines {
		if l.Answered && l.Result <= l.Base {
			return "no-old-result", fmt.Sprintf("the result of line %d is of run %d, and the report changed after run %d", l.Line, l.Result, l.Base), "a run after " + strconv.Itoa(l.Base), l.Result
		}
	}
	return "", "", nil, nil
}

func checkOneRunPerReport(snap *verifySnap, _ []verifyEvent) (string, string, any, any) {
	for _, l := range snap.Lines {
		if l.Runs > l.Allowed {
			return "one-run-per-report", fmt.Sprintf("line %d ran %d times for this report, and %d are allowed", l.Line, l.Runs-l.Base, l.Allowed-l.Base), l.Allowed, l.Runs
		}
	}
	return "", "", nil, nil
}

func checkNothingStays(snap *verifySnap, _ []verifyEvent) (string, string, any, any) {
	if snap.Shut == 0 && snap.Alive > 0 {
		return "nothing-stays", strconv.Itoa(snap.Alive) + " programs of the lines are alive after the waits ended", 0, snap.Alive
	}
	if snap.Locks > 0 {
		return "nothing-stays", strconv.Itoa(snap.Locks) + " results are still locked after the waits ended", 0, snap.Locks
	}
	return "", "", nil, nil
}

// checkVerifyExits comes last, so a broken invariant is named by its own name:
// a wait and an accept exit 0 when every line passed, and 16 when one did not.
func checkVerifyExits(_ *verifySnap, events []verifyEvent) (string, string, any, any) {
	for _, ev := range events {
		if ev.Op != "" && ev.Exit != ev.Want {
			return "act-" + ev.Op + "-exit", fmt.Sprintf("soho %s exited %d, and the lines ask for %d", ev.Op, ev.Exit, ev.Want), ev.Want, ev.Exit
		}
	}
	return "", "", nil, nil
}
