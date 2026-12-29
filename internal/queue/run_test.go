//go:build !windows

package queue

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/testutil/testenv"
)

type queueRunProc struct {
	cmd     *exec.Cmd
	done    chan error
	exited  int32
	errPath string
	outPath string
}

func (q *queueRunProc) stderr() string {
	// Output goes to files, not pipes: a payload that outlives a
	// SIGKILLed supervisor keeps the pipe write end open, and
	// cmd.Wait would block on copy EOF long after the supervisor died.
	data, _ := os.ReadFile(q.errPath)
	return string(data)
}

func startQueueRun(t *testing.T, cwd, qdir string, slots int, runArgs ...string) *queueRunProc {
	t.Helper()
	argv := append([]string{helperFlag + "queue-run"}, runArgs...)
	cmd := exec.Command(os.Args[0], argv...)
	cmd.Dir = cwd
	env := testenv.CleanEnv(t)
	env = append(env, "GOMAXPROCS=1", "GOMEMLIMIT=64MiB",
		"TEST_QUEUE_DIR="+qdir, "TEST_QUEUE_SLOTS="+strconv.Itoa(slots),
		"SOHO_QUEUE_POLL_MS=50")
	cmd.Env = env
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
	q.outPath = outFile.Name()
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

func exitCodeOf(t *testing.T, err error) int {
	t.Helper()
	if err == nil {
		return 0
	}
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) && exitErr.ProcessState != nil {
		if ws, ok := exitErr.ProcessState.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
			return 128 + int(ws.Signal())
		}
		return exitErr.ProcessState.ExitCode()
	}
	t.Fatalf("unexpected wait error: %v", err)
	return -1
}

func (q *queueRunProc) waitErr(t *testing.T) error {
	t.Helper()
	select {
	case err := <-q.done:
		return err
	case <-time.After(9 * time.Second):
		t.Fatalf("queue run did not finish within 9s; stderr=%q", q.stderr())
		return nil
	}
}

func (q *queueRunProc) waitCode(t *testing.T) int {
	t.Helper()
	return exitCodeOf(t, q.waitErr(t))
}

func (q *queueRunProc) signal(t *testing.T, sig syscall.Signal) {
	t.Helper()
	if err := q.cmd.Process.Signal(sig); err != nil {
		t.Fatalf("signal %v to queue run: %v", sig, err)
	}
}

func (q *queueRunProc) kill(t *testing.T) {
	t.Helper()
	q.signal(t, syscall.SIGKILL)
	select {
	case <-q.done:
	case <-time.After(9 * time.Second):
		t.Fatal("queue run did not die after SIGKILL")
	}
}

func payloadArgv(mode string, args ...string) []string {
	return append([]string{os.Args[0], helperFlag + mode}, args...)
}

func runTestConfig(qdir string) RunConfig {
	env := platform.EnvFromOS()
	env["SOHO_QUEUE_POLL_MS"] = "50"
	return RunConfig{Dir: qdir, Slots: 1, Env: env}
}

