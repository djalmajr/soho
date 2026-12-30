package cli

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/djalmajr/soho/internal/backend"
	"github.com/djalmajr/soho/internal/collaboration"
	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/doctor"
	"github.com/djalmajr/soho/internal/gitenv"
	"github.com/djalmajr/soho/internal/herdr"
	"github.com/djalmajr/soho/internal/layout"
	"github.com/djalmajr/soho/internal/ompevents"
	"github.com/djalmajr/soho/internal/opencodestate"
	"github.com/djalmajr/soho/internal/pishutdown"
	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/provider"
	"github.com/djalmajr/soho/internal/spawn"
	"github.com/djalmajr/soho/internal/taskreport"
	"github.com/djalmajr/soho/internal/tasks"
	"github.com/djalmajr/soho/internal/text"
	"github.com/djalmajr/soho/internal/transport"
	waitpkg "github.com/djalmajr/soho/internal/wait"
	"github.com/djalmajr/soho/internal/worktask"
)

func cmdRelease(argv []string, ctx *core.Config, env platform.Env, cwd string) int {
	return cmdReleaseWithExpectedRow(argv, ctx, env, cwd, releaseTarget{})
}

type releaseTarget struct {
	stateDir string
	row      string
	// redispatch says that the same brief goes out again to the new worker:
	// the task goes on, also when the old worker had finished a report.
	redispatch bool
}

// piCloseBounds returns the single short deadline and poll interval for the
// managed Pi close. Both are bounded and configurable only as test seams;
// legacy release paths never read them.
func piCloseBounds(env platform.Env) (deadline, poll time.Duration) {
	deadline = 5 * time.Second
	poll = 50 * time.Millisecond
	read := func(name string, low, high int, fallback time.Duration) time.Duration {
		raw := env.Get(name)
		if raw == "" {
			return fallback
		}
		ms, err := strconv.Atoi(raw)
		if err != nil || ms < low || ms > high {
			return fallback
		}
		return time.Duration(ms) * time.Millisecond
	}
	deadline = read("SOHO_PI_CLOSE_DEADLINE_MS", 1, 60000, deadline)
	poll = read("SOHO_PI_CLOSE_POLL_MS", 1, 1000, poll)
	if poll >= deadline {
		poll = deadline / 2
		if poll < time.Millisecond {
			poll = time.Millisecond
		}
	}
	return deadline, poll
}

// piCloseRequest issues one managed Pi shutdown request. The variable is the
// test-only seam SOH-810 F1 adds: a deadline outcome leaves no second request
// file to count — pishutdown.Request returns OutcomeDeadline before writing
// one when its context is already expired (internal/pishutdown/channel.go:
// 244-245, 258-259) — so release_soh810_test.go wraps the variable to observe
// how many attempts the close really issues. Production always goes through
// pishutdown.Request, and every test that replaces the seam restores it via
// t.Cleanup.
var piCloseRequest = pishutdown.Request

// tryManagedPiClose is the Core-local graceful close. It reports handled=false
// when the exact terminal is a genuine legacy or non-managed worker. A handled attempt
// never kills, signals or types: every failure keeps the roster, index and
// report for inspection or retry.
func tryManagedPiClose(sd, agent, pane, kind string, env platform.Env, svc transport.Services) (handled, closed bool, err error) {
	mc, ok := svc.Runtime.(transport.ManagedCore)
	if !ok || kind != "" && kind != "pi" {
		return false, false, nil
	}

	deadline, poll := piCloseBounds(env)
	ctx, cancel := context.WithTimeout(context.Background(), deadline)
	defer cancel()
	target := transport.Target{ID: pane}
	call := transport.Call{Timeout: deadline}

	launch, lookupErr := pishutdown.LookupLaunch(sd, pane)
	var departure transport.Reply[transport.CoreDeparture]
	var recoveredLaunch *pishutdown.Launch
	if lookupErr != nil && !errors.Is(lookupErr, pishutdown.ErrNotManaged) {
		return true, false, permanentManaged("managed Pi launch index is unusable (%v)", lookupErr)
	}
	if errors.Is(lookupErr, pishutdown.ErrNotManaged) {
		if kind != "pi" {
			// No managed channel exists for another kind: keep its exact
			// close path and issue no extra Core reads.
			return false, false, nil
		}
		// An index is not the only authority. One bounded read of the exact
		// Core record recovers a managed marker from its own argv; only a
		// fully verified recovery may turn a lost index into a managed
		// close. A genuine pre-feature Pi has no marker and keeps the legacy
		// fallback.
		departure = mc.Departure(ctx, target, call)
		if departure.Err != nil {
			return true, false, fmt.Errorf("normal Core departure could not be read (%v)", departure.Err)
		}
		if departure.Value.Present && len(departure.Value.Argv) == 0 {
			return true, false, permanentManaged("terminal %s has no decodable Core argument vector to verify its Pi launch", pane)
		}
		id, managed := pishutdown.ManagedLaunchIDFromArgv(departure.Value.Argv, sd)
		if !managed {
			return false, false, nil
		}
		if id == "" {
			return true, false, permanentManaged("terminal %s carries an ambiguous managed asset argument; its launch identity could not be verified and it was not closed", pane)
		}
		recovered, recoverErr := pishutdown.RecoverLaunch(sd, id)
		if recoverErr != nil {
			return true, false, permanentManaged("terminal %s carries managed launch %s but its identity could not be verified (%v); it was not closed", pane, id, recoverErr)
		}
		launch = recovered
		recoveredLaunch = recovered
	} else {
		departure = mc.Departure(ctx, target, call)
		if departure.Err != nil {
			return true, false, fmt.Errorf("normal Core departure could not be read (%v)", departure.Err)
		}
	}

	if !departure.Value.Present {
		// The exact record is already gone; nothing to remove or claim.
		_ = pishutdown.DiscardLaunch(sd, pane)
		return true, true, nil
	}
	if departure.Value.Finished() {
		if !departure.Value.NormalExit() {
			return true, false, permanentManaged("terminal %s finished before the request with reason %q, exit %s, signal %s; it was not removed; no hook can complete on a finished process", pane, departure.Value.Reason, exitDisplay(departure.Value.ExitCode), departure.Value.SignalDisplay())
		}
		return removeManagedRecord(sd, pane, ctx, target, call, mc, recoveredLaunch)
	}

	outcome, requestErr := piCloseRequest(ctx, launch, pane)
	if requestErr != nil {
		return true, false, fmt.Errorf("managed Pi request failed (%v)", requestErr)
	}
	if outcome == pishutdown.OutcomeRefused && ctx.Err() == nil {
		// SOH-810: a refusal — Pi busy or its session rotated — gets exactly
		// one more attempt inside the same deadline budget, re-reading the
		// launch identity the first attempt used so a rotated session is
		// addressed. An already-expired budget does not retry — including a
		// refusal read at or after expiry, the awaitReceipt refused branch
		// (internal/pishutdown/channel.go:312-313) has no context check of
		// its own — and a deadline outcome has spent the budget, so it is
		// never retried; permanent identity and terminal-state errors never
		// reach this point. The retry reuses piCloseRequest (pishutdown.
		// Request in production), which removes its own request file on
		// every outcome, so the first attempt leaves no request behind.
		if retryLaunch, retryErr := piCloseReloadLaunch(sd, pane, recoveredLaunch); retryErr == nil {
			outcome, requestErr = piCloseRequest(ctx, retryLaunch, pane)
			if requestErr != nil {
				return true, false, fmt.Errorf("managed Pi request failed (%v)", requestErr)
			}
		}
	}
	if outcome != pishutdown.OutcomeCompleted {
		if outcome == pishutdown.OutcomeRefused {
			return true, false, fmt.Errorf("managed Pi request was %s; terminal %s was left open: Pi was busy or its session changed; run 'soho release %s --close' again once it is idle, or pass --force to close the terminal without Pi's acknowledgement", outcome, pane, agent)
		}
		return true, false, fmt.Errorf("managed Pi request was %s; terminal %s was left open", outcome, pane)
	}

	ticker := time.NewTicker(poll)
	defer ticker.Stop()
	for {
		departure = mc.Departure(ctx, target, call)
		if departure.Err != nil {
			return true, false, fmt.Errorf("normal Core departure could not be read (%v)", departure.Err)
		}
		if departure.Value.NormalExit() {
			break
		}
		if departure.Value.Finished() {
			return true, false, permanentManaged("terminal %s exited abnormally without a typed normal exit (reason %q, exit %s, signal %s); it was not removed", pane, departure.Value.Reason, exitDisplay(departure.Value.ExitCode), departure.Value.SignalDisplay())
		}
		if !departure.Value.Present {
			// The exact record may still be settling; a plain retry takes
			// the already-gone branch and completes idempotently. Keep this
			// transient instead of escalating to --force.
			return true, false, fmt.Errorf("the exact terminal record %s disappeared before a normal exit could be proved", pane)
		}
		select {
		case <-ctx.Done():
			return true, false, fmt.Errorf("managed Pi deadline elapsed before normal Core departure for terminal %s", pane)
		case <-ticker.C:
		}
	}
	return removeManagedRecord(sd, pane, ctx, target, call, mc, recoveredLaunch)
}

