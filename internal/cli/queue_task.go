package cli

import (
	"strings"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/gate"
	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/tasks"
	"github.com/djalmajr/soho/internal/worktask"
)

// queueTaskForEnv returns the current task number of the caller, from
// the environment alone, or 0 when the caller has no task. The state
// folder is the registry destination (SOHO_REGISTRY_DIR); with none,
// there is no task. On the native transport the agent is SOHO_AGENT
// when the roster of that folder has it; on the legacy transport it
// is the roster row whose pane is HERDR_PANE_ID. The orchestrator
// has neither, so its commands have no task. No herdr or hc call is
// made.
//
// A command below a gate that checks the report of an agent has the
// number that the check handed over (gate.QueueTaskEnvVar): a Verify:
// line can be a `soho queue run` itself, and it runs for that agent.
func queueTaskForEnv(env platform.Env) int64 {
	if holder, ok := workerHolder(env); ok {
		if task := worktask.CurrentNumber(env, holder); task > 0 {
			return task
		}
	}
	return gate.HandedQueueTask(env)
}

// workerHolder is the one worker identity rule: the state folder in
// SOHO_REGISTRY_DIR and the agent named by the transport, or no
// holder when either is missing. Both queueTaskForEnv and the task
// command take the caller from here, so the two never disagree.
func workerHolder(env platform.Env) (tasks.Holder, bool) {
	sd := registryDestination(env)
	if sd == "" {
		return tasks.Holder{}, false
	}
	var agent string
	if env.Get("SOHO_TRANSPORT") == "hc" {
		if name := strings.TrimSpace(env.Get("SOHO_AGENT")); name != "" && core.RosterLine(sd, name) != "" {
			agent = name
		}
	} else {
		agent = rosterAgentForPane(sd, env.Get("HERDR_PANE_ID"))
	}
	if agent == "" {
		return tasks.Holder{}, false
	}
	return tasks.Holder{State: sd, Agent: agent}, true
}
