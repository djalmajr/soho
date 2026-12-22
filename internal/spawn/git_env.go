package spawn

// SOH-866: one scrub for every spawn-side repository probe. The probes
// (the trust-root resolution, the {repo_root} resolver and the crush
// project boundary) run `git rev-parse` over a caller-controlled cwd, and
// Git reads its repository-local context from the process environment: an
// inherited GIT_DIR, GIT_CONFIG_PARAMETERS or GIT_CONFIG_COUNT/KEY pair can
// redirect the probe into the caller's repository or configuration before
// SoHo acts on the answer. SOH-879 moved the lists and the scrub itself to
// internal/gitenv — the shared package every Git probe adopts, which also
// drops the trace family so an inherited GIT_TRACE cannot make a probe
// write trace output — and scrubbedGitEnv delegates to it, keeping the name
// and the callers. Variables outside the list — GIT_CONFIG_GLOBAL,
// GIT_CONFIG_NOSYSTEM, PATH, HOME — are kept: in a clean environment the
// probes' answers are unchanged.

import (
	"github.com/djalmajr/soho/internal/gitenv"
	"github.com/djalmajr/soho/internal/platform"
)

// scrubbedGitEnv returns a copy of env without the Git environment
// variables that can redirect a repository probe or make Git write trace
// output (gitenv.Scrub). The input is not modified.
func scrubbedGitEnv(env platform.Env) platform.Env {
	return platform.Env(gitenv.Scrub(env))
}

// gitLocalEnvVars and gitDiscoveryEnvVars are the SOH-860/SOH-866 scrub
// lists: the repository-local Git environment variables Git itself lists in
// `git rev-parse --local-env-vars` plus the two discovery guards the
// redirect class also carries (SOH-860 F4). SOH-879 moved the lists to
// internal/gitenv — every Git probe now scrubs through gitenv.Scrub, which
// adds the trace family — and these aliases keep spawn's tests naming the
// same lists; the probes read the scrub through gitenv.
var (
	gitLocalEnvVars     = gitenv.LocalEnvVars()
	gitDiscoveryEnvVars = gitenv.DiscoveryEnvVars()
)
