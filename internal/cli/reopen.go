package cli

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/djalmajr/soho/internal/agentexec"
	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/dispatch"
	backend "github.com/djalmajr/soho/internal/hcbackend"
	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/spawn"
	"github.com/djalmajr/soho/internal/taskreport"
	waitpkg "github.com/djalmajr/soho/internal/wait"
)

// cmdReopen closes the worker like release --close and reopens it with spawn --fresh,
// carrying the roster row with explicit overrides; --redispatch resends its last
// brief after the spawn JSON, and the release half's stdout is discarded.
func cmdReopen(argv []string, ctx *core.Config, env platform.Env, cwd string) int {
	if len(argv) == 0 {
		core.DieFriction("reopen: missing agent name", 2, frictionLogPath, "reopen")
	}
	agent := argv[0]
	force, redispatch := false, false
	kindOverride, modelOverride, effortOverride := "", "", ""
	for i := 1; i < len(argv); i++ {
		switch arg := argv[i]; arg {
		case "--force":
			force = true
		case "--redispatch":
			redispatch = true
		case "--kind", "--model", "--effort":
			if i+1 >= len(argv) {
				core.DieFriction("reopen: "+arg+" expects a value", 2, frictionLogPath, "reopen")
			}
			i++
			value := argv[i]
			switch arg {
			case "--kind":
				if retired := agentexec.RetiredKind(value); retired != "" {
					core.DieFriction("reopen: "+agentexec.RetiredMessage(retired), 2, frictionLogPath, "reopen")
				}
				if !reopenKnownValue(core.KnownKinds, value) {
					core.DieFriction("reopen: unknown kind "+value, 2, frictionLogPath, "reopen")
				}
				kindOverride = value
			case "--model":
				modelOverride = value
			case "--effort":
				if !reopenKnownValue(core.EffortLadder, value) {
					core.DieFriction("reopen: invalid effort "+value, 2, frictionLogPath, "reopen")
				}
				effortOverride = value
			}
		default:
			core.DieFriction("reopen: unknown option "+arg, 2, frictionLogPath, "reopen")
		}
	}
	sd := core.StateDirPath(ctx, env, cwd)
	refuseSelfTarget("reopen", agent, sd, env)
	if core.RosterLine(sd, agent) == "" {
		refuseReleasedSelf("reopen", agent, ctx, env, cwd)
	}
	spawning := false
	if !redispatch {
		// Release retired the task, so --redispatch has no brief to send and
		// keeps the refusal below; the plain reopen takes the worker back.
		overCap := spawn.AdoptReleasedWorker("reopen", "nothing was closed", backend.New(env), sd, agent, ctx, env, cwd)
		defer func() {
			// The spawn half warns about the model that it opens. A reopen that
			// stops before it leaves the worker back in the team, over the cap.
			if overCap != "" && !spawning {
				core.Warn(overCap, frictionLogPath, "reopen")
			}
		}()
	}
	line := core.RosterLine(sd, agent)
	if line == "" {
		message := fmt.Sprintf("agent '%s' is not in the roster", agent)
		message += waitpkg.RosterRefusalHint(agent, ctx, env, cwd)
		core.DieFriction(message, 3, frictionLogPath, "reopen")
	}
	fields := strings.Split(line, "\t")
	envDrop, err := spawn.RosterEnvDrop(fields)
	if err != nil {
		platform.Die("reopen: "+err.Error(), 2)
	}
	// A stored jail opt-in is read here, before any destructive step: a
	// malformed choice refuses the reopen with the old worker untouched,
	// and a well-formed one is re-carried to the replacement below rather
	// than silently dropped. Rows without the column behave exactly as
	// before the column existed.
	jailDir, jailErr := spawn.RosterAIJail(fields)
	if jailErr != nil {
		platform.Die("reopen: "+jailErr.Error(), 2)
	}
	// SOH-623 stage c: the recorded read-only set is read beside the jail
	// choice, before any destructive step and before the release half
	// removes the sidecar. A missing sidecar replays no set; a sidecar
	// that exists but cannot be trusted refuses here (exit 2, fixed
	// value-free message) rather than reopening without the maps.
	var jailReadOnlyPaths []string
	if jailDir != "" {
		paths, sidecarErr := spawn.ReadJailReadOnlySidecar(sd, agent)
		if sidecarErr != nil {
			platform.Die("reopen: "+sidecarErr.Error(), 2)
		}
		jailReadOnlyPaths = paths
	}
	configDir, configDirErr := spawn.RosterConfigDir(fields)
	if configDirErr != nil {
		platform.Die("reopen: "+configDirErr.Error(), 2)
	}
	account, accountErr := spawn.RosterWorkerAccount(fields)
	if accountErr != nil {
		platform.Die("reopen: "+accountErr.Error(), 2)
	}
	field := func(index int) string {
		if index < len(fields) {
			return fields[index]
		}
		return ""
	}
	role, pane, wkind, model, wdir, native := field(3), field(1), field(2), field(8), field(6), field(13)
	effort, mcp := field(14), field(15)
	// A stored config dir names the old kind's profile directory: carrying
	// it to a different kind would hand a Claude profile to CODEX_HOME (or
	// the reverse). Refuse before any destructive step, like the jail
	// kind-transition refusal below; the same kind (or no --kind) re-carries.
	if configDir != "" && kindOverride != "" && kindOverride != wkind {
		platform.Die(fmt.Sprintf("reopen: '%s' has a config dir for kind '%s'; changing the kind would hand it to '%s'. Release it and spawn the new kind instead", agent, wkind, kindOverride), 2)
	}
	// The retired role refuses before the release half closes anything: the
	// row's role is the spawn's own role argument, reopen carries no --role
	// override, and the spawn half would refuse the role anyway, so an old
	// sub-orchestrator row can never reopen. The pane, the roster row and
	// every task marker keep their exact state.
	if core.RetiredRole(role) {
		core.DieFriction("reopen: "+core.RetiredRoleMessage(role), 2, frictionLogPath, "reopen")
	}
	kind, newModel, newEffort := wkind, model, effort
	if kindOverride != "" {
		kind = kindOverride
		// A different kind resolves its own model, as an explicit --kind on
		// spawn does. An explicit --model still wins over that resolution.
		if modelOverride == "" && kind != wkind {
			newModel = ""
		}
	}
	// The effective kind after the overrides is what the replacement worker
	// runs, so a retired-kind row without an active --kind override is
	// refused before the release half: the pane, the roster row and the task
	// keep their exact state and nothing was closed. Reopening such a row
	// onto an active kind (--kind <supported>) stays allowed.
	if retired := agentexec.RetiredKind(kind); retired != "" {
		core.DieFriction(fmt.Sprintf("reopen: '%s': %s; nothing was closed — reopen it onto an active kind with --kind", agent, agentexec.RetiredMessage(retired)), 2, frictionLogPath, "reopen")
	}
	newModel, newEffort = crushReopenCarry(kind, mcp, newModel, newEffort)
	// A jail opt-in was admitted for a managed native Claude launch only. A
	// kind transition away from that shape, in either direction, refuses
	// before the release half: the opt-in is never discarded to buy a
	// successful reopen.
	if jailDir != "" && (wkind != "claude" || kind != "claude") {
		platform.Die("reopen: the stored worker jail choice is unsupported for this worker", 2)
	}
	// Same-kind managed native Core OMP is the only native reopen admitted.
	// A kind transition involving OMP, another unsupported profile and an
	// unprovable owner keep the earlier refusal before any destructive step.
	nativeReopen := env.Get("SOHO_TRANSPORT") == "hc" && wkind == "omp" && kind == wkind
	var admitted spawn.NativeOMPIdentity
	if env.Get("SOHO_TRANSPORT") == "hc" && (wkind == "omp" || kind == "omp") && !nativeReopen {
		platform.Die("reopen: native Core OMP workers cannot be reopened yet", 2)
	}
	if nativeReopen {
		unlock, err := core.LockWorkerLifecycle(sd, agent)
		if err != nil {
			core.DieFriction("reopen: "+err.Error(), 4, frictionLogPath, "reopen")
		}
		defer unlock()
		// Release and the replacement spawn reuse this one ownership boundary
		// without taking a second, nested lock on the same name.
		defer core.MarkWorkerLifecycleHeld(sd, agent)()
		svc := backend.New(env)
		var ok bool
		admitted, ok = spawn.NativeOMPReopenAdmission(svc, sd, fields, env, cwd)
		if !ok {
			core.DieFriction(fmt.Sprintf("reopen: '%s' has no exact managed native OMP identity; nothing was closed", agent), 2, frictionLogPath, "reopen")
		}
	}
	if kindOverride != "" && kind != wkind && native != "" {
		// The recorded args belong to the CLI the old worker ran. Like the
		// old kind's model, they must not reach a different CLI after the
		// release half has already closed the worker.
		_, _ = fmt.Fprintf(platform.Stderr, "soho: reopen: '%s' was a %s worker; its native args are not passed to %s\n", agent, wkind, kind)
		native = ""
	}
	if kind != wkind && account.Chosen() {
		// The folders are the ones the old assistant reads.
		_, _ = fmt.Fprintf(platform.Stderr, "soho: reopen: the recorded %s account folder of '%s' does not go to the %s worker, which opens with the account of worker.env, or else of Herdr Core\n", wkind, agent, kind)
		account = spawn.WorkerAccount{}
	}
	account = account.SharingCore() // the preflight and the replacement ask Core once
	if modelOverride != "" {
		newModel = modelOverride
	}
	if effortOverride != "" {
		newEffort = effortOverride
	}
	// The last brief is recorded with the dispatch that opened the current
	// task. Read it before the release half retires the task pointer.
	var briefBody, briefPath, briefReport string
	if redispatch {
		if amendmentBrief, amendmentPath := reopenAmendmentPaths(sd, agent); amendmentBrief != "" && amendmentPath != "" {
			core.DieFriction(fmt.Sprintf("reopen: the last task of '%s' was an amendment; after reopening, run: soho dispatch %s %s and then soho dispatch %s %s --amend", agent, agent, amendmentBrief, agent, amendmentPath), 2, frictionLogPath, "reopen")
		}
		briefPath, briefReport = reopenLastBriefPath(sd, agent), reopenLastReport(sd, agent)
		briefBody = reopenLastBriefBody(sd, agent)
		if briefBody == "" {
			core.DieFriction(fmt.Sprintf("reopen: '%s' has no brief to redispatch", agent), 2, frictionLogPath, "reopen")
		}
		// SOH-846 (review F1): the advisory and the warn-mode malformed fault are
		// emitted by the redispatch's dispatch lint alone — the preflight prints
		// nothing — and keeps only the one behaviour it exists for: a malformed
		// exception line refuses under strict before the release half, closing
		// nothing.
		if core.RoleIsEdit(role, env, cwd) {
			if advisory, malformed := dispatch.SliceSizeAdvisory(briefPath, briefBody, dispatch.LintTree(briefBody, "", wdir), ctx, env); malformed {
				if core.CfgDefault(ctx, "brief_lint", env) == "strict" {
					core.DieFriction("reopen: "+advisory+"; nothing was closed", 2, frictionLogPath, "reopen")
				}
			}
			// SOH-534: the strict class-variant refusal runs beside the slice
			// size fault above, also before the release half: a correction the strict
			// lint would refuse keeps the old pane, the roster row and the task
			// pointer, and opens no replacement. warn and off stay silent here;
			// ordinary dispatch keeps their warning path.
			if refusal := dispatch.ClassVariantsRefusal(briefPath, briefBody, ctx, env); refusal != "" {
				core.DieFriction("reopen: "+refusal+" (brief_lint=strict); nothing was closed", 2, frictionLogPath, "reopen")
			}
		}
	}
	// DJA-394: the caller-pane check runs here, after the arguments and the
	// roster are valid and before the release half closes the worker's
	// pane and drops its roster line: a refused reopen leaves the worker
	// as it was. The spawn half checks again through the same memo, so
	// Herdr is asked once.
	core.CallerGate("reopen", ctx, env, cwd)
	// DJA-392: the spawn half of a reopen always opens a new pane (--fresh,
	// never reuse), so the pressure refusal runs here, before the release
	// half changes any state (roster line, pane, copies): a refused reopen
	// leaves the worker exactly as it was, and the spawn's warning line of
	// today still goes out. --force is the skip and is forwarded to the
	// spawn half, which would otherwise refuse there.
	if !force {
		if parts := core.PressureRefuseParts(ctx, env, cwd); len(parts) > 0 {
			core.PressureWarn(ctx, env, cwd)
			platform.Die(fmt.Sprintf("spawn: refusing to open a new pane under resource pressure: %s; close idle panes or run 'soho gc', or pass --force", strings.Join(parts, "; ")), 25)
		}
	}

	// DJA-392 fatia 2 R2: a fixed roster field carries the worker's
	// effective MCP choice; reopen forwards it so the respawn keeps the MCP
	// it was opened with. A row without the field (predating it) passes no
	// --mcp and the normal resolution decides, as in a fresh open.
	// Prepare the exact replacement before release can retire the old worker.
	// The same argv is revalidated by CmdSpawn after release; this observation
	// does not reserve configuration or backend capability across that window.
	spawnArgs := []string{role, "--fresh", "--kind", kind, "--name", agent, "--cwd", wdir, "--force"}
	if newModel != "" {
		spawnArgs = append(spawnArgs, "--model", newModel)
	}
	if newEffort != "" {
		spawnArgs = append(spawnArgs, "--effort", newEffort)
	}
	if kind == "omp" && wkind == "omp" && field(9) != "" {
		spawnArgs = append(spawnArgs, "--approvals", field(9))
	}
	if mcp != "" {
		spawnArgs = append(spawnArgs, "--mcp", mcp)
	}
	for _, name := range envDrop {
		spawnArgs = append(spawnArgs, "--env-drop", name)
	}
	if jailDir != "" {
		// The exact stored directory, never a re-derived one; the shared
		// preflight below re-admits it (tool, paths, identity) before the
		// release half can touch the old worker. The sidecar's recorded
		// read-only paths replay in file order, one flag per path; they
		// ride the same spawnArgs, so the recovery command printed after
		// a failed replacement spawn carries them too.
		spawnArgs = append(spawnArgs, "--ai-jail", jailDir)
		for _, path := range jailReadOnlyPaths {
			spawnArgs = append(spawnArgs, "--jail-read-only", path)
		}
	}
	if configDir != "" {
		spawnArgs = append(spawnArgs, "--config-dir", configDir)
	}
	if native != "" {
		spawnArgs = append(spawnArgs, "--")
		spawnArgs = append(spawnArgs, strings.Fields(native)...)
	}
	// Reopen only reuses the recorded name; its spawn half is marked so the
	// naming advisory for a new explicit --name does not fire here.
	spawn.PreflightFreshSpawnReopen(spawnArgs, ctx, env, cwd, account)

	releaseArgs := []string{agent, "--close"}
	if force {
		releaseArgs = append(releaseArgs, "--force")
	}
	if nativeReopen {
		// The proof must still be current at the close boundary: a session
		// switch, replacement PID/binding or roster change since preflight
		// keeps the old worker untouched.
		current, ok := spawn.NativeOMPReopenAdmission(backend.New(env), sd, fields, env, cwd)
		if !ok || current != admitted || core.RosterLine(sd, agent) != line {
			core.DieFriction(fmt.Sprintf("reopen: '%s' identity changed before close; nothing was closed", agent), 2, frictionLogPath, "reopen")
		}
	}
	oldOut := platform.Stdout
	platform.Stdout = releaseDiscardWriter{}
	defer func() { platform.Stdout = oldOut }()
	code := cmdReleaseWithExpectedRow(releaseArgs, ctx, env, cwd, releaseTarget{stateDir: sd, row: line, redispatch: redispatch})
	// Successful release retires the task pointer before the replacement
	// starts; spawn also retires legacy pointers on every new-agent path.
	platform.Stdout = oldOut
	if code != 0 {
		return code
	}

	if kind == wkind && env.Get("SOHO_TRANSPORT") == "hc" && account.LeftOpen(wkind, mcp) && !spawn.LoginShellApplies(ctx, kind, env) {
		// The shell profile may have chosen the account; soho never saw it. A
		// row left open because Core did not answer looks the same.
		_, _ = fmt.Fprintf(platform.Stderr, "soho: reopen: soho does not know which account '%s' was opened with (the login shell chose it, or Herdr Core did not answer), and %s is off now, so its %s account can be another one\n", agent, core.LoginShellFor(ctx, kind, env).Key, kind)
	}

	// The pressure admission ran once, above, before the release: the spawn
	// half never measures again, so a pressure rise after the release cannot
	// refuse the new pane once the old worker is gone. A spawn refusal cannot
	// leave a redispatch behind; the warning names what release already
	// closed before re-panicking with the spawn's own code.
	spawning = true
	spawnReopenedWorker(agent, pane, briefPath, redispatch, spawnArgs, kindOverride != "", account, ctx, env, cwd)
	if !redispatch {
		return 0
	}
	return reopenRedispatch(agent, briefBody, briefReport, ctx, env, cwd)
}

