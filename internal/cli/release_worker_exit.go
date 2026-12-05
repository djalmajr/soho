package cli

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/djalmajr/soho/internal/kinds"
	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/transport"
	"github.com/djalmajr/soho/internal/workerexit"
)

// workerExitCloseBounds keeps one short bounded deadline and poll interval for
// the managed cooperative close; no user configuration is read.
func workerExitCloseBounds(env platform.Env) (deadline, poll time.Duration) {
	deadline = 20 * time.Second
	poll = 50 * time.Millisecond
	if raw := env.Get("SOHO_WORKEREXIT_CLOSE_DEADLINE_MS"); raw != "" {
		// Test-only bound: values are accepted only up to the production
		// default, so a test can shorten the deadline but never lengthen it.
		if ms, err := strconv.Atoi(raw); err == nil && ms >= 1 && ms <= int(20*time.Second/time.Millisecond) {
			deadline = time.Duration(ms) * time.Millisecond
		}
	}
	if poll >= deadline {
		poll = deadline / 2
	}
	return deadline, poll
}

// knownReporter joins the exact reporter spellings Core uses for the two
// supported kinds. Only the app name is widened; address, name, parent, PID,
// creation time, workspace, argv digest and kind binding stay exact.
func knownReporter(kind, app string) bool {
	if app == "" {
		return true
	}
	switch kind {
	case "claude":
		return app == "claude" || app == "claude-code"
	case "grok":
		return app == "grok"
	case "opencode":
		return app == "opencode"
	case "codex":
		return app == "codex" || app == "codex-tui"
	default:
		return false
	}
}

// managedWorkerExitKind is the single set of kinds whose private launch state
// this package owns. Both the cooperative close and the post-force cleanup
// must use it: widening one without the other leaves an indexed root behind
// after an explicit force close.
func managedWorkerExitKind(kind string) bool {
	switch kind {
	case "claude", "grok", "opencode", "codex":
		return true
	default:
		return false
	}
}

