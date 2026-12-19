package doctor

import (
	"fmt"
	"strings"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/platform"
)

// doctorWorkerEnv warns about the worker.env keys the spawn would refuse
// (SOH-860 stage b, correction round 1). It follows the resolver exactly:
// the spawn reads the family from the merged configuration
// (internal/spawn/worker_env.go workerEnvEntries over core.Config.Entries),
// so this check walks the same merged entries in the loader's order — one
// warning per normalized key, naming the file and the raw key of the
// occurrence that wins (the highest layer, then the last line of that file).
// A bad key a higher layer shadows is not a refusal and draws no line: the
// spawn resolves the winning value and never sees it. The reason is the
// family's own — core.WorkerEnvNameRefusal for the NAME and
// core.WorkerEnvKeyRefusal for a key whose spelling is not the family's
// (SOH-867) — the one rule, never a second copy of it — behind the outcome
// both refusals have: exit 2 on every transport. The line never carries a
// value. The environment layer (SOHO_WORKER_ENV_<NAME>) has no file to name
// and stays out.
func doctorWorkerEnv(ctx *core.Config, env platform.Env, s *Say) {
	if ctx == nil {
		return
	}
	for _, key := range ctx.Order {
		entry, inFamily := ctx.Entries[key]
		if !inFamily {
			continue
		}
		if _, ok := core.WorkerEnvNameFromKey(key); !ok {
			continue
		}
		problem := workerEnvKeyProblem(entry.Original, key)
		if problem == "" {
			continue
		}
		s.Warning(fmt.Sprintf("config: %s: %s; the spawn refuses the key with exit 2",
			displayWorkerEnvFile(layerFileForSource(ctx, entry.Source), entry.Source, env), problem))
	}
}

// workerEnvKeyProblem returns the one-line reason the spawn refuses this
// family member, or "" when it resolves it: the family's spelling first
// (SOH-867), then the NAME rule, in the resolver's own order. The NAME is
// the raw key's own under the dotted prefix — the resolver reads
// ConfigEntry.Original and refuses a reshaped spelling as written — and the
// normalized suffix otherwise.
func workerEnvKeyProblem(raw, stored string) string {
	if refusal := core.WorkerEnvKeyRefusal(raw); refusal != "" {
		return refusal
	}
	name := stored
	if suffix, ok := strings.CutPrefix(raw, "worker.env."); ok {
		name = suffix
	}
	return core.WorkerEnvNameRefusal(name)
}

// layerFileForSource returns the configuration file a layer source reads, ""
// when no layer carries it.
func layerFileForSource(ctx *core.Config, source string) string {
	for i := range ctx.Layers {
		if ctx.Layers[i].Source == source {
			return ctx.Layers[i].File
		}
	}
	return ""
}

// displayWorkerEnvFile shows the winning configuration file the way the
// doctor names the others: the user file home-relative, so no machine home
// reaches the output, and the project, session and defaults files as the
// loader resolved them.
func displayWorkerEnvFile(file, source string, env platform.Env) string {
	if source == "user" {
		return displayUserConfigFile(file, env)
	}
	if file == "" {
		return source + " configuration"
	}
	return file
}
