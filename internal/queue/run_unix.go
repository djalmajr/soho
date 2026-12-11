//go:build !windows

package queue

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"time"
	"unsafe"
)

const queueUnsupported = false

func runWithQueue(req runRequest, opts RunConfig, stdout, stderr io.Writer) int {
	env := opts.env()
	cwd := opts.Cwd
	if cwd == "" {
		dir, err := os.Getwd()
		if err != nil {
			_, _ = fmt.Fprintf(stderr, "soho queue: cannot read the working directory: %v\n", err)
			return 125
		}
		cwd = dir
	}
	label := sanitizeForLine(req.label)

	sigCh := make(chan os.Signal, 4)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP)
	defer signal.Stop(sigCh)

	// Nested call: a payload that already holds a slot (its own fd 3
	// keeps the slot) must not queue against itself. The environment
	// variable alone is not proof (F3): fd 3 must be a held slot lock
	// of this queue, verified by heldSlotVerified. A stray variable
	// (a daemon outliving its payload, an env dump) queues normally.
	// runModeChild runs the payload in the mode decided once, here,
	// after the slot is acquired (or, nested, at once): foreground
	// when soho is the foreground job of its controlling terminal,
	// background otherwise. In foreground mode the terminal delivers
	// SIGINT/SIGQUIT/SIGTSTP to the whole group, so soho must not act
	// on SIGINT/SIGQUIT itself while the child runs (as system(3)
	// does): SIGINT is already caught by sigCh's Notify since Run
	// started, and SIGQUIT joins it now. Caught dispositions reset
	// to default in the child on exec, so the payload receives
	// terminal signals normally (signal.Ignore would instead be
	// inherited as SIG_IGN and swallow them in the child too). The
	// forwarder drops INT/QUIT in foreground mode (the child already
	// got them from the terminal). SIGQUIT's catch is reset when the
	// child is done, on every path including a start failure.
	runModeChild := func(hold *Hold) int {
		fg := foregroundMode()
		var tstpCh chan os.Signal
		var tstpStop, tstpDone chan struct{}
		if fg {
			signal.Notify(sigCh, syscall.SIGQUIT)
			// Ctrl-Z stops the whole job. The Go runtime
			// ignores SIGTSTP by default (signal.Reset alone
			// does not restore the stop action), so soho
			// catches it here only to stop itself: SIGSTOP
			// is uncatchable, the kernel stops soho with
			// its group, and the goroutine re-registers
			// after SIGCONT resumes it. The payload (in
			// the same group) receives SIGTSTP directly
			// from the terminal.
			tstpCh = make(chan os.Signal, 1)
			signal.Notify(tstpCh, syscall.SIGTSTP)
			tstpStop = make(chan struct{})
			tstpDone = make(chan struct{})
			go func() {
				defer close(tstpDone)
				for {
					select {
					case <-tstpCh:
						signal.Reset(syscall.SIGTSTP)
						_ = syscall.Kill(syscall.Getpid(), syscall.SIGSTOP)
						signal.Notify(tstpCh, syscall.SIGTSTP)
					case <-tstpStop:
						return
					}
				}
			}()
		}
		code := runChild(req, cwd, opts.envList(), hold, sigCh, stdout, stderr, fg)
		if fg {
			signal.Stop(tstpCh)
			close(tstpStop)
			<-tstpDone
			signal.Reset(syscall.SIGQUIT)
		}
		return code
	}

	if env.Get("SOHO_QUEUE_HELD") == "1" && heldSlotVerified(opts) {
		_, _ = fmt.Fprintf(stderr, "soho queue: already holding a slot; running %s directly\n", label)
		return runModeChild(nil)
	}

	project := sanitizeForLine(projectOf(cwd, opts.envList()))
	options := opts.options()
	ticket, err := Enqueue(options, req.priority, req.label, project)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "soho queue: %v\n", err)
		return 1
	}

	ctx, cancel := context.WithCancel(context.Background())
	var waitingSig atomic.Int32
	stopWatcher := make(chan struct{})
	watcherDone := make(chan struct{})
	go func() {
		defer close(watcherDone)
		select {
		case sig := <-sigCh:
			if s, ok := sig.(syscall.Signal); ok {
				waitingSig.Store(int32(s))
			}
			cancel()
		case <-stopWatcher:
		}
	}()

	now := time.Now
	var lastKey string
	var lastPrint time.Time
	onWait := func(pos Position) {
		holderKey := "free"
		holderText := "slot is free"
		for _, h := range pos.Holders {
			if !h.Held {
				continue
			}
			if h.Ticket.Label == "" && h.Ticket.PID == 0 {
				continue
			}
			since := ""
			if !h.Since.IsZero() {
				since = fmt.Sprintf(" since %s", h.Since.Local().Format("15:04"))
			}
			holderKey = fmt.Sprintf("%s|%s|%d|%s", sanitizeForLine(h.Ticket.Label), sanitizeForLine(h.Ticket.Project), h.Ticket.PID, since)
			holderText = fmt.Sprintf("slot held by %s (%s, pid %d)%s", sanitizeForLine(h.Ticket.Label), sanitizeForLine(h.Ticket.Project), h.Ticket.PID, since)
			break
		}
		waiting := pos.Waiting
		rank := pos.Rank
		if rank > waiting {
			rank = waiting
		}
		key := fmt.Sprintf("%d|%d|%s", rank, waiting, holderKey)
		t := now()
		if key == lastKey && t.Sub(lastPrint) < 60*time.Second {
			return
		}
		lastKey = key
		lastPrint = t
		_, _ = fmt.Fprintf(stderr, "soho queue: %s waiting: position %d of %d; %s\n",
			t.Format("15:04:05"), rank+1, waiting, holderText)
	}

	hold, err := Acquire(ctx, options, ticket, pollInterval(env), onWait)
	close(stopWatcher)
	<-watcherDone
	cancel()
	if err != nil {
		if sig := waitingSig.Load(); sig != 0 {
			return 128 + int(sig)
		}
		// A signal that landed as Acquire returned takes the same exit.
		select {
		case s := <-sigCh:
			if v, ok := s.(syscall.Signal); ok {
				return 128 + int(v)
			}
		default:
		}
		_, _ = fmt.Fprintf(stderr, "soho queue: %v\n", err)
		return 1
	}
	if afterAcquireForTest != nil {
		afterAcquireForTest()
	}
	// Boundary: a signal between acquire and child start must not leak
	// the hold or leave a ticket (the ticket was consumed by Acquire).
	if sig := waitingSig.Load(); sig != 0 {
		_ = hold.Release()
		return 128 + int(sig)
	}
	select {
	case s := <-sigCh:
		_ = hold.Release()
		if v, ok := s.(syscall.Signal); ok {
			return 128 + int(v)
		}
		return 130
	default:
	}

	_, _ = fmt.Fprintf(stderr, "soho queue: %s running %s (priority %s)\n", now().Format("15:04:05"), label, req.priority.String())
	code := runModeChild(hold)
	runtime.KeepAlive(hold)
	_ = hold.Release()
	return code
}

