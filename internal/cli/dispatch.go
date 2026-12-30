package cli

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/djalmajr/soho/internal/agentexec"
	"github.com/djalmajr/soho/internal/backend"
	"github.com/djalmajr/soho/internal/collaboration"
	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/dispatch"
	"github.com/djalmajr/soho/internal/gittree"
	"github.com/djalmajr/soho/internal/hcbackend"
	"github.com/djalmajr/soho/internal/herdr"
	"github.com/djalmajr/soho/internal/jsonjs"
	"github.com/djalmajr/soho/internal/kinds"
	"github.com/djalmajr/soho/internal/launchprofile"
	"github.com/djalmajr/soho/internal/ompevents"
	"github.com/djalmajr/soho/internal/opencodestate"
	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/provider"
	"github.com/djalmajr/soho/internal/queue"
	"github.com/djalmajr/soho/internal/rounds"
	"github.com/djalmajr/soho/internal/spawn"
	"github.com/djalmajr/soho/internal/spawn/codexhooks"
	"github.com/djalmajr/soho/internal/startup"
	"github.com/djalmajr/soho/internal/stats"
	"github.com/djalmajr/soho/internal/taskreport"
	"github.com/djalmajr/soho/internal/tasks"
	"github.com/djalmajr/soho/internal/text"
	"github.com/djalmajr/soho/internal/transcript"
	"github.com/djalmajr/soho/internal/transport"
	waitpkg "github.com/djalmajr/soho/internal/wait"
	"github.com/djalmajr/soho/internal/worktask"
)

var dispatchWaitFiles = []string{"size", "screen", "since", "settled-at", "blocked", "approvals", "quota", "provider", "provider-cause", "capacity-retries", "capacity-at", "question", "stuck-hash", "stuck-since", "stuck-warned", "activity-at", "probe-at", "not-received", "queued", "enter-retry", "approve-screen", "auto-block-until", "blocked-announced"}

// dispatchWaitFor is the blocking dispatch's foreground settlement. The
// default is the matcher-aware wait, so the same read-only behavior guard
// advisory runs there as in `soho wait`; the signature stays the seam tests
// replace.
var dispatchWaitFor = func(agents []string, sd string, ctx *core.Config, env platform.Env, timeoutMs float64, anyDone bool, cwd string) int {
	return waitpkg.WaitForWithGuardOrigin(agents, sd, ctx, env, timeoutMs, anyDone, cwd, snapshotOriginMatchesContext)
}

// dispatchPromptBudgets reads the two existing prompt budgets once. Their sum
// plus a fixed margin is the --no-wait ceiling: every wait after the optional
// compact step shares it, while each wait keeps its own configured budget.
// An invalid settle keeps the code's 20 s default; an invalid check disables
// that budget, as the pre-send probe already does.
func dispatchPromptBudgets(ctx *core.Config, env platform.Env) (settleSecs, checkSecs int) {
	settleSecs = 20
	if raw, err := strconv.Atoi(core.Cfg(ctx, "prompt_settle_seconds", "20", env)); err == nil {
		settleSecs = raw
	}
	if raw, err := strconv.Atoi(core.Cfg(ctx, "prompt_check_seconds", "15", env)); err == nil {
		checkSecs = raw
	}
	return settleSecs, checkSecs
}

// dispatchCeilingMargin is the fixed room inside the shared ceiling for the
// reads, lint and sends before a wait, so that pre-wait work never shaves a
// wait's configured budget. Tests set it to zero to reach a send boundary
// without holding a fixture for ten seconds.
var dispatchCeilingMargin = 10 * time.Second

// dispatchCeilingNow is the clock of the shared --no-wait ceiling only.
// Production keeps real time; a fixture can replace it so the ceiling
// advances at fake transport milestones without sleeping.
var dispatchCeilingNow = time.Now

// dispatchWaitBudget is the shared wall-clock ceiling of one --no-wait
// dispatch. It uses dispatchCeilingNow (time.Now in production), not
// platform.Now: the bound is a real limit on how long the orchestrator's
// prompt stays blocked, while the individual wait windows keep their existing
// clocks. A budget of zero forbids waiting but does not interrupt a state that
// needs no wait at all.
type dispatchWaitBudget struct {
	start       time.Time
	deadline    time.Time
	total       time.Duration
	agent       string
	env         platform.Env
	softPrinted bool
}

func newDispatchWaitBudget(settleSecs, checkSecs int, agent string, env platform.Env) *dispatchWaitBudget {
	total := time.Duration(max(settleSecs, 0)+max(checkSecs, 0))*time.Second + dispatchCeilingMargin
	now := dispatchCeilingNow()
	return &dispatchWaitBudget{start: now, deadline: now.Add(total), total: total, agent: agent, env: env}
}

// abort fires once the shared ceiling is reached. The phase and code come
// from the wait that reached it: 10 when nothing was submitted, 15 when a
// prompt went out but receipt could not be proved.
func (b *dispatchWaitBudget) abort(phase string, code int) {
	if b == nil || dispatchCeilingNow().Before(b.deadline) {
		return
	}
	panic(&dispatchCeilingHit{phase: phase, code: code, ceiling: b.total})
}

// dispatchLifecycleUnlocked is a test seam fired immediately after the
// worker lifecycle lock is released for a dispatch, with the state dir and
// agent. Production leaves it nil.
var dispatchLifecycleUnlocked func(sd, agent string)

// ompRecoveryBindingProbe is a test seam fired immediately before the
// first-use recovery binding read, so a fixture can move the shared clock
// past the deadline while that read runs. Production leaves it nil.
var ompRecoveryBindingProbe func()

// dispatchWaitWindow carries whether the shared ceiling, rather than the
// wait's own budget, is the binding limit. Only a wait whose own deadline is
// later than the ceiling is bounded; when both deadlines coincide the wait's
// ordinary result stands, so an arrival window that simply expired still
// returns the existing not-received result.
type dispatchWaitWindow struct {
	duration time.Duration
	bounded  bool
	budget   *dispatchWaitBudget
	phase    string
	code     int
}

func (b *dispatchWaitBudget) window(duration time.Duration, phase string, code int) dispatchWaitWindow {
	w := dispatchWaitWindow{duration: duration, budget: b, phase: phase, code: code}
	if b == nil || duration <= 0 {
		return w
	}
	// The wait keeps its own deadline; only the guard is shared. Shortening
	// the window itself would move a fake-clock test's deadline without
	// moving the clock the wait reads.
	w.bounded = duration > b.deadline.Sub(dispatchCeilingNow())
	return w
}

// remaining is the wall-clock room the shared ceiling still leaves, used to
// bound a late verification probe inside the delivery budget. A nil budget
// (no shared ceiling in play) reports the full duration, never negative.
func (b *dispatchWaitBudget) remaining() time.Duration {
	if b == nil {
		return time.Hour * 24
	}
	if rest := b.deadline.Sub(dispatchCeilingNow()); rest > 0 {
		return rest
	}
	return 0
}

// abort returns true when a code-15 wait reached the shared ceiling and the
// caller should stop with its ordinary not-received result. A code-10 hit
// panics instead: nothing was submitted and no further worker write is safe.
func (w dispatchWaitWindow) abort() bool {
	if !w.bounded || w.budget == nil {
		return false
	}
	if w.code == 15 {
		return w.budget.softHit(w.phase)
	}
	w.budget.abort(w.phase, w.code)
	return false
}

// softHit reports a reached ceiling in a wait whose ordinary outcome is
// already exit 15. The wait prints the required line once, then returns its
// normal not-received result, so the JSON and the reason for the uncertainty
// are not lost.
func (b *dispatchWaitBudget) softHit(phase string) bool {
	if b == nil || dispatchCeilingNow().Before(b.deadline) {
		return false
	}
	if !b.softPrinted {
		fmt.Fprintf(platform.Stderr, "soho: dispatch: --no-wait gave up after %s s waiting for %s; inspect with: %s\n", dispatchCeilingSeconds(b.total), phase, dispatchInspectCommand(b.agent, b.env))
		b.softPrinted = true
	}
	return true
}

// dispatchCeilingHit is recovered by the dispatch command itself, which
// restores an unsubmitted task and prints the one required stderr line.
type dispatchCeilingHit struct {
	phase   string
	code    int
	ceiling time.Duration
}

// dispatchInspectCommand is the existing read-only inspect pair for the
// transport in use; it always names the dispatched worker.
func dispatchInspectCommand(agent string, env platform.Env) string {
	if env.Get("SOHO_TRANSPORT") == "hc" {
		return "hc get " + agent + " && hc read " + agent
	}
	return "herdr agent get " + agent + " && herdr agent read " + agent
}

func dispatchCeilingSeconds(total time.Duration) string {
	return strconv.FormatFloat(total.Seconds(), 'f', -1, 64)
}

// dispatchFirstResendPolls is how many one-second pauses a first dispatch
// waits for the worker to be idle with an empty composer before it gives up
// on resending a refused prompt (SOH-409).
const dispatchFirstResendPolls = 10

// dispatchFirstResendPause is that one-second pause; tests replace it.
var dispatchFirstResendPause = func() { time.Sleep(time.Second) }
var writeDispatchSidecar = dispatch.WriteSidecar
var dispatchCodexSupportsNoDaemon = spawn.CodexSupportsNoDaemon
var workerLifecycleLock = core.LockWorkerLifecycle

func cmdDispatch(argv []string, ctx *core.Config, env platform.Env, cwd string) int {
	return cmdDispatchWithWake(argv, ctx, env, cwd)
}

type dispatchOptions struct {
	noResend bool
	// firstSend is the report of the closed task whose brief this dispatch
	// sends again (reopen --redispatch).
	firstSend string
}

// reviewGuardRecheckProbe is the send-boundary re-probe seam of the review
// worktree guard: production re-runs the finding's probes bounded by the
// caller's remaining --no-wait window, and a test can replace it to move
// the declared worktree during a wait deterministically. within follows
// ReviewWorktreeFinding.RecheckWithin: 0 keeps the default probe bound,
// > 0 caps each probe, < 0 skips them (unknown, never equal).
var reviewGuardRecheckProbe = func(f dispatch.ReviewWorktreeFinding, env platform.Env, within time.Duration) (string, string) {
	return f.RecheckWithin(env, within)
}

// reviewGuardProbeWindow maps the shared --no-wait ceiling onto a recheck:
// no ceiling keeps the default probe bound (0), a live deadline caps the
// probes to the remaining time, and an expired one skips them (-1) because
// the caller's ceiling.abort answers an expired ceiling with the shared
// exit. This bounds the guard's own Git work by the existing deadline
// without moving any configured default.
func reviewGuardProbeWindow(b *dispatchWaitBudget) time.Duration {
	if b == nil {
		return 0
	}
	left := b.deadline.Sub(dispatchCeilingNow())
	if left <= 0 {
		return -1
	}
	return left
}