// piCloseReloadLaunch re-reads the launch identity for the SOH-810 retry the
// same way the first attempt resolved it: the index lookup for an indexed
// launch, or the verified recovery for one recovered from the Core record.
// Both are bounded reads. A failed reload skips the retry: the first
// refusal stays the reported outcome.
func piCloseReloadLaunch(sd, pane string, recovered *pishutdown.Launch) (*pishutdown.Launch, error) {
	if recovered != nil {
		return pishutdown.RecoverLaunch(sd, recovered.LaunchID)
	}
	return pishutdown.LookupLaunch(sd, pane)
}

func removeManagedRecord(sd, pane string, ctx context.Context, target transport.Target, call transport.Call, mc transport.ManagedCore, recovered *pishutdown.Launch) (bool, bool, error) {
	removed := mc.RemoveOnly(ctx, target, call)
	if removed.Err != nil {
		return true, false, fmt.Errorf("removal of terminal %s was not proven (%v)", pane, removed.Err)
	}
	if recovered != nil {
		_ = pishutdown.DiscardPrepared(sd, recovered)
	} else {
		_ = pishutdown.DiscardLaunch(sd, pane)
	}
	return true, true, nil
}

// permanentManagedError marks a refusal that another release --close cannot
// clear: the recorded terminal state or the managed identity will not change
// on retry. Only transient outcomes keep the retry hint.
type permanentManagedError struct{ message string }

func (e *permanentManagedError) Error() string { return e.message }

func permanentManaged(format string, args ...any) error {
	return &permanentManagedError{message: fmt.Sprintf(format, args...)}
}

// managedCloseDiagnostic keeps the existing failure wording for transient
// outcomes and replaces a useless retry hint with the explicit force path
// for permanent ones.
func managedCloseDiagnostic(err error, kept string) string {
	var permanent *permanentManagedError
	if errors.As(err, &permanent) {
		return fmt.Sprintf("release: %s; the %s were kept; inspect it, then release --close --force", err, kept)
	}
	return fmt.Sprintf("release: %s; the %s were kept; retry release --close", err, kept)
}

// exitDisplay prints the numeric exit value, never a pointer address.
func exitDisplay(code *int) string {
	if code == nil {
		return "null"
	}
	return strconv.Itoa(*code)
}

// newReleaseServices builds the release transport with the same default the
// command uses; tests can script the launch path through this one seam while
// the client parser and the backend stay in the delivery path.
var newReleaseServices = backend.New

func releaseCwdRule(cwd string) string {
	return fmt.Sprintf("the session comes from the current directory (%s); run it from the project that spawned the worker", cwd)
}

