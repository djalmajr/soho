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

func refuseOMPReuse() {
	core.DieFriction("spawn: worker has no matching verified managed OMP launch; reopen it or release it before reusing that name", 2, "", "spawn")
}

// refuseOMPReusePolicy names the opening and requested managed assets. Reopen
// uses the roster role's own policy, so it cannot resolve a cross-policy name
// request; only a new worker or a release can.
func refuseOMPReusePolicy(name, opening, requested string) {
	core.DieFriction(fmt.Sprintf("spawn: worker '%s' has a verified managed OMP launch with policy %s, but %s is required; release it before reusing that name or spawn a worker with %s", name, opening, requested, requested), 2, "", "spawn")
}
