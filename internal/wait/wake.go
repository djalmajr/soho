package wait

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"

	"github.com/djalmajr/soho/internal/backend"
	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/jsonjs"
	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/transport"
)

// wakeServices builds the transport services the arming runs on; tests
// replace it to put a fake terminal.run connection behind the hc backend.
var wakeServices = backend.New

// ParentRosterHint uses the caller's live parent to suggest where to retry a
// command after its own roster lookup failed.
func ParentRosterHint(command, agent string, env platform.Env) string {
	caller := env.Get("HC_TERMINAL_ID")
	if env.Get("SOHO_TRANSPORT") != "hc" || caller == "" {
		return ""
	}
	svc := backend.New(env)
	child := svc.Runtime.Get(context.Background(), transport.Target{ID: caller}, transport.Call{})
	if child.Err != nil || !child.Valid || !child.Value.ParentKnown || child.Value.Parent == "" {
		return ""
	}
	parent := child.Value.Parent
	parentRecord := svc.Runtime.Get(context.Background(), transport.Target{ID: parent}, transport.Call{})
	if parentRecord.Err != nil || !parentRecord.Valid ||
		parentRecord.Value.NativeState != "live" || parentRecord.Value.State == "gone" {
		return ""
	}
	retry := "soho " + command + " " + agent
	if command == "wait" {
		return fmt.Sprintf("; this terminal (%s) is a child of %s: if %s started that worker, run '%s --wake' in %s's terminal (--wake creates its own child)", caller, parent, parent, retry, parent)
	}
	return fmt.Sprintf("soho: this terminal (%s) has no '%s' in its roster; it is a child of %s: if %s started that worker, run '%s' in %s's terminal", caller, agent, parent, parent, retry, parent)
}

// WakeName is the terminal name of the child that `wait <agents> --wake`
// arms. A single agent is `wake-<agent>` when that satisfies the native
// terminal name rule; every other set (several agents, or a name that does
// not fit) is `wake-` and the first 8 hex digits of the SHA-256 of the
// sorted agent names joined by ",". The name is deterministic, so a second
// arming for the same agents meets the live child's name_taken answer, which
// stays already-armed only for this caller's own recorded wake (SOH-852).
func WakeName(agents []string) string {
	if len(agents) == 1 {
		if name := "wake-" + agents[0]; transport.ValidTerminalName(name) {
			return name
		}
	}
	sorted := slices.Clone(agents)
	slices.Sort(sorted)
	sum := sha256.Sum256([]byte(strings.Join(sorted, ",")))
	return "wake-" + hex.EncodeToString(sum[:])[:8]
}

// wakeChildArgs is the argv after the launcher of the child that runs the
// non-settling wait: never --wake (the child would arm another child), always
// --timeout with the explicit millisecond value and --observe. --format
// rides along only when the caller was given one (SOH-769), so the child
// prints in the same format the caller chose; an unnamed format adds nothing.
func wakeChildArgs(agents []string, timeoutMs int64, anyDone bool, format string) []string {
	args := append([]string{"wait"}, agents...)
	args = append(args, "--timeout", strconv.FormatInt(timeoutMs, 10))
	if anyDone {
		args = append(args, "--any")
	}
	if format != "" {
		args = append(args, "--format", format)
	}
	return append(args, "--observe")
}

