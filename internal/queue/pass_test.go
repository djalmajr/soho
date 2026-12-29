//go:build !windows

package queue

import (
	"testing"
	"time"
)

// passSetup builds the aged-blocker line shared by the pass
// tests: one holder of 6 GiB and 2 cores, and a big job of
// 10 GiB and 2 cores that arrived 10 minutes ago (past the
// 5-minute pressure maximum). The big job does not fit beside
// the holder (6+10 > 12.8 GiB capacity), and a small job of
// 2 GiB fits beside both.
func passSetup(t *testing.T) (Options, *Hold, *Ticket) {
	t.Helper()
	qdir, _ := queueDir(t)
	now := time.Unix(1_700_000_000, 0).UTC()
	o := fitOpts(qdir, 0, fitMachine(16<<30, 16<<30, 8), nil, 20, 0, 5*time.Minute)
	o.Now = func() time.Time { return now }
	ha := mustAcquireW(t, o, enqueuePid(t, o, "holder", 4242, 6<<30, 2, now))
	big := enqueuePid(t, o, "big", 4243, 10<<30, 2, now.Add(-10*time.Minute))
	return o, ha, big
}

func passSmall(t *testing.T, o Options, now time.Time, pid int) *Ticket {
	t.Helper()
	return enqueuePid(t, o, "small", pid, 2<<30, 2, now)
}

// E1: a small job passes an aged big one that it does not delay,
// and the big one starts as soon as the holder ends, beside the
// small one.
func TestPassSmallPassesAgedBig(t *testing.T) {
	o, ha, big := passSetup(t)
	now := time.Unix(1_700_000_000, 0).UTC()
	mustNotAcquireW(t, o, big)
	small := passSmall(t, o, now, 4244)
	h := mustAcquireW(t, o, small)
	_ = ha.Release()
	// Beside the small one the big one fits, and it starts
	// when the holder ends, as it would have without the pass.
	hb := mustAcquireW(t, o, big)
	_ = h.Release()
	_ = hb.Release()
}

// E1.1: the big one also asks for a lock the small one does not;
// the small one still passes.
func TestPassSmallPassesBigWithLock(t *testing.T) {
	qdir, _ := queueDir(t)
	now := time.Unix(1_700_000_000, 0).UTC()
	o := fitOpts(qdir, 0, fitMachine(16<<30, 16<<30, 8), nil, 20, 0, 5*time.Minute)
	o.Now = func() time.Time { return now }
	ha := mustAcquireW(t, o, enqueuePid(t, o, "holder", 4242, 6<<30, 2, now))
	o.Now = func() time.Time { return now.Add(-10 * time.Minute) }
	big := enqueueSpec(t, o, "big", EnqueueSpec{Locks: []string{"screen"}, WeightMemoryBytes: 10 << 30, WeightCores: 2})
	o.Now = func() time.Time { return now }
	mustNotAcquireW(t, o, big)
	small := enqueuePid(t, o, "small", 4244, 2<<30, 2, now)
	h := mustAcquireW(t, o, small)
	_ = h.Release()
	_ = ha.Release()
	_ = mustAcquireW(t, o, big).Release()
}

// E1.1: the small one is --short; it still passes.
func TestPassShortSmallPassesAgedBig(t *testing.T) {
	o, ha, big := passSetup(t)
	mustNotAcquireW(t, o, big)
	small := enqueueSpec(t, o, "small", EnqueueSpec{Short: true, WeightMemoryBytes: 2 << 30, WeightCores: 2})
	_ = mustAcquireW(t, o, small).Release()
	_ = ha.Release()
	_ = mustAcquireW(t, o, big).Release()
}

