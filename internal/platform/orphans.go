package platform

import (
	"errors"
	"syscall"
	"time"
)

// ErrOrphansNotDetected is what UserOrphanProcesses and ProcCwd return on
// a platform where the working directory of another process cannot be
// read without reading its memory (Windows: the PEB, which also holds the
// command line and the environment, is never read).
var ErrOrphansNotDetected = errors.New("unregistered processes are not detected on this platform")

// ErrStopGuardChanged is what StopProcessTreeGuarded returns when its
// guard reported a change before a signal round: nothing more was sent.
var ErrStopGuardChanged = errors.New("the process changed before a signal; not stopped")

// OrphanProc is one orphan process of the current user: its pid, its start
// identity (the same string ProcStartIdentity reads for that pid), the
// base name of its command, its working directory as the kernel reports
// it, and its start time. Neither the command line nor the environment is
// read.
type OrphanProc struct {
	Pid      int
	Identity string
	Name     string
	Cwd      string
	Started  time.Time
	// CwdHidden marks a process of the user whose cwd the kernel will not
	// show (EACCES, EPERM: a non-dumpable process). Cwd is empty then, and
	// a caller deciding that a directory is free cannot place it.
	CwdHidden bool
}

// orphanEntry is one process of the system table before its working
// directory is read.
type orphanEntry struct {
	pid      int
	ppid     int
	uid      int
	identity string
	name     string
	started  time.Time
}

// selectOrphans keeps the entries of the user uid whose parent is a
// reaper (isReaper: the init process, or on Linux the user's systemd), in
// table order. A pid that is not positive, pid 1 itself and this process
// never qualify.
func selectOrphans(entries []orphanEntry, uid int, self int, isReaper func(ppid int) bool) []orphanEntry {
	out := []orphanEntry{}
	for _, entry := range entries {
		if entry.pid <= 1 || entry.pid == self {
			continue
		}
		if entry.uid != uid {
			continue
		}
		if !isReaper(entry.ppid) {
			continue
		}
		out = append(out, entry)
	}
	return out
}

// UserOrphanProcesses lists the orphan processes of the current user, with
// their working directory: on macOS the processes whose parent is pid 1
// (sysctl kern.proc.uid, then proc_info PROC_PIDVNODEPATHINFO per
// candidate); on Linux the ones whose parent is pid 1 or a process of the
// same uid named systemd (the user manager), by a scan of /proc. A pid
// that exits or cannot be read during the scan is left out; it never
// fails the list. Other platforms return ErrOrphansNotDetected. No cgo,
// and no command line or environment is read.
func UserOrphanProcesses() ([]OrphanProc, error) {
	return userOrphanProcesses()
}

// UserProcessCwds lists every process of the current user — not only the
// orphans — with its working directory, on the same enumeration
// UserOrphanProcesses uses (darwinUserProcs on macOS, the /proc scan on
// Linux) minus this process. A worktree removal gate reads it, because a
// shell or an editor normally has a live parent and the orphan filter never
// sees it (SOH-581a, review fix F1). A process that exits or whose cwd
// vanishes mid-scan (ESRCH, ENOENT) is left out. One of the user whose cwd
// the kernel will not show (EACCES, EPERM: a non-dumpable process such as
// systemd --user, sshd-session or a setgid program, present on every Linux
// desktop and CI host) is kept with CwdHidden and an empty Cwd, so the caller
// does not block a removal (the caller reports the count) instead of refusing every one. Any other
// error reading a cwd fails the whole list, so the gate refuses instead of
// removing under a process it could not see. Other
// platforms return ErrOrphansNotDetected.
// No cgo, and no command line or environment is read.
func UserProcessCwds() ([]OrphanProc, error) {
	return userProcessCwds()
}

// collectUserProcs reads the working directory of each entry with readCwd
// and builds the listing. A pid whose cwd cannot be read because it is gone
// (ESRCH, ENOENT) is left out, one not inspectable by the user (EACCES,
// EPERM) is kept with CwdHidden; any other read error fails the whole list, so
// the caller refuses instead of acting on a partial view. An empty cwd is
// left out like a vanished pid.
func collectUserProcs(entries []orphanEntry, readCwd func(pid int) (string, error)) ([]OrphanProc, error) {
	out := []OrphanProc{}
	for _, entry := range entries {
		cwd, err := readCwd(entry.pid)
		if err != nil {
			if errors.Is(err, syscall.ESRCH) || errors.Is(err, syscall.ENOENT) {
				continue // gone mid-scan: left out
			}
			if errors.Is(err, syscall.EACCES) || errors.Is(err, syscall.EPERM) {
				// not inspectable by the user (non-dumpable): kept, marked
				out = append(out, OrphanProc{Pid: entry.pid, Identity: entry.identity, Name: entry.name, Started: entry.started, CwdHidden: true})
				continue
			}
			return nil, err
		}
		if cwd == "" {
			continue
		}
		out = append(out, OrphanProc{Pid: entry.pid, Identity: entry.identity, Name: entry.name, Cwd: cwd, Started: entry.started})
	}
	return out, nil
}

// ProcCwd reads the working directory of one process as the kernel
// reports it (the same read UserOrphanProcesses makes). Other platforms
// return ErrOrphansNotDetected.
func ProcCwd(pid int) (string, error) {
	if pid <= 0 {
		return "", errors.New("not a process id")
	}
	return procCwd(pid)
}