// reopenAmendmentPaths finds the composed prompts dispatch recorded for an
// open task whose last member is an amendment: the original brief member and
// the amendment member. Paths come from the task pointer, before release
// retires it; nothing is opened, sent or closed here.
func reopenAmendmentPaths(sd, agent string) (briefPath, amendmentPath string) {
	pointer := taskreport.ReadTaskReportPointer(sd, agent)
	if pointer == nil {
		return "", ""
	}
	currentValue, ok := pointer.Get("current")
	if !ok {
		return "", ""
	}
	current, ok := currentValue.(string)
	if !ok || current == "" {
		return "", ""
	}
	amendmentPath = recordedComposedPath(sd, current)
	if amendmentPath == "" {
		return "", ""
	}
	raw, err := platform.ReadTextFile(amendmentPath)
	if err != nil || !strings.HasPrefix(raw, "# Amendment to your current brief\n") {
		return "", ""
	}
	members := []string{}
	if value, ok := pointer.Get("history"); ok {
		if items, ok := value.([]any); ok {
			for _, item := range items {
				if s, ok := item.(string); ok && s != current {
					members = append(members, s)
				}
			}
		}
	}
	for i := len(members) - 1; i >= 0; i-- {
		candidate := recordedComposedPath(sd, members[i])
		if candidate == "" {
			continue
		}
		body, err := platform.ReadTextFile(candidate)
		if err == nil && composedBriefSection(body) != "" {
			return candidate, amendmentPath
		}
	}
	return "", amendmentPath
}

