//go:build windows

package cli

import "os/exec"

// setHelperProcessGroup is a no-op on Windows.
func setHelperProcessGroup(cmd *exec.Cmd) {}

// processAlive is unused on Windows (the signal tests skip).
func processAlive(pid int) bool { return true }
