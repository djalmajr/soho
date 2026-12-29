//go:build !windows

package queue

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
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

	"github.com/djalmajr/soho/internal/platform"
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

func (p *ttyProc) waitErr(t *testing.T) error {
	t.Helper()
	select {
	case err := <-p.done:
		return err
	case <-time.After(9 * time.Second):
		t.Fatalf("tty process did not finish within 9s; stderr=%q", p.stderr())
		return nil
	}
}

func (p *ttyProc) waitCode(t *testing.T) int {
	t.Helper()
	return exitCodeOf(t, p.waitErr(t))
}

// assertSignaledBy fails unless err is a wait error reporting death
// by sig (not a normal exit with code 128+sig).
func assertSignaledBy(t *testing.T, err error, sig syscall.Signal) {
	t.Helper()
	var ee *exec.ExitError
	if !errors.As(err, &ee) || ee.ProcessState == nil {
		t.Fatalf("wait err = %v, want death by signal %v", err, sig)
	}
	ws, ok := ee.ProcessState.Sys().(syscall.WaitStatus)
	if !ok || !ws.Signaled() || ws.Signal() != sig {
		t.Fatalf("wait status = %v (signaled=%v), want death by %v", ee.ProcessState, ok && ws.Signaled(), sig)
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
	fg, err := platform.TerminalForegroundGroup(f.Fd())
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
	out, err := exec.Command("ps", "-axo", "pid=,state=").Output()
	if err != nil {
		return ""
	}
	want := strconv.Itoa(pid)
	for _, ln := range strings.Split(string(out), "\n") {
		f := strings.Fields(ln)
		if len(f) >= 2 && f[0] == want {
			return f[1]
		}
	}
	return ""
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

// TestCtrlZPayloadHelper is a guest entry point: with
// QUEUE_CZ_ROLE=parent it spawns itself as gc (same group), records
// both pids, waits for gc, writes QUEUE_CZ_DONE and exits 0; with
// =gc it records its pid, sleeps 2s and exits 0. Without the env
// var it returns immediately.
func TestCtrlZPayloadHelper(t *testing.T) {
	role := os.Getenv("QUEUE_CZ_ROLE")
	if role == "" {
		return
	}
	switch role {
	case "gc":
		_ = writeMarker(os.Getenv("QUEUE_CZ_GCPID"), strconv.Itoa(os.Getpid()))
		time.Sleep(2 * time.Second)
		os.Exit(0)
	case "parent":
		env := []string{}
		for _, kv := range os.Environ() {
			if !strings.HasPrefix(kv, "QUEUE_CZ_ROLE=") {
				env = append(env, kv)
			}
		}
		env = append(env, "QUEUE_CZ_ROLE=gc")
		gc := exec.Command(os.Args[0], "-test.run=^TestCtrlZPayloadHelper$", "-test.count=1")
		gc.Env = env
		gc.Stdin = os.Stdin
		gc.Stdout = os.Stdout
		gc.Stderr = os.Stderr
		if err := gc.Start(); err != nil {
			os.Exit(2)
		}
		_ = writeMarker(os.Getenv("QUEUE_CZ_PAYLOAD"), strconv.Itoa(os.Getpid()))
		_ = writeMarker(os.Getenv("QUEUE_CZ_GCPID"), strconv.Itoa(gc.Process.Pid))
		if err := gc.Wait(); err != nil {
			os.Exit(3)
		}
		_ = writeMarker(os.Getenv("QUEUE_CZ_DONE"), "done")
		os.Exit(0)
	default:
		os.Exit(2)
	}
}

// TestCtrlZStarterHelper is a guest entry point: a session-leader
// starter (started with Setsid+Setctty by the test) that spawns the
// queue-run helper in its own foreground process group
// (Setpgid+Foreground), records its pid, waits it, restores the
// foreground to its own group, records the exit code, then stays
// alive as session leader until the test cleanup kills it.
func TestCtrlZStarterHelper(t *testing.T) {
	if os.Getenv("QUEUE_STARTER") == "" {
		return
	}
	soho := exec.Command(os.Args[0], helperFlag+"queue-run", "run", "--label", "ctrlz-job", "--",
		os.Args[0], "-test.run=^TestCtrlZPayloadHelper$", "-test.count=1")
	soho.Env = os.Environ()
	soho.Stdin = os.Stdin
	soho.Stdout = os.Stdout
	soho.Stderr = os.Stderr
	soho.SysProcAttr = &syscall.SysProcAttr{Setpgid: true, Foreground: true, Ctty: 0}
	if err := soho.Start(); err != nil {
		os.Exit(2)
	}
	_ = writeMarker(os.Getenv("QUEUE_STARTER_SOHPID"), strconv.Itoa(soho.Process.Pid))
	err := soho.Wait()
	code := 0
	if err != nil {
		var ee *exec.ExitError
		if errors.As(err, &ee) && ee.ProcessState != nil {
			code = ee.ProcessState.ExitCode()
		} else {
			code = -1
		}
	}
	signal.Ignore(syscall.SIGTTOU)
	tgid := int32(syscall.Getpid())
	req := uintptr(0x80047476) // TIOCSPGRP (BSD)
	if runtime.GOOS == "linux" {
		req = 0x5410
	}
	if err := ioctlTest(os.Stdin.Fd(), req, unsafe.Pointer(&tgid)); err != nil {
		_ = writeMarker(os.Getenv("QUEUE_STARTER_CODE")+".tcerr", err.Error())
	} else if fgNow, ferr := platform.TerminalForegroundGroup(os.Stdin.Fd()); ferr != nil {
		_ = writeMarker(os.Getenv("QUEUE_STARTER_CODE")+".tcerr", "ok geterr="+ferr.Error())
	} else {
		_ = writeMarker(os.Getenv("QUEUE_STARTER_CODE")+".tcerr", fmt.Sprintf("ok fg=%d pid=%d", fgNow, syscall.Getpid()))
	}
	signal.Reset(syscall.SIGTTOU)
	_ = writeMarker(os.Getenv("QUEUE_STARTER_CODE"), strconv.Itoa(code))
	select {}
}

// --- E4: Ctrl-Z stops a real shell job; SIGCONT resumes it ---

func TestRunTTYCtrZStopsWholeJob(t *testing.T) {
	qdir, _ := queueDir(t)
	p := projectDir(t)
	master, slave, out, ok := allocPTY(t)
	if !ok {
		t.Skip("pty not available on this host (see log above)")
	}
	defer master.Close()
	defer slave.Close()
	argv := []string{os.Args[0], "-test.run=^TestCtrlZStarterHelper$", "-test.count=1"}
	env := append(queueRunEnv(t, qdir),
		"QUEUE_STARTER=1",
		"QUEUE_CZ_ROLE=parent",
		"QUEUE_CZ_PAYLOAD="+filepath.Join(p, "payload.pid"),
		"QUEUE_CZ_GCPID="+filepath.Join(p, "sleep.pid"),
		"QUEUE_CZ_DONE="+filepath.Join(p, "done"),
		"QUEUE_STARTER_SOHPID="+filepath.Join(p, "soho.pid"),
		"QUEUE_STARTER_CODE="+filepath.Join(p, "code"))
	proc := startTTYProcess(t, p, argv, slave, slave, nil, 0, env)
	proc.out = out
	proc.master = master
	waitRunningLine(t, proc, "ctrlz-job")
	sohoPid := recordPid(t, filepath.Join(p, "soho.pid"))
	payloadPid := recordPid(t, filepath.Join(p, "payload.pid"))
	sleepPid := recordPid(t, filepath.Join(p, "sleep.pid"))
	// The job-control shell makes soho's group foreground
	// asynchronously after fork; poll for it.
	var fgBefore int
	deadline := time.Now().Add(5 * time.Second)
	for {
		fgBefore = ttyForeground(t, proc.master)
		if fgBefore == sohoPid {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("foreground = %d within 5s, want soho job group leader %d", fgBefore, sohoPid)
		}
		time.Sleep(10 * time.Millisecond)
	}

	if _, err := proc.master.WriteString("\x1a"); err != nil { // Ctrl-Z
		t.Fatal(err)
	}
	waitProcState(t, sohoPid, "T")
	waitProcState(t, payloadPid, "T")
	waitProcState(t, sleepPid, "T")
	if fg := ttyForeground(t, proc.master); fg != fgBefore {
		t.Fatalf("foreground while stopped = %d, want unchanged %d", fg, fgBefore)
	}

	// Resume the whole job group (created by the starter shell's
	// job control for this test).
	if err := syscall.Kill(-sohoPid, syscall.SIGCONT); err != nil {
		t.Fatalf("SIGCONT job group %d: %v", sohoPid, err)
	}
	pollFile(t, filepath.Join(p, "done"), "done")
	pollFile(t, filepath.Join(p, "code"), "0")
	// The starter guest verified its own restore by reading the
	// foreground group back on its stdin (master-side TIOCGPGRP
	// reads 0 on this host after a tcsetpgrp restore, while the
	// guest's stdin read shows the restored group).
	wantTC := fmt.Sprintf("ok fg=%d pid=%d", proc.cmd.Process.Pid, proc.cmd.Process.Pid)
	if got := readFileString(filepath.Join(p, "code.tcerr")); got != wantTC {
		t.Fatalf("starter restore readback = %q, want %q", got, wantTC)
	}
}

// --- E4 orphaned group: Ctrl-Z must not strand the run ---

func TestRunTTYCtrZOrphanedGroupFinishes(t *testing.T) {
	master, slave, out, ok := allocPTY(t)
	if !ok {
		t.Skip("pty not available on this host (see log above)")
	}
	defer master.Close()
	defer slave.Close()
	qdir, _ := queueDir(t)
	p := projectDir(t)
	pidFile := filepath.Join(p, "payload.pid")
	doneFile := filepath.Join(p, "done")
	payload := []string{"/bin/sh", "-c",
		`echo $$ > "$1"; sleep 2; echo done > "$2"`,
		"sh", pidFile, doneFile}
	argv := append([]string{os.Args[0], helperFlag + "queue-run", "run", "--label", "orphan-job", "--"}, payload...)
	proc := startTTYProcess(t, p, argv, slave, slave, nil, 0, queueRunEnv(t, qdir))
	proc.out = out
	proc.master = master
	waitRunningLine(t, proc, "orphan-job")
	payloadPid := recordPid(t, pidFile)

	if _, err := master.WriteString("\x1a"); err != nil { // Ctrl-Z
		t.Fatal(err)
	}
	time.Sleep(400 * time.Millisecond)
	if st := procState(proc.cmd.Process.Pid); strings.HasPrefix(st, "T") {
		t.Fatalf("soho stopped in an orphaned group (state %q): it would hold the slot forever", st)
	}
	if atomic.LoadInt32(&proc.exited) != 0 {
		t.Fatalf("soho exited early on Ctrl-Z (stderr=%q)", proc.stderr())
	}
	_ = payloadPid

	pollFile(t, doneFile, "done")
	if code := proc.waitCode(t); code != 0 {
		t.Fatalf("orphaned Ctrl-Z run = %d (stderr=%q), want 0", code, proc.stderr())
	}
	// The slot is free at once: a second run acquires immediately.
	start := time.Now()
	second := startQueueRun(t, p, qdir, 1,
		append([]string{"run", "--label", "second"}, append([]string{"--"}, payloadArgv("exit", "0")...)...)...)
	if code := second.waitCode(t); code != 0 {
		t.Fatalf("second run after orphan Ctrl-Z = %d (stderr=%q)", code, second.stderr())
	}
	if time.Since(start) > 5*time.Second {
		t.Fatalf("second run took %v to acquire after orphan Ctrl-Z, want at once", time.Since(start))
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

	// A SIGINT sent to soho alone is swallowed in foreground mode:
	// it must not reach the payload (only terminal Ctrl-C does).
	if err := proc.cmd.Process.Signal(syscall.SIGINT); err != nil {
		t.Fatal(err)
	}
	time.Sleep(300 * time.Millisecond)
	if got := readFileString(countPath); strings.Contains(got, "int") {
		t.Fatalf("direct SIGINT to soho reached the payload (count file %q); foreground mode must not forward SIGINT", got)
	}
	if atomic.LoadInt32(&proc.exited) != 0 {
		t.Fatal("soho died on a direct SIGINT in foreground mode")
	}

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
	err := proc.waitErr(t)
	assertSignaledBy(t, err, syscall.SIGINT)
	// The hold was released before soho died by the signal.
	if _, err := os.Stat(slotRecordPath(qdir, 0)); !os.IsNotExist(err) {
		t.Fatalf("holder record left behind after signal death (err=%v)", err)
	}
	snap, rerr := Read(Options{Dir: qdir, Slots: 1, Env: platform.EnvFromOS()})
	if rerr != nil {
		t.Fatal(rerr)
	}
	if len(snap.Holders) != 1 || snap.Holders[0].Held {
		t.Fatalf("slot after Ctrl-C = %+v, want free", snap.Holders)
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

// --- F2 (SOH-511 slice 4 review): --stop in foreground mode signals
// the payload pid only, exits 124 and leaves the terminal's foreground
// group and the sibling job untouched. The trap case proves the
// SIGKILL after the (env-shortened) grace reaches the pid: the payload
// ignores SIGTERM, so only SIGKILL can end it.
func TestRunTTYMaxHoldStopForeground(t *testing.T) {
	for _, tc := range []struct {
		name string
		trap string
	}{
		{"dies-on-term", "0"},
		{"traps-term", "1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			qdir, o := queueDir(t)
			p := projectDir(t)
			script := "BIN=$1; QDIR=$2; P=$3\n" + `sleep 30 & echo $! > "$P/sib.pid"
` +
				`SOHO_MAXHOLD_HELPER=1 TEST_MAXHOLD_DIR=$QDIR TEST_MAXHOLD_TTY=1 TEST_MAXHOLD_GRACE_MS=300 MH_TRAP=` + tc.trap + ` MH_PIDFILE=$P/payload.pid "$BIN" -test.run=^TestMaxHoldQueueRunHelper$ -test.count=1 &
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
			waitRunningLine(t, proc, "fgstop")

			pollFile(t, filepath.Join(p, "code"), "124")
			if !strings.Contains(proc.stderr(), "fgstop passed max hold 1s; stopping it") {
				t.Fatalf("stderr=%q, want the stopping line", proc.stderr())
			}
			waitPidGone(t, payloadPid, "foreground payload")
			if err := syscall.Kill(sibPid, 0); err != nil {
				t.Fatalf("sibling pid %d was signalled by the foreground stop: %v", sibPid, err)
			}
			if fg := ttyForeground(t, proc.master); fg != fgBefore {
				t.Fatalf("foreground after run = %d, want unchanged %d", fg, fgBefore)
			}
			deadline := time.Now().Add(5 * time.Second)
			for {
				snap, err := Read(o)
				if err == nil && len(snap.Holders) == 1 && !snap.Holders[0].Held {
					break
				}
				if time.Now().After(deadline) {
					t.Fatalf("slot still held after foreground --stop: %+v", snap.Holders)
				}
				time.Sleep(20 * time.Millisecond)
			}
		})
	}
}

// --- F3: background job of a terminal takes the Setpgid path ---

func psField(t *testing.T, pid int, field string) int {
	t.Helper()
	out, err := exec.Command("ps", "-o", field+"=", "-p", strconv.Itoa(pid)).Output()
	if err != nil {
		t.Logf("ps %s for pid %d: %v", field, pid, err)
		return 0
	}
	n, _ := strconv.Atoi(strings.TrimSpace(string(out)))
	return n
}

func TestRunTTYBackgroundJobOfTerminal(t *testing.T) {
	qdir, _ := queueDir(t)
	p := projectDir(t)
	script := "set -m\nBIN=$1; QDIR=$2; P=$3\n" +
		"export QUEUE_GC_ROLE=parent QUEUE_GC_PID=$P/gc.pid QUEUE_GC_READY=$P/gc.ready QUEUE_GC_TERM=$P/gc.term QUEUE_GC_PARENT_READY=$P/parent.ready QUEUE_GC_PARENT_TERM=$P/parent.term\n" +
		sohoCmd() + ` run --label bgjob -- "$BIN" -test.run=^TestSignalGrandchildHelper$ -test.count=1 &
echo $! > "$P/soho.pid"
wait $!
echo $? > "$P/code"
sleep 30 & wait $!`
	// The tail runs sleep as a background job: as a foreground job the
	// shell would make sleep's group the terminal foreground (dash on
	// Linux does so promptly), racing the fg assertion below.
	proc := startShellStarter(t, p, qdir, script)
	fgBefore := ttyForeground(t, proc.master)
	if fgBefore != proc.cmd.Process.Pid {
		t.Fatalf("foreground = %d, want starter shell group %d (soho must stay background)", fgBefore, proc.cmd.Process.Pid)
	}
	sohoPid := recordPid(t, filepath.Join(p, "soho.pid"))
	_ = pollFile(t, filepath.Join(p, "parent.ready"), "ready")
	gcPid := recordPid(t, filepath.Join(p, "gc.pid"))
	payloadPid := psField(t, gcPid, "ppid")
	if payloadPid <= 1 {
		t.Fatalf("payload parent pid from ps = %d, want the guest parent", payloadPid)
	}
	if pgid := psField(t, payloadPid, "pgid"); pgid != payloadPid {
		t.Fatalf("payload pgid = %d, want its own pid %d (Setpgid background path)", pgid, payloadPid)
	}
	if pgid := psField(t, payloadPid, "pgid"); pgid == proc.cmd.Process.Pid {
		t.Fatal("payload shares the starter shell group; background mode must Setpgid")
	}
	_ = sohoPid

	if err := syscall.Kill(sohoPid, syscall.SIGTERM); err != nil {
		t.Fatalf("SIGTERM soho pid %d: %v", sohoPid, err)
	}
	pollFile(t, filepath.Join(p, "parent.term"), "term")
	pollFile(t, filepath.Join(p, "gc.term"), "term")
	pollFile(t, filepath.Join(p, "code"), "42")
	if fg := ttyForeground(t, proc.master); fg != fgBefore {
		t.Fatalf("foreground after run = %d, want unchanged %d", fg, fgBefore)
	}
}

// --- F5: SIGQUIT in foreground; SIGHUP forwarded to the child pid ---

func TestRunTTYSIGQUITForeground(t *testing.T) {
	master, slave, out, ok := allocPTY(t)
	if !ok {
		t.Skip("pty not available on this host (see log above)")
	}
	defer master.Close()
	defer slave.Close()
	qdir, _ := queueDir(t)
	p := projectDir(t)
	pidFile := filepath.Join(p, "payload.pid")
	payload := []string{"/bin/sh", "-c", `echo $$ > "$1"; exec sleep 30`, "sh", pidFile}
	argv := append([]string{os.Args[0], helperFlag + "queue-run", "run", "--label", "quit-job", "--"}, payload...)
	proc := startTTYProcess(t, p, argv, slave, slave, nil, 0, queueRunEnv(t, qdir))
	proc.out = out
	proc.master = master
	_ = recordPid(t, pidFile)
	waitRunningLine(t, proc, "quit-job")

	if _, err := master.WriteString("\x1c"); err != nil { // Ctrl-\
		t.Fatal(err)
	}
	assertSignaledBy(t, proc.waitErr(t), syscall.SIGQUIT)
}

func TestRunTTYSIGHUPForegroundForward(t *testing.T) {
	master, slave, out, ok := allocPTY(t)
	if !ok {
		t.Skip("pty not available on this host (see log above)")
	}
	defer master.Close()
	defer slave.Close()
	qdir, _ := queueDir(t)
	p := projectDir(t)
	ready := filepath.Join(p, "ready")
	sigFile := filepath.Join(p, "signal")
	argv := append([]string{os.Args[0], helperFlag + "queue-run", "run", "--label", "hup-job", "--"},
		payloadArgv("signal-exit", ready, sigFile, "44")...)
	proc := startTTYProcess(t, p, argv, slave, slave, nil, 0, queueRunEnv(t, qdir))
	proc.out = out
	proc.master = master
	_ = waitFile(t, ready)

	if err := proc.cmd.Process.Signal(syscall.SIGHUP); err != nil {
		t.Fatal(err)
	}
	if code := proc.waitCode(t); code != 44 {
		t.Fatalf("SIGHUP forward run = %d (stderr=%q), want payload's 44", code, proc.stderr())
	}
	if got := waitFile(t, sigFile); !strings.Contains(strings.ToLower(got), "hangup") {
		t.Fatalf("payload recorded signal = %q, want SIGHUP (hangup)", got)
	}
}

// --- E1: a shell loop over queue runs stops on Ctrl-C ---

func TestRunTTYShellLoopStopsOnCtrlC(t *testing.T) {
	qdir, _ := queueDir(t)
	p := projectDir(t)
	script := "BIN=$1; QDIR=$2; P=$3\n" +
		"for i in 1 2 3; do\n" +
		sohoCmd() + ` run --label it$i -- /bin/sh -c 'echo $$ > "$1"; exec sleep 1' sh "$P/payload.pid"
echo "it$i" >> "$P/iters"
done
echo loop-ended > "$P/ended"
sleep 30`
	proc := startShellStarter(t, p, qdir, script)
	waitRunningLine(t, proc, "it1")
	// The running line precedes the payload start: Ctrl-C delivered
	// before the payload joins the foreground group reaches only the
	// shell and soho (which drops SIGINT in foreground mode), and the
	// loop runs on. Wait for the payload's pid file instead.
	_ = recordPid(t, filepath.Join(p, "payload.pid"))

	if _, err := proc.master.WriteString("\x03"); err != nil { // Ctrl-C
		t.Fatal(err)
	}
	err := proc.waitErr(t)
	assertSignaledBy(t, err, syscall.SIGINT)
	if got := readFileString(filepath.Join(p, "iters")); got != "" {
		t.Fatalf("loop iterations recorded = %q, want none (loop must stop on Ctrl-C)", got)
	}
	if _, err := os.Stat(filepath.Join(p, "ended")); !os.IsNotExist(err) {
		t.Fatalf("loop ran to completion after Ctrl-C (err=%v)", err)
	}
	snap, rerr := Read(Options{Dir: qdir, Slots: 1, Env: platform.EnvFromOS()})
	if rerr != nil {
		t.Fatal(rerr)
	}
	if len(snap.Holders) != 1 || snap.Holders[0].Held {
		t.Fatalf("slot after loop Ctrl-C = %+v, want free", snap.Holders)
	}
}

// --- E3: foreground SIGTERM returns 143 as a normal exit ---

func TestRunTTYSIGTERMForegroundReturns143(t *testing.T) {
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
	argv := append([]string{os.Args[0], helperFlag + "queue-run", "run", "--label", "term-fg", "--"}, payload...)
	proc := startTTYProcess(t, p, argv, slave, slave, nil, 0, queueRunEnv(t, qdir))
	proc.out = out
	proc.master = master
	_ = recordPid(t, pidFile)
	waitRunningLine(t, proc, "term-fg")

	if err := proc.cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	err := proc.waitErr(t)
	var ee *exec.ExitError
	if errors.As(err, &ee) && ee.ProcessState != nil {
		if ws, ok := ee.ProcessState.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
			t.Fatalf("foreground SIGTERM: soho died by signal %v, want normal exit 143", ws.Signal())
		}
	}
	if code := exitCodeOf(t, err); code != 143 {
		t.Fatalf("foreground SIGTERM = %d (stderr=%q), want 143", code, proc.stderr())
	}
}

// --- F9: nested self-signal (inner queue run dies by SIGINT too) ---

func TestRunTTYNestedCtrlCDiesBySignal(t *testing.T) {
	master, slave, out, ok := allocPTY(t)
	if !ok {
		t.Skip("pty not available on this host (see log above)")
	}
	defer master.Close()
	defer slave.Close()
	qdir, _ := queueDir(t)
	p := projectDir(t)
	payload := []string{"/bin/sh", "-c",
		`for i in 1 2; do "$1" --queue-helper=queue-run run --label inner$i -- /bin/sh -c 'echo $$ > "$1"; exec sleep 30' sh "$2/inner.pid"; echo "inner $i" >> "$2/iters"; done; echo done > "$2/ended"`,
		"sh", os.Args[0], p}
	argv := append([]string{os.Args[0], helperFlag + "queue-run", "run", "--label", "outer", "--"}, payload...)
	proc := startTTYProcess(t, p, argv, slave, slave, nil, 0, queueRunEnv(t, qdir))
	proc.out = out
	proc.master = master
	waitRunningLine(t, proc, "outer")

	// Wait until the inner (nested) run is going under the held slot.
	deadline := time.Now().Add(5 * time.Second)
	for !strings.Contains(proc.stderr(), "already holding a slot; running inner1 directly") {
		if time.Now().After(deadline) {
			t.Fatalf("inner nested run never started; master=%q stderr=%q", out.String(), proc.stderr())
		}
		time.Sleep(10 * time.Millisecond)
	}

	_ = recordPid(t, filepath.Join(p, "inner.pid"))

	if _, err := master.WriteString("\x03"); err != nil { // Ctrl-C
		t.Fatal(err)
	}
	err := proc.waitErr(t)
	assertSignaledBy(t, err, syscall.SIGINT)
	if got := readFileString(filepath.Join(p, "iters")); got != "" {
		t.Fatalf("payload loop recorded iterations %q after Ctrl-C, want none (inner soho must die by SIGINT so the loop stops)", got)
	}
	if _, err := os.Stat(filepath.Join(p, "ended")); !os.IsNotExist(err) {
		t.Fatalf("payload loop ran to completion after Ctrl-C (err=%v)", err)
	}
	snap, rerr := Read(Options{Dir: qdir, Slots: 1, Env: platform.EnvFromOS()})
	if rerr != nil {
		t.Fatal(rerr)
	}
	if len(snap.Holders) != 1 || snap.Holders[0].Held {
		t.Fatalf("slot after nested Ctrl-C = %+v, want free", snap.Holders)
	}
	if _, err := os.Stat(slotRecordPath(qdir, 0)); !os.IsNotExist(err) {
		t.Fatalf("holder record left behind after nested Ctrl-C (err=%v)", err)
	}
}
