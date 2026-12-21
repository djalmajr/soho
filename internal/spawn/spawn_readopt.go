package spawn

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/jsonjs"
	"github.com/djalmajr/soho/internal/kinds"
	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/text"
	"github.com/djalmajr/soho/internal/transport"
)

// tryReadoptReleasedWorker implements SOH-627: `spawn <role> --reuse --name
// <n>` (both flags explicit) re-adopts a worker that `release` without
// --close left running outside the roster and recorded in the released-panes
// registry, instead of opening a new worker and losing its context.
//
// It reports true when the re-adopt finished the spawn (the caller returns).
// Every registry row for the name is considered in file order: a gone or
// renamed pane drops its row (with the gone warning) and the next row is
// tried; the first row that passes every check is adopted. When no row
// passes, a live released worker's first failed check is a refusal (exit 2,
// nothing opened, registry untouched), never a silent fresh spawn. Without
// both flags — or without a registry row for the name — it does nothing and
// today's behavior (including the orphan warning) is kept.
//
// The adopted roster row is the row `release` kept in the registry at
// release time, restored byte-for-byte (extended columns included): the
// registry row without a stored roster line (released by an older soho)
// cannot prove its opening settings and is refused. Explicitly passed
// opening settings (--model, --effort, --approvals, --mcp, --kind, user args
// after --) must equal the stored row's; unset flags never refuse.
//
// Lifetime: the roster row is written first and the registry row removed
// second (ReleasedPanesForget). A crash between them leaves a stale registry
// row naming a pane that is a roster pane again: harmless, because the
// orphan classification excludes roster panes and a spawn for a rostered
// name takes the ordinary reuse path before this check (the RosterLine
// guard below); the stale row is refreshed by a later release of the
// worker or retired with its pane.
func tryReadoptReleasedWorker(svc transport.Services, sd string, o spawnOptions, kind, lane, modelChoice string, burst, ompReadOnly bool, finishAdmission func(), ctx *core.Config, env platform.Env, cwd string) bool {
	if !o.reuseSet || !o.nameSet || o.reuse != "on" || o.paneSet || o.name == "" {
		return false
	}
	// A live terminal cannot prove it still runs under an explicit
	// environment or config-dir policy this spawn would record on a fresh
	// row, so those spawns keep today's path.
	if len(o.envFrom) != 0 || len(o.envDrop) != 0 || o.configDir != "" {
		return false
	}
	released := core.ReleasedPanes(ctx, env, cwd)
	candidates := []core.ReleasedPane{}
	for _, row := range released {
		if row.Name == o.name {
			candidates = append(candidates, row)
		}
	}
	if len(candidates) == 0 {
		return false
	}
	if core.RosterLine(sd, o.name) != "" {
		// Already rostered (or a stale registry row survived a crash after
		// the roster write): the ordinary reuse path owns this name.
		return false
	}
	refuse := func(reason string) bool {
		core.DieFriction(fmt.Sprintf("spawn: released worker '%s' cannot be re-adopted: %s; release it with --close or pick another name", o.name, reason), 2, "", "spawn")
		return false
	}
	reply := svc.Runtime.List(context.Background(), transport.Scope{All: true}, transport.Call{})
	if reply.Err != nil || !reply.Valid {
		cause := ""
		if reply.Err != nil {
			cause = reply.Err.Message
		}
		core.DieFriction(fmt.Sprintf("spawn: released worker '%s' cannot be re-adopted: agent list failed (%s); release it with --close or pick another name", o.name, text.SanitizeCause(cause)), 4, "", "spawn")
	}
	firstFailure := ""
	for _, row := range candidates {
		var live *transport.Terminal
		for i := range reply.Value {
			if reply.Value[i].PaneID == row.Pane {
				live = &reply.Value[i]
				break
			}
		}
		if live == nil || live.Name != o.name {
			// The released terminal is gone (or its pane now carries another
			// agent, which is never adopted): drop the stale row, warn once
			// per dropped row and try the next row for this name.
			core.ReleasedPanesForget(ctx, env, cwd, row.Pane)
			Warn(fmt.Sprintf("spawn: released worker '%s' (%s) is gone; ignoring its registry row", o.name, row.Pane), ctx, env, "spawn")
			continue
		}
		failure := ""
		liveCwd := live.Cwd
		if liveCwd == "" {
			liveCwd = live.CurrentCwd
		}
		liveKind := kinds.KindFromProgramHints(live.ProgramHints)
		if liveKind == "" {
			liveKind = row.Kind
		}
		switch {
		case live.State != "idle" && live.State != "done":
			failure = "busy"
		case !readoptSamePath(liveCwd, o.cwd):
			failure = fmt.Sprintf("cwd differs (%s vs %s)", liveCwd, o.cwd)
		case liveKind != kind:
			failure = fmt.Sprintf("kind differs (%s vs %s)", liveKind, kind)
		case env.Get("SOHO_TRANSPORT") == "hc" && !readoptNativeParent(svc, env, live):
			failure = "not a child of this terminal"
		}
		fields := []string(nil)
		if failure == "" && row.Row == "" {
			failure = "released before its settings were kept"
		}
		if failure == "" {
			fields = strings.Split(row.Row, "\t")
			failure = readoptSettingsFailure(o, row, fields, kind, liveKind, lane, modelChoice, ctx, env, cwd)
		}
		if failure != "" {
			if firstFailure == "" {
				firstFailure = failure
			}
			continue
		}
		if ompReadOnly {
			finishAdmission()
		}
		// Restore exactly the roster row kept at release (extended columns
		// included), keeping the pane, kind and cwd of the live terminal.
		core.RosterAppend(sd, fields)
		core.ReleasedPanesForget(ctx, env, cwd, row.Pane)
		sameTreeEditors(o.name, o.role, liveCwd, sd, env, cwd, ctx)
		family := fieldAt(fields, 4)
		if family == "" {
			family = kinds.AgentFamily(kind, fieldAt(fields, 8))
		}
		out := jsonjs.O("name", o.name, "pane_id", row.Pane, "kind", kind, "role", o.role, "family", family, "reused", true, "readopted", true, "effort", defaultValue(fieldAt(fields, 14), "default"), "model", defaultValue(fieldAt(fields, 8), "default"), "model_choice", modelChoice, "approvals", defaultValue(fieldAt(fields, 9), "auto"), "mcp", fieldAt(fields, 15), "agent_args", fieldAt(fields, 13), "status", "reused")
		o.jsonWriter.line(out)
		return true
	}
	if firstFailure != "" {
		refuse(firstFailure)
	}
	return false
}

