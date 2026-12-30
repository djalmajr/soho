package gate

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	queuepkg "github.com/djalmajr/soho/internal/queue"
)

func shortenTurnSeams(t *testing.T) {
	t.Helper()
	oldPoll := turnPollInterval
	turnPollInterval = 5 * time.Millisecond
	t.Cleanup(func() { turnPollInterval = oldPoll })
}

// E1: a wait longer than the bound passes when the run after the turn
// fits in the bound.
func TestGateTurnWaitLongerThanBoundPasses(t *testing.T) {
	shortenTurnSeams(t)
	prefix := filepath.Join(t.TempDir(), "run")
	got := runGate(t, prefix, "1s", helperArgs("turn-wait", "1600", "100")...)
	if got.code != 0 {
		t.Fatalf("code=%d stderr=%q", got.code, got.errOut)
	}
	res := readResult(t, prefix)
	if res.ContextExpired || res.QueueWaitExpired || res.QueueWaitMs < 1400 || res.QueueWaitMs > 2800 {
		t.Fatalf("result = %+v, want a queue wait of about 900ms and no expiry", res)
	}
	if state, _, ok := queuepkg.ReadTurnFile(prefix + ".turn"); !ok || state != queuepkg.TurnRunning {
		t.Fatalf("turn file state=%v ok=%v, want running", state, ok)
	}
}

// E1.1: the same, through the `nice` program and the test binary's
// absolute path, so the gate never inspects the command.
func TestGateTurnNicePrefixedAndFullPathPasses(t *testing.T) {
	nicePath, err := exec.LookPath("nice")
	if err != nil || nicePath == "" {
		t.Skip("no nice program on PATH")
	}
	shortenTurnSeams(t)
	prefix := filepath.Join(t.TempDir(), "run")
	got := runGate(t, prefix, "1s", nicePath, "-n", "19", os.Args[0], helperFlag+"turn-wait", "1400", "100")
	if got.code != 0 {
		t.Fatalf("code=%d stderr=%q", got.code, got.errOut)
	}
	if res := readResult(t, prefix); res.ContextExpired || res.QueueWaitMs < 1200 {
		t.Fatalf("result = %+v", res)
	}
}

// E2: after the turn, the bound counts from the turn.
func TestGateTurnRunLongerThanBoundExpires(t *testing.T) {
	shortenTurnSeams(t)
	prefix := filepath.Join(t.TempDir(), "run")
	got := runGate(t, prefix, "1s", helperArgs("turn-wait", "50", "2000")...)
	if got.code != 124 {
		t.Fatalf("code=%d stderr=%q", got.code, got.errOut)
	}
	if res := readResult(t, prefix); !res.ContextExpired || res.QueueWaitExpired {
		t.Fatalf("result = %+v, want execution expiry, not a queue wait expiry", res)
	}
}

// E2: a second `waiting` after `running` does not stop the clock.
func TestGateTurnSecondWaitingDoesNotPause(t *testing.T) {
	shortenTurnSeams(t)
	prefix := filepath.Join(t.TempDir(), "run")
	// running, 600ms, waiting (ignored), 600ms: total 1.2s > 1s bound.
	got := runGate(t, prefix, "1s", helperArgs("turn-running-then-wait", "600")...)
	if got.code != 124 {
		t.Fatalf("code=%d stderr=%q, want 124", got.code, got.errOut)
	}
}

// E2.1: the turn comes at the same instant as the old limit: the wait
// was already paused, so the run passes.
func TestGateTurnAtOldLimitInstantPasses(t *testing.T) {
	shortenTurnSeams(t)
	prefix := filepath.Join(t.TempDir(), "run")
	got := runGate(t, prefix, "1s", helperArgs("turn-wait", "1000", "50")...)
	if got.code != 0 {
		t.Fatalf("code=%d stderr=%q", got.code, got.errOut)
	}
	if res := readResult(t, prefix); res.ContextExpired {
		t.Fatalf("result = %+v", res)
	}
}

// E3: no turn ends at the wait limit, as a queue wait expiry.
func TestGateTurnWaitLimitEndsChild(t *testing.T) {
	shortenTurnSeams(t)
	oldWait := queueWaitLimit
	queueWaitLimit = 300 * time.Millisecond
	t.Cleanup(func() { queueWaitLimit = oldWait })
	prefix := filepath.Join(t.TempDir(), "run")
	got := runGate(t, prefix, "30s", helperArgs("turn-wait-forever")...)
	if got.code != 124 {
		t.Fatalf("code=%d stderr=%q, want 124", got.code, got.errOut)
	}
	res := readResult(t, prefix)
	if !res.QueueWaitExpired || !res.ContextExpired || res.QueueWaitReason != "no turn in the queue after 300ms" {
		t.Fatalf("result = %+v", res)
	}
}

