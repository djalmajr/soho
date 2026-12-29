//go:build !windows

package queue

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"time"
	"unsafe"
)

const queueUnsupported = false

// onceCommandMode reads a command written as `soho once`:
// it returns the mode of the flags before `--` ("check",
// "list", "again" or "run"), the command after `--`, and
// whether argv has that shape at all.
func onceCommandMode(argv []string) (mode string, cmd []string, ok bool) {
	if len(argv) < 2 || filepath.Base(argv[0]) != "soho" || argv[1] != "once" {
		return "", nil, false
	}
	mode = "run"
	for i, arg := range argv[2:] {
		if arg == "--" {
			if i+3 >= len(argv) {
				return "", nil, false
			}
			return mode, append([]string(nil), argv[i+3:]...), true
		}
		switch arg {
		case "--check":
			mode = "check"
		case "--list":
			mode = "list"
		case "--again":
			mode = "again"
		}
	}
	// `soho once --list` has no command.
	return mode, nil, mode == "list"
}

// usualSuffixForHolder renders `; "<label>" usually takes <usual>,
// <elapsed> so far` for a running holder with a usual time.
func usualSuffixForHolder(h Holder, at time.Time) string {
	if !h.Held || h.Ticket.UsualWallMs <= 0 {
		return ""
	}
	soFar := "0s"
	if !h.Since.IsZero() {
		soFar = formatWall(int64(at.Sub(h.Since) / time.Millisecond))
	}
	return fmt.Sprintf("; %q usually takes %s, %s so far", sanitizeForLine(h.Ticket.Label), formatWall(h.Ticket.UsualWallMs), soFar)
}

// usualSuffixForReason adds the usual-time suffix to a waiting-for
// reason that names a running job (a lock, repository, worktree
// or alone holder, or the newest start of a gap). A reason that
// names an earlier waiter, or nobody, gets nothing, and so does a label
// that two running jobs have: the reason does not say which one it is.
func usualSuffixForReason(reason string, holders []Holder, at time.Time) string {
	label := reasonHolderLabel(reason)
	if label == "" {
		return ""
	}
	suffix, found := "", false
	for _, h := range holders {
		if h.Held && sanitizeForLine(h.Ticket.Label) == label {
			if found {
				return ""
			}
			suffix, found = usualSuffixForHolder(h, at), true
		}
	}
	return suffix
}

func reasonHolderLabel(reason string) string {
	if strings.HasPrefix(reason, "waiting for lock ") || strings.HasPrefix(reason, "waiting for repository") || strings.HasPrefix(reason, "waiting for worktree") {
		if i := strings.Index(reason, `held by "`); i >= 0 {
			rest := reason[i+len(`held by "`):]
			if j := strings.Index(rest, `"`); j >= 0 {
				return rest[:j]
			}
		}
		return ""
	}
	if strings.HasPrefix(reason, `waiting for alone job "`) {
		rest := strings.TrimPrefix(reason, `waiting for alone job "`)
		if j := strings.Index(rest, `"`); j >= 0 {
			return rest[:j]
		}
		return ""
	}
	if strings.HasPrefix(reason, "starts in ") {
		if i := strings.Index(reason, `, after "`); i >= 0 {
			rest := reason[i+len(`, after "`):]
			if j := strings.Index(rest, `"`); j >= 0 {
				return rest[:j]
			}
		}
	}
	return ""
}

// onceWrappedArgv is the command a --once run starts with no
// pass: this soho program running `once` over argv as written.
func onceWrappedArgv(program string, argv []string) []string {
	out := make([]string, 0, len(argv)+3)
	out = append(out, program, "once", "--")
	return append(out, argv...)
}

func (c RunConfig) onceProgram() (string, error) {
	if c.OnceProgram == nil {
		return "", fmt.Errorf("queue: no once program configured")
	}
	return c.OnceProgram()
}

// queueEntryStats is the weight, short flag and usual time of
// one job entering the line from cwd, resolved through the queue
// directory of the run.
func queueEntryStats(opts RunConfig, cwd, label string, mem int64, cores float64, declaredShort bool, limit int64) (int64, float64, bool, int64) {
	dir := opts.Dir
	if dir == "" {
		d, err := DefaultDir(opts.env())
		if err != nil {
			mem, cores = WeightWithLimit(nil, mem, cores, limit)
			return mem, cores, declaredShort, 0
		}
		dir = d
	}
	return entryStats(dir, cwd, label, mem, cores, declaredShort, limit)
}

