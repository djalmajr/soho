package cli

import "github.com/djalmajr/soho/internal/platform"

// orchestratorEnv is the environment a release runs in. The copies and
// processes fixtures run in the worker's own terminal, which mutation-copy,
// copies and procs need; release is the orchestrator's command and is
// refused from there (SOH-921), so it runs from a terminal of the same
// session that no roster row names. Every other command keeps env.
func orchestratorEnv(env platform.Env, argv []string) platform.Env {
	if len(argv) == 0 || argv[0] != "release" {
		return env
	}
	orch := env.Clone()
	for key, terminals := range map[string]map[string]string{
		"HERDR_PANE_ID":  {"p-worker": "p-orch"},
		"HC_TERMINAL_ID": {"p-worker": "p-orch", "t-copy": "t-orch"},
	} {
		if terminal, ok := terminals[env.Get(key)]; ok {
			orch[key] = terminal
		}
	}
	return orch
}
