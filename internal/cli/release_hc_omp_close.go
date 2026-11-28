package cli

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strconv"
	"time"

	"github.com/djalmajr/soho/internal/ompevents"
	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/spawn"
	"github.com/djalmajr/soho/internal/transport"
)

// ompCloseBounds returns the single bounded deadline and short poll interval
// for the cooperative OMP close. Both are shorten-only test seams; an ordinary
// legacy close never reads them.
func ompCloseBounds(env platform.Env) (deadline, poll time.Duration) {
	// A normal OMP departure can follow hook completion by several seconds.
	const maxDeadline = 15 * time.Second
	deadline, poll = maxDeadline, 50*time.Millisecond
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
	deadline = read("SOHO_OMP_CLOSE_DEADLINE_MS", 1, int(maxDeadline/time.Millisecond), deadline)
	poll = read("SOHO_OMP_CLOSE_POLL_MS", 1, 1000, poll)
	if poll >= deadline {
		poll = deadline / 2
		if poll < time.Millisecond {
			poll = time.Millisecond
		}
	}
	return deadline, poll
}

// tryManagedOMPClose is the cooperative native Core close for a launched OMP
// worker that carries the separately versioned shutdown extension. It handles
// only that exact new shape: an older launch is left to the unchanged kill/rm
// path. Every handled failure keeps the terminal, roster, report and private
// generation; no raw request, receipt or session content reaches a diagnostic.
func tryManagedOMPClose(sd, agent, pane, kind string, env platform.Env, svc transport.Services) (handled, closed bool, err error) {
	if kind != "omp" || env.Get("SOHO_TRANSPORT") != "hc" {
		return false, false, nil
	}
	mc, ok := svc.Runtime.(transport.ManagedCore)
	if !ok {
		return false, false, nil
	}
	mec, ok := svc.Runtime.(transport.ManagedExitCore)
	if !ok {
		return true, false, permanentManaged("managed OMP close is unavailable on this transport; terminal %s was not closed", pane)
	}
	deadline, poll := ompCloseBounds(env)
	ctx, cancel := context.WithTimeout(context.Background(), deadline)
	defer cancel()
	target := transport.Target{ID: pane}
	call := transport.Call{Timeout: deadline}

	departure := mc.Departure(ctx, target, call)
	if departure.Err != nil || ctx.Err() != nil {
		return true, false, fmt.Errorf("managed OMP Core record could not be read (%v)", departure.Err)
	}
	if !spawn.NativeOMPCloseAdvertised(departure.Value.Argv) {
		return false, false, nil
	}
	binding, ok := ompevents.ReadLaunchState(ctx, sd, agent)
	if !ok || binding.Terminal != pane || !spawn.NativeOMPCloseCapable(departure.Value.Argv, binding.EventFile) {
		return true, false, permanentManaged("terminal %s has no matching managed OMP binding; it was not closed", pane)
	}
	caller := svc.Runtime.Caller()
	records, ok := ompevents.ReadAll(ctx, binding.EventFile, filepath.Dir(binding.EventFile))
	if !ok {
		return true, false, permanentManaged("the managed OMP evidence for terminal %s could not be read; it was not closed", pane)
	}
	id := departure.Value.ImmutableID()
	if !id.Qualified() {
		return true, false, permanentManaged("terminal %s has no qualified immutable Core identity; it was not closed", pane)
	}
	if departure.Value.Finished() {
		// A typed finished record has no live reporter status. Prove only what
		// the record, its binding and its private evidence can prove: exact
		// address, name, parent, workspace, PID and the canonical session in
		// the same generation. No Get, screen read or worker write is needed.
		if !departure.Value.NormalExit() {
			return true, false, permanentManaged("terminal %s finished before the request with reason %q, exit %s, signal %s; it was not removed", pane,
				departure.Value.Reason, exitDisplay(departure.Value.ExitCode), departure.Value.SignalDisplay())
		}
		if departure.Value.Address != pane || departure.Value.Name != agent || departure.Value.PID <= 0 ||
			departure.Value.WorkspaceID == "" ||
			(caller.WorkspaceID != "" && departure.Value.WorkspaceID != caller.WorkspaceID) ||
			(caller.PaneID != "" && departure.Value.Parent != caller.PaneID) {
			return true, false, permanentManaged("terminal %s finished record does not match the managed OMP launch; it was not removed", pane)
		}
		current, ok := ompevents.CurrentCoreSession(records, pane, departure.Value.PID, binding.Generation)
		if !ok || current == "" || ctx.Err() != nil {
			return true, false, permanentManaged("terminal %s has no current session in its own generation; it was not removed", pane)
		}
		return removeCooperativeOMP(ctx, pane, target, call, mec, id)
	}

	get := svc.Runtime.Get(ctx, target, call)
	observed := get.Value
	if get.Err != nil || !get.Valid || ctx.Err() != nil {
		return true, false, fmt.Errorf("managed OMP Core read failed (%v)", get.Err)
	}
	if observed.Target.ID != pane || observed.PaneID != pane || observed.Name != agent ||
		observed.LaunchProfile != coreOMPNativeManagedProfile || !observed.Reported ||
		observed.ReporterApp != "omp" || observed.NativePID <= 0 ||
		observed.NativePID != departure.Value.PID || observed.WorkspaceID == "" ||
		(caller.WorkspaceID != "" && observed.WorkspaceID != caller.WorkspaceID) ||
		(observed.ParentKnown && observed.Parent != "" && observed.Parent != caller.PaneID) ||
		(observed.State != "idle" && observed.State != "done" && observed.State != "gone") {
		return true, false, permanentManaged("terminal %s no longer matches the managed OMP launch; it was not closed", pane)
	}
	session, ok := ompevents.CurrentCoreSession(records, pane, observed.NativePID, binding.Generation)
	if !ok || session == "" {
		return true, false, permanentManaged("terminal %s has no current session in its own generation; it was not closed", pane)
	}

	requestID, err := ompevents.NewShutdownRequestID()
	if err != nil || ctx.Err() != nil {
		return true, false, fmt.Errorf("managed OMP request id could not be created (%v)", err)
	}
	limit := time.Now().Add(deadline)
	posted := deadline
	if observedLimit, ok := ctx.Deadline(); ok {
		limit = observedLimit
		posted = time.Until(limit)
	}
	if posted <= 0 {
		return true, false, fmt.Errorf("managed OMP deadline elapsed before the request for terminal %s", pane)
	}
	request := ompevents.ShutdownRequest{V: 1, Generation: binding.Generation, Terminal: pane,
		Session: session, PID: observed.NativePID, RequestID: requestID,
		DeadlineMS: limit.UnixMilli()}
	if !ompevents.WriteShutdownRequest(ctx, sd, agent, request) {
		return true, false, fmt.Errorf("managed OMP request could not be written for terminal %s", pane)
	}
	receipt, ok := awaitOMPReceipt(ctx, sd, agent, request, poll)
	if !ok {
		_ = ompevents.ClearShutdownRequest(context.Background(), sd, agent, request)
		return true, false, fmt.Errorf("managed OMP shutdown acknowledgement for terminal %s did not arrive", pane)
	}
	switch receipt.State {
	case "refused":
		_ = ompevents.ClearShutdownRequest(context.Background(), sd, agent, request)
		if receipt.Reason == "identity" {
			return true, false, permanentManaged("terminal %s refused the managed OMP request as foreign; it was not closed", pane)
		}
		return true, false, fmt.Errorf("terminal %s was busy; retry release --close", pane)
	case "accepted":
	default:
		_ = ompevents.ClearShutdownRequest(context.Background(), sd, agent, request)
		return true, false, fmt.Errorf("managed OMP receipt for terminal %s was malformed", pane)
	}

	ticker := time.NewTicker(poll)
	defer ticker.Stop()
	for {
		departure = mc.Departure(ctx, target, call)
		if departure.Err != nil || ctx.Err() != nil {
			_ = ompevents.ClearShutdownRequest(context.Background(), sd, agent, request)
			return true, false, fmt.Errorf("managed OMP departure could not be read after acknowledgement (%v)", departure.Err)
		}
		if !departure.Value.ImmutableID().Matches(id) {
			return true, false, permanentManaged("terminal %s changed identity during the managed OMP close; it was not removed", pane)
		}
		if departure.Value.NormalExit() {
			if !departure.Value.ImmutableID().Matches(id) {
				return true, false, permanentManaged("terminal %s changed identity during the managed OMP close; it was not removed", pane)
			}
			return removeCooperativeOMP(ctx, pane, target, call, mec, id)
		}
		if departure.Value.Finished() {
			return true, false, permanentManaged("terminal %s finished abnormally with reason %q, exit %s, signal %s; it was not removed", pane,
				departure.Value.Reason, exitDisplay(departure.Value.ExitCode), departure.Value.SignalDisplay())
		}
		if !departure.Value.Present {
			_ = ompevents.ClearShutdownRequest(context.Background(), sd, agent, request)
			return true, false, fmt.Errorf("the exact terminal record %s disappeared before a normal OMP exit was proved", pane)
		}
		select {
		case <-ctx.Done():
			_ = ompevents.ClearShutdownRequest(context.Background(), sd, agent, request)
			return true, false, fmt.Errorf("managed OMP deadline elapsed before normal Core departure for terminal %s", pane)
		case <-ticker.C:
		}
	}
}

