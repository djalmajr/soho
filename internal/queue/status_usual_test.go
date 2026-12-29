//go:build !windows

package queue

import (
	"bytes"
	"context"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/djalmajr/soho/internal/platform"
)

// lockedBuffer is a bytes.Buffer safe for a writer goroutine and
// a polling reader.
type lockedBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (w *lockedBuffer) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.b.Write(p)
}

func (w *lockedBuffer) String() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.b.String()
}

func TestStatusUsualWall(t *testing.T) {
	qdir, _ := queueDir(t)
	now := time.Now().UTC()
	o := Options{Dir: qdir, Slots: 1, Env: platform.EnvFromOS(), Now: func() time.Time { return now.Add(-2 * time.Minute) }}
	ticket, err := EnqueueWith(o, PriorityNormal, "usual-holder", "proj", EnqueueSpec{UsualWallMs: 360000})
	if err != nil {
		t.Fatal(err)
	}
	hold, err := Acquire(context.Background(), o, ticket, 10*time.Millisecond, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = hold.Release() }()

	var out, errBuf bytes.Buffer
	if code := Status([]string{"status", "--json"}, statusConfig(qdir, 1), &out, &errBuf); code != 0 {
		t.Fatalf("status --json code=%d stderr=%q", code, errBuf.String())
	}
	if !strings.Contains(out.String(), `"usual_wall_ms":360000`) {
		t.Fatalf("status --json=%s, want usual_wall_ms 360000", out.String())
	}
	out.Reset()
	if code := Status([]string{"status"}, statusConfig(qdir, 1), &out, &errBuf); code != 0 {
		t.Fatalf("status text code=%d stderr=%q", code, errBuf.String())
	}
	if !strings.Contains(out.String(), "USUAL") || !strings.Contains(out.String(), "6m0s") {
		t.Fatalf("status text=%q, want USUAL column with 6m0s", out.String())
	}

	// No usual time: no JSON field, dash in the text column.
	qdir2, _ := queueDir(t)
	o2 := Options{Dir: qdir2, Slots: 1, Env: platform.EnvFromOS(), Now: func() time.Time { return now }}
	ticket2, err := EnqueueWith(o2, PriorityNormal, "plain-holder", "proj", EnqueueSpec{})
	if err != nil {
		t.Fatal(err)
	}
	hold2, err := Acquire(context.Background(), o2, ticket2, 10*time.Millisecond, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = hold2.Release() }()
	out.Reset()
	if code := Status([]string{"status", "--json"}, statusConfig(qdir2, 1), &out, &errBuf); code != 0 {
		t.Fatalf("plain status --json code=%d", code)
	}
	if strings.Contains(out.String(), "usual_wall_ms") {
		t.Fatalf("plain status --json=%s, want no usual_wall_ms", out.String())
	}
}

func TestWaitingLineUsual(t *testing.T) {
	runWaiter := func(t *testing.T, qdir, p string, usual int64) string {
		t.Helper()
		now := time.Now().UTC()
		o := Options{Dir: qdir, Slots: 1, Env: platform.EnvFromOS(), Now: func() time.Time { return now.Add(-2 * time.Minute) }}
		ticket, err := EnqueueWith(o, PriorityNormal, "waiting-holder", "proj", EnqueueSpec{UsualWallMs: usual})
		if err != nil {
			t.Fatal(err)
		}
		hold, err := Acquire(context.Background(), o, ticket, 10*time.Millisecond, nil)
		if err != nil {
			t.Fatal(err)
		}
		env := platform.EnvFromOS()
		env["SOHO_QUEUE_POLL_MS"] = "50"
		var out, errBuf lockedBuffer
		done := make(chan int, 1)
		go func() {
			done <- Run([]string{"run", "--label", "waiting-line-waiter", "--", "true"}, RunConfig{Dir: qdir, Slots: 1, Env: env, Cwd: p}, &out, &errBuf)
		}()
		deadline := time.Now().Add(5 * time.Second)
		for !strings.Contains(errBuf.String(), "waiting:") && time.Now().Before(deadline) {
			time.Sleep(10 * time.Millisecond)
		}
		_ = hold.Release()
		if code := <-done; code != 0 {
			t.Fatalf("waiter code=%d stderr=%q", code, errBuf.String())
		}
		return errBuf.String()
	}

	stderr := runWaiter(t, mustQueueDir(t), projectDir(t), 60000)
	if !strings.Contains(stderr, `"waiting-holder" usually takes 1m0s, 2m0s so far`) {
		t.Fatalf("waiting stderr=%q, want usual line with 2m so far past usual", stderr)
	}
	stderr = runWaiter(t, mustQueueDir(t), projectDir(t), 0)
	if !strings.Contains(stderr, `slot held by waiting-holder`) || strings.Contains(stderr, "usually takes") {
		t.Fatalf("no-usual stderr=%q, want holder line without usual", stderr)
	}
}

func mustQueueDir(t *testing.T) string {
	t.Helper()
	dir, _ := queueDir(t)
	return dir
}

var _ = os.Getpid
