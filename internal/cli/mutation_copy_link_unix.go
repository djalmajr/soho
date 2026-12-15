//go:build unix

package cli

import (
	"fmt"
	"os"
)

// mutationCopyCreateLinkLeaf creates the link leaf on Unix through the
// *os.Root, so a parent swapped after the checks in mutationCopyCreateLink
// cannot redirect the creation outside the root. The path argument is the
// resolved pathname form, unused on Unix.
func mutationCopyCreateLinkLeaf(rootDir *os.Root, rel, path string, link mutationCopyLink) error {
	if err := rootDir.Symlink(link.Target, rel); err != nil {
		return err
	}
	info, err := rootDir.Lstat(rel)
	if err != nil {
		return err
	}
	if info.Mode()&os.ModeSymlink == 0 {
		return fmt.Errorf("link destination is not a symlink: %s", path)
	}
	if !link.Implicit {
		// The target may legitimately be a directory outside the root
		// (an explicit dependency link); root.Stat would refuse the
		// escape, so verify the resolved target by pathname as before.
		// Creation above already went through the root.
		info, err = os.Stat(path)
		if err != nil {
			return err
		}
		if !info.IsDir() {
			return fmt.Errorf("link does not resolve to a directory: %s", path)
		}
	}
	return nil
}
