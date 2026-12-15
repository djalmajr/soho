package spawn

import (
	"github.com/djalmajr/soho/internal/platform"
)

// SOH-633: worker.hooks_off (or role.<role>.hooks_off) turns the global
// checklist / feedback hooks off for a worker. The worker inherits the
// Core's environment and the Core refuses SOHO_* overrides, so the
// variable cannot travel as an environment override: the native Core
// backend wraps the worker command instead (SOH-749), and the worker
// becomes
//
//	env SOHO_HOOKS_OFF=<value> <command…>
//
// The legacy Herdr backend never wraps: it warns that the value is not
// applied and keeps the release argv. Absent or invalid, the command is
// unchanged and no variable is set. The wrap itself lives in
// internal/platform (the assignment text, the wrapped-argv shape and the
// `env` resolution) so spawn and the native backend share one
// implementation; these helpers keep the spawn-side names.

// hooksOffAssignment is the single environment assignment the wrapper adds.
func hooksOffAssignment(value string) string {
	return platform.HooksOffAssignment(value)
}

// hooksOffWrappedArgs builds the wrapped worker argv (without the program,
// which the caller passes as the resolved executable): the assignment, the
// resolved worker program, then the worker's own arguments verbatim.
func hooksOffWrappedArgs(assignment, workerProgram string, args []string) []string {
	return platform.HooksOffWrappedArgs(assignment, workerProgram, args)
}