// readoptNativeParent reports whether a native Core terminal is a child of
// the calling terminal.
func readoptNativeParent(svc transport.Services, env platform.Env, live *transport.Terminal) bool {
	caller := svc.Runtime.Caller().PaneID
	if caller == "" {
		caller = env.Get("HC_TERMINAL_ID")
	}
	return live.ParentKnown && live.Parent == caller
}

// readoptSettingsFailure checks the stored roster row against the live
// terminal and the caller's explicit opening settings. It returns "" when
// the row may be restored. A setting counts as explicit when the flag was
// passed: --model is labelled "flag" by the model choice, --kind survives
// unresolved in o.kind, user args after -- are o.native, and --effort,
// --approvals and --mcp set their own flag bits, so a flag equal to the
// role's default still counts. Unset flags never fail.
func readoptSettingsFailure(o spawnOptions, row core.ReleasedPane, fields []string, kind, liveKind, lane, modelChoice string, ctx *core.Config, env platform.Env, cwd string) string {
	if len(fields) < 16 || fields[0] != row.Name || fields[1] != row.Pane {
		return fmt.Sprintf("stored row identity differs (%s/%s vs %s/%s)", fieldAt(fields, 0), fieldAt(fields, 1), row.Name, row.Pane)
	}
	// The restored row keeps its own role: a re-adopt under another role
	// would print a role the roster contradicts (ordinary reuse commits the
	// requested role instead, which a byte-for-byte restore cannot).
	if fields[3] != o.role {
		return fmt.Sprintf("role differs (%s vs %s)", fields[3], o.role)
	}
	storedKind := fields[2]
	if o.kind != "" && o.kind != storedKind {
		return fmt.Sprintf("kind differs (%s vs %s)", storedKind, o.kind)
	}
	if modelChoice == "flag" && o.model != fields[8] {
		return fmt.Sprintf("model differs (%s vs %s)", fields[8], o.model)
	}
	if o.effortSet {
		want := o.effort
		if want != "" {
			want = clampSpawnEffort(want, kind, core.Cfg(ctx, "max_effort", "max", env))
		}
		if want != fields[14] {
			return fmt.Sprintf("effort differs (%s vs %s)", fields[14], want)
		}
	}
	if o.approvalsSet && o.approvals != fields[9] {
		return fmt.Sprintf("approvals differs (%s vs %s)", fields[9], o.approvals)
	}
	if o.mcpSet && core.McpCanonical(o.mcp) != fields[15] {
		return fmt.Sprintf("mcp differs (%s vs %s)", fields[15], core.McpCanonical(o.mcp))
	}
	if storedKind != liveKind {
		return fmt.Sprintf("kind differs (%s vs %s)", storedKind, liveKind)
	}
	if len(o.native) > 0 {
		return fmt.Sprintf("args differs (%s vs %s)", fields[13], strings.Join(o.native, " "))
	}
	return ""
}