// E3: the wait of the gate itself (gate.queue=on) has the same limit.
func TestGateOwnQueueWaitHasTheLimit(t *testing.T) {
	skipGateQueueOnWindows(t)
	oldWait := queueWaitLimit
	queueWaitLimit = 100 * time.Millisecond
	t.Cleanup(func() { queueWaitLimit = oldWait })
	cfg := gateRunConfig{QueueOn: true, Acquire: func(ctx context.Context) (func(), error) {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(10 * time.Second):
			return func() {}, nil
		}
	}}
	var out, errOut bytes.Buffer
	code := runWithConfig("", append([]string{filepath.Join(t.TempDir(), "run"), "30s", "--"}, helperArgs("echo")...), &out, &errOut, cfg)
	if code != exitNotRun || !strings.Contains(errOut.String(), "no turn in the queue after 100ms") {
		t.Fatalf("code=%d stderr=%q", code, errOut.String())
	}
}

// E2.1: the reader is late, and the old limit comes first: the file still
// counts before the end of the child.
func TestGateTurnReadAtTheLimitCounts(t *testing.T) {
	oldPoll := turnPollInterval
	turnPollInterval = time.Hour
	t.Cleanup(func() { turnPollInterval = oldPoll })
	got := runGate(t, filepath.Join(t.TempDir(), "run"), "1s", helperArgs("turn-wait", "200", "1200")...)
	if got.code != 0 {
		t.Fatalf("code=%d stderr=%q, want the limit to start again at the turn", got.code, got.errOut)
	}
}

// The child starts in another folder and the prefix is relative: it gets the
// whole path of the turn file, and PWD on its own folder.
func TestGateTurnPathIsAbsoluteInAnotherFolder(t *testing.T) {
	shortenTurnSeams(t)
	t.Chdir(t.TempDir())
	got := runGateIn(t, "run", "1s", t.TempDir(), helperArgs("turn-wait", "1300", "50")...)
	if got.code != 0 {
		t.Fatalf("code=%d stderr=%q", got.code, got.errOut)
	}
	if res := readResult(t, "run"); res.QueueWaitMs < 1000 {
		t.Fatalf("result = %+v, want the wait to be seen", res)
	}
}

// The wait is measured with the clock of the gate: the times in the file are
// data, and a clock that jumped does not reach the result.
func TestGateTurnWaitIsMeasuredByTheGate(t *testing.T) {
	shortenTurnSeams(t)
	prefix := filepath.Join(t.TempDir(), "run")
	if got := runGate(t, prefix, "30s", helperArgs("turn-other-clock", "300")...); got.code != 0 {
		t.Fatalf("code=%d stderr=%q", got.code, got.errOut)
	}
	if res := readResult(t, prefix); res.QueueWaitMs < 100 || res.QueueWaitMs > 30_000 {
		t.Fatalf("QueueWaitMs=%d, want about 300", res.QueueWaitMs)
	}
}

// A child that ends by itself when the wait expires keeps its own code: here
// the expiry comes first, and the gate looks at the child only after its end.
func TestGateTurnChildEndsAsTheWaitExpires(t *testing.T) {
	shortenTurnSeams(t)
	oldWait := queueWaitLimit
	queueWaitLimit = 100 * time.Millisecond
	beforeWaitExpiryForTest = func() { time.Sleep(2 * time.Second) }
	t.Cleanup(func() { queueWaitLimit, beforeWaitExpiryForTest = oldWait, nil })
	prefix := filepath.Join(t.TempDir(), "run")
	if got := runGate(t, prefix, "30s", helperArgs("turn-wait-then-exit", "400", "3")...); got.code != 3 {
		t.Fatalf("code=%d stderr=%q, want the code of the child", got.code, got.errOut)
	}
	if res := readResult(t, prefix); res.QueueWaitExpired || res.ContextExpired {
		t.Fatalf("result = %+v, want no expiry", res)
	}
}