func awaitOMPReceipt(ctx context.Context, sd, agent string, request ompevents.ShutdownRequest, poll time.Duration) (ompevents.ShutdownReceipt, bool) {
	ticker := time.NewTicker(poll)
	defer ticker.Stop()
	for {
		if receipt, ok := ompevents.ReadShutdownReceipt(ctx, sd, agent, request); ok {
			return receipt, true
		}
		select {
		case <-ctx.Done():
			return ompevents.ShutdownReceipt{}, false
		case <-ticker.C:
		}
	}
}

func removeCooperativeOMP(ctx context.Context, pane string, target transport.Target, call transport.Call, mec transport.ManagedExitCore, id transport.CoreRecordID) (bool, bool, error) {
	removed := mec.RemoveCooperative(ctx, target, call, 0, id)
	if removed.Err != nil || !removed.Valid || !removed.Value {
		var failure *transport.Failure
		if errors.As(removed.Err, &failure) && failure.Kind == transport.FailureConflict {
			return true, false, permanentManaged("terminal %s identity changed before the managed OMP removal; it was not removed", pane)
		}
		return true, false, fmt.Errorf("removal of terminal %s was not proven (%v)", pane, removed.Err)
	}
	// The binding stays owned until the exact record is gone. Only the caller
	// cleans the generation after this confirmed close.
	return true, true, nil
}

// coreOMPNativeManagedProfile is the inert label the managed native OMP
// launch carries. It is compared as a value, never derived from a user flag.
const coreOMPNativeManagedProfile = "omp-native-managed-v1"