// cmdWake is `soho wait <agent>... --wake`, after the arguments were
// validated like a foreground wait. It arms one child terminal of the caller
// that runs the non-settling wait (`--observe`) and exits when the agents
// settle, so the exit note Core types into the caller's terminal wakes an
// orchestrator whose turn has ended. It never probes the worker for the
// carry; the settled-state warning reads only the wait markers, and a state
// read with the settled-at marker, never a screen. Core's answer to the run
// is the only thing it waits for.
//
// The child ends with the caller's program (no one else could receive its
// note) and notifies the caller on exit. A plain --wake first stops this
// caller's previous recorded wakes (kill then rm through the transport) and
// arms the requested agents plus the still-rostered agents those wakes were
// watching (carried, in recorded order), together with the still-rostered
// pending agents of the wakes Core no longer reports live — already fired,
// so no terminal is stopped for them and only their records and owner
// sidecars are dropped (SOH-814); a fired record is read for the carry only
// when its owner sidecar in wake-owners holds exactly this caller's address
// (SOH-814 review F1); --add keeps the older reconciliation,
// skipping covered agents and answering already-armed when none remain. An
// agent whose current report is already complete is not armed: it is named
// already-complete and the caller settles it with a foreground wait; when
// every agent is excluded nothing is armed and no previous wake is stopped. An
// agent whose current task already reached another final state — blocked, a
// failed submission or settled without a report — is armed anyway (SOH-814:
// warn, never exclude); the one stderr warning per agent, naming the agent
// and its state, prints once the child started and was recorded — once per
// agent even when the same agent was requested twice — and names only the
// agents the child watches, so a failed listing, a failed start or a covered
// --add agent print none (SOH-814 review F2). An --any wake that fires at
// once on such an agent is expected. A finished child of the caller with the new
// name is removed first, best effort; a live one makes the run answer
// name_taken, reported as already-armed with nothing started.
//
// SOH-769: every JSON line this command prints goes through w, the writer
// the caller built at flag parsing — the agent lines (refused and
// already-complete) carry agent/status/report and are projected by the
// writer in concise, the structural wake lines (not-armed, already-armed,
// armed) keep their bytes in both formats. No other business path receives
// the format value.
func cmdWake(agents []string, timeoutMs float64, anyDone, add bool, ctx *core.Config, env platform.Env, cwd, sd string, w waitWriter) int {
	if env.Get("SOHO_TRANSPORT") != "hc" {
		core.DieFriction("wait: --wake needs the native transport (SOHO_TRANSPORT=hc)", 2, "", "wait")
	}
	if math.IsInf(timeoutMs, 0) || timeoutMs < 0 {
		core.DieFriction("wait: --wake needs a finite --timeout", 2, "", "wait")
	}
	// SOH-703: a live dispatch refusal names itself and arms nothing —
	// not even the agents without a refusal in this call — because the
	// caller fixes the brief first. No previous wake is stopped either.
	refused := false
	for _, agent := range agents {
		if record := liveRefusal(sd, agent); record != nil {
			w.line(refusedLine(agent, record))
			refused = true
		}
	}
	if refused {
		return 2
	}
	// SOH-706: an agent whose current task report is already complete needs
	// no watcher — a foreground wait settles it at once. Exclude it before
	// anything is stopped or armed; carried agents get the same check
	// below, once the stopped wakes name them.
	requested := agents
	agents = nil
	workspaceEnv := derivedWorkspaceEnv(ctx, env, cwd)
	alreadyComplete := make(map[string]bool)
	settled := make(map[string]string)
	for _, agent := range requested {
		if report, read, complete := alreadyCompleteReportRead(sd, agent, ctx, workspaceEnv); complete {
			alreadyComplete[agent] = true
			next := "run soho wait " + agent + " to settle it"
			if read {
				// SOH-1017: a named agent whose report was already read
				// keeps the already-complete line, but the next says
				// the report was read and to accept it or dispatch
				// new work, not to settle it again.
				next = "report already read: run soho accept " + agent + " or dispatch new work"
			}
			w.line(jsonjs.O("agent", agent, "status", "already-complete", "report", report, "next", next))
			continue
		}
		// SOH-814: another final state already on record does not exclude
		// the agent — the wake is armed anyway — but the caller hears it
		// once on stderr, because an --any wake can end at once on it.
		// Review F2: the warning is kept here and printed only after the
		// arm succeeded, naming only the agents the new child watches.
		if state := wakeSettledState(sd, agent, env); state != "" {
			settled[agent] = state
		}
		agents = append(agents, agent)
	}
	if len(agents) == 0 {
		w.event(jsonjs.O("wake", "not-armed", "reason", "every agent already has a complete report"))
		return 0
	}
	stateDir := wakeStateDir(ctx, env, cwd)
	svc := wakeServices(env)
	var runner transport.ChildRunner
	for _, candidate := range []any{svc.Terminal, svc.Runtime} {
		if r, ok := candidate.(transport.ChildRunner); ok {
			runner = r
			break
		}
	}
	if runner == nil {
		core.DieFriction("wait: --wake needs the native transport (SOHO_TRANSPORT=hc)", 2, "", "wait")
	}
	storage, storageErr := openWakeStorage(sd)
	if storageErr != nil {
		fmt.Fprintf(platform.Stderr, "soho: wait: wake storage unavailable (%v); wake is armed without duplicate detection for this call\n", storageErr)
	} else {
		defer storage.Close()
	}
	// The owner sidecars live outside wakes/ so the record keeps the exact
	// baseline bytes an older reader parses (SOH-814 review F1). When the
	// sidecar directory is unavailable the arm still runs and records still
	// work; only the fired carry degrades, because a record without a sidecar
	// carries nothing by the ownership rule below.
	owners, ownersErr := openWakeOwnerStorage(sd)
	if ownersErr != nil {
		fmt.Fprintf(platform.Stderr, "soho: wait: wake owner sidecars unavailable (%v); fired wakes will not be carried\n", ownersErr)
	} else {
		defer owners.Close()
	}
	caller := env.Get("HC_TERMINAL_ID")
	// The suffixed-candidate cleanup proves ownership against the wake
	// records this call starts with: stopPreviousWakes and uncoveredWakeAgents
	// drop the finished records before the arm runs, so the set is captured
	// here, once (SOH-852 review round 2, F2).
	recorded := wakeRecordedAddresses(storage, owners, caller)
	var remaining []string
	var stopped wakeStops
	if add {
		var err error
		remaining, err = uncoveredWakeAgents(svc, caller, storage, owners, agents)
		if err != nil {
			core.DieFriction("wait: --wake could not check existing wakes: "+err.Error(), 4, "", "wait")
		}
	} else {
		var err error
		stopped, err = stopPreviousWakes(svc, caller, storage, owners)
		if err != nil {
			core.DieFriction("wait: --wake could not stop previous wakes: "+err.Error(), 4, "", "wait")
		}
		remaining = agents
	}
	replaced := stopped.terminals
	if len(remaining) == 0 {
		return 0
	}
	agents = remaining
	// SOH-635: agents the replaced wakes were still watching ride along in
	// the new wake instead of losing their watcher, and SOH-814 adds the
	// pending agents of this caller's own wakes that already fired (their
	// records were read before the drop, and only when the record's owner
	// sidecar in wake-owners holds exactly the caller's address — review
	// F1). The roster filter is
	// unwatchedWakeAgents'; a carried agent with an already complete report
	// is excluded like a requested one, and the settled-state warning names
	// it like a requested one — printed only after the arm succeeded
	// (review F2). An agent already excluded above is covered by the
	// requested set here, so it is never carried or named twice.
	var carried []string
	if !add {
		for _, agent := range unwatchedWakeAgents(append(stopped.agents, stopped.fired...), requested, sd) {
			if report, read, complete := alreadyCompleteReportRead(sd, agent, ctx, workspaceEnv); complete {
				if read {
					// SOH-1017: a carried agent whose report was
					// already read is left out with no line at all;
					// the wake would fire at once on a report the
					// orchestrator already saw.
					alreadyComplete[agent] = true
					continue
				}
				alreadyComplete[agent] = true
				w.line(jsonjs.O("agent", agent, "status", "already-complete", "report", report, "next", "run soho wait "+agent+" to settle it"))
				continue
			}
			if state := wakeSettledState(sd, agent, env); state != "" {
				settled[agent] = state
			}
			carried = append(carried, agent)
		}
		agents = append(agents, carried...)
	}
	// SOH-1017: under --any a failed submission or a settled-no-report
	// agent fires at once, so when another agent stays to be watched it
	// is left out with one not-armed line instead of ending the wake;
	// blocked keeps the arm-anyway behavior. When every agent is in one
	// of those states, today's behavior stays and all are armed.
	if anyDone {
		var excluded []string
		kept := agents[:0]
		// First count, then filter: an exclusion only happens when at
		// least one agent stays.
		for _, agent := range agents {
			if state, ok := settled[agent]; ok && (state == "submit-failed" || state == "settled-no-report") {
				excluded = append(excluded, agent)
			}
		}
		if len(excluded) > 0 && len(excluded) < len(agents) {
			excludedSet := make(map[string]bool, len(excluded))
			for _, agent := range excluded {
				excludedSet[agent] = true
			}
			for _, agent := range agents {
				if excludedSet[agent] {
					next := "run soho wait " + agent
					if settled[agent] == "submit-failed" {
						next = "the last dispatch was not received: run soho dispatch " + agent + " <brief> again"
					} else {
						next = "the worker settled without a report: run soho wait " + agent + ", then dispatch again"
					}
					w.line(jsonjs.O("agent", agent, "status", "not-armed", "state", settled[agent], "next", next))
					continue
				}
				kept = append(kept, agent)
			}
			agents = kept
		}
	}
	// The default checkpoint belongs to the final watch set, including the
	// agents carried from the wakes replaced above. An explicit timeout stays
	// untouched; only the NaN default is resolved here.
	if math.IsNaN(timeoutMs) {
		timeoutMs = wakeCheckpointTimeout(agents, sd, ctx, env)
	}
	if math.IsNaN(timeoutMs) || math.IsInf(timeoutMs, 0) || timeoutMs < 0 {
		core.DieFriction("wait: --wake needs a finite --timeout", 2, "", "wait")
	}
	ms := int64(timeoutMs)
	// SOH-852: terminal names are global on Core, so a wake another
	// orchestrator armed under the same derived name must not block this one:
	// the child goes under the next free suffix when Core holds that name with
	// a live terminal that is not one of this caller's own recorded wakes.
	// The caller's own recorded live wake, a name the listing cannot place and
	// a search that ran out of fitting names answer already-armed on the last.
	name, rep := wakeChildArm(runner, svc, storage, recorded, caller, WakeName(agents), transport.ChildRun{
		Program:       platform.LauncherPath(env),
		Args:          wakeChildArgs(agents, ms, anyDone, w.format),
		Cwd:           cwd,
		NotifyCaller:  true,
		OutliveCaller: false,
		StateDir:      stateDir,
	})
	if rep.Err != nil {
		if rep.Err.Kind == transport.FailureConflict {
			w.event(jsonjs.O("wake", "already-armed", "agents", stringsAny(agents), "name", name))
			return 0
		}
		message := "wait: --wake could not start its child terminal '" + name + "': " + rep.Err.Error()
		if rep.Err.Kind == transport.FailureRunOutcomeUnknown {
			message += fmt.Sprintf("; the child may be running: check `hc get %s` before arming again", name)
		}
		core.DieFriction(message, 4, "", "wait")
	}
	if err := recordWake(storage, owners, rep.Value, caller, agents); err != nil {
		core.DieFriction(fmt.Sprintf("wait: --wake started child '%s' but could not record its agents: %v; check it before arming again", rep.Value, err), 4, "", "wait")
	}
	// SOH-814 review F2: the settled-state warnings go out only after the
	// child started and was recorded, and name only the agents this child
	// watches — the final set, requested and carried together — one line per
	// agent in first-seen order, even when the same agent was requested
	// twice (review F2.1).
	warned := make(map[string]bool, len(settled))
	for _, agent := range agents {
		if state, ok := settled[agent]; ok && !warned[agent] {
			warned[agent] = true
			wakeSettledWarning(sd, agent, state)
		}
	}
	armLine := jsonjs.O("wake", "armed", "agents", stringsAny(agents), "terminal", rep.Value, "name", name, "timeout_ms", ms, "replaced", stringsAny(replaced))
	if len(carried) > 0 {
		armLine.Set("carried", stringsAny(carried))
	}
	w.event(armLine)
	return 0
}