func runWithQueue(req runRequest, opts RunConfig, stdout, stderr io.Writer) int {
	env := opts.env()
	cwd := opts.Cwd
	if cwd == "" {
		dir, err := os.Getwd()
		if err != nil {
			_, _ = fmt.Fprintf(stderr, "soho queue: cannot read the working directory: %v\n", err)
			return 125
		}
		cwd = dir
	}
	label := sanitizeForLine(req.label)
	maxHoldLimit, _ := req.effectiveMaxHold(opts.MaxHold)
	// Nested detection first: a call inside a job that already
	// holds a slot runs directly and gets no scope of its own
	// (it would take it out of the outer job's limit), and no
	// probe runs for it.
	nested := env.Get("SOHO_QUEUE_HELD") == "1" && heldSlotVerified(opts)
	var plan memoryLimitPlan
	if nested && req.memoryMaxBytes > 0 {
		_, _ = fmt.Fprintf(stderr, "soho queue: memory limit not applied: inside another job\n")
	}

	sigCh := make(chan os.Signal, 4)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP)
	defer signal.Stop(sigCh)

	// Nested call: a payload that already holds a slot (its own fd 3
	// keeps the slot) must not queue against itself. The environment
	// variable alone is not proof (F3): fd 3 must be a held slot lock
	// of this queue, verified by heldSlotVerified. A stray variable
	// (a daemon outliving its payload, an env dump) queues normally.
	// runModeChild runs the payload in the mode decided once, here,
	// after the slot is acquired (or, nested, at once): foreground
	// when soho is the foreground job of its controlling terminal,
	// background otherwise. In foreground mode the terminal delivers
	// SIGINT/SIGQUIT/SIGTSTP to the whole group, so soho must not act
	// on SIGINT/SIGQUIT itself while the child runs (as system(3)
	// does): SIGINT is already caught by sigCh's Notify since Run
	// started, and SIGQUIT joins it now. Caught dispositions reset
	// to default in the child on exec, so the payload receives
	// terminal signals normally (signal.Ignore would instead be
	// inherited as SIG_IGN and swallow them in the child too). The
	// forwarder drops INT/QUIT in foreground mode (the child already
	// got them from the terminal). SIGTSTP is never caught: the
	// terminal stops the whole job (soho included) and fg resumes
	// it, exactly as without the queue. SIGQUIT's catch is reset when the
	// child is done, on every path including a start failure.
	// measure is set only after a slot is acquired: a nested call
	// that runs directly is not measured.
	var measure *measureConfig
	runModeChild := func(r runRequest, hold *Hold) (childOutcome, bool) {
		fg := foregroundMode()
		if fg {
			signal.Notify(sigCh, syscall.SIGQUIT)
		}
		outcome := runChildNice(r, cwd, opts.envList(), hold, sigCh, stdout, stderr, fg, maxHoldLimit, opts.niceDelta(), measure, plan)
		if fg {
			signal.Reset(syscall.SIGQUIT)
		}
		return outcome, fg
	}

	// finishOutcome maps a child's death to soho's own ending. In
	// foreground mode, when the child died of the terminal's SIGINT
	// or SIGQUIT, soho dies by the same signal (like a shell's
	// cooperative exit): a calling script that also received the
	// signal then stops instead of looping into the next queue run.
	// It must be called only after all queue cleanup (hold released,
	// ticket gone, output written). Background mode keeps returning
	// 128+signal: there the terminal's signal reached only soho,
	// which forwarded it, so a normal exit is correct. If the
	// self-signal somehow does not kill soho, fall back to the
	// child's 128+signal code.
	finishOutcome := func(outcome childOutcome, fg bool) int {
		if outcome.maxHoldStopped {
			return 124
		}
		if fg && outcome.signaled && (outcome.signal == syscall.SIGINT || outcome.signal == syscall.SIGQUIT) {
			dieBySignal(outcome.signal)
			time.Sleep(200 * time.Millisecond)
		}
		return outcome.code
	}

	if nested {
		_, _ = fmt.Fprintf(stderr, "soho queue: already holding a slot; running %s directly\n", label)
		// A nested --once starts `<this soho> once -- <command>`
		// directly, with no slot and no measurement of its own.
		if req.once {
			program, err := opts.onceProgram()
			if err != nil || program == "" {
				_, _ = fmt.Fprintln(stderr, "soho queue: cannot run --once: the soho program path is not known")
				return 125
			}
			nested := req
			nested.argv = onceWrappedArgv(program, req.argv)
			outcome, fg := runModeChild(nested, nil)
			return finishOutcome(outcome, fg)
		}
		outcome, fg := runModeChild(req, nil)
		return finishOutcome(outcome, fg)
	}

	// --once before the line: a pass on this content ends here,
	// with the `soho once` line, and nothing enters the queue.
	if req.once && opts.OnceLookup != nil && opts.OnceLookup(req.argv, cwd, opts.env(), stdout, stderr) {
		return 0
	}

	// The memory-limit decision (the one probe) happens before the
	// job enters the line, so the fallback line prints once, before
	// any waiting. The command is found only at its start.
	plan = planMemoryLimit(req, opts.envList())
	if plan.limit > 0 && !plan.applied {
		_, _ = fmt.Fprintf(stderr, "soho queue: memory limit not applied: %s\n", plan.reason)
	}

	project := sanitizeForLine(projectOf(cwd, opts.envList()))
	options := opts.options()
	options.MaxHold = maxHoldLimit
	repo, worktree := ResolveIdentity(cwd)
	weightMem, weightCores, short, usual := queueEntryStats(opts, cwd, req.label, req.memoryBytes, req.cores, req.short, req.memoryMaxBytes)
	ticket, err := EnqueueWith(options, req.priority, req.label, project, EnqueueSpec{
		Locks: req.locks, Alone: req.alone, Parallel: req.parallel,
		Repo: repo, Worktree: worktree,
		MemoryBytes: req.memoryBytes, Cores: req.cores,
		WeightMemoryBytes: weightMem, WeightCores: weightCores,
		Short: short, UsualWallMs: usual,
	})
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "soho queue: %v\n", err)
		return 1
	}

	var ctx context.Context
	var cancel context.CancelFunc
	if req.hasMaxWait {
		// The deadline counts from the arrival; a turn won in the
		// same round Acquire tries still wins over the deadline.
		ctx, cancel = context.WithDeadline(context.Background(), ticket.Arrival.Add(req.maxWait))
	} else {
		ctx, cancel = context.WithCancel(context.Background())
	}
	var waitingSig atomic.Int32
	stopWatcher := make(chan struct{})
	watcherDone := make(chan struct{})
	go func() {
		defer close(watcherDone)
		select {
		case sig := <-sigCh:
			if s, ok := sig.(syscall.Signal); ok {
				waitingSig.Store(int32(s))
			}
			cancel()
		case <-stopWatcher:
		}
	}()

	now := time.Now
	var lastKey string
	var lastPrint time.Time
	printer := NewMachineWaitPrinter("soho queue: ")
	// Turn file: a gate that gave this process SOHO_TURN_FILE watches
	// it. `waiting` is written only when the first try did not get
	// the slot (Acquire calls onWait after each unsuccessful round);
	// a nested call above writes nothing.
	turnPath := env.Get(TurnEnvVar)
	wroteWaiting, warnedTurn := false, false
	writeTurn := func(state TurnState) {
		if turnPath == "" {
			return
		}
		if err := WriteTurnFile(turnPath, state, time.Now()); err != nil && !warnedTurn {
			warnedTurn = true
			_, _ = fmt.Fprintf(stderr, "soho queue: warning: cannot write turn file %s: %v\n", turnPath, err)
		}
	}
	onWait := func(pos Position) {
		if !wroteWaiting {
			wroteWaiting = true
			writeTurn(TurnWaiting)
		}
		if printer.OnWait(stderr, pos) {
			return
		}
		// A lock, repository, worktree or alone blocker names the
		// reason first. A plain slot-full wait (no free slot, or the
		// free slots are taken by earlier jobs) falls through to
		// the original holder line below, byte for byte. When the
		// limit is reached and another blocker also holds the job
		// back, every reason is named: the slot and the lock, the
		// repository or the worktree.
		if len(pos.BlockedBy) > 0 {
			slotFull := false
			for _, r := range pos.BlockedBy {
				if isSlotFullReason(r) {
					slotFull = true
					break
				}
			}
			if len(pos.BlockedBy) > 1 && slotFull {
				parts := make([]string, len(pos.BlockedBy))
				said := map[string]bool{"": true}
				for j, r := range pos.BlockedBy {
					parts[j] = compactBlockedBy(r)
					// Once for each job, also when two reasons name it.
					if usual := usualSuffixForReason(r, pos.Holders, now()); !said[usual] {
						said[usual] = true
						parts[j] += usual
					}
				}
				holderText := strings.Join(parts, "; ")
				waiting := pos.Waiting
				rank := pos.Rank
				if rank > waiting {
					rank = waiting
				}
				key := fmt.Sprintf("%d|%d|%s", rank, waiting, "blocked|"+strings.Join(applyReasonKey(pos.BlockedBy), "\x00"))
				t := now()
				if key == lastKey && t.Sub(lastPrint) < 60*time.Second {
					return
				}
				lastKey = key
				lastPrint = t
				_, _ = fmt.Fprintf(stderr, "soho queue: %s waiting: position %d of %d; %s\n",
					t.Format("15:04:05"), rank+1, waiting, holderText)
				return
			}
			if !isSlotFullReason(pos.BlockedBy[0]) {
				holderKey := "blocked|" + reasonKey(pos.BlockedBy[0])
				holderText := compactBlockedBy(pos.BlockedBy[0]) + usualSuffixForReason(pos.BlockedBy[0], pos.Holders, now())
				waiting := pos.Waiting
				rank := pos.Rank
				if rank > waiting {
					rank = waiting
				}
				key := fmt.Sprintf("%d|%d|%s", rank, waiting, holderKey)
				t := now()
				if key == lastKey && t.Sub(lastPrint) < 60*time.Second {
					return
				}
				lastKey = key
				lastPrint = t
				_, _ = fmt.Fprintf(stderr, "soho queue: %s waiting: position %d of %d; %s\n",
					t.Format("15:04:05"), rank+1, waiting, holderText)
				return
			}
		}
		holderKey := "free"
		holderText := "slot is free"
		for _, h := range pos.Holders {
			if !h.Held {
				continue
			}
			if h.Ticket.Label == "" && h.Ticket.PID == 0 {
				continue
			}
			since := ""
			if !h.Since.IsZero() {
				since = fmt.Sprintf(" since %s", h.Since.Local().Format("15:04"))
			}
			holderKey = fmt.Sprintf("%s|%s|%d|%s", sanitizeForLine(h.Ticket.Label), sanitizeForLine(h.Ticket.Project), h.Ticket.PID, since)
			holderText = fmt.Sprintf("slot held by %s (%s, pid %d)%s", sanitizeForLine(h.Ticket.Label), sanitizeForLine(h.Ticket.Project), h.Ticket.PID, since)
			holderText += usualSuffixForHolder(h, now())
			break
		}
		waiting := pos.Waiting
		rank := pos.Rank
		if rank > waiting {
			rank = waiting
		}
		key := fmt.Sprintf("%d|%d|%s", rank, waiting, holderKey)
		t := now()
		if key == lastKey && t.Sub(lastPrint) < 60*time.Second {
			return
		}
		lastKey = key
		lastPrint = t
		_, _ = fmt.Fprintf(stderr, "soho queue: %s waiting: position %d of %d; %s\n",
			t.Format("15:04:05"), rank+1, waiting, holderText)
	}

	hold, err := Acquire(ctx, options, ticket, pollInterval(env), onWait)
	close(stopWatcher)
	<-watcherDone
	cancel()
	if err != nil {
		if sig := waitingSig.Load(); sig != 0 {
			return 128 + int(sig)
		}
		// A signal that landed as Acquire returned takes the same exit.
		select {
		case s := <-sigCh:
			if v, ok := s.(syscall.Signal); ok {
				return 128 + int(v)
			}
		default:
		}
		if req.hasMaxWait && errors.Is(err, context.DeadlineExceeded) {
			// Acquire already removed the ticket; no slot was
			// taken, and the command did not run.
			_, _ = fmt.Fprintf(stderr, "soho queue: gave up after %s; the command did not run\n", req.maxWait)
			return 75
		}
		_, _ = fmt.Fprintf(stderr, "soho queue: %v\n", err)
		return 1
	}
	if afterAcquireForTest != nil {
		afterAcquireForTest()
	}
	// Boundary: a signal between acquire and child start must not leak
	// the hold or leave a ticket (the ticket was consumed by Acquire).
	if sig := waitingSig.Load(); sig != 0 {
		_ = hold.Release()
		return 128 + int(sig)
	}
	select {
	case s := <-sigCh:
		_ = hold.Release()
		if v, ok := s.(syscall.Signal); ok {
			return 128 + int(v)
		}
		return 130
	default:
	}

	// --once at the turn: a pass that appeared while waiting
	// gives the slot back and ends with 0, starting nothing and
	// measuring nothing.
	if req.once && opts.OnceLookup != nil && opts.OnceLookup(req.argv, cwd, opts.env(), stdout, stderr) {
		_ = hold.Release()
		return 0
	}
	// The old form `queue run -- soho once -- <command>`: a reuse
	// at the turn, a --check or a --list is not measured; --again
	// always is. The look-up decides the reuse, on the command
	// after `--`.
	skipMeasure := false
	if !req.once {
		if mode, cmd, ok := onceCommandMode(req.argv); ok {
			switch mode {
			case "check", "list":
				skipMeasure = true
			case "run":
				if opts.OnceLookup != nil && opts.OnceLookup(cmd, cwd, opts.env(), io.Discard, io.Discard) {
					// Silent: the command itself says that it reuses.
					skipMeasure = true
				}
			}
		}
	}
	// --once with no pass starts `<this soho> once -- <command>`
	// by the same child path as any other command, measured like
	// any other.
	effectiveReq := req
	if req.once {
		program, err := opts.onceProgram()
		if err != nil || program == "" {
			_ = hold.Release()
			_, _ = fmt.Fprintln(stderr, "soho queue: cannot run --once: the soho program path is not known")
			return 125
		}
		effectiveReq.argv = onceWrappedArgv(program, req.argv)
	}

	writeTurn(TurnRunning)
	printer.Exceeded(stderr, hold, options.PressureWait)
	_, _ = fmt.Fprintf(stderr, "soho queue: %s running %s (priority %s)\n", now().Format("15:04:05"), label, req.priority.String())
	if !skipMeasure {
		measureDir := opts.Dir
		if measureDir == "" {
			if d, err := DefaultDir(opts.env()); err == nil {
				measureDir = d
			}
		}
		measure = &measureConfig{
			dir: measureDir, repo: resolveRepoPath(cwd), label: req.label,
		}
	}
	outcome, fg := runModeChild(effectiveReq, hold)
	runtime.KeepAlive(hold)
	_ = hold.Release()
	// An over-limit end is reported only after the slot is free and
	// before finishOutcome ends soho by the command's signal.
	checkMemoryLimitOOM(plan, opts.envList(), stderr, req.label, outcome.code)
	// The sampler stops and the record is written only after the slot
	// is free, so neither a slow reading nor a locked record holds the
	// next job back.
	if outcome.measured != nil {
		outcome.measured.peak = outcome.measured.sampler.stop()
		recordMeasuredRun(measure, outcome.measured, outcome.code)
	}
	return finishOutcome(outcome, fg)
}

