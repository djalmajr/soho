package cli

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/kinds"
	"github.com/djalmajr/soho/internal/launchprofile"
	"github.com/djalmajr/soho/internal/ompevents"
	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/spawn"
	"github.com/djalmajr/soho/internal/text"
	"github.com/djalmajr/soho/internal/transcript"
	"github.com/djalmajr/soho/internal/transport"
)

// loadOMPEventLaunch reads the private binding with the strict bounded reader.
func loadOMPEventLaunch(sd, agent string) (ompevents.LaunchState, bool) {
	return ompevents.ReadLaunchState(context.Background(), sd, agent)
}

// ompEventBinding carries the one binding resolution and the live identity an
// event proof is pinned to. Resolving once prevents a replaced binding from
// being read differently by the expectation and the proof.
type ompEventBinding struct {
	state    ompevents.LaunchState
	exp      ompevents.Expectation
	identity ompDispatchIdentity
	source   string
}

// ompeventExpectationCtx binds evidence to the live pane, the announced Herdr
// OMP journal session and the private launch binding from one bounded read.
// A changed workspace, pane, terminal, session source or generation cannot
// inherit evidence from the worker that was there before.
func ompeventExpectationCtx(svc transport.Services, sd, agent, pane string, ctx context.Context, call transport.Call) (ompEventBinding, bool) {
	var b ompEventBinding
	state, ok := ompevents.ReadLaunchState(ctx, sd, agent)
	if !ok {
		return b, false
	}
	identity, source := readOMPIdentityCtx(svc, pane, ctx, call)
	session := ompevents.SessionFromJournal(identity.Session.Path)
	if identity.Name != agent || identity.Kind != "omp" || identity.Pane != pane ||
		identity.Workspace != filepath.Base(sd) || identity.Terminal == "" ||
		identity.Session.Kind != "path" || session == "" || source != "herdr:omp" {
		return b, false
	}
	return ompEventBinding{
		state:    state,
		identity: identity,
		source:   source,
		exp: ompevents.Expectation{
			Name:       agent,
			Pane:       pane,
			Terminal:   identity.Terminal,
			Session:    session,
			Generation: state.Generation,
		},
	}, true
}

func ompeventExpectation(svc transport.Services, sd, agent, pane string, ceiling *dispatchWaitBudget) (ompEventBinding, bool) {
	call, ok := dispatchObservationCall(ceiling)
	if !ok {
		return ompEventBinding{}, false
	}
	ctx, cancel := context.WithTimeout(context.Background(), call.Timeout)
	defer cancel()
	return ompeventExpectationCtx(svc, sd, agent, pane, ctx, call)
}

// armOMPEventArrival pins the pre-send roster row, live identity and event-file
// baseline before a cold OMP brief is sent. digest must be the SHA-256 of the
// exact text handed to Runtime.Send, not of the brief path. The proof accepts
// only an input with that digest in the pinned generation and a completed
// native turn, then rechecks the live identity and roster row inside the same
// deadline before it can confirm arrival.
func armOMPEventArrival(svc transport.Services, sd, agent, pane, row, text string, ceiling *dispatchWaitBudget) (func() bool, func()) {
	b, ok := ompeventExpectation(svc, sd, agent, pane, ceiling)
	if !ok {
		return nil, func() {}
	}
	sum := sha256.Sum256([]byte(text))
	digest := hex.EncodeToString(sum[:])
	return armOMPEventProof(b.exp, b.state.EventFile, digest, ceiling, func(ctx context.Context, call transport.Call) bool {
		current, source := readOMPIdentityCtx(svc, pane, ctx, call)
		return current == b.identity && source == b.source && core.RosterLine(sd, agent) == row
	})
}

// armOMPEventProof is the service-free core of the arrival proof. verify runs
// after positive event evidence, under the same bounded observation call, and
// must hold for the receipt to be used.
func armOMPEventProof(exp ompevents.Expectation, eventFile, digest string, ceiling *dispatchWaitBudget, verify func(context.Context, transport.Call) bool) (func() bool, func()) {
	if _, ok := dispatchObservationCall(ceiling); !ok {
		return nil, func() {}
	}
	file, ok := ompevents.Open(context.Background(), eventFile, filepath.Dir(eventFile))
	if !ok {
		return nil, func() {}
	}
	probed := false
	return func() bool {
		if probed {
			return false
		}
		call, ok := dispatchObservationCall(ceiling)
		if !ok {
			return false
		}
		readCtx, readCancel := context.WithTimeout(context.Background(), call.Timeout)
		defer readCancel()
		records, ok := file.Read(readCtx, nil)
		if !ok {
			return false
		}
		if ompevents.EvaluateInput(records, exp, digest, 0).Decision != ompevents.Accept {
			return false
		}
		if verify != nil && !verify(readCtx, call) {
			return false
		}
		probed = true
		return true
	}, func() { file.Close() }
}

