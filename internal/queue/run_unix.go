//go:build !windows

package queue

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"runtime"
	"sync/atomic"
	"syscall"
	"time"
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
	// keeps the slot) must not queue against itself.
	if env.Get("SOHO_QUEUE_HELD") == "1" {
		_, _ = fmt.Fprintf(stderr, "soho queue: already holding a slot; running %s directly\n", label)
		return runChild(req, cwd, opts.envList(), nil, sigCh, stdout, stderr)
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
	code := runChild(req, cwd, opts.envList(), hold, sigCh, stdout, stderr)
	runtime.KeepAlive(hold)
	_ = hold.Release()
	return code
}

// runChild starts the payload in cwd with its own process group, stdin
// inherited and stdout/stderr on the caller's streams, forwards signals
// to the child's group, and returns the payload's exit code (128+signal
// when killed, 125 when it cannot start). A non-nil hold is inherited as
// fd 3 so the slot outlives a SIGKILLed supervisor.
func runChild(req runRequest, cwd string, baseEnv []string, hold *Hold, sigCh <-chan os.Signal, stdout, stderr io.Writer) int {
	cmd := exec.Command(req.argv[0], req.argv[1:]...)
	cmd.Dir = cwd
	cmd.Env = envWithHeld(baseEnv)
	cmd.Stdin = os.Stdin
	cmd.Stdout = stdout
	cmd.Stderr = stderr
	prepareChild(cmd, hold)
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
				forwardToGroup(pid, s)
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

func prepareChild(cmd *exec.Cmd, hold *Hold) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if hold != nil && hold.File != nil {
		cmd.ExtraFiles = []*os.File{hold.File}
	}
}

// forwardToGroup signals only the child's own group (PGID == PID from
// Setpgid). Never -1 or 0.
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
