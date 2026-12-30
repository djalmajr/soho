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

// runWaitingLine acquires a holder with spec and runs one waiter
// in-process until its waiting line appears, then releases. When
// repo is set, the holder carries repo as both repository and
// worktree, the identity Run resolves from the same cwd.
func runWaitingLine(t *testing.T, holderSpec EnqueueSpec, waiterArgs []string, repo string) string {
	t.Helper()
	qdir, _ := queueDir(t)
	p := projectDir(t)
	if repo == "cwd" {
		holderSpec.Repo, holderSpec.Worktree = ResolveIdentity(p)
	}
	now := time.Now().UTC()
	o := Options{Dir: qdir, Slots: 1, Env: platform.EnvFromOS(), Now: func() time.Time { return now.Add(-2 * time.Minute) }}
	ticket, err := EnqueueWith(o, PriorityNormal, "reason-holder", "proj", holderSpec)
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
		done <- Run(waiterArgs, RunConfig{Dir: qdir, Slots: 1, Env: env, Cwd: p}, &out, &errBuf)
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

func TestWaitingLineUsualReasons(t *testing.T) {
	usual := int64(60000)
	cases := []struct {
		name   string
		holder EnqueueSpec
		waiter []string
		repo   string
		want   string
	}{
		{"lock", EnqueueSpec{UsualWallMs: usual, Locks: []string{"screen"}},
			[]string{"run", "--label", "w-lock", "--lock", "screen", "--", "true"}, "",
			`lock screen held by "reason-holder"`},
		{"repository", EnqueueSpec{UsualWallMs: usual},
			[]string{"run", "--label", "w-repo", "--", "true"}, "cwd",
			`"reason-holder" usually takes 1m0s, 2m0s so far`},
		{"worktree", EnqueueSpec{UsualWallMs: usual},
			[]string{"run", "--label", "w-wt", "--", "true"}, "cwd",
			`"reason-holder" usually takes 1m0s, 2m0s so far`},
		{"alone", EnqueueSpec{UsualWallMs: usual, Alone: true},
			[]string{"run", "--label", "w-alone", "--", "true"}, "",
			`alone job "reason-holder"`},
		{"several reasons", EnqueueSpec{UsualWallMs: usual, Locks: []string{"screen"}},
			[]string{"run", "--label", "w-multi", "--lock", "screen", "--", "true"}, "",
			`lock screen held by "reason-holder"`},
	}
	for _, tc := range cases {
		stderr := runWaitingLine(t, tc.holder, tc.waiter, tc.repo)
		if !strings.Contains(stderr, tc.want) || !strings.Contains(stderr, `"reason-holder" usually takes 1m0s, 2m0s so far`) {
			t.Fatalf("%s: stderr=%q, want %q and the usual suffix", tc.name, stderr, tc.want)
		}
	}
	// Two reasons that name one job say it once.
	stderr := runWaitingLine(t, EnqueueSpec{UsualWallMs: usual, Locks: []string{"screen", "phone"}},
		[]string{"run", "--label", "w-two", "--lock", "screen", "--lock", "phone", "--", "true"}, "")
	for _, line := range strings.Split(stderr, "\n") {
		if strings.Contains(line, "waiting:") && (strings.Count(line, "usually takes") != 1 || !strings.Contains(line, "lock phone") || !strings.Contains(line, "lock screen")) {
			t.Fatalf("line=%q, want the two locks and the usual time once", line)
		}
	}
	// Two running jobs with one label: the reason does not say which.
	same := []Holder{{Slot: 0, Held: true, Ticket: Ticket{Label: "suite", UsualWallMs: usual}}, {Slot: 1, Held: true, Ticket: Ticket{Label: "suite", UsualWallMs: 2 * usual}}}
	if got := usualSuffixForReason(`waiting for lock screen, held by "suite"`, same, time.Now().UTC()); got != "" {
		t.Fatalf("suffix with two jobs of one label=%q, want empty", got)
	}
	if got := usualSuffixForReason(`waiting for lock screen, held by "suite"`, same[:1], time.Now().UTC()); got == "" {
		t.Fatal("suffix with one job of the label is empty")
	}
	// The line of several reasons, for two jobs named three times.
	started := time.Now()
	two := []Holder{{Slot: 0, Held: true, Since: started, Ticket: Ticket{Label: "suite", UsualWallMs: usual}}, {Slot: 1, Held: true, Since: started, Ticket: Ticket{Label: "build", UsualWallMs: 2 * usual}}}
	line := joinReasons([]string{`waiting for lock screen, held by "suite" since 14:02`, `waiting for repository, held by "build"`, `waiting for slot, held by "suite" since 14:02`}, two, started.Add(3*time.Second))
	if want := `lock screen held by "suite" since 14:02; "suite" usually takes 1m0s, 3s so far; repository held by "build"; "build" usually takes 2m0s, 3s so far; slot held by "suite" since 14:02`; line != want {
		t.Fatalf("line=%q\nwant %q", line, want)
	}
	// Each reason that names a running job, also with a quote in the label;
	// a clock that went back gives no negative time.
	quoted := []Holder{{Slot: 0, Held: true, Since: time.Now().Add(time.Hour), Ticket: Ticket{Label: `a"b`, UsualWallMs: usual}}}
	for _, reason := range []string{`waiting for slot, held by "a"b" since 14:02`, `waiting for lock screen, held by "a"b" since 14:02`,
		`waiting for repository, held by "a"b"`, `waiting for worktree, held by "a"b"`, `waiting for alone job "a"b"`, `starts in 12s, after "a"b"`} {
		if got := usualSuffixForReason(reason, quoted, time.Now()); got != `; "a\"b" usually takes 1m0s, 0s so far` {
			t.Errorf("%s: suffix=%q", reason, got)
		}
	}
	for _, reason := range []string{`waiting for slot, held by earlier waiter "a"b"`, `waiting for earlier job "a"b"`, `needs 2.0 GB and 2.0 cores; 1.0 GB and 1.0 cores are free`} {
		if got := usualSuffixForReason(reason, quoted, time.Now()); got != "" {
			t.Errorf("%s: suffix=%q, want none", reason, got)
		}
	}
	// An earlier waiter is not running: no suffix.
	if got := usualSuffixForReason(`waiting for lock screen, held by earlier waiter "first"`, []Holder{{Slot: 0, Held: true, Ticket: Ticket{Label: "first", UsualWallMs: usual}}}, time.Now().UTC()); got != "" {
		t.Fatalf("earlier waiter suffix=%q, want empty", got)
	}
	if got := usualSuffixForReason(`waiting for earlier job "first"`, nil, time.Now().UTC()); got != "" {
		t.Fatalf("earlier job suffix=%q, want empty", got)
	}
}

var _ = os.Getpid
