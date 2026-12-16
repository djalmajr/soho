package spawn

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/kinds"
	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/transport"
	"github.com/djalmajr/soho/internal/workerexit"
)

// workerExitSupervisedKind reports the kinds and transport the managed
// worker-exit path admits, without the platform gate: fresh Claude, Grok,
// OpenCode and Codex launches on desktop Core.
func workerExitSupervisedKind(kind string, env platform.Env) bool {
	if env.Get("SOHO_TRANSPORT") != "hc" {
		return false
	}
	switch kind {
	case "claude", "grok", "codex", "opencode":
		return true
	}
	return false
}

// workerExitManaged reports the narrow native paths this candidate admits:
// fresh Claude, Grok, OpenCode and Codex launches on desktop Core. A reuse, a
// legacy transport, an unsupported host and every other kind keep their exact
// existing paths. The backend applies the per-kind launch-profile gate before
// any of these wrap branches run.
func workerExitManaged(kind string, env platform.Env) bool {
	if !workerExitSupervisedKind(kind, env) {
		return false
	}
	return runtime.GOOS == "darwin" || runtime.GOOS == "linux"
}

// windowsUnsupervisedNoticeText is the one-line SOH-549 notice: on Windows
// the supervised kinds run without worker-exit supervision.
const windowsUnsupervisedNoticeText = "spawn: on Windows workers run without worker-exit supervision: no launch receipt and no cooperative close when the worker exits"

// warnWindowsUnsupervised prints the SOH-549 notice once per session state
// directory (core.WarnOnce owns the marker) when goos is windows and the
// kind would otherwise be worker-exit supervised. Other platforms and kinds
// print nothing. goos is a parameter following the package's GOOS seams
// (doctorCopiesSocket passes runtime.GOOS the same way testable functions
// receive their platform).
func warnWindowsUnsupervised(goos, kind string, env platform.Env, stateDir string) {
	if goos != "windows" || !workerExitSupervisedKind(kind, env) || stateDir == "" {
		return
	}
	core.WarnOnce("windows-unsupervised-worker-exit", func() string { return stateDir }, env, false, func() {
		core.Warn(windowsUnsupervisedNoticeText, filepath.Join(stateDir, "friction.log"), "spawn")
	})
}

// workerExitAdapter names the private runtime a managed launch needs. The
// generic supervisor keeps its empty adapter for Claude and Grok; only the
// two native runtimes that replace the CLI launch have one.
func workerExitAdapter(kind string, env platform.Env) string {
	if !workerExitManaged(kind, env) {
		return ""
	}
	switch kind {
	case "opencode":
		return workerexit.OpenCodeAdapter
	case "codex":
		return workerexit.CodexAdapter
	}
	return ""
}

// prepareWorkerExit allocates the exclusive short root before terminal.run.
// An unusable root refuses the launch instead of silently running an
// unsupervised worker; no user configuration is changed.
func prepareWorkerExit(ctx *core.Config, env platform.Env, kind, stateDir, workspace string) *workerexit.Session {
	if !workerExitManaged(kind, env) || stateDir == "" {
		return nil
	}
	session, err := workerexit.Prepare(stateDir, kind, workspace)
	if err != nil {
		core.DieFriction(fmt.Sprintf("spawn: managed worker-exit state could not be prepared for '%s'; nothing was launched", kind), 4, "", "spawn")
	}
	return session
}

// recordWorkerExit binds the prepared root to the exact address terminal.run
// returned. A live worker without its private identity is never registered.
func recordWorkerExit(stateDir, address string, session *workerexit.Session) {
	if session == nil {
		return
	}
	if err := workerexit.RecordLaunch(stateDir, address, session); err != nil {
		core.DieFriction(fmt.Sprintf("spawn: managed worker-exit root for live terminal %s could not be indexed; the root at %s was preserved; do not release --close until it is inspected", address, session.Root), 4, "", "spawn")
	}
}

// openCodeReceiptFloor is the minimum receipt wait for a managed OpenCode
// launch: the supervisor's own startup limit plus margin, so a short
// --timeout (or a slow rt.Start under load) never makes the join give up
// before the supervisor's deadline expires. A variable so same-package tests
// can shrink it instead of waiting out the production floor.
var openCodeReceiptFloor = workerexit.OpenCodeStartupLimit + 5*time.Second

// openCodeJoinBudget floors the remaining caller allowance at
// openCodeReceiptFloor: the join never waits less than the floor, and a
// larger allowance is kept as is.
func openCodeJoinBudget(remaining time.Duration) time.Duration {
	if remaining < openCodeReceiptFloor {
		return openCodeReceiptFloor
	}
	return remaining
}

