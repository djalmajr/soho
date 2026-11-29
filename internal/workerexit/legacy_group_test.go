//go:build (darwin && !ios) || (linux && !android)

package workerexit

import (
	"context"
	"errors"
	"testing"
	"time"
)

func withLegacyGroupSnapshot(t *testing.T, fn legacyGroupSnapshotFunc) {
	t.Helper()
	previous := legacyGroupSnapshot
	legacyGroupSnapshot = fn
	t.Cleanup(func() { legacyGroupSnapshot = previous })
}

func withLegacySupervisorPID(t *testing.T, pid int) {
	t.Helper()
	previous := legacyGroupSupervisorPID
	legacyGroupSupervisorPID = func() int { return pid }
	t.Cleanup(func() { legacyGroupSupervisorPID = previous })
}

func legacyLeader(pid int) legacyGroupProc {
	return legacyGroupProc{pid: pid, pgid: pid, state: "S"}
}

func TestLegacyGroupSnapshotWithZeroPGIDs(t *testing.T) {
	rows, err := parseLegacyGroupSnapshot("2 0 S\n4242 4242 S+\n4243 4242 S+\n4244 4242 R\n", 4244)
	if err != nil || len(rows) != 3 || rows[0] != (legacyGroupProc{pid: 2, pgid: 0, state: "S"}) ||
		rows[1] != (legacyGroupProc{pid: 4242, pgid: 4242, state: "S+"}) ||
		rows[2] != (legacyGroupProc{pid: 4243, pgid: 4242, state: "S+"}) {
		t.Fatalf("rows=%v err=%v, want the leader and child alongside the zero-PGID row", rows, err)
	}
	withLegacyGroupSnapshot(t, func(context.Context) ([]legacyGroupProc, error) { return rows, nil })
	ctx := context.Background()
	if !LegacyGroupLeaderLive(ctx, 4242) || LegacyGroupLeaderLive(ctx, 2) || LegacyGroupLeaderLive(ctx, 4243) {
		t.Fatal("only the live positive group leader should qualify")
	}
}

func TestLegacyGroupSnapshotRejectsInvalidIDs(t *testing.T) {
	for _, line := range []string{"0 0 S", "2 -1 S", "2 +0 S", "2 ??? S", "2 0 S\n2 4000 S"} {
		if _, err := parseLegacyGroupSnapshot(line, 0); !errors.Is(err, errLegacyGroupSnapshot) {
			t.Errorf("line=%q err=%v, want errLegacyGroupSnapshot", line, err)
		}
	}
}

func TestWaitLegacyGroupDrainedOnFirstObservation(t *testing.T) {
	withLegacySupervisorPID(t, 4242)
	calls := 0
	withLegacyGroupSnapshot(t, func(context.Context) ([]legacyGroupProc, error) {
		calls++
		return []legacyGroupProc{legacyLeader(4242)}, nil
	})
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if err := waitLegacyForegroundGroupDrained(ctx, time.Millisecond); err != nil {
		t.Fatalf("drained group refused: %v", err)
	}
	if calls != 1 {
		t.Fatalf("snapshot calls=%d, want exactly one observation with no settling delay", calls)
	}
}

func TestWaitLegacyGroupWaitsForNonLeaderMember(t *testing.T) {
	const leader = 4242
	withLegacySupervisorPID(t, leader)
	witness := legacyGroupProc{pid: 4243, pgid: leader, state: "R"}
	calls := 0
	withLegacyGroupSnapshot(t, func(context.Context) ([]legacyGroupProc, error) {
		calls++
		if calls == 1 {
			return []legacyGroupProc{legacyLeader(leader), witness}, nil
		}
		return []legacyGroupProc{legacyLeader(leader)}, nil
	})
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if err := waitLegacyForegroundGroupDrained(ctx, time.Millisecond); err != nil {
		t.Fatalf("group did not drain: %v", err)
	}
	if calls != 2 {
		t.Fatalf("snapshot calls=%d, want the nonleader observation followed by a clean one", calls)
	}
}

func TestWaitLegacyGroupIgnoresOtherGroupsAndZombies(t *testing.T) {
	withLegacySupervisorPID(t, 4242)
	rows := []legacyGroupProc{
		legacyLeader(4242),
		{pid: 5000, pgid: 9000, state: "R"},  // live, unrelated group
		{pid: 5001, pgid: 9000, state: "?"},  // inconclusive, unrelated group
		{pid: 4243, pgid: 4242, state: "Z"},  // zombie in the owned group
		{pid: 4244, pgid: 4242, state: "Z+"}, // flagged zombie
	}
	withLegacyGroupSnapshot(t, func(context.Context) ([]legacyGroupProc, error) { return rows, nil })
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if err := waitLegacyForegroundGroupDrained(ctx, time.Millisecond); err != nil {
		t.Fatalf("unrelated group or known dead member blocked the drain: %v", err)
	}
}