func cmdDispatchWithOptions(argv []string, ctx *core.Config, env platform.Env, cwd string, behavior dispatchOptions) (code int) {
	// SOH-703: a pre-send refusal (an *platform.ExitError with code 2
	// panicking before the task report pointer is published) leaves a
	// record wait can name, instead of vanishing so a later wait settles
	// on the worker's previous report. The handler re-panics the same
	// value, so the exit code and the original message are unchanged.
	// It records only once the agent and the state dir are both resolved:
	// an unknown option panicking before the agent is parsed (or before
	// the state dir resolves) records nothing. Registered first, so it
	// runs last, after the lifecycle lock and any --no-wait recovery.
	var refusedAgent, refusedSD, refusedBrief string
	published := false
	defer func() {
		value := recover()
		if value == nil {
			return
		}
		exitErr, ok := value.(*platform.ExitError)
		if !ok || exitErr.Code != 2 || published || refusedAgent == "" || refusedSD == "" {
			panic(value)
		}
		priorCurrent := ""
		if pointer := taskreport.ReadTaskReportPointer(refusedSD, refusedAgent); pointer != nil {
			if current, ok := pointer.Get("current"); ok {
				if text, ok := current.(string); ok {
					priorCurrent = text
				}
			}
		}
		// SOH-703 correction (F1): record only — no extra stderr line, so
		// every refusal stays byte-identical to the baseline.
		_ = dispatch.RecordRefusal(refusedSD, refusedAgent, refusedBrief, exitErr.Msg, priorCurrent, platform.Now())
		panic(value)
	}()
	// The agent and the brief are the first two arguments that are neither
	// an option nor an option's value, so options may come before them.
	// --cwd is refused below, but its value is still skipped here so the
	// refusal names spawn instead of an unexpected argument.
	var positional, options []string
	for i := 0; i < len(argv); i++ {
		a := argv[i]
		switch {
		case a == "--role" || a == "--timeout" || a == "--cwd" || a == "--format" || a == "--task":
			options = append(options, a)
			if i+1 < len(argv) {
				i++
				options = append(options, argv[i])
			}
		case len(a) > 1 && strings.HasPrefix(a, "-"):
			if !containsWord("--no-wait --amend --compact --resend --queue --when-idle --allow-full-context", a) {
				core.DieFriction("dispatch: unknown option "+a, 2, frictionLogPath, "dispatch")
			}
			options = append(options, a)
		default:
			positional = append(positional, a)
		}
	}
	if len(positional) < 1 || positional[0] == "" {
		fmt.Fprintln(platform.Stderr, "soho: 1: agent")
		return 1
	}
	if len(positional) < 2 || positional[1] == "" {
		fmt.Fprintln(platform.Stderr, "soho: 2: brief.md")
		return 1
	}
	if len(positional) > 2 {
		core.DieFriction("dispatch: unexpected argument "+positional[2]+" (usage: dispatch <agent> <brief.md> [options])", 2, frictionLogPath, "dispatch")
	}
	agent, brief := positional[0], positional[1]
	refusedAgent, refusedBrief = agent, brief
	role, timeoutRaw := "", ""
	// SOH-769: the run's output state — one writer for every dispatch
	// stdout JSON line, built at flag parse and handed only to the emit
	// seams. The zero value is the detailed default.
	var writer dispatchWriter
	noWait, amend, compact, resend, queue, allowFullContext := false, false, false, false, false, false
	whenIdle := false
	timeoutGiven := false
	var dispatchTaskID int64
	dispatchTaskGiven := false
	argv = options
	for i := 0; i < len(argv); i++ {
		a := argv[i]
		switch a {
		case "--role", "--timeout", "--format", "--task":
			if i+1 >= len(argv) {
				core.DieFriction("dispatch: "+a+" expects a value", 2, frictionLogPath, "dispatch")
			}
			i++
			v := argv[i]
			switch a {
			case "--task":
				// Parsed before any store is opened: a number that
				// is not positive is wrong use, with nothing taken.
				n, ok := parseTaskNumber(v)
				if !ok {
					core.DieFriction(fmt.Sprintf("dispatch: --task: %q is not a positive task number", v), 2, frictionLogPath, "dispatch")
				}
				dispatchTaskID, dispatchTaskGiven = n, true
			case "--format":
				// SOH-769: parsed once, before any effect: an invalid value
				// exits 2 here, with no task file and no send.
				writer = newDispatchWriter(v)
			case "--role":
				role = v
			case "--timeout":
				timeoutRaw = v
				timeoutGiven = true
				if _, ok := core.ParseTimeoutMS(v); !ok {
					core.DieFriction(fmt.Sprintf("dispatch: --timeout expects milliseconds or a duration such as 90s, 30m or 2h, got '%s'", v), 2, frictionLogPath, "dispatch")
				}
				// run forwards its --timeout here, so this is the single warning
				// site: a unit names the intent, so only a unitless integer warns.
				if core.IsPlainTimeoutMS(v) {
					core.WarnShortTimeout("dispatch", frictionLogPath, int64(parseTimeout(v)))
				}
			}
		case "--allow-full-context":
			allowFullContext = true
		case "--no-wait":
			noWait = true
		case "--amend":
			amend = true
		case "--compact":
			compact = true
		case "--resend":
			resend = true
		case "--queue":
			queue = true
		case "--when-idle":
			whenIdle = true
		case "--cwd":
			// dispatch never opens a worker: its cwd is fixed when spawn opens it.
			core.DieFriction("dispatch: unknown option --cwd (the worker's directory is set when it is opened: spawn <role> --cwd <dir>, then dispatch to it)", 2, frictionLogPath, "dispatch")
		default:
			core.DieFriction("dispatch: unknown option "+a, 2, frictionLogPath, "dispatch")
		}
	}
	if whenIdle && (amend || queue) {
		other := "--queue"
		if amend {
			other = "--amend"
		}
		core.DieFriction("dispatch: --when-idle cannot be combined with "+other, 2, frictionLogPath, "dispatch")
	}
	// An amendment goes on in the task the worker holds; a handover by
	// number takes the task for the worker itself after the waits. The
	// two never combine, and the refusal comes before any take or send.
	if dispatchTaskGiven && amend {
		core.DieFriction("dispatch: --task cannot be combined with --amend", 2, frictionLogPath, "dispatch")
	}
	// Run has already made a read-only state probe. Its friction log is set
	// only for an existing state directory, so use that result without
	// resolving the command's state path before the baseline position.
	stateDirExists := frictionLogPath != ""
	if stateDirExists {
		// A worker released without --close comes back before anything below
		// reads its roster row. An amendment has no open task to amend, and a
		// missing brief is refused below with the worker still released.
		if info, err := os.Stat(brief); !amend && err == nil && info.Mode().IsRegular() {
			if overCap := spawn.AdoptReleasedWorker("dispatch", "nothing was sent", newDispatchServices(env), core.StateDirPath(ctx, env, cwd), agent, ctx, env, cwd); overCap != "" {
				core.Warn(overCap, frictionLogPath, "dispatch")
			}
		}
		dispatchLiveRunPreflight(agent, brief, ctx, env, cwd)
	}
	// One shared ceiling for every --no-wait wait. The deferred recovery
	// prints the required stderr line, sets the exit code and restores an
	// unsubmitted task so a busy worker keeps its previous brief. The defer
	// itself registers below, after the lifecycle lock, so the restore runs
	// under that lock (GitHub #62 review F1).
	settleSecs, checkSecs := dispatchPromptBudgets(ctx, env)
	var ceiling *dispatchWaitBudget
	var ceilingSD, ceilingLastPath string
	var ceilingLastData []byte
	var ceilingPrior *jsonjs.Object
	var ceilingSnap []byte
	var ceilingClaimed, ceilingSubmitted bool
	if noWait {
		ceiling = newDispatchWaitBudget(settleSecs, checkSecs, agent, env)
	}
	explicitRole := role != ""
	if st, err := os.Stat(brief); err != nil || !st.Mode().IsRegular() {
		if strings.Contains(brief, "\n") || strings.HasPrefix(brief, "# ") {
			core.DieFriction("brief not found: the argument looks like the brief's text, not its path; pass the path of the brief file", 2, frictionLogPath, "dispatch")
		}
		core.DieFriction("brief not found: "+brief, 2, frictionLogPath, "dispatch")
	}
	// Resolve the native command before any compact step, task state,
	// collaboration cleanup or interaction with the worker.
	platform.LauncherPath(env)
	stateEnv := env
	if !stateDirExists {
		stateEnv = env.Clone()
		stateEnv["SOHO_NOWRITE"] = "1"
	}
	sd := core.StateDirPath(ctx, stateEnv, cwd)
	refusedSD = sd
	ceilingSD = sd
	if _, err := os.Stat(sd); os.IsNotExist(err) {
		message := fmt.Sprintf("agent '%s' is not in the roster (state dir: %s)", agent, sd)
		message += "; " + releaseCwdRule(cwd)
		core.DieFriction(message, 3, frictionLogPath, "dispatch")
	}
	unlockLifecycle := func() {}
	if env.Get("SOHO_TRANSPORT") == "hc" {
		unlock, err := workerLifecycleLock(sd, agent)
		if err != nil {
			core.DieFriction("dispatch: "+err.Error(), 4, frictionLogPath, "dispatch")
		}
		released := false
		unlockLifecycle = func() {
			if released {
				return
			}
			released = true
			unlock()
			// Test seam: fires right after the lifecycle lock is released,
			// so a fixture can prove what a successor sees at that moment.
			if dispatchLifecycleUnlocked != nil {
				dispatchLifecycleUnlocked(sd, agent)
			}
		}
		defer unlockLifecycle()
	}
	// A --task dispatch takes the task for the worker after the waits
	// for the worker and before anything is published or sent. If this
	// dispatch took it and no handover was attempted (the pointer was
	// restored, or the dispatch ended before the send), a task that
	// was free goes back to To do and one @orchestrator held goes
	// back to @orchestrator. This defer is registered before
	// beginWorkerTask's, so it runs after it: a Begin attempted on a
	// published pointer keeps the task, whatever the send proved.
	var dispatchTaskTaken bool
	var dispatchTaskWasHeld bool
	var dispatchTaskBeginAttempted bool
	var dispatchTaskClaim tasks.Claim
	defer func() {
		if !dispatchTaskTaken || dispatchTaskBeginAttempted {
			return
		}
		store, err := tasks.Open(context.Background(), env, version)
		if err != nil {
			return
		}
		if dispatchTaskWasHeld {
			_, _ = store.Reassign(context.Background(), dispatchTaskClaim, tasks.Orchestrator, worktask.Lease)
		} else {
			_ = store.GiveBack(context.Background(), dispatchTaskClaim)
		}
		_ = store.Close()
	}()
	// The worker task follows the task pointer: on every way out, also an
	// uncertain send or a refusal after it, the task begins when the pointer
	// names the report of this dispatch. A send that is proved refused before
	// it wrote begins none. It is registered before the ceiling
	// handler below, so it runs after that handler restored the pointer of a
	// send that never went out, and while the lifecycle lock is still held.
	beginWorkerTask := func() {}
	defer func() { beginWorkerTask() }()
	if noWait {
		// GitHub #62 review F1: registered after the lifecycle-unlock defer
		// so panic unwinding runs it first: an expiry that claimed task
		// state restores the previous pointer and last-report file while
		// the same lifecycle lock is still held, before a successor
		// dispatch, release or reopen can take the lock and publish.
		defer func() {
			value := recover()
			hit, ok := value.(*dispatchCeilingHit)
			if !ok {
				if value != nil {
					panic(value)
				}
				return
			}
			if hit.code == 10 && ceilingClaimed && !ceilingSubmitted {
				_ = restoreTaskDispatch(ceilingSD, agent, ceilingLastPath, ceilingLastData, ceilingPrior, ceilingSnap)
			}
			fmt.Fprintf(platform.Stderr, "soho: dispatch: --no-wait gave up after %s s waiting for %s; inspect with: %s\n", dispatchCeilingSeconds(hit.ceiling), hit.phase, dispatchInspectCommand(agent, env))
			code = hit.code
		}()
	}
	line := core.RosterLine(sd, agent)
	if line == "" {
		message := fmt.Sprintf("agent '%s' is not in this skill's roster (spawn it first, or pass a name you spawned)", agent)
		if replacement := core.RosterRenameHint(sd, agent); replacement != "" {
			message += fmt.Sprintf("; renamed to '%s'; use the current name for dispatch", replacement)
		}
		message += waitpkg.RosterRefusalHint(agent, ctx, env, cwd)
		message += "; " + releaseCwdRule(cwd)
		core.DieFriction(message, 3, frictionLogPath, "dispatch")
	}
	rosterFields := strings.Split(line, "\t")
	if len(rosterFields) > 6 && waitpkg.WorkerCwdGone(rosterFields[6]) {
		core.DieFriction(fmt.Sprintf("dispatch: '%s' runs in %s, which no longer exists; nothing was sent. Release it with --close and spawn it again in an existing directory", agent, rosterFields[6]), 4, frictionLogPath, "dispatch")
	}
	// SOH-560: the worker's own roster row is the only source of the jail
	// opt-in — never the brief, a previous pointer or an optional input.
	// The read runs here, before the amend pre-check, the scratch decision,
	// the report paths and any task, sidecar or pointer write: a malformed
	// stored choice refuses the dispatch with the worker untouched and
	// nothing sent, a row without the column behaves exactly as before the
	// column existed, and an explicit jailed row sends its report only to
	// the private directory its spawn staged below this registry (the
	// target is decided with the report paths below, before the suffix).
	jailOptIn, jailErr := spawn.RosterAIJail(rosterFields)
	if jailErr != nil {
		core.DieFriction(fmt.Sprintf("dispatch: the stored --ai-jail choice on '%s' is malformed; nothing was sent (release it with --close and spawn it again)", agent), 2, frictionLogPath, "dispatch")
	}
	if amend {
		if _, err := os.Stat(filepath.Join(sd, "last-report-"+agent)); err != nil {
			core.DieFriction(fmt.Sprintf("dispatch: --amend needs an earlier dispatch to '%s' (nothing to amend)", agent), 2, frictionLogPath, "dispatch")
		}
		// A retired pointer (release, reopen, fresh spawn) has no open task:
		// its last task ended with the instance that ran it.
		if ptr := taskreport.ReadTaskReportPointer(sd, agent); ptr != nil {
			if cur, ok := ptr.Get("current"); ok && cur == "" {
				core.DieFriction(fmt.Sprintf("dispatch: --amend needs an open task on '%s'; its last task was retired with the worker that ran it (nothing to amend)", agent), 2, frictionLogPath, "dispatch")
			}
		}
	}
	// A --task that cannot be handed over ends the dispatch here, before any
	// wait for the worker. This is the one place a database can stop a
	// dispatch, because the user named the task by its number.
	if dispatchTaskGiven {
		checkDispatchTask(env, cwd, sd, dispatchTaskID)
	}
	cols := strings.Split(line, "\t")
	at := func(i int) string {
		if i < len(cols) {
			return cols[i]
		}
		return ""
	}
	if role == "" && amend {
		role = openDispatchRole(sd, agent)
	}
	if role == "" {
		role = at(3)
	}
	// SOH-559: the one shared legacy-name resolution runs after every role
	// source has settled (--role, an amend's recorded task role, or the
	// worker's persisted roster role) and before the first consumer of the
	// role: a retired name continues as the canonical role, so the guards,
	// the timeout, the composed prompt and the recorded task role all use
	// the canonical path while the roster row itself keeps its historical
	// value. A retired name carrying a role.<name>.* pin keeps its name
	// here so the shared admission below refuses with the migration hint
	// before any send. The operator sees the resolution once on stderr, and
	// only when the command reaches its return path (a refusal is a panic
	// and prints its own message).
	resolvedAlias := ""
	if rr := core.ResolveLegacyRoleName(ctx, env, cwd, role); !rr.Refuses() {
		role, resolvedAlias = rr.Role, rr.Alias
	}
	if resolvedAlias != "" {
		defer func() {
			if value := recover(); value != nil {
				panic(value)
			}
			fmt.Fprintf(platform.Stderr, "soho: dispatch: role alias '%s' resolved to role '%s'\n", resolvedAlias, role)
		}()
	}
	active, stateErr := (collaboration.Store{StateDir: sd}).ActiveFor(at(1))
	if stateErr != nil {
		core.DieFriction("dispatch: collaboration state is unreadable: "+stateErr.Error(), 4, frictionLogPath, "dispatch")
	}
	if active != nil {
		if env.Get("HERDR_WORKSPACE_ID") == "" {
			env = env.Clone()
			env["HERDR_WORKSPACE_ID"] = core.WorkspaceID(ctx, env, cwd)
		}
		member, _ := active.Member(at(1))
		body, readErr := os.ReadFile(brief)
		if amend || role != member.Role || active.Phase != collaboration.Preparing || readErr != nil || collaboration.Hash(body) != active.BriefHash {
			core.DieFriction("dispatch: active collaboration "+active.ID+" keeps its contract and participant roles; stop and finalize it before another dispatch", 10, frictionLogPath, "dispatch")
		}
		if err := collaboration.CheckParticipants(*active, sd, env); err != nil {
			core.DieFriction("dispatch: "+err.Error(), 4, frictionLogPath, "dispatch")
		}
	}
	// SOH-559: a known role outside every effective lane is refused here,
	// after the target and the requested role resolve (roster, --role or the
	// amend's recorded task role) and before the first transport call, task
	// state write or prompt input.
	refuseLanelessDispatchRole(agent, at(2), role, at(3), explicitRole, noWait, ctx, env, cwd, writer)
	// One transport per dispatch: the herdr backend is built after the
	// collaboration env clone above, so every herdr call sees the same env
	// the adapter calls used to receive.
	svc := newDispatchServices(env)
	kind := at(2)
	// A retired worker kind is refused before the first transport call, task
	// state write or report pointer: the pane, the roster row and the open
	// task keep their exact state, so the operator can release or reopen the
	// worker afterwards. A --no-wait consumer reads the machine-readable
	// cause in the existing error vocabulary.
	if retired := agentexec.RetiredKind(kind); retired != "" {
		message := fmt.Sprintf("dispatch: '%s': %s; nothing was sent", agent, agentexec.RetiredMessage(retired))
		if noWait {
			writer.line(jsonjs.O("wait_status", "error", "agent", agent, "role", role, "kind", kind, "cause", retiredKindRefusalCause, "composed_prompt", "", "report", "", "task_report", "", "report_exists", false, "raw", message))
		}
		core.DieFriction(message, 2, frictionLogPath, "dispatch")
	}
	// DJA-604 2b-3a fixes: the transport mode is resolved before the first
	// provider check. Under hc the worker's readiness is the hc state alone
	// (the 7501 state words) plus the --if idle send guard, so the kinds
	// outside the native launch policy are refused before anything is read or
	// sent, and the screen-based pre-send steps below (the pi/opencode
	// context read, the pi compaction border) are herdr-only: none of them
	// runs for the five kinds hc accepts.
	hcMode := env.Get("SOHO_TRANSPORT") == "hc"
	// The compact phase under hc is admitted only for the managed native
	// Core OMP worker; the runner proves it from the private observer and
	// the live Core record. Every other kind keeps the earlier refusal.
	if compact && hcMode && kind != "omp" {
		core.DieFriction("dispatch: --compact is not supported under transport=hc yet", 2, frictionLogPath, "dispatch")
	}
	// SOH-201: opencode under hc is admitted only while its roster terminal
	// actually reports the live primary launch profile. The check reads the
	// terminal through Get on the roster's own terminal id (never a display
	// name) before any input, report pointer or sidecar is written and
	// before any screen or provider read; the known profile then feeds the
	// shared native policy, which keeps the five kinds on the empty
	// profile and leaves the remaining kinds unsupported.
	var hcProfile string
	if hcMode && kind == "opencode" {
		target := transport.Target{ID: at(1)}
		got := svc.Runtime.Get(context.Background(), target, transport.Call{Timeout: herdr.Timeout})
		if !got.Valid || got.Err != nil || got.Value.Target != target || !kinds.OpenCodePrimaryObserved(got.Value) {
			core.DieFriction("dispatch: opencode requires a live reported primary launch profile under transport=hc", 2, frictionLogPath, "dispatch")
		}
		hcProfile = got.Value.LaunchProfile
	}
	// Fx and Crush can report idle while a setup dialog owns the input.
	// Check identity and the visible screen on the roster's exact terminal
	// before creating the composed brief, sidecar or report pointer.
	nativeInteractive := hcMode && (kind == "fx" || kind == "crush")
	if nativeInteractive {
		target := transport.Target{ID: at(1)}
		got := svc.Runtime.Get(context.Background(), target, transport.Call{Timeout: herdr.Timeout})
		record := got.Value
		app := "Fx"
		observed := kinds.FxNativeObserved(record)
		if kind == "crush" {
			app = "Crush"
			observed = launchprofile.CrushNativeObserved(record.LaunchProfile, record.Reported, record.ReporterApp, record.NativeState)
		}
		if !got.Valid || got.Err != nil || record.Target != target || !observed {
			core.DieFriction(fmt.Sprintf("dispatch: %s requires a live reported %s native launch profile under transport=hc", kind, kind), 2, frictionLogPath, "dispatch")
		}
		screen := readDispatchObservation(svc, target.ID, "visible", nil, ceiling, false)
		ceiling.abort("interactive worker input screen", 10)
		if !screen.Valid || screen.Err != nil || strings.TrimSpace(screen.Value) == "" {
			core.DieFriction(fmt.Sprintf("dispatch: cannot inspect the %s input screen; inspect the worker and retry", app), 2, frictionLogPath, "dispatch")
		}
		if kind == "fx" && fxInitialSignInMenu(screen.Value) {
			core.DieFriction("dispatch: finish Fx provider setup before dispatch; use the worker terminal, then retry", 2, frictionLogPath, "dispatch")
		}
		if kind == "crush" && crushProjectInitializationDialog(screen.Value) {
			core.DieFriction("dispatch: Crush is showing its project initialization dialog; finish or skip project initialization, then retry", 2, frictionLogPath, "dispatch")
		}
		hcProfile = record.LaunchProfile
	}
	// A freshly managed native Core OMP worker is the one new hc dispatch
	// path. It joins the exact roster address to the live managed launch and
	// its private binding before any brief, sidecar or task pointer is
	// written; every other OMP record keeps the earlier refusal.
	managedCoreOMP := false
	var managedCoreID managedOMPCoreID
	var ompRecoveryProof *managedOMPCoreID
	if hcMode && kind == "omp" {
		managedCoreOMP = true
		if amend || resend || queue || (explicitRole && role != at(3)) {
			core.DieFriction("dispatch: managed native OMP dispatch accepts only an ordinary idle same-role brief; --amend, --resend, --queue and --role overrides are not supported yet; nothing was sent", 2, frictionLogPath, "dispatch")
		}
		var admitted bool
		var reason string
		managedCoreID, reason, admitted = admitManagedOMPCoreDispatch(svc, sd, agent, at(1), rosterFields, role, env, cwd, ceiling)
		if !admitted {
			if reason == "legacy" {
				core.DieFriction("dispatch: managed OMP workers require the legacy Herdr transport. Use transport=herdr", 2, frictionLogPath, "dispatch")
			}
			core.DieFriction("dispatch: managed native OMP launch identity or policy could not be proven from the live terminal record; nothing was sent", 2, frictionLogPath, "dispatch")
		}
		// GitHub #62: a managed OMP that was blocked (or started) with its
		// first-use setup wizard on screen reports idle while the wizard
		// still owns the input. Before this dispatch composes, writes or
		// sends anything, one bounded visible read of the roster's exact
		// terminal must prove the editor takes input: the waiting wizard is
		// the block, and a playing animation, blank or clipped frame is
		// unproven — never permission to type into a partial dialog. An
		// observed ordinary editor screen (composer drawn or settled
		// output) keeps the ordinary dispatch path.
		screen := readDispatchObservation(svc, managedCoreID.address, "visible", nil, ceiling, true)
		ceiling.abort("interactive worker input screen", 10)
		// GitHub #62 review F1: the recovery binding read, the model sample
		// and its confirmation share one remaining-budget context derived
		// from the shared --no-wait ceiling at this point. The sampler keeps
		// its own one-second cap inside that budget; a ceiling that expires
		// during the recovery still answers with the pre-send ceiling exit
		// below instead of overshooting. Without a ceiling (a waiting
		// dispatch) the reads keep the plain background context.
		recoveryCtx := context.Background()
		var cancelRecovery func()
		if ceiling != nil {
			recoveryCtx, cancelRecovery = context.WithTimeout(context.Background(), ceiling.deadline.Sub(dispatchCeilingNow()))
		} else {
			cancelRecovery = func() {}
		}
		defer cancelRecovery()
		if ompRecoveryBindingProbe != nil {
			ompRecoveryBindingProbe()
		}
		bound, boundOK := ompevents.ReadLaunchState(recoveryCtx, sd, agent)
		// GitHub #62 review F1 boundary: once this first recovery read has
		// run, a spent budget answers with the shared ceiling at this
		// phase — before the screen branches, before any compact phase and
		// before the unbound path is taken. With time left, a missing
		// binding keeps the ordinary path and the abort no-ops.
		if _, live := dispatchObservationCall(ceiling); !live {
			ceiling.abort("first-use recovery binding read", 10)
		}
		recoveryPending := boundOK && bound.RecoveryPending
		ev := startup.EvaluateOMPManagedScreen(screen.Value, screen.Err == nil && screen.Valid)
		switch {
		case ev.Verdict == startup.VerdictBlocked:
			core.DieFriction("dispatch: OMP's first-use setup wizard owns the input; finish the wizard in the worker terminal or press Escape there to skip each remaining step, then dispatch again; nothing was sent", 2, frictionLogPath, "dispatch")
		case ev.Refuses():
			core.DieFriction("dispatch: cannot prove the OMP editor is ready for input (the visible screen evidence is incomplete); inspect the worker terminal and retry; nothing was sent", 2, frictionLogPath, "dispatch")
		case recoveryPending && !startup.OMPComposerEvidence(screen.Value):
			// GitHub #62: a first-use-pending launch recovers only on
			// affirmative composer evidence. The real first-use receipt
			// carries a transitional frame right after the last Escape —
			// artwork and a "Setup saved" toast, no composer yet — and the
			// generic non-empty verdict accepts it. Typing into that frame
			// would clear the mark and write the task pointer while the
			// editor still has not drawn, so the mark stays and nothing is
			// sent until the footer proves itself.
			core.DieFriction("dispatch: OMP is still pending its first-use setup and this frame does not yet prove the editor footer; dispatch again once the composer is visible in the worker terminal; nothing was sent", 2, frictionLogPath, "dispatch")
		}
		// The editor takes input: if this launch was registered by a
		// blocked first-use start, this dispatch is its recovery. The
		// recovery now also carries the model baseline the blocked spawn
		// could not sample (GitHub #62 review F2), so a later compatible
		// reuse of this worker is not refused on the empty baseline; the
		// confirmed binding replaces the pinned identity because the
		// recovery's own write is this dispatch's proof of the editor, not
		// another launch. The mark comes off so the read-free compact
		// contract stands again for the established worker; a mark that
		// survives a failed capture only keeps independent compact
		// registered, never the reverse.
		if recoveryPending {
			if outcome, confirmed := captureManagedOMPRecoveryModel(recoveryCtx, sd, agent, managedCoreID); outcome == ompevents.RecoveryCaptured {
				managedCoreID.state = confirmed
			}
			// The editor proof this dispatch just made is what later lets
			// the compact phase of the same dispatch run /compact over a
			// mark that stayed pending (GitHub #62 review F2); and when the
			// bounded sample consumed the remaining shared budget, the
			// ceiling answers here before any further pre-send work or
			// submission (GitHub #62 review F1).
			ompRecoveryProof = &managedCoreID
			ceiling.abort("first-use recovery model sample", 10)
		}
	} else if hcMode && !kinds.NativeStatusSupported(kind, hcProfile) {
		message := fmt.Sprintf("dispatch: kind %s does not report status under transport=hc; use transport=herdr", kind)
		if kind == "omp" {
			message = "dispatch: managed OMP workers require the legacy Herdr transport. Use transport=herdr"
		}
		core.DieFriction(message, 2, frictionLogPath, "dispatch")
	}
	if kind == "codex" && !dispatchNativeArg(at(13), "--no-daemon") && !dispatchNativeArg(at(13), "--remote") && dispatchCodexSupportsNoDaemon(spawn.LiveWorkerEnv(env, kind, rosterFields), cwd) {
		fmt.Fprintf(platform.Stderr, "soho: dispatch: '%s' was started without --no-daemon: codex runs its commands through a shared server that may carry another pane's identity, so its procs, copies and send can land in another workspace. Release it with --close and spawn it again\n", agent)
	}
	roleFile := core.RoleFile(role, env, cwd)
	if roleFile == "" {
		core.DieFriction(fmt.Sprintf("unknown role '%s' (run: soho roles)", role)+core.UnknownRoleHint(role, env, cwd), 3, frictionLogPath, "dispatch")
	}
	// SOH-534: one snapshot serves the digest, the variant IDs and the
	// composed prompt. A caller's edit while a --compact dispatch is pending
	// can then no longer make the sidecar describe a different brief from
	// the one sent. The digest keeps the raw bytes; composition and parsing
	// use the same normalized text ReadTextFile produced.
	briefBytes, err := os.ReadFile(brief)
	if err != nil {
		core.DieFriction("could not read brief: "+brief, 2, frictionLogPath, "dispatch")
	}
	briefRaw := platform.DecodeText(briefBytes)
	// SOH-427: expand "- inherit: <path>" Owned directives textually,
	// before composing, so every consumer of the composed brief (the
	// audit, scope readers) sees plain paths and the shared Owned reader
	// stays untouched. A target that cannot be read or has no entries
	// drops its directive line: under brief_lint=warn dispatch warns and
	// sends, under strict it refuses with exit 2 before any send.
	{
		aliases, _ := dispatch.ParseBriefLintAliases(core.Cfg(ctx, "brief_lint_aliases", "", env))
		expanded, inheritWarnings, inheritFailures := dispatch.ExpandInheritOwned(brief, briefRaw, aliases)
		briefRaw = expanded
		if mode := core.CfgDefault(ctx, "brief_lint", env); mode != "off" {
			if mode == "strict" && len(inheritFailures) > 0 {
				core.DieFriction(strings.Join(inheritFailures, "; ")+" (brief_lint=strict)", 2, frictionLogPath, "dispatch")
			}
			for _, warning := range inheritWarnings {
				core.Warn(warning, frictionLogPath, "dispatch")
			}
		}
	}
	guardOMPDispatchPolicy(rosterFields, role, at(3), agent, explicitRole, svc, env, cwd)
	refuseReadOnlyEditBrief(briefRaw, brief, agent, kind, role, explicitRole, noWait, ctx, env, cwd, writer)
	warnSecurityBrief(briefRaw, brief, agent, at(3), at(14), cwd, ctx, env)
	if accountEnv, err := spawn.LiveWorkerAccount(env, kind, rosterFields); err == nil {
		warnDispatchDisplay(briefRaw, kind, agent, at(13), sd, accountEnv)
	}
	// The report and the composed prompt follow the state dir only when the
	// worker can reach it: a sandboxed worker writes inside its own cwd, so
	// a sandboxed codex (approvals other than unsandboxed) with a non-empty
	// worker cwd uses the soho scratch dir when sd is not inside that cwd;
	// every other worker writes to the state dir (DJA-538). The report and
	// the stable task report share one directory, and outside scratch the
	// composed briefs keep the state briefs directory. The caller's project
	// root no longer decides. Comparing the worker's cwd with the caller's root
	// routed a worktree caller's report into the main checkout's sd, which
	// the worker there cannot write (DJA-379).
	// The scratch reports dir is used only when its three levels are
	// directories private to this user (created 0o700, an own level open
	// to the group or the others narrowed; another owner's or a link is
	// refused), and the files written there never follow a link (DJA-443).
	// Existing levels are checked after the read-only role preflight and
	// collaboration validation (ScratchFix may narrow an own directory's mode).
	// No scratch tree is created during this check.
	// The missing levels are created later, right before the first write
	// (ScratchCreate, which checks every level again), so a dispatch refused
	// in between leaves no scratch tree.
	workerCwd := at(6)
	scratch := at(2) == "codex" && at(9) != "unsandboxed" && workerCwd != "" && !dispatch.PathWithin(sd, workerCwd, platform.Current())
	// A jailed worker publishes through the write grant attached at spawn,
	// which covers only its staged private reports dir below the registry:
	// a jailed row whose dispatch would take the scratch reports dir
	// refuses here, before any scratch level is checked, created or
	// narrowed, before any pointer is published and before any send. The
	// historic scratch behavior is unchanged for every default worker.
	if jailOptIn != "" && scratch {
		core.DieFriction(fmt.Sprintf("dispatch: '%s' is a jailed worker: its report can only go to the private report directory its spawn staged below this registry, not to a scratch reports dir; nothing was sent", agent), 2, frictionLogPath, "dispatch")
	}
	// The jailed report target is the spawn-staged directory as it already
	// stands. A missing or unusable target refuses with a clear line
	// instead of silently creating a replacement under an unknown mount;
	// dispatch creates nothing below the registry for a jailed worker.
	jailReportDir := ""
	if jailOptIn != "" {
		dir, err := dispatchJailReportDir(sd, agent)
		if err != nil {
			core.DieFriction(fmt.Sprintf("dispatch: '%s' is a jailed worker whose private report directory is not staged below this registry; nothing was sent (release it with --close and spawn it again with --ai-jail)", agent), 4, frictionLogPath, "dispatch")
		}
		jailReportDir = dir
	}
	scratchRefusal := func(err error) {
		core.DieFriction(fmt.Sprintf("dispatch: the scratch reports dir cannot be used (%v); nothing was sent to '%s'", err, agent), 4, frictionLogPath, "dispatch")
	}
	if scratch {
		if _, err := core.PrivateScratchReports(env, core.WorkspaceID(ctx, env, cwd), core.ScratchFix); err != nil && !errors.Is(err, os.ErrNotExist) {
			scratchRefusal(err)
		}
	}
	// Check the current UI before compaction, task writes or prompt input.
	// Only the Agy sign-in selector gates here: the retired Cursor kind is
	// refused at the dispatch entry, so its startup screen no longer needs
	// an assessment.
	agyStartupGate := !hcMode && kind == "agy"
	agyStartupState := ""
	if agyStartupGate {
		st, screen, screenOK := dispatchStartupScreen(agent, svc)
		agyStartupState = st.State
		if ev := startup.EvaluateAgyLogin(screen, screenOK); ev.Refuses() {
			return dispatchStartupRefusal(agent, role, kind, "", "", "", st.State, ev, sd, writer)
		}
	}
	// SOH-685 correction: no pi screen read happens here on either
	// transport. A pi pre-send read fits no existing read on legacy
	// (the context footer read is post-compact by contract) and hc
	// dispatch is pinned to zero pre-send screen work, so pi's
	// authentication selector is explained on the failure paths instead
	// (dispatchNotReceived and the submit-failed branch below), where a
	// pi screen read already exists. The spawn gate catches the selector
	// at start regardless.
	core.CompactPhaseCheck(sd, agent, at(1), env)

	// An amendment keeps the original brief's scope (PathsOnly) and is never
	// measured for slice size, so its lint is chosen before the common one
	// runs: the common lint would warn on an amendment whose Owned files carry
	// the original brief's paths (SOH-585 review F1).
	var findings dispatch.BriefLintResult
	var amendmentBody string
	send := ownedSend{amend: amend, resend: resend, briefSHA: sha256Hex(briefBytes), first: behavior.firstSend}
	if amend {
		amendmentBody = amendmentOriginalBrief(sd, taskreport.ReadTaskReportPointer(sd, agent))
		findings = dispatch.BriefLintFindings(brief, ctx, env, dispatch.BriefLintOptions{ReadOnly: !core.RoleIsEdit(role, env, cwd), PathsOnly: true, WorkerCwd: workerCwd, OrchestratorCwd: cwd, InheritedWorktree: dispatch.DeclaredWorktree(amendmentBody), ExpandedBody: briefRaw})
	} else {
		lintOptions := dispatchLintOptions(briefRaw, workerCwd, cwd, sd, agent, role, send, ctx, env)
		lintOptions.ExpandedBody = briefRaw
		findings = dispatch.BriefLintFindings(brief, ctx, env, lintOptions)
	}
	if findings.Mode != "off" {
		for _, w := range findings.Warnings {
			if findings.Mode == "strict" && slices.Contains(findings.UnseenPaths, w) {
				core.DieFriction(w, 2, frictionLogPath, "dispatch")
			}
			core.Warn(w, frictionLogPath, "dispatch")
		}
		if findings.MissingMessage != "" {
			if findings.Mode == "strict" {
				core.DieFriction(findings.MissingMessage+" (brief_lint=strict)", 2, frictionLogPath, "dispatch")
			}
			core.Warn(findings.MissingMessage, frictionLogPath, "dispatch")
		}
	}
	// SOH-535: a review-role dispatch whose declared worktree HEAD still is
	// the declared Baseline sends a review of the baseline itself. The
	// equality refusal stands under brief_lint=off (the lint block above may
	// have been skipped) and precedes any prompt, sidecar or pointer write;
	// the dirty finding is a warn-mode advisory that brief_lint=strict
	// refuses and off never probes, and it deliberately does not ride the
	// unseen-path finding. Out-of-scope roles and absent or nonresolving
	// declarations keep the existing admission behavior.
	reviewGuard := dispatch.ReviewWorktreeGuard(brief, briefRaw, amendmentBody, role, findings.Mode, env)
	if reviewGuard.EqualMessage != "" {
		core.DieFriction(reviewGuard.EqualMessage, 2, frictionLogPath, "dispatch")
	}
	if reviewGuard.AncestryMessage != "" {
		if findings.Mode == "strict" {
			core.DieFriction(reviewGuard.AncestryMessage+" (brief_lint=strict)", 2, frictionLogPath, "dispatch")
		}
		core.Warn(reviewGuard.AncestryMessage, frictionLogPath, "dispatch")
	}
	if reviewGuard.DirtyMessage != "" {
		if findings.Mode == "strict" {
			core.DieFriction(reviewGuard.DirtyMessage+" (brief_lint=strict)", 2, frictionLogPath, "dispatch")
		}
		core.Warn(reviewGuard.DirtyMessage, frictionLogPath, "dispatch")
	}
	// SOH-562 stage c (decision 4): the one call site of the round guard —
	// a correction round of a slice with open P0–P2 findings must name the
	// slice's last review on a Review: line. It follows brief_lint (warn
	// prints one stderr line and the dispatch goes on, strict refuses with
	// exit 2, off checks nothing) and runs here, after the lint and the
	// review-worktree guard and before the first write of the dispatch (the
	// state dir, the composed brief, the task file, the sidecar, the pointer
	// and the send).
	guardDispatchRounds(briefRaw, sd, agent, kind, role, amend, noWait, ctx, env, cwd, writer)
	// SOH-944: an amendment inherits the Hard verify: lines of the open task;
	// one that could not hold them is refused before anything is sent.
	var hardPrior waitpkg.HardVerifyTask
	if amend {
		hardPrior = waitpkg.ReadHardVerifyTask(sd, agent)
		if refusal := hardPrior.AmendRefusal(role, env, cwd); refusal != "" {
			core.DieFriction("dispatch: --amend to '"+agent+"': "+refusal+"; nothing was sent", 2, frictionLogPath, "dispatch")
		}
		if warning := hardPrior.AmendWarning(role, env, cwd); warning != "" {
			core.Warn("dispatch: --amend to '"+agent+"': "+warning, frictionLogPath, "dispatch")
		}
	}
	if timeoutRaw == "" {
		timeoutRaw = strconv.FormatInt(core.RoleTimeoutMs(role, ctx, env, cwd), 10)
	}
	if !amend {
		warnOwnedOverlap(brief, role, agent, sd, ctx, env, cwd, workerCwd, send)
	}
	core.StateDir(ctx, env, cwd)
	now := platform.Now()
	stamp := core.NowStamp(now)
	reportDir := filepath.Join(sd, "reports")
	reportsDir := filepath.Join(sd, "briefs")
	// The scratch reports dir was decided, and its existing levels
	// checked, right after the roster line; the missing ones are created
	// here (DJA-443).
	if scratch {
		dir, err := core.PrivateScratchReports(env, core.WorkspaceID(ctx, env, cwd), core.ScratchCreate)
		if err != nil {
			scratchRefusal(err)
		}
		reportsDir = dir
		reportDir = reportsDir
	}
	// SOH-560: a jailed worker's report target is its staged private
	// directory, chosen before the suffix, the composed path and every
	// pointer path derive from reportDir. The composed briefs keep the
	// existing briefs directory; the report history under the private
	// directory keeps the existing suffix, overwrite and atomic
	// publication rules, and the stable task report re-anchors here as it
	// already does for the flat and scratch targets.
	if jailReportDir != "" {
		reportDir = jailReportDir
	}
	composedAt := func(s string) string {
		ext := ".md"
		if reportsDir != filepath.Join(sd, "briefs") {
			ext = ".brief.md"
		}
		return filepath.Join(reportsDir, agent+"-"+stamp+s+ext)
	}
	reportAt := func(s string) string { return filepath.Join(reportDir, agent+"-"+stamp+s+".md") }
	lastPath := filepath.Join(sd, "last-report-"+agent)
	lastData, _ := os.ReadFile(lastPath)
	// SOH-826b (F3): the previous task's escape snapshot, kept before this
	// dispatch's WriteEscapeSnapshot replaces it, so every late refusal
	// restores it together with the pointer and the marker.
	priorSnap, _ := os.ReadFile(waitpkg.EscapeSnapshotPath(sd, agent))
	ceilingLastPath, ceilingLastData = lastPath, lastData
	ceilingSnap = priorSnap
	oldReport := strings.TrimSpace(string(lastData))
	suffix := dispatch.DispatchPairSuffix(composedAt, reportAt, func(p string) bool { _, e := os.Stat(p); return e == nil }, oldReport)
	composed, report := composedAt(suffix), reportAt(suffix)
	// The exact text handed to Send is the digest input for the managed
	// native OMP receipt. It depends only on these two paths, so it is known
	// before any task or sidecar write and the observer can be armed there.
	text := fmt.Sprintf("Read the file %s in full and execute it. It contains your role, your brief, and your report contract. When finished, write your report to %s and reply with exactly that path and nothing else.", composed, report)
	if err := os.MkdirAll(filepath.Dir(composed), 0o777); err != nil {
		panic(err)
	}
	model, effort, args, lane, session, approvals := "", "", "", "", "", ""
	if len(cols) > 8 {
		model = cols[8]
	}
	if len(cols) > 9 {
		approvals = cols[9]
	}
	if len(cols) > 7 {
		session = cols[7]
	}
	if len(cols) > 14 {
		effort = cols[14]
	}
	if len(cols) > 13 {
		args = cols[13]
	}
	if len(cols) > 11 {
		lane = cols[11]
	}
	// SOH-784: the verified effective effort column the pi spawn footer check
	// (or model-set) wrote. An older roster row has no column and records
	// none; the sidecar writer stamps the record on every sidecar write of
	// this dispatch.
	dispatch.SetSidecarEffortEffective(core.RosterEffortEffective(cols))
	// Compact before any task state is written: a busy worker or a timeout
	// leaves no pointer to a report that will never come. compactRun ends
	// some failures (a busy or dead worker, a failed send, a /compact that
	// stayed in the codex composer after two Enters) in a DieFriction panic,
	// which would skip the note below; compactDispatchStep prints the note
	// there and re-raises, so the CLI boundary still prints the compact
	// message and records the friction line.
	compactFailed := false
	if compact {
		// The compact phase's limit, read once: the same value the phase is
		// given (in place of the former constant) and the one the timeout's
		// friction line reports.
		compactTimeoutMS := core.CompactTimeoutMS(ctx, env)
		if compactProof(kind) == "" {
			core.Warn(fmt.Sprintf("dispatch: --compact skipped: kind '%s' has no verified compact command", kind), frictionLogPath, "dispatch")
		} else {
			options := compactPhaseDispatchOptions{
				Agent: agent, Pane: at(1), Kind: kind, Role: role, Lane: lane, Model: model,
				Brief: brief, SD: sd, TimeoutMS: compactTimeoutMS, Ctx: ctx, Env: env, Cwd: cwd,
				OMPRecoveryProof: ompRecoveryProof, JSONWriter: writer,
			}
			result := dispatchCompactPhase(options)
			if result.Code != 0 {
				if result.PiFailure == nil || !result.PhaseMarkerRemoved ||
					!compactPiFallbackReady(result.PiFailure, svc, sd, agent, at(1), line, ceiling) {
					return dispatchCompactFailure(options, result, amend)
				}
				core.Warn(fmt.Sprintf("dispatch: compact of '%s' failed (%q); continuing with the brief because the Pi worker is idle with an empty composer", agent, result.PiFailure.Line), frictionLogPath, "dispatch")
				compactFailed = true
			}
		}
	}
	// Context check after any compact step (a compaction is the remedy for a
	// full context, so the post-compact footer decides) and before any task
	// state is written or the brief is sent. pi and opencode only; an unknown
	// footer is never evidence to refuse a dispatch. A screen read: under hc
	// the state words own the decision, so the footer is herdr-only.
	if !hcMode && (kind == "pi" || kind == "opencode") {
		warnPercent, err := strconv.Atoi(core.Cfg(ctx, "context_warn_percent", "60", env))
		if err != nil {
			warnPercent = 60
		}
		freshPercent, err := strconv.ParseInt(core.Cfg(ctx, "context_fresh_percent", "0", env), 10, 64)
		if err != nil {
			freshPercent = 0
		}
		if warnPercent > 0 || (freshPercent > 0 && !allowFullContext) {
			visible, _ := readScreen(svc, agent, "visible", nil)
			pct := dispatchContextPercentFor(kind, visible)
			if !allowFullContext && freshPercent > 0 && pct >= 0 && int64(pct) >= freshPercent {
				core.DieFriction(fmt.Sprintf("dispatch: '%s' is at %d%% of its context (context_fresh_percent=%d); nothing was sent. Release it with --close and spawn a fresh worker, or pass --allow-full-context to send anyway", agent, pct, freshPercent), 10, frictionLogPath, "dispatch")
			}
			if warnPercent > 0 && pct >= warnPercent {
				core.Warn(fmt.Sprintf("dispatch: '%s' is at %d%% of its context; a long context can end its turn empty (%s): release --close it and spawn a fresh worker for a new task", agent, pct, kind), frictionLogPath, "dispatch")
			}
		}
	}
	// The one-send-once guard (s72): the same brief for the agent's open task
	// is never sent twice. The sidecar's brief_sha256 is the digest of the
	// brief's raw input bytes from the snapshot taken before the --compact
	// phase, so nothing is written when a member already carries the brief;
	// the normalized text still serves the prompt composition.
	briefSHA := send.briefSHA
	// SOH-534: the Class variants IDs of the correction brief as dispatched,
	// parsed from the same snapshot as the brief digest so a later edit of
	// the brief file cannot change what this attempt records. Only an edit
	// role records them; the brief itself decides the rest (an absolute
	// Review: declaration and at least one valid variant), so an amendment
	// records nothing unless it carries its own correction brief.
	var classVariantIDs []string
	if core.RoleIsEdit(role, env, cwd) {
		classVariantIDs = dispatch.ClassVariantIDs(briefRaw)
	}
	if !resend && (openDispatchRole(sd, agent) == "" || openDispatchRole(sd, agent) == role) {
		if dup := findDispatchDuplicate(sd, agent, briefSHA, role, amend); dup != nil {
			// This observes an existing task; it must not reserve the worker
			// against release or amendments while waiting for its report.
			unlockLifecycle()
			return dispatchDuplicateResult(agent, role, kind, dup, noWait, timeoutRaw, sd, ctx, env, cwd, writer)
		}
	}
	// prompt_check_seconds gates the arrival check below; it also decides
	// whether the dispatch makes its pre-send agent get (a 0 dispatch
	// sends one prompt and probes nothing, as the ported behavior keeps).
	checkOn := checkSecs > 0
	// D25: a fresh brief typed while the agent is still on an open task
	// makes its CLI read the brief mid-turn and drop the open task: refuse
	// (exit 10) before typing anything or writing any task state, naming
	// the escapes. --amend amends the open task and --queue opts into
	// typing now (today's queued behavior). A report may still be a draft,
	// so its presence does not bypass the refusal; a failed agent get
	// (unavailable) or no current task-report path keeps today's behavior.
	// The check rides the dispatch's pre-send state read, which is taken
	// here, before the first sidecar write.
	var before stateProbe
	// pi 1.4.0 signals an active compaction only through its input box
	// border label ("Auto-compacting..." / "Compacting context...");
	// Herdr's state stays "idle" the whole time, so a pi on that border is
	// busy even though the state read says otherwise.
	piCompacting := func() bool {
		if kind != "pi" || hcMode {
			// The border is a screen read; under hc the state words own the
			// busy decision, so the recent read is skipped (the pre-send
			// check and the --when-idle loop both go through this).
			return false
		}
		screen, _ := readScreen(svc, agent, "recent-unwrapped", intPtr(40))
		return provider.PiCompactingBorder(screen)
	}
	if checkOn {
		before = readState(svc, agent, transport.Call{Timeout: herdr.Timeout})
		if whenIdle && (before.State == "working" || before.State == "unavailable" || piCompacting()) {
			// An unreadable state is not a settled worker: say what the
			// dispatch knows and wait, exactly as it does for "working".
			if before.State == "unavailable" {
				fmt.Fprintf(platform.Stderr, "soho: dispatch: the state of '%s' could not be read; waiting until it is idle before sending (--when-idle)\n", agent)
			} else {
				fmt.Fprintf(platform.Stderr, "soho: dispatch: '%s' is still working; waiting for it to finish before sending (--when-idle)\n", agent)
			}
			started := platform.Now()
			waitTimeout := parseTimeout(timeoutRaw)
			if !timeoutGiven {
				waitTimeout = float64(core.RoleTimeoutMs(waitpkg.TaskRole(sd, agent), ctx, env, cwd))
			}
			idleWindow := ceiling.window(time.Duration(waitTimeout)*time.Millisecond, "worker to become idle", 10)
			deadline := started.Add(idleWindow.duration)
			// The deadline names the last read: an unreadable state proves
			// nothing, so it never claims the worker was still working.
			timedOut := func() {
				if before.State == "unavailable" {
					core.DieFriction(fmt.Sprintf("dispatch: could not confirm that '%s' is idle after %s; nothing was sent (--when-idle)", agent, platform.Now().Sub(started)), 9, frictionLogPath, "dispatch")
				}
				core.DieFriction(fmt.Sprintf("dispatch: '%s' was still working after %s; nothing was sent (--when-idle)", agent, platform.Now().Sub(started)), 9, frictionLogPath, "dispatch")
			}
			for {
				// Poll until a readable state arrives. "unavailable" is not
				// settled: it keeps polling at the same interval, so a failed
				// read that returns at once still waits before the next read.
				for {
					idleWindow.abort()
					left := deadline.Sub(platform.Now())
					if left <= 0 {
						timedOut()
					}
					if before.State != "working" && before.State != "unavailable" && !piCompacting() {
						break
					}
					time.Sleep(min(time.Duration(waitpkg.PollIntervalMs(env))*time.Millisecond, left))
					idleWindow.abort()
					left = deadline.Sub(platform.Now())
					if left <= 0 {
						continue
					}
					before = readState(svc, agent, transport.Call{Timeout: min(herdr.Timeout, left)})
					idleWindow.abort()
				}
				if before.State != "idle" && before.State != "done" {
					// blocked, gone and any other word keep their path.
					break
				}
				// Re-read before resuming the normal busy check: a settled pane
				// may have started another turn or opened a dialog meanwhile.
				// The read stays inside the budget, and nothing is sent past it.
				idleWindow.abort()
				left := deadline.Sub(platform.Now())
				if left <= 0 {
					timedOut()
				}
				before = readState(svc, agent, transport.Call{Timeout: min(herdr.Timeout, left)})
				idleWindow.abort()
				if deadline.Sub(platform.Now()) <= 0 {
					timedOut()
				}
				if before.State != "unavailable" {
					// The confirming read stands, whether it settled again or
					// came back working/blocked/gone for the checks below.
					break
				}
				// An unreadable confirming read confirms nothing: poll again,
				// and any later idle or done gets its own confirming read.
			}
		}
		if !amend && !queue && (before.State == "working" || before.State == "blocked" || piCompacting()) {
			if ptr := taskreport.ReadTaskReportPointer(sd, agent); ptr != nil {
				if cur, ok := ptr.Get("current"); ok {
					if s, isStr := cur.(string); isStr && s != "" {
						if nonEmpty(s) {
							core.DieFriction(fmt.Sprintf("dispatch: '%s' is still working although its report exists at %s (it may be a draft); nothing was sent. Retry once its pane is idle (herdr agent get %s; after report_working_max, or after settled_grace once the report holds its recorded role's complete final shape and stops changing, soho wait returns done without waiting for the pane), send an amendment (--amend), or pass --queue to type this brief now (its CLI may read it mid-turn), or pass --when-idle to wait for it and send then", agent, s, agent), 10, frictionLogPath, "dispatch")
						}
						core.DieFriction(fmt.Sprintf("dispatch: '%s' is still working on its open task (no report at %s); wait for it (soho wait %s), send an amendment (--amend), or pass --queue to type this brief now (its CLI may read it mid-turn and drop the open task), or pass --when-idle to wait for it and send then", agent, s, agent), 10, frictionLogPath, "dispatch")
					}
				}
			}
		}
	}
	// SOH-847: a second --queue while the agent's earlier queued prompt is
	// still pending would replace the pending records (the queued marker and
	// task-<agent> are single-slot replaces) while both prompts reach the
	// worker. Refuse before any write or send (exit 10, the D25 busy family),
	// leaving the pending marker and task state untouched: wait for the
	// worker (soho wait <agent>) before queueing the next brief. The guard
	// runs before ANY send even with prompt_check_seconds=0: with the arrival
	// check disabled it takes its own pre-send state read, and only when a
	// queued marker exists, so the ported 0-dispatch still probes nothing
	// when nothing is pending. The pending test is wait's own decision
	// (waitpkg.QueuedMarkerPending) on that pre-send state read plus
	// dispatch's busy predicate (the state read says working, or the pi
	// screen shows its compaction border): the worker is busy and wait keeps
	// the marker pending, so the prompt was not consumed into a new turn.
	// Only a marker wait itself treats as not pending (its seq changed) and
	// an unreadable one warn once and proceed; an amendment is not a queue.
	if queue && !amend {
		guardSeq, guardBusy := before.Seq, checkOn && (before.State == "working" || piCompacting())
		if !checkOn {
			if _, err := os.Stat(queuedMarkerPath(sd, agent)); err == nil {
				probe := readState(svc, agent, transport.Call{Timeout: herdr.Timeout})
				guardSeq, guardBusy = probe.Seq, probe.State == "working" || piCompacting()
			}
		}
		if guardBusy {
			if refusal, warning := pendingQueuedDispatch(sd, agent, guardSeq); refusal != "" {
				core.DieFriction(refusal, 10, frictionLogPath, "dispatch")
			} else if warning != "" {
				core.Warn(warning, frictionLogPath, "dispatch")
			}
		}
	}
	// The managed Core OMP observer and the first admitted identity are
	// reconfirmed before ANY task or sidecar write. A change here refuses
	// with exit 2 and leaves the previous pointer, wait marker and sidecar
	// exactly as they were; no attempt is marked accepted and no not-received
	// marker is written when no send took place.
	var managedCoreArrival func() (bool, string)
	if managedCoreOMP {
		arrival, cleanup := armManagedOMPCoreArrival(svc, sd, agent, managedCoreID, line, text, cols, role, env, cwd, ceiling)
		managedCoreArrival = arrival
		if managedCoreArrival == nil {
			// A spent --no-wait budget also stops the receipt arming (its
			// observation call is already dead): that is the shared ceiling
			// answering, not a changed worker (GitHub #62 review F1).
			if _, live := dispatchObservationCall(ceiling); !live {
				ceiling.abort("worker identity reconfirm before the send", 10)
			}
			core.DieFriction("dispatch: managed native OMP identity changed before the send; nothing was sent", 2, frictionLogPath, "dispatch")
		}
		defer func() { cleanup() }()
	}
	sidecar := dispatch.DispatchSidecar(composed)
	// priorPointer and taskReport are read before the first sidecar write: the
	// sidecar's task_report is the pointer's value after this dispatch
	// updates it (the new task's stable report, or the current one for an
	// amendment).
	priorPointer := taskreport.ReadTaskReportPointer(sd, agent)
	ceilingPrior = priorPointer
	ceilingClaimed = true
	// The inputs of the worker task are settled now, before the pointer
	// changes: PreviousComplete is the report-ready test soho status uses,
	// applied to the report of the previous pointer.
	previousReport := pointerCurrent(priorPointer)
	if priorPointer == nil {
		previousReport = oldReport
	}
	previousComplete := false
	if followed := core.FollowReportPointer(sd, agent, previousReport); followed != "" {
		previousComplete = waitpkg.ReportReady(sd, agent, followed)
	}
	workerTaskFriction := worktask.NewFriction(worktask.FrictionPath(sd), "dispatch")
	workerTaskRequest := tasks.BeginRequest{
		Holder:           tasks.Holder{State: sd, Agent: agent},
		New:              tasks.New{Project: platform.StateProjectRoot(env, cwd), Title: dispatchWorkerTaskTitle(sd, agent, role, brief, amend), CreatedBy: core.WorkspaceID(ctx, env, cwd)},
		Key:              worktask.KeyFor(core.RoleIsEdit(role, env, cwd), dispatch.DeclaredSlice(briefRaw).Key, dispatch.DeclaredSlice(briefRaw).WellFormed, briefSHA, agent),
		Continue:         amend,
		PreviousComplete: previousComplete,
		Task:             dispatchTaskID,
	}
	workerTaskBegun := false
	beginWorkerTask = func() {
		if workerTaskBegun || pointerCurrent(taskreport.ReadTaskReportPointer(sd, agent)) != report {
			return
		}
		workerTaskBegun = true
		dispatchTaskBeginAttempted = true
		worktask.Begin(env, workerTaskRequest, version, workerTaskFriction)
	}
	taskReport := taskReportAfterDispatch(sd, report, amend, priorPointer)
	taskReport = filepath.Join(reportDir, filepath.Base(taskReport))
	authorContext := dispatchAuthorContext{stateDir: sd, env: env, cwd: cwd}
	// --task takes the task for the worker after the waits for the
	// worker, which can be longer than a lease, and before anything is
	// published or sent: a refusal here ends the dispatch with nothing
	// sent and no file of the task changed, and a later refusal before
	// the send returns the task (see the defer above).
	if dispatchTaskGiven {
		claim, wasHeld := takeDispatchTask(env, cwd, sd, agent, dispatchTaskID)
		dispatchTaskClaim = claim
		dispatchTaskWasHeld = wasHeld
		dispatchTaskTaken = true
	}
	if err := writeDispatchSidecarAttempt(authorContext, sidecar, kind, model, effort, taskReport, briefSHA, session, role, classVariantIDs, dispatchRoundIdentityFor(briefRaw, sd, role, env, cwd, taskReport, report)); err != nil {
		return writeDispatchError(agent, role, kind, composed, report, taskReport, sd, "couldn't write the attempt sidecar: "+sanitizeDispatchCause(err.Error()), 4,
			fmt.Sprintf("could not write the attempt sidecar %s: %s", sidecar, sanitizeDispatchCause(err.Error())), writer)
	}
	shared := false
	if live := safeLiveAgents(svc); len(live) > 0 {
		shared = sharedTreeEditor(core.RosterRows(sd), live, agent, workerCwd, env, cwd, sharedTreeBriefs{body: briefRaw, stateDir: sd})
	}
	composition := dispatch.Compose(roleFile, role, agent, briefRaw, report, ctx, env, kind, args, approvals, shared, sd)
	if amend {
		composition = dispatch.ComposeAmend(briefRaw, report, amendmentOriginalBrief(sd, priorPointer), role, ctx, env, kind, args, approvals, shared, agent, sd)
		composition.Prompt = strings.Replace(composition.Prompt, "# Amendment to your current brief\n\n", "# Amendment to your current brief\n\n"+amendmentRoleHeader(roleFile, role, agent, env), 1)
	}
	prompt := composition.Prompt
	// One resolution serves the prompt and the sidecar of this dispatch.
	inherited := inheritedOwned(briefRaw, workerCwd, cwd, sd, agent, send, priorPointer, ownedHeadings(ctx, env), env)
	if inherited.unread && inherited.found && gittree.InheritsPrevious(briefRaw, ownedHeadings(ctx, env)...) {
		core.Warn("dispatch: --resend could not read the record of an earlier send of this task; the inherited Owned files may include files of a later amendment; list the paths in the brief to be sure", frictionLogPath, "dispatch")
	}
	prompt = dispatchReferencePrompt(prompt, briefRaw, role, sd, report, env)
	prompt = dispatch.OwnedReadingPrompt(dispatchPreviousPrompt(prompt, briefRaw), briefRaw, inherited.tree, inherited.paths, ctx, env)
	if port := core.RosterE2EPort(cols); port != "" {
		prompt += "\nUse E2E_PORT=" + port + " (already exported in your shell) for any local server or e2e run; never the project's default port.\n"
	}
	writeComposed := func() error { return os.WriteFile(composed, []byte(prompt), 0o666) }
	if scratch {
		// A fresh O_EXCL temporary renamed over the name: a link planted
		// there is replaced, never followed (DJA-443).
		writeComposed = func() error { return core.WriteScratchFile(composed, prompt) }
	}
	if err := writeComposed(); err != nil {
		panic(err)
	}
	// priorPointer and taskReport stand from before the first sidecar write.
	history := []any{}
	if amend {
		if priorPointer != nil {
			if v, ok := priorPointer.Get("history"); ok {
				if xs, ok := v.([]any); ok {
					history = append(history, xs...)
				}
			}
			if v, ok := priorPointer.Get("current"); ok {
				if x, ok := v.(string); ok {
					history = append(history, x)
				}
			}
		} else if oldReport != "" {
			history = append(history, oldReport)
		}
	}
	pointer := jsonjs.O("version", 1, "task_report", taskReport, "current", report, "history", history, "role", role)
	// GH-565: record the atomic publication contract in the pointer from the
	// composer's own decision (Composition.AtomicReportPublish), never from
	// a search of the rendered text: a brief or role body quoting the
	// publish step verbatim is content, not a contract. An amendment under
	// an active collaboration never gets the step, so it never gets the
	// discriminator and keeps the old grace behavior.
	if composition.AtomicReportPublish {
		pointer.Set(taskreport.AtomicReportKey, 1)
	}
	// SOH-944: the Hard verify: lines are kept in the state folder before the
	// task is published or sent, so the settle never depends on the brief.
	hardLines, err := waitpkg.KeepHardVerifyLines(sd, agent, report, prompt, hardPrior)
	if err != nil {
		cause := "could not keep the Hard verify lines: " + sanitizeDispatchCause(err.Error())
		return writeDispatchError(agent, role, kind, composed, report, taskReport, sd, cause, 4, cause+"; nothing was sent", writer)
	}
	if hardLines {
		pointer.Set(waitpkg.HardVerifyKey, 1)
	}
	if err := taskreport.WriteTaskReportPointer(sd, agent, pointer); err != nil {
		waitpkg.DropHardVerifyLines(sd, agent, report)
		panic(err)
	}
	published = true
	dispatch.ClearRefusal(sd, agent)
	if _, err := taskreport.SyncTaskReport(sd, agent); err != nil {
		panic(err)
	}
	if err := writeReportPointer(lastPath, report+"\n"); err != nil {
		panic(err)
	}
	// SOH-826b: the dispatch-time escape snapshot for the settle
	// worktree-escape warning, right after the marker; it never fails the
	// dispatch (WriteEscapeSnapshot abstains silently on any failure). An
	// amendment's owned scope is the lineage's (F2): the composed
	// amendment carries only its own Owned section, so the previous
	// members' composed briefs ride in as extra bodies and the snapshot
	// records the union.
	var escapeBodies []string
	if amend {
		for _, item := range history {
			member, _ := item.(string)
			if member == "" {
				continue
			}
			if composedMember, ok := memberComposedPath(sd, member); ok {
				if body, err := core.ReadScratchReportLimited(composedMember, amendmentOriginalBriefLimit); err == nil {
					escapeBodies = append(escapeBodies, string(body))
				}
			}
		}
	}
	waitpkg.WriteEscapeSnapshot(sd, agent, role, report, env, escapeBodies...)
	clearDispatchWait := func() {
		for _, name := range dispatchWaitFiles {
			_ = os.Remove(filepath.Join(sd, "wait", agent+"."+name))
		}
	}
	// The retired Cursor kind is refused at the entry, so only the Agy
	// retry boundary keeps delivery markers until its last startup decision.
	if !agyStartupGate {
		clearDispatchWait()
	}
	// Agy may still refuse at a retry boundary. Leave old delivery markers
	// in place until there is no further startup decision in this dispatch.
	finishAgyDelivery := func() {
		if agyStartupGate {
			clearDispatchWait()
			if ceilingSubmitted {
				_ = os.Remove(filepath.Join(sd, "wait", agent+".submit-failed"))
			}
		}
	}
	if amend {
		text = fmt.Sprintf("Read the file %s in full and execute it. It amends the brief you are working on. When finished, write your report to %s and reply with exactly that path and nothing else.", composed, report)
	}
	// A freshly trusted idle Copilot pane publishes its recorded session
	// only when the first user prompt is submitted (the stock SessionStart
	// hook runs around the user.message), so the first managed send has no
	// agent_session to arm a pinned pre-send read on: any later read starts
	// with no baseline, and a session file that already exists on disk can
	// hold a stale or replayed record quoting this dispatch's exact locators
	// (the pair alone is not an attempt proof — a same-second or replayed
	// prompt carries it too). One narrow per-attempt discriminator rides in
	// the sent line itself: a nonce no earlier prompt can hold, which the
	// receipt probe requires inside the submitted record's decoded content.
	copilotAttempt := ""
	if kind == "copilot" {
		copilotAttempt = "soho-attempt-" + copilotAttemptNonce()
		text += " " + copilotAttempt
	}
	// before and checkOn stand from before the first sidecar write (D25).
	wasWorking := checkOn && (before.State == "working" || piCompacting())
	// SOH-535: the declared worktree can move while dispatch waits (the
	// --when-idle loop, the hc idle wait before a retry). Re-probe at the
	// send boundary; the attempt was already recorded there, so a refusal
	// restores the task state like the other late refusals. Equality
	// refuses under every mode; late dirt refuses under strict and is
	// printed once under warn (recording it keeps a second send boundary
	// in the same run from repeating the notice) before the send continues.
	reviewGuardRecheck := func() {
		if !reviewGuard.Applicable {
			return
		}
		equal, dirty := reviewGuardRecheckProbe(reviewGuard, env, reviewGuardProbeWindow(ceiling))
		ancestry := ""
		if equal == "" {
			ancestry = reviewGuard.RecheckAncestry(env, reviewGuardProbeWindow(ceiling))
		}
		if equal == "" && ancestry == "" && dirty == "" {
			// SOH-535 amend: the re-probe must not overrun the shared
			// --no-wait ceiling and then send anyway. Past the deadline this
			// pre-write boundary takes the shared exit 10, whose recovery
			// restores the unsubmitted task.
			ceiling.abort("the review worktree recheck", 10)
			return
		}
		if equal == "" && findings.Mode != "strict" {
			if ancestry != "" {
				core.Warn(ancestry, frictionLogPath, "dispatch")
				reviewGuard.AncestryMessage = ancestry
			}
			if dirty != "" {
				core.Warn(dirty, frictionLogPath, "dispatch")
				reviewGuard.DirtyMessage = dirty
			}
			ceiling.abort("the review worktree recheck", 10)
			return
		}
		_ = restoreTaskDispatch(sd, agent, lastPath, lastData, priorPointer, priorSnap)
		// SOH-703 (F2): the restored pointer supersedes the published one,
		// so the exit-2 refusal below is recorded against it.
		published = false
		if equal != "" {
			core.DieFriction(equal, 2, frictionLogPath, "dispatch")
		}
		if ancestry != "" {
			core.DieFriction(ancestry+" (brief_lint=strict)", 2, frictionLogPath, "dispatch")
		}
		core.DieFriction(dirty+" (brief_lint=strict)", 2, frictionLogPath, "dispatch")
	}
	// DJA-604 2b-3a: under hc the send pastes and submits by itself, so every
	// screen- or key-based step around it is skipped (the settle reads, the
	// sequence baseline, the transcript arming); the hc arrival below uses
	// the send's own proof instead. priorAuth stays empty for the no-wait
	// observation. hcMode is resolved above, before the first provider
	// check.
	// The last visible settle/baseline screen is reused for Codex hooks.
	lastVisible := ""
	if settleSecs > 0 && !wasWorking && !hcMode {
		prev, _ := readScreen(svc, agent, "visible", nil)
		lastVisible = prev
		settled := false
		settleWait := ceiling.window(time.Duration(settleSecs)*time.Second, "prompt to settle", 10)
		deadline := time.Now().Add(settleWait.duration)
		for time.Now().Add(500 * time.Millisecond).Before(deadline) {
			time.Sleep(500 * time.Millisecond)
			settleWait.abort()
			ready := isInteractiveReady(agent, svc)
			curr, _ := readScreen(svc, agent, "visible", nil)
			lastVisible = curr
			if ready && curr == prev {
				settled = true
				break
			}
			prev = curr
			settleWait.abort()
		}
		if !settled {
			core.Warn(fmt.Sprintf("prompt to '%s' did not settle in %ds; sending anyway", agent, settleSecs), frictionLogPath, "dispatch")
		}
	}
	preState := before
	if !wasWorking && settleSecs > 0 {
		preState = readState(svc, agent, transport.Call{Timeout: herdr.Timeout})
	}
	H0, preSeq := "", ""
	priorAuth := map[string]bool{}
	priorRecent := ""
	if checkOn && !hcMode {
		visible, _ := readScreen(svc, agent, "visible", nil)
		lastVisible = visible
		H0 = strconv.FormatUint(uint64(waitpkg.CksumField(lastVisible)), 10)
		preSeq = preState.Seq
		priorRecent, _ = readScreen(svc, agent, "recent-unwrapped", intPtr(40))
		for _, cause := range authCauses(priorRecent) {
			priorAuth[cause] = true
		}
	}
	// A Claude Code, pi or Copilot CLI target writes every prompt it takes
	// into its local session transcript as a user line, and a working target
	// can show none of the prompt on screen (the alternate screen scrolls,
	// and the long composed path is split over lines): when the transcript
	// resolves, a rise in the count of those lines holding this prompt's
	// path, read before the send, is arrival proof within the check window.
	// ClaudeTranscriptPath, PiSessionPath and CopilotSessionPath resolve with
	// a local `agent get` plus a local file, so a target without a local
	// session file (no agent_session, a kind that is not a local file, a
	// missing file) resolves nothing and keeps the screen-based path, with no
	// new warning. The count is the only thing read from the transcript: no
	// line content is retained, logged, or returned. For Copilot the receipt
	// is the events file of the pane's recorded session id: its header must
	// self-attest that id, and a new line counts only when it decodes as a
	// complete user.message holding hasSubmittedTask and both dispatch
	// locators (the composed brief path and the report path) plus this
	// attempt's nonce in its decoded content, never on a bare byte match or
	// a record of another type. A pane that has not published its session yet
	// (the first send from a freshly trusted idle pane publishes it around
	// the submission itself) arms nothing here: the arrival loop then probes
	// with CopilotReceiptProbe, which re-resolves the pane's identity and
	// reads the window in one bounded pass, so a session that never took
	// this attempt's nonce never reads as an arrival.
	transcriptPath := ""
	transcriptPre := 0
	transcriptArmed := false
	copilotCold := false
	var copilotPhaseDeadline time.Time
	copilotProbeBudget := func() (time.Duration, bool) {
		d := time.Duration(checkSecs) * time.Second
		if ceiling != nil {
			rest := ceiling.remaining()
			if rest <= 0 {
				return 0, false
			}
			if rest < d {
				d = rest
			}
		}
		return d, true
	}
	transcriptCount := func(path, marker string) (int, bool) { return 0, false }
	var copilotReceipt *transcript.CopilotReceipt
	accountSvc := accountServices(svc, env, kind, rosterFields)
	if checkOn && !hcMode && (kind == "claude" || kind == "pi" || kind == "copilot") {
		if kind == "claude" {
			transcriptCount = func(path, marker string) (int, bool) {
				return transcript.CountClaudeUserMarkerLines(path, marker)
			}
		} else if kind == "pi" {
			transcriptCount = func(path, marker string) (int, bool) {
				return transcript.CountPiUserMarkerLines(path, marker)
			}
		}
		var path string
		switch kind {
		case "claude":
			path = accountSvc.Legacy.ClaudeTranscriptPath(context.Background(), transport.Target{ID: agent}).Value
		case "pi":
			path = svc.Legacy.PiSessionPath(context.Background(), transport.Target{ID: agent}).Value
		default:
			// A pre-send Copilot lookup is an observation, not setup: it runs
			// inside the dispatch's own budget — a full check interval, capped
			// by the room the shared ceiling still leaves. A ceiling already
			// spent leaves it unresolved, which cold-probes after the send.
			if d, ok := copilotProbeBudget(); ok {
				probeCtx, cancel := context.WithTimeout(context.Background(), d)
				path = accountSvc.Legacy.CopilotSessionPath(probeCtx, transport.Target{ID: agent}).Value
				cancel()
			}
		}
		if path != "" {
			if kind == "copilot" {
				// The session directory's own name is the recorded id the
				// resolver bound the pane to; the receipt requires the file's
				// header to equal it, anchors the read to the file object and
				// its pre-send bytes, and counts only complete user.message
				// records holding both locators and the attempt nonce. A file
				// that refuses the pin (mid-write, oversized, foreign header)
				// falls back to the same bounded probe the first-send path
				// uses, which asks nothing of a pre-send read.
				if rcpt, ok := transcript.ArmCopilotReceipt(path, filepath.Base(filepath.Dir(path)), transcriptPathMarker(composed), transcriptPathMarker(report), copilotAttempt); ok {
					transcriptPath, copilotReceipt, transcriptArmed = path, rcpt, true
					transcriptPre = rcpt.Baseline()
				} else {
					copilotCold = true
				}
			} else if pre, ok := transcriptCount(path, transcriptPathMarker(composed)); ok {
				transcriptPath = path
				transcriptPre = pre
				transcriptArmed = true
			}
		} else if kind == "copilot" {
			copilotCold = true
		}
	}
	if kind == "copilot" && checkOn && !hcMode {
		// The pre-send lookup above already spent time from the shared
		// ceiling: if it consumed it, take the existing code-10 path here —
		// the task is restored and NO input is sent, the same as any other
		// pre-submit ceiling hit (the OMP journal preflight precedent).
		ceiling.abort("copilot session lookup", 10)
	}
	transcriptArrival := func() bool {
		if !transcriptArmed {
			return false
		}
		if copilotReceipt != nil {
			return copilotReceipt.Grown()
		}
		count, ok := transcriptCount(transcriptPath, transcriptPathMarker(composed))
		return ok && count > transcriptPre
	}
	if kind == "copilot" && (transcriptArmed || copilotCold) {
		// Acceptance always ends in one bounded probe inside the delivery
		// budget: it runs at most until the arrival window ends or the shared
		// ceiling leaves less room, and a ceiling already reached refuses it
		// outright. When a warm receipt was armed, the growth must stand and
		// the agent_session must still resolve to exactly the armed file — a
		// session swap between arming and acceptance (a restart under another
		// id, a re-pointed session) leaves the growth without a bound pane,
		// so it proves nothing and the uncertain path stands. When the send
		// started cold (no typed session before it), the probe is the whole
		// proof: one call re-resolves the pane's identity and reads the
		// resolved session's window, and only a record carrying this
		// attempt's nonce counts, so a session that merely appeared, a
		// swapped target or a replayed stale locator yields no arrival.
		boundArrival := transcriptArrival
		// cutoffPassed is the earlier of the two absolute cutoffs the
		// dispatch carries: the arrival phase's own deadline (read on the
		// clock the wait uses) and the shared --no-wait ceiling (read on the
		// shared clock; a dispatch without one reports the full duration and
		// never expires here). Either one passing rejects an observation the
		// same way, so a receipt that arrives after the shared ceiling while
		// the phase still has nominal time stays uncertain. A regular-file
		// open or read is a synchronous syscall no caller context cancels:
		// what started before a cutoff runs to its bounded end (the read
		// itself carries the byte bound) and its result is judged here.
		cutoffPassed := func() bool {
			if !copilotPhaseDeadline.IsZero() && !platform.Now().Before(copilotPhaseDeadline) {
				return true
			}
			return ceiling.remaining() <= 0
		}
		transcriptArrival = func() bool {
			// A probe started after either cutoff proves nothing, and
			// neither does one whose result lands past either cutoff: late
			// evidence keeps the uncertain-arrival status. The budget is the
			// smaller of the check interval and the room both cutoffs still
			// leave.
			if cutoffPassed() {
				return false
			}
			if transcriptArmed && !boundArrival() {
				return false
			}
			probeTimeout, ok := copilotProbeBudget()
			if !ok {
				return false
			}
			if !copilotPhaseDeadline.IsZero() {
				if room := copilotPhaseDeadline.Sub(platform.Now()); room < probeTimeout {
					if room <= 0 {
						return false
					}
					probeTimeout = room
				}
			}
			probeCtx, cancel := context.WithTimeout(context.Background(), probeTimeout)
			defer cancel()
			var accepted bool
			if !transcriptArmed {
				probe := accountSvc.Legacy.CopilotReceiptProbe(probeCtx, transport.Target{ID: agent}, transcriptPathMarker(composed), transcriptPathMarker(report), copilotAttempt)
				accepted = probe.Valid && probe.Err == nil && probe.Value > 0
			} else {
				accepted = accountSvc.Legacy.CopilotSessionPath(probeCtx, transport.Target{ID: agent}).Value == transcriptPath
			}
			// Re-check after the synchronous work (the growth read and the
			// identity lookup ran in between): a positive whose result lands
			// past either cutoff is not accepted.
			return accepted && !cutoffPassed()
		}
	}
	initialArrival := transcriptArrival
	ompJournalArmed := false
	// Hooks review follows the owner's explicit policy, unlike approval
	// dialogs that dispatch never answers. Reuse the screen already read.
	if kind == "codex" && codexhooks.IsReview(lastVisible) {
		mode := core.HooksReviewMode(ctx, env)
		approved := false
		if mode == "trust" {
			io := codexhooks.IO{
				SendKey: func(key string) bool { return sendAgentKey(svc, agent, key) },
				Read:    func() string { s, _ := readScreen(svc, agent, "visible", nil); return s },
				Pause:   500 * time.Millisecond,
			}
			var screen string
			if screen, approved = codexhooks.Approve(lastVisible, io); approved {
				_, _ = fmt.Fprintf(platform.Stderr, "soho: %s\n", codexhooks.TrustedLine("dispatch", agent, codexhooks.Count(lastVisible)))
				if checkOn {
					H0 = strconv.FormatUint(uint64(waitpkg.CksumField(screen)), 10)
				}
			}
		}
		if !approved {
			_ = restoreTaskDispatch(sd, agent, lastPath, lastData, priorPointer, priorSnap)
			core.Warn(codexhooks.BlockedLine("dispatch", agent, mode), frictionLogPath, "dispatch")
			return emitDispatchResultW(agent, role, kind, composed, report, taskReport, "blocked", false, jsonjs.O("cause", "codex-hooks-review"), 0, sd, false, false, writer)
		}
	}
	sendCall := transport.Call{}
	sendWindow := ceiling.window(0, "send to be accepted", 15)
	if hcMode && amend {
		// An amendment cannot rely on an unguarded queue: hc does not prove
		// that a working CLI accepted the input. Bound the guarded send too.
		seconds := checkSecs
		if seconds <= 0 {
			seconds = 15
		}
		sendWindow = ceiling.window(time.Duration(seconds)*time.Second, "send to be accepted", 15)
		sendCall.Timeout = sendWindow.duration
	}
	snapshotCapWarned := false
	warnSnapshotCap := func(fields *jsonjs.Object) {
		if !amend && !snapshotCapWarned && fields != nil {
			if over, _ := fields.Get("git_snapshot_over_limit"); over == true {
				snapshotCapWarned = true
				core.Warn("Git snapshot exceeds the size cap; using mtime for the task audit", frictionLogPath, "dispatch")
			}
		}
	}
	gitFields := dispatchCaptureGit(sidecar, briefRaw, workerCwd, cwd, sd, role, ceiling, amend, priorPointer, inherited, env)
	warnSnapshotCap(gitFields)
	defer func() { gittree.Preserve(sidecar, gitFields) }()
	queuedHC := false
	busyRefusal := false
	queueEligible := hcMode && (amend || queue) && (kind == "pi" || kind == "claude")
	busyMessage := func() string {
		if amend {
			return fmt.Sprintf("worker %s is still working; amendment was not sent. Wait for it to settle, then dispatch again without --amend", agent)
		}
		return fmt.Sprintf("worker %s is still working; queued dispatch was not sent. Wait for it to settle, then dispatch again without --queue", agent)
	}
	var promptRep transport.Reply[string]
	// A send that proved receipt keeps its result even when its reply lands at
	// the ceiling. An unproven send that reached it takes the ordinary
	// not-received exit: JSON line, marker, sidecar and task state as any 15,
	// with the already-read sequence instead of a fresh transport read.
	sendNotReceivedAtCeiling := func() int {
		if hcbackend.SendRefusedBeforeWrite(promptRep.Err) {
			// The worker received nothing, so no task begins, although the
			// pointer stays for the inspection that the message names.
			beginWorkerTask = func() {}
		}
		return dispatchNotReceivedW(agent, role, kind, composed, report, taskReport, sd, sidecar, lane, model, effort, session, briefSHA, env, wasWorking, false, "the send did not prove receipt before the --no-wait ceiling", writer, before.Seq)
	}
	sendReachedCeiling := func(rep transport.Reply[string]) bool {
		return rep.Err != nil && sendWindow.abort()
	}
	refuseAgyLogin := func(screen string, screenOK bool) (int, bool) {
		if !agyStartupGate {
			return 0, false
		}
		ev := startup.EvaluateAgyLogin(screen, screenOK)
		if !ev.Refuses() {
			return 0, false
		}
		_ = restoreTaskDispatch(sd, agent, lastPath, lastData, priorPointer, priorSnap)
		state := preState.State
		if state == "" {
			state = agyStartupState
		}
		return dispatchStartupRefusal(agent, role, kind, composed, report, taskReport, state, ev, sd, writer), true
	}
	checkAgyLogin := func() (int, bool) {
		if !agyStartupGate {
			return 0, false
		}
		screen, screenOK := readScreen(svc, agent, "visible", nil)
		return refuseAgyLogin(screen, screenOK)
	}
	if code, refused := checkAgyLogin(); refused {
		return code
	}
	if checkOn && !hcMode && kind == "omp" && !wasWorking && !queue && !resend {
		initialArrival = armOMPDispatchArrival(svc, sd, agent, at(1), line, transcriptPathMarker(composed), ceiling)
		ompJournalArmed = initialArrival != nil
		// Native OMP event evidence is an additional arrival proof, never a
		// replacement for the journal, screen, provider or lifecycle guards.
		// It is armed before the send like the journal receipt and only reads
		// appended records bound to this launch generation. Observer absence
		// or failure leaves the established proof unchanged.
		if eventArrival, cleanup := armOMPEventArrival(svc, sd, agent, at(1), line, text, ceiling); eventArrival != nil {
			defer func() { cleanup() }()
			journalArrival := initialArrival
			initialArrival = func() bool {
				if journalArrival != nil && journalArrival() {
					return true
				}
				return eventArrival()
			}
		}
		ceiling.abort("OMP journal preflight", 10)
	}
	// Reconfirm the pinned identity and row immediately before the one
	// guarded send, inside the same bounded observation call. The observer
	// itself was armed before any write; this read cannot widen the budget.
	if managedCoreOMP {
		call, ok := dispatchObservationCall(ceiling)
		current, currentOK := readManagedOMPCoreID(svc, sd, agent, managedCoreID.address, call)
		identityConfirmed := ok &&
			currentOK &&
			sameManagedCoreID(current, managedCoreID) &&
			core.RosterLine(sd, agent) == line

		// This observation can spend the remaining budget even when
		// it proves the same terminal, session and roster row. An
		// inconclusive read can also spend the budget. Check the shared
		// clock once, after obtaining the evidence and before acting on
		// either outcome of the identity check.
		//
		// On expiry the deferred handler restores the claimed task
		// while the lifecycle lock is still held.
		ceiling.abort("worker identity reconfirm before the send", 10)

		if !identityConfirmed {
			_ = restoreTaskDispatch(sd, agent, lastPath, lastData, priorPointer, priorSnap)
			published = false // SOH-703 (F2): restored pointer supersedes the published one
			core.DieFriction("dispatch: managed native OMP identity changed before the send; nothing was sent", 2, frictionLogPath, "dispatch")
		}
	}
	// A Copilot dispatch refuses an expired shared ceiling at the actual
	// first-input boundary too: an ordinary pre-send step after the arming
	// check above (the Git capture is one) can spend the remainder, and the
	// existing code-10 recovery must restore the task before the input goes
	// out. The review guard below is not the gate for this — it returns
	// immediately for a kind or role it does not cover.
	if kind == "copilot" && checkOn && !hcMode {
		ceiling.abort("copilot session lookup", 10)
	}
	// SOH-535: last check before the prompt can reach the worker, after any
	// wait this dispatch took.
	reviewGuardRecheck()
	// Decide at the delivery boundary, even if the earlier sample was working.
	// These native profiles authorize only the terminal that passed the
	// roster identity check. A replacement with the same name is a new target.
	sendTarget := transport.Target{ID: agent}
	if managedCoreOMP || nativeInteractive {
		sendTarget = transport.Target{ID: at(1)}
	}
	promptRep = svc.Runtime.Send(context.Background(), sendTarget, transport.Send{Text: text, Queue: queue && !hcMode}, sendCall)
	if sendReachedCeiling(promptRep) {
		finishAgyDelivery()
		return sendNotReceivedAtCeiling()
	}

	if hcMode && !managedCoreOMP && !queuedHC && !busyRefusal && promptRep.Err != nil && promptRep.Err.Kind == transport.FailureBusy {
		if amend || queue {
			if queueEligible {
				queuedHC = true
				// SOH-535: the busy refusal wrote nothing, so the queued send
				// is this dispatch's first submission: re-probe before it, with
				// the same refusal shape as the send boundary above.
				reviewGuardRecheck()
				promptRep = svc.Runtime.Send(context.Background(), sendTarget, transport.Send{Text: text, Queue: true}, sendCall)
				if sendReachedCeiling(promptRep) {
					return sendNotReceivedAtCeiling()
				}
			} else {
				busyRefusal = true
				promptRep.Err.Message = busyMessage()
			}
		} else if hcSettled(svc, agent, timeoutRaw, timeoutGiven, sd, ctx, env, cwd, ceiling) {
			// SOH-535: the idle wait moved the send boundary; re-probe before
			// refreshing the baseline and retrying.
			reviewGuardRecheck()
			gitFields = dispatchGitFields(briefRaw, workerCwd, cwd, sd, role, ceiling, false, priorPointer, inherited, env)
			warnSnapshotCap(gitFields)
			if err := gittree.ReplaceBaseline(sidecar, gitFields); err != nil {
				promptRep.Err = &transport.Failure{Kind: transport.FailureBusy, Message: "could not persist refreshed Git baseline; the send was not retried"}
			} else {
				promptRep = svc.Runtime.Send(context.Background(), sendTarget, transport.Send{Text: text}, transport.Call{})
				if sendReachedCeiling(promptRep) {
					return sendNotReceivedAtCeiling()
				}
			}
		} else {
			promptRep.Err = &transport.Failure{Kind: transport.FailureBusy, Message: fmt.Sprintf("worker %s is still working after the idle wait; the send was not retried", agent)}
		}
	}

	// SOH-409, SOH-466: a first dispatch to a fresh codex worker whose guarded
	// send hc refused before typing anything (status mismatch or unsettled
	// startup) sends the same prompt once more when idle with a readable empty
	// composer. The task pointer, the sidecar and the composed prompt stand
	// as the first send left them; a refusal that stands falls into the
	// failure branch below with today's restoration and result.
	resentFirst := false
	if hcMode && promptRep.Err != nil && kind == "codex" && !amend && !queue && !queuedHC && !busyRefusal && !behavior.noResend &&
		priorPointer == nil && oldReport == "" && hcbackend.SendRefusedBeforeWrite(promptRep.Err) &&
		firstDispatchResendReady(svc, agent, kind, composed, ceiling) {
		// SOH-535: the readiness wait moved the send boundary and every send
		// so far was conclusively refused before it wrote, so the re-probe
		// refuses with the restoration the other late refusals perform.
		reviewGuardRecheck()
		promptRep = svc.Runtime.Send(context.Background(), transport.Target{ID: agent}, transport.Send{Text: text}, sendCall)
		if sendReachedCeiling(promptRep) {
			return sendNotReceivedAtCeiling()
		}
		if promptRep.Err == nil {
			resentFirst = true
			core.Warn(fmt.Sprintf("the first prompt to '%s' was refused before it was written; sent it once more", agent), frictionLogPath, "dispatch")
		}
	}

	restoredTaskReport := func() string {
		restoredReport := ""
		if restored := taskreport.ReadTaskReportPointer(sd, agent); restored != nil {
			if v, ok := restored.Get("task_report"); ok {
				restoredReport, _ = v.(string)
			}
		}
		return restoredReport
	}
	markSubmitFailed := func() string {
		restoredReport := restoredTaskReport()
		markerReport := restoredReport
		if markerReport == "" {
			markerReport = "-"
		}
		path := filepath.Join(sd, "wait", agent+".submit-failed")
		if err := writeNotReceivedMarker(path, fmt.Sprintf("%d %s %s\n", platform.Now().Unix(), briefSHA, markerReport)); err != nil {
			core.Warn(fmt.Sprintf("could not record the failed submission marker %s: %s", path, dispatchCauseOrUnknown(err)), frictionLogPath, "dispatch")
		}
		return restoredReport
	}
	if hcMode && promptRep.Err != nil && promptRep.Err.Kind == transport.FailureBlocked {
		// DJA-604 2b-3a: a person must answer the worker's prompt. Restore
		// the task state, like the codex-hooks-review block, and end with the
		// blocked result.
		_ = restoreTaskDispatch(sd, agent, lastPath, lastData, priorPointer, priorSnap)
		markSubmitFailed()
		return emitDispatchResultW(agent, role, kind, composed, report, taskReport, "blocked", false, jsonjs.O("cause", "hc-blocked"), 0, sd, false, false, writer)
	}
	if promptRep.Err != nil {
		finishAgyDelivery()
		_ = restoreTaskDispatch(sd, agent, lastPath, lastData, priorPointer, priorSnap)
		// The failed sidecar records the pointer's task_report after the
		// restoration — the task the pointer actually keeps; without a
		// restored pointer the field is absent.
		// A refused amendment or queued dispatch is not a submission: the
		// accepted task is still running, so its submit-failed state (or
		// absence of one) stays exactly as it was.
		restoredReport := ""
		if busyRefusal {
			restoredReport = restoredTaskReport()
		} else {
			restoredReport = markSubmitFailed()
		}
		if err := writeDispatchSidecarWithAuthorContext(authorContext, sidecar, kind, model, effort, restoredReport, briefSHA, "failed", "", session, role); err != nil {
			core.Warn(fmt.Sprintf("could not record the failed submission in the attempt sidecar %s: %s", sidecar, dispatchCauseOrUnknown(err)), frictionLogPath, "dispatch")
		}
		probe := dispatchInspectCommand(agent, env)
		warning := submitFailedWarning(promptRep.Err, probe)
		if busyRefusal {
			warning = promptRep.Err.Message
		}
		// SOH-685 correction: a failed hc pi send gets the selector
		// explanation when the failure-time screen read shows pi's
		// authentication selector — same exit code, no success-path read.
		// "nothing was sent" is claimed only when the failure proves no
		// byte reached the terminal; any other failure may have written.
		if hcMode && kind == "pi" && !busyRefusal {
			if msg := piLoginFailureMessage(env, agent, at(1), hcbackend.SendRefusedBeforeWrite(promptRep.Err)); msg != "" {
				warning = msg
			}
		}
		return writeDispatchError(agent, role, kind, composed, report, taskReport, sd, promptRep.Err.Message, 4, warning, writer)
	}
	ceilingSubmitted = true
	providerStopResult := func(d *provider.Detection) int {
		finishAgyDelivery()
		recordDispatchTask(sd, agent, role, brief, amend, env)
		return emitDispatchResultW(agent, role, kind, composed, report, taskReport, d.Status, amend, jsonjs.O("status", d.Status, "lane", lane, "model", model, "cause", d.Cause), 14, sd, false, false, writer)
	}
	if err := writeDispatchSidecarWithAuthorContext(authorContext, sidecar, kind, model, effort, taskReport, briefSHA, "accepted", "", session, role); err != nil {
		core.Warn(fmt.Sprintf("could not record the accepted submission in the attempt sidecar %s: %s; the prompt went out", sidecar, dispatchCauseOrUnknown(err)), frictionLogPath, "dispatch")
	}
	// SOH-619: with the send accepted, record the opencode worker's session
	// id while its directory still exists, so release --close can delete the
	// session after the worktree is removed. Best effort, like the sidecar
	// write above: it never fails the dispatch.
	if kind == "opencode" {
		// An account that cannot be read records nothing: the caller's
		// sessions are not the worker's.
		if accountEnv, err := spawn.LiveWorkerAccount(env, kind, rosterFields); err == nil {
			recordOpenCodeSession(sd, agent, at(6), at(7), accountEnv)
		} else {
			dropForeignOpenCodeSessionRecord(sd, agent, at(7))
		}
	}
	// Only an accepted submission ends the failed-submission protection: a
	// dispatch that stops before sending (a hooks review block, a restore)
	// keeps the marker, so wait still refuses the previous report.
	if !agyStartupGate {
		_ = os.Remove(filepath.Join(sd, "wait", agent+".submit-failed"))
	}
	// The review author warning fires once per dispatched review, after the
	// accepted write settled the author fields: advisory, never a refusal.
	if warning := reviewAuthorWarning(brief, role, sidecar, authorContext); warning != "" {
		core.Warn(warning, frictionLogPath, "dispatch")
	}
	gittree.Preserve(sidecar, gitFields)
	// Arrival updates rewrite the sidecar. Preserve the first identity on
	// early returns too, without replacing a check made by blocking wait.
	status, resent, enterSent := "submitted", false, false
	startedHC, _, _ := hcSendResult(promptRep.Value)
	if hcMode && queuedHC && !startedHC {
		status = "queued"
		if err := writeDispatchSidecarWithAuthorContext(authorContext, sidecar, kind, model, effort, taskReport, briefSHA, "accepted", "queued", session, role); err != nil {
			core.Warn(fmt.Sprintf("could not record the queued arrival in the attempt sidecar %s: %s; the dispatch result stands", sidecar, dispatchCauseOrUnknown(err)), frictionLogPath, "dispatch")
		}
		seq := before.Seq
		if seq == "" {
			seq = "-"
		}
		_ = writeQueuedMarker(filepath.Join(sd, "wait", agent+".queued"), fmt.Sprintf("%d %s %s\n", platform.Now().Unix(), seq, composed))

	} else if hcMode && managedCoreOMP {
		// A transport started flag or turn rise alone is not OMP receipt.
		// The observer receipt proves the exact composed brief reached the
		// interactive CLI in the pinned generation and completed a turn.
		// Only after the exact receipt and full identity reconfirmation can a
		// terminal's typed error be reported as a provider stop. A report
		// already on the worker takes precedence, and nothing is resent.
		var nativeProviderCause string
		arrived := waitDispatchArrival(time.Duration(checkSecs)*time.Second, env, func() bool {
			var received bool
			received, nativeProviderCause = managedCoreArrival()
			return received
		}, ceiling)
		if arrived && nativeProviderCause != "" && !nonEmpty(report) {
			return providerStopResult(&provider.Detection{Status: "provider-error", Cause: nativeProviderCause})
		}
		if !arrived {
			return dispatchNotReceivedW(agent, role, kind, composed, report, taskReport, sd, sidecar, lane, model, effort, session, briefSHA, env, wasWorking, false, "no interactive OMP input with a completed native turn under hc", writer)
		}
	} else if hcMode {
		// An accepted hc send proves arrival with its started flag or
		// a later turn rise. Only failed arrival allows a narrow visible
		// startup observation. This branch never sends a key or resends.
		started, sendTurn, sendTurnOK := hcSendResult(promptRep.Value)
		if amend && !started {
			_ = restoreTaskDispatch(sd, agent, lastPath, lastData, priorPointer, priorSnap)
			markSubmitFailed()
			return dispatchNotReceivedW(agent, role, kind, composed, report, taskReport, sd, sidecar, lane, model, effort, session, briefSHA, env, wasWorking, false, "hc did not confirm a started turn; inspect the worker before retrying", writer, before.Seq)
		}
		if !started && checkOn {
			// The proof must be read inside the window: each get is capped
			// to the remaining time and a result that returns after the
			// deadline does not count as arrival.
			arrived, arrivalState := hcTurnArrival(time.Duration(checkSecs)*time.Second, env, svc, agent, sendTurn, sendTurnOK, ceiling)
			if !arrived {
				if provider.StartupStopKind(kind) && (arrivalState == "idle" || arrivalState == "done") && !nonEmpty(report) {
					frame := readDispatchObservation(svc, agent, "visible", nil, ceiling, false)
					if visible, ok := provider.StartupStopScreen(frame, true); ok {
						if d := provider.StartupProviderStop(kind, arrivalState, visible); d != nil && !nonEmpty(report) {
							return providerStopResult(d)
						}
					}
				}
				return dispatchNotReceivedW(agent, role, kind, composed, report, taskReport, sd, sidecar, lane, model, effort, session, briefSHA, env, wasWorking, false, "no turn started under hc", writer)
			}
		}
	} else if checkOn {
		boundedOMP := ompJournalArmed && ceiling != nil
		lastArrivalSeq := preSeq
		notReceived := func(why string) int {
			finishAgyDelivery()
			if boundedOMP {
				return dispatchNotReceivedW(agent, role, kind, composed, report, taskReport, sd, sidecar, lane, model, effort, session, briefSHA, env, wasWorking, false, why, writer, lastArrivalSeq)
			}
			return dispatchNotReceivedW(agent, role, kind, composed, report, taskReport, sd, sidecar, lane, model, effort, session, briefSHA, env, wasWorking, false, why, writer)
		}
		// notReceivedHeld is the guard's variant of the same not-received
		// result: identical JSON, sidecar and pointers, but the marker
		// records the hold token where a prompt path could occur, so no
		// later wait rebuilds a retry path from the pointer fallback.
		notReceivedHeld := func(why string) int {
			finishAgyDelivery()
			if boundedOMP {
				return dispatchNotReceivedW(agent, role, kind, composed, report, taskReport, sd, sidecar, lane, model, effort, session, briefSHA, env, wasWorking, true, why, writer, lastArrivalSeq)
			}
			return dispatchNotReceivedW(agent, role, kind, composed, report, taskReport, sd, sidecar, lane, model, effort, session, briefSHA, env, wasWorking, true, why, writer)
		}
		// SOH-535: a legacy submission after the arrival wait (the Enter on
		// a prompt the composer holds, or a repeated prompt) goes out while
		// the first send's receipt is unknown. The guard may then neither
		// restore the task state nor claim nothing was sent: a refusal here
		// suppresses the further submission and keeps the uncertain-delivery
		// result and pointers exactly as the failed arrival left them, with
		// the not-received marker recording waitpkg.PromptHoldMarker where a
		// prompt path could occur, so no later wait rebuilds one from the
		// pointer fallback and presses Enter for the held review (the hold
		// covers the post-probe ceiling exits as well as the refusals).
		// Equality refuses under every mode; late dirt refuses under strict,
		// warns once under warn and is never probed under off.
		reviewGuardSuppressRetry := func() (int, bool) {
			if !reviewGuard.Applicable {
				return 0, false
			}
			equal, dirty := reviewGuardRecheckProbe(reviewGuard, env, reviewGuardProbeWindow(ceiling))
			ancestry := ""
			if equal == "" {
				ancestry = reviewGuard.RecheckAncestry(env, reviewGuardProbeWindow(ceiling))
			}
			if equal == "" && ancestry == "" && dirty == "" {
				if ceiling.softHit("the review worktree recheck") {
					return notReceivedHeld("no arrival proof before the --no-wait ceiling"), true
				}
				return 0, false
			}
			if equal == "" && findings.Mode != "strict" {
				if ancestry != "" {
					core.Warn(ancestry, frictionLogPath, "dispatch")
					reviewGuard.AncestryMessage = ancestry
				}
				if dirty != "" {
					core.Warn(dirty, frictionLogPath, "dispatch")
					reviewGuard.DirtyMessage = dirty
				}
				if ceiling.softHit("the review worktree recheck") {
					return notReceivedHeld("no arrival proof before the --no-wait ceiling"), true
				}
				return 0, false
			}
			if equal == "" {
				if ancestry != "" {
					dirty = ancestry
				}
				core.Warn(dirty+" (brief_lint=strict): the retry was suppressed, delivery stays unconfirmed; the prompt may have arrived, so the task state was left in place", frictionLogPath, "dispatch")
			} else {
				core.Warn(reviewGuardEqualSuppression(reviewGuard), frictionLogPath, "dispatch")
			}
			return notReceivedHeld("the review worktree guard refusing a further submission"), true
		}
		window := time.Duration(checkSecs) * time.Second
		arrivalState := preState.State
		arrivalStateRead := func() stateProbe {
			if !boundedOMP {
				return readState(svc, agent, transport.Call{Timeout: herdr.Timeout})
			}
			st := readOMPDispatchState(svc, agent, ceiling)
			if st.Seq != "" {
				lastArrivalSeq = st.Seq
			}
			return st
		}
		arrived := func() bool {
			if boundedOMP && !ompDispatchEvidenceCurrent(context.Background(), ceiling) {
				return false
			}
			reportExists := nonEmpty(report)
			if boundedOMP && !ompDispatchEvidenceCurrent(context.Background(), ceiling) {
				return false
			}
			if reportExists {
				return true
			}
			st := arrivalStateRead()
			if !boundedOMP || st.State != "" {
				arrivalState = st.State
			}
			return (st.State == "working" || st.State == "blocked") && preSeq != "" && st.Seq != "" && st.Seq != preSeq
		}
		promptEvidence := func() bool {
			screen, _ := readScreen(svc, agent, "recent-unwrapped", intPtr(40))
			return provider.PromptEvidence(screen, composed)
		}
		if !wasWorking && !waitDispatchArrivalExtra(window, env, arrived, initialArrival, &copilotPhaseDeadline, ceiling) {
			const ceilingReason = "no arrival proof before the --no-wait ceiling"
			ceilingHit := func() bool { return ceiling.softHit("prompt arrival") }
			frame := readDispatchObservation(svc, agent, "visible", nil, ceiling, boundedOMP)
			if ceilingHit() {
				return notReceived(ceilingReason)
			}
			screen := frame.Value
			if code, refused := refuseAgyLogin(screen, frame.Valid && frame.Err == nil); refused {
				return code
			}
			// A plan refusal leaves the pointer in the composer. Neither an
			// Enter nor a resend can change the subscription's model settings.
			// Reuse the arrival state and the existing visible frame so this
			// check does not advance observation before the composer retry.
			reportExists := nonEmpty(report)
			if boundedOMP && ceilingHit() {
				return notReceived(ceilingReason)
			}
			if !reportExists {
				d := core.ProviderDetectTextsWithStreamGate(arrivalState, screen, core.Cfg(ctx, "provider_capacity_texts", "", env), core.Cfg(ctx, "provider_error_texts", "", env), provider.NoStreamProvenance)
				if d != nil {
					if !core.IsModelPlanError(d.Cause) && d.Status != "provider-refusal" && d.Cause != provider.LostConnectionCause {
						d = nil
					}
				} else if visible, ok := provider.StartupStopScreen(frame, false); ok {
					d = provider.StartupProviderStop(kind, arrivalState, visible, lastVisible, priorRecent)
				}
				if boundedOMP && ceilingHit() {
					return notReceived(ceilingReason)
				}
				if d != nil {
					return providerStopResult(d)
				}
			}
			if boundedOMP && reportExists {
				// A timely report already proves arrival, even if no screen
				// subprocess fit in the remainder of the no-wait budget.
			} else if firstEnterReady(kind, screen, composed) {
				// A recognized composer still holds this exact composed prompt
				// path: the prompt is typed and not sent. A report, a read, the
				// history or a dialog never authorizes the Enter on an empty or
				// unrelated draft; an unrecognized region is not positive proof.
				if ui := provider.DialogUI(kind, screen); ui != "" {
					// A known trust/approval/question UI is up: the Enter would
					// be its input — no key, delivery not-received.
					return notReceived("its " + ui + " dialog")
				}
				if code, suppressed := reviewGuardSuppressRetry(); suppressed {
					return code
				}
				if sendAgentKey(svc, agent, "enter") {
					enterSent = true
					core.Warn(fmt.Sprintf("prompt to '%s' sat in the input box; sent Enter", agent), frictionLogPath, "dispatch")
					if !waitDispatchArrival(window, env, arrived, ceiling) {
						return notReceived("an Enter on the text left in its input box")
					}
				} else {
					// The send-key call failed: the input is failed and
					// unverified — do not claim the Enter sent.
					core.Warn(fmt.Sprintf("prompt to '%s' sat in the input box; its Enter failed", agent), frictionLogPath, "dispatch")
					return notReceived("a failed Enter on the text left in its input box")
				}
			} else {
				readVisible := func() (string, bool) {
					if !boundedOMP {
						return readScreen(svc, agent, "visible", nil)
					}
					frame := readDispatchObservation(svc, agent, "visible", nil, ceiling, true)
					return frame.Value, frame.Valid && frame.Err == nil
				}
				staleAuth := staleAuthBlock(arrivalStateRead, readVisible, H0, preSeq, enterSent, resent)
				if boundedOMP && ceilingHit() {
					return notReceived(ceilingReason)
				}
				if staleAuth {
					return notReceived("its block on a provider auth error")
				}
				// The text can land in the composer between the first arrival
				// check and this retry: re-read the actual input region right
				// before the retry and act only on a recognized composer.
				resendScreen, resendScreenOK := readVisible()
				if boundedOMP && ceilingHit() {
					return notReceived(ceilingReason)
				}
				if code, refused := refuseAgyLogin(resendScreen, resendScreenOK); refused {
					return code
				}
				H0 = strconv.FormatUint(uint64(waitpkg.CksumField(resendScreen)), 10)
				resendState := arrivalStateRead()
				if boundedOMP && ceilingHit() {
					return notReceived(ceilingReason)
				}
				if ui := provider.DialogUI(kind, resendScreen); ui != "" {
					// A known trust/approval/question UI on the screen: it
					// takes no Enter from here (the Enter would answer it)
					// and no repeated prompt — keep the delivery uncertain and
					// leave the pane to be read; the wait phase owns the dialog
					// (question result or the opt-in auto-approve).
					return notReceived("its " + ui + " dialog")
				}
				if resendState.State == "blocked" && !(preSeq != "" && resendState.Seq != "" && preSeq != resendState.Seq) {
					// A blocked target is on a dialog the screen rules could
					// not name: it takes no Enter from here and no repeated
					// prompt — end not-received and leave the pane to be read.
					return notReceived("its block on a dialog")
				}
				region, recognized := provider.ComposerRegion(kind, resendScreen)
				reportExists := (resendScreenOK || boundedOMP) && nonEmpty(report)
				if boundedOMP && ceilingHit() {
					return notReceived(ceilingReason)
				}
				if !resendScreenOK && !reportExists {
					return notReceived("an unreadable input region")
				}
				if reportExists || transcriptArrival() || ((resendState.State == "working" || resendState.State == "blocked") && preSeq != "" && resendState.Seq != "" && preSeq != resendState.Seq) {
					// Receipt can arrive between the deadline and this final read.
					// Preserve the original sequence baseline; never resend it.
				} else if recognized && provider.ComposerHoldsPathFor(kind, region, composed) {
					// This exact composed prompt path is in the recognized
					// composer: the text landed after the arrival check. Send
					// only the bounded Enter and never duplicate the text.
					if code, suppressed := reviewGuardSuppressRetry(); suppressed {
						return code
					}
					if sendAgentKey(svc, agent, "enter") {
						enterSent = true
						core.Warn(fmt.Sprintf("prompt to '%s' reached its input after the arrival check; sent Enter without resending", agent), frictionLogPath, "dispatch")
						if !waitDispatchArrival(window, env, arrived, ceiling) {
							return notReceived("an Enter on the text left in its input box")
						}
					} else {
						// The send-key call failed: the input is failed and
						// unverified — do not claim the Enter sent.
						core.Warn(fmt.Sprintf("prompt to '%s' reached its input after the arrival check; its Enter failed", agent), frictionLogPath, "dispatch")
						return notReceived("a failed Enter on the text left in its input box")
					}
				} else if provider.ScreenShowsPath(resendScreen, composed) || !recognized || !dispatchComposerEmpty(kind, region) || (resendState.State != "idle" && resendState.State != "done") {
					// This path is visible on the screen but outside the
					// recognized composer — in the history above an empty or
					// unrelated composer, or on a screen whose input region is
					// not recognized: the delivery is uncertain. No Enter and
					// no repeated text; read the pane instead.
					return notReceived("an unconfirmed input region")
				} else {
					// Repeating text requires a readable, recognized empty
					// composer and no trace in the readable recent screen.
					// Failed or clipped reads never prove nondelivery.
					recent, recentOK := readScreen(svc, agent, "recent-unwrapped", intPtr(40))
					if !recentOK || provider.ScreenShowsPath(recent, composed) {
						return notReceived("an unconfirmed recent screen")
					}
					if behavior.noResend {
						return notReceived("unconfirmed arrival without a resend")
					}
					if code, suppressed := reviewGuardSuppressRetry(); suppressed {
						return code
					}
					core.Warn(fmt.Sprintf("prompt to '%s' did not arrive; sending it once more", agent), frictionLogPath, "dispatch")
					if svc.Runtime.Send(context.Background(), transport.Target{ID: agent}, transport.Send{Text: text}, transport.Call{}).Err == nil {
						resent = true
						if !waitDispatchArrivalExtra(window, env, arrived, transcriptArrival, &copilotPhaseDeadline, ceiling) {
							return notReceived("one resend")
						}
					} else {
						return notReceived("one resend")
					}
				}
			}
		}
		finishAgyDelivery()
		if wasWorking {
			ok := waitDispatchArrivalExtra(window, env, arrived, func() bool {
				return promptEvidence() || transcriptArrival()
			}, &copilotPhaseDeadline, ceiling)
			if !ok && settleSecs > 0 {
				// Some CLIs hold a prompt sent during a turn in a queue they do
				// not show: wait up to prompt_settle_seconds for that turn to end, then
				// look for the arrival once more. After the turn only a new working turn
				// or the report counts: a path in the scrollback of an idle agent is not
				// a queued prompt (the next wait would read it as stuck in the input).
				ok = waitWorkingTurnEnd(agent, preSeq, time.Duration(settleSecs)*time.Second, env, svc, ceiling) &&
					waitDispatchArrival(window, env, arrived, ceiling)
			}
			if !ok && noWait {
				// The text was typed: the CLI may run it when the turn ends. Record the
				// new task before leaving so status, wait and the pane show it.
				recordDispatchTask(sd, agent, role, brief, amend, env)
				return dispatchNotReceivedW(agent, role, kind, composed, report, taskReport, sd, sidecar, lane, model, effort, session, briefSHA, env, true, false, whyWorkingNoEvidence, writer)
			}
			if !ok {
				// A target that was already working may have taken the prompt without
				// showing it (a codex right after spawn --fresh): the blocking dispatch
				// records the marker and the warning as --no-wait does, then waits for
				// the report the way soho wait would, which reads that marker.
				markNotReceivedWithRole(agent, role, composed, sd, sidecar, kind, model, effort, taskReport, session, briefSHA, env, true, false)
				warnNotReceived(agent, whyWorkingNoEvidence, true, true, false)
			} else if st := readState(svc, agent, transport.Call{Timeout: herdr.Timeout}); !(nonEmpty(report) || ((st.State == "working" || st.State == "blocked") && preSeq != "" && st.Seq != "" && preSeq != st.Seq)) {
				status = "queued"
				if err := writeDispatchSidecarWithAuthorContext(authorContext, sidecar, kind, model, effort, taskReport, briefSHA, "accepted", "queued", session, role); err != nil {
					core.Warn(fmt.Sprintf("could not record the queued arrival in the attempt sidecar %s: %s; the dispatch result stands", sidecar, dispatchCauseOrUnknown(err)), frictionLogPath, "dispatch")
				}
				seq := st.Seq
				if seq == "" {
					seq = "-"
				}
				_ = writeQueuedMarker(filepath.Join(sd, "wait", agent+".queued"), fmt.Sprintf("%d %s %s\n", platform.Now().Unix(), seq, composed))
				fmt.Fprintf(platform.Stderr, "soho: prompt queued: '%s' is working; it takes the prompt when its turn ends\n", agent)
			}
		}
	} else {
		finishAgyDelivery()
	}
	// Before the wait for the report, which can take hours.
	beginWorkerTask()
	recordDispatchTask(sd, agent, role, brief, amend, env)
	gittree.Preserve(sidecar, gitFields)
	var last *jsonjs.Object
	if noWait && checkOn && !hcMode && status != "queued" {
		status, last = noWaitObservation(agent, role, kind, lane, model, report, env, svc, ctx, priorAuth, ceiling, ompJournalArmed)
	}
	// Delivery and pointer restoration are complete. Waiting for a report
	// must not reserve the worker against release or a later dispatch.
	unlockLifecycle()
	waitCode := 0
	if !noWait {
		old := platform.Stdout
		var buf bytes.Buffer
		platform.Stdout = &buf
		waitpkg.SetFrictionLogFile(frictionLogPath)
		func() {
			defer func() {
				value := recover()
				if value == nil {
					return
				}
				if exitErr, ok := value.(*platform.ExitError); ok && !exitErr.Friction {
					if exitErr.Msg == "" {
						core.RecordFrictionError("", exitErr.Code, frictionLogPath, "dispatch")
						_, _ = fmt.Fprint(platform.Stderr, "soho: \n")
					} else {
						exitErr.Friction = true
					}
				}
				panic(value)
			}()
			waitCode = dispatchWaitFor([]string{agent}, sd, ctx, env, parseTimeout(timeoutRaw), false, cwd)
		}()
		platform.Stdout = old
		lines := strings.Split(strings.TrimSpace(buf.String()), "\n")
		if len(lines) > 0 {
			if value, e := jsonjs.Parse([]byte(lines[len(lines)-1])); e == nil {
				last, _ = value.(*jsonjs.Object)
			}
		}
	}
	if compactFailed {
		if last == nil {
			last = jsonjs.O()
		}
		last.Set("compact", "failed")
	}
	resultCode := emitDispatchResultW(agent, role, kind, composed, report, taskReport, status, amend, last, waitCode, sd, enterSent, resent, writer, resentFirst)
	return resultCode
}

