package cli

import (
	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/platform"
)

// cmdRoles prints the roles table; exactly --json selects the plugin's JSON
// read. Any other argument keeps today's behavior: the text table, ignored
// arguments.
func cmdRoles(args []string, env platform.Env, cwd string) {
	if len(args) == 1 && args[0] == "--json" {
		core.CmdRolesJSON(env, cwd)
		return
	}
	core.CmdRoles(env, cwd)
}

// The retired sub-orchestrator refuses here with the shared retirement
// diagnostic, before any role file resolution: a project override cannot
// bring the role back.
func cmdRole(args []string, env platform.Env, cwd string) {
	if len(args) > 0 && core.RetiredRole(args[0]) {
		platform.Die("role: "+core.RetiredRoleMessage(args[0]), 2)
	}
	core.CmdRole(args, env, cwd)
}