func TestWaitLegacyGroupInconclusiveMemberIsNotDrained(t *testing.T) {
	withLegacySupervisorPID(t, 4242)
	rows := []legacyGroupProc{
		legacyLeader(4242),
		{pid: 4243, pgid: 4242, state: "?"},
	}
	withLegacyGroupSnapshot(t, func(context.Context) ([]legacyGroupProc, error) { return rows, nil })
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Millisecond)
	defer cancel()
	if err := waitLegacyForegroundGroupDrained(ctx, time.Millisecond); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err=%v, want the anchored '?' member to keep the group open until the deadline", err)
	}
}

func TestWaitLegacyGroupUnknownStateIsNotDrained(t *testing.T) {
	withLegacySupervisorPID(t, 4242)
	rows := []legacyGroupProc{
		legacyLeader(4242),
		{pid: 4243, pgid: 4242, state: "1"},
	}
	withLegacyGroupSnapshot(t, func(context.Context) ([]legacyGroupProc, error) { return rows, nil })
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Millisecond)
	defer cancel()
	if err := waitLegacyForegroundGroupDrained(ctx, time.Millisecond); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err=%v, want an unrecognized same-group state to stay inconclusive", err)
	}
}

func TestWaitLegacyGroupRefusesBadOwnership(t *testing.T) {
	cases := []struct {
		name string
		rows []legacyGroupProc
	}{
		{"empty snapshot", nil},
		{"leader missing", []legacyGroupProc{{pid: 4243, pgid: 4243, state: "S"}}},
		{"not a leader", []legacyGroupProc{{pid: 4242, pgid: 9000, state: "S"}}},
		{"zero group", []legacyGroupProc{{pid: 4242, pgid: 0, state: "S"}}},
		{"leader not live", []legacyGroupProc{{pid: 4242, pgid: 4242, state: "Z"}}},
		{"leader inconclusive", []legacyGroupProc{{pid: 4242, pgid: 4242, state: "?"}}},
		{"leader changed", []legacyGroupProc{legacyLeader(4242), {pid: 4242, pgid: 4243, state: "S"}}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			withLegacySupervisorPID(t, 4242)
			withLegacyGroupSnapshot(t, func(context.Context) ([]legacyGroupProc, error) { return tc.rows, nil })
			ctx, cancel := context.WithTimeout(context.Background(), time.Second)
			defer cancel()
			if err := waitLegacyForegroundGroupDrained(ctx, time.Millisecond); !errors.Is(err, errLegacyGroupOwner) {
				t.Fatalf("err=%v, want errLegacyGroupOwner", err)
			}
		})
	}
}

func TestWaitLegacyGroupRefusesSnapshotFailure(t *testing.T) {
	withLegacySupervisorPID(t, 4242)
	withLegacyGroupSnapshot(t, func(context.Context) ([]legacyGroupProc, error) {
		return nil, errors.New("probe failure")
	})
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if err := waitLegacyForegroundGroupDrained(ctx, time.Millisecond); !errors.Is(err, errLegacyGroupSnapshot) {
		t.Fatalf("err=%v, want errLegacyGroupSnapshot", err)
	}
}

func TestWaitLegacyGroupCancellationDuringRead(t *testing.T) {
	withLegacySupervisorPID(t, 4242)
	withLegacyGroupSnapshot(t, func(ctx context.Context) ([]legacyGroupProc, error) {
		// The snapshot finishes only after the caller's deadline, then
		// reports a perfectly clean drained group.
		<-ctx.Done()
		return []legacyGroupProc{legacyLeader(4242)}, nil
	})
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Millisecond)
	defer cancel()
	if err := waitLegacyForegroundGroupDrained(ctx, time.Millisecond); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err=%v, want the post-read deadline gate to refuse the late success", err)
	}
}

func TestWaitLegacyGroupHonoursCancellation(t *testing.T) {
	withLegacySupervisorPID(t, 4242)
	rows := []legacyGroupProc{legacyLeader(4242), {pid: 4243, pgid: 4242, state: "R"}}
	withLegacyGroupSnapshot(t, func(context.Context) ([]legacyGroupProc, error) { return rows, nil })
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Millisecond)
	defer cancel()
	if err := waitLegacyForegroundGroupDrained(ctx, time.Millisecond); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err=%v, want context deadline", err)
	}
}

func TestWaitLegacyGroupRefusesBadArguments(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if err := waitLegacyForegroundGroupDrained(ctx, 0); !errors.Is(err, errLegacyGroupArgument) {
		t.Fatalf("zero poll err=%v, want errLegacyGroupArgument", err)
	}
	withLegacySupervisorPID(t, 0)
	if err := waitLegacyForegroundGroupDrained(ctx, time.Millisecond); !errors.Is(err, errLegacyGroupArgument) {
		t.Fatalf("zero supervisor err=%v, want errLegacyGroupArgument", err)
	}
}

