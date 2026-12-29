//go:build !windows

package localdb

import (
	"os"
	"syscall"
)

// ownedByCurrentUser reports whether info belongs to the current user.
func ownedByCurrentUser(info os.FileInfo) bool {
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return false
	}
	return st.Uid == uint32(os.Getuid())
}
