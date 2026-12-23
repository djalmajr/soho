package cli

import (
	"fmt"
	"strings"

	"github.com/djalmajr/soho/internal/backend"
	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/platform"
)

// selfTerminal is the terminal this process claims to run in, on the
// transport in use: HC_TERMINAL_ID on native Core, the pane of the
// transport's caller on the legacy TUI. It is "" when the caller cannot be identified, and also when
// SOHO_DELEGATED_PANE names the same pane: the plugin panel then acts for
// the focused pane on the user's behalf and does not run in it.
func selfTerminal(env platform.Env) string {
	if env.Get("SOHO_TRANSPORT") == "hc" {
		return env.Get("HC_TERMINAL_ID")
	}
	pane := backend.New(env).Runtime.Caller().PaneID
	if pane != "" && env.Get("SOHO_DELEGATED_PANE") == pane {
		return ""
	}
	return pane
}

// refuseSelfTarget refuses (exit 2) a command that would end the terminal it
// runs in (SOH-921): a roster row named agent holds the caller's terminal.
// The comparison is by terminal, never by name or role, so an orchestrator,
// a nested one included, still ends its own workers. It runs before the
// lifecycle lock and before any write, and uses the plain exit: a friction
// line would be a write too.
func refuseSelfTarget(command, agent, sd string, env platform.Env) {
	self := selfTerminal(env)
	if self == "" {
		return
	}
	for _, line := range core.RosterRows(sd) {
		fields := strings.Split(line, "\t")
		if len(fields) > 1 && fields[0] == agent && fields[1] == self {
			dieSelfTarget(command, agent, self)
		}
	}
}

// refuseReleasedSelf is refuseSelfTarget for release --close and reopen on a
// name that is no longer in the roster: the released-panes registry holds the caller's
// terminal under that name.
func refuseReleasedSelf(command, agent string, ctx *core.Config, env platform.Env, cwd string) {
	self := selfTerminal(env)
	if self == "" {
		return
	}
	for _, row := range core.ReleasedPanes(ctx, env, cwd) {
		if row.Name == agent && row.Pane == self {
			dieSelfTarget(command, agent, self)
		}
	}
}

func dieSelfTarget(command, agent, terminal string) {
	platform.Die(fmt.Sprintf("%s: '%s' is the worker of this terminal (%s); a worker ends by writing its report, and the orchestrator releases it; nothing was changed", command, agent, terminal), 2)
}
