//go:build !((darwin && !ios) || (linux && !android))

package workerexit

import (
	"os"

	"github.com/djalmajr/soho/internal/platform"
)

// legacyProgramID is unavailable where there is no Unix inode identity.
func legacyProgramID(os.FileInfo) string { return "" }

// LegacyChildProgramQualified keeps the old single-executable coverage on
// platforms without the exact argument-vector and start-identity reads. It is
// never an interpreter-backed match there.
func LegacyChildProgramQualified(pid int, program, programID string, _ platform.Env) bool {
	if pid <= 0 || program == "" || programID != "" {
		return false
	}
	exe, err := platform.ProcExecutable(pid)
	if err != nil {
		return false
	}
	actual, err := os.Stat(exe)
	expected, statErr := os.Stat(program)
	return err == nil && statErr == nil && os.SameFile(actual, expected)
}
