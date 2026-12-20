//go:build !windows

package main

// The Unix half of the Tear host's own process platform (SOH-853, SOH-864):
// the liveness probe close's fallback waits on, the supervisor's lock — the
// identity proof a finished record's supervisor answers with — and the
// identity-bound fallback signal close's live record takes (the lock proves
// the supervisor, one signal ends its whole process group). The fake core
// keeps its half in tear/host/fakehc/proc_unix.go; the tests' half stays in
// proc_unix_test.go; SOH-848 tracks the Tear host on Windows.

import (
	"os"
	"path/filepath"
	"syscall"
)

// pidRuns reports whether the pid names a process the kernel still knows:
// an unreaped zombie counts (it holds the table entry), which is why close's
// wait is bounded — a signalled process lingers only as a zombie, which runs
// no program.
func pidRuns(pid int) bool {
	return syscall.Kill(pid, 0) == nil
}

// supervisorLockPath is the lock file the supervisor of one terminal holds
// for its whole life — the fake core's own layout (fakehc's proc_unix.go
// takes it from the supervisor's first instruction).
func supervisorLockPath(dir, name string) string {
	return filepath.Join(dir, "terminals", name+".sup.lock")
}

// supervisorLockHeld reports whether one terminal's supervisor still holds
// its lock: the kernel frees the lock when the holding process exits —
// cleanly, on an error path or on a signal — so a held lock proves a live
// supervisor stands behind the name, and the sidecar pid it names is that
// process: a reused pid cannot answer for a lock its own holder never took.
// A core holding no lock for the name (a record written without a
// supervisor, a cleaned core) holds no identity to act on.
func supervisorLockHeld(dir, name string) bool {
	f, err := os.OpenFile(supervisorLockPath(dir, name), os.O_RDWR, 0o600)
	if err != nil {
		return false
	}
	defer func() { _ = f.Close() }()
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		return true
	}
	_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
	return false
}

// signalLiveRecord ends one live record's child and supervisor on close's
// fallback path and returns the record's leftover processes — the pids still
// running afterwards, by role. The proof is the supervisor's lock (SOH-864):
// the fake core starts the supervisor detached into a session of its own and
// the supervisor starts the record's program as its own child, which never
// leaves that session, so while the lock proves the supervisor, one signal
// to the session's process group ends the supervisor and the program at once
// — the child's identity rides with the supervisor's, and a pid the kernel
// reused belongs to a process outside the proven session, which cannot be in
// its group. Without the proof (no sidecar, no lock: the supervisor is gone,
// or the record was written without one) nothing is signalled — the record's
// pid may belong to another process now — and the leftover is reported.
func signalLiveRecord(coreDir, name string, pid, supPid int) []leftover {
	if supPid > 0 && supervisorLockHeld(coreDir, name) {
		_ = syscall.Kill(-supPid, syscall.SIGKILL)
		// The signal is only a start: the child and supervisor must be gone
		// when close returns, so wait, bounded, for them to leave the process
		// table (an exiting process lingers only as an unreaped zombie,
		// which runs no program).
		waitPidsGone([]int{pid, supPid}, closeExitWait)
	}
	var left []leftover
	if pid > 0 && pidRuns(pid) {
		left = append(left, leftover{Name: name, Role: "child", Pid: pid})
	}
	if supPid > 0 && pidRuns(supPid) {
		left = append(left, leftover{Name: name, Role: "supervisor", Pid: supPid})
	}
	return left
}