// E1.1: a higher-priority small one goes in front of the aged
// big one by order, and the big one starts when the holder ends.
func TestPassReleaseSmallPassesAgedBig(t *testing.T) {
	qdir, _ := queueDir(t)
	now := time.Unix(1_700_000_000, 0).UTC()
	o := fitOpts(qdir, 0, fitMachine(16<<30, 16<<30, 8), nil, 20, 0, 5*time.Minute)
	o.Now = func() time.Time { return now }
	ha := mustAcquireW(t, o, enqueuePid(t, o, "holder", 4242, 6<<30, 2, now))
	big := enqueuePid(t, o, "big", 4243, 10<<30, 2, now.Add(-10*time.Minute))
	rel, err := EnqueueWith(o, PriorityRelease, "release", "proj", EnqueueSpec{WeightMemoryBytes: 2 << 30, WeightCores: 2})
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(2 * time.Millisecond)
	_ = mustAcquireW(t, o, rel).Release()
	_ = ha.Release()
	_ = mustAcquireW(t, o, big).Release()
}

// E1.1: two big ones in line; only the first is protected, the
// small one passes it, and the first big one starts before the
// second.
func TestPassTwoBigOnesFirstProtected(t *testing.T) {
	o, ha, big1 := passSetup(t)
	now := time.Unix(1_700_000_000, 0).UTC()
	big2 := enqueuePid(t, o, "big-2", 4245, 10<<30, 2, now.Add(-9*time.Minute))
	mustNotAcquireW(t, o, big1)
	mustNotAcquireW(t, o, big2)
	small := passSmall(t, o, now, 4244)
	h := mustAcquireW(t, o, small)
	_ = ha.Release()
	h1 := mustAcquireW(t, o, big1)
	mustNotAcquireW(t, o, big2)
	_ = h1.Release()
	_ = h.Release()
	_ = big2.Remove()
}

// E2: memory by weight. A 4 GiB job fits beside the holder but
// 10+4 > 12.8 GiB beside the big one once the holder ends.
func TestPassMemoryByWeightBlocks(t *testing.T) {
	o, ha, big := passSetup(t)
	now := time.Unix(1_700_000_000, 0).UTC()
	mustNotAcquireW(t, o, big)
	small := enqueuePid(t, o, "small", 4244, 4<<30, 2, now)
	mustNotAcquireW(t, o, small)
	pos, err := currentPosition(o, small)
	if err != nil {
		t.Fatal(err)
	}
	if len(pos.BlockedBy) != 1 || pos.BlockedBy[0] != `waiting for earlier job "big"` {
		t.Fatalf("BlockedBy=%v, want waiting for earlier job", pos.BlockedBy)
	}
	_ = ha.Release()
	_ = mustAcquireW(t, o, big).Release()
	_ = small.Remove()
}

// E2: cores. The holder has 4 cores, the big one 6, the small
// one 1: the small one fits beside the holder, but 6+1 > 6.4
// cores beside the big one.
func TestPassCoresBlock(t *testing.T) {
	qdir, _ := queueDir(t)
	now := time.Unix(1_700_000_000, 0).UTC()
	o := fitOpts(qdir, 0, fitMachine(16<<30, 16<<30, 8), nil, 20, 0, 5*time.Minute)
	o.Now = func() time.Time { return now }
	ha := mustAcquireW(t, o, enqueuePid(t, o, "holder", 4242, 1<<30, 4, now))
	big := enqueuePid(t, o, "big", 4243, 1<<30, 6, now.Add(-10*time.Minute))
	mustNotAcquireW(t, o, big)
	small := enqueuePid(t, o, "small", 4244, 1<<30, 1, now)
	mustNotAcquireW(t, o, small)
	_ = ha.Release()
	_ = mustAcquireW(t, o, big).Release()
	_ = small.Remove()
}

// E2: memory really available (check 3). Two holders use 0, so
// freeNow(H) = 12 - 3.2 - 7 = 1.8 GiB; the 7 GiB big one and
// the 1 GiB small one both fit the sums beside the holders,
// and the small one fits check 3 beside both, but beside only
// the 1 GiB holder check 3 leaves 7.8 GiB and 7+1 > 7.8 is
// false only through the check-3 term of the pass: without it
// the sums (1+7+1) would pass. The small one must not pass.
func TestPassCheck3Blocks(t *testing.T) {
	qdir, _ := queueDir(t)
	now := time.Unix(1_700_000_000, 0).UTC()
	o := fitOpts(qdir, 0, fitMachine(16<<30, 12<<30, 8), nil, 20, 0, 5*time.Minute)
	o.Now = func() time.Time { return now }
	ha := mustAcquireW(t, o, enqueuePid(t, o, "holder-a", 4242, 6<<30, 2, now))
	hb := mustAcquireW(t, o, enqueuePid(t, o, "holder-b", 4243, 1<<30, 1, now))
	big := enqueuePid(t, o, "big", 4244, 7<<30, 2, now.Add(-10*time.Minute))
	mustNotAcquireW(t, o, big)
	small := enqueuePid(t, o, "small", 4245, 1<<30, 1, now)
	mustNotAcquireW(t, o, small)
	_ = ha.Release()
	_ = mustAcquireW(t, o, big).Release()
	_ = hb.Release()
	_ = small.Remove()
}

