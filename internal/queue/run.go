package queue

import (
	"context"
	"fmt"
	"io"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/djalmajr/soho/internal/gitenv"
	"github.com/djalmajr/soho/internal/hostpressure"
	"github.com/djalmajr/soho/internal/platform"
)

// QueueUsage is the one-line usage printed (to stderr, exit 2) for every
// malformed `soho queue` invocation; it lists both subcommands.
const QueueUsage = "usage: soho queue run [--priority release|e2e|normal] [--label <text>] [--max-hold <duration>] [--stop] [--lock <name>]... [--alone] [--parallel] [--memory <N>M|G] [--memory-max <N>M|G] [--cores <N>] [--short] [--max-wait <duration>] [--once] [--test] -- <command> [args…] | soho queue status [--json] | soho queue weights [--json] A command started in the background keeps its own process group: bring it to the foreground before its turn if it reads the terminal."

// maxHoldWarnRepeat is how often the over-limit warning repeats while a
// payload still holds the slot. Tests shorten it (restored with cleanup).
var maxHoldWarnRepeat = 15 * time.Minute

// maxHoldStopGrace is the wait between SIGTERM and SIGKILL under
// --stop. Tests shorten it (restored with cleanup).
var maxHoldStopGrace = 10 * time.Second

// RunConfig carries the resolved machine values for one `queue run`:
// Dir empty selects DefaultDir, Slots 0 means no limit, Aging <= 0
// disables aging, Env is the caller's environment (empty selects the
// process environment), and Cwd empty selects the process working
// directory. cli.go builds it from the user configuration file.
type RunConfig struct {
	Dir     string
	Slots   int
	Aging   time.Duration
	MaxHold time.Duration // <= 0 disables unless --max-hold overrides
	// Nice is the queue_nice delta added to the caller's own nice
	// value when the command starts: nil selects the default 10, 0
	// turns it off, and the result is clamped to 19.
	Nice *int
	Env  platform.Env
	Cwd  string
	// Machine checks: 0 disables each; PressureWait 0 turns the
	// whole check off. MachineReader nil reads the real host.
	MaxLoadPerCore   float64
	MinMemoryPercent int
	PressureWait     time.Duration
	MachineReader    func() hostpressure.Machine
	// ReservePercent is the part of the memory and of the cores
	// that stays free for the sessions (0 to 90). StartGap is the
	// minimum time between two starts while a job runs.
	ReservePercent int
	StartGap       time.Duration
	// ProcReader supplies the process-table reading check 3 uses;
	// nil reads the real host.
	ProcReader procReader
	// OnceLookup reports whether argv already passed on this
	// content, printing the `soho once` line to stdout when it
	// did. The caller (the CLI) supplies it over the once
	// package, so this package never imports it; nil disables
	// the --once look-ups. OnceProgram gives the path of this
	// soho program, so a --once run with no pass starts
	// `<program> once -- <command>` through the same child
	// path as any other command; nil or an error makes that
	// run end 125 with one line.
	OnceLookup  func(argv []string, cwd string, env platform.Env, stdout, stderr io.Writer) bool
	OnceProgram func() (string, error)
	// Task reports the caller's current task number, called once when
	// the command enters the line. The caller (the CLI) supplies it
	// over the task store, so this package never imports it; nil or
	// a return of 0 records no task.
	Task func() int64
}

func (c RunConfig) options() Options {
	return Options{Dir: c.Dir, Slots: c.Slots, Aging: c.Aging, MaxHold: c.MaxHold, Env: c.env(),
		MaxLoadPerCore: c.MaxLoadPerCore, MinMemoryPercent: c.MinMemoryPercent,
		PressureWait: c.PressureWait, MachineReader: c.MachineReader,
		ReservePercent: c.ReservePercent, StartGap: c.StartGap, ProcReader: c.ProcReader}
}

func (c RunConfig) env() platform.Env {
	if len(c.Env) == 0 {
		return platform.EnvFromOS()
	}
	return c.Env
}

