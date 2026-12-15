//go:build !windows

package queue

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/djalmajr/soho/internal/testutil/testenv"
)

// startQueueRunEnv is startQueueRun with caller environment entries and
// inherited files (the child's fd 3 and up), for the F2/F3 cases that
// need a forged or real SOHO_QUEUE_HELD/fd 3 combination.
func startQueueRunEnv(t *testing.T, cwd, qdir string, slots int, extraEnv []string, extraFiles []*os.File, runArgs ...string) *queueRunProc {
	t.Helper()
	argv := append([]string{helperFlag + "queue-run"}, runArgs...)
	cmd := exec.Command(os.Args[0], argv...)
	cmd.Dir = cwd
	env := testenv.CleanEnv(t)
	env = append(env, "GOMAXPROCS=1", "GOMEMLIMIT=64MiB",
		"TEST_QUEUE_DIR="+qdir, "TEST_QUEUE_SLOTS="+strconv.Itoa(slots),
		"SOHO_QUEUE_POLL_MS=50")
	env = append(env, extraEnv...)
	cmd.Env = env
	if len(extraFiles) > 0 {
		cmd.ExtraFiles = extraFiles
	}
	// New session without a controlling terminal: these helpers must
	// always run in background mode. Inheriting the test process's
	// session would make soho the foreground job whenever the suite
	// runs in a real terminal, changing signal forwarding (SIGINT
	// dropped, group signals sent to the payload pid only).
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	q := &queueRunProc{cmd: cmd, done: make(chan error, 1)}
	outFile, err := os.CreateTemp(t.TempDir(), "queue-run-out-*")
	if err != nil {
		t.Fatal(err)
	}
	defer outFile.Close()
	errFile, err := os.CreateTemp(t.TempDir(), "queue-run-err-*")
	if err != nil {
		t.Fatal(err)
	}
	defer errFile.Close()
	q.errPath = errFile.Name()
	cmd.Stdout = outFile
	cmd.Stderr = errFile
	if err := cmd.Start(); err != nil {
		t.Fatalf("start queue run: %v", err)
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

// startHolderQueueRun starts a queue run whose payload sleeps and
// records its pid in pidFile; it returns the process and the payload pid.
func startHolderQueueRun(t *testing.T, p, qdir, label, pidFile string) (*queueRunProc, int) {
	t.Helper()
	holder := startQueueRun(t, p, qdir, 1,
		append([]string{"run", "--label", label}, append([]string{"--"}, payloadArgv("sleep", pidFile)...)...)...)
	payloadPid, err := strconv.Atoi(waitFile(t, pidFile))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = syscall.Kill(payloadPid, syscall.SIGKILL) })
	return holder, payloadPid
}

func killPayload(t *testing.T, pid int) {
	t.Helper()
	if err := syscall.Kill(pid, syscall.SIGKILL); err != nil {
		t.Fatalf("kill payload pid %d: %v", pid, err)
	}
}

func assertTicketGone(t *testing.T, qdir string, ticket Ticket) {
	t.Helper()
	if _, err := os.Stat(filepath.Join(waitingDir(qdir), ticket.Name)); !os.IsNotExist(err) {
		t.Fatalf("ticket %s still present (err=%v)", ticket.Name, err)
	}
}

// --- F2: SIGTERM and SIGHUP while waiting (143 / 129, ticket gone) ---

func TestRunSIGTERMAndSIGHUPWhileWaiting(t *testing.T) {
	cases := []struct {
		name string
		sig  syscall.Signal
		want int
	}{
		{"SIGTERM", syscall.SIGTERM, 143},
		{"SIGHUP", syscall.SIGHUP, 129},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			qdir, o := queueDir(t)
			p := projectDir(t)
			pidFile := filepath.Join(p, "holder.pid")
			holder, payloadPid := startHolderQueueRun(t, p, qdir, "holder", pidFile)

			waiter := startQueueRun(t, p, qdir, 1,
				append([]string{"run", "--label", "waiter-" + tc.name, "--"}, payloadArgv("exit", "0")...)...)
			ticket := waitForWaiting(t, o, "waiter-"+tc.name)

			waiter.signal(t, tc.sig)
			if code := waiter.waitCode(t); code != tc.want {
				t.Fatalf("%s while waiting = %d (stderr=%q), want %d", tc.name, code, waiter.stderr(), tc.want)
			}
			assertTicketGone(t, qdir, ticket)
			snap, err := Read(o)
			if err != nil {
				t.Fatal(err)
			}
			if len(snap.Holders) != 1 || !snap.Holders[0].Held {
				t.Fatalf("holder after %s = %+v, want still Held", tc.name, snap.Holders)
			}
			killPayload(t, payloadPid)
			_ = holder.waitCode(t)
		})
	}
}