// managedOMPCoreID is the exact live identity a managed native Core dispatch
// joins. It comes from one bounded Get on the roster's own address plus the
// worker's private launch binding: no pane search, display-name lookup,
// inferred PID or guessed session enters it.
type managedOMPCoreID struct {
	address  string
	pid      int64
	session  string
	state    ompevents.LaunchState
	terminal transport.Terminal
}

// managedOMPCoreJoin separates an unbound Core record from a managed one
// whose identity or policy could not be proven. The first keeps the older
// unsupported-OMP refusal; the second gets the new value-free explanation.
type managedOMPCoreJoin struct {
	id      managedOMPCoreID
	managed bool
	ok      bool
}

// readManagedOMPCoreJoin applies the same join as the spawn-side admission:
// the exact selected address names one live reported managed OMP with the
// caller's workspace and a positive Core PID, and the private binding and
// that PID and generation yield exactly one current native session.
func readManagedOMPCoreJoin(svc transport.Services, sd, agent, address string, call transport.Call, afterSend bool) managedOMPCoreJoin {
	var result managedOMPCoreJoin
	if address == "" || call.Timeout <= 0 {
		return result
	}
	ctx, cancel := context.WithTimeout(context.Background(), call.Timeout)
	defer cancel()
	get := svc.Runtime.Get(ctx, transport.Target{ID: address}, call)
	if get.Err != nil || !get.Valid || ctx.Err() != nil {
		return result
	}
	observed := get.Value
	result.managed = observed.LaunchProfile == kinds.OMPNativeManagedProfile
	caller := svc.Runtime.Caller()
	if observed.Target.ID != address || observed.PaneID != address || observed.Name != agent ||
		!result.managed || !observed.Reported || observed.ReporterApp != "omp" || observed.NativeState != "live" ||
		(observed.State != "idle" && observed.State != "done" && !(afterSend && observed.State == "error")) || observed.NativePID <= 0 {
		return result
	}
	if observed.WorkspaceID == "" || (caller.WorkspaceID != "" && observed.WorkspaceID != caller.WorkspaceID) {
		return result
	}
	// A record that names a parent names the terminal that launched it. A
	// foreign parent is replacement evidence, consistent with spawn's join.
	if observed.ParentKnown && observed.Parent != "" && observed.Parent != caller.PaneID {
		return result
	}
	state, ok := ompevents.ReadLaunchState(ctx, sd, agent)
	if !ok || state.Terminal != address {
		return result
	}
	records, ok := ompevents.ReadAll(ctx, state.EventFile, filepath.Dir(state.EventFile))
	if !ok {
		return result
	}
	session, ok := ompevents.CurrentCoreSession(records, address, observed.NativePID, state.Generation)
	if !ok || session == "" {
		return result
	}
	result.id = managedOMPCoreID{address: address, pid: observed.NativePID, session: session, state: state, terminal: observed}
	result.ok = true
	return result
}

func readManagedOMPCoreID(svc transport.Services, sd, agent, address string, call transport.Call) (managedOMPCoreID, bool) {
	join := readManagedOMPCoreJoin(svc, sd, agent, address, call, false)
	return join.id, join.ok
}

// nativeArgValues reads every occurrence of one exact flag in a typed argv.
func nativeArgValues(args []string, flag string) []string {
	var out []string
	for i, arg := range args {
		if arg == flag && i+1 < len(args) && args[i+1] != "" {
			out = append(out, args[i+1])
		}
	}
	return out
}

