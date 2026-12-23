//go:build !windows

package cli

import (
	"io/fs"
	"os"
	"syscall"
)

// copyFolderOwned reports whether the current user owns the folder. The mode
// of a folder of another user cannot be changed, so it is left as it is.
func copyFolderOwned(info fs.FileInfo) bool {
	stat, ok := info.Sys().(*syscall.Stat_t)
	return ok && int(stat.Uid) == os.Geteuid()
}
