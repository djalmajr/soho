package cli

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

// [E3] SOH-502: a parent swapped for a symlink to outside between the
// check and the create must not redirect the link creation outside the
// root. On Unix the leaf is created through the *os.Root, so the swap
// yields an error and nothing appears outside; the control (no swap)
// creates the link inside the root.
func TestMutationCopyCreateLinkParentSwapRace(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the root-bound leaf is the Unix path; Windows keeps os.Symlink with post-create cleanup")
	}
	base := t.TempDir()
	root := filepath.Join(base, "copyroot")
	outside := filepath.Join(base, "outside")
	target := filepath.Join(base, "target")
	for _, dir := range []string{filepath.Join(root, "sub"), outside, target} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	handle, err := os.OpenRoot(root)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = handle.Close() })
	mutationCopyLinkBeforeCreateHook = func() {
		_ = os.Remove(filepath.Join(root, "sub"))
		_ = os.Symlink(outside, filepath.Join(root, "sub"))
	}
	t.Cleanup(func() { mutationCopyLinkBeforeCreateHook = nil })
	link := mutationCopyLink{Path: "sub/link", Target: target}
	err = mutationCopyCreateLink(handle, root, "sub/link", link)
	if err == nil {
		t.Fatalf("link creation with swapped parent succeeded; want an error")
	}
	if _, lerr := os.Lstat(filepath.Join(outside, "link")); !os.IsNotExist(lerr) {
		t.Fatalf("link created outside the root at %q (lstat err=%v); the swap redirected creation", filepath.Join(outside, "link"), lerr)
	}
	entries, readErr := os.ReadDir(outside)
	if readErr != nil {
		t.Fatal(readErr)
	}
	if len(entries) != 0 {
		t.Fatalf("outside dir gained %d entries from the swapped-parent create", len(entries))
	}

	// Control: without the swap, the same create lands inside the root.
	mutationCopyLinkBeforeCreateHook = nil
	root2 := filepath.Join(base, "copyroot2")
	if err := os.MkdirAll(filepath.Join(root2, "sub"), 0o700); err != nil {
		t.Fatal(err)
	}
	handle2, err := os.OpenRoot(root2)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = handle2.Close() })
	if err := mutationCopyCreateLink(handle2, root2, "sub/link", link); err != nil {
		t.Fatalf("control link creation: %v", err)
	}
	got, err := os.Readlink(filepath.Join(root2, "sub", "link"))
	if err != nil || got != target {
		t.Fatalf("control link target=%q err=%v; want %q", got, err, target)
	}
}