func waitForWaiting(t *testing.T, o Options, label string) Ticket {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		snap, err := Read(o)
		if err == nil {
			for _, w := range snap.Waiting {
				if w.Label == label {
					return w
				}
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("ticket %q never appeared in waiting", label)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func killPayloadPid(t *testing.T, pidFile string) {
	t.Helper()
	pidStr := waitFile(t, pidFile)
	pid, err := strconv.Atoi(pidStr)
	if err != nil {
		t.Fatalf("payload pid %q: %v", pidStr, err)
	}
	t.Cleanup(func() { _ = syscall.Kill(pid, syscall.SIGKILL) })
	if err := syscall.Kill(pid, syscall.SIGKILL); err != nil {
		t.Fatalf("kill payload pid %d (recorded in %s): %v", pid, pidFile, err)
	}
}

// --- E1: exit codes and usage ---

func TestRunUsageErrors(t *testing.T) {
	cases := [][]string{
		{},
		{"status"},
		{"bogus"},
		{"run"},
		{"run", "--"},
		{"run", "--priority", "bogus", "--", "true"},
		{"run", "--bogus", "--", "true"},
		{"run", "--priority"},
		{"run", "true"},
	}
	for _, args := range cases {
		var out, errBuf bytes.Buffer
		code := Run(args, RunConfig{}, &out, &errBuf)
		if code != 2 {
			t.Fatalf("Run(%v) = %d, want 2 (stderr=%q)", args, code, errBuf.String())
		}
		if !strings.Contains(errBuf.String(), "usage: soho queue run") {
			t.Fatalf("Run(%v) stderr = %q, want the usage line", args, errBuf.String())
		}
	}
	var out, errBuf bytes.Buffer
	if code := Run([]string{"--help"}, RunConfig{}, &out, &errBuf); code != 0 || !strings.Contains(out.String(), "usage: soho queue run") {
		t.Fatalf("Run(--help) = %d out=%q err=%q, want 0 with usage on stdout", code, out.String(), errBuf.String())
	}
}

func TestRunExitCodeAndMissingProgram(t *testing.T) {
	qdir, _ := queueDir(t)
	p := projectDir(t)
	opts := runTestConfig(qdir)
	opts.Cwd = p

	var out, errBuf bytes.Buffer
	args := append([]string{"run", "--label", "seven"}, append([]string{"--"}, payloadArgv("exit", "7")...)...)
	if code := Run(args, opts, &out, &errBuf); code != 7 {
		t.Fatalf("exit-7 payload: Run = %d, want 7 (stderr=%q)", code, errBuf.String())
	}
	if !strings.Contains(errBuf.String(), "running seven (priority normal)") {
		t.Fatalf("exit-7 stderr = %q, want the running line", errBuf.String())
	}

	errBuf.Reset()
	missing := filepath.Join(p, "no-such-program-queue-run")
	args = []string{"run", "--", missing}
	if code := Run(args, opts, &out, &errBuf); code != 125 {
		t.Fatalf("missing program: Run = %d, want 125 (stderr=%q)", code, errBuf.String())
	}
	if !strings.Contains(errBuf.String(), "cannot run") {
		t.Fatalf("missing program stderr = %q, want cannot-run naming the error", errBuf.String())
	}
}

func TestRunHelperProcessExitCode(t *testing.T) {
	qdir, _ := queueDir(t)
	p := projectDir(t)
	args := append([]string{"run", "--label", "seven"}, append([]string{"--"}, payloadArgv("exit", "7")...)...)
	q := startQueueRun(t, p, qdir, 1, args...)
	if code := q.waitCode(t); code != 7 {
		t.Fatalf("helper queue run exit = %d, want 7 (stderr=%q)", code, q.stderr())
	}
}

func TestSanitizeForLine(t *testing.T) {
	got := sanitizeForLine("a\nb\tc\x01d\x7fe")
	if strings.ContainsAny(got, "\n\t\x01\x7f") {
		t.Fatalf("sanitizeForLine kept controls: %q", got)
	}
}

// --- E2: serialization across projects ---

func TestRunSerializationAcrossProjects(t *testing.T) {
	qdir, _ := queueDir(t)
	p1, p2 := projectDir(t), projectDir(t)
	s1, e1 := filepath.Join(p1, "start"), filepath.Join(p1, "end")
	s2, e2 := filepath.Join(p2, "start"), filepath.Join(p2, "end")

	first := startQueueRun(t, p1, qdir, 1,
		append([]string{"run", "--label", "first-job", "--"}, payloadArgv("record-sleep", s1, e1, "300")...)...)
	_ = waitFile(t, s1)
	second := startQueueRun(t, p2, qdir, 1,
		append([]string{"run", "--label", "second-job", "--"}, payloadArgv("record-sleep", s2, e2, "300")...)...)

	if code := first.waitCode(t); code != 0 {
		t.Fatalf("first = %d (stderr=%q)", code, first.stderr())
	}
	if code := second.waitCode(t); code != 0 {
		t.Fatalf("second = %d (stderr=%q)", code, second.stderr())
	}
	start1, end1 := readMarkerInt(t, s1), readMarkerInt(t, e1)
	start2, end2 := readMarkerInt(t, s2), readMarkerInt(t, e2)
	if !(end1 <= start2 || end2 <= start1) {
		t.Fatalf("payload intervals overlap: [%d,%d] [%d,%d]", start1, end1, start2, end2)
	}
	se := second.stderr()
	if !strings.Contains(se, "waiting:") || !strings.Contains(se, "first-job") {
		t.Fatalf("second stderr = %q, want a waiting line naming first-job", se)
	}
}

// --- E3: priority ---

func TestRunPriorityReleaseJumpsNormal(t *testing.T) {
	qdir, o := queueDir(t)
	p := projectDir(t)
	pidFile := filepath.Join(p, "holder.pid")
	holder := startQueueRun(t, p, qdir, 1,
		append([]string{"run", "--label", "holder"}, append([]string{"--"}, payloadArgv("sleep", pidFile)...)...)...)
	_ = waitFile(t, pidFile)

	ns, ne := filepath.Join(p, "normal.start"), filepath.Join(p, "normal.end")
	rs, re := filepath.Join(p, "release.start"), filepath.Join(p, "release.end")
	normal := startQueueRun(t, p, qdir, 1,
		append([]string{"run", "--label", "normal-wait", "--"}, payloadArgv("record-sleep", ns, ne, "50")...)...)
	waitForWaiting(t, o, "normal-wait")
	release := startQueueRun(t, p, qdir, 1,
		append([]string{"run", "--priority", "release", "--label", "release-wait", "--"}, payloadArgv("record-sleep", rs, re, "50")...)...)
	waitForWaiting(t, o, "release-wait")

	killPayloadPid(t, pidFile)
	if code := holder.waitCode(t); code != 137 {
		t.Fatalf("holder after payload SIGKILL = %d (stderr=%q), want 137", code, holder.stderr())
	}
	if code := release.waitCode(t); code != 0 {
		t.Fatalf("release = %d (stderr=%q)", code, release.stderr())
	}
	if code := normal.waitCode(t); code != 0 {
		t.Fatalf("normal = %d (stderr=%q)", code, normal.stderr())
	}
	if readMarkerInt(t, rs) > readMarkerInt(t, ns) {
		t.Fatalf("normal payload started before release: release.start=%d normal.start=%d",
			readMarkerInt(t, rs), readMarkerInt(t, ns))
	}
}

// --- E4: SIGINT while waiting ---

func TestRunSIGINTWhileWaiting(t *testing.T) {
	qdir, o := queueDir(t)
	p := projectDir(t)
	pidFile := filepath.Join(p, "holder.pid")
	holder := startQueueRun(t, p, qdir, 1,
		append([]string{"run", "--label", "holder"}, append([]string{"--"}, payloadArgv("sleep", pidFile)...)...)...)
	payloadPidStr := waitFile(t, pidFile)
	payloadPid, _ := strconv.Atoi(payloadPidStr)
	t.Cleanup(func() { _ = syscall.Kill(payloadPid, syscall.SIGKILL) })

	waiter := startQueueRun(t, p, qdir, 1,
		append([]string{"run", "--label", "waiter-join", "--"}, payloadArgv("exit", "0")...)...)
	ticket := waitForWaiting(t, o, "waiter-join")

	waiter.signal(t, syscall.SIGINT)
	if code := waiter.waitCode(t); code != 130 {
		t.Fatalf("SIGINT while waiting = %d (stderr=%q), want 130", code, waiter.stderr())
	}
	if _, err := os.Stat(filepath.Join(waitingDir(qdir), ticket.Name)); !os.IsNotExist(err) {
		t.Fatalf("waiter ticket still present after SIGINT (err=%v)", err)
	}
	snap, err := Read(o)
	if err != nil {
		t.Fatal(err)
	}
	if len(snap.Holders) != 1 || !snap.Holders[0].Held || snap.Holders[0].Ticket.Label != "holder" {
		t.Fatalf("holder after waiter SIGINT = %+v, want Held holder", snap.Holders)
	}
	if err := syscall.Kill(payloadPid, syscall.SIGKILL); err != nil {
		t.Fatalf("kill holder payload: %v", err)
	}
	_ = holder.waitCode(t)
}

// --- E5: signal while running ---

func TestRunSIGTERMWhileRunningForwards(t *testing.T) {
	qdir, o := queueDir(t)
	p := projectDir(t)
	ready, sigFile := filepath.Join(p, "ready"), filepath.Join(p, "signal")
	q := startQueueRun(t, p, qdir, 1,
		append([]string{"run", "--label", "sig-job", "--"}, payloadArgv("signal-exit", ready, sigFile, "42")...)...)
	_ = waitFile(t, ready)

	q.signal(t, syscall.SIGTERM)
	if code := q.waitCode(t); code != 42 {
		t.Fatalf("SIGTERM while running = %d (stderr=%q), want payload's 42", code, q.stderr())
	}
	got := waitFile(t, sigFile)
	if !strings.Contains(strings.ToLower(got), "terminat") {
		t.Fatalf("payload recorded signal = %q, want SIGTERM (terminated)", got)
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		snap, err := Read(o)
		if err == nil && len(snap.Holders) == 1 && !snap.Holders[0].Held {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("slot still held after run ended: %+v", snap.Holders)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// --- E6: SIGKILL of queue run, live payload keeps the slot ---

func TestRunSIGKILLLeavesSlotWithPayload(t *testing.T) {
	qdir, o := queueDir(t)
	p1, p2 := projectDir(t), projectDir(t)
	pidFile := filepath.Join(p1, "payload.pid")
	first := startQueueRun(t, p1, qdir, 1,
		append([]string{"run", "--label", "first-gone"}, append([]string{"--"}, payloadArgv("sleep", pidFile)...)...)...)
	payloadPidStr := waitFile(t, pidFile)
	payloadPid, _ := strconv.Atoi(payloadPidStr)
	t.Cleanup(func() { _ = syscall.Kill(payloadPid, syscall.SIGKILL) })

	first.kill(t) // SIGKILL the supervisor; the payload keeps fd 3.

	s2, e2 := filepath.Join(p2, "start"), filepath.Join(p2, "end")
	second := startQueueRun(t, p2, qdir, 1,
		append([]string{"run", "--label", "second-comes", "--"}, payloadArgv("record-sleep", s2, e2, "50")...)...)
	waitForWaiting(t, o, "second-comes")
	time.Sleep(300 * time.Millisecond)
	if _, err := os.Stat(s2); !os.IsNotExist(err) {
		t.Fatalf("second payload started while orphaned payload holds the slot (err=%v)", err)
	}
	snap, err := Read(o)
	if err != nil {
		t.Fatal(err)
	}
	if len(snap.Holders) != 1 || !snap.Holders[0].Held {
		t.Fatalf("slot after supervisor SIGKILL = %+v, want Held by the payload's fd", snap.Holders)
	}

	if err := syscall.Kill(payloadPid, syscall.SIGKILL); err != nil {
		t.Fatalf("kill payload pid %d: %v", payloadPid, err)
	}
	if code := second.waitCode(t); code != 0 {
		t.Fatalf("second = %d (stderr=%q)", code, second.stderr())
	}
	if _, err := os.Stat(s2); err != nil {
		t.Fatalf("second payload never ran after payload death: %v", err)
	}
}

// --- E7: nested call ---

func TestRunNestedDirect(t *testing.T) {
	qdir, _ := queueDir(t)
	p := projectDir(t)
	q := startQueueRun(t, p, qdir, 1,
		append([]string{"run", "--label", "outer"}, append([]string{"--"}, payloadArgv("nested-outer", qdir, "1")...)...)...)
	if code := q.waitCode(t); code != 5 {
		t.Fatalf("nested run = %d (stderr=%q), want the inner payload's 5", code, q.stderr())
	}
	if !strings.Contains(q.stderr(), "already holding a slot; running inner directly") {
		t.Fatalf("nested stderr = %q, want the already-holding line", q.stderr())
	}
}
