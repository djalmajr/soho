package gate

import (
	"bytes"
	"context"
	"encoding/json"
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
	"time"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/platform"
	queuepkg "github.com/djalmajr/soho/internal/queue"
)

// QueueTaskEnvVar names the environment variable a wait hands the gate
// the task number of the agent whose report it checks, the way the
// gate hands its child SOHO_TURN_FILE. A value that is not a whole
// number above zero counts as no handoff.
const QueueTaskEnvVar = "SOHO_QUEUE_TASK"

// HandedQueueTask reads the task number handed over through
// QueueTaskEnvVar, or 0 when none was handed over.
func HandedQueueTask(env platform.Env) int64 {
	n, err := strconv.ParseInt(strings.TrimSpace(env.Get(QueueTaskEnvVar)), 10, 64)
	if err != nil || n <= 0 {
		return 0
	}
	return n
}

// The gate takes its task number only from the handoff: the CLI
// hands the caller's current task over through QueueTaskEnvVar when
// it starts `soho gate`, and the wait hands the checked agent's
// number over the same way when it starts a Verify: gate. A gate
// started any other way carries no task.

// gateGOOS is the platform the queue branch reads (SOH-540 F4);
// tests swap it to exercise the Windows warning on any host.
var gateGOOS = runtime.GOOS

// gateRunConfig is what one gate run reads before its main command:
// the gate.preflight value (SOH-604), whether the main command takes
// the host-wide queue slot (SOH-540), and the seams tests replace
// (the slot acquisition, the PATH lookup the inferences use, the
// verified held-slot predicate and the wait context). A nil Acquire
// selects the real queue slot; a nil LookPath selects exec.LookPath
// over the caller's PATH; a nil HeldSlot selects the verified fd-3
// check; a nil WaitContext selects a signal-cancellable context.
type gateRunConfig struct {
	Preflight   string
	QueueOn     bool
	Acquire     func(ctx context.Context) (func(), error)
	LookPath    func(string) (string, error)
	HeldSlot    func() bool
	WaitContext func() (context.Context, context.CancelFunc)
}

// waitContext returns the context the queue-slot wait runs under: a
// signal-cancellable one in production, so a SIGINT/SIGTERM while
// waiting cancels Acquire, which removes the ticket (SOH-604 F5).
func (c gateRunConfig) waitContext() (context.Context, context.CancelFunc) {
	if c.WaitContext != nil {
		return c.WaitContext()
	}
	return signal.NotifyContext(context.Background(), interruptSignals()...)
}

// alreadyHeld reports whether this process already holds a verified
// queue slot (SOH-540 F2): SOHO_QUEUE_HELD=1 alone is never proof;
// fd 3 must be a held slot lock of this queue (verifiedHeldSlot,
// the same check `soho queue run` applies). HeldSlot replaces only
// the verified predicate in tests; the environment half still applies.
func (c gateRunConfig) alreadyHeld(workdir string) bool {
	env := platform.EnvFromOS()
	if env.Get("SOHO_QUEUE_HELD") != "1" {
		return false
	}
	if c.HeldSlot != nil {
		return c.HeldSlot()
	}
	opts, err := gateQueueOptions(env)
	if err != nil {
		return false
	}
	return verifiedHeldSlot(opts)
}

// resolveGateConfig reads the gate keys for a run in dir (the gate's
// working directory; empty selects the process working directory)
// from the user, project and session layers, without the defaults
// layer: LoadMetadataConfigFor never materializes the bundled skill,
// and the readers take only the project layer's values.
func resolveGateConfig(dir string) gateRunConfig {
	env := platform.EnvFromOS()
	cwd := dir
	if cwd == "" {
		var err error
		cwd, err = os.Getwd()
		if err != nil {
			return gateRunConfig{}
		}
	}
	ctx := core.LoadMetadataConfigFor(env, cwd, core.UserSelection{})
	return gateRunConfig{
		Preflight: core.GatePreflight(&ctx),
		QueueOn:   core.GateQueueOn(&ctx),
	}
}

