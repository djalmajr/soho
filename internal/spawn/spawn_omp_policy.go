package spawn

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/kinds"
	"github.com/djalmajr/soho/internal/launchprofile"
	"github.com/djalmajr/soho/internal/ompevents"
	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/transport"
)

const (
	ompPolicyAsset         = "omp-managed-v3.yml"
	ompPolicyBytes         = "retry:\n  modelFallback: false\ncontextPromotion:\n  enabled: false\ntask:\n  maxRecursionDepth: 0\n"
	ompReadOnlyPolicyAsset = "omp-managed-read-only-v1.yml"
	ompReadOnlyPolicyBytes = ompPolicyBytes + "tools:\n  approval:\n    write: deny\n    edit: deny\n    ast_edit: deny\n"
	ompPolicyColumn        = 19 // After the optional E2E port, OMP approval and environment policy.
	ompApprovalColumn      = 17
	ompPolicyVersion       = "omp-policy:v3:"
	ompReuseReadLimit      = time.Second
)

// managedOMPAssetPath resolves and byte-verifies one packaged asset. OMP
// watches this path, so future revisions must use a new filename and retain
// published versions.
func managedOMPAssetPath(env platform.Env, cwd, asset, expected string) (string, error) {
	skill := platform.SkillDir(env)
	if !filepath.IsAbs(skill) {
		skill = filepath.Join(cwd, skill)
	}
	path, err := filepath.EvalSymlinks(filepath.Join(skill, "templates", asset))
	if err != nil {
		return "", fmt.Errorf("managed OMP policy %s is unavailable: %w", asset, err)
	}
	if !filepath.IsAbs(path) || filepath.Base(path) != asset || strings.ContainsAny(path, "\t\r\n") {
		return "", fmt.Errorf("managed OMP policy %s requires its versioned filename at an absolute path without tabs or line breaks", asset)
	}
	file, err := platform.OpenRegularFile(path)
	if err != nil {
		return "", fmt.Errorf("managed OMP policy %s is unreadable: %w", asset, err)
	}
	defer file.Close()
	body, err := io.ReadAll(io.LimitReader(file, int64(len(expected)+1)))
	if err != nil {
		return "", fmt.Errorf("managed OMP policy %s is unreadable: %w", asset, err)
	}
	if string(body) != expected {
		return "", fmt.Errorf("managed OMP policy %s is invalid; reinstall the matching Soho skill", asset)
	}
	return path, nil
}

// managedOMPPolicy resolves the stable packaged asset for a role.
func managedOMPPolicy(env platform.Env, cwd, role string) (string, error) {
	asset, expected := ompPolicyAsset, ompPolicyBytes
	if core.RoleDeclaredReadOnly(role, env, cwd) {
		asset, expected = ompReadOnlyPolicyAsset, ompReadOnlyPolicyBytes
	}
	return managedOMPAssetPath(env, cwd, asset, expected)
}

// OMPManagedPolicy is the managed policy asset a fresh OMP worker for this
// role receives. Dispatch uses it to compare a requested role with a worker's
// opening policy.
func OMPManagedPolicy(env platform.Env, cwd, role string) (string, error) {
	return managedOMPPolicy(env, cwd, role)
}

func ompPolicyReceipt(path, approvals string, agent ompStartupAgent) string {
	if path == "" || !agent.matches(agent.Name, agent.Pane) || agent.Session.Kind != "path" ||
		agent.Session.Source != "herdr:omp" || agent.Session.Value == "" {
		return ""
	}
	// Quote each field before hashing so embedded whitespace and delimiters
	// cannot create another identity or escape into the roster TSV.
	key := fmt.Sprintf("%q", []string{path, approvals, agent.Name, agent.Kind, agent.Pane,
		agent.Terminal, agent.Session.Kind, agent.Session.Source, agent.Session.Value})
	return fmt.Sprintf("%s%x", ompPolicyVersion, sha256.Sum256([]byte(key)))
}

