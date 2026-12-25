// The copies model (SOH-998 stage 2): the registry of mutation copies. Tear
// looks for orders of commands that remove a copy whose owner is alive, or
// that lose a line of the registry, over the real soho and the fake core.
//
// One trial runs one orchestrator and two workers. Every command runs with the
// identity of the terminal its action names: the orchestrator's, or a worker's
// (HC_TERMINAL_ID, SOHO_AGENT and SOHO_REGISTRY_DIR, as spawn gives them). Soho
// proves the orchestrator before it removes a copy without a worker, so the
// fake core holds a record of that terminal with this host's own process.
//
// An action with a second one ("with") starts both soho processes together and
// waits for both. Only pairs that end the same way in either order are offered,
// so the reply, the snapshot and the next choices do not tell which one came
// first and a token replays.
//
// The model keeps one record per copy: who owns it, and whether a command that
// may remove it did. It compares that with the registry, the queue and the
// folders. The invariants:
//
//   - live-owner-keeps-its-copy: gc never removes the copy of a live terminal,
//     nor of a worker that is released and still open;
//   - foreign-copy-stays: a folder of another project stays;
//   - no-lost-row: a copy that was registered and not removed has exactly one
//     line, in the registry or in the queue;
//   - no-row-without-reason: a copy that a command removed is gone from the
//     disk and from the registry, and every line names a copy of the trial;
//   - refused-changes-nothing: a refused copies release changes neither.
//
// The planted bug "lost-row": the observe leaves out the line of the last copy
// that was registered.
//
// Left out on purpose:
//   - SOH-1007: a queued line that names a copy of another live worker;
//   - `gc --older-than 0` while a worker is released, still open, and owns a
//     copy (release --keep-copies): gc removes that copy, which commands.md
//     documents ("owner released or gone") and live-owner-keeps-its-copy
//     forbids. With the default age of 2 h no trial is old enough to meet it;
//   - a copy of a live worker whose task is closed, which gc may remove: no
//     action dispatches a task.
package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
)

const (
	// copiesTestID is the copies model test's identity in tear's report.
	copiesTestID = "copies"
	// copiesBugName is the copies test's planted bug.
	copiesBugName = "lost-row"
	// copiesMaxSteps bounds one copies trial.
	copiesMaxSteps = 12
	// copiesMax bounds the copies a trial holds at once.
	copiesMax = 5
	// copiesRefusedExit is the documented exit of a refused copies release.
	copiesRefusedExit = 2
	// originMarker ends the name of the file beside a copy that says where it
	// comes from.
	originMarker = ".soho-origin"
	// noOwner is the registry's owner of a copy without a worker.
	noOwner = "-"
	// workerExitRoots is where soho gc looks for the leftovers of worker
	// launches of the whole machine. build points the soho of this host
	// somewhere else, and shieldGc proves it before the first removal.
	workerExitRoots = "/tmp/wx-"
)

// copiesNames is the worker pool.
var copiesNames = []string{"soh998-k0", "soh998-k1"}

// hostStarted is the start of this process: the creation time of the
// orchestrator's terminal in the fake core.
var hostStarted = time.Now()

// copiesWorker is the record of one worker name.
type copiesWorker struct {
	Name     string
	Rostered bool
	Open     bool // its terminal is live
}

// copiesCopy is the record of one copy. ID names it on the wire, where a path
// would change between a run and its replay.
type copiesCopy struct {
	ID       string
	Path     string
	Owner    string // a worker name, or noOwner
	Terminal string // the terminal that registered it
	Removed  bool   // a command that may remove it did
}