// openWakeStorage retains the checked directory for all record operations.
func openWakeStorage(sd string) (*os.Root, error) {
	return openWakePrivateDir(sd, "wakes")
}

// openWakeOwnerStorage retains the checked directory for the owner sidecars
// (SOH-814 review F1): the sidecar of one record lives beside it, under
// <state>/wake-owners/<terminal>, so the record itself keeps the exact
// baseline bytes and an older binary never reads the owner.
func openWakeOwnerStorage(sd string) (*os.Root, error) {
	return openWakePrivateDir(sd, "wake-owners")
}

// openWakePrivateDir opens one private wake directory with the checks wakes/
// and wake-owners/ share: created 0700, private to the caller, a plain
// directory whose identity is proved again after the open, so a swapped or
// linked directory is refused before any record operation runs on it.
func openWakePrivateDir(sd, name string) (*os.Root, error) {
	path := filepath.Join(sd, name)
	if err := os.Mkdir(path, 0700); err != nil && !os.IsExist(err) {
		return nil, err
	}
	if err := core.CheckPrivateStateDirectory(path, name); err != nil {
		return nil, err
	}
	before, err := os.Lstat(path)
	if err != nil || !before.IsDir() || before.Mode()&os.ModeSymlink != 0 {
		return nil, fmt.Errorf("wake directory changed")
	}
	root, err := os.OpenRoot(path)
	if err != nil {
		return nil, err
	}
	opened, err := root.Stat(".")
	if err != nil || !os.SameFile(before, opened) {
		_ = root.Close()
		return nil, fmt.Errorf("wake directory changed")
	}
	if err := core.CheckPrivateStateDirectoryInfo(path, name, opened); err != nil {
		_ = root.Close()
		return nil, err
	}
	return root, nil
}

// openWakePrivateDirReadOnly opens an existing private wake directory without
// creating it. The stop hook uses this path so a missing wake store is just an
// empty set of records, never a directory-creation side effect.
func openWakePrivateDirReadOnly(sd, name string) (*os.Root, error) {
	path := filepath.Join(sd, name)
	if err := core.CheckPrivateStateDirectory(path, name); err != nil {
		return nil, err
	}
	before, err := os.Lstat(path)
	if err != nil || !before.IsDir() || before.Mode()&os.ModeSymlink != 0 {
		return nil, fmt.Errorf("wake directory changed")
	}
	root, err := os.OpenRoot(path)
	if err != nil {
		return nil, err
	}
	opened, err := root.Stat(".")
	if err != nil || !os.SameFile(before, opened) {
		_ = root.Close()
		return nil, fmt.Errorf("wake directory changed")
	}
	if err := core.CheckPrivateStateDirectoryInfo(path, name, opened); err != nil {
		_ = root.Close()
		return nil, err
	}
	return root, nil
}

// wakeSnapshot is the live part of one successful Core listing: every live
// terminal address, and the subset Core reports as a child of this caller.
// No terminal is ever selected by name; recorded wakes are matched against
// this snapshot.
type wakeSnapshot struct {
	live     map[string]bool
	children map[string]bool
}

func liveWakeSnapshot(svc transport.Services, caller string) (wakeSnapshot, error) {
	return liveWakeSnapshotContext(context.Background(), svc, caller)
}

func liveWakeSnapshotContext(ctx context.Context, svc transport.Services, caller string) (wakeSnapshot, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	rep := svc.Runtime.List(ctx, transport.Scope{All: true}, transport.Call{})
	if rep.Err != nil {
		return wakeSnapshot{}, rep.Err
	}
	if !rep.Valid {
		return wakeSnapshot{}, fmt.Errorf("terminal listing is invalid")
	}
	snapshot := wakeSnapshot{live: make(map[string]bool), children: make(map[string]bool)}
	for _, term := range rep.Value {
		if term.NativeState == "live" {
			snapshot.live[term.Target.ID] = true
			if term.ParentKnown && term.Parent == caller {
				snapshot.children[term.Target.ID] = true
			}
		}
	}
	return snapshot, nil
}