// Validate the opening approval receipt against the recorded mode. The
// caller's requested approval is a separate reuse compatibility check.
func ompPolicyRecorded(fields []string) bool {
	approvals := fieldAt(fields, 9)
	mode, err := kinds.OMPApprovalArgs(approvals)
	digest, versioned := strings.CutPrefix(fieldAt(fields, ompPolicyColumn), ompPolicyVersion)
	return err == nil && versioned && len(digest) == 2*sha256.Size && fieldAt(fields, 2) == "omp" &&
		fieldAt(fields, 13) == "" &&
		fieldAt(fields, 15) == "inherit" && fieldAt(fields, ompApprovalColumn) == strings.Join(mode, " ")
}

// ompReuseState separates a verified live identity from a policy match. A
// recorded receipt that binds to either managed asset proves which policy the
// settled worker opened with; only the current role files can say what a new
// worker would receive. policyMatch is computed only when a policy is given.
type ompReuseState struct {
	agent         ompStartupAgent
	identity      bool
	policyMatch   bool
	openingPolicy string
}

func observeOMPReuseState(legacy transport.LegacyTransport, fields []string, policy string, env platform.Env, cwd string) ompReuseState {
	var state ompReuseState
	pane := fieldAt(fields, 1)
	if legacy == nil || pane == "" || !ompPolicyRecorded(fields) {
		return state
	}
	ctx, cancel := context.WithTimeout(context.Background(), ompReuseReadLimit)
	defer cancel()
	agent, ok := readOMPAgent(ctx, legacy, pane, transport.Call{Timeout: ompReuseReadLimit})
	if !ok || ctx.Err() != nil || !agent.matches(fieldAt(fields, 0), pane) {
		return state
	}
	state.agent = agent
	recorded := fieldAt(fields, ompPolicyColumn)
	approvals := fieldAt(fields, 9)
	for _, candidate := range []struct{ asset, body string }{
		{ompPolicyAsset, ompPolicyBytes},
		{ompReadOnlyPolicyAsset, ompReadOnlyPolicyBytes},
	} {
		path, err := managedOMPAssetPath(env, cwd, candidate.asset, candidate.body)
		if err != nil {
			continue
		}
		if ompPolicyReceipt(path, approvals, agent) != recorded {
			continue
		}
		state.identity = true
		state.openingPolicy = path
		if path == policy {
			state.policyMatch = true
		}
		break
	}
	return state
}

// nativeOMPManagedArgv compares the live record's argv to the exact ordered
// vector a managed launch produces: executable, approval, model, effort,
// byte-verified policy and the owned observer. The native roster intentionally
// leaves its argv column blank, so only this record can prove the opening
// settings. Direct matching rejects a short trailing flag, a reordered or
// unknown token and any model/effort drift without a parser that can index a
// missing value.
func nativeOMPManagedArgv(argv []string, policy, observer, approval, model, effort string) bool {
	if len(argv) != 11 && len(argv) != 13 && len(argv) != 15 || model == "" || effort == "" || approval == "" || policy == "" || observer == "" {
		return false
	}
	if strings.TrimSuffix(filepath.Base(argv[0]), ".exe") != "omp" {
		return false
	}
	want := []string{"--approval-mode", approval, "--model", model, "--thinking", effort,
		"--config", policy, "-e", observer}
	for i, value := range want {
		if argv[i+1] != value {
			return false
		}
	}
	if len(argv) > 11 {
		return NativeOMPCloseCapable(argv, filepath.Join(filepath.Dir(observer), "events.jsonl"))
	}
	return true
}

// NativeOMPCloseCapable qualifies the ordered native argv and both exact
// extension paths against the private generation.
func NativeOMPCloseCapable(argv []string, eventFile string) bool {
	if !filepath.IsAbs(eventFile) || strings.TrimSuffix(filepath.Base(argv[0]), ".exe") != "omp" ||
		argv[1] != "--approval-mode" || argv[3] != "--model" ||
		argv[5] != "--thinking" || argv[7] != "--config" {
		return false
	}
	extensions, ok := launchprofile.ParseOMPNativeExtensions(argv[9:])
	if !ok || extensions.Shutdown == "" {
		return false
	}
	dir := filepath.Dir(eventFile)
	return extensions.Observer == filepath.Join(dir, "observer-v1.ts") &&
		extensions.Shutdown == filepath.Join(dir, ompevents.ShutdownAsset) &&
		(extensions.Decisions == "" || extensions.Decisions == filepath.Join(dir, ompevents.DecisionAsset))
}