// readoptSamePath compares two directories the way dispatch compares a
// worker cwd: symlinks resolved when possible, then canonicalized.
func readoptSamePath(left, right string) bool {
	if left == "" || right == "" {
		return false
	}
	goos := platform.Current()
	return platform.CanonPath(readoptEvalPath(left), goos) == platform.CanonPath(readoptEvalPath(right), goos)
}

func readoptEvalPath(p string) string {
	if resolved, err := filepath.EvalSymlinks(p); err == nil {
		return resolved
	}
	return p
}

func removeStaleRosterRow(sd, stale string, ctx *core.Config, env platform.Env) {
	fields := strings.Split(stale, "\t")
	name, pane := fieldAt(fields, 0), fieldAt(fields, 1)
	removed, removeErr := core.RosterRemoveAllIf(sd, pane, stale)
	if removeErr != nil {
		Warn(fmt.Sprintf("spawn: stale roster row for '%s' changed; leaving it in place (%s)", name, text.SanitizeCause(removeErr.Error())), ctx, env, "spawn")
		return
	}
	if !removed {
		Warn(fmt.Sprintf("spawn: stale roster row for '%s' is already gone; leaving it in place", name), ctx, env, "spawn")
		return
	}
	Warn(fmt.Sprintf("replaced the stale roster line of '%s' (pane %s)", name, pane), ctx, env, "spawn")
}

func removeJailRosterRow(sd string, o spawnOptions, row []string, ctx *core.Config, env platform.Env) {
	removed, removeErr := core.RosterRemoveAllIf(sd, o.pane, strings.Join(row, "\t"))
	if removeErr != nil {
		Warn(fmt.Sprintf("spawn: jail roster row for '%s' changed; leaving it in place (%s)", o.name, text.SanitizeCause(removeErr.Error())), ctx, env, "spawn")
		return
	}
	if !removed {
		Warn(fmt.Sprintf("spawn: jail roster row for '%s' is already gone; leaving it in place", o.name), ctx, env, "spawn")
	}
}

func removePiReadyRosterRow(sd string, o spawnOptions, row []string, ctx *core.Config, env platform.Env) {
	if len(row) == 0 || strings.Join(row, "\t") == "" {
		Warn(fmt.Sprintf("spawn: pi readiness row for '%s' is already gone; leaving it in place", o.name), ctx, env, "spawn")
		return
	}
	removed, removeErr := core.RosterRemoveAllIf(sd, o.pane, strings.Join(row, "\t"))
	if removeErr != nil {
		Warn(fmt.Sprintf("spawn: pi readiness row for '%s' changed; leaving it in place (%s)", o.name, text.SanitizeCause(removeErr.Error())), ctx, env, "spawn")
		return
	}
	if !removed {
		Warn(fmt.Sprintf("spawn: pi readiness row for '%s' is already gone; leaving it in place", o.name), ctx, env, "spawn")
	}
}
