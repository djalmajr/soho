//go:build !windows

package fakecli

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

func TestLogLockReleasedWhenHolderDies(t *testing.T) {
	if len(os.Args) == 4 && os.Args[2] == "--" {
		unlock, err := lock(os.Args[3])
		if err != nil {
			t.Fatal(err)
		}
		defer unlock()
		fmt.Fprintln(os.Stdout, "locked")
		_, _ = io.Copy(io.Discard, os.Stdin)
		return
	}

	path := filepath.Join(t.TempDir(), "calls.jsonl.lock")
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, executable, "-test.run=^TestLogLockReleasedWhenHolderDies$", "--", path)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	defer stdin.Close()
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if cmd.ProcessState == nil {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
		}
	})
	ready := make([]byte, len("locked\n"))
	if _, err := io.ReadFull(stdout, ready); err != nil || string(ready) != "locked\n" {
		t.Fatalf("holder readiness = %q, %v", ready, err)
	}
	if err := cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	if err := cmd.Wait(); err == nil {
		t.Fatal("holder exited normally after being killed")
	}
	unlock, err := lock(path)
	if err != nil {
		t.Fatalf("acquire lock after holder died: %v", err)
	}
	unlock()
}
