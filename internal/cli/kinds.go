package cli

import (
	"fmt"
	"strings"

	"github.com/djalmajr/soho/internal/agentexec"
	"github.com/djalmajr/soho/internal/jsonjs"
	"github.com/djalmajr/soho/internal/kinds"
	"github.com/djalmajr/soho/internal/platform"
)

func cmdModels(argv []string, env platform.Env) int {
	if len(argv) == 0 || argv[0] == "" {
		_, _ = fmt.Fprintln(platform.Stderr, "soho: 1: kind")
		return 1
	}
	if argv[0] == "omp" {
		return cmdOMPModels(argv[1:], env)
	}
	// A retired kind's own CLI is never invoked for its model list.
	if retired := agentexec.RetiredKind(argv[0]); retired != "" {
		_, _ = fmt.Fprintln(platform.Stderr, "soho: models: "+agentexec.RetiredMessage(retired))
		return 2
	}
	ids, err := kinds.ListModels(argv[0], env)
	if err != nil {
		_, _ = fmt.Fprintln(platform.Stderr, "soho: models: "+argv[0]+": "+err.Error())
		return 1
	}
	sorted := kinds.VersionSortDesc(ids)
	if len(sorted) == 0 {
		_, _ = fmt.Fprintln(platform.Stdout)
		return 0
	}
	for _, id := range sorted {
		_, _ = fmt.Fprintln(platform.Stdout, id)
	}
	return 0
}

// cmdOMPModels serves the explicit `soho models omp [--json]` catalog. The
// native selector is printed verbatim (custom names may contain more slash
// segments); JSON keeps only the typed fields and omits metadata the source
// did not report. Listing failures are fixed, value-free one-liners.
func cmdOMPModels(opts []string, env platform.Env) int {
	jsonOut := false
	for _, opt := range opts {
		if opt == "--json" && !jsonOut {
			jsonOut = true
			continue
		}
		_, _ = fmt.Fprintln(platform.Stderr, "soho: models: omp: usage: soho models omp [--json]")
		return 2
	}
	models, err := kinds.ListOMPModels(env)
	if err != nil {
		_, _ = fmt.Fprintln(platform.Stderr, "soho: models: omp: "+err.Error())
		return 1
	}
	bySelector := make(map[string][]*kinds.OMPModel, len(models))
	selectors := make([]string, 0, len(models))
	for i := range models {
		if _, seen := bySelector[models[i].Selector]; !seen {
			selectors = append(selectors, models[i].Selector)
		}
		bySelector[models[i].Selector] = append(bySelector[models[i].Selector], &models[i])
	}
	sorted := make([]*kinds.OMPModel, 0, len(models))
	for _, selector := range kinds.VersionSortDesc(selectors) {
		sorted = append(sorted, bySelector[selector]...)
	}
	if !jsonOut {
		for _, model := range sorted {
			_, _ = fmt.Fprintln(platform.Stdout, model.Selector)
		}
		return 0
	}
	items := make([]any, 0, len(sorted))
	for _, model := range sorted {
		reasoning := any(jsonjs.Undefined)
		if model.ReasoningKnown {
			reasoning = model.Reasoning
		}
		thinking := any(jsonjs.Undefined)
		switch model.ThinkingState {
		case kinds.OMPThinkingReported:
			thinking = model.ThinkingLevels
		case kinds.OMPThinkingUnsupported:
			thinking = nil
		case kinds.OMPThinkingUnknown:
			// Absent native metadata stays absent in the output.
		}
		items = append(items, jsonjs.O(
			"provider", model.Provider,
			"id", model.ID,
			"selector", model.Selector,
			"reasoning", reasoning,
			"thinking", thinking,
		))
	}
	_, _ = platform.Stdout.Write([]byte(jsonjs.StringifyIndent(jsonjs.O("models", items), 2) + "\n"))
	return 0
}

func cmdModel(argv []string, env platform.Env) int {
	kind, spec, effort := "", "", ""
	if len(argv) > 0 {
		kind = argv[0]
	}
	// The retired kind's resolver never runs: the inspection refuses first.
	if retired := agentexec.RetiredKind(kind); retired != "" {
		_, _ = fmt.Fprintln(platform.Stderr, "soho: model: "+agentexec.RetiredMessage(retired))
		return 2
	}
	if len(argv) > 1 {
		spec = argv[1]
	}
	if len(argv) > 2 {
		effort = argv[2]
	}
	if kind == "" {
		_, _ = fmt.Fprintln(platform.Stderr, "soho: 1: kind")
		return 1
	}
	if spec == "" {
		_, _ = fmt.Fprintln(platform.Stderr, "soho: 2: spec")
		return 1
	}
	model, err := kinds.ResolveModel(kind, spec, effort, env, func(string) {})
	if err != nil {
		if exit, ok := err.(*platform.ExitError); ok {
			if exit.Friction {
				platform.DieFriction(exit.Msg, exit.Code)
			}
			platform.Die(exit.Msg, exit.Code)
		}
		panic(err)
	}
	// The same shared resolver the launch path uses, with the session's
	// explicit inline configuration and configuration directory consumed
	// from the command's environment (no ambient process read and no
	// default). A profile or configuration refusal prints the resolver's
	// fixed value-free error with the normal soho prefix and returns 2:
	// no panic and no raw configuration echo. HC OpenCode and explicit
	// non-HC v2 use the neutral primary profile; legacy and other kinds
	// keep the existing model arguments and public fields. This metadata
	// plan does not establish installed-runtime support or admission.
	profile, err := kinds.ResolveLaunch(kinds.LaunchRequest{
		Kind: kind, Model: model, Effort: effort,
		Transport: env.Get("SOHO_TRANSPORT"), TUIProfile: env.Get("SOHO_OPENCODE_TUI_PROFILE"),
		InlineConfig: env.Get("OPENCODE_CONFIG_CONTENT"), ConfigDir: env.Get("OPENCODE_CONFIG_DIR"),
	}, func(string) {})
	if err != nil {
		_, _ = fmt.Fprintln(platform.Stderr, "soho: "+err.Error())
		return 2
	}
	args := make([]string, 0, len(profile.ModelArgs)+len(profile.ExtraArgs)+4)
	args = append(args, profile.ModelArgs...)
	args = append(args, profile.ExtraArgs...)
	args = append(args, kinds.KindEffortArgs(kind, effort, model, env, func(string) {})...)
	ceiling := kinds.KindEffortCeiling(kind)
	if kind == "codex" {
		ceiling = kinds.CodexEffortCeiling(model, env)
	}
	fields := []any{
		"kind", kind,
		"spec", spec,
		"effort", effort,
		"model", model,
		"family", kinds.AgentFamily(kind, model),
		"effort_ceiling", ceiling,
		"agent_args", strings.Join(args, " "),
	}
	// Only the public profile name joins the output, and only when one was
	// resolved: never the environment overrides, the inline configuration
	// or a configuration directory.
	if profile.Name != "" {
		fields = append(fields, "launch_profile", profile.Name)
	}
	output := jsonjs.O(fields...)
	_, _ = platform.Stdout.Write([]byte(jsonjs.StringifyIndent(output, 2) + "\n"))
	return 0
}
