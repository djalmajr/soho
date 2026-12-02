package core

// report_forms.go holds the one shape check of the two approved state
// report forms of one report name: the flat reports/<name> directly under
// the session state dir, and the single additional state shape
// reports/<agent>/<name> under the expected worker's own directory. The
// nested directory is a caller-supplied agent identity, never a value read
// from the pointer: a pointer naming another worker's subdirectory matches
// no form built for the expected worker, so it authorizes no nested read.
// The nested form stays on the state branch (scratch reports are flat and
// no nested scratch form exists), and both forms keep the safe-component
// validation of every appended level.

import (
	"path/filepath"

	"github.com/djalmajr/soho/internal/platform"
)

// stateReportComponents is the approved reports-relative component chain of
// one report under the session root for the expected agent: the flat
// ["reports"] level and, for a safe nonempty agent, that agent's nested
// ["reports", agent] level. An empty or unsafe agent approves the flat form
// alone: a caller without an expected worker never authorizes a nested
// read.
func stateReportComponents(agent string) [][]string {
	levels := [][]string{{"reports"}}
	if platform.ValidStateComponent(agent) {
		levels = append(levels, []string{"reports", agent})
	}
	return levels
}

// ApprovedStateReportParent reports whether report names one approved state
// report path of the expected agent inside the session state dir sd: the
// flat sd/reports/<name>, or sd/reports/<agent>/<name> under the expected
// worker's own directory. This is the raw-path form of the SessionSource
// state-shape check for consumers that know only the session state dir
// (the restart-task brief derivation and the raw-CLI classifications); it
// performs no I/O and approves only the configured form, never a base alias.
func ApprovedStateReportParent(sd, agent, report string) bool {
	clean := filepath.Clean(report)
	name := filepath.Base(report)
	for _, level := range stateReportComponents(agent) {
		path := append(append([]string{sd}, level...), name)
		if clean == filepath.Join(path...) {
			return true
		}
	}
	return false
}
