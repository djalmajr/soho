//go:build windows

package cli

import (
	"os"
	"os/exec"
)

// mutationRunPrepare is a no-op on Windows: the child stays as it is and
// no group forwarding happens.
func mutationRunPrepare(cmd *exec.Cmd) bool { return true }

// mutationRunForward is a no-op on Windows.
func mutationRunForward(pid int, sig os.Signal, foreground bool) {}
