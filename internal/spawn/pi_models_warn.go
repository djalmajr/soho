package spawn

import (
	"fmt"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/kinds"
	"github.com/djalmajr/soho/internal/platform"
)

// SOH-779 stage a: pi runs a model id its models.json does not list as a
// custom id ("Using custom model id"), ignoring --thinking and the context
// window, and a listed model that declares no reasoning drops the requested
// effort. Both conditions warn once before the worker opens;
// neither refuses — the card asks for warnings only. A provider models.json
// does not declare is a built-in one and is never checked; a missing or
// unreadable models.json keeps today's behavior and prints nothing new. The
// file is read read-only and its contents are never printed; only the
// provider and model names reach the warnings.

// warnPiModelsJSON warns once when the resolved pi model is not listed under
// its own provider in pi's models.json, or is listed there without thinking
// levels while an effort was asked. It runs on the fresh-spawn path, after
// the pi key check and before any terminal opens.
func warnPiModelsJSON(o *spawnOptions, ctx *core.Config, env platform.Env, cwd string, admissionOnly bool, warn func(string, *core.Config, platform.Env, string)) {
	if o.model == "" {
		return
	}
	// SOH-860 round 2 (F1): the declaration reads the worker's effective
	// environment — caller, then the family, then the --env-from snapshot,
	// then the launch profile, the final start's exact order — so a
	// PI_CODING_AGENT_DIR the worker receives decides which models.json
	// the check reads, whatever channel supplies it.
	decl := kinds.PiOwnModelDeclaration(effectivePreSpawnEnv(env, o), o.model)
	if !decl.Known {
		return
	}
	if !decl.Listed {
		warnOnce("pi-model-unlisted:"+o.model, fmt.Sprintf("spawn: pi model '%s' is not in models.json; pi will run it as a custom id and ignore --thinking and the context window", o.model), ctx, env, cwd, admissionOnly, warn)
		return
	}
	if !decl.Reasoning && o.effort != "" {
		// The post-ready thinking-mismatch warning (spawn.go) carries this
		// same warnOnce key: with no thinking level to draw, a footer
		// mismatch would repeat what this warning says, so one message per
		// condition prints only this one (SOH-779 decision 2). A model that
		// declares reasoning (reasoning: true or a level map) never reaches
		// it: the over-ceiling mismatch check is the existing warning's job.
		warnOnce("pi-thinking:"+o.model+":"+o.effort, fmt.Sprintf("spawn: pi model '%s' declares no thinking levels in models.json; the requested effort '%s' is ignored", o.model, o.effort), ctx, env, cwd, admissionOnly, warn)
	}
}
