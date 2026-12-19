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
// TMPDIR under the trial directory. Nothing touches .soho/ or the user's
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
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
)

const (
	// testID is the model test's identity in tear's report and tokens.
	testID = "roster"
	// nodeName is the single node this host serves.
	nodeName = "soho"
	// bugName is the planted bug's name: tear passes it in open under
	// --plant-bug (or --bug-name), and the observe then reports the roster
	// as it stood before the step's action.
	bugName = "stale-roster"
	// maxSteps bounds one trial.
	maxSteps = 12
	// sohoTimeout bounds one soho invocation; spawn's readiness proof alone
	// waits up to 30 s, release's Pi close polls within its own deadline.
	sohoTimeout = 120 * time.Second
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
}

// trial is one open..close span: a fresh state directory and the model's own
// record of what the actions did.
type trial struct {
	n        int
	dir      string   // <tmp>/state-<random>: everything this trial may write
	stateDir string   // SOHO_STATE_DIR: <trial>/state
	homeDir  string   // HOME: <trial>/home
	tmpHome  string   // TMPDIR: <trial>/tmp
	projDir  string   // the worker cwd: <trial>/proj
	bug      string   // "" or bugName, from open
	live     []string // names the roster must hold now (spawn order)
	released []string // names released with --close, in order
	// preAction is the roster as it stood before the current step's act:
	// what the stale-roster bug reports instead of the live roster.
	preAction []string
	lastLook  []string    // the observe's last answer, bug included
	procs     []*liveProc // every process this trial started, by identity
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

// build prepares the binaries every soho invocation runs: the real soho from
// this worktree, the fake hc, and the fake pi assistant. The builds use the
// project's default Go build cache; the outputs live under .tmp/soh823/.
func (h *host) build() error {
	bin := filepath.Join(h.tmp, "bin")
	if err := os.MkdirAll(bin, 0o755); err != nil {
		return err
	}
	h.sohoBin = filepath.Join(bin, "soho")
	h.hcBin = filepath.Join(bin, "hc")
	h.piBin = filepath.Join(bin, "pi")
	build := func(out, pkg string) error {
		cmd := exec.Command("go", "build", "-o", out, pkg)
		cmd.Dir = h.root
		if err := cmd.Run(); err != nil {
			return fmt.Errorf("go build -o %s %s: %w", out, pkg, err)
		}
		return nil
	}
	if err := build(h.sohoBin, "./cmd/soho"); err != nil {
		return err
	}
	if err := build(h.hcBin, "./tear/host/fakehc"); err != nil {
		return err
	}
	// The fake pi assistant: spawn looks the kind's executable up on PATH and
	// the fake core never runs it, so an exit-0 shell script is the minimum
	// that admits a worker.
	if _, err := os.Stat(h.piBin); err != nil {
		script := []byte("#!/bin/sh\nexit 0\n")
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
			"tests": []any{map[string]any{
				"id":          testID,
				"description": "soho roster: spawn and release --close keep one row per live worker",
				"maxSteps":    maxSteps,
				"bug":         bugName,
				"hosts":       []string{nodeName},
			}},
		}), nil
	case "open":
		if h.trial != nil {
			return newReply(req.ID, nil).failDefect("open while a trial is open"), nil
		}
		bug, _ := req.strOrNull("bug")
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
			homeDir:   filepath.Join(dir, "home"),
			tmpHome:   filepath.Join(dir, "tmp"),
			projDir:   filepath.Join(dir, "proj"),
			bug:       bug,
			live:      []string{},
			released:  []string{},
			preAction: []string{},
			lastLook:  []string{},
		}
		for _, d := range []string{h.trial.stateDir, h.trial.homeDir, h.trial.tmpHome, h.trial.projDir} {
			if err := os.MkdirAll(d, 0o700); err != nil {
				return newReply(req.ID, nil).failDefect(err.Error()), nil
			}
		}
		return newReply(req.ID, []string{nodeName}).okResult(nil), nil
	case "choices":
		if h.trial == nil {
			return newReply(req.ID, nil).failDefect("choices before open"), nil
		}
		choices := []any{}
		for _, n := range names {
			choices = append(choices, map[string]any{"weight": 3, "action": map[string]any{"op": "spawn", "name": n}})
			choices = append(choices, map[string]any{"weight": 2, "action": map[string]any{"op": "release", "name": n}})
		}
		return newReply(req.ID, []string{nodeName}).okResult(map[string]any{"choices": choices}), nil
	case "act":
		return h.act(req)
	case "settle":
		return h.settle(req)
	case "check":
		return h.check(req)
	case "close":
		h.closeTrial()
		return newReply(req.ID, []string{nodeName}).okResult(nil), nil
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
	look, err := t.observe()
	if err != nil {
		return newReply(req.ID, nil).failDefect(err.Error()), nil
	}
	t.preAction = look
	switch action.Op {
	case "spawn":
		out, code, err := t.soho([]string{"spawn", "implementer", "--kind", "pi", "--name", action.Name})
		if err != nil {
			return newReply(req.ID, nil).failDefect(err.Error()), nil
		}
		if code == 0 {
			if !slices.Contains(t.live, action.Name) {
				t.live = append(t.live, action.Name)
			}
		}
		return newReply(req.ID, []string{nodeName}).okResult(actResult(code, out)), nil
	case "release":
		out, code, err := t.soho([]string{"release", action.Name, "--close"})
		if err != nil {
			return newReply(req.ID, nil).failDefect(err.Error()), nil
		}
		if code == 0 {
			t.released = append(t.released, action.Name)
			t.live = slices.DeleteFunc(t.live, func(n string) bool { return n == action.Name })
		}
		return newReply(req.ID, []string{nodeName}).okResult(actResult(code, out)), nil
	default:
		return newReply(req.ID, nil).failDefect("unknown action op: " + action.Op), nil
	}
}