func recordedComposedPath(sd, member string) string {
	if composed, ok := memberComposedPath(sd, member); ok {
		return composed
	}
	return pendingBriefPath(member)
}

func reopenKnownValue(list []string, value string) bool {
	for _, item := range list {
		if item == value {
			return true
		}
	}
	return false
}

// crushReopenCarry trims the model and effort a reopen re-injects as
// explicit spawn flags down to what the crush launch actually pinned. The
// roster row carries the worker's resolved selection whatever its origin
// was, and reopen hands it back as flags; crush pinned only an expressible
// mcp=none selection (an mcp=inherit launch never wrote a pin at all), so a
// value SoHo merely materialized from an inherited default — a role effort
// of xhigh, another assistant's model id — must not come back as explicit,
// or the replacement refuses for the very default the opening spawn only
// warned about. Explicit reopen --model/--effort overrides are applied
// after this trim and still refuse when crush cannot express them.
func crushReopenCarry(kind, mcp, model, effort string) (string, string) {
	if kind != "crush" {
		return model, effort
	}
	carryModel, carryEffort := false, false
	if mcp == "none" {
		carryModel, carryEffort = spawn.CrushReopenCarries(model, effort)
	}
	if !carryModel {
		model = ""
	}
	if !carryEffort {
		effort = ""
	}
	return model, effort
}

