package cli

import (
	"io/fs"
	"os"
)

// copyFolderOwned is always false on Windows: the mode bits there only
// mirror the read-only attribute, which does not stop a removal inside the
// folder, so no mode is changed and the second removal runs as the first.
func copyFolderOwned(fs.FileInfo) bool { return false }

// openCopyFolder never runs on Windows (copyFolderOwned).
func openCopyFolder(*os.Root, string, fs.FileInfo, fs.FileMode) bool { return false }