// runChild starts the payload in cwd, stdin inherited and
// stdout/stderr on the caller's streams, and returns the payload's
// exit code (128+signal when killed, 125 when it cannot start). A
// non-nil hold is inherited as fd 3 so the slot outlives a SIGKILLed
// supervisor.
//
// In foreground mode (fg) the payload stays in soho's own process
// group — the shell's job group — and soho never touches the
// terminal: terminal-generated SIGINT/SIGQUIT/SIGTSTP reach the whole
// job together, and signals soho itself receives are forwarded to
// the child's pid only, never to the shared group. In background
// mode the payload gets its own group (Setpgid) and signals are
// forwarded to that group; the terminal is likewise untouched.
// runChild runs the payload with no priority change.
func runChild(req runRequest, cwd string, baseEnv []string, hold *Hold, sigCh <-chan os.Signal, stdout, stderr io.Writer, fg bool, maxHold time.Duration) childOutcome {
	return runChildNice(req, cwd, baseEnv, hold, sigCh, stdout, stderr, fg, maxHold, 0, nil, memoryLimitPlan{})
}

func runChildNice(req runRequest, cwd string, baseEnv []string, hold *Hold, sigCh <-chan os.Signal, stdout, stderr io.Writer, fg bool, maxHold time.Duration, nice int, measure *measureConfig, plan memoryLimitPlan) childOutcome {
	var cmd *exec.Cmd
	if plan.limit > 0 && plan.applied {
		// The command is found at its start, only when the limit
		// applies: a program built while the job waited still
		// runs. systemd-run becomes the command: same PID, group,
		// fd 3, nice, environment and streams as a direct start.
		resolved, err := resolveCommandForLimit(req.argv[0], cwd)
		if err != nil {
			_, _ = fmt.Fprintf(stderr, "soho queue: cannot run %s: %v\n", req.argv[0], err)
			return childOutcome{code: 125}
		}
		argv := append([]string{resolved}, req.argv[1:]...)
		cmd = exec.Command(plan.systemd, systemdRunArgs(plan.unit, plan.limit, argv)...)
	} else {
		// No limit, or the limit does not apply: the start of
		// today, with the name as written.
		cmd = exec.Command(req.argv[0], req.argv[1:]...)
	}
	cmd.Dir = cwd
	cmd.Env = envWithHeld(baseEnv)
	cmd.Stdin = os.Stdin
	cmd.Stdout = stdout
	cmd.Stderr = stderr
	prepareChild(cmd, hold, fg)
	sampleStart := time.Now()
	if err := startWithNice(cmd, nice); err != nil {
		_, _ = fmt.Fprintf(stderr, "soho queue: cannot run %s: %v\n", req.argv[0], err)
		return childOutcome{code: 125}
	}
	runtime.KeepAlive(hold)
	pid := cmd.Process.Pid
	// Measure only a command that runs with a slot of its own: a
	// nested direct run has hold == nil. The sampler ends with the
	// command; its stop is bounded and never changes the outcome.
	var sampler *usageSampler
	if measure != nil && hold != nil {
		reader := defaultProcReader()
		if procReaderForTest != nil {
			reader = procReaderForTest()
		}
		sampler = newUsageSampler(pid, !fg, reader, sampleInterval)
		sampler.start()
	}
	done := make(chan struct{})
	forwardDone := make(chan struct{})
	// Grace interruption (SOH-697): the max-hold monitor sets
	// inGrace before its SIGTERM; the forwarder (the sole sigCh
	// reader) then also reports an interrupting signal there, so
	// the monitor can SIGKILL at once instead of waiting the grace.
	var inGrace atomic.Bool
	// graceSignalPacked is the grace-interrupt record packed like
	// receivedPacked (seq<<8 | signal, SOH-741). It is credited only
	// when its stamp is after graceStartSeq, exactly as
	// creditedSignal credits receivedPacked: a signal recorded
	// before the grace whose forwarding crosses the inGrace
	// publication does not decide the exit.
	var graceSignalPacked atomic.Uint64
	// receivedPacked records the latest interrupting signal taken
	// from sigCh, packed with a monotonic sequence stamp
	// (seq<<8 | signal, SOH-737). Recording precedes forwarding: a
	// signal the payload ignores is still the user's signal. The
	// monitor publishes graceStartSeq (the sequence counter value
	// at grace start) together with inGrace, and the result credits
	// the record over 124 only when its stamp is after that value:
	// a signal recorded before the grace (even one the payload
	// ignores and that is survived through the grace) keeps the
	// documented 124, while one recorded during or after grace
	// start -- including a signal that lands while done closes,
	// sits in sigCh's buffer as the forwarder exits, or arrives
	// after the monitor's last drainGrace -- yields 128+signal.
	var sigSeq atomic.Uint64
	var graceStartSeq atomic.Uint64
	var receivedPacked atomic.Uint64
	recordSignalPacked := func(s os.Signal) (uint64, bool) {
		interrupt := false
		forward := func() {}
		if fg {
			// The child already received terminal
			// SIGINT/SIGQUIT directly; only signals
			// sent to soho alone (TERM/HUP) forward,
			// and only to the child's pid.
			if s == syscall.SIGTERM || s == syscall.SIGHUP {
				forward = func() { forwardToPid(pid, s) }
				interrupt = s == syscall.SIGTERM
			}
		} else {
			forward = func() { forwardToGroup(pid, s) }
			interrupt = s == syscall.SIGINT || s == syscall.SIGTERM
		}
		var packed uint64
		if interrupt {
			if v, ok := s.(syscall.Signal); ok {
				seq := sigSeq.Add(1)
				packed = seq<<8 | uint64(v)
				receivedPacked.Store(packed)
			}
		}
		forward()
		return packed, interrupt
	}
	recordSignal := func(s os.Signal) bool {
		_, interrupt := recordSignalPacked(s)
		return interrupt
	}
	graceInterrupt := make(chan uint64, 1)
	go func() {
		defer close(forwardDone)
		for {
			select {
			case s := <-sigCh:
				packed, interrupt := recordSignalPacked(s)
				if afterRecordForTest != nil {
					afterRecordForTest()
				}
				if interrupt && inGrace.Load() {
					select {
					case graceInterrupt <- packed:
					default:
					}
				}
			case <-done:
				// A signal may still sit in sigCh's buffer as
				// done closes; drain and record it before
				// exiting so the result cannot lose it (order
				// (a) of SOH-737).
				if beforeForwarderDrainForTest != nil {
					beforeForwarderDrainForTest()
				}
				drainRecorded(sigCh, recordSignal)
				if afterForwarderDrainForTest != nil {
					afterForwarderDrainForTest()
				}
				return
			}
		}
	}()
	// A signal that arrived before the forwarder started is not lost:
	// the buffered channel keeps it and the goroutine above drains it,
	// but a signal delivered between Start and here is already queued.

	// Max-hold monitor: measured from the hold start (the acquired
	// hold's Since; a nested direct run has no hold, so from now).
	// Warning mode only prints to stderr and never touches the payload.
	// --stop sends SIGTERM (group in background mode, pid only in
	// foreground mode), waits the grace, then SIGKILL, and the
	// outcome becomes 124 even if the payload exits during the
	// grace. In background mode the grace ends as soon as the
	// group is empty (polled with Kill(-pid, 0), the same liveness
	// check the final kill uses); if members are left when it
	// expires the group is killed. A SIGINT/SIGTERM to soho during
	// the grace (reported by the forwarder) kills the group/pid at
	// once and the outcome is the signal path's 128+signal instead
	// of 124 (see graceSignalPacked below).
	var maxHoldStopped atomic.Bool
	monitorDone := make(chan struct{})
	if maxHold <= 0 {
		close(monitorDone)
	} else {
		holdStart := time.Now()
		if hold != nil && !hold.Since.IsZero() {
			holdStart = hold.Since
		}
		signalTarget := func(sig syscall.Signal) {
			if fg {
				forwardToPid(pid, sig)
			} else {
				forwardToGroup(pid, sig)
			}
		}
		go func() {
			defer close(monitorDone)
			timer := time.NewTimer(time.Until(holdStart.Add(maxHold)))
			defer timer.Stop()
			select {
			case <-done:
				return
			case <-timer.C:
			}
			select {
			case <-done:
				return
			default:
			}
			labelText := sanitizeForLine(req.label)
			if req.stop {
				_, _ = fmt.Fprintf(stderr, "soho queue: %s passed max hold %s; stopping it\n", labelText, maxHold.String())
				maxHoldStopped.Store(true)
				// Publish the grace-start sequence with inGrace: a
				// recording stamped after this value was taken at or
				// after grace start and beats 124; one stamped at or
				// before it arrived before the grace and does not.
				graceStartSeq.Store(sigSeq.Load())
				inGrace.Store(true)
				defer inGrace.Store(false)
				signalTarget(syscall.SIGTERM)
				grace := maxHoldStopGrace
				if grace < 0 {
					grace = 0
				}
				gt := time.NewTimer(grace)
				defer gt.Stop()
				// killOnSignal credits a grace interrupt only when its
				// stamp is after graceStartSeq (SOH-741): a signal
				// recorded before the grace that crossed the inGrace
				// publication neither kills the payload nor decides
				// the exit; the stop grace runs on to 124.
				killOnSignal := func(packed uint64) bool {
					if _, ok := creditedSignal(packed, graceStartSeq.Load()); !ok {
						return false
					}
					graceSignalPacked.Store(packed)
					signalTarget(syscall.SIGKILL)
					return true
				}
				// drainGrace records a grace signal the forwarder
				// already queued but the select below lost to a
				// simultaneous done/expiry, so the outcome keeps
				// the signal's 128+signal instead of 124. A
				// pending signal is drained without blocking; the
				// kill it triggers is a no-op on a dead payload.
				drainGrace := func() bool {
					select {
					case packed := <-graceInterrupt:
						if endOfToleranceDrainForTest != nil {
							endOfToleranceDrainForTest()
						}
						return killOnSignal(packed)
					default:
						return false
					}
				}
				if fg {
					graceDone := false
					for !graceDone {
						select {
						case <-done:
							drainGrace()
							return
						case packed := <-graceInterrupt:
							if killOnSignal(packed) {
								return
							}
						case <-gt.C:
							graceDone = true
						}
					}
					select {
					case <-done:
						drainGrace()
						return
					default:
					}
					if endOfToleranceDrainForTest != nil {
						endOfToleranceDrainForTest()
					}
					if drainGrace() {
						return
					}
					signalTarget(syscall.SIGKILL)
					return
				}
				// Background: poll the group every 50ms and leave
				// as soon as it is empty. done only says the leader
				// was reaped; a descendant may still be in the group
				// (its id cannot be reused while members exist), so
				// empty is decided by Kill(-pid, 0) alone.
				ticker := time.NewTicker(50 * time.Millisecond)
				defer ticker.Stop()
				leaderDone := done
				graceExpired := false
				for !graceExpired {
					select {
					case <-leaderDone:
						leaderDone = nil
						if syscall.Kill(-pid, 0) != nil {
							drainGrace()
							return
						}
					case packed := <-graceInterrupt:
						if killOnSignal(packed) {
							return
						}
					case <-gt.C:
						graceExpired = true
					case <-ticker.C:
						if syscall.Kill(-pid, 0) != nil {
							drainGrace()
							return
						}
					}
				}
				if endOfToleranceDrainForTest != nil {
					endOfToleranceDrainForTest()
				}
				if drainGrace() {
					return
				}
				if syscall.Kill(-pid, 0) == nil {
					forwardToGroup(pid, syscall.SIGKILL)
				}
				return
			}
			for {
				select {
				case <-done:
					return
				default:
				}
				_, _ = fmt.Fprintf(stderr, "soho queue: %s has held the slot for %s, over max hold %s\n", labelText, formatMaxHoldAge(time.Since(holdStart)), maxHold.String())
				repeat := maxHoldWarnRepeat
				if repeat <= 0 {
					repeat = 15 * time.Minute
				}
				rt := time.NewTimer(repeat)
				select {
				case <-done:
					rt.Stop()
					return
				case <-rt.C:
				}
			}
		}()
	}

	waitErr := cmd.Wait()
	// The end is known now: take its time before anything else, so
	// the sampler and the forwarder end with the command instead
	// of forwarding a signal to a PID that is free.
	var sampleEnd time.Time
	if sampler != nil {
		sampleEnd = time.Now()
	}
	close(done)
	<-forwardDone
	<-monitorDone
	// The sampler is still running: its stop may wait for a reading,
	// so runWithQueue stops it after the final drain below and after
	// the slot is free.
	var measured *measuredRun
	if sampler != nil {
		measured = &measuredRun{sampler: sampler, start: sampleStart, end: sampleEnd, state: cmd.ProcessState}
	}
	// Final drain (SOH-737 order (b)): a signal that reached sigCh
	// after the forwarder exited, or after the monitor's last
	// drainGrace, is still in the buffer; record it now (the
	// forwarder is gone, so this goroutine is the only reader) so
	// the result below reads it instead of reporting 124.
	if beforeFinalDrainForTest != nil {
		beforeFinalDrainForTest()
	}
	drainRecorded(sigCh, recordSignal)
	if hold != nil {
		runtime.KeepAlive(hold)
	}
	out := outcomeOf(cmd, waitErr)
	if sig, ok := creditedSignal(graceSignalPacked.Load(), graceStartSeq.Load()); ok {
		// A signal to soho during the stop grace took over: the
		// result is the signal path's 128+signal, not 124. The
		// packed stamp qualifies it (SOH-741): a pre-grace record
		// that crossed the inGrace publication earns no credit
		// here either and falls through to 124 below.
		out.code = 128 + int(sig)
	} else if sig, ok := creditedSignal(receivedPacked.Load(), graceStartSeq.Load()); ok && maxHoldStopped.Load() {
		// The forwarder recorded an interrupting signal at or
		// after grace start that the grace drains lost (SOH-737
		// orders (a)/(b)): its 128+signal beats 124, and
		// maxHoldStopped stays clear so finishOutcome keeps this
		// code (as on the graceSignalPacked path above). A pre-grace
		// recording fails creditedSignal and keeps the 124.
		out.code = 128 + int(sig)
	} else if maxHoldStopped.Load() {
		out.maxHoldStopped = true
		out.code = 124
	}
	out.measured = measured
	return out
}

