//go:build !windows

package queue

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/djalmajr/soho/internal/platform"
)

// F1/E1: rank counts free slots, not configured slots.
func TestRankCountsFreeSlots(t *testing.T) {
	qdir, _ := queueDir(t)
	o := fitOptions(qdir, 2)
	mkHold := func(label string) (*Ticket, *Hold) {
		tk, err := Enqueue(o, PriorityNormal, label, "proj")
		if err != nil {
			t.Fatal(err)
		}
		hold, ok, err := TryAcquire(o, tk)
		if err != nil || !ok {
			t.Fatalf("acquire %s: ok=%v err=%v", label, ok, err)
		}
		return tk, hold
	}
	_, hold1 := mkHold("holder-1")
	_, hold2 := mkHold("holder-2")
	defer func() { _ = hold2.Release() }()
	if hold1.Slot == hold2.Slot {
		t.Fatalf("holders share slot %d", hold1.Slot)
	}

	rel, err := Enqueue(o, PriorityRelease, "release-waiter", "proj")
	if err != nil {
		t.Fatal(err)
	}
	norm, err := Enqueue(o, PriorityNormal, "normal-waiter", "proj")
	if err != nil {
		t.Fatal(err)
	}
	if err := hold1.Release(); err != nil {
		t.Fatal(err)
	}
	// One free slot, two live waiters: rank-1 normal must not take it.
	hold, ok, err := TryAcquire(o, norm)
	if err != nil || ok || hold != nil {
		t.Fatalf("rank-1 normal with one free slot = hold=%v ok=%v err=%v, want busy", hold != nil, ok, err)
	}
	holdR, ok, err := TryAcquire(o, rel)
	if err != nil || !ok {
		t.Fatalf("rank-0 release waiter = ok=%v err=%v, want hold", ok, err)
	}
	if err := holdR.Release(); err != nil {
		t.Fatal(err)
	}
	holdN, ok, err := TryAcquire(o, norm)
	if err != nil || !ok {
		t.Fatalf("normal waiter after release waiter done = ok=%v err=%v, want hold", ok, err)
	}
	if err := holdN.Release(); err != nil {
		t.Fatal(err)
	}
}

// F2a: slots/0.lock as a symlink is hostile/busy; the target is never locked.
func TestSlotLockSymlinkNotFollowed(t *testing.T) {
	qdir, o := queueDir(t)
	target := filepath.Join(t.TempDir(), "target.lock")
	if err := os.WriteFile(target, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, slotLockPath(qdir, 0)); err != nil {
		t.Fatal(err)
	}
	tk, err := Enqueue(o, PriorityNormal, "waiter", "proj")
	if err != nil {
		t.Fatal(err)
	}
	hold, ok, err := TryAcquire(o, tk)
	if err != nil || ok || hold != nil {
		t.Fatalf("TryAcquire with symlinked lock = hold=%v ok=%v err=%v, want busy, no error", hold != nil, ok, err)
	}
	// The symlink target must not be locked by the attempt.
	f, err := os.OpenFile(target, os.O_RDWR, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		t.Fatalf("target flock after TryAcquire = %v, want success (target never locked)", err)
	}
	// Read's held-probe must not follow the symlink either: the target is
	// locked (by this test) yet the symlinked slot reports Held=false.
	snap, err := Read(o)
	if err != nil {
		t.Fatal(err)
	}
	if len(snap.Holders) != 1 || snap.Holders[0].Held {
		t.Fatalf("Read with locked symlink target = %+v, want Held=false (never follow)", snap.Holders)
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_UN); err != nil {
		t.Fatal(err)
	}
	// Removing the symlink lets the same ticket acquire.
	if err := os.Remove(slotLockPath(qdir, 0)); err != nil {
		t.Fatal(err)
	}
	hold2, ok, err := TryAcquire(o, tk)
	if err != nil || !ok {
		t.Fatalf("TryAcquire after symlink removed = ok=%v err=%v, want hold", ok, err)
	}
	if err := hold2.Release(); err != nil {
		t.Fatal(err)
	}
}