// The only two before-receipt worker-exit failures SOH-571 retries
// (settled decision 1): the channel never became available before the
// launch receipt (the receipt is unavailable, or the join allowance
// elapsed still waiting for it), or the managed worker departed before
// the receipt. Classification is by these sentinels, never by exit
// code or message text; every other failure returns at once.
var (
	errWorkerExitDepartedBeforeReceipt           = errors.New("spawn: managed worker departed before its launch receipt was published")
	errWorkerExitChannelUnavailableBeforeReceipt = errors.New("spawn: worker-exit channel unavailable before its launch receipt was published")
)

// workerExitJoinFailure is a refused joinWorkerExit. retryable reports
// whether its cause is one of the two before-receipt sentinels above;
// every failure after the receipt exists, and every other refusal, is
// not retryable.
type workerExitJoinFailure struct {
	detail string
	cause  error
}

func (f *workerExitJoinFailure) retryable() bool {
	return f != nil && (errors.Is(f.cause, errWorkerExitDepartedBeforeReceipt) || errors.Is(f.cause, errWorkerExitChannelUnavailableBeforeReceipt))
}

func workerExitJoinDeparted() *workerExitJoinFailure {
	return &workerExitJoinFailure{detail: "the managed worker departed before its launch receipt was published", cause: errWorkerExitDepartedBeforeReceipt}
}

func workerExitJoinChannelUnavailable(detail string) *workerExitJoinFailure {
	return &workerExitJoinFailure{detail: detail, cause: errWorkerExitChannelUnavailableBeforeReceipt}
}

// workerExitJoinRefusal renders the refusal a join failure dies with when it
// is not retried (the exact pre-SOH-571 diagnostic).
func workerExitJoinRefusal(address, root, detail string) string {
	return fmt.Sprintf("spawn: managed worker-exit terminal '%s' is not registered for this launch: %s; the terminal and its private root at %s are preserved for inspection; nothing was registered", address, detail, root)
}

// joinWorkerExit joins the exact address to a fresh Core read, the caller's
// workspace, the authoritative supervisor PID and the exact private receipt.
// It returns nil on a verified join and a *workerExitJoinFailure otherwise;
// the caller decides whether the failure is retried (before the receipt) or
// dies at once. A refused join leaves the terminal and the private root
// intact.
func joinWorkerExit(o *spawnOptions, svc transport.Services, kind, address string, session *workerexit.Session, budget time.Duration) *workerExitJoinFailure {
	if session == nil {
		return nil
	}
	waitForReceipt := kind == "opencode"
	ctx := context.Background()
	var ticker *time.Ticker
	wantProfile := ""
	if waitForReceipt {
		budget = openCodeJoinBudget(budget)
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, budget)
		defer cancel()
		ticker = time.NewTicker(25 * time.Millisecond)
		defer ticker.Stop()
		wantProfile = kinds.OpenCodePrimaryProfile
	}
	mc, ok := svc.Runtime.(transport.ManagedCore)
	if !ok {
		return &workerExitJoinFailure{detail: "the typed Core record reader is unavailable"}
	}
	receiptPath := filepath.Join(session.Root, workerexit.ReceiptFile)
	var pinned transport.CoreRecordID

	for {
		get := svc.Runtime.Get(ctx, transport.Target{ID: address}, transport.Call{})
		if ctx.Err() != nil {
			return workerExitJoinChannelUnavailable("the remaining launch allowance elapsed before the launch receipt was published")
		}
		if get.Err != nil || !get.Valid {
			return &workerExitJoinFailure{detail: "the fresh Core read of that address failed"}
		}
		observed := get.Value
		if observed.Target.ID != address || observed.PaneID != address || observed.Name != o.name {
			return &workerExitJoinFailure{detail: "the fresh Core read names another terminal"}
		}
		if observed.NativeState != "live" || observed.LaunchProfile != wantProfile {
			return workerExitJoinDeparted()
		}
		caller := svc.Runtime.Caller()
		if observed.WorkspaceID == "" || (caller.WorkspaceID != "" && observed.WorkspaceID != caller.WorkspaceID) {
			return &workerExitJoinFailure{detail: "the fresh Core read is not owned by the caller's workspace"}
		}
		departure := mc.Departure(ctx, transport.Target{ID: address}, transport.Call{})
		if ctx.Err() != nil {
			return workerExitJoinChannelUnavailable("the remaining launch allowance elapsed before the launch receipt was published")
		}
		if departure.Err != nil || !departure.Value.Present {
			return &workerExitJoinFailure{detail: "the exact Core record could not be read"}
		}
		if departure.Value.State != "live" || departure.Value.Finished() {
			return workerExitJoinDeparted()
		}
		identity := departure.Value.ImmutableID()
		if identity.Address != address || identity.Name != o.name || identity.Workspace != observed.WorkspaceID || identity.CreatedMS <= 0 {
			return &workerExitJoinFailure{detail: "the exact Core record does not qualify this launch"}
		}
		if observed.NativePID > 0 && identity.PID > 0 && observed.NativePID != identity.PID {
			return &workerExitJoinFailure{detail: "two different supervisor PIDs were observed for this launch"}
		}
		// Pin the stable record even while the supervisor PID is being
		// published. A known PID must stay unchanged on every typed read.
		record, previous := identity, pinned
		record.PID, previous.PID = 0, 0
		if pinned.Address != "" && (record != previous || (pinned.PID > 0 && pinned.PID != identity.PID)) {
			return &workerExitJoinFailure{detail: "the exact Core record changed during startup"}
		}
		pinned = identity
		if observed.NativePID <= 0 || identity.PID <= 0 {
			// The same launch may still be publishing its supervisor PID.
			if !waitForReceipt {
				return &workerExitJoinFailure{detail: "the fresh Core read has no positive supervisor PID"}
			}
			select {
			case <-ctx.Done():
				return workerExitJoinChannelUnavailable("the remaining launch allowance elapsed before the launch receipt was published")
			case <-ticker.C:
				continue
			}
		}
		if _, err := os.Lstat(receiptPath); errors.Is(err, os.ErrNotExist) {
			if !waitForReceipt {
				return workerExitJoinChannelUnavailable("the exact launch receipt is unavailable")
			}
			select {
			case <-ctx.Done():
				return workerExitJoinChannelUnavailable("the remaining launch allowance elapsed before the launch receipt was published")
			case <-ticker.C:
				continue
			}
		} else if err != nil {
			return &workerExitJoinFailure{detail: "the launch receipt could not be inspected"}
		}
		receipt, err := workerexit.ReadReceipt(ctx, session.Root)
		if err != nil || !workerexit.ValidIdentity(receipt.Identity) {
			return &workerExitJoinFailure{detail: "the exact launch receipt is unavailable or malformed"}
		}
		if receipt.Terminal != address || receipt.SupervisorPID != int(observed.NativePID) || receipt.ChildPID <= 0 {
			return &workerExitJoinFailure{detail: "the receipt does not name this terminal and supervisor"}
		}
		session.Identity = identity
		return nil
	}
}