// copiesAction is one action. Who runs it is a worker name, or "" for the
// orchestrator.
type copiesAction struct {
	Op     string        `json:"op"` // spawn | end | foreign | register | drop | release | gc
	Who    string        `json:"who,omitempty"`
	Name   string        `json:"name,omitempty"` // spawn, end, release: the worker
	Copy   string        `json:"copy,omitempty"` // drop: the copy
	Add    bool          `json:"add,omitempty"`  // register: copies add, not mutation-copy
	Queued bool          `json:"queued,omitempty"`
	Close  bool          `json:"close,omitempty"`
	Keep   bool          `json:"keep,omitempty"`
	All    bool          `json:"all,omitempty"` // gc: whatever the age
	With   *copiesAction `json:"with,omitempty"`
}

// copiesEvent is what one command left to judge.
type copiesEvent struct {
	// gc: the copies of live owners it took.
	Taken []string
	// a copies release that must be refused.
	Refusal    bool
	Copy       string
	Exit, Want int
	Changed    bool
}

// copiesModel is the trial's record.
type copiesModel struct {
	workers []*copiesWorker
	copies  []*copiesCopy
	foreign string // the folder of another project
	marker  string // what the marker of that folder says
	events  []copiesEvent
	reach   map[string]int
}

func newCopiesModel() *copiesModel {
	m := &copiesModel{reach: map[string]int{}}
	for _, n := range copiesNames {
		m.workers = append(m.workers, &copiesWorker{Name: n})
	}
	return m
}

func (m *copiesModel) worker(name string) *copiesWorker {
	for _, w := range m.workers {
		if w.Name == name {
			return w
		}
	}
	return nil
}

func (m *copiesModel) here() []*copiesCopy {
	out := []*copiesCopy{}
	for _, c := range m.copies {
		if !c.Removed {
			out = append(out, c)
		}
	}
	return out
}

// ownerAlive reports whether the copy's owner is alive: the worker, or the
// terminal of a copy without one.
func (m *copiesModel) ownerAlive(c *copiesCopy) bool {
	name := c.Owner
	if name == noOwner {
		name = c.Terminal
	}
	w := m.worker(name)
	return w == nil || w.Open // no worker: the orchestrator
}

// ---------------------------------------------------------------------------------------------
// The choices.

// ageless reports whether gc may run whatever the age: see "Left out".
func (m *copiesModel) ageless() bool {
	for _, c := range m.here() {
		if w := m.worker(c.Owner); w != nil && w.Open && !w.Rostered {
			return false
		}
	}
	return true
}

// holdsUnowned reports whether a copy without a worker names this terminal.
func (m *copiesModel) holdsUnowned(terminal string) bool {
	return slices.ContainsFunc(m.here(), func(c *copiesCopy) bool { return c.Owner == noOwner && c.Terminal == terminal })
}

