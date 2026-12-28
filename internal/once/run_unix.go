//go:build !windows

package once

import (
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"strings"
	"syscall"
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
