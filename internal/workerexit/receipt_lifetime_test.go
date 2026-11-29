//go:build (darwin && !ios) || (linux && !android)

package workerexit

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestReadReceiptDescriptorLifetime(t *testing.T) {
	root := ownedRoot(t)
	want := Receipt{Version: Version, Identity: Identity{
		Terminal: testTerminal, Nonce: strings.Repeat("a", 32), SupervisorPID: 100, ChildPID: 101,
	}}
	if err := writeReceipt(root, want); err != nil {
		t.Fatal(err)
	}
	fixture, err := os.Lstat(filepath.Join(root, ReceiptFile))
	if err != nil {
		t.Fatal(err)
	}

	var descriptor *os.File
	ownedRegularValidatedHook = func(file *os.File, opened os.FileInfo) {
		t.Cleanup(func() { _ = file.Close() })
		if descriptor != nil {
			t.Fatal("receipt was validated more than once")
		}
		descriptor = file
		info, err := file.Stat()
		if err != nil {
			t.Fatalf("receipt descriptor was not live after validation and the final pathname check: %v", err)
		}
		if !os.SameFile(opened, info) || !os.SameFile(fixture, info) {
			t.Fatal("receipt descriptor did not pin the opened fixture inode")
		}
	}
	defer func() { ownedRegularValidatedHook = nil }()

	got, err := ReadReceipt(context.Background(), root)
	if err != nil || got != want {
		t.Fatalf("ReadReceipt = (%+v, %v), want (%+v, nil)", got, err, want)
	}
	if descriptor == nil {
		t.Fatal("ReadReceipt did not validate the opened descriptor")
	}
	if _, err := descriptor.Stat(); !errors.Is(err, os.ErrClosed) {
		t.Fatalf("receipt descriptor stat after ReadReceipt = %v, want os.ErrClosed", err)
	}
}
