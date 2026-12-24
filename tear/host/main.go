// Command tear-host is the test-only process host for the tear roster model
// test (SOH-823 stage 1). It is not part of the product binary: `go run
// ./tear/host` from the repository root, started by tear with
// `tear test --host '<command>'`, speaks Tear's JSON-lines host protocol (v4)
// on the channel tear names (see protocol.go).
//
// One trial of the model is one soho instance: the host builds the real soho
// binary from this worktree plus the fake `hc` (tear/host/fakehc) and a fake
// `pi` assistant, then drives `soho spawn` and `soho release --close` against
// a per-trial state directory under the repository's .tmp/soh823/, with
// SOHO_TRANSPORT=hc, the fake binaries first on PATH and HOME, XDG_* and
// TMPDIR under the trial directory, and the host's session-family overrides
// (SOHO_*, HC_*, HERDR_* and the agent families — SOHO_BIN above all) scrubbed
// from the child's environment. Nothing touches .soho/ or the user's
// configuration.
//
// The model (describe/choices/check live here because tear runs a host
// command as the whole target — a *.tear.ts file cannot mount a process host
// of another language):
//
//   - actions: spawn one implementer (--kind pi --name <name>) or release a
//     name with --close, over a fixed pool of four names;
//   - invariants, checked at every quiet step against the roster the observe
//     (settle) reported: every live name appears exactly once
//     (spawned-present), a released or never-spawned name appears zero times
//     (released-absent), and no name appears twice (no-duplicates);
//   - the planted bug "stale-roster" (open carries it under --plant-bug):
//     the observe reports the roster as it stood before the step's action,
//     so a spawn's row is missing from the snapshot the check reads.
//
// Every process the host starts (soho, the builds) is run to completion with
// a bounded context and held by identity (its exec.Cmd) until reaped; close
// signals only the ones it still holds unreaped, never a reaped PID another
// process may own now. The fake `hc` and fake `pi` are started by soho
// itself, not by this host, and die with it.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/djalmajr/soho/internal/testutil/testenv"
)

const (
	// testID is the roster model test's identity in tear's report and tokens.
	testID = "roster"
	// nodeName is the single node this host serves.
	nodeName = "soho"
	// bugName is the roster test's planted bug: tear passes it in open under
	// --plant-bug (or --bug-name), and the observe then reports the roster
	// as it stood before the step's action.
	bugName = "stale-roster"
	// maxSteps bounds one roster trial.
	maxSteps = 12
	// sohoTimeout bounds one soho invocation; spawn's readiness proof alone
	// waits up to 30 s, release's Pi close polls within its own deadline.
	sohoTimeout = 120 * time.Second
	// callerTerminal is the trial orchestrator's terminal identity: the
	// HC_TERMINAL_ID every soho run of the trial arms wakes as, unless an
	// action arms as the other caller instead.
	callerTerminal = "tear-host-terminal"
	// releaseWorkingRefusalExit is the exit the product gives a
	// `release --close` of a still working worker with no report on disk
	// (internal/cli/release.go:359-364, DieFriction code 3): the one nonzero
	// release exit the models expect, so it stays an expected reply the
	// invariants check (the name stays live, the task as it was).
	releaseWorkingRefusalExit = 3
	// releaseStateMissingExit is the exit the product gives a release while
	// no session state directory exists yet: since SOH-854 the release
	// refuses before the worker lifecycle lock and any transport call, with
	// the not-in-roster code (internal/cli/release.go:297-303, DieFriction
	// code 3), naming the state dir it looked for and the cwd rule. The
	// product never initializes state for an unknown name, so a release that
	// runs before the session's first spawn — the roster trial's fresh state,
	// where the model releases a name nobody spawned — exits 3 here, the same
	// code the not-in-roster refusal gives once a spawn has created the
	// session directory.
	releaseStateMissingExit = 3
	// laneFullRefusalExit is the exit a spawn into a full lane dies with
	// (internal/spawn/spawn.go busyLane: platform.Die("", 10) after its
	// {"status":"busy",…} line): the one nonzero spawn exit the models
	// expect, so it stays an expected reply (the name is rostered by
	// nothing).
	laneFullRefusalExit = 10
	// closeExitWait bounds how long close's fallback waits for a signalled
	// process to leave the process table (SOH-853): a signalled process
	// dies at once, so the wait only covers the reap — an exiting process
	// lingers as an unreaped zombie, which runs no program. The bound keeps
	// close bounded; it never withholds a signal.
	closeExitWait = 5 * time.Second
	// closeHandoffWait bounds how long close's fallback waits for a
	// supervisor handoff in flight to finish (SOH-882, PR #917 review F1):
	// on a re-arm the previous supervisor can still hold the lock and its
	// identity file while the sidecar already names the new one, so the
	// proof fails for a pid that is simply not the holder yet. The bound
	// keeps close bounded; at it an unproven pid is reported as the
	// leftover it always was, never signalled.
	closeHandoffWait = 5 * time.Second
)

// names is the worker-name pool the choices offer: a handful of distinct
// keys, so collisions and boundaries happen often.
var names = []string{"soh823-w0", "soh823-w1", "soh823-w2", "soh823-w3"}

// host is one tear host process: the builds it made once, and the trial it
// is serving (nil between open and close).
type host struct {
	root    string // repository root (the worktree)
	tmp     string // <root>/.tmp/soh823
	sohoBin string // the real soho binary, built from this worktree
	hcBin   string // the fake hc (tear/host/fakehc)
	piBin   string // the fake pi assistant
	trial   *trial
	trialN  int
	// reach counts the actions this host ran, per form (comeback, copies and verify).
	reach map[string]int
	// gcShielded: soho gc was proved not to look at this machine's leftovers.
	gcShielded bool
}

// trial is one open..close span: a fresh state directory and the model's own
// record of what the actions did.
type trial struct {
	n        int
	dir      string   // <tmp>/state-<random>: everything this trial may write
	stateDir string   // SOHO_STATE_DIR: <trial>/state
	coreDir  string   // FAKECORE_DIR: <trial>/fakecore, the fake core's records
	homeDir  string   // HOME: <trial>/home
	tmpHome  string   // TMPDIR: <trial>/tmp
	projDir  string   // the worker cwd: <trial>/proj
	kind     string   // "roster", "wake", "settle", "system", "reopen", "comeback", "copies" or "verify": the test open selected
	bug      string   // "" or the test's planted bug, from open
	live     []string // names the roster must hold now (spawn order)
	released []string // names released with --close, in order
	// System-trial fields: the second caller's session state dir, the system
	// model's record and its observe's last answer.
	stateDirB  string       // system trials only: the second caller's SOHO_STATE_DIR
	system     *systemModel // the system model's record (system trials only)
	systemLook *wakeSnap    // the system observe's last answer, bug included
	// preAction is the roster as it stood before the current step's act:
	// what the stale-roster bug reports instead of the live roster.
	preAction    []string
	lastLook     []string          // the observe's last answer, bug included
	wake         *wakeModel        // the wake model's record (wake trials only)
	wakeLook     *wakeSnap         // the wake observe's last answer, bug included
	settle       *settleModel      // the settle model's record (settle trials only)
	settleLook   *settleSnap       // the settle observe's last answer, bug included
	reopen       *reopenModel      // the reopen model's record (reopen trials only)
	reopenLook   []string          // the reopen observe's last roster snapshot
	comeback     *comebackModel    // the comeback model's record (comeback trials only)
	comebackLook []comebackSnapRow // the comeback observe's last answer, bug included
	copies       *copiesModel      // the copies model's record (copies trials only)
	copiesLook   *copiesSnap       // the copies observe's last answer, bug included
	verify       *verifyModel      // the verify model's record (verify trials only)
	verifyLook   *verifySnap       // the verify observe's last answer, bug included
	procs        []*liveProc       // every process this trial started, by identity
}

