package spawn

import (
	"context"
	"fmt"
	"path/filepath"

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
// A failed check for a live released worker is a refusal (exit 2, nothing
// opened, registry untouched), never a silent fresh spawn. A pane that is
// gone drops its registry row, warns once and falls through to the ordinary
// spawn. Without both flags — or without a registry row for the name — it
// does nothing and today's behavior (including the orphan warning) is kept.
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
	var row *core.ReleasedPane
	for i := range released {
		if released[i].Name == o.name {
			row = &released[i]
			break
		}
	}
	if row == nil {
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
	var live *transport.Terminal
	for i := range reply.Value {
		if reply.Value[i].PaneID == row.Pane {
			live = &reply.Value[i]
			break
		}
	}
	if live == nil || live.Name != o.name {
		// The released terminal is gone (or its pane now carries another
		// agent, which is never adopted): drop the stale row and spawn
		// normally with one warning.
		core.ReleasedPanesForget(ctx, env, cwd, row.Pane)
		Warn(fmt.Sprintf("spawn: released worker '%s' (%s) is gone; starting a new worker", o.name, row.Pane), ctx, env, "spawn")
		return false
	}
	if live.State != "idle" && live.State != "done" {
		refuse("busy")
	}
	liveCwd := live.Cwd
	if liveCwd == "" {
		liveCwd = live.CurrentCwd
	}
	if !readoptSamePath(liveCwd, o.cwd) {
		refuse(fmt.Sprintf("cwd differs (%s vs %s)", liveCwd, o.cwd))
	}
	liveKind := kinds.KindFromProgramHints(live.ProgramHints)
	if liveKind == "" {
		liveKind = row.Kind
	}
	if liveKind != kind {
		refuse(fmt.Sprintf("kind differs (%s vs %s)", liveKind, kind))
	}
	if env.Get("SOHO_TRANSPORT") == "hc" {
		caller := svc.Runtime.Caller().PaneID
		if caller == "" {
			caller = env.Get("HC_TERMINAL_ID")
		}
		if !live.ParentKnown || live.Parent != caller {
			refuse("not a child of this terminal")
		}
	}
	if ompReadOnly {
		finishAdmission()
	}
	workerCwd := liveCwd
	native := ""
	if o.launchProfile.Name != "" || kind == "omp" {
		native = o.nativeArgsSnapshot
	} else {
		native = ConfigNativeArgs(kind, lane, o.role, ctx, env, cwd, nil)
	}
	// The roster row a fresh spawn of this worker would write, keeping the
	// pane, kind and cwd of the live terminal.
	fields := []string{o.name, row.Pane, kind, o.role, kinds.AgentFamily(kind, o.model), boolInt(false), workerCwd, core.NowStamp(platform.Now()), o.model, defaultValue(o.approvals, "auto"), o.role, lane, boolText(burst), native, o.effort, o.mcp}
	core.RosterAppend(sd, fields)
	core.ReleasedPanesForget(ctx, env, cwd, row.Pane)
	sameTreeEditors(o.name, o.role, workerCwd, sd, env, cwd, ctx)
	out := jsonjs.O("name", o.name, "pane_id", row.Pane, "kind", kind, "role", o.role, "family", kinds.AgentFamily(kind, o.model), "reused", true, "readopted", true, "effort", defaultValue(o.effort, "default"), "model", defaultValue(o.model, "default"), "model_choice", modelChoice, "approvals", defaultValue(o.approvals, "auto"), "agent_args", native, "status", "reused")
	_, _ = fmt.Fprintln(platform.Stdout, jsonjs.Stringify(out))
	return true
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
