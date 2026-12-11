//go:build !windows

package queue

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/testutil/testenv"
)

type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func shortenMaxHoldVars(t *testing.T, repeat, grace time.Duration) {
	t.Helper()
	oldRepeat, oldGrace := maxHoldWarnRepeat, maxHoldStopGrace
	if repeat > 0 {
		maxHoldWarnRepeat = repeat
	}
	if grace > 0 {
		maxHoldStopGrace = grace
	}
	t.Cleanup(func() {
		maxHoldWarnRepeat = oldRepeat
		maxHoldStopGrace = oldGrace
	})
}

func maxHoldRunConfig(qdir, cwd string, limit time.Duration) RunConfig {
	env := platform.EnvFromOS()
	env["SOHO_QUEUE_POLL_MS"] = "50"
	return RunConfig{Dir: qdir, Slots: 1, MaxHold: limit, Env: env, Cwd: cwd}
}

// TestMaxHoldQueueRunHelper is the subprocess entry for the --stop tests:
// it runs only when SOHO_MAXHOLD_HELPER=1 in its environment, and exits
// with Run's code. In the parent suite it is a no-op.
func TestMaxHoldQueueRunHelper(t *testing.T) {
	if os.Getenv("SOHO_MAXHOLD_HELPER") != "1" {
		return
	}
	if v := os.Getenv("TEST_MAXHOLD_WARN_REPEAT_MS"); v != "" {
		if ms, err := strconv.Atoi(v); err == nil && ms > 0 {
			maxHoldWarnRepeat = time.Duration(ms) * time.Millisecond
		}
	}
	if v := os.Getenv("TEST_MAXHOLD_GRACE_MS"); v != "" {
		if ms, err := strconv.Atoi(v); err == nil && ms >= 0 {
			maxHoldStopGrace = time.Duration(ms) * time.Millisecond
		}
	}
	var args []string
	if os.Getenv("TEST_MAXHOLD_TTY") == "1" {
		// Foreground (--stop) run driven by plain env vars, so a
		// /bin/sh starter script can launch it without JSON quoting:
		// MH_PIDFILE is where the payload records its pid; MH_TRAP=1
		// makes the payload ignore SIGTERM (grace seam above), any
		// other value gives the standard sleep payload.
		label := os.Getenv("MH_LABEL")
		if label == "" {
			label = "fgstop"
		}
		pidFile := os.Getenv("MH_PIDFILE")
		var payload []string
		if os.Getenv("MH_TRAP") == "1" {
			payload = []string{"/bin/sh", "-c", `trap "" TERM; echo $$ > "$1"; while :; do sleep 0.2; done`, "sh", pidFile}
		} else {
			payload = []string{os.Args[0], helperFlag + "sleep", pidFile}
		}
		args = append([]string{"run", "--label", label, "--max-hold", "1s", "--stop", "--"}, payload...)
	} else if err := json.Unmarshal([]byte(os.Getenv("TEST_MAXHOLD_ARGS_JSON")), &args); err != nil {
		os.Exit(91)
	}
	cfg := RunConfig{Dir: os.Getenv("TEST_MAXHOLD_DIR"), Slots: 1, Env: platform.EnvFromOS()}
	if v := os.Getenv("TEST_MAXHOLD_CONFIG_MS"); v != "" {
		if ms, err := strconv.Atoi(v); err == nil {
			cfg.MaxHold = time.Duration(ms) * time.Millisecond
		}
	}
	os.Exit(Run(args, cfg, os.Stdout, os.Stderr))
}

func startMaxHoldQueueRun(t *testing.T, cwd, qdir string, configMs int, warnRepeatMs, graceMs int, runArgs []string) *queueRunProc {
	t.Helper()
	data, err := json.Marshal(runArgs)
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(os.Args[0], "-test.run=^TestMaxHoldQueueRunHelper$", "-test.count=1")
	cmd.Dir = cwd
	env := testenv.CleanEnv(t)
	env = append(env, "GOMAXPROCS=1", "GOMEMLIMIT=64MiB",
		"SOHO_MAXHOLD_HELPER=1",
		"TEST_MAXHOLD_DIR="+qdir,
		"TEST_MAXHOLD_ARGS_JSON="+string(data),
		"SOHO_QUEUE_POLL_MS=50")
	if configMs > 0 {
		env = append(env, "TEST_MAXHOLD_CONFIG_MS="+strconv.Itoa(configMs))
	}
	if warnRepeatMs > 0 {
		env = append(env, "TEST_MAXHOLD_WARN_REPEAT_MS="+strconv.Itoa(warnRepeatMs))
	}
	if graceMs >= 0 {
		env = append(env, "TEST_MAXHOLD_GRACE_MS="+strconv.Itoa(graceMs))
	}
	cmd.Env = env
	// New session without a controlling terminal: background mode, so
	// --stop signals the payload's own process group.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	outFile, err := os.CreateTemp(t.TempDir(), "maxhold-out-*")
	if err != nil {
		t.Fatal(err)
	}
	defer outFile.Close()
	errFile, err := os.CreateTemp(t.TempDir(), "maxhold-err-*")
	if err != nil {
		t.Fatal(err)
	}
	defer errFile.Close()
	q := &queueRunProc{cmd: cmd, done: make(chan error, 1), errPath: errFile.Name()}
	cmd.Stdout = outFile
	cmd.Stderr = errFile
	if err := cmd.Start(); err != nil {
		t.Fatalf("start max-hold queue run: %v", err)
	}
	go func() {
		err := cmd.Wait()
		atomic.StoreInt32(&q.exited, 1)
		q.done <- err
	}()
	t.Cleanup(func() {
		if atomic.LoadInt32(&q.exited) != 0 {
			return
		}
		_ = cmd.Process.Kill()
		<-q.done
	})
	return q
}