// choices offers what the record allows, always in the same order.
func (m *copiesModel) choices() []any {
	out := []any{}
	add := func(weight int, a copiesAction) {
		out = append(out, map[string]any{"weight": weight, "action": a})
	}
	gcs := []copiesAction{{Op: "gc"}}
	if m.ageless() {
		gcs = append(gcs, copiesAction{Op: "gc", All: true})
	}
	busy := 0 // the workers that hold a row or a terminal: two at most
	for _, w := range m.workers {
		if w.Rostered || w.Open {
			busy++
		}
	}
	callers := []string{""}
	team := []string{""} // the callers no gc closes
	for _, w := range m.workers {
		if w.Open {
			callers = append(callers, w.Name)
			if w.Rostered {
				team = append(team, w.Name)
			}
		}
	}
	for _, w := range m.workers {
		switch {
		case w.Rostered && w.Open:
			for _, keep := range []bool{false, true} {
				add(3, copiesAction{Op: "release", Name: w.Name, Keep: keep})
				add(2, copiesAction{Op: "release", Name: w.Name, Close: true, Keep: keep})
			}
			add(2, copiesAction{Op: "end", Name: w.Name})
			for _, gc := range gcs {
				// A copy that the worker made while it was released is held by
				// its terminal, which this release ends: whether an ageless gc
				// takes it would tell which command came first.
				if !gc.All || !m.holdsUnowned(w.Name) {
					add(2, copiesAction{Op: "release", Name: w.Name, Close: true, With: &gc})
				}
			}
		case w.Rostered, w.Open:
			add(3, copiesAction{Op: "release", Name: w.Name, Close: true})
		case busy < len(copiesNames) && slices.Contains(copiesNames, w.Name):
			add(6, copiesAction{Op: "spawn", Name: w.Name})
		}
	}
	here := m.here()
	if len(here) < copiesMax {
		for _, who := range callers {
			add(2, copiesAction{Op: "register", Who: who})
			add(2, copiesAction{Op: "register", Who: who, Add: true})
		}
		for _, who := range team {
			if who != "" {
				add(1, copiesAction{Op: "register", Who: who, Add: true, Queued: true})
			}
			for _, gc := range gcs {
				add(1, copiesAction{Op: "register", Who: who, With: &gc})
				add(1, copiesAction{Op: "register", Who: who, Add: true, With: &gc})
			}
		}
	}
	if len(here) < copiesMax-1 {
		for i, who := range team {
			for _, other := range team[i:] {
				for _, byAdd := range []bool{false, true} {
					add(2, copiesAction{Op: "register", Who: who, Add: byAdd, With: &copiesAction{Op: "register", Who: other, Add: byAdd}})
				}
			}
		}
	}
	for _, c := range here {
		for _, who := range callers {
			a := copiesAction{Op: "drop", Who: who, Copy: c.ID}
			add(2, a)
			if m.mayDrop(who, c) && slices.Contains(team, who) {
				for _, gc := range gcs {
					a.With = &gc
					add(1, a)
				}
			}
		}
	}
	for _, gc := range gcs {
		add(4, gc)
	}
	if m.foreign == "" {
		add(3, copiesAction{Op: "foreign"})
	}
	return out
}

// mayDrop is the documented rule of copies release: a worker drops its own
// copies, and the orchestrator the ones its terminal made without a worker.
func (m *copiesModel) mayDrop(who string, c *copiesCopy) bool {
	if who == "" {
		return c.Owner == noOwner && c.Terminal == callerTerminal
	}
	return c.Owner == who
}

// ---------------------------------------------------------------------------------------------
// The actions.

// copiesReachKey names an action by its form, its caller and its pair.
func copiesReachKey(m *copiesModel, a copiesAction) string {
	key := a.Op
	switch a.Op {
	case "register":
		key += map[bool]string{false: ":mutation-copy", true: ":add"}[a.Add]
		if a.Queued {
			key += ":queued"
		}
		key += map[bool]string{true: "/orchestrator", false: "/worker"}[a.Who == ""]
	case "release":
		if a.Close {
			key += "--close"
		}
		if a.Keep {
			key += "--keep-copies"
		}
	case "gc":
		if a.All {
			key += ":any-age"
		}
	case "drop":
		c := m.copyOf(a.Copy)
		switch {
		case c == nil:
		case a.Who == "":
			key += "/orchestrator"
		case a.Who == c.Owner:
			key += "/owner"
		default:
			key += "/other-worker"
		}
		if c != nil {
			key += map[bool]string{true: ":allowed", false: ":refused"}[m.mayDrop(a.Who, c)]
		}
	}
	if a.With != nil {
		key += " + " + copiesReachKey(m, *a.With)
	}
	return key
}

func (m *copiesModel) copyOf(id string) *copiesCopy {
	for _, c := range m.copies {
		if c.ID == id {
			return c
		}
	}
	return nil
}

// copiesCommand is one soho command of an action and what it answered.
type copiesCommand struct {
	action copiesAction
	args   []string
	env    []string
	made   *copiesCopy // register
	out    string
	errs   string
	code   int
}