// LiveWakeAgents returns the agents covered by this caller's recorded wake
// whose terminal is live and parented by the caller. It is read-only: it opens
// the existing record stores without creating them, never prunes a record or
// sidecar, and makes exactly one Core listing through liveWakeSnapshot.
func LiveWakeAgents(svc transport.Services, caller, stateDir string) (map[string]bool, error) {
	return LiveWakeAgentsContext(context.Background(), svc, caller, stateDir)
}

func LiveWakeAgentsContext(ctx context.Context, svc transport.Services, caller, stateDir string) (map[string]bool, error) {
	snapshot, err := liveWakeSnapshotContext(ctx, svc, caller)
	if err != nil {
		return nil, err
	}
	covered := make(map[string]bool)
	dir, err := openWakePrivateDirReadOnly(stateDir, "wakes")
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return covered, nil
		}
		return nil, err
	}
	defer func() { _ = dir.Close() }()
	owners, err := openWakePrivateDirReadOnly(stateDir, "wake-owners")
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return covered, nil
		}
		return nil, err
	}
	defer func() { _ = owners.Close() }()
	for name := range wakeRecordedAddresses(dir, owners, caller) {
		if !snapshot.live[name] || !snapshot.children[name] {
			continue
		}
		info, statErr := dir.Lstat(name)
		if statErr != nil {
			return nil, statErr
		}
		if !info.Mode().IsRegular() {
			continue
		}
		for _, agent := range wakeRecordedAgents(dir, name, info) {
			covered[agent] = true
		}
	}
	return covered, nil
}

// uncoveredWakeAgents reconciles records only after a successful live listing.
func uncoveredWakeAgents(svc transport.Services, caller string, dir, owners *os.Root, agents []string) ([]string, error) {
	snapshot, err := liveWakeSnapshot(svc, caller)
	if err != nil {
		return nil, err
	}
	if dir == nil {
		return agents, nil
	}
	pruneOrphanWakeOwnerSidecars(dir, owners)
	f, err := dir.Open(".")
	if err != nil {
		return nil, err
	}
	entries, err := f.ReadDir(-1)
	_ = f.Close()
	if err != nil {
		return nil, err
	}
	covered := make(map[string]string)
	for _, entry := range entries {
		name := entry.Name()
		if !validWakeAddress(name) {
			return nil, fmt.Errorf("invalid wake record %q", name)
		}
		if !snapshot.live[name] {
			if err := dir.Remove(name); err != nil {
				return nil, err
			}
			removeWakeOwnerSidecar(owners, name)
			continue
		}
		if !snapshot.children[name] {
			continue
		}
		info, err := dir.Lstat(name)
		if err != nil {
			return nil, err
		}
		if !info.Mode().IsRegular() {
			return nil, fmt.Errorf("invalid wake record %q", name)
		}
		file, err := dir.Open(name)
		if err != nil {
			return nil, err
		}
		opened, statErr := file.Stat()
		if statErr != nil || !os.SameFile(info, opened) {
			_ = file.Close()
			return nil, fmt.Errorf("wake record %q changed", name)
		}
		data, err := io.ReadAll(file)
		_ = file.Close()
		if err != nil {
			return nil, err
		}
		for _, agent := range strings.Split(strings.TrimSuffix(string(data), "\n"), "\n") {
			if agent != "" {
				if _, exists := covered[agent]; !exists {
					covered[agent] = name
				}
			}
		}
	}
	remaining := make([]string, 0, len(agents))
	for _, agent := range agents {
		if terminal, ok := covered[agent]; ok {
			fmt.Fprintf(platform.Stderr, "soho: wait: a wake for '%s' is already armed (%s); not arming another for it\n", agent, terminal)
		} else {
			remaining = append(remaining, agent)
		}
	}
	return remaining, nil
}

// wakeStops is what a plain --wake stopped on this caller: the addresses
// for the arming line and the agents those wakes recorded, in record order.
// fired holds the agents the records Core no longer reports live named for
// this caller — those wakes already fired, so no terminal was stopped for
// them and their records are only dropped — which the new arm carries
// exactly like the live ones (SOH-814). Ownership of a fired record is proved
// by its sidecar, never by the record bytes, which stay in the baseline
// format. The live agents come first, each group in record order.
type wakeStops struct {
	terminals []string
	agents    []string
	fired     []string
}

// stopPreviousWakes closes every wake recorded in this state dir that Core
// still reports live and parented by the caller. The kill and the remove go
// through the transport's Close, never a shell, and no terminal is chosen by
// name. A recorded wake Core no longer reports live has already fired: its
// record is read for its agents first (SOH-814 — the new arm carries the
// still-pending ones like a live wake's) and then dropped with its owner
// sidecar; review F1 gates the carry on the sidecar, not the record: only a
// record whose sidecar in wake-owners holds exactly this caller's address and
// a newline contributes agents, a record without a sidecar (an older
// binary's) or with another caller's contributes none, and every such record
// is still removed, exactly as the baseline removed it. A live wake of
// another parent, or a live child of the caller that is not recorded here, is
// left completely alone — its record and sidecar alike. Every record read is
// of a regular file through the confined root (an unreadable one, or any
// other kind of entry, is dropped as before and contributes none); no worker
// status is ever probed here.
func stopPreviousWakes(svc transport.Services, caller string, dir, owners *os.Root) (wakeStops, error) {
	snapshot, err := liveWakeSnapshot(svc, caller)
	if err != nil {
		return wakeStops{}, err
	}
	stopped := wakeStops{terminals: []string{}, agents: []string{}, fired: []string{}}
	if dir == nil {
		return stopped, nil
	}
	pruneOrphanWakeOwnerSidecars(dir, owners)
	f, err := dir.Open(".")
	if err != nil {
		return wakeStops{}, err
	}
	entries, err := f.ReadDir(-1)
	_ = f.Close()
	if err != nil {
		return wakeStops{}, err
	}
	for _, entry := range entries {
		name := entry.Name()
		if !validWakeAddress(name) {
			return wakeStops{}, fmt.Errorf("invalid wake record %q", name)
		}
		if !snapshot.live[name] {
			// SOH-814: read the fired wake's agents before the record goes, so
			// the new arm carries its still-pending agents. Review F1: the
			// carry is gated on the owner sidecar, not on the record bytes —
			// only a record whose sidecar holds exactly this caller's address
			// contributes; a record without a sidecar (an older binary's) or
			// with another caller's contributes none and is still dropped, as
			// the baseline dropped it. Only a regular file is read (the same
			// bound as the live path); a symlink, directory or unreadable
			// record contributes none.
			// The sidecar is checked first, so another caller's record is
			// never opened (review round 3 F1).
			if wakeOwnerSidecarMatches(owners, name, caller) {
				if info, statErr := dir.Lstat(name); statErr == nil && info.Mode().IsRegular() {
					stopped.fired = append(stopped.fired, wakeRecordedAgents(dir, name, info)...)
				}
			}
			if err := dir.Remove(name); err != nil {
				return wakeStops{}, err
			}
			removeWakeOwnerSidecar(owners, name)
			continue
		}
		if !snapshot.children[name] {
			continue
		}
		info, err := dir.Lstat(name)
		if err != nil {
			return wakeStops{}, err
		}
		if !info.Mode().IsRegular() {
			return wakeStops{}, fmt.Errorf("invalid wake record %q", name)
		}
		recordAgents := wakeRecordedAgents(dir, name, info)
		if rep := svc.Runtime.Close(context.Background(), transport.Target{ID: name}, transport.Call{}); rep.Err != nil {
			return wakeStops{}, fmt.Errorf("could not close wake %s: %w", name, rep.Err)
		}
		if err := dir.Remove(name); err != nil {
			return wakeStops{}, err
		}
		removeWakeOwnerSidecar(owners, name)
		stopped.terminals = append(stopped.terminals, name)
		stopped.agents = append(stopped.agents, recordAgents...)
	}
	return stopped, nil
}

