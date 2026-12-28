package once

import (
	"encoding/json"
	"io"
	"strings"
	"sync"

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

// pumpTee copies r to w as it arrives, feeding complete lines to d.
// A line longer than teeLineKeep keeps only its first bytes for the
// detection; every byte is forwarded. activity, when set, is called
// on each chunk that arrives, before it is written. Read returns as
// soon as any byte is available, so a stream with no newline yet
// still forwards (and resets the caller's idle clock).
func pumpTee(r io.Reader, w io.Writer, d *teeDetector, activity func()) {
	buf := make([]byte, 4096)
	kept := make([]byte, 0, 1024)
	for {
		n, err := r.Read(buf)
		if n > 0 {
			if activity != nil {
				activity()
			}
			_, _ = w.Write(buf[:n])
			rest := buf[:n]
			for {
				i := indexByte(rest, '\n')
				if i < 0 {
					break
				}
				if len(kept) < teeLineKeep {
					if room := teeLineKeep - len(kept); i+1 > room {
						kept = append(kept, rest[:room]...)
					} else {
						kept = append(kept, rest[:i+1]...)
					}
				}
				d.feed(string(kept))
				kept = kept[:0]
				rest = rest[i+1:]
			}
			if len(rest) > 0 && len(kept) < teeLineKeep {
				if room := teeLineKeep - len(kept); len(rest) > room {
					kept = append(kept, rest[:room]...)
				} else {
					kept = append(kept, rest...)
				}
			}
		}
		if err != nil {
			if len(kept) > 0 {
				d.feed(string(kept))
			}
			return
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
