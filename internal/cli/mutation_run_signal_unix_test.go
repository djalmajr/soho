//go:build !windows

package cli

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// setHelperProcessGroup starts the signal helper in its own process
// group, so it is not the foreground job and group forwarding is what
// the signal tests exercise.
func setHelperProcessGroup(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
}

// processAlive reports whether pid still exists.
func processAlive(pid int) bool { return syscall.Kill(pid, 0) == nil }

// In the foreground the terminal already gave INT to the child, so
// mutation-run does not send it again. TERM and HUP reach only soho, and it
// sends them on.
func TestMutationRunForegroundDoesNotRepeatInt(t *testing.T) {
	dir := t.TempDir()
	ready, got := filepath.Join(dir, "ready"), filepath.Join(dir, "got")
	script := "trap 'echo int >> \"" + got + "\"' INT; trap 'echo term >> \"" + got + "\"; exit 0' TERM; : > \"" + ready + "\"; while :; do sleep 0.05; done"
	cmd := exec.Command("sh", "-c", script)
	setHelperProcessGroup(cmd)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) })
	for deadline := time.Now().Add(30 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		if _, err := os.Stat(ready); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the child did not start")
		}
	}
	signals := make(chan os.Signal)
	ended := make(chan error, 1)
	go func() { ended <- mutationRunWait(cmd, signals, true) }()
	signals <- syscall.SIGINT
	// Time for a repeated INT to be written before TERM ends the child.
	time.Sleep(500 * time.Millisecond)
	signals <- syscall.SIGTERM
	select {
	case err := <-ended:
		if err != nil {
			t.Fatalf("child ended with %v", err)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("the child did not get TERM")
	}
	data, err := os.ReadFile(got)
	if err != nil || strings.TrimSpace(string(data)) != "term" {
		t.Fatalf("signals of the child = %q (%v), want only term", data, err)
	}
}