// E2: the slot limit, isolated on the pass function: with two
// holders and a limit of 2, the big one fits beside one holder
// but beside that holder plus the small one it needs 3 slots.
func TestPassSlotLimitBlocks(t *testing.T) {
	c := capacityFromMachine(fitMachine(64<<30, 64<<30, 16), 20)
	held := []Holder{
		{Held: true, Ticket: Ticket{WeightMemoryBytes: 1 << 30, WeightCores: 1}},
		{Held: true, Ticket: Ticket{WeightMemoryBytes: 1 << 30, WeightCores: 1}},
	}
	big := Ticket{WeightMemoryBytes: 1 << 30, WeightCores: 1}
	small := Ticket{WeightMemoryBytes: 1 << 30, WeightCores: 1}
	if doesNotDelay(big, small, held, nil, c, 2, time.Now(), nil, nil, false) {
		t.Fatal("doesNotDelay with limit 2 and two holders = true, want false")
	}
	if doesNotDelay(big, small, held, nil, c, 3, time.Now(), nil, nil, false) {
		t.Fatal("doesNotDelay with limit 3 and two holders = true, want false: big beside both plus small needs 4 slots")
	}
	if !doesNotDelay(big, small, held, nil, c, 4, time.Now(), nil, nil, false) {
		t.Fatal("doesNotDelay with limit 4 and two holders = false, want true")
	}
}

// E2.1: the small one would delay the big one after the end of
// only one of two running jobs, not of the other. The big one
// (10 GiB) fits beside the 1 GiB holder but not beside the
// 6 GiB one; beside the 1 GiB holder plus the small one (12
// GiB) it still fits, so this case passes through that subset
// and is stopped by the empty subset (10+2 > 12.8). The
// direct form below makes the single-end subset the blocker:
// with the 6 GiB holder the big one does not fit at all, and
// with only the 1 GiB holder left it fits alone but not
// beside the small one when the capacity is 11 GiB.
func TestPassSingleEndSubsetBlocks(t *testing.T) {
	qdir, _ := queueDir(t)
	now := time.Unix(1_700_000_000, 0).UTC()
	o := fitOpts(qdir, 0, fitMachine(16<<30, 16<<30, 8), nil, 20, 0, 5*time.Minute)
	o.Now = func() time.Time { return now }
	ha := mustAcquireW(t, o, enqueuePid(t, o, "holder-a", 4242, 6<<30, 2, now))
	hb := mustAcquireW(t, o, enqueuePid(t, o, "holder-b", 4243, 1<<30, 1, now))
	big := enqueuePid(t, o, "big", 4244, 10<<30, 2, now.Add(-10*time.Minute))
	mustNotAcquireW(t, o, big)
	small := enqueuePid(t, o, "small", 4245, 2<<30, 2, now)
	mustNotAcquireW(t, o, small)
	_ = ha.Release()
	_ = mustAcquireW(t, o, big).Release()
	_ = hb.Release()
	_ = small.Remove()
}