// drainRecorded records every signal still buffered in sigCh
// without blocking (SOH-737 orders (a) and (b)): the forwarder's
// done-drain calls it as done closes, and the final drain calls
// it after the forwarder has exited, so a signal that arrived in
// either window reaches record instead of being lost. record is
// recordSignal in both call sites.
func drainRecorded(sigCh <-chan os.Signal, record func(os.Signal) bool) {
	for {
		select {
		case s := <-sigCh:
			record(s)
		default:
			return
		}
	}
}

// creditedSignal unpacks a receivedPacked record (seq<<8 | signal)
// and reports its signal only when the stamp seq is after
// graceStartSeq -- i.e. the signal was recorded at or after the
// grace start the monitor published. A zero record, or a stamp at
// or before graceStartSeq (a pre-grace signal), earns no credit.
func creditedSignal(packed, graceStartSeq uint64) (syscall.Signal, bool) {
	if packed == 0 {
		return 0, false
	}
	if seq := packed >> 8; seq <= graceStartSeq {
		return 0, false
	}
	return syscall.Signal(packed & 0xff), true
}

// childOutcome is how the payload ended: its exit code per the
// contract (128+signal when killed), plus the killing signal when
// the payload died of one.
type childOutcome struct {
	code           int
	signal         syscall.Signal
	signaled       bool
	maxHoldStopped bool
	// measured carries what a slotted run used; nil for a nested
	// direct run. runWithQueue writes the record after the slot is
	// released, before finishOutcome.
	measured *measuredRun
}