func cmdReleaseWithExpectedRow(argv []string, ctx *core.Config, env platform.Env, cwd string, expected releaseTarget) int {
	if len(argv) == 0 {
		platform.Die("agent: Parameter not set", 1)
	}
	agent := argv[0]
	closePane, force, keepCopies, keepProcs := false, false, false, false
	for _, arg := range argv[1:] {
		switch arg {
		case "--close":
			closePane = true
		case "--force":
			force = true
		case "--keep-copies":
			keepCopies = true
		case "--keep-procs":
			keepProcs = true
		default:
			core.DieFriction("release: unknown option "+arg, 2, frictionLogPath, "release")
		}
	}
	sd := core.StateDirPath(ctx, env, cwd)
	if expected.row == "" {
		if _, err := os.Stat(sd); os.IsNotExist(err) {
			// There is no roster row or orphan in a missing state dir. Refuse
			// before constructing a transport or taking the lifecycle lock.
			message := fmt.Sprintf("agent '%s' is not in the roster (state dir: %s)", agent, sd)
			message += "; " + releaseCwdRule(cwd)
			core.DieFriction(message, 3, frictionLogPath, "release")
		}
	}

	refuseSelfTarget("release", agent, sd, env)
	if closePane && core.RosterLine(sd, agent) == "" {
		refuseReleasedSelf("release", agent, ctx, env, cwd)
	}

	// One transport per release, before the first Herdr call.
	svc := newReleaseServices(env)
	hcMode := env.Get("SOHO_TRANSPORT") == "hc"

	if hcMode && !core.WorkerLifecycleHeld(sd, agent) {
		unlock, err := workerLifecycleLock(sd, agent)
		if err != nil {
			core.DieFriction("release: "+err.Error(), 4, frictionLogPath, "release")
		}
		defer unlock()
	}
	line := core.RosterLine(sd, agent)
	if hcMode && expected.row != "" && (sd != expected.stateDir || line != expected.row) {
		platform.Die("reopen: worker roster changed after preflight; retry", 4)
	}
	if line == "" {
		if closePane && releaseOrphan(agent, force, ctx, env, cwd, svc) {
			return 0
		}
		message := fmt.Sprintf("agent '%s' is not in the roster (state dir: %s)", agent, sd)
		message += waitpkg.RosterRefusalHint(agent, ctx, env, cwd)
		message += "; " + releaseCwdRule(cwd)
		core.DieFriction(message, 3, frictionLogPath, "release")
	}
	fields := strings.Split(line, "\t")
	field := func(index int) string {
		if index >= len(fields) {
			return ""
		}
		return fields[index]
	}
	pane, kind, created, wdir := field(1), field(2), field(5), field(6)
	burst := field(12) == "burst"
	closes := closePane || burst && created == "1"
	// SOH-698: on native Core, --force is the abandonment path, so it also
	// closes a terminal soho created; a foreign terminal is never closed
	// and is named on stderr before the released line below.
	forcedForeign := hcMode && force && created != "1"
	if hcMode && force && created == "1" {
		closes = true
		closePane = true
	}
	// SOH-560: a pointer naming a nested shape that is not this worker's own
	// counts as no report here: an ineligible nested file never lets release
	// treat a missing report as delivered (flat and scratch keep their
	// historical behavior).
	report := core.FollowReportPointer(sd, agent, core.LastReport(sd, agent))
	// SOH-434: capture the open task before RetireTaskReportPointer below
	// clears it, so a forced release can name what may still be held.
	openTask := releaseOpenTask(sd, agent)
	hardGap := ""
	// The report may have settled under another name, as the wait reads it.
	if named := waitpkg.ResolveRenamedReport(sd, agent, report, env); closes && named != "" && !reportEmpty(sd, agent, named) {
		hardGap = waitpkg.HardVerifyGap(sd, agent, named, env, cwd)
	}
	// A participant of an active collaboration is never released — not with
	// --force: the cycle only ends through an explicit stop and finalize
	// verdict, and a release must not pretend that outcome. Agents outside
	// the roster (the orphan path above) are not participants and skip the
	// check, as do panes with no active collaboration.
	if pane != "" {
		if code, message := collaborationReleaseRefusal(sd, agent, pane, ctx, env, cwd); code != 0 {
			core.DieFriction(message, code, frictionLogPath, "release")
		}
	}
	if !force && reportEmpty(sd, agent, report) {
		state := readState(svc, agent, transport.Call{Timeout: herdr.Timeout})
		if state.State == "unavailable" {
			if hcMode {
				core.DieFriction(fmt.Sprintf("agent '%s': hc get failed (%s). Refusing to release; the worker may still be live. Retry when hc answers, or pass --force.", agent, state.Cause), 4, frictionLogPath, "release")
			}
			core.DieFriction(fmt.Sprintf("agent '%s': herdr agent get failed (%s). Refusing to release; the worker may still be live. Retry when herdr answers, or pass --force.", agent, state.Cause), 4, frictionLogPath, "release")
		}
		if closes && report != "" && state.State == "working" {
			if cause, ended := releaseEndedInProviderError(sd, agent, state.State, ctx, env, svc); ended {
				_, _ = fmt.Fprintf(platform.Stderr, "soho: release: '%s' ended in a provider error (%s); closing it without a report\n", agent, cause)
			} else {
				core.DieFriction(fmt.Sprintf("agent '%s' is still working and has not written %s; closing now discards its work. Run 'wait %s' first, or release --close --force", agent, report, agent), 3, frictionLogPath, "release")
			}
		}
	}

	// Verify the row in a short lock before any destructive work.
	if err := core.RosterCheckIf(sd, pane, line); err != nil {
		releaseCheckError(err, agent, closes)
	}

	// A registry held by another soho never fails the release (as on main):
	// the worker is released and its copies stay, with a warning, for gc.
	// An unreadable queue or registry still refuses before any side effect.
	copiesBusy := false
	if err := incorporatePendingCopies("release", sd, env, cwd); err != nil && !keepCopies {
		var locked *core.RegistryLockedError
		if !errors.As(err, &locked) {
			_, _ = fmt.Fprintf(platform.Stderr, "release: cannot incorporate queued copies (%v); retry before releasing\n", err)
			return 4
		}
		copiesBusy = true
		core.Warn(fmt.Sprintf("release: the copies of '%s' were not removed (%v); run 'soho gc' later", agent, err), frictionLogPath, "release")
	}

	// The read-only preflight runs on contention too: only the cleanup
	// waits for gc, never the validation.
	if !keepCopies {
		rows, err := core.ReadCopies(sd)
		if err != nil {
			_, _ = fmt.Fprintf(platform.Stderr, "%s: kept: cannot read copy registry %s (%v); fix it and retry\n", sd, core.CopiesFile(sd), err)
			return 4
		}
		for _, row := range rows {
			if row.Owner != agent {
				continue
			}
			resolved, _, cause := checkedCopy(row.Path, env, cwd)
			if cause != "" {
				continue
			}
			if _, err := copyDeletionGuard(row.Path, agent, sd, env, cwd); err != nil {
				_, _ = fmt.Fprintf(platform.Stderr, "%s: kept: %v\n", row.Path, err)
				return 4
			}
			// The same live-core checks the removal phase below runs
			// (SOH-865 F4): the preflight reports the same keep the
			// destructive run will, instead of staying silent.
			if scan := liveHerdrCoreScan(resolved); scan.kept() {
				_, _ = fmt.Fprintf(platform.Stderr, "%s: kept: %s\n", row.Path, scan.keptLine(resolved))
				continue
			}
			if cause := liveNestedCoreKept(row.Path, rows, nil); cause != "" {
				_, _ = fmt.Fprintf(platform.Stderr, "%s: kept: %s\n", row.Path, cause)
				continue
			}
		}
	}

	terminalClosed := false
	if closes {
		if created == "1" {
			// SOH-562 stage e: the --close warning for a slice whose
			// ledger still carries open P0–P2 findings, printed before
			// the terminal is closed; it never refuses (decisions 1
			// and 2), so a plain release without --close is unchanged.
			if closePane {
				releaseOpenFindingsWarning(sd, agent)
			}
			var observer ompevents.LaunchState
			if kind == "omp" {
				observer, _ = ompevents.ReadLaunchState(context.Background(), sd, agent)
			}
			managedHandled, closed := false, false
			if hcMode && !force {
				var managedErr error
				managedHandled, closed, managedErr = tryManagedOMPClose(sd, agent, pane, kind, env, svc)
				if managedErr == nil && !managedHandled {
					managedHandled, closed, managedErr = tryManagedPiClose(sd, agent, pane, kind, env, svc)
				}
				if managedErr == nil && !managedHandled {
					managedHandled, closed, managedErr = tryManagedWorkerExitClose(sd, agent, pane, kind, env, svc)
				}
				if managedErr != nil {
					core.DieFriction(managedCloseDiagnostic(managedErr, "roster and report"), 4, frictionLogPath, "release")
				}
			}
			if !hcMode && !force && !managedHandled {
				var managedErr error
				managedHandled, closed, managedErr = tryManagedLegacyGeminiClose(sd, pane, kind, env, svc)
				if managedErr != nil {
					core.DieFriction(managedCloseDiagnostic(managedErr, "roster and report"), 4, frictionLogPath, "release")
				}
			}
			if !managedHandled {
				closed = svc.Runtime.Close(context.Background(), transport.Target{ID: pane}, transport.Call{}).Value
				if !closed && closePane && !hcMode {
					// A herdr pane already gone counts as closed. Under hc the
					// close is kill plus rm, and a finished terminal whose record
					// was not removed is not closed.
					closed = svc.Terminal.GetGone(context.Background(), transport.Target{ID: pane}, transport.Call{}).Value
				}
			}
			terminalClosed = closed
			if closed {
				if observer.Generation != "" {
					ompevents.Cleanup(context.Background(), sd, agent, observer.Generation)
				}
				if hcMode && (kind == "pi" || kind == "") {
					// Only a confirmed removal may clear this launch's own
					// data, including on the explicit force path.
					_ = pishutdown.DiscardLaunch(sd, pane)
				}
				if hcMode && managedWorkerExitKind(kind) {
					// Only a confirmed absence may clear this launch's index
					// and owned leaves, including after an explicit force.
					discardWorkerExitIfGone(sd, pane, svc)
				}
				if !hcMode && kind == "gemini" {
					discardManagedLegacyByPane(sd, pane)
				}
				suffix := ""
				if burst {
					suffix = " (temporary)"
				}
				if hcMode {
					_, _ = fmt.Fprintf(platform.Stdout, "closed terminal %s%s\n", pane, suffix)
				} else {
					_, _ = fmt.Fprintf(platform.Stdout, "closed pane %s%s\n", pane, suffix)
				}
			} else if closePane {
				if hcMode {
					core.DieFriction(fmt.Sprintf("release: could not close the terminal %s of '%s'; the roster and report were kept; retry release --close", pane, agent), 4, frictionLogPath, "release")
				}
				core.DieFriction(fmt.Sprintf("release: could not close the pane %s of '%s'; the roster and report were kept; retry release --close", pane, agent), 4, frictionLogPath, "release")
			}
		} else {
			core.DieFriction(fmt.Sprintf("pane %s was not created by this skill; not closing it; the roster and report were kept. Release it without closing the pane: soho release %s", pane, agent), 4, frictionLogPath, "release")
		}
	} else if !hcMode {
		// hc has no pane to title: the terminal keeps whatever hc named it.
		core.PaneTaskTitle(sd, agent, nil, env)
	}

	// The report of the open task is read before the pointer is
	// retired, by the same report-ready test soho status uses.
	releaseComplete := false
	if followed := core.FollowReportPointer(sd, agent, report); followed != "" && !expected.redispatch {
		releaseComplete = waitpkg.ReportReady(sd, agent, followed)
	}
	if err := taskreport.RetireTaskReportPointer(sd, agent); err != nil {
		core.DieFriction("release: could not retire task pointer: "+err.Error(), 4, frictionLogPath, "release")
	}
	worktask.End(env, tasks.Holder{State: sd, Agent: agent}, releaseComplete, worktask.NewFriction(worktask.FrictionPath(sd), "release"))
	if err := releaseCopies(sd, agent, keepCopies || copiesBusy, env, cwd, svc); err != nil {
		_, _ = fmt.Fprintln(platform.Stderr, err)
		return 4
	}
	if !closes && pane != "" && created == "1" {
		if err := core.ReleasedPanesRecordErr(ctx, env, cwd, agent, pane, field(2), line); err != nil {
			core.DieFriction(fmt.Sprintf("release: could not record the released pane of '%s': %s", agent, text.SanitizeCause(err.Error())), 4, frictionLogPath, "release")
		}
	}
	removed, removeErr := core.RosterRemoveIf(sd, pane, line)
	releaseRemoveError(removeErr, agent, closes)
	if !removed && core.RosterLine(sd, agent) != "" {
		if closes {
			releaseClosedRowKept(agent)
		}
		core.DieFriction(fmt.Sprintf("release: roster row for '%s' changed before removal; retry", agent), 4, frictionLogPath, "release")
	}
	// Every release drops the recorded opencode session id: without --close
	// nothing else consumes it, and a record left behind could only be read
	// as a later worker's session (SOH-619). The closed opencode path below
	// reads it first and drops it itself.
	if !closes || kind != "opencode" {
		removeOpenCodeSessionRecord(sd, agent)
	}
	releaseReviewSnapshots(sd, agent, keepCopies, env, cwd)
	releaseProcs(sd, agent, keepProcs, env)
	if terminalClosed {
		// A worker whose terminal stays open can come back, and a later
		// reopen maps the same read-only paths.
		spawn.RemoveJailReadOnlySidecar(sd, agent)
	}
	_ = os.Remove(core.LastReportPath(sd, agent))
	// SOH-826b: the dispatch-time escape snapshot lives next to the marker
	// and dies with it.
	_ = os.Remove(waitpkg.EscapeSnapshotPath(sd, agent))
	_ = os.Remove(filepath.Join(sd, "task-"+agent))
	waitDir := filepath.Join(sd, "wait")
	if entries, err := os.ReadDir(waitDir); err == nil {
		for _, entry := range entries {
			if strings.HasPrefix(entry.Name(), agent+".") {
				_ = os.Remove(filepath.Join(waitDir, entry.Name()))
			}
		}
	}
	if closes && kind == "opencode" {
		releaseOpenCodeState(sd, agent, wdir, field(7), env, fields)
	}

	// hc has no layout to fix (herdr-app owns it): the regrid and the herd
	// tab relabel are skipped without a warning, like the other no-ops.
	if !hcMode {
		if closes && core.CfgDefault(ctx, "regrid", env) == "on" {
			releaseAutoRegrid(ctx, env, cwd)
		} else {
			func() {
				defer func() {
					if recover() != nil {
						core.Warn("relabel of the herd tabs failed (see friction)", frictionLogPath, "release")
					}
				}()
				layout.HerdTabsRelabel(ctx, env, cwd)
			}()
		}
	}
	if !closes && pane != "" && created == "1" {
		// A row from an older soho lacks columns, so a dispatch would refuse it.
		again := ""
		if _, ok := (core.ReleasedPane{Name: agent, Pane: pane, Row: line}).StoredFields(); ok {
			again = fmt.Sprintf(", or use it again with: soho dispatch %s <brief>", agent)
		}
		if hcMode {
			_, _ = fmt.Fprintf(platform.Stderr, "soho: release: terminal %s stays open outside the roster; close it later with: soho release %s --close%s\n", pane, agent, again)
		} else {
			_, _ = fmt.Fprintf(platform.Stderr, "soho: release: the pane %s stays open; close it later with: soho release %s --close%s\n", pane, agent, again)
		}
	}

	releaseLeftoverWorktrees(wdir, env)
	if forcedForeign {
		_, _ = fmt.Fprintf(platform.Stderr, "soho: release: '%s' was forced out of the roster; its terminal %s was not created by soho and stays open\n", agent, pane)
	}
	if hardGap != "" {
		_, _ = fmt.Fprintf(platform.Stderr, "soho: release: the Hard verify check of '%s' %s; the worker was closed without acceptance\n", agent, hardGap)
	}
	if force && openTask {
		_, _ = fmt.Fprintf(platform.Stderr, "soho: release: '%s' had an open task; anything it took outside soho (a lock, a lease, a queue ticket) is still held — check the project's holders\n", agent)
	}
	_, _ = fmt.Fprintf(platform.Stdout, "released %s\n", agent)
	return 0
}

