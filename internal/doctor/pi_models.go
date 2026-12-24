package doctor

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/kinds"
	"github.com/djalmajr/soho/internal/platform"
	textutil "github.com/djalmajr/soho/internal/text"
)

// SOH-779 stage a: doctor runs the two pi models.json checks spawn warns on
// — a referenced model its own provider does not list, and a listed model
// that declares no reasoning while an effort is asked — for every pi
// model the effective config references: the model.pi.* kind keys, the
// lane.*.model(s) keys of a lane whose kind is pi, and the role.*.model key
// of every role that resolves to pi. The checks warn only, never refuse; a
// provider models.json does not declare is built in and is never checked, and
// a missing or unreadable models.json keeps today's behavior and prints
// nothing new. The file is read read-only; its contents (apiKey values
// included) are never printed.

// piModelRef is one config reference to a pi model: the model value, the
// effort the reference asks for ("" when none) and the display key naming
// where the reference lives.
type piModelRef struct {
	model, effort, key string
}

// doctorPiModelRefs collects the pi model references of the effective config
// in a deterministic order: the kind keys first, then the lanes (sorted),
// then the roles (sorted). A role belongs to the role dirs or to a lane of
// the config; the planner is excluded because its model keys already carry
// their own diagnostics.
func doctorPiModelRefs(ctx *core.Config, env platform.Env, cwd string) []piModelRef {
	var refs []piModelRef
	kindEffort := core.Cfg(ctx, "effort_pi", "", env)
	for _, key := range []struct{ key, display string }{
		{"model_pi", "model.pi"},
		{"model_pi_worker", "model.pi.worker"},
		{"model_pi_orchestrator", "model.pi.orchestrator"},
	} {
		if value := core.Cfg(ctx, key.key, "", env); value != "" {
			refs = append(refs, piModelRef{model: value, effort: kindEffort, key: key.display})
		}
	}
	if core.LanesEnabled(ctx, env) {
		for _, lane := range core.LaneNames(ctx, env) {
			if core.Cfg(ctx, core.LaneKey(lane, "kind"), "", env) != "pi" {
				continue
			}
			effort := core.Cfg(ctx, core.LaneKey(lane, "effort"), "", env)
			if effort == "" {
				effort = kindEffort
			}
			value, _, models := core.LaneModelConfig(ctx, lane, env)
			if len(models) > 0 {
				for _, model := range models {
					refs = append(refs, piModelRef{model: model, effort: effort, key: "lane." + lane + ".models"})
				}
				continue
			}
			if value != "" {
				refs = append(refs, piModelRef{model: value, effort: effort, key: "lane." + lane + ".model"})
			}
		}
	}
	roles := map[string]bool{}
	if core.LanesEnabled(ctx, env) {
		for _, lane := range core.LaneNames(ctx, env) {
			for _, role := range doctorLaneRoles(core.LaneRolesCSV(ctx, lane, env)) {
				roles[role] = true
			}
		}
	}
	for _, dir := range core.RoleDirs(env, cwd) {
		entries, err := os.ReadDir(dir)
		if err != nil {
			continue
		}
		for _, entry := range entries {
			name := entry.Name()
			if entry.IsDir() || !strings.HasSuffix(name, ".md") || strings.HasSuffix(name, ".append.md") {
				continue
			}
			if role := strings.TrimSuffix(name, ".md"); role != "planner" {
				roles[role] = true
			}
		}
	}
	sorted := make([]string, 0, len(roles))
	for role := range roles {
		sorted = append(sorted, role)
	}
	textutil.SortUTF16(sorted)
	for _, role := range sorted {
		res := core.ResolveRoleSettings(role, ctx, env, cwd, core.RoleFlags{})
		if res.Kind != "pi" {
			continue
		}
		if value := core.Cfg(ctx, "role_"+strings.ReplaceAll(role, "-", "_")+"_model", "", env); value != "" {
			refs = append(refs, piModelRef{model: value, effort: res.Effort, key: "role." + role + ".model"})
		}
	}
	return refs
}

// doctorPiModelsWarnings returns one warning line per distinct pi model
// condition the config references: the unlisted model and the listed model
// without reasoning under a requested effort. The same model reached
// through several keys is named once, by the first key in reference order.
func doctorPiModelsWarnings(ctx *core.Config, env platform.Env, cwd string, source *accountSource) []string {
	var lines []string
	seen := map[string]bool{}
	add := func(line, dedup string) {
		if seen[dedup] {
			return
		}
		seen[dedup] = true
		lines = append(lines, line)
	}
	accounts := source.ofWorkers("pi")
	for _, ref := range doctorPiModelRefs(ctx, env, cwd) {
		for _, account := range accounts {
			decl := kinds.PiOwnModelDeclaration(account.env, ref.model)
			if !decl.Known {
				continue
			}
			file := "models.json"
			if !account.only {
				file = account.file(file)
			}
			if !decl.Listed {
				add(fmt.Sprintf("pi model '%s' referenced by %s is not in %s; pi will run it as a custom id and ignore --thinking and the context window", ref.model, ref.key, file), "unlisted:"+file+":"+ref.model)
				continue
			}
			if !decl.Reasoning && ref.effort != "" {
				add(fmt.Sprintf("pi model '%s' referenced by %s declares no thinking levels in %s; the requested effort '%s' is ignored", ref.model, ref.key, file, ref.effort), "noreasoning:"+file+":"+ref.model+":"+ref.effort)
			}
		}
	}
	return lines
}

// doctorOwnProviders is the own provider check: the pi declarations of the
// caller's account and of every account that a pi worker can use, then the
// opencode ones of the caller. Whether a worker can read its key is asked only
// for the accounts of workers.
func doctorOwnProviders(ctx *core.Config, env platform.Env, cwd string, source *accountSource) (declared bool, lines []string) {
	named := func(account doctorAccount, warnings []string) {
		path := filepath.Join(kinds.PiAgentDir(account.env), "models.json")
		for _, line := range warnings {
			switch {
			case strings.Contains(line, path):
				line = strings.ReplaceAll(line, path, account.file("models.json"))
			case !account.only:
				line = account.file("models.json") + ": " + line
			}
			lines = append(lines, line)
		}
	}
	accounts, _ := source.list("pi")
	workers := source.ofWorkers("pi")
	for _, worker := range workers {
		if !slices.ContainsFunc(accounts, func(a doctorAccount) bool { return sameFolder(a.folder, worker.folder) }) {
			accounts = append(accounts, worker)
		}
	}
	for _, account := range accounts {
		found, warnings := kinds.PiDoctorLines(ctx, account.env)
		declared = declared || found
		named(account, warnings)
	}
	found, warnings := kinds.OpencodeDoctorLines(env, cwd)
	declared = declared || found
	lines = append(lines, warnings...)
	for _, account := range workers {
		named(account, kinds.PiCoreKeyLines(ctx, account.env))
	}
	return declared, lines
}
