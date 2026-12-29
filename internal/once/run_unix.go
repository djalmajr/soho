//go:build !windows

package once

import (
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"strings"
	"sync/atomic"
	"syscall"
	"time"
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

// runPayload starts argv[0] directly (no shell) in cwd with the given
// environment, stdin inherited and stdout/stderr on the caller's streams.
// It returns the payload's exit code, 128+signal when killed and 125 when
// it cannot start. Signals to soho are forwarded to the child's group.
func runPayload(argv []string, cwd string, envList []string, stdout, stderr io.Writer) int {
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Dir = cwd
	cmd.Env = envList
	cmd.Stdin = os.Stdin
	cmd.Stdout = stdout
	cmd.Stderr = stderr
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	sigCh := make(chan os.Signal, 4)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP)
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
				if sig, ok := s.(syscall.Signal); ok && pid > 1 {
					_ = syscall.Kill(-pid, sig)
				}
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
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	sigCh := make(chan os.Signal, 4)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP)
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
				if sig, ok := s.(syscall.Signal); ok && pid > 1 {
					_ = syscall.Kill(-pid, sig)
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