// liveProc is one process the host started, held by identity — the exec.Cmd
// itself, never a bare PID: once Wait has reaped it (done), its PID may
// belong to another process, so close must not signal it.
type liveProc struct {
	cmd  *exec.Cmd
	done bool // Wait returned: the process is reaped
}

// killProcess sends the kill a close's stop sends; it is the one seam a test
// replaces to observe the signal without a second process.
var killProcess = func(p *os.Process) error { return p.Signal(os.Kill) }

// coreRecordsReadHook runs after close has read the core's records and
// before it reads any record's supervisor sidecar (SOH-882): a re-arm
// landing between those two reads leaves the record close holds over a
// sidecar already naming the new supervisor — the handoff window on the
// finished record's branch. It is empty in production: the fake core's
// exit-delay knob and the test's own launch open the window, and no
// product path sets it.
var coreRecordsReadHook = func() {}

// stop signals the held process only while the host still holds it
// unreaped: a reaped process (done) is never signalled, and a process whose
// identity was discarded is not either.
func (p *liveProc) stop() {
	if p.done || p.cmd == nil || p.cmd.Process == nil {
		return
	}
	p.done = true
	_ = killProcess(p.cmd.Process)
}

func main() {
	root, err := repoRoot()
	if err != nil {
		fmt.Fprintln(os.Stderr, "tear-host:", err)
		os.Exit(3)
	}
	h := &host{root: root, tmp: filepath.Join(root, ".tmp", "soh823")}
	theHost = h
	if err := h.build(); err != nil {
		fmt.Fprintln(os.Stderr, "tear-host: build:", err)
		os.Exit(3)
	}
	in, out, err := openChannel()
	if err != nil {
		fmt.Fprintln(os.Stderr, "tear-host:", err)
		os.Exit(3)
	}
	serveErr := serve(in, out, h.handle)
	closeChannel(in)
	// The reference's serveSystemOn closes the trial in its finally on every
	// exit path; mirror it, so an abrupt stop (an id-less decode failure,
	// tear hanging up) cannot leave held processes behind.
	h.closeTrial()
	if serveErr != nil {
		fmt.Fprintln(os.Stderr, "tear-host:", serveErr)
		os.Exit(3)
	}
}

// repoRoot walks up from the working directory to the directory holding
// go.mod: the worktree root, whatever directory tear started the host in.
func repoRoot() (string, error) {
	dir, err := os.Getwd()
	if err != nil {
		return "", err
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir, nil
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return "", errors.New("no go.mod above the working directory; run tear from inside the worktree")
		}
		dir = parent
	}
}

// programName is the file name a program needs to run on goos: Windows starts
// only a file with an executable extension.
func programName(name, goos string) string {
	if goos == "windows" {
		return name + ".exe"
	}
	return name
}

// gcRootVariable is the variable of soho that names the folder where gc looks
// for the leftovers of worker launches.
var gcRootVariable = "github.com/djalmajr/soho/internal/cli.gcWorkerExitRootParent"

// build prepares the binaries every soho invocation runs: the real soho from
// this worktree, the fake hc, and the fake pi assistant. The builds use the
// project's default Go build cache; the outputs live under .tmp/soh823/.
func (h *host) build() error {
	bin := filepath.Join(h.tmp, "bin")
	if err := os.MkdirAll(bin, 0o755); err != nil {
		return err
	}
	h.sohoBin = filepath.Join(bin, programName("soho", runtime.GOOS))
	h.hcBin = filepath.Join(bin, programName("hc", runtime.GOOS))
	h.piBin = filepath.Join(bin, "pi")
	script := []byte("#!/bin/sh\nexit 0\n")
	if runtime.GOOS == "windows" {
		h.piBin += ".cmd"
		script = []byte("@exit /b 0\r\n")
	}
	build := func(out, pkg string, flags ...string) error {
		cmd := exec.Command("go", append(append([]string{"build"}, flags...), "-o", out, pkg)...)
		cmd.Dir = h.root
		if err := cmd.Run(); err != nil {
			return fmt.Errorf("go build -o %s %s: %w", out, pkg, err)
		}
		return nil
	}
	// soho gc also collects the leftovers of worker launches of the whole
	// machine, from a fixed folder (/tmp). This soho looks at an empty name of
	// this host instead, so no trial removes anything of the user's.
	shield := "-X '" + gcRootVariable + "=" + filepath.Join(h.tmp, "no-worker-exits") + "'"
	if err := build(h.sohoBin, "./cmd/soho", "-ldflags", shield); err != nil {
		return err
	}
	// The linker ignores -X for a variable that does not exist. On Windows soho
	// never looks for such leftovers, so its program has no such variable.
	if runtime.GOOS == "windows" {
		// nothing to prove
	} else if symbols, err := exec.Command("go", "tool", "nm", h.sohoBin).Output(); err != nil {
		return fmt.Errorf("go tool nm %s: %w", h.sohoBin, err)
	} else if !strings.Contains(string(symbols), " "+gcRootVariable+"\n") {
		return fmt.Errorf("soho has no variable %s: its gc would look at the leftovers of this machine", gcRootVariable)
	}
	if err := build(h.hcBin, "./tear/host/fakehc"); err != nil {
		return err
	}
	if err := build(filepath.Join(bin, programName("verifyline", runtime.GOOS)), "./tear/host/verifyline"); err != nil {
		return err
	}
	// The fake pi assistant: spawn looks the kind's executable up on PATH and
	// the fake core never runs it, so an exit-0 script is the minimum that
	// admits a worker (a .cmd on Windows, the form npm installs there).
	if _, err := os.Stat(h.piBin); err != nil {
		if err := os.WriteFile(h.piBin, script, 0o755); err != nil {
			return err
		}
	}
	return nil
}