// NativeOMPCloseAdvertised recognizes the shutdown extension before positional
// qualification. Release refuses an advertised launch when its arguments or
// generation cannot be proved.
func NativeOMPCloseAdvertised(argv []string) bool {
	for i := 1; i+1 < len(argv) && argv[i] != "--"; i++ {
		if argv[i] == "-e" && filepath.Base(argv[i+1]) == ompevents.ShutdownAsset {
			return true
		}
	}
	return false
}

// nativeOMPReuseReady joins the live Core record, the owned private binding
// and the unchanged opening session to the verified roster receipt. A session
// switch, a replaced generation, argv/policy drift, a wrong PID or owner and
// unknown event history all fail closed.
func nativeOMPReuseReady(svc transport.Services, sd string, fields []string, policy string, env platform.Env, cwd string) bool {
	if len(fields) < 18 || fieldAt(fields, 13) != "" || fieldAt(fields, 15) != "inherit" {
		return false
	}
	// The opening policy must be the byte-verified asset for the row's role
	// and the policy this request requires. An older row may omit the receipt;
	// a present one must match the exact startup evidence below.
	opening, err := managedOMPPolicy(env, cwd, fieldAt(fields, 3))
	if err != nil || opening != policy {
		return false
	}
	ctx, cancel := context.WithTimeout(context.Background(), ompReuseReadLimit)
	defer cancel()
	name, address := fieldAt(fields, 0), fieldAt(fields, 1)
	get := svc.Runtime.Get(ctx, transport.Target{ID: address}, transport.Call{Timeout: ompReuseReadLimit})
	if get.Err != nil || !get.Valid || ctx.Err() != nil {
		return false
	}
	observed := get.Value
	caller := svc.Runtime.Caller()
	if observed.Target.ID != address || observed.PaneID != address || observed.Name != name ||
		observed.LaunchProfile != kinds.OMPNativeManagedProfile || !observed.Reported ||
		observed.ReporterApp != "omp" || observed.NativeState != "live" ||
		(observed.State != "idle" && observed.State != "done") || observed.NativePID <= 0 ||
		observed.WorkspaceID == "" || (caller.WorkspaceID != "" && observed.WorkspaceID != caller.WorkspaceID) {
		return false
	}
	if observed.ParentKnown && observed.Parent != "" && observed.Parent != caller.PaneID {
		return false
	}
	binding, ok := ompevents.ReadLaunchState(ctx, sd, name)
	if !ok || binding.Terminal != address {
		return false
	}
	records, ok := ompevents.ReadAll(ctx, binding.EventFile, filepath.Dir(binding.EventFile))
	if !ok {
		return false
	}
	session, ok := ompevents.OpeningCoreSession(records, address, observed.NativePID, binding.Generation)
	if !ok || session == "" {
		return false
	}
	approvals := fieldAt(fields, 9)
	agent := ompStartupAgent{Name: name, Pane: address, Kind: "omp", Terminal: address,
		Session: ompAgentSession{Kind: "path", Source: "herdr:omp", Value: session}}
	mode, err := kinds.OMPApprovalArgs(approvals)
	if err != nil || len(mode) != 2 || mode[0] != "--approval-mode" {
		return false
	}
	receipt := fieldAt(fields, ompPolicyColumn)
	if receipt != "" {
		if !ompPolicyRecorded(fields) || ompPolicyReceipt(policy, approvals, agent) != receipt {
			return false
		}
	}
	observer := filepath.Join(filepath.Dir(binding.EventFile), "observer-v1.ts")
	if ctx.Err() != nil || !nativeOMPManagedArgv(observed.NativeArgv, policy, observer, mode[1], fieldAt(fields, 8), fieldAt(fields, 14)) {
		return false
	}
	return ompReuseModelAgrees(ctx, svc, sd, fields, observed.NativeArgv, binding, session, observed.NativePID)
}

