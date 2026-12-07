package spawn

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/kinds"
	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/transport"
	"github.com/djalmajr/soho/internal/workerexit"
)

// workerExitManaged reports the narrow native paths this candidate admits:
// fresh Claude, Grok, OpenCode and Codex launches on desktop Core. A reuse, a
// legacy transport, an unsupported host and every other kind keep their exact
// existing paths. The backend applies the per-kind launch-profile gate before
// any of these wrap branches run.
func workerExitManaged(kind string, env platform.Env) bool {
	if env.Get("SOHO_TRANSPORT") != "hc" {
		return false
	}
	switch kind {
	case "claude", "grok", "codex":
	case "opencode":
		// The existing native profile gate already refuses any other
		// opencode profile before this helper is reached.
	default:
		return false
	}
	return runtime.GOOS == "darwin" || runtime.GOOS == "linux"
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

// joinWorkerExit joins the exact address to a fresh Core read, the caller's
// workspace, the authoritative supervisor PID and the exact private receipt.
// A refused join leaves the terminal and the private root intact.
func joinWorkerExit(o *spawnOptions, svc transport.Services, kind, address string, session *workerexit.Session, budget time.Duration) {
	if session == nil {
		return
	}
	refuse := func(detail string) {
		core.DieFriction(fmt.Sprintf("spawn: managed worker-exit terminal '%s' is not registered for this launch: %s; the terminal and its private root at %s are preserved for inspection; nothing was registered", address, detail, session.Root), 4, "", "spawn")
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
		refuse("the typed Core record reader is unavailable")
	}
	receiptPath := filepath.Join(session.Root, workerexit.ReceiptFile)
	var pinned transport.CoreRecordID

	for {
		get := svc.Runtime.Get(ctx, transport.Target{ID: address}, transport.Call{})
		if ctx.Err() != nil {
			refuse("the remaining launch allowance elapsed before the launch receipt was published")
		}
		if get.Err != nil || !get.Valid {
			refuse("the fresh Core read of that address failed")
		}
		observed := get.Value
		if observed.Target.ID != address || observed.PaneID != address || observed.Name != o.name {
			refuse("the fresh Core read names another terminal")
		}
		if observed.NativeState != "live" || observed.LaunchProfile != wantProfile {
			refuse("the managed worker departed before its launch receipt was published")
		}
		caller := svc.Runtime.Caller()
		if observed.WorkspaceID == "" || (caller.WorkspaceID != "" && observed.WorkspaceID != caller.WorkspaceID) {
			refuse("the fresh Core read is not owned by the caller's workspace")
		}
		departure := mc.Departure(ctx, transport.Target{ID: address}, transport.Call{})
		if ctx.Err() != nil {
			refuse("the remaining launch allowance elapsed before the launch receipt was published")
		}
		if departure.Err != nil || !departure.Value.Present {
			refuse("the exact Core record could not be read")
		}
		if departure.Value.State != "live" || departure.Value.Finished() {
			refuse("the managed worker departed before its launch receipt was published")
		}
		identity := departure.Value.ImmutableID()
		if identity.Address != address || identity.Name != o.name || identity.Workspace != observed.WorkspaceID || identity.CreatedMS <= 0 {
			refuse("the exact Core record does not qualify this launch")
		}
		if observed.NativePID > 0 && identity.PID > 0 && observed.NativePID != identity.PID {
			refuse("two different supervisor PIDs were observed for this launch")
		}
		// Pin the stable record even while the supervisor PID is being
		// published. A known PID must stay unchanged on every typed read.
		record, previous := identity, pinned
		record.PID, previous.PID = 0, 0
		if pinned.Address != "" && (record != previous || (pinned.PID > 0 && pinned.PID != identity.PID)) {
			refuse("the exact Core record changed during startup")
		}
		pinned = identity
		if observed.NativePID <= 0 || identity.PID <= 0 {
			// The same launch may still be publishing its supervisor PID.
			if !waitForReceipt {
				refuse("the fresh Core read has no positive supervisor PID")
			}
			select {
			case <-ctx.Done():
				refuse("the remaining launch allowance elapsed before the launch receipt was published")
			case <-ticker.C:
				continue
			}
		}
		if _, err := os.Lstat(receiptPath); errors.Is(err, os.ErrNotExist) {
			if !waitForReceipt {
				refuse("the exact launch receipt is unavailable")
			}
			select {
			case <-ctx.Done():
				refuse("the remaining launch allowance elapsed before the launch receipt was published")
			case <-ticker.C:
				continue
			}
		} else if err != nil {
			refuse("the launch receipt could not be inspected")
		}
		receipt, err := workerexit.ReadReceipt(ctx, session.Root)
		if err != nil || !workerexit.ValidIdentity(receipt.Identity) {
			refuse("the exact launch receipt is unavailable or malformed")
		}
		if receipt.Terminal != address || receipt.SupervisorPID != int(observed.NativePID) || receipt.ChildPID <= 0 {
			refuse("the receipt does not name this terminal and supervisor")
		}
		session.Identity = identity
		return
	}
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