// handle routes one request. The ops a single-node, message-free host needs
// are describe, open, choices, act, settle, check and close; the rest are
// refused as defects so a protocol surprise fails loudly.
func (h *host) handle(req Request) (*Reply, error) {
	switch req.Op {
	case "describe":
		return newReply(req.ID, nil).okResult(map[string]any{
			"tests": []any{
				map[string]any{
					"id":          testID,
					"description": "soho roster: spawn and release --close keep one row per live worker",
					"maxSteps":    maxSteps,
					"bug":         bugName,
					"hosts":       []string{nodeName},
				},
				map[string]any{
					"id":          wakeTestID,
					"description": "soho wait --wake: arm, re-arm (replaced, carried), --add, already-complete and the wake child's end",
					"maxSteps":    wakeMaxSteps,
					"bug":         wakeBugName,
					"hosts":       []string{nodeName},
				},
				map[string]any{
					"id":          settleTestID,
					"description": "soho dispatch, wait, accept and release over a worker's task: settle, stale settlement, the accepted record and the SOH-434 force warning",
					"maxSteps":    settleMaxSteps,
					"bug":         settleBugName,
					"hosts":       []string{nodeName},
				},
				map[string]any{
					"id":          systemTestID,
					"description": "two orchestrators on one project: interleaved spawn, release, wake and settle over two session state dirs and one fake core — UniqueLiveRoster, OwnedCloseOnly and the SOH-814 fired carry",
					"maxSteps":    systemMaxSteps,
					"bug":         systemBugName,
					"hosts":       []string{nodeName},
				},
				map[string]any{
					"id":          reopenTestID,
					"description": "soho reopen over the real binary: NoReopenGap held as the declared known bug SOH-857 while a failed replacement leaves the name rostered by neither row",
					"maxSteps":    reopenMaxSteps,
					"hosts":       []string{nodeName},
				},
				map[string]any{
					"id":          comebackTestID,
					"description": "a worker released without --close: dispatch and reopen bring it back, it never acts on itself, and a closed one stays closed",
					"maxSteps":    comebackMaxSteps,
					"bug":         comebackBugName,
					"hosts":       []string{nodeName},
				},
				map[string]any{
					"id":          copiesTestID,
					"description": "mutation copies: register, copies release, release and gc, alone and two at once, lose no line and take no copy of a live owner",
					"maxSteps":    copiesMaxSteps,
					"bug":         copiesBugName,
					"hosts":       []string{nodeName},
				},
				map[string]any{
					"id":          verifyTestID,
					"description": "Hard verify: lines: a killed wait, a changed report, two waits at once and accept never pass a line that failed nor reuse an old result",
					"maxSteps":    verifyMaxSteps,
					"bug":         verifyBugName,
					"hosts":       []string{nodeName},
				},
			},
		}), nil
	case "open":
		if h.trial != nil {
			return newReply(req.ID, nil).failDefect("open while a trial is open"), nil
		}
		bug, _ := req.strOrNull("bug")
		kind, _ := req.str("test")
		if kind == "" {
			kind = testID
		}
		if kind != testID && kind != wakeTestID && kind != settleTestID && kind != systemTestID && kind != reopenTestID && kind != comebackTestID && kind != copiesTestID && kind != verifyTestID {
			return newReply(req.ID, nil).failDefect("open names a test this host does not serve: " + kind), nil
		}
		if kind == reopenTestID && bug != "" {
			return newReply(req.ID, nil).failDefect("the reopen test plants no bug (NoReopenGap is the declared known bug " + reopenKnownIssue + "), not " + bug), nil
		}
		if kind == wakeTestID && bug != "" && bug != wakeBugName {
			return newReply(req.ID, nil).failDefect("the wake test plants " + wakeBugName + ", not " + bug), nil
		}
		if kind == settleTestID && bug != "" && bug != settleBugName {
			return newReply(req.ID, nil).failDefect("the settle test plants " + settleBugName + ", not " + bug), nil
		}
		if kind == systemTestID && bug != "" && bug != systemBugName {
			return newReply(req.ID, nil).failDefect("the system test plants " + systemBugName + ", not " + bug), nil
		}
		if kind == comebackTestID && bug != "" && bug != comebackBugName {
			return newReply(req.ID, nil).failDefect("the comeback test plants " + comebackBugName + ", not " + bug), nil
		}
		if kind == copiesTestID && bug != "" && bug != copiesBugName {
			return newReply(req.ID, nil).failDefect("the copies test plants " + copiesBugName + ", not " + bug), nil
		}
		if kind == verifyTestID && bug != "" && bug != verifyBugName {
			return newReply(req.ID, nil).failDefect("the verify test plants " + verifyBugName + ", not " + bug), nil
		}
		h.trialN++
		// An exclusive random-suffix directory (os.MkdirTemp) keeps every
		// trial's state fresh: a directory a former process left behind is
		// never reused, so no trial ever reads another trial's roster.
		dir, err := os.MkdirTemp(h.tmp, "state-")
		if err != nil {
			return newReply(req.ID, nil).failDefect(err.Error()), nil
		}
		h.trial = &trial{
			n:         h.trialN,
			dir:       dir,
			stateDir:  filepath.Join(dir, "state"),
			coreDir:   filepath.Join(dir, "fakecore"),
			homeDir:   filepath.Join(dir, "home"),
			tmpHome:   filepath.Join(dir, "tmp"),
			projDir:   filepath.Join(dir, "proj"),
			kind:      kind,
			bug:       bug,
			live:      []string{},
			released:  []string{},
			preAction: []string{},
			lastLook:  []string{},
		}
		if kind == systemTestID {
			// The second orchestrator resolves its own session state dir: one
			// project, two session states, one fake core.
			h.trial.stateDirB = filepath.Join(dir, "state-b")
		}
		for _, d := range []string{h.trial.stateDir, h.trial.coreDir, h.trial.homeDir, h.trial.tmpHome, h.trial.projDir} {
			if err := os.MkdirAll(d, 0o700); err != nil {
				return newReply(req.ID, nil).failDefect(err.Error()), nil
			}
		}
		if kind == systemTestID {
			if err := os.MkdirAll(h.trial.stateDirB, 0o700); err != nil {
				return newReply(req.ID, nil).failDefect(err.Error()), nil
			}
		}
		if kind == wakeTestID {
			h.trial.wake = newWakeModel()
		}
		if kind == systemTestID {
			h.trial.wake = newWakeModel()
			h.trial.system = newSystemModel(h.trial.wake, h.trial.stateDir, h.trial.stateDirB)
		}
		if kind == settleTestID {
			h.trial.settle = newSettleModel()
			if err := os.MkdirAll(filepath.Join(h.trial.dir, "briefs"), 0o700); err != nil {
				return newReply(req.ID, nil).failDefect(err.Error()), nil
			}
		}
		if kind == reopenTestID {
			h.trial.reopen = newReopenModel()
		}
		if kind == comebackTestID {
			if err := h.trial.openComeback(); err != nil {
				return newReply(req.ID, nil).failDefect(err.Error()), nil
			}
		}
		if kind == copiesTestID {
			if err := h.trial.openCopies(); err != nil {
				return newReply(req.ID, nil).failDefect(err.Error()), nil
			}
		}
		if kind == verifyTestID {
			if err := h.trial.openVerify(); err != nil {
				return newReply(req.ID, nil).failDefect(err.Error()), nil
			}
		}
		return newReply(req.ID, []string{nodeName}).okResult(nil), nil
	case "choices":
		if h.trial == nil {
			return newReply(req.ID, nil).failDefect("choices before open"), nil
		}
		choices := []any{}
		switch h.trial.kind {
		case wakeTestID:
			choices = h.trial.wakeChoices()
			h.trial.logTrialEvent("choices", map[string]any{"choices": choices, "wakes": h.trial.wake.wakes})
		case settleTestID:
			choices = h.trial.settleChoices()
			h.trial.logTrialEvent("choices", map[string]any{"choices": choices, "tasks": h.trial.settle.tasks})
		case systemTestID:
			choices = h.trial.systemChoices()
			h.trial.logTrialEvent("choices", map[string]any{"choices": choices, "wakes": h.trial.wake.wakes, "live": h.trial.system.liveNames()})
		case reopenTestID:
			choices = h.trial.reopen.choices(h.trial.live)
			h.trial.logTrialEvent("choices", map[string]any{"choices": choices, "live": h.trial.live})
		case comebackTestID:
			choices = h.trial.comeback.choices()
		case copiesTestID:
			choices = h.trial.copies.choices()
		case verifyTestID:
			choices = h.trial.verify.choices()
		default:
			for _, n := range names {
				choices = append(choices, map[string]any{"weight": 3, "action": map[string]any{"op": "spawn", "name": n}})
				choices = append(choices, map[string]any{"weight": 2, "action": map[string]any{"op": "release", "name": n}})
			}
		}
		return newReply(req.ID, []string{nodeName}).okResult(map[string]any{"choices": choices}), nil
	case "act":
		return h.act(req)
	case "settle":
		return h.settle(req)
	case "check":
		return h.check(req)
	case "close":
		leftovers := h.closeTrial()
		var result any
		if len(leftovers) > 0 {
			result = map[string]any{"leftovers": leftovers}
		}
		return newReply(req.ID, []string{nodeName}).okResult(result), nil
	case "turn", "reply":
		// tear runs every step's work to quiet with a turn, then asks for the
		// replies of the step's sends: this host has no messages and no
		// pending replies, so both are quiet at once.
		if h.trial == nil {
			return newReply(req.ID, nil).failDefect(req.Op + " before open"), nil
		}
		return newReply(req.ID, []string{nodeName}).okResult(nil), nil
	case "evict":
		return newReply(req.ID, nil).failDefect("op " + req.Op + " is not expected of this single-node host"), nil
	default:
		return newReply(req.ID, nil).failDefect("op " + req.Op + " is not handled"), nil
	}
}

