//go:build !windows

package queue

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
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

// masterOut accumulates everything read from the pty master. A drain
// goroutine must always run: on macOS a session leader cannot finish
// exiting while its tty output sits unread on the master.
type masterOut struct {
	mu sync.Mutex
	b  []byte
}

func (o *masterOut) add(p []byte) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.b = append(o.b, p...)
}

func (o *masterOut) String() string {
	o.mu.Lock()
	defer o.mu.Unlock()
	return string(o.b)
}

func (o *masterOut) contains(s string) bool { return strings.Contains(o.String(), s) }

// allocPTY opens a pty pair with syscall ioctls only (no cgo): darwin
// uses TIOCPTYGRANT/TIOCPTYUNLK/TIOCPTYGNAME on /dev/ptmx, linux uses
// TIOCSPTLCK/TIOCGPTN. The returned masterOut is drained continuously.
// ok=false means no pty on this host; the caller skips rather than fails.
func allocPTY(t *testing.T) (master, slave *os.File, out *masterOut, ok bool) {
	t.Helper()
	m, err := os.OpenFile("/dev/ptmx", os.O_RDWR, 0)
	if err != nil {
		t.Logf("open /dev/ptmx: %v", err)
		return nil, nil, nil, false
	}
	fail := func(format string, args ...any) (*os.File, *os.File, *masterOut, bool) {
		t.Logf(format, args...)
		_ = m.Close()
		return nil, nil, nil, false
	}
	var s *os.File
	switch runtime.GOOS {
	case "darwin":
		if err := ioctlTest(m.Fd(), 0x20007454, nil); err != nil { // TIOCPTYGRANT
			return fail("TIOCPTYGRANT: %v", err)
		}
		if err := ioctlTest(m.Fd(), 0x20007452, nil); err != nil { // TIOCPTYUNLK
			return fail("TIOCPTYUNLK: %v", err)
		}
		var buf [128]byte
		if err := ioctlTest(m.Fd(), 0x40807453, unsafe.Pointer(&buf[0])); err != nil { // TIOCPTYGNAME
			return fail("TIOCPTYGNAME: %v", err)
		}
		name := string(buf[:])
		if i := strings.IndexByte(name, 0); i >= 0 {
			name = name[:i]
		}
		var err error
		s, err = os.OpenFile(name, os.O_RDWR|syscall.O_NOCTTY, 0)
		if err != nil {
			return fail("open slave %s: %v", name, err)
		}
	case "linux":
		zero := 0
		_ = ioctlTest(m.Fd(), 0x40045431, unsafe.Pointer(&zero)) // TIOCSPTLCK unlock
		var n uint32
		if err := ioctlTest(m.Fd(), 0x80045430, unsafe.Pointer(&n)); err != nil { // TIOCGPTN
			return fail("TIOCGPTN: %v", err)
		}
		var err error
		s, err = os.OpenFile("/dev/pts/"+strconv.Itoa(int(n)), os.O_RDWR|syscall.O_NOCTTY, 0)
		if err != nil {
			return fail("open slave: %v", err)
		}
	default:
		return fail("no pty allocation for GOOS=%s", runtime.GOOS)
	}
	// Sane mode (ISIG/ICANON/ECHO) regardless of ptmx defaults.
	stty := exec.Command("/bin/stty", "sane")
	stty.Stdin = s
	if err := stty.Run(); err != nil {
		t.Logf("stty sane failed; continuing with ptmx defaults")
	}
	out = &masterOut{}
	go func() {
		buf := make([]byte, 4096)
		for {
			n, err := m.Read(buf)
			if n > 0 {
				out.add(buf[:n])
			}
			if err != nil {
				return
			}
		}
	}()
	return m, s, out, true
}

type ttyProc struct {
	cmd     *exec.Cmd
	done    chan error
	exited  int32
	errPath string
	out     *masterOut
	master  *os.File
}

func (p *ttyProc) stderr() string {
	data, _ := os.ReadFile(p.errPath)
	return string(data)
}

func (p *ttyProc) waitCode(t *testing.T) int {
	t.Helper()
	select {
	case err := <-p.done:
		return exitCodeOf(t, err)
	case <-time.After(9 * time.Second):
		t.Fatalf("tty process did not finish within 9s; stderr=%q", p.stderr())
		return -1
	}
}