func pidGone(pid int) bool {
	if pid <= 0 {
		return false
	}
	err := syscall.Kill(pid, 0)
	return err != nil && strings.Contains(err.Error(), "no such process")
}

func waitPidGone(t *testing.T, pid int, what string) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if pidGone(pid) {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("%s pid %d still alive after max-hold stop", what, pid)
}

func killRecordedPid(pid int) {
	if pid > 1 {
		_ = syscall.Kill(pid, syscall.SIGKILL)
		_ = syscall.Kill(-pid, syscall.SIGKILL)
	}
}

// E1: limit 1s, payload sleeps 3s then exits 7 -> one warning after ~1s,
// payload completes, exit code is the payload's.
func TestMaxHoldWarningOncePayloadCompletes(t *testing.T) {
	qdir, _ := queueDir(t)
	p := projectDir(t)
	var out, errBuf syncBuffer
	cfg := maxHoldRunConfig(qdir, p, 0)
	args := []string{"run", "--label", "mh-warn", "--max-hold", "1s", "--", "sh", "-c", "sleep 3; exit 7"}
	start := time.Now()
	code := Run(args, cfg, &out, &errBuf)
	elapsed := time.Since(start)
	if code != 7 {
		t.Fatalf("code=%d stderr=%q, want payload's 7", code, errBuf.String())
	}
	if elapsed < 2900*time.Millisecond {
		t.Fatalf("elapsed=%s, want the 3s payload to complete untouched", elapsed)
	}
	stderr := errBuf.String()
	if n := strings.Count(stderr, "has held the slot for"); n != 1 {
		t.Fatalf("warnings=%d stderr=%q, want exactly one warning", n, stderr)
	}
	if !strings.Contains(stderr, "soho queue: mh-warn has held the slot for ") || !strings.Contains(stderr, ", over max hold 1s\n") {
		t.Fatalf("stderr=%q, want the over-max-hold warning line", stderr)
	}
}

// E1 (repeat): with the repeat interval shortened, a second warning appears.
func TestMaxHoldWarningRepeats(t *testing.T) {
	shortenMaxHoldVars(t, 400*time.Millisecond, 0)
	qdir, _ := queueDir(t)
	p := projectDir(t)
	var out, errBuf syncBuffer
	cfg := maxHoldRunConfig(qdir, p, time.Second)
	args := append([]string{"run", "--label", "mh-repeat", "--"}, payloadArgv("record-sleep", filepath.Join(p, "s"), filepath.Join(p, "e"), "3000")...)
	if code := Run(args, cfg, &out, &errBuf); code != 0 {
		t.Fatalf("code=%d stderr=%q, want payload's 0", code, errBuf.String())
	}
	if n := strings.Count(errBuf.String(), "mh-repeat has held the slot for"); n < 2 {
		t.Fatalf("warnings=%d stderr=%q, want at least two with a shortened repeat", n, errBuf.String())
	}
}