// act performs one action against the real soho and records what it did. The
// stale-roster bug needs the roster as it stood before the action, so the
// observe is taken first, then the command runs.
func (h *host) act(req Request) (*Reply, error) {
	t := h.trial
	if t == nil {
		return newReply(req.ID, nil).failDefect("act before open"), nil
	}
	if t.kind == wakeTestID {
		var action wakeAction
		if err := json.Unmarshal(req.Raw["action"], &action); err != nil {
			return newReply(req.ID, nil).failDefect("act carries no readable action: " + err.Error()), nil
		}
		if (action.Op == "spawn" || action.Op == "release") && !slices.Contains(names, action.Name) {
			return newReply(req.ID, nil).failDefect("action names a worker outside the pool: " + action.Name), nil
		}
		return t.wakeAct(req.ID, action)
	}
	if t.kind == settleTestID {
		var action settleAction
		if err := json.Unmarshal(req.Raw["action"], &action); err != nil {
			return newReply(req.ID, nil).failDefect("act carries no readable action: " + err.Error()), nil
		}
		if !slices.Contains(settleNames, action.Name) {
			return newReply(req.ID, nil).failDefect("action names a worker outside the pool: " + action.Name), nil
		}
		return t.settleAct(req.ID, action)
	}
	if t.kind == systemTestID {
		var action systemAction
		if err := json.Unmarshal(req.Raw["action"], &action); err != nil {
			return newReply(req.ID, nil).failDefect("act carries no readable action: " + err.Error()), nil
		}
		return t.systemAct(req.ID, action)
	}
	if t.kind == reopenTestID {
		var action reopenAction
		if err := json.Unmarshal(req.Raw["action"], &action); err != nil {
			return newReply(req.ID, nil).failDefect("act carries no readable action: " + err.Error()), nil
		}
		if !slices.Contains(reopenNames, action.Name) {
			return newReply(req.ID, nil).failDefect("action names a worker outside the pool: " + action.Name), nil
		}
		return t.reopenAct(req.ID, action)
	}
	if t.kind == comebackTestID {
		var action comebackAction
		if err := json.Unmarshal(req.Raw["action"], &action); err != nil {
			return newReply(req.ID, nil).failDefect("act carries no readable action: " + err.Error()), nil
		}
		return t.comebackAct(req.ID, action)
	}
	if t.kind == copiesTestID {
		var action copiesAction
		if err := json.Unmarshal(req.Raw["action"], &action); err != nil {
			return newReply(req.ID, nil).failDefect("act carries no readable action: " + err.Error()), nil
		}
		return t.copiesAct(req.ID, action)
	}
	if t.kind == verifyTestID {
		var action verifyAction
		if err := json.Unmarshal(req.Raw["action"], &action); err != nil {
			return newReply(req.ID, nil).failDefect("act carries no readable action: " + err.Error()), nil
		}
		return t.verifyAct(req.ID, action)
	}
	var action struct {
		Op   string `json:"op"`
		Name string `json:"name"`
	}
	if err := json.Unmarshal(req.Raw["action"], &action); err != nil {
		return newReply(req.ID, nil).failDefect("act carries no readable action: " + err.Error()), nil
	}
	if !slices.Contains(names, action.Name) {
		return newReply(req.ID, nil).failDefect("action names a worker outside the pool: " + action.Name), nil
	}
	switch action.Op {
	case "spawn":
		return t.actSpawn(req.ID, action.Name)
	case "release":
		return t.actRelease(req.ID, action.Name)
	default:
		return newReply(req.ID, nil).failDefect("unknown action op: " + action.Op), nil
	}
}

// actSpawn spawns one worker of the pool and records the roster.
func (t *trial) actSpawn(id int, name string) (*Reply, error) {
	look, err := t.observe()
	if err != nil {
		return newReply(id, nil).failDefect(err.Error()), nil
	}
	t.preAction = look
	out, code, err := t.soho([]string{"spawn", "implementer", "--kind", "pi", "--name", name})
	if err != nil {
		return newReply(id, nil).failDefect(err.Error()), nil
	}
	// A spawn the model expects to succeed that failed is a plain
	// assertion, never an OK reply (review F1): the roster invariants do
	// not require a name whose spawn failed, so accepting the code would
	// pass the trial vacuously. The lane-full refusal (exit 10 with the
	// busy status line) is the product's own expected answer.
	if assertName := actSpawnVerdict(code, out); assertName != "" {
		return newReply(id, []string{nodeName}).failAssert(assertName, actFailureMessage("spawn", name, code, out), 0, code), nil
	}
	// Only a successful spawn rosters the name: the product's expected
	// refusals (the lane-full answer) leave it rostered by nothing, which
	// the roster invariants check.
	if code == 0 && !slices.Contains(t.live, name) {
		t.live = append(t.live, name)
	}
	return newReply(id, []string{nodeName}).okResult(actResult(code, out)), nil
}

