//go:build !windows

package queue

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
	"unsafe"

	"github.com/djalmajr/soho/internal/testutil/testenv"
)

func ioctlTest(fd uintptr, req uintptr, arg unsafe.Pointer) error {
	_, _, errno := syscall.Syscall(syscall.SYS_IOCTL, fd, req, uintptr(arg))
	if errno != 0 {
		return errno
	}
	return nil
}

// allocPTY opens a pty pair with syscall ioctls only (no cgo): darwin
// uses TIOCPTYGRANT/TIOCPTYUNLK/TIOCPTYGNAME on /dev/ptmx, linux uses
// TIOCSPTLCK/TIOCGPTN. ok=false means no pty on this host; the caller
// skips rather than fails.
func allocPTY(t *testing.T) (master, slave *os.File, ok bool) {
	t.Helper()
	m, err := os.OpenFile("/dev/ptmx", os.O_RDWR, 0)
	if err != nil {
		t.Logf("open /dev/ptmx: %v", err)
		return nil, nil, false
	}
	switch runtime.GOOS {
	case "darwin":
		if err := ioctlTest(m.Fd(), 0x20007454, nil); err != nil { // TIOCPTYGRANT
			t.Logf("TIOCPTYGRANT: %v", err)
			_ = m.Close()
			return nil, nil, false
		}
		if err := ioctlTest(m.Fd(), 0x20007452, nil); err != nil { // TIOCPTYUNLK
			t.Logf("TIOCPTYUNLK: %v", err)
			_ = m.Close()
			return nil, nil, false
		}
		var buf [128]byte
		if err := ioctlTest(m.Fd(), 0x40807453, unsafe.Pointer(&buf[0])); err != nil { // TIOCPTYGNAME
			t.Logf("TIOCPTYGNAME: %v", err)
			_ = m.Close()
			return nil, nil, false
		}
		name := string(buf[:])
		if i := strings.IndexByte(name, 0); i >= 0 {
			name = name[:i]
		}
		s, err := os.OpenFile(name, os.O_RDWR|syscall.O_NOCTTY, 0)
		if err != nil {
			t.Logf("open slave %s: %v", name, err)
			_ = m.Close()
			return nil, nil, false
		}
		return m, s, true
	case "linux":
		zero := 0
		_ = ioctlTest(m.Fd(), 0x40045431, unsafe.Pointer(&zero)) // TIOCSPTLCK unlock
		var n uint32
		if err := ioctlTest(m.Fd(), 0x80045430, unsafe.Pointer(&n)); err != nil { // TIOCGPTN
			t.Logf("TIOCGPTN: %v", err)
			_ = m.Close()
			return nil, nil, false
		}
		s, err := os.OpenFile("/dev/pts/"+strconv.Itoa(int(n)), os.O_RDWR|syscall.O_NOCTTY, 0)
		if err != nil {
			t.Logf("open slave: %v", err)
			_ = m.Close()
			return nil, nil, false
		}
		return m, s, true
	default:
		_ = m.Close()
		t.Logf("no pty allocation for GOOS=%s", runtime.GOOS)
		return nil, nil, false
	}
}

// --- F1/E1: a payload reading one line from a tty stdin ---