// E2: limit 0 (configured or --max-hold 0) -> no warning, and the
// effective limit stays 0 (a 1-minute substitution must fail here).
func TestMaxHoldDisabledNoWarning(t *testing.T) {
	if limit, problem := (runRequest{}).effectiveMaxHold(0); problem != "" || limit != 0 {
		t.Fatalf("effectiveMaxHold(0)=%s,%q want 0,\"\"", limit, problem)
	}
	if limit, problem := (runRequest{hasMaxHold: true, maxHold: 0}).effectiveMaxHold(time.Hour); problem != "" || limit != 0 {
		t.Fatalf("effectiveMaxHold(--max-hold 0)=%s,%q want 0,\"\"", limit, problem)
	}
	qdir, _ := queueDir(t)
	p := projectDir(t)
	for _, tc := range []struct {
		name string
		cfg  RunConfig
		args []string
	}{
		{"configured-zero", maxHoldRunConfig(qdir, p, 0), append([]string{"run", "--label", "mh-off", "--"}, payloadArgv("record-sleep", filepath.Join(p, "s1"), filepath.Join(p, "e1"), "1300")...)},
		{"cli-zero-overrides", maxHoldRunConfig(qdir, p, time.Second), append([]string{"run", "--label", "mh-off", "--max-hold", "0", "--"}, payloadArgv("record-sleep", filepath.Join(p, "s2"), filepath.Join(p, "e2"), "1300")...)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var out, errBuf syncBuffer
			if code := Run(tc.args, tc.cfg, &out, &errBuf); code != 0 {
				t.Fatalf("code=%d stderr=%q, want 0", code, errBuf.String())
			}
			if strings.Contains(errBuf.String(), "has held the slot for") {
				t.Fatalf("stderr=%q, want no warning with a disabled limit", errBuf.String())
			}
		})
	}
}

// E6 (queue level): --stop without an effective limit, --max-hold 25h and
// --max-hold abc all exit 2 with usage, before anything runs.
func TestMaxHoldUsageErrors(t *testing.T) {
	cases := []struct {
		name string
		args []string
		cfg  time.Duration
	}{
		{"stop-no-limit", []string{"run", "--stop", "--", "true"}, 0},
		{"stop-cli-zero", []string{"run", "--max-hold", "0", "--stop", "--", "true"}, time.Hour},
		{"maxhold-25h", []string{"run", "--max-hold", "25h", "--", "true"}, 0},
		{"maxhold-abc", []string{"run", "--max-hold", "abc", "--", "true"}, 0},
		{"maxhold-below-1s", []string{"run", "--max-hold", "500ms", "--", "true"}, 0},
		{"maxhold-missing-value", []string{"run", "--max-hold"}, 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			qdir := filepath.Join(t.TempDir(), "q")
			var out, errBuf bytes.Buffer
			cfg := maxHoldRunConfig(qdir, t.TempDir(), tc.cfg)
			if code := Run(tc.args, cfg, &out, &errBuf); code != 2 {
				t.Fatalf("Run(%v)=%d stderr=%q, want 2", tc.args, code, errBuf.String())
			}
			if !strings.Contains(errBuf.String(), "usage: soho queue run") {
				t.Fatalf("stderr=%q, want usage", errBuf.String())
			}
			if _, err := os.Stat(qdir); !os.IsNotExist(err) {
				t.Fatalf("queue dir created by a usage error: err=%v", err)
			}
		})
	}
	// Valid forms parse: 1s and 24h and a bare 0, --stop with the flag limit.
	for _, args := range [][]string{
		{"run", "--max-hold", "1s", "--", "true"},
		{"run", "--max-hold", "24h", "--", "true"},
		{"run", "--max-hold=2m", "--stop", "--", "true"},
	} {
		req, problem := parseRunArgs(args)
		if problem != "" {
			t.Fatalf("parseRunArgs(%v) problem=%q, want valid", args, problem)
		}
		if _, problem := req.effectiveMaxHold(0); problem != "" {
			t.Fatalf("effectiveMaxHold(%v)=%q, want valid", args, problem)
		}
	}
}

// E3: --stop with limit 1s -> exit 124, payload and (background mode) its
// grandchild gone, slot free afterwards.
func TestMaxHoldStopKillsPayloadAndGrandchild(t *testing.T) {
	qdir, o := queueDir(t)
	p := projectDir(t)
	payloadPidFile := filepath.Join(p, "payload.pid")
	gcPidFile := filepath.Join(p, "gc.pid")
	script := fmt.Sprintf(`echo $$ > %q; sleep 60 & echo $! > %q; wait`, payloadPidFile, gcPidFile)
	args := []string{"run", "--label", "mh-stop", "--max-hold", "1s", "--stop", "--", "sh", "-c", script}
	q := startMaxHoldQueueRun(t, p, qdir, 0, 0, 300, args)
	payloadPid, _ := strconv.Atoi(strings.TrimSpace(waitFile(t, payloadPidFile)))
	gcPid, _ := strconv.Atoi(strings.TrimSpace(waitFile(t, gcPidFile)))
	t.Cleanup(func() { killRecordedPid(payloadPid); killRecordedPid(gcPid) })

	if code := q.waitCode(t); code != 124 {
		t.Fatalf("code=%d stderr=%q, want 124 under --stop", code, q.stderr())
	}
	if !strings.Contains(q.stderr(), "soho queue: mh-stop passed max hold 1s; stopping it") {
		t.Fatalf("stderr=%q, want the stopping line", q.stderr())
	}
	waitPidGone(t, payloadPid, "payload")
	waitPidGone(t, gcPid, "grandchild")
	deadline := time.Now().Add(5 * time.Second)
	for {
		snap, err := Read(o)
		if err == nil && len(snap.Holders) == 1 && !snap.Holders[0].Held {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("slot still held after --stop released it: %+v", snap.Holders)
		}
		time.Sleep(20 * time.Millisecond)
	}
	// status agrees: free.
	var out, errBuf bytes.Buffer
	if code := Status([]string{"status"}, statusConfig(qdir, 1), &out, &errBuf); code != 0 || !strings.Contains(out.String(), "free") {
		t.Fatalf("status after --stop code=%d out=%q err=%q, want free", code, out.String(), errBuf.String())
	}
}

