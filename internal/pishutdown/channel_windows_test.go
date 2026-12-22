//go:build windows

package pishutdown

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestIndexReadRefusesUnsupportedOnWindows keeps the Pi shutdown channel's
// fail-closed proof on Windows, where the supported path is gated out in
// channel_test.go: with a well-formed index record on disk, LookupLaunch
// still refuses because the platform has no atomic no-follow open
// (internal/platform/regular_open_other.go, where regularNoFollowFlag is 0),
// the refusal names the product's own unsupported cause, and the read touches
// nothing. A manager that cannot prove the launch never adopts it.
func TestIndexReadRefusesUnsupportedOnWindows(t *testing.T) {
	sd := t.TempDir()
	launch, err := Prepare(sd)
	if err != nil {
		t.Fatal(err)
	}
	path, err := indexPath(sd, testTerminal)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	writeRecordFile(t, path, indexRecord{Version: indexRecordVersion, Address: testTerminal, LaunchID: launch.LaunchID, Dir: launch.Dir})
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}

	got, err := LookupLaunch(sd, testTerminal)
	if got != nil || !errors.Is(err, ErrUnreadable) {
		t.Fatalf("got=%v err=%v, want the unreadable refusal", got, err)
	}
	if !strings.Contains(err.Error(), errors.ErrUnsupported.Error()) {
		t.Fatalf("err=%v, want the unsupported-operation cause", err)
	}
	if entries, readErr := os.ReadDir(filepath.Dir(path)); readErr != nil || len(entries) != 1 {
		t.Fatalf("the refused read left extra entries in the index directory: %v %v", entries, readErr)
	}
	after, err := os.ReadFile(path)
	if err != nil || string(after) != string(before) {
		t.Fatalf("the refused read changed the index record: %q %v", after, err)
	}
}

// TestIndexWithoutARecordIsNotManagedOnWindows (SOH-979): soho records no
// managed launch on Windows, so a pi worker there has no index entry and takes
// the plain close. The refusal above is only for an entry that exists.
func TestIndexWithoutARecordIsNotManagedOnWindows(t *testing.T) {
	if got, err := LookupLaunch(t.TempDir(), testTerminal); got != nil || !errors.Is(err, ErrNotManaged) {
		t.Fatalf("got=%v err=%v, want ErrNotManaged", got, err)
	}
}