func ompSelectionReady(kind string, svc transport.Services, sd string, fields []string, policy string, env platform.Env, cwd string) bool {
	if nativeOMPManaged(kind, env) {
		return nativeOMPReuseReady(svc, sd, fields, policy, env, cwd)
	}
	return ompReuseReady(svc.Legacy, fields, policy, env, cwd)
}

// NativeOMPIdentity is the compact, comparable identity snapshot a reopen
// proves at the pre-close boundary. Two observations must be byte-equal.
type NativeOMPIdentity struct {
	Address        string
	Name           string
	PID            int64
	Generation     string
	EventFile      string
	OpeningSession string
	CurrentSession string
	Policy         string
	Approval       string
	Model          string
	Effort         string
	Observer       string
	NativeState    string
}

// NativeOMPReopenAdmission proves the exact old managed Core OMP worker before
// any destructive reopen action. It keeps two distinct proofs: the roster
// receipt and reported argv must match the anchored opening session, while a
// well-formed linked session_switch is admitted only for the current session
// of the same exact address, PID and generation (a native /new before reopen).
func NativeOMPReopenAdmission(svc transport.Services, sd string, fields []string, env platform.Env, cwd string) (NativeOMPIdentity, bool) {
	var snapshot NativeOMPIdentity
	if len(fields) < 15 || fieldAt(fields, 2) != "omp" || fieldAt(fields, 15) != "inherit" || fieldAt(fields, 13) != "" {
		return snapshot, false
	}
	policy, err := managedOMPPolicy(env, cwd, fieldAt(fields, 3))
	if err != nil {
		return snapshot, false
	}
	name, address := fieldAt(fields, 0), fieldAt(fields, 1)
	ctx, cancel := context.WithTimeout(context.Background(), ompReuseReadLimit)
	defer cancel()
	get := svc.Runtime.Get(ctx, transport.Target{ID: address}, transport.Call{Timeout: ompReuseReadLimit})
	if get.Err != nil || !get.Valid || ctx.Err() != nil {
		return snapshot, false
	}
	observed := get.Value
	caller := svc.Runtime.Caller()
	if observed.Target.ID != address || observed.PaneID != address || observed.Name != name ||
		observed.LaunchProfile != kinds.OMPNativeManagedProfile || !observed.Reported ||
		observed.ReporterApp != "omp" || observed.NativeState != "live" ||
		(observed.State != "idle" && observed.State != "done") || observed.NativePID <= 0 ||
		observed.WorkspaceID == "" || (caller.WorkspaceID != "" && observed.WorkspaceID != caller.WorkspaceID) {
		return snapshot, false
	}
	if observed.ParentKnown && observed.Parent != "" && observed.Parent != caller.PaneID {
		return snapshot, false
	}
	binding, ok := ompevents.ReadLaunchState(ctx, sd, name)
	if !ok || binding.Terminal != address {
		return snapshot, false
	}
	records, ok := ompevents.ReadAll(ctx, binding.EventFile, filepath.Dir(binding.EventFile))
	if !ok {
		return snapshot, false
	}
	current, ok := ompevents.CurrentCoreSession(records, address, observed.NativePID, binding.Generation)
	if !ok || current == "" || ctx.Err() != nil {
		return snapshot, false
	}
	receipt := fieldAt(fields, ompPolicyColumn)
	// CurrentCoreSession already proved the complete history, including a
	// linked /new. The receipt still belongs to the first session_start of
	// that history, never to the session a switch moved to.
	if len(records) == 0 || records[0].Type != "session_start" || records[0].Session == "" {
		return snapshot, false
	}
	opening := records[0].Session
	approvals := fieldAt(fields, 9)
	mode, err := kinds.OMPApprovalArgs(approvals)
	if err != nil || len(mode) != 2 || mode[0] != "--approval-mode" {
		return snapshot, false
	}
	// The receipt belongs to the first startup record, never to a later
	// session created by /new.
	agent := ompStartupAgent{Name: name, Pane: address, Kind: "omp", Terminal: address,
		Session: ompAgentSession{Kind: "path", Source: "herdr:omp", Value: opening}}
	if receipt != "" {
		if !ompPolicyRecorded(fields) || ompPolicyReceipt(policy, approvals, agent) != receipt {
			return snapshot, false
		}
	}
	observer := filepath.Join(filepath.Dir(binding.EventFile), "observer-v1.ts")
	model, effort := fieldAt(fields, 8), fieldAt(fields, 14)
	if !nativeOMPManagedArgv(observed.NativeArgv, policy, observer, mode[1], model, effort) || ctx.Err() != nil {
		return snapshot, false
	}
	snapshot = NativeOMPIdentity{
		Address: address, Name: name, PID: observed.NativePID, Generation: binding.Generation,
		EventFile: binding.EventFile, OpeningSession: opening, CurrentSession: current,
		Policy: policy, Approval: mode[1], Model: model, Effort: effort,
		Observer: observer, NativeState: observed.State,
	}
	return snapshot, true
}

