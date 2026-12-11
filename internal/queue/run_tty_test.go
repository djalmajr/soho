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

// --- F1: handoff and restore through the seam (every path) ---

func TestRunTerminalHandoffSeam(t *testing.T) {
	var calls []int
	prevTTY, prevSet := stdinIsTerminal, setForegroundPgrp
	stdinIsTerminal = func(f *os.File) bool { return true }
	setForegroundPgrp = func(fd uintptr, pgid int) error {
		calls = append(calls, pgid)
		return nil
	}
	t.Cleanup(func() { stdinIsTerminal, setForegroundPgrp = prevTTY, prevSet })

	qdir, _ := queueDir(t)
	p := projectDir(t)
	opts := runTestConfig(qdir)
	opts.Cwd = p
	ownPgid := syscall.Getpgrp()

	var out, errBuf bytes.Buffer
	args := append([]string{"run", "--label", "seam-job"}, append([]string{"--"}, payloadArgv("exit", "3")...)...)
	if code := Run(args, opts, &out, &errBuf); code != 3 {
		t.Fatalf("seam run = %d (stderr=%q), want 3", code, errBuf.String())
	}
	if len(calls) != 2 {
		t.Fatalf("foreground calls = %v, want [childPgid ownPgid]", calls)
	}
	if calls[0] <= 1 || calls[0] == ownPgid {
		t.Fatalf("first foreground call pgid = %d, want the child's own group (own=%d)", calls[0], ownPgid)
	}
	if calls[1] != ownPgid {
		t.Fatalf("restore call pgid = %d, want soho's own %d", calls[1], ownPgid)
	}

	// Start-failure path: no handoff happens, nothing to restore.
	calls = nil
	missing := filepath.Join(p, "no-such-program-queue-run")
	if code := Run([]string{"run", "--", missing}, opts, &out, &errBuf); code != 125 {
		t.Fatalf("seam missing program = %d, want 125", code)
	}
	if len(calls) != 0 {
		t.Fatalf("foreground calls on start failure = %v, want none", calls)
	}
}
