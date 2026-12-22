//go:build windows

package main

// The Windows half of the fake core's process platform (SOH-823 stage 2,
// correction round 2, F1/F2). SOH-848 tracks the Tear host on Windows; until
// it lands the supervisor's identity here is its pid against the kernel's
// exit code for that process. A pid the kernel has reused answers
// STILL_ACTIVE only while the other process lives, so a reuse makes the
// bounded wait fail closed — the call answers its bound error — never early:
// the record and the sidecar are removed only once the named process is
// provably not running.

import (
	"errors"
	"os"
	"path/filepath"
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

// signalRecordedProcess kills one recorded child: TerminateProcess, the
// Windows shape of the kill (SIGKILL has none there).
func signalRecordedProcess(p *os.Process) error {
	return p.Kill()
}

// detachedAttr returns nil: Windows keeps the parent link, and a child there
// survives its parent's exit all the same, so the supervisor needs no
// session of its own.
func detachedAttr() *syscall.SysProcAttr {
	return nil
}

// holdSupervisorLock returns the identity the supervisor holds for its whole
// life: on Windows that is the sidecar pid itself (supervisorSettled reads
// it), so there is nothing to lock and the release is a no-op.
func holdSupervisorLock(dir, name string) (func(), error) {
	// The Unix half creates the directory for its lock file, and the caller
	// writes the supervisor's identity there next.
	if err := os.MkdirAll(filepath.Join(dir, "terminals"), 0o700); err != nil {
		return nil, err
	}
	return func() {}, nil
}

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

// supervisorSettled reports whether the supervisor of one terminal is no
// longer running: the sidecar names its pid, and the kernel's exit code for
// that pid is no longer STILL_ACTIVE (or the kernel holds no such process).
// A core holding no identity for the name (no sidecar pid — a record written
// without a supervisor, a cleaned core) holds nothing to wait for.
func supervisorSettled(dir, name string) bool {
	pid := sidecarPid(dir, name)
	if pid <= 0 {
		return true
	}
	return !processAlive(pid)
}