// recordOpenCodeSession is the dispatch side of SOH-619: right after an
// accepted send it resolves the worker's opencode session, while the
// worker's directory still exists, and records its id for release. The
// lookup and the write are best effort: an unreadable start time, a gone
// directory, an absent opencode state, an ambiguous or failed listing or a
// failed write never fails nor refuses the dispatch. A lookup that finds
// nothing keeps an id recorded for this same generation; a record left by
// an earlier generation of the name is removed instead, because release
// --close would delete that worker's session. Only a failed write warns.
// env is the environment of the worker's account.
func recordOpenCodeSession(sd, agent, wdir, started string, env platform.Env) {
	if wdir == "" {
		return
	}
	if info, err := os.Stat(wdir); err != nil || !info.IsDir() {
		return
	}
	dbPath, tabsPath := opencodestate.Paths(env)
	if !stateFileExists(dbPath) && !stateFileExists(tabsPath) {
		return
	}
	notBefore, err := time.ParseInLocation("20060102T150405", started, time.Local) // core.NowStamp's layout
	if err != nil {
		return
	}
	id, found, err := opencodestate.FindWorkerSession(env, wdir, notBefore)
	if err != nil || !found || id == "" {
		dropForeignOpenCodeSessionRecord(sd, agent, started)
		return
	}
	if err := opencodestate.RecordSession(sd, agent, started, id); err != nil {
		core.Warn(fmt.Sprintf("dispatch: the opencode session %s of '%s' was not recorded (%v); release --close will look it up in the worker's directory", id, agent, err), frictionLogPath, "dispatch")
	}
}

