//go:build !windows

package queue

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/hostpressure"
)

// TestBusyRetryDelayBoundsAndVaries checks the default busyRetryDelay
// rule directly: uniform from 1/20 to 1/5 of the poll, never less than
// 1 ms, including the 1 ms and 100 ms boundary polls.
func TestBusyRetryDelayBoundsAndVaries(t *testing.T) {
	orig := busyRetryDelay
	t.Cleanup(func() { busyRetryDelay = orig })
	for _, tc := range []struct {
		poll   time.Duration
		lo, hi time.Duration // hi is exclusive
	}{
		{poll: 2 * time.Second, lo: 100 * time.Millisecond, hi: 400 * time.Millisecond},
		{poll: 100 * time.Millisecond, lo: 5 * time.Millisecond, hi: 20 * time.Millisecond},
		{poll: 10 * time.Millisecond, lo: time.Millisecond, hi: 2 * time.Millisecond},
		{poll: time.Millisecond, lo: time.Millisecond, hi: time.Millisecond + 1},
	} {
		seen := map[time.Duration]bool{}
		for i := 0; i < 200; i++ {
			d := busyRetryDelay(tc.poll)
			if d < tc.lo || d >= tc.hi {
				t.Fatalf("busyRetryDelay(%v) = %v, want in [%v, %v)", tc.poll, d, tc.lo, tc.hi)
			}
			seen[d] = true
		}
		if tc.poll >= 100*time.Millisecond && len(seen) < 2 {
			t.Fatalf("busyRetryDelay(%v) never varied over 200 samples: %v", tc.poll, seen)
		}
	}
	if d := busyRetryDelay(0); d != time.Millisecond {
		t.Fatalf("busyRetryDelay(0) = %v, want 1ms", d)
	}
}

// TestBusyRetryAcquiresSoonAfterLockFreed: the first round finds the
// scan lock busy, the poll is long, and the job starts when the lock
// is freed, long before one poll.
func TestBusyRetryAcquiresSoonAfterLockFreed(t *testing.T) {
	qdir, o := queueDir(t)
	waiter, err := Enqueue(o, PriorityNormal, "waiter", "proj")
	if err != nil {
		t.Fatal(err)
	}
	unlock, err := core.TryLockPath(scanLockPath(qdir))
	if err != nil {
		t.Fatal(err)
	}
	orig := busyRetryDelay
	var calls atomic.Int32
	t.Cleanup(func() { busyRetryDelay = orig })
	busyRetryDelay = func(poll time.Duration) time.Duration {
		calls.Add(1)
		return 5 * time.Millisecond
	}
	time.AfterFunc(150*time.Millisecond, unlock)
	start := time.Now()
	hold, err := Acquire(context.Background(), o, waiter, 10*time.Second, nil)
	elapsed := time.Since(start)
	if err != nil || hold == nil {
		t.Fatalf("Acquire = hold=%v err=%v, want hold", hold != nil, err)
	}
	if err := hold.Release(); err != nil {
		t.Fatal(err)
	}
	if elapsed < 100*time.Millisecond {
		t.Fatalf("Acquire returned after %v, before the lock was freed", elapsed)
	}
	if elapsed >= 2*time.Second {
		t.Fatalf("Acquire took %v, want long before the 10s poll", elapsed)
	}
	if calls.Load() < 5 {
		t.Fatalf("busyRetryDelay called %d times, want at least 5 short retries", calls.Load())
	}
}