// actRelease closes one worker and records the release.
func (t *trial) actRelease(id int, name string) (*Reply, error) {
	look, err := t.observe()
	if err != nil {
		return newReply(id, nil).failDefect(err.Error()), nil
	}
	t.preAction = look
	out, code, err := t.soho([]string{"release", name, "--close"})
	if err != nil {
		return newReply(id, nil).failDefect(err.Error()), nil
	}
	// A release the model expects to succeed that failed is a plain
	// assertion (SOH-858): the closing form always runs here, so the
	// product's own working refusal (exit 3, internal/cli/release.go:359-364)
	// is the one expected nonzero for a name it may roster — the name stays
	// live, the task as it was. Every other nonzero — refused or unavailable
	// (exit 25 and its kind) — is unexpected and fails the trial, never
	// passes it vacuously. The one input the product answers differently is
	// a name this trial never spawned while no session state directory
	// exists: the release refuses before the lifecycle lock (exit 3,
	// internal/cli/release.go:297-303, SOH-854), so exactly 3 is the
	// expected answer there and no other code is.
	missingState := !t.spawnedEver(name) && !sessionStateExists(t.stateDir)
	assertName := actReleaseVerdict(true, code)
	if missingState {
		assertName = ""
		if code != releaseStateMissingExit {
			assertName = "act-release-failed"
		}
	}
	if assertName != "" {
		return newReply(id, []string{nodeName}).failAssert(assertName, actFailureMessage("release", name, code, out), 0, code), nil
	}
	if code == 0 {
		t.released = append(t.released, name)
		t.live = slices.DeleteFunc(t.live, func(n string) bool { return n == name })
		// The release dropped the agent's report pointer: a later spawn of
		// the same name starts without a report, never with a stale one. The
		// monotonic "wrote a report" record stays: a wake child that already
		// ended on the complete report stays ended.
		if t.wake != nil {
			delete(t.wake.pointered, name)
		}
	}
	return newReply(id, []string{nodeName}).okResult(actResult(code, out)), nil
}

// spawnedEver reports whether this trial ever rostered the name: live now,
// or released earlier (a release leaves it out of live but the session state
// it spawned into stands).
func (t *trial) spawnedEver(name string) bool {
	return slices.Contains(t.live, name) || slices.Contains(t.released, name)
}

// sessionStateExists reports whether a session state directory stands under
// the trial's state root. The product opens the worker lifecycle lock inside
// <state root>/<session> (internal/core/worker_lifecycle.go:131), so a
// release dies before its roster check while no session directory exists —
// and the product never creates one for an unknown name. One trial serves
// one session for its root (the system trial's second caller has its own),
// so any session directory is this caller's.
func sessionStateExists(stateDir string) bool {
	entries, err := os.ReadDir(stateDir)
	if err != nil {
		return false
	}
	for _, entry := range entries {
		if entry.IsDir() {
			return true
		}
	}
	return false
}

// actResult keeps the command's outcome small enough to stay far under the
// line cap: the exit code plus the first 4 KiB of each stream.
func actResult(code int, out string) map[string]any {
	return map[string]any{"exit": code, "stdout": first4KiB(out)}
}

// first4KiB caps one stream at the reply's size budget.
func first4KiB(s string) string {
	if len(s) > 4096 {
		return s[:4096] + "…"
	}
	return s
}

// settle is tear's observe: the roster snapshot at rest. Under the planted
// bug it reports the roster as it stood before the step's action instead.
// The wake trial observes the roster and the wake records together.
func (h *host) settle(req Request) (*Reply, error) {
	t := h.trial
	if t == nil {
		return newReply(req.ID, nil).failDefect("settle before open"), nil
	}
	if t.kind == wakeTestID {
		look, err := t.wakeObserve()
		if err != nil {
			return newReply(req.ID, nil).failDefect(err.Error()), nil
		}
		t.wakeLook = look
		return newReply(req.ID, []string{nodeName}).okResult(look), nil
	}
	if t.kind == settleTestID {
		look, err := t.settleObserve()
		if err != nil {
			return newReply(req.ID, nil).failDefect(err.Error()), nil
		}
		t.settleLook = look
		return newReply(req.ID, []string{nodeName}).okResult(look), nil
	}
	if t.kind == systemTestID {
		look, err := t.systemObserve()
		if err != nil {
			return newReply(req.ID, nil).failDefect(err.Error()), nil
		}
		t.systemLook = look
		return newReply(req.ID, []string{nodeName}).okResult(look), nil
	}
	if t.kind == reopenTestID {
		look, err := t.reopenObserve()
		if err != nil {
			return newReply(req.ID, nil).failDefect(err.Error()), nil
		}
		t.reopenLook = stringList(look["names"])
		return newReply(req.ID, []string{nodeName}).okResult(look), nil
	}
	if t.kind == comebackTestID {
		look, err := t.comebackObserve()
		if err != nil {
			return newReply(req.ID, nil).failDefect(err.Error()), nil
		}
		t.comebackLook = look
		return newReply(req.ID, []string{nodeName}).okResult(map[string]any{"rows": look}), nil
	}
	if t.kind == copiesTestID {
		look, err := t.copiesObserve()
		if err != nil {
			return newReply(req.ID, nil).failDefect(err.Error()), nil
		}
		t.copiesLook = look
		return newReply(req.ID, []string{nodeName}).okResult(look), nil
	}
	if t.kind == verifyTestID {
		look, err := t.verifyObserve()
		if err != nil {
			return newReply(req.ID, nil).failDefect(err.Error()), nil
		}
		t.verifyLook = look
		return newReply(req.ID, []string{nodeName}).okResult(look), nil
	}
	look, err := t.observe()
	if err != nil {
		return newReply(req.ID, nil).failDefect(err.Error()), nil
	}
	if t.bug == bugName {
		look = t.preAction
	}
	t.lastLook = look
	return newReply(req.ID, []string{nodeName}).okResult(map[string]any{
		"names": look,
		"count": len(look),
	}), nil
}