// copiesPrepare checks one action against the record and builds its command.
func (t *trial) copiesPrepare(a copiesAction, second bool) (*copiesCommand, error) {
	m := t.copies
	c := &copiesCommand{action: a, env: []string{"FAKEHC_REGISTER_SPAWNS=1", "SOHO_DISPATCH_WAKE=off"}}
	if a.Who != "" {
		w := m.worker(a.Who)
		if w == nil || !w.Open {
			return nil, fmt.Errorf("%s names a caller with no live terminal: %s", a.Op, a.Who)
		}
		c.env = append(c.env, "HC_TERMINAL_ID="+w.Name, "SOHO_AGENT="+w.Name, "SOHO_REGISTRY_DIR="+t.copiesSession())
	}
	w := m.worker(a.Name)
	switch a.Op {
	case "spawn":
		if w == nil || w.Rostered || w.Open {
			return nil, fmt.Errorf("spawn names no free worker: %s", a.Name)
		}
		c.args = []string{"spawn", "implementer", "--kind", "pi", "--name", a.Name, "--fresh"}
	case "release":
		if w == nil || !w.Rostered && !w.Open {
			return nil, fmt.Errorf("release names no worker: %s", a.Name)
		}
		c.args = []string{"release", a.Name}
		if a.Close {
			c.args = append(c.args, "--close")
		}
		if a.Keep {
			c.args = append(c.args, "--keep-copies")
		}
	case "gc":
		c.args = []string{"gc", "--yes"}
		if a.All {
			c.args = append(c.args, "--older-than", "0")
			if !second {
				c.args = append(c.args, "--include-unregistered")
			}
		}
	case "drop":
		held := m.copyOf(a.Copy)
		if held == nil || held.Removed {
			return nil, fmt.Errorf("drop names no copy: %s", a.Copy)
		}
		c.args = []string{"copies", "release", held.Path}
	case "register":
		terminal, owner := callerTerminal, noOwner
		if a.Who != "" {
			terminal = a.Who
			if m.worker(a.Who).Rostered {
				owner = a.Who
			}
		}
		c.made = &copiesCopy{ID: "c" + strconv.Itoa(len(m.copies)+1), Owner: owner, Terminal: terminal}
		m.copies = append(m.copies, c.made)
		c.args = []string{"mutation-copy", "--print-path", "--source", t.projDir}
		if a.Add {
			c.made.Path = filepath.Join(t.dir, "made", c.made.ID)
			if err := writeSmallFolder(c.made.Path); err != nil {
				return nil, err
			}
			c.args = []string{"copies", "add", c.made.Path}
		}
	default:
		return nil, fmt.Errorf("unknown copies action op: %s", a.Op)
	}
	return c, nil
}

