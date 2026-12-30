//go:build !windows

package once

import (
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"slices"
	"strings"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/djalmajr/soho/internal/platform"
)

// osVersion returns the kernel release (uname -r).
func osVersion() (string, error) {
	out, err := exec.Command("uname", "-r").Output()
	if err != nil {
		return "", err
	}
	release := strings.TrimSpace(string(out))
	if release == "" {
		return "", fmt.Errorf("empty OS version")
	}
	return release, nil
}

func ownedByCurrentUser(info os.FileInfo) bool {
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return false
	}
	return st.Uid == uint32(os.Getuid())
}

// armSignalGuard makes a signal during key computation end the
// process at once by that signal (128+signal to the parent): the
// first INT/TERM/HUP restores the default disposition and re-raises
// it, instead of letting the process continue hashing. There is no
// temporary file to clean up, so dying is the whole cleanup. The
// returned stop function disarms the guard before the payload runs
// (runPayload has its own forwarding).
func armSignalGuard() (stop func()) {
	ch := make(chan os.Signal, 1)
	signal.Notify(ch, syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP)
	done := make(chan struct{})
	go func() {
		select {
		case sig := <-ch:
			signal.Stop(ch)
			if s, ok := sig.(syscall.Signal); ok {
				signal.Reset(s)
				_ = syscall.Kill(syscall.Getpid(), s)
			}
			// Fallback if the signal somehow does not kill us.
			time.Sleep(200 * time.Millisecond)
			os.Exit(128 + int(sig.(syscall.Signal)))
		case <-done:
		}
	}()
	return func() {
		close(done)
		signal.Stop(ch)
	}
}

func enforcePrivateDir(dir string) {
	if info, err := os.Lstat(dir); err == nil && info.Mode().Perm()&0o077 != 0 {
		_ = os.Chmod(dir, 0o700)
	}
}

// payloadGroup says how a command shares signals with soho once.
//
//   - own: the command has a process group of its own, and soho sends it
//     every signal that soho gets.
//   - terminal: soho is in the foreground of a terminal. The command stays
//     in the same group, or the terminal would stop it when it reads. The
//     terminal sends Ctrl-C and Ctrl-\ to it directly; only a SIGTERM or a
//     SIGHUP sent to soho alone is passed on, to the command alone.
//   - queue: soho queue run started soho as the head of a group and sends
//     its signals to the group, the last SIGKILL of --stop too. The command
//     stays in the group and gets each of them once, from the queue.
type payloadGroup int

const (
	groupOwn payloadGroup = iota
	groupTerminal
	groupQueue
)

// terminalForeground is a seam: the tests answer for the terminal that they
// may run in.
var terminalForeground = platform.TerminalForeground

func choosePayloadGroup(envList []string) payloadGroup {
	if terminalForeground() {
		return groupTerminal
	}
	if slices.Contains(envList, "SOHO_QUEUE_HELD=1") && syscall.Getpgrp() == os.Getpid() && holdsSlotFile() {
		return groupQueue
	}
	return groupOwn
}

// holdsSlotFile reports whether descriptor 3 is a regular file, as the slot
// that the queue gives to its command. The variable alone is no proof: it can
// stay in the environment of a shell or a daemon after the job.
func holdsSlotFile() bool {
	var st syscall.Stat_t
	return syscall.Fstat(3, &st) == nil && st.Mode&syscall.S_IFMT == syscall.S_IFREG
}

func (g payloadGroup) prepare(cmd *exec.Cmd) {
	if g == groupOwn {
		cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	}
}

func (g payloadGroup) signals() []os.Signal {
	if g == groupTerminal {
		return []os.Signal{syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP, syscall.SIGQUIT}
	}
	return []os.Signal{syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP}
}

func (g payloadGroup) forward(pid int, s os.Signal) {
	sig, ok := s.(syscall.Signal)
	if !ok || pid <= 1 {
		return
	}
	switch g {
	case groupOwn:
		_ = syscall.Kill(-pid, sig)
	case groupTerminal:
		if sig == syscall.SIGTERM || sig == syscall.SIGHUP {
			_ = syscall.Kill(pid, sig)
		}
	}
}

