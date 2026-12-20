package spawn

// SOH-866: one scrub for every spawn-side repository probe. The probes
// (the trust-root resolution, the {repo_root} resolver and the crush
// project boundary) run `git rev-parse` over a caller-controlled cwd, and
// Git reads its repository-local context from the process environment: an
// inherited GIT_DIR, GIT_CONFIG_PARAMETERS or GIT_CONFIG_COUNT/KEY pair can
// redirect the probe into the caller's repository or configuration before
// SoHo acts on the answer. scrubbedGitEnv builds the cleaned environment
// every probe passes to Git: the full repository-local list
// (gitLocalEnvVars, the `git rev-parse --local-env-vars` set of git 2.56.1,
// plus the two discovery guards gitDiscoveryEnvVars — SOH-860 F4), matched
// case-insensitively, and the GIT_CONFIG_KEY_<n>/GIT_CONFIG_VALUE_<n> pair
// keys a GIT_CONFIG_COUNT enables (the count itself is in the list; the
// pairs go with any numeric suffix, a superset of the enabled range, so a
// stray pair can never survive the scrub). Variables outside the list —
// GIT_CONFIG_GLOBAL, GIT_CONFIG_NOSYSTEM, PATH, HOME — are kept: in a clean
// environment the probes' answers are unchanged.

import (
	"strings"

	"github.com/djalmajr/soho/internal/platform"
)

// scrubbedGitEnv returns a copy of env without the Git environment
// variables that can redirect a repository probe. The input is not
// modified.
func scrubbedGitEnv(env platform.Env) platform.Env {
	clean := env.Clone()
	for key := range clean {
		upper := strings.ToUpper(key)
		if isGitProbeEnvKey(upper) || isGitConfigPairKey(upper) {
			delete(clean, key)
		}
	}
	return clean
}

// isGitProbeEnvKey reports a repository-local or discovery-guard variable
// from the production lists (gitLocalEnvVars, gitDiscoveryEnvVars); the
// caller passes the already upper-cased key.
func isGitProbeEnvKey(upper string) bool {
	for _, key := range gitLocalEnvVars {
		if upper == key {
			return true
		}
	}
	for _, key := range gitDiscoveryEnvVars {
		if upper == key {
			return true
		}
	}
	return false
}

// gitConfigPairPrefixes are the two per-entry key families GIT_CONFIG_COUNT
// enables: GIT_CONFIG_KEY_<n> carries the key, GIT_CONFIG_VALUE_<n> its
// value, for n below the count.
var gitConfigPairPrefixes = []string{"GIT_CONFIG_KEY_", "GIT_CONFIG_VALUE_"}

// isGitConfigPairKey reports a GIT_CONFIG_KEY_<n>/GIT_CONFIG_VALUE_<n> key
// with a numeric suffix; the caller passes the already upper-cased key.
func isGitConfigPairKey(upper string) bool {
	for _, prefix := range gitConfigPairPrefixes {
		rest, ok := strings.CutPrefix(upper, prefix)
		if !ok || rest == "" {
			continue
		}
		if strings.IndexFunc(rest, func(r rune) bool { return r < '0' || r > '9' }) == -1 {
			return true
		}
	}
	return false
}
