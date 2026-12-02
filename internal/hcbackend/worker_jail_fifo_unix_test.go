//go:build unix

package hcbackend

import (
	"syscall"
	"testing"
)

// makeFifo places the named pipe used by the commondir refusal fixture as
// a Go fixture, no shell involved. Named pipes are a unix concept; the
// non-unix build ships a skipping stub so the package still compiles.
func makeFifo(t *testing.T, path string) {
	t.Helper()
	if err := syscall.Mkfifo(path, 0o644); err != nil {
		t.Fatal(err)
	}
}