// runPreflight runs the preflight for one gate run in workdir (empty
// selects the process working directory) and reports whether the main
// command may start. An explicit gate.preflight runs each command
// directly, argv only and never through a shell, in order; the first
// failure stops the gate with exit 125 in the caller, naming the
// command, its exit code and its first stderr line. Without the key,
// only the two inferences apply; with neither, nothing changes.
func runPreflight(cfg gateRunConfig, workdir string, stderr io.Writer, deadline time.Time, bound time.Duration) bool {
	if strings.TrimSpace(cfg.Preflight) != "" {
		commands, ok := core.ParseGatePreflight(cfg.Preflight)
		if !ok {
			_, _ = fmt.Fprintf(stderr, "soho: gate: preflight: invalid gate.preflight %q\n", cfg.Preflight)
			return false
		}
		for _, argv := range commands {
			if message := runPreflightCommand(argv, workdir, deadline, bound); message != "" {
				_, _ = fmt.Fprintf(stderr, "%s\n", message)
				return false
			}
		}
		return true
	}
	if message := inferredPreflightFailure(workdir, cfg.lookPath()); message != "" {
		_, _ = fmt.Fprintf(stderr, "soho: gate: preflight failed: %s\n", message)
		return false
	}
	return true
}

func (c gateRunConfig) lookPath() func(string) (string, error) {
	if c.LookPath != nil {
		return c.LookPath
	}
	return exec.LookPath
}

const preflightCaptureLimit = 1 << 20

// runPreflightCommand runs one preflight argv directly (no shell)
// under the gate bound's remaining time: a command still running at
// the deadline is killed (CommandContext) and reported by name with
// the timeout (SOH-604 F3). It returns "" on success or the failure
// line naming the command.
func runPreflightCommand(argv []string, workdir string, deadline time.Time, bound time.Duration) string {
	ctx, cancel := context.WithDeadline(context.Background(), deadline)
	defer cancel()
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	if workdir != "" {
		cmd.Dir = workdir
	}
	cmd.Stdin = nil
	var stdout, stderrLimited bytes.Buffer
	cmd.Stdout = &limitedBuffer{buf: &stdout, limit: preflightCaptureLimit}
	cmd.Stderr = &limitedBuffer{buf: &stderrLimited, limit: preflightCaptureLimit}
	err := cmd.Run()
	if err == nil {
		return ""
	}
	name := strings.Join(argv, " ")
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return fmt.Sprintf("soho: gate: preflight failed: %s timed out after %s", name, bound)
	}
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		message := fmt.Sprintf("soho: gate: preflight failed: %s exited %d", name, exitErr.ExitCode())
		if line := firstLine(stderrLimited.String()); line != "" {
			message += ": " + line
		}
		return message
	}
	return fmt.Sprintf("soho: gate: preflight failed: %s could not start: %v", name, err)
}

type limitedBuffer struct {
	buf   *bytes.Buffer
	limit int
}

func (b *limitedBuffer) Write(p []byte) (int, error) {
	n := len(p)
	if room := b.limit - b.buf.Len(); room > 0 {
		if len(p) > room {
			p = p[:room]
		}
		b.buf.Write(p)
	}
	return n, nil
}

func firstLine(text string) string {
	line, _, _ := strings.Cut(text, "\n")
	return strings.TrimSpace(strings.TrimSuffix(line, "\r"))
}

