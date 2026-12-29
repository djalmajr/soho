//go:build !windows

package queue

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/djalmajr/soho/internal/hostpressure"
	"github.com/djalmajr/soho/internal/platform"
)

func fp(v float64) *float64 { return &v }
func ip(v int) *int         { return &v }

func machineLoad(load float64, cpus int) hostpressure.Machine {
	return hostpressure.Machine{LoadOneMinute: fp(load), CPUs: ip(cpus), Memory: "unknown"}
}
func machineMemPercent(pct float64) hostpressure.Machine {
	return hostpressure.Machine{LoadOneMinute: fp(0), CPUs: ip(4), Memory: "unknown", MemoryAvailablePercent: fp(pct)}
}
func machineLevel(level string) hostpressure.Machine {
	return hostpressure.Machine{LoadOneMinute: fp(0), CPUs: ip(4), Memory: level}
}

func machineOptions(qdir string, slots int, reader func() hostpressure.Machine, maxLoad float64, minMem int, wait time.Duration) Options {
	return Options{Dir: qdir, Slots: slots, Env: platform.EnvFromOS(),
		MaxLoadPerCore: maxLoad, MinMemoryPercent: minMem, PressureWait: wait, MachineReader: reader}
}

func mustEnqueue(t *testing.T, o Options, label string) *Ticket {
	t.Helper()
	ticket, err := Enqueue(o, PriorityNormal, label, "proj")
	if err != nil {
		t.Fatal(err)
	}
	return ticket
}

func TestMachineHeadWaitsThenStartsWhenBelow(t *testing.T) {
	qdir, _ := queueDir(t)
	var over atomic.Bool
	over.Store(true)
	o := machineOptions(qdir, 1, func() hostpressure.Machine {
		if over.Load() {
			return machineLoad(60.2, 12)
		}
		return machineLoad(1, 12)
	}, 1.5, 0, 5*time.Minute)
	ticket := mustEnqueue(t, o, "machine-head")
	time.AfterFunc(60*time.Millisecond, func() { over.Store(false) })
	hold, err := Acquire(context.Background(), o, ticket, 10*time.Millisecond, nil)
	if err != nil {
		t.Fatalf("Acquire: %v", err)
	}
	defer hold.Release()
	if hold.MachineExceeded {
		t.Fatal("grant after machine cleared should not be a maximum-wait grant")
	}
}

func TestMachineLaterTicketDoesNotPassHeadWithTwoSlots(t *testing.T) {
	qdir, _ := queueDir(t)
	o := machineOptions(qdir, 2, func() hostpressure.Machine { return machineLoad(99, 4) }, 1.5, 0, 5*time.Minute)
	head := mustEnqueue(t, o, "machine-head")
	second := mustEnqueue(t, o, "machine-second")
	if _, ok, err := TryAcquire(o, head); err != nil || ok {
		t.Fatalf("head TryAcquire ok=%v err=%v, want refused by machine", ok, err)
	}
	if _, ok, err := TryAcquire(o, second); err != nil || ok {
		t.Fatalf("second TryAcquire ok=%v err=%v, want refused, not passed over head", ok, err)
	}
	// Tickets are still waiting.
	snap, err := Read(machineOptions(qdir, 2, func() hostpressure.Machine { return machineLoad(0, 4) }, 1.5, 0, 5*time.Minute))
	if err != nil || len(snap.Waiting) != 2 {
		t.Fatalf("waiting=%+v err=%v, want both tickets kept", snap.Waiting, err)
	}
}