// runPayload starts argv[0] directly (no shell) in cwd with the given
// environment, stdin inherited and stdout/stderr on the caller's streams.
// It returns the payload's exit code, 128+signal when killed and 125 when
// it cannot start. payloadGroup says who gets the signals.
func runPayload(argv []string, cwd string, envList []string, stdout, stderr io.Writer) int {
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Dir = cwd
	cmd.Env = envList
	cmd.Stdin = os.Stdin
	cmd.Stdout = stdout
	cmd.Stderr = stderr
	group := choosePayloadGroup(envList)
	group.prepare(cmd)
	sigCh := make(chan os.Signal, 4)
	signal.Notify(sigCh, group.signals()...)
	defer signal.Stop(sigCh)
	if err := cmd.Start(); err != nil {
		fmt.Fprintf(stderr, "soho once: cannot run %s: %v\n", argv[0], err)
		return 125
	}
	pid := cmd.Process.Pid
	done := make(chan struct{})
	forwardDone := make(chan struct{})
	go func() {
		defer close(forwardDone)
		for {
			select {
			case s := <-sigCh:
				group.forward(pid, s)
			case <-done:
				return
			}
		}
	}()
	waitErr := cmd.Wait()
	close(done)
	<-forwardDone
	if cmd.ProcessState != nil {
		if ws, ok := cmd.ProcessState.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
			return 128 + int(ws.Signal())
		}
		if code := cmd.ProcessState.ExitCode(); code >= 0 {
			return code
		}
	}
	if waitErr != nil {
		return 125
	}
	return 0
}

// runPayloadTee runs argv like runPayload, but copies its stdout and
// stderr through while watching them for a go test run with no test.
// A descendant that keeps a stream open never holds the call back
// for more than 2s after the process exits.
func runPayloadTee(argv []string, cwd string, envList []string, stdout, stderr io.Writer) (int, bool) {
	outR, outW, err1 := os.Pipe()
	if err1 != nil {
		fmt.Fprintf(stderr, "soho once: cannot run %s: %v\n", argv[0], err1)
		return 125, false
	}
	errR, errW, err2 := os.Pipe()
	if err2 != nil {
		_ = outR.Close()
		_ = outW.Close()
		fmt.Fprintf(stderr, "soho once: cannot run %s: %v\n", argv[0], err2)
		return 125, false
	}
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Dir = cwd
	cmd.Env = envList
	cmd.Stdin = os.Stdin
	cmd.Stdout = outW
	cmd.Stderr = errW
	group := choosePayloadGroup(envList)
	group.prepare(cmd)
	sigCh := make(chan os.Signal, 4)
	signal.Notify(sigCh, group.signals()...)
	defer signal.Stop(sigCh)
	if err := cmd.Start(); err != nil {
		_ = outR.Close()
		_ = outW.Close()
		_ = errR.Close()
		_ = errW.Close()
		fmt.Fprintf(stderr, "soho once: cannot run %s: %v\n", argv[0], err)
		return 125, false
	}
	_ = outW.Close()
	_ = errW.Close()
	pid := cmd.Process.Pid
	// The forwarder lives until the function returns, so a signal
	// after the command ends still reaches the process group, and only
	// such a signal ends the pump wait below: one that came earlier is
	// the command's own to answer, with its last output and its code.
	done := make(chan struct{})
	forwardDone := make(chan struct{})
	signaled := make(chan os.Signal, 8)
	var ended atomic.Bool
	go func() {
		defer close(forwardDone)
		for {
			select {
			case s := <-sigCh:
				// A command alone in the terminal has ended: its PID
				// may be of another process by now.
				if group != groupTerminal || !ended.Load() {
					group.forward(pid, s)
				}
				if ended.Load() {
					select {
					case signaled <- s:
					default:
					}
				}
			case <-done:
				return
			}
		}
	}()
	det := newTeeDetector(argv)
	tracker := newTeePumpTracker()
	pumpDone := make(chan struct{}, 2)
	go func() { pumpTee(outR, stdout, det, tracker); pumpDone <- struct{}{} }()
	go func() { pumpTee(errR, stderr, det, tracker); pumpDone <- struct{}{} }()
	waitErr := cmd.Wait()
	ended.Store(true)
	// The process has ended; the 2 seconds count only while both
	// pumps wait in a read, and a signal still forwards to the
	// group and ends the wait without waiting for a blocked write.
	closeReads := func() {
		_ = outR.Close()
		_ = errR.Close()
	}
	if code, ok := waitTeePumps(tracker, pumpDone, signaled, closeReads, func(s os.Signal) int {
		closeReads()
		if sig, isSig := s.(syscall.Signal); isSig && pid > 1 {
			return 128 + int(sig)
		}
		return 128
	}); ok {
		close(done)
		<-forwardDone
		return code, false
	}
	close(done)
	<-forwardDone
	if cmd.ProcessState != nil {
		if ws, ok := cmd.ProcessState.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
			return 128 + int(ws.Signal()), false
		}
		if code := cmd.ProcessState.ExitCode(); code >= 0 {
			return code, det.noTest()
		}
	}
	if waitErr != nil {
		return 125, false
	}
	return 0, det.noTest()
}