// dropForeignOpenCodeSessionRecord removes a record the dispatch found but
// that cannot name this worker's session: an earlier generation wrote it
// (its start stamp differs), or it is unreadable or in an older format. A
// record of this same generation stands, so a failed or ambiguous lookup
// still lets release --close delete the session by id. Best effort and
// silent: the dispatch only warns about a failed write.
func dropForeignOpenCodeSessionRecord(sd, agent, started string) {
	record, found, err := opencodestate.ReadSessionRecord(sd, agent)
	if err == nil && found && record.Started == started {
		return
	}
	path := opencodestate.SessionRecordPath(sd, agent)
	if path == "" {
		return
	}
	_ = os.Remove(path)
}

// dispatchNativeArg reports an option in a roster args column, up to the
// "--" that ends the options.
func dispatchNativeArg(args, want string) bool {
	for _, token := range strings.Fields(args) {
		if token == "--" {
			return false
		}
		if token == want || strings.HasPrefix(token, want+"=") {
			return true
		}
	}
	return false
}

func containsWord(list, word string) bool {
	for _, item := range strings.Fields(list) {
		if item == word {
			return true
		}
	}
	return false
}

// compactDispatchStep runs the compact step behind dispatch --compact.
// compactRun reports some failures (a busy or dead worker, a failed send,
// a /compact that stayed in the codex composer after two Enters) with a
// DieFriction panic, which would skip the dispatch's own "did not finish"
// note on its way to the CLI boundary; the panic is re-raised only after
// the note is printed, so the boundary still prints the compact message and
// records the friction line.
func compactDispatchStep(agent, pane, kind, role, lane, model string, timeoutMS int64, ctx *core.Config, env platform.Env, cwd string, ompRecoveryProof ...*managedOMPCoreID) compactStepResult {
	defer func() {
		value := recover()
		if value == nil {
			return
		}
		exitErr, ok := value.(*platform.ExitError)
		if !ok {
			panic(value)
		}
		fmt.Fprintf(platform.Stderr, "soho: dispatch: the compact step of '%s' did not finish (exit %d); the brief was not sent\n", agent, exitErr.Code)
		panic(value)
	}()
	return compactRunWithScreens(agent, pane, kind, role, lane, model, timeoutMS, ctx, env, cwd, true, ompRecoveryProof...)
}

