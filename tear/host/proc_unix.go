//go:build !windows

package main

// The Unix half of the Tear host's own process platform (SOH-853, SOH-864,
// SOH-874): the liveness probe close's fallback waits on, the supervisor's
// lock and the start identity the lock holder leaves under it — the identity
// proof every signal takes before it ends a process or a group — and the
// identity-bound fallback signals close's live and finished records take.
// The fake core keeps its half in tear/host/fakehc/proc_unix.go; the tests'
// half stays in proc_unix_test.go; SOH-848 tracks the Tear host on Windows.

import (
	"encoding/json"
	"os"
	"path/filepath"
	"syscall"

	"github.com/djalmajr/soho/internal/platform"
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
// supervisor stands behind the name. It does not prove which process that
// is: supervisorProven binds the sidecar pid to the holder with the start
// identity the holder leaves under the lock (SOH-874). A core holding no
// lock for the name (a record written without a supervisor, a cleaned core)
// holds no identity to act on.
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

// supervisorIdentityPath is the file the supervisor of one terminal writes
// under its lock: its pid and its own process start identity (the fake
// core's supervise writes it; SOH-874). The Tear host checks it before any
// signal — the lock alone proves only that some supervisor stands behind
// the name, not that the sidecar names it.
func supervisorIdentityPath(dir, name string) string {
	return filepath.Join(dir, "terminals", name+".supid")
}

// supervisorIdentity is the proof a supervisor leaves under its lock.
type supervisorIdentity struct {
	Pid      int    `json:"pid"`
	Identity string `json:"identity"`
}

// supervisorProven reports whether supPid is proven to stand behind the
// terminal's lock right now (SOH-874 review follow-up, F1 of the PR #904
// review): the identity file the supervisor wrote under the lock names
// supPid — the sidecar is bound to the holder that wrote it; the kernel
// still reads that pid with that very start identity — a reused pid reads
// another one, so a stale or reused sidecar never proves a process; the pid
// leads its process group — the group signal's target is the holder's own
// group, never a group led by someone else; and the lock is held. Without
// the full proof close signals nothing and reports the leftover.
func supervisorProven(dir, name string, supPid int) bool {
	if supPid <= 0 || !supervisorLockHeld(dir, name) {
		return false
	}
	data, err := os.ReadFile(supervisorIdentityPath(dir, name))
	if err != nil {
		return false
	}
	var id supervisorIdentity
	if json.Unmarshal(data, &id) != nil || id.Pid != supPid || id.Identity == "" {
		return false
	}
	identity, _, live := platform.ProcStartIdentity(supPid, platform.EnvFromOS())
	if live != platform.ProcRunning || !platform.SameStarted(identity, id.Identity) {
		return false
	}
	pgid, err := syscall.Getpgid(supPid)
	return err == nil && pgid == supPid
}

// signalLiveRecord ends one live record's child and supervisor on close's
// fallback path and returns the record's leftover processes — the pids still
// running afterwards, by role. The proof is the supervisor's identity under
// its lock (SOH-864, bound to the lock holder in SOH-874): the fake core
// starts the supervisor detached into a session of its own, the supervisor
// starts the record's program as its own child, and the supervisor leaves
// its pid and start identity under the lock — so one signal to the session's
// process group ends the supervisor and the program at once, and only while
// the holder is proven: a stale or reused sidecar names a pid the proof
// rejects, nothing is signalled, and the leftover is reported. Without the
// proof (no identity file, no lock, a mismatched identity: the supervisor is
// gone, or the record was written without one) nothing is signalled — the
// record's pid may belong to another process now.
func signalLiveRecord(coreDir, name string, pid, supPid int) []leftover {
	if supervisorProven(coreDir, name, supPid) {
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

// signalFinishedSupervisor ends one finished record's supervisor on close's
// fallback path (SOH-874 review follow-up): the child is gone, but the
// supervisor may still be exiting (SOH-853), and the proof is the same
// identity under the lock. A proven supervisor is signalled and waited out,
// bounded; a supervisor no proof stands behind is never signalled — its
// sidecar pid may belong to another process now — and while it runs it is
// reported as the record's leftover instead of being silently skipped.
func signalFinishedSupervisor(coreDir, name string, supPid int) []leftover {
	if supPid <= 0 {
		return nil
	}
	if supervisorProven(coreDir, name, supPid) {
		signalRecordedPid(supPid)
		waitPidsGone([]int{supPid}, closeExitWait)
	}
	if pidRuns(supPid) {
		return []leftover{{Name: name, Role: "supervisor", Pid: supPid}}
	}
	return nil
}
