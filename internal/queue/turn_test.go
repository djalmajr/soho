//go:build !windows

package queue

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/testutil/testenv"
)

func TestTurnWriteAndReadRoundTrip(t *testing.T) {
	path := filepath.Join(t.TempDir(), "run.turn")
	now := time.Date(2026, 12, 28, 18, 0, 0, 123456000, time.UTC)
	if err := WriteTurnFile(path, TurnWaiting, now); err != nil {
		t.Fatal(err)
	}
	if state, at, ok := ReadTurnFile(path); !ok || state != TurnWaiting || !at.Equal(now) {
		t.Fatalf("state=%v at=%v ok=%v, want waiting at %v", state, at, ok, now)
	}
	if err := WriteTurnFile(path, TurnRunning, now.Add(2*time.Second)); err != nil {
		t.Fatal(err)
	}
	if state, _, ok := ReadTurnFile(path); !ok || state != TurnRunning {
		t.Fatalf("state=%v ok=%v, want running", state, ok)
	}
	// The write is atomic: no temporary file is left behind.
	entries, err := os.ReadDir(filepath.Dir(path))
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Name() != "run.turn" {
		t.Fatalf("dir holds %v, want only run.turn", entries)
	}
}

func TestTurnWriteRejectsNone(t *testing.T) {
	if err := WriteTurnFile(filepath.Join(t.TempDir(), "x.turn"), TurnNone, time.Now()); err == nil {
		t.Fatal("WriteTurnFile accepted TurnNone")
	}
}

// runTurnQueueRun runs one `queue run` in this process against qdir with
// the given turn path and payload, and returns its exit code.
func runTurnQueueRun(t *testing.T, qdir, turnPath string, payload []string) int {
	t.Helper()
	env := platform.EnvFromOS()
	env[TurnEnvVar] = turnPath
	env["SOHO_QUEUE_POLL_MS"] = "10"
	nice := 0
	var out, errOut bytes.Buffer
	return Run(append([]string{"run", "--label", "turn-probe", "--"}, payload...),
		RunConfig{Dir: qdir, Slots: 1, Env: env, Nice: &nice, Cwd: t.TempDir()}, &out, &errOut)
}

func TestTurnQueueRunWaitingThenRunning(t *testing.T) {
	qdir := t.TempDir()
	if err := EnsureDir(qdir); err != nil {
		t.Fatal(err)
	}
	hold, err := helperAcquire(qdir, "holder", t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	turnPath := filepath.Join(t.TempDir(), "run.turn")
	done := make(chan int, 1)
	go func() { done <- runTurnQueueRun(t, qdir, turnPath, []string{os.Args[0], helperFlag + "exit", "7"}) }()
	deadline := time.Now().Add(5 * time.Second)
	for {
		if state, _, ok := ReadTurnFile(turnPath); ok && state == TurnWaiting {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("queue run never wrote waiting")
		}
		time.Sleep(10 * time.Millisecond)
	}
	_ = hold.Release()
	select {
	case code := <-done:
		if code != 7 {
			t.Fatalf("code=%d, want the payload's 7", code)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("queue run did not finish after the slot freed")
	}
	if state, _, ok := ReadTurnFile(turnPath); !ok || state != TurnRunning {
		t.Fatalf("turn file state=%v ok=%v, want running", state, ok)
	}
}

func TestTurnQueueRunSlotFreeWritesRunningOnly(t *testing.T) {
	qdir := t.TempDir()
	if err := EnsureDir(qdir); err != nil {
		t.Fatal(err)
	}
	turnPath := filepath.Join(t.TempDir(), "run.turn")
	if code := runTurnQueueRun(t, qdir, turnPath, []string{os.Args[0], helperFlag + "exit", "7"}); code != 7 {
		t.Fatalf("code=%d, want 7", code)
	}
	if state, _, ok := ReadTurnFile(turnPath); !ok || state != TurnRunning {
		t.Fatalf("turn file state=%v ok=%v, want running", state, ok)
	}
}

// E6.1: a queue inside a gate inside a queue — a nested queue run that
// already holds the slot writes nothing to the turn file.
func TestTurnNestedQueueRunWritesNothing(t *testing.T) {
	qdir := t.TempDir()
	if err := EnsureDir(qdir); err != nil {
		t.Fatal(err)
	}
	work := t.TempDir()
	turnPath := filepath.Join(work, "inner.turn")
	script := filepath.Join(work, "inner.sh")
	body := "#!/bin/sh\n" +
		"export SOHO_TURN_FILE=\"$1\"\n" +
		"exec \"$2\" " + helperFlag + "queue-run run --label inner -- \"$2\" " + helperFlag + "exit 5\n"
	if err := os.WriteFile(script, []byte(body), 0o700); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(os.Args[0], helperFlag+"queue-run", "run", "--label", "outer", "--", script, turnPath, os.Args[0])
	cmd.Dir = work
	cmd.Env = append(testenv.CleanEnv(t), "TEST_QUEUE_DIR="+qdir, "TEST_QUEUE_SLOTS=1", "SOHO_QUEUE_POLL_MS=10")
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	out, err := cmd.CombinedOutput()
	if err != nil {
		var exitErr *exec.ExitError
		if !errors.As(err, &exitErr) || exitErr.ExitCode() != 5 {
			t.Fatalf("outer run err=%v out=%q, want exit 5", err, out)
		}
	}
	if _, err := os.Stat(turnPath); !os.IsNotExist(err) {
		t.Fatalf("nested queue run wrote the turn file: %v", err)
	}
	if strings.Contains(string(out), "already holding") == false {
		t.Logf("outer output: %q", out)
	}
}

func TestTurnQueueRunStripsTurnEnvFromPayload(t *testing.T) {
	qdir := t.TempDir()
	if err := EnsureDir(qdir); err != nil {
		t.Fatal(err)
	}
	work := t.TempDir()
	turnPath := filepath.Join(work, "run.turn")
	marker := filepath.Join(work, "env-marker")
	script := filepath.Join(work, "probe.sh")
	body := "#!/bin/sh\n" +
		"if [ -n \"$SOHO_TURN_FILE\" ]; then echo present > \"" + marker + "\"; else echo absent > \"" + marker + "\"; fi\n" +
		"if [ -n \"$SOHO_QUEUE_HELD\" ]; then echo held >> \"" + marker + "\"; fi\n"
	if err := os.WriteFile(script, []byte(body), 0o700); err != nil {
		t.Fatal(err)
	}
	if code := runTurnQueueRun(t, qdir, turnPath, []string{script}); code != 0 {
		t.Fatalf("code=%d, want 0", code)
	}
	data, err := os.ReadFile(marker)
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.TrimSpace(string(data)); got != "absent\nheld" {
		t.Fatalf("payload env marker = %q, want SOHO_TURN_FILE absent and SOHO_QUEUE_HELD held", got)
	}
}