// compactTimeoutSeconds renders a millisecond count in the numberSeconds
// form the peer package uses for timeout messages: whole seconds when the
// value divides, a decimal otherwise (1500 -> 1.5).
func compactTimeoutSeconds(ms int64) string {
	if ms%1000 == 0 {
		return strconv.FormatInt(ms/1000, 10)
	}
	return strings.TrimRight(strings.TrimRight(fmt.Sprintf("%.3f", float64(ms)/1000), "0"), ".")
}

// compactPhaseDispatchOptions names the F11 wrapper's parameters: the
// dispatch's own fields plus the state dir the marker lives in.
type compactPhaseDispatchOptions struct {
	Agent     string
	Pane      string
	Kind      string
	Role      string
	Lane      string
	Model     string
	Brief     string
	SD        string
	TimeoutMS int64
	Ctx       *core.Config
	Env       platform.Env
	Cwd       string
	// OMPRecoveryProof carries the dispatch's own editor proof over a
	// pending first-use recovery into the compact phase (GitHub #62
	// review F2); nil outside the managed OMP recovery path.
	OMPRecoveryProof *managedOMPCoreID
	// JSONWriter is the SOH-769 stdout JSON writer, built at flag parse
	// with the --format choice; the zero value is detailed. Only the
	// emit seams use it; no business path receives a format value.
	JSONWriter dispatchWriter
}

// compactPhaseDispatch wraps compactDispatchStep with the F11 marker: the
// claim stands before the phase sends anything, and the claimed token is
// removed when the phase exits (a success, a failure and the re-raised panic
// included), before any task state is written or the brief is sent. Only a
// kill that skips the cleanup (SIGKILL) leaves the record, where status
// reads it as compact-interrupted. A phase that succeeded but whose marker
// could not be removed (a later token, an unreadable file, a lock panic)
// aborts with 4 before the brief: the standing marker still denies the send,
// and a different token never authorizes this dispatch's send.
// dispatchCompactPhase is the phase dispatch runs; tests replace it to control
// the screen the context check reads after the compaction.
var dispatchCompactPhase = compactPhaseDispatch

func compactPhaseDispatch(opts compactPhaseDispatchOptions) compactStepResult {
	absBrief := opts.Brief
	if p, err := filepath.Abs(opts.Brief); err == nil {
		absBrief = p
	}
	token := core.CompactPhaseClaim(core.CompactPhaseClaimOptions{SD: opts.SD, Agent: opts.Agent, Pane: opts.Pane, Brief: absBrief, Env: opts.Env})
	fmt.Fprintf(platform.Stderr, "soho: dispatch: compacting '%s' before sending the brief; status shows this phase\n", opts.Agent)
	// removeMarker captures the cleanup's outcome, a lock panic included
	// (recorded, never allowed to replace the phase's own error on the panic
	// path).
	removeMarker := func() error {
		return func() (err error) {
			defer func() {
				if v := recover(); v != nil {
					err = fmt.Errorf("cleanup panic: %v", v)
				}
			}()
			return core.CompactPhaseRemove(opts.SD, opts.Agent, token)
		}()
	}
	result := func() compactStepResult {
		defer func() {
			if r := recover(); r != nil {
				// A failed phase keeps its own error; the cleanup failure is
				// only recorded.
				if err := removeMarker(); err != nil {
					core.Warn(fmt.Sprintf("dispatch: the compact-phase marker of '%s' was not removed: %v", opts.Agent, err), frictionLogPath, "dispatch")
				}
				panic(r)
			}
		}()
		return compactDispatchStep(opts.Agent, opts.Pane, opts.Kind, opts.Role, opts.Lane, opts.Model, opts.TimeoutMS, opts.Ctx, opts.Env, opts.Cwd, opts.OMPRecoveryProof)
	}()
	// CompactPhaseRemove treats absence as success for ordinary cleanup.
	// Recovery requires evidence that our own marker was still present.
	markerVerified := false
	if result.PiFailure != nil {
		marker, err := core.CompactPendingReadInspect(core.CompactPendingPath(opts.SD, opts.Agent))
		markerVerified = err == nil && marker.Token == token
	}
	if err := removeMarker(); err != nil {
		core.Warn(fmt.Sprintf("dispatch: the compact-phase marker of '%s' was not removed: %v", opts.Agent, err), frictionLogPath, "dispatch")
		if result.Code == 0 {
			core.DieFriction(fmt.Sprintf("dispatch: the compact phase of '%s' finished, but its marker could not be removed (%v); the brief was not sent", opts.Agent, err), 4, frictionLogPath, "dispatch")
		}
	} else {
		result.PhaseMarkerRemoved = markerVerified
	}
	return result
}

func dispatchCompactFailure(options compactPhaseDispatchOptions, result compactStepResult, amend bool) int {
	agent, timeoutMS := options.Agent, options.TimeoutMS
	if result.PiFailure != nil {
		core.Warn(fmt.Sprintf("compact: '%s' reported %q; nothing was compacted", agent, result.PiFailure.Line), frictionLogPath, "compact")
		emitCompactPiFailure(result.PiFailure.JSON, options.JSONWriter)
	}
	fmt.Fprintf(platform.Stderr, "soho: dispatch: the compact step of '%s' did not finish (exit %d); the brief was not sent\n", agent, result.Code)
	if result.PiFailure != nil && result.PiFailure.TerminalFailure && result.PhaseMarkerRemoved {
		if amend {
			fmt.Fprintln(platform.Stderr, "soho: dispatch: keep the current worker to preserve the open task. After it settles, retry the amendment without --compact.")
		} else {
			target := reopenShellQuote(agent)
			fmt.Fprintf(platform.Stderr, "soho: dispatch: after the worker settles and you save any draft, run soho reopen %s. Then run soho dispatch %s %s --role %s.\n",
				target, target, reopenShellQuote(options.Brief), reopenShellQuote(options.Role))
		}
	}
	if result.Code == 9 && result.PiFailure == nil {
		warning := fmt.Sprintf("dispatch: compact of '%s' timed out after %ss (compact_timeout=%d); the brief was not sent", agent, compactTimeoutSeconds(timeoutMS), timeoutMS)
		if result.Screens != "" {
			warning += "; screens saved to " + result.Screens
		}
		core.Warn(warning, frictionLogPath, "dispatch")
	}
	return result.Code
}

// compactPiWorker carries only the observed identity and readiness fields.
// Runtime.Get projects away the identity that the fallback needs.
type compactPiWorker struct {
	SessionKind  string
	SessionValue string
	Terminal     string
	Idle         bool
}

func readCompactPiWorker(ctx context.Context, svc transport.Services, agent, pane string) compactPiWorker {
	rep := svc.Legacy.AgentGetRaw(ctx, transport.Target{ID: agent}, transport.Call{Timeout: herdr.Timeout})
	if !rep.Valid || rep.Err != nil || ctx.Err() != nil {
		return compactPiWorker{}
	}
	var response struct {
		Result struct {
			Agent struct {
				Name     string `json:"name"`
				Pane     string `json:"pane_id"`
				Kind     string `json:"agent"`
				State    string `json:"agent_status"`
				Terminal string `json:"terminal_id"`
				Ready    *bool  `json:"interactive_ready"`
				Session  struct {
					Kind  string `json:"kind"`
					Value string `json:"value"`
				} `json:"agent_session"`
			} `json:"agent"`
		} `json:"result"`
	}
	if err := json.Unmarshal([]byte(rep.Value), &response); err != nil {
		return compactPiWorker{}
	}
	live := response.Result.Agent
	if live.Name != agent || pane == "" || live.Pane != pane || live.Kind != "pi" ||
		live.Session.Kind == "" || live.Session.Value == "" {
		return compactPiWorker{}
	}
	return compactPiWorker{
		SessionKind: live.Session.Kind, SessionValue: live.Session.Value, Terminal: live.Terminal,
		Idle: live.State == "idle" && (live.Ready == nil || *live.Ready),
	}
}

func compactPiFallbackReady(failure *compactPiFailure, svc transport.Services, sd, agent, pane, rosterRow string, ceiling *dispatchWaitBudget) bool {
	initial := failure.Worker
	if !initial.Idle || failure.Deadline.IsZero() {
		return false
	}
	deadline := failure.Deadline
	if limit := time.Now().Add(herdr.Timeout); limit.Before(deadline) {
		deadline = limit
	}
	if ceiling != nil && ceiling.deadline.Before(deadline) {
		deadline = ceiling.deadline
	}
	ctx, cancel := context.WithDeadline(context.Background(), deadline)
	defer cancel()
	stateClear := func() bool {
		if ctx.Err() != nil || core.RosterLine(sd, agent) != rosterRow {
			return false
		}
		paths := []string{core.CompactPendingPath(sd, agent)}
		for _, suffix := range []string{".queued", ".not-received", ".submit-failed"} {
			paths = append(paths, filepath.Join(sd, "wait", agent+suffix))
		}
		for _, path := range paths {
			if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
				return false
			}
		}
		return ctx.Err() == nil
	}
	if !stateClear() || readCompactPiWorker(ctx, svc, agent, pane) != initial {
		return false
	}
	screen := svc.Runtime.Read(ctx, transport.Target{ID: agent}, transport.Read{Source: "visible"}, transport.Call{Timeout: herdr.Timeout})
	return screen.Valid && screen.Err == nil && compactPiEmptyScreen(screen.Value) &&
		readCompactPiWorker(ctx, svc, agent, pane) == initial && stateClear()
}

func compactPiEmptyScreen(screen string) bool {
	start, end, ok := provider.ComposerRegionBounds("pi", screen)
	if !ok || provider.DialogUI("pi", screen) != "" {
		return false
	}
	lines := strings.Split(strings.ReplaceAll(screen, "\r\n", "\n"), "\n")
	// Unlike the general Pi composer recognizer, recovery accepts only
	// plain borders. A spinner or another activity label denies reception.
	for _, border := range []string{lines[start-1], lines[end]} {
		if strings.Trim(strings.TrimSpace(border), "─") != "" {
			return false
		}
	}
	for _, line := range provider.LastNonEmptyLines(screen, 15) {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "Steering:") || strings.HasPrefix(line, "Follow-up:") || strings.HasPrefix(line, "↳") {
			return false
		}
	}
	return dispatchComposerEmpty("pi", lines[start:end])
}

// writeDispatchSidecarWithTask records the attempt and its durable task report
// and brief hash on every submission update.
func writeDispatchSidecarWithTask(path, kind, model, effort, taskReport, briefSHA, submission, arrival, session string, roles ...string) error {
	return writeDispatchSidecarWithAuthorContext(dispatchAuthorContext{}, path, kind, model, effort, taskReport, briefSHA, submission, arrival, session, roles...)
}

// writeDispatchSidecarAttempt records the first sidecar write of a dispatch:
// the attempt, its durable task report and brief hash, the Class variants
// IDs captured from the dispatched brief (SOH-534) and the round identity
// record of SOH-562. The IDs are this attempt's own, never read back from a
// sidecar already at the path, so a retry, a new attempt or another dispatch
// cannot inherit them.
func writeDispatchSidecarAttempt(ctx dispatchAuthorContext, path, kind, model, effort, taskReport, briefSHA, session, role string, classVariantIDs []string, roundRecords ...*dispatchRoundIdentity) error {
	return withDispatchAuthor(path, role, func() error {
		if err := writeDispatchSidecar(path, kind, model, effort, "attempted", "", session); err != nil {
			return err
		}
		if err := addTaskToSidecarWithClassVariants(path, taskReport, briefSHA, classVariantIDs, role); err != nil {
			return err
		}
		return addDispatchRoundIdentity(path, firstDispatchRoundRecord(roundRecords))
	}, ctx)
}

func writeDispatchSidecarWithAuthorContext(ctx dispatchAuthorContext, path, kind, model, effort, taskReport, briefSHA, submission, arrival, session string, roles ...string) error {
	role := dispatchSidecarRole(path)
	if len(roles) > 0 {
		role = roles[0]
	}
	// SOH-534: a submission or arrival rewrite of the same attempt keeps the
	// Class variants IDs recorded at its first write. Read them before
	// dispatch.WriteSidecar replaces the sidecar, and only from a sidecar
	// that still carries this attempt's digest and role: a path reused by
	// another dispatch must not hand its IDs over. The round identity record
	// of SOH-562 rides the same rule: read here, written back after the
	// rewrite, and only from the attempt's own sidecar.
	classVariantIDs := sidecarClassVariantIDs(path, briefSHA, role)
	roundRecord := sidecarDispatchRoundIdentity(path, briefSHA, role)
	return withDispatchAuthor(path, role, func() error {
		if err := writeDispatchSidecar(path, kind, model, effort, submission, arrival, session); err != nil {
			return err
		}
		if err := addTaskToSidecarWithClassVariants(path, taskReport, briefSHA, classVariantIDs, role); err != nil {
			return err
		}
		return addDispatchRoundIdentity(path, roundRecord)
	}, ctx)
}

// addTaskToSidecarWithClassVariants preserves the durable task report, brief
// hash and Class variants IDs on the sidecar just written by
// dispatch.WriteSidecar.
func addTaskToSidecarWithClassVariants(path, taskReport, briefSHA string, classVariantIDs []string, roles ...string) error {
	if taskReport == "" && briefSHA == "" && len(classVariantIDs) == 0 {
		return nil
	}
	// The sidecar is read and rewritten without following a link
	// (DJA-443), in the scratch reports dir and in the state dir alike.
	raw, err := core.ReadScratchReport(path)
	if err != nil {
		return err
	}
	value, err := jsonjs.Parse(raw)
	if err != nil {
		return err
	}
	obj, ok := value.(*jsonjs.Object)
	if !ok {
		return fmt.Errorf("the sidecar %s is not a JSON object", path)
	}
	if taskReport != "" {
		obj.Set("task_report", taskReport)
	}
	if briefSHA != "" {
		obj.Set("brief_sha256", briefSHA)
	}
	if len(roles) > 0 && roles[0] != "" {
		obj.Set("role", roles[0])
	}
	if len(classVariantIDs) > 0 {
		obj.Set("class_variant_ids", classVariantIDs)
	}
	return core.WriteScratchFile(path, jsonjs.Stringify(obj)+"\n")
}

// sidecarClassVariantIDs reads the Class variants IDs recorded on an
// attempt sidecar, so the submission and arrival rewrites of the same
// dispatch keep them (SOH-534). Only a sidecar whose stored brief digest and
// role match the expected attempt supplies them: a missing, unreadable or
// malformed sidecar, one without the field, or one left at the path by
// another attempt has none.
func sidecarClassVariantIDs(path, briefSHA, role string) []string {
	if briefSHA == "" {
		return nil
	}
	obj := authorObject(path)
	if obj == nil || authorString(obj, "brief_sha256") != briefSHA || authorString(obj, "role") != role {
		return nil
	}
	value, ok := obj.Get("class_variant_ids")
	if !ok {
		return nil
	}
	items, ok := value.([]any)
	if !ok {
		return nil
	}
	ids := make([]string, 0, len(items))
	for _, item := range items {
		if id, ok := item.(string); ok && id != "" {
			ids = append(ids, id)
		}
	}
	return ids
}

func nonEmpty(path string) bool { st, e := os.Stat(path); return e == nil && st.Size() > 0 }

// stateProbe is the dispatch-side projection of a terminal state read: the
// reported state, the cause of an unavailable read, and the state sequence
// rendered with the same rendering wait uses for the seq dispatch writes
// into its arrival markers.
type stateProbe struct {
	State string
	Cause string
	Seq   string
}

// stateFromReply projects a state read through the transport: an
// unavailable read keeps the terminal's state and carries the cause as the
// reply error, exactly the fields the adapter result held.
func stateFromReply(rep transport.Reply[transport.Terminal]) stateProbe {
	cause := ""
	if rep.Err != nil {
		cause = rep.Err.Message
	}
	return stateProbe{State: rep.Value.State, Cause: cause, Seq: seqRender(rep.Value.Sequence)}
}

// readState reads the agent's state through the transport with the
// adapter's retry pauses (nil, as the old calls passed) and the call's
// timeout.
func readState(svc transport.Services, agent string, call transport.Call) stateProbe {
	return stateFromReply(svc.Runtime.Get(context.Background(), transport.Target{ID: agent}, call))
}

// readScreen reads the agent's screen through the transport with the
// adapter's exact agent-read call and its fixed timeout; a failed read
// yields "" with ok false, as the adapter pair did.
func readScreen(svc transport.Services, agent, source string, lines *int) (string, bool) {
	rep := svc.Runtime.Read(context.Background(), transport.Target{ID: agent}, transport.Read{Source: source, Lines: lines}, transport.Call{})
	if rep.Err != nil {
		return "", false
	}
	return rep.Value, true
}

// sendAgentKey sends one raw key to the agent through the transport's agent
// channel with the adapter's exact send-keys call and fixed timeout.
func sendAgentKey(svc transport.Services, agent, key string) bool {
	return svc.Runtime.Keys(context.Background(), transport.Target{ID: agent}, key, false, transport.Call{}).Value
}

// seqRender renders a state sequence the transport returns as JSON (the
// state_change_seq) with the same rendering wait uses for the seq dispatch
// writes into its arrival markers (wait's seqText): the raw text when it is
// a base-10 integer, the decimal number rendering when it parses as a
// number (never exponent form, so a large unchanged sequence still matches
// its marker), the raw text otherwise, "" when absent.
func seqRender(raw json.RawMessage) string {
	s := string(raw)
	if s == "" {
		return ""
	}
	if _, err := strconv.ParseInt(s, 10, 64); err == nil {
		return s
	}
	if _, err := strconv.ParseUint(s, 10, 64); err == nil {
		// A sequence in the unsigned range above int64 keeps its exact
		// digits: a float rendering would lose the low bits and the
		// sequence would no longer equal itself.
		return s
	}
	f, err := strconv.ParseFloat(s, 64)
	if err != nil {
		return s
	}
	return strconv.FormatFloat(f, 'f', -1, 64)
}

// parseTimeout reads the --timeout flag in milliseconds: a plain integer or
// a duration with ms, s, m or h (core.ParseTimeoutMS); it still returns 0 for
// a value it cannot read, as before the unit syntax.
func parseTimeout(raw string) float64 {
	if ms, ok := core.ParseTimeoutMS(raw); ok {
		return float64(ms)
	}
	v, e := strconv.ParseFloat(raw, 64)
	if e != nil {
		return 0
	}
	return v
}
func waitDispatchArrival(window time.Duration, env platform.Env, arrived func() bool, budgets ...*dispatchWaitBudget) bool {
	return waitDispatchArrivalExtra(window, env, arrived, nil, nil, budgets...)
}

// waitDispatchArrivalExtra polls until arrived or extra proves the prompt
// landed, the wait's own deadline passes, or the shared ceiling cuts the wait
// short. When phaseDeadline is non-nil it receives this phase's absolute
// deadline, so a caller whose extra probe outlives the phase can refuse its
// own late observation instead of accepting proof after the phase ended.
func waitDispatchArrivalExtra(window time.Duration, env platform.Env, arrived, extra func() bool, phaseDeadline *time.Time, budgets ...*dispatchWaitBudget) bool {
	var budget *dispatchWaitBudget
	if len(budgets) > 0 {
		budget = budgets[0]
	}
	wait := budget.window(window, "prompt arrival", 15)
	deadline := platform.Now().Add(wait.duration)
	if phaseDeadline != nil {
		*phaseDeadline = deadline
	}
	for {
		if wait.abort() {
			return false
		}
		if arrived() {
			return true
		}
		if extra != nil && extra() {
			return true
		}
		if !platform.Now().Before(deadline) {
			return arrived() || (extra != nil && extra())
		}
		poll := time.Duration(spawn.PollIntervalMs(env)) * time.Millisecond
		if poll <= 0 {
			poll = 100 * time.Millisecond
		}
		time.Sleep(poll)
		if wait.abort() {
			return false
		}
	}
}

// waitWorkingTurnEnd polls a target that was working when the prompt went out
// until its turn ends (it leaves working and blocked) or a new turn starts (its
// state_change_seq moves while working), up to window. It reports whether that
// happened in time.
func waitWorkingTurnEnd(agent, preSeq string, window time.Duration, env platform.Env, svc transport.Services, budgets ...*dispatchWaitBudget) bool {
	var budget *dispatchWaitBudget
	if len(budgets) > 0 {
		budget = budgets[0]
	}
	wait := budget.window(window, "worker turn to end", 15)
	deadline := platform.Now().Add(wait.duration)
	for {
		if wait.abort() {
			return false
		}
		st := readState(svc, agent, transport.Call{Timeout: herdr.Timeout})
		if wait.abort() {
			return false
		}
		if st.State != "working" && st.State != "blocked" {
			return st.State == "idle" || st.State == "done"
		}
		if preSeq != "" && st.Seq != "" && st.Seq != preSeq {
			return true
		}
		if !platform.Now().Before(deadline) {
			return false
		}
		poll := time.Duration(spawn.PollIntervalMs(env)) * time.Millisecond
		if poll <= 0 {
			poll = 100 * time.Millisecond
		}
		time.Sleep(poll)
		if wait.abort() {
			return false
		}
	}
}

// hcSendResult reads the SendResult record the hc backend puts on the send
// reply: started is the immediate arrival proof and turn the turn the send
// started (a turn greater than it, or a working state, is arrival). The turn
// is the schema's uint64, read without narrowing and with an explicit valid
// flag (turnOK) instead of a sentinel: a missing or invalid turn is no
// baseline and proves nothing, an unreadable record carries no started
// proof either.
func hcSendResult(raw string) (started bool, turn uint64, turnOK bool) {
	var rec struct {
		Started bool        `json:"started"`
		Turn    json.Number `json:"turn"`
	}
	if err := json.Unmarshal([]byte(raw), &rec); err != nil {
		return false, 0, false
	}
	n, err := strconv.ParseUint(string(rec.Turn), 10, 64)
	if err != nil {
		return rec.Started, 0, false
	}
	return rec.Started, n, true
}

// hcSettled polls the worker's state through Get until it is no longer
// working, within the dispatch's idle wait (--timeout, or the role's timeout
// when the flag is absent — the --when-idle budget), and reports whether the
// worker settled inside it. Each Get is capped to the remaining budget, the
// deadline is checked before it starts and after it returns, and a result
// that arrives after the deadline does not authorize the retry.
func hcSettled(svc transport.Services, agent string, timeoutRaw string, timeoutGiven bool, sd string, ctx *core.Config, env platform.Env, cwd string, budgets ...*dispatchWaitBudget) bool {
	var budget *dispatchWaitBudget
	if len(budgets) > 0 {
		budget = budgets[0]
	}
	waitWindow := time.Duration(parseTimeout(timeoutRaw)) * time.Millisecond
	if !timeoutGiven {
		waitWindow = time.Duration(core.RoleTimeoutMs(waitpkg.TaskRole(sd, agent), ctx, env, cwd)) * time.Millisecond
	}
	wait := budget.window(waitWindow, "worker to become idle", 10)
	deadline := platform.Now().Add(wait.duration)
	for {
		wait.abort()
		left := deadline.Sub(platform.Now())
		if left <= 0 {
			return false
		}
		st := readState(svc, agent, transport.Call{Timeout: left})
		wait.abort()
		if !platform.Now().Before(deadline) {
			// The read returned after the idle budget ended (or was cut at
			// the edge): its result does not settle the worker.
			return false
		}
		if st.State != "working" {
			return true
		}
		left = deadline.Sub(platform.Now())
		if left <= 0 {
			return false
		}
		poll := time.Duration(spawn.PollIntervalMs(env)) * time.Millisecond
		if poll > left {
			poll = left
		}
		time.Sleep(poll)
		wait.abort()
	}
}

// hcTurnArrival polls the worker's state through Get until a working state
// or a turn above the send's turn proves the prompt arrived, within the
// arrival window: each Get is capped to the remaining time, evidence that
// returns after the deadline is rejected, and no poll starts at or after
// expiry. A send whose turn is missing or invalid (turnOK false) can only
// arrive through the working state.
func hcTurnArrival(window time.Duration, env platform.Env, svc transport.Services, agent string, sendTurn uint64, sendTurnOK bool, budget *dispatchWaitBudget) (bool, string) {
	wait := budget.window(window, "prompt arrival", 15)
	deadline := platform.Now().Add(wait.duration)
	lastState := ""
	for {
		if wait.abort() {
			return false, lastState
		}
		left := deadline.Sub(platform.Now())
		if left <= 0 {
			return false, lastState
		}
		st := readState(svc, agent, transport.Call{Timeout: left})
		if wait.abort() {
			return false, lastState
		}
		if !platform.Now().Before(deadline) {
			// The read returned after the window ended (or was cut at the
			// edge): its result is not arrival proof.
			return false, lastState
		}
		lastState = st.State
		if st.State == "working" {
			return true, st.State
		}
		if sendTurnOK && st.Seq != "" {
			n, err := strconv.ParseUint(st.Seq, 10, 64)
			if err == nil && n > sendTurn {
				return true, st.State
			}
		}
		left = deadline.Sub(platform.Now())
		if left <= 0 {
			return false, lastState
		}
		poll := time.Duration(spawn.PollIntervalMs(env)) * time.Millisecond
		if poll > left {
			poll = left
		}
		time.Sleep(poll)
		if wait.abort() {
			return false, lastState
		}
	}
}

func intPtr(v int) *int { return &v }

// transcriptPathMarker returns a path the way a session transcript (a
// Claude Code session transcript, a pi session file) writes it inside a JSON
// string: a backslash (the Windows path separator) is written as two and a
// quote escaped, as JSON writes them. A path without those characters comes
// back unchanged, so the Unix composed path matches the transcript line
// verbatim.
func transcriptPathMarker(path string) string {
	var out strings.Builder
	for _, r := range path {
		switch r {
		case '\\':
			out.WriteString(`\\`)
		case '"':
			out.WriteString(`\"`)
		default:
			out.WriteRune(r)
		}
	}
	return out.String()
}

// copilotAttemptNonce returns eight lowercase hex characters from the system
// CSPRNG for one Copilot dispatch's attempt token. If the CSPRNG fails the
// current time stands in: the token still distinguishes this attempt from
// any prompt written before the dispatch started, which is all the receipt
// probe asks of it.
func copilotAttemptNonce() string {
	var b [4]byte
	if _, err := rand.Read(b[:]); err != nil {
		return fmt.Sprintf("%08x", time.Now().UnixNano())
	}
	return hex.EncodeToString(b[:])
}

// submitFailedWarning is the failed-submission warning. With a message it
// names the transport error: kind, optional code, message, and the root
// cause when that says more than the message, escaped and cut at
// dispatchCauseLimit characters; without a message it is the short line.
func submitFailedWarning(failure *transport.Failure, probe string) string {
	tail := "; inspect with: " + probe + ". Do not resend blindly."
	if failure == nil || failure.Message == "" {
		return "prompt submission failed" + tail
	}
	cause := string(failure.Kind)
	if failure.Code != "" {
		cause += "/" + failure.Code
	}
	cause += ": " + failure.Message
	if failure.Cause != nil {
		if root := failure.Cause.Error(); root != "" && root != failure.Message {
			cause += "; cause: " + root
		}
	}
	return "prompt submission failed (" + boundedEscaped(cause, dispatchCauseLimit) + ")" + tail
}

// dispatchCauseLimit bounds the cause text of a failed-submission warning.
const dispatchCauseLimit = 200

// boundedEscaped renders value on one line: backslash, newline, carriage
// return, tab and the other control characters become visible escapes, then
// the result is cut at limit characters with "..." when it was longer.
func boundedEscaped(value string, limit int) string {
	var out strings.Builder
	count := 0
	for _, r := range value {
		var piece string
		switch {
		case r == '\\':
			piece = `\\`
		case r == '\n':
			piece = `\n`
		case r == '\r':
			piece = `\r`
		case r == '\t':
			piece = `\t`
		case r < 0x20 || r == 0x7f:
			piece = fmt.Sprintf(`\x%02x`, r)
		case r >= 0x80 && r <= 0x9f:
			piece = fmt.Sprintf(`\u%04x`, r)
		default:
			piece = string(r)
		}
		for _, c := range piece {
			if count == limit {
				return out.String() + "..."
			}
			out.WriteRune(c)
			count++
		}
	}
	return out.String()
}

func sanitizeDispatchCause(raw string) string { return core.FrictionSafe(strings.TrimSpace(raw)) }
func dispatchCauseOrUnknown(err error) string {
	if cause := sanitizeDispatchCause(err.Error()); cause != "" {
		return cause
	}
	return "unknown error"
}

// writeReportPointer replaces the pointer in one rename: wait and status read
// it while a dispatch runs, and a plain write would show them an empty or mixed
// value.
func writeReportPointer(path, value string) error { return platform.AtomicWrite(path, value) }

// writeQueuedMarker replaces the queued marker in one rename: wait and status
// read it while a dispatch runs, and a plain write would show them an empty or
// mixed value.
func writeQueuedMarker(path, value string) error { return platform.AtomicWrite(path, value) }

