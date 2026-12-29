//go:build windows

package localdb

import "os"

// ownedByCurrentUser is always true on Windows: the per-user state folder
// is already inside the user's own profile.
func ownedByCurrentUser(os.FileInfo) bool { return true }
