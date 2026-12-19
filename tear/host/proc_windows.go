//go:build windows

package main

// The Windows half of the Tear host's own process platform (SOH-853). SOH-848
// tracks the Tear host on Windows; until it lands the supervisor's identity
// here is its sidecar pid against the kernel's exit code for that process —
// the same proof the fake core's Windows half uses (fakehc/proc_windows.go).
// A pid the kernel has reused answers STILL_ACTIVE only while the other
// process lives, so the identity fails closed: a reused pid never reads as
// gone, and never reads as held by nothing either. The tests' half stays in
// proc_windows_test.go, which keeps its own names for the same kernel calls.

import (
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
)

const (
	// winQueryLimitedInformation is the least access that still reads a
	// process's exit code (PROCESS_QUERY_LIMITED_INFORMATION).
	winQueryLimitedInformation = 0x1000
	// winExitCodeStillActive is STILL_ACTIVE, the exit code
	// GetExitCodeProcess answers while the process runs.
	winExitCodeStillActive = 259
)

// pidRuns reports whether the kernel still holds the pid as a running
// process.
func pidRuns(pid int) bool {
	handle, err := syscall.OpenProcess(winQueryLimitedInformation, false, uint32(pid))
	if err != nil {
		if errors.Is(err, syscall.ERROR_ACCESS_DENIED) {
			// The process may live behind access we cannot take: fail
			// closed rather than call a possibly running process gone.
			return true
		}
		return false
	}
	defer syscall.CloseHandle(handle)
	var code uint32
	if err := syscall.GetExitCodeProcess(handle, &code); err != nil {
		return true
	}
	return code == winExitCodeStillActive
}

// supervisorLockHeld reports whether one terminal's supervisor still stands
// behind its name: on Windows there is no lock to probe, so the identity is
// the sidecar pid the supervisor wrote for itself, running per the kernel's
// exit code for it (the fake core's Windows rule). A record with no sidecar
// pid (written without a supervisor, a cleaned core) holds no identity.
func supervisorLockHeld(dir, name string) bool {
	data, err := os.ReadFile(filepath.Join(dir, "terminals", name+".sup"))
	if err != nil {
		return false
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(data)))
	if err != nil || pid <= 0 {
		return false
	}
	return pidRuns(pid)
}
