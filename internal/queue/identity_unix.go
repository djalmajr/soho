//go:build !windows

package queue

import (
	"fmt"
	"os"
	"syscall"
)

// fileIdentity returns the `<dev>:<ino>` identity of path after
// os.Stat, which follows links: case spellings, symlinks and
// Unicode forms of one folder give one answer. It returns "" when
// the folder cannot be read, so the caller falls back to the
// resolved path as a last resort.
func fileIdentity(path string) string {
	info, err := os.Stat(path)
	if err != nil {
		return ""
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return ""
	}
	return fmt.Sprintf("%d:%d", st.Dev, st.Ino)
}