func TestRunTTYStdinReadLine(t *testing.T) {
	master, slave, ok := allocPTY(t)
	if !ok {
		t.Skip("pty not available on this host (see log above); foreground handoff is covered by TestRunTerminalHandoffSeam")
	}
	defer master.Close()
	defer slave.Close()

	qdir, _ := queueDir(t)
	p := projectDir(t)
	pidFile := filepath.Join(p, "payload.pid")

	errFile, err := os.CreateTemp(t.TempDir(), "queue-run-err-*")
	if err != nil {
		t.Fatal(err)
	}
	defer errFile.Close()

	// The payload reads one line from stdin (the tty) and echoes it.
	// As a background process group it would stop on SIGTTIN at the
	// read; the foreground handoff is what lets it proceed.
	payload := []string{"/bin/sh", "-c",
		`echo $$ > "$1"; IFS= read -r line; printf 'got:%s\n' "$line"`,
		"sh", pidFile}
	argv := append([]string{helperFlag + "queue-run", "run", "--label", "tty-job", "--"}, payload...)
	cmd := exec.Command(os.Args[0], argv...)
	cmd.Dir = p
	env := testenv.CleanEnv(t)
	env = append(env, "GOMAXPROCS=1", "GOMEMLIMIT=64MiB",
		"TEST_QUEUE_DIR="+qdir, "TEST_QUEUE_SLOTS=1", "SOHO_QUEUE_POLL_MS=50")
	cmd.Env = env
	cmd.Stdin = slave
	cmd.Stdout = slave
	cmd.Stderr = errFile
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true, Setctty: true, Ctty: 0}
	if err := cmd.Start(); err != nil {
		t.Fatalf("start queue-run on pty: %v", err)
	}
	done := make(chan error, 1)
	var exited int32
	go func() {
		err := cmd.Wait()
		atomic.StoreInt32(&exited, 1)
		done <- err
	}()
	t.Cleanup(func() {
		if data, err := os.ReadFile(pidFile); err == nil {
			if pid, err := strconv.Atoi(strings.TrimSpace(string(data))); err == nil {
				// The payload (or its group) is the only pid we kill;
				// a stopped payload survives the supervisor's death.
				_ = syscall.Kill(pid, syscall.SIGCONT)
				_ = syscall.Kill(pid, syscall.SIGKILL)
			}
		}
		if atomic.LoadInt32(&exited) == 0 {
			_ = cmd.Process.Kill()
			<-done
		}
	})

	// Wait for the running line, then type the line on the pty.
	deadline := time.Now().Add(5 * time.Second)
	for {
		data, _ := os.ReadFile(errFile.Name())
		if strings.Contains(string(data), "running tty-job") {
			break
		}
		if atomic.LoadInt32(&exited) != 0 {
			t.Fatalf("queue run exited before running line; stderr=%q", data)
		}
		if time.Now().After(deadline) {
			t.Fatalf("no running line within 5s; stderr=%q", data)
		}
		time.Sleep(10 * time.Millisecond)
	}
	if _, err := master.WriteString("hello\n"); err != nil {
		t.Fatalf("write to pty master: %v", err)
	}

	// Collect master output until the payload echo appears or timeout.
	// The tty's own echo also shows "hello"; the payload's "got:hello"
	// only appears if the read actually reached the payload.
	out := make(chan string, 8)
	go func() {
		buf := make([]byte, 4096)
		for {
			n, err := master.Read(buf)
			if n > 0 {
				out <- string(buf[:n])
			}
			if err != nil {
				return
			}
		}
	}()
	var got string
	timeout := time.After(8 * time.Second)
loop:
	for {
		select {
		case chunk := <-out:
			got += chunk
			if strings.Contains(got, "got:hello") {
				break loop
			}
		case <-timeout:
			t.Fatalf("payload never echoed the line within 8s (stopped on SIGTTIN?); master output=%q stderr=%q", got, readFileString(errFile.Name()))
		}
	}

	select {
	case werr := <-done:
		if code := exitCodeOf(t, werr); code != 0 {
			t.Fatalf("queue run on pty = %d, want 0 (stderr=%q)", code, readFileString(errFile.Name()))
		}
	case <-time.After(5 * time.Second):
		t.Fatal("queue run did not exit after the payload echoed the line")
	}
}

func readFileString(path string) string {
	data, _ := os.ReadFile(path)
	return string(data)
}

// --- F5: Ctrl-Z stops the child only; soho keeps waiting ---