// releaseEndedInProviderError reads only the released worker's own wait
// cause and requires its current screen to show a terminal provider outcome.
// wait writes that cause only for terminal provider outcomes and clears it on
// a working observation, so the file alone cannot say the task ended; dispatch
// clears it before every new task too. A fresh read of the worker's own recent
// screen, through the same classifier wait uses with the configured provider
// texts, is the guard that keeps a stale cause from any source from skipping
// the working refusal. A failed read or no terminal detection keeps that
// refusal. Screen text is never printed: only the sanitized, bounded cause
// from disk is.
func releaseEndedInProviderError(sd, agent, state string, ctx *core.Config, env platform.Env, svc transport.Services) (string, bool) {
	wait := filepath.Join(sd, "wait")
	raw, err := platform.ReadTextFile(filepath.Join(wait, agent+".provider-cause"))
	if err != nil {
		return "", false
	}
	cause := text.SanitizeCause(text.RedactSecrets(raw))
	if cause == "" {
		return "", false
	}
	screen, ok := readScreen(svc, agent, "recent-unwrapped", intPtr(40))
	if !ok || screen == "" {
		return "", false
	}
	capacityTexts := core.Cfg(ctx, "provider_capacity_texts", "", env)
	errorTexts := core.Cfg(ctx, "provider_error_texts", "", env)
	detection := core.ProviderDetectTextsWithStreamGate(state, screen, capacityTexts, errorTexts, provider.NoStreamProvenance)
	if detection == nil && state == "working" {
		// The shared classifier suppresses non-lost detections while the
		// terminal reports working. That is exactly the field case here:
		// Herdr/hc still says working while the worker sits at a refusal or
		// auth error, so classify the fresh screen without that guard.
		detection = core.ProviderDetectTextsWithStreamGate("", screen, capacityTexts, errorTexts, provider.NoStreamProvenance)
	}
	if detection == nil {
		return "", false
	}
	terminal := detection.Status == "provider-refusal" || detection.Status == "provider-error" ||
		detection.Cause == provider.LostConnectionCause
	if !terminal {
		return "", false
	}
	return cause, true
}

// releaseOrphan closes the pane of an agent this project released without
// --close (its pane and name both match a row of the released-panes
// registry): a live agent outside the roster and outside the orchestrator's
// own pane. Only a confirmed-idle orphan is closed; a working, blocked or
// unqueryable one is refused with 10 unless --force is passed. A failed pane
// close exits 4 and keeps the registry row: the pane is still open, and the
// release must not claim otherwise.
func releaseOrphan(name string, force bool, ctx *core.Config, env platform.Env, cwd string, svc transport.Services) bool {
	hcMode := env.Get("SOHO_TRANSPORT") == "hc"
	orphan, ok := core.FindOrphan(name, ctx, env, cwd)
	if !ok {
		return false
	}
	state := ""
	if !force {
		state = readState(svc, name, transport.Call{Timeout: herdr.Timeout}).State
	}
	if !force && state != "idle" && state != "done" {
		if hcMode {
			core.DieFriction(fmt.Sprintf("agent '%s' is not in the roster and is %s; pass --force to close its terminal", name, state), 10, frictionLogPath, "release")
		}
		core.DieFriction(fmt.Sprintf("agent '%s' is not in the roster and is %s; pass --force to close its pane", name, state), 10, frictionLogPath, "release")
	}
	sd := core.StateDirPath(ctx, env, cwd)
	// SOH-802: the same --close open-findings warning the roster path
	// prints before it closes the terminal; warn-only here too, it never
	// refuses and never changes the exit code.
	releaseOpenFindingsWarning(sd, name)
	kind := ""
	for _, row := range core.ReleasedPanes(ctx, env, cwd) {
		if row.Name == name && row.Pane == orphan.Pane {
			kind = row.Kind
			break
		}
	}
	var observer ompevents.LaunchState
	if kind == "omp" {
		observer, _ = ompevents.ReadLaunchState(context.Background(), sd, name)
	}
	closed := false
	managedHandled := false
	if hcMode && !force {
		var managedErr error
		managedHandled, closed, managedErr = tryManagedOMPClose(sd, name, orphan.Pane, kind, env, svc)
		if managedErr == nil && !managedHandled {
			managedHandled, closed, managedErr = tryManagedPiClose(sd, name, orphan.Pane, kind, env, svc)
		}
		if managedErr == nil && !managedHandled {
			// A released managed Claude/Grok worker keeps the same exact
			// cooperative path as an active-roster worker. It is never
			// hard-closed while its identity and channel are verifiable.
			managedHandled, closed, managedErr = tryManagedWorkerExitClose(sd, name, orphan.Pane, kind, env, svc)
		}
		if managedErr != nil {
			core.DieFriction(managedCloseDiagnostic(managedErr, "released-panes row and report"), 4, frictionLogPath, "release")
		}
	}
	if !hcMode && !force && !managedHandled {
		var legacyErr error
		managedHandled, closed, legacyErr = tryManagedLegacyGeminiClose(sd, orphan.Pane, kind, env, svc)
		if legacyErr != nil {
			core.DieFriction(managedCloseDiagnostic(legacyErr, "released-panes row and report"), 4, frictionLogPath, "release")
		}
	}
	if !managedHandled {
		closed = svc.Runtime.Close(context.Background(), transport.Target{ID: orphan.Pane}, transport.Call{}).Value
	}
	if closed {
		if hcMode && kind == "pi" && !managedHandled {
			_ = pishutdown.DiscardLaunch(sd, orphan.Pane)
		}
		if hcMode && managedWorkerExitKind(kind) {
			// Only an exact gone observation may clear this released
			// worker's owned channel, including after an explicit force.
			// The cooperative path has already discarded its own state;
			// this is a second, inode-safe confirmation, not a new action.
			discardWorkerExitIfGone(sd, orphan.Pane, svc)
		}
		if !hcMode && kind == "gemini" {
			discardManagedLegacyByPane(sd, orphan.Pane)
		}
		core.ReleasedPanesForget(ctx, env, cwd, orphan.Pane)
		spawn.RemoveJailReadOnlySidecar(sd, name)
		if observer.Generation != "" {
			ompevents.Cleanup(context.Background(), sd, name, observer.Generation)
		}
		if hcMode {
			_, _ = fmt.Fprintf(platform.Stdout, "released %s (terminal %s closed; it was no longer in the roster)\n", name, orphan.Pane)
		} else {
			_, _ = fmt.Fprintf(platform.Stdout, "released %s (pane %s closed; it was no longer in the roster)\n", name, orphan.Pane)
		}
	} else {
		if hcMode {
			// The close is hc kill plus hc rm, the pair the backend sends.
			core.DieFriction(fmt.Sprintf("release: could not close the terminal %s of '%s'; close it by hand with: hc kill %s && hc rm %s", orphan.Pane, name, orphan.Pane, orphan.Pane), 4, frictionLogPath, "release")
		}
		core.DieFriction(fmt.Sprintf("release: could not close the pane %s of '%s'; close it by hand with: herdr pane close %s", orphan.Pane, name, orphan.Pane), 4, frictionLogPath, "release")
	}
	return true
}

