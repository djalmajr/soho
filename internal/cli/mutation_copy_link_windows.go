//go:build windows

package cli

import (
	"fmt"
	"os"
)

// mutationCopyLinkAfterCreateHook runs on Windows between the symlink
// creation in mutationCopyCreateLinkLeaf and its post-create checks;
// tests use it to fault a check after the leaf exists. It is nil in
// production.
var mutationCopyLinkAfterCreateHook func()

// mutationCopyCreateLinkLeaf creates the link leaf on Windows. os.Symlink
// inspects an absolute target to choose the directory flag; Root.Symlink
// cannot inspect that target. The parent checks in mutationCopyCreateLink
// precede this pathname call, and Symlink creates the leaf exclusively,
// including if it appears after Lstat. When a post-create check fails, the
// link just created is removed (only while Lstat still shows a symlink)
// before the error is returned.
func mutationCopyCreateLinkLeaf(rootDir *os.Root, rel, path string, link mutationCopyLink) error {
	if err := os.Symlink(link.Target, path); err != nil {
		return err
	}
	if mutationCopyLinkAfterCreateHook != nil {
		mutationCopyLinkAfterCreateHook()
	}
	removeCreated := func(err error) error {
		if info, lerr := os.Lstat(path); lerr == nil && info.Mode()&os.ModeSymlink != 0 {
			_ = os.Remove(path)
		}
		return err
	}
	info, err := rootDir.Lstat(rel)
	if err != nil {
		return removeCreated(err)
	}
	if info.Mode()&os.ModeSymlink == 0 {
		return removeCreated(fmt.Errorf("link destination is not a symlink: %s", path))
	}
	if !link.Implicit {
		info, err = os.Stat(path)
		if err != nil {
			return removeCreated(err)
		}
		if !info.IsDir() {
			return removeCreated(fmt.Errorf("link does not resolve to a directory: %s", path))
		}
	}
	return nil
}