func validWakeAddress(terminal string) bool {
	return terminal != "" && terminal != "." && terminal != ".." && !strings.ContainsAny(terminal, "/\\\x00\r\n")
}

// StopCallerWakes is the wake-closing step of a handoff: it closes every
// wake recorded in the state dir that Core still reports live and parented
// by the caller — exactly what stopPreviousWakes does for a plain --wake,
// with the same transport-only Close, the same record removal and the same
// hands-off rule for wakes of another parent or for unrecorded children. It
// returns the stopped wakes' addresses and the agents their records named,
// in record order. When it fails partway through, the terminals and agents
// stopped so far are returned with the error.
func StopCallerWakes(svc transport.Services, caller, stateDir string) (terminals, agents []string, err error) {
	root, err := openWakeStorage(stateDir)
	if err != nil {
		return nil, nil, err
	}
	defer func() { _ = root.Close() }()
	// Best effort: a handoff that cannot open the sidecar directory still
	// closes the wakes exactly as the baseline did; the orphaned sidecars
	// are pruned at the next arm.
	owners, _ := openWakeOwnerStorage(stateDir)
	if owners != nil {
		defer func() { _ = owners.Close() }()
	}
	stopped, err := stopPreviousWakes(svc, caller, root, owners)
	return stopped.terminals, stopped.agents, err
}