// --- F2: SIGHUP while running is forwarded like SIGTERM ---

func TestRunSIGHUPWhileRunningForwards(t *testing.T) {
	qdir, _ := queueDir(t)
	p := projectDir(t)
	ready, sigFile := filepath.Join(p, "ready"), filepath.Join(p, "signal")
	q := startQueueRun(t, p, qdir, 1,
		append([]string{"run", "--label", "hup-job", "--"}, payloadArgv("signal-exit", ready, sigFile, "44")...)...)
	_ = waitFile(t, ready)

	q.signal(t, syscall.SIGHUP)
	if code := q.waitCode(t); code != 44 {
		t.Fatalf("SIGHUP while running = %d (stderr=%q), want payload's 44", code, q.stderr())
	}
	if got := waitFile(t, sigFile); !strings.Contains(strings.ToLower(got), "hangup") {
		t.Fatalf("payload recorded signal = %q, want SIGHUP (hangup)", got)
	}
}

// --- F2: the acquire→start boundary releases the hold, runs nothing ---

func TestRunBoundarySignalReleasesHold(t *testing.T) {
	qdir, o := queueDir(t)
	p := projectDir(t)
	start := filepath.Join(p, "payload.start")
	end := filepath.Join(p, "payload.end")

	prev := afterAcquireForTest
	afterAcquireForTest = func() {
		_ = syscall.Kill(os.Getpid(), syscall.SIGTERM)
		// Let the runtime deliver the signal into Run's buffered
		// channel before the boundary check reads it.
		time.Sleep(100 * time.Millisecond)
		// From here on SIGTERM is ignored in this process, so a child
		// started now inherits the ignore: if the boundary check were
		// missing, the forwarded SIGTERM could not kill the payload
		// before it records its start, and the mutant is observable
		// deterministically instead of racing exec against forwarding.
		signal.Ignore(syscall.SIGTERM)
	}
	t.Cleanup(func() {
		afterAcquireForTest = prev
		signal.Reset(syscall.SIGTERM)
	})

	opts := runTestConfig(qdir)
	opts.Cwd = p
	var out, errBuf bytes.Buffer
	_ = end
	payload := []string{"/bin/sh", "-c", `echo started > "$1"; sleep 0.3`, "sh", start}
	args := append([]string{"run", "--label", "boundary", "--"}, payload...)
	code := Run(args, opts, &out, &errBuf)
	if code != 143 {
		t.Fatalf("boundary SIGTERM = %d (stderr=%q), want 143", code, errBuf.String())
	}
	if _, err := os.Stat(start); !os.IsNotExist(err) {
		t.Fatalf("payload started despite the boundary signal (err=%v)", err)
	}
	if _, err := os.Stat(slotRecordPath(qdir, 0)); !os.IsNotExist(err) {
		t.Fatalf("holder record left behind after boundary release (err=%v)", err)
	}
	snap, err := Read(o)
	if err != nil {
		t.Fatal(err)
	}
	if len(snap.Holders) != 1 || snap.Holders[0].Held {
		t.Fatalf("slot after boundary signal = %+v, want free", snap.Holders)
	}
}

// --- F2: the hold is released right after the child exits (and on ---

func TestRunReleasesHoldAfterChild(t *testing.T) {
	qdir, o := queueDir(t)
	p := projectDir(t)
	opts := runTestConfig(qdir)
	opts.Cwd = p
	var out, errBuf bytes.Buffer
	args := append([]string{"run", "--label", "releaser"}, append([]string{"--"}, payloadArgv("exit", "0")...)...)
	if code := Run(args, opts, &out, &errBuf); code != 0 {
		t.Fatalf("clean payload run = %d (stderr=%q), want 0", code, errBuf.String())
	}
	// In-process: the hold's fd would still be open here if Release
	// were skipped, so Held (not just the record) discriminates.
	snap, err := Read(o)
	if err != nil {
		t.Fatal(err)
	}
	if len(snap.Holders) != 1 || snap.Holders[0].Held {
		t.Fatalf("slot right after child exit = %+v, want free (release ran)", snap.Holders)
	}
	if _, err := os.Stat(slotRecordPath(qdir, 0)); !os.IsNotExist(err) {
		t.Fatalf("holder record still present after child exit (err=%v)", err)
	}
}

