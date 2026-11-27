package spawn

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/kinds"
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
func armOMPEventsCore(o *spawnOptions, env platform.Env, cwd, sd string, agentArgs []string) []string {
	refuse := func(detail string) {
		core.DieFriction("spawn: cannot confirm the managed native OMP observer before launch: "+detail+"; nothing was launched", 4, "", "spawn")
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
	if !ompevents.WriteLaunchState(context.Background(), sd, o.name, ompevents.LaunchState{
		Generation: generation, EventFile: eventFile,
	}) {
		refuse("the private launch binding could not be written")
	}
	return append(agentArgs, "-e", observer)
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
	session, ok := ompevents.CurrentCoreSession(records, address, observed.NativePID, state.Generation)
	if !ok || session == "" {
		refuse("no exact session for this terminal, PID and generation")
	}
	if !ompevents.BindCoreTerminal(bg, stateDir, o.name, address) {
		refuse("the exact terminal could not be bound to the launch generation")
	}
}

func refuseOMPReuse() {
	core.DieFriction("spawn: worker has no matching verified managed OMP launch; reopen it or release it before reusing that name", 2, "", "spawn")
}

// refuseOMPReusePolicy names the opening and requested managed assets. Reopen
// uses the roster role's own policy, so it cannot resolve a cross-policy name
// request; only a new worker or a release can.
func refuseOMPReusePolicy(name, opening, requested string) {
	core.DieFriction(fmt.Sprintf("spawn: worker '%s' has a verified managed OMP launch with policy %s, but %s is required; release it before reusing that name or spawn a worker with %s", name, opening, requested, requested), 2, "", "spawn")
}