// pendingQueuedDispatch is the SOH-847 guard of a second --queue while the
// agent's earlier queued prompt is still pending. Its pending decision is
// wait's own (waitpkg.QueuedMarkerPending on the busy worker state and the
// dispatch's pre-send state seq), so no second marker grammar decides here:
// every shape wait keeps pending refuses — an empty, blank, CRLF-only,
// overflowing-epoch, multiline, non-numeric-epoch or lone-field record
// included — and the only marker wait treats as not pending, a consumed one
// whose seq changed, warns and proceeds. The refusal names the brief wait
// resolves (waitpkg.QueuedPromptPath: the recorded path byte for byte or the
// legacy last-report fallback) when there is one, and refuses without a path
// otherwise. An unreadable marker warns and proceeds: a read failure never
// refuses.
func pendingQueuedDispatch(sd, agent, currentSeq string) (refusal, warning string) {
	path := queuedMarkerPath(sd, agent)
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return "", ""
		}
		return "", fmt.Sprintf("dispatch: queued marker %s is unreadable (%s); proceeding as if no prompt were pending", path, sanitizeDispatchCause(err.Error()))
	}
	if !waitpkg.QueuedMarkerPending(string(data), "working", currentSeq) {
		return "", fmt.Sprintf("dispatch: queued marker %s is no longer pending (its seq changed); proceeding as if no prompt were pending", path)
	}
	if markerPath := waitpkg.QueuedPromptPath(string(data), sd, agent); markerPath != "" {
		return fmt.Sprintf("dispatch: '%s' already has a queued prompt pending (%s); nothing was sent. Wait for it to take the prompt (soho wait %s) before queueing the next brief", agent, markerPath, agent), ""
	}
	return fmt.Sprintf("dispatch: '%s' already has a queued prompt pending; nothing was sent. Wait for it to take the prompt (soho wait %s) before queueing the next brief", agent, agent), ""
}

// queuedMarkerPath is the single wait/<agent>.queued marker path shared by
// the guard's pre-send probe and its reader.
func queuedMarkerPath(sd, agent string) string { return filepath.Join(sd, "wait", agent+".queued") }

// writeTaskTitleFile replaces the task title in one rename: status and the
// pane title read it while a dispatch runs, and a plain write would show them
// an empty or mixed value.
func writeTaskTitleFile(path, value string) error { return platform.AtomicWrite(path, value) }

// writeNotReceivedMarker replaces the not-received marker in one rename: the
// next wait reads it, and a plain write would show it an empty or mixed value.
func writeNotReceivedMarker(path, value string) error { return platform.AtomicWrite(path, value) }

// checkDispatchTask reads task id and refuses, with the exit code of the task
// command, one that the dispatch cannot hand over: 3 for a number that does not
// exist, 2 for another project, 17 for a task that is done, waits, or is held by
// a worker (this one included) or by @orchestrator of another session, and 4
// for the database. It
// changes nothing.
func checkDispatchTask(env platform.Env, cwd, sd string, id int64) tasks.Task {
	refuse := func(code int, format string, args ...any) {
		core.DieFriction(queue.SanitizeForLine(fmt.Sprintf("dispatch: --task %d: ", id)+fmt.Sprintf(format, args...)+"; nothing was sent"), code, frictionLogPath, "dispatch")
	}
	task, err := tasks.Get(context.Background(), env, id)
	project := platform.StateProjectRoot(env, cwd)
	switch {
	case errors.Is(err, tasks.ErrUnknown):
		refuse(3, "no such task: create the task first")
	case err != nil:
		refuse(4, "%v", err)
	case filepath.Clean(task.Project) != filepath.Clean(project):
		refuse(2, "it belongs to project %s, not %s: hand over a task of the project being dispatched", task.Project, project)
	case task.State == tasks.StateDone:
		refuse(17, "the task is done: create a new task instead")
	case task.State == tasks.StateWorking && task.Holder != (tasks.Holder{State: sd, Agent: tasks.Orchestrator}):
		refuse(17, "the task is held by %s of %s: wait for its lease to end", task.Holder.Agent, task.Holder.State)
	case len(task.WaitsFor) > 0:
		refuse(17, "the task waits for its needs (%s)", taskNeedsCell(task.WaitsFor))
	}
	return task
}

// takeDispatchTask takes task id for the worker agent in the session
// at sd, after the waits for the worker. A free task is taken for the
// worker; one @orchestrator of this session holds is moved to the
// worker with Reassign, only on the claim number the check read. The
// write is one store transaction, so two dispatches of the same
// session, to two workers, leave one winner and one held refusal.
// wasHeld reports the @orchestrator case, so a dispatch that sends
// nothing can move the task back with Reassign instead of GiveBack.
func takeDispatchTask(env platform.Env, cwd, sd, agent string, id int64) (claim tasks.Claim, wasHeld bool) {
	ctx := context.Background()
	task := checkDispatchTask(env, cwd, sd, id)
	store, err := tasks.Open(ctx, env, version)
	if err == nil {
		if task.State == tasks.StateWorking {
			claim, wasHeld = tasks.Claim{Task: id, Number: task.Claim}, true
			claim, err = store.Reassign(ctx, claim, agent, worktask.Lease)
		} else {
			claim, err = store.Take(ctx, id, tasks.Holder{State: sd, Agent: agent}, worktask.Lease)
		}
		_ = store.Close()
	}
	if err != nil {
		code := 4
		if errors.Is(err, tasks.ErrClosed) || errors.Is(err, tasks.ErrHeld) || errors.Is(err, tasks.ErrWaiting) || errors.Is(err, tasks.ErrLost) {
			code = 17
		}
		core.DieFriction(queue.SanitizeForLine(fmt.Sprintf("dispatch: --task %d: %v; nothing was sent", id, err)), code, frictionLogPath, "dispatch")
	}
	return claim, wasHeld
}

func restoreTaskDispatch(sd, agent, lastPath string, priorLast []byte, prior *jsonjs.Object, priorSnap []byte) error {
	// SOH-944: the kept Hard verify: lines of the task that was not sent go
	// with its pointer; the previous task keeps its own.
	if refused := pointerCurrent(taskreport.ReadTaskReportPointer(sd, agent)); refused != "" && refused != pointerCurrent(prior) {
		waitpkg.DropHardVerifyLines(sd, agent, refused)
	}
	if prior == nil {
		_ = os.Remove(taskreport.TaskReportPointerPath(sd, agent))
	} else {
		_ = taskreport.WriteTaskReportPointer(sd, agent, prior)
		_, _ = taskreport.SyncTaskReport(sd, agent)
	}
	// SOH-826b (F3): the escape snapshot goes back with them — the previous
	// task's bytes, or removed when this dispatch found none and wrote a
	// new one, so the previous task keeps its own escape detection. The
	// write goes through the same no-follow writer as the dispatch (SOH-826c
	// review F4): a symlink swapped in after the dispatch write is replaced,
	// never written through.
	snapshot := waitpkg.EscapeSnapshotPath(sd, agent)
	if len(priorSnap) == 0 {
		_ = os.Remove(snapshot)
	} else {
		waitpkg.WriteSnapshotFile(sd, agent, priorSnap)
	}
	if len(priorLast) == 0 {
		_ = os.Remove(lastPath)
		return nil
	}
	return writeReportPointer(lastPath, string(priorLast))
}

// pointerCurrent is the current report of a task pointer, or "".
func pointerCurrent(pointer *jsonjs.Object) string {
	if pointer == nil {
		return ""
	}
	value, _ := pointer.Get("current")
	current, _ := value.(string)
	return current
}

// dispatchPreviousPrompt attaches a Previous: declaration (SOH-618) to
// the composed prompt as context: the worker's own earlier report for a
// retry brief, named so the worker reads it in full. It is context only,
// never a review to answer — settle counts no Review responses from it
// and warns nothing about its missing review header. A brief without a
// valid absolute Previous: line (or with Review: alone) keeps its prompt
// byte-identical.
func dispatchPreviousPrompt(prompt, body string) string {
	previous := dispatch.DeclaredPrevious(body)
	if previous == "" {
		return prompt
	}
	return prompt + "\nPrevious attempt report (context only, not a review to answer): " + previous + "\n"
}

// writeDispatchError is the emit seam of the dispatch write-failure
// receipt: it prints through the run's writer (SOH-769) — concise under
// --format concise, the byte-identical detailed line otherwise.
func writeDispatchError(agent, role, kind, composed, report, taskReport, sd, raw string, code int, warning string, w dispatchWriter) int {
	obj := jsonjs.O("wait_status", "error", "agent", agent, "role", role, "kind", kind, "composed_prompt", composed, "report", report, "task_report", taskReport, "report_exists", false, "raw", raw)
	markReportVolatile(obj, report, sd)
	w.line(obj)
	core.Warn(warning, frictionLogPath, "dispatch")
	return code
}

// dispatchStartupScreen reads the state and current visible screen for startup admission.
func dispatchStartupScreen(agent string, svc transport.Services) (stateProbe, string, bool) {
	st := readState(svc, agent, transport.Call{Timeout: herdr.Timeout})
	screen, screenOK := readScreen(svc, agent, "visible", nil)
	return st, screen, screenOK
}

// Fx reports idle while the welcome menu is still handling Enter. These
// standalone lines belong to the visible controls, outside transcript boxes.
func fxInitialSignInMenu(screen string) bool {
	controls := []string{
		"Welcome to fx",
		"Choose a sign-in option below, or add your own API key.",
		"esc to set up later · explore all commands with /help",
	}
	for _, line := range strings.Split(screen, "\n") {
		if strings.TrimSpace(line) == controls[0] {
			controls = controls[1:]
			if len(controls) == 0 {
				return true
			}
		}
	}
	return false
}

// Crush reports idle while the project initialization dialog owns Enter.
// Its buttons end the visible content, optionally above the dialog's short
// shortcut footer. The editor footer has its own navigation shortcuts.
func crushProjectInitializationDialog(screen string) bool {
	lines := strings.Split(strings.TrimSpace(screen), "\n")
	last := len(lines) - 1
	footer := strings.Join(strings.Fields(lines[last]), " ")
	if strings.HasSuffix(footer, "ctrl+c quit • ctrl+g more") && strings.Count(footer, "•") == 1 {
		last--
		for last >= 0 && strings.TrimSpace(lines[last]) == "" {
			last--
		}
	}
	if last < 0 || strings.Join(strings.Fields(lines[last]), " ") != "Yep! Nope" {
		return false
	}
	header := false
	for _, line := range lines[:last] {
		switch strings.TrimSpace(line) {
		case "Would you like to initialize this project?":
			header = true
		case "Would you like to initialize now?":
			if header {
				return true
			}
		}
	}
	return false
}

// firstEnterReady reports whether the screen authorizes the first Enter: a
// recognized composer (the roster kind) holding the exact composed prompt
// path. A report, a read, the history or a dialog never authorizes the
// Enter on an empty or unrelated draft, and an unrecognized region is not
// positive composer proof.
func firstEnterReady(kind, screen, composed string) bool {
	region, recognized := provider.ComposerRegion(kind, screen)
	return recognized && provider.ComposerHoldsPathFor(kind, region, composed)
}

// dispatchComposerEmpty accepts only whitespace after the provider's input
// prompt, never another draft. It is a retry-text prerequisite, not receipt.
func dispatchComposerEmpty(kind string, region []string) bool {
	for i, line := range region {
		line = strings.TrimSpace(line)
		if i == 0 {
			switch kind {
			case "codex":
				line = strings.TrimSpace(strings.TrimPrefix(line, "›"))
			case "claude":
				line = strings.TrimSpace(strings.TrimPrefix(line, "❯"))
			}
		}
		if line != "" {
			return false
		}
	}
	return true
}

// firstDispatchResendReady waits, one second at a time and up to
// dispatchFirstResendPolls seconds, for a worker that reads idle with a
// recognized, empty composer, and reports whether a refused first prompt may
// be sent once more. It never sends a key. The composed prompt path on the
// visible or the recent screen, a dialog, or a blocked worker end it at
// once (the prompt may have landed, or the pane belongs to a person); a
// state or screen that cannot be read counts as not ready, so the window
// expires and nothing is sent. Nothing from the screen is returned or logged.
func firstDispatchResendReady(svc transport.Services, agent, kind, composed string, budgets ...*dispatchWaitBudget) bool {
	var budget *dispatchWaitBudget
	if len(budgets) > 0 {
		budget = budgets[0]
	}
	wait := budget.window(time.Duration(dispatchFirstResendPolls)*time.Second, "first-send readiness", 10)
	for tick := 0; ; tick++ {
		wait.abort()
		switch firstDispatchResendProbe(svc, agent, kind, composed) {
		case firstResendReady:
			return true
		case firstResendStop:
			return false
		}
		if tick >= dispatchFirstResendPolls {
			return false
		}
		dispatchFirstResendPause()
		wait.abort()
	}
}

type firstResendVerdict int

const (
	firstResendWait firstResendVerdict = iota
	firstResendReady
	firstResendStop
)

func firstDispatchResendProbe(svc transport.Services, agent, kind, composed string) firstResendVerdict {
	state := readState(svc, agent, transport.Call{Timeout: herdr.Timeout})
	if state.State == "blocked" {
		return firstResendStop
	}
	if state.State != "idle" {
		return firstResendWait
	}
	screen, ok := readScreen(svc, agent, "visible", nil)
	if !ok {
		return firstResendWait
	}
	if provider.ScreenShowsPath(screen, composed) || provider.DialogUI(kind, screen) != "" {
		return firstResendStop
	}
	region, recognized := provider.ComposerRegion(kind, screen)
	if !recognized || !dispatchComposerEmpty(kind, region) {
		return firstResendWait
	}
	recent, ok := readScreen(svc, agent, "recent-unwrapped", intPtr(40))
	if !ok {
		return firstResendWait
	}
	if provider.ScreenShowsPath(recent, composed) {
		return firstResendStop
	}
	return firstResendReady
}

// warnDispatchStartupRefusal prints the precise refusal warning: the Agy
// sign-in selector that refused the dispatch before any input, or the
// unverified screen the assessment ended on — nothing was typed or sent and
// the pane stays open for the user to read and answer.
func warnDispatchStartupRefusal(agent, kind, state string, ev startup.Evaluation) {
	if ev.Reason == startup.ReasonSignInRequired {
		core.Warn(fmt.Sprintf("dispatch: '%s' (%s) startup is not ready: Agy requires Google OAuth sign-in; complete sign-in in the pane before dispatching again", agent, kind), frictionLogPath, "dispatch")
		return
	}
	core.Warn(fmt.Sprintf("dispatch: '%s' (%s) startup is not ready: the startup is unverified (state %s); nothing was typed or sent — read the pane (herdr agent read %s --source visible) and answer it yourself, then dispatch again", agent, kind, state, agent), frictionLogPath, "dispatch")
}

// dispatchStartupRefusal ends the dispatch without typing anything:
// the existing blocked result (wait_status "blocked", exit 7) with the
// cause naming the startup reason and the startup_evidence carrying the
// state, the reason and the visible source. On the initial preflight
// refusal the composed prompt, report and task report do not exist yet
// (empty); the task pointer and last-report are restored by the caller
// when the send was already claimed. Only the Agy selector gates a
// dispatch here — the retired Cursor startup gate left with the kind,
// and pi's selector is explained on the failure paths (SOH-685
// correction), never by a pre-send read.
// dispatchStartupRefusal is the emit seam of the startup refusal: it
// prints the blocked receipt through the run's writer (SOH-769).
func dispatchStartupRefusal(agent, role, kind, composed, report, taskReport, state string, ev startup.Evaluation, sd string, w dispatchWriter) int {
	warnDispatchStartupRefusal(agent, kind, state, ev)
	last := jsonjs.O("cause", "agy-startup-"+ev.Reason, "startup_evidence", jsonjs.O(startup.FieldState, state, startup.FieldReason, ev.Reason, startup.FieldSource, ev.Source))
	return emitDispatchResultW(agent, role, kind, composed, report, taskReport, "blocked", false, last, 0, sd, false, false, w)
}

// whyWorkingNoEvidence is the not-received cause of a target that was working
// and shows no sign of the prompt: the one case whose text was typed.
const whyWorkingNoEvidence = "the working target showed no prompt evidence"

// dispatchWorkerTaskTitle is the title a dispatch computes for the
// pane: "<role>: <task>", with an amend keeping the title already
// there.
func dispatchWorkerTaskTitle(sd, agent, role, brief string, amend bool) string {
	title := fmt.Sprintf("%s: %s", role, core.BriefTask(brief))
	if amend {
		if b, e := platform.ReadTextFile(filepath.Join(sd, "task-"+agent)); e == nil {
			b = strings.TrimRight(b, "\n")
			b = strings.TrimSuffix(b, " ✓")
			if b != "" {
				title = b
				if colon := strings.Index(title, ":"); colon >= 0 {
					title = role + title[colon:]
				}
			} else {
				title = fmt.Sprintf("%s: %s", role, core.BriefTask(brief))
			}
		}
	}
	return title
}

// recordDispatchTask writes the task title of a dispatch (task-<agent> and the
// pane title, "<role>: <task>"); an amend keeps the title already there.
func recordDispatchTask(sd, agent, role, brief string, amend bool, env platform.Env) {
	title := dispatchWorkerTaskTitle(sd, agent, role, brief, amend)
	if err := writeTaskTitleFile(filepath.Join(sd, "task-"+agent), title+"\n"); err != nil {
		panic(err)
	}
	core.PaneTaskTitle(sd, agent, &title, env)
}

// reviewGuardEqualSuppression names the equality refusal of a legacy retry
// without the claims a possible receipt forbids: the delivery stays
// unconfirmed and the task state is left in place, so the message says
// neither "nothing was sent" nor a restoration.
func reviewGuardEqualSuppression(f dispatch.ReviewWorktreeFinding) string {
	return fmt.Sprintf("dispatch: brief %s declares Worktree: %s whose HEAD became the declared Baseline %s while dispatch waited: the review would see the baseline, not a change; commit the change in that worktree or correct the Baseline; the retry was suppressed, delivery stays unconfirmed; the prompt may have arrived, so the task state was left in place",
		text.SanitizeCause(f.Brief), text.SanitizeCause(f.Tree), text.SanitizeCause(f.Baseline))
}

// dispatchNotReceived is the detailed entry of the not-received seam
// (SOH-769): the production seams emit through the run's dispatchWriter
// (dispatchNotReceivedW); this wrapper keeps the byte-identical detailed
// line for callers without a writer.
func dispatchNotReceived(agent, role, kind, composed, report, taskReport, sd, sidecar, lane, model, effort, session, briefSHA string, env platform.Env, wasWorking, held bool, why string, knownSeq ...string) int {
	return dispatchNotReceivedW(agent, role, kind, composed, report, taskReport, sd, sidecar, lane, model, effort, session, briefSHA, env, wasWorking, held, why, dispatchWriter{}, knownSeq...)
}

// dispatchNotReceivedW is the emit seam of the not-received receipt: it
// records the attempt, prints through the run's writer (concise under
// --format concise) and returns 15 (SOH-769).
func dispatchNotReceivedW(agent, role, kind, composed, report, taskReport, sd, sidecar, lane, model, effort, session, briefSHA string, env platform.Env, wasWorking, held bool, why string, w dispatchWriter, knownSeq ...string) int {
	_ = lane
	markNotReceivedWithRole(agent, role, composed, sd, sidecar, kind, model, effort, taskReport, session, briefSHA, env, wasWorking, held, knownSeq...)
	// SOH-532: when the worker's screen shows a provider key error, the
	// not-received result names it: a `cause` field and a stderr line with
	// the last such line of the screen. One visible read through the same
	// one-shot backend markNotReceived already uses for the seq. A call site
	// that passed a known seq holds the worker lifecycle lock and gets no
	// fresh read (the same rule as markNotReceived's state read); a failed
	// read or a screen without such a line leaves the result exactly as it
	// was. SOH-721: non-pi kinds too, idle workers only (never a working screen).
	cause := ""
	selectorMsg := ""
	if len(knownSeq) == 0 {
		if kind == "pi" {
			cause, selectorMsg = piNotReceivedScreen(env, agent)
		} else if !wasWorking {
			// SOH-721: every other kind names a quota or provider-error
			// line on its screen the same way, idle workers only; the pi
			// path above stays first and unchanged.
			cause = notReceivedScreenCause(env, agent)
		}
	}
	obj := jsonjs.O("wait_status", "not-received", "agent", agent, "role", role, "kind", kind, "composed_prompt", composed, "report", report, "task_report", taskReport, "report_exists", nonEmpty(report))
	if cause != "" {
		obj.Set("cause", cause)
	}
	markReportVolatile(obj, report, sd)
	w.line(obj)
	warnNotReceived(agent, why, wasWorking, false, env.Get("SOHO_TRANSPORT") == "hc")
	if selectorMsg != "" {
		core.Warn(selectorMsg, frictionLogPath, "dispatch")
	} else if cause != "" {
		core.Warn(fmt.Sprintf("prompt to '%s' was not received: the terminal shows a provider error: %s", agent, cause), frictionLogPath, "dispatch")
	}
	return 15
}

// piNotReceivedScreen reads a pi worker's visible screen once on the
// not-received failure path and explains what owns it: pi's
// authentication selector (SOH-685 correction — on hc this failure-time
// read replaces any pre-send read, keeping the pinned zero pre-send
// screen-work contract) wins over the provider key error naming below.
// The patterns are the ones the spawn-side pi key startup check reads
// (internal/spawn: PiKeyErrorLine), so a worker that spawned past a key
// error that only drew later is still explained at dispatch. Both empty
// when the read fails or neither matches.
func piNotReceivedScreen(env platform.Env, agent string) (cause, selectorMsg string) {
	screen, ok := piFailureScreen(env, agent)
	if !ok {
		return "", ""
	}
	if ev := startup.EvaluatePiLogin(screen, true); ev.Refuses() {
		// The prompt was already typed toward this screen, so the
		// reached wording must not claim nothing was sent (F1).
		return "", piSelectorReachedMessage(agent, env.Get("SOHO_TRANSPORT") == "hc")
	}
	line := spawn.PiKeyErrorLine(screen)
	if line == "" {
		return "", ""
	}
	return text.SanitizeCause(text.RedactSecrets(line)), ""
}

// notReceivedScreenCause is SOH-721's non-pi twin of the naming above:
// one visible read through the same one-shot backend, then the quota
// classifier, then the provider-error classifier, each of which already
// returns the matched line sanitized and secret-redacted. The caller
// reaches it only when the worker was not working, so the classifiers'
// working guard is enforced by that gate; the empty state passed here
// carries no state word. Empty when the read fails or no line matches,
// leaving the result exactly as it was.
func notReceivedScreenCause(env platform.Env, agent string) string {
	screen, ok := piFailureScreen(env, agent)
	if !ok || screen == "" {
		return ""
	}
	if q := provider.QuotaDetect("", screen); q != nil && len(q) > 0 && q[0] != "" {
		return text.SanitizeCause(q[0])
	}
	if d := provider.ProviderDetect("", screen); d != nil && d.Status == "provider-error" {
		return text.SanitizeCause(d.Cause)
	}
	return ""
}

// piLoginFailureMessage is the submit-failed twin of piNotReceivedScreen:
// one failure-time visible read, the selector message when pi's
// authentication selector owns the screen, else "".
func piLoginFailureMessage(env platform.Env, agent, terminal string, refusedBeforeWrite bool) string {
	screen, ok := piFailureScreen(env, agent)
	if !ok {
		return ""
	}
	if ev := startup.EvaluatePiLogin(screen, true); !ev.Refuses() {
		return ""
	}
	if !refusedBeforeWrite {
		return piSelectorReachedMessage(agent, true)
	}
	return piSelectorMessage(agent, terminal)
}

func piFailureScreen(env platform.Env, agent string) (string, bool) {
	reply := backend.New(env).Runtime.Read(context.Background(), transport.Target{ID: agent}, transport.Read{Source: "visible"}, transport.Call{Timeout: herdr.Timeout})
	if reply.Err != nil || !reply.Valid {
		return "", false
	}
	return reply.Value, true
}

// piSelectorReachedMessage is the not-received selector explanation:
// the prompt already went to the terminal, so it says the prompt may
// have reached the selector instead of claiming nothing was sent (F1).
// The hc keys hint rides only on the hc transport, whose terminal the
// agent name addresses.
func piSelectorReachedMessage(agent string, hc bool) string {
	keys := "press Escape in the worker terminal"
	if hc {
		keys += fmt.Sprintf(" (hc keys %s esc)", agent)
	}
	return fmt.Sprintf("dispatch: pi is showing its authentication selector in '%s'; the prompt may have reached it — check the terminal, %s or sign in yourself, then dispatch again", agent, keys)
}

// piSelectorMessage is the submit-failed selector explanation: the send
// was refused before reaching the terminal, so "nothing was sent" is
// true there (F1).
func piSelectorMessage(agent, terminal string) string {
	if terminal == "" {
		terminal = "<terminal>"
	}
	return fmt.Sprintf("dispatch: pi is asking how to sign in (authentication selector) in '%s'; press Escape in the worker terminal (hc keys %s esc) or sign in yourself, then dispatch again; nothing was sent", agent, terminal)
}

// markNotReceived records the not-received arrival in the attempt sidecar and
// writes wait/<agent>.not-received, which the next wait reads. A held record
// (the review worktree guard refusing a further submission) carries
// waitpkg.PromptHoldMarker where a prompt path could occur: the shared
// parser stops there before the pointer fallback, so no later wait sends
// Enter for the held review while the marker keeps its ordinary shape.
// markNotReceived is the pre-SOH-651 entry, kept only for the caller in
// dispatch_author_scratch_test.go (outside this slice's owned files),
// which has no resolved attempt role: it reads the role recorded on the
// sidecar at the path. Every dispatch path uses markNotReceivedWithRole
// with the role the dispatch itself resolved (SOH-651): on the legacy
// transport two concurrent dispatches can share one sidecar path, and
// the rewrite must never take the other dispatch's role from the path.
func markNotReceived(agent, composed, sd, sidecar, kind, model, effort, taskReport, session, briefSHA string, env platform.Env, wasWorking, held bool, knownSeq ...string) {
	markNotReceivedWithRole(agent, dispatchSidecarRole(sidecar), composed, sd, sidecar, kind, model, effort, taskReport, session, briefSHA, env, wasWorking, held, knownSeq...)
}

func markNotReceivedWithRole(agent, role, composed, sd, sidecar, kind, model, effort, taskReport, session, briefSHA string, env platform.Env, wasWorking, held bool, knownSeq ...string) {
	cwd, _ := os.Getwd()
	if err := writeDispatchSidecarWithAuthorContext(dispatchAuthorContext{stateDir: sd, env: env, cwd: cwd}, sidecar, kind, model, effort, taskReport, briefSHA, "accepted", "not-received", session, role); err != nil {
		core.Warn(fmt.Sprintf("could not record the not-received arrival in the attempt sidecar %s: %s; the dispatch result stands", sidecar, dispatchCauseOrUnknown(err)), frictionLogPath, "dispatch")
	}
	// One state read through the transport, rendered with the same rendering
	// wait uses for the seq markers. The read is this writer's sole herdr
	// call, so it builds its one-shot backend from the dispatch's env (the
	// helper's env-based signature is kept so its existing callers and tests
	// stay unchanged).
	var seq string
	if len(knownSeq) != 0 {
		// The hc amendment send already consumed its budget; do not start a
		// fresh transport read while holding the worker lifecycle lock.
		seq = knownSeq[0]
	} else {
		seq = readState(backend.New(env), agent, transport.Call{Timeout: herdr.Timeout}).Seq
	}
	marker := strconv.FormatInt(platform.Now().Unix(), 10)
	if held {
		// The hold token replaces the prompt path (and stands where one
		// would otherwise be rebuilt): the retry is forbidden, so the record
		// must offer the parser no path to resolve.
		if seq == "" {
			seq = "-"
		}
		marker += " " + seq + " " + waitpkg.PromptHoldMarker
	} else if wasWorking {
		// The prompt path goes in the marker (as in .queued): the next wait then
		// sends Enter only when this prompt sits in the last lines (the input),
		// never for a path it sees in the scrollback of the earlier turn.
		if seq == "" {
			seq = "-"
		}
		marker += " " + seq + " " + composed
	} else if seq != "" {
		marker += " " + seq
	}
	marker += "\n"
	_ = writeNotReceivedMarker(filepath.Join(sd, "wait", agent+".not-received"), marker)
}

// warnNotReceived warns that the prompt was not confirmed; waiting is set when
// the blocking dispatch goes on to wait for the report instead of exiting 15.
// Under hc there is no pane screen to read: the terminal read is `hc read`
// and the state words are the evidence.
func warnNotReceived(agent, why string, wasWorking, waiting, hc bool) {
	probe := "read the pane (herdr agent read %s --source visible)"
	if hc {
		probe = "read the terminal (hc read %s)"
	}
	warning := fmt.Sprintf("prompt to '%s' was not received after %s; "+probe+" before sending anything else", agent, why, agent)
	if wasWorking {
		warning = fmt.Sprintf("prompt to '%s' not confirmed: it was working and shows no sign of the prompt; no key was sent. Read the pane before sending anything else.", agent)
	}
	if why == whyWorkingNoEvidence {
		// The text was typed into the pane: a CLI that queues it runs it when the
		// turn ends, so the brief must not go to another worker.
		warning = fmt.Sprintf("prompt to '%s' was typed while it was working and shows no sign of it yet: its CLI may run it when the current turn ends. Do not send this brief to another worker; run soho wait %s, or interrupt the agent and cancel the brief.", agent, agent)
	}
	if waiting {
		warning += " Waiting for its report as soho wait would."
	}
	core.Warn(warning, frictionLogPath, "dispatch")
}

func markReportVolatile(out *jsonjs.Object, report, sd string) {
	if report != "" && !dispatch.PathWithin(report, sd, platform.Current()) {
		out.Set("report_volatile", true)
	}
}

// emitDispatchResult is the detailed entry of the dispatch result seam
// (SOH-769): the production seams emit through the run's dispatchWriter
// (emitDispatchResultW); this wrapper keeps the byte-identical detailed
// line for callers without a writer.
func emitDispatchResult(agent, role, kind, composed, report, taskReport, status string, amend bool, last *jsonjs.Object, waitCode int, sd string, enterSent, resent bool, resentFirst ...bool) int {
	return emitDispatchResultW(agent, role, kind, composed, report, taskReport, status, amend, last, waitCode, sd, enterSent, resent, dispatchWriter{}, resentFirst...)
}

