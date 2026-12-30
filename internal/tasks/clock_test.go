package tasks

import (
	"context"
	"database/sql"
	"sync"
	"testing"
	"time"

	"github.com/djalmajr/soho/internal/localdb"
)

// The clock is read after the write lock is held, not before it: a
// Take that waits for the lock must decide on the time that holds
// when the lock is free, not the time before it waited.
func TestTakeReadsClockAfterLock(t *testing.T) {
	env := testEnv(t)
	// A holder keeps the write lock; the taker's Take blocks on it.
	db, err := localdb.Open(context.Background(), env, "test")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()

	// Seed one task through a store with a fixed clock.
	seedNow := baseTime
	seed := openStore(t, env, &seedNow)
	id := mustCreate(t, seed, New{Project: abs("/p"), Title: "one"})
	claim, err := seed.Take(context.Background(), id, holder("/s", "a"), time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	_ = claim
	_ = seed.Close()

	expired := baseTime.Add(2 * time.Minute)
	var mu sync.Mutex
	current := baseTime
	once := false
	called := make(chan struct{})
	releaseNow := make(chan struct{})
	nowFn := func() time.Time {
		mu.Lock()
		v := current
		first := !once
		once = true
		mu.Unlock()
		if first {
			close(called)
			<-releaseNow
		}
		return v
	}
	setCurrent := func(v time.Time) {
		mu.Lock()
		current = v
		mu.Unlock()
	}

	store, err := Open(context.Background(), env, "test")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = store.Close() }()
	store.now = nowFn

	releaseLock := make(chan struct{})
	lockHeld := make(chan struct{})
	holderErr := make(chan error, 1)
	go func() {
		holderErr <- db.Tx(context.Background(), func(tx *sql.Tx) error {
			close(lockHeld)
			<-releaseLock
			return nil
		})
	}()
	<-lockHeld

	type takeResult struct {
		claim Claim
		err   error
	}
	done := make(chan takeResult, 1)
	go func() {
		c, err := store.Take(context.Background(), id, holder("/s", "b"), time.Minute)
		done <- takeResult{c, err}
	}()

	// Give a clock-before-lock implementation time to call now; a
	// clock-after-lock implementation is still blocked on the lock.
	select {
	case <-called:
		// now was called before the lock: advance the clock, then let
		// it return the time it captured, and free the lock.
		setCurrent(expired)
		close(releaseNow)
		close(releaseLock)
	case <-time.After(time.Second):
		// now not called yet: advance the clock and free the lock, so
		// the read happens on the expired time.
		setCurrent(expired)
		close(releaseLock)
		close(releaseNow)
	}
	res := <-done
	if res.err != nil {
		t.Fatalf("Take with the clock advanced past the lease: %v, want success", res.err)
	}
	if res.claim.Number != 2 {
		t.Fatalf("Take number = %d, want 2", res.claim.Number)
	}
	if err := <-holderErr; err != nil {
		t.Fatalf("holder Tx: %v", err)
	}
}