// runChild starts the payload in cwd, stdin inherited and
// stdout/stderr on the caller's streams, and returns the payload's
// exit code (128+signal when killed, 125 when it cannot start). A
// non-nil hold is inherited as fd 3 so the slot outlives a SIGKILLed
// supervisor.
//
// In foreground mode (fg) the payload stays in soho's own process
// group — the shell's job group — and soho never touches the
// terminal: terminal-generated SIGINT/SIGQUIT/SIGTSTP reach the whole
// job together, and signals soho itself receives are forwarded to
// the child's pid only, never to the shared group. In background
// mode the payload gets its own group (Setpgid) and signals are
// forwarded to that group; the terminal is likewise untouched.
func runChild(req runRequest, cwd string, baseEnv []string, hold *Hold, sigCh <-chan os.Signal, stdout, stderr io.Writer, fg bool) int {
	cmd := exec.Command(req.argv[0], req.argv[1:]...)
	cmd.Dir = cwd
	cmd.Env = envWithHeld(baseEnv)
	cmd.Stdin = os.Stdin
	cmd.Stdout = stdout
	cmd.Stderr = stderr
	prepareChild(cmd, hold, fg)
	if err := cmd.Start(); err != nil {
		_, _ = fmt.Fprintf(stderr, "soho queue: cannot run %s: %v\n", req.argv[0], err)
		return 125
	}
	runtime.KeepAlive(hold)
	pid := cmd.Process.Pid
	done := make(chan struct{})
	forwardDone := make(chan struct{})
	go func() {
		defer close(forwardDone)
		for {
			select {
			case s := <-sigCh:
				if fg {
					// The child already received terminal
					// SIGINT/SIGQUIT directly; only signals
					// sent to soho alone (TERM/HUP) forward,
					// and only to the child's pid.
					if s == syscall.SIGTERM || s == syscall.SIGHUP {
						forwardToPid(pid, s)
					}
				} else {
					forwardToGroup(pid, s)
				}
			case <-done:
				return
			}
		}
	}()
	// A signal that arrived before the forwarder started is not lost:
	// the buffered channel keeps it and the goroutine above drains it,
	// but a signal delivered between Start and here is already queued.

	waitErr := cmd.Wait()
	close(done)
	<-forwardDone
	if hold != nil {
		runtime.KeepAlive(hold)
	}
	return childExitCode(cmd, waitErr)
}

