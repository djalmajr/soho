package spawn

import (
	"path/filepath"

	"github.com/djalmajr/soho/internal/platform"
)

// SOH-633: worker.hooks_off (or role.<role>.hooks_off) turns the global
// checklist / feedback hooks off for a worker. The worker inherits the
// Core's environment and the Core refuses SOHO_* overrides, so the spawn
// cannot hand SOHO_HOOKS_OFF over as an environment override: it wraps the
// worker command instead, and the worker becomes
//
//	env SOHO_HOOKS_OFF=<value> <command…>
//
// Absent or invalid, the command is unchanged and no variable is set.

// hooksOffAssignment is the single environment assignment the wrapper adds.
func hooksOffAssignment(value string) string {
	return "SOHO_HOOKS_OFF=" + value
}

// hooksOffWrappedArgs builds the wrapped worker argv (without the program,
// which the caller passes as the resolved executable): the assignment, the
// resolved worker program, then the worker's own arguments verbatim.
func hooksOffWrappedArgs(assignment, workerProgram string, args []string) []string {
	wrapped := make([]string, 0, len(args)+2)
	wrapped = append(wrapped, assignment, workerProgram)
	return append(wrapped, args...)
}

// resolveEnvProgram returns the absolute path of the `env` program in this
// environment, or "" when it cannot be resolved on this platform (the
// wrapper is a POSIX exec, so a missing env leaves the worker unwrapped
// and the caller warns instead of launching through a relative name).
func resolveEnvProgram(env platform.Env) string {
	exe, found := platform.FindExecutable("env", env, platform.Current())
	if !found {
		return ""
	}
	abs, err := filepath.Abs(exe)
	if err != nil {
		return ""
	}
	return abs
}