func spawnReopenedWorker(agent, pane, briefPath string, redispatch bool, spawnArgs []string, kindAsked bool, account spawn.WorkerAccount, ctx *core.Config, env platform.Env, cwd string) {
	defer func() {
		value := recover()
		if value == nil {
			return
		}
		exit, ok := value.(*platform.ExitError)
		if !ok {
			panic(value)
		}
		_, _ = fmt.Fprintf(platform.Stderr, "soho: warning: reopen already closed '%s' (pane %s); no replacement was spawned and no brief was redispatched: %s\n", agent, pane, exit.Msg)
		recovery := reopenRecoveryCommand(agent, spawnArgs)
		_, _ = fmt.Fprintf(platform.Stderr, "soho: reopen: to recover, run: %s\n", recovery)
		if account.Chosen() {
			_, _ = fmt.Fprintf(platform.Stderr, "soho: reopen: '%s' has a recorded account folder, which that command does not carry: if worker.env or Herdr Core no longer gives that folder, set worker.env before you run it\n", agent)
		}
		if redispatch && briefPath != "" {
			_, _ = fmt.Fprintf(platform.Stderr, "soho: reopen: then run: soho dispatch %s %s\n", reopenShellQuote(agent), reopenShellQuote(briefPath))
		}
		panic(value)
	}()
	spawn.CmdSpawnReopen(spawnArgs, ctx, env, cwd, kindAsked, account)
}

