package cli

import (
	"io/fs"
	"os"
)

// removeRetryHook runs after a removal failed with a permission error,
// before the folders of the copy are made writable (repaired false) and
// after it, before the second removal (repaired true); tests read the modes
// and the removal claim there, or make the second removal fail.
var removeRetryHook func(path string, repaired bool)

// makeCopyFoldersWritable gives u+rwx to the folder name inside dir and to
// every folder below it that the user owns and that lacks it (SOH-921). It
// runs only after a removal failed with a permission error. A symlink is
// never followed and a file is never changed. Each level goes through a
// descriptor of the folder above it, so an entry swapped for a link during
// the walk cannot take the change outside that folder. It is best effort:
// what it cannot fix makes the second removal fail with its own error.
func makeCopyFoldersWritable(dir *os.Root, name string) {
	info, err := dir.Lstat(name)
	if err != nil || !info.IsDir() {
		return
	}
	if info.Mode().Perm()&0o700 != 0o700 && copyFolderOwned(info) {
		keep := info.Mode() & (fs.ModePerm | fs.ModeSetuid | fs.ModeSetgid | fs.ModeSticky)
		_ = dir.Chmod(name, keep|0o700)
	}
	folder, err := dir.OpenRoot(name)
	if err != nil {
		return
	}
	defer folder.Close()
	self, err := folder.Open(".")
	if err != nil {
		return
	}
	opened, statErr := self.Stat()
	entries, _ := self.ReadDir(-1)
	_ = self.Close()
	if statErr != nil || !os.SameFile(info, opened) {
		return
	}
	for _, entry := range entries {
		if entry.IsDir() {
			makeCopyFoldersWritable(folder, entry.Name())
		}
	}
}
