//go:build !windows

package cli

import (
	"os/exec"
	"syscall"
)

// setHelperProcessGroup starts the signal helper in its own process
// group, so it is not the foreground job and group forwarding is what
// the signal tests exercise.
func setHelperProcessGroup(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
}

// processAlive reports whether pid still exists.
func processAlive(pid int) bool { return syscall.Kill(pid, 0) == nil }
