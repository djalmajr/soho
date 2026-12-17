package spawn

import (
	"fmt"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/platform"
)

// SOH-785 stage b: the gateway provider reads its key from
// AI_GATEWAY_API_KEY in the worker's environment, and a native fx launch
// with a private FX_HOME (mcp=none) hides any stored fx login with it, so a
// fresh fx worker whose effective provider is the gateway opens on its
// sign-in menu when the variable is unreachable. SoHo only warns here —
// never refuses, never prints or logs the key value, only its presence —
// and names the --env-from handoff stage a admitted for fx as the remedy.

// fxGatewayKeyVariable is the environment variable the gateway provider
// reads its key from.
const fxGatewayKeyVariable = "AI_GATEWAY_API_KEY"

// fxGatewayKeyMissingWarning is the pre-launch warning line when the
// variable is absent from the worker's effective environment. It names the
// worker and the variable, never a value.
func fxGatewayKeyMissingWarning(name string) string {
	return fmt.Sprintf("spawn: fx worker '%s' has no %s; pass --env-from %s or it opens on the fx sign-in screen", name, fxGatewayKeyVariable, fxGatewayKeyVariable)
}

// fxSignInScreenWarning is the post-launch warning line when the fresh
// screen owns the fx sign-in menu. It names the same remedy as the
// pre-launch warning.
func fxSignInScreenWarning(name string) string {
	return fmt.Sprintf("spawn: fx worker '%s' is on the fx sign-in screen; pass --env-from %s to open past it, or complete sign-in in the worker terminal", name, fxGatewayKeyVariable)
}

// fxEffectiveProvider returns the provider the merged launch argv names
// through its --provider flag, or "" when the argv names none: with no
// model the fx native profile pins no provider pair, and fx's own default
// stays the user's choice, which soho never reads (a private launch home
// hides the user layer). The pinned grammar rejects an attached-value form
// and an option-shaped value, so a "--provider" token in the argv is always
// the provider flag and the token after it the provider.
func fxEffectiveProvider(args []string) string {
	for i := 0; i < len(args); i++ {
		if args[i] == "--provider" {
			if i+1 < len(args) {
				return args[i+1]
			}
			return ""
		}
	}
	return ""
}

// warnFxGatewayKeyAbsent warns once before a fresh native fx launch whose
// effective provider is the gateway and whose AI_GATEWAY_API_KEY is absent
// from the worker's effective environment — the --env-from snapshot, the
// launch profile, the login shell and the Core environment probed the way
// piKeyVariablePresent probes it for pi. The warning never refuses: the
// spawn opens the worker and the post-launch screen gate names the sign-in
// menu when fx actually opens on it.
func warnFxGatewayKeyAbsent(o *spawnOptions, ctx *core.Config, env platform.Env, args []string) {
	if fxEffectiveProvider(args) != "gateway" {
		return
	}
	if piKeyVariablePresent(o, env, fxGatewayKeyVariable) {
		return
	}
	Warn(fxGatewayKeyMissingWarning(o.name), ctx, env, "spawn")
}
