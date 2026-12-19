//go:build !windows

package main

// The Unix half of the tests' process platform (SOH-823 stage 2, correction
// round 2, F1/F2): the supervisor-gone check the wake tests make on a pid the
// fake core named. syscall.Kill(pid, 0) is the Unix probe — it exists on no
// other platform, so it lives here and only here; Windows keeps its half in
// proc_windows.go, and the Tear host on Windows is tracked by SOH-848.

import "syscall"

// processAlive reports whether the pid names a process the kernel still
// knows: an unreaped zombie counts, which is why the fake core answers its
// kill and rm only once the pid is out of the table as well as the record
// finished.
func processAlive(pid int) bool {
	return syscall.Kill(pid, 0) == nil
}