// reopenRecoveryCommand rebuilds the spawn the reopen would have run after
// closing the old worker. --name is printed once, next to the role, and the
// remaining argv is the exact argv reopen handed to spawn, in the same order.
func reopenRecoveryCommand(agent string, spawnArgs []string) string {
	if len(spawnArgs) == 0 {
		return "soho spawn " + reopenShellQuote(agent)
	}
	role := spawnArgs[0]
	parts := []string{"soho", "spawn", reopenShellQuote(role), "--name", reopenShellQuote(agent)}
	native := false
	for i := 1; i < len(spawnArgs); i++ {
		if !native && spawnArgs[i] == "--name" && i+1 < len(spawnArgs) {
			i++
			continue
		}
		// reopen's own spawn passes --force because the replacement takes the
		// closed worker's place; the printed command runs after that close,
		// so it leaves the memory-pressure guard in force.
		if !native && spawnArgs[i] == "--force" {
			continue
		}
		if spawnArgs[i] == "--" {
			native = true
		}
		parts = append(parts, reopenShellQuote(spawnArgs[i]))
	}
	return strings.Join(parts, " ")
}

// reopenShellQuote keeps one argv token one shell word: a plain token is
// printed as-is, anything else is single-quoted with escaped inner quotes.
func reopenShellQuote(value string) string {
	if value == "" {
		return "''"
	}
	for _, r := range value {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || strings.ContainsRune("@%+=:,./-_", r) {
			continue
		}
		return "'" + strings.ReplaceAll(value, "'", "'\\''") + "'"
	}
	return value
}