func TestRunStartFailureReleasesHold(t *testing.T) {
	qdir, o := queueDir(t)
	p := projectDir(t)
	opts := runTestConfig(qdir)
	opts.Cwd = p
	var out, errBuf bytes.Buffer
	missing := filepath.Join(p, "no-such-program-queue-run")
	if code := Run([]string{"run", "--", missing}, opts, &out, &errBuf); code != 125 {
		t.Fatalf("missing program = %d (stderr=%q), want 125", code, errBuf.String())
	}
	snap, err := Read(o)
	if err != nil {
		t.Fatal(err)
	}
	if len(snap.Holders) != 1 || snap.Holders[0].Held {
		t.Fatalf("slot after start failure = %+v, want free (hold released)", snap.Holders)
	}
	if _, err := os.Stat(slotRecordPath(qdir, 0)); !os.IsNotExist(err) {
		t.Fatalf("holder record still present after start failure (err=%v)", err)
	}
	// And the slot is usable again at once.
	tk, err := Enqueue(o, PriorityNormal, "after-failure", "proj")
	if err != nil {
		t.Fatal(err)
	}
	hold, ok, err := TryAcquire(o, tk)
	if err != nil || !ok {
		t.Fatalf("TryAcquire after start failure = ok=%v err=%v, want hold", ok, err)
	}
	if err := hold.Release(); err != nil {
		t.Fatal(err)
	}
}

// --- F2/M4: forwarding reaches the payload's whole group (grandchild) ---

// TestSignalGrandchildHelper is a guest entry point, re-executed by the
// grandchild test below: with QUEUE_GC_ROLE=gc it records its pid,
// waits for a signal, records it and exits 9; with =parent it spawns
// the gc child (same process group), records its own signal, then
// exits 42 if the child also exited, 43 if it had to kill it. Without
// the env var it returns immediately (ordinary suite runs).
func TestSignalGrandchildHelper(t *testing.T) {
	role := os.Getenv("QUEUE_GC_ROLE")
	if role == "" {
		return
	}
	sigCh := make(chan os.Signal, 1)
	signalNotifyForHelper(sigCh)
	switch role {
	case "gc":
		if err := writeMarker(os.Getenv("QUEUE_GC_PID"), strconv.Itoa(os.Getpid())); err != nil {
			os.Exit(2)
		}
		if err := writeMarker(os.Getenv("QUEUE_GC_READY"), "ready"); err != nil {
			os.Exit(2)
		}
		<-sigCh
		_ = writeMarker(os.Getenv("QUEUE_GC_TERM"), "term")
		os.Exit(9)
	case "parent":
		gcEnv := []string{}
		for _, kv := range os.Environ() {
			if !strings.HasPrefix(kv, "QUEUE_GC_ROLE=") {
				gcEnv = append(gcEnv, kv)
			}
		}
		gcEnv = append(gcEnv, "QUEUE_GC_ROLE=gc")
		gc := exec.Command(os.Args[0], "-test.run=^TestSignalGrandchildHelper$", "-test.count=1")
		gc.Env = gcEnv
		if err := gc.Start(); err != nil {
			os.Exit(2)
		}
		// Wait until the grandchild is armed, then say we are ready.
		deadline := time.Now().Add(5 * time.Second)
		for {
			if _, err := os.Stat(os.Getenv("QUEUE_GC_READY")); err == nil {
				break
			}
			if time.Now().After(deadline) {
				_ = gc.Process.Kill()
				os.Exit(2)
			}
			time.Sleep(10 * time.Millisecond)
		}
		_ = writeMarker(os.Getenv("QUEUE_GC_PARENT_READY"), "ready")
		<-sigCh
		_ = writeMarker(os.Getenv("QUEUE_GC_PARENT_TERM"), "term")
		done := make(chan error, 1)
		go func() { done <- gc.Wait() }()
		select {
		case <-done:
			os.Exit(42)
		case <-time.After(2 * time.Second):
			_ = gc.Process.Kill()
			os.Exit(43)
		}
	default:
		os.Exit(2)
	}
}

func TestRunForwardsToWholeGroupGrandchild(t *testing.T) {
	qdir, _ := queueDir(t)
	p := projectDir(t)
	files := map[string]string{
		"QUEUE_GC_PID":          filepath.Join(p, "gc.pid"),
		"QUEUE_GC_READY":        filepath.Join(p, "gc.ready"),
		"QUEUE_GC_TERM":         filepath.Join(p, "gc.term"),
		"QUEUE_GC_PARENT_READY": filepath.Join(p, "parent.ready"),
		"QUEUE_GC_PARENT_TERM":  filepath.Join(p, "parent.term"),
	}
	extra := []string{"QUEUE_GC_ROLE=parent"}
	for k, v := range files {
		extra = append(extra, k+"="+v)
	}
	argv := []string{os.Args[0], "-test.run=^TestSignalGrandchildHelper$", "-test.count=1"}
	q := startQueueRunEnv(t, p, qdir, 1, extra, nil,
		append([]string{"run", "--label", "gc-job", "--"}, argv...)...)
	_ = waitFile(t, files["QUEUE_GC_PARENT_READY"])
	if pidStr := waitFile(t, files["QUEUE_GC_PID"]); pidStr != "" {
		if pid, err := strconv.Atoi(pidStr); err == nil {
			t.Cleanup(func() { _ = syscall.Kill(pid, syscall.SIGKILL) })
		}
	}

	q.signal(t, syscall.SIGTERM)
	if code := q.waitCode(t); code != 42 {
		t.Fatalf("group forward run = %d (stderr=%q), want 42 (parent exits 42 only if the grandchild also got SIGTERM and exited)", code, q.stderr())
	}
	if got := waitFile(t, files["QUEUE_GC_TERM"]); got == "" {
		t.Fatal("grandchild term file empty")
	}
	if got := waitFile(t, files["QUEUE_GC_PARENT_TERM"]); got == "" {
		t.Fatal("parent term file empty")
	}
}