// check runs the trial's invariants against the snapshot the observe reported
// (lastLook / wakeLook, bug included). The roster obligations go both
// directions — every live name is present, every released or never-spawned
// name is absent, and no name appears twice; the wake obligations live in
// checkWake.
func (h *host) check(req Request) (*Reply, error) {
	t := h.trial
	if t == nil {
		return newReply(req.ID, nil).failDefect("check before open"), nil
	}
	if t.kind == wakeTestID {
		if t.wakeLook == nil {
			return newReply(req.ID, nil).failDefect("check before settle"), nil
		}
		name, message, expected, observed := checkWake(wakeFacts{
			Snap:      t.wakeLook,
			Wakes:     t.wake.wakes,
			Events:    t.wake.events,
			Settles:   t.wake.settles,
			Reported:  t.wake.reported,
			Pointered: t.wake.pointered,
			Live:      t.live,
			Core:      readCoreRecords(t.coreDir),
			CoreDir:   t.coreDir,
		})
		if name != "" {
			return newReply(req.ID, []string{nodeName}).failAssert(name, message, expected, observed), nil
		}
		return newReply(req.ID, []string{nodeName}).okResult(nil), nil
	}
	if t.kind == settleTestID {
		if t.settleLook == nil {
			return newReply(req.ID, nil).failDefect("check before settle"), nil
		}
		sess, err := t.sessDir()
		if err != nil {
			return newReply(req.ID, nil).failDefect(err.Error()), nil
		}
		name, message, expected, observed := checkSettle(settleFacts{
			Snap:    t.settleLook,
			Tasks:   t.settle.tasks,
			Events:  t.settle.events,
			Live:    t.live,
			SessDir: sess,
		})
		if name != "" {
			return newReply(req.ID, []string{nodeName}).failAssert(name, message, expected, observed), nil
		}
		return newReply(req.ID, []string{nodeName}).okResult(nil), nil
	}
	if t.kind == systemTestID {
		if t.systemLook == nil {
			return newReply(req.ID, nil).failDefect("check before settle"), nil
		}
		name, message, expected, observed := checkSystem(systemFacts{
			Snap:       t.systemLook,
			LiveA:      t.system.callers[0].live,
			LiveB:      t.system.callers[1].live,
			Wakes:      t.wake.wakes,
			Events:     t.wake.events,
			Settles:    t.wake.settles,
			Reported:   t.wake.reported,
			Pointered:  t.wake.pointered,
			Core:       readCoreRecords(t.coreDir),
			CoreDir:    t.coreDir,
			Guards:     t.system.guards,
			Fired:      t.system.fired,
			PointerOf:  t.system.pointeredOf,
			ReportedOf: t.system.reportedOf,
		})
		if name != "" {
			return newReply(req.ID, []string{nodeName}).failAssert(name, message, expected, observed), nil
		}
		return newReply(req.ID, []string{nodeName}).okResult(nil), nil
	}
	if t.kind == reopenTestID {
		name, message, expected, observedAny, known, issue := checkReopen(reopenFacts{
			Events: t.reopen.events,
		})
		if name != "" {
			if known {
				return newReply(req.ID, []string{nodeName}).failKnownBug(name, message, issue, expected, observedAny), nil
			}
			return newReply(req.ID, []string{nodeName}).failAssert(name, message, expected, observedAny), nil
		}
		return newReply(req.ID, []string{nodeName}).okResult(nil), nil
	}
	if t.kind == comebackTestID {
		if t.comebackLook == nil {
			return newReply(req.ID, nil).failDefect("check before settle"), nil
		}
		if name, message, expected, observed := checkComeback(t.comebackLook, t.comeback.events); name != "" {
			return newReply(req.ID, []string{nodeName}).failAssert(name, message, expected, observed), nil
		}
		return newReply(req.ID, []string{nodeName}).okResult(nil), nil
	}
	if t.kind == copiesTestID {
		if t.copiesLook == nil {
			return newReply(req.ID, nil).failDefect("check before settle"), nil
		}
		if name, message, expected, observed := checkCopies(t.copiesLook, t.copies.events); name != "" {
			return newReply(req.ID, []string{nodeName}).failAssert(name, message, expected, observed), nil
		}
		return newReply(req.ID, []string{nodeName}).okResult(nil), nil
	}
	if t.kind == verifyTestID {
		if t.verifyLook == nil {
			return newReply(req.ID, nil).failDefect("check before settle"), nil
		}
		if name, message, expected, observed := checkVerify(t.verifyLook, t.verify.events); name != "" {
			return newReply(req.ID, []string{nodeName}).failAssert(name, message, expected, observed), nil
		}
		return newReply(req.ID, []string{nodeName}).okResult(nil), nil
	}
	observed := t.lastLook
	want := slices.Clone(t.live)
	sort.Strings(want)
	got := slices.Clone(observed)
	sort.Strings(got)
	if name, message, expected, observedAny := rosterFailure(want, got); name != "" {
		return newReply(req.ID, []string{nodeName}).failAssert(name, message, expected, observedAny), nil
	}
	return newReply(req.ID, []string{nodeName}).okResult(nil), nil
}

func sortedKeys(m map[string]int) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// closeTrial stops every process this trial started that it still holds
// unreaped — by identity, the held exec.Cmd — and ends every wake child the
// fake core still reports live and every finished record's exiting
// supervisor (both by the identity their supervisor leaves under its lock —
// the lock plus the start identity the holder wrote there, SOH-874), then
// forgets the trial: the next open builds a fresh one. A process already
// reaped is never signalled: its PID may belong to another process by now.
// On the fallback path (no fake hc, or its kill failing) close signals only
// proven identities and then waits, bounded, for the signalled processes to
// leave: a pid no proof stands behind is never signalled — it may belong to
// another process now — and the leftover is reported in close's result (and
// on stderr), never silently ignored. A proof that fails while a handoff is
// in flight — the sidecar already names the new supervisor while the
// previous one still holds the lock and its identity, a re-arm's shape
// (SOH-882) — waits, bounded (closeHandoffWait), for the handoff to finish
// and re-reads the identity before concluding there is no proven holder;
// unproven at the bound, the newest named supervisor stays the reported
// leftover. On Unix the proof is the supervisor's identity under its lock
// and one signal ends its whole process group; Windows keeps its baseline
// bare-pid fallback until SOH-848.
func (h *host) closeTrial() []leftover {
	t := h.trial
	if t == nil {
		return nil
	}
	var leftovers []leftover
	for _, p := range t.procs {
		p.stop()
	}
	if t.kind == copiesTestID {
		_ = os.Remove(orchestratorRecord(t.coreDir))
	}
	if t.verify != nil {
		// Before the terminals that hold them, so each sees its program end.
		t.endVerifyRuns()
	}
	recs := readCoreRecords(t.coreDir)
	coreRecordsReadHook()
	for _, rec := range recs {
		// The fake core's own kill ends a live child and answers only once
		// the supervisor's process has exited, whatever the record's state
		// (a finished record's supervisor may still be exiting), so close
		// returns with nothing of the trial alive. The direct signals below
		// remain the fallback when that kill is unavailable or fails.
		if h.fakeKill(t, rec.Name) {
			continue
		}
		// The record's pid is the wake child once its supervisor has named
		// it; the supervisor's own pid rides in its sidecar.
		pid := rec.Pid
		supPid := 0
		if data, err := os.ReadFile(filepath.Join(t.coreDir, "terminals", rec.Name+".sup")); err == nil {
			if sup, err := strconv.Atoi(strings.TrimSpace(string(data))); err == nil {
				supPid = sup
			}
		}
		if rec.State != "live" {
			// A finished record's child is gone, but its supervisor may still
			// be exiting (SOH-853): signal it only by verified identity — the
			// identity its supervisor left under the lock it holds (SOH-874
			// binds that identity to the lock holder) — and wait, bounded, for
			// it to leave. A supervisor no proof stands behind is never
			// signalled either: its sidecar pid may belong to another process
			// now — and while it runs it is reported as the record's leftover
			// instead of being silently skipped (SOH-874 review follow-up). A
			// handoff that rewrote the record while the wait ran ends the
			// proven holder's whole group — the new generation's child with it
			// (SOH-882). Windows keeps its baseline (the signal function fails
			// closed there until SOH-848).
			leftovers = append(leftovers, signalFinishedSupervisor(t.coreDir, rec.Name, supPid)...)
			continue
		}
		// A trial whose last action armed a wake can close while the child's
		// exec is still in flight (the record still holds no pid): wait,
		// bounded, for the supervisor to name the child, so the close can
		// name the leftover when no proof stands behind it.
		if pid <= 0 && supPid > 0 {
			deadline := time.Now().Add(3 * time.Second)
			for pid <= 0 && time.Now().Before(deadline) {
				time.Sleep(50 * time.Millisecond)
				if r, ok := coreRecordOf(t.coreDir, rec.Name); ok {
					pid = r.Pid
				}
			}
		}
		// The fallback signal is bound to the target's identity (SOH-864,
		// bound to the lock holder in SOH-874): the platform decides how — on
		// Unix the supervisor's identity under its lock proves the supervisor
		// and one signal ends its whole process group, the child included;
		// without the proof nothing is signalled and the leftover is reported,
		// never silently ignored.
		leftovers = append(leftovers, signalLiveRecord(t.coreDir, rec.Name, pid, supPid)...)
	}
	if t.verify != nil {
		// Again, for a program that a terminal started in the meantime.
		leftovers = append(leftovers, t.endVerifyRuns()...)
	}
	h.trial = nil
	switch {
	case t.comeback != nil:
		h.closeFolder(t, t.comeback.reach)
	case t.copies != nil:
		h.closeFolder(t, t.copies.reach)
	case t.verify != nil:
		h.closeFolder(t, t.verify.reach)
	}
	if len(leftovers) > 0 {
		parts := make([]string, 0, len(leftovers))
		for _, l := range leftovers {
			parts = append(parts, l.Name+" "+l.Role+" "+strconv.Itoa(l.Pid))
		}
		fmt.Fprintf(os.Stderr, "tear-host: close left %d process(es) of the trial running: %s\n", len(leftovers), strings.Join(parts, ", "))
	}
	return leftovers
}