func ompReuseReady(legacy transport.LegacyTransport, fields []string, policy string, env platform.Env, cwd string) bool {
	state := observeOMPReuseState(legacy, fields, policy, env, cwd)
	return state.policyMatch && (state.agent.State == "idle" || state.agent.State == "done")
}

// OMPOpeningPolicy verifies the managed policy recorded in an OMP roster row
// against the live pane identity. verified is false when the receipt is absent,
// malformed, bound to a non-managed path, or the settled worker is gone or
// replaced. Current role files are never used to infer the opening policy.
func OMPOpeningPolicy(fields []string, legacy transport.LegacyTransport, env platform.Env, cwd string) (asset string, verified bool) {
	state := observeOMPReuseState(legacy, fields, "", env, cwd)
	return state.openingPolicy, state.identity
}

func guardOMPReuseName(svc transport.Services, sd string, o spawnOptions, env platform.Env, cwd string) {
	fields := strings.Split(core.RosterLine(sd, o.name), "\t")
	if fieldAt(fields, 2) != "omp" {
		return
	}
	if nativeOMPManaged(o.kind, env) {
		if nativeOMPReuseReady(svc, sd, fields, o.ompPolicyPath, env, cwd) {
			return
		}
		refuseOMPReuse()
	}
	state := observeOMPReuseState(svc.Legacy, fields, o.ompPolicyPath, env, cwd)
	if state.policyMatch {
		return
	}
	if state.identity && state.openingPolicy != o.ompPolicyPath {
		refuseOMPReusePolicy(fieldAt(fields, 0), filepath.Base(state.openingPolicy), filepath.Base(o.ompPolicyPath))
	}
	if agentState, _ := agentGetState(svc.Runtime, o.name); agentState != "gone" {
		refuseOMPReuse()
	}
}

// armOMPEvents loads the versioned native observer into a managed OMP launch
// when the bundled asset is present and byte-verified. It appends exactly one
// `-e <private copy>` to the native argv and persists a private binding for
// dispatch and compact. Any inability to positively admit the observer keeps
// the existing legacy argv unchanged: no new executable or runtime is
// required and no provider call is made.
func armOMPEvents(o *spawnOptions, env platform.Env, cwd, sd string, agentArgs []string) []string {
	if o.ompPolicyPath == "" {
		return agentArgs
	}
	// A generation left by a launch that never registered, or by a managed
	// reopen whose predecessor row is already gone, is reclaimed only when the
	// worker name has no roster row. A detached or uncertain live worker keeps
	// its private state untouched.
	if row := strings.Split(core.RosterLine(sd, o.name), "\t"); len(row) < 2 || strings.TrimSpace(row[1]) == "" {
		ompevents.CleanupBound(context.Background(), sd, o.name)
	}
	asset, err := ompevents.AssetPath(env, cwd)
	if err != nil {
		return agentArgs
	}
	verified, err := os.ReadFile(asset)
	if err != nil {
		return agentArgs
	}
	observer, eventFile, generation, err := ompevents.Materialize(verified, sd, o.name, "")
	if err != nil {
		return agentArgs
	}
	binding, err := json.Marshal(ompevents.LaunchState{Generation: generation, EventFile: eventFile})
	if err != nil {
		return agentArgs
	}
	if os.WriteFile(ompevents.StatePath(sd, o.name), append(binding, '\n'), 0o600) != nil {
		ompevents.RemoveGeneration(context.Background(), sd, generation)
		return agentArgs
	}
	return append(agentArgs, "-e", observer)
}

