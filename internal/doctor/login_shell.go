package doctor

import (
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/platform"
)

// doctorLoginShell warns before any spawn about login_shell=on reaching an
// assistant that cannot start through the login shell, one line per kind. The
// roles are the ones a spawn can open, with the kind the spawn resolves for
// them. The legacy transport ignores the key, so nothing is said there.
func doctorLoginShell(ctx *core.Config, env platform.Env, cwd string, s *Say) {
	if core.TransportMode(ctx, env) != "hc" {
		return
	}
	lanes := core.LanesEnabled(ctx, env)
	var kinds []string
	origins := map[string][]string{}          // kind -> origins of the kind, in role order
	roles := map[string]map[string][]string{} // kind -> origin -> roles
	for _, role := range doctorModelRoles(ctx, env, cwd) {
		if core.RetiredRole(role) || (lanes && core.LaneOfRole(ctx, role, env) == "") {
			continue
		}
		res := core.ResolveRoleSettings(role, ctx, env, cwd, core.RoleFlags{})
		kind := strings.ToLower(res.Kind)
		if !core.LoginShellUnsupported(kind) || !core.LoginShellFor(ctx, kind, env).On {
			continue
		}
		if roles[kind] == nil {
			kinds = append(kinds, kind)
			roles[kind] = map[string][]string{}
		}
		origin := core.RoleKindOrigin(role, res, ctx, env, cwd)
		if roles[kind][origin] == nil {
			origins[kind] = append(origins[kind], origin)
		}
		roles[kind][origin] = append(roles[kind][origin], role)
	}
	slices.Sort(kinds)
	for _, kind := range kinds {
		var sides []string
		for _, origin := range origins[kind] {
			sides = append(sides, fmt.Sprintf("%s from %s", strings.Join(roles[kind][origin], ", "), origin))
		}
		setting := core.LoginShellFor(ctx, kind, env)
		outcome := "they start without the login shell and each spawn warns"
		if setting.Scoped {
			outcome = "the spawn refuses them with exit 2"
		}
		s.Warning(fmt.Sprintf("config: %s=on (%s) does not apply to %s workers (%s); %s. Set login_shell.%s=off",
			setting.Key, setting.Origin, kind, strings.Join(sides, "; "), outcome, kind))
	}
}

// loginShellReaderEnv is env for a reader that knows only the general
// login_shell key: when login_shell.<kind> decided the setting, the general
// variable carries that decision.
func loginShellReaderEnv(setting core.LoginShellSetting, env platform.Env) platform.Env {
	if !setting.Scoped {
		return env
	}
	out := maps.Clone(env)
	out["SOHO_LOGIN_SHELL"] = "off"
	if setting.On {
		out["SOHO_LOGIN_SHELL"] = "on"
	}
	return out
}