func TestDoesNotDelaySingleEndSubset(t *testing.T) {
	// Capacity 11 GiB, 6.4 cores (16 GiB, 8 cores, 31% reserve
	// gives 11.04 GiB; use a hand-built capacity for exactness).
	c := capacity{MemoryBytes: 11 << 30, Cores: 6.4, ReserveBytes: 5 << 30, MemoryOK: true, CoresOK: true}
	held := []Holder{
		{Held: true, Ticket: Ticket{WeightMemoryBytes: 6 << 30, WeightCores: 2}},
		{Held: true, Ticket: Ticket{WeightMemoryBytes: 1 << 30, WeightCores: 1}},
	}
	big := Ticket{WeightMemoryBytes: 10 << 30, WeightCores: 2}
	small := Ticket{WeightMemoryBytes: 2 << 30, WeightCores: 2}
	// K={1 GiB holder}: big fits (11), big+small does not (13).
	// K={6 GiB holder}: big does not fit (16), so that end is
	// not the blocker. The pass must fail.
	if doesNotDelay(big, small, held, nil, c, 0, time.Now(), nil, nil, false) {
		t.Fatal("doesNotDelay = true, want false: single-end subset delays the big one")
	}
	// A small one of 1 GiB fits beside the 1 GiB holder with the
	// big one (12 > 11) — still false; 0.5 GiB fits (11.5 > 11)
	// also false. Use a big one of 9 GiB: beside the 1 GiB
	// holder (10) and beside it plus a 1 GiB small one (11).
	big9 := Ticket{WeightMemoryBytes: 9 << 30, WeightCores: 2}
	small1 := Ticket{WeightMemoryBytes: 1 << 30, WeightCores: 1}
	if !doesNotDelay(big9, small1, held, nil, c, 0, time.Now(), nil, nil, false) {
		t.Fatal("doesNotDelay(9 GiB, 1 GiB) = false, want true: both single-end subsets fit")
	}
}

// E3: a big job above the capacity is passed by nobody after
// the maximum, and starts when the others end.
func TestPassAboveCapacityPassedByNobody(t *testing.T) {
	qdir, _ := queueDir(t)
	now := time.Unix(1_700_000_000, 0).UTC()
	o := fitOpts(qdir, 0, fitMachine(16<<30, 16<<30, 8), nil, 20, 0, 5*time.Minute)
	o.Now = func() time.Time { return now }
	ha := mustAcquireW(t, o, enqueuePid(t, o, "holder", 4242, 6<<30, 2, now))
	big := enqueuePid(t, o, "big", 4243, 32<<30, 8, now.Add(-10*time.Minute))
	mustNotAcquireW(t, o, big)
	small := enqueuePid(t, o, "small", 4244, 2<<30, 2, now)
	mustNotAcquireW(t, o, small)
	pos, err := currentPosition(o, small)
	if err != nil {
		t.Fatal(err)
	}
	if len(pos.BlockedBy) != 1 || pos.BlockedBy[0] != `waiting for earlier job "big"` {
		t.Fatalf("BlockedBy=%v, want waiting for earlier job", pos.BlockedBy)
	}
	_ = ha.Release()
	_ = mustAcquireW(t, o, big).Release()
	_ = small.Remove()
}

// E4: a row of small jobs, one after another, never keeps the
// big one waiting: each small one ends before the holder, and
// the big one starts as soon as the holder ends.
func TestPassRowOfSmallJobs(t *testing.T) {
	o, ha, big := passSetup(t)
	now := time.Unix(1_700_000_000, 0).UTC()
	for _, pid := range []int{4244, 4245} {
		small := enqueuePid(t, o, "small", pid, 2<<30, 2, now)
		_ = mustAcquireW(t, o, small).Release()
	}
	_ = ha.Release()
	_ = mustAcquireW(t, o, big).Release()
}

// E4.1: the small one ends after the running job. The big one
// starts beside the small one when the holder ends.
func TestPassSmallEndsAfterHolder(t *testing.T) {
	o, ha, big := passSetup(t)
	now := time.Unix(1_700_000_000, 0).UTC()
	small := passSmall(t, o, now, 4244)
	h := mustAcquireW(t, o, small)
	_ = ha.Release()
	_ = mustAcquireW(t, o, big).Release()
	_ = h.Release()
}