// nativeOMPManaged reports the one narrow native OMP path this slice admits:
// an explicitly configured managed profile on transport=hc. Every other OMP
// request, including the ordinary hc backend start, stays as unsupported as
// it was before.
func nativeOMPManaged(kind string, env platform.Env) bool {
	return kind == "omp" && env.Get("SOHO_TRANSPORT") == "hc"
}

// armOMPEventsCore is the fail-closed native counterpart of armOMPEvents. It
// runs before terminal.run: the packaged observer must resolve at its exact
// versioned path with exact bytes, and the private generation and its binding
// must be written before any Core terminal exists. It appends exactly one -e
// pair carrying the private copy; a missing or unverifiable asset refuses the
// launch instead of silently running an unobserved worker.
// ompNoFollowOpenSupported reports whether this platform has the atomic
// no-follow open the managed OMP launch binding needs (SOH-549). It probes
// platform.OpenRegularFileNoFollow on a path that does not exist: where the
// open exists the probe answers not-exist, where it does not the platform
// returns errors.ErrUnsupported before touching the filesystem. A variable
// so same-package tests can refuse on a supported host.
var ompNoFollowOpenSupported = func() bool {
	probe := filepath.Join(os.TempDir(), "soho-omp-nofollow-probe-missing")
	_, err := platform.OpenRegularFileNoFollow(probe)
	return !errors.Is(err, errors.ErrUnsupported)
}

// ompPlatformUnsupportedText is the SOH-549 refusal detail: managed OMP
// needs the no-follow open, so it is not supported on this platform.
const ompPlatformUnsupportedText = "managed OMP is not supported on this platform"

func armOMPEventsCore(o *spawnOptions, env platform.Env, cwd, sd string, agentArgs []string) []string {
	refuse := func(detail string) {
		core.DieFriction("spawn: cannot confirm the managed native OMP observer before launch: "+detail+"; nothing was launched", 4, "", "spawn")
	}
	// SOH-549: refuse before writing anything when the platform has no
	// no-follow open; writing first would leave a binding the reader
	// itself refuses.
	if !ompNoFollowOpenSupported() {
		refuse(ompPlatformUnsupportedText)
	}
	if o.ompPolicyPath == "" {
		refuse("the managed policy was not verified")
	}
	asset, err := ompevents.AssetPath(env, cwd)
	if err != nil {
		refuse(err.Error())
	}
	verified, err := os.ReadFile(asset)
	if err != nil {
		refuse("the packaged observer could not be read")
	}
	observer, eventFile, generation, err := ompevents.MaterializeCore(verified, sd, o.name)
	if err != nil {
		refuse(err.Error())
	}
	shutdownAsset, err := managedOMPAssetPath(env, cwd, ompevents.ShutdownAsset, ompevents.ShutdownBytes)
	if err != nil {
		refuse("the managed native OMP shutdown extension is unavailable: " + err.Error())
	}
	shutdownTemplate, err := os.ReadFile(shutdownAsset)
	if err != nil {
		refuse("the packaged shutdown extension could not be read")
	}
	shutdown, err := ompevents.MaterializeShutdownCore(shutdownTemplate, sd, generation)
	if err != nil {
		refuse(err.Error())
	}
	decisionAsset, err := managedOMPAssetPath(env, cwd, ompevents.DecisionAsset, ompevents.DecisionBytes)
	if err != nil {
		refuse("the managed native OMP decision extension is unavailable: " + err.Error())
	}
	decisionTemplate, err := os.ReadFile(decisionAsset)
	if err != nil {
		refuse("the packaged decision extension could not be read")
	}
	decision, err := ompevents.MaterializeDecisionCore(decisionTemplate, sd, generation)
	if err != nil {
		refuse(err.Error())
	}
	if !ompevents.WriteLaunchState(context.Background(), sd, o.name, ompevents.LaunchState{
		Generation: generation, EventFile: eventFile,
	}) {
		refuse("the private launch binding could not be written")
	}
	return append(agentArgs, "-e", observer, "-e", shutdown, "-e", decision)
}