func procState(pid int) string {
	out, err := exec.Command("ps", "-o", "state=", "-p", strconv.Itoa(pid)).Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

func masterCollect(t *testing.T, master *os.File, want string) string {
	t.Helper()
	out := make(chan string, 8)
	go func() {
		buf := make([]byte, 4096)
		for {
			n, err := master.Read(buf)
			if n > 0 {
				out <- string(buf[:n])
			}
			if err != nil {
				return
			}
		}
	}()
	var got string
	timeout := time.After(8 * time.Second)
	for {
		select {
		case chunk := <-out:
			got += chunk
			if strings.Contains(got, want) {
				return got
			}
		case <-timeout:
			t.Fatalf("master output never contained %q within 8s; got %q", want, got)
		}
	}
}

func TestRunTTYCtrlZStopsChildOnly(t *testing.T) {
	master, slave, ok := allocPTY(t)
	if !ok {
		t.Skip("pty not available on this host (see log above)")
	}
	defer master.Close()
	defer slave.Close()

	qdir, _ := queueDir(t)
	p := projectDir(t)
	pidFile := filepath.Join(p, "payload.pid")
	errFile, err := os.CreateTemp(t.TempDir(), "queue-run-err-*")
	if err != nil {
		t.Fatal(err)
	}
	defer errFile.Close()

	payload := []string{"/bin/sh", "-c",
		`echo $$ > "$1"; IFS= read -r line; printf 'got:%s\n' "$line"`,
		"sh", pidFile}
	argv := append([]string{helperFlag + "queue-run", "run", "--label", "ctrlz-job", "--"}, payload...)
	cmd := exec.Command(os.Args[0], argv...)
	cmd.Dir = p
	env := testenv.CleanEnv(t)
	env = append(env, "GOMAXPROCS=1", "GOMEMLIMIT=64MiB",
		"TEST_QUEUE_DIR="+qdir, "TEST_QUEUE_SLOTS=1", "SOHO_QUEUE_POLL_MS=50")
	cmd.Env = env
	cmd.Stdin = slave
	cmd.Stdout = slave
	cmd.Stderr = errFile
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true, Setctty: true, Ctty: 0}
	if err := cmd.Start(); err != nil {
		t.Fatalf("start queue-run on pty: %v", err)
	}
	done := make(chan error, 1)
	var exited int32
	go func() {
		err := cmd.Wait()
		atomic.StoreInt32(&exited, 1)
		done <- err
	}()
	payloadPid := 0
	t.Cleanup(func() {
		if data, err := os.ReadFile(pidFile); err == nil {
			if pid, err := strconv.Atoi(strings.TrimSpace(string(data))); err == nil {
				payloadPid = pid
				_ = syscall.Kill(pid, syscall.SIGCONT)
				_ = syscall.Kill(pid, syscall.SIGKILL)
			}
		}
		if atomic.LoadInt32(&exited) == 0 {
			_ = cmd.Process.Kill()
			<-done
		}
		_ = payloadPid
	})

	deadline := time.Now().Add(5 * time.Second)
	for {
		if strings.Contains(readFileString(errFile.Name()), "running ctrlz-job") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("no running line within 5s; stderr=%q", readFileString(errFile.Name()))
		}
		time.Sleep(10 * time.Millisecond)
	}
	pidStr := waitFile(t, pidFile)
	payloadPid, err = strconv.Atoi(pidStr)
	if err != nil {
		t.Fatal(err)
	}

	if _, err := master.WriteString("\x1a"); err != nil { // Ctrl-Z
		t.Fatalf("write Ctrl-Z: %v", err)
	}
	// The child (foreground group) stops; soho (background group,
	// waiting in Wait without WUNTRACED) does not stop.
	deadline = time.Now().Add(5 * time.Second)
	stopped := false
	for {
		if st := procState(payloadPid); strings.HasPrefix(st, "T") {
			stopped = true
			break
		}
		if time.Now().After(deadline) {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if procState(payloadPid) == "" {
		t.Log("ps state unavailable on this host; stop state not directly observed, proceeding to resume check")
	} else if !stopped {
		t.Fatalf("payload state = %q within 5s of Ctrl-Z, want T (stopped)", procState(payloadPid))
	}
	if atomic.LoadInt32(&exited) != 0 {
		t.Fatal("queue run exited after Ctrl-Z; soho must keep waiting")
	}
	if st := procState(cmd.Process.Pid); st != "" && strings.HasPrefix(st, "T") {
		t.Fatalf("soho state = %q after Ctrl-Z, want not stopped", st)
	}

	if err := syscall.Kill(payloadPid, syscall.SIGCONT); err != nil {
		t.Fatalf("SIGCONT payload pid %d: %v", payloadPid, err)
	}
	if _, err := master.WriteString("hello\n"); err != nil {
		t.Fatalf("write line after CONT: %v", err)
	}
	_ = masterCollect(t, master, "got:hello")
	select {
	case werr := <-done:
		if code := exitCodeOf(t, werr); code != 0 {
			t.Fatalf("queue run after Ctrl-Z resume = %d, want 0", code)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("queue run did not exit after resumed payload echoed the line")
	}
}

// --- F1/F4: handoff and restore through the seam, ownership-checked ---

func TestRunTerminalHandoffSeam(t *testing.T) {
	ownPgid := syscall.Getpgrp()
	// fg answers the foregroundPgrp seam: call 0 is the start check,
	// call 1 is the restore check (setCalls then holds the handoff).
	runWithFG := func(t *testing.T, fg func(call int, setCalls []int) int, argv []string) []int {
		t.Helper()
		var calls []int
		var fgCalls int
		prevTTY, prevSet, prevFG := stdinIsTerminal, setForegroundPgrp, foregroundPgrp
		stdinIsTerminal = func(f *os.File) bool { return true }
		setForegroundPgrp = func(fd uintptr, pgid int) error {
			calls = append(calls, pgid)
			return nil
		}
		foregroundPgrp = func(fd uintptr) (int, error) {
			v := fg(fgCalls, calls)
			fgCalls++
			return v, nil
		}
		t.Cleanup(func() { stdinIsTerminal, setForegroundPgrp, foregroundPgrp = prevTTY, prevSet, prevFG })

		qdir, _ := queueDir(t)
		p := projectDir(t)
		opts := runTestConfig(qdir)
		opts.Cwd = p
		var out, errBuf bytes.Buffer
		code := Run(argv, opts, &out, &errBuf)
		want := 3
		if argv[1] == "--" {
			want = 125
		}
		if code != want {
			t.Fatalf("seam run = %d (stderr=%q), want %d", code, errBuf.String(), want)
		}
		return calls
	}
	exitArgv := append([]string{"run", "--label", "seam-job"}, append([]string{"--"}, payloadArgv("exit", "3")...)...)

	t.Run("background-soho-no-handoff", func(t *testing.T) {
		calls := runWithFG(t, func(call int, setCalls []int) int { return ownPgid + 99999 }, exitArgv)
		if len(calls) != 0 {
			t.Fatalf("setForeground calls = %v, want none when soho is not the foreground group", calls)
		}
	})
	t.Run("foreground-soho-handoff-and-restore", func(t *testing.T) {
		calls := runWithFG(t, func(call int, setCalls []int) int {
			if call == 0 {
				return ownPgid
			}
			return setCalls[0] // the child's group still holds the foreground
		}, exitArgv)
		if len(calls) != 2 {
			t.Fatalf("setForeground calls = %v, want [childPgid ownPgid]", calls)
		}
		if calls[0] <= 1 || calls[0] == ownPgid {
			t.Fatalf("handoff pgid = %d, want the child's own group (own=%d)", calls[0], ownPgid)
		}
		if calls[1] != ownPgid {
			t.Fatalf("restore pgid = %d, want soho's own %d", calls[1], ownPgid)
		}
	})
	t.Run("foreground-changed-no-restore", func(t *testing.T) {
		calls := runWithFG(t, func(call int, setCalls []int) int {
			if call == 0 {
				return ownPgid
			}
			return ownPgid + 555
		}, exitArgv)
		if len(calls) != 1 {
			t.Fatalf("setForeground calls = %v, want [childPgid] only (no restore after someone else took the foreground)", calls)
		}
	})
	t.Run("start-failure-no-handoff", func(t *testing.T) {
		p := projectDir(t)
		missingArgv := []string{"run", "--", filepath.Join(p, "no-such-program-queue-run")}
		calls := runWithFG(t, func(call int, setCalls []int) int { return ownPgid }, missingArgv)
		if len(calls) != 0 {
			t.Fatalf("setForeground calls on start failure = %v, want none", calls)
		}
	})
}
