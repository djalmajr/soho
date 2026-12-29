package once

import (
	"encoding/json"
	"io"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/djalmajr/soho/internal/gotest"
)

// teeDetector watches a `go test` run's output, one line at a time,
// while the output is copied through: it keeps only the first bytes
// of each line, so a very long line never grows the memory.
type teeDetector struct {
	mu         sync.Mutex
	json       bool
	ran        bool // text: an ok line without [no tests to run]; json: a test-level run/pass/fail
	noTestSeen bool
	seen       bool // json: a package-level run/pass/fail/skip event
}

func newTeeDetector(argv []string) *teeDetector {
	return &teeDetector{json: gotest.IsJSONCommand(argv)}
}

func (d *teeDetector) feed(line string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	trimmed := strings.TrimSpace(line)
	if d.json {
		var event struct {
			Action string `json:"Action"`
			Test   string `json:"Test"`
		}
		if err := json.Unmarshal([]byte(trimmed), &event); err != nil {
			return
		}
		switch event.Action {
		case "run", "pass", "fail":
			d.seen = true
			if event.Test != "" {
				d.ran = true
			}
		case "skip":
			if event.Test == "" {
				d.seen = true
			}
		}
		return
	}
	if strings.Contains(trimmed, "testing: warning: no tests to run") {
		d.noTestSeen = true
		return
	}
	isOK := strings.HasPrefix(trimmed, "ok ") || strings.HasPrefix(trimmed, "ok\t")
	isUnknown := strings.HasPrefix(trimmed, "? ") || strings.HasPrefix(trimmed, "?\t")
	if !isOK && !isUnknown {
		return
	}
	if strings.Contains(trimmed, "[no tests to run]") || strings.Contains(trimmed, "[no test files]") {
		d.noTestSeen = true
		return
	}
	if isOK {
		d.ran = true
	}
}

func (d *teeDetector) noTest() bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.json {
		return d.seen && !d.ran
	}
	return d.noTestSeen && !d.ran
}

const teeLineKeep = 8192

// teePumpTracker records which pumps are inside a Write and which
// have finished, for the shared end-of-wait: the 2 seconds count
// only while no pump is in a write.
type teePumpTracker struct {
	mu      sync.Mutex
	writing int
	done    int
	changed chan struct{} // notified on every state change
}

func newTeePumpTracker() *teePumpTracker {
	return &teePumpTracker{changed: make(chan struct{}, 8)}
}

func (t *teePumpTracker) poke() {
	select {
	case t.changed <- struct{}{}:
	default:
	}
}

func (t *teePumpTracker) writeStart() {
	t.mu.Lock()
	t.writing++
	t.mu.Unlock()
	t.poke()
}

func (t *teePumpTracker) writeEnd() {
	t.mu.Lock()
	t.writing--
	t.mu.Unlock()
	t.poke()
}

func (t *teePumpTracker) markDone() {
	t.mu.Lock()
	t.done++
	t.mu.Unlock()
	t.poke()
}

func (t *teePumpTracker) snapshot() (writing, done int) {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.writing, t.done
}

// pumpTee copies r to w as it arrives, feeding complete lines to d.
// A line longer than teeLineKeep keeps only its first bytes for the
// detection; every byte is forwarded. The tracker marks the write
// phase around each Write.
// Read returns as soon as any byte is available, so a stream with
// no newline yet still forwards.
func pumpTee(r io.Reader, w io.Writer, d *teeDetector, tracker *teePumpTracker) {
	buf := make([]byte, 4096)
	kept := make([]byte, 0, 1024)
	keep := func(part []byte) {
		if room := teeLineKeep - len(kept); len(part) > room {
			part = part[:room]
		}
		kept = append(kept, part...)
	}
	for {
		n, err := r.Read(buf)
		if n > 0 {
			if tracker != nil {
				tracker.writeStart()
			}
			_, _ = w.Write(buf[:n])
			if tracker != nil {
				tracker.writeEnd()
			}
			rest := buf[:n]
			for {
				i := indexByte(rest, '\n')
				if i < 0 {
					break
				}
				keep(rest[:i+1])
				d.feed(string(kept))
				kept = kept[:0]
				rest = rest[i+1:]
			}
			keep(rest)
		}
		if err != nil {
			if len(kept) > 0 {
				d.feed(string(kept))
			}
			return
		}
	}
}

// waitTeePumps is the one end-of-wait for both systems, called
// after the command has ended. The 2 seconds count only while no
// pump is inside a write: a blocked write stops the clock, and the
// clock starts again from zero when that write ends. The reads are
// closed only when no write is in progress. A signal on signaled
// (nil on Windows), already forwarded to the group, ends the wait at
// once: onSignal closes the reads and its return value is the exit
// code. It
// returns (0, false) when the pumps drained or the idle bound
// closed the reads, and (code, true) when a signal ended the wait.
func waitTeePumps(tracker *teePumpTracker, pumpDone <-chan struct{}, signaled <-chan os.Signal, closeReads func(), onSignal func(os.Signal) int) (int, bool) {
	deadline := time.Now().Add(2 * time.Second)
	for {
		writing, done := tracker.snapshot()
		if done >= 2 {
			return 0, false
		}
		if writing > 0 {
			select {
			case <-pumpDone:
				tracker.markDone()
			case s := <-signaled:
				return onSignal(s), true
			case <-tracker.changed:
				deadline = time.Now().Add(2 * time.Second)
			}
			continue
		}
		remaining := time.Until(deadline)
		if remaining <= 0 {
			closeReads()
			for func() bool { _, d := tracker.snapshot(); return d < 2 }() {
				<-pumpDone
				tracker.markDone()
			}
			return 0, false
		}
		select {
		case <-pumpDone:
			tracker.markDone()
		case s := <-signaled:
			return onSignal(s), true
		case <-tracker.changed:
			deadline = time.Now().Add(2 * time.Second)
		case <-time.After(remaining):
			closeReads()
			for func() bool { _, d := tracker.snapshot(); return d < 2 }() {
				<-pumpDone
				tracker.markDone()
			}
			return 0, false
		}
	}
}

func indexByte(b []byte, c byte) int {
	for i, v := range b {
		if v == c {
			return i
		}
	}
	return -1
}
