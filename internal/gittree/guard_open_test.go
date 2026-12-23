package gittree

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

// A system without an atomic no-follow open still reads a new test file, and
// still refuses a symlink or a directory in its place.
func TestReadGuardUntrackedWithoutNoFollow(t *testing.T) {
	previous := openGuardNoFollow
	openGuardNoFollow = func(string) (*os.File, error) { return nil, errors.ErrUnsupported }
	t.Cleanup(func() { openGuardNoFollow = previous })
	dir := t.TempDir()
	file := filepath.Join(dir, "a_test.go")
	if err := os.WriteFile(file, []byte("package a\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if text, ok := readGuardUntracked(file, 100); !ok || text != "package a\n" {
		t.Fatalf("regular file: %q %v", text, ok)
	}
	if _, ok := readGuardUntracked(file, 3); ok {
		t.Fatal("a file over the limit was read")
	}
	if _, ok := readGuardUntracked(dir, 100); ok {
		t.Fatal("a directory was read")
	}
	if runtime.GOOS == "windows" {
		return
	}
	link := filepath.Join(dir, "z_test.go")
	if err := os.Symlink("a_test.go", link); err != nil {
		t.Fatal(err)
	}
	if _, ok := readGuardUntracked(link, 100); ok {
		t.Fatal("a symlink was followed")
	}
}