// reopenLastReport is the report path of the agent's last dispatch.
func reopenLastReport(sd, agent string) string {
	report := core.LastReport(sd, agent)
	if pointer := taskreport.ReadTaskReportPointer(sd, agent); pointer != nil {
		if current, ok := pointer.Get("current"); ok {
			if value, ok := current.(string); ok && value != "" {
				report = value
			}
		}
	}
	return report
}

// reopenLastBriefPath resolves the composed brief the agent's last dispatch
// recorded, the same file reopenLastBriefBody reads.
func reopenLastBriefPath(sd, agent string) string {
	report := reopenLastReport(sd, agent)
	if report == "" {
		return ""
	}
	if composed, ok := memberComposedPath(sd, report); ok && composed != "" {
		return composed
	}
	return pendingBriefPath(report)
}

// reopenLastBriefBody resolves the composed brief the agent's last dispatch
// recorded and returns its original brief section, without the role and
// report contract that dispatch adds around it.
func reopenLastBriefBody(sd, agent string) string {
	composed := reopenLastBriefPath(sd, agent)
	if composed == "" {
		return ""
	}
	raw, err := platform.ReadTextFile(composed)
	if err != nil {
		return ""
	}
	section := composedBriefSection(raw)
	_, body, found := strings.Cut(section, "\n")
	if !found {
		return ""
	}
	body = strings.TrimLeft(body, "\n")
	if strings.TrimSpace(body) == "" {
		return ""
	}
	return body
}

func reopenRedispatch(agent, body, firstSend string, ctx *core.Config, env platform.Env, cwd string) (code int) {
	dir := filepath.Join(core.StateDirPath(ctx, env, cwd), "briefs")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		core.DieFriction("reopen: could not record the redispatched brief: "+err.Error(), 4, frictionLogPath, "reopen")
	}
	f, err := os.CreateTemp(dir, agent+"-redispatch-*.md")
	if err != nil {
		core.DieFriction("reopen: could not record the redispatched brief: "+err.Error(), 4, frictionLogPath, "reopen")
	}
	path := f.Name()
	defer func() { _ = os.Remove(path) }()
	if _, err = f.WriteString(body); err != nil {
		_ = f.Close()
		core.DieFriction("reopen: could not record the redispatched brief: "+err.Error(), 4, frictionLogPath, "reopen")
	}
	if err = f.Close(); err != nil {
		core.DieFriction("reopen: could not record the redispatched brief: "+err.Error(), 4, frictionLogPath, "reopen")
	}
	defer func() {
		if value := recover(); value != nil {
			exit, ok := value.(*platform.ExitError)
			if !ok {
				panic(value)
			}
			_, _ = fmt.Fprintf(platform.Stderr, "soho: warning: reopen replaced '%s' but its brief was not redispatched: %s\n", agent, exit.Msg)
			panic(value)
		}
	}()
	code = cmdDispatchWithOptions([]string{agent, path, "--no-wait"}, ctx, env, cwd, dispatchOptions{noResend: true, firstSend: firstSend})
	if code != 0 {
		_, _ = fmt.Fprintf(platform.Stderr, "soho: warning: reopen replaced '%s' but its brief was not redispatched (dispatch exit %d)\n", agent, code)
	}
	return code
}