// copiesAct runs one action, or two commands together, and moves the record.
func (t *trial) copiesAct(id int, a copiesAction) (*Reply, error) {
	m := t.copies
	t.logTrialEvent("act", a)
	defect := func(err error) (*Reply, error) { return newReply(id, nil).failDefect(err.Error()), nil }
	ok := newReply(id, []string{nodeName}).okResult(map[string]any{"done": a.Op})
	key := copiesReachKey(m, a)
	switch a.Op {
	case "end":
		w := m.worker(a.Name)
		if w == nil || !w.Open || !trialHostOf(t).fakeKill(t, a.Name) {
			return defect(fmt.Errorf("the terminal of %s did not end", a.Name))
		}
		w.Open = false
		m.reach[key]++
		return ok, nil
	case "foreign":
		m.foreign = filepath.Join(t.tmpHome, "soho-mutation-foreign")
		if err := writeSmallFolder(m.foreign); err != nil {
			return defect(err)
		}
		other := filepath.Join(t.dir, "other-project")
		m.marker = "project=" + filepath.Join(other, ".git") + "\nsource=" + other + "\ncreated=2026-01-01T00:00:00Z\nworker=-\nterminal=-\nworkspace=-\n"
		if err := os.WriteFile(m.foreign+originMarker, []byte(m.marker), 0o600); err != nil {
			return defect(err)
		}
		m.reach[key]++
		return ok, nil
	}

	subs := []copiesAction{a}
	if a.With != nil {
		subs = append(subs, *a.With)
	}
	commands := []*copiesCommand{}
	for i, sub := range subs {
		c, err := t.copiesPrepare(sub, i > 0)
		if err != nil {
			return defect(err)
		}
		commands = append(commands, c)
	}
	var gc *copiesCommand
	for _, c := range commands {
		if c.action.Op == "gc" {
			gc = c
			if err := t.shieldGc(); err != nil {
				return defect(err)
			}
		}
	}
	before, err := t.copiesRaw()
	if err != nil {
		return defect(err)
	}
	if a.Queued {
		err = t.copiesQueued(commands)
	} else {
		err = t.sohoTogether(commands)
	}
	if err != nil {
		return defect(err)
	}
	m.reach[key]++

	for _, c := range commands {
		sub := c.action
		if sub.Op == "drop" {
			held := m.copyOf(sub.Copy)
			if !m.mayDrop(sub.Who, held) {
				after, err := t.copiesRaw()
				if err != nil {
					return defect(err)
				}
				m.events = append(m.events, copiesEvent{Refusal: true, Copy: held.ID, Exit: c.code, Want: copiesRefusedExit, Changed: before != after})
				continue // checkCopies judges it
			}
		}
		if c.code != 0 {
			return newReply(id, []string{nodeName}).failAssert("act-"+sub.Op+"-exit", actFailureMessage(sub.Op, sub.Name+sub.Copy, c.code, c.out+c.errs), 0, c.code), nil
		}
		switch sub.Op {
		case "spawn":
			// The core may still hold the name of a terminal that ended on its
			// own: soho then opens the worker under the next free one.
			name := comebackSpawnedName(c.out)
			if name == "" {
				return defect(fmt.Errorf("the spawn printed no worker name: %s", first4KiB(c.out)))
			}
			w := m.worker(name)
			if w == nil {
				w = &copiesWorker{Name: name}
				m.workers = append(m.workers, w)
			}
			w.Rostered, w.Open = true, true
		case "register":
			path := c.made.Path
			if !sub.Add {
				path = strings.TrimSpace(c.out)
			}
			// Only the folder is resolved: a gc beside this may have taken
			// the copy, and the check says so.
			parent, err := filepath.EvalSymlinks(filepath.Dir(path))
			if err != nil || !filepath.IsAbs(path) {
				return defect(fmt.Errorf("the registration printed no path of a copy: %s", first4KiB(c.out)))
			}
			c.made.Path = filepath.Join(parent, filepath.Base(path))
		case "drop":
			m.copyOf(sub.Copy).Removed = true
		case "release":
			w := m.worker(sub.Name)
			if w.Rostered && !sub.Keep {
				for _, held := range m.here() {
					held.Removed = held.Owner == sub.Name
				}
			}
			w.Rostered = false
			w.Open = w.Open && !sub.Close
		}
	}
	// A spawn drops the row of any worker whose terminal ended: only the
	// roster tells whether a dead worker is still in the team.
	if roster, err := t.observe(); err != nil {
		return defect(err)
	} else {
		for _, w := range m.workers {
			w.Rostered = w.Rostered && (w.Open || slices.Contains(roster, w.Name))
		}
	}
	if gc != nil {
		ev := copiesEvent{}
		for _, c := range m.here() {
			said := strings.Contains(gc.out, "removed "+c.Path+" ")
			switch {
			case !m.ownerAlive(c):
				c.Removed = said
			case said || a.With == nil && !smallFolderThere(c.Path):
				// Beside another command only what gc says is gc's.
				ev.Taken = append(ev.Taken, c.ID)
			}
		}
		if ev.Taken != nil {
			m.events = append(m.events, ev)
		}
		// gc closes the terminal of a released worker (feature-map.md).
		for _, w := range m.workers {
			rec, ok := coreRecordOf(t.coreDir, w.Name)
			w.Open = w.Open && (w.Rostered || ok && rec.State == "live")
		}
	}
	return ok, nil
}

