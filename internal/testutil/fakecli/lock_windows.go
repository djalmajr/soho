//go:build windows

package fakecli

import (
	"errors"
	"fmt"
	"os"
	"syscall"
	"time"
	"unsafe"
)

var lockFileEx = syscall.NewLazyDLL("kernel32.dll").NewProc("LockFileEx")

const (
	lockFileExclusive = 2
	lockFileFailFast  = 1
	lockViolation     = syscall.Errno(33)
)

func lock(path string) (func(), error) {
	file, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}

	deadline := time.Now().Add(5 * time.Second)
	var overlap syscall.Overlapped
	for {
		result, _, err := lockFileEx.Call(file.Fd(), lockFileExclusive|lockFileFailFast, 0, 1, 0, uintptr(unsafe.Pointer(&overlap)))
		if result != 0 {
			// Windows releases the lock with the handle, including when
			// a timed-out fake is terminated before it can return.
			return func() { _ = file.Close() }, nil
		}
		if !errors.Is(err, lockViolation) {
			_ = file.Close()
			return nil, err
		}
		if time.Now().After(deadline) {
			_ = file.Close()
			return nil, fmt.Errorf("timed out waiting for %s", path)
		}
		time.Sleep(time.Millisecond)
	}
}