// --- F3/E3: SOHO_QUEUE_HELD without a verified held fd 3 queues ---

func TestRunForgedHeldEnvQueuesNormally(t *testing.T) {
	cases := []struct {
		name       string
		extraFiles func(t *testing.T, qdir string) []*os.File
	}{
		{"no-fd3", func(t *testing.T, qdir string) []*os.File { return nil }},
		{"fd3-regular-file", func(t *testing.T, qdir string) []*os.File {
			t.Helper()
			f, err := os.CreateTemp(t.TempDir(), "foreign-*")
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = f.Close() })
			return []*os.File{f}
		}},
		{"fd3-free-slot-lock", func(t *testing.T, qdir string) []*os.File {
			t.Helper()
			if err := EnsureDir(qdir); err != nil {
				t.Fatal(err)
			}
			f, err := os.OpenFile(slotLockPath(qdir, 0), os.O_RDWR|os.O_CREATE, 0o600)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = f.Close() })
			// Matches the inode but holds no flock: must not bypass.
			return []*os.File{f}
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			qdir, o := queueDir(t)
			p := projectDir(t)
			pidFile := filepath.Join(p, "holder.pid")
			holder, payloadPid := startHolderQueueRun(t, p, qdir, "holder", pidFile)

			start := filepath.Join(p, "forged.start")
			end := filepath.Join(p, "forged.end")
			forged := startQueueRunEnv(t, p, qdir, 1,
				[]string{"SOHO_QUEUE_HELD=1"}, tc.extraFiles(t, qdir),
				append([]string{"run", "--label", "forged-held", "--"}, payloadArgv("record-sleep", start, end, "30")...)...)
			waitForWaiting(t, o, "forged-held")
			if strings.Contains(forged.stderr(), "already holding") {
				t.Fatalf("forged env printed the already-holding line: %q", forged.stderr())
			}
			if _, err := os.Stat(start); !os.IsNotExist(err) {
				t.Fatalf("forged-held payload ran while the holder held the slot (err=%v)", err)
			}

			killPayload(t, payloadPid)
			_ = holder.waitCode(t)
			if code := forged.waitCode(t); code != 0 {
				t.Fatalf("forged-held after holder death = %d (stderr=%q), want 0 queued normally", code, forged.stderr())
			}
			if _, err := os.Stat(start); err != nil {
				t.Fatalf("forged-held payload never ran after queueing: %v", err)
			}
		})
	}
}

// --- E3: background mode keeps the numeric exit (no self-signal) ---

func TestRunBackgroundSIGINTReturns130NotSignaled(t *testing.T) {
	qdir, _ := queueDir(t)
	p := projectDir(t)
	pidFile := filepath.Join(p, "payload.pid")
	q := startQueueRun(t, p, qdir, 1,
		append([]string{"run", "--label", "bg-int"}, append([]string{"--"}, payloadArgv("sleep", pidFile)...)...)...)
	payloadPid := recordPid(t, pidFile)

	q.signal(t, syscall.SIGINT)
	err := q.waitErr(t)
	var ee *exec.ExitError
	if errors.As(err, &ee) && ee.ProcessState != nil {
		if ws, ok := ee.ProcessState.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
			t.Fatalf("background SIGINT: soho died by signal %v, want normal exit 130 (self-signal is foreground-only)", ws.Signal())
		}
	}
	if code := exitCodeOf(t, err); code != 130 {
		t.Fatalf("background SIGINT queue run = %d (stderr=%q), want 130", code, q.stderr())
	}
	_ = payloadPid
}

// --- SOH-697 E1: the stop grace ends when the group empties ---