// tryManagedWorkerExitClose is the Core-local cooperative close for a managed
// native Claude, Grok, OpenCode or Codex launch. It never types PTY input,
// signals a process itself, or falls back to a hard close: a handled attempt
// either proves the exact cooperative departure and removes only that record,
// or keeps every piece of state for inspection.
func tryManagedWorkerExitClose(sd, agent, pane, kind string, env platform.Env, svc transport.Services) (handled, closed bool, err error) {
	if !managedWorkerExitKind(kind) {
		return false, false, nil
	}
	mc, ok := svc.Runtime.(transport.ManagedCore)
	if !ok {
		return true, false, permanentManaged("managed worker-exit close is unavailable on this transport; terminal %s was not closed", pane)
	}
	expectedCode := 143
	if kind == "grok" || kind == "opencode" || kind == "codex" {
		expectedCode = 0
	}
	deadline, poll := workerExitCloseBounds(env)
	ctx, cancel := context.WithTimeout(context.Background(), deadline)
	defer cancel()
	target := transport.Target{ID: pane}
	call := transport.Call{Timeout: deadline}

	session, lookupErr := workerexit.LookupLaunch(sd, pane)
	if lookupErr != nil && !errors.Is(lookupErr, workerexit.ErrNotManaged) {
		return true, false, permanentManaged("managed worker-exit launch index is unusable (%v); terminal %s was not closed", lookupErr, pane)
	}
	departure := mc.Departure(ctx, target, call)
	if ctx.Err() != nil {
		return true, false, fmt.Errorf("worker-exit deadline elapsed before terminal %s departed; its state was kept", pane)
	}
	if departure.Err != nil {
		return true, false, fmt.Errorf("worker-exit Core record could not be read (%v)", departure.Err)
	}
	if errors.Is(lookupErr, workerexit.ErrNotManaged) {
		recovered, marker, recoverErr := workerexit.RecoverLaunch(sd, departure.Value.Argv)
		if recoverErr != nil {
			return true, false, permanentManaged("terminal %s carries an unverifiable managed worker-exit wrapper (%v); it was not closed", pane, recoverErr)
		}
		if !marker {
			return false, false, nil
		}
		session = recovered
	}
	if session == nil || session.Kind != kind {
		return true, false, permanentManaged("terminal %s does not match the managed %s launch; it was not closed", pane, kind)
	}
	if !session.Identity.Qualified() || !departure.Value.Present ||
		!departure.Value.ImmutableID().Matches(session.Identity) {
		return true, false, permanentManaged("terminal %s no longer carries the exact launch identity; it was not closed", pane)
	}

	get := svc.Runtime.Get(ctx, target, call)
	if get.Err != nil || !get.Valid {
		return true, false, fmt.Errorf("worker-exit terminal %s could not be re-read (%v)", pane, get.Err)
	}
	observed := get.Value
	caller := svc.Runtime.Caller()
	owner := session.Workspace
	if owner == "" {
		owner = caller.WorkspaceID
	}
	wantProfile := ""
	if kind == "opencode" {
		wantProfile = kinds.OpenCodePrimaryProfile
	}
	if observed.Target.ID != pane || observed.PaneID != pane || observed.Name != agent ||
		observed.LaunchProfile != wantProfile || observed.WorkspaceID == "" || observed.WorkspaceID != owner ||
		observed.NativePID != session.Identity.PID || !knownReporter(kind, observed.ReporterApp) {
		return true, false, permanentManaged("terminal %s no longer matches its owner, kind or immutable launch identity; it was not closed", pane)
	}

	if departure.Value.Finished() {
		// A private Codex wrapper reports zero only after an accepted request
		// and both reaped children. A wrapper that finished on its own — even
		// with a typed zero from an unrequested server departure — is not an
		// accepted cooperative close and keeps every piece of state.
		if kind == "codex" && !session.Requested {
			return true, false, permanentManaged("terminal %s finished before an accepted Codex adapter close was requested; it was not removed", pane)
		}
		if departure.Value.NormalExit() {
			// A verified natural zero exit is narrower than a cooperative
			// request: the live receipt and socket are already gone by then.
			return removeManagedWorkerExit(sd, pane, ctx, target, call, mc, session, 0)
		}
		if !departure.Value.CooperativeExit(expectedCode) || !session.Requested {
			return true, false, permanentManaged("terminal %s finished with reason %q, exit %s, signal %s without an accepted cooperative request; it was not removed", pane, departure.Value.Reason, exitDisplay(departure.Value.ExitCode), departure.Value.SignalDisplay())
		}
		return removeManagedWorkerExit(sd, pane, ctx, target, call, mc, session, expectedCode)
	}
	if !departure.Value.Present {
		return true, false, fmt.Errorf("the exact terminal record %s disappeared before the cooperative close could be proved", pane)
	}
	if departure.Value.State != "live" {
		return true, false, permanentManaged("terminal %s is in state %q, not live; it was not closed", pane, departure.Value.State)
	}

	receipt, receiptErr := workerexit.ReadReceipt(ctx, session.Root)
	if receiptErr != nil || !workerexit.ValidIdentity(receipt.Identity) ||
		receipt.Terminal != pane || receipt.SupervisorPID != int(observed.NativePID) || receipt.ChildPID <= 0 {
		return true, false, permanentManaged("terminal %s has no exact live worker-exit receipt; it was not closed", pane)
	}
	accepted, err := workerexit.Send(ctx, session.Root, receipt.Identity)
	if err != nil || !accepted {
		return true, false, fmt.Errorf("worker-exit request for %s was not accepted (%v); the terminal was left open", pane, err)
	}
	// Only a positive socket acknowledgement turns an intended request into
	// accepted state. A refusal or an unknown transport outcome leaves the
	// launch unproven, so a later 143 cannot be claimed as cooperative.
	if err := workerexit.MarkRequested(sd, pane); err != nil {
		return true, false, fmt.Errorf("worker-exit acceptance for %s could not be recorded (%v); the terminal was left open", pane, err)
	}
	session.Requested = true

	ticker := time.NewTicker(poll)
	defer ticker.Stop()
	for {
		departure = mc.Departure(ctx, target, call)
		if ctx.Err() != nil {
			return true, false, fmt.Errorf("worker-exit deadline elapsed before terminal %s departed; its state was kept", pane)
		}
		if departure.Err != nil {
			return true, false, fmt.Errorf("worker-exit departure could not be read (%v)", departure.Err)
		}
		if !departure.Value.Present || !departure.Value.ImmutableID().Matches(session.Identity) {
			return true, false, permanentManaged("terminal %s was replaced or disappeared during the cooperative close; it was not removed", pane)
		}
		if departure.Value.CooperativeExit(expectedCode) || departure.Value.NormalExit() {
			return removeManagedWorkerExit(sd, pane, ctx, target, call, mc, session, expectedCode)
		}
		if departure.Value.Finished() {
			return true, false, permanentManaged("terminal %s exited abnormally without the expected typed cooperative departure (reason %q, exit %s, signal %s); it was not removed", pane, departure.Value.Reason, exitDisplay(departure.Value.ExitCode), departure.Value.SignalDisplay())
		}
		select {
		case <-ctx.Done():
			return true, false, fmt.Errorf("worker-exit deadline elapsed before terminal %s departed; its state was kept", pane)
		case <-ticker.C:
		}
	}
}