// heldSlotVerified reports whether fd 3 is open, is a regular file
// whose inode matches a <queue dir>/slots/<n>.lock, and the slot is
// held through fd 3 itself: a fresh non-blocking flock on that path
// is busy, and a non-blocking flock on fd 3 succeeds (re-locking our
// own description is a no-op; a foreign fd that merely opened the
// same file unlocked fails with EWOULDBLOCK while the real holder
// holds it). I.e. this process really inherited a held slot lock
// through ExtraFiles, as a queued payload
// does. Any doubt (no fd 3, a foreign file, a free slot) is false.
func heldSlotVerified(opts RunConfig) bool {
	var st syscall.Stat_t
	if err := syscall.Fstat(3, &st); err != nil {
		return false
	}
	if st.Mode&syscall.S_IFMT != syscall.S_IFREG {
		return false
	}
	dir := opts.Dir
	if dir == "" {
		d, err := DefaultDir(opts.env())
		if err != nil {
			return false
		}
		dir = d
	}
	entries, err := os.ReadDir(slotsDir(dir))
	if err != nil {
		return false
	}
	for _, e := range entries {
		name := e.Name()
		if !strings.HasSuffix(name, ".lock") {
			continue
		}
		if _, err := strconv.Atoi(strings.TrimSuffix(name, ".lock")); err != nil {
			continue
		}
		path := filepath.Join(slotsDir(dir), name)
		var pst syscall.Stat_t
		if err := syscall.Stat(path, &pst); err != nil {
			continue
		}
		if pst.Dev != st.Dev || pst.Ino != st.Ino {
			continue
		}
		f, err := os.OpenFile(path, os.O_RDWR|syscall.O_NOFOLLOW, 0)
		if err != nil {
			return false
		}
		busy, err := tryFlock(f)
		_ = f.Close()
		if err != nil || !busy {
			return false
		}
		return syscall.Flock(3, syscall.LOCK_EX|syscall.LOCK_NB) == nil
	}
	return false
}

// afterAcquireForTest, when non-nil, runs after a successful Acquire
// and before the boundary signal check. Test seam only (tests restore
// it with t.Cleanup); nil in production.
var afterAcquireForTest func()

func prepareChild(cmd *exec.Cmd, hold *Hold, fg bool) {
	if !fg {
		cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	}
	if hold != nil && hold.File != nil {
		cmd.ExtraFiles = []*os.File{hold.File}
	}
}

// foregroundMode decides the run mode once, at start: foreground
// when soho's controlling terminal (/dev/tty) has soho's own process
// group in the foreground; background otherwise (no controlling
// terminal, or soho is a background job). The descriptor is closed
// after the check; a later terminal change does not switch modes.
func foregroundMode() bool {
	f, err := os.OpenFile("/dev/tty", os.O_RDWR, 0)
	if err != nil {
		return false
	}
	defer f.Close()
	fg, err := tcgetpgrpFd(f.Fd())
	return err == nil && fg == syscall.Getpgrp()
}

// forwardToPid signals only the child process itself. In foreground
// mode the child's group is the shell's job group, shared with the
// user and pipeline siblings, so it must never be targeted.
func forwardToPid(pid int, sig os.Signal) {
	if pid <= 1 {
		return
	}
	s, ok := sig.(syscall.Signal)
	if !ok {
		return
	}
	_ = syscall.Kill(pid, s)
}

// forwardToGroup signals only the child's own group (PGID == PID from
// Setpgid). Never -1 or 0. Background mode only.
func forwardToGroup(pid int, sig os.Signal) {
	if pid <= 1 {
		return
	}
	s, ok := sig.(syscall.Signal)
	if !ok {
		return
	}
	_ = syscall.Kill(-pid, s)
}

func ioctlFd(fd uintptr, req uintptr, arg unsafe.Pointer) error {
	_, _, errno := syscall.Syscall(syscall.SYS_IOCTL, fd, req, uintptr(arg))
	if errno != 0 {
		return errno
	}
	return nil
}

func ttyGetPgrpRequest(goos string) uintptr {
	if goos == "linux" {
		return 0x540F // TIOCGPGRP
	}
	return 0x40047477 // TIOCGPGRP (BSD)
}

// tcgetpgrpFd returns the terminal's current foreground process group
// (TIOCGPGRP) for the terminal behind fd.
func tcgetpgrpFd(fd uintptr) (int, error) {
	var g int32
	if err := ioctlFd(fd, ttyGetPgrpRequest(runtime.GOOS), unsafe.Pointer(&g)); err != nil {
		return 0, err
	}
	return int(g), nil
}

func childExitCode(cmd *exec.Cmd, waitErr error) int {
	if waitErr == nil {
		return 0
	}
	if cmd.ProcessState != nil {
		if ws, ok := cmd.ProcessState.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
			return 128 + int(ws.Signal())
		}
		if code := cmd.ProcessState.ExitCode(); code >= 0 {
			return code
		}
	}
	return 125
}