// sohoTogether starts every command and then waits for all of them, each under
// the host's bound and held by identity, so a close ends what is left.
func (t *trial) sohoTogether(commands []*copiesCommand) error { return t.sohoWatched(commands, nil) }

// sohoWatched is sohoTogether with a watch, called while the commands run. ended says whether every command has ended by itself.
func (t *trial) sohoWatched(commands []*copiesCommand, watch func(ended func() bool) error) error {
	ctx, cancel := context.WithTimeout(context.Background(), sohoTimeout)
	defer cancel()
	type running struct {
		proc      *liveProc
		out, errs *strings.Builder
		done      chan struct{}
	}
	started := []running{}
	var failed error
	for _, c := range commands {
		cmd := exec.CommandContext(ctx, trialHostOf(t).sohoBin, c.args...)
		cmd.Dir, cmd.Env = t.projDir, t.envWith(c.env...)
		r := running{proc: &liveProc{cmd: cmd}, out: &strings.Builder{}, errs: &strings.Builder{}, done: make(chan struct{})}
		cmd.Stdout, cmd.Stderr = r.out, r.errs
		if err := cmd.Start(); err != nil {
			failed = fmt.Errorf("start soho %s: %w", c.args[0], err)
			break
		}
		t.procs = append(t.procs, r.proc)
		started = append(started, r)
		go func() {
			_ = cmd.Wait() // the exit code tells
			close(r.done)
		}()
	}
	if failed == nil && watch != nil {
		failed = watch(func() bool {
			for _, r := range started {
				select {
				case <-r.done:
				default:
					return false
				}
			}
			return true
		})
	}
	if failed != nil {
		cancel() // ends the ones that run
	}
	for i, r := range started {
		<-r.done
		r.proc.done = true
		commands[i].out, commands[i].errs = r.out.String(), r.errs.String()
		commands[i].code = r.proc.cmd.ProcessState.ExitCode()
	}
	return failed
}

// copiesQueued runs the commands while the session folder is read-only, as a
// worker's sandbox makes it: the registration goes to the queue.
func (t *trial) copiesQueued(commands []*copiesCommand) error {
	sess := t.copiesSession()
	if err := os.Chmod(sess, 0o500); err != nil {
		return err
	}
	err := t.sohoTogether(commands)
	if back := os.Chmod(sess, 0o700); err == nil {
		err = back
	}
	return err
}

// shieldGc proves, once per host and before the first gc that removes, that
// the soho of this host does not look at the leftovers of this machine.
func (t *trial) shieldGc() error {
	h := trialHostOf(t)
	if h.gcShielded {
		return nil
	}
	out, errs, code, err := t.sohoStreams([]string{"gc"})
	if err != nil {
		return err
	}
	if code != 0 || strings.Contains(out+errs, workerExitRoots) {
		return fmt.Errorf("soho gc looks at %s* of this machine, or failed (exit %d): nothing was removed", workerExitRoots, code)
	}
	h.gcShielded = true
	return nil
}

// openCopies prepares the trial: a project of its own with a few files, and
// the orchestrator's terminal in the fake core.
func (t *trial) openCopies() error {
	t.copies = newCopiesModel()
	if err := writeSmallFolder(t.projDir); err != nil {
		return err
	}
	if err := t.gitInit(); err != nil {
		return err
	}
	rec, err := json.Marshal(map[string]any{
		"address": callerTerminal, "name": callerTerminal, "state": "live",
		"status": map[string]string{"state": "working"},
		"labels": map[string]string{"soho.session": "tear-fake-session"},
		"pid":    os.Getpid(), "created_ms": hostStarted.UnixMilli(),
	})
	if err != nil {
		return err
	}
	path := orchestratorRecord(t.coreDir)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	return os.WriteFile(path, rec, 0o600)
}

