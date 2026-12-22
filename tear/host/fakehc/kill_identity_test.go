package main

// The fake core's kill identity rule (SOH-874, the PR #904 review
// follow-up): hc kill signals the recorded child only after an identity
// check — the process start identity the supervisor recorded beside the
// pid — and a pid the kernel reused is never signalled. The stand-ins are
// the test's own children (a `sleep` each), started and stopped by the
// test; nothing else is signalled. Windows skips both (no `sleep` there;
// SOH-848).

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/djalmajr/soho/internal/platform"
)

// buildFakehcForKill builds the fake core binary the kill runs through.
func buildFakehcForKill(t *testing.T) string {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "fakehc")
	cmd := exec.Command("go", "build", "-o", bin, ".")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("go build fakehc: %v\n%s", out, err)
	}
	return bin
}

// writeLiveRecord writes one live core record of the fake's shape: the name
// live, the pid the test names, the start identity beside it (an empty
// identity omits the field — the shape a record without one has).
func writeLiveRecord(t *testing.T, core, name string, pid int, startID string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Join(core, "terminals"), 0o700); err != nil {
		t.Fatal(err)
	}
	rec := map[string]any{"name": name, "state": "live", "pid": pid}
	if startID != "" {
		rec["startid"] = startID
	}
	data, err := json.Marshal(rec)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(core, "terminals", name+".json"), data, 0o600); err != nil {
		t.Fatal(err)
	}
}

// startStand starts one `sleep 30` the test owns; the done channel closes
// when the child ends — Wait returning is the only proof a test's child
// ended, a zombie still answering the kernel's liveness probe. The cleanup
// stops it whatever the assertion did.
func startStand(t *testing.T) (cmd *exec.Cmd, done chan struct{}) {
	t.Helper()
	cmd = exec.Command("sleep", "30")
	if err := cmd.Start(); err != nil {
		t.Fatalf("start the stand-in: %v", err)
	}
	done = make(chan struct{})
	go func() { _ = cmd.Wait(); close(done) }()
	t.Cleanup(func() {
		select {
		case <-done:
			return
		default:
		}
		_ = cmd.Process.Kill()
		<-done
	})
	return cmd, done
}

// runningIdentity reads the start identity of one running process the test
// started, failing the test when it does not read as running.
func runningIdentity(t *testing.T, pid int) string {
	t.Helper()
	identity, _, live := platform.ProcStartIdentity(pid, platform.EnvFromOS())
	if live != platform.ProcRunning || identity == "" {
		t.Fatalf("pid %d did not read as running (liveness %d)", pid, live)
	}
	return identity
}

// TestFakehcKillLeavesReusedPidAlone holds the identity rule in the negative
// direction: the record names a pid whose recorded start identity belongs to
// a process that is gone — the kernel reused the pid — and hc kill must not
// signal the process standing there now. The mutant that drops the identity
// check (the baseline bare-pid kill) ends the stand-in and fails this test.
func TestFakehcKillLeavesReusedPidAlone(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the stand-in runs sleep; Windows has no such program here")
	}
	bin := buildFakehcForKill(t)
	core := t.TempDir()
	// The identity of a process that is gone: what the record still names
	// after the kernel reused its pid.
	original := exec.Command("sleep", "30")
	if err := original.Start(); err != nil {
		t.Fatalf("start the original: %v", err)
	}
	recorded := runningIdentity(t, original.Process.Pid)
	_ = original.Process.Kill()
	_ = original.Wait()
	// The unix identity is the start time at one-second resolution: let the
	// second tick over so the stand-in cannot carry the same identity.
	time.Sleep(1100 * time.Millisecond)
	// The process standing at the record's pid now: a foreign one.
	stand, standDone := startStand(t)
	writeLiveRecord(t, core, "wake-k", stand.Process.Pid, recorded)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin, "kill", "wake-k", "--json")
	cmd.Env = []string{"FAKECORE_DIR=" + core, "PATH=/usr/bin:/bin"}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		t.Fatalf("start the fake kill: %v", err)
	}
	// The signal decision happens at once — the record names a pid — so a
	// bounded window settles it; the rest of the run is the supervisor wait
	// the record alone would hold open, ended by the context.
	select {
	case <-standDone:
		t.Fatalf("kill signalled the reused pid %d without a proven identity", stand.Process.Pid)
	case <-time.After(1500 * time.Millisecond):
	}
	cancel()
	_ = cmd.Wait()
}

// TestFakehcKillSignalsProvenChild holds the identity rule in the positive
// direction — the control the negative needs: the record's pid and the start
// identity name the process that runs, so hc kill signals it and answers 0
// once the record is finished. The mutant that never signals (even with the
// proof) leaves the stand-in alive and fails this test.
func TestFakehcKillSignalsProvenChild(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the stand-in runs sleep; Windows has no such program here")
	}
	bin := buildFakehcForKill(t)
	core := t.TempDir()
	child, childDone := startStand(t)
	writeLiveRecord(t, core, "wake-k", child.Process.Pid, runningIdentity(t, child.Process.Pid))
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin, "kill", "wake-k", "--json")
	cmd.Env = []string{"FAKECORE_DIR=" + core, "PATH=/usr/bin:/bin"}
	var stdout bytes.Buffer
	cmd.Stdout = &stdout
	if err := cmd.Start(); err != nil {
		t.Fatalf("start the fake kill: %v", err)
	}
	select {
	case <-childDone:
	case <-time.After(5 * time.Second):
		t.Fatalf("kill did not signal the proven child %d", child.Process.Pid)
	}
	// The supervisor's own end markers stand in for what the real
	// supervisor writes when the program ends: the record finished and the
	// note down — so the kill answers 0 over them.
	rec, _ := json.Marshal(map[string]any{"name": "wake-k", "state": "finished", "pid": child.Process.Pid})
	if err := os.WriteFile(filepath.Join(core, "terminals", "wake-k.json"), rec, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(core, "notes"), 0o700); err != nil {
		t.Fatal(err)
	}
	note, _ := json.Marshal(map[string]any{"terminal": "wake-k", "exit": 0})
	if err := os.WriteFile(filepath.Join(core, "notes", "wake-k.note"), note, 0o600); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("kill over the finished record: %v (stdout %q)", err, stdout.String())
		}
		if !strings.Contains(stdout.String(), `"state":"finished"`) {
			t.Fatalf("kill stdout = %q, want the finished record", stdout.String())
		}
	case <-time.After(10 * time.Second):
		t.Fatalf("kill did not answer over the finished record")
	}
}