func TestMaxHoldStopGraceEndsEarlyWhenGroupEmpty(t *testing.T) {
	qdir, _ := queueDir(t)
	p := projectDir(t)
	pidFile := filepath.Join(p, "early.pid")
	script := fmt.Sprintf(`echo $$ > %q; exec sleep 60`, pidFile)
	args := []string{"run", "--label", "grace-early", "--max-hold", "1s", "--stop", "--", "sh", "-c", script}
	start := time.Now()
	q := startMaxHoldQueueRun(t, p, qdir, 0, 0, 5000, args)
	payloadPid, _ := strconv.Atoi(strings.TrimSpace(waitFile(t, pidFile)))
	t.Cleanup(func() { killRecordedPid(payloadPid) })
	code := q.waitCode(t)
	elapsed := time.Since(start)
	if code != 124 {
		t.Fatalf("code=%d stderr=%q, want 124 under --stop", code, q.stderr())
	}
	if elapsed >= 2*time.Second {
		t.Fatalf("elapsed=%s with a 5s grace, want <2s (group empties right after TERM)", elapsed)
	}
	if !strings.Contains(q.stderr(), "grace-early passed max hold 1s; stopping it") {
		t.Fatalf("stderr=%q, want the stopping line", q.stderr())
	}
	waitPidGone(t, payloadPid, "payload")
}

// --- SOH-697 E3: SIGTERM to soho during the grace kills the group ---

func TestMaxHoldStopGraceSignalKillsGroup(t *testing.T) {
	qdir, _ := queueDir(t)
	p := projectDir(t)
	pidFile := filepath.Join(p, "sig.pid")
	script := fmt.Sprintf(`trap "" TERM; echo $$ > %q; while :; do sleep 0.2; done`, pidFile)
	args := []string{"run", "--label", "grace-sig", "--max-hold", "1s", "--stop", "--", "sh", "-c", script}
	q := startMaxHoldQueueRun(t, p, qdir, 0, 0, 5000, args)
	payloadPid, _ := strconv.Atoi(strings.TrimSpace(waitFile(t, pidFile)))
	t.Cleanup(func() { killRecordedPid(payloadPid) })
	deadline := time.Now().Add(9 * time.Second)
	for !strings.Contains(q.stderr(), "grace-sig passed max hold 1s; stopping it") {
		if time.Now().After(deadline) {
			t.Fatalf("stopping line never appeared; stderr=%q", q.stderr())
		}
		time.Sleep(10 * time.Millisecond)
	}
	sigAt := time.Now()
	q.signal(t, syscall.SIGTERM)
	var code int
	select {
	case err := <-q.done:
		code = exitCodeOf(t, err)
	case <-time.After(3 * time.Second):
		killRecordedPid(payloadPid)
		<-q.done
		t.Fatalf("soho did not return promptly after SIGTERM during the grace (stderr=%q)", q.stderr())
	}
	if elapsed := time.Since(sigAt); elapsed >= 2*time.Second {
		t.Fatalf("returned %s after SIGTERM during the grace, want <2s", elapsed)
	}
	if code != 143 {
		t.Fatalf("code=%d stderr=%q, want 143 (the signal path's result for SIGTERM)", code, q.stderr())
	}
	waitPidGone(t, payloadPid, "TERM-ignoring payload")
}

// --- SOH-697 F2: SIGINT to soho during the background grace kills
// the group and exits 130 (the background SIGTERM arm is above) ---

func TestMaxHoldStopGraceSIGINTKillsGroup(t *testing.T) {
	qdir, _ := queueDir(t)
	p := projectDir(t)
	pidFile := filepath.Join(p, "sigint.pid")
	script := fmt.Sprintf(`trap "" INT TERM; echo $$ > %q; while :; do sleep 0.2; done`, pidFile)
	args := []string{"run", "--label", "grace-sigint", "--max-hold", "1s", "--stop", "--", "sh", "-c", script}
	q := startMaxHoldQueueRun(t, p, qdir, 0, 0, 5000, args)
	payloadPid, _ := strconv.Atoi(strings.TrimSpace(waitFile(t, pidFile)))
	t.Cleanup(func() { killRecordedPid(payloadPid) })
	deadline := time.Now().Add(9 * time.Second)
	for !strings.Contains(q.stderr(), "grace-sigint passed max hold 1s; stopping it") {
		if time.Now().After(deadline) {
			t.Fatalf("stopping line never appeared; stderr=%q", q.stderr())
		}
		time.Sleep(10 * time.Millisecond)
	}
	// Let the monitor enter the grace (inGrace) before signalling.
	time.Sleep(100 * time.Millisecond)
	sigAt := time.Now()
	q.signal(t, syscall.SIGINT)
	var code int
	select {
	case err := <-q.done:
		code = exitCodeOf(t, err)
	case <-time.After(3 * time.Second):
		killRecordedPid(payloadPid)
		<-q.done
		t.Fatalf("soho did not return promptly after SIGINT during the grace (stderr=%q)", q.stderr())
	}
	if elapsed := time.Since(sigAt); elapsed >= 2*time.Second {
		t.Fatalf("returned %s after SIGINT during the grace, want <2s", elapsed)
	}
	if code != 130 {
		t.Fatalf("code=%d stderr=%q, want 130 (the signal path's result for SIGINT)", code, q.stderr())
	}
	waitPidGone(t, payloadPid, "INT-ignoring payload")
}

