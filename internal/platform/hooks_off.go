package platform

import "path/filepath"

// SOH-749: the single source of the worker.hooks_off wrap, shared by the
// spawn helpers and the native Core backend. The legacy Herdr backend
// never wraps (it warns and keeps the release argv); it shares only the
// value gate here. It lives in this leaf package because the backends
// cannot import spawn (spawn imports them) nor core (core reaches the
// backends through internal/backend), so neither the assignment text nor
// the value gate nor the `env` program resolution can live in either of
// those packages.

// HooksOffValueOk reports whether a worker.hooks_off value is one the
// global hooks understand (SOH-633): checklist, feedback or all. It
// mirrors core.HooksOffValueOk, which this package cannot import.
func HooksOffValueOk(value string) bool {
	return value == "checklist" || value == "feedback" || value == "all"
}

// HooksOffAssignment is the single environment assignment the wrapper adds.
func HooksOffAssignment(value string) string {
	return "SOHO_HOOKS_OFF=" + value
}

// HooksOffWrappedArgs builds the wrapped worker argv (without the `env`
// program, which the caller passes as the executable): the assignment,
// the worker program, then the worker's own arguments verbatim.
func HooksOffWrappedArgs(assignment, workerProgram string, args []string) []string {
	wrapped := make([]string, 0, len(args)+2)
	wrapped = append(wrapped, assignment, workerProgram)
	return append(wrapped, args...)
}

// ResolveEnvProgram returns the absolute path of the `env` program in
// this environment, or "" when it cannot be resolved on this platform
// (the wrapper is a POSIX exec, so a missing env leaves the worker
// unwrapped and the caller warns instead of launching through a relative
// name).
func ResolveEnvProgram(env Env) string {
	exe, found := FindExecutable("env", env, Current())
	if !found {
		return ""
	}
	abs, err := filepath.Abs(exe)
	if err != nil {
		return ""
	}
	return abs
}

// HooksOffWrap wraps program+args as `env SOHO_HOOKS_OFF=<value> …` for a
// valid value whose `env` program resolves. It reports false — leaving
// program and args untouched — for an invalid value or an unresolvable
// `env`; callers that warn distinguish the two with HooksOffValueOk.
func HooksOffWrap(env Env, program string, args []string, value string) (string, []string, bool) {
	if !HooksOffValueOk(value) {
		return program, args, false
	}
	envProgram := ResolveEnvProgram(env)
	if envProgram == "" {
		return program, args, false
	}
	return envProgram, HooksOffWrappedArgs(HooksOffAssignment(value), program, args), true
}
