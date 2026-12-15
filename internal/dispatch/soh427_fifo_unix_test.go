//go:build unix

package dispatch

import (
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

func TestSoh427RefusesFIFOInheritTarget(t *testing.T) {
	root := t.TempDir()
	fifo := filepath.Join(root, "fifo.md")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Skipf("mkfifo unavailable: %v", err)
	}
	briefPath := filepath.Join(root, "brief.md")
	body := "# Goal\nDo it.\n# Expected result\nDone.\n# Owned files\n- inherit: " + fifo + "\n# Forbidden\nNo commit or push.\n# Report\nDone.\n"
	soh427Write(t, briefPath, body)
	_, _, failures := ExpandInheritOwned(briefPath, body, nil)
	if len(failures) != 1 || !strings.Contains(failures[0], "not a regular file") {
		t.Fatalf("failures=%q want not-a-regular-file for the FIFO", failures)
	}
}