// orchestratorRecord is the core's record of the orchestrator's terminal. It
// names this very process, so closeTrial drops it before it ends the others.
func orchestratorRecord(coreDir string) string {
	return filepath.Join(coreDir, "terminals", callerTerminal+".json")
}

// ---------------------------------------------------------------------------------------------
// The files.

func writeSmallFolder(dir string) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	for _, name := range []string{"one.txt", "two.txt"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(name+"\n"), 0o600); err != nil {
			return err
		}
	}
	return nil
}

// smallFolderThere reports whether a copy still has its files.
func smallFolderThere(dir string) bool {
	for _, name := range []string{"one.txt", "two.txt"} {
		if _, err := os.Stat(filepath.Join(dir, name)); err != nil {
			return false
		}
	}
	return true
}

// copiesSession is the session folder of the trial.
func (t *trial) copiesSession() string { return filepath.Join(t.stateDir, "tear-fake-session") }

// copiesLines reads the path of every line of the registry and of the queue,
// and the lines themselves.
func (t *trial) copiesLines() (paths, lines []string, err error) {
	for _, file := range []struct {
		path   string
		column int
	}{
		{filepath.Join(t.copiesSession(), "copies.tsv"), 0},
		{filepath.Join(t.tmpHome, "soho", "tear-fake-session", "copies.pending.tsv"), 1},
	} {
		data, err := os.ReadFile(file.path)
		if err != nil && !os.IsNotExist(err) {
			return nil, nil, err
		}
		for i, line := range strings.Split(string(data), "\n") {
			if i == 0 || line == "" {
				continue // the header
			}
			fields := strings.Split(line, "\t")
			if len(fields) <= file.column {
				return nil, nil, fmt.Errorf("%s has a line of %d columns", filepath.Base(file.path), len(fields))
			}
			paths = append(paths, fields[file.column])
			lines = append(lines, strings.Join(fields[file.column:], "\t"))
		}
	}
	sort.Strings(lines)
	return paths, lines, nil
}

// copiesRaw is what a refused release must leave: every line, whichever of the
// two files holds it, and every copy on the disk with its marker.
func (t *trial) copiesRaw() (string, error) {
	_, lines, err := t.copiesLines()
	for _, c := range t.copies.copies {
		if c.Path != "" {
			marker, _ := os.ReadFile(c.Path + originMarker)
			lines = append(lines, c.ID+" "+strconv.FormatBool(smallFolderThere(c.Path))+" "+string(marker))
		}
	}
	return strings.Join(lines, "\n"), err
}

// ---------------------------------------------------------------------------------------------
// The observe (settle) snapshot.

// copiesSnapCopy is one copy as the files have it.
type copiesSnapCopy struct {
	ID      string `json:"id"`
	Removed bool   `json:"removed"` // the record: a command removed it
	Lines   int    `json:"lines"`
	// OnDisk: a copy that must stay has all its files; of a removed one,
	// something is left at its path.
	OnDisk bool `json:"on_disk"`
}

// copiesSnap is the copies trial's observe.
type copiesSnap struct {
	Copies []copiesSnapCopy `json:"copies"`
	// Unknown counts the lines that name no copy of the trial.
	Unknown int `json:"unknown"`
	// ForeignGone: the trial made a folder of another project, and it is not
	// whole, or its marker does not say what it said.
	ForeignGone bool `json:"foreign_gone"`
}

