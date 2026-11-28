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
