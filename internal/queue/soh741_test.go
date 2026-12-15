//go:build !windows

package queue

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/djalmajr/soho/internal/testutil/testenv"
)

// --- SOH-741 E1/F2: a pre-grace signal crossing the inGrace publication ---

// TestSoh741PreGraceSignalCrossingGraceStartKeeps124 holds a signal
// recorded before the grace (afterRecordForTest runs after the
// recording, before the forwarder's inGrace check) until the monitor's
// own grace SIGTERM has landed -- i.e. until graceStartSeq and inGrace
// are both published. The forwarder then queues the record into the
// grace path, but its stamp is at graceStartSeq, so it must earn no
// credit: the payload is not killed and completes its own exit 7
// during the grace, and the result is the documented 124.
func TestSoh741PreGraceSignalCrossingGraceStartKeeps124(t *testing.T) {
	dir := t.TempDir()
	termFile := filepath.Join(dir, "terms")
	doneFile := filepath.Join(dir, "completed")
	script := fmt.Sprintf(`trap 'echo x >> %q' TERM; n=0; while [ $n -lt 40 ]; do sleep 0.05; n=$((n+1)); done; echo done >> %q; exit 7`, termFile, doneFile)

	oldGrace := maxHoldStopGrace
	maxHoldStopGrace = 5 * time.Second
	t.Cleanup(func() { maxHoldStopGrace = oldGrace })

	var held atomic.Bool
	var timedOut atomic.Bool
	afterRecordForTest = func() {
		if !held.CompareAndSwap(false, true) {
			return
		}
		// The forwarded pre-grace TERM is the first line; the
		// monitor's grace TERM (sent only after graceStartSeq is
		// published with inGrace) is the second. Holding until
		// the second line proves the crossing happened after the
		// publication, with the record's stamp at graceStartSeq.
		deadline := time.Now().Add(4 * time.Second)
		for {
			if data, err := os.ReadFile(termFile); err == nil && strings.Count(string(data), "\n") >= 2 {
				return
			}
			if time.Now().After(deadline) {
				timedOut.Store(true)
				return
			}
			time.Sleep(5 * time.Millisecond)
		}
	}
	t.Cleanup(func() { afterRecordForTest = nil })

	req := runRequest{
		label:      "soh741-crossing",
		argv:       []string{"sh", "-c", script},
		maxHold:    400 * time.Millisecond,
		hasMaxHold: true,
		stop:       true,
	}
	sigCh := make(chan os.Signal, 4)
	var outBuf, errBuf syncBuffer
	done := make(chan childOutcome, 1)
	go func() {
		done <- runChild(req, t.TempDir(), testenv.CleanEnv(t), nil, sigCh, &outBuf, &errBuf, false, 400*time.Millisecond)
	}()
	time.Sleep(50 * time.Millisecond)
	sigCh <- syscall.SIGTERM
	var out childOutcome
	select {
	case out = <-done:
	case <-time.After(10 * time.Second):
		t.Fatalf("runChild did not return (stderr=%q)", errBuf.String())
	}
	if timedOut.Load() {
		t.Fatalf("pre-grace signal never crossed the grace publication (terms=%q stderr=%q)", readSoh741File(termFile), errBuf.String())
	}
	if _, err := os.Stat(doneFile); err != nil {
		t.Fatalf("payload did not complete its own exit (pre-grace crossing killed it): %v (stderr=%q)", err, errBuf.String())
	}
	if out.code != 124 || !out.maxHoldStopped {
		t.Fatalf("code=%d maxHoldStopped=%v, want 124/true (pre-grace signal crossing inGrace earns no credit)", out.code, out.maxHoldStopped)
	}
}

func readSoh741File(path string) string {
	data, err := os.ReadFile(path)
	if err != nil {
		return "<unreadable>"
	}
	return string(data)
}

// --- SOH-741 E2/F3: runChild-level drain and credited-branch proof ---