// emitDispatchResultW is the emit seam of the dispatch result: it builds
// the result object, prints it through the run's writer and returns the
// status's exit code (SOH-769).
func emitDispatchResultW(agent, role, kind, composed, report, taskReport, status string, amend bool, last *jsonjs.Object, waitCode int, sd string, enterSent, resent bool, w dispatchWriter, resentFirst ...bool) int {
	if last != nil {
		if v, ok := last.Get("status"); ok {
			if s, yes := v.(string); yes {
				status = s
			}
		}
	}
	out := jsonjs.O("wait_status", status, "agent", agent, "role", role, "kind", kind, "composed_prompt", composed, "report", report, "task_report", taskReport)
	markReportVolatile(out, report, sd)
	settled := ""
	reportPath := report
	if last != nil {
		if v, ok := last.Get("report"); ok {
			if s, yes := v.(string); yes && s != "" && s != report {
				settled = s
				reportPath = s
			}
		}
	}
	if settled != "" {
		out.Set("settled_report", settled)
	}
	out.Set("report_exists", nonEmpty(reportPath))
	if amend {
		out.Set("amend", true)
	}
	if last != nil {
		for _, key := range []string{"dialog", "hard_failed", "verdict", "findings", "severity", "partial", "verdict_effective", "reference_parity", "test_layers", "validation", "finding_marks", "severity_facts", "review_responses", "evidence_references", "env", "decisions", "ruled_out", "idle_alerts", "behavior_changes_omitted", "stale_values"} {
			if v, ok := last.Get(key); ok {
				out.Set(key, v)
			}
		}
	}
	approved := 0
	if raw, e := platform.ReadTextFile(filepath.Join(sd, "wait", agent+".approvals")); e == nil {
		approved, _ = strconv.Atoi(strings.TrimSpace(raw))
	}
	out.Set("auto_approved", approved)
	if last != nil {
		for _, key := range []string{"question", "lane", "model", "match", "renewal", "cause", "next", "refused", "retries", "compact", "startup_evidence", "head_moved", "diff_stat", "outside_owned", "owned_by_other", "cited_unchanged", "committed_during_task"} {
			if v, ok := last.Get(key); ok {
				out.Set(key, v)
			}
		}
	}
	if enterSent {
		out.Set("enter_sent", true)
	}
	if resent {
		out.Set("resent", true)
	}
	if slices.Contains(resentFirst, true) {
		out.Set("resent_first", true)
	}
	w.line(out)
	switch status {
	case "blocked":
		core.Warn(fmt.Sprintf("agent '%s' is blocked on an approval or question; run: herdr agent read %s --source recent-unwrapped --lines 80", agent, agent), frictionLogPath, "dispatch")
		return 7
	case "timeout":
		core.Warn(fmt.Sprintf("timeout waiting for the report of '%s'; it may still be working. Run: soho wait %s", agent, agent), frictionLogPath, "dispatch")
		return 9
	case "looping":
		// SOH-683 decision 5: a looping worker forwards like the
		// ended-without-a-report settlement — its status, cause and the
		// lane-fallback next command — and exits 6.
		next, _ := out.Get("next")
		if next != nil && fmt.Sprint(next) != "" {
			core.Warn(fmt.Sprintf("agent '%s' is repeating the same text without tool calls; run: %v", agent, next), frictionLogPath, "dispatch")
		} else {
			cause, _ := out.Get("cause")
			core.Warn(fmt.Sprintf("agent '%s': %v", agent, cause), frictionLogPath, "dispatch")
		}
		return 6
	case "settled-no-report", "gone":
		if status == "settled-no-report" {
			core.Warn(fmt.Sprintf("agent '%s' settled without writing %s; collect will fall back to terminal output", agent, report), frictionLogPath, "dispatch")
		} else {
			core.Warn(fmt.Sprintf("agent '%s' is no longer live", agent), frictionLogPath, "dispatch")
		}
		return 6
	case "unavailable":
		var cause any
		if last != nil {
			cause, _ = last.Get("error")
		}
		suffix := ""
		if cause != nil && fmt.Sprint(cause) != "" {
			suffix = ": " + fmt.Sprint(cause)
		}
		core.Warn(fmt.Sprintf("agent '%s': herdr agent get failed%s. The worker may still be live; do not spawn a replacement.", agent, suffix), frictionLogPath, "dispatch")
		return 4
	case "quota":
		match, _ := out.Get("match")
		cause := ""
		if match != nil && fmt.Sprint(match) != "" {
			cause = ": " + fmt.Sprint(match)
		}
		core.Warn(fmt.Sprintf("agent '%s' hit a quota limit%s. Ask the user: switch the lane kind/model, wait for renewal, take the slice, or pause.", agent, cause), frictionLogPath, "dispatch")
		return 11
	case "provider-error":
		cause, _ := out.Get("cause")
		if fmt.Sprint(cause) == provider.LostConnectionCause || fmt.Sprint(cause) == provider.AgyModelCause || fmt.Sprint(cause) == provider.CodexConfigCause {
			core.Warn(fmt.Sprintf("agent '%s': %v", agent, cause), frictionLogPath, "dispatch")
			return 14
		}
		if fmt.Sprint(cause) == provider.HarnessModuleCause {
			core.Warn(fmt.Sprintf("agent '%s' stopped on a harness error: its CLI could not load one of its own files (Error: Cannot find module), often after the CLI was updated while it ran. It is idle without a report; restart it (release --close, then spawn --fresh) and resend the brief.", agent), frictionLogPath, "dispatch")
			return 14
		}
		core.Warn(fmt.Sprintf("agent '%s' stopped on a provider error: %v. It is idle without a report; ask the user whether to resend the brief, switch the assistant, or wait. If the user approves resending, run: soho dispatch <agent> <brief> --resend", agent, cause), frictionLogPath, "dispatch")
		return 14
	case "provider-refusal":
		cause, _ := out.Get("cause")
		core.Warn(fmt.Sprintf("agent '%s' stopped on a provider content filter: %v; switch the reviewer's assistant; resending does not help", agent, cause), frictionLogPath, "dispatch")
		return 14
	case "capacity":
		cause, _ := out.Get("cause")
		retries, _ := out.Get("retries")
		core.Warn(fmt.Sprintf("agent '%s' is still at provider capacity after %v continue(s): %v. Ask the user whether to wait and resend, switch the assistant, or pause.", agent, retries, cause), frictionLogPath, "dispatch")
		return 14
	default:
		return waitCode
	}
}

// ownedFilesOnly leaves out the items of a recorded list that are no path, as
// "new tests": the record marks them with a NUL, which no path can hold.
func ownedFilesOnly(items []string) []string {
	return slices.DeleteFunc(slices.Clone(items), func(item string) bool { return strings.HasPrefix(item, "\x00") })
}

func warnOwnedOverlap(brief, role, agent, sd string, ctx *core.Config, env platform.Env, cwd, workerCwd string, sends ...ownedSend) {
	aliases, _ := dispatch.ParseBriefLintAliases(core.Cfg(ctx, "brief_lint_aliases", "", env))
	body, _ := platform.ReadTextFile(brief)
	mineTree, _ := effectiveBriefTree(body, workerCwd)
	mine := ownedPathsIn(body, aliases, mineTree, false)
	if gittree.InheritsPrevious(body, aliases["Owned files"]...) {
		var send ownedSend
		if len(sends) != 0 {
			send = sends[0]
		}
		mine = append(mine, inheritedOwned(body, workerCwd, cwd, sd, agent, send, taskreport.ReadTaskReportPointer(sd, agent), aliases["Owned files"], env).paths...)
	}
	mine = ownedFilesOnly(mine)
	if len(mine) == 0 {
		return
	}
	goos := platform.Current()
	for i, p := range mine {
		mine[i] = ownedPathForOverlap(p, mineTree, goos)
	}
	for _, row := range core.RosterRows(sd) {
		cols := strings.Split(row, "\t")
		if len(cols) == 0 || cols[0] == "" || cols[0] == agent {
			continue
		}
		at := func(i int) string {
			if i < len(cols) {
				return cols[i]
			}
			return ""
		}
		report := core.LastReport(sd, cols[0])
		if report == "" || nonEmpty(report) {
			continue
		}
		pending := pendingBriefPath(report)
		if pending == "" {
			continue
		}
		pendingBody := pendingBriefSection(pending)
		peerTree, _ := effectiveBriefTree(pendingBody, at(6))
		if !dispatch.SamePath(peerTree, mineTree, platform.Current()) {
			continue
		}
		theirs := ownedPathsIn(pendingBody, aliases, peerTree, false)
		if gittree.InheritsPrevious(pendingBody, aliases["Owned files"]...) {
			if resolved, ok := gittree.EffectiveOwned(gittree.Sidecar(sd, report), cols[0]); ok {
				theirs = resolved
			}
		}
		theirs = ownedFilesOnly(theirs)
		for i, q := range theirs {
			theirs[i] = ownedPathForOverlap(q, mineTree, goos)
		}
		hits := []string{}
		for _, p := range mine {
			for _, q := range theirs {
				if pathsCross(p, q) {
					hits = append(hits, p)
					break
				}
			}
		}
		if len(hits) == 0 {
			continue
		}
		if len(hits) > 5 {
			hits = hits[:5]
		}
		// Paths are compared raw and shown escaped, so a control character
		// in a brief name or an Owned entry stays on one line.
		shown := make([]string, len(hits))
		for i, hit := range hits {
			shown[i] = text.QuoteControls(hit)
		}
		message := fmt.Sprintf("brief %s owns files that '%s' is still editing: %s", text.QuoteControls(brief), cols[0], strings.Join(shown, ", "))
		if !core.RoleIsEdit(role, env, cwd) {
			message = fmt.Sprintf("reviewing files that '%s' is still editing: %s", cols[0], strings.Join(shown, ", "))
		}
		core.Warn(message, frictionLogPath, "dispatch")
	}
}

var ownershipStopwords = map[string]bool{"nenhum": true, "none": true}

// ownedPathForOverlap rewrites an Owned entry for the overlap test so the
// same entry crosses whatever spelling the other brief uses (DJA-661): an
// absolute entry inside the brief's tree becomes its relative spelling via
// the shared gittree conversion (the largest existing prefix resolved,
// backslash and case under win32, the entry's own spelling kept in the
// relative tail); an entry that is a folder keeps the folder marker, a
// trailing slash or — on win32 — a trailing backslash (F3); a relative
// entry is untouched, so every other pathsCross input keeps its behavior;
// an absolute entry outside the tree keeps its absolute form, which crosses
// nothing relative inside the tree.
func ownedPathForOverlap(p, tree, goos string) string {
	sp := strings.TrimSpace(p)
	if tree == "" || !gittree.PathEntryAbsolute(sp, goos) {
		return sp
	}
	rel := gittree.TreeRelative(sp, tree, goos)
	if rel == "" {
		return sp
	}
	if rel != "." && gittree.OwnedEntryIsFolder(sp, goos) {
		rel += "/"
	}
	return rel
}

var ownershipExclusions = map[string]bool{"nenhum": true, "nenhuma": true, "nao": true, "nunca": true, "exceto": true, "not": true, "never": true, "none": true, "except": true, "excluding": true, "outside": true}

// ownedSpanRE matches a backtick-quoted span with its contents; ownedAssignRE
// matches a bare ASCII identifier right before "=" with optional whitespace
// in between. The character before the identifier must not be a letter,
// digit or underscore in any script, so the ASCII tail of a longer token
// ("ÁB", "BÁC") is never taken for an identifier. Callers blank the
// backtick spans first, so an "=" inside a backtick-quoted filename (for
// example `a=b.go`) is never seen as assignment syntax.
var ownedBulletRE = regexp.MustCompile(`^\s*(?:[-*+]|\d+[.)])\s+`)
var ownedSpanRE = regexp.MustCompile("`([^`]+)`")
var ownedAssignRE = regexp.MustCompile(`(?:^|[^\p{L}\p{N}_])([A-Za-z_][A-Za-z0-9_]*)[ \t\r]*=`)

// ownedAssignmentValues reports, for each backtick span of an item, whether it
// is the value of an explicit bare ASCII identifier assignment
// ("B = `/base`"). Only whitespace may sit between "=" and the value; a value
// on the wrapped next line of the item stands on the same line here. "B == x",
// "B = /base" (unquoted text) and any "=" inside backticks are not
// assignments.
func ownedAssignmentValues(line string) []bool {
	spans := ownedSpanRE.FindAllStringSubmatchIndex(line, -1)
	values := make([]bool, len(spans))
	blanked := make([]byte, len(line))
	copy(blanked, line)
	for _, sp := range spans {
		for i := sp[0]; i < sp[1]; i++ {
			blanked[i] = 0
		}
	}
	spanAt := func(i int) (int, bool) {
		for k, sp := range spans {
			if sp[0] == i {
				return k, true
			}
		}
		return -1, false
	}
	for _, m := range ownedAssignRE.FindAllIndex(blanked, -1) {
		eq := m[1] - 1
		if eq+1 < len(line) && line[eq+1] == '=' {
			continue // "==" compares, it does not assign
		}
		gap := line[eq+1:]
		j := 0
		for j < len(gap) && (gap[j] == ' ' || gap[j] == '\t' || gap[j] == '\r') {
			j++
		}
		if j < len(gap) && gap[j] == '`' {
			if k, ok := spanAt(eq + 1 + j); ok {
				values[k] = true
			}
		}
	}
	return values
}

func ownedPaths(body string, aliases map[string][]string) []string {
	return ownedPathsIn(body, aliases, "", false)
}

// ownedPathsIn is ownedPaths with the tree whose root settles an unshaped
// backticked token and the grammar the caller needs (concrete: below). The
// items come from the section reader that every reader uses.
func ownedPathsIn(body string, aliases map[string][]string, tree string, concrete bool) []string {
	items, found := gittree.OwnedLines(body, aliases["Owned files"])
	if !found {
		return nil
	}
	out, seen := []string{}, map[string]bool{}
	// A backticked Owned entry is one token even when its path has a space,
	// but only when the warning can render that token on one line: a literal
	// control would reach stderr raw. A plain token keeps the baseline's
	// literal-space rejection; shape, deduplication and containment stay
	// identical for both.
	push := func(raw string, quoted bool) {
		p := strings.TrimSpace(raw)
		for strings.HasPrefix(p, "./") {
			p = strings.TrimPrefix(p, "./")
		}
		// The trailing slash is kept: it marks a directory owned in the brief,
		// and pathsCross decides whether a glob can reach a file inside it.
		trimmed := strings.TrimRight(p, ".,;:")
		// The concrete-input reader also needs a shape, as it did on the base.
		if concrete && !strings.ContainsAny(trimmed, "/.") && !gittree.PathEntryAbsolute(trimmed, platform.Current()) {
			return
		}
		if trimmed == "" || (!quoted && strings.Contains(trimmed, " ")) || ownershipStopwords[strings.ToLower(trimmed)] || seen[strings.TrimRight(trimmed, "/")] {
			return
		}
		if quoted && strings.Contains(trimmed, " ") && strings.IndexFunc(trimmed, unicode.IsControl) >= 0 {
			return
		}
		seen[strings.TrimRight(trimmed, "/")] = true
		out = append(out, trimmed)
	}
	for _, line := range items {
		item := strings.TrimSpace(ownedBulletRE.ReplaceAllString(line, ""))
		words := strings.Fields(item)
		if len(words) == 0 || ownershipExclusions[strings.ToLower(words[0])] {
			continue
		}
		spans := ownedSpanRE.FindAllStringSubmatchIndex(line, -1)
		skip := ownedAssignmentValues(line)
		quoted := make([]string, 0, len(spans))
		for k, m := range spans {
			if skip[k] {
				continue
			}
			quoted = append(quoted, line[m[0]+1:m[1]-1])
		}
		for _, token := range ownedItemValues(item, quoted, len(spans), tree, concrete) {
			push(token, !concrete && len(spans) > 0)
		}
	}
	return out
}

func pendingBriefPath(report string) string {
	name := filepath.Base(report)
	if !strings.HasSuffix(name, ".md") {
		return ""
	}
	base := strings.TrimSuffix(name, ".md")
	for _, candidate := range []string{filepath.Join(filepath.Dir(report), "..", "briefs", base+".md"), filepath.Join(filepath.Dir(report), base+".brief.md")} {
		if st, err := os.Stat(candidate); err == nil && st.Mode().IsRegular() {
			return candidate
		}
	}
	return ""
}

func composedBriefSection(raw string) string {
	lines := strings.Split(raw, "\n")
	start := -1
	for i, line := range lines {
		if line == "# Brief" {
			start = i
			break
		}
	}
	if start < 0 {
		return ""
	}
	end := len(lines)
	for i := start + 1; i < len(lines); i++ {
		if lines[i] == "# Report contract" {
			end = i
			break
		}
	}
	return strings.Join(lines[start:end], "\n")
}

func pendingBriefSection(file string) string {
	raw, err := platform.ReadTextFile(file)
	if err != nil {
		return ""
	}
	if section := composedBriefSection(raw); section != "" {
		return section
	}
	name := filepath.Base(file)
	isTmp := strings.HasSuffix(name, ".brief.md")
	base := strings.TrimSuffix(strings.TrimSuffix(name, ".brief.md"), ".md")
	re := regexp.MustCompile(`^(.+)-(\d{8}T\d{6})(?:-(\d+))?$`)
	match := re.FindStringSubmatch(base)
	if len(match) == 0 {
		return ""
	}
	agent, stamp, suffix := match[1], match[2], 1
	if match[3] != "" {
		suffix, _ = strconv.Atoi(match[3])
	}
	entries, err := os.ReadDir(filepath.Dir(file))
	if err != nil {
		return ""
	}
	bestStamp, bestSuffix, best := "", 0, ""
	for _, entry := range entries {
		candidate := entry.Name()
		candidateTmp := strings.HasSuffix(candidate, ".brief.md")
		if candidateTmp != isTmp {
			continue
		}
		candidateBase := strings.TrimSuffix(strings.TrimSuffix(candidate, ".brief.md"), ".md")
		m := re.FindStringSubmatch(candidateBase)
		if len(m) == 0 || m[1] != agent || m[2] > stamp {
			continue
		}
		n := 1
		if m[3] != "" {
			n, _ = strconv.Atoi(m[3])
		}
		if m[2] == stamp && n >= suffix {
			continue
		}
		content, e := platform.ReadTextFile(filepath.Join(filepath.Dir(file), candidate))
		if e != nil {
			continue
		}
		section := composedBriefSection(content)
		if section == "" {
			continue
		}
		if m[2] > bestStamp || (m[2] == bestStamp && n > bestSuffix) {
			bestStamp, bestSuffix, best = m[2], n, section
		}
	}
	return best
}