// TestBusyRetryCallsDelayEachRound: several busy rounds in a row each
// ask busyRetryDelay again, with the poll, and make no onWait call
// while the (real) poll has not passed.
func TestBusyRetryCallsDelayEachRound(t *testing.T) {
	qdir, o := queueDir(t)
	waiter, err := Enqueue(o, PriorityNormal, "waiter", "proj")
	if err != nil {
		t.Fatal(err)
	}
	unlock, err := core.TryLockPath(scanLockPath(qdir))
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()
	orig := busyRetryDelay
	var mu sync.Mutex
	var polls []time.Duration
	t.Cleanup(func() { busyRetryDelay = orig })
	busyRetryDelay = func(poll time.Duration) time.Duration {
		mu.Lock()
		polls = append(polls, poll)
		mu.Unlock()
		return time.Millisecond
	}
	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(80*time.Millisecond, cancel)
	defer cancel()
	var waits atomic.Int32
	_, err = Acquire(ctx, o, waiter, 10*time.Second, func(Position) { waits.Add(1) })
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("Acquire err = %v, want context.Canceled", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(polls) < 5 {
		t.Fatalf("busyRetryDelay called %d times, want at least 5 (one per busy round)", len(polls))
	}
	for _, p := range polls {
		if p != 10*time.Second {
			t.Fatalf("busyRetryDelay poll = %v, want 10s", p)
		}
	}
	if waits.Load() != 0 {
		t.Fatalf("onWait calls = %d in busy rounds before one poll, want 0", waits.Load())
	}
}

// TestBusyRetryDecisionRoundWaitsPoll: a round with a decision (slot
// held, scan lock free) still waits one whole poll, never the short
// busy retry.
func TestBusyRetryDecisionRoundWaitsPoll(t *testing.T) {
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
	orig := busyRetryDelay
	var calls atomic.Int32
	t.Cleanup(func() { busyRetryDelay = orig })
	busyRetryDelay = func(poll time.Duration) time.Duration {
		calls.Add(1)
		return time.Millisecond
	}
	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(350*time.Millisecond, cancel)
	defer cancel()
	var waits atomic.Int32
	start := time.Now()
	_, err = Acquire(ctx, o, waiter, 100*time.Millisecond, func(Position) { waits.Add(1) })
	elapsed := time.Since(start)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("Acquire err = %v, want context.Canceled", err)
	}
	if elapsed < 300*time.Millisecond {
		t.Fatalf("Acquire returned after %v, want it to wait ~350ms", elapsed)
	}
	if waits.Load() < 2 || waits.Load() > 5 {
		t.Fatalf("onWait calls = %d in 350ms at 100ms poll, want [2,5] (one poll between rounds)", waits.Load())
	}
	if calls.Load() != 0 {
		t.Fatalf("busyRetryDelay called %d times on decision rounds, want 0", calls.Load())
	}
}