// measuredRun is one finished measurement: the sampler, its peak once
// runWithQueue stopped it, the start and end times, and the reaped
// ProcessState.
type measuredRun struct {
	sampler *usageSampler
	peak    int64
	start   time.Time
	end     time.Time
	state   *os.ProcessState
}

func formatMaxHoldAge(d time.Duration) string {
	if d < 0 {
		d = 0
	}
	if d >= time.Second {
		return d.Truncate(time.Second).String()
	}
	return d.Truncate(time.Millisecond).String()
}

func outcomeOf(cmd *exec.Cmd, waitErr error) childOutcome {
	out := childOutcome{code: childExitCode(cmd, waitErr)}
	if cmd.ProcessState != nil {
		if ws, ok := cmd.ProcessState.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
			out.signal = ws.Signal()
			out.signaled = true
		}
	}
	return out
}

// dieBySignal ends soho by sig itself: restore the default
// disposition and send the signal to this process. SIGINT goes
// through signal.Reset (the Go runtime then dies by the signal);
// SIGQUIT needs the kernel disposition set to SIG_DFL directly,
// because Go's reset disposition dumps goroutines and exits 2
// instead of dying by the signal. Delivery is asynchronous through
// the runtime for SIGINT, so the caller waits briefly; if soho is
// somehow still alive, finishOutcome falls back to 128+signal.
func dieBySignal(sig syscall.Signal) {
	if sig == syscall.SIGQUIT {
		setKernelDefault(sig)
	} else {
		signal.Reset(sig)
	}
	_ = syscall.Kill(syscall.Getpid(), sig)
}

