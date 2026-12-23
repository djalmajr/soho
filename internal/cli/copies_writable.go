package cli

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
)

// removeRetryHook runs after a removal failed with a permission error,
// before the folders of the copy are made writable (repaired false) and
// after it, before the second removal (repaired true); tests read the modes
// and the removal claim there, or make the second removal fail.
var removeRetryHook func(path string, repaired bool)

// openFolderHook runs between the check of a folder and the change of its
// mode; tests swap the folder there. parent and name are the folder's.
var openFolderHook func(parent, name string)

// makeCopyFoldersWritable gives u+rwx to the folder name inside dir and to
// every folder below it that the user owns and that lacks it (SOH-921), and
// reports whether it changed any. It runs only after a removal failed with a
// permission error. A symlink is never followed and a file is never changed:
// openCopyFolder changes only the very folder that was checked. It is best
// effort: what it cannot fix keeps the copy, or makes the second removal
// fail with its own error.
func makeCopyFoldersWritable(dir *os.Root, name string) (changed bool) {
	info, err := dir.Lstat(name)
	if err != nil || !info.IsDir() {
		return false
	}
	if info.Mode().Perm()&0o700 != 0o700 && copyFolderOwned(info) {
		if openFolderHook != nil {
			openFolderHook(dir.Name(), name)
		}
		keep := info.Mode() & (fs.ModePerm | fs.ModeSetuid | fs.ModeSetgid | fs.ModeSticky)
		changed = openCopyFolder(dir, name, info, keep|0o700)
	}
	folder, err := dir.OpenRoot(name)
	if err != nil {
		return changed
	}
	defer folder.Close()
	self, err := folder.Open(".")
	if err != nil {
		return changed
	}
	opened, statErr := self.Stat()
	entries, _ := self.ReadDir(-1)
	_ = self.Close()
	if statErr != nil || !os.SameFile(info, opened) {
		return changed
	}
	for _, entry := range entries {
		if entry.IsDir() && makeCopyFoldersWritable(folder, entry.Name()) {
			changed = true
		}
	}
	return changed
}

// renameCopyEntry is the rename of a copy's top folder; tests replace it to
// refuse what macOS 15 refuses.
var renameCopyEntry = (*os.Root).Rename

// setCopyFolderMode is openCopyFolder for that rename; tests make it fail.
var setCopyFolderMode = openCopyFolder

// renameCopyFolder renames the folder from to to inside dir. macOS up to 15
// refuses to rename a folder that the user cannot write, even beside itself:
// the folder then gets u+rwx for the rename and its own mode back right after.
// The mode goes back because the removal that follows has to fail first on a
// closed folder: only then it runs the second decision, which sees what the
// folder hid (removeVerifiedCopy). When it cannot go back, the rename is undone.
func renameCopyFolder(dir *os.Root, from, to string) error {
	err := renameCopyEntry(dir, from, to)
	if !errors.Is(err, fs.ErrPermission) {
		return err
	}
	info, statErr := dir.Lstat(from)
	if statErr != nil || !info.IsDir() || info.Mode().Perm()&0o700 == 0o700 || !copyFolderOwned(info) {
		return err
	}
	keep := info.Mode() & (fs.ModePerm | fs.ModeSetuid | fs.ModeSetgid | fs.ModeSticky)
	if !setCopyFolderMode(dir, from, info, keep|0o700) {
		return err
	}
	if err = renameCopyEntry(dir, from, to); err != nil {
		setCopyFolderMode(dir, from, info, keep)
		return err
	}
	if setCopyFolderMode(dir, to, info, keep) {
		return nil
	}
	err = errors.New("the mode of its folder cannot be restored")
	if back := renameCopyEntry(dir, to, from); back != nil {
		return fmt.Errorf("%w, and it stays as %s: %v", err, to, back)
	}
	return err
}
