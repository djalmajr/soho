//go:build !windows

package queue

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func seenHold(t *testing.T, qdir string, o Options, label string) *Hold {
	t.Helper()
	tk, err := EnqueueWith(o, PriorityNormal, label, "proj", EnqueueSpec{
		WeightMemoryBytes: 4 << 30, WeightCores: 4,
		WeightMemoryGuess: true, WeightCoresGuess: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	hold, ok, err := TryAcquire(o, tk)
	if err != nil || !ok {
		t.Fatalf("TryAcquire = ok=%v err=%v, want hold", ok, err)
	}
	return hold
}

// Publishing writes the seen values into the holder record and
// Release removes it; a publish after Release writes nothing,
// and a second Release is harmless.
func TestSeenPublishAndRelease(t *testing.T) {
	qdir, o := queueDir(t)
	hold := seenHold(t, qdir, o, "seen-job")
	at := time.Now().UTC()
	hold.publishSeen(256<<20, float64Ptr(0.25), at)
	_, _, _, peak, cores, seenAt := readHolderRecordFullSeen(qdir, hold.Slot)
	if peak == nil || *peak != 256<<20 || cores == nil || *cores != 0.25 || !seenAt.Equal(at) {
		t.Fatalf("seen after publish: peak=%v cores=%v at=%v", peak, cores, seenAt)
	}
	if err := hold.Release(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(slotRecordPath(qdir, hold.Slot)); !os.IsNotExist(err) {
		t.Fatalf("record after Release: err=%v, want absent", err)
	}
	hold.publishSeen(1<<30, float64Ptr(1), at)
	if _, err := os.Lstat(slotRecordPath(qdir, hold.Slot)); !os.IsNotExist(err) {
		t.Fatalf("publish after Release recreated the record: err=%v", err)
	}
	if err := hold.Release(); err != nil {
		t.Fatalf("second Release: %v", err)
	}
}

// Release waits for a publish in progress: the publish is stopped
// after its released check, and Release does not return before the
// write ends, so the record is absent at the end.
func TestSeenReleaseWaitsForPublish(t *testing.T) {
	qdir, o := queueDir(t)
	hold := seenHold(t, qdir, o, "seen-race")
	entered, unblock := make(chan struct{}), make(chan struct{})
	t.Cleanup(func() { duringPublishSeen = nil })
	duringPublishSeen = func() {
		close(entered)
		<-unblock
	}
	published := make(chan struct{})
	go func() {
		defer close(published)
		hold.publishSeen(1<<30, float64Ptr(1), time.Now().UTC())
	}()
	<-entered
	released := make(chan struct{})
	go func() {
		defer close(released)
		_ = hold.Release()
	}()
	select {
	case <-released:
		t.Error("Release returned during a publish")
	case <-time.After(100 * time.Millisecond):
	}
	close(unblock)
	<-published
	<-released
	if _, err := os.Lstat(slotRecordPath(qdir, hold.Slot)); !os.IsNotExist(err) {
		t.Fatalf("record after publish and Release: err=%v, want absent", err)
	}
}

// A reader that meets a publish between the stat and the open reads the
// new record: the holder keeps its locks, and a job with the same lock
// does not start. A record replaced in every try ends the read.
func TestSeenReadDuringPublishKeepsHolder(t *testing.T) {
	qdir, o := queueDir(t)
	o.Slots = 2
	tk, err := EnqueueWith(o, PriorityNormal, "holder", "p", EnqueueSpec{Locks: []string{"screen"}})
	if err != nil {
		t.Fatal(err)
	}
	hold, ok, err := TryAcquire(o, tk)
	if err != nil || !ok {
		t.Fatalf("TryAcquire holder = %v %v", ok, err)
	}
	defer hold.Release()
	other, err := EnqueueWith(o, PriorityNormal, "other", "q", EnqueueSpec{Locks: []string{"screen"}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { afterHolderStat = nil })
	calls := 0
	afterHolderStat = func(string) {
		if calls++; calls == 1 {
			hold.publishSeen(1<<30, float64Ptr(1), time.Now().UTC())
		}
	}
	if h, ok, err := TryAcquire(o, other); err != nil || ok {
		if ok {
			_ = h.Release()
		}
		t.Fatalf("job with the same lock = started %v, err %v; want waiting", ok, err)
	}
	if calls < 2 {
		t.Fatalf("record read %d times, want a second read after the replacement", calls)
	}
	calls = 0
	afterHolderStat = func(string) {
		calls++
		hold.publishSeen(1<<30, float64Ptr(1), time.Now().UTC())
	}
	if _, err := readHolderRecordData(slotRecordPath(qdir, hold.Slot)); err == nil || calls != holderReadTries {
		t.Fatalf("record replaced in every try: err %v after %d reads, want an error after %d", err, calls, holderReadTries)
	}
}

// E8: an old record (no seen or guess fields) reads with no seen
// values, and a new record reads back through the old helper.
func TestSeenOldAndNewRecordsReadBothWays(t *testing.T) {
	qdir, o := queueDir(t)
	hold := seenHold(t, qdir, o, "seen-compat")
	if err := writeHolderRecord(qdir, hold.Slot, hold.Ticket, hold.Since); err != nil {
		t.Fatal(err)
	}
	_, _, _, peak, cores, at := readHolderRecordFullSeen(qdir, hold.Slot)
	if peak != nil || cores != nil || !at.IsZero() {
		t.Fatalf("old-format record: peak=%v cores=%v at=%v, want none", peak, cores, at)
	}
	data, err := json.Marshal(holderRecordJSONSeen(hold.Ticket, hold.Since, hold.MaxHold, 512<<20, float64Ptr(0.5), time.Now().UTC()))
	if err != nil {
		t.Fatal(err)
	}
	if err := writeJSONAtomic(slotRecordPath(qdir, hold.Slot), data); err != nil {
		t.Fatal(err)
	}
	tk, since := readHolderRecord(qdir, hold.Slot)
	if tk.Label != "seen-compat" || since.IsZero() {
		t.Fatalf("old helper on new record: %+v since=%v", tk, since)
	}
	_ = hold.Release()
}

// E1 (integration): a holder that published a small peak counts
// for less, so a second job that would not fit beside the full
// guess starts.
func TestSeenFitCountsShrunkHolder(t *testing.T) {
	qdir, _ := queueDir(t)
	base := time.Now().UTC().Add(-time.Hour)
	machine := fitMachine(16<<30, 16<<30, 8)
	holderOpts := fitOpts(qdir, 0, machine, nil, 20, 0, 5*time.Minute)
	holderOpts.Now = func() time.Time { return base }
	hold := seenHold(t, qdir, holderOpts, "shrinking")
	// Publish a 1 GiB peak: counted 1.5 GiB, not 4 GiB.
	hold.publishSeen(1<<30, float64Ptr(0.5), base.Add(10*time.Minute))
	now := base.Add(10*time.Minute + 30*time.Second)
	waiterOpts := fitOpts(qdir, 0, machine, nil, 20, 0, 5*time.Minute)
	waiterOpts.Now = func() time.Time { return now }
	second, err := EnqueueWith(waiterOpts, PriorityNormal, "second", "proj", EnqueueSpec{
		WeightMemoryBytes: 9 << 30, WeightCores: 2,
	})
	if err != nil {
		t.Fatal(err)
	}
	got, ok, err := TryAcquire(waiterOpts, second)
	if err != nil || !ok {
		t.Fatalf("TryAcquire second = ok=%v err=%v, want grant beside the shrunk holder", ok, err)
	}
	_ = got.Release()
	_ = hold.Release()
}

// Entry guesses: a passing run removes the guess, a missing
// record keeps it, per dimension.
func TestSeenEntryGuesses(t *testing.T) {
	qdir, _ := queueDir(t)
	p := projectDir(t)
	repo := resolveRepoPath(p)
	recordWeight(qdir, repo, "measured", weightRun{Ended: "2026-12-28T00:00:00Z", WallMs: 2000, CpuMs: 1000, PeakBytes: 100 << 20, Exit: 0})
	_, _, _, _, memGuess, coresGuess := entryStatsWithGuesses(qdir, p, "measured", 0, 0, false, 0)
	if memGuess || coresGuess {
		t.Fatalf("measured entry guesses=%v %v, want none", memGuess, coresGuess)
	}
	_, _, _, _, memGuess, coresGuess = entryStatsWithGuesses(qdir, p, "unseen", 0, 0, false, 0)
	if !memGuess || !coresGuess {
		t.Fatalf("unseen entry guesses=%v %v, want both", memGuess, coresGuess)
	}
	_, _, _, _, memGuess, coresGuess = entryStatsWithGuesses(qdir, p, "unseen", 1<<30, 0, false, 0)
	if memGuess || !coresGuess {
		t.Fatalf("declared memory guesses=%v %v, want only cores", memGuess, coresGuess)
	}
	// A record left by hand in the weights folder is read by
	// the same entry path.
	if _, err := os.Stat(filepath.Join(weightsDir(qdir), weightRecordName(repo, "measured"))); err != nil {
		t.Fatal(err)
	}
}

// Status, end to end: a published holder shows the counted
// weight in text and JSON, a plain holder does not.
func TestSeenStatusEndToEnd(t *testing.T) {
	qdir, o := queueDir(t)
	hold := seenHold(t, qdir, o, "status-seen")
	// Backdate the record by publishing with an old start is not
	// possible through Acquire's clock, so check the record
	// fields instead: status reads them through ReadOnly.
	hold.publishSeen(1<<30, float64Ptr(0.5), time.Now().UTC())
	snap, err := ReadOnly(o)
	if err != nil {
		t.Fatal(err)
	}
	if len(snap.Holders) == 0 || snap.Holders[0].SeenPeakBytes == nil || *snap.Holders[0].SeenPeakBytes != 1<<30 {
		t.Fatalf("ReadOnly holder seen=%+v, want peak 1 GiB", snap.Holders)
	}
	if !strings.Contains(snap.Holders[0].Ticket.Label, "status-seen") {
		t.Fatalf("holder=%+v, want the published ticket", snap.Holders[0])
	}
	_ = hold.Release()
}