// E4: --stop with a payload that traps (ignores) SIGTERM -> SIGKILL after
// the shortened grace, exit 124. Bounded: on timeout the recorded payload
// pid is killed so the mutant (skip SIGKILL) fails instead of hanging.
func TestMaxHoldStopSIGKILLAfterGrace(t *testing.T) {
	qdir, _ := queueDir(t)
	p := projectDir(t)
	pidFile := filepath.Join(p, "trap.pid")
	script := fmt.Sprintf(`trap "" TERM; echo $$ > %q; while :; do sleep 0.2; done`, pidFile)
	args := []string{"run", "--label", "mh-trap", "--max-hold", "1s", "--stop", "--", "sh", "-c", script}
	q := startMaxHoldQueueRun(t, p, qdir, 0, 0, 300, args)
	payloadPid, _ := strconv.Atoi(strings.TrimSpace(waitFile(t, pidFile)))
	t.Cleanup(func() { killRecordedPid(payloadPid) })

	var code int
	select {
	case err := <-q.done:
		code = exitCodeOf(t, err)
	case <-time.After(6 * time.Second):
		killRecordedPid(payloadPid)
		<-q.done
		t.Fatalf("queue run did not finish within 6s (SIGKILL after grace missing?); stderr=%q", q.stderr())
	}
	if code != 124 {
		t.Fatalf("code=%d stderr=%q, want 124", code, q.stderr())
	}
	if !strings.Contains(q.stderr(), "mh-trap passed max hold 1s; stopping it") {
		t.Fatalf("stderr=%q, want the stopping line", q.stderr())
	}
	waitPidGone(t, payloadPid, "trapping payload")
}

// F1: the leader dies on SIGTERM during the grace but a grandchild in
// the same group ignores it. --stop must still SIGKILL the group after
// the grace: soho exits 124 only after the grandchild is gone and the
// slot is free (stdout/stderr are files, as in production, so Wait
// reaps the leader without waiting for the grandchild).
func TestMaxHoldStopGroupKilledAfterLeaderExits(t *testing.T) {
	qdir, o := queueDir(t)
	p := projectDir(t)
	leaderPidFile := filepath.Join(p, "leader.pid")
	gcPidFile := filepath.Join(p, "gc.pid")
	script := fmt.Sprintf(`/bin/sh -c 'trap "" TERM; echo $$ > %q; while :; do sleep 0.2; done' sh %q & trap 'exit 0' TERM; echo $$ > %q; wait`, gcPidFile, gcPidFile, leaderPidFile)
	args := []string{"run", "--label", "mh-f1", "--max-hold", "1s", "--stop", "--", "sh", "-c", script}
	q := startMaxHoldQueueRun(t, p, qdir, 0, 0, 300, args)
	leaderPid, _ := strconv.Atoi(strings.TrimSpace(waitFile(t, leaderPidFile)))
	gcPid, _ := strconv.Atoi(strings.TrimSpace(waitFile(t, gcPidFile)))
	t.Cleanup(func() { killRecordedPid(leaderPid); killRecordedPid(gcPid) })

	var code int
	select {
	case err := <-q.done:
		code = exitCodeOf(t, err)
	case <-time.After(6 * time.Second):
		killRecordedPid(leaderPid)
		killRecordedPid(gcPid)
		<-q.done
		t.Fatalf("queue run did not finish within 6s; stderr=%q", q.stderr())
	}
	if code != 124 {
		t.Fatalf("code=%d stderr=%q, want 124 under --stop", code, q.stderr())
	}
	if !strings.Contains(q.stderr(), "mh-f1 passed max hold 1s; stopping it") {
		t.Fatalf("stderr=%q, want the stopping line", q.stderr())
	}
	waitPidGone(t, leaderPid, "leader")
	waitPidGone(t, gcPid, "TERM-ignoring grandchild")
	deadline := time.Now().Add(5 * time.Second)
	for {
		snap, err := Read(o)
		if err == nil && len(snap.Holders) == 1 && !snap.Holders[0].Held {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("slot still held after --stop finished: %+v", snap.Holders)
		}
		time.Sleep(20 * time.Millisecond)
	}
}
