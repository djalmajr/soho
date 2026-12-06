package cli

import (
	"github.com/djalmajr/soho/internal/platform"
)

// promoteRetiredMessage is the fixed retirement diagnostic of `soho
// promote`: the sub-orchestrator role the command promoted is retired, so
// there is nothing left to promote. Run's recovery boundary prints it on
// stderr with the "soho: " prefix.
const promoteRetiredMessage = "promote is retired: the sub-orchestrator role it promoted is retired; the orchestrator plans and runs the team itself"

// cmdPromoteRetired refuses every `soho promote` invocation with
// promoteRetiredMessage and exit 2. It reads and writes nothing — no
// transport, no roster, no title, no state — and takes no arguments: the
// answer is the same for every spelling of the command. Run calls it
// before any transport, NOWRITE or caller gate, so every path answers the
// same refusal; the dispatch case routes here as well. The command name
// stays registered in knownCommands and in the dispatch case only to
// reach this refusal.
func cmdPromoteRetired() int {
	platform.Die(promoteRetiredMessage, 2)
	return 2
}