// runSoh741Child runs runChild for a TERM/INT-ignoring payload that
// exits 7 during the stop grace, with the test hooks installed by the
// caller on sigCh (the channel the hooks inject into).
func runSoh741Child(t *testing.T, sigCh chan os.Signal) childOutcome {
	t.Helper()
	oldGrace := maxHoldStopGrace
	maxHoldStopGrace = 5 * time.Second
	t.Cleanup(func() { maxHoldStopGrace = oldGrace })
	req := runRequest{
		label:      "soh741-drain",
		argv:       []string{"sh", "-c", `trap "" TERM INT; sleep 1; exit 7`},
		maxHold:    150 * time.Millisecond,
		hasMaxHold: true,
		stop:       true,
	}
	var outBuf, errBuf syncBuffer
	done := make(chan childOutcome, 1)
	go func() {
		done <- runChild(req, t.TempDir(), testenv.CleanEnv(t), nil, sigCh, &outBuf, &errBuf, false, 150*time.Millisecond)
	}()
	select {
	case out := <-done:
		return out
	case <-time.After(10 * time.Second):
		t.Fatalf("runChild did not return (stderr=%q)", errBuf.String())
		return childOutcome{}
	}
}

// TestSoh741FinalDrainAfterMonitorYieldsSignalCode injects a signal
// after the forwarder and the monitor have exited (beforeFinalDrainForTest
// runs before the final drain), so only the final drain can record it
// and only the credited branch can turn that record into 143/130.
// Removing the final drain or the credited branch falls back to 124.
func TestSoh741FinalDrainAfterMonitorYieldsSignalCode(t *testing.T) {
	cases := []struct {
		name string
		sig  syscall.Signal
		want int
	}{
		{"SIGTERM", syscall.SIGTERM, 143},
		{"SIGINT", syscall.SIGINT, 130},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			sigCh := make(chan os.Signal, 4)
			beforeFinalDrainForTest = func() { sigCh <- tc.sig }
			t.Cleanup(func() { beforeFinalDrainForTest = nil })
			out := runSoh741Child(t, sigCh)
			if out.code != tc.want || out.maxHoldStopped {
				t.Fatalf("code=%d maxHoldStopped=%v, want %d/false (signal recorded by the final drain after the monitor exited)", out.code, out.maxHoldStopped, tc.want)
			}
		})
	}
}

// TestSoh741ForwarderDrainAtDoneYieldsSignalCode buffers a signal as
// done closes (beforeForwarderDrainForTest injects it inside the
// forwarder's done branch) and observes, right after the forwarder's
// own drain, that the buffer is empty: removing that drain leaves the
// signal buffered at the observation point even though the final
// drain would later rescue the code. The recorded signal is credited
// at the result, so the outcome is 143/130, not 124.
func TestSoh741ForwarderDrainAtDoneYieldsSignalCode(t *testing.T) {
	cases := []struct {
		name string
		sig  syscall.Signal
		want int
	}{
		{"SIGTERM", syscall.SIGTERM, 143},
		{"SIGINT", syscall.SIGINT, 130},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			sigCh := make(chan os.Signal, 4)
			var undrained atomic.Int32
			beforeForwarderDrainForTest = func() {
				select {
				case sigCh <- tc.sig:
				default:
				}
			}
			afterForwarderDrainForTest = func() {
				if len(sigCh) != 0 {
					undrained.Store(1)
				}
			}
			t.Cleanup(func() {
				beforeForwarderDrainForTest = nil
				afterForwarderDrainForTest = nil
			})
			out := runSoh741Child(t, sigCh)
			if undrained.Load() != 0 {
				t.Fatalf("signal still buffered after the forwarder drain (code=%d): the done-branch drain did not run", out.code)
			}
			if out.code != tc.want || out.maxHoldStopped {
				t.Fatalf("code=%d maxHoldStopped=%v, want %d/false (signal recorded by the forwarder drain at done, credited at the result)", out.code, out.maxHoldStopped, tc.want)
			}
		})
	}
}