// setKernelDefault sets sig's kernel disposition to SIG_DFL with a
// raw sigaction syscall (handler pointer 0 in a zeroed action),
// bypassing the Go runtime's signal forwarding. Numbers are
// per-GOOS/GOARCH raw syscall numbers, since the syscall package
// constants are not portable across both targets in one file.
func setKernelDefault(sig syscall.Signal) {
	var act, old [256]byte
	var nr uintptr
	switch runtime.GOOS {
	case "darwin":
		nr = 46 // SYS_sigaction
	case "linux":
		switch runtime.GOARCH {
		case "amd64":
			nr = 13 // SYS_RT_SIGACTION
		case "arm64":
			nr = 134 // SYS_RT_SIGACTION
		default:
			signal.Reset(sig)
			return
		}
	default:
		signal.Reset(sig)
		return
	}
	_, _, _ = syscall.Syscall6(nr, uintptr(sig), uintptr(unsafe.Pointer(&act[0])),
		uintptr(unsafe.Pointer(&old[0])), 8, 0, 0)
}

// heldSlotVerified reports whether fd 3 is open, is a regular file
// whose inode matches a <queue dir>/slots/<n>.lock, and the slot is
// held through fd 3 itself: a fresh non-blocking flock on that path
// is busy, and a non-blocking flock on fd 3 succeeds (re-locking our
// own description is a no-op; a foreign fd that merely opened the
// same file unlocked fails with EWOULDBLOCK while the real holder
// holds it). I.e. this process really inherited a held slot lock
// through ExtraFiles, as a queued payload
// does. Any doubt (no fd 3, a foreign file, a free slot) is false.
func heldSlotVerified(opts RunConfig) bool {
	var st syscall.Stat_t
	if err := syscall.Fstat(3, &st); err != nil {
		return false
	}
	if st.Mode&syscall.S_IFMT != syscall.S_IFREG {
		return false
	}
	dir := opts.Dir
	if dir == "" {
		d, err := DefaultDir(opts.env())
		if err != nil {
			return false
		}
		dir = d
	}
	entries, err := os.ReadDir(slotsDir(dir))
	if err != nil {
		return false
	}
	for _, e := range entries {
		name := e.Name()
		if !strings.HasSuffix(name, ".lock") {
			continue
		}
		if _, err := strconv.Atoi(strings.TrimSuffix(name, ".lock")); err != nil {
			continue
		}
		path := filepath.Join(slotsDir(dir), name)
		var pst syscall.Stat_t
		if err := syscall.Stat(path, &pst); err != nil {
			continue
		}
		if pst.Dev != st.Dev || pst.Ino != st.Ino {
			continue
		}
		f, err := os.OpenFile(path, os.O_RDWR|syscall.O_NOFOLLOW, 0)
		if err != nil {
			return false
		}
		busy, err := tryFlock(f)
		_ = f.Close()
		if err != nil || !busy {
			return false
		}
		return syscall.Flock(3, syscall.LOCK_EX|syscall.LOCK_NB) == nil
	}
	return false
}