// --- SOH-697 F2: SIGTERM to soho alone during the foreground grace
// kills the payload pid only and exits 143 promptly (the grace here
// is 5s, so a missing interrupt arm returns 124 after the grace) ---

func TestRunTTYMaxHoldStopGraceSignalForegroundSIGTERM(t *testing.T) {
	qdir, _ := queueDir(t)
	p := projectDir(t)
	script := "BIN=$1; QDIR=$2; P=$3\n" + `sleep 30 & echo $! > "$P/sib.pid"
` +
		`SOHO_MAXHOLD_HELPER=1 TEST_MAXHOLD_DIR=$QDIR TEST_MAXHOLD_TTY=1 TEST_MAXHOLD_GRACE_MS=5000 MH_TRAP=1 MH_LABEL=fgracesig MH_PIDFILE=$P/payload.pid "$BIN" -test.run=^TestMaxHoldQueueRunHelper$ -test.count=1 &
SOHO=$!
echo $SOHO > "$P/soho.pid"
wait $SOHO
echo $? > "$P/code"
sleep 30`
	proc := startShellStarter(t, p, qdir, script)
	fgBefore := ttyForeground(t, proc.master)
	if fgBefore != proc.cmd.Process.Pid {
		t.Fatalf("foreground = %d, want starter shell group %d (soho must run in the foreground job)", fgBefore, proc.cmd.Process.Pid)
	}
	sibPid := recordPid(t, filepath.Join(p, "sib.pid"))
	sohoPid := recordPid(t, filepath.Join(p, "soho.pid"))
	payloadPid := recordPid(t, filepath.Join(p, "payload.pid"))
	if pgid := psField(t, sohoPid, "pgid"); pgid != fgBefore {
		t.Fatalf("soho pgid = %d, want the foreground group %d (foreground mode premise)", pgid, fgBefore)
	}
	waitRunningLine(t, proc, "fgracesig")
	deadline := time.Now().Add(9 * time.Second)
	for !strings.Contains(proc.stderr(), "fgracesig passed max hold 1s; stopping it") {
		if time.Now().After(deadline) {
			t.Fatalf("stopping line never appeared; stderr=%q", proc.stderr())
		}
		time.Sleep(10 * time.Millisecond)
	}
	// Let the monitor enter the grace (inGrace) before signalling.
	time.Sleep(100 * time.Millisecond)
	sigAt := time.Now()
	if err := syscall.Kill(sohoPid, syscall.SIGTERM); err != nil {
		t.Fatalf("SIGTERM soho pid %d: %v", sohoPid, err)
	}
	codePath := filepath.Join(p, "code")
	var code string
	for {
		data, _ := os.ReadFile(codePath)
		code = strings.TrimSpace(string(data))
		if code != "" {
			break
		}
		if time.Since(sigAt) > 3*time.Second {
			t.Fatalf("soho did not return promptly after SIGTERM during the foreground grace (stderr=%q)", proc.stderr())
		}
		time.Sleep(10 * time.Millisecond)
	}
	if elapsed := time.Since(sigAt); elapsed >= 2*time.Second {
		t.Fatalf("returned %s after SIGTERM during the grace, want <2s (5s grace)", elapsed)
	}
	if code != "143" {
		t.Fatalf("code=%q stderr=%q, want 143 (the signal path's result for SIGTERM)", code, proc.stderr())
	}
	waitPidGone(t, payloadPid, "foreground payload")
	if err := syscall.Kill(sibPid, 0); err != nil {
		t.Fatalf("sibling pid %d was signalled by the foreground grace interrupt: %v", sibPid, err)
	}
}

// --- SOH-687 E4: the background foregrounding sentence is in the help ---

