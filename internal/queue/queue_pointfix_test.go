//go:build !windows

package queue

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/djalmajr/soho/internal/platform"
)

// E1: when the lock path is unlinked and recreated between flock and the
// SameFile recheck, TryAcquire counts the slot busy (no hold); with the
// seam cleared a later TryAcquire gets the slot on the new inode.
func TestSlotRecheckAfterPathRecreated(t *testing.T) {
	qdir, o := queueDir(t)
	tk, err := Enqueue(o, PriorityNormal, "waiter", "proj")
	if err != nil {
		t.Fatal(err)
	}
	afterSlotLock = func(path string) {
		_ = os.Remove(path)
		_ = os.WriteFile(path, nil, 0o600)
	}
	t.Cleanup(func() { afterSlotLock = nil })

	hold, ok, err := TryAcquire(o, tk)
	if err != nil || ok || hold != nil {
		t.Fatalf("TryAcquire with recreated path = hold=%v ok=%v err=%v, want (nil,false,nil)", hold != nil, ok, err)
	}
	afterSlotLock = nil
	hold2, ok, err := TryAcquire(o, tk)
	if err != nil || !ok {
		t.Fatalf("TryAcquire after seam cleared = ok=%v err=%v, want hold on new inode", ok, err)
	}
	defer hold2.Release()
	pathInfo, err := os.Stat(slotLockPath(qdir, 0))
	if err != nil {
		t.Fatal(err)
	}
	holdInfo, err := hold2.File.Stat()
	if err != nil {
		t.Fatal(err)
	}
	if !os.SameFile(pathInfo, holdInfo) {
		t.Fatal("hold descriptor is not the current lock file inode")
	}
}

func skipIfRoot(t *testing.T) {
	t.Helper()
	if os.Geteuid() == 0 {
		t.Skip("mode-000 lock file is still openable as root")
	}
}

func writeMode000Lock(t *testing.T, qdir string, slot int) string {
	t.Helper()
	path := slotLockPath(qdir, slot)
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0o000); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(path, 0o600) })
	return path
}

// E2: an open failure (mode 000) is returned as an error, never folded
// into busy; no hold is granted and the ticket stays waiting.
func TestSlotOpenErrorReturned(t *testing.T) {
	skipIfRoot(t)
	qdir, o := queueDir(t)
	writeMode000Lock(t, qdir, 0)
	tk, err := Enqueue(o, PriorityNormal, "waiter", "proj")
	if err != nil {
		t.Fatal(err)
	}
	hold, ok, err := TryAcquire(o, tk)
	if err == nil || ok || hold != nil {
		t.Fatalf("TryAcquire with mode-000 lock = hold=%v ok=%v err=%v, want non-nil error, no hold", hold != nil, ok, err)
	}
	if _, err := os.Stat(filepath.Join(waitingDir(qdir), tk.Name)); err != nil {
		t.Fatalf("ticket after open error: %v, want still waiting", err)
	}
}

// E3: with Slots=2 and slot 1 failing to open, TryAcquire returns the
// error and does not leave the already-locked free slot 0 locked.
func TestSlotErrorClosesFreeSlots(t *testing.T) {
	skipIfRoot(t)
	qdir, o := queueDir(t)
	o.Slots = 2
	writeMode000Lock(t, qdir, 1)
	tk, err := Enqueue(o, PriorityNormal, "waiter", "proj")
	if err != nil {
		t.Fatal(err)
	}
	hold, ok, err := TryAcquire(o, tk)
	if err == nil || ok || hold != nil {
		t.Fatalf("TryAcquire with slot-1 open error = hold=%v ok=%v err=%v, want error", hold != nil, ok, err)
	}
	// Slot 0 must be flockable at once on a fresh descriptor.
	f, err := openSlotFile(slotLockPath(qdir, 0))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	busy, ferr := tryFlock(f)
	if ferr != nil {
		t.Fatal(ferr)
	}
	if busy {
		t.Fatal("slot 0 still locked after TryAcquire error (free descriptor not closed)")
	}
}

// E4: a ticket whose JSON arrival_ns alone differs from its filename is
// ignored, while a matching ticket (positive control) still surfaces.
func TestTicketArrivalMismatchOnlyIgnored(t *testing.T) {
	qdir, _ := queueDir(t)
	o := Options{Dir: qdir, Slots: 1, Env: platform.EnvFromOS(),
		Liveness: func(pid int) (string, platform.ProcLiveness) { return "x", platform.ProcRunning }}
	now := time.Now().UTC().Truncate(time.Second)
	writeRaw := func(name string, rec Ticket) {
		data, err := json.Marshal(ticketFromTicket(rec))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(waitingDir(qdir), name), data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	// Filename arrival is `now`; JSON arrival_ns is one second later.
	// Priority and pid match the filename exactly.
	writeRaw(ticketName(PriorityNormal, now, 424242), Ticket{
		Priority: PriorityNormal, Arrival: now.Add(time.Second), PID: 424242, Identity: "x", Label: "arrival-mismatch",
	})
	// Positive control: record matches its name in every field.
	writeTicketFile(t, qdir, Ticket{
		Priority: PriorityNormal, Arrival: now, PID: 424243, Identity: "x", Label: "arrival-match-control",
	})

	snap, err := Read(o)
	if err != nil {
		t.Fatal(err)
	}
	labels := []string{}
	for _, w := range snap.Waiting {
		labels = append(labels, w.Label)
	}
	if len(labels) != 1 || labels[0] != "arrival-match-control" {
		t.Fatalf("Waiting labels = %v, want only [arrival-match-control] (arrival-mismatch ignored)", labels)
	}
	// The mismatched file is ignored, not dropped as dead: it stays on disk.
	mismatchPath := filepath.Join(waitingDir(qdir), ticketName(PriorityNormal, now, 424242))
	if _, err := os.Stat(mismatchPath); err != nil && errors.Is(err, os.ErrNotExist) {
		t.Fatal("arrival-mismatch ticket file was removed, want ignored in place")
	}
}