// E5: with pressureWait 0, nobody passes even when the pass
// would otherwise hold.
func TestPassPressureWaitZeroNobodyPasses(t *testing.T) {
	qdir, _ := queueDir(t)
	now := time.Unix(1_700_000_000, 0).UTC()
	o := fitOpts(qdir, 0, fitMachine(16<<30, 16<<30, 8), nil, 20, 0, 0)
	o.Now = func() time.Time { return now }
	ha := mustAcquireW(t, o, enqueuePid(t, o, "holder", 4242, 6<<30, 2, now))
	big := enqueuePid(t, o, "big", 4243, 10<<30, 2, now.Add(-10*time.Minute))
	mustNotAcquireW(t, o, big)
	small := enqueuePid(t, o, "small", 4244, 2<<30, 2, now)
	mustNotAcquireW(t, o, small)
	_ = ha.Release()
	_ = mustAcquireW(t, o, big).Release()
	_ = small.Remove()
}

// E5: with 13 running jobs nobody passes; with 12, the pass
// can hold.
func TestPassMoreThanTwelveRunningNobodyPasses(t *testing.T) {
	c := capacityFromMachine(fitMachine(1024<<30, 1024<<30, 64), 20)
	now := time.Now()
	big := Ticket{WeightMemoryBytes: 1 << 30, WeightCores: 1}
	small := Ticket{WeightMemoryBytes: 1 << 30, WeightCores: 1}
	mkHeld := func(n int) []Holder {
		held := make([]Holder, n)
		for i := range held {
			held[i] = Holder{Held: true, Ticket: Ticket{WeightMemoryBytes: 1 << 30, WeightCores: 1}}
		}
		return held
	}
	if doesNotDelay(big, small, mkHeld(13), nil, c, 0, now, nil, nil, false) {
		t.Fatal("doesNotDelay with 13 running = true, want false")
	}
	if !doesNotDelay(big, small, mkHeld(12), nil, c, 0, now, nil, nil, false) {
		t.Fatal("doesNotDelay with 12 running = false, want true")
	}
}

// E4: only the whole set H checked, or only one job leaving
// at a time, would let a small one through that a two-job
// departure delays. Two holders of 4 GiB each; the big one
// of 8 GiB fits beside one holder (12) and beside both
// (16 > 12.8, blocked), and beside one holder plus the small
// one (2 GiB) it needs 14. The pass must fail through the
// one-holder subsets, which both single-end and whole-set
// checks see; the discriminating case is the empty subset:
// big+small = 10 fits, so a check of H alone (16) would say
// antecedent false and pass, and a check of single ends alone
// would also fail here — the empty subset is what the
// hand-built capacity below isolates.
func TestPassEmptySubsetIsJudged(t *testing.T) {
	c := capacity{MemoryBytes: 12 << 30, Cores: 6.4, ReserveBytes: 4 << 30, MemoryOK: true, CoresOK: true}
	held := []Holder{
		{Held: true, Ticket: Ticket{WeightMemoryBytes: 4 << 30, WeightCores: 1}},
		{Held: true, Ticket: Ticket{WeightMemoryBytes: 4 << 30, WeightCores: 1}},
	}
	big := Ticket{WeightMemoryBytes: 8 << 30, WeightCores: 2}
	// Beside one holder: 12 fits, beside one plus a 2 GiB
	// small one: 14 > 12, so the pass fails.
	small2 := Ticket{WeightMemoryBytes: 2 << 30, WeightCores: 1}
	if doesNotDelay(big, small2, held, nil, c, 0, time.Now(), nil, nil, false) {
		t.Fatal("doesNotDelay(big 8, small 2) = true, want false")
	}
	// Beside one holder plus a 1 GiB small one: 13 > 12, still
	// false; beside none, 9 fits. A 1 GiB small one must fail.
	small1 := Ticket{WeightMemoryBytes: 1 << 30, WeightCores: 1}
	if doesNotDelay(big, small1, held, nil, c, 0, time.Now(), nil, nil, false) {
		t.Fatal("doesNotDelay(big 8, small 1) = true, want false")
	}
	// A big one of 7 GiB with a 1 GiB small one: beside one
	// holder 11, plus small 12 fits, beside both 15 blocked.
	// The pass holds through every subset.
	big7 := Ticket{WeightMemoryBytes: 7 << 30, WeightCores: 2}
	if !doesNotDelay(big7, small1, held, nil, c, 0, time.Now(), nil, nil, false) {
		t.Fatal("doesNotDelay(big 7, small 1) = false, want true")
	}
}

