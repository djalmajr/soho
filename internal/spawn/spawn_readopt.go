package spawn

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"unicode"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/herdr"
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
		live := releasedTerminal(reply.Value, row.Pane)
		if live == nil || live.Name != o.name {
			// The released terminal is gone (or its pane now carries another
			// agent, which is never adopted): drop the stale row, warn once
			// per dropped row and try the next row for this name.
			core.ReleasedPanesForget(ctx, env, cwd, row.Pane)
			Warn(fmt.Sprintf("spawn: released worker '%s' (%s) is gone; ignoring its registry row", o.name, row.Pane), ctx, env, "spawn")
			continue
		}
		liveCwd := live.Cwd
		if liveCwd == "" {
			liveCwd = live.CurrentCwd
		}
		liveKind := readoptLiveKind(live, row)
		failure := ""
		switch {
		case !readoptIdle(live):
			failure = "busy"
		case !readoptSamePath(liveCwd, o.cwd):
			failure = fmt.Sprintf("cwd differs (%s vs %s)", liveCwd, o.cwd)
		default:
			failure = readoptOwnerFailure(svc, env, live, liveKind, kind)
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
		restoreReleasedRow(sd, row.Pane, fields, ctx, env, cwd)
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

// releasedTerminal finds the live terminal at a released pane's address.
func releasedTerminal(live []transport.Terminal, pane string) *transport.Terminal {
	for i := range live {
		if live[i].PaneID == pane {
			return &live[i]
		}
	}
	return nil
}

// readoptLiveKind is the assistant the terminal runs now; a terminal that
// names no known one keeps the kind release recorded.
func readoptLiveKind(live *transport.Terminal, row core.ReleasedPane) string {
	if kind := kinds.KindFromProgramHints(live.ProgramHints); kind != "" {
		return kind
	}
	return row.Kind
}

func readoptIdle(live *transport.Terminal) bool {
	return live.State == "idle" || live.State == "done"
}

// readoptOwnerFailure is the check spawn, dispatch and reopen share that
// waiting does not change: the terminal runs the wanted kind and, on native
// Core, is a child of the caller.
func readoptOwnerFailure(svc transport.Services, env platform.Env, live *transport.Terminal, liveKind, wantKind string) string {
	if liveKind != wantKind {
		return fmt.Sprintf("kind differs (%s vs %s)", liveKind, wantKind)
	}
	if env.Get("SOHO_TRANSPORT") == "hc" && !readoptNativeParent(svc, env, live) {
		return "not a child of this terminal"
	}
	return ""
}

// restoreReleasedRow writes back exactly the roster row kept at release
// (extended columns included) and only then forgets the registry row.
func restoreReleasedRow(sd, pane string, fields []string, ctx *core.Config, env platform.Env, cwd string) {
	core.RosterAppend(sd, fields)
	core.ReleasedPanesForget(ctx, env, cwd, pane)
}

// readoptLifecycleLock is core.LockWorkerLifecycle; a test replaces it to act
// between the first roster read and the one made under the lock.
var readoptLifecycleLock = core.LockWorkerLifecycle

// AdoptReleasedWorker puts a worker that release without --close left running
// back in the roster, for a command that names it (dispatch, reopen). It does
// nothing, and takes no lock, when the roster has the name, when the
// released-panes registry does not, or under SOHO_NOWRITE. Otherwise it takes
// the worker back or refuses with the command's own error: exit 3 for a failed
// check, 10 for a full lane and 8 for a full max_workers, as a spawn exits.
// untouched is the command's words for what it did not do ("nothing was sent").
//
// The lifecycle lock covers the second roster read, the checks and both
// writes. The capacity count is not reserved against a spawn or an adoption of
// another name at the same moment, the same window a spawn has. The registry
// write drops the row of a pane that is gone.
//
// It returns the model_cap warning of the worker it took back, or "". The
// caller prints it: reopen starts a new worker right after, and that spawn
// gives the same warning.
func AdoptReleasedWorker(command, untouched string, svc transport.Services, sd, name string, ctx *core.Config, env platform.Env, cwd string) string {
	if core.Nowrite(env) || core.RosterLine(sd, name) != "" || len(releasedRowsOf(name, ctx, env, cwd)) == 0 {
		return ""
	}
	if !core.WorkerLifecycleHeld(sd, name) {
		unlock, err := readoptLifecycleLock(sd, name)
		if err != nil {
			core.DieFriction(command+": "+err.Error(), 4, "", command)
		}
		defer unlock()
	}
	// Another command may have taken the worker back, or closed it, while this
	// one waited for the lock.
	if core.RosterLine(sd, name) != "" {
		return ""
	}
	candidates := releasedRowsOf(name, ctx, env, cwd)
	if len(candidates) == 0 {
		return ""
	}
	refuse := func(row core.ReleasedPane, cause, remedy string) {
		core.DieFriction(fmt.Sprintf("%s: released worker '%s' (%s) was not taken back: %s; %s. %s", command, name, text.SanitizeCause(row.Pane), cause, untouched, remedy), 3, "", command)
	}
	reply := svc.Runtime.List(context.Background(), transport.Scope{All: true}, transport.Call{Timeout: herdr.Timeout})
	if reply.Err != nil || !reply.Valid {
		cause := "no valid list"
		if reply.Err != nil {
			cause = text.SanitizeCause(reply.Err.Message)
		}
		refuse(candidates[0], "the terminal list failed ("+cause+")", "Run the same command again when the list works")
	}
	var failedRow core.ReleasedPane
	failedCause, failedRemedy := "", ""
	fail := func(row core.ReleasedPane, cause, remedy string) {
		if failedCause == "" {
			failedRow, failedCause, failedRemedy = row, cause, remedy
		}
	}
	var gone []core.ReleasedPane
	var goneRespawn []string
	for _, row := range candidates {
		// Built before anything below removes the read-only file it reads.
		respawn := readoptSpawnCommand(sd, row)
		live := releasedTerminal(reply.Value, row.Pane)
		if live == nil {
			gone = append(gone, row)
			goneRespawn = append(goneRespawn, respawn)
			continue
		}
		if live.Name != name {
			fail(row, "its terminal now has another name", "Run: "+respawn)
			continue
		}
		closing := fmt.Sprintf("soho release %s --close", name)
		if !readoptIdle(live) {
			// A release without --force refuses such a terminal.
			closing += " --force (discards its running work)"
		}
		reopen := "Run: " + closing + ", then: " + respawn
		// The state comes last: waiting solves none of the causes before it.
		liveKind := readoptLiveKind(live, row)
		if failure := readoptOwnerFailure(svc, env, live, liveKind, row.Kind); failure != "" {
			fail(row, failure, reopen)
			continue
		}
		if row.Row == "" {
			fail(row, "it was released before its settings were kept", reopen)
			continue
		}
		fields, ok := row.StoredFields()
		if !ok {
			fail(row, "its stored roster row is malformed", reopen)
			continue
		}
		if fields[2] != liveKind {
			fail(row, fmt.Sprintf("kind differs (%s vs %s)", text.SanitizeCause(fields[2]), liveKind), reopen)
			continue
		}
		if !readoptIdle(live) {
			fail(row, "it is not idle ("+text.SanitizeCause(live.State)+")", fmt.Sprintf("Run the same command again when it is idle, or discard its running work with: soho release %s --close --force", name))
			continue
		}
		enforceReadoptCapacity(command, untouched, name, sd, fields, ctx, env, cwd)
		overCap := readoptModelCapWarning(command, fields[8], ctx, env, cwd)
		restoreReleasedRow(sd, row.Pane, fields, ctx, env, cwd)
		_, _ = fmt.Fprintf(platform.Stderr, "soho: %s: '%s' was outside the team (released without --close) and its terminal %s is still open; it is back in the team\n", command, name, row.Pane)
		return overCap
	}
	for i, row := range gone {
		core.ReleasedPanesForget(ctx, env, cwd, row.Pane)
		fail(row, "its terminal is gone", "Run: "+goneRespawn[i])
	}
	if len(gone) == len(candidates) {
		RemoveJailReadOnlySidecar(sd, name)
	}
	refuse(failedRow, failedCause, failedRemedy)
	return ""
}

// releasedRowsOf lists the registry rows of one name, in file order.
func releasedRowsOf(name string, ctx *core.Config, env platform.Env, cwd string) []core.ReleasedPane {
	rows := []core.ReleasedPane{}
	for _, row := range core.ReleasedPanes(ctx, env, cwd) {
		if row.Name == name {
			rows = append(rows, row)
		}
	}
	return rows
}

// readoptSpawnCommand is the spawn that opens the worker again, with a clause
// in parentheses on what it does not carry. It carries the stored jail, with
// the kind, the directory and the recorded read-only paths. The row is
// decoded data, so only a plain role name and a known kind are printed.
func readoptSpawnCommand(sd string, row core.ReleasedPane) string {
	const jailLost = " (the old worker ran in a jail that cannot be read back: add --ai-jail to keep the new one in it)"
	fields, whole := row.StoredFields()
	role := "<role>"
	if whole && AgentNameRE.MatchString(fields[3]) {
		role = fields[3]
	}
	command := fmt.Sprintf("soho spawn %s --name %s", role, row.Name)
	paths, pathsErr := ReadJailReadOnlySidecar(sd, row.Name)
	if !whole {
		if strings.Contains(row.Row, jailMarkerPrefix) || len(paths) != 0 || pathsErr != nil {
			return command + jailLost
		}
		return command
	}
	jail, err := RosterAIJail(fields)
	if err != nil {
		return command + jailLost
	}
	if jail == "" {
		return command + " (it opens in the current directory with the defaults of the role)"
	}
	if has(core.KnownKinds, fields[2]) {
		command += " --kind " + fields[2]
	}
	// Without --fresh spawn refuses a jail, and the directory is part of what
	// the jail lets the worker write.
	command += " --fresh"
	if dir := fields[6]; dir != "" && !strings.ContainsFunc(dir, unicode.IsControl) {
		command += " --cwd " + readoptShellQuote(dir)
	}
	command += " --ai-jail " + readoptShellQuote(jail)
	lost := ""
	if pathsErr != nil || strings.ContainsFunc(strings.Join(paths, ""), unicode.IsControl) {
		paths, lost = nil, " and without its read-only paths, which cannot be read back"
	}
	for _, path := range paths {
		command += " --jail-read-only " + readoptShellQuote(path)
	}
	return command + " (it opens with the defaults of the role for the rest" + lost + ")"
}

// readoptShellQuote keeps a path one shell word.
func readoptShellQuote(value string) string {
	return "'" + strings.ReplaceAll(value, "'", `'\''`) + "'"
}

// enforceReadoptCapacity refuses an adoption that a new worker of the same
// role would be refused for. A role outside every lane takes no slot.
func enforceReadoptCapacity(command, untouched, name, sd string, fields []string, ctx *core.Config, env platform.Env, cwd string) {
	role := fields[3]
	if !core.RosterRoleAdmitted(ctx, env, cwd, role) {
		return
	}
	stays := fmt.Sprintf("'%s' stays released; %s", name, untouched)
	if core.LanesEnabled(ctx, env) {
		lane := core.RosterRowLane(ctx, env, cwd, fields)
		d := core.LaneDecideAt(ctx, lane, role, env, sd, cwd, false)
		temporary := fields[12] == "burst" && flexSlotFree(ctx, env, sd, cwd, role)
		if d.N >= d.Capacity && !temporary {
			remedy := "Raise its capacity, then retry."
			switch {
			case d.Candidate == "" && d.State == "working":
				// A release would refuse it; the wait ends with it idle.
				remedy = fmt.Sprintf("Wait for one (soho wait %s), release it (soho release %s --close), then retry.", d.Name, d.Name)
			case len(d.Occupants) != 0:
				remedy = fmt.Sprintf("Release one (soho release %s --close), then retry.", defaultValue(d.Candidate, defaultValue(d.Name, d.Occupants[0])))
			}
			core.DieFriction(fmt.Sprintf("%s: lane '%s' is full (%d of %d: %s). %s. %s", command, lane, d.N, d.Capacity, strings.Join(d.Occupants, " "), stays, remedy), 10, "", command)
		}
	}
	if capacity := core.WorkerCapacityAt(ctx, env, cwd, sd); capacity.Full {
		core.DieFriction(fmt.Sprintf("%s: max_workers=%s reached (%d live: %s). %s. Release a finished worker (release <name> --close) or raise max_workers.", command, capacity.Limit, capacity.Count, strings.Join(capacity.Names, " "), stays), 8, "", command)
	}
}

// readoptModelCapWarning is spawn's warning for a fixed model at model_cap, or
// "". It is read before the row comes back, so it counts the other workers.
func readoptModelCapWarning(command, model string, ctx *core.Config, env platform.Env, cwd string) string {
	capN, capped := core.ModelCap(ctx, env)
	if !capped {
		return ""
	}
	count := core.LiveModelCount(ctx, env, cwd, model)
	if count < capN {
		return ""
	}
	return fmt.Sprintf("%s: model '%s' already has %d live workers (model_cap %d)", command, model, count, capN)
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
	if !core.RosterRowIdentity(fields, row.Name, row.Pane) {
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
	if !newAccountRequest(&o, env).matches(fields, storedKind) {
		return "account differs"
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
		return
	}
	Warn(fmt.Sprintf("replaced the stale roster line of '%s' (pane %s)", name, pane), ctx, env, "spawn")
}

func removeJailRosterRow(sd string, o spawnOptions, row []string, ctx *core.Config, env platform.Env) {
	if _, removeErr := core.RosterRemoveAllIf(sd, o.pane, strings.Join(row, "\t")); removeErr != nil {
		Warn(fmt.Sprintf("spawn: jail roster row for '%s' changed; leaving it in place (%s)", o.name, text.SanitizeCause(removeErr.Error())), ctx, env, "spawn")
	}
}

func removePiReadyRosterRow(sd string, o spawnOptions, row []string, ctx *core.Config, env platform.Env) {
	if strings.Join(row, "\t") == "" {
		return
	}
	if _, removeErr := core.RosterRemoveAllIf(sd, o.pane, strings.Join(row, "\t")); removeErr != nil {
		Warn(fmt.Sprintf("spawn: pi readiness row for '%s' changed; leaving it in place (%s)", o.name, text.SanitizeCause(removeErr.Error())), ctx, env, "spawn")
	}
}
