package tasks

import (
	"context"
	"testing"
	"time"
)

// localdb.Read runs its function again when another process commits during
// the read: the result of the discarded run must not stay in the answer.
func TestReadsBuildTheResultAgainOnARetry(t *testing.T) {
	env := testEnv(t)
	now := baseTime
	s := openStore(t, env, &now)
	first := mustCreate(t, s, New{Project: abs("/p"), Title: "first"})
	if _, err := s.Take(context.Background(), first, holder("/s", "a"), time.Hour); err != nil {
		t.Fatal(err)
	}
	previous := readClock
	t.Cleanup(func() { readClock = previous })
	_ = s.Close()
	// The clock of a read is called inside its transaction: a write there is
	// a commit of somebody else in the middle of the read. No store is open
	// when the read starts, so the read sees the file change and runs again.
	runs := 0
	during := func(writes ...func(*Store)) {
		runs = 0
		readClock = func() time.Time {
			runs++
			if runs <= len(writes) {
				other, err := Open(context.Background(), env, "test")
				if err != nil {
					t.Fatal(err)
				}
				other.now = func() time.Time { return now }
				writes[runs-1](other)
				_ = other.Close()
			}
			return now
		}
	}

	var second int64
	during(func(s *Store) { second = mustCreate(t, s, New{Project: abs("/p"), Title: "second"}) })
	list, err := List(context.Background(), env, abs("/p"))
	if err != nil {
		t.Fatal(err)
	}
	if runs < 2 || len(list) != 2 || list[0].ID != first || list[1].ID != second {
		t.Fatalf("List after %d runs = %+v, want tasks %d and %d after a second run", runs, list, first, second)
	}

	// The first run finds the task of the holder and is discarded; before
	// the second one looks, the holder gives it back.
	during(
		func(s *Store) { mustCreate(t, s, New{Project: abs("/p"), Title: "third"}) },
		func(s *Store) {
			if err := s.GiveBack(context.Background(), Claim{Task: first, Number: 1}); err != nil {
				t.Fatal(err)
			}
		},
	)
	if task, ok, err := Current(context.Background(), env, holder("/s", "a")); err != nil || ok || task.ID != 0 || runs < 2 {
		t.Fatalf("Current after %d runs = %+v, %v, %v; want no task after a second run", runs, task, ok, err)
	}
}

// Two takes at the same instant, and one after the clock went back: Current
// gives the task taken last, not the one with the higher number.
func TestCurrentGivesTheLastTakeOnAStoppedClock(t *testing.T) {
	env := testEnv(t)
	now := baseTime
	s := openStore(t, env, &now)
	one := mustCreate(t, s, New{Project: abs("/p"), Title: "one"})
	two := mustCreate(t, s, New{Project: abs("/p"), Title: "two"})
	who := holder("/s", "a")
	for _, id := range []int64{two, one} {
		if _, err := s.Take(context.Background(), id, who, time.Hour); err != nil {
			t.Fatal(err)
		}
	}
	if task, ok, err := Current(context.Background(), env, who); err != nil || !ok || task.ID != one {
		t.Fatalf("Current = %d, %v, %v; want %d", task.ID, ok, err, one)
	}
	if err := s.GiveBack(context.Background(), Claim{Task: two, Number: 1}); err != nil {
		t.Fatal(err)
	}
	now = now.Add(-time.Minute)
	if _, err := s.Take(context.Background(), two, who, time.Hour); err != nil {
		t.Fatal(err)
	}
	if task, ok, err := Current(context.Background(), env, who); err != nil || !ok || task.ID != two {
		t.Fatalf("Current after the clock went back = %d, %v, %v; want %d", task.ID, ok, err, two)
	}
}