// managedNativeArgv admits one exact native launch. Every flag the managed
// profile owns appears once, with the verified policy, the bound observer
// and an optional owned shutdown extension in its exact launch position.
// Alternate forms, duplicates and conflicting approval flags are refused.
func managedNativeArgv(argv []string, id managedOMPCoreID, policy, approval string) bool {
	if len(argv) == 0 || strings.TrimSuffix(filepath.Base(argv[0]), ".exe") != "omp" {
		return false
	}
	counts := map[string]int{}
	for _, arg := range argv {
		if strings.HasPrefix(arg, "--config=") || strings.HasPrefix(arg, "--approval-mode=") ||
			strings.HasPrefix(arg, "--auto-approve=") ||
			strings.HasPrefix(arg, "-e=") || strings.HasPrefix(arg, "-e/") ||
			arg == "--yolo" || arg == "--write" || arg == "--auto" || arg == "--auto-approve" ||
			arg == "--dangerously-bypass-approvals-and-sandbox" {
			return false
		}
		for _, flag := range []string{"--config", "-e", "--approval-mode", "--model", "--thinking"} {
			if arg == flag {
				counts[flag]++
			}
		}
	}
	dir := filepath.Dir(id.state.EventFile)
	extensions, ok := launchprofile.ParseOMPNativeExtensions(argv[9:])
	if !ok || extensions.Observer != filepath.Join(dir, "observer-v1.ts") ||
		(extensions.Shutdown != "" && extensions.Shutdown != filepath.Join(dir, ompevents.ShutdownAsset)) ||
		(extensions.Decisions != "" && extensions.Decisions != filepath.Join(dir, ompevents.DecisionAsset)) {
		return false
	}
	extensionCount := 1
	if extensions.Shutdown != "" {
		extensionCount++
	}
	if extensions.Decisions != "" {
		extensionCount++
	}
	if counts["--config"] != 1 || counts["-e"] != extensionCount || counts["--approval-mode"] != 1 ||
		counts["--model"] > 1 || counts["--thinking"] > 1 {
		return false
	}
	configs, modes := nativeArgValues(argv, "--config"), nativeArgValues(argv, "--approval-mode")
	if len(configs) != 1 || len(modes) != 1 || configs[0] != policy || modes[0] != approval {
		return false
	}
	return true
}

// sameManagedCoreID compares the first admitted identity with a later read.
// The mapped agent state and turn are allowed to move; address, PID, session,
// generation, binding and the native identity fields are not.
func sameManagedCoreID(a, b managedOMPCoreID) bool {
	// The recovery confirmation a dispatch itself persists between admission
	// and the pre-send recheck is the dispatch's own proof of the editor,
	// not another launch: the pending mark is the one binding field that may
	// differ across the same dispatch's rechecks.
	stateA, stateB := a.state, b.state
	stateA.RecoveryPending, stateB.RecoveryPending = false, false
	return a.address == b.address && a.pid == b.pid && a.session == b.session && stateA == stateB &&
		a.terminal.Target.ID == b.terminal.Target.ID && a.terminal.PaneID == b.terminal.PaneID &&
		a.terminal.Name == b.terminal.Name && a.terminal.LaunchProfile == b.terminal.LaunchProfile &&
		a.terminal.WorkspaceID == b.terminal.WorkspaceID && a.terminal.Parent == b.terminal.Parent &&
		a.terminal.ParentKnown == b.terminal.ParentKnown && slices.Equal(a.terminal.NativeArgv, b.terminal.NativeArgv) &&
		a.terminal.NativePID == b.terminal.NativePID && a.terminal.Reported == b.terminal.Reported &&
		a.terminal.ReporterApp == b.terminal.ReporterApp && a.terminal.NativeState == b.terminal.NativeState
}

// admitManagedOMPCoreDispatch is the pre-write admission join. The policy is
// read from the argv of the exact Core record Get just returned, never from a
// roster column or an active configuration. It returns the identity that
// every later check must match exactly.
func admitManagedOMPCoreDispatch(svc transport.Services, sd, agent, address string, cols []string, role string, env platform.Env, cwd string, ceiling *dispatchWaitBudget) (managedOMPCoreID, string, bool) {
	call, ok := dispatchObservationCall(ceiling)
	if !ok {
		return managedOMPCoreID{}, "legacy", false
	}
	return admitManagedOMPCoreDispatchCall(svc, sd, agent, address, cols, role, env, cwd, call, false)
}

