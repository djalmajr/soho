//go:build !windows

package cli

import (
	"fmt"
	"io/fs"
	"os"
	"runtime"
	"syscall"
)

// copyFolderOwned reports whether the current user owns the folder. The mode
// of a folder of another user cannot be changed, so it is left as it is.
func copyFolderOwned(info fs.FileInfo) bool {
	stat, ok := info.Sys().(*syscall.Stat_t)
	return ok && int(stat.Uid) == os.Geteuid()
}

// linuxOPath is Linux's O_PATH, which package syscall does not export: the
// descriptor names a folder without needing any permission on it.
const linuxOPath = 0x200000

// openCopyFolder sets the mode of the folder name inside dir, and only if it
// still is the one checked describes. The change never goes through the
// name, so a link or a file put in its place in the meantime stays intact:
//
//   - Linux: an O_PATH descriptor, compared with checked, and then its
//     /proc/self/fd entry, which leads to that folder and nowhere else.
//   - macOS: a folder without r cannot be opened there, and fchmodat without
//     following would still change a file that took its place. /.vol/<device>/
//     <inode> names the checked folder itself.
//   - elsewhere, and on a macOS volume without /.vol: a plain descriptor,
//     compared with checked, so a folder without r stays as it is.
//
// It reports whether the mode changed.
func openCopyFolder(dir *os.Root, name string, checked fs.FileInfo, mode fs.FileMode) bool {
	if stat, ok := checked.Sys().(*syscall.Stat_t); ok && runtime.GOOS == "darwin" {
		if os.Chmod(fmt.Sprintf("/.vol/%d/%d", stat.Dev, stat.Ino), mode) == nil {
			return true
		}
	}
	flags := os.O_RDONLY
	if runtime.GOOS == "linux" {
		flags = linuxOPath
	}
	folder, err := dir.OpenFile(name, flags|syscall.O_DIRECTORY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return false
	}
	defer folder.Close()
	opened, err := folder.Stat()
	if err != nil || !opened.IsDir() || !os.SameFile(checked, opened) {
		return false
	}
	if runtime.GOOS == "linux" {
		return os.Chmod(fmt.Sprintf("/proc/self/fd/%d", folder.Fd()), mode) == nil
	}
	return folder.Chmod(mode) == nil
}