func (c RunConfig) envList() []string {
	env := c.env()
	keys := make([]string, 0, len(env))
	for k := range env {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := make([]string, 0, len(keys))
	for _, k := range keys {
		out = append(out, k+"="+env[k])
	}
	return out
}

type runRequest struct {
	priority    Priority
	label       string
	argv        []string
	maxHold     time.Duration
	hasMaxHold  bool
	stop        bool
	locks       []string
	alone       bool
	parallel    bool
	memoryBytes int64
	// memoryMaxBytes is --memory-max: the enforced cap (Linux
	// systemd scope). memoryMaxText keeps the flag as written for
	// the over-limit line.
	memoryMaxBytes int64
	memoryMaxText  string
	cores          float64
	short          bool
	maxWait        time.Duration
	hasMaxWait     bool
	once           bool
	test           bool
}

// effectiveMaxHold resolves the per-call --max-hold override over the
// configured limit. It reports a problem when --stop is asked without
// an effective non-zero limit.
func (r runRequest) effectiveMaxHold(configured time.Duration) (time.Duration, string) {
	limit := configured
	if r.hasMaxHold {
		limit = r.maxHold
	}
	if limit < 0 {
		limit = 0
	}
	if r.stop && limit == 0 {
		return 0, "--stop requires a non-zero max hold (set --max-hold or queue_max_hold_minutes)"
	}
	return limit, ""
}

func parseMaxHoldValue(v string) (time.Duration, string) {
	if v == "0" {
		return 0, ""
	}
	d, err := time.ParseDuration(v)
	if err != nil {
		return 0, fmt.Sprintf("invalid --max-hold %q: must be a duration from 1s to 24h, or 0", v)
	}
	if d < time.Second || d > 24*time.Hour {
		return 0, fmt.Sprintf("invalid --max-hold %q: must be a duration from 1s to 24h, or 0", v)
	}
	return d, ""
}

// testMark reports whether the command is a test: --test, --once, or
// this soho itself (`soho`, `soho.exe` or the running program's path)
// with `once` or `validate` as its first argument. Nothing else is
// guessed from the command.
func testMark(req runRequest, opts RunConfig) bool {
	if req.test || req.once {
		return true
	}
	if len(req.argv) < 2 || (req.argv[1] != "once" && req.argv[1] != "validate") {
		return false
	}
	switch filepath.Base(req.argv[0]) {
	case "soho", "soho.exe":
		return true
	}
	if opts.OnceProgram != nil {
		if program, err := opts.OnceProgram(); err == nil && program != "" && filepath.Clean(req.argv[0]) == filepath.Clean(program) {
			return true
		}
	}
	return false
}

func parseMaxWaitValue(v string) (time.Duration, string) {
	d, err := time.ParseDuration(v)
	if err != nil || d < time.Second || d > 24*time.Hour {
		return 0, fmt.Sprintf("invalid --max-wait %q: must be a duration from 1s to 24h", v)
	}
	return d, ""
}

func usageError(stderr io.Writer, problem string) int {
	if problem != "" {
		_, _ = fmt.Fprintf(stderr, "soho queue: %s\n", problem)
	}
	_, _ = fmt.Fprintf(stderr, "soho: %s\n", QueueUsage)
	return 2
}

// parseRunArgs parses what follows `soho queue`: the `run` subcommand,
// its flags and, after `--`, the command. The returned string names the
// problem, or is empty.
func parseRunArgs(args []string) (runRequest, string) {
	if len(args) == 0 {
		return runRequest{}, "a subcommand is required"
	}
	if args[0] == "--help" || args[0] == "-h" {
		return runRequest{}, "help"
	}
	if args[0] != "run" {
		return runRequest{}, fmt.Sprintf("unknown subcommand %q", args[0])
	}
	rest := args[1:]
	priority := PriorityNormal
	label := ""
	var maxHold time.Duration
	hasMaxHold := false
	stop := false
	var locks []string
	alone := false
	parallel := false
	var memoryBytes int64
	var memoryMaxBytes int64
	var memoryMaxText string
	var cores float64
	short := false
	var maxWait time.Duration
	hasMaxWait := false
	once := false
	test := false
	sep := -1
	for i := 0; i < len(rest); i++ {
		arg := rest[i]
		if arg == "--" {
			sep = i
			break
		}
		switch {
		case arg == "--priority" || strings.HasPrefix(arg, "--priority="):
			v := strings.TrimPrefix(arg, "--priority=")
			if arg == "--priority" {
				if i+1 >= len(rest) {
					return runRequest{}, "--priority needs a value"
				}
				i++
				v = rest[i]
			}
			p, err := ParsePriority(v)
			if err != nil {
				return runRequest{}, err.Error()
			}
			priority = p
		case arg == "--label" || strings.HasPrefix(arg, "--label="):
			v := ""
			if arg == "--label" {
				if i+1 >= len(rest) {
					return runRequest{}, "--label needs a value"
				}
				i++
				v = rest[i]
			} else {
				v = strings.TrimPrefix(arg, "--label=")
			}
			label = v
		case arg == "--alone":
			alone = true
		case arg == "--parallel":
			parallel = true
		case arg == "--lock" || strings.HasPrefix(arg, "--lock="):
			v := strings.TrimPrefix(arg, "--lock=")
			if arg == "--lock" {
				if i+1 >= len(rest) {
					return runRequest{}, "--lock needs a value"
				}
				i++
				v = rest[i]
			}
			locks = append(locks, v)
		case arg == "--stop":
			stop = true
		case arg == "--memory" || strings.HasPrefix(arg, "--memory="):
			v := strings.TrimPrefix(arg, "--memory=")
			if arg == "--memory" {
				if i+1 >= len(rest) {
					return runRequest{}, "--memory needs a value"
				}
				i++
				v = rest[i]
			}
			n, problem := parseMemoryValue(v)
			if problem != "" {
				return runRequest{}, problem
			}
			memoryBytes = n
		case arg == "--memory-max" || strings.HasPrefix(arg, "--memory-max="):
			v := strings.TrimPrefix(arg, "--memory-max=")
			if arg == "--memory-max" {
				if i+1 >= len(rest) {
					return runRequest{}, "--memory-max needs a value"
				}
				i++
				v = rest[i]
			}
			n, problem := parseMemoryMaxValue(v)
			if problem != "" {
				return runRequest{}, problem
			}
			memoryMaxBytes = n
			memoryMaxText = v
		case arg == "--cores" || strings.HasPrefix(arg, "--cores="):
			v := strings.TrimPrefix(arg, "--cores=")
			if arg == "--cores" {
				if i+1 >= len(rest) {
					return runRequest{}, "--cores needs a value"
				}
				i++
				v = rest[i]
			}
			n, problem := parseCoresValue(v)
			if problem != "" {
				return runRequest{}, problem
			}
			cores = n
		case arg == "--max-hold" || strings.HasPrefix(arg, "--max-hold="):
			v := strings.TrimPrefix(arg, "--max-hold=")
			if arg == "--max-hold" {
				if i+1 >= len(rest) {
					return runRequest{}, "--max-hold needs a value"
				}
				i++
				v = rest[i]
			}
			d, problem := parseMaxHoldValue(v)
			if problem != "" {
				return runRequest{}, problem
			}
			maxHold = d
			hasMaxHold = true
		case arg == "--short":
			short = true
		case arg == "--once":
			once = true
		case arg == "--test":
			test = true
		case arg == "--max-wait" || strings.HasPrefix(arg, "--max-wait="):
			v := strings.TrimPrefix(arg, "--max-wait=")
			if arg == "--max-wait" {
				if i+1 >= len(rest) {
					return runRequest{}, "--max-wait needs a value"
				}
				i++
				v = rest[i]
			}
			d, problem := parseMaxWaitValue(v)
			if problem != "" {
				return runRequest{}, problem
			}
			maxWait = d
			hasMaxWait = true
		default:
			return runRequest{}, fmt.Sprintf("unknown argument %q", arg)
		}
	}
	if sep < 0 {
		return runRequest{}, "the command must follow a -- argument"
	}
	argv := rest[sep+1:]
	if len(argv) == 0 || argv[0] == "" {
		return runRequest{}, "no command after --"
	}
	if memoryMaxBytes > 0 && memoryBytes > memoryMaxBytes {
		return runRequest{}, "--memory must not be above --memory-max"
	}
	if label == "" {
		label = filepath.Base(argv[0])
	}
	if _, problem := NormalizeLocks(locks); problem != "" {
		return runRequest{}, problem
	}
	if once && len(argv) >= 2 && filepath.Base(argv[0]) == "soho" && argv[1] == "once" {
		return runRequest{}, "--once does not go with a command that is already soho once"
	}
	normalized, _ := NormalizeLocks(locks)
	return runRequest{priority: priority, label: label, argv: append([]string(nil), argv...), maxHold: maxHold, hasMaxHold: hasMaxHold, stop: stop, locks: normalized, alone: alone, parallel: parallel, memoryBytes: memoryBytes, memoryMaxBytes: memoryMaxBytes, memoryMaxText: memoryMaxText, cores: cores, short: short, maxWait: maxWait, hasMaxWait: hasMaxWait, once: once, test: test}, ""
}

// Run executes `soho queue run …` (args are what follows `queue`) and
// returns the exit code the contract assigns: the payload's code, 124
// when --stop ended it past the max hold, 125
// when it cannot start, 128+signal when it is killed by one, 130/143/129
// when SIGINT/SIGTERM/SIGHUP ends a wait, and 2 on usage or an invalid
// machine value surfaced by the caller.
func Run(args []string, opts RunConfig, stdout, stderr io.Writer) int {
	if queueUnsupported {
		_, _ = io.WriteString(stderr, "soho queue: not supported on Windows yet\n")
		return 2
	}
	if len(args) > 0 && args[0] == "weights" {
		return weightsCmd(args, opts, stdout, stderr)
	}
	req, problem := parseRunArgs(args)
	if problem == "help" {
		_, _ = fmt.Fprintf(stdout, "%s\n", QueueUsage)
		return 0
	}
	if problem != "" {
		return usageError(stderr, problem)
	}
	if _, problem := req.effectiveMaxHold(opts.MaxHold); problem != "" {
		return usageError(stderr, problem)
	}
	return runWithQueue(req, opts, stdout, stderr)
}

// pollInterval reads SOHO_QUEUE_POLL_MS: default 2000, invalid values
// fall back to the default, and the result is clamped to 50..60000.
func pollInterval(env platform.Env) time.Duration {
	raw := env.Get("SOHO_QUEUE_POLL_MS")
	if raw == "" {
		return 2000 * time.Millisecond
	}
	ms, err := strconv.Atoi(raw)
	if err != nil {
		return 2000 * time.Millisecond
	}
	if ms < 50 {
		ms = 50
	}
	if ms > 60000 {
		ms = 60000
	}
	return time.Duration(ms) * time.Millisecond
}

// projectOf resolves the ticket's project: the Git top level of cwd
// (bounded), else cwd itself.
func projectOf(cwd string, env []string) string {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", "rev-parse", "--show-toplevel")
	cmd.Dir = cwd
	cmd.Env = gitenv.ScrubList(env)
	out, err := cmd.Output()
	if err != nil {
		return cwd
	}
	top := strings.TrimSpace(string(out))
	if top == "" {
		return cwd
	}
	return top
}

// SanitizeForLine strips control characters from a label or project
// name before it is printed: printed, never executed.
func SanitizeForLine(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, s)
}

// sanitizeForLine is the package-internal spelling of SanitizeForLine.
func sanitizeForLine(s string) string { return SanitizeForLine(s) }

func envWithHeld(base []string) []string {
	out := make([]string, 0, len(base)+1)
	for _, kv := range base {
		if strings.HasPrefix(kv, "SOHO_QUEUE_HELD=") || strings.HasPrefix(kv, TurnEnvVar+"=") {
			continue
		}
		out = append(out, kv)
	}
	return append(out, "SOHO_QUEUE_HELD=1")
}

// defaultNice is queue_nice without a configuration. A variable only for the
// tests: a run inside the test process would lower the priority of all of them.
var defaultNice = 10

// niceDelta is the queue_nice value of the config: nil selects the
// default 10, 0 turns the priority change off, anything else is a
// delta over the caller's own nice value.
func (c RunConfig) niceDelta() int {
	if c.Nice == nil {
		return defaultNice
	}
	if *c.Nice < 0 {
		return 0
	}
	if *c.Nice > 19 {
		return 19
	}
	return *c.Nice
}

func streamWriter(w io.Writer) io.Writer { return w }
