//go:build !windows

package queue

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/djalmajr/soho/internal/testutil/testenv"
)

// --- SOH-754: the end-of-tolerance drainGrace consumes the uncredited
// record, not the grace loop ---
//
// A pre-grace SIGTERM is recorded before graceStartSeq is published
// (uncredited) and held in the forwarder (afterRecordForTest) before
// it can be queued to graceInterrupt, so neither grace loop can
// consume it. The monitor's endOfToleranceDrainForTest seam then
// holds the monitor just before the expiry drainGrace on both the
// foreground and background paths: while it is held, the test
// releases the forwarder (queuing the uncredited record) and proves
// the queueing happened-before by forwarding a SIGHUP probe the
// payload logs -- the forwarder queues the record before it reads
// the next signal. Releasing the seam then leaves the expiry
// drainGrace as the only consumer: it receives the record (the
// seam's second call), killOnSignal declines it as uncredited, and
// the expiry SIGKILL still lands (124). Removing the expiry
// drainGrace leaves the seam's second call unmade and this test
// fails, with no sleep-based window deciding the interleaving: the
// grace length only bounds the runtime, because the monitor waits
// at the seam until the test releases it.

func runSoh754ExpiryDrainGrace(t *testing.T, fg bool) {
	t.Helper()
	dir := t.TempDir()
	termFile := filepath.Join(dir, "terms")
	probeFile := filepath.Join(dir, "probe")
	pidFile := filepath.Join(dir, "payload.pid")
	doneFile := filepath.Join(dir, "completed")
	script := fmt.Sprintf(`trap 'echo x >> %q' TERM; trap 'echo p >> %q' HUP; echo $$ > %q; n=0; while [ $n -lt 240 ]; do sleep 0.05; n=$((n+1)); done; echo done >> %q; exit 7`, termFile, probeFile, pidFile, doneFile)

	oldGrace := maxHoldStopGrace
	maxHoldStopGrace = 800 * time.Millisecond
	t.Cleanup(func() { maxHoldStopGrace = oldGrace })

	releaseForwarder := make(chan struct{})
	releaseSeam := make(chan struct{})
	var closeForwarder, closeSeam sync.Once
	release := func() { closeSeam.Do(func() { close(releaseSeam) }) }
	t.Cleanup(func() {
		closeForwarder.Do(func() { close(releaseForwarder) })
		release()
		afterRecordForTest = nil
		endOfToleranceDrainForTest = nil
		pid, err := strconv.Atoi(strings.TrimSpace(readSoh741File(pidFile)))
		if err == nil && pid > 1 && !pidGone(pid) {
			killRecordedPid(pid)
		}
	})

	var held atomic.Bool
	afterRecordForTest = func() {
		if !held.CompareAndSwap(false, true) {
			return
		}
		<-releaseForwarder
	}
	var seamCalls atomic.Int32
	var drained atomic.Bool
	endOfToleranceDrainForTest = func() {
		if seamCalls.Add(1) == 1 {
			// First call: the monitor is paused just before the
			// expiry drainGrace, past both grace loops.
			<-releaseSeam
			return
		}
		// Later call: a drainGrace received a queued record.
		drained.Store(true)
	}

	var errBuf syncBuffer
	waitFor := func(what string, cond func() bool) {
		t.Helper()
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			if cond() {
				return
			}
			time.Sleep(5 * time.Millisecond)
		}
		t.Fatalf("timed out waiting for %s (terms=%q probe=%q seamCalls=%d drained=%v stderr=%q)", what, readSoh741File(termFile), readSoh741File(probeFile), seamCalls.Load(), drained.Load(), errBuf.String())
	}

	req := runRequest{
		label:      "soh754-expiry-drain",
		argv:       []string{"sh", "-c", script},
		maxHold:    250 * time.Millisecond,
		hasMaxHold: true,
		stop:       true,
	}
	sigCh := make(chan os.Signal, 4)
	var outBuf syncBuffer
	done := make(chan childOutcome, 1)
	go func() {
		done <- runChild(req, t.TempDir(), testenv.CleanEnv(t), nil, sigCh, &outBuf, &errBuf, fg, 250*time.Millisecond)
	}()

	// The pid file is written after both traps are installed, so a
	// SIGTERM sent from here on is logged by the payload.
	waitFor("payload pid file", func() bool {
		pid, err := strconv.Atoi(strings.TrimSpace(readSoh741File(pidFile)))
		return err == nil && pid > 1
	})
	sigCh <- syscall.SIGTERM
	// Term 1 is the forwarded pre-grace TERM; term 2 is the monitor's
	// grace TERM, sent only after graceStartSeq (the recorded
	// signal's stamp) and inGrace are published.
	waitFor("grace TERM (2 terms)", func() bool {
		data, err := os.ReadFile(termFile)
		return err == nil && strings.Count(string(data), "\n") >= 2
	})
	// The grace timer may be running until the seam pause; the pause
	// is what makes the expiry drain the only possible consumer.
	waitFor("monitor paused at expiry seam", func() bool { return seamCalls.Load() >= 1 })
	closeForwarder.Do(func() { close(releaseForwarder) })
	sigCh <- syscall.SIGHUP
	// The forwarder queues the held record before it reads the
	// probe, so the payload's probe line proves the record is
	// already in graceInterrupt.
	waitFor("probe HUP logged", func() bool {
		data, err := os.ReadFile(probeFile)
		return err == nil && strings.Contains(string(data), "p")
	})
	release()

	var out childOutcome
	select {
	case out = <-done:
	case <-time.After(10 * time.Second):
		t.Fatalf("runChild did not return (terms=%q probe=%q seamCalls=%d drained=%v stderr=%q)", readSoh741File(termFile), readSoh741File(probeFile), seamCalls.Load(), drained.Load(), errBuf.String())
	}
	if !drained.Load() || seamCalls.Load() != 2 {
		t.Fatalf("end-of-tolerance drainGrace did not consume the uncredited record (seamCalls=%d drained=%v code=%d stderr=%q)", seamCalls.Load(), drained.Load(), out.code, errBuf.String())
	}
	if out.code != 124 || !out.maxHoldStopped {
		t.Fatalf("code=%d maxHoldStopped=%v, want 124/true (uncredited record declined, expiry kill lands, stderr=%q)", out.code, out.maxHoldStopped, errBuf.String())
	}
	if _, err := os.Stat(doneFile); err == nil {
		t.Fatalf("payload completed its own loop: the expiry kill never landed (stderr=%q)", errBuf.String())
	}
	pid, err := strconv.Atoi(strings.TrimSpace(readSoh741File(pidFile)))
	if err != nil || pid <= 1 {
		t.Fatalf("payload pid unreadable (%q: %v stderr=%q)", readSoh741File(pidFile), err, errBuf.String())
	}
	waitPidGone(t, pid, "TERM-trapping payload")
}

// Fg: the foreground expiry drainGrace is the consumer.
func TestSoh754ExpiryDrainGraceConsumesUncreditedForeground(t *testing.T) {
	runSoh754ExpiryDrainGrace(t, true)
}

// Bg: the background expiry drainGrace is the consumer.
func TestSoh754ExpiryDrainGraceConsumesUncreditedBackground(t *testing.T) {
	runSoh754ExpiryDrainGrace(t, false)
}