// joinManagedOMPCore is the post-start registration gate. It joins the exact
// address terminal.run returned to a fresh Core Get of that address, the
// observed launch metadata and positive PID, and an exact nonempty session in
// the private generation this spawn materialized. A refused join leaves the
// terminal and its private evidence untouched for manual release and appends
// no roster row; nothing is guessed from another name, home or observation.
func joinManagedOMPCore(o *spawnOptions, svc transport.Services, ctx *core.Config, env platform.Env, address string) {
	refuse := func(detail string) {
		core.DieFriction(fmt.Sprintf("spawn: managed OMP terminal '%s' is not registered for this launch: %s; the terminal and its private evidence are preserved for inspection; nothing was registered", address, detail), 4, "", "spawn")
	}
	stateDir := o.registryDir
	if stateDir == "" {
		refuse("no owned private state root was resolved")
	}
	bg := context.Background()
	get := svc.Runtime.Get(bg, transport.Target{ID: address}, transport.Call{})
	if get.Err != nil || !get.Valid {
		refuse("the fresh Core read of that address failed")
	}
	observed := get.Value
	if observed.Target.ID != address || observed.PaneID != address || observed.Name != o.name {
		refuse("the fresh Core read names another terminal")
	}
	if observed.LaunchProfile != kinds.OMPNativeManagedProfile {
		refuse("the fresh Core read has no managed launch profile")
	}
	if !observed.Reported || observed.ReporterApp != "omp" || observed.NativeState != "live" ||
		(observed.State != "idle" && observed.State != "done") {
		refuse("the fresh Core read is not a live, reported omp worker")
	}
	if observed.NativePID <= 0 {
		refuse("the fresh Core read has no positive Core PID")
	}
	caller := svc.Runtime.Caller()
	if observed.WorkspaceID == "" || (caller.WorkspaceID != "" && observed.WorkspaceID != caller.WorkspaceID) {
		refuse("the fresh Core read is not owned by the caller's workspace")
	}
	state, ok := ompevents.ReadLaunchState(bg, stateDir, o.name)
	if !ok || (state.Terminal != "" && state.Terminal != address) {
		refuse("no owned private binding for this launch")
	}
	records, ok := ompevents.ReadAll(bg, state.EventFile, filepath.Dir(state.EventFile))
	if !ok {
		refuse("the private event file could not be read")
	}
	// The receipt of a fresh native launch may only come from the anchored
	// startup record. A later session under the same PID cannot redefine the
	// opening policy the roster will record.
	session, ok := ompevents.OpeningCoreSession(records, address, observed.NativePID, state.Generation)
	if !ok || session == "" {
		refuse("no anchored opening session for this terminal, PID and generation")
	}
	if !ompevents.BindCoreTerminal(bg, stateDir, o.name, address) {
		refuse("the exact terminal could not be bound to the launch generation")
	}
	o.ompLaunch = &ompStartupAgent{
		Name: o.name, Pane: address, Kind: "omp", Terminal: address,
		Session: ompAgentSession{Kind: "path", Source: "herdr:omp", Value: session},
	}
}

func refuseOMPReuse() {
	if !ompNoFollowOpenSupported() {
		core.DieFriction("spawn: "+ompPlatformUnsupportedText, 2, "", "spawn")
	}
	core.DieFriction("spawn: worker has no matching verified managed OMP launch; reopen it or release it before reusing that name", 2, "", "spawn")
}

