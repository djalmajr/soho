//go:build windows

package cli

import (
	"os"
	"path/filepath"
	"testing"
)

// [E1] SOH-736: a post-create check that fails on Windows must remove the
// link just created. The after-create hook deletes the target directory in
// the window between os.Symlink and the checks in
// mutationCopyCreateLinkLeaf, so the os.Stat check fails with the leaf in
// place; the created link must be gone and nothing may appear outside the
// copy root. The control (no hook) creates the link inside the root.
// Locally (non-Windows) this file is compile-checked with
// GOOS=windows; the Windows CI job runs it.
func TestSoh736MutationCopyCreatedLinkRemovedWhenPostCreateCheckFails(t *testing.T) {
	base := t.TempDir()
	probeMutationCopySiblingSymlink(t, filepath.Join(base, "probe-target"))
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
	hookRan := false
	mutationCopyLinkAfterCreateHook = func() {
		hookRan = true
		_ = os.Remove(target)
	}
	t.Cleanup(func() { mutationCopyLinkAfterCreateHook = nil })
	link := mutationCopyLink{Path: "sub/link", Target: target}
	err = mutationCopyCreateLink(handle, root, "sub/link", link)
	if !hookRan {
		t.Fatalf("after-create hook did not run; the post-create check was not faulted")
	}
	if err == nil {
		t.Fatalf("link creation with deleted target succeeded; want the post-create check to fail")
	}
	if _, lerr := os.Lstat(filepath.Join(root, "sub", "link")); !os.IsNotExist(lerr) {
		t.Fatalf("created link remains at %q after post-create failure (lstat err=%v); removeCreated did not remove it", filepath.Join(root, "sub", "link"), lerr)
	}
	entries, readErr := os.ReadDir(outside)
	if readErr != nil {
		t.Fatal(readErr)
	}
	if len(entries) != 0 {
		t.Fatalf("outside dir gained %d entries from the faulted create", len(entries))
	}
	subEntries, readErr := os.ReadDir(filepath.Join(root, "sub"))
	if readErr != nil {
		t.Fatal(readErr)
	}
	if len(subEntries) != 0 {
		t.Fatalf("copy root subdir gained %d entries from the faulted create; want the created link removed", len(subEntries))
	}

	// Control: without the fault, the same create lands inside the root.
	mutationCopyLinkAfterCreateHook = nil
	target2 := filepath.Join(base, "target2")
	if err := os.MkdirAll(target2, 0o700); err != nil {
		t.Fatal(err)
	}
	root2 := filepath.Join(base, "copyroot2")
	if err := os.MkdirAll(filepath.Join(root2, "sub"), 0o700); err != nil {
		t.Fatal(err)
	}
	handle2, err := os.OpenRoot(root2)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = handle2.Close() })
	link2 := mutationCopyLink{Path: "sub/link", Target: target2}
	if err := mutationCopyCreateLink(handle2, root2, "sub/link", link2); err != nil {
		t.Fatalf("control link creation: %v", err)
	}
	got, err := os.Readlink(filepath.Join(root2, "sub", "link"))
	if err != nil || got != target2 {
		t.Fatalf("control link target=%q err=%v; want %q", got, err, target2)
	}
}
