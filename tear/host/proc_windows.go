//go:build windows

package main

// The Windows half of the Tear host's own process platform (SOH-853). SOH-848
// tracks the Tear host on Windows. Review F1 (pid-reuse-identity): a pid the
// kernel has reused answers STILL_ACTIVE while the other process lives, so
// the sidecar pid against the kernel's exit code — the proof this file used
// to offer, the fake core's Windows rule — cannot survive PID reuse and
// proves nothing about which process generation stands behind a name. Until
// the identity is bound to the process generation (a retained handle, or
// GetProcessTimes compared with a creation time recorded when the trial
// started the supervisor), a finished record's supervisor is never signalled
// on Windows: supervisorLockHeld fails closed and closeTrial skips it, the
// baseline behavior. pidRuns stays for the bounded wait on the live record's
// pids: waiting on a reused pid signals nothing and stays within the budget.
// The tests' half stays in proc_windows_test.go, which keeps its own names
// for the same kernel calls.

import (
	"errors"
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
// behind its name under a verified identity. On Windows there is no lock to
// probe and the sidecar pid does not survive PID reuse (review F1), so no
// identity is verifiable here: the answer fails closed — false — and
// closeTrial never signals (nor waits for) a finished record's supervisor on
// this platform until SOH-848 binds the identity to the process generation.
func supervisorLockHeld(dir, name string) bool {
	return false
}

// signalLiveRecord keeps the fallback's baseline behavior on Windows
// (SOH-848): both pids are signalled as they always were, because no
// identity proof exists here yet — supervisorLockHeld fails closed and the
// sidecar pid does not survive PID reuse (review F1 above). The leftover is
// not reported on this platform: close's behavior here stays as it is until
// SOH-848 binds the identity to the process generation.
func signalLiveRecord(coreDir, name string, pid, supPid int) []leftover {
	signalRecordedPid(pid)
	signalRecordedPid(supPid)
	waitPidsGone([]int{pid, supPid}, closeExitWait)
	return nil
}

// signalFinishedSupervisor keeps the fallback's baseline behavior on Windows
// (SOH-848): a finished record's supervisor is never signalled and never
// reported — no identity proof exists on this platform yet, so this is
// exactly the baseline close had before SOH-874 bound the Unix proof to the
// lock holder and reported the unproven leftover.
func signalFinishedSupervisor(coreDir, name string, supPid int) []leftover {
	return nil
}