// removeManagedWorkerExit re-reads the exact bound record and its typed exit
// immediately before the scoped remove-only capability. A changed immutable
// identity, a changed address or a changed exit status refuses the removal.
func removeManagedWorkerExit(sd, pane string, ctx context.Context, target transport.Target, call transport.Call, mc transport.ManagedCore, session *workerexit.Session, code int) (bool, bool, error) {
	final := mc.Departure(ctx, target, call)
	if final.Err != nil || !final.Value.Present || !final.Value.Finished() ||
		!final.Value.ImmutableID().Matches(session.Identity) ||
		!(final.Value.NormalExit() || final.Value.CooperativeExit(code)) {
		return true, false, permanentManaged("terminal %s final recheck failed; it was not removed", pane)
	}
	remover, ok := mc.(transport.ManagedExitCore)
	if !ok {
		return true, false, permanentManaged("terminal %s has no scoped cooperative removal; it was not removed", pane)
	}
	removed := remover.RemoveCooperative(ctx, target, call, code, session.Identity)
	if removed.Err != nil || !removed.Value {
		return true, false, fmt.Errorf("removal of terminal %s was not proven (%v)", pane, removed.Err)
	}
	_ = workerexit.DiscardLaunch(sd, pane)
	return true, true, nil
}

// discardWorkerExitIfGone clears only this launch's index and generic channel
// state after the terminal is confirmed gone, including on the explicit force
// path. Adapter leaves without creation-time identity proof are left in their
// exact root and reported with an actionable diagnostic.
func discardWorkerExitIfGone(sd, pane string, svc transport.Services) {
	target := transport.Target{ID: pane}
	if !svc.Terminal.GetGone(context.Background(), target, transport.Call{}).Value {
		return
	}
	session, _ := workerexit.LookupLaunch(sd, pane)
	root := ""
	if session != nil {
		root = session.Root
	}
	err := workerexit.DiscardLaunch(sd, pane)
	if errors.Is(err, workerexit.ErrUnprovenAssets) {
		var unproven *workerexit.UnprovenAssets
		if errors.As(err, &unproven) && unproven.Root != "" {
			root = unproven.Root
		}
		_, _ = fmt.Fprintf(platform.Stderr, "soho: release: managed adapter assets in %s were preserved: creation-time ownership proof is unavailable after a forced close; inspect that root before reuse\n", root)
	}
}
