//go:build !windows

package queue

import (
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/djalmajr/soho/internal/hostpressure"
	"github.com/djalmajr/soho/internal/platform"
)

// fitMachine is a fake machine reading for fit tests: total and
// available memory in bytes, and a logical CPU count. The load is
// zero and the memory level normal, so the machine check never
// holds a job.
func fitMachine(total, avail int64, cpus int) hostpressure.Machine {
	return hostpressure.Machine{
		LoadOneMinute:        fp(0),
		CPUs:                 ip(cpus),
		Memory:               "normal",
		MemoryTotalBytes:     ip64(total),
		MemoryAvailableBytes: ip64(avail),
	}
}

// fitOpts builds Options for a fit test: a fake machine reader, a
// fake process-table reader (entries as given), and the reserve,
// start gap and pressure maximum of the test.
func fitOpts(qdir string, slots int, machine hostpressure.Machine, procs []procInfo, reserve int, gap, pressureWait time.Duration) Options {
	return Options{Dir: qdir, Slots: slots, Env: platform.EnvFromOS(),
		MachineReader:  func() hostpressure.Machine { return machine },
		ProcReader:     func() ([]procInfo, error) { return procs, nil },
		ReservePercent: reserve, StartGap: gap, PressureWait: pressureWait,
		// Fake PIDs in fit tests are not real processes; keep every
		// ticket instead of dropping it as dead.
		Liveness: func(int) (string, platform.ProcLiveness) { return "", platform.ProcUnknown },
	}
}

// enqueueW enqueues a ticket carrying an explicit weight, so a
// fit test controls the weight without a measurement record.
func enqueueW(t *testing.T, o Options, label string, mem int64, cores float64) *Ticket {
	t.Helper()
	tk, err := EnqueueWith(o, PriorityNormal, label, "proj", EnqueueSpec{
		WeightMemoryBytes: mem, WeightCores: cores,
	})
	if err != nil {
		t.Fatalf("EnqueueWith %s: %v", label, err)
	}
	time.Sleep(2 * time.Millisecond)
	return tk
}

// enqueuePid writes a waiting ticket with an explicit PID and
// weight, so a fit test can put the holder's PID in the fake
// process table. The identity is what check 3 compares with the
// start of the process holding the PID.
func enqueuePid(t *testing.T, o Options, label string, pid int, mem int64, cores float64, arrival time.Time) *Ticket {
	return enqueuePidIdent(t, o, label, pid, "", mem, cores, arrival)
}

func enqueuePidIdent(t *testing.T, o Options, label string, pid int, identity string, mem int64, cores float64, arrival time.Time) *Ticket {
	t.Helper()
	tk := Ticket{
		Priority: PriorityNormal, Arrival: arrival, PID: pid, Identity: identity,
		Label: label, Project: "proj",
		WeightMemoryBytes: mem, WeightCores: cores,
	}
	tk.Name = ticketName(tk.Priority, tk.Arrival, tk.PID)
	writeTicketFile(t, o.Dir, tk)
	time.Sleep(2 * time.Millisecond)
	return &tk
}

func mustAcquireW(t *testing.T, o Options, tk *Ticket) *Hold {
	t.Helper()
	hold, ok, err := TryAcquire(o, tk)
	if err != nil || !ok {
		t.Fatalf("TryAcquire %s = ok=%v err=%v, want hold", tk.Label, ok, err)
	}
	return hold
}

func mustNotAcquireW(t *testing.T, o Options, tk *Ticket) {
	t.Helper()
	if hold, ok, err := TryAcquire(o, tk); err != nil || ok {
		t.Fatalf("TryAcquire %s = ok=%v hold=%v err=%v, want not-ok", tk.Label, ok, hold, err)
	}
}

// E1: with no slot limit (queue_slots unset, Slots 0), two light
// jobs of different repositories run at the same time; two jobs of
// 60% of the memory do not.
func TestFitTwoLightJobsRunTogether(t *testing.T) {
	qdir, _ := queueDir(t)
	// 16 GiB, 8 cores, reserve 20%: capacity 12.8 GiB, 6.4 cores.
	o := fitOpts(qdir, 0, fitMachine(16<<30, 16<<30, 8), nil, 20, 0, 5*time.Minute)
	ha := mustAcquireW(t, o, enqueueW(t, o, "light-a", 2<<30, 2))
	hb := mustAcquireW(t, o, enqueueW(t, o, "light-b", 2<<30, 2))
	if ha.Slot == hb.Slot {
		t.Fatalf("both jobs took slot %d", ha.Slot)
	}
	_ = ha.Release()
	_ = hb.Release()
}

func TestFitTwoHeavyJobsDoNotRunTogether(t *testing.T) {
	qdir, _ := queueDir(t)
	o := fitOpts(qdir, 0, fitMachine(16<<30, 16<<30, 8), nil, 20, 0, 5*time.Minute)
	ha := mustAcquireW(t, o, enqueueW(t, o, "heavy-a", 9<<30+614<<20, 2)) // 60% of 16 GiB
	second := enqueueW(t, o, "heavy-b", 9<<30+614<<20, 2)
	mustNotAcquireW(t, o, second)
	// The reason names the weight and what is free.
	pos, err := currentPosition(o, second)
	if err != nil {
		t.Fatal(err)
	}
	if len(pos.BlockedBy) != 1 || !strings.HasPrefix(pos.BlockedBy[0], "needs 9.6 GB and 2.0 cores; 3.2 GB and 4.4 cores are free") {
		t.Fatalf("BlockedBy=%v, want the weight reason", pos.BlockedBy)
	}
	_ = ha.Release()
}

// E1.1: a hostile weight in a ticket of another process (NaN,
// negative, enormous) counts as the default, never as zero.
func TestFitTicketWeightSanitized(t *testing.T) {
	if mem, cores := ticketWeight(Ticket{}); mem != 4<<30 || cores != 4 {
		t.Fatalf("ticketWeight(zero) = %d, %v, want default", mem, cores)
	}
	if mem, cores := ticketWeight(Ticket{WeightMemoryBytes: -1, WeightCores: -2}); mem != 4<<30 || cores != 4 {
		t.Fatalf("ticketWeight(negative) = %d, %v, want default", mem, cores)
	}
	if _, cores := ticketWeight(Ticket{WeightMemoryBytes: 1 << 30, WeightCores: math.NaN()}); cores != 4 {
		t.Fatalf("ticketWeight(NaN cores) = %v, want default 4", cores)
	}
	if mem, _ := ticketWeight(Ticket{WeightMemoryBytes: 1 << 62, WeightCores: 1}); mem != 1<<62 {
		t.Fatalf("ticketWeight(maxSanityBytes) = %d, want kept", mem)
	}
	if mem, _ := ticketWeight(Ticket{WeightMemoryBytes: 1<<62 + 1, WeightCores: 1}); mem != 4<<30 {
		t.Fatalf("ticketWeight(enormous) = %d, want default", mem)
	}
	if _, cores := ticketWeight(Ticket{WeightMemoryBytes: 1 << 30, WeightCores: 1e7}); cores != 4 {
		t.Fatalf("ticketWeight(enormous cores) = %v, want default", cores)
	}
}

// E1: the cores sum blocks a job that fits in memory.
func TestFitCoresOnlyBlocks(t *testing.T) {
	qdir, _ := queueDir(t)
	// 16 GiB, 8 cores, reserve 20%: capacity 12.8 GiB, 6.4 cores.
	o := fitOpts(qdir, 0, fitMachine(16<<30, 16<<30, 8), nil, 20, 0, 5*time.Minute)
	ha := mustAcquireW(t, o, enqueueW(t, o, "holder", 1<<30, 4))
	mustNotAcquireW(t, o, enqueueW(t, o, "candidate", 1<<30, 4)) // 4 + 4 > 6.4 cores
	_ = ha.Release()
}

