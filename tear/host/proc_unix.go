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
	"time"

	"github.com/djalmajr/soho/internal/platform"
)

// pidRuns reports whether the pid names a process the kernel still knows:
// an unreaped zombie counts (it holds the table entry), which is why close's
// wait is bounded — a signalled process lingers only as a zombie, which runs
// no program.
func pidRuns(pid int) bool {
	return syscall.Kill(pid, 0) == nil
}

// holderRunning reports whether supPid names a process the kernel still
// runs (SOH-882 review F2, class false-handoff-wait): the start-identity
// read is the liveness seam that excludes zombies — a process that exited
// and waits for its reap keeps its table entry and answers kill(pid, 0)
// but runs no program, so a handoff that named it must not be waited for.
// An unreadable read is not a running read either: only a pid the kernel
// proves runs earns the bounded wait.
func holderRunning(supPid int) bool {
	_, _, live := platform.ProcStartIdentity(supPid, platform.EnvFromOS())
	return live == platform.ProcRunning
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

// handoffInFlight reports the shape a re-arm leaves behind (SOH-882, PR
// #917 review F1): the identity file under the lock still names the
// previous generation while the sidecar already names the new supervisor,
// so the proof fails for a pid that is simply not the holder yet — the
// previous supervisor exits, the new one takes the lock and rewrites the
// identity, and the proof then succeeds. An identity file that is absent,
// unreadable or already names the sidecar's pid is not that shape: there
// is no previous generation standing between the name and the pid.
func handoffInFlight(dir, name string, supPid int) bool {
	data, err := os.ReadFile(supervisorIdentityPath(dir, name))
	if err != nil {
		return false
	}
	var id supervisorIdentity
	if json.Unmarshal(data, &id) != nil {
		return false
	}
	return id.Pid != supPid
}

// supervisorProvenWithin gives a handoff in flight its bounded chance to
// finish (SOH-882): it is supervisorProven, and while the lock is held,
// the named supervisor is a process the kernel still reads a start identity
// from and the identity file names another generation, it re-reads the
// proof every 50 ms until the bound passes. The wait never signals and
// never kills anything — it only keeps close from concluding "no proven
// holder" a moment before the holder proves itself; unproven at the bound
// the caller reports the leftover it always would, and an unproven pid is
// never signalled either way. The gate is the shape a handoff a live
// holder can still finish leaves behind (SOH-882 review F2): a zombie —
// exited, unreaped, answering kill(pid, 0) — or a stale sidecar with no
// lock is no handoff to wait for, and concludes as the baseline does,
// promptly.
func supervisorProvenWithin(dir, name string, supPid int, budget time.Duration) bool {
	if supervisorProven(dir, name, supPid) {
		return true
	}
	if supPid <= 0 || !supervisorLockHeld(dir, name) || !holderRunning(supPid) || !handoffInFlight(dir, name, supPid) {
		return false
	}
	deadline := time.Now().Add(budget)
	for {
		time.Sleep(50 * time.Millisecond)
		if supervisorProven(dir, name, supPid) {
			return true
		}
		if !time.Now().Before(deadline) {
			return false
		}
	}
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
// rejects, nothing is signalled, and the leftover is reported. A proof that
// fails while a handoff is in flight (SOH-882) gets the bounded re-read of
// supervisorProvenWithin first — the re-arm's new supervisor proves itself
// once the previous one exits, and this group signal then ends it with its
// child. The group signal takes revalidateHolder's re-check next to it
// (SOH-882 review F1): a pid reused in the window between the proof and the
// signal reads another start identity and is never signalled. Without the
// proof (no identity file, no lock, a mismatched identity: the supervisor is
// gone, or the record was written without one, and no handoff is in flight)
// nothing is signalled — the record's pid may belong to another process now.
func signalLiveRecord(coreDir, name string, pid, supPid int) []leftover {
	if supervisorProvenWithin(coreDir, name, supPid, closeHandoffWait) {
		if preGroupSignalHook != nil {
			preGroupSignalHook(coreDir, name, supPid)
		}
		if revalidateHolder(coreDir, name, supPid) {
			_ = syscall.Kill(-supPid, syscall.SIGKILL)
			// The signal is only a start: the child and supervisor must be gone
			// when close returns, so wait, bounded, for them to leave the process
			// table (an exiting process lingers only as an unreaped zombie,
			// which runs no program).
			waitPidsGone([]int{pid, supPid}, closeExitWait)
		}
		// A holder that stopped proving itself in the window is never
		// signalled: the leftover report below names it.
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
// reported as the record's leftover instead of being silently skipped. A
// proof that fails while a handoff is in flight (SOH-882) gets the same
// bounded re-read: the new supervisor proves itself once the previous one
// exits — and when the handoff rewrote the record, the proven holder now
// leads the new generation's session, so its group ends the way a live
// record's proven holder's does, child included. The group signal takes
// revalidateHolder's re-check next to it (SOH-882 review F1): a holder
// that stopped proving itself in the window between the proof and the
// signal is never signalled, and the wait for a signalled exit is skipped
// with the signal.
func signalFinishedSupervisor(coreDir, name string, supPid int) []leftover {
	if supPid <= 0 {
		return nil
	}
	// The record as the branch takes it over — close read it moments ago —
	// is the baseline the handoff's rewrite is measured against (SOH-882).
	before, _ := coreRecordOf(coreDir, name)
	if supervisorProvenWithin(coreDir, name, supPid, closeHandoffWait) {
		if preGroupSignalHook != nil {
			preGroupSignalHook(coreDir, name, supPid)
		}
		if recordRewritten(coreDir, name, before) {
			// The handoff's new generation took the name and started its
			// program: the proven holder leads a session that carries the new
			// child, so one group signal ends both, the way the live record's
			// proven holder does. The re-check next to the signal is the
			// identity check before it (SOH-882 review F1): it binds the group
			// leader to the holder — a group led by anyone else, or a pid the
			// kernel no longer reads with the recorded start identity, is never
			// signalled, and the leftover report below names it.
			if revalidateHolder(coreDir, name, supPid) {
				_ = syscall.Kill(-supPid, syscall.SIGKILL)
				waitPidsGone([]int{supPid}, closeExitWait)
			}
		} else {
			signalRecordedPid(supPid)
			waitPidsGone([]int{supPid}, closeExitWait)
		}
	}
	if pidRuns(supPid) {
		return []leftover{{Name: name, Role: "supervisor", Pid: supPid}}
	}
	return nil
}

// revalidateHolder re-checks the holder immediately before a group signal
// (SOH-882 review F1, class pid-reuse-toctou): the identity file under the
// lock still names supPid with a start identity, the kernel still reads
// supPid with that very identity, and supPid still leads its own group. A
// pid reused in the window between the proof and the signal reads another
// start identity — or leads no group — and the signal is withheld; the
// caller reports the leftover instead. The check stays adjacent to the
// signal: no file read between it and the Kill, so the window it closes is
// the one that matters.
func revalidateHolder(dir, name string, supPid int) bool {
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

// preGroupSignalHook, when a test sets it, runs in the window between the
// bounded proof and the group signal (SOH-882 review F1): no production
// path fills it. The test that swaps the holder's identity inside it proves
// the re-check next to the signal withholds the signal.
var preGroupSignalHook func(dir, name string, supPid int)

// recordRewritten reports whether the record on disk now differs from the
// one the branch took over: a rewrite is the handoff's own evidence that a
// new generation has taken the name and started its program (SOH-882). A
// record that stands unchanged — the lingering supervisor of SOH-853 —
// keeps the baseline's single-pid signal.
func recordRewritten(coreDir, name string, before coreRecord) bool {
	after, ok := coreRecordOf(coreDir, name)
	if !ok {
		return true
	}
	return after.State != before.State || after.Pid != before.Pid
}
