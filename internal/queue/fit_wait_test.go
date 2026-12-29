//go:build !windows

package queue

import (
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/djalmajr/soho/internal/hostpressure"
)

// runBehindHolder starts holder, runs args behind it until the machine was
// read at least rounds times, ends holder and returns what the waiter
// wrote. The machine and the process table are fake.
func runBehindHolder(t *testing.T, machine hostpressure.Machine, slots, rounds int, holder EnqueueSpec, args ...string) string {
	t.Helper()
	qdir, _ := queueDir(t)
	var reads atomic.Int64
	cfg := runTestConfig(qdir)
	cfg.Cwd = projectDir(t)
	cfg.Slots, cfg.ReservePercent, cfg.StartGap, cfg.PressureWait = slots, 20, 0, 5*time.Minute
	cfg.MachineReader = func() hostpressure.Machine { reads.Add(1); return machine }
	cfg.ProcReader = func() ([]procInfo, error) { return nil, nil }
	o := cfg.options()
	hold := mustAcquireW(t, o, enqueueSpec(t, o, "holder", holder))
	reads.Store(0)
	var out, errBuf syncBuffer
	done := make(chan int, 1)
	go func() {
		done <- Run(append(append([]string{"run", "--label", "waiter"}, args...), append([]string{"--"}, payloadArgv("exit", "0")...)...), cfg, &out, &errBuf)
	}()
	deadline := time.Now().Add(20 * time.Second)
	for reads.Load() < int64(rounds) || !strings.Contains(errBuf.String(), "waiting:") {
		if time.Now().After(deadline) {
			t.Fatalf("the waiter did not wait: %d readings, stderr=%q", reads.Load(), errBuf.String())
		}
		time.Sleep(5 * time.Millisecond)
	}
	_ = hold.Release()
	select {
	case code := <-done:
		if code != 0 {
			t.Fatalf("waiter code=%d, want 0 (stderr=%q)", code, errBuf.String())
		}
	case <-time.After(20 * time.Second):
		t.Fatalf("the waiter did not run after the holder ended (stderr=%q)", errBuf.String())
	}
	return errBuf.String()
}

// With the limit reached, the line of `queue run` names the slot and the
// lock that also holds the job back.
func TestFitWaitingLineNamesSlotAndLock(t *testing.T) {
	text := runBehindHolder(t, fitMachine(64<<30, 64<<30, 16), 1, 1,
		EnqueueSpec{Locks: []string{"screen"}, WeightMemoryBytes: 1 << 30, WeightCores: 1}, "--lock", "screen")
	for _, line := range strings.Split(text, "\n") {
		if strings.Contains(line, `slot held by "holder"`) && strings.Contains(line, `lock screen held by "holder"`) {
			return
		}
	}
	t.Fatalf("stderr=%q, want one line with the slot and the lock", text)
}

// Memory that cannot be read turns one check off and says so once, however
// many rounds the job waits.
func TestFitUnreadableMemoryWarnsOnce(t *testing.T) {
	machine := fitMachine(16<<30, 0, 8)
	machine.MemoryAvailableBytes = nil
	text := runBehindHolder(t, machine, 0, 12,
		EnqueueSpec{WeightMemoryBytes: 8 << 30, WeightCores: 1}, "--memory", "8G", "--cores", "1")
	if n := strings.Count(text, "warning: machine pressure memory unavailable; continuing without that check"); n != 1 {
		t.Fatalf("stderr=%q has %d warnings, want 1", text, n)
	}
}