// E3/E4: only the empty subset discriminates. The big one of
// 10 GiB beside one 4 GiB holder already exceeds the 12 GiB
// capacity, so every non-empty subset is skipped by the
// antecedent, and only the empty subset (10+3 > 12) stops the
// small one. Skipping the empty subset, or checking only
// subsets with one job leaving, would pass it.
func TestPassOnlyEmptySubsetDiscriminates(t *testing.T) {
	c := capacity{MemoryBytes: 12 << 30, Cores: 6.4, ReserveBytes: 4 << 30, MemoryOK: true, CoresOK: true}
	held := []Holder{
		{Held: true, Ticket: Ticket{WeightMemoryBytes: 4 << 30, WeightCores: 1}},
		{Held: true, Ticket: Ticket{WeightMemoryBytes: 4 << 30, WeightCores: 1}},
	}
	if doesNotDelay(Ticket{WeightMemoryBytes: 10 << 30, WeightCores: 2}, Ticket{WeightMemoryBytes: 3 << 30, WeightCores: 1}, held, nil, c, 0, time.Now(), nil, nil, false) {
		t.Fatal("doesNotDelay(big 10, small 3) = true, want false through the empty subset")
	}
}

// The pass reads the uses of granted jobs as zero: a granted
// job counts its weight in the subsets, like a running one.
func TestDoesNotDelayGrantedCountsAsRunning(t *testing.T) {
	c := capacity{MemoryBytes: 12 << 30, Cores: 6.4, ReserveBytes: 4 << 30, MemoryOK: true, CoresOK: true}
	granted := []Ticket{{WeightMemoryBytes: 4 << 30, WeightCores: 1}}
	big := Ticket{WeightMemoryBytes: 8 << 30, WeightCores: 2}
	small := Ticket{WeightMemoryBytes: 1 << 30, WeightCores: 1}
	// Beside the granted job: 12 fits, plus the small one: 13.
	if doesNotDelay(big, small, nil, granted, c, 0, time.Now(), nil, nil, false) {
		t.Fatal("doesNotDelay with a granted 4 GiB job = true, want false")
	}
	if !doesNotDelay(Ticket{WeightMemoryBytes: 7 << 30, WeightCores: 2}, small, nil, granted, c, 0, time.Now(), nil, nil, false) {
		t.Fatal("doesNotDelay(big 7, granted 4) = false, want true")
	}
}

// A holder that uses more than its weight frees all of that when it
// ends, and a set that the big job does not fit beside says nothing.
// Available 12, reserve 4, growth 3 (the holder without a process):
// 5 are free now. The big one (7) fits only after the grown holder ends,
// when 5 + 5 = 10 are free, and then the small one (1) fits too. With
// its weight alone, 5 + 2 = 7 would be free, and the pass denied.
func TestDoesNotDelayGrownHolderFreesItsUse(t *testing.T) {
	c := capacity{MemoryBytes: 12 << 30, Cores: 6.4, ReserveBytes: 4 << 30, MemoryOK: true, CoresOK: true}
	held := []Holder{
		{Held: true, Ticket: Ticket{PID: 201, WeightMemoryBytes: 2 << 30, WeightCores: 1}},
		{Held: true, Ticket: Ticket{PID: 202, WeightMemoryBytes: 3 << 30, WeightCores: 1}},
	}
	uses := map[int]int64{201: 5 << 30}
	available := int64(12 << 30)
	big := Ticket{WeightMemoryBytes: 7 << 30, WeightCores: 1}
	if !doesNotDelay(big, Ticket{WeightMemoryBytes: 1 << 30, WeightCores: 1}, held, nil, c, 0, time.Now(), uses, &available, true) {
		t.Fatal("pass denied, want allowed: the grown holder frees 5 GiB when it ends")
	}
	if doesNotDelay(big, Ticket{WeightMemoryBytes: 4 << 30, WeightCores: 1}, held, nil, c, 0, time.Now(), uses, &available, true) {
		t.Fatal("pass allowed, want denied: 7 + 4 is more than the 10 GiB free after the grown holder ends")
	}
}
