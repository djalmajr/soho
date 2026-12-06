//go:build !windows

package testenv

import (
	"os"
	"syscall"
)

// sameTestHomeOwner reports whether info names a path owned by the
// current user, by the unix uid in the stat type. It is a seam the sweep
// tests override to prove a foreign home is kept.
var sameTestHomeOwner = func(info os.FileInfo) bool {
	stat, ok := info.Sys().(*syscall.Stat_t)
	return ok && int(stat.Uid) == os.Getuid()
}

// privateTestHomeParent reports whether the parent grants no group or
// other access.
func privateTestHomeParent(info os.FileInfo) bool {
	return info.Mode().Perm()&0o077 == 0
}