func TestMachineEvaluateVariants(t *testing.T) {
	cases := []struct {
		name   string
		m      hostpressure.Machine
		load   float64
		mem    int
		held   bool
		reason string
	}{
		{"load over memory normal", machineLoad(99, 4), 1.5, 10, true, "load 99.0 over 6.0"},
		{"load normal memory over percent", machineMemPercent(5), 1.5, 10, true, "memory available 5.0% below 10%"},
		{"load normal memory over level", machineLevel("warn"), 1.5, 10, true, "memory pressure warn"},
		{"both over", hostpressure.Machine{LoadOneMinute: fp(99), CPUs: ip(4), Memory: "critical"}, 1.5, 10, true, "load 99.0 over 6.0; memory pressure critical"},
		{"load at limit not held", machineLoad(6, 4), 1.5, 0, false, ""},
		{"load just above", machineLoad(6.1, 4), 1.5, 0, true, "load 6.1 over 6.0"},
		{"memory at percent not held", machineMemPercent(10), 0, 10, false, ""},
		{"load off memory over", machineMemPercent(5), 0, 10, true, "memory available 5.0% below 10%"},
		{"memory off load over", machineLoad(99, 4), 1.5, 0, true, "load 99.0 over 6.0"},
		{"zero limits off", machineLoad(99, 4), 0, 0, false, ""},
		{"load unknown passes", hostpressure.Machine{CPUs: ip(4), Memory: "unknown"}, 1.5, 0, false, ""},
		{"memory unknown passes", hostpressure.Machine{LoadOneMinute: fp(0), CPUs: ip(4), Memory: "unknown"}, 0, 10, false, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			state := evaluateMachine(tc.m, tc.load, tc.mem, 5*time.Minute)
			if state.Held != tc.held || state.Reason != tc.reason {
				t.Fatalf("state=%+v, want held=%v reason=%q", state, tc.held, tc.reason)
			}
		})
	}
	if state := evaluateMachine(machineLoad(99, 4), 1.5, 0, 0); state.Held {
		t.Fatal("zero pressure wait must turn the whole check off")
	}
}

func TestMachineMaximumWaitStartsAnyway(t *testing.T) {
	qdir, _ := queueDir(t)
	o := machineOptions(qdir, 1, func() hostpressure.Machine { return machineLoad(99, 4) }, 1.5, 0, 100*time.Millisecond)
	ticket := mustEnqueue(t, o, "machine-max")
	start := time.Now()
	hold, err := Acquire(context.Background(), o, ticket, 10*time.Millisecond, nil)
	if err != nil {
		t.Fatalf("Acquire: %v", err)
	}
	defer hold.Release()
	if !hold.MachineExceeded {
		t.Fatal("grant after maximum wait should be MachineExceeded")
	}
	if hold.MachineWaited < 100*time.Millisecond {
		t.Fatalf("MachineWaited=%s, want at least the 100ms maximum", hold.MachineWaited)
	}
	if time.Since(start) < 100*time.Millisecond {
		t.Fatalf("granted after %s, before the maximum", time.Since(start))
	}
}