// inferredPreflightFailure is the no-key inference (SOH-604): a
// package.json with a lint script and no node_modules directory next
// to it, or a go.mod with no go on PATH, in workdir itself. It returns
// "" when neither applies.
func inferredPreflightFailure(workdir string, lookPath func(string) (string, error)) string {
	dir := workdir
	if dir == "" {
		wd, err := os.Getwd()
		if err != nil {
			return ""
		}
		dir = wd
	}
	if data, err := os.ReadFile(filepath.Join(dir, "package.json")); err == nil {
		var pkg struct {
			Scripts map[string]string `json:"scripts"`
		}
		if json.Unmarshal(data, &pkg) == nil {
			if _, ok := pkg.Scripts["lint"]; ok {
				nodeModules := filepath.Join(dir, "node_modules")
				if info, err := os.Stat(nodeModules); err != nil || !info.IsDir() {
					return fmt.Sprintf("package.json declares a lint script but %s is missing (inferred); install dependencies before the gate", nodeModules)
				}
			}
		}
	}
	if info, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil && !info.IsDir() {
		if _, err := lookPath("go"); err != nil {
			return "go.mod is present but go is not on PATH (inferred); install Go before the gate"
		}
	}
	return ""
}

// acquireQueueSlot takes the host-wide heavy slot the gate's main
// command runs under when gate.queue=on (SOH-540): the same slot
// `soho queue run` takes, resolved from the user configuration file's
// queue machine keys like buildQueueRunConfig in the CLI, with the
// same machine-wait lines through queuepkg.MachineWaitPrinter. The
// returned release frees it; the caller defers it, so success,
// failure and a signal that ends the supervised run all release.
func acquireQueueSlot(ctx context.Context, workdir string, stderr io.Writer, turnPath string) (func(), error) {
	env := platform.EnvFromOS()
	opts, err := gateQueueOptions(env)
	if err != nil {
		return nil, err
	}
	project := workdir
	if project == "" {
		project, err = os.Getwd()
		if err != nil {
			return nil, err
		}
	}
	return waitForSlot(ctx, opts, project, 2*time.Second, stderr, turnPath, HandedQueueTask(env))
}

// waitForSlot queues one ticket of the gate and waits for its turn, with the
// waiting lines on stderr. When turnPath is set it writes `waiting` on the
// first unsuccessful round and `running` once the slot is held, so a wait
// watching the gate sees the queue wait like a child queue run's.
func waitForSlot(ctx context.Context, opts queuepkg.Options, project string, poll time.Duration, stderr io.Writer, turnPath string, task int64) (func(), error) {
	// gate.queue=on enqueues with the repository and worktree of
	// its folder and no lock names, with the weight of the same
	// path `soho queue run` uses. A gate is a test: its ticket
	// always carries the test mark, and the task of its caller.
	repo, worktree := queuepkg.ResolveIdentity(project)
	dir := opts.Dir
	if dir == "" {
		d, err := queuepkg.DefaultDir(opts.Env)
		if err == nil {
			dir = d
		}
	}
	weightMem, weightCores, memGuess, coresGuess := queuepkg.WeightForCwdWithGuesses(dir, project, "gate", 0, 0)
	ticket, err := queuepkg.EnqueueWith(opts, queuepkg.PriorityNormal, "gate", project, queuepkg.EnqueueSpec{
		Repo: repo, Worktree: worktree,
		WeightMemoryBytes: weightMem, WeightCores: weightCores,
		WeightMemoryGuess: memGuess, WeightCoresGuess: coresGuess,
		Task: task, Test: true,
	})
	if err != nil {
		return nil, err
	}
	printer := queuepkg.NewMachineWaitPrinter("soho: gate: ")
	wroteWaiting, warned := false, false
	writeTurn := func(state queuepkg.TurnState) {
		if turnPath == "" {
			return
		}
		if err := queuepkg.WriteTurnFile(turnPath, state, time.Now()); err != nil && !warned {
			warned = true
			_, _ = fmt.Fprintf(stderr, "soho: gate: warning: cannot write turn file %s: %v\n", turnPath, err)
		}
	}
	hold, err := queuepkg.Acquire(ctx, opts, ticket, poll, func(pos queuepkg.Position) {
		if !wroteWaiting {
			wroteWaiting = true
			writeTurn(queuepkg.TurnWaiting)
		}
		_ = printer.OnWait(stderr, pos)
	})
	if err != nil {
		return nil, err
	}
	writeTurn(queuepkg.TurnRunning)
	printer.Exceeded(stderr, hold, opts.PressureWait)
	return func() { _ = hold.Release() }, nil
}