// --- SOH-737 E3/F1: only a signal recorded at/after grace start beats 124 ---
//
// Signals are placed in sigCh (the existing runChild seam) while the
// payload -- which traps TERM/INT away -- is still running. The
// forwarder records each interrupting signal (before forwarding)
// with a monotonic stamp; the monitor publishes the grace-start
// stamp with inGrace. A pre-grace signal the payload ignores and
// survives through the max-hold SIGTERM keeps the documented 124
// when the payload exits during the grace; a signal recorded during
// the grace yields its 128+signal instead.
func runSoh737Child(t *testing.T, script string, maxHold, sigAt time.Duration, sig os.Signal) childOutcome {
	t.Helper()
	oldGrace := maxHoldStopGrace
	maxHoldStopGrace = 5 * time.Second
	t.Cleanup(func() { maxHoldStopGrace = oldGrace })
	req := runRequest{
		label:      "soh737-race",
		argv:       []string{"sh", "-c", script},
		maxHold:    maxHold,
		hasMaxHold: true,
		stop:       true,
	}
	sigCh := make(chan os.Signal, 4)
	// syncBuffer: the max-hold monitor and the exec copy goroutine both
	// write stderr while the payload lives (SOH-737 review F1).
	var outBuf, errBuf syncBuffer
	done := make(chan childOutcome, 1)
	go func() {
		done <- runChild(req, t.TempDir(), testenv.CleanEnv(t), nil, sigCh, &outBuf, &errBuf, false, maxHold)
	}()
	time.Sleep(sigAt)
	if sig != nil {
		sigCh <- sig
	}
	select {
	case out := <-done:
		return out
	case <-time.After(8 * time.Second):
		t.Fatalf("runChild did not return (stderr=%q)", errBuf.String())
		return childOutcome{}
	}
}

func TestSoh737PreGraceSignalKeeps124(t *testing.T) {
	cases := []struct {
		name string
		sig  syscall.Signal
	}{
		{"SIGTERM", syscall.SIGTERM},
		{"SIGINT", syscall.SIGINT},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Signal at 50ms, max hold at 150ms: recorded before the
			// grace starts, ignored by the payload, which exits 7
			// during the grace. Documented result: 124.
			out := runSoh737Child(t, `trap "" TERM INT; sleep 0.6; exit 7`, 150*time.Millisecond, 50*time.Millisecond, tc.sig)
			if out.code != 124 {
				t.Fatalf("code=%d, want 124 (pre-grace ignored signal; payload exited 7 during grace)", out.code)
			}
		})
	}
}

func TestSoh737DuringGraceSignalYieldsSignalCode(t *testing.T) {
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
			// Signal at 300ms: the grace started at the 150ms max
			// hold, so the recording is stamped after grace start
			// and its 128+signal beats 124.
			out := runSoh737Child(t, `trap "" TERM INT; sleep 0.6; exit 7`, 150*time.Millisecond, 300*time.Millisecond, tc.sig)
			if out.code != tc.want {
				t.Fatalf("code=%d, want %d (during-grace %s), not 124", out.code, tc.want, tc.name)
			}
		})
	}
}

func TestSoh737PreGraceSignalExitsBeforeMaxHoldKeepsPayloadCode(t *testing.T) {
	// Signal at 50ms, payload exits 7 at ~100ms, max hold at 2s: the
	// stop never fires, so the payload's own code stands.
	out := runSoh737Child(t, `trap "" TERM INT; sleep 0.1; exit 7`, 2*time.Second, 50*time.Millisecond, syscall.SIGTERM)
	if out.code != 7 {
		t.Fatalf("code=%d, want 7 (payload exited before the max hold)", out.code)
	}
}

func TestSoh737SighupDuringGraceNotCredited(t *testing.T) {
	// SIGHUP forwards but is never an interrupting record: during the
	// grace it earns no credit and the stop still reports 124.
	out := runSoh737Child(t, `trap "" TERM INT HUP; sleep 0.6; exit 7`, 150*time.Millisecond, 300*time.Millisecond, syscall.SIGHUP)
	if out.code != 124 {
		t.Fatalf("code=%d, want 124 (SIGHUP during grace is not credited)", out.code)
	}
}

// TestSoh737CreditedSignalGraceQualifier pins the stamp comparison:
// a record at or before the grace-start stamp is pre-grace, one
// after it is credited, and no record earns nothing.
func TestSoh737CreditedSignalGraceQualifier(t *testing.T) {
	pack := func(seq uint64, sig syscall.Signal) uint64 { return seq<<8 | uint64(sig) }
	cases := []struct {
		name    string
		packed  uint64
		grace   uint64
		wantSig syscall.Signal
		wantOk  bool
	}{
		{"pre_grace_stamp", pack(1, syscall.SIGTERM), 2, 0, false},
		{"at_grace_start_stamp", pack(2, syscall.SIGTERM), 2, 0, false},
		{"during_grace_stamp", pack(3, syscall.SIGTERM), 2, syscall.SIGTERM, true},
		{"during_grace_sigint", pack(4, syscall.SIGINT), 2, syscall.SIGINT, true},
		{"no_record", 0, 2, 0, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			gotSig, gotOk := creditedSignal(tc.packed, tc.grace)
			if gotSig != tc.wantSig || gotOk != tc.wantOk {
				t.Fatalf("creditedSignal(packed=%d, grace=%d) = (%d, %v), want (%d, %v)", tc.packed, tc.grace, gotSig, gotOk, tc.wantSig, tc.wantOk)
			}
		})
	}
}