func pathsCross(a, b string) bool {
	// The tree root (`.` — an Owned entry that converts to it, or the
	// relative `.` a brief may list) covers the tree and nothing outside it
	// (DJA-661 F4): an entry the conversion left absolute is outside the
	// tree, so it does not cross the root, on either side (round 3).
	if a == "." || b == "." {
		other := b
		if b == "." {
			other = a
		}
		return !gittree.PathEntryAbsolute(other, platform.Current())
	}
	inside := func(p, q string) bool { return p == q || strings.HasPrefix(p, q+"/") || strings.HasPrefix(q, p+"/") }
	hasGlob := func(p string) bool { return strings.ContainsAny(p, "*?[") }
	glob := func(pattern, value string) bool {
		var out strings.Builder
		for i := 0; i < len(pattern); i++ {
			c := pattern[i]
			switch c {
			case '*':
				if i+1 < len(pattern) && pattern[i+1] == '*' {
					i++
					if i+1 < len(pattern) && pattern[i+1] == '/' {
						i++
						out.WriteString("(?:.*/)?")
					} else {
						out.WriteString(".*")
					}
				} else {
					out.WriteString("[^/]*")
				}
			case '?':
				out.WriteString("[^/]")
			case '[':
				j := strings.IndexByte(pattern[i+1:], ']')
				if j >= 0 {
					cl := pattern[i+1 : i+1+j]
					if strings.HasPrefix(cl, "!") {
						cl = "^" + cl[1:]
					}
					out.WriteString("[" + cl + "]")
					i += j + 1
				} else {
					out.WriteString(`\[`)
				}
			default:
				if strings.ContainsRune(`.+(){}^$|\`, rune(c)) {
					out.WriteByte('\\')
				}
				out.WriteByte(c)
			}
		}
		re, err := regexp.Compile("^" + out.String() + "$")
		return err == nil && re.MatchString(value)
	}
	// span returns the literal text before the first glob token and after the
	// last one, walking whole tokens: a [class] counts up to its `]` inclusive,
	// so class members are never treated as literal anchors.
	span := func(s string) (pre, suf string, has bool) {
		first, last := -1, 0
		for i := 0; i < len(s); {
			switch s[i] {
			case '*':
				j := i + 1
				if j < len(s) && s[j] == '*' {
					j++
				}
				if first < 0 {
					first = i
				}
				last = j
				i = j
			case '?':
				if first < 0 {
					first = i
				}
				last = i + 1
				i++
			case '[':
				if k := strings.IndexByte(s[i+1:], ']'); k >= 0 {
					if first < 0 {
						first = i
					}
					last = i + k + 2
					i += k + 2
				} else {
					i++ // an unclosed class is a literal `[` in the matcher
				}
			default:
				i++
			}
		}
		if first < 0 {
			return s, s, false
		}
		return s[:first], s[last:], true
	}
	// classMembers lists single characters a class token can stand for: the
	// written members of a plain class (ranges reduced to their endpoints, `-`
	// skipped) or one character outside a negated class.
	classMembers := func(cl string) []string {
		body := cl[1 : len(cl)-1]
		neg := false
		if strings.HasPrefix(body, "!") || strings.HasPrefix(body, "^") {
			neg = true
			body = body[1:]
		}
		if !neg {
			var out []string
			for _, r := range body {
				if r == '-' {
					continue
				}
				out = append(out, string(r))
				if len(out) >= 8 {
					return out
				}
			}
			if len(out) == 0 {
				return []string{"x"}
			}
			return out
		}
		for _, r := range []rune{'z', 'Z', '0', '9', 'a', 'b', 'c'} {
			if !strings.ContainsRune(body, r) {
				return []string{string(r)}
			}
		}
		return []string{"x"}
	}
	// midFills lists candidate texts for the middle of s (between its literal
	// prefix and suffix): the base with every non-class token at its first
	// representative, plus one variant per character-class member.
	midFills := func(s string) []string {
		pre, suf, has := span(s)
		if !has {
			return nil
		}
		mid := s[len(pre) : len(s)-len(suf)]
		type cls struct {
			pos  int
			wid  int
			reps []string
		}
		var classes []cls
		var base []byte
		for i := 0; i < len(mid); {
			switch mid[i] {
			case '*':
				j := i + 1
				if j < len(mid) && mid[j] == '*' {
					j++
				}
				i = j // the first representative of `*` / `**` is empty
			case '?':
				base = append(base, 'x')
				i++
			case '[':
				if k := strings.IndexByte(mid[i+1:], ']'); k >= 0 {
					reps := classMembers(mid[i : i+k+2])
					classes = append(classes, cls{len(base), len([]byte(reps[0])), reps})
					base = append(base, []byte(reps[0])...)
					i += k + 2
				} else {
					base = append(base, '[')
					i++
				}
			default:
				base = append(base, mid[i])
				i++
			}
		}
		fills := []string{string(base)}
		for _, c := range classes {
			for _, m := range c.reps[1:] {
				fills = append(fills, string(base[:c.pos])+m+string(base[c.pos+c.wid:]))
			}
		}
		return fills
	}
	// classChars collects the member characters of every class token of s, as
	// standalone candidates: a common file may pin them even when the pattern's
	// prefix or a leading `**` leaves its middle unanchored.
	classChars := func(s string) []string {
		var out []string
		for i := 0; i < len(s); {
			if s[i] == '[' {
				if k := strings.IndexByte(s[i+1:], ']'); k >= 0 {
					out = append(out, classMembers(s[i:i+k+2])...)
					i += k + 2
					continue
				}
			}
			i++
		}
		return out
	}
	da := strings.HasSuffix(a, "/") && a != "/"
	db := strings.HasSuffix(b, "/") && b != "/"
	a = strings.TrimRight(a, "/")
	b = strings.TrimRight(b, "/")
	ga, gb := hasGlob(a), hasGlob(b)
	// A plain path that is a directory (the trailing slash in the brief) crosses
	// a glob when a file inside it could match the glob.
	crossDir := func(g, d string) bool {
		p, s, _ := span(g)
		p = strings.TrimRight(p, "/")
		if p == "" {
			// An unanchored glob may match at any depth: it can reach into d.
			return true
		}
		if p == d || strings.HasPrefix(p, d+"/") {
			// Everything the glob matches lives inside d.
			return true
		}
		for _, f := range []string{"", "x", "x/y"} {
			if glob(g, d+"/"+f) {
				return true
			}
			if s != "" && glob(g, d+"/"+f+s) {
				return true
			}
		}
		return false
	}
	crossPlain := func(g, t string) bool {
		if glob(g, t) {
			return true
		}
		p, _, has := span(g)
		if !has {
			return inside(g, t)
		}
		// A glob that starts with a wildcard has no literal prefix to anchor
		// a directory relation: it crosses a path only when it matches it.
		p = strings.TrimRight(p, "/")
		return p != "" && inside(p, t)
	}
	// dirTreeCross: g is a directory glob (a tree) and d a literal directory.
	// They cross when d is, or sits inside, a directory g matches (an
	// ancestor of d matches g), or when d contains a directory g could match
	// (d's segments match g's leading segments, a ** segment matching the
	// rest). A sibling tree under the same prefix crosses neither way.
	dirTreeCross := func(g, d string) bool {
		for p := d; p != "" && p != "." && p != "/"; p = path.Dir(p) {
			if glob(g, p) {
				return true
			}
		}
		gs, ds := strings.Split(g, "/"), strings.Split(d, "/")
		if len(ds) > len(gs) {
			return false
		}
		for i, seg := range ds {
			if gs[i] == "**" {
				return true
			}
			// The same glob dialect as the rest of pathsCross ([!..] negates).
			if !glob(gs[i], seg) {
				return false
			}
		}
		return true
	}
	switch {
	case da && db && !ga && !gb:
		return inside(a, b)
	case da && db && ga && !gb:
		return dirTreeCross(a, b)
	case da && db && gb && !ga:
		return dirTreeCross(b, a)
	case da && db:
		// Two directory globs: the glob x glob comparison below.
	case da && gb:
		return crossDir(b, a)
	case db && ga:
		return crossDir(a, b)
	case ga && !gb:
		return crossPlain(a, b)
	case gb && !ga:
		return crossPlain(b, a)
	}
	if !ga || !gb {
		return inside(a, b)
	}
	x, u, _ := span(a)
	y, v, _ := span(b)
	if !strings.HasPrefix(x, y) && !strings.HasPrefix(y, x) {
		return false
	}
	if !strings.HasSuffix(u, v) && !strings.HasSuffix(v, u) {
		return false
	}
	// The literal anchors agree; the globs cross only when a file could
	// match both. Each candidate that matches both is a real common file, so
	// this never warns without a possible common edit.
	longer := func(s, t string) string {
		if len(s) >= len(t) {
			return s
		}
		return t
	}
	p, s := longer(x, y), longer(u, v)
	fills := map[string]bool{
		"": true, "x": true, "x/y": true, "x/": true, "x/y/z": true,
	}
	for _, f := range midFills(a) {
		fills[f] = true
	}
	for _, f := range midFills(b) {
		fills[f] = true
	}
	for _, f := range classChars(a) {
		fills[f] = true
	}
	for _, f := range classChars(b) {
		fills[f] = true
	}
	for f := range fills {
		if c := p + f + s; glob(a, c) && glob(b, c) {
			return true
		}
	}
	return false
}
func effectiveBriefTree(body, workerCwd string) (string, bool) {
	if tree := dispatch.DeclaredWorktree(body); tree != "" {
		return tree, true
	}
	return workerCwd, false
}

type sharedTreeBriefs struct {
	body, stateDir string
}

func sharedTreeEditor(rows []string, live []any, self, selfCwd string, env platform.Env, cwd string, briefs ...sharedTreeBriefs) bool {
	var brief sharedTreeBriefs
	if len(briefs) > 0 {
		brief = briefs[0]
	}
	selfCwd, selfDeclared := effectiveBriefTree(brief.body, selfCwd)
	if selfCwd == "" {
		return false
	}
	for _, row := range rows {
		f := strings.Split(row, "\t")
		at := func(i int) string {
			if i < len(f) {
				return f[i]
			}
			return ""
		}
		if at(0) == "" || at(0) == self || !core.RoleIsEdit(at(3), env, cwd) {
			continue
		}
		otherCwd, otherDeclared := at(6), false
		if brief.stateDir != "" {
			report := core.LastReport(brief.stateDir, at(0))
			otherCwd, otherDeclared = effectiveBriefTree(pendingBriefSection(pendingBriefPath(report)), otherCwd)
		}
		// Preserve the historical literal roster comparison when neither
		// brief declares a tree; declared paths use the shared path rules.
		sameTree := otherCwd == selfCwd
		if selfDeclared || otherDeclared {
			sameTree = dispatch.SamePath(otherCwd, selfCwd, platform.Current())
		}
		if !sameTree {
			continue
		}
		for _, entry := range live {
			obj, ok := entry.(*jsonjs.Object)
			if !ok {
				continue
			}
			name, _ := obj.Get("name")
			pane, _ := obj.Get("pane_id")
			if name == at(0) && (pane == nil || pane == at(1)) {
				return true
			}
		}
	}
	return false
}

func safeLiveAgents(svc transport.Services) (agents []any) {
	defer func() {
		if recover() != nil {
			agents = nil
		}
	}()
	// The raw agent objects (the projection-free list), re-parsed so the
	// readers keep the object access they have always used; a failed list
	// dies inside the call, as the die-on-failure adapter did.
	rep := svc.Legacy.AgentListRaw(context.Background(), transport.Call{Timeout: herdr.Timeout})
	agents = make([]any, 0, len(rep.Value))
	for _, raw := range rep.Value {
		v, _ := jsonjs.Parse(raw)
		agents = append(agents, v)
	}
	return agents
}

// isInteractiveReady reports whether the agent's input is ready to take the
// prompt: the interactive_ready flag the state read reports, fail-open when
// the read or its body is unreadable, exactly as the adapter call did.
func isInteractiveReady(agent string, svc transport.Services) bool {
	rep := svc.Legacy.AgentGetRaw(context.Background(), transport.Target{ID: agent}, transport.Call{Timeout: herdr.Timeout})
	if rep.Err != nil || rep.Value == "" {
		return true
	}
	value, err := jsonjs.Parse([]byte(rep.Value))
	if err != nil {
		return true
	}
	root, ok := value.(*jsonjs.Object)
	if !ok {
		return true
	}
	result, _ := root.Get("result")
	resultObject, ok := result.(*jsonjs.Object)
	if !ok {
		return true
	}
	agentValue, _ := resultObject.Get("agent")
	agentObject, ok := agentValue.(*jsonjs.Object)
	if !ok {
		return true
	}
	ready, found := agentObject.Get("interactive_ready")
	return !found || ready == nil || ready == true
}

func authCauses(screen string) []string {
	causes := []string{}
	seen := map[string]bool{}
	for _, line := range strings.Split(strings.ReplaceAll(screen, "\r\n", "\n"), "\n") {
		d := provider.ProviderDetect("idle", line)
		if d != nil && d.Status == "provider-error" && d.Auth && !seen[d.Cause] {
			seen[d.Cause] = true
			causes = append(causes, d.Cause)
		}
	}
	return causes
}

func staleAuthBlock(readState func() stateProbe, readVisible func() (string, bool), h0, preSeq string, enterSent, resent bool) bool {
	if enterSent || resent {
		return false
	}
	st := readState()
	if st.State != "blocked" {
		return false
	}
	if preSeq != "" && st.Seq != "" && st.Seq != preSeq {
		return false
	}
	screen, _ := readVisible()
	if strconv.FormatUint(uint64(waitpkg.CksumField(screen)), 10) != h0 {
		return false
	}
	d := provider.ProviderDetectTextsWithStreamGate(st.State, screen, "", "", provider.NoStreamProvenance)
	return d != nil && d.Status == "provider-error" && d.Auth
}

// A post-send observation must both begin and finish within the shared
// ceiling. Passing the remaining time bounds the transport call itself.
func dispatchObservationCall(ceiling *dispatchWaitBudget) (transport.Call, bool) {
	timeout := herdr.Timeout
	if ceiling != nil {
		timeout = min(timeout, ceiling.deadline.Sub(dispatchCeilingNow()))
	}
	return transport.Call{Timeout: timeout}, timeout > 0
}

func readDispatchObservation(svc transport.Services, agent, source string, lines *int, ceiling *dispatchWaitBudget, boundedOMP bool) transport.Reply[string] {
	observationCall := dispatchObservationCall
	if boundedOMP {
		observationCall = ompDispatchObservationCall
	}
	call, ok := observationCall(ceiling)
	if !ok {
		return transport.Reply[string]{}
	}
	ctx, cancel := context.WithTimeout(context.Background(), call.Timeout)
	defer cancel()
	reply := svc.Runtime.Read(ctx, transport.Target{ID: agent}, transport.Read{Source: source, Lines: lines}, call)
	checkCtx := context.Background()
	if boundedOMP {
		checkCtx = ctx
	}
	if !ompDispatchEvidenceCurrent(checkCtx, ceiling) {
		return transport.Reply[string]{}
	}
	return reply
}

func noWaitObservation(agent, role, kind, lane, model, report string, env platform.Env, svc transport.Services, ctx *core.Config, priorAuth map[string]bool, ceiling *dispatchWaitBudget, ompJournalArmed bool) (string, *jsonjs.Object) {
	if nonEmpty(report) {
		return "submitted", nil
	}
	var st stateProbe
	if ompJournalArmed {
		st = readOMPDispatchState(svc, agent, ceiling)
		if st.State == "" {
			return "submitted", nil
		}
	} else {
		call, ok := dispatchObservationCall(ceiling)
		if !ok {
			return "submitted", nil
		}
		st = readState(svc, agent, call)
	}
	if st.State == "working" || st.State == "unavailable" {
		return "submitted", nil
	}
	visible20 := readDispatchObservation(svc, agent, "visible", intPtr(20), ceiling, ompJournalArmed).Value
	if q := provider.QuotaDetect(st.State, visible20); q != nil {
		if lane == "" {
			lane = core.LaneOfRole(ctx, role, env)
		}
		return "quota", jsonjs.O("status", "quota", "lane", lane, "model", model, "match", q[0], "renewal", q[1])
	}
	if line := provider.DiskFullDetect(st.State, visible20); line != "" {
		fmt.Fprintf(platform.Stderr, "soho: warning: worker '%s' hit a disk error: %s; free space (soho gc removes registered copies) and dispatch again\n", agent, line)
	}
	visible40 := readDispatchObservation(svc, agent, "visible", intPtr(40), ceiling, ompJournalArmed).Value
	if provider.DialogKind(kind, visible40) == "question" {
		return "submitted", nil
	}
	recent := readDispatchObservation(svc, agent, "recent-unwrapped", intPtr(40), ceiling, ompJournalArmed).Value
	d := core.ProviderDetectTextsWithStreamGate(st.State, recent, core.Cfg(ctx, "provider_capacity_texts", "", env), core.Cfg(ctx, "provider_error_texts", "", env), provider.NoStreamProvenance)
	if d != nil && d.Status == "provider-error" && ((d.Auth && !priorAuth[d.Cause]) || core.IsModelPlanError(d.Cause)) {
		if lane == "" {
			lane = core.LaneOfRole(ctx, role, env)
		}
		return "provider-error", jsonjs.O("status", "provider-error", "lane", lane, "model", model, "cause", d.Cause)
	}
	return "submitted", nil
}

func cmdRun(argv []string, ctx *core.Config, env platform.Env, cwd string) int {
	if len(argv) < 1 || argv[0] == "" {
		fmt.Fprintln(platform.Stderr, "soho: 1: role")
		return 1
	}
	if len(argv) < 2 || argv[1] == "" {
		fmt.Fprintln(platform.Stderr, "soho: 2: brief.md")
		return 1
	}
	role, brief := argv[0], argv[1]
	platform.LauncherPath(env)
	spawnArgs, dispatchArgs, noWait := splitRunArgs(argv[2:])
	// SOH-592: create the brief's declared worktree when it is missing,
	// then lint before spawning with the same findings function and exit
	// codes dispatch uses, so a strict refusal costs no pane and the lint
	// tree is the declared worktree dispatch will lint against.
	briefBody := ""
	if data, err := os.ReadFile(brief); err == nil {
		briefBody = platform.DecodeText(data)
	}
	declared := dispatch.DeclaredWorktree(briefBody)
	if declared != "" {
		if code := runEnsureDeclaredWorktree(declared, briefBody, ctx, env, cwd); code != 0 {
			return code
		}
		if !runSpawnHasCwd(spawnArgs) {
			at := slices.Index(spawnArgs, "--")
			if at < 0 {
				at = len(spawnArgs)
			}
			spawnArgs = slices.Insert(spawnArgs, at, "--cwd", declared)
		}
	}
	runLintBeforeSpawn(role, brief, spawnArgs, declared, ctx, env, cwd)
	// SOH-801: the round guard's ledger check runs before the spawn, so a
	// brief_lint=strict refusal of a slice with open P0–P2 findings leaves no
	// worker, no roster row and no task file; dispatch's own guard still runs
	// after the spawn, so under warn the warning prints exactly once.
	runRoundGuardBeforeSpawn(role, briefBody, ctx, env, cwd)
	spawnArgs = deriveRunJailReadOnly(briefBody, runWorkerTree(spawnArgs, declared, cwd), spawnArgs)
	oldOut := platform.Stdout
	var spawnOut strings.Builder
	platform.Stdout = &spawnOut
	var spawnErr any
	func() {
		defer func() { spawnErr = recover(); platform.Stdout = oldOut }()
		runSpawnCmd(append([]string{role}, spawnArgs...), ctx, env, cwd)
	}()
	if spawnErr != nil {
		panic(spawnErr)
	}
	spawned := strings.TrimRight(spawnOut.String(), "\n")
	value, err := jsonjs.Parse([]byte(spawned))
	name := "null"
	if err == nil {
		if obj, ok := value.(*jsonjs.Object); ok {
			if v, ok := obj.Get("name"); ok && v != nil {
				name = fmt.Sprint(v)
			}
		}
	}
	fmt.Fprintln(platform.Stdout, spawned)
	dispatchCode, wakeOutcome := cmdDispatchWithWakeOutcome(append([]string{name, brief}, dispatchArgs...), ctx, env, cwd)
	if !noWait {
		_ = stats.CmdCollect([]string{name}, stats.CommandContext{Config: ctx, Env: env, Cwd: cwd, FrictionLog: frictionLogPath})
	} else if dispatchCode == 0 && env.Get("SOHO_TRANSPORT") == "hc" && !wakeOutcome.attempted {
		// SOH-592: dispatch normally arms the wake itself on native Core.
		// Run keeps the fallback for dispatch_wake=off and for a queued
		// dispatch, which made no dispatch arm attempt, so a successful run
		// arms only once; the legacy transport arms nothing.
		_ = waitpkg.CmdWait([]string{name, "--wake", "--any"}, ctx, env, cwd)
	}
	return 0
}

// runLintBeforeSpawn is the pre-spawn half of dispatch's brief lint
// (SOH-592): the same BriefLintFindings and brief_lint setting, against
// the tree the worker will run in -- the declared Worktree, else the
// spawn --cwd flag, else the caller cwd (spawn's own default) -- in
// place of the roster row dispatch reads after spawning. A strict
// refusal dies with dispatch's exit 2 before any spawn, with the same
// message it carries today. Under warn the pre-spawn lint prints nothing
// (SOH-850): the final dispatch lint after the spawn is the sole emitter
// of every warning and fault, each exactly once on `soho run` — the split
// the round guard (SOH-801) and the slice size (SOH-846 review F1) already
// keep. A role with no role file skips the lint so the
// spawn keeps refusing it with its own code, as dispatch checks the
// role before linting. A --reuse spawn may land on a worker with a
// previous task, so its inherited-Owned warning is left to dispatch's
// lint, which knows the worker it spawned.
func runLintBeforeSpawn(role, brief string, spawnArgs []string, declared string, ctx *core.Config, env platform.Env, cwd string) {
	if core.RoleFile(role, env, cwd) == "" {
		return
	}
	flagCwd := ""
	reuse := false
	for i := 0; i < len(spawnArgs); i++ {
		if spawnArgs[i] == "--" {
			break
		}
		if spawnArgs[i] == "--reuse" {
			reuse = true
		}
		if spawnArgs[i] == "--cwd" && i+1 < len(spawnArgs) {
			flagCwd = spawnArgs[i+1]
			i++
		}
	}
	workerCwd := declared
	if workerCwd == "" {
		workerCwd = flagCwd
	}
	if workerCwd == "" {
		workerCwd = cwd
	}
	options := dispatch.BriefLintOptions{ReadOnly: !core.RoleIsEdit(role, env, cwd), Role: role, WorkerCwd: workerCwd, OrchestratorCwd: cwd, PreviousTask: reuse, SliceSizeSilent: true}
	findings := dispatch.BriefLintFindings(brief, ctx, env, options)
	if findings.Mode == "off" {
		return
	}
	for _, w := range findings.Warnings {
		if findings.Mode == "strict" && slices.Contains(findings.UnseenPaths, w) {
			core.DieFriction(w, 2, frictionLogPath, "dispatch")
		}
		if findings.Mode == "strict" { // SOH-850: warn's print belongs to the dispatch lint, the sole emitter
			core.Warn(w, frictionLogPath, "dispatch")
		}
	}
	// SOH-846 review F1: the silent lint keeps the one pre-spawn slice-size
	// behaviour — a malformed exception line refuses under strict before any
	// spawn, with the message the combined MissingMessage carried before —
	// and prints nothing in warn mode: the dispatch lint after the spawn is
	// the sole emitter of the fault there.
	if findings.Mode == "strict" && findings.SliceSizeFault != "" {
		message := findings.SliceSizeFault
		if findings.MissingMessage != "" {
			message = findings.MissingMessage + "; " + findings.SliceSizeFault
		}
		core.DieFriction(message+" (brief_lint=strict)", 2, frictionLogPath, "dispatch")
	}
	// SOH-850: warn's fault print belongs to the dispatch lint; strict refuses here.
	if findings.Mode == "strict" && findings.MissingMessage != "" {
		core.DieFriction(findings.MissingMessage+" (brief_lint=strict)", 2, frictionLogPath, "dispatch")
	}
}

// runSpawnHasCwd reports whether the spawn arguments already carry a
// --cwd flag before the `--` native-args separator.
func runSpawnHasCwd(spawnArgs []string) bool {
	for i := 0; i < len(spawnArgs); i++ {
		if spawnArgs[i] == "--" {
			return false
		}
		if spawnArgs[i] == "--cwd" {
			return true
		}
	}
	return false
}

// concreteOwnedPaths is collaborate start's own call path for the concrete
// input files an assignment needs. It keeps the contract that reader had
// before the audit and the overlap warning tightened the shared grammar: a
// value counts when it carries a separator or a dot (or the platform's own
// absolute spelling), and a plain list item is one value, so
// build.spec-template still names a concrete file. Nothing else calls it.
func concreteOwnedPaths(body string, aliases map[string][]string) []string {
	return ownedPathsIn(body, aliases, "", true)
}

// ownedItemValues is the value list of one Owned item. An item with a
// backticked span goes through gittree.OwnedItemPathsAnchored, the rule of the
// lint and the audit; an item without one gives every plain path before its
// note. With concrete, every remaining backticked span counts as written and a
// plain item is one value, which is the contract ownedPathsIn had on the base.
func ownedItemValues(item string, quoted []string, spans int, tree string, concrete bool) []string {
	switch {
	case concrete && strings.HasPrefix(item, "`"):
		return quoted
	case concrete:
		return append(append([]string{}, quoted...), item)
	case spans == 0:
		return gittree.OwnedPlainPaths(item)
	}
	return gittree.OwnedItemPathsAnchored(item, quoted, tree, nil)
}

func splitRunArgs(argv []string) ([]string, []string, bool) {
	spawnArgs, dispatchArgs := []string{}, []string{}
	noWait := false
	valueFlags := map[string]bool{"--name": true, "--kind": true, "--direction": true, "--ratio": true, "--cwd": true, "--pane": true, "--effort": true, "--model": true, "--approvals": true, "--tab-label": true, "--mcp": true, "--ai-jail": true, "--jail-read-only": true, "--config-dir": true, "--env-from": true}
	for i := 0; i < len(argv); i++ {
		a := argv[i]
		if a == "--" {
			spawnArgs = append(spawnArgs, argv[i:]...)
			break
		}
		if valueFlags[a] {
			if i+1 >= len(argv) {
				core.DieFriction("run: "+a+" expects a value", 2, frictionLogPath, "run")
			}
			spawnArgs = append(spawnArgs, a, argv[i+1])
			i++
			continue
		}
		switch a {
		case "--reuse", "--fresh":
			spawnArgs = append(spawnArgs, a)
		case "--force":
			// DJA-392: the spawn's pressure-refusal skip (the warning line
			// still goes out); run never applies it to anything else.
			spawnArgs = append(spawnArgs, a)
		case "--timeout":
			if i+1 >= len(argv) {
				core.DieFriction("run: --timeout expects a value", 2, frictionLogPath, "run")
			}
			// Refused before the spawn: run opens the pane before dispatch, so
			// an invalid duration must not cost a pane.
			if _, ok := core.ParseTimeoutMS(argv[i+1]); !ok {
				core.DieFriction(fmt.Sprintf("dispatch: --timeout expects milliseconds or a duration such as 90s, 30m or 2h, got '%s'", argv[i+1]), 2, frictionLogPath, "dispatch")
			}
			dispatchArgs = append(dispatchArgs, a, argv[i+1])
			i++
		case "--format":
			// SOH-797: a dispatch flag — forwarded once the value passes
			// the two refusals below; dispatch validates it again there
			// (newDispatchWriter), once before any dispatch effect. A
			// missing value exits 2 here, before the spawn, like the
			// other value flags. A following token that starts with "-"
			// (including "--") is a missing value, and the value is
			// checked here with dispatch's own message, so a missing or
			// invalid value dies before the spawn leaves a worker behind
			// (correction round 1, F1).
			if i+1 >= len(argv) || strings.HasPrefix(argv[i+1], "-") {
				core.DieFriction("run: --format expects a value", 2, frictionLogPath, "run")
			}
			if argv[i+1] != "concise" && argv[i+1] != "detailed" {
				core.DieFriction("dispatch: --format must be concise or detailed", 2, frictionLogPath, "dispatch")
			}
			dispatchArgs = append(dispatchArgs, a, argv[i+1])
			i++
		case "--no-wait":
			dispatchArgs = append(dispatchArgs, a)
			noWait = true
		default:
			core.DieFriction("run: unknown option "+a, 2, frictionLogPath, "run")
		}
	}
	return spawnArgs, dispatchArgs, noWait
}

type ompDispatchIdentity struct {
	Name      string `json:"name"`
	Kind      string `json:"agent"`
	Pane      string `json:"pane_id"`
	Terminal  string `json:"terminal_id"`
	Workspace string `json:"workspace_id"`
	Session   struct {
		Kind string `json:"kind"`
		Path string `json:"value"`
	} `json:"agent_session"`
}

// Legacy Herdr turns integer-millisecond subprocess timeouts of zero off.
func ompDispatchObservationCall(ceiling *dispatchWaitBudget) (transport.Call, bool) {
	call, ok := dispatchObservationCall(ceiling)
	return call, ok && call.Timeout >= time.Millisecond
}

func ompDispatchEvidenceCurrent(ctx context.Context, ceiling *dispatchWaitBudget) bool {
	return ctx.Err() == nil && (ceiling == nil || dispatchCeilingNow().Before(ceiling.deadline))
}

func readOMPDispatchState(svc transport.Services, agent string, ceiling *dispatchWaitBudget) stateProbe {
	call, ok := ompDispatchObservationCall(ceiling)
	if !ok {
		return stateProbe{}
	}
	ctx, cancel := context.WithTimeout(context.Background(), call.Timeout)
	defer cancel()
	st := stateFromReply(svc.Runtime.Get(ctx, transport.Target{ID: agent}, call))
	if !ompDispatchEvidenceCurrent(ctx, ceiling) {
		return stateProbe{}
	}
	return st
}

// readOMPDispatchIdentity returns the compared identity fields plus the
// reported session source, all from the same bounded pane read. The source
// stays out of ompDispatchIdentity so the established warm comparison is
// unchanged; only a cold receipt requires it to be "herdr:omp".
func readOMPDispatchIdentity(svc transport.Services, pane string, ceiling *dispatchWaitBudget) (ompDispatchIdentity, string) {
	call, ok := ompDispatchObservationCall(ceiling)
	if !ok {
		return ompDispatchIdentity{}, ""
	}
	ctx, cancel := context.WithTimeout(context.Background(), call.Timeout)
	defer cancel()
	identity, source := readOMPIdentityCtx(svc, pane, ctx, call)
	if !ompDispatchEvidenceCurrent(ctx, ceiling) {
		return ompDispatchIdentity{}, ""
	}
	return identity, source
}

// readOMPIdentityCtx is the shared identity read used by dispatch, compact and
// the native event consumer. All of them must compare the same live fields
// from the same bounded pane read.
func readOMPIdentityCtx(svc transport.Services, pane string, ctx context.Context, call transport.Call) (ompDispatchIdentity, string) {
	rep := svc.Legacy.AgentGetRaw(ctx, transport.Target{ID: pane}, call)
	if !rep.Valid || rep.Err != nil || ctx.Err() != nil {
		return ompDispatchIdentity{}, ""
	}
	var response struct {
		Result struct {
			Agent struct {
				Name      string `json:"name"`
				Kind      string `json:"agent"`
				Pane      string `json:"pane_id"`
				Terminal  string `json:"terminal_id"`
				Workspace string `json:"workspace_id"`
				Session   struct {
					Kind   string `json:"kind"`
					Source string `json:"source"`
					Path   string `json:"value"`
				} `json:"agent_session"`
			} `json:"agent"`
		} `json:"result"`
	}
	if err := json.Unmarshal([]byte(rep.Value), &response); err != nil || ctx.Err() != nil {
		return ompDispatchIdentity{}, ""
	}
	full := response.Result.Agent
	identity := ompDispatchIdentity{Name: full.Name, Kind: full.Kind, Pane: full.Pane, Terminal: full.Terminal, Workspace: full.Workspace}
	identity.Session.Kind, identity.Session.Path = full.Session.Kind, full.Session.Path
	return identity, full.Session.Source
}

// armOMPDispatchArrival samples the journal before input. Only a single
// added user marker can trigger a bounded post-send identity probe. A legacy
// herdr:omp session whose announced journal is exactly absent before send
// gets a cold receipt: its identity is pinned on the first post-send open and
// the new journal must carry a v3 header bound to the announced filename.
func armOMPDispatchArrival(svc transport.Services, sd, agent, pane, row, marker string, ceiling *dispatchWaitBudget) func() bool {
	if pane == "" {
		return nil
	}
	initial, initialSource := readOMPDispatchIdentity(svc, pane, ceiling)
	path := initial.Session.Path
	if initial.Name != agent || initial.Kind != "omp" || initial.Pane != pane || initial.Workspace != filepath.Base(sd) ||
		strings.TrimSpace(initial.Terminal) == "" || initial.Session.Kind != "path" || !filepath.IsAbs(path) ||
		strings.HasPrefix(filepath.ToSlash(filepath.VolumeName(path)), "//") {
		return nil
	}
	call, ok := dispatchObservationCall(ceiling)
	if !ok {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), call.Timeout)
	defer cancel()
	receipt, armed := transcript.OpenOMPReceipt(ctx, path)
	// The optional cold preflight shares the warm preflight's deadline. Only
	// a proved legacy herdr:omp session source can use it; a failed warm
	// probe that could not prove exact ENOENT never promotes an ineligible
	// state, because OpenOMPColdReceipt checks the path again on that same
	// context.
	cold := !armed && initialSource == "herdr:omp"
	if cold {
		receipt, armed = transcript.OpenOMPColdReceipt(ctx, path)
	}
	if !armed {
		return nil
	}
	if _, ok := dispatchObservationCall(ceiling); !ok {
		return nil
	}
	count := func(confirm func() bool) (int, bool) {
		call, ok := dispatchObservationCall(ceiling)
		if !ok {
			return 0, false
		}
		ctx, cancel := context.WithTimeout(context.Background(), call.Timeout)
		defer cancel()
		var n int
		var readable bool
		if cold {
			n, readable = receipt.CountCold(ctx, marker, confirm)
		} else {
			n, readable = receipt.Count(ctx, marker, confirm)
		}
		_, withinBudget := dispatchObservationCall(ceiling)
		return n, readable && withinBudget
	}
	probed := false
	return func() bool {
		if probed {
			return false
		}
		if current, ok := count(nil); !ok || current != 1 {
			return false
		}
		probed = true
		if current, source := readOMPDispatchIdentity(svc, pane, ceiling); current != initial || (cold && source != initialSource) {
			return false
		}
		// The same file must still contain exactly one new marker after
		// observing the live worker. Unrelated append records can race it.
		current, ok := count(func() bool { return core.RosterLine(sd, agent) == row })
		return ok && current == 1
	}
}

// runWorkerTree is the tree the worker will run in, the same fallback
// runLintBeforeSpawn lints against: the brief's declared Worktree, else
// the spawn --cwd flag, else the caller cwd (spawn's own default).
func runWorkerTree(spawnArgs []string, declared, cwd string) string {
	if declared != "" {
		return declared
	}
	for i := 0; i < len(spawnArgs); i++ {
		if spawnArgs[i] == "--" {
			break
		}
		if spawnArgs[i] == "--cwd" && i+1 < len(spawnArgs) {
			return spawnArgs[i+1]
		}
	}
	return cwd
}

// deriveRunJailReadOnly derives the spawn --jail-read-only set of a run
// from its brief (SOH-623 stage c2). Without --ai-jail the brief's
// Read-only lines change nothing and print one warning. With --ai-jail
// the set is the worker tree's VALIDATION.md when it exists plus each
// well-formed Read-only path, de-duplicated in that order, passed as one
// --jail-read-only per path before the `--` native-args separator; a
// declared path missing from the worker tree refuses with exit 2 before
// any spawn. A malformed line contributes no path here: the lint owns
// it (warn warns, strict refuses, off stays silent).
func deriveRunJailReadOnly(briefBody, workerTree string, spawnArgs []string) []string {
	lines := dispatch.ReadOnlyLines(briefBody)
	hasJail := false
	at := len(spawnArgs)
	for i, a := range spawnArgs {
		if a == "--" {
			at = i
			break
		}
		if a == "--ai-jail" {
			hasJail = true
		}
	}
	if !hasJail {
		if len(lines) > 0 {
			core.Warn("Read-only lines apply only with --ai-jail", frictionLogPath, "run")
		}
		return spawnArgs
	}
	paths := []string{}
	seen := map[string]bool{}
	add := func(p string) {
		if !seen[p] {
			seen[p] = true
			paths = append(paths, p)
		}
	}
	if info, err := os.Stat(filepath.Join(workerTree, "VALIDATION.md")); err == nil && !info.IsDir() {
		add("VALIDATION.md")
	}
	for _, line := range lines {
		if line.Malformed != "" {
			continue
		}
		if _, err := os.Stat(filepath.Join(workerTree, line.Path)); err != nil {
			core.DieFriction(fmt.Sprintf("run: Read-only path '%s' does not exist in the worker tree; nothing was spawned", line.Path), 2, frictionLogPath, "run")
		}
		add(line.Path)
	}
	extra := []string{}
	for _, p := range paths {
		extra = append(extra, "--jail-read-only", p)
	}
	return slices.Insert(spawnArgs, at, extra...)
}

// runSpawnCmd is the spawn entry cmdRun calls; tests replace it to observe
// the spawn arguments `run` hands to spawn.
var runSpawnCmd = spawn.CmdSpawn

// dispatchRoundIdentity is the SOH-562 (decision 2) round identity record of
// one dispatch, written into its sidecar: the slice the brief belongs to —
// the declared 'Slice:' key, or the task lineage's key when the brief
// declares none or its line is malformed — the round number (1 for a brief
// without a Review: line, one more than the highest round recorded for the
// same slice in this state dir for a brief with one), the role kind of the
// brief (author for an edit role, reviewer for a review role), the brief's
// declared Worktree: and the report path. The worker's session identity is
// the sidecar's own session field, already recorded.
type dispatchRoundIdentity struct {
	SliceKey      string
	SliceDeclared bool
	Round         int
	RoleKind      string
	Worktree      string
	Report        string
}

// dispatchRoundIdentityFor builds the round identity record of the dispatch
// about to be sent. The role kind comes from the role's own rule: an edit
// role is the slice's author, a review role its reviewer, and a role that is
// neither records nothing (a nil record, so no sidecar field). The slice
// key is the brief's declared 'Slice:' line when it is well formed; without
// it — or with a malformed line, which the lint faults separately — the key
// is the task lineage's: the stem of the task's stable report, the same for
// the original brief and all its amendments (taskReportAfterDispatch), so
// an amendment chain shares the derived key. The round is 1 without a
// Review: line and, with one, one more than the highest round recorded for
// the same slice in this state dir; an unreadable ledger leaves the count
// at what could be read, never a refusal (stage a carries no guard).
func dispatchRoundIdentityFor(briefRaw, sd, role string, env platform.Env, cwd, taskReport, report string) *dispatchRoundIdentity {
	roleKind := ""
	switch {
	case core.RoleIsEdit(role, env, cwd):
		roleKind = "author"
	case core.IsReviewRole(role):
		roleKind = "reviewer"
	}
	if roleKind == "" {
		return nil
	}
	key := ""
	declared := false
	if decl := dispatch.DeclaredSlice(briefRaw); decl.Found && decl.WellFormed {
		key, declared = decl.Key, true
	} else {
		key = strings.TrimSuffix(filepath.Base(taskReport), ".current.md")
	}
	round := 1
	if dispatch.DeclaredReview(briefRaw) != "" {
		highest := 0
		for _, recorded := range rounds.List(sd, key) {
			if recorded.Round > highest {
				highest = recorded.Round
			}
		}
		round = highest + 1
	}
	return &dispatchRoundIdentity{
		SliceKey:      key,
		SliceDeclared: declared,
		Round:         round,
		RoleKind:      roleKind,
		Worktree:      dispatch.DeclaredWorktree(briefRaw),
		Report:        report,
	}
}

// firstDispatchRoundRecord picks the record of the optional variadic of the
// sidecar writers: the one dispatch computed, or nil when it called without
// one (a test, or a path that composes no record).
func firstDispatchRoundRecord(records []*dispatchRoundIdentity) *dispatchRoundIdentity {
	if len(records) == 0 {
		return nil
	}
	return records[0]
}

// addDispatchRoundIdentity records the round identity on the sidecar just
// written, the way addTaskToSidecarWithClassVariants keeps the task fields:
// read, set, write back without following a link (DJA-443). A nil record —
// a role that is neither edit nor review — writes nothing.
func addDispatchRoundIdentity(path string, rec *dispatchRoundIdentity) error {
	if rec == nil {
		return nil
	}
	raw, err := core.ReadScratchReport(path)
	if err != nil {
		return err
	}
	value, err := jsonjs.Parse(raw)
	if err != nil {
		return err
	}
	obj, ok := value.(*jsonjs.Object)
	if !ok {
		return fmt.Errorf("the sidecar %s is not a JSON object", path)
	}
	obj.Set("slice", jsonjs.O("key", rec.SliceKey, "declared", rec.SliceDeclared))
	obj.Set("round", rec.Round)
	obj.Set("role_kind", rec.RoleKind)
	if rec.Worktree != "" {
		obj.Set("worktree", rec.Worktree)
	}
	if rec.Report != "" {
		obj.Set("report", rec.Report)
	}
	return core.WriteScratchFile(path, jsonjs.Stringify(obj)+"\n")
}

// sidecarDispatchRoundIdentity reads the round identity recorded on an
// attempt sidecar, so the submission and arrival rewrites of the same
// dispatch keep it under the SOH-534 retention rule: only a sidecar whose
// stored brief digest and role match the expected attempt supplies it — a
// missing, unreadable or malformed sidecar, one without the fields, or one
// left at the path by another attempt has none.
func sidecarDispatchRoundIdentity(path, briefSHA, role string) *dispatchRoundIdentity {
	if briefSHA == "" {
		return nil
	}
	obj := authorObject(path)
	if obj == nil || authorString(obj, "brief_sha256") != briefSHA || authorString(obj, "role") != role {
		return nil
	}
	sliceValue, ok := obj.Get("slice")
	if !ok {
		return nil
	}
	slice, ok := sliceValue.(*jsonjs.Object)
	if !ok {
		return nil
	}
	keyValue, ok := slice.Get("key")
	key, isStr := keyValue.(string)
	if !ok || !isStr || key == "" {
		return nil
	}
	roundValue, ok := obj.Get("round")
	if !ok {
		return nil
	}
	number, isNum := roundValue.(float64)
	if !isNum || number != float64(int(number)) {
		return nil
	}
	roleKindValue, ok := obj.Get("role_kind")
	if !ok {
		return nil
	}
	roleKind, isStr := roleKindValue.(string)
	if !isStr || roleKind == "" {
		return nil
	}
	rec := &dispatchRoundIdentity{SliceKey: key, Round: int(number), RoleKind: roleKind}
	if declaredValue, ok := slice.Get("declared"); ok {
		rec.SliceDeclared, _ = declaredValue.(bool)
	}
	if v, ok := obj.Get("worktree"); ok {
		if s, isStr := v.(string); isStr {
			rec.Worktree = s
		}
	}
	if v, ok := obj.Get("report"); ok {
		if s, isStr := v.(string); isStr {
			rec.Report = s
		}
	}
	return rec
}

// dispatchWakeOutcome records whether the dispatch itself made the wake
// attempt. Run uses it to avoid a second arm without changing dispatch's
// result or its output order.
type dispatchWakeOutcome struct {
	attempted bool
	armed     bool
}

func cmdDispatchWithWake(argv []string, ctx *core.Config, env platform.Env, cwd string) int {
	code, _ := cmdDispatchWithWakeOutcome(argv, ctx, env, cwd)
	return code
}

// cmdDispatchWithWakeOutcome is the public dispatch wrapper. It captures the
// result just long enough to identify a queued dispatch, replays the result,
// and then uses the manual wake path. Internal reopen/resume callers keep
// calling cmdDispatchWithOptions directly and are unchanged.
func cmdDispatchWithWakeOutcome(argv []string, ctx *core.Config, env platform.Env, cwd string) (int, dispatchWakeOutcome) {
	oldOut := platform.Stdout
	var out bytes.Buffer
	platform.Stdout = &out
	code := 0
	func() {
		defer func() {
			platform.Stdout = oldOut
			if value := recover(); value != nil {
				fmt.Fprint(oldOut, out.String())
				panic(value)
			}
		}()
		code = cmdDispatchWithOptions(argv, ctx, env, cwd, dispatchOptions{})
	}()
	platform.Stdout = oldOut
	fmt.Fprint(oldOut, out.String())
	outcome := dispatchWakeOutcome{}
	status, agent := dispatchWakeResult(out.String())
	if code != 0 || !slices.Contains(argv, "--no-wait") || env.Get("SOHO_TRANSPORT") != "hc" || core.Cfg(ctx, "dispatch_wake", "on", env) == "off" || status == "queued" || agent == "" {
		return code, outcome
	}
	outcome.attempted = true
	outcome.armed = armDispatchWake(agent, ctx, env, cwd)
	return code, outcome
}

func dispatchWakeResult(output string) (status, agent string) {
	lines := strings.Split(strings.TrimSpace(output), "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		if lines[i] == "" {
			continue
		}
		value, err := jsonjs.Parse([]byte(lines[i]))
		if err != nil {
			continue
		}
		obj, ok := value.(*jsonjs.Object)
		if !ok {
			continue
		}
		statusValue, ok := obj.Get("wait_status")
		if !ok {
			continue
		}
		if text, ok := statusValue.(string); ok {
			agentValue, _ := obj.Get("agent")
			agentName, _ := agentValue.(string)
			return text, agentName
		}
	}
	return "", ""
}

// armDispatchWake runs the same CmdWait path as a manual wake, but keeps
// the dispatch result intact when arming fails. The arming JSON is replayed
// after the dispatch JSON, in the order run has always used.
func armDispatchWake(agent string, ctx *core.Config, env platform.Env, cwd string) bool {
	oldOut, oldErr := platform.Stdout, platform.Stderr
	var out, errText bytes.Buffer
	platform.Stdout, platform.Stderr = &out, &errText
	code := -1
	reason := ""
	func() {
		defer func() {
			if value := recover(); value != nil {
				code = -1
				reason = fmt.Sprint(value)
			}
		}()
		code = waitpkg.CmdWait([]string{agent, "--wake", "--any"}, ctx, env, cwd)
	}()
	platform.Stdout, platform.Stderr = oldOut, oldErr
	if code != 0 || reason != "" {
		reason = strings.TrimSpace(strings.Split(reason, "\n")[0])
		if reason == "" {
			reason = strings.TrimSpace(strings.Split(errText.String(), "\n")[0])
		}
		if reason == "" {
			reason = fmt.Sprintf("wait exited %d", code)
		}
		fmt.Fprintf(oldErr, "soho: dispatch: the wake was not armed: %s; arm it with: soho wait %s --wake --any\n", reason, agent)
		return false
	}
	fmt.Fprint(oldOut, out.String())
	fmt.Fprint(oldErr, errText.String())
	return true
}