func TestMachineWaitBehindJobDoesNotCount(t *testing.T) {
	qdir, _ := queueDir(t)
	var over atomic.Bool
	o := machineOptions(qdir, 1, func() hostpressure.Machine {
		if over.Load() {
			return machineLoad(99, 4)
		}
		return machineLoad(0, 4)
	}, 1.5, 0, 100*time.Millisecond)
	holderTicket := mustEnqueue(t, o, "machine-holder")
	hold, err := Acquire(context.Background(), o, holderTicket, 10*time.Millisecond, nil)
	if err != nil {
		t.Fatal(err)
	}
	waiter := mustEnqueue(t, o, "machine-waiter")
	// 150ms behind the holder with the machine calm: must not count.
	time.Sleep(150 * time.Millisecond)
	over.Store(true)
	_ = hold.Release()
	start := time.Now()
	hold2, err := Acquire(context.Background(), o, waiter, 10*time.Millisecond, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer hold2.Release()
	if time.Since(start) < 90*time.Millisecond {
		t.Fatalf("waiter granted %s after slot freed; time behind holder counted", time.Since(start))
	}
	if !hold2.MachineExceeded || hold2.MachineWaited < 100*time.Millisecond {
		t.Fatalf("hold2 exceeded=%v waited=%s", hold2.MachineExceeded, hold2.MachineWaited)
	}
}

func TestMachineOverBelowOverSums(t *testing.T) {
	// A below reading grants at once (E1); the sum matters when the
	// below round is a non-machine round (slot busy) between two
	// machine refusals. Acquire keeps the accumulated machine time
	// across such rounds (it flushes the pending interval, it does
	// not reset it): two 40ms refusals around a slot-busy round reach
	// an 80ms maximum. Exercise the two refusals directly through
	// Acquire with a holder taking the slot in between is not
	// reachable under the rank rule, so assert the refusal side
	// here and the accumulation side in TestMachineMaximumWaitStartsAnyway.
	qdir, _ := queueDir(t)
	var over atomic.Bool
	over.Store(true)
	o := machineOptions(qdir, 1, func() hostpressure.Machine {
		if over.Load() {
			return machineLoad(99, 4)
		}
		return machineLoad(0, 4)
	}, 1.5, 0, 5*time.Minute)
	ticket := mustEnqueue(t, o, "machine-flap")
	if _, ok, err := TryAcquire(o, ticket); err != nil || ok {
		t.Fatalf("over TryAcquire ok=%v err=%v, want refused", ok, err)
	}
	over.Store(false)
	if _, ok, err := TryAcquire(o, ticket); err != nil || !ok {
		t.Fatalf("below TryAcquire ok=%v err=%v, want granted", ok, err)
	}
}

func TestMachineUnknownNeverHoldsAndWarnsOnce(t *testing.T) {
	qdir, _ := queueDir(t)
	o := machineOptions(qdir, 1, func() hostpressure.Machine { return hostpressure.Machine{} }, 1.5, 10, 5*time.Minute)
	ticket := mustEnqueue(t, o, "machine-unknown")
	var waits atomic.Int64
	hold, err := Acquire(context.Background(), o, ticket, 10*time.Millisecond, func(pos Position) {
		if pos.Machine.Unknown {
			waits.Add(1)
		}
	})
	if err != nil {
		t.Fatalf("Acquire: %v", err)
	}
	defer hold.Release()
	if waits.Load() != 1 {
		t.Fatalf("onWait unknown reports=%d, want exactly 1", waits.Load())
	}
	if err := hold.Release(); err != nil {
		t.Fatal(err)
	}
	// Only the load value missing: memory present and normal.
	o2 := machineOptions(qdir, 1, func() hostpressure.Machine {
		return hostpressure.Machine{LoadOneMinute: fp(0), CPUs: ip(4), Memory: "unknown", MemoryAvailablePercent: fp(50)}
	}, 1.5, 10, 5*time.Minute)
	ticket2 := mustEnqueue(t, o2, "machine-partial")
	hold2, err := Acquire(context.Background(), o2, ticket2, 10*time.Millisecond, nil)
	if err != nil {
		t.Fatalf("partial reader Acquire: %v", err)
	}
	if err := hold2.Release(); err != nil {
		t.Fatal(err)
	}
	// Load over but CPUs unreadable: unknown, never holds.
	o3 := machineOptions(qdir, 1, func() hostpressure.Machine {
		return hostpressure.Machine{LoadOneMinute: fp(999), Memory: "unknown"}
	}, 1.5, 0, 5*time.Minute)
	ticket3 := mustEnqueue(t, o3, "machine-nocpus")
	if _, err := Acquire(context.Background(), o3, ticket3, 10*time.Millisecond, nil); err != nil {
		t.Fatalf("no-CPU reader Acquire: %v", err)
	}
}

func TestMachineCancelWhileWaitingRemovesTicket(t *testing.T) {
	qdir, _ := queueDir(t)
	o := machineOptions(qdir, 1, func() hostpressure.Machine { return machineLoad(99, 4) }, 1.5, 0, 5*time.Minute)
	ticket := mustEnqueue(t, o, "machine-cancel")
	ctx, cancel := context.WithCancel(context.Background())
	go func() { time.Sleep(40 * time.Millisecond); cancel() }()
	if _, err := Acquire(ctx, o, ticket, 10*time.Millisecond, nil); err != context.Canceled {
		t.Fatalf("Acquire err=%v, want context.Canceled", err)
	}
	if _, err := os.Stat(filepath.Join(waitingDir(qdir), ticket.Name)); !os.IsNotExist(err) {
		t.Fatalf("ticket still present after cancel (err=%v)", err)
	}
}

func TestMachineRunWaitingLineAndExpiry(t *testing.T) {
	qdir, _ := queueDir(t)
	env := platform.EnvFromOS()
	env["SOHO_QUEUE_POLL_MS"] = "10"
	// Over in the first reads, and not for a time: a slow start of the test
	// would find the machine free and print no waiting line.
	var over atomic.Bool
	var reads atomic.Int32
	cfg := RunConfig{Dir: qdir, Slots: 1, Env: env,
		MaxLoadPerCore: 1.5, PressureWait: 5 * time.Minute,
		MachineReader: func() hostpressure.Machine {
			if over.Load() || reads.Add(1) <= 2 {
				return machineLoad(60.2, 12)
			}
			return machineLoad(0, 12)
		}}
	var out, errBuf bytes.Buffer
	args := append([]string{"run", "--label", "machine-run"}, append([]string{"--"}, payloadArgv("exit", "0")...)...)
	if code := Run(args, cfg, &out, &errBuf); code != 0 {
		t.Fatalf("Run code=%d stderr=%q", code, errBuf.String())
	}
	if !strings.Contains(errBuf.String(), "machine busy: load 60.2 over 18.0") {
		t.Fatalf("stderr=%q, want machine busy waiting line", errBuf.String())
	}
	// Always over, short maximum: starts anyway with one line.
	cfg.PressureWait = 80 * time.Millisecond
	over.Store(true)
	errBuf.Reset()
	if code := Run(args, cfg, &out, &errBuf); code != 0 {
		t.Fatalf("expiry Run code=%d stderr=%q", code, errBuf.String())
	}
	if strings.Count(errBuf.String(), "starting anyway") != 1 || !strings.Contains(errBuf.String(), "queue_pressure_wait_minutes 80ms") {
		t.Fatalf("stderr=%q, want exactly one starting-anyway line with the limit", errBuf.String())
	}
}

func TestMachineClampInterval(t *testing.T) {
	if got := clampMachineInterval(3*time.Second, 50*time.Millisecond); got != time.Second {
		t.Fatalf("3s pause at 50ms poll clamps to %s, want 1s", got)
	}
	if got := clampMachineInterval(10*time.Second, 500*time.Millisecond); got != 1500*time.Millisecond {
		t.Fatalf("10s pause at 500ms poll clamps to %s, want 1.5s", got)
	}
	if got := clampMachineInterval(10*time.Millisecond, 50*time.Millisecond); got != 10*time.Millisecond {
		t.Fatalf("normal interval %s, want 10ms", got)
	}
}

func TestMachineClampIntervalFakeClock(t *testing.T) {
	qdir, _ := queueDir(t)
	oldClock := machineClock
	defer func() { machineClock = oldClock }()
	base := time.Now()
	var steps atomic.Int64
	machineClock = func() time.Time { return base.Add(time.Duration(steps.Add(1)) * time.Hour) }
	o := machineOptions(qdir, 1, func() hostpressure.Machine { return machineLoad(99, 4) }, 1.5, 0, 2*time.Second)
	ticket := mustEnqueue(t, o, "machine-paused")
	hold, err := Acquire(context.Background(), o, ticket, 10*time.Millisecond, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer hold.Release()
	if !hold.MachineExceeded || hold.MachineWaited != 2*time.Second {
		t.Fatalf("exceeded=%v waited=%s, want 2s accumulated in 1s clamps, not hours", hold.MachineExceeded, hold.MachineWaited)
	}
}

func TestMachineNonHeadNeverStartsAnyway(t *testing.T) {
	qdir, _ := queueDir(t)
	o := machineOptions(qdir, 2, func() hostpressure.Machine { return machineLoad(99, 4) }, 1.5, 0, 100*time.Millisecond)
	head := mustEnqueue(t, o, "machine-head")
	second := mustEnqueue(t, o, "machine-second")
	// Both are would-be grants (2 slots), but only the head's
	// refusal counts: the second never starts, even after a wait
	// that would exhaust its own maximum.
	if _, ok, err := TryAcquire(o, second); err != nil || ok {
		t.Fatalf("second TryAcquire ok=%v err=%v, want refused behind head", ok, err)
	}
	if _, ok, err := TryAcquire(o, second); err != nil || ok {
		t.Fatalf("second TryAcquire again ok=%v err=%v, want refused behind head", ok, err)
	}
	if _, ok, err := TryAcquire(o, head); err != nil || ok {
		t.Fatalf("head TryAcquire ok=%v err=%v, want refused by machine", ok, err)
	}
}

func TestMachineHeadOnlySlots(t *testing.T) {
	for _, slots := range []int{1, 2, 3} {
		qdir, _ := queueDir(t)
		var over atomic.Bool
		over.Store(true)
		o := machineOptions(qdir, slots, func() hostpressure.Machine {
			if over.Load() {
				return machineLoad(99, 4)
			}
			return machineLoad(0, 4)
		}, 1.5, 0, 100*time.Millisecond)
		head := mustEnqueue(t, o, "head")
		second := mustEnqueue(t, o, "second")
		if _, ok, err := TryAcquire(o, second); err != nil || ok {
			t.Fatalf("slots=%d second ok=%v err=%v, want refused", slots, ok, err)
		}
		over.Store(false)
		if _, ok, err := TryAcquire(o, head); err != nil || !ok {
			t.Fatalf("slots=%d head ok=%v err=%v, want granted when calm", slots, ok, err)
		}
	}
}

func TestMachineNonHeadTryAcquireExpiryRefused(t *testing.T) {
	qdir, _ := queueDir(t)
	o := machineOptions(qdir, 2, func() hostpressure.Machine { return machineLoad(99, 4) }, 1.5, 0, 100*time.Millisecond)
	head := mustEnqueue(t, o, "expiry-head")
	second := mustEnqueue(t, o, "expiry-second")
	// Even with a machineWaited past its own maximum, a non-head
	// ticket is refused: nobody passes the head.
	if _, ok, err, _, _, _, _, _ := tryAcquire(o, second, 200*time.Millisecond); err != nil || ok {
		t.Fatalf("non-head tryAcquire ok=%v err=%v, want refused past its own maximum", ok, err)
	}
	_ = head
}

func TestMachineNonHeadWaitsOwnMaximumAfterHead(t *testing.T) {
	qdir, _ := queueDir(t)
	o := machineOptions(qdir, 2, func() hostpressure.Machine { return machineLoad(99, 4) }, 1.5, 0, 100*time.Millisecond)
	head := mustEnqueue(t, o, "ownmax-head")
	second := mustEnqueue(t, o, "ownmax-second")
	type result struct {
		label string
		hold  *Hold
		err   error
	}
	done := make(chan result, 2)
	start := time.Now()
	go func() {
		h, err := Acquire(context.Background(), o, head, 10*time.Millisecond, nil)
		done <- result{"head", h, err}
	}()
	go func() {
		h, err := Acquire(context.Background(), o, second, 10*time.Millisecond, nil)
		done <- result{"second", h, err}
	}()
	first := <-done
	if first.err != nil || first.label != "head" {
		t.Fatalf("first=%+v, want head first", first)
	}
	_ = first.hold.Release()
	secondRes := <-done
	if secondRes.err != nil || secondRes.label != "second" {
		t.Fatalf("second=%+v", secondRes)
	}
	_ = secondRes.hold.Release()
	if elapsed := time.Since(start); elapsed < 190*time.Millisecond {
		t.Fatalf("second granted after %s, want its own maximum after the head (about 200ms)", elapsed)
	}
	if secondRes.hold.MachineWaited < 100*time.Millisecond {
		t.Fatalf("second MachineWaited=%s, want its own 100ms", secondRes.hold.MachineWaited)
	}
}

func TestMachineHeadCancelledNextStartsAtZero(t *testing.T) {
	qdir, _ := queueDir(t)
	o := machineOptions(qdir, 1, func() hostpressure.Machine { return machineLoad(99, 4) }, 1.5, 0, 100*time.Millisecond)
	head := mustEnqueue(t, o, "cancel-head")
	ctx, cancel := context.WithCancel(context.Background())
	go func() { time.Sleep(60 * time.Millisecond); cancel() }()
	if _, err := Acquire(ctx, o, head, 10*time.Millisecond, nil); err != context.Canceled {
		t.Fatalf("head Acquire err=%v, want context.Canceled", err)
	}
	next := mustEnqueue(t, o, "next-after-cancel")
	start := time.Now()
	hold, err := Acquire(context.Background(), o, next, 10*time.Millisecond, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer hold.Release()
	if time.Since(start) < 90*time.Millisecond {
		t.Fatalf("next granted after %s, want its own full maximum from zero", time.Since(start))
	}
	if !hold.MachineExceeded || hold.MachineWaited < 100*time.Millisecond {
		t.Fatalf("next exceeded=%v waited=%s", hold.MachineExceeded, hold.MachineWaited)
	}
}

func TestMachineRunWaitingLineRepetition(t *testing.T) {
	qdir, _ := queueDir(t)
	env := platform.EnvFromOS()
	env["SOHO_QUEUE_POLL_MS"] = "10"
	var calls atomic.Int64
	cfg := RunConfig{Dir: qdir, Slots: 1, Env: env, MaxLoadPerCore: 1.5, PressureWait: 5 * time.Minute,
		MachineReader: func() hostpressure.Machine {
			n := calls.Add(1)
			if n > 6 {
				return machineLoad(0, 12)
			}
			if n%2 == 0 {
				return machineLoad(99.9, 12)
			}
			return machineLoad(60.2, 12)
		}}
	var out, errBuf bytes.Buffer
	args := append([]string{"run", "--label", "machine-repeat"}, append([]string{"--"}, payloadArgv("exit", "0")...)...)
	if code := Run(args, cfg, &out, &errBuf); code != 0 {
		t.Fatalf("Run code=%d stderr=%q", code, errBuf.String())
	}
	if got := strings.Count(errBuf.String(), "machine busy:"); got != 1 {
		t.Fatalf("machine busy lines=%d stderr=%q, want 1 (same Kind, changing number)", got, errBuf.String())
	}
}

func TestMachineAgedBecomesHeadFreshStopsCounting(t *testing.T) {
	qdir, _ := queueDir(t)
	now := time.Now().UTC()
	past := machineOptions(qdir, 1, func() hostpressure.Machine { return machineLoad(99, 4) }, 1.5, 0, 100*time.Millisecond)
	past.Aging = 60 * time.Minute
	past.Now = func() time.Time { return now.Add(-2 * time.Hour) }
	aged := mustEnqueue(t, past, "aged-head")
	o := machineOptions(qdir, 1, func() hostpressure.Machine { return machineLoad(99, 4) }, 1.5, 0, 100*time.Millisecond)
	o.Aging = 60 * time.Minute
	o.Now = func() time.Time { return now }
	fresh, err := Enqueue(o, PriorityE2E, "fresh-e2e", "proj")
	if err != nil {
		t.Fatal(err)
	}
	type result struct {
		label string
		hold  *Hold
		err   error
	}
	done := make(chan result, 2)
	go func() {
		h, err := Acquire(context.Background(), o, aged, 10*time.Millisecond, nil)
		done <- result{"aged-head", h, err}
	}()
	go func() {
		h, err := Acquire(context.Background(), o, fresh, 10*time.Millisecond, nil)
		done <- result{"fresh-e2e", h, err}
	}()
	first := <-done
	if first.err != nil || first.label != "aged-head" || !first.hold.MachineExceeded {
		t.Fatalf("first=%+v, want the aged head to start anyway first", first)
	}
	agedDone := time.Now()
	_ = first.hold.Release()
	second := <-done
	if second.err != nil || second.label != "fresh-e2e" {
		t.Fatalf("second=%+v, want fresh-e2e after the head releases", second)
	}
	_ = second.hold.Release()
	// The fresh ticket counted from zero once it became head: it
	// waited its own maximum after the aged hold released.
	if second.hold.MachineWaited < 100*time.Millisecond {
		t.Fatalf("fresh MachineWaited=%s, want its own 100ms maximum", second.hold.MachineWaited)
	}
	_ = agedDone
}

func TestMachineStatusJSONAndText(t *testing.T) {
	qdir, _ := queueDir(t)
	cfg := RunConfig{Dir: qdir, Slots: 1, Env: platform.EnvFromOS(),
		MaxLoadPerCore: 1.5, MinMemoryPercent: 10, PressureWait: 5 * time.Minute,
		MachineReader: func() hostpressure.Machine { return machineLoad(60.2, 12) }}
	var out, errBuf bytes.Buffer
	if code := Status([]string{"status", "--json"}, cfg, &out, &errBuf); code != 0 {
		t.Fatalf("status code=%d stderr=%q", code, errBuf.String())
	}
	var doc struct {
		Schema  int `json:"schema"`
		Machine struct {
			LoadOneMinute *float64 `json:"load_one_minute"`
			LoadLimit     *float64 `json:"load_limit"`
			CPUs          *int     `json:"cpus"`
			Memory        string   `json:"memory"`
			Holding       bool     `json:"holding"`
			Reason        string   `json:"reason"`
		} `json:"machine"`
	}
	if err := json.Unmarshal(out.Bytes(), &doc); err != nil {
		t.Fatalf("decode %s: %v", out.String(), err)
	}
	if doc.Schema != 1 || !doc.Machine.Holding || doc.Machine.Reason != "load 60.2 over 18.0" ||
		doc.Machine.LoadLimit == nil || *doc.Machine.LoadLimit != 18 || doc.Machine.CPUs == nil || *doc.Machine.CPUs != 12 {
		t.Fatalf("machine=%+v raw=%s", doc.Machine, out.String())
	}
	out.Reset()
	if code := Status([]string{"status"}, cfg, &out, &errBuf); code != 0 {
		t.Fatalf("text status code=%d", code)
	}
	if !bytes.Contains(out.Bytes(), []byte("machine: load 60.2 limit 18.0 memory unknown; holding: load 60.2 over 18.0")) {
		t.Fatalf("text=%q, want machine line", out.String())
	}
	cfg.MachineReader = func() hostpressure.Machine { return hostpressure.Machine{} }
	out.Reset()
	if code := Status([]string{"status", "--json"}, cfg, &out, &errBuf); code != 0 {
		t.Fatalf("unknown status code=%d", code)
	}
	if !bytes.Contains(out.Bytes(), []byte(`"load_one_minute":null`)) || !bytes.Contains(out.Bytes(), []byte(`"memory":"unknown"`)) || !bytes.Contains(out.Bytes(), []byte(`"holding":false`)) {
		t.Fatalf("unknown machine JSON=%s", out.String())
	}
}

func TestMachineRealReaderPlausible(t *testing.T) {
	qdir, _ := queueDir(t)
	o := machineOptions(qdir, 1, nil, 1.5, 10, 5*time.Minute)
	// MachineReader nil: the default reads the real host.
	state := evaluateMachine(o.readMachineViaResolve(), 1.5, 10, 5*time.Minute)
	if state.Load != nil && *state.Load < 0 {
		t.Fatalf("load=%v, want non-negative", *state.Load)
	}
	if state.CPUs != nil && *state.CPUs < 1 {
		t.Fatalf("cpus=%d, want at least 1", *state.CPUs)
	}
	if state.Memory != "normal" && state.Memory != "warn" && state.Memory != "critical" && state.Memory != "unknown" {
		t.Fatalf("memory=%q", state.Memory)
	}
}

// readMachineViaResolve resolves the default reader the same way a
// production Options would.
func (o Options) readMachineViaResolve() hostpressure.Machine {
	r, err := o.resolve()
	if err != nil {
		return hostpressure.Machine{}
	}
	return r.readMachine()
}

func TestMachineAgedWaiterStillOrderedUnderMachineCheck(t *testing.T) {
	qdir, _ := queueDir(t)
	now := time.Now().UTC()
	o := machineOptions(qdir, 1, func() hostpressure.Machine { return machineLoad(99, 4) }, 1.5, 0, 5*time.Minute)
	o.Aging = 60 * time.Minute
	o.Now = func() time.Time { return now }
	// Aged ticket enqueued with a past arrival via a fixed Now, then a fresh e2e.
	past := machineOptions(qdir, 1, func() hostpressure.Machine { return machineLoad(99, 4) }, 1.5, 0, 5*time.Minute)
	past.Aging = 60 * time.Minute
	past.Now = func() time.Time { return now.Add(-2 * time.Hour) }
	agedTicket := mustEnqueue(t, past, "machine-aged")
	fresh, err := Enqueue(o, PriorityE2E, "machine-fresh", "proj")
	if err != nil {
		t.Fatal(err)
	}
	if _, ok, err := TryAcquire(o, agedTicket); err != nil || ok {
		t.Fatalf("aged under machine ok=%v err=%v, want refused", ok, err)
	}
	low := machineOptions(qdir, 1, func() hostpressure.Machine { return machineLoad(0, 4) }, 1.5, 0, 5*time.Minute)
	low.Aging = 60 * time.Minute
	low.Now = func() time.Time { return now }
	if _, ok, err := TryAcquire(low, fresh); err != nil || ok {
		t.Fatalf("fresh e2e granted before aged: ok=%v err=%v", ok, err)
	}
	hold, ok, err := TryAcquire(low, agedTicket)
	if err != nil || !ok {
		t.Fatalf("aged grant ok=%v err=%v, want granted first", ok, err)
	}
	_ = hold.Release()
}

// TestMachineWaitObserve pins what counts toward the maximum: a round with a
// busy scan lock (no rank) keeps the count, and only another ticket ahead
// takes it back to zero.
func TestMachineWaitObserve(t *testing.T) {
	t.Parallel()
	start := time.Unix(1000, 0)
	at := func(seconds int) time.Time { return start.Add(time.Duration(seconds) * time.Second) }
	const poll = 2 * time.Second
	type round struct {
		rank    int
		held    bool
		seconds int
	}
	for _, tt := range []struct {
		name   string
		rounds []round
		want   time.Duration
	}{
		{"refused rounds add up", []round{{0, true, 0}, {0, true, 2}, {0, true, 4}}, 4 * time.Second},
		{"a busy scan lock keeps the count", []round{{0, true, 0}, {0, true, 2}, {-1, false, 4}, {0, true, 6}}, 6 * time.Second},
		{"many busy rounds add one limited interval", []round{{0, true, 0}, {-1, false, 2}, {-1, false, 4}, {-1, false, 6}, {-1, false, 8}, {0, true, 10}}, 6 * time.Second},
		{"another ticket ahead starts again", []round{{0, true, 0}, {0, true, 2}, {1, false, 4}, {0, true, 6}, {0, true, 8}}, 2 * time.Second},
		{"behind another ticket nothing counts", []round{{1, false, 0}, {1, false, 2}, {1, false, 4}}, 0},
		{"a round that waits for a slot ends the interval", []round{{0, true, 0}, {0, false, 2}, {0, false, 4}, {0, true, 6}, {0, true, 8}}, 4 * time.Second},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var w machineWait
			for _, r := range tt.rounds {
				w.observe(r.rank == 0, r.rank, r.held, at(r.seconds), poll)
			}
			if w.total != tt.want {
				t.Errorf("total = %v, want %v", w.total, tt.want)
			}
		})
	}
}
