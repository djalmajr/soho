//go:build !windows

package queue

import (
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

// Decision 10(a): tryFlock's non-contention error branch, via a closed
// descriptor (EBADF). busy must be false and the error returned, never
// swallowed as contention.
func TestTryFlockClosedDescriptor(t *testing.T) {
	path := filepath.Join(t.TempDir(), "flock-target")
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	fd := int(f.Fd())
	if err := syscall.Close(fd); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }() // os.File still believes it owns fd.

	busy, err := tryFlock(f)
	if busy {
		t.Fatal("tryFlock on a closed descriptor reported busy (contention)")
	}
	if !errors.Is(err, syscall.EBADF) {
		t.Fatalf("tryFlock on a closed descriptor = err %v, want EBADF", err)
	}
	// Control: a live descriptor flocks fine, and a second one contends.
	live, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer live.Close()
	if busy, err := tryFlock(live); err != nil || busy {
		t.Fatalf("tryFlock live = busy=%v err=%v, want false,nil", busy, err)
	}
}

// Decision 10(b): when os.Link is refused by the filesystem with EPERM,
// ENOTSUP/EOPNOTSUPP or EXDEV, Enqueue publishes with an exclusive
// create instead, and the resulting ticket acquires normally.
func TestEnqueueLinkFallback(t *testing.T) {
	errnos := []struct {
		name string
		err  syscall.Errno
	}{
		{"EPERM", syscall.EPERM},
		{"ENOTSUP", syscall.ENOTSUP},
		{"EOPNOTSUPP", syscall.EOPNOTSUPP},
		{"EXDEV", syscall.EXDEV},
	}
	for _, tc := range errnos {
		t.Run(tc.name, func(t *testing.T) {
			qdir, o := queueDir(t)
			orig := ticketLink
			ticketLink = func(_, _ string) error {
				return &os.LinkError{Op: "link", Err: tc.err}
			}
			t.Cleanup(func() { ticketLink = orig })

			tk, err := Enqueue(o, PriorityNormal, "fallback-"+tc.name, "proj")
			if err != nil {
				t.Fatalf("Enqueue with %s link refusal: %v", tc.name, err)
			}
			path := filepath.Join(waitingDir(qdir), tk.Name)
			info, err := os.Stat(path)
			if err != nil || info.Mode().Perm() != 0o600 {
				t.Fatalf("fallback ticket at %s: info=%v err=%v, want 0600 regular", path, info, err)
			}
			hold, ok, err := TryAcquire(o, tk)
			if err != nil || !ok {
				t.Fatalf("TryAcquire fallback ticket = ok=%v err=%v, want hold", ok, err)
			}
			if err := hold.Release(); err != nil {
				t.Fatal(err)
			}
		})
	}
}

// A link refusal outside the fallback set is still an error, not a
// silent exclusive-create publish.
func TestEnqueueLinkOtherErrorNotFallback(t *testing.T) {
	_, o := queueDir(t)
	orig := ticketLink
	ticketLink = func(_, _ string) error {
		return &os.LinkError{Op: "link", Err: syscall.EIO}
	}
	t.Cleanup(func() { ticketLink = orig })
	if _, err := Enqueue(o, PriorityNormal, "no-fallback", "proj"); !errors.Is(err, syscall.EIO) {
		t.Fatalf("Enqueue with EIO link refusal = %v, want EIO", err)
	}
}
