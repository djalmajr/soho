//go:build !windows

package once

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/testutil/testenv"
)

func TestMain(m *testing.M) {
	// Whoever runs the tests may have a terminal: the answer is fixed here,
	// and the tests of the queue prove the real one with a pty.
	terminalForeground = func() bool { return false }
	if len(os.Args) > 2 && os.Args[1] == "--payload-group-helper" {
		os.Exit(runPayload(os.Args[2:], ".", platform.EnvFromOS().List(), os.Stdout, os.Stderr))
	}
	os.Exit(m.Run())
}

func waitFor(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); !ok(); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("timeout: %s", what)
		}
	}
}

// A command that ignores SIGTERM. Under the queue, which signals the group,
// it gets the SIGTERM once and does not outlive the SIGKILL. Without the
// queue, a SIGTERM to soho alone still reaches it, once.
func TestPayloadGroupUnderTheQueue(t *testing.T) {
	for _, tc := range []struct {
		name   string
		env    []string
		slot   bool
		target func(pid int) int
	}{
		{"queue", []string{"SOHO_QUEUE_HELD=1"}, true, func(pid int) int { return -pid }},
		{"alone", nil, false, func(pid int) int { return pid }},
		{"the variable with no slot", []string{"SOHO_QUEUE_HELD=1"}, false, func(pid int) int { return pid }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			terms, pidFile := filepath.Join(dir, "terms"), filepath.Join(dir, "pid")
			script := `trap 'echo term >> "$1"' TERM; echo $$ > "$2.tmp"; mv "$2.tmp" "$2"; while :; do sleep 0.05; done`
			cmd := exec.Command(os.Args[0], "--payload-group-helper", "/bin/sh", "-c", script, "sh", terms, pidFile)
			cmd.Env = append(testenv.CleanEnv(t), tc.env...)
			cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
			// Descriptor 3 is given in each case: the host that runs the
			// tests may have left a file of its own there.
			third, other, err := os.Pipe()
			if err != nil {
				t.Fatal(err)
			}
			defer third.Close()
			defer other.Close()
			if tc.slot {
				if third, err = os.Create(filepath.Join(dir, "slot")); err != nil {
					t.Fatal(err)
				}
				defer third.Close()
			}
			cmd.ExtraFiles = []*os.File{third}
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			done := make(chan struct{})
			go func() { _ = cmd.Wait(); close(done) }()
			waitFor(t, "the command starts", func() bool { _, err := os.Stat(pidFile); return err == nil })
			raw, _ := os.ReadFile(pidFile)
			payload, err := strconv.Atoi(strings.TrimSpace(string(raw)))
			if err != nil || payload <= 1 {
				t.Fatalf("pid=%q err=%v", raw, err)
			}
			t.Cleanup(func() { _ = syscall.Kill(payload, syscall.SIGKILL); _ = cmd.Process.Kill(); <-done })
			if err := syscall.Kill(tc.target(cmd.Process.Pid), syscall.SIGTERM); err != nil {
				t.Fatal(err)
			}
			count := func() int { b, _ := os.ReadFile(terms); return strings.Count(string(b), "term") }
			waitFor(t, "the command gets the SIGTERM", func() bool { return count() > 0 })
			time.Sleep(300 * time.Millisecond)
			if n := count(); n != 1 {
				t.Fatalf("the command got %d SIGTERM, want 1", n)
			}
			if tc.name != "queue" {
				return
			}
			_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
			waitFor(t, "the command ends with the SIGKILL of the group", func() bool { return syscall.Kill(payload, 0) != nil })
		})
	}
}

// What each way passes on to the command. Two equal signals in a row can
// arrive as one, so the rule "the queue already sent it" is proved here.
func TestPayloadGroupForward(t *testing.T) {
	for _, tc := range []struct {
		name  string
		group payloadGroup
		sig   syscall.Signal
		ends  bool
	}{
		{"queue", groupQueue, syscall.SIGTERM, false},
		{"terminal Ctrl-C", groupTerminal, syscall.SIGINT, false},
		{"terminal SIGTERM", groupTerminal, syscall.SIGTERM, true},
		{"terminal SIGHUP", groupTerminal, syscall.SIGHUP, true},
		{"own", groupOwn, syscall.SIGINT, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cmd := exec.Command("/bin/sleep", "20")
			cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			done := make(chan struct{})
			go func() { _ = cmd.Wait(); close(done) }()
			t.Cleanup(func() { _ = cmd.Process.Kill(); <-done })
			tc.group.forward(cmd.Process.Pid, tc.sig)
			wait := 10 * time.Second
			if !tc.ends {
				wait = 300 * time.Millisecond
			}
			ended := false
			select {
			case <-done:
				ended = true
			case <-time.After(wait):
			}
			if ended != tc.ends {
				t.Fatalf("the command ended=%v, want %v", ended, tc.ends)
			}
		})
	}
}
