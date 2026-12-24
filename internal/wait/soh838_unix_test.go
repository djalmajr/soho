//go:build unix

package wait

import (
	"syscall"
	"testing"
)

func soh838Pipe(t *testing.T, name string) string {
	t.Helper()
	if err := syscall.Mkfifo(name, 0o600); err != nil {
		t.Fatal(err)
	}
	return name
}