// admitManagedOMPCoreDispatchCall is the call-level join shared by dispatch
// and the compact phase; both give it one bounded exact-address Get. After a
// proven send the same join also admits the terminal's error state so a
// reported assistant stop can be attributed only after receipt.
func admitManagedOMPCoreDispatchCall(svc transport.Services, sd, agent, address string, cols []string, role string, env platform.Env, cwd string, call transport.Call, afterSend bool) (managedOMPCoreID, string, bool) {
	var zero managedOMPCoreID
	if len(cols) < 18 || cols[2] != "omp" || call.Timeout <= 0 {
		return zero, "legacy", false
	}
	join := readManagedOMPCoreJoin(svc, sd, agent, address, call, afterSend)
	if !join.managed {
		return zero, "legacy", false
	}
	if !join.ok {
		return zero, "unproven", false
	}
	id := join.id
	requested, err := spawn.OMPManagedPolicy(env, cwd, role)
	if err != nil {
		return zero, "unproven", false
	}
	modeArgs, err := kinds.OMPApprovalArgs(cols[9])
	if err != nil || len(modeArgs) != 2 || modeArgs[0] != "--approval-mode" || cols[15] != "inherit" {
		return zero, "unproven", false
	}
	if !managedNativeArgv(id.terminal.NativeArgv, id, requested, modeArgs[1]) {
		return zero, "unproven", false
	}
	return id, "", true
}

// armManagedOMPCoreArrival pins the observer's exact inode and pre-send
// append offset and reconfirms the first admitted identity and row before
// any dispatch artifact is written. A later session under the same PID and
// address cannot replace the one admitted at the start. The proof requires a
// unique interactive input whose SHA-256 is the exact submitted text and a
// completed native turn in the pinned generation, then reconfirms the same
// identity and row inside the observation budget. A transport started flag
// or a turn rise is never used as receipt here.
func armManagedOMPCoreArrival(svc transport.Services, sd, agent string, pinned managedOMPCoreID, row, sendText string, cols []string, role string, env platform.Env, cwd string, ceiling *dispatchWaitBudget) (func() (bool, string), func()) {
	call, ok := dispatchObservationCall(ceiling)
	if !ok {
		return nil, func() {}
	}
	current, ok := readManagedOMPCoreID(svc, sd, agent, pinned.address, call)
	if !ok || !sameManagedCoreID(current, pinned) || core.RosterLine(sd, agent) != row {
		return nil, func() {}
	}
	file, ok := ompevents.Open(context.Background(), pinned.state.EventFile, filepath.Dir(pinned.state.EventFile))
	if !ok {
		return nil, func() {}
	}
	sum := sha256.Sum256([]byte(sendText))
	digest := hex.EncodeToString(sum[:])
	exp := ompevents.Expectation{
		Name: agent, Pane: pinned.address, Terminal: pinned.address, Session: pinned.session, Generation: pinned.state.Generation,
	}
	probed := false
	return func() (bool, string) {
		if probed || !ompDispatchEvidenceCurrent(context.Background(), ceiling) {
			return false, ""
		}
		call, ok := dispatchObservationCall(ceiling)
		if !ok {
			return false, ""
		}
		ctx, cancel := context.WithTimeout(context.Background(), call.Timeout)
		defer cancel()
		records, ok := file.Read(ctx, nil)
		if !ok {
			return false, ""
		}
		// Receipt is exact input plus a completed native turn. No transport
		// flag, turn counter or terminal error alone can establish it.
		if ompevents.EvaluateInputCore(records, exp, digest, 0).Decision != ompevents.Accept {
			return false, ""
		}
		// Reconfirm the full live join, including argv/policy and roster,
		// inside the same budget. The error state is admitted only here,
		// after receipt; admission and pre-send arming stay idle/done.
		joined, reason, ok := admitManagedOMPCoreDispatchCall(svc, sd, agent, pinned.address, cols, role, env, cwd, call, true)
		if !ok || reason != "" || !sameManagedCoreID(joined, pinned) || core.RosterLine(sd, agent) != row {
			return false, ""
		}
		if !ompDispatchEvidenceCurrent(ctx, ceiling) {
			return false, ""
		}
		probed = true
		if joined.terminal.State == "error" {
			cause := text.SanitizeCause(text.RedactSecrets(joined.terminal.Msg))
			if cause == "" {
				cause = "the assistant reported an error"
			}
			return true, cause
		}
		return true, ""
	}, func() { file.Close() }
}

// managedOMPCompactArm pins the private event inode and append offset, the
// already admitted Core identity and the roster row before one /compact send.
// It is the native-Core counterpart of the legacy journal/screen arm.
type managedOMPCompactArm struct {
	svc                     transport.Services
	sd, agent, address, row string
	id                      managedOMPCoreID
	file                    ompevents.File
	exp                     ompevents.Expectation
	digest                  string
}