// spawnRetryDelays are the waits before the first and second spawn retry
// (SOH-571); a further retry reuses the last. A variable so same-package
// tests can shrink the production 2s/5s waits to zero.
var spawnRetryDelays = []time.Duration{2 * time.Second, 5 * time.Second}

func spawnRetryDelay(attempt int) time.Duration {
	if attempt < 0 {
		attempt = 0
	}
	if attempt >= len(spawnRetryDelays) {
		return spawnRetryDelays[len(spawnRetryDelays)-1]
	}
	return spawnRetryDelays[attempt]
}

// workerExitStartFailureRetryable reports whether a failed terminal
// start (transport.FailureCommand: the startup exit and timeout shapes
// share that kind, so the kind alone never retries) is the one
// before-receipt failure a failed start can prove: the managed worker
// departed before its launch receipt. Proven from the typed Core
// departure record of the exact address — absent, or no longer live —
// never from the failure's exit code or message text. A worker still
// live at its startup dialog (the startup-timeout shape) is not
// retryable and returns at once, as before SOH-571. An unreadable
// departure record proves nothing and is not retryable.
func workerExitStartFailureRetryable(svc transport.Services, session *workerexit.Session, address string, failure *transport.Failure) bool {
	if session == nil || address == "" || failure == nil || failure.Kind != transport.FailureCommand {
		return false
	}
	if workerExitReceiptPublished(session) {
		return false
	}
	mc, ok := svc.Runtime.(transport.ManagedCore)
	if !ok {
		return false
	}
	dep := mc.Departure(context.Background(), transport.Target{ID: address}, transport.Call{})
	if dep.Err != nil || !dep.Valid {
		return false
	}
	if !dep.Value.Present {
		return true
	}
	return dep.Value.Address == address && (dep.Value.State != "live" || dep.Value.Finished())
}

// workerExitReceiptPublished reports whether the private root already holds
// the launch receipt leaf.
func workerExitReceiptPublished(session *workerexit.Session) bool {
	if session == nil || session.Root == "" {
		return false
	}
	_, err := os.Lstat(filepath.Join(session.Root, workerexit.ReceiptFile))
	return err == nil
}