func releaseAutoRegrid(ctx *core.Config, env platform.Env, cwd string) {
	message := "regrid after release failed; panes left as they are (see friction)"
	oldOut, oldErr := platform.Stdout, platform.Stderr
	failed := (*platform.ExitError)(nil)
	func() {
		defer func() {
			platform.Stdout, platform.Stderr = oldOut, oldErr
			if value := recover(); value != nil {
				exitErr, ok := value.(*platform.ExitError)
				if !ok {
					panic(value)
				}
				failed = exitErr
			}
		}()
		platform.Stdout, platform.Stderr = releaseDiscardWriter{}, releaseDiscardWriter{}
		layout.CmdRegrid(nil, ctx, env, cwd)
	}()
	if failed != nil {
		core.RecordFrictionError(failed.Msg, failed.Code, frictionLogPath, "release")
		core.Warn(message, frictionLogPath, "release")
	}
}

type releaseDiscardWriter struct{}

func (releaseDiscardWriter) Write(value []byte) (int, error) { return len(value), nil }

// releaseProcs stops the released agent's registered processes at the same
// point the roster is cleaned. A held registry lock, a stop error and a
// registry re-write failure all become warnings and keep the registry
// line: the release never fails for this (like the copies), and the line
// stays for gc.
func releaseProcs(sd, agent string, keepProcs bool, env platform.Env) {
	incorporatePendingProcs("release", sd, env)
	if keepProcs {
		return
	}
	rows, err := core.ReadProcs(sd)
	if err != nil {
		core.Warn(fmt.Sprintf("release: the processes of '%s' were not stopped (%v)", agent, err), frictionLogPath, "release")
		return
	}
	if unlock, lockErr := core.LockProcs(sd); lockErr != nil {
		core.Warn(fmt.Sprintf("release: the processes of '%s' were not stopped (%v); run 'soho gc' later", agent, lockErr), frictionLogPath, "release")
		return
	} else {
		unlock()
	}
	for _, row := range rows {
		if row.Owner != agent {
			continue
		}
		res := core.StopProcRow(sd, row, env)
		if res.Line != "" {
			_, _ = fmt.Fprintln(platform.Stdout, res.Line)
		}
		if res.Err != nil {
			core.Warn(fmt.Sprintf("release: could not stop process %d of '%s' (%v); the registry line was kept", row.Pid, agent, res.Err), frictionLogPath, "release")
		}
	}
}

// reportEmpty is the report-delivered gate on the release path: the anchored
// stat, so a nested final entry replaced for a link (or any refused pointer)
// counts as no report here — never an os.Stat reopen of the linked target.
// Flat and scratch pointers keep the ordinary stat through core.StatReport.
func reportEmpty(sd, agent, report string) bool {
	if report == "" {
		return true
	}
	info, err := core.StatReport(sd, agent, report)
	return err != nil || info.Size() == 0
}

// releaseOpenCodeState finishes the close of an opencode worker (SOH-516):
// it deletes the worker's own opencode session and then removes that
// session's entries from the opencode TUI tab file, so a closed worker
// leaves no session row and no dead tab behind. The session id is not in
// the roster: dispatch records it under the state directory while the
// worker's directory still exists (SOH-619), together with the roster start
// stamp of the generation that recorded it, and the record deletes the
// session even after the worktree is gone, running the CLI in the state
// directory then. The record is used only when its stamp equals this
// worker's start (started): a record left by an earlier worker of the name
// names that worker's session, never this one's. Without a record of this
// generation the id is found read-only: `opencode session list` runs in the
// worker's own directory; the listing covers the whole project, which is
// coarser than the directory, so only sessions filtered to that directory
// and created since the roster row's start time, with a slack, are
// candidates — the worker opens its session when soho spawns it, and a
// second in-window session makes the pick ambiguous and deletes none. No
// other project's or worker's session row or tab entry is read or touched,
// and the tab file is rewritten atomically keeping every unrelated byte.
// When neither of opencode's state files exists this is a silent skip: the
// worker could not have used them. With a recorded id, a missing binary is
// one warning and the tab entries are kept, because the session was not
// deleted. Any other failure is one stderr warning (a worker with no record
// and no directory gets the manual commands in it); the release itself
// never fails here, and the record is dropped on every path because the
// release is terminal.
//
// Every read and delete runs in the account of the worker that the roster row
// (fields) records (SOH-997). When that account is not known, nothing is
// deleted and one line says so: the caller's account can hold a session of the
// same directory.
func releaseOpenCodeState(sd, agent, wdir, started string, env platform.Env, fields []string) {
	defer removeOpenCodeSessionRecord(sd, agent)
	callerDB, _ := opencodestate.Paths(env)
	env, err := spawn.LiveWorkerAccount(env, "opencode", fields)
	if err != nil {
		core.Warn(fmt.Sprintf("release: the opencode session of '%s' was not cleaned (the account of the worker is not known: %v); opencode keeps the session and its tab", agent, err), frictionLogPath, "release")
		return
	}
	dbPath, tabsPath := opencodestate.Paths(env)
	if dbPath == "" && callerDB != "" {
		core.Warn(fmt.Sprintf("release: the opencode session of '%s' was not cleaned (the worker was opened without a home variable, so the folder of its state is not known); opencode keeps the session and its tab", agent), frictionLogPath, "release")
		return
	}
	if !stateFileExists(dbPath) && !stateFileExists(tabsPath) {
		return
	}
	if id, recorded := recordedOpenCodeSession(sd, agent, started); recorded {
		// `opencode session delete` selects the session by id alone, so
		// the worker's directory is only the preferred place to run it;
		// after a worktree removal the state directory (which exists) is
		// enough.
		dir := wdir
		if info, statErr := os.Stat(dir); dir == "" || statErr != nil || !info.IsDir() {
			dir = sd
		}
		err := opencodestate.DeleteSession(env, dir, id)
		if errors.Is(err, opencodestate.ErrOpenCodeNotFound) {
			core.Warn(fmt.Sprintf("release: the opencode session %s of '%s' was not deleted (opencode is not on PATH); its tab entries were kept", id, agent), frictionLogPath, "release")
			return
		}
		if err != nil {
			core.Warn(fmt.Sprintf("release: the opencode session %s of '%s' was not deleted (%v); its tab entries were kept", id, agent, err), frictionLogPath, "release")
			return
		}
		if _, err := opencodestate.RemoveTabs(env, id); err != nil {
			core.Warn(fmt.Sprintf("release: the opencode tab entries of '%s' were not removed (%v); 'soho gc' does not reach them", agent, err), frictionLogPath, "release")
		}
		return
	}
	if wdir == "" {
		return
	}
	notBefore, err := time.ParseInLocation("20060102T150405", started, time.Local) // core.NowStamp's layout
	if err != nil {
		core.Warn(fmt.Sprintf("release: the opencode session of '%s' was not cleaned (its roster start time %q is unreadable); opencode keeps the session and its tab", agent, started), frictionLogPath, "release")
		return
	}
	if info, statErr := os.Stat(wdir); statErr != nil || !info.IsDir() {
		core.Warn(fmt.Sprintf("release: the opencode session of '%s' was not cleaned (the directory %s is gone); run 'opencode session list' in a directory of that project and 'opencode session delete <id>'", agent, wdir), frictionLogPath, "release")
		return
	}
	id, found, err := opencodestate.FindWorkerSession(env, wdir, notBefore)
	if err != nil {
		var ambiguous *opencodestate.AmbiguousSessionError
		if errors.As(err, &ambiguous) {
			core.Warn(fmt.Sprintf("release: %s of '%s': none was deleted; opencode keeps the sessions and their tabs%s", err, agent, releaseDirectoryCohortSuffix(sd, agent, wdir)), frictionLogPath, "release")
			return
		}
		core.Warn(fmt.Sprintf("release: the opencode session of '%s' was not found (%v); opencode keeps the session and its tab", agent, err), frictionLogPath, "release")
		return
	}
	if !found {
		return
	}
	err = opencodestate.DeleteSession(env, wdir, id)
	if errors.Is(err, opencodestate.ErrOpenCodeNotFound) {
		// The listing just ran, so this is a binary that left PATH in
		// between; the lookup path keeps today's silent skip.
		return
	}
	if err != nil {
		core.Warn(fmt.Sprintf("release: the opencode session %s of '%s' was not deleted (%v); its tab entries were kept", id, agent, err), frictionLogPath, "release")
		return
	}
	if _, err := opencodestate.RemoveTabs(env, id); err != nil {
		core.Warn(fmt.Sprintf("release: the opencode tab entries of '%s' were not removed (%v); 'soho gc' does not reach them", agent, err), frictionLogPath, "release")
	}
}