// actResult keeps the command's outcome small enough to stay far under the
// line cap: the exit code plus the first 4 KiB of each stream.
func actResult(code int, out string) map[string]any {
	cap := func(s string) string {
		if len(s) > 4096 {
			return s[:4096] + "…"
		}
		return s
	}
	return map[string]any{"exit": code, "stdout": cap(out)}
}

// settle is tear's observe: the roster snapshot at rest. Under the planted
// bug it reports the roster as it stood before the step's action instead.
func (h *host) settle(req Request) (*Reply, error) {
	t := h.trial
	if t == nil {
		return newReply(req.ID, nil).failDefect("settle before open"), nil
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

// check runs the roster invariants against the snapshot the observe reported
// (lastLook, bug included): the obligations go both directions — every live
// name is present, every released or never-spawned name is absent, and no
// name appears twice.
func (h *host) check(req Request) (*Reply, error) {
	t := h.trial
	if t == nil {
		return newReply(req.ID, nil).failDefect("check before open"), nil
	}
	observed := t.lastLook
	want := slices.Clone(t.live)
	sort.Strings(want)
	got := slices.Clone(observed)
	sort.Strings(got)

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
		return newReply(req.ID, []string{nodeName}).failAssert(
			"no-duplicates",
			"the roster holds a name more than once: "+strings.Join(dupes, ", "),
			"one row per name", got), nil
	}
	missing := []string{}
	for _, n := range want {
		if counts[n] == 0 {
			missing = append(missing, n)
		}
	}
	if len(missing) > 0 {
		return newReply(req.ID, []string{nodeName}).failAssert(
			"spawned-present",
			"the roster is missing a live worker: "+strings.Join(missing, ", "),
			want, got), nil
	}
	extra := []string{}
	for _, n := range got {
		if !slices.Contains(t.live, n) {
			extra = append(extra, n)
		}
	}
	if len(extra) > 0 {
		return newReply(req.ID, []string{nodeName}).failAssert(
			"released-absent",
			"the roster still holds a released or never-spawned worker: "+strings.Join(extra, ", "),
			want, got), nil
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
// unreaped — by identity, the held exec.Cmd — and forgets the trial: the
// next open builds a fresh one. A process already reaped is never signalled:
// its PID may belong to another process by now.
func (h *host) closeTrial() {
	t := h.trial
	if t == nil {
		return
	}
	for _, p := range t.procs {
		p.stop()
	}
	h.trial = nil
}

// observe reads the roster rows of this trial's soho state: the names column
// of agents.tsv under the single session directory soho created. A state
// directory with no session yet holds an empty roster.
func (t *trial) observe() ([]string, error) {
	entries, err := os.ReadDir(t.stateDir)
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
		candidate := filepath.Join(t.stateDir, e.Name(), "agents.tsv")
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
	data, err := os.ReadFile(filepath.Join(t.stateDir, session, "agents.tsv"))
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
	h := trialHostOf(t)
	ctx, cancel := context.WithTimeout(context.Background(), sohoTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, h.sohoBin, args...)
	cmd.Dir = t.projDir
	cmd.Env = t.env()
	stdout := &strings.Builder{}
	stderr := &strings.Builder{}
	cmd.Stdout = stdout
	cmd.Stderr = stderr
	proc := &liveProc{cmd: cmd}
	t.procs = append(t.procs, proc)
	if err := cmd.Start(); err != nil {
		return "", -1, fmt.Errorf("start soho %v: %w", args, err)
	}
	waitErr := cmd.Wait()
	proc.done = true
	code := 0
	if cmd.ProcessState != nil {
		code = cmd.ProcessState.ExitCode()
	}
	if waitErr != nil {
		var exitErr *exec.ExitError
		if !errors.As(waitErr, &exitErr) {
			return stdout.String(), code, fmt.Errorf("run soho %v: %w", args, waitErr)
		}
	}
	return stdout.String(), code, nil
}

// env is the soho child's environment: the fake binaries first on PATH, the
// state, home and temp directories under the trial, the hc transport, and no
// path back to the user's configuration or the repository's .soho/.
func (t *trial) env() []string {
	env := os.Environ()
	drop := map[string]bool{
		"SOHO_DIR": true, "HERDR_SOHO_DIR": true, "HERDR_SOHO_STATE_DIR": true,
		"SOHO_NOWRITE": true, "SOHO_AGENT": true, "SOHO_REGISTRY_DIR": true,
	}
	out := make([]string, 0, len(env)+12)
	for _, kv := range env {
		name, _, _ := strings.Cut(kv, "=")
		if drop[name] {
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
	set("TMPDIR=" + t.tmpHome)
	set("SOHO_TRANSPORT=hc")
	set("SOHO_STATE_DIR=" + t.stateDir)
	set("HC_TERMINAL_ID=tear-host-terminal")
	set("FAKEHC_LOG=" + filepath.Join(t.dir, "fakehc.log"))
	return out
}

// trialHostOf recovers the host from a trial: main starts the single host
// instance this process serves.
var theHost *host

func trialHostOf(t *trial) *host { return theHost }
