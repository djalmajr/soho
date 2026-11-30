//go:build linux && !android

package workerexit

import (
	"os"
	"syscall"
)

// linuxOPath is O_PATH from the Linux UAPI (asm-generic/fcntl.h). Go's syscall
// package does not export O_PATH, so the documented constant from the UAPI is
// used instead: 1 << 21 (0x200000, 0o10000000).
const linuxOPath = 1 << 21

// openCodexLink opens the symlink leaf in place without following it, pinning
// the symlink inode for the lifetime of the returned descriptor. The leaf is
// opened with O_PATH, O_NOFOLLOW and O_CLOEXEC: O_PATH opens the path without
// touching the target, so a FIFO or wrong-type leaf never hangs the open. The
// caller rejects it with the descriptor stat when the leaf is not a symlink.
func openCodexLink(path string) (*os.File, error) {
	fd, err := syscall.Open(path, linuxOPath|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	return os.NewFile(uintptr(fd), path), nil
}