// opencodeTUIReadyLeaf mirrors the unexported leaf the OpenCode runtime
// publishes family (internal/workerexit/opencode_runtime.go) so the step
// naming can tell a started TUI from one that never became ready.
const opencodeTUIReadyLeaf = "opencode-tui-ready"

// workerExitStepReached names the step a before-receipt death reached, from
// the leaves the private root actually holds: no socket, a socket without a
// ready TUI (opencode), a started TUI without a receipt, or the receipt
// itself.
func workerExitStepReached(kind string, session *workerexit.Session) string {
	if session == nil || session.Root == "" {
		return "the launch receipt was not published"
	}
	exists := func(leaf string) bool {
		_, err := os.Lstat(filepath.Join(session.Root, leaf))
		return err == nil
	}
	if exists(workerexit.ReceiptFile) {
		return "the launch receipt was published"
	}
	if kind == "opencode" && exists(opencodeTUIReadyLeaf) {
		return "the OpenCode TUI started but the launch receipt was not published"
	}
	if exists(workerexit.SocketFile) {
		if kind == "opencode" {
			return "the worker-exit socket was created but the OpenCode plugin/TUI did not become ready"
		}
		return "the worker-exit socket was created but the launch receipt was not published"
	}
	return "the worker-exit socket was not created"
}

// spawnRetryFallback is the in-roster fallback command printed when every
// spawn attempt fails (SOH-571 decision 3): pi with the same model when the
// model is a provider/id, otherwise claude.
func spawnRetryFallback(role, model string) string {
	if strings.Contains(model, "/") {
		return fmt.Sprintf("soho spawn %s --kind pi --model %s", role, model)
	}
	return fmt.Sprintf("soho spawn %s --kind claude", role)
}

// workerExitMemoryPressure returns the memory-pressure clause for the final
// spawn message, only when the existing swap reading (platform.SwapUsage,
// the same measurement core's pressure check uses) is available and above
// the configured pressure_swap_percent limit (default 80, mirroring
// internal/core/pressure.go). It returns "" otherwise.
func workerExitMemoryPressure(ctx *core.Config, env platform.Env) string {
	used, total, ok := platform.SwapUsage(env)
	if !ok || total <= 0 {
		return ""
	}
	limit := 80
	if raw := core.Cfg(ctx, "pressure_swap_percent", "80", env); raw != "" {
		// Digits only, like the core's decimalRE in internal/core/config.go:
		// strconv.Atoi alone would accept a sign, so "+0" would turn the
		// clause off and "+85" would become the limit 85. A signed (or
		// otherwise non-decimal) value is invalid and keeps the default,
		// the way core's pressureThreshold treats it.
		digits := true
		for _, r := range raw {
			if r < '0' || r > '9' {
				digits = false
				break
			}
		}
		if digits {
			if n, err := strconv.Atoi(raw); err == nil {
				limit = n
			}
		}
	}
	// pressure_swap_percent=0 disables the swap reading (mirroring
	// internal/core/pressure.go, where only 0 turns it off): never claim
	// memory pressure from a reading the user switched off.
	if limit <= 0 {
		return ""
	}
	pct := used * 100 / total
	if pct <= int64(limit) {
		return ""
	}
	return fmt.Sprintf("memory pressure: swap %d%% used", pct)
}

// workerExitFinalMessage appends the SOH-571 step, attempt count, terminals
// left for inspection, in-roster fallback and (only when measured high)
// memory pressure to a refusal that exhausted every attempt.
func workerExitFinalMessage(base, kind string, session *workerexit.Session, attempts int, failed []string, role, model string, ctx *core.Config, env platform.Env) string {
	msg := fmt.Sprintf("%s; step reached: %s; attempts: %d; left for inspection: %s; fallback inside the roster: %s", base, workerExitStepReached(kind, session), attempts, strings.Join(failed, ", "), spawnRetryFallback(role, model))
	if pressure := workerExitMemoryPressure(ctx, env); pressure != "" {
		msg += "; " + pressure
	}
	return msg
}

// discardWorkerExit removes only a prepared root that never created a worker.
func discardWorkerExit(stateDir string, session *workerexit.Session) {
	if session != nil {
		_ = workerexit.DiscardPrepared(stateDir, session)
	}
}

// workerExitRefusal renders the fixed diagnostic for a managed start that
// left a terminal behind without a verified registration.
func workerExitRefusal(address, root string) string {
	return strings.TrimSpace(fmt.Sprintf("spawn: managed worker-exit terminal %s was left for inspection; its private root %s was preserved; do not hard-close it before its identity is checked", address, root))
}