func (t *trial) copiesObserve() (*copiesSnap, error) {
	m := t.copies
	paths, _, err := t.copiesLines()
	if err != nil {
		return nil, err
	}
	snap := &copiesSnap{Copies: []copiesSnapCopy{}, Unknown: len(paths)}
	last := -1
	for i, c := range m.copies {
		row := copiesSnapCopy{ID: c.ID, Removed: c.Removed, OnDisk: smallFolderThere(c.Path)}
		for _, p := range paths {
			if p == c.Path {
				row.Lines++
				snap.Unknown--
			}
		}
		if c.Removed {
			_, err := os.Lstat(c.Path)
			row.OnDisk = !os.IsNotExist(err)
		} else {
			last = i
		}
		snap.Copies = append(snap.Copies, row)
	}
	if m.foreign != "" {
		marker, err := os.ReadFile(m.foreign + originMarker)
		snap.ForeignGone = err != nil || string(marker) != m.marker || !smallFolderThere(m.foreign)
	}
	if t.bug == copiesBugName && last >= 0 {
		snap.Copies[last].Lines = 0
	}
	return snap, nil
}

// ---------------------------------------------------------------------------------------------
// The check.

// checkCopies reports the first broken invariant (an empty name when all
// hold). No message carries a path: a replay repeats it.
func checkCopies(snap *copiesSnap, events []copiesEvent) (name, message string, expected, observed any) {
	for _, check := range []func(*copiesSnap, []copiesEvent) (string, string, any, any){
		checkLiveOwnerKeeps, checkRefusedChangesNothing, checkForeignStays, checkNoLostRow, checkNoRowWithoutReason,
	} {
		if name, message, expected, observed = check(snap, events); name != "" {
			return name, message, expected, observed
		}
	}
	return "", "", nil, nil
}

func checkLiveOwnerKeeps(_ *copiesSnap, events []copiesEvent) (string, string, any, any) {
	for _, ev := range events {
		if len(ev.Taken) > 0 {
			return "live-owner-keeps-its-copy", "gc removed " + strings.Join(ev.Taken, ", ") + ", whose owner is alive", "kept", ev.Taken
		}
	}
	return "", "", nil, nil
}

func checkRefusedChangesNothing(_ *copiesSnap, events []copiesEvent) (string, string, any, any) {
	for _, ev := range events {
		if !ev.Refusal {
			continue
		}
		if ev.Exit != ev.Want {
			return "refused-changes-nothing", fmt.Sprintf("the copies release of %s by another caller exited %d, want the refusal %d", ev.Copy, ev.Exit, ev.Want), ev.Want, ev.Exit
		}
		if ev.Changed {
			return "refused-changes-nothing", "the refused copies release of " + ev.Copy + " changed the registry or the disk", "unchanged", "changed"
		}
	}
	return "", "", nil, nil
}

func checkForeignStays(snap *copiesSnap, _ []copiesEvent) (string, string, any, any) {
	if snap.ForeignGone {
		return "foreign-copy-stays", "the folder of another project, or its marker, is gone or changed", "there", "gone"
	}
	return "", "", nil, nil
}

func checkNoLostRow(snap *copiesSnap, _ []copiesEvent) (string, string, any, any) {
	for _, c := range snap.Copies {
		if !c.Removed && c.Lines != 1 {
			return "no-lost-row", fmt.Sprintf("%s was registered and not removed, and has %d lines", c.ID, c.Lines), 1, c.Lines
		}
	}
	return "", "", nil, nil
}

func checkNoRowWithoutReason(snap *copiesSnap, _ []copiesEvent) (string, string, any, any) {
	for _, c := range snap.Copies {
		if c.Removed && (c.Lines != 0 || c.OnDisk) {
			return "no-row-without-reason", fmt.Sprintf("%s was removed, and has %d lines and on disk %v", c.ID, c.Lines, c.OnDisk), "no line and no folder", c
		}
		if !c.Removed && !c.OnDisk {
			return "no-row-without-reason", c.ID + " left the disk with no command that may remove it, and keeps its line", "on disk", "gone"
		}
	}
	if snap.Unknown > 0 {
		return "no-row-without-reason", strconv.Itoa(snap.Unknown) + " lines name no copy of the trial", 0, snap.Unknown
	}
	return "", "", nil, nil
}