// F2b: a descriptor locked after its path was unlinked and recreated does
// not match the current path (post-lock SameFile recheck counts it busy).
// The open→flock window inside trySlotLock has no public seam, so this
// exercises the recheck trySlotLock itself calls, with a positive control.
func TestSameFileRecheckDetachedInode(t *testing.T) {
	qdir, _ := queueDir(t)
	path := slotLockPath(qdir, 0)
	contender, err := openSlotFile(path)
	if err != nil {
		t.Fatal(err)
	}
	defer contender.Close()
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Flock(int(contender.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		t.Fatalf("flock old descriptor = %v, want success on detached inode", err)
	}
	match, err := lockedFDMatchesPath(contender, path)
	if err != nil {
		t.Fatal(err)
	}
	if match {
		t.Fatal("detached (unlinked+recreated) descriptor matched current path, want mismatch")
	}
	// Positive control: a descriptor on the current path matches.
	fresh, err := openSlotFile(path)
	if err != nil {
		t.Fatal(err)
	}
	defer fresh.Close()
	if err := syscall.Flock(int(fresh.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		t.Fatal(err)
	}
	match, err = lockedFDMatchesPath(fresh, path)
	if err != nil || !match {
		t.Fatalf("current-path descriptor match = %v, %v, want true", match, err)
	}
}

// F2c: a ticket file over 1 MiB is ignored without failing Read/TryAcquire.
func TestOversizedTicketIgnored(t *testing.T) {
	qdir, _ := queueDir(t)
	o := Options{Dir: qdir, Slots: 1, Env: platform.EnvFromOS(),
		Liveness: func(pid int) (string, platform.ProcLiveness) { return "x", platform.ProcRunning }}
	huge := strings.Repeat("x", (1<<20)+10)
	path := writeTicketFile(t, qdir, Ticket{
		Priority: PriorityRelease, Arrival: time.Now().UTC(), PID: 424242, Identity: "x", Label: huge,
	})
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Size() <= 1<<20 {
		t.Fatalf("oversized fixture is only %d bytes", info.Size())
	}
	snap, err := Read(o)
	if err != nil {
		t.Fatalf("Read with oversized ticket: %v", err)
	}
	if len(snap.Waiting) != 0 {
		t.Fatalf("oversized ticket surfaced in Waiting: %d entries", len(snap.Waiting))
	}
	mine, err := Enqueue(o, PriorityNormal, "mine", "proj")
	if err != nil {
		t.Fatal(err)
	}
	hold, ok, err := TryAcquire(o, mine)
	if err != nil || !ok {
		t.Fatalf("TryAcquire behind oversized ticket = ok=%v err=%v, want hold (oversized ignored)", ok, err)
	}
	if err := hold.Release(); err != nil {
		t.Fatal(err)
	}
}

// F3/M8b: Release removes the holder record.
func TestReleaseRemovesHolderRecord(t *testing.T) {
	qdir, o := queueDir(t)
	tk, err := Enqueue(o, PriorityNormal, "holder", "proj")
	if err != nil {
		t.Fatal(err)
	}
	hold, ok, err := TryAcquire(o, tk)
	if err != nil || !ok {
		t.Fatalf("TryAcquire = ok=%v err=%v", ok, err)
	}
	record := slotRecordPath(qdir, 0)
	if _, err := os.Stat(record); err != nil {
		t.Fatalf("holder record after acquire: %v", err)
	}
	if err := hold.Release(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(record); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("holder record after Release = %v, want gone", err)
	}
	snap, err := Read(o)
	if err != nil {
		t.Fatal(err)
	}
	if snap.Holders[0].Held || snap.Holders[0].Ticket.Label != "" {
		t.Fatalf("holder after Release = %+v, want free with zero ticket", snap.Holders[0])
	}
}

// F3/M18: holder record carries a real since_ns (and Read's Since matches).
func TestHolderRecordSinceSet(t *testing.T) {
	qdir, o := queueDir(t)
	tk, err := Enqueue(o, PriorityNormal, "holder", "proj")
	if err != nil {
		t.Fatal(err)
	}
	before := time.Now().UTC().Add(-time.Second)
	hold, ok, err := TryAcquire(o, tk)
	if err != nil || !ok {
		t.Fatalf("TryAcquire = ok=%v err=%v", ok, err)
	}
	defer hold.Release()
	data, err := os.ReadFile(slotRecordPath(qdir, 0))
	if err != nil {
		t.Fatal(err)
	}
	var raw struct {
		SinceNS int64 `json:"since_ns"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		t.Fatal(err)
	}
	if raw.SinceNS <= 0 {
		t.Fatalf("raw since_ns = %d, want > 0 (record %s)", raw.SinceNS, data)
	}
	since := time.Unix(0, raw.SinceNS).UTC()
	if since.Before(before) || since.After(time.Now().UTC().Add(time.Second)) {
		t.Fatalf("since_ns time %v outside acquire window", since)
	}
	snap, err := Read(o)
	if err != nil {
		t.Fatal(err)
	}
	if !snap.Holders[0].Since.Equal(hold.Since) {
		t.Fatalf("Read Since %v != Hold.Since %v", snap.Holders[0].Since, hold.Since)
	}
}

func countOpenFDs(t *testing.T) int {
	t.Helper()
	for _, dir := range []string{"/dev/fd", "/proc/self/fd"} {
		f, err := os.Open(dir)
		if err != nil {
			continue
		}
		// Only names are needed. ReadDir may stat a transient descriptor
		// after it closes and fail with EBADF on macOS.
		names, readErr := f.Readdirnames(-1)
		closeErr := f.Close()
		if readErr != nil || closeErr != nil {
			t.Fatalf("descriptor names in %s: read=%v close=%v", dir, readErr, closeErr)
		}
		return len(names)
	}
	t.Fatal("no fd directory (/dev/fd or /proc/self/fd) to count descriptors")
	return -1
}

// F3/M17: failed (busy) rounds leak no descriptors.
func TestNoFDLeakOnBusyRounds(t *testing.T) {
	_, o := queueDir(t)
	holder, err := Enqueue(o, PriorityNormal, "holder", "proj")
	if err != nil {
		t.Fatal(err)
	}
	hold, ok, err := TryAcquire(o, holder)
	if err != nil || !ok {
		t.Fatalf("holder TryAcquire = ok=%v err=%v", ok, err)
	}
	defer hold.Release()
	waiter, err := Enqueue(o, PriorityNormal, "waiter", "proj")
	if err != nil {
		t.Fatal(err)
	}
	before := countOpenFDs(t)
	for i := 0; i < 50; i++ {
		_, ok, err := TryAcquire(o, waiter)
		if err != nil || ok {
			t.Fatalf("busy round %d = ok=%v err=%v, want busy", i, ok, err)
		}
		if _, err := Read(o); err != nil {
			t.Fatalf("Read round %d: %v", i, err)
		}
	}
	after := countOpenFDs(t)
	if after > before {
		t.Fatalf("open descriptors grew across busy rounds: before=%d after=%d", before, after)
	}
}

// F3/M14: Acquire sleeps between rounds (bounded onWait calls in a window).
func TestAcquireSleepsBetweenRounds(t *testing.T) {
	_, o := queueDir(t)
	holder, err := Enqueue(o, PriorityNormal, "holder", "proj")
	if err != nil {
		t.Fatal(err)
	}
	hold, ok, err := TryAcquire(o, holder)
	if err != nil || !ok {
		t.Fatalf("holder TryAcquire = ok=%v err=%v", ok, err)
	}
	defer hold.Release()
	waiter, err := Enqueue(o, PriorityNormal, "waiter", "proj")
	if err != nil {
		t.Fatal(err)
	}
	calls := 0
	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(550*time.Millisecond, cancel)
	defer cancel()
	start := time.Now()
	_, err = Acquire(ctx, o, waiter, 50*time.Millisecond, func(Position) { calls++ })
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("Acquire err = %v, want context.Canceled", err)
	}
	if elapsed := time.Since(start); elapsed < 400*time.Millisecond {
		t.Fatalf("Acquire returned after %v, want it to wait ~550ms", elapsed)
	}
	if calls < 3 || calls > 25 {
		t.Fatalf("onWait calls = %d in 550ms at 50ms poll, want bounded [3,25] (sleeping between rounds)", calls)
	}
}

// F3/M5c+M22: a ticket record diverging from its filename is ignored.
func TestTicketRecordMustMatchName(t *testing.T) {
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
	base := Ticket{Priority: PriorityNormal, Arrival: now, PID: 424242, Identity: "x"}
	// Priority in JSON (release) diverges from filename priority (normal).
	r1 := base
	r1.Priority = PriorityRelease
	r1.PID = 424245
	r1.Label = "prio-mismatch"
	writeRaw(ticketName(PriorityNormal, now, 424245), r1)
	// PID in JSON diverges from filename pid.
	r2 := base
	r2.PID = 424243
	r2.Label = "pid-mismatch"
	writeRaw(ticketName(PriorityNormal, now, 424242), r2)
	// Arrival in JSON diverges from filename arrival_ns.
	r3 := base
	r3.Arrival = now.Add(time.Hour)
	r3.Label = "arrival-mismatch"
	writeRaw(ticketName(PriorityNormal, now, 424244), r3)

	snap, err := Read(o)
	if err != nil {
		t.Fatal(err)
	}
	if len(snap.Waiting) != 0 {
		labels := []string{}
		for _, w := range snap.Waiting {
			labels = append(labels, w.Label)
		}
		t.Fatalf("name/record mismatched tickets surfaced: %v", labels)
	}
}

// F3/M28: Enqueue refuses out-of-range priorities and creates nothing.
func TestEnqueueRejectsOutOfRangePriority(t *testing.T) {
	qdir, o := queueDir(t)
	for _, p := range []Priority{Priority(3), Priority(-1), Priority(99)} {
		if _, err := Enqueue(o, p, "bad", "proj"); err == nil {
			t.Fatalf("Enqueue(%d) succeeded, want error", int(p))
		}
	}
	entries, err := os.ReadDir(waitingDir(qdir))
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatalf("waiting after rejected enqueues = %v, want empty", entries)
	}
	if _, err := Enqueue(o, PriorityNormal, "good", "proj"); err != nil {
		t.Fatalf("Enqueue(normal) control: %v", err)
	}
}

// F4/E4: a stale own-pid ticket (dead process, pid reused by this process)
// is dropped by identity comparison, like any other ticket.
func TestStaleOwnPIDTicketDropped(t *testing.T) {
	qdir, _ := queueDir(t)
	o := Options{Dir: qdir, Slots: 1, Env: platform.EnvFromOS(),
		Liveness: func(pid int) (string, platform.ProcLiveness) {
			if pid == os.Getpid() {
				return "real-own-identity", platform.ProcRunning
			}
			return "", platform.ProcUnknown
		}}
	stalePath := writeTicketFile(t, qdir, Ticket{
		Priority: PriorityNormal, Arrival: time.Now().UTC().Add(-time.Hour),
		PID: os.Getpid(), Identity: "someone-else-long-dead", Label: "stale-own",
	})
	fresh, err := Enqueue(o, PriorityNormal, "fresh-own", "proj")
	if err != nil {
		t.Fatal(err)
	}
	_ = fresh
	snap, err := Read(o)
	if err != nil {
		t.Fatal(err)
	}
	if len(snap.Waiting) != 1 || snap.Waiting[0].Label != "fresh-own" {
		t.Fatalf("Waiting = %+v, want only fresh-own (stale own-pid dropped)", snap.Waiting)
	}
	if _, err := os.Stat(stalePath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("stale own-pid ticket file still present (err=%v)", err)
	}
}

// F5/E5: concurrent Enqueue at a fixed Now keeps every ticket (Link publish).
func TestConcurrentEnqueueFixedNow(t *testing.T) {
	qdir, _ := queueDir(t)
	fixed := time.Unix(1_700_000_000, 123456789).UTC()
	o := Options{Dir: qdir, Slots: 1, Env: platform.EnvFromOS(), Now: func() time.Time { return fixed }}
	const n = 16
	type result struct {
		name string
		err  error
	}
	ch := make(chan result, n)
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			tk, err := Enqueue(o, PriorityNormal, fmt.Sprintf("t-%d", i), "proj")
			if err != nil {
				ch <- result{err: err}
				return
			}
			ch <- result{name: tk.Name}
		}(i)
	}
	wg.Wait()
	close(ch)
	names := map[string]bool{}
	for r := range ch {
		if r.err != nil {
			t.Fatalf("concurrent Enqueue: %v", r.err)
		}
		if names[r.name] {
			t.Fatalf("duplicate ticket name %s", r.name)
		}
		names[r.name] = true
	}
	if len(names) != n {
		t.Fatalf("distinct ticket names = %d, want %d", len(names), n)
	}
	entries, err := os.ReadDir(waitingDir(qdir))
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != n {
		t.Fatalf("ticket files = %d, want %d (no clobber)", len(entries), n)
	}
	for name := range names {
		if _, err := os.Stat(filepath.Join(waitingDir(qdir), name)); err != nil {
			t.Fatalf("ticket %s missing: %v", name, err)
		}
	}
}

// F6/E6a: holder-record write failure surfaces as an error, no hold, slot free.
func TestHolderRecordWriteFailure(t *testing.T) {
	qdir, o := queueDir(t)
	recordPath := slotRecordPath(qdir, 0)
	if err := os.Mkdir(recordPath, 0o700); err != nil {
		t.Fatal(err)
	}
	tk, err := Enqueue(o, PriorityNormal, "waiter", "proj")
	if err != nil {
		t.Fatal(err)
	}
	hold, ok, err := TryAcquire(o, tk)
	if err == nil || ok || hold != nil {
		t.Fatalf("TryAcquire with unwritable holder record = hold=%v ok=%v err=%v, want error", hold != nil, ok, err)
	}
	// The ticket survives a TryAcquire error (only Acquire removes on error),
	// and the slot lock was freed.
	if _, err := os.Stat(filepath.Join(waitingDir(qdir), tk.Name)); err != nil {
		t.Fatalf("ticket after record-write failure: %v", err)
	}
	f, err := openSlotFile(slotLockPath(qdir, 0))
	if err != nil {
		t.Fatal(err)
	}
	busy, ferr := tryFlock(f)
	_ = f.Close()
	if ferr != nil || busy {
		t.Fatalf("slot after record-write failure busy=%v err=%v, want free", busy, ferr)
	}
	// Clearing the obstruction lets the same ticket acquire.
	if err := os.Remove(recordPath); err != nil {
		t.Fatal(err)
	}
	hold2, ok, err := TryAcquire(o, tk)
	if err != nil || !ok {
		t.Fatalf("TryAcquire after clearing record path = ok=%v err=%v, want hold", ok, err)
	}
	if err := hold2.Release(); err != nil {
		t.Fatal(err)
	}
}

// F6/E6b: Acquire removing its ticket on a non-ctx error return.
func TestAcquireErrorRemovesTicket(t *testing.T) {
	qdir, o := queueDir(t)
	if err := os.Mkdir(slotRecordPath(qdir, 0), 0o700); err != nil {
		t.Fatal(err)
	}
	tk, err := Enqueue(o, PriorityNormal, "waiter", "proj")
	if err != nil {
		t.Fatal(err)
	}
	name := tk.Name
	if _, err := Acquire(context.Background(), o, tk, 10*time.Millisecond, nil); err == nil {
		t.Fatal("Acquire with unwritable holder record succeeded, want error")
	}
	if _, err := os.Stat(filepath.Join(waitingDir(qdir), name)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("ticket file after Acquire error = %v, want gone", err)
	}
}

// F7/E7: a dropped Hold is closed by the GC and frees the slot (declared).
func TestDroppedHoldFreedByGC(t *testing.T) {
	_, o := queueDir(t)
	acquired := func() bool {
		tk, err := Enqueue(o, PriorityNormal, "gc-holder", "proj")
		if err != nil {
			t.Fatalf("Enqueue: %v", err)
		}
		hold, ok, err := TryAcquire(o, tk)
		if err != nil {
			t.Fatalf("TryAcquire: %v", err)
		}
		_ = hold.Slot // last use; hold is unreachable after this closure returns
		return ok
	}()
	if !acquired {
		t.Fatal("initial TryAcquire did not grant a hold")
	}
	waiter, err := Enqueue(o, PriorityNormal, "waiter", "proj")
	if err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		runtime.GC()
		hold, ok, err := TryAcquire(o, waiter)
		if err != nil {
			t.Fatal(err)
		}
		if ok {
			if err := hold.Release(); err != nil {
				t.Fatal(err)
			}
			return // slot freed by GC finalizer on the dropped Hold.File
		}
		if time.Now().After(deadline) {
			t.Fatal("slot still held 5s after Hold dropped and GC ran")
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// F8/E8: stale .tmp-* orphans are removed under the scan lock; fresh kept.
func TestStaleTempCleanup(t *testing.T) {
	qdir, o := queueDir(t)
	mkTemp := func(dir, name string, age time.Duration) string {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte("orphan"), 0o600); err != nil {
			t.Fatal(err)
		}
		when := time.Now().Add(-age)
		if err := os.Chtimes(path, when, when); err != nil {
			t.Fatal(err)
		}
		return path
	}
	oldW := mkTemp(waitingDir(qdir), ".tmp-old-waiting", 10*time.Minute)
	freshW := mkTemp(waitingDir(qdir), ".tmp-fresh-waiting", 0)
	oldS := mkTemp(slotsDir(qdir), ".tmp-old-slots", 10*time.Minute)
	freshS := mkTemp(slotsDir(qdir), ".tmp-fresh-slots", 0)

	if _, err := Read(o); err != nil {
		t.Fatal(err)
	}
	for _, gone := range []string{oldW, oldS} {
		if _, err := os.Stat(gone); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("stale temp %s still present after Read (err=%v)", gone, err)
		}
	}
	for _, kept := range []string{freshW, freshS} {
		if _, err := os.Stat(kept); err != nil {
			t.Fatalf("fresh temp %s removed by Read: %v", kept, err)
		}
	}
	// TryAcquire cleans up too.
	oldW2 := mkTemp(waitingDir(qdir), ".tmp-old2-waiting", 10*time.Minute)
	tk, err := Enqueue(o, PriorityNormal, "waiter", "proj")
	if err != nil {
		t.Fatal(err)
	}
	hold, ok, err := TryAcquire(o, tk)
	if err != nil || !ok {
		t.Fatalf("TryAcquire = ok=%v err=%v", ok, err)
	}
	defer hold.Release()
	if _, err := os.Stat(oldW2); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("stale temp %s still present after TryAcquire (err=%v)", oldW2, err)
	}
	if _, err := os.Stat(freshW); err != nil {
		t.Fatalf("fresh temp %s removed by TryAcquire: %v", freshW, err)
	}
}
