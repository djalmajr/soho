package cli

import "io/fs"

// copyFolderOwned is always false on Windows: the mode bits there only
// mirror the read-only attribute, which does not stop a removal inside the
// folder, so no mode is changed and the second removal runs as the first.
func copyFolderOwned(fs.FileInfo) bool { return false }
