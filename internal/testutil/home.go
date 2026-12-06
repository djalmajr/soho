package testutil

import (
	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/testutil/testenv"
)

// testHomeProcGone is the liveness seam of the test home sweep: the
// production read is platform.ProcStartIdentity, and only ProcGone is a
// proved absence — ProcRunning and ProcUnknown both keep the entry, as
// the gc worker-exit rule does.
var testHomeProcGone = func(pid int) bool {
	_, _, live := platform.ProcStartIdentity(pid, platform.EnvFromOS())
	return live == platform.ProcGone
}

// NewTestHome creates a fresh home directory for a test suite under the
// shared <os.TempDir()>/soho-test-homes/ parent and returns its path
// with the cleanup that removes it; the suite calls the cleanup from its
// RunTests callback. Each call first sweeps the orphan homes this user
// left behind: entries of a proved dead pid older than an hour, and the
// legacy soho-test-home-* directories older than a day. The platform
// package's own TestMain calls testenv.NewTestHome with its own liveness
// closure instead: this package imports platform, so platform's
// in-package tests cannot import it back.
func NewTestHome() (string, func(), error) {
	return testenv.NewTestHome(testHomeProcGone)
}