// TestBusyRetryOnWaitAfterPoll: no onWait in busy rounds before one
// poll of them; then exactly one call with "the queue is busy" and the
// position of that moment, not the one of the last decision.
func TestBusyRetryOnWaitAfterPoll(t *testing.T) {
	qdir, o := queueDir(t)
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
	const poll = 50 * time.Millisecond
	base := time.Unix(1_700_000_000, 0).UTC()
	origClock, origDelay := machineClock, busyRetryDelay
	t.Cleanup(func() { machineClock = origClock; busyRetryDelay = origDelay })
	retries := 0
	busyRetryDelay = func(time.Duration) time.Duration { retries++; return time.Millisecond }
	var unlock func()
	passed := false
	machineClock = func() time.Time {
		if retries < 5 {
			return base
		}
		if !passed {
			// The poll passed: the report reads the position when
			// the lock is free.
			passed = true
			time.AfterFunc(20*time.Millisecond, unlock)
		}
		return base.Add(poll)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var seen []Position
	retriesAtReport := 0
	_, err = Acquire(ctx, o, waiter, poll, func(pos Position) {
		seen = append(seen, pos)
		if len(seen) == 1 {
			// The decision round. Another job enters the line, and
			// the lock is busy from here on.
			if _, err := Enqueue(o, PriorityNormal, "later", "proj"); err != nil {
				t.Errorf("enqueue later: %v", err)
			}
			var lockErr error
			if unlock, lockErr = core.TryLockPath(scanLockPath(qdir)); lockErr != nil {
				t.Errorf("taking scan lock in onWait: %v", lockErr)
				cancel()
			}
			return
		}
		retriesAtReport = retries
		cancel()
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("Acquire err = %v, want context.Canceled", err)
	}
	if len(seen) != 2 || retriesAtReport < 5 {
		t.Fatalf("onWait calls = %d with %d retries before the report, want 2 calls and at least 5 retries", len(seen), retriesAtReport)
	}
	busy := seen[1]
	if len(busy.BlockedBy) != 1 || busy.BlockedBy[0] != "the queue is busy" {
		t.Fatalf("busy onWait BlockedBy = %v, want [\"the queue is busy\"]", busy.BlockedBy)
	}
	if seen[0].Waiting != 1 || busy.Rank != 0 || busy.Waiting != 2 {
		t.Fatalf("waiting = %d then rank %d of %d, want 1 then rank 0 of 2", seen[0].Waiting, busy.Rank, busy.Waiting)
	}
}

// TestBusyRetryContextCancelsDuringShortWait: the context ends during
// a short busy wait, Acquire returns its error soon and leaves no
// ticket.
func TestBusyRetryContextCancelsDuringShortWait(t *testing.T) {
	qdir, o := queueDir(t)
	waiter, err := Enqueue(o, PriorityNormal, "waiter", "proj")
	if err != nil {
		t.Fatal(err)
	}
	name := waiter.Name
	unlock, err := core.TryLockPath(scanLockPath(qdir))
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()
	orig := busyRetryDelay
	t.Cleanup(func() { busyRetryDelay = orig })
	busyRetryDelay = func(time.Duration) time.Duration { return 10 * time.Second }
	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(100*time.Millisecond, cancel)
	defer cancel()
	start := time.Now()
	_, err = Acquire(ctx, o, waiter, 10*time.Second, nil)
	elapsed := time.Since(start)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("Acquire err = %v, want context.Canceled", err)
	}
	if elapsed >= 2*time.Second {
		t.Fatalf("Acquire took %v, want soon after cancel during the short wait", elapsed)
	}
	if _, err := os.Stat(filepath.Join(waitingDir(qdir), name)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("ticket file after cancel = %v, want gone", err)
	}
}

// TestBusyRetryFirstLineHasPosition: every round was busy since the
// start, so no decision gave a position: the report reads it, and never
// says "position 1 of 0".
func TestBusyRetryFirstLineHasPosition(t *testing.T) {
	qdir, o := queueDir(t)
	waiter, err := Enqueue(o, PriorityNormal, "waiter", "proj")
	if err != nil {
		t.Fatal(err)
	}
	unlock, err := core.TryLockPath(scanLockPath(qdir))
	if err != nil {
		t.Fatal(err)
	}
	time.AfterFunc(100*time.Millisecond, unlock)
	const poll = 10 * time.Second
	origClock := machineClock
	t.Cleanup(func() { machineClock = origClock })
	base := time.Unix(1_700_000_000, 0).UTC()
	first := true
	machineClock = func() time.Time {
		if first {
			first = false
			return base
		}
		return base.Add(poll)
	}
	var seen []Position
	hold, err := Acquire(context.Background(), o, waiter, poll, func(pos Position) { seen = append(seen, pos) })
	if err != nil {
		t.Fatal(err)
	}
	defer hold.Release()
	if len(seen) != 1 {
		t.Fatalf("onWait calls = %d, want 1", len(seen))
	}
	if seen[0].Rank != 0 || seen[0].Waiting != 1 || len(seen[0].BlockedBy) != 1 || seen[0].BlockedBy[0] != "the queue is busy" {
		t.Fatalf("busy report = rank %d of %d, %v; want rank 0 of 1, the queue is busy", seen[0].Rank, seen[0].Waiting, seen[0].BlockedBy)
	}
}

// TestBusyRetryDropsEarlierMachineState: the round before the busy ones
// was refused by the machine; the busy report does not repeat it.
func TestBusyRetryDropsEarlierMachineState(t *testing.T) {
	qdir, o := queueDir(t)
	o.MaxLoadPerCore, o.PressureWait = 1, time.Hour
	o.MachineReader = func() hostpressure.Machine { return machineLoad(60.2, 12) }
	waiter, err := Enqueue(o, PriorityNormal, "waiter", "proj")
	if err != nil {
		t.Fatal(err)
	}
	const poll = 20 * time.Millisecond
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var seen []Position
	var unlock func()
	_, err = Acquire(ctx, o, waiter, poll, func(pos Position) {
		if seen = append(seen, pos); len(seen) == 1 {
			var lockErr error
			if unlock, lockErr = core.TryLockPath(scanLockPath(qdir)); lockErr != nil {
				t.Errorf("taking the scan lock: %v", lockErr)
				cancel()
				return
			}
			time.AfterFunc(10*poll, unlock)
			return
		}
		cancel()
	})
	if !errors.Is(err, context.Canceled) || len(seen) != 2 {
		t.Fatalf("Acquire err = %v with %d reports, want canceled with 2", err, len(seen))
	}
	if !seen[0].Machine.Held || seen[1].Machine.Held {
		t.Fatalf("machine held = %v then %v, want true then false", seen[0].Machine.Held, seen[1].Machine.Held)
	}
}
