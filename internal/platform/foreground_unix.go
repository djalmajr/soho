//go:build !windows

package platform

import (
	"os"
	"runtime"
	"syscall"
	"unsafe"
)

// TerminalForeground reports whether the process group of this process is
// in the foreground of its controlling terminal (/dev/tty): false with no
// controlling terminal and for a background job.
func TerminalForeground() bool {
	f, err := os.OpenFile("/dev/tty", os.O_RDWR, 0)
	if err != nil {
		return false
	}
	defer f.Close()
	fg, err := TerminalForegroundGroup(f.Fd())
	return err == nil && fg == syscall.Getpgrp()
}

func ioctlFd(fd uintptr, req uintptr, arg unsafe.Pointer) error {
	_, _, errno := syscall.Syscall(syscall.SYS_IOCTL, fd, req, uintptr(arg))
	if errno != 0 {
		return errno
	}
	return nil
}

func ttyGetPgrpRequest(goos string) uintptr {
	if goos == "linux" {
		return 0x540F // TIOCGPGRP
	}
	return 0x40047477 // TIOCGPGRP (BSD)
}

// TerminalForegroundGroup returns the terminal's current foreground process group
// (TIOCGPGRP) for the terminal behind fd.
func TerminalForegroundGroup(fd uintptr) (int, error) {
	var g int32
	if err := ioctlFd(fd, ttyGetPgrpRequest(runtime.GOOS), unsafe.Pointer(&g)); err != nil {
		return 0, err
	}
	return int(g), nil
}