// procReaderForTest, when non-nil, supplies the process-table reader
// of the next measured run instead of the production one. Test seam
// only (tests restore it with t.Cleanup); nil in production.
var procReaderForTest func() procReader

// afterAcquireForTest, when non-nil, runs after a successful Acquire
// and before the boundary signal check. Test seam only (tests restore
// it with t.Cleanup); nil in production.
var afterAcquireForTest func()

// Test seams for SOH-741 drain/grace interleavings (test-only; tests
// restore them with t.Cleanup; nil in production, where they cost one
// nil check and never change timing):
//
// afterRecordForTest runs in the forwarder after a signal is recorded
// and before the inGrace check, so a test can hold the crossing of a
// pre-grace signal over the grace-start publication.
// beforeForwarderDrainForTest runs in the forwarder's done branch
// before its drain; afterForwarderDrainForTest runs right after that
// drain, before the forwarder exits.
// beforeFinalDrainForTest runs after the forwarder and monitor have
// exited, before the final drain.
var afterRecordForTest func()
var beforeForwarderDrainForTest func()
var afterForwarderDrainForTest func()
var beforeFinalDrainForTest func()

// endOfToleranceDrainForTest, when non-nil, runs in the max-hold
// monitor at the end of the stop grace (SOH-754): once just before
// each expiry drainGrace (foreground and background), where a test
// can hold the monitor while it arranges the queued record, and
// again inside drainGrace when a drain receives a queued record.
// Test seam only (tests restore it with t.Cleanup); nil in
// production.
var endOfToleranceDrainForTest func()