// recordWake writes the record of one armed wake under the child's terminal
// address: the baseline bytes, one agent per line and nothing else, so an
// older binary reads them as the agents they are (SOH-814 review F1). The
// arming caller's address goes to the record's sidecar under wake-owners/
// instead — written when the record is written, removed whenever the record
// is removed — and a fired record is read for the carry only when that
// sidecar holds exactly the caller's address and a newline. A caller address
// that is not a valid wake address (no HC_TERMINAL_ID) writes no sidecar:
// an unowned record contributes no agents on the fired path, exactly like an
// older binary's record, and the live path proves ownership by the caller's
// live children, not by the sidecar.
func recordWake(dir, owners *os.Root, terminal, caller string, agents []string) error {
	if !validWakeAddress(terminal) {
		return fmt.Errorf("invalid terminal address %q", terminal)
	}
	for _, agent := range agents {
		if strings.ContainsAny(agent, "\x00\r\n") {
			return fmt.Errorf("invalid agent name")
		}
	}
	if dir == nil {
		return nil
	}
	f, err := dir.OpenFile(terminal, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	_, writeErr := f.WriteString(strings.Join(agents, "\n") + "\n")
	closeErr := f.Close()
	if writeErr != nil {
		return writeErr
	}
	if closeErr != nil {
		return closeErr
	}
	if owners == nil || !validWakeAddress(caller) {
		return nil
	}
	if err := writeWakeOwnerSidecar(owners, terminal, caller); err != nil {
		return fmt.Errorf("wake owner sidecar: %w", err)
	}
	return nil
}

// writeWakeOwnerSidecar writes one owner sidecar: the arming caller's
// terminal address and a newline, nothing else, private like the records.
func writeWakeOwnerSidecar(owners *os.Root, terminal, caller string) error {
	f, err := owners.OpenFile(terminal, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	_, writeErr := f.WriteString(caller + "\n")
	closeErr := f.Close()
	if writeErr != nil {
		return writeErr
	}
	return closeErr
}

// wakeOwnerSidecarMatches reports whether one record's owner sidecar proves
// the record was armed by caller: the sidecar must be a regular file inside
// the confined owners root whose whole content is exactly the caller's
// terminal address and a newline. A missing, unreadable or different
// sidecar — an older binary's record, another caller's record, a hostile
// variant with extra text, spaces or a second line — matches nothing, and a
// symlink is never followed. The read is bounded: the sidecar can only match
// when it holds at most the caller's address plus the newline, so reading
// one byte past that proves any longer content wrong without reading it all.
func wakeOwnerSidecarMatches(owners *os.Root, name, caller string) bool {
	if owners == nil || !validWakeAddress(caller) {
		return false
	}
	want := caller + "\n"
	info, err := owners.Lstat(name)
	if err != nil || !info.Mode().IsRegular() {
		return false
	}
	file, err := owners.Open(name)
	if err != nil {
		return false
	}
	opened, statErr := file.Stat()
	if statErr != nil || !os.SameFile(info, opened) {
		_ = file.Close()
		return false
	}
	data, readErr := io.ReadAll(io.LimitReader(file, int64(len(want)+1)))
	_ = file.Close()
	if readErr != nil {
		return false
	}
	return string(data) == want
}

// removeWakeOwnerSidecar drops one record's sidecar after the record goes:
// the sidecar's lifetime is its record's. Best effort — a sidecar left behind
// without its record carries nothing (the carry reads the record first) and
// the next arm prunes it.
func removeWakeOwnerSidecar(owners *os.Root, name string) {
	if owners == nil || !validWakeAddress(name) {
		return
	}
	_ = owners.Remove(name)
}

// pruneOrphanWakeOwnerSidecars removes the sidecars whose record is gone:
// the arm is the next chance an older binary's dropped record or a manually
// removed one leaves its sidecar behind. A sidecar whose record exists —
// this caller's or another's — is never touched, and a sidecar the listing
// cannot place is kept rather than guessed.
func pruneOrphanWakeOwnerSidecars(records, owners *os.Root) {
	if records == nil || owners == nil {
		return
	}
	f, err := owners.Open(".")
	if err != nil {
		return
	}
	entries, err := f.ReadDir(-1)
	_ = f.Close()
	if err != nil {
		return
	}
	for _, entry := range entries {
		name := entry.Name()
		if !validWakeAddress(name) {
			continue
		}
		if _, err := records.Lstat(name); err == nil || !errors.Is(err, os.ErrNotExist) {
			continue
		}
		_ = owners.Remove(name)
	}
}

// stringsAny is the JSON array of the agents, in the order they were given.
func stringsAny(values []string) []any {
	out := make([]any, len(values))
	for i, v := range values {
		out[i] = v
	}
	return out
}

// wakeStateDir is the state root the armed child must resolve: the caller's
// own resolved root (`core.StateRootPath`, so a relative SOHO_STATE_DIR is
// joined to the project root and `SOHO_DIR` keeps its precedence) when the
// caller's environment sets SOHO_STATE_DIR or SOHO_DIR, and "" otherwise,
// where the child resolves the project's `state_dir` or the default from its
// own cwd, the caller's. The child receives the root as SOHO_STATE_DIR; no
// other SOHO_* variable of the caller is forwarded. A root that is not
// absolute or holds NUL, CR or LF exits 2 before any terminal starts.
func wakeStateDir(ctx *core.Config, env platform.Env, cwd string) string {
	if env.Get("SOHO_STATE_DIR") == "" && env.Get("SOHO_DIR") == "" {
		return ""
	}
	root := core.StateRootPath(ctx, env, cwd)
	if strings.ContainsAny(root, "\x00\r\n") || !filepath.IsAbs(root) {
		core.DieFriction("wait: --wake cannot forward the state root as SOHO_STATE_DIR: it must be an absolute path without NUL, CR or LF", 2, "", "wait")
	}
	return root
}

// armWakeSignals is the observe child's signal handler. On Unix, a SIGHUP,
// SIGINT or SIGTERM prints one interrupted line with the rearm command and
// exits with 128 plus the signal number, so an orchestrator that killed the
// child learns which agents lost their watch. The names in that line are the
// validated agents this wait was given; nothing Core printed is echoed.
// Windows keeps today's behavior: no handler is installed. The returned
// function removes the handler when a wait returns without a signal.
//
// SOH-769: the interrupted line is a structural wake line and goes through
// w.event, so it keeps its bytes in both formats.
func armWakeSignals(agents []string, timeoutMs int64, anyDone bool, w waitWriter) func() {
	noop := func() {}
	if runtime.GOOS == "windows" {
		return noop
	}
	ch := make(chan os.Signal, 1)
	done := make(chan struct{})
	signal.Notify(ch, syscall.SIGHUP, syscall.SIGINT, syscall.SIGTERM)
	go func() {
		select {
		case <-done:
		case sig := <-ch:
			signal.Stop(ch)
			w.event(jsonjs.O("wake", "interrupted", "signal", wakeSignalName(sig), "agents", stringsAny(agents), "rearm", wakeRearmCommand(agents, timeoutMs, anyDone, w.format)))
			code := 128
			if number, ok := sig.(syscall.Signal); ok {
				code += int(number)
			}
			os.Exit(code)
		}
	}()
	return func() {
		close(done)
		signal.Stop(ch)
	}
}

func wakeSignalName(sig os.Signal) string {
	switch sig {
	case syscall.SIGHUP:
		return "SIGHUP"
	case syscall.SIGINT:
		return "SIGINT"
	case syscall.SIGTERM:
		return "SIGTERM"
	}
	return sig.String()
}

// wakeRearmCommand is the form an orchestrator copies back: the same wake
// flags the child was started with, including --any only when it was asked
// and --format only when the caller was given one (SOH-799), so the rearm
// prints in the same format the interrupted watch used; an unnamed format
// adds nothing, matching wakeChildArgs.
func wakeRearmCommand(agents []string, timeoutMs int64, anyDone bool, format string) string {
	args := append([]string{"soho", "wait"}, agents...)
	args = append(args, "--wake")
	if anyDone {
		args = append(args, "--any")
	}
	args = append(args, "--timeout", strconv.FormatInt(timeoutMs, 10))
	if format != "" {
		args = append(args, "--format", format)
	}
	return strings.Join(args, " ")
}

// wakeRecordedAgents reads the agents named in one wake record through the
// confined root. It is deliberately lenient: an open, stat, identity or read
// failure means the membership is unknown, contributes no agents and never
// blocks the replacement of a record already proved to be this caller's.
// The record keeps the baseline format — one agent per line, nothing else —
// so every line is an agent (SOH-814 review F1); ownership is proved by the
// record's sidecar, never by the record bytes.
func wakeRecordedAgents(dir *os.Root, name string, info os.FileInfo) []string {
	file, err := dir.Open(name)
	if err != nil {
		return nil
	}
	opened, statErr := file.Stat()
	if statErr != nil || !os.SameFile(info, opened) {
		_ = file.Close()
		return nil
	}
	data, readErr := io.ReadAll(file)
	_ = file.Close()
	if readErr != nil {
		return nil
	}
	agents := []string{}
	for _, agent := range strings.Split(strings.TrimSuffix(string(data), "\n"), "\n") {
		if agent != "" {
			agents = append(agents, agent)
		}
	}
	return agents
}

// wakeSettledState names the final state the agent's current task already
// reached before a wake arms it, or "" when no final state is on record:
// the blocked marker wait leaves behind, a failed submission (the marker
// submitFailureState reads — a well-formed not-received marker and its
// malformed "unknown" twin are both a failed submission here), or the
// settled-no-report case SettledWithoutReport answers from its settled-at
// marker. The order is the one above. Only the settled-at case can read a
// terminal state, and only when that marker is on disk; the other two checks
// read the state dir alone.
func wakeSettledState(sd, agent string, env platform.Env) string {
	if _, ok := readWaitFile(sd, agent, "blocked"); ok {
		return "blocked"
	}
	if submitFailureState(sd, agent, nil) != "" {
		return "submit-failed"
	}
	if SettledWithoutReport(sd, agent, env) {
		return "settled-no-report"
	}
	return ""
}

// wakeSettledWarning is the one stderr line SOH-814 prints for an armed
// agent whose current task already reached another final state: the agent is
// armed anyway (warn, never exclude), and the line says why an --any wake
// can end at once on it. A blocked agent inside its auto-block countdown
// says nothing, and one already announced says the wake ends when its
// screen changes instead of ending at once.
func wakeSettledWarning(sd, agent, state string) {
	if state == "blocked" {
		if autoBlockUntilActive(sd, agent, platform.Now().Unix()) {
			return
		}
		if blockedAnnouncedPresent(sd, agent) {
			fmt.Fprintf(platform.Stderr, "soho: wait: agent '%s' was already announced as blocked; arming it anyway, and the wake ends when its screen changes\n", agent)
			return
		}
	}
	fmt.Fprintf(platform.Stderr, "soho: wait: agent '%s' already reached a final state (%s); arming it anyway, and an --any wake can end at once on it\n", agent, state)
}

// AlreadyCompleteReport names the agent's current task report when that
// report is already complete. After the collaboration and failed-submission
// checks below, a report a settle already read (report_read.go: the
// settle mark names the present report with its present identity, or an
// acceptance record names its path) is complete whatever its titles
// hold; for a report nobody read, the tests stay the same a foreground
// wait uses to settle one (report_complete.go): the recorded-role final
// shape (reportCompleteForTask) or the atomic completion marker with its
// shape where the role declares one (atomicReportFinished). A missing,
// unreadable, empty, .part or still-partial report is never complete.
// The precedence mirrors the foreground wait: an active collaboration on
// the agent's roster pane (readCollaboration) and a failed submission
// (submitFailureState) both come before the report tests, so a stale
// complete report in either state is never already-complete.
func AlreadyCompleteReport(sd, agent string, ctx *core.Config, workspaceEnv func() platform.Env, active ...func(string) bool) (string, bool) {
	report, _, complete := alreadyCompleteReportRead(sd, agent, ctx, workspaceEnv, active...)
	return report, complete
}

// alreadyCompleteReportRead is AlreadyCompleteReport with the read
// distinction the wake keeps: read is true only when the settle mark or
// an acceptance record proves this report was read, not when the final
// form alone makes it complete.
func alreadyCompleteReportRead(sd, agent string, ctx *core.Config, workspaceEnv func() platform.Env, active ...func(string) bool) (string, bool, bool) {
	if alreadyCompleteCollaboration(sd, agent, ctx, workspaceEnv, active...) {
		return "", false, false
	}
	if submitFailureState(sd, agent, nil) != "" {
		return "", false, false
	}
	report := currentReportForComplete(sd, agent, ctx, workspaceEnv)
	if report == "" || strings.HasSuffix(report, ".part") {
		return "", false, false
	}
	if reportAlreadyRead(sd, agent, report) {
		return report, true, true
	}
	if reportCompleteForTask(sd, agent, report) || atomicReportFinished(sd, agent, report) {
		return report, false, true
	}
	return "", false, false
}

// currentReportForComplete resolves the agent's present report the way a
// settle finds it: the pointer, the protected mirror when a scratch
// report is gone, and the renamed form. The workspace for the mirror
// check comes from the derived workspace env the wake and the Stop hook
// already resolved; without one the mirror check cannot place the
// scratch report and the pointer stands.
func currentReportForComplete(sd, agent string, ctx *core.Config, workspaceEnv func() platform.Env) string {
	report := core.FollowReportPointer(sd, agent, core.LastReport(sd, agent))
	if report == "" {
		return ""
	}
	env := workspaceEnv()
	// The session for the mirror check is the state dir's last element
	// (settledWorkspaceID, as the settle paths do): no transport call
	// and no HERDR_* read here.
	session := func() string { return settledWorkspaceID(sd) }
	report = observeReportSession(sd, agent, report, session)
	return ResolveRenamedReport(sd, agent, report, env)
}

// alreadyCompleteReport keeps the package-local name used by the wake paths;
// the exported form is the read-only entry point for the Stop hook.
func alreadyCompleteReport(sd, agent string, ctx *core.Config, workspaceEnv func() platform.Env) (string, bool) {
	report, _, complete := alreadyCompleteReportRead(sd, agent, ctx, workspaceEnv)
	return report, complete
}

// unwatchedWakeAgents names the recorded agents of stopped wakes that the
// new wake does not cover and that the current roster still accepts (the
// same RosterLine lookup CmdWait uses to accept a name): the carry-over set
// of SOH-635. Record order is kept and a name repeated across records
// counts once. It probes no status; the caller applies the
// already-complete check to each name itself.
func unwatchedWakeAgents(recorded, armed []string, sd string) []string {
	covered := make(map[string]bool, len(armed))
	for _, agent := range armed {
		covered[agent] = true
	}
	seen := make(map[string]bool)
	unwatched := []string{}
	for _, agent := range recorded {
		if covered[agent] || seen[agent] || core.RosterLine(sd, agent) == "" {
			continue
		}
		seen[agent] = true
		unwatched = append(unwatched, agent)
	}
	return unwatched
}

// wakeChildArm starts the wake child under the derived name and returns the
// name it landed on with the run's reply (SOH-852). The derived name keeps
// its baseline removal step; a suffixed candidate gets one only when the
// conflict listing proves it is the caller's own finished recorded child
// (SOH-852 review round 2): another caller's suffixed terminal is never
// fetched by name, and an unrecorded child of the caller is never removed.
// A failed removal changes nothing. When Core answers name_taken and reports
// the name held by a live terminal that is not one of the caller's own
// recorded wakes, the run moves to the next free suffix and tries again,
// never touching the other terminal. One listing serves each conflict: it
// places the name and proves the next candidate's removal. The search ends
// when a candidate stops satisfying the native terminal name rule; the
// caller's own recorded live wake, a name the listing cannot place and that
// exhausted search keep the baseline answer: the conflict is returned as it
// is and reported as already-armed with the last name tried.
func wakeChildArm(runner transport.ChildRunner, svc transport.Services, dir *os.Root, recorded map[string]bool, caller, base string, run transport.ChildRun) (string, transport.Reply[string]) {
	runCtx := context.Background()
	name := base
	for try := 0; ; try++ {
		if try == 0 {
			_ = runner.RemoveFinishedChild(runCtx, name, transport.Call{})
		}
		run.Name = name
		rep := runner.RunChild(runCtx, run, transport.Call{})
		if rep.Err == nil || rep.Err.Kind != transport.FailureConflict {
			return name, rep
		}
		next, ok := wakeNameAt(base, try+1)
		if !ok {
			return name, rep
		}
		terms, listed := wakeAllTerminals(svc)
		if !listed || !wakeNameHeldByOther(terms, dir, caller, name) {
			return name, rep
		}
		// The machine-wide listing drops the finished records, so the next
		// candidate's proof reads the session listing — the one that still
		// names them — and only when the caller started the call with
		// records to prove against: no record, no possible removal, no
		// listing (SOH-852 review round 2).
		if len(recorded) > 0 {
			if sessionTerms, sessionListed := wakeSessionTerminals(svc); sessionListed &&
				wakeNameFinishedOwnRecorded(sessionTerms, caller, next, recorded) {
				_ = runner.RemoveFinishedChild(runCtx, next, transport.Call{})
			}
		}
		name = next
	}
}

// wakeAllTerminals reads the full Core listing once. A failed or invalid
// listing proves nothing and answers false: the run then keeps the baseline
// name_taken answer exactly as before.
func wakeAllTerminals(svc transport.Services) ([]transport.Terminal, bool) {
	rep := svc.Runtime.List(context.Background(), transport.Scope{All: true}, transport.Call{})
	if rep.Err != nil || !rep.Valid {
		return nil, false
	}
	return rep.Value, true
}

// wakeSessionTerminals reads the caller session's Core listing: the listing
// that still names the finished records the machine-wide one drops. A failed
// or invalid listing proves nothing and answers false.
func wakeSessionTerminals(svc transport.Services) ([]transport.Terminal, bool) {
	rep := svc.Runtime.List(context.Background(), transport.Scope{}, transport.Call{})
	if rep.Err != nil || !rep.Valid {
		return nil, false
	}
	return rep.Value, true
}

// wakeRecordedAddresses names the addresses of the caller's wake records —
// the regular files of the wakes directory — as the call starts it, before
// stopPreviousWakes or uncoveredWakeAgents drop the finished ones. An
// unavailable store answers the empty set: no record is proved, so no
// suffixed candidate is ever cleaned from it.
func wakeRecordedAddresses(dir, owners *os.Root, caller string) map[string]bool {
	recorded := map[string]bool{}
	if dir == nil {
		return recorded
	}
	f, err := dir.Open(".")
	if err != nil {
		return recorded
	}
	entries, err := f.ReadDir(-1)
	_ = f.Close()
	if err != nil {
		return recorded
	}
	for _, entry := range entries {
		name := entry.Name()
		if !validWakeAddress(name) {
			continue
		}
		// A record proves ownership only with its owner sidecar holding
		// exactly the caller's address (review round 3, F1): a stale record
		// whose address Core reused for another caller's terminal, or one
		// without a sidecar, proves nothing.
		if info, statErr := dir.Lstat(name); statErr == nil && info.Mode().IsRegular() && wakeOwnerSidecarMatches(owners, name, caller) {
			recorded[name] = true
		}
	}
	return recorded
}

// wakeNameAt is the (try+1)-th name of the wake child's name search: the
// derived name itself for try 0, then `<name>-2`, `<name>-3`, … — the same
// next-free-suffix rule the worker spawn collision path uses. It reports
// false once a candidate stops satisfying the native terminal name rule —
// the suffix no longer fits the name limit — and the caller then answers
// name_taken as already-armed with the last name it tried. The search has
// no fixed count of candidates: it walks the suffixes until one fits.
func wakeNameAt(base string, try int) (string, bool) {
	if try == 0 {
		return base, transport.ValidTerminalName(base)
	}
	// The terminal name limit ends the walk; this check only keeps the
	// index from wrapping (review round 2 F3, round 3 F2: no finite cap).
	if try < 0 || try >= math.MaxInt-1 {
		return "", false
	}
	name := fmt.Sprintf("%s-%d", base, try+1)
	if !transport.ValidTerminalName(name) {
		return "", false
	}
	return name, true
}

// wakeNameFinishedOwnRecorded reports whether the session listing shows a
// finished terminal of this name whose parent is the caller and whose
// address is one of the caller's wake records as the call started it
// (recorded). Without a record naming it nothing is proved and it answers
// false, so neither the name fetch nor the removal ever reaches another
// caller's terminal or an unrecorded child (SOH-852 review round 2, F1 and
// F2).
func wakeNameFinishedOwnRecorded(terms []transport.Terminal, caller, name string, recorded map[string]bool) bool {
	for _, term := range terms {
		if term.Name != name || term.NativeState == "live" {
			continue
		}
		return term.ParentKnown && term.Parent == caller && recorded[term.Target.ID]
	}
	return false
}

// wakeNameHeldByOther reports whether the name is held by a live terminal
// that is not one of the caller's own recorded wakes (SOH-852): the live
// listing must name a terminal of that name whose address is not this caller's
// wake record of a terminal Core reports live and parented by the caller.
// Ownership comes from the caller's own records and its own live children,
// never from the name. A listing that fails, or a name it does not report
// live, proves nothing and answers false, so the run keeps answering
// name_taken as already-armed exactly as before; with the record store
// unavailable no ownership can be proved — the records are the only proof —
// so the live holder reads as another's and the run takes the next suffix
// (review F3). The terms come from the caller's one listing per conflict: it
// never stops, reads or writes the other caller's terminal.
func wakeNameHeldByOther(terms []transport.Terminal, dir *os.Root, caller, name string) bool {
	address, own := "", false
	for _, term := range terms {
		if term.Name != name || term.NativeState != "live" {
			continue
		}
		address = term.Target.ID
		own = term.ParentKnown && term.Parent == caller
		break
	}
	if address == "" {
		return false
	}
	if !own || !validWakeAddress(address) {
		return true
	}
	if dir == nil {
		// No records can be read, so no ownership can be proved: the live
		// holder is not treated as the caller's own and the run moves to
		// the next suffix instead of answering already-armed.
		return true
	}
	info, err := dir.Lstat(address)
	return err != nil || !info.Mode().IsRegular()
}

// alreadyCompleteCollaboration keeps the Stop hook's active-collaboration
// check optional: a caller-supplied check can use its bounded context, while
// the ordinary path retains the original readCollaboration behavior.
func alreadyCompleteCollaboration(sd, agent string, ctx *core.Config, workspaceEnv func() platform.Env, active ...func(string) bool) bool {
	if len(active) > 0 {
		return active[0](field(strings.Split(core.RosterLine(sd, agent), "\t"), 1))
	}
	_, ok := readCollaboration(sd, field(strings.Split(core.RosterLine(sd, agent), "\t"), 1), ctx, workspaceEnv, "", nil)
	return ok
}