// startTTYProcess starts argv as a session leader with the slave pty
// as controlling terminal (Setctty on fd ctty: 0 for stdin, 3 when the
// slave is passed through ExtraFiles), stderr to a temp file.
func startTTYProcess(t *testing.T, workdir string, argv []string, stdin, stdout *os.File, extraFiles []*os.File, ctty int, env []string) *ttyProc {
	t.Helper()
	errFile, err := os.CreateTemp(t.TempDir(), "tty-run-err-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = errFile.Close() })
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Dir = workdir
	cmd.Env = env
	cmd.Stdin = stdin
	cmd.Stdout = stdout
	cmd.Stderr = errFile
	if len(extraFiles) > 0 {
		cmd.ExtraFiles = extraFiles
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true, Setctty: true, Ctty: ctty}
	if err := cmd.Start(); err != nil {
		t.Fatalf("start tty process %v: %v", argv, err)
	}
	p := &ttyProc{cmd: cmd, done: make(chan error, 1), errPath: errFile.Name()}
	go func() {
		err := cmd.Wait()
		atomic.StoreInt32(&p.exited, 1)
		p.done <- err
	}()
	t.Cleanup(func() {
		if atomic.LoadInt32(&p.exited) == 0 {
			_ = cmd.Process.Kill()
			<-p.done
		}
	})
	return p
}

func queueRunEnv(t *testing.T, qdir string) []string {
	t.Helper()
	env := testenv.CleanEnv(t)
	return append(env, "GOMAXPROCS=1", "GOMEMLIMIT=64MiB",
		"TEST_QUEUE_DIR="+qdir, "TEST_QUEUE_SLOTS=1", "SOHO_QUEUE_POLL_MS=50")
}

func ttyForeground(t *testing.T, f *os.File) int {
	t.Helper()
	fg, err := tcgetpgrpFd(f.Fd())
	if err != nil {
		t.Fatalf("TIOCGPGRP on %s: %v", f.Name(), err)
	}
	return fg
}

func waitRunningLine(t *testing.T, p *ttyProc, label string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		if strings.Contains(p.stderr(), "running "+label) {
			return
		}
		if atomic.LoadInt32(&p.exited) != 0 {
			t.Fatalf("process exited before running line; stderr=%q", p.stderr())
		}
		if time.Now().After(deadline) {
			t.Fatalf("no running line for %s within 5s; stderr=%q", label, p.stderr())
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func pollFile(t *testing.T, path, want string) string {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		data, _ := os.ReadFile(path)
		if strings.Contains(string(data), want) {
			return string(data)
		}
		if time.Now().After(deadline) {
			t.Fatalf("file %s never contained %q within 5s; content=%q", path, want, data)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func procState(pid int) string {
	out, err := exec.Command("ps", "-o", "state=", "-p", strconv.Itoa(pid)).Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

func waitProcState(t *testing.T, pid int, prefix string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		st := procState(pid)
		if strings.HasPrefix(st, prefix) {
			return
		}
		if st == "" {
			t.Logf("ps state unavailable for pid %d; cannot observe %q state", pid, prefix)
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("pid %d state = %q within 5s, want prefix %q", pid, st, prefix)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func recordPid(t *testing.T, path string) int {
	t.Helper()
	pid, err := strconv.Atoi(waitFile(t, path))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = syscall.Kill(pid, syscall.SIGCONT)
		_ = syscall.Kill(pid, syscall.SIGKILL)
	})
	return pid
}

func readFileString(path string) string {
	data, _ := os.ReadFile(path)
	return string(data)
}

// startShellStarter starts /bin/sh as session leader running script
// (BIN=$1, QDIR=$2, P=$3). Scripts record soho's exit code to
// $P/code and then sleep, keeping the session (and its foreground
// group) observable until the test cleanup kills the leader.
func startShellStarter(t *testing.T, p, qdir, script string) *ttyProc {
	t.Helper()
	master, slave, out, ok := allocPTY(t)
	if !ok {
		t.Skip("pty not available on this host (see log above)")
	}
	t.Cleanup(func() { _ = master.Close() })
	t.Cleanup(func() { _ = slave.Close() })
	argv := []string{"/bin/sh", "-c", script, "sh", os.Args[0], qdir, p}
	proc := startTTYProcess(t, p, argv, slave, slave, nil, 0, queueRunEnv(t, qdir))
	proc.out = out
	proc.master = master
	return proc
}

func sohoCmd() string {
	return `TEST_QUEUE_DIR=$QDIR TEST_QUEUE_SLOTS=1 SOHO_QUEUE_POLL_MS=50 "$BIN" --queue-helper=queue-run`
}

// --- E1: foreground payload reads one line from stdin ---

func TestRunTTYStdinReadLine(t *testing.T) {
	qdir, _ := queueDir(t)
	p := projectDir(t)
	script := "BIN=$1; QDIR=$2; P=$3\n" + sohoCmd() + ` run --label tty-job -- /bin/sh -c 'echo $$ > "$1"; IFS= read -r line; printf "got:%s\n" "$line"' sh "$P/payload.pid"
echo $? > "$P/code"
sleep 30`
	proc := startShellStarter(t, p, qdir, script)
	_ = recordPid(t, filepath.Join(p, "payload.pid"))
	waitRunningLine(t, proc, "tty-job")
	fgBefore := ttyForeground(t, proc.master)
	if fgBefore != proc.cmd.Process.Pid {
		t.Fatalf("foreground = %d, want starter shell group %d", fgBefore, proc.cmd.Process.Pid)
	}
	if _, err := proc.master.WriteString("hello\n"); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for !proc.out.contains("got:hello") {
		if time.Now().After(deadline) {
			t.Fatalf("payload never echoed the line; master=%q stderr=%q", proc.out.String(), proc.stderr())
		}
		time.Sleep(10 * time.Millisecond)
	}
	pollFile(t, filepath.Join(p, "code"), "0")
	if fg := ttyForeground(t, proc.master); fg != fgBefore {
		t.Fatalf("foreground after run = %d, want unchanged %d", fg, fgBefore)
	}
}

// --- E2: pipeline sibling in the same job group reads /dev/tty ---

func TestRunTTYPipelineSiblingReadsTTY(t *testing.T) {
	qdir, _ := queueDir(t)
	p := projectDir(t)
	results := filepath.Join(p, "results")
	script := "BIN=$1; QDIR=$2; P=$3\n" + sohoCmd() + ` run --label pipe -- /bin/sh -c 'IFS= read -r x </dev/tty; printf "payload:%s\n" "$x"' | /bin/sh -c 'IFS= read -r a; printf "pipe:%s\n" "$a" > "$1"; IFS= read -r b </dev/tty; printf "tty:%s\n" "$b" >> "$1"' sh "$P/results"
echo $? > "$P/code"
sleep 30`
	proc := startShellStarter(t, p, qdir, script)
	fgBefore := ttyForeground(t, proc.master)
	if fgBefore != proc.cmd.Process.Pid {
		t.Fatalf("foreground = %d, want starter shell group %d", fgBefore, proc.cmd.Process.Pid)
	}
	if _, err := proc.master.WriteString("first\n"); err != nil {
		t.Fatal(err)
	}
	pollFile(t, results, "pipe:payload:first")
	if _, err := proc.master.WriteString("second\n"); err != nil {
		t.Fatal(err)
	}
	pollFile(t, results, "tty:second")
	pollFile(t, filepath.Join(p, "code"), "0")
	if fg := ttyForeground(t, proc.master); fg != fgBefore {
		t.Fatalf("foreground after run = %d, want unchanged %d", fg, fgBefore)
	}
}

// --- E3: piped stdin, payload reads a line from /dev/tty ---

func TestRunTTYPipedStdinReadsDevTTY(t *testing.T) {
	qdir, _ := queueDir(t)
	p := projectDir(t)
	out := filepath.Join(p, "out")
	script := "BIN=$1; QDIR=$2; P=$3\nprintf 'piped\\n' | " + sohoCmd() + ` run --label devtty-job -- /bin/sh -c 'IFS= read -r a; IFS= read -r b </dev/tty; printf "a:%s b:%s\n" "$a" "$b" > "$1"' sh "$P/out"
echo $? > "$P/code"
sleep 30`
	proc := startShellStarter(t, p, qdir, script)
	fgBefore := ttyForeground(t, proc.master)
	if fgBefore != proc.cmd.Process.Pid {
		t.Fatalf("foreground = %d, want starter shell group %d", fgBefore, proc.cmd.Process.Pid)
	}
	waitRunningLine(t, proc, "devtty-job")
	if _, err := proc.master.WriteString("typed\n"); err != nil {
		t.Fatal(err)
	}
	got := pollFile(t, out, "a:piped b:typed")
	if !strings.HasPrefix(got, "a:piped b:typed") {
		t.Fatalf("payload read stdin+/dev/tty = %q, want %q", got, "a:piped b:typed")
	}
	pollFile(t, filepath.Join(p, "code"), "0")
	if fg := ttyForeground(t, proc.master); fg != fgBefore {
		t.Fatalf("foreground after run = %d, want unchanged %d", fg, fgBefore)
	}
}

// --- E4: Ctrl-Z stops the whole job; SIGCONT to the group resumes it ---

func TestRunTTYCtrZStopsWholeJob(t *testing.T) {
	master, slave, out, ok := allocPTY(t)
	if !ok {
		t.Skip("pty not available on this host (see log above)")
	}
	defer master.Close()
	defer slave.Close()
	qdir, _ := queueDir(t)
	p := projectDir(t)
	pidFile := filepath.Join(p, "payload.pid")
	sleepPidFile := filepath.Join(p, "sleep.pid")
	doneFile := filepath.Join(p, "done")
	// Multi-process payload: a python leader with a sleep child.
	// (A non-interactive shell payload would ignore SIGTSTP by its
	// own startup rules, like it does without the queue.)
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skipf("python3 not available for Ctrl-Z payload: %v", err)
	}
	pyScript := "import os,subprocess,sys; child=subprocess.Popen(['sleep','2']); open(sys.argv[2],'w').write(str(child.pid)); open(sys.argv[1],'w').write(str(os.getpid())); child.wait(); open(sys.argv[3],'w').write('done')"
	payload := []string{"python3", "-c", pyScript, pidFile, sleepPidFile, doneFile}
	argv := append([]string{os.Args[0], helperFlag + "queue-run", "run", "--label", "ctrlz-job", "--"}, payload...)
	proc := startTTYProcess(t, p, argv, slave, slave, nil, 0, queueRunEnv(t, qdir))
	proc.out = out
	proc.master = master
	fgBefore := ttyForeground(t, master)
	waitRunningLine(t, proc, "ctrlz-job")
	payloadPid := recordPid(t, pidFile)
	sleepPid := recordPid(t, sleepPidFile)

	if _, err := master.WriteString("\x1a"); err != nil { // Ctrl-Z
		t.Fatal(err)
	}
	waitProcState(t, proc.cmd.Process.Pid, "T")
	waitProcState(t, payloadPid, "T")
	waitProcState(t, sleepPid, "T")
	if fg := ttyForeground(t, master); fg != fgBefore {
		t.Fatalf("foreground while stopped = %d, want unchanged %d", fg, fgBefore)
	}

	// Resume the whole job group (the group this test's starter created).
	if err := syscall.Kill(-proc.cmd.Process.Pid, syscall.SIGCONT); err != nil {
		t.Fatalf("SIGCONT job group %d: %v", proc.cmd.Process.Pid, err)
	}
	pollFile(t, doneFile, "done")
	if code := proc.waitCode(t); code != 0 {
		t.Fatalf("queue run after CONT resume = %d (stderr=%q), want 0", code, proc.stderr())
	}
}

// --- E5: Ctrl-C in foreground ---

func TestRunTTYCtrCTrapExitsZero(t *testing.T) {
	master, slave, out, ok := allocPTY(t)
	if !ok {
		t.Skip("pty not available on this host (see log above)")
	}
	defer master.Close()
	defer slave.Close()
	qdir, _ := queueDir(t)
	p := projectDir(t)
	pidPath := filepath.Join(p, "payload.pid")
	countPath := filepath.Join(p, "intcount")
	payload := []string{"/bin/sh", "-c",
		`trap 'echo int >> "$1"' INT; trap 'exit 5' TERM; echo $$ > "$2"; while :; do sleep 0.2; done`,
		"sh", countPath, pidPath}
	argv := append([]string{os.Args[0], helperFlag + "queue-run", "run", "--label", "trap-job", "--"}, payload...)
	proc := startTTYProcess(t, p, argv, slave, slave, nil, 0, queueRunEnv(t, qdir))
	proc.out = out
	proc.master = master
	fgBefore := ttyForeground(t, master)
	waitRunningLine(t, proc, "trap-job")
	payloadPid := recordPid(t, pidPath)

	if _, err := master.WriteString("\x03"); err != nil { // Ctrl-C
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for !strings.Contains(readFileString(countPath), "int") {
		if time.Now().After(deadline) {
			t.Fatalf("payload never recorded SIGINT (payload state %q)", procState(payloadPid))
		}
		time.Sleep(10 * time.Millisecond)
	}
	time.Sleep(300 * time.Millisecond)
	if n := strings.Count(readFileString(countPath), "int"); n != 1 {
		t.Fatalf("payload SIGINT count = %d, want exactly 1 (no second forward)", n)
	}
	if atomic.LoadInt32(&proc.exited) != 0 {
		t.Fatal("soho died on Ctrl-C before the payload; it must swallow SIGINT in foreground mode")
	}
	if fg := ttyForeground(t, master); fg != fgBefore {
		t.Fatalf("foreground during run = %d, want unchanged %d", fg, fgBefore)
	}
	if err := proc.cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	if code := proc.waitCode(t); code != 5 {
		t.Fatalf("queue run after TERM = %d (stderr=%q), want payload's 5", code, proc.stderr())
	}
}

func TestRunTTYCtrCDefaultPayload130(t *testing.T) {
	master, slave, out, ok := allocPTY(t)
	if !ok {
		t.Skip("pty not available on this host (see log above)")
	}
	defer master.Close()
	defer slave.Close()
	qdir, _ := queueDir(t)
	p := projectDir(t)
	pidFile := filepath.Join(p, "payload.pid")
	payload := payloadArgv("sleep", pidFile)
	argv := append([]string{os.Args[0], helperFlag + "queue-run", "run", "--label", "default-int", "--"}, payload...)
	proc := startTTYProcess(t, p, argv, slave, slave, nil, 0, queueRunEnv(t, qdir))
	proc.out = out
	proc.master = master
	_ = recordPid(t, pidFile)
	waitRunningLine(t, proc, "default-int")

	if _, err := master.WriteString("\x03"); err != nil { // Ctrl-C
		t.Fatal(err)
	}
	if code := proc.waitCode(t); code != 130 {
		t.Fatalf("Ctrl-C default payload queue run = %d (stderr=%q), want 130", code, proc.stderr())
	}
}

// --- E6: SIGTERM to soho alone in foreground reaches only the child ---

func TestRunTTYSIGTERMForegroundSiblingUntouched(t *testing.T) {
	qdir, _ := queueDir(t)
	p := projectDir(t)
	script := "BIN=$1; QDIR=$2; P=$3\n" + `sleep 30 & echo $! > "$P/sib.pid"
` + sohoCmd() + ` run --label fgterm -- "$BIN" --queue-helper=sleep "$P/payload.pid" &
SOHO=$!
echo $SOHO > "$P/soho.pid"
wait $SOHO
echo $? > "$P/code"
sleep 30`
	proc := startShellStarter(t, p, qdir, script)
	fgBefore := ttyForeground(t, proc.master)
	sibPid := recordPid(t, filepath.Join(p, "sib.pid"))
	sohoPid := recordPid(t, filepath.Join(p, "soho.pid"))
	_ = recordPid(t, filepath.Join(p, "payload.pid"))
	waitRunningLine(t, proc, "fgterm")

	if err := syscall.Kill(sohoPid, syscall.SIGTERM); err != nil {
		t.Fatalf("SIGTERM soho pid %d: %v", sohoPid, err)
	}
	pollFile(t, filepath.Join(p, "code"), "143")
	if err := syscall.Kill(sibPid, 0); err != nil {
		t.Fatalf("sibling pid %d was signalled by the foreground forward: %v", sibPid, err)
	}
	if fg := ttyForeground(t, proc.master); fg != fgBefore {
		t.Fatalf("foreground after run = %d, want unchanged %d", fg, fgBefore)
	}
}