// leftover is one process of a record that close's fallback left running:
// the record's terminal name, whether the process is the record's child or
// its supervisor, and the pid still in the process table. Close reports
// these in its result (and on stderr) instead of signalling a pid it cannot
// prove: an unproven pid may belong to another process by now.
type leftover struct {
	Name string `json:"name"`
	Role string `json:"role"`
	Pid  int    `json:"pid"`
}

// signalRecordedPid signals one pid of the trial through the kill seam; a
// pid the platform cannot resolve is not signalled.
func signalRecordedPid(pid int) {
	if pid <= 0 {
		return
	}
	if proc, err := os.FindProcess(pid); err == nil {
		_ = killProcess(proc)
	}
}

// waitPidsGone blocks, bounded, until every pid named has left the process
// table or the budget passes: a signalled process dies at once and lingers
// only as an unreaped zombie, which runs no program. The bound keeps close
// bounded on a host that will not reap; it never skips the wait itself.
func waitPidsGone(pids []int, budget time.Duration) {
	deadline := time.Now().Add(budget)
	for {
		live := false
		for _, pid := range pids {
			if pid > 0 && pidRuns(pid) {
				live = true
				break
			}
		}
		if !live || !time.Now().Before(deadline) {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// fakeKill runs the fake hc's `kill <name> --json` against the trial's core,
// bounded; true when it answered 0 (the supervisor gone). Without a built fake
// hc it reports false.
func (h *host) fakeKill(t *trial, name string) bool {
	if h.hcBin == "" || t.coreDir == "" {
		return false
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, h.hcBin, "kill", name, "--json")
	env := []string{}
	for _, kv := range os.Environ() {
		key, _, _ := strings.Cut(kv, "=")
		if testenv.IsSessionVar(key) || isFakehcVar(key) {
			continue
		}
		env = append(env, kv)
	}
	cmd.Env = append(env, "FAKECORE_DIR="+t.coreDir)
	return cmd.Run() == nil
}

// observe reads the roster rows of this trial's soho state: the names column
// of agents.tsv under the single session directory soho created. A state
// directory with no session yet holds an empty roster.
func (t *trial) observe() ([]string, error) {
	return rosterIn(t.stateDir)
}

// rosterIn reads one state root's roster: the names column of agents.tsv
// under the single session directory soho created. A state directory with no
// session yet holds an empty roster.
func rosterIn(stateDir string) ([]string, error) {
	entries, err := os.ReadDir(stateDir)
	if err != nil {
		if os.IsNotExist(err) {
			return []string{}, nil
		}
		return nil, err
	}
	var session string
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		candidate := filepath.Join(stateDir, e.Name(), "agents.tsv")
		if _, err := os.Stat(candidate); err == nil {
			if session != "" {
				return nil, fmt.Errorf("state dir holds two session dirs (%s and %s)", session, e.Name())
			}
			session = e.Name()
		}
	}
	if session == "" {
		return []string{}, nil
	}
	data, err := os.ReadFile(filepath.Join(stateDir, session, "agents.tsv"))
	if err != nil {
		return nil, err
	}
	roster := []string{}
	for _, line := range strings.Split(string(data), "\n") {
		line = strings.TrimRight(line, "\r")
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		fields := strings.Split(line, "\t")
		if fields[0] != "" {
			roster = append(roster, fields[0])
		}
	}
	return roster, nil
}

// soho runs the real binary with the trial's hermetic environment and a
// bounded context, holds it by identity until reaped, and returns its output
// and exit code.
func (t *trial) soho(args []string) (string, int, error) {
	stdout, _, code, err := t.sohoStreams(args)
	return stdout, code, err
}

// sohoStreams is soho with both streams returned separately: the settle model
// counts the SOH-434 warning on a release's stderr, which soho folds away.
func (t *trial) sohoStreams(args []string, overrides ...string) (stdout, stderr string, code int, err error) {
	h := trialHostOf(t)
	ctx, cancel := context.WithTimeout(context.Background(), sohoTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, h.sohoBin, args...)
	cmd.Dir = t.projDir
	cmd.Env = t.envWith(overrides...)
	out := &strings.Builder{}
	errBuilder := &strings.Builder{}
	cmd.Stdout = out
	cmd.Stderr = errBuilder
	proc := &liveProc{cmd: cmd}
	t.procs = append(t.procs, proc)
	if err := cmd.Start(); err != nil {
		return "", "", -1, fmt.Errorf("start soho %v: %w", args, err)
	}
	waitErr := cmd.Wait()
	proc.done = true
	code = 0
	if cmd.ProcessState != nil {
		code = cmd.ProcessState.ExitCode()
	}
	if waitErr != nil {
		var exitErr *exec.ExitError
		if !errors.As(waitErr, &exitErr) {
			return out.String(), errBuilder.String(), code, fmt.Errorf("run soho %v: %w", args, waitErr)
		}
	}
	return out.String(), errBuilder.String(), code, nil
}

// sohoAs is soho with extra environment assignments for one run (the other
// caller's terminal identity, for an arm that is not this trial's own).
func (t *trial) sohoAs(args []string, overrides ...string) (string, int, error) {
	stdout, _, code, err := t.sohoStreams(args, overrides...)
	return stdout, code, err
}

// env is the soho child's environment: the host's own environment with every
// session-family variable scrubbed — testenv.IsSessionVar, the CleanEnv
// family list (SOHO_*, HC_*, HERDR_* and the agent families) — and every
// FAKEHC_*/FAKECORE_ keys the host inherited (review F2: the fake core's
// knobs are the trial's own — FAKEHC_LOG, FAKECORE_DIR and
// FAKEHC_REGISTER_SPAWNS are set below, FAKEHC_FAIL_REOPEN_SPAWN rides only
// the reopen invocation's override — so an inherited FAKEHC_FAIL_REOPEN_SPAWN
// or FAKEHC_REGISTER_SPAWNS can never leak into another test's trial), plus
// the user-path roots
// replaced, so no override the host inherited reaches the child: SOHO_BIN
// above all, the launcher override that would otherwise point the wake child
// at another binary instead of the one built from this tree, and every other
// SOHO_*/HERDR_*/HC_* setting a live session exports. What the child gets
// beyond that is exactly what the trial sets below: the fake binaries first
// on PATH, the state, home and temp directories under the trial, the hc
// transport, and no path back to the user's configuration or the
// repository's .soho/.
func (t *trial) env() []string {
	env := os.Environ()
	out := make([]string, 0, len(env)+12)
	for _, kv := range env {
		name, _, _ := strings.Cut(kv, "=")
		if testenv.IsSessionVar(name) || isFakehcVar(name) || strings.EqualFold(name, "TMPDIR") ||
			strings.EqualFold(name, "XDG_CONFIG_HOME") || strings.EqualFold(name, "XDG_CACHE_HOME") ||
			strings.EqualFold(name, "XDG_STATE_HOME") || strings.EqualFold(name, "XDG_DATA_HOME") ||
			strings.EqualFold(name, "LOCALAPPDATA") || strings.EqualFold(name, "USERPROFILE") ||
			strings.EqualFold(name, "APPDATA") {
			continue
		}
		out = append(out, kv)
	}
	set := func(kv string) { out = append(out, kv) }
	set("PATH=" + filepath.Join(trialHostOf(t).tmp, "bin") + string(os.PathListSeparator) + os.Getenv("PATH"))
	set("HOME=" + t.homeDir)
	set("XDG_CONFIG_HOME=" + filepath.Join(t.dir, "xdg", "config"))
	set("XDG_CACHE_HOME=" + filepath.Join(t.dir, "xdg", "cache"))
	set("XDG_STATE_HOME=" + filepath.Join(t.dir, "xdg", "state"))
	set("XDG_DATA_HOME=" + filepath.Join(t.dir, "xdg", "data"))
	// Windows home/cache roots must not inherit the real user's paths. Keep
	// the same AppData layout below the trial's home, which is already under
	// the trial directory.
	set("LOCALAPPDATA=" + filepath.Join(t.homeDir, "AppData", "Local"))
	set("USERPROFILE=" + t.homeDir)
	set("APPDATA=" + filepath.Join(t.homeDir, "AppData", "Roaming"))
	set("TMPDIR=" + t.tmpHome)
	set("SOHO_TRANSPORT=hc")
	set("SOHO_STATE_DIR=" + t.stateDir)
	set("HC_TERMINAL_ID=" + callerTerminal)
	set("FAKEHC_LOG=" + filepath.Join(t.dir, "fakehc.log"))
	set("FAKECORE_DIR=" + t.coreDir)
	// The wait loop polls fast enough that a settled agent ends its wake
	// child within the report action's bounded wait, and slow enough that a
	// trial's polls stay bounded.
	set("SOHO_WAIT_POLL_MS=500")
	if t.kind == systemTestID || t.kind == reopenTestID {
		// The reopen trial is where the replacement is matched by name and a
		// new terminal: the spawn shape registers its name in the core (the
		// system trial's knob), counted per registration.
		set("FAKEHC_REGISTER_SPAWNS=1")
	}
	return out
}

// actSpawnVerdict is the spawn act's plain-assertion contract (review F1,
// sites F1.4 and F1.6): a spawn the model expects to succeed that exits
// nonzero is a named assertion failure, never an OK reply — a failed spawn
// leaves no roster row, and the roster invariants do not require a name whose
// spawn failed, so accepting the code would pass the trial vacuously. The
// one nonzero the product legitimately returns is the lane-full refusal:
// a spawn into a full build lane dies with exit 10 and a
// {"status":"busy","lane":…,"name":…} line (internal/spawn/spawn.go
// busyLane: the JSON line then platform.Die("", 10); the decision comes from
// internal/core/lanes.go). The trials reach it for real — the lane capacity
// is the panes preset's (default 4 → three builder slots, internal/core/
// lanes.go PresetLaneCapacity) and a four-name pool fills it — so it stays an
// expected reply: the name is rostered by nothing and the invariants hold.
// The resource pressure refusal (exit 25, DJA-392) has no such status line
// and on a test host means an unhealthy environment: failing is right there.
func actSpawnVerdict(code int, out string) string {
	if code == 0 {
		return ""
	}
	if code == laneFullRefusalExit && strings.Contains(out, `"status":"busy"`) {
		return ""
	}
	return "act-spawn-failed"
}

// actReleaseVerdict is the release act's contract (review F1, sites F1.5
// and F1.7; the reopen trial's release routes here too, its workers being
// freshly spawned so the session state always stands): a release the model
// expects to succeed that exits nonzero is a named assertion failure, with
// the one exception the product owns — a `release --close` of a still
// working worker with no report on disk is refused with exit 3
// (internal/cli/release.go:358-364), an expected reply the invariants check
// (the name stays live, the task as it was). A plain release never hits
// that refusal (the product refuses only the closing form), so a nonzero
// plain release is always unexpected.
func actReleaseVerdict(closeForm bool, code int) string {
	if code == 0 {
		return ""
	}
	if closeForm && code == releaseWorkingRefusalExit {
		return ""
	}
	return "act-release-failed"
}

// isFakehcVar reports whether name is one of the fake core's knobs —
// FAKEHC_* (FAKEHC_LOG, FAKEHC_REGISTER_SPAWNS, FAKEHC_FAIL_REOPEN_SPAWN,
// FAKEHC_EXIT_DELAY_MS) or FAKECORE_DIR: the trial sets each of its own
// (main.go env, the reopen invocation's override), so an inherited key is
// never passed to the child (review F2).
func isFakehcVar(name string) bool {
	return (len(name) >= 7 && strings.EqualFold(name[:7], "FAKEHC_")) ||
		(len(name) >= 9 && strings.EqualFold(name[:9], "FAKECORE_"))
}

// envWith is env with one or more assignments replacing what the trial
// environment already holds (the other caller's terminal identity, never a
// duplicate key beside the trial's own).
func (t *trial) envWith(overrides ...string) []string {
	base := t.env()
	for _, kv := range overrides {
		name, _, _ := strings.Cut(kv, "=")
		base = slices.DeleteFunc(base, func(existing string) bool {
			en, _, _ := strings.Cut(existing, "=")
			return en == name
		})
		base = append(base, kv)
	}
	return base
}

// logTrialEvent appends one line to the trial's actions.jsonl — the trial's
// own evidence of what tear chose (act) and what the choices offered, each
// with the model state they were made from. Trial state only, under the trial
// directory: the wire (replies, snapshot, check) is untouched, so a replay's
// exchanges stay identical.
func (t *trial) logTrialEvent(event string, v any) {
	data, err := json.Marshal(map[string]any{"event": event, "v": v})
	if err != nil {
		return
	}
	f, err := os.OpenFile(filepath.Join(t.dir, "actions.jsonl"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return
	}
	defer f.Close()
	_, _ = f.Write(append(data, '\n'))
}

// trialHostOf recovers the host from a trial: main starts the single host
// instance this process serves.
var theHost *host

func trialHostOf(t *trial) *host { return theHost }