// recordedOpenCodeSession returns the id dispatch recorded for this worker
// generation, if any. A record of an earlier generation, an older
// one-column record and an unreadable one all count as none: release falls
// back to the read-only lookup and drops the record.
func recordedOpenCodeSession(sd, agent, started string) (string, bool) {
	record, found, err := opencodestate.ReadSessionRecord(sd, agent)
	if err != nil || !found || record.Started != started {
		return "", false
	}
	return record.ID, true
}

// removeOpenCodeSessionRecord drops the recorded id once the worker is
// released. The release is terminal, so a kept record could only ever be
// read as a later worker's session.
func removeOpenCodeSessionRecord(sd, agent string) {
	path := opencodestate.SessionRecordPath(sd, agent)
	if path == "" {
		return
	}
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		core.Warn(fmt.Sprintf("release: the recorded opencode session id of '%s' was not removed (%v); a later worker of that name would start from it", agent, err), frictionLogPath, "release")
	}
}

func stateFileExists(path string) bool {
	if path == "" {
		return false
	}
	_, err := os.Stat(path)
	return err == nil
}

// collaborationReleaseRefusal refuses to release a participant of an active
// collaboration: code 10 (the lane is busy) even with --force — the
// orchestrator stops the collaboration and finalizes it explicitly first,
// because a release must not fake the cycle's outcome. A registration that
// cannot be read, or whose participants cannot be verified against the live
// roster and Herdr, is code 4: inspect it before releasing anything.
func collaborationReleaseRefusal(sd, agent, pane string, ctx *core.Config, env platform.Env, cwd string) (int, string) {
	store := collaboration.Store{StateDir: sd}
	a, err := store.ActiveFor(pane)
	if err != nil {
		return 4, fmt.Sprintf("release: the collaboration state of pane %s is unreadable (%v); inspect it before releasing %s", pane, err, agent)
	}
	if a == nil {
		return 0, ""
	}
	if env.Get("HERDR_WORKSPACE_ID") == "" {
		env = env.Clone()
		env["HERDR_WORKSPACE_ID"] = core.WorkspaceID(ctx, env, cwd)
	}
	if err := collaboration.CheckParticipants(*a, sd, env); err != nil {
		return 4, fmt.Sprintf("release: the participants of collaboration %s cannot be verified (%v); inspect before releasing %s", a.ID, err, agent)
	}
	return 10, fmt.Sprintf("release: %s is a participant of active collaboration %s (phase %s, round %d); stop it and finalize it explicitly first (soho collaborate stop %s, then soho collaborate finalize %s --verdict accept|reject): release never fakes the cycle's outcome", agent, a.ID, a.Phase, a.Round, a.ID, a.ID)
}

// releaseCopies removes the released agent's registered copies at the same
// point the roster is cleaned. A copy that fails the decision-7 check or
// that cannot be removed keeps its registry line, with a warning; the
// release's messages, order and exit code never change. With keepCopies it
// leaves every line: the copies become orphans for gc. The lock gates the
// destructive phase and covers the registry re-read and re-write, not the
// removals. The roster is already cleaned when this runs, so a registry held
// by another soho never fails the release: the copies stay registered,
// with a warning, and become orphans for gc.
func releaseCopies(sd, agent string, keepCopies bool, env platform.Env, cwd string, svc transport.Services) error {
	if keepCopies {
		return nil
	}
	rows, err := core.ReadCopies(sd)
	if err != nil {
		return fmt.Errorf("%s: kept: cannot read copy registry %s (%v); fix it and retry", sd, core.CopiesFile(sd), err)
	}
	if unlock, lockErr := core.LockCopies(sd); lockErr != nil {
		core.Warn(fmt.Sprintf("release: the copies of '%s' were not removed (%v); run 'soho gc' later", agent, lockErr), frictionLogPath, "release")
		return nil
	} else {
		unlock()
	}
	removed := map[string]bool{}
	for _, row := range rows {
		if row.Owner != agent {
			continue
		}
		// The worker already deleted this copy (its role asks it to): the
		// line only leaves the registry, as gc would drop it (G2).
		if _, err := os.Lstat(row.Path); errors.Is(err, fs.ErrNotExist) {
			removed[row.Path] = true
			_, _ = fmt.Fprintf(platform.Stdout, "dropped missing copy %s\n", row.Path)
			continue
		}
		resolved, parentInfo, cause := checkedCopy(row.Path, env, cwd)
		if cause != "" {
			_, _ = fmt.Fprintf(platform.Stderr, "release: kept copy %s (%s)\n", row.Path, cause)
			continue
		}
		held, guardErr := copyDeletionGuard(row.Path, row.Owner, sd, env, cwd)
		if guardErr != nil {
			return fmt.Errorf("%s: kept: %v", row.Path, guardErr)
		}
		if held != "" {
			_, _ = fmt.Fprintf(platform.Stderr, "%s: kept: %s\n", row.Path, held)
			continue
		}
		if scan := liveHerdrCoreScan(resolved); scan.kept() {
			_, _ = fmt.Fprintf(platform.Stderr, "%s: kept: %s\n", row.Path, scan.keptLine(resolved))
			continue
		}
		// The claim makes every registration inside the copy fail from the
		// last nested check on, until the removal finishes or is abandoned
		// (SOH-865 slice 2).
		if err := claimRemoving(sd, row.Path, env); err != nil {
			_, _ = fmt.Fprintf(platform.Stderr, "release: kept copy %s (%v)\n", row.Path, err)
			continue
		}
		// A registered copy nested under this one hosts its own core: the
		// recursive removal would delete it with the parent (SOH-865 F3).
		// The read is fresh at removal time and the containment runs by
		// filesystem identity (SOH-865 review round 2 F1).
		if cause := liveNestedCoreKeptFresh(row.Path, sd, rows, nil); cause != "" {
			clearRemovingClaim(sd, row.Path)
			_, _ = fmt.Fprintf(platform.Stderr, "%s: kept: %s\n", row.Path, cause)
			continue
		}
		if err := removeCopy(resolved, parentInfo, removalGate{sd: sd, snapshot: rows, env: env, cwd: cwd, owner: row.Owner}); err != nil {
			var kept *nestedKeepError
			if errors.As(err, &kept) && kept.kind == keptByRead {
				return fmt.Errorf("%s: kept: %s", row.Path, kept.cause)
			}
			if errors.As(err, &kept) && (kept.kind == keptByGuard || kept.kind == keptByCore) {
				_, _ = fmt.Fprintf(platform.Stderr, "%s: kept: %s\n", row.Path, kept.cause)
				continue
			}
			if errors.Is(err, errCopyChanged) {
				_, _ = fmt.Fprintf(platform.Stderr, "release: kept copy %s (changed after the check)\n", row.Path)
			} else {
				_, _ = fmt.Fprintf(platform.Stderr, "release: kept copy %s (%v)\n", row.Path, err)
			}
			continue
		}
		removed[row.Path] = true
		_, _ = fmt.Fprintf(platform.Stdout, "removed copy %s\n", row.Path)
	}
	// A copy of the agent inside a closed folder of another one could not be
	// read when its line came up, and left with that one afterwards.
	for _, row := range rows {
		if _, err := os.Lstat(row.Path); row.Owner == agent && !removed[row.Path] && errors.Is(err, fs.ErrNotExist) {
			removed[row.Path] = true
			_, _ = fmt.Fprintf(platform.Stdout, "dropped missing copy %s\n", row.Path)
		}
	}
	if len(removed) == 0 {
		return releaseUnregisteredCopies(sd, agent, env, cwd, svc)
	}
	if err := core.DropCopiesLines(sd, removed); err != nil {
		// The removed copies' lines read as missing and gc drops them.
		_, _ = fmt.Fprintf(platform.Stderr, "release: could not update the copy registry (%v); 'soho gc' drops the removed lines\n", err)
	}
	return releaseUnregisteredCopies(sd, agent, env, cwd, svc)
}