// E3.1: a child that ends by itself while waiting keeps its own code.
func TestGateTurnChildExitsWhileWaiting(t *testing.T) {
	shortenTurnSeams(t)
	prefix := filepath.Join(t.TempDir(), "run")
	got := runGate(t, prefix, "30s", helperArgs("turn-wait-die", "3")...)
	if got.code != 3 {
		t.Fatalf("code=%d stderr=%q, want 3", got.code, got.errOut)
	}
	if res := readResult(t, prefix); res.ContextExpired || res.QueueWaitExpired {
		t.Fatalf("result = %+v", res)
	}
}

// E4.1: a stale turn file before the start is removed, not read.
func TestGateTurnStaleFileRemoved(t *testing.T) {
	prefix := filepath.Join(t.TempDir(), "run")
	if err := queuepkg.WriteTurnFile(prefix+".turn", queuepkg.TurnWaiting, time.Now()); err != nil {
		t.Fatal(err)
	}
	got := runGate(t, prefix, "30s", helperArgs("echo")...)
	if got.code != 0 {
		t.Fatalf("code=%d stderr=%q", got.code, got.errOut)
	}
	if res := readResult(t, prefix); res.QueueWaitMs != 0 {
		t.Fatalf("QueueWaitMs=%d, want 0", res.QueueWaitMs)
	}
	if _, err := os.Stat(prefix + ".turn"); !os.IsNotExist(err) {
		t.Fatalf("stale turn file still present: %v", err)
	}
}

// A gate that refuses a prefix in use leaves the turn file of that run alone.
func TestGateTurnRefusalKeepsTheFileOfTheOtherRun(t *testing.T) {
	prefix := filepath.Join(t.TempDir(), "run")
	if err := os.WriteFile(FilesFor(prefix).Command, []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := queuepkg.WriteTurnFile(prefix+".turn", queuepkg.TurnWaiting, time.Now()); err != nil {
		t.Fatal(err)
	}
	if got := runGate(t, prefix, "30s", helperArgs("echo")...); got.code != 2 {
		t.Fatalf("code=%d stderr=%q, want a refusal", got.code, got.errOut)
	}
	if state, _, ok := queuepkg.ReadTurnFile(prefix + ".turn"); !ok || state != queuepkg.TurnWaiting {
		t.Fatalf("turn file state=%v ok=%v, want the one of the other run", state, ok)
	}
}

// E4: an invalid turn file counts as no file.
func TestGateTurnInvalidFileIgnored(t *testing.T) {
	shortenTurnSeams(t)
	dir := t.TempDir()
	prefix := filepath.Join(dir, "run")
	// A link to a waiting file must not pause the gate either.
	target := filepath.Join(dir, "target")
	if err := queuepkg.WriteTurnFile(target, queuepkg.TurnWaiting, time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, prefix+".turn"); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	// The gate removes the link (a stale file of the same prefix) and
	// the echo child runs with no turn file at all.
	got := runGate(t, prefix, "30s", helperArgs("echo")...)
	if got.code != 0 || !strings.Contains(readFile(t, prefix+".stdout"), "out-line") {
		t.Fatalf("code=%d stdout=%q", got.code, readFile(t, prefix+".stdout"))
	}
}

// ReadTurnFile rejects malformed content, oversized files and links.
func TestReadTurnFileVariants(t *testing.T) {
	dir := t.TempDir()
	cases := []struct {
		name    string
		content string
		wantOK  bool
	}{
		{"waiting", "waiting 2026-12-28T18:00:00Z\n", true},
		{"running", "running 2026-12-28T18:00:00Z", true},
		{"unknown-word", "held 2026-12-28T18:00:00Z\n", false},
		{"bad-time", "waiting soon\n", false},
		{"extra-field", "waiting 2026-12-28T18:00:00Z extra\n", false},
		{"two-lines", "waiting 2026-12-28T18:00:00Z\nrunning 2026-12-28T18:00:01Z\n", false},
		{"empty", "", false},
	}
	for _, tc := range cases {
		path := filepath.Join(dir, tc.name)
		if err := os.WriteFile(path, []byte(tc.content), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, _, ok := queuepkg.ReadTurnFile(path); ok != tc.wantOK {
			t.Errorf("%s: ok=%v, want %v", tc.name, ok, tc.wantOK)
		}
	}
	big := filepath.Join(dir, "big")
	if err := os.WriteFile(big, []byte(strings.Repeat("waiting 2026-12-28T18:00:00Z ", 40)), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, ok := queuepkg.ReadTurnFile(big); ok {
		t.Fatal("oversized turn file read as valid")
	}
	if _, _, ok := queuepkg.ReadTurnFile(filepath.Join(dir, "absent")); ok {
		t.Fatal("absent turn file read as valid")
	}
}