// Close releases the pinned event descriptor. The arm must not be used
// after Close.
func (a *managedOMPCompactArm) Close() {
	if a == nil {
		return
	}
	a.file.Close()
}

// armManagedOMPCompact pins one admitted identity before any /compact input.
func armManagedOMPCompact(svc transport.Services, sd, agent, address string, id managedOMPCoreID, row string) *managedOMPCompactArm {
	file, ok := ompevents.Open(context.Background(), id.state.EventFile, filepath.Dir(id.state.EventFile))
	if !ok {
		return nil
	}
	sum := sha256.Sum256([]byte("/compact"))
	return &managedOMPCompactArm{
		svc: svc, sd: sd, agent: agent, address: address, row: row, id: id, file: file,
		exp: ompevents.Expectation{
			Name: agent, Pane: address, Terminal: address, Session: id.session, Generation: id.state.Generation,
		},
		digest: hex.EncodeToString(sum[:]),
	}
}

// proved requires the complete ordered interactive receipt appended after the
// pinned offset and reconfirms the original identity, generation, session,
// binding, row and live idle/done state inside the caller's budget. No screen,
// work flag, raw started flag or turn counter can stand in for it.
func (a *managedOMPCompactArm) proved(ctx context.Context, call transport.Call) bool {
	if ctx.Err() != nil {
		return false
	}
	records, ok := a.file.Read(ctx, nil)
	if !ok || ctx.Err() != nil {
		return false
	}
	if ompevents.EvaluateCompactCore(records, a.exp, a.digest).Decision != ompevents.Accept {
		return false
	}
	current, ok := readManagedOMPCoreID(a.svc, a.sd, a.agent, a.address, call)
	if !ok || !sameManagedCoreID(current, a.id) || core.RosterLine(a.sd, a.agent) != a.row {
		return false
	}
	return ctx.Err() == nil
}

// ompCompactArm pins the event file and the pinned journal offset before a
// manual /compact is sent. Both baselines are taken before the command, so an
// event or journal compaction record seen afterwards belongs to this attempt.
type ompCompactArm struct {
	svc         transport.Services
	sd, agent   string
	pane        string
	exp         ompevents.Expectation
	identity    ompDispatchIdentity
	source      string
	eventFile   ompevents.File
	journalPath string
	journalOff  int64
}

// Close releases the pinned event descriptor. The arm must not be used
// after Close.
func (a *ompCompactArm) Close() {
	if a == nil {
		return
	}
	a.eventFile.Close()
}

func armOMPCompact(svc transport.Services, sd, agent, pane string, ctx context.Context, call transport.Call) (*ompCompactArm, bool) {
	b, ok := ompeventExpectationCtx(svc, sd, agent, pane, ctx, call)
	if !ok {
		return nil, false
	}
	file, ok := ompevents.Open(ctx, b.state.EventFile, filepath.Dir(b.state.EventFile))
	if !ok {
		return nil, false
	}
	// The announced OMP journal is the same path the identity read reports;
	// the Claude transcript resolver builds a different, kind=id path and is
	// not used here.
	journalPath := b.identity.Session.Path
	if !filepath.IsAbs(journalPath) || ompevents.SessionFromJournal(journalPath) != b.exp.Session {
		file.Close()
		return nil, false
	}
	info, err := os.Lstat(journalPath)
	if err != nil || !info.Mode().IsRegular() {
		file.Close()
		return nil, false
	}
	return &ompCompactArm{
		svc: svc, sd: sd, agent: agent, pane: pane, exp: b.exp, identity: b.identity, source: b.source,
		eventFile: file, journalPath: journalPath, journalOff: info.Size(),
	}, true
}

// proved requires exactly one new manual compaction in the journal, a matching
// native event in the same generation after the pinned baseline, and the same
// live identity that was pinned before the command. No timestamp alone can
// admit the proof.
func (a *ompCompactArm) proved(ctx context.Context, call transport.Call) bool {
	ids, ok := transcript.OMPNewCompactions(ctx, a.journalPath, a.journalOff)
	if !ok || len(ids) != 1 {
		return false
	}
	records, ok := a.eventFile.Read(ctx, nil)
	if !ok {
		return false
	}
	res := ompevents.EvaluateCompactNew(records, a.exp, ids[0])
	if res.Decision != ompevents.Accept {
		return false
	}
	current, source := readOMPIdentityCtx(a.svc, a.pane, ctx, call)
	return current == a.identity && source == a.source
}