// refuseOMPReusePolicy names the opening and requested managed assets. Reopen
// uses the roster role's own policy, so it cannot resolve a cross-policy name
// request; only a new worker or a release can.
func refuseOMPReusePolicy(name, opening, requested string) {
	core.DieFriction(fmt.Sprintf("spawn: worker '%s' has a verified managed OMP launch with policy %s, but %s is required; release it before reusing that name or spawn a worker with %s", name, opening, requested, requested), 2, "", "spawn")
}

// nativeOMPDecisionCapable reports the ordered three-pair launch shape that
// carries the model-query handler. Older 11/13-token generations keep their
// opening-only reuse behavior.
func nativeOMPDecisionCapable(argv []string, eventFile string) bool {
	if len(argv) < 10 {
		return false
	}
	extensions, ok := launchprofile.ParseOMPNativeExtensions(argv[9:])
	return ok && extensions.Decisions != "" && extensions.Decisions == filepath.Join(filepath.Dir(eventFile), ompevents.DecisionAsset)
}

// projectManagedOMPModel issues one bounded query after a successful join.
// The sample is evidence for launch output and later reuse; a missing or
// malformed answer is unknown and never fails the launch.
func (o *spawnOptions) projectManagedOMPModel(svc transport.Services, ctx *core.Config, env platform.Env, warn func(string, *core.Config, platform.Env, string)) {
	o.modelState = "unknown"
	if o.ompLaunch == nil || o.registryDir == "" {
		return
	}
	session := o.ompLaunch.Session.Value
	if session == "" {
		return
	}
	binding, ok := ompevents.ReadLaunchState(context.Background(), o.registryDir, o.name)
	if !ok || binding.Terminal == "" {
		return
	}
	get := svc.Runtime.Get(context.Background(), transport.Target{ID: binding.Terminal}, transport.Call{Timeout: ompReuseReadLimit})
	if get.Err != nil || !get.Valid || get.Value.NativePID <= 0 {
		return
	}
	observation, ok := ompevents.QueryModel(context.Background(), o.registryDir, o.name, ompevents.DecisionExpectation{
		Generation: binding.Generation, Terminal: binding.Terminal, Session: session, PID: get.Value.NativePID,
	})
	if !ok {
		return
	}
	o.launchModel = observation.Model
	switch observation.Thinking {
	case "reported":
		o.modelState = "reported"
		o.effectiveAtLaunch = observation.Effective
		if o.effort != "" && observation.Effective != "" && observation.Effective != o.effort && warn != nil {
			warn(fmt.Sprintf("spawn: %s reports effective effort %s where %s was requested", o.name, observation.Effective, o.effort), ctx, env, o.cwd)
		}
	case "unsupported":
		o.modelState = "unsupported"
		if warn != nil {
			warn(fmt.Sprintf("spawn: %s model %s has no supported effort ladder", o.name, observation.Model), ctx, env, o.cwd)
		}
	}
	binding.LaunchModel = o.launchModel
	binding.EffectiveAtLaunch = o.effectiveAtLaunch
	binding.ModelState = o.modelState
	if !ompevents.WriteLaunchState(context.Background(), o.registryDir, o.name, binding) {
		o.modelState = "unknown"
	}
}

// ompReuseModelAgrees applies the fresh model query gate to a decision-managed
// native launch. Older rows without the handler keep their existing cut.
func ompReuseModelAgrees(ctx context.Context, svc transport.Services, sd string, fields []string, argv []string, binding ompevents.LaunchState, session string, pid int64) bool {
	if !nativeOMPDecisionCapable(argv, binding.EventFile) {
		return true
	}
	observation, ok := ompevents.QueryModel(ctx, sd, fieldAt(fields, 0), ompevents.DecisionExpectation{
		Generation: binding.Generation, Terminal: binding.Terminal, Session: session, PID: pid,
	})
	if !ok || observation.Model != fieldAt(fields, 8) {
		return false
	}
	switch binding.ModelState {
	case "reported":
		return observation.Thinking == "reported" && observation.Effective == binding.EffectiveAtLaunch
	case "unsupported":
		return observation.Thinking == "unsupported" && observation.Model == binding.LaunchModel
	default:
		return false
	}
}