// gateQueueOptions resolves queue.Options from the user configuration
// file alone, with the queue machine defaults (queue_dir empty,
// queue_slots 0, queue_aging_minutes 60, queue_max_hold_minutes 60,
// queue_max_load_per_core 1.5, queue_min_memory_percent 10,
// queue_pressure_wait_minutes 5, queue_reserve_percent 20,
// queue_start_gap_seconds 30) and the same validation and ~
// expansion `soho queue run` applies.
func gateQueueOptions(env platform.Env) (queuepkg.Options, error) {
	file := core.EffectiveUserConfigFile(platform.Current(), env, core.UserSelection{})
	pairs, err := core.ReadConfigFilePairs(file)
	if err != nil && !os.IsNotExist(err) {
		return queuepkg.Options{}, fmt.Errorf("queue: cannot read user configuration: %v", err)
	}
	values := map[string]string{
		"queue_dir":                   "",
		"queue_slots":                 "0",
		"queue_aging_minutes":         "60",
		"queue_max_hold_minutes":      "60",
		"queue_max_load_per_core":     "1.5",
		"queue_min_memory_percent":    "10",
		"queue_pressure_wait_minutes": "5",
		"queue_reserve_percent":       "20",
		"queue_start_gap_seconds":     "30",
	}
	seen := map[string]bool{}
	for _, pair := range pairs {
		if _, known := values[pair.Key]; known {
			values[pair.Key] = pair.Value
			seen[pair.Key] = true
		}
	}
	for key := range values {
		if seen[key] && !core.ConfigValueOk(key, values[key], nil, "") {
			return queuepkg.Options{}, fmt.Errorf("queue: invalid %s %q", key, values[key])
		}
	}
	dir := values["queue_dir"]
	if dir == "~" {
		dir = core.SelectedHomeDir(platform.Current(), env, core.UserSelection{})
	} else if rest, ok := strings.CutPrefix(dir, "~/"); ok {
		dir = filepath.Join(core.SelectedHomeDir(platform.Current(), env, core.UserSelection{}), filepath.FromSlash(rest))
	} else if rest, ok := strings.CutPrefix(dir, `~\`); ok {
		dir = filepath.Join(core.SelectedHomeDir(platform.Current(), env, core.UserSelection{}), filepath.FromSlash(strings.ReplaceAll(rest, `\`, "/")))
	}
	slots, _ := strconv.Atoi(values["queue_slots"])
	agingMin, _ := strconv.Atoi(values["queue_aging_minutes"])
	maxHoldMin, _ := strconv.Atoi(values["queue_max_hold_minutes"])
	maxLoad, _ := strconv.ParseFloat(values["queue_max_load_per_core"], 64)
	minMem, _ := strconv.Atoi(values["queue_min_memory_percent"])
	pressureMin, _ := strconv.Atoi(values["queue_pressure_wait_minutes"])
	reserve, _ := strconv.Atoi(values["queue_reserve_percent"])
	startGap, _ := strconv.Atoi(values["queue_start_gap_seconds"])
	return queuepkg.Options{
		Dir:              dir,
		Slots:            slots,
		Aging:            time.Duration(agingMin) * time.Minute,
		MaxHold:          time.Duration(maxHoldMin) * time.Minute,
		Env:              env,
		MaxLoadPerCore:   maxLoad,
		MinMemoryPercent: minMem,
		PressureWait:     time.Duration(pressureMin) * time.Minute,
		ReservePercent:   reserve,
		StartGap:         time.Duration(startGap) * time.Second,
	}, nil
}
