//go:build darwin && !ios

package workerexit

import (
	"os"
	"syscall"
)

// openCodexLink opens the symlink leaf in place without following it, pinning
// the symlink inode for the lifetime of the returned descriptor. The leaf is
// opened with O_SYMLINK, O_NONBLOCK and O_CLOEXEC: the target is never
// touched, and a FIFO or wrong-type leaf never hangs the open. The caller
// rejects it with the descriptor stat when the leaf is not a symlink.
func openCodexLink(path string) (*os.File, error) {
	fd, err := syscall.Open(path, syscall.O_SYMLINK|syscall.O_NONBLOCK|syscall.O_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	return os.NewFile(uintptr(fd), path), nil
}