// releaseUnregisteredCopies removes the unregistered soho-mutation-* copies
// the scan roots hold whose origin marker attributes them to the released
// agent (SOH-553). A copy is a candidate only when the marker is readable,
// names this project's git common dir, names the released agent as worker,
// and its terminal is not the pane of another roster agent (a copy made by
// this worker from a terminal that has since closed, or from a terminal the
// command could not identify, still belongs to the worker). The identity is
// workspace-bounded too (SOH-553 fix): a marker carrying the workspace line
// is only this session's when that line names the releasing workspace, and a
// legacy marker without it is removed only when its terminal is the released
// agent's own roster pane or one of the unidentified-terminal sentinels
// ("-", "unverified") and no machine-wide listing names that terminal —
// worker names repeat across concurrent sessions of one repository and the
// marker's project is shared by every worktree, so without the workspace a
// foreign live worker's copy could otherwise read as this worker's. A copy
// that is registered under any spelling, a copy an earlier marker leaves
// unattributed (no worker= line), a copy of another worker or another
// project, and anything outside the scan roots stay exactly as they are.
// Each candidate still runs the same checks the registered removals run
// (checkedCopy and copyDeletionGuard), so a copy inside a protected place,
// an ancestor that is a link, or a copy holding another agent's registered
// copy is kept with the same kept lines. Like the registry path, a failure
// never fails the release: each kept line goes to stderr and the copy stays
// for gc.
func releaseUnregisteredCopies(sd, agent string, env platform.Env, cwd string, svc transport.Services) error {
	rows, err := core.ReadCopies(sd)
	if err != nil {
		core.Warn(fmt.Sprintf("release: the unregistered copies of '%s' were not checked (%v); run 'soho gc' later", agent, err), frictionLogPath, "release")
		return nil
	}
	registered := map[string]bool{}
	for _, row := range rows {
		registered[row.Path] = true
		if resolved, rErr := filepath.EvalSymlinks(row.Path); rErr == nil {
			registered[resolved] = true
		}
	}
	current, projectErr := gitCommonDirResolved(cwd, env)
	core.VisitCopyScanEntries(core.CopiesScanDirs(env, cwd), func(path, resolved string, info os.FileInfo) bool {
		if registered[path] || registered[resolved] {
			return true
		}
		marker, ok := core.ReadCopyOriginMarkerFull(originMarkerPath(path))
		if !ok || marker.Worker != agent {
			return true
		}
		if projectErr != nil || !sameOriginProject(marker.Project, current) {
			return true
		}
		if owner := rosterAgentForPane(sd, marker.Terminal); owner != "" && owner != agent {
			return true
		}
		// The worker name is per-workspace and the marker's project is the
		// git common dir every worktree of this repository shares: without
		// the workspace gate a concurrent session's live worker copy reads
		// as this worker's own (SOH-553 fix, F1).
		if marker.Workspace != "" {
			if marker.Workspace != filepath.Base(sd) {
				return true
			}
		} else if rosterAgentForPane(sd, marker.Terminal) != agent && marker.Terminal != "-" && marker.Terminal != registrantUnverifiedPane {
			return true
		} else if sweepTerminalListed(svc, marker.Terminal) {
			return true
		}
		if _, err := os.Lstat(path); errors.Is(err, fs.ErrNotExist) {
			return true
		}
		copyResolved, parentInfo, cause := checkedCopy(path, env, cwd)
		if cause != "" {
			_, _ = fmt.Fprintf(platform.Stderr, "release: kept copy %s (%s)\n", path, cause)
			return true
		}
		held, guardErr := copyDeletionGuard(path, agent, sd, env, cwd)
		if guardErr != nil {
			_, _ = fmt.Fprintf(platform.Stderr, "release: kept copy %s (%v)\n", path, guardErr)
			return true
		}
		if held != "" {
			_, _ = fmt.Fprintf(platform.Stderr, "%s: kept: %s\n", path, held)
			return true
		}
		if scan := liveHerdrCoreScan(copyResolved); scan.kept() {
			_, _ = fmt.Fprintf(platform.Stderr, "%s: kept: %s\n", path, scan.keptLine(copyResolved))
			return true
		}
		// The claim makes every registration inside the copy fail from the
		// last nested check on, until the removal finishes or is abandoned
		// (SOH-865 slice 2).
		if err := claimRemoving(sd, path, env); err != nil {
			_, _ = fmt.Fprintf(platform.Stderr, "release: kept copy %s (%v)\n", path, err)
			return true
		}
		// Fresh at removal time, identity containment as the registered
		// removals run (SOH-865 review round 2 F1).
		if cause := liveNestedCoreKeptFresh(copyResolved, sd, rows, nil); cause != "" {
			clearRemovingClaim(sd, path)
			_, _ = fmt.Fprintf(platform.Stderr, "%s: kept: %s\n", path, cause)
			return true
		}
		if err := removeCopy(copyResolved, parentInfo, removalGate{sd: sd, snapshot: rows, env: env, cwd: cwd, owner: agent}); err != nil {
			var kept *nestedKeepError
			if errors.As(err, &kept) && (kept.kind == keptByGuard || kept.kind == keptByCore) {
				_, _ = fmt.Fprintf(platform.Stderr, "%s: kept: %s\n", path, kept.cause)
				return true
			}
			if errors.Is(err, errCopyChanged) {
				_, _ = fmt.Fprintf(platform.Stderr, "release: kept copy %s (changed after the check)\n", path)
			} else {
				_, _ = fmt.Fprintf(platform.Stderr, "release: kept copy %s (%v)\n", path, err)
			}
			return true
		}
		_, _ = fmt.Fprintf(platform.Stdout, "removed copy %s\n", path)
		return true
	})
	return nil
}

// sweepTerminalListed answers whether the machine-wide pane listing — the
// data `soho roster --scope server` annotates with each pane's workspace —
// names the given terminal. It is the last-resort check for legacy origin
// markers written before the workspace line existed: a terminal named in
// any live session on the machine may belong to another workspace's worker,
// and a listing whose failure the backend reports proves nothing, so both answer listed; both backends report a failed read as an invalid listing (SOH-556).
func sweepTerminalListed(svc transport.Services, pane string) bool {
	if svc.Window == nil {
		return true
	}
	rep := svc.Window.ListPanes(context.Background(), transport.Scope{All: true}, transport.Call{Timeout: herdr.Timeout})
	if rep.Err != nil || !rep.Valid {
		return true
	}
	for _, view := range rep.Value {
		if view.PaneID == pane {
			return true
		}
	}
	return false
}

// releaseWorktreeEntry is one entry of the NUL-separated porcelain worktree
// listing, formatted the way `git worktree list` prints it.
type releaseWorktreeEntry struct {
	path   string
	head   string
	branch string
	bare   bool
}

// row formats the entry: the path, two spaces, the abbreviated HEAD and the
// branch, detached or bare fact.
func (e releaseWorktreeEntry) row() string {
	head := e.head
	if len(head) > 7 {
		head = head[:7]
	}
	fact := "(detached HEAD)"
	switch {
	case e.bare:
		fact = "(bare)"
	case e.branch != "":
		fact = "[" + e.branch + "]"
	}
	return e.path + "  " + head + " " + fact
}

