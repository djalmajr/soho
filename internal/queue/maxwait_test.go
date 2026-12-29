//go:build !windows

package queue

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/djalmajr/soho/internal/platform"
)

func TestMaxWaitParse(t *testing.T) {
	for _, args := range [][]string{
		{"run", "--max-wait", "0", "--", "true"},
		{"run", "--max-wait", "500ms", "--", "true"},
		{"run", "--max-wait", "25h", "--", "true"},
		{"run", "--max-wait", "abc", "--", "true"},
		{"run", "--max-wait"},
	} {
		if _, problem := parseRunArgs(args); problem == "" {
			t.Fatalf("parseRunArgs(%v) ok, want usage error", args)
		}
	}
	req, problem := parseRunArgs([]string{"run", "--max-wait", "1s", "--", "true"})
	if problem != "" || !req.hasMaxWait || req.maxWait != time.Second {
		t.Fatalf("parse 1s req=%+v problem=%q", req, problem)
	}
	req, problem = parseRunArgs([]string{"run", "--max-wait=24h", "--", "true"})
	if problem != "" || req.maxWait != 24*time.Hour {
		t.Fatalf("parse 24h req=%+v problem=%q", req, problem)
	}
	if _, problem := parseRunArgs([]string{"run", "--once", "--", "soho", "once", "--", "true"}); problem == "" {
		t.Fatal("--once with soho once: want usage error")
	}
	if _, problem := parseRunArgs([]string{"run", "--once", "--", "/bin/soho", "once"}); problem == "" {
		t.Fatal("--once with absolute soho once: want usage error")
	}
}

func TestMaxWaitGivesUp(t *testing.T) {
	qdir, _ := queueDir(t)
	p := projectDir(t)
	pidFile := filepath.Join(p, "holder.pid")
	holder := startQueueRun(t, p, qdir, 1,
		append([]string{"run", "--label", "maxwait-holder"}, append([]string{"--"}, payloadArgv("sleep", pidFile)...)...)...)
	waitFile(t, pidFile)

	waiter := startQueueRun(t, p, qdir, 1,
		append([]string{"run", "--label", "maxwait-waiter", "--max-wait", "1s"}, append([]string{"--"}, payloadArgv("exit", "0")...)...)...)
	if code := waiter.waitCode(t); code != 75 {
		t.Fatalf("max-wait waiter code=%d stderr=%q, want 75", code, waiter.stderr())
	}
	if !strings.Contains(waiter.stderr(), "soho queue: gave up after 1s; the command did not run") {
		t.Fatalf("waiter stderr=%q, want the gave-up line", waiter.stderr())
	}
	if entries, _ := os.ReadDir(waitingDir(qdir)); len(entries) != 0 {
		t.Fatalf("waiting dir after give-up = %v, want no ticket left", entries)
	}
	killPayloadPid(t, pidFile)
	if code := holder.waitCode(t); code != 137 {
		t.Fatalf("holder code=%d, want 137 after kill", code)
	}
}

func TestMaxWaitTurnBeforeDeadline(t *testing.T) {
	qdir, _ := queueDir(t)
	p := projectDir(t)
	pidFile := filepath.Join(p, "holder.pid")
	holder := startQueueRun(t, p, qdir, 1,
		append([]string{"run", "--label", "turn-holder"}, append([]string{"--"}, payloadArgv("sleep", pidFile)...)...)...)
	waitFile(t, pidFile)
	waiter := startQueueRun(t, p, qdir, 1,
		append([]string{"run", "--label", "turn-waiter", "--max-wait", "5s"}, append([]string{"--"}, payloadArgv("exit", "0")...)...)...)
	waitForWaiting(t, Options{Dir: qdir, Slots: 1, Env: platform.EnvFromOS()}, "turn-waiter")
	killPayloadPid(t, pidFile)
	if code := waiter.waitCode(t); code != 0 {
		t.Fatalf("turn-before-deadline waiter code=%d stderr=%q, want 0", code, waiter.stderr())
	}
	if strings.Contains(waiter.stderr(), "gave up") {
		t.Fatalf("waiter stderr=%q, want no gave-up line", waiter.stderr())
	}
	if code := holder.waitCode(t); code != 137 {
		t.Fatalf("holder code=%d, want 137", code)
	}
}

func TestMaxWaitSignalWhileWaiting(t *testing.T) {
	qdir, _ := queueDir(t)
	p := projectDir(t)
	pidFile := filepath.Join(p, "holder.pid")
	holder := startQueueRun(t, p, qdir, 1,
		append([]string{"run", "--label", "sig-holder"}, append([]string{"--"}, payloadArgv("sleep", pidFile)...)...)...)
	waitFile(t, pidFile)
	waiter := startQueueRun(t, p, qdir, 1,
		append([]string{"run", "--label", "sig-waiter", "--max-wait", "30s"}, append([]string{"--"}, payloadArgv("exit", "0")...)...)...)
	waitForWaiting(t, Options{Dir: qdir, Slots: 1, Env: platform.EnvFromOS()}, "sig-waiter")
	waiter.signal(t, 15) // SIGTERM
	if code := waiter.waitCode(t); code != 143 {
		t.Fatalf("signalled waiter code=%d stderr=%q, want 143, not 75", code, waiter.stderr())
	}
	if strings.Contains(waiter.stderr(), "gave up") {
		t.Fatalf("waiter stderr=%q, want no gave-up line", waiter.stderr())
	}
	killPayloadPid(t, pidFile)
	_ = holder.waitCode(t)
}

func TestMaxWaitShorterThanPoll(t *testing.T) {
	// In-process: poll is 60s, the deadline is 1s. The deadline
	// context ends the wait instead of the poll timer.
	qdir, _ := queueDir(t)
	p := projectDir(t)
	base := time.Now().UTC()
	o := Options{Dir: qdir, Slots: 1, Env: platform.EnvFromOS(), Now: func() time.Time { return base }}
	holderTicket, err := EnqueueWith(o, PriorityNormal, "poll-holder", "proj", EnqueueSpec{})
	if err != nil {
		t.Fatal(err)
	}
	hold, err := Acquire(context.Background(), o, holderTicket, 10*time.Millisecond, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = hold.Release() }()

	env := platform.EnvFromOS()
	env["SOHO_QUEUE_POLL_MS"] = "60000"
	var out, errBuf bytes.Buffer
	var mu sync.Mutex
	done := make(chan int, 1)
	go func() {
		code := Run([]string{"run", "--label", "poll-waiter", "--max-wait", "1s", "--", "true"}, RunConfig{Dir: qdir, Slots: 1, Env: env, Cwd: p}, &out, &errBuf)
		done <- code
	}()
	select {
	case code := <-done:
		mu.Lock()
		defer mu.Unlock()
		if code != 75 || !strings.Contains(errBuf.String(), "gave up after 1s") {
			t.Fatalf("shorter-than-poll code=%d stderr=%q, want 75 with gave-up line", code, errBuf.String())
		}
	case <-time.After(10 * time.Second):
		t.Fatal("waiter did not give up within 10s with a 60s poll")
	}
}
