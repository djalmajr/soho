package testenv

import "os"

// sameTestHomeOwner skips the owner check on Windows, where the stat
// type carries no uid; the shared temp root is per-user there anyway.
// It is a seam the sweep tests override.
var sameTestHomeOwner = func(info os.FileInfo) bool { return true }

// privateTestHomeParent skips the permission check on Windows, whose
// mode bits do not carry the directory's ACL.
func privateTestHomeParent(info os.FileInfo) bool { return true }
