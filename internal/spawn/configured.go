package spawn

import (
	"context"
	"strings"
	"time"
	"unicode"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/kinds"
	"github.com/djalmajr/soho/internal/launchprofile"
	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/transport"
)

// resolveSpawnLaunchProfile resolves the one launch profile this spawn may
// carry. The crush arm needs the spawn's MCP choice, worker directory and
// name (the isolated layer paths) and the selection provenance (an explicit
// flag refuses where an inherited default only warns), so the request
// travels as the resolved spawn options and role settings; the fx arm takes
// the MCP choice and the model from the same carrier and inspects the
// worker's own directory (o.cwd), never the caller's, because the launched
// fx reads the project file where it runs; every other kind keeps its
// existing inputs.
func resolveSpawnLaunchProfile(o spawnOptions, cwd, kind, model, effort string, res core.RoleSettings, ctx *core.Config, env platform.Env, warn func(string)) (kinds.LaunchProfile, error) {
	if kind == "fx" {
		userArgs := append(strings.Fields(ConfigNativeArgs(kind, res.Lane, o.role, ctx, env, cwd, nil)), o.native...)
		return resolveFxSpawnLaunchProfile(o.mcp, o.cwd, model, env, userArgs)
	}
	if kind == "crush" {
		return crushLaunchProfile(o, cwd, model, effort, res.ModelFrom == "flag", res.EffortFrom == "flag", ctx, env, warn)
	}
	if kind == "omp" && env.Get("SOHO_TRANSPORT") == "hc" {
		// The managed native OMP profile is an inert label plus the exact
		// validated model pair. Approval and effort keep their existing
		// explicit flags; nothing is read from config or the provider.
		return launchprofile.ResolveOMPNativeManaged(model)
	}
	if kind != "opencode" {
		return kinds.LaunchProfile{}, nil
	}
	selector := ""
	if env.Get("SOHO_TRANSPORT") != "hc" {
		var err error
		selector, err = core.OpenCodeTUIProfile(ctx, env)
		if err != nil {
			return kinds.LaunchProfile{}, err
		}
	}
	return kinds.ResolveLaunch(kinds.LaunchRequest{Kind: kind, Model: model, Effort: effort, Transport: env.Get("SOHO_TRANSPORT"), TUIProfile: selector, InlineConfig: env.Get("OPENCODE_CONFIG_CONTENT"), ConfigDir: env.Get("OPENCODE_CONFIG_DIR")}, func(string) {})
}

// questionToolDeny is how one assistant denies, at launch, the tool that asks
// the person an interactive question: nobody watches a worker's terminal, so
// a worker at a question waits until somebody looks. args is what soho adds,
// options are the spellings of the same option and tool is the denied name.
type questionToolDeny struct {
	args    []string
	options []string
	tool    string
}

var (
	// claude's option takes a list, so the value rides in the same argument:
	// a separate value would let the option swallow the argument after it.
	claudeQuestionDeny = questionToolDeny{args: []string{"--disallowedTools=AskUserQuestion"}, options: []string{"--disallowedTools", "--disallowed-tools"}, tool: "AskUserQuestion"}
	piQuestionDeny     = questionToolDeny{args: []string{"--exclude-tools", "ask_question"}, options: []string{"--exclude-tools", "-xt"}, tool: "ask_question"}
)

// carried reports whether args, up to any "--", already pass the option, and
// whether its last occurrence names the tool. Neither assistant's help proves
// that a repeated option joins the lists, so soho adds nothing to a launch
// that passes one; the last occurrence denies the tool either way.
func (d questionToolDeny) carried(args []string) (found, denied bool) {
	end := optionsEnd(args)
	for i := 0; i < end; i++ {
		name, value, joined := strings.Cut(args[i], "=")
		if !has(d.options, name) {
			continue
		}
		found, denied = true, joined && listsTool(value, d.tool)
		for !joined && i+1 < end && !strings.HasPrefix(args[i+1], "-") {
			i++
			denied = denied || listsTool(args[i], d.tool)
		}
	}
	return found, denied
}

// listsTool reports tool as one whole item of a comma or space separated
// list. A separator inside the parentheses of a rule does not split it.
func listsTool(list, tool string) bool {
	depth, start := 0, 0
	for i, r := range list {
		switch {
		case r == '(':
			depth++
		case r == ')':
			depth--
		case depth == 0 && (r == ',' || unicode.IsSpace(r)):
			if list[start:i] == tool {
				return true
			}
			start = i + 1
		}
	}
	return list[start:] == tool
}

func configuredSpawnRequest(o spawnOptions, kind string, args []string) transport.Start {
	return transport.Start{Name: o.name, PaneID: o.pane, Kind: kind, Timeout: o.timeout, Args: args, LaunchProfile: o.launchProfile.Name, EnvOverrides: o.launchProfile.EnvOverrides, WorkerEnv: o.workerEnv, HooksOff: o.hooksOff}
}

func configuredSpawnCall(o spawnOptions) transport.Call {
	return transport.Call{Timeout: time.Duration(startWrapperTimeoutMs(o.timeout)) * time.Millisecond}
}

func preflightConfiguredSpawn(rt transport.Runtime, o spawnOptions, kind string, args []string) {
	preflight, ok := rt.(transport.ConfiguredLaunchPreflight)
	if ok {
		r := preflight.PreflightConfiguredStart(context.Background(), configuredSpawnRequest(o, kind, args), configuredSpawnCall(o))
		if r.Valid && r.Err == nil && r.Value {
			return
		}
	}
	core.DieFriction("spawn: configured launch preflight refused", 4, "", "")
}

// Configured starts never enter the shell-clearing or busy-retry loop. Only
// classified pre-dispatch failures permit closing an exact owned allocation.
func startConfiguredSpawn(svc transport.Services, o spawnOptions, kind string, created bool, args []string) bool {
	r := svc.Terminal.Start(context.Background(), configuredSpawnRequest(o, kind, args), configuredSpawnCall(o))
	p := r.Process
	if r.Valid && r.Err == nil && p.Status != nil && *p.Status == 0 && !p.NotFound && !p.TimedOut {
		return false
	}
	if r.Err != nil && r.Err.Kind == transport.FailureCommand && !p.NotFound && !p.TimedOut {
		if r.Err.Code == "agent_not_ready" {
			return true
		}
		if r.Err.Code == "agent_pane_busy" {
			core.DieFriction("spawn: configured launch busy; target preserved", 4, "", "")
		}
	}
	safe := r.Err != nil && !p.TimedOut && (r.Err.Kind == transport.FailureProtocol || r.Err.Kind == transport.FailureUnsupported || r.Err.Kind == transport.FailureUnavailable || (r.Err.Kind == transport.FailureCommand && p.NotFound))
	if safe && created {
		closed := svc.Runtime.Close(context.Background(), transport.Target{ID: o.pane}, transport.Call{})
		if closed.Valid && closed.Err == nil && closed.Value {
			core.DieFriction("spawn: configured launch refused; owned pane closed", 4, "", "")
		}
		core.DieFriction("spawn: configured launch refused; pane close unconfirmed", 4, "", "")
	}
	core.DieFriction("spawn: configured launch failed; target preserved", 4, "", "")
	return false
}