// releaseWorktreeList runs `git worktree list --porcelain -z` in wdir and
// returns the rows of the worktrees whose path lives under a .worktrees/
// directory, in the listing's order. The NUL-separated fields keep every path
// raw — spaces, non-ASCII characters and newlines included — so the rows
// carry the real path. A failing Git read returns none, as before.
func releaseWorktreeList(wdir string, env platform.Env) []string {
	cmd := exec.Command("git", "-C", wdir, "worktree", "list", "--porcelain", "-z")
	// SOH-879: the listing environment is scrubbed, so an inherited
	// GIT_DIR/GIT_WORK_TREE redirect or a config-injection pair cannot make
	// the listing answer from the caller's repository instead of wdir's.
	cmd.Env = gitenv.ScrubList(env.List())
	output, err := cmd.Output()
	if err != nil {
		return nil
	}
	rows := []string{}
	cur := releaseWorktreeEntry{}
	flush := func() {
		if cur.path != "" && strings.Contains(cur.path, "/.worktrees/") {
			rows = append(rows, cur.row())
		}
		cur = releaseWorktreeEntry{}
	}
	for _, field := range strings.Split(string(output), "\x00") {
		if field == "" {
			flush()
			continue
		}
		switch {
		case strings.HasPrefix(field, "worktree "):
			flush()
			cur.path = strings.TrimPrefix(field, "worktree ")
		case strings.HasPrefix(field, "HEAD "):
			cur.head = strings.TrimPrefix(field, "HEAD ")
		case strings.HasPrefix(field, "branch "):
			cur.branch = strings.TrimPrefix(strings.TrimPrefix(field, "branch "), "refs/heads/")
		case field == "bare":
			cur.bare = true
		}
	}
	flush()
	return rows
}

// releaseLeftoverWorktrees lists the worktrees of the released worker's
// repository that live under a .worktrees/ directory, exactly as before, with
// one separation: the worktrees whose HEAD is already integrated (the doctor
// rule — clean and an ancestor of a published reference) are listed apart,
// each with its removal command, the path quoted for a POSIX shell. Nothing
// is removed; a failing Git read lists nothing, as before.
func releaseLeftoverWorktrees(wdir string, env platform.Env) {
	// Both listings read Git with the scrubbed environment (SOH-879): the
	// integration listing must describe the same repository as the first.
	env = platform.Env(gitenv.Scrub(env))
	leftovers := releaseWorktreeList(wdir, env)
	if len(leftovers) == 0 {
		return
	}
	integrated := map[string]bool{}
	for _, worktree := range doctor.DoctorWorktrees(wdir, env) {
		if worktree.Integrated {
			integrated[worktree.Path] = true
		}
	}
	plain, merged := []string{}, []string{}
	for _, row := range leftovers {
		if path := releaseLeftoverRowPath(row, integrated); path != "" {
			merged = append(merged, row+"  "+doctor.RemovalHint(path))
			continue
		}
		plain = append(plain, row)
	}
	if len(plain) > 0 {
		_, _ = fmt.Fprintln(platform.Stdout, "leftover worktrees (not removed):")
		for _, row := range plain {
			_, _ = fmt.Fprintln(platform.Stdout, row)
		}
	}
	if len(merged) > 0 {
		_, _ = fmt.Fprintln(platform.Stdout, "integrated leftover worktrees (not removed):")
		for _, row := range merged {
			_, _ = fmt.Fprintln(platform.Stdout, row)
		}
	}
}

// releaseLeftoverRowPath is the integrated worktree path a leftover row
// belongs to — the row starts with the path and the character after it is a
// space, so /wt2 is not /wt — or "" when no integrated path starts the row.
// The longest match wins.
func releaseLeftoverRowPath(row string, integrated map[string]bool) string {
	best := ""
	for path := range integrated {
		if strings.HasPrefix(row, path) && len(row) > len(path) && row[len(path)] == ' ' && len(path) > len(best) {
			best = path
		}
	}
	return best
}

// releaseOpenTask reports whether the worker still has an open task
// (SOH-434): a task-report pointer whose current report is set is the
// canonical signal (retirement clears it); without a valid pointer, a
// task-<agent> title file that wait has not marked done (no trailing
// check) counts, mirroring MarkTaskDone's settled marker.
func releaseOpenTask(sd, agent string) bool {
	if pointer := taskreport.ReadTaskReportPointer(sd, agent); pointer != nil {
		current, _ := pointer.Get("current")
		open, _ := current.(string)
		return open != ""
	}
	raw, err := os.ReadFile(filepath.Join(sd, "task-"+agent))
	if err != nil {
		return false
	}
	text := strings.TrimSpace(string(raw))
	return text != "" && !strings.HasSuffix(text, "✓")
}

// releaseDirectoryCohortSuffix is the SOH-630 tail of the ambiguous
// opencode warning: `; also working in this directory: <name>[, <name>…]`
// naming every other live roster worker in the released worker's
// directory, or "" when there is none (the warning then stays
// byte-identical to its pre-SOH-630 text). The released worker is
// already out of the roster when this runs, and is excluded by name
// regardless.
func releaseDirectoryCohortSuffix(sd, agent, wdir string) string {
	others := releaseDirectoryCohorts(sd, agent, wdir)
	if len(others) == 0 {
		return ""
	}
	return "; also working in this directory: " + strings.Join(others, ", ")
}

// releaseDirectoryCohorts lists, in roster order, the live workers
// other than agent whose roster directory (column 7, the `wdir` spawn
// recorded) is the same directory as wdir. A name's live row is its
// last roster row, the selection `core.RosterLine` makes. Directories
// compare through `releaseCanonicalDir`.
func releaseDirectoryCohorts(sd, agent, wdir string) []string {
	if sd == "" || strings.TrimSpace(wdir) == "" {
		return nil
	}
	target := releaseCanonicalDir(wdir)
	rows := core.RosterRows(sd)
	last := map[string]int{}
	for i, row := range rows {
		if name, _, _ := strings.Cut(row, "\t"); name != "" {
			last[name] = i
		}
	}
	cohorts := []string{}
	for i, row := range rows {
		fields := strings.Split(row, "\t")
		if len(fields) <= 6 {
			continue
		}
		name := fields[0]
		if name == "" || name == agent || last[name] != i {
			continue
		}
		if other := fields[6]; other != "" && releaseCanonicalDir(other) == target {
			cohorts = append(cohorts, name)
		}
	}
	return cohorts
}

// releaseCanonicalDir is the directory comparison the settle half made
// for the shared tree in `diffOwnedByOther`
// (`internal/gittree/diffreport.go`): `platform.CanonPath` under the
// current system (cleaned, win32 case- and separator-folded), with
// symlinks resolved first where the path resolves, so a trailing slash
// or a `/var` alias still matches. An unresolvable spelling keeps its
// lexical form.
func releaseCanonicalDir(p string) string {
	resolved := p
	if eval, err := filepath.EvalSymlinks(p); err == nil {
		resolved = eval
	}
	return platform.CanonPath(resolved, platform.Current())
}

func releaseCheckError(err error, agent string, closes bool) {
	var conflict *core.RosterConflictError
	if errors.As(err, &conflict) && closes {
		core.DieFriction(fmt.Sprintf("release: roster row for '%s' changed before removal; retry", agent), 4, frictionLogPath, "release")
	}
	core.DieFriction(fmt.Sprintf("release: could not remove the verified roster row of '%s': %s", agent, text.SanitizeCause(err.Error())), 4, frictionLogPath, "release")
}

func releaseRemoveError(removeErr error, agent string, closes bool) {
	if removeErr == nil {
		return
	}
	var conflict *core.RosterConflictError
	if errors.As(removeErr, &conflict) && closes {
		releaseClosedRowKept(agent)
	}
	core.DieFriction(fmt.Sprintf("release: could not remove the verified roster row of '%s': %s", agent, text.SanitizeCause(removeErr.Error())), 4, frictionLogPath, "release")
}

// releaseClosedRowKept refuses a release whose roster row changed while the
// terminal was closing: the close cannot be undone, so the message says so.
func releaseClosedRowKept(agent string) {
	core.DieFriction(fmt.Sprintf("release: the terminal was closed and the row was kept: the roster row for '%s' changed while it closed; retry", agent), 4, frictionLogPath, "release")
}
