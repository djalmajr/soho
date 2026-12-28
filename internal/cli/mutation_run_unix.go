//go:build !windows

package cli

import (
	"os"
	"os/exec"
	"runtime"
	"syscall"
	"unsafe"
)

// mutationRunPrepare decides the child's process group for mutation-run,
// following the queue's foreground rule: when soho is the foreground job
// of its controlling terminal, the child stays in the terminal's group
// (the terminal already delivers signals to the whole group); otherwise
// the child gets its own group so a signal to soho alone can be
// forwarded to exactly that group. It reports whether the child stayed
// in the foreground group.
func mutationRunPrepare(cmd *exec.Cmd) bool {
	if mutationRunForeground() {
		return true
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	return false
}

// mutationRunForward sends sig to the child's own group, or to the child
// alone when it shares the terminal's group (never to the whole group
// there: siblings of the job must not be signalled).
func mutationRunForward(pid int, sig os.Signal, foreground bool) {
	if pid <= 1 {
		return
	}
	s, ok := sig.(syscall.Signal)
	if !ok {
		return
	}
	if foreground {
		_ = syscall.Kill(pid, s)
		return
	}
	_ = syscall.Kill(-pid, s)
}

// mutationRunForeground reports whether soho's own process group is the
// foreground group of its controlling terminal.
func mutationRunForeground() bool {
	f, err := os.OpenFile("/dev/tty", os.O_RDWR, 0)
	if err != nil {
		return false
	}
	defer f.Close()
	var g int32
	req := uintptr(0x540F) // TIOCGPGRP on Linux
	if runtime.GOOS != "linux" {
		req = 0x40047477 // TIOCGPGRP on BSD
	}
	if _, _, errno := syscall.Syscall(syscall.SYS_IOCTL, f.Fd(), req, uintptr(unsafe.Pointer(&g))); errno != 0 {
		return false
	}
	return int(g) == syscall.Getpgrp()
}
