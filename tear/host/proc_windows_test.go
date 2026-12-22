//go:build windows

package main

// The Windows half of the tests' process platform (SOH-823 stage 2,
// correction round 2, F1/F2): the supervisor-gone check the wake tests make
// on a pid the fake core named, against the kernel's exit code for that pid.
// The wake tests themselves skip on Windows (their child runs /bin/sh;
// SOH-848 tracks the Tear host on Windows); this file exists so the package
// compiles there, as the release PR's full matrix requires.

import (
	"errors"
	"syscall"
)

const (
	// winProcessQueryLimitedInformation is the least access that still reads
	// a process's exit code (PROCESS_QUERY_LIMITED_INFORMATION).
	winProcessQueryLimitedInformation = 0x1000
	// winStillActive is STILL_ACTIVE, the exit code GetExitCodeProcess
	// answers while the process runs.
	winStillActive = 259
)

// processAlive reports whether the kernel still holds the pid as a running
// process.
func processAlive(pid int) bool {
	handle, err := syscall.OpenProcess(winProcessQueryLimitedInformation, false, uint32(pid))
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
	return code == winStillActive
}