// ompEventCompactProof checks native compact evidence against a pinned event
// baseline using an explicit journal compaction ID and attempt window. It is
// kept for callers that already own the journal ID; public compact uses the
// exactly-new arm above.
func ompEventCompactProof(sd, agent string, exp ompevents.Expectation, journalID string, afterTS, beforeTS int64, ceiling *dispatchWaitBudget) (bool, string) {
	state, ok := loadOMPEventLaunch(sd, agent)
	if !ok || state.Generation != exp.Generation {
		return false, "no launch binding"
	}
	call, ok := dispatchObservationCall(ceiling)
	if !ok {
		return false, "no observation budget"
	}
	ctx, cancel := context.WithTimeout(context.Background(), call.Timeout)
	defer cancel()
	records, ok := ompevents.ReadAll(ctx, state.EventFile, filepath.Join(sd, "omp-events"))
	if !ok {
		return false, "event file unreadable or redirected"
	}
	res := ompevents.EvaluateCompact(records, exp, journalID, afterTS, beforeTS)
	if res.Decision != ompevents.Accept {
		return false, res.Reason
	}
	return true, res.Reason
}

// managedOMPCoreDecisionCapable reports the launch shape that carries the
// model-query handler, mirroring the spawn reuse gate's qualification: the
// verified argv must load the owned decision extension, or no recovery
// model query can ever be answered. Older generations keep their
// opening-only reuse behavior and the plain recovery mark clear.
func managedOMPCoreDecisionCapable(id managedOMPCoreID) bool {
	argv := id.terminal.NativeArgv
	if len(argv) < 10 {
		return false
	}
	extensions, ok := launchprofile.ParseOMPNativeExtensions(argv[9:])
	return ok && extensions.Decisions != "" &&
		extensions.Decisions == filepath.Join(filepath.Dir(id.state.EventFile), ompevents.DecisionAsset)
}

// captureManagedOMPRecoveryModel confirms a first-use recovery this
// dispatch has proven the editor of (GitHub #62 review F2). The launch a
// blocked start retained never took the spawn-side model sample, so the
// confirming dispatch takes the same baseline through the decision handler
// and clears the recovery mark in one write; without it a later
// compatible reuse of the recovered worker is refused on the empty
// baseline the recovery owes it. The capture runs on the identity this
// dispatch admitted. A launch that predates the decision handler keeps the
// plain mark clear. An unavailable receipt is inconclusive, never a
// failure: the brief still goes out on the proven editor, the mark stays,
// independent compact stays registered, and the next dispatch retries the
// capture. On success the confirmed binding is returned so the caller's
// pinned identity carries the recovery's own write into the pre-send
// recheck; a returned binding that still names the mark means the
// recovery is not confirmed and stays registered. The ctx bounds the
// sample and the binding reads for a caller running under a deadline;
// without one pass context.Background().
func captureManagedOMPRecoveryModel(ctx context.Context, sd, agent string, id managedOMPCoreID) (ompevents.RecoveryCapture, ompevents.LaunchState) {
	warn := func(format string, args ...any) {
		core.Warn(fmt.Sprintf(format, args...), frictionLogPath, "dispatch")
	}
	if !managedOMPCoreDecisionCapable(id) {
		if ompevents.ClearStartupRecovery(ctx, sd, agent) {
			return ompevents.RecoveryCaptured, id.state
		}
		warn("dispatch: the editor is proven but the pending first-use recovery mark of '%s' could not be cleared; independent compact stays registered until a dispatch clears it", agent)
		return ompevents.RecoveryCaptureRejected, id.state
	}
	// QueryModel caps the sample at one second inside this context, so the
	// sample never outlives the remaining shared budget either.
	outcome := ompevents.CaptureRecoveryModel(ctx, sd, agent, ompevents.DecisionExpectation{
		Generation: id.state.Generation, Terminal: id.address, Session: id.session, PID: id.pid,
	})
	switch outcome {
	case ompevents.RecoveryCaptured:
		if state, ok := ompevents.ReadLaunchState(ctx, sd, agent); ok {
			return outcome, state
		}
	case ompevents.RecoveryCaptureInconclusive:
		warn("dispatch: the editor is proven but the model baseline of '%s' could not be sampled; the recovery mark stays and independent compact stays registered until a later dispatch captures it", agent)
	default:
		warn("dispatch: the editor is proven but the model baseline of '%s' could not be confirmed on its binding; independent compact stays registered until a dispatch clears the mark", agent)
	}
	return outcome, id.state
}