// E1.1: a holder record with an enormous weight (written by
// another program) counts as the default, not as zero and not as
// the enormous number: a candidate that fits beside the default
// starts.
func TestFitHolderEnormousCoresCountsAsDefault(t *testing.T) {
	qdir, _ := queueDir(t)
	// 8 GiB, 8 cores, reserve 25%: capacity 6 GiB, 6 cores.
	o := fitOpts(qdir, 0, fitMachine(8<<30, 8<<30, 8), nil, 25, 0, 5*time.Minute)
	// Hold slot 0 by hand with a holder record carrying 1e300
	// cores: Go's JSON reader keeps it as a finite float, and
	// ticketWeight sanitizes it to the default 4.
	ticket := Ticket{Priority: PriorityNormal, Arrival: time.Now().UTC().Add(-time.Minute), PID: os.Getpid(), Label: "huge-holder", Project: "proj", WeightMemoryBytes: 4 << 30, WeightCores: 4}
	if err := writeHolderRecord(qdir, 0, ticket, time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(slotRecordPath(qdir, 0))
	if err != nil {
		t.Fatal(err)
	}
	raw = []byte(strings.Replace(string(raw), `"weight_cores":4`, `"weight_cores":1e300`, 1))
	if err := os.WriteFile(slotRecordPath(qdir, 0), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	f, err := os.OpenFile(slotLockPath(qdir, 0), os.O_RDWR|os.O_CREATE|syscall.O_CLOEXEC, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN); _ = f.Close() }()
	// 4 (default) + 1 <= 6 cores and 4 + 1 <= 6 GiB: the
	// candidate starts beside the defaulted holder.
	h := mustAcquireW(t, o, enqueueW(t, o, "candidate", 1<<30, 1))
	_ = h.Release()
}

// E2: a job bigger than the machine starts when nobody runs, and
// nobody starts beside it. The machine check is on, so the
// capacity is read even with no holders: the nobody-running rule
// is what lets the oversized job start.
func TestFitOversizedJobStartsAlone(t *testing.T) {
	qdir, _ := queueDir(t)
	o := fitOpts(qdir, 0, fitMachine(16<<30, 16<<30, 8), nil, 20, 0, 5*time.Minute)
	o.MaxLoadPerCore = 1.5
	huge := mustAcquireW(t, o, enqueueW(t, o, "huge", 32<<30, 8))
	small := enqueueW(t, o, "small", 2<<30, 2)
	mustNotAcquireW(t, o, small)
	_ = huge.Release()
	// Alone again, the small job starts.
	h := mustAcquireW(t, o, small)
	_ = h.Release()
}

func TestFitGrowthOffWithoutTotal(t *testing.T) {
	qdir, _ := queueDir(t)
	now := time.Unix(1_700_000_000, 0).UTC()
	// 6 GiB available and a holder of 6 GiB that uses nothing yet: with a
	// total, a second job waits. With no total there is no reserve to keep,
	// and the check is off.
	machine := fitMachine(16<<30, 6<<30, 8)
	o := fitOpts(qdir, 0, machine, []procInfo{}, 20, 0, 5*time.Minute)
	holder := mustAcquireW(t, o, enqueuePid(t, o, "holder", 4242, 6<<30, 2, now))
	defer func() { _ = holder.Release() }()
	candidate := enqueuePid(t, o, "candidate", 4243, 4<<30, 2, now.Add(time.Second))
	mustNotAcquireW(t, o, candidate)
	machine.MemoryTotalBytes = nil
	o = fitOpts(qdir, 0, machine, []procInfo{}, 20, 0, 5*time.Minute)
	_ = mustAcquireW(t, o, candidate).Release()
}

// E3: a running job that uses little now and may still grow holds a
// second one back; the same job, already grown, does not count
// twice.
func TestFitGrowthHoldsBackSecond(t *testing.T) {
	qdir, _ := queueDir(t)
	// 16 GiB total, 12 GiB available, reserve 20% (3.2 GiB).
	// Holder weight 6 GiB, use 1 GiB: growth 5 GiB.
	// Candidate 4 GiB: 12 - 5 - 4 = 3 GiB < 3.2 GiB reserve.
	now := time.Unix(1_700_000_000, 0).UTC()
	procs := []procInfo{{PID: 4242, PPID: 1, PGID: 4242, RSS: 1 << 30}}
	o := fitOpts(qdir, 0, fitMachine(16<<30, 12<<30, 8), procs, 20, 0, 5*time.Minute)
	o.Liveness = func(pid int) (string, platform.ProcLiveness) {
		if pid == 4242 {
			return "start-4242", platform.ProcRunning
		}
		return "", platform.ProcUnknown
	}
	ha := mustAcquireW(t, o, enqueuePidIdent(t, o, "holder", 4242, "start-4242", 6<<30, 2, now))
	mustNotAcquireW(t, o, enqueuePid(t, o, "candidate", 4243, 4<<30, 2, now.Add(time.Second)))
	// The same job, already grown to its weight, holds nobody back:
	// growth is zero, so 12 - 0 - 4 stays above the reserve.
	oGrown := fitOpts(qdir, 0, fitMachine(16<<30, 12<<30, 8),
		[]procInfo{{PID: 4242, PPID: 1, PGID: 4242, RSS: 6 << 30}}, 20, 0, 5*time.Minute)
	oGrown.Liveness = o.Liveness
	h := mustAcquireW(t, oGrown, enqueuePid(t, oGrown, "candidate", 4243, 4<<30, 2, now.Add(time.Second)))
	_ = h.Release()
	_ = ha.Release()
}

// E3.1: a holder whose processes ended but whose slot is still
// held counts as zero use: the full weight may still grow.
func TestFitGrowthHolderNotInTable(t *testing.T) {
	qdir, _ := queueDir(t)
	now := time.Unix(1_700_000_000, 0).UTC()
	o := fitOpts(qdir, 0, fitMachine(16<<30, 12<<30, 8), nil, 20, 0, 5*time.Minute)
	ha := mustAcquireW(t, o, enqueuePid(t, o, "holder", 4242, 6<<30, 2, now))
	// No process in the table: use is zero, growth is the weight.
	mustNotAcquireW(t, o, enqueuePid(t, o, "candidate", 4243, 4<<30, 2, now.Add(time.Second)))
	_ = ha.Release()
}

// E3.1: a process-table reading that fails turns check 3 off.
func TestFitGrowthReadingFails(t *testing.T) {
	qdir, _ := queueDir(t)
	o := fitOpts(qdir, 0, fitMachine(16<<30, 12<<30, 8), nil, 20, 0, 5*time.Minute)
	o.ProcReader = func() ([]procInfo, error) { return nil, errTestProcRead }
	ha := mustAcquireW(t, o, enqueueW(t, o, "holder", 6<<30, 2))
	h := mustAcquireW(t, o, enqueueW(t, o, "candidate", 4<<30, 2))
	_ = h.Release()
	_ = ha.Release()
}

var errTestProcRead = errString("test: process table unreadable")

type errString string

func (e errString) Error() string { return string(e) }

// E4: a stranger with the PID of a holder counts as zero use:
// the full weight may still grow, and the second job waits. The
// same process (the start matches the ticket's Identity) counts
// its use and starts when there is room.
func TestFitGrowthPIDReused(t *testing.T) {
	qdir, _ := queueDir(t)
	now := time.Unix(1_700_000_000, 0).UTC()
	procs := []procInfo{{PID: 4242, PPID: 1, PGID: 4242, RSS: 6 << 30}}
	o := fitOpts(qdir, 0, fitMachine(16<<30, 12<<30, 8), procs, 20, 0, 5*time.Minute)
	// The holder acquires while its process is still the one the
	// ticket recorded.
	o.Liveness = func(pid int) (string, platform.ProcLiveness) {
		if pid == 4242 {
			return "holder-start", platform.ProcRunning
		}
		return "", platform.ProcUnknown
	}
	ha := mustAcquireW(t, o, enqueuePidIdent(t, o, "holder", 4242, "holder-start", 6<<30, 2, now))
	// The holder's process ended and a stranger reused the PID:
	// the use counts as zero, the full weight may still grow,
	// and the second job waits.
	o.Liveness = func(pid int) (string, platform.ProcLiveness) {
		if pid == 4242 {
			return "stranger-start", platform.ProcRunning
		}
		return "", platform.ProcUnknown
	}
	mustNotAcquireW(t, o, enqueuePid(t, o, "candidate", 4243, 4<<30, 2, now.Add(time.Second)))
	// The same process: the start matches, its use counts, and
	// the candidate starts.
	oSame := fitOpts(qdir, 0, fitMachine(16<<30, 12<<30, 8), procs, 20, 0, 5*time.Minute)
	oSame.Liveness = func(pid int) (string, platform.ProcLiveness) {
		if pid == 4242 {
			return "holder-start", platform.ProcRunning
		}
		return "", platform.ProcUnknown
	}
	h := mustAcquireW(t, oSame, enqueuePid(t, oSame, "candidate", 4243, 4<<30, 2, now.Add(time.Second)))
	_ = h.Release()
	_ = ha.Release()
}

// E4: the second start waits for the gap after the newest running
// start; a job after the end of all the others does not.
func TestFitGapWaits(t *testing.T) {
	qdir, _ := queueDir(t)
	now := time.Unix(1_700_000_000, 0).UTC()
	o := fitOpts(qdir, 0, fitMachine(16<<30, 16<<30, 8), nil, 20, 30*time.Second, 5*time.Minute)
	o.Now = func() time.Time { return now }
	ha := mustAcquireW(t, o, enqueueW(t, o, "first", 2<<30, 2))
	// Five seconds after the start, the next start waits 25 more.
	now = now.Add(5 * time.Second)
	second := enqueueW(t, o, "second", 2<<30, 2)
	mustNotAcquireW(t, o, second)
	pos, err := currentPosition(o, second)
	if err != nil {
		t.Fatal(err)
	}
	if len(pos.BlockedBy) != 1 || pos.BlockedBy[0] != `starts in 25s, after "first"` {
		t.Fatalf("BlockedBy=%v, want the gap reason", pos.BlockedBy)
	}
	// After the end of all the others there is no gap.
	_ = ha.Release()
	h := mustAcquireW(t, o, second)
	_ = h.Release()
}

// E4: a start in the future by more than the gap (the clock went
// back) is ignored.
func TestFitGapFutureStartIgnored(t *testing.T) {
	qdir, _ := queueDir(t)
	now := time.Unix(1_700_000_000, 0).UTC()
	o := fitOpts(qdir, 0, fitMachine(16<<30, 16<<30, 8), nil, 20, 30*time.Second, 5*time.Minute)
	o.Now = func() time.Time { return now.Add(40 * time.Second) }
	ha := mustAcquireW(t, o, enqueueW(t, o, "future-holder", 2<<30, 2))
	o.Now = func() time.Time { return now } // clock went back
	h := mustAcquireW(t, o, enqueueW(t, o, "second", 2<<30, 2))
	_ = h.Release()
	_ = ha.Release()
}

// E5: a small job goes in front of a big one that does not fit;
// after the maximum wait it does not, and the big one starts when
// the others end.
func TestFitBypassSmallPassesBig(t *testing.T) {
	qdir, _ := queueDir(t)
	o := fitOpts(qdir, 0, fitMachine(16<<30, 16<<30, 8), nil, 20, 0, 5*time.Minute)
	ha := mustAcquireW(t, o, enqueueW(t, o, "holder", 6<<30, 2))
	big := enqueueW(t, o, "big", 12<<30, 2) // 6 + 12 > 12.8 capacity
	mustNotAcquireW(t, o, big)
	small := mustAcquireW(t, o, enqueueW(t, o, "small", 2<<30, 2)) // passes the big one
	_ = small.Release()
	_ = ha.Release()
	h := mustAcquireW(t, o, big)
	_ = h.Release()
}

func TestFitAgedBigBlocksLater(t *testing.T) {
	qdir, _ := queueDir(t)
	now := time.Unix(1_700_000_000, 0).UTC()
	o := fitOpts(qdir, 0, fitMachine(16<<30, 16<<30, 8), nil, 20, 0, 5*time.Minute)
	o.Now = func() time.Time { return now }
	ha := mustAcquireW(t, o, enqueuePid(t, o, "holder", 4242, 6<<30, 2, now))
	// The big job arrived 10 minutes ago, past the 5-minute
	// maximum: nobody behind it starts.
	big := enqueuePid(t, o, "big", 4243, 12<<30, 2, now.Add(-10*time.Minute))
	small := enqueuePid(t, o, "small", 4244, 2<<30, 2, now.Add(-9*time.Minute))
	mustNotAcquireW(t, o, big)
	mustNotAcquireW(t, o, small)
	pos, err := currentPosition(o, small)
	if err != nil {
		t.Fatal(err)
	}
	if len(pos.BlockedBy) != 1 || pos.BlockedBy[0] != `waiting for earlier job "big"` {
		t.Fatalf("BlockedBy=%v, want waiting for earlier job", pos.BlockedBy)
	}
	_ = ha.Release()
	h := mustAcquireW(t, o, big)
	_ = h.Release()
	_ = small.Remove()
}

func TestFitNoBypassWhenPressureWaitZero(t *testing.T) {
	qdir, _ := queueDir(t)
	o := fitOpts(qdir, 0, fitMachine(16<<30, 16<<30, 8), nil, 20, 0, 0)
	ha := mustAcquireW(t, o, enqueueW(t, o, "holder", 6<<30, 2))
	mustNotAcquireW(t, o, enqueueW(t, o, "big", 12<<30, 2))
	mustNotAcquireW(t, o, enqueueW(t, o, "small", 2<<30, 2)) // 0: nobody goes in front
	_ = ha.Release()
}

// E5.1: two big ones, one after the other: neither fits, a small
// job passes the first; the second big one waits for its turn.
func TestFitBypassTwoBigJobs(t *testing.T) {
	qdir, _ := queueDir(t)
	o := fitOpts(qdir, 0, fitMachine(16<<30, 16<<30, 8), nil, 20, 0, 5*time.Minute)
	ha := mustAcquireW(t, o, enqueueW(t, o, "holder", 6<<30, 2))
	big1 := enqueueW(t, o, "big-1", 12<<30, 2)
	big2 := enqueueW(t, o, "big-2", 12<<30, 2)
	mustNotAcquireW(t, o, big1)
	mustNotAcquireW(t, o, big2)
	small := mustAcquireW(t, o, enqueueW(t, o, "small", 2<<30, 2))
	_ = small.Release()
	_ = ha.Release()
	h := mustAcquireW(t, o, big1)
	_ = h.Release()
	_ = big2.Remove()
}

// E5.1: a big job that also waits for a lock holds back only who
// asks for the same lock, even past the pressure maximum: an
// unrelated small job passes it.
func TestFitBigWaitingForLockDoesNotBlockUnrelated(t *testing.T) {
	qdir, _ := queueDir(t)
	now := time.Unix(1_700_000_000, 0).UTC()
	o := fitOpts(qdir, 0, fitMachine(16<<30, 16<<30, 8), nil, 20, 0, 5*time.Minute)
	o.Now = func() time.Time { return now }
	hh := mustAcquire(t, o, enqueueSpec(t, o, "screen-holder", EnqueueSpec{Locks: []string{"screen"}, WeightMemoryBytes: 6 << 30, WeightCores: 2}))
	o.Now = func() time.Time { return now.Add(-10 * time.Minute) }
	big := enqueueSpec(t, o, "big", EnqueueSpec{Locks: []string{"screen"}, WeightMemoryBytes: 12 << 30, WeightCores: 2})
	o.Now = func() time.Time { return now }
	mustNotAcquire(t, o, big)
	small := mustAcquireW(t, o, enqueueW(t, o, "small", 2<<30, 2))
	_ = small.Release()
	_ = hh.Release()
}

// E5.1: a release job behind a big normal job in arrival order
// still starts first (priority order).
func TestFitReleaseBehindBigNormal(t *testing.T) {
	qdir, _ := queueDir(t)
	o := fitOpts(qdir, 0, fitMachine(16<<30, 16<<30, 8), nil, 20, 0, 5*time.Minute)
	ha := mustAcquireW(t, o, enqueueW(t, o, "holder", 6<<30, 2))
	big, err := EnqueueWith(o, PriorityNormal, "big", "proj", EnqueueSpec{WeightMemoryBytes: 12 << 30, WeightCores: 2})
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(2 * time.Millisecond)
	rel, err := EnqueueWith(o, PriorityRelease, "release", "proj", EnqueueSpec{WeightMemoryBytes: 2 << 30, WeightCores: 2})
	if err != nil {
		t.Fatal(err)
	}
	h := mustAcquireW(t, o, rel)
	_ = h.Release()
	mustNotAcquireW(t, o, big)
	_ = ha.Release()
	h2 := mustAcquireW(t, o, big)
	_ = h2.Release()
}

// E6: the machine is busy for longer than the maximum wait: the
// first starts when nobody runs, and does not while one runs.
func TestFitMachineForceStartOnlyWhenAlone(t *testing.T) {
	qdir, _ := queueDir(t)
	over := hostpressure.Machine{LoadOneMinute: fp(99), CPUs: ip(4), Memory: "unknown",
		MemoryTotalBytes: ip64(64 << 30), MemoryAvailableBytes: ip64(64 << 30)}
	under := hostpressure.Machine{LoadOneMinute: fp(0), CPUs: ip(4), Memory: "normal",
		MemoryTotalBytes: ip64(64 << 30), MemoryAvailableBytes: ip64(64 << 30)}
	o := fitOpts(qdir, 0, under, nil, 20, 0, 100*time.Millisecond)
	o.MaxLoadPerCore = 1.5
	ha := mustAcquireW(t, o, enqueueW(t, o, "holder", 1<<30, 1))
	// With a holder running, even a waiter past its maximum does
	// not start: the holder's end is what frees the machine.
	o.MaxLoadPerCore = 1.5
	o.MachineReader = func() hostpressure.Machine { return over }
	second := enqueueW(t, o, "second", 1<<30, 1)
	if _, ok, err, _, _, _, _, _ := tryAcquire(o, second, time.Hour); err != nil || ok {
		t.Fatalf("second with holder running = ok=%v err=%v, want refused", ok, err)
	}
	_ = ha.Release()
	// Alone, the same waiter past its maximum starts anyway.
	hold, ok, err, _, _, _, _, _ := tryAcquire(o, second, time.Hour)
	if err != nil || !ok {
		t.Fatalf("second alone = ok=%v err=%v, want grant", ok, err)
	}
	_ = hold.Release()
	_ = second.Remove()
}

func TestFitSlotsLimitChanges(t *testing.T) {
	qdir, _ := queueDir(t)
	o3 := fitOpts(qdir, 3, fitMachine(64<<30, 64<<30, 16), nil, 20, 0, 5*time.Minute)
	h1 := mustAcquireW(t, o3, enqueueW(t, o3, "one", 1<<30, 1))
	h2 := mustAcquireW(t, o3, enqueueW(t, o3, "two", 1<<30, 1))
	h3 := mustAcquireW(t, o3, enqueueW(t, o3, "three", 1<<30, 1))
	// Lowering to 1 with three running stops nobody, but the
	// fourth waits until the count falls below the limit.
	o1 := fitOpts(qdir, 1, fitMachine(64<<30, 64<<30, 16), nil, 20, 0, 5*time.Minute)
	fourth := enqueueW(t, o1, "fourth", 1<<30, 1)
	mustNotAcquireW(t, o1, fourth)
	_ = h1.Release()
	_ = h2.Release()
	mustNotAcquireW(t, o1, fourth) // still 1 held, limit 1
	_ = h3.Release()
	h := mustAcquireW(t, o1, fourth)
	_ = h.Release()
	// Raising from 1 to 3 lets more in at once.
	o1b := fitOpts(qdir, 1, fitMachine(64<<30, 64<<30, 16), nil, 20, 0, 5*time.Minute)
	a := mustAcquireW(t, o1b, enqueueW(t, o1b, "a", 1<<30, 1))
	b := enqueueW(t, o1b, "b", 1<<30, 1)
	mustNotAcquireW(t, o1b, b)
	_ = b.Remove()
	o3b := fitOpts(qdir, 3, fitMachine(64<<30, 64<<30, 16), nil, 20, 0, 5*time.Minute)
	b2 := mustAcquireW(t, o3b, enqueueW(t, o3b, "b2", 1<<30, 1))
	c := mustAcquireW(t, o3b, enqueueW(t, o3b, "c", 1<<30, 1))
	_ = a.Release()
	_ = b2.Release()
	_ = c.Release()
}

// E5: with a folder and a link in slots/, a job starts beside a
// running one: a hostile slot file is not a running job, so it
// adds no default weight to the sums and no holder to the scan.
// With the folder counted as a 4 GiB holder, 8 + 4 + 2 GiB would
// pass the 12.8 GiB capacity and the second job would wait.
func TestFitHostileSlotFilesDoNotBlock(t *testing.T) {
	qdir, _ := queueDir(t)
	if err := os.Mkdir(filepath.Join(qdir, "slots", "1.lock"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(qdir, "slots", "1.lock"), filepath.Join(qdir, "slots", "2.lock")); err != nil {
		t.Fatal(err)
	}
	o := fitOpts(qdir, 0, fitMachine(16<<30, 16<<30, 8), nil, 20, 0, 5*time.Minute)
	h := mustAcquireW(t, o, enqueueW(t, o, "first", 8<<30, 2))
	if h.Slot != 0 {
		t.Fatalf("first slot = %d, want 0 (1 and 2 are hostile files)", h.Slot)
	}
	// A second job, while the first still runs, takes the next
	// free number, still skipping the hostile files.
	h2 := mustAcquireW(t, o, enqueueW(t, o, "next", 2<<30, 2))
	if h2.Slot != 3 {
		t.Fatalf("next slot = %d, want 3", h2.Slot)
	}
	_ = h2.Release()
	_ = h.Release()
	// A job bigger than the machine starts when nobody runs:
	// the hostile files are not jobs beside it.
	huge := mustAcquireW(t, o, enqueueW(t, o, "huge", 32<<30, 8))
	if huge.Slot != 0 {
		t.Fatalf("huge slot = %d, want 0", huge.Slot)
	}
	_ = huge.Release()
}

// E6: without the available memory (the macOS level missing),
// checks 1 and 2 still work from the total, and check 3 is off:
// a holder that uses little now does not hold a second job back.
func TestFitNoAvailableMemoryKeepsSumsOffGrowth(t *testing.T) {
	qdir, _ := queueDir(t)
	now := time.Unix(1_700_000_000, 0).UTC()
	m := fitMachine(16<<30, 0, 8)
	m.MemoryAvailableBytes = nil
	o := fitOpts(qdir, 0, m, []procInfo{{PID: 4242, PPID: 1, PGID: 4242, RSS: 1 << 30}}, 20, 0, 5*time.Minute)
	o.Liveness = func(pid int) (string, platform.ProcLiveness) {
		if pid == 4242 {
			return "start-4242", platform.ProcRunning
		}
		return "", platform.ProcUnknown
	}
	ha := mustAcquireW(t, o, enqueuePidIdent(t, o, "holder", 4242, "start-4242", 6<<30, 2, now))
	// Sums work: 6 + 4 stays inside the 12.8 GiB capacity, so the
	// candidate starts even though the holder uses only 1 GiB.
	h := mustAcquireW(t, o, enqueuePid(t, o, "candidate", 4243, 4<<30, 2, now.Add(time.Second)))
	_ = h.Release()
	_ = ha.Release()
	// Sums still block: two 8 GiB jobs do not run together.
	a := mustAcquireW(t, o, enqueueW(t, o, "a", 8<<30, 2))
	mustNotAcquireW(t, o, enqueueW(t, o, "b", 8<<30, 2))
	_ = a.Release()
}

// E7: an unreadable dimension leaves its part out of the weight
// reason instead of printing zero for it.
func TestFitReasonOmitsUnknownDimensions(t *testing.T) {
	qdir, _ := queueDir(t)
	// Memory unknown: the cores reason carries only the cores free.
	m := fitMachine(16<<30, 16<<30, 8)
	m.MemoryTotalBytes = nil
	o := fitOpts(qdir, 0, m, nil, 20, 0, 5*time.Minute)
	ha := mustAcquireW(t, o, enqueueW(t, o, "a", 1<<30, 2))
	second := enqueueW(t, o, "b", 1<<30, 6)
	mustNotAcquireW(t, o, second)
	pos, err := currentPosition(o, second)
	if err != nil {
		t.Fatal(err)
	}
	if len(pos.BlockedBy) != 1 || pos.BlockedBy[0] != "needs 1.0 GB and 6.0 cores; 4.4 cores are free" {
		t.Fatalf("BlockedBy=%v, want the cores-only weight reason", pos.BlockedBy)
	}
	_ = ha.Release()
	// Cores unknown: the memory reason carries only the memory free.
	qdir2, _ := queueDir(t)
	m2 := fitMachine(16<<30, 16<<30, 8)
	m2.CPUs = nil
	o2 := fitOpts(qdir2, 0, m2, nil, 20, 0, 5*time.Minute)
	hb := mustAcquireW(t, o2, enqueueW(t, o2, "c", 9<<30+614<<20, 2))
	third := enqueueW(t, o2, "d", 9<<30+614<<20, 2)
	mustNotAcquireW(t, o2, third)
	pos, err = currentPosition(o2, third)
	if err != nil {
		t.Fatal(err)
	}
	if len(pos.BlockedBy) != 1 || pos.BlockedBy[0] != "needs 9.6 GB and 2.0 cores; 3.2 GB are free" {
		t.Fatalf("BlockedBy=%v, want the memory-only weight reason", pos.BlockedBy)
	}
	_ = hb.Release()
}

// E8: a record filed under another name counts as no record
// for the name that asks for it.
func TestWeightForRecordUnderAnotherName(t *testing.T) {
	qdir, _ := queueDir(t)
	rec := weightRecord{Schema: 1, Repo: "/other", Label: "job", Runs: []weightRun{
		{Ended: "2026-12-28T00:00:00Z", WallMs: 2000, CpuMs: 3000, PeakBytes: 100 << 20, Exit: 0},
	}}
	data, err := json.Marshal(rec)
	if err != nil {
		t.Fatal(err)
	}
	wdir := weightsDir(qdir)
	if err := os.MkdirAll(wdir, 0o700); err != nil {
		t.Fatal(err)
	}
	// The content belongs to /other; the file name says /repo.
	if err := os.WriteFile(filepath.Join(wdir, weightRecordName("/repo", "job")), data, 0o600); err != nil {
		t.Fatal(err)
	}
	if mem, cores := WeightFor(qdir, "/repo", "job", 0, 0); mem != 4<<30 || cores != 4 {
		t.Fatalf("WeightFor(record under another name) = %d, %v, want the default", mem, cores)
	}
	// The same content under its own name is a record.
	if err := os.WriteFile(filepath.Join(wdir, weightRecordName("/other", "job")), data, 0o600); err != nil {
		t.Fatal(err)
	}
	if mem, _ := WeightFor(qdir, "/other", "job", 0, 0); mem != 150<<20 {
		t.Fatalf("WeightFor(own name) = %d, want 150 MiB", mem)
	}
}

// E1: the repetition key of a waiting line is the kind of the
// reason and who it names, not its numbers: the gap seconds and
// the free amounts move at each round, but the key stays, so the
// line prints once in 60 seconds. A change of the named job
// changes the key and prints again.
func TestWaitingReasonKeyStripsNumbers(t *testing.T) {
	if reasonKey(`starts in 12s, after "first"`) != reasonKey(`starts in 3s, after "first"`) {
		t.Fatal("gap keys differ for the same holder")
	}
	if reasonKey(`needs 9.6 GB and 2.0 cores; 3.2 GB and 4.4 cores are free`) != reasonKey(`needs 9.6 GB and 2.0 cores; 1.1 GB and 2.0 cores are free`) {
		t.Fatal("weight keys differ for the same reason")
	}
	if reasonKey(`starts in 12s, after "first"`) == reasonKey(`starts in 12s, after "second"`) {
		t.Fatal("gap keys are the same for different holders")
	}
	if reasonKey(`starts in 12s, after "first"`) == reasonKey(`needs 9.6 GB and 2.0 cores; 3.2 GB and 4.4 cores are free`) {
		t.Fatal("gap and weight keys collide")
	}
	// The digits of a label are part of who it names.
	for _, form := range []string{`starts in 12s, after "shard %d"`, `waiting for lock screen, held by "shard %d" since 14:02`} {
		if reasonKey(fmt.Sprintf(form, 1)) == reasonKey(fmt.Sprintf(form, 2)) {
			t.Fatalf("the keys of %q are the same for two labels", form)
		}
	}
	keys := applyReasonKey([]string{`starts in 12s, after "first"`, `waiting for lock screen, held by "x" since 14:02`})
	if len(keys) != 2 || keys[0] != reasonKey(`starts in 1s, after "first"`) || keys[1] != `waiting for lock screen, held by "x" since 14:02` {
		t.Fatalf("applyReasonKey = %v", keys)
	}
}

// E2: with the machine busy, a job that waits for a lock names
// the lock, not the machine; the first job that could start
// names the machine.
func TestFitMachineHeldOnlyForFirstGrantable(t *testing.T) {
	qdir, _ := queueDir(t)
	now := time.Unix(1_700_000_000, 0).UTC()
	o := fitOpts(qdir, 0, fitMachine(64<<30, 64<<30, 4), nil, 20, 0, 5*time.Minute)
	o.MaxLoadPerCore = 1.5
	hh := mustAcquire(t, o, enqueueSpec(t, o, "screen-holder", EnqueueSpec{Locks: []string{"screen"}, WeightMemoryBytes: 1 << 30, WeightCores: 1}))
	// The lock waiter arrived first.
	locked := enqueueSpec(t, o, "locked", EnqueueSpec{Locks: []string{"screen"}, WeightMemoryBytes: 1 << 30, WeightCores: 1})
	locked.Arrival = now
	free := enqueueW(t, o, "free", 1<<30, 1)
	free.Arrival = now.Add(time.Second)
	o.MachineReader = func() hostpressure.Machine {
		return hostpressure.Machine{LoadOneMinute: fp(99), CPUs: ip(4), Memory: "unknown",
			MemoryTotalBytes: ip64(64 << 30), MemoryAvailableBytes: ip64(64 << 30)}
	}
	_, ok, err, machine, _, _, _, reasons := tryAcquire(o, locked, 0)
	if err != nil || ok {
		t.Fatalf("locked = ok=%v err=%v, want refused", ok, err)
	}
	if machine.Held {
		t.Fatalf("locked machine.Held=%v, want false: the machine is the first grantable job's reason", machine.Held)
	}
	namedLock := false
	for _, r := range reasons {
		if strings.Contains(r, "lock screen") {
			namedLock = true
		}
	}
	if !namedLock {
		t.Fatalf("locked reasons=%v, want the lock named", reasons)
	}
	_, ok, err, machine, _, _, _, _ = tryAcquire(o, free, 0)
	if err != nil || ok {
		t.Fatalf("free = ok=%v err=%v, want refused by the machine", ok, err)
	}
	if !machine.Held {
		t.Fatal("free machine.Held=false, want the machine held for the first grantable job")
	}
	_ = hh.Release()
}

// F2.1: with the machine busy, a job held by the limit, by a
// repository, or by a big job that waits never names the machine;
// only the first job that could start does.
func TestFitMachineHeldVariants(t *testing.T) {
	busy := func() hostpressure.Machine {
		return hostpressure.Machine{LoadOneMinute: fp(99), CPUs: ip(4), Memory: "unknown",
			MemoryTotalBytes: ip64(64 << 30), MemoryAvailableBytes: ip64(64 << 30)}
	}
	t.Run("limit", func(t *testing.T) {
		qdir, _ := queueDir(t)
		o := fitOpts(qdir, 1, fitMachine(64<<30, 64<<30, 4), nil, 20, 0, 5*time.Minute)
		o.MaxLoadPerCore = 1.5
		h := mustAcquireW(t, o, enqueueW(t, o, "holder", 1<<30, 1))
		defer h.Release()
		o.MachineReader = busy
		for _, label := range []string{"waiter-a", "waiter-b"} {
			_, ok, err, machine, _, _, _, _ := tryAcquire(o, enqueueW(t, o, label, 1<<30, 1), 0)
			if err != nil || ok || machine.Held {
				t.Fatalf("%s = ok=%v Held=%v err=%v, want refused without machine", label, ok, machine.Held, err)
			}
		}
	})
	t.Run("repo", func(t *testing.T) {
		qdir, _ := queueDir(t)
		o := fitOpts(qdir, 0, fitMachine(64<<30, 64<<30, 4), nil, 20, 0, 5*time.Minute)
		o.MaxLoadPerCore = 1.5
		h := mustAcquire(t, o, enqueueSpec(t, o, "holder", EnqueueSpec{Repo: "/repo", Worktree: "/repo/wt-a", WeightMemoryBytes: 1 << 30, WeightCores: 1}))
		defer h.Release()
		o.MachineReader = busy
		_, ok, err, machine, _, _, _, _ := tryAcquire(o, enqueueSpec(t, o, "same-repo", EnqueueSpec{Repo: "/repo", Worktree: "/repo/wt-b", WeightMemoryBytes: 1 << 30, WeightCores: 1}), 0)
		if err != nil || ok || machine.Held {
			t.Fatalf("same-repo = ok=%v Held=%v err=%v, want refused without machine", ok, machine.Held, err)
		}
		_, ok, err, machine, _, _, _, _ = tryAcquire(o, enqueueSpec(t, o, "other-repo", EnqueueSpec{Repo: "/other", Worktree: "/other/wt", WeightMemoryBytes: 1 << 30, WeightCores: 1}), 0)
		if err != nil || ok || !machine.Held {
			t.Fatalf("other-repo = ok=%v Held=%v err=%v, want refused by the machine", ok, machine.Held, err)
		}
	})
	t.Run("big-waiter", func(t *testing.T) {
		qdir, _ := queueDir(t)
		o := fitOpts(qdir, 0, fitMachine(16<<30, 16<<30, 8), nil, 20, 0, 5*time.Minute)
		o.MaxLoadPerCore = 1.5
		h := mustAcquireW(t, o, enqueueW(t, o, "holder", 9<<30, 2))
		defer h.Release()
		o.MachineReader = busy
		big := enqueueW(t, o, "big", 9<<30, 2)
		_, ok, err, machine, _, _, _, _ := tryAcquire(o, big, 0)
		if err != nil || ok || machine.Held {
			t.Fatalf("big = ok=%v Held=%v err=%v, want refused without machine", ok, machine.Held, err)
		}
		_, ok, err, machine, _, _, _, _ = tryAcquire(o, enqueueW(t, o, "small", 1<<30, 1), 0)
		if err != nil || ok || !machine.Held {
			t.Fatalf("small = ok=%v Held=%v err=%v, want refused by the machine", ok, machine.Held, err)
		}
	})
}

// E3: during the gap nobody reads the process table; after the
// gap, one reading per round decides check 3.
func TestFitGapReadsNoProcessTable(t *testing.T) {
	qdir, _ := queueDir(t)
	now := time.Unix(1_700_000_000, 0).UTC()
	reads := 0
	o := fitOpts(qdir, 0, fitMachine(16<<30, 12<<30, 8), nil, 20, 30*time.Second, 5*time.Minute)
	o.ProcReader = func() ([]procInfo, error) {
		reads++
		return []procInfo{{PID: 4242, PPID: 1, PGID: 4242, RSS: 1 << 30}}, nil
	}
	o.Liveness = func(pid int) (string, platform.ProcLiveness) {
		if pid == 4242 {
			return "start-4242", platform.ProcRunning
		}
		return "", platform.ProcUnknown
	}
	o.Now = func() time.Time { return now }
	ha := mustAcquireW(t, o, enqueuePidIdent(t, o, "holder", 4242, "start-4242", 6<<30, 2, now))
	// Five seconds after the holder started, the gap still holds
	// the candidate back, and the table is never read.
	candidate := enqueuePid(t, o, "candidate", 4243, 4<<30, 2, now.Add(time.Second))
	mustNotAcquireW(t, o, candidate)
	if reads != 0 {
		t.Fatalf("process-table reads during the gap = %d, want 0", reads)
	}
	// After the gap, the candidate is decided by check 3 with
	// exactly one reading in the round.
	o.Now = func() time.Time { return now.Add(31 * time.Second) }
	_, ok, err := TryAcquire(o, candidate)
	if err != nil {
		t.Fatal(err)
	}
	if reads != 1 {
		t.Fatalf("process-table reads after the gap = %d, want 1", reads)
	}
	// The holder uses 1 GiB of its 6 GiB weight, so the growth
	// holds the candidate back: still refused, still one read.
	if ok {
		t.Fatal("candidate acquired, want check 3 to hold it back")
	}
	_ = ha.Release()
}

func TestFitSlotsZeroNoLimit(t *testing.T) {
	qdir, _ := queueDir(t)
	o := fitOpts(qdir, 0, fitMachine(64<<30, 64<<30, 16), nil, 20, 0, 5*time.Minute)
	var holds []*Hold
	for i := 0; i < 5; i++ {
		holds = append(holds, mustAcquireW(t, o, enqueueW(t, o, "job-"+string(rune('a'+i)), 1<<30, 1)))
	}
	for _, h := range holds {
		_ = h.Release()
	}
}

// E7.1: a folder with the name of a slot and 40 held slots: the
// scan takes the lowest free one, bounded by the existing files.
func TestFitSlotsFolderAndManyHeld(t *testing.T) {
	qdir, _ := queueDir(t)
	if err := os.Mkdir(filepath.Join(qdir, "slots", "3.lock"), 0o700); err != nil {
		t.Fatal(err)
	}
	o := fitOpts(qdir, 0, fitMachine(64<<30, 64<<30, 16), nil, 20, 0, 5*time.Minute)
	h0 := mustAcquireW(t, o, enqueueW(t, o, "zero", 1<<30, 1))
	if h0.Slot != 0 {
		t.Fatalf("first slot = %d, want 0", h0.Slot)
	}
	h1 := mustAcquireW(t, o, enqueueW(t, o, "one", 1<<30, 1))
	if h1.Slot != 1 {
		t.Fatalf("second slot = %d, want 1", h1.Slot)
	}
	h2 := mustAcquireW(t, o, enqueueW(t, o, "two", 1<<30, 1))
	if h2.Slot != 2 {
		t.Fatalf("third slot = %d, want 2", h2.Slot)
	}
	h4 := mustAcquireW(t, o, enqueueW(t, o, "four", 1<<30, 1))
	if h4.Slot != 4 {
		t.Fatalf("fourth slot = %d, want 4 (3.lock is a folder)", h4.Slot)
	}
	for _, h := range []*Hold{h0, h1, h2, h4} {
		_ = h.Release()
	}
	// 40 held slots: the next job takes slot 40. The folder at
	// 3.lock counts as a default-weight holder, so the machine
	// needs room for 40 small jobs plus that default.
	o = fitOpts(qdir, 0, fitMachine(256<<30, 256<<30, 64), nil, 20, 0, 5*time.Minute)
	var holds []*Hold
	for i := 0; i < 40; i++ {
		holds = append(holds, mustAcquireW(t, o, enqueueW(t, o, "held-"+string(rune('a'+i%26))+string(rune('0'+i/26)), 1<<30, 1)))
	}
	next := mustAcquireW(t, o, enqueueW(t, o, "next", 1<<30, 1))
	if next.Slot != 41 {
		t.Fatalf("next slot = %d, want 41 (0, 1, 2, 4..40 are held, 3 is a folder)", next.Slot)
	}
	for _, h := range append(holds, next) {
		_ = h.Release()
	}
}

// E8: with the limit reached, a job that also waits for a lock
// names both.
func TestFitLimitNamesSlotAndLock(t *testing.T) {
	qdir, _ := queueDir(t)
	o := fitOpts(qdir, 1, fitMachine(64<<30, 64<<30, 16), nil, 20, 0, 5*time.Minute)
	hh := mustAcquire(t, o, enqueueSpec(t, o, "screen-holder", EnqueueSpec{Locks: []string{"screen"}}))
	waiter := enqueueSpec(t, o, "screen-waiter", EnqueueSpec{Locks: []string{"screen"}})
	pos, err := currentPosition(o, waiter)
	if err != nil {
		t.Fatal(err)
	}
	if len(pos.BlockedBy) < 2 {
		t.Fatalf("BlockedBy=%v, want slot and lock reasons", pos.BlockedBy)
	}
	hasSlot, hasLock := false, false
	for _, r := range pos.BlockedBy {
		if strings.HasPrefix(r, "waiting for slot") {
			hasSlot = true
		}
		if strings.Contains(r, "waiting for lock screen") {
			hasLock = true
		}
	}
	if !hasSlot || !hasLock {
		t.Fatalf("BlockedBy=%v, want a slot reason and a lock reason", pos.BlockedBy)
	}
	_ = hh.Release()
	_ = waiter.Remove()
}

// E10: status text and --json with no limit.
func TestFitStatusNoLimit(t *testing.T) {
	qdir, _ := queueDir(t)
	cfg := RunConfig{Dir: qdir, Slots: 0, Env: platform.EnvFromOS(),
		MachineReader:  func() hostpressure.Machine { return fitMachine(16<<30, 16<<30, 8) },
		ReservePercent: 20}
	var out, errBuf strings.Builder
	if code := Status([]string{"status"}, cfg, &out, &errBuf); code != 0 {
		t.Fatalf("status text code=%d err=%q", code, errBuf.String())
	}
	text := out.String()
	if !strings.Contains(text, "running: none") {
		t.Fatalf("text=%q, want running: none", text)
	}
	if strings.Contains(text, "SLOT ") || strings.Contains(text, "\nSLOT") {
		t.Fatalf("text=%q, want no slot row with no limit and nobody running", text)
	}
	if !strings.Contains(text, "capacity: memory 12.8 GB of 16.0 GB, cores 6.4 of 8.0 (reserve 20%); free 12.8 GB, 6.4 cores; now 16.0 GB available, 12.8 GB for a new job") {
		t.Fatalf("text=%q, want the capacity line", text)
	}
	if code := Status([]string{"status", "--json"}, cfg, &out, &errBuf); code != 0 {
		t.Fatalf("status --json code=%d err=%q", code, errBuf.String())
	}
}

// E10: status --json with no limit carries the capacity object and
// the weight of each holder and waiter.
func TestFitStatusJSONCapacityAndWeights(t *testing.T) {
	qdir, _ := queueDir(t)
	o := fitOpts(qdir, 0, fitMachine(16<<30, 16<<30, 8), nil, 20, 0, 5*time.Minute)
	ha := mustAcquireW(t, o, enqueueW(t, o, "holder", 4<<30, 2))
	waiter := enqueueW(t, o, "waiter", 2<<30, 1)
	cfg := RunConfig{Dir: qdir, Slots: 0, Env: platform.EnvFromOS(),
		MachineReader:  func() hostpressure.Machine { return fitMachine(16<<30, 16<<30, 8) },
		ReservePercent: 20, Aging: 0, PressureWait: 5 * time.Minute}
	var out, errBuf strings.Builder
	if code := Status([]string{"status", "--json"}, cfg, &out, &errBuf); code != 0 {
		t.Fatalf("status --json code=%d err=%q", code, errBuf.String())
	}
	var doc struct {
		Schema  int `json:"schema"`
		Slots   int `json:"slots"`
		Holders []struct {
			Slot              int     `json:"slot"`
			Held              bool    `json:"held"`
			WeightMemoryBytes int64   `json:"weight_memory_bytes"`
			WeightCores       float64 `json:"weight_cores"`
		} `json:"holders"`
		Waiting []struct {
			WeightMemoryBytes int64   `json:"weight_memory_bytes"`
			WeightCores       float64 `json:"weight_cores"`
		} `json:"waiting"`
		Capacity struct {
			MemoryBytes     *int64   `json:"memory_bytes"`
			Cores           *float64 `json:"cores"`
			ReservePercent  int      `json:"reserve_percent"`
			FreeMemoryBytes *int64   `json:"free_memory_bytes"`
			FreeCores       *float64 `json:"free_cores"`
		} `json:"capacity"`
	}
	if err := json.Unmarshal([]byte(out.String()), &doc); err != nil {
		t.Fatalf("status --json %q: %v", out.String(), err)
	}
	if doc.Schema != 1 || doc.Slots != 0 {
		t.Fatalf("doc schema=%d slots=%d, want 1 and 0", doc.Schema, doc.Slots)
	}
	if len(doc.Holders) != 1 || !doc.Holders[0].Held || doc.Holders[0].WeightMemoryBytes != 4<<30 || doc.Holders[0].WeightCores != 2 {
		t.Fatalf("holders=%+v, want the holder with weight 4 GiB, 2 cores", doc.Holders)
	}
	if len(doc.Waiting) != 1 || doc.Waiting[0].WeightMemoryBytes != 2<<30 || doc.Waiting[0].WeightCores != 1 {
		t.Fatalf("waiting=%+v, want the waiter with weight 2 GiB, 1 core", doc.Waiting)
	}
	if doc.Capacity.MemoryBytes == nil || *doc.Capacity.MemoryBytes != 13743895347 {
		t.Fatalf("capacity memory_bytes=%v, want 12.8 GiB", doc.Capacity.MemoryBytes)
	}
	if doc.Capacity.Cores == nil || *doc.Capacity.Cores != 6.4 {
		t.Fatalf("capacity cores=%v, want 6.4", doc.Capacity.Cores)
	}
	if doc.Capacity.ReservePercent != 20 {
		t.Fatalf("capacity reserve_percent=%d, want 20", doc.Capacity.ReservePercent)
	}
	if doc.Capacity.FreeMemoryBytes == nil || *doc.Capacity.FreeMemoryBytes != 9448928051 {
		t.Fatalf("capacity free_memory_bytes=%v, want capacity minus the holder", *doc.Capacity.FreeMemoryBytes)
	}
	if doc.Capacity.FreeCores == nil || *doc.Capacity.FreeCores != 4.4 {
		t.Fatalf("capacity free_cores=%v, want 4.4", doc.Capacity.FreeCores)
	}
	_ = ha.Release()
	_ = waiter.Remove()
}

// E10: a holder of an older soho (a record with no weight fields)
// counts as the default weight in status.
func TestFitStatusOldHolderWeight(t *testing.T) {
	qdir, _ := queueDir(t)
	// Write a holder record by hand with no weight fields, then
	// hold slot 0 the way a real grant would.
	since := time.Now().UTC().Add(-time.Minute)
	ticket := Ticket{Priority: PriorityNormal, Arrival: since.Add(-time.Minute), PID: os.Getpid(), Label: "old-holder", Project: "proj"}
	if err := writeHolderRecord(qdir, 0, ticket, since); err != nil {
		t.Fatal(err)
	}
	f, err := os.OpenFile(slotLockPath(qdir, 0), os.O_RDWR|os.O_CREATE|syscall.O_CLOEXEC, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN); _ = f.Close() }()
	cfg := RunConfig{Dir: qdir, Slots: 1, Env: platform.EnvFromOS(),
		MachineReader:  func() hostpressure.Machine { return fitMachine(64<<30, 64<<30, 16) },
		ReservePercent: 20}
	var out, errBuf strings.Builder
	if code := Status([]string{"status", "--json"}, cfg, &out, &errBuf); code != 0 {
		t.Fatalf("status --json code=%d err=%q", code, errBuf.String())
	}
	var doc struct {
		Holders []struct {
			WeightMemoryBytes int64   `json:"weight_memory_bytes"`
			WeightCores       float64 `json:"weight_cores"`
		} `json:"holders"`
	}
	if err := json.Unmarshal([]byte(out.String()), &doc); err != nil {
		t.Fatalf("status --json %q: %v", out.String(), err)
	}
	if len(doc.Holders) != 1 || doc.Holders[0].WeightMemoryBytes != 4<<30 || doc.Holders[0].WeightCores != 4 {
		t.Fatalf("holders=%+v, want the default weight 4 GiB, 4 cores", doc.Holders)
	}
}

// E10.1: a machine whose memory cannot be read: status still
// works, the capacity is unknown, and the fit checks turn off.
func TestFitStatusMemoryUnreadable(t *testing.T) {
	qdir, _ := queueDir(t)
	cfg := RunConfig{Dir: qdir, Slots: 1, Env: platform.EnvFromOS(),
		MachineReader:  func() hostpressure.Machine { return hostpressure.Machine{Memory: "unknown"} },
		ReservePercent: 20}
	var out, errBuf strings.Builder
	if code := Status([]string{"status", "--json"}, cfg, &out, &errBuf); code != 0 {
		t.Fatalf("status --json code=%d err=%q", code, errBuf.String())
	}
	var doc struct {
		Capacity struct {
			MemoryBytes     *int64   `json:"memory_bytes"`
			Cores           *float64 `json:"cores"`
			FreeMemoryBytes *int64   `json:"free_memory_bytes"`
		} `json:"capacity"`
	}
	if err := json.Unmarshal([]byte(out.String()), &doc); err != nil {
		t.Fatalf("status --json %q: %v", out.String(), err)
	}
	if doc.Capacity.MemoryBytes != nil || doc.Capacity.Cores != nil || doc.Capacity.FreeMemoryBytes != nil {
		t.Fatalf("capacity=%+v, want nulls when the machine cannot be read", doc.Capacity)
	}
}

// Boundary: the capacity is never below 1 core and 1 GiB.
func TestFitCapacityFloors(t *testing.T) {
	if c := capacityFromMachine(fitMachine(2<<30, 2<<30, 1), 90); c.MemoryBytes != 1<<30 || c.Cores != 1 {
		t.Fatalf("capacity(2 GiB, 1 core, 90%%) = %d bytes, %v cores, want 1 GiB, 1", c.MemoryBytes, c.Cores)
	}
	if c := capacityFromMachine(fitMachine(16<<30, 16<<30, 8), 20); c.MemoryBytes != 13743895347 || c.Cores != 6.4 {
		t.Fatalf("capacity(16 GiB, 8 cores, 20%%) = %d, %v, want 12.8 GiB, 6.4", c.MemoryBytes, c.Cores)
	}
	if c := capacityFromMachine(fitMachine(16<<30, 16<<30, 8), 0); c.MemoryBytes != 16<<30 || c.Cores != 8 {
		t.Fatalf("capacity(16 GiB, 8 cores, 0%%) = %d, %v, want 16 GiB, 8", c.MemoryBytes, c.Cores)
	}
	if c := capacityFromMachine(hostpressure.Machine{}, 20); c.MemoryOK || c.CoresOK {
		t.Fatalf("capacity(empty) = %+v, want both dimensions unknown", c)
	}
}

// Boundary: a sum past 63 bits blocks instead of wrapping.
func TestFitCheckSumsSaturation(t *testing.T) {
	c := capacityFromMachine(fitMachine(16<<30, 16<<30, 8), 0)
	held := []Holder{{Slot: 0, Held: true, Ticket: Ticket{WeightMemoryBytes: 1 << 62, WeightCores: 1}}}
	if ok, _ := checkSums(Ticket{WeightMemoryBytes: 1 << 62, WeightCores: 1}, held, nil, c, time.Now()); ok {
		t.Fatal("checkSums with a saturated sum = ok, want blocked")
	}
}

// The weight of one job entering the line comes from its record:
// a declaration above the measure wins, and a measure without a
// declaration is the highest run plus 50%.
func TestFitWeightForRecord(t *testing.T) {
	qdir, _ := queueDir(t)
	rec := weightRecord{Schema: 1, Repo: "/repo", Label: "job", Runs: []weightRun{
		{Ended: "2026-12-28T00:00:00Z", WallMs: 2000, CpuMs: 3000, PeakBytes: 100 << 20, Exit: 0},
	}}
	data, err := json.Marshal(rec)
	if err != nil {
		t.Fatal(err)
	}
	wdir := weightsDir(qdir)
	if err := os.MkdirAll(wdir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(wdir, weightRecordName("/repo", "job")), data, 0o600); err != nil {
		t.Fatal(err)
	}
	if mem, cores := WeightForCwd(qdir, "/repo", "job", 0, 0); mem != 150<<20 || cores != 2.25 {
		t.Fatalf("WeightForCwd(no declaration) = %d, %v, want 150 MiB, 2.25", mem, cores)
	}
	if mem, cores := WeightForCwd(qdir, "/repo", "job", 8<<30, 0); mem != 8<<30 || cores != 2.25 {
		t.Fatalf("WeightForCwd(declared floor) = %d, %v, want declared memory, record cores", mem, cores)
	}
	if mem, cores := WeightForCwd(qdir, "/repo", "missing", 0, 0); mem != 4<<30 || cores != 4 {
		t.Fatalf("WeightForCwd(no record) = %d, %v, want the default", mem, cores)
	}
}
