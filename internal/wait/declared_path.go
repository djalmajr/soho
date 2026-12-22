package wait

import (
	"strings"

	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/startup"
)

// DeclaredPathAbs reports whether a path that a brief or a report names is
// absolute on the platform soho runs on. The Worktree:, Review:, Previous:
// and Reference: readers and the cited-path scan share it, in this package
// and in internal/dispatch, so one line reads the same everywhere.
//
// For a drive or a share path it gives filepath.IsAbs's answer, with the
// platform as a value (startup.CurrentPlatform), so a test on macOS can prove
// the Windows reading: there a path is absolute with a drive and a separator
// (D:\a or D:/a) or as a share (\\server\share). A path that starts with a
// single separator names no drive, so it is not absolute on Windows.
func DeclaredPathAbs(value string) bool {
	if startup.CurrentPlatform() != "win32" {
		return strings.HasPrefix(value, "/")
	}
	slash := strings.ReplaceAll(value, `\`, "/")
	if len(slash) >= 3 && slash[1] == ':' && slash[2] == '/' {
		return true
	}
	share, isShare := strings.CutPrefix(slash, "//")
	server, rest, hasShare := strings.Cut(share, "/")
	return isShare && server != "" && hasShare && rest != "" && rest[0] != '/'
}

// citedPathInside reports whether a cited path is dir or stands under it.
// Both sides fold through platform.CanonPath, so on Windows a separator or a
// letter case that differs still names the same file.
func citedPathInside(cited, dir string) bool {
	goos := startup.CurrentPlatform()
	return platform.PathInside(platform.CanonPath(cited, goos), platform.CanonPath(dir, goos), goos)
}
