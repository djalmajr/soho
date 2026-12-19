//go:build !windows

package main

// The Unix half of the fake core's process platform (SOH-823 stage 2,
// correction round 2, F1/F2): the kill a recorded child takes, the session
// the supervisor starts detached into, and the supervisor's hold on its own
// identity — a lock the kernel frees when the holding process exits, by any
// path, so a waiter that acquires it knows the holder's process is gone and
// a reused pid cannot answer for it. Windows keeps its half in
// proc_windows.go; the Tear host on Windows is tracked by SOH-848.

import (
	"os"
	"path/filepath"
	"syscall"
	"time"
)

// signalRecordedProcess kills one recorded child: SIGKILL, which no program
// catches or ignores, so the supervisor's wait ends at once.
func signalRecordedProcess(p *os.Process) error {
	return p.Signal(syscall.SIGKILL)
}

// detachedAttr returns the process attributes that start a command in its
// own session: the connect process is reaped about a second after the run
// answers, and the supervisor must outlive it.
func detachedAttr() *syscall.SysProcAttr {
	return &syscall.SysProcAttr{Setsid: true}
}

// processAlive reports whether the pid names a process the kernel still
// knows: an unreaped zombie counts (it holds the table entry), which is why
// the lock — not the pid — is the supervisor's identity proof.
func processAlive(pid int) bool {
	return syscall.Kill(pid, 0) == nil
}

// holdSupervisorLock locks the terminal's lock file for the calling process's
// whole life and returns its release. The kernel frees the lock when the
// holding process exits — cleanly, on an error path or on a signal — so
// kill and rm answer only once the supervisor is truly gone.
func holdSupervisorLock(dir, name string) (func(), error) {
	if err := os.MkdirAll(filepath.Join(dir, "terminals"), 0o700); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(supervisorLockPath(dir, name), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
		_ = f.Close()
		return nil, err
	}
	return func() {
		_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
		_ = f.Close()
	}, nil
}

// supervisorSettled reports whether the supervisor of one terminal is no
// longer a running process: the lock it holds is free again — acquired and
// released right here, because only the holder's exit frees it. The sidecar
// pid then gets a bounded moment to leave the process table: an exiting
// process lingers only as an unreaped zombie, which runs no program. The
// lock is the proof; the bound never withholds it. A core holding no lock
// for the name (a record written without a supervisor, a cleaned core)
// holds no identity to wait for.
func supervisorSettled(dir, name string) bool {
	f, err := os.OpenFile(supervisorLockPath(dir, name), os.O_RDWR, 0o600)
	if err != nil {
		return true
	}
	defer func() { _ = f.Close() }()
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		return false
	}
	_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
	if pid := sidecarPid(dir, name); pid > 0 {
		deadline := time.Now().Add(2 * time.Second)
		for processAlive(pid) && time.Now().Before(deadline) {
			time.Sleep(10 * time.Millisecond)
		}
	}
	return true
}