func TestWaitLegacyGroupDrainedOnEmptyObservation(t *testing.T) {
	calls := 0
	withLegacyGroupSnapshot(t, func(context.Context) ([]legacyGroupProc, error) {
		calls++
		return nil, nil
	})
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if err := WaitLegacyGroupDrained(ctx, 4242, time.Millisecond); err != nil {
		t.Fatalf("empty group refused the drain: %v", err)
	}
	if calls != 1 {
		t.Fatalf("snapshot calls=%d, want exactly one observation", calls)
	}
}

func TestWaitLegacyGroupDrainedWaitsForLastSameGroupMember(t *testing.T) {
	calls := 0
	withLegacyGroupSnapshot(t, func(context.Context) ([]legacyGroupProc, error) {
		calls++
		if calls == 1 {
			return []legacyGroupProc{{pid: 4243, pgid: 4242, state: "S+"}}, nil
		}
		return []legacyGroupProc{{pid: 4243, pgid: 4242, state: "Z"}}, nil
	})
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if err := WaitLegacyGroupDrained(ctx, 4242, time.Millisecond); err != nil {
		t.Fatalf("group with a reaped last member did not drain: %v", err)
	}
	if calls < 2 {
		t.Fatalf("snapshot calls=%d, want the live observation followed by a clean one", calls)
	}
}

func TestWaitLegacyGroupDrainedDeadlineKeepsLastMember(t *testing.T) {
	rows := []legacyGroupProc{{pid: 4243, pgid: 4242, state: "R"}}
	withLegacyGroupSnapshot(t, func(context.Context) ([]legacyGroupProc, error) { return rows, nil })
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Millisecond)
	defer cancel()
	if err := WaitLegacyGroupDrained(ctx, 4242, time.Millisecond); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err=%v, want the surviving group member to hold the wait until expiry", err)
	}
}

func TestWaitLegacyGroupDrainedIgnoresZombiesAndOtherGroups(t *testing.T) {
	rows := []legacyGroupProc{
		{pid: 4243, pgid: 4242, state: "Z"},
		{pid: 4244, pgid: 4242, state: "Z+"},
		{pid: 5000, pgid: 9000, state: "R"},
		{pid: 5001, pgid: 9000, state: "?"},
		{pid: 5002, pgid: 0, state: "R"},
	}
	withLegacyGroupSnapshot(t, func(context.Context) ([]legacyGroupProc, error) { return rows, nil })
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if err := WaitLegacyGroupDrained(ctx, 4242, time.Millisecond); err != nil {
		t.Fatalf("zombie or foreign group blocked the drain: %v", err)
	}
}

func TestWaitLegacyGroupDrainedInconclusiveMemberHolds(t *testing.T) {
	rows := []legacyGroupProc{{pid: 4243, pgid: 4242, state: "?"}}
	withLegacyGroupSnapshot(t, func(context.Context) ([]legacyGroupProc, error) { return rows, nil })
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Millisecond)
	defer cancel()
	if err := WaitLegacyGroupDrained(ctx, 4242, time.Millisecond); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err=%v, want an unknown same-group state to stay inconclusive", err)
	}
}

func TestWaitLegacyGroupDrainedRefusesFailedSnapshot(t *testing.T) {
	withLegacyGroupSnapshot(t, func(context.Context) ([]legacyGroupProc, error) {
		return nil, errors.New("probe failure")
	})
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if err := WaitLegacyGroupDrained(ctx, 4242, time.Millisecond); !errors.Is(err, errLegacyGroupSnapshot) {
		t.Fatalf("err=%v, want errLegacyGroupSnapshot", err)
	}
}

func TestWaitLegacyGroupDrainedCancellationDuringRead(t *testing.T) {
	withLegacyGroupSnapshot(t, func(ctx context.Context) ([]legacyGroupProc, error) {
		<-ctx.Done()
		return nil, nil
	})
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Millisecond)
	defer cancel()
	if err := WaitLegacyGroupDrained(ctx, 4242, time.Millisecond); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err=%v, want the post-read deadline to refuse a late clean snapshot", err)
	}
}

func TestWaitLegacyGroupDrainedRefusesBadArguments(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if err := WaitLegacyGroupDrained(nil, 4242, time.Millisecond); !errors.Is(err, errLegacyGroupArgument) {
		t.Fatalf("nil context err=%v, want errLegacyGroupArgument", err)
	}
	if err := WaitLegacyGroupDrained(ctx, 0, time.Millisecond); !errors.Is(err, errLegacyGroupArgument) {
		t.Fatalf("zero group err=%v, want errLegacyGroupArgument", err)
	}
	if err := WaitLegacyGroupDrained(ctx, 4242, 0); !errors.Is(err, errLegacyGroupArgument) {
		t.Fatalf("zero poll err=%v, want errLegacyGroupArgument", err)
	}
}
