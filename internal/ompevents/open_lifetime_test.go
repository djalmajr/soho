//go:build unix

package ompevents

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestOpenClosesDescriptorOnIdentityRefusal(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "events.jsonl")
	replacement := filepath.Join(dir, "replacement.jsonl")
	originalInfo := writeOpenLifetimeFixture(t, path)
	replacementInfo := writeOpenLifetimeFixture(t, replacement)
	if os.SameFile(originalInfo, replacementInfo) {
		t.Fatal("replacement must have a distinct identity")
	}
	beforeOpenFileTestHook = func() {
		if err := os.Rename(replacement, path); err != nil {
			t.Fatalf("replace path between Lstat and open: %v", err)
		}
	}
	defer func() { beforeOpenFileTestHook = nil }()

	assertOpenRefusalClosesDescriptor(t, path, dir, replacementInfo)
	info, err := os.Lstat(path)
	if err != nil || !os.SameFile(info, replacementInfo) {
		t.Fatalf("replacement did not survive refusal at %q: %v", path, err)
	}
}

func TestOpenClosesDescriptorOnContainmentRefusal(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "allowed")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, "events.jsonl")
	info := writeOpenLifetimeFixture(t, path)
	assertOpenRefusalClosesDescriptor(t, path, dir, info)
}

func writeOpenLifetimeFixture(t *testing.T, path string) os.FileInfo {
	t.Helper()
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	info, err := os.Lstat(path)
	if err != nil {
		t.Fatal(err)
	}
	return info
}

func assertOpenRefusalClosesDescriptor(t *testing.T, path, dir string, want os.FileInfo) {
	t.Helper()
	var captured *os.File
	openRawFileTestHook = func(file *os.File) {
		captured = file
		t.Cleanup(func() { _ = file.Close() })
		info, err := file.Stat()
		if err != nil || !info.Mode().IsRegular() || !os.SameFile(info, want) {
			t.Fatalf("raw descriptor for %q does not identify the expected regular file: %v", path, err)
		}
	}
	defer func() { openRawFileTestHook = nil }()

	file, ok := Open(context.Background(), path, dir)
	if captured == nil {
		t.Fatalf("Open never reached the descriptor checks for %q", path)
	}
	if ok || file != (File{}) {
		t.Fatalf("Open(%q, %q) returned %+v, %v, want zero File and false", path, dir, file, ok)
	}
	if _, err := captured.Stat(); !errors.Is(err, os.ErrClosed) {
		t.Fatalf("refused file descriptor Stat error = %v, want os.ErrClosed", err)
	}
}
