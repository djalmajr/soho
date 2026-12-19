//go:build !windows

package main

// The Unix half of the Tear host's own process platform (SOH-853): the
// liveness probe close's fallback waits on, and the supervisor's lock — the
// identity proof a finished record's supervisor answers with. The fake core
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
