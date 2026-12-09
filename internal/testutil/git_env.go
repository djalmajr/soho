package testutil

import (
	"os"
	"strings"
)

// HermeticGitEnv returns a copy of base with the Git environment families a
// parent process can export removed, and a host-independent configuration
// appended.
//
// A parent such as a Git hook exports GIT_DIR, GIT_WORK_TREE, GIT_INDEX_FILE
// and friends to the commands it runs, so a test's `git init <dir>` would
// re-initialize the host repository named by GIT_DIR instead of the fixture
// directory. The host's global and system configuration is another execution
// vector inside a test: hooks, fsmonitor and signing programs configured there
// still run for a fixture repository, so the result points git at no system
// config and an empty global config. base itself is never modified.
func HermeticGitEnv(base []string) []string {
	env := make([]string, 0, len(base)+3)
	for _, item := range base {
		key, _, ok := strings.Cut(item, "=")
		if !ok || !isGitEnvKey(strings.ToUpper(key)) {
			env = append(env, item)
			continue
		}
	}
	return append(env,
		"GIT_CONFIG_NOSYSTEM=1",
		"GIT_CONFIG_GLOBAL="+os.DevNull,
		"GIT_TERMINAL_PROMPT=0",
	)
}

// isGitEnvKey reports whether an upper-cased key is a Git variable a fixture
// subprocess must not inherit from the host.
func isGitEnvKey(key string) bool {
	switch key {
	case "GIT_DIR",
		"GIT_WORK_TREE",
		"GIT_INDEX_FILE",
		"GIT_OBJECT_DIRECTORY",
		"GIT_ALTERNATE_OBJECT_DIRECTORIES",
		"GIT_COMMON_DIR",
		"GIT_NAMESPACE",
		"GIT_CEILING_DIRECTORIES",
		"GIT_CONFIG",
		"GIT_CONFIG_GLOBAL",
		"GIT_CONFIG_SYSTEM",
		"GIT_CONFIG_NOSYSTEM",
		"GIT_CONFIG_COUNT",
		"GIT_CONFIG_PARAMETERS",
		"GIT_TERMINAL_PROMPT",
		"GIT_ASKPASS",
		"SSH_ASKPASS":
		return true
	}
	// The GIT_CONFIG_COUNT/GIT_CONFIG_KEY_<n>/GIT_CONFIG_VALUE_<n> triple is
	// how an inherited environment injects arbitrary config such as
	// core.hooksPath or core.fsmonitor; the count alone is not enough.
	return strings.HasPrefix(key, "GIT_CONFIG_KEY_") || strings.HasPrefix(key, "GIT_CONFIG_VALUE_")
}