// TestSoh737DrainRecorded covers both drain windows of SOH-737:
// a signal still buffered as done closes (the forwarder's drain)
// and a signal arriving after the forwarder exited (the final
// drain). Both call drainRecorded; discarding instead of
// recording in the helper fails both subtests.
func TestSoh737DrainRecorded(t *testing.T) {
	t.Run("buffered_as_done_closes", func(t *testing.T) {
		sigCh := make(chan os.Signal, 4)
		sigCh <- syscall.SIGTERM
		sigCh <- syscall.SIGINT
		var got []os.Signal
		drainRecorded(sigCh, func(s os.Signal) bool { got = append(got, s); return true })
		if len(got) != 2 || got[0] != syscall.SIGTERM || got[1] != syscall.SIGINT {
			t.Fatalf("recorded=%v, want [SIGTERM SIGINT]", got)
		}
		if len(sigCh) != 0 {
			t.Fatalf("sigCh still holds %d signals after drain", len(sigCh))
		}
	})
	t.Run("after_forwarder_exit", func(t *testing.T) {
		sigCh := make(chan os.Signal, 4)
		var got []os.Signal
		record := func(s os.Signal) bool { got = append(got, s); return true }
		// The forwarder's done-close drain runs first and finds
		// nothing; the signal lands only afterwards, and the
		// final drain (same helper) must still record it.
		drainRecorded(sigCh, record)
		sigCh <- syscall.SIGTERM
		drainRecorded(sigCh, record)
		if len(got) != 1 || got[0] != syscall.SIGTERM {
			t.Fatalf("recorded=%v, want [SIGTERM]", got)
		}
	})
}

// --- SOH-737 E4/F2: a grace signal kills the whole group, grandchild included ---

func TestSoh737GraceSignalKillsGrandchildGroup(t *testing.T) {
	qdir, _ := queueDir(t)
	p := projectDir(t)
	gcFile := filepath.Join(p, "gc.pid")
	leaderFile := filepath.Join(p, "leader.pid")
	script := fmt.Sprintf(`trap "" TERM; ( trap "" TERM; while :; do sleep 0.2; done ) & echo $! > %q; echo $$ > %q; while :; do sleep 0.2; done`, gcFile, leaderFile)
	args := []string{"run", "--label", "soh737-gc", "--max-hold", "1s", "--stop", "--", "sh", "-c", script}
	q := startMaxHoldQueueRun(t, p, qdir, 0, 0, 5000, args)
	gcPid, _ := strconv.Atoi(strings.TrimSpace(waitFile(t, gcFile)))
	leaderPid, _ := strconv.Atoi(strings.TrimSpace(waitFile(t, leaderFile)))
	t.Cleanup(func() { killRecordedPid(gcPid); killRecordedPid(leaderPid) })
	if gcPid <= 1 || leaderPid <= 1 || gcPid == leaderPid {
		t.Fatalf("gc=%d leader=%d, want two distinct live pids", gcPid, leaderPid)
	}
	deadline := time.Now().Add(9 * time.Second)
	for !strings.Contains(q.stderr(), "soh737-gc passed max hold 1s; stopping it") {
		if time.Now().After(deadline) {
			t.Fatalf("stopping line never appeared; stderr=%q", q.stderr())
		}
		time.Sleep(10 * time.Millisecond)
	}
	time.Sleep(100 * time.Millisecond)
	sigAt := time.Now()
	q.signal(t, syscall.SIGTERM)
	var code int
	select {
	case err := <-q.done:
		code = exitCodeOf(t, err)
	case <-time.After(3 * time.Second):
		t.Fatalf("soho did not return promptly after SIGTERM during the grace (stderr=%q)", q.stderr())
	}
	if elapsed := time.Since(sigAt); elapsed >= 2*time.Second {
		t.Fatalf("returned %s after SIGTERM during the grace, want <2s (5s grace)", elapsed)
	}
	if code != 143 {
		t.Fatalf("code=%d stderr=%q, want 143", code, q.stderr())
	}
	// The discriminating F2 assertion: the TERM-ignoring grandchild
	// in the payload's group is gone. Killing only the leader
	// (forwardToPid) leaves it alive here, well before grace expiry.
	waitPidGone(t, gcPid, "TERM-ignoring grandchild")
	waitPidGone(t, leaderPid, "TERM-ignoring leader")
}

func TestQueueUsageBackgroundForegroundSentence(t *testing.T) {
	const sentence = "A command started in the background keeps its own process group: bring it to the foreground before its turn if it reads the terminal."
	if !strings.Contains(QueueUsage, sentence) {
		t.Fatalf("QueueUsage=%q, want it to contain %q", QueueUsage, sentence)
	}
}
