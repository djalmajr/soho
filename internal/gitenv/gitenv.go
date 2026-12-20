// Package gitenv holds the Git environment scrub every SoHo Git probe
// shares (SOH-879). Git reads its repository-local context and its trace
// output from the process environment: an inherited GIT_DIR,
// GIT_WORK_TREE, GIT_CONFIG_PARAMETERS or GIT_CONFIG_COUNT/KEY pair can
// redirect a probe into the caller's repository or configuration before
// SoHo acts on the answer, and an inherited GIT_TRACE pointing at a file
// makes every Git invocation write its trace there. Scrub and ScrubList
// build the cleaned environment a probe passes to Git: the full
// repository-local list, the two discovery guards and the trace family,
// matched case-insensitively, and the GIT_CONFIG_KEY_<n>/GIT_CONFIG_VALUE_<n>
// pair keys a GIT_CONFIG_COUNT enables (the count itself is in the list;
// the pairs go with any numeric suffix, a superset of the enabled range, so
// a stray pair can never survive the scrub).
//
// The scrub is deliberately narrow: variables outside the lists —
// GIT_CONFIG_GLOBAL, GIT_CONFIG_NOSYSTEM, PATH, HOME — are kept, so in a
// clean environment the probes' answers are unchanged. The package imports
// only the standard library, so every package that runs Git can adopt it
// without an import cycle.
package gitenv

import "strings"

// localEnvVars are the repository-local Git environment variables Git
// itself lists in `git rev-parse --local-env-vars` (read from git 2.56.1
// on this host; the list is hard-coded so the probes never ask a possibly
// redirected Git for it).
var localEnvVars = []string{
	"GIT_ALTERNATE_OBJECT_DIRECTORIES",
	"GIT_CONFIG",
	"GIT_CONFIG_PARAMETERS",
	"GIT_CONFIG_COUNT",
	"GIT_OBJECT_DIRECTORY",
	"GIT_DIR",
	"GIT_WORK_TREE",
	"GIT_IMPLICIT_WORK_TREE",
	"GIT_GRAFT_FILE",
	"GIT_INDEX_FILE",
	"GIT_NO_REPLACE_OBJECTS",
	"GIT_REPLACE_REF_BASE",
	"GIT_PREFIX",
	"GIT_SHALLOW_FILE",
	"GIT_COMMON_DIR",
}

// discoveryEnvVars are the two discovery guards the redirect class also
// carries: a ceiling directory or a discovery opt-out in the caller's
// environment would move or stop the top-level probe away from the cwd
// (SOH-860 F4).
var discoveryEnvVars = []string{
	"GIT_CEILING_DIRECTORIES",
	"GIT_DISCOVERY_ACROSS_FILESYSTEM",
}

// traceEnvVars are the Git trace environment variables whose value names an
// output target: an inherited entry makes Git write trace output to the
// caller's file instead of leaving the probe silent (SOH-879). Every name
// is verified against `git help git` of git 2.56.1 on this host, whose
// documented trace family is exactly the entries below plus the three
// modifiers kept out: GIT_TRACE_CURL_NO_DATA and GIT_TRACE_REDACT only
// change what an already-enabled trace prints (the selectors they modify,
// GIT_TRACE_CURL and the trace family itself, are scrubbed, so a stray
// modifier on its own emits nothing), and GIT_TRACE2_PARENT_PID is the
// internal parent marker trace2 passes to its children. None of the three
// chooses an output file of their own.
var traceEnvVars = []string{
	"GIT_TRACE",
	"GIT_TRACE_FSMONITOR",
	"GIT_TRACE2",
	"GIT_TRACE2_EVENT",
	"GIT_TRACE2_PERF",
	"GIT_TRACE_PACKET",
	"GIT_TRACE_PACKFILE",
	"GIT_TRACE_PERFORMANCE",
	"GIT_TRACE_SETUP",
	"GIT_TRACE_SHALLOW",
	"GIT_TRACE_CURL",
	"GIT_TRACE_PACK_ACCESS",
	"GIT_TRACE_REFS",
}

// configPairPrefixes are the two per-entry key families GIT_CONFIG_COUNT
// enables: GIT_CONFIG_KEY_<n> carries the key, GIT_CONFIG_VALUE_<n> its
// value, for n below the count.
var configPairPrefixes = []string{"GIT_CONFIG_KEY_", "GIT_CONFIG_VALUE_"}

// LocalEnvVars returns a copy of the repository-local list.
func LocalEnvVars() []string { return append([]string(nil), localEnvVars...) }

// DiscoveryEnvVars returns a copy of the discovery-guard list.
func DiscoveryEnvVars() []string { return append([]string(nil), discoveryEnvVars...) }

// TraceEnvVars returns a copy of the trace family.
func TraceEnvVars() []string { return append([]string(nil), traceEnvVars...) }

// Scrub returns a copy of env without the Git environment variables that
// can redirect a repository probe or make Git write trace output. Keys are
// matched case-insensitively; the input map is not modified.
func Scrub(env map[string]string) map[string]string {
	clean := make(map[string]string, len(env))
	for key, value := range env {
		if !scrubbedKey(strings.ToUpper(key)) {
			clean[key] = value
		}
	}
	return clean
}

// ScrubList returns a copy of env, a KEY=VALUE slice as os/exec and
// platform.Env.List() produce it, without the same variables; keys are
// matched case-insensitively and the input slice is not modified. An entry
// without "=" assigns nothing and is kept.
func ScrubList(env []string) []string {
	clean := make([]string, 0, len(env))
	for _, entry := range env {
		key, _, ok := strings.Cut(entry, "=")
		if ok && scrubbedKey(strings.ToUpper(key)) {
			continue
		}
		clean = append(clean, entry)
	}
	return clean
}

// scrubbedKey reports whether an already upper-cased environment key names
// a Git variable the scrub removes: one of the three families, or a
// GIT_CONFIG_KEY_<n>/GIT_CONFIG_VALUE_<n> pair with a numeric suffix.
func scrubbedKey(upper string) bool {
	if isListedKey(upper, localEnvVars) || isListedKey(upper, discoveryEnvVars) || isListedKey(upper, traceEnvVars) {
		return true
	}
	for _, prefix := range configPairPrefixes {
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

func isListedKey(upper string, list []string) bool {
	for _, key := range list {
		if upper == key {
			return true
		}
	}
	return false
}