// startWithNice starts cmd with a nice value delta above this process's own,
// at most 19, from its first instant: the child inherits the value of whoever
// forks it. The command never runs through the `nice` program, so its exit
// code stays its own. The system lets no ordinary user lower a nice value
// again, so nothing here tries to. On Linux the value belongs to one thread,
// which ends with the goroutine that locked it; elsewhere it belongs to this
// process, which from then on only waits for the command.
func startWithNice(cmd *exec.Cmd, delta int) error {
	if delta <= 0 {
		return cmd.Start()
	}
	started := make(chan error, 1)
	go func() {
		// Never unlocked: the runtime ends the thread with the goroutine.
		runtime.LockOSThread()
		if own, err := syscall.Getpriority(syscall.PRIO_PROCESS, 0); err == nil {
			_ = syscall.Setpriority(syscall.PRIO_PROCESS, 0, min(niceFromSyscall(runtime.GOOS, own)+delta, 19))
		}
		started <- cmd.Start()
	}()
	return <-started
}

// niceFromSyscall turns what getpriority gives into a nice value: the Linux
// system call answers 20 minus it, from 1 to 40, so as never to be negative.
func niceFromSyscall(goos string, value int) int {
	if goos == "linux" {
		return 20 - value
	}
	return value
}

func prepareChild(cmd *exec.Cmd, hold *Hold, fg bool) {
	if !fg {
		cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	}
	if hold != nil && hold.File != nil {
		cmd.ExtraFiles = []*os.File{hold.File}
	}
}

// foregroundMode decides the run mode once, at start: foreground
// when soho's controlling terminal (/dev/tty) has soho's own process
// group in the foreground; background otherwise (no controlling
// terminal, or soho is a background job). The descriptor is closed
// after the check; a later terminal change does not switch modes.
func foregroundMode() bool {
	f, err := os.OpenFile("/dev/tty", os.O_RDWR, 0)
	if err != nil {
		return false
	}
	defer f.Close()
	fg, err := tcgetpgrpFd(f.Fd())
	return err == nil && fg == syscall.Getpgrp()
}

// forwardToPid signals only the child process itself. In foreground
// mode the child's group is the shell's job group, shared with the
// user and pipeline siblings, so it must never be targeted.
func forwardToPid(pid int, sig os.Signal) {
	if pid <= 1 {
		return
	}
	s, ok := sig.(syscall.Signal)
	if !ok {
		return
	}
	_ = syscall.Kill(pid, s)
}

// forwardToGroup signals only the child's own group (PGID == PID from
// Setpgid). Never -1 or 0. Background mode only.
func forwardToGroup(pid int, sig os.Signal) {
	if pid <= 1 {
		return
	}
	s, ok := sig.(syscall.Signal)
	if !ok {
		return
	}
	_ = syscall.Kill(-pid, s)
}

func ioctlFd(fd uintptr, req uintptr, arg unsafe.Pointer) error {
	_, _, errno := syscall.Syscall(syscall.SYS_IOCTL, fd, req, uintptr(arg))
	if errno != 0 {
		return errno
	}
	return nil
}

func ttyGetPgrpRequest(goos string) uintptr {
	if goos == "linux" {
		return 0x540F // TIOCGPGRP
	}
	return 0x40047477 // TIOCGPGRP (BSD)
}

// tcgetpgrpFd returns the terminal's current foreground process group
// (TIOCGPGRP) for the terminal behind fd.
func tcgetpgrpFd(fd uintptr) (int, error) {
	var g int32
	if err := ioctlFd(fd, ttyGetPgrpRequest(runtime.GOOS), unsafe.Pointer(&g)); err != nil {
		return 0, err
	}
	return int(g), nil
}

func childExitCode(cmd *exec.Cmd, waitErr error) int {
	if waitErr == nil {
		return 0
	}
	if cmd.ProcessState != nil {
		if ws, ok := cmd.ProcessState.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
			return 128 + int(ws.Signal())
		}
		if code := cmd.ProcessState.ExitCode(); code >= 0 {
			return code
		}
	}
	return 125
}
