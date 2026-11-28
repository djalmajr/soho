//go:build (darwin && !ios) || (linux && !android)

package workerexit

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

// TestReadLegacyGroupSnapshotRealKernel checks the production parser against
// the real kernel snapshot, with only numeric IDs and state retained. The
// test process need not be a group leader: only its exact PID and group are
// compared.
func TestReadLegacyGroupSnapshotRealKernel(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	rows, err := readLegacyGroupSnapshot(ctx)
	if err != nil {
		t.Fatalf("real snapshot failed: %v", err)
	}
	self := os.Getpid()
	group := syscall.Getpgrp()
	found := false
	for _, row := range rows {
		if row.pid != self {
			continue
		}
		if row.pgid != group {
			t.Fatalf("snapshot group for the test process does not match the kernel")
		}
		if legacyGroupStateOf(row.state) != legacyStateLive {
			t.Fatalf("test process did not read as live")
		}
		found = true
	}
	if !found {
		t.Fatal("real snapshot omitted the test process")
	}
}

// TestLegacyGroupSnapshotIgnoresPATHPsDecoy proves the observer uses the
// trusted absolute /bin/ps with a fixed environment: a working ps decoy on
// the worker's PATH, plus hostile library variables, cannot forge a read.
func TestLegacyGroupSnapshotIgnoresPATHPsDecoy(t *testing.T) {
	goExe, err := exec.LookPath("go")
	if err != nil {
		t.Skip("go toolchain is not on PATH; the ps decoy cannot be built")
	}
	dir := t.TempDir()
	canary := filepath.Join(dir, "decoy-ran")
	source := filepath.Join(dir, "decoy.go")
	program := "package main\nimport \"os\"\nfunc main(){ _ = os.WriteFile(os.Getenv(\"DECOY_CANARY\"), []byte(\"ran\"), 0o600) }\n"
	if err := os.WriteFile(source, []byte(program), 0o600); err != nil {
		t.Fatalf("writing decoy source: %v", err)
	}
	decoy := filepath.Join(dir, "ps")
	build := exec.Command(goExe, "build", "-o", decoy, source)
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("building decoy: %v (%s)", err, out)
	}
	// Prove the decoy really works when invoked, then clear its mark.
	verify := exec.Command(decoy)
	verify.Env = []string{"DECOY_CANARY=" + canary}
	if err := verify.Run(); err != nil {
		t.Fatalf("running the decoy directly: %v", err)
	}
	if _, err := os.Lstat(canary); err != nil {
		t.Fatalf("decoy did not write its canary: %v", err)
	}
	if err := os.Remove(canary); err != nil {
		t.Fatalf("clearing the decoy canary: %v", err)
	}

	t.Setenv("PATH", dir)
	t.Setenv("DECOY_CANARY", canary)
	t.Setenv("LD_PRELOAD", decoy)
	t.Setenv("DYLD_INSERT_LIBRARIES", decoy)

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	rows, err := readLegacyGroupSnapshot(ctx)
	if err != nil {
		t.Fatalf("real snapshot under a PATH decoy failed: %v", err)
	}
	if _, err := os.Lstat(canary); err == nil {
		t.Fatal("the observer invoked the PATH ps decoy")
	}
	if len(rows) == 0 {
		t.Fatal("the observer returned an empty snapshot")
	}
}

// TestWaitLegacyGroupRealOwnedChildren starts two children this test owns:
// a group-leader supervisor and a short-lived witness that joins the same
// group without a PTY or a real assistant CLI. No process outside the test is
// signalled. The wait must observe the witness, stay live on the leader, and
// return only after the witness departs.
func TestWaitLegacyGroupRealOwnedChildren(t *testing.T) {
	supervisor := exec.Command("/bin/sleep", "5")
	supervisor.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := supervisor.Start(); err != nil {
		t.Fatalf("starting the owned supervisor: %v", err)
	}
	t.Cleanup(func() {
		_ = supervisor.Process.Kill()
		_ = supervisor.Wait()
	})
	withLegacySupervisorPID(t, supervisor.Process.Pid)

	witness := exec.Command("/bin/sleep", "1")
	witness.SysProcAttr = &syscall.SysProcAttr{Setpgid: true, Pgid: supervisor.Process.Pid}
	if err := witness.Start(); err != nil {
		t.Fatalf("starting the owned witness: %v", err)
	}
	t.Cleanup(func() { _ = witness.Wait() })

	rowsCtx, cancelRows := context.WithTimeout(context.Background(), 2*time.Second)
	rows, err := readLegacyGroupSnapshot(rowsCtx)
	cancelRows()
	if err != nil {
		t.Fatalf("snapshot before the wait failed: %v", err)
	}
	witnessSeen := false
	for _, row := range rows {
		if row.pid != witness.Process.Pid || row.pgid != supervisor.Process.Pid {
			continue
		}
		witnessSeen = legacyGroupStateOf(row.state) == legacyStateLive
	}
	if !witnessSeen {
		t.Fatal("the owned witness did not join the supervisor's foreground group")
	}

	started := time.Now()
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	if err := waitLegacyForegroundGroupDrained(ctx, 10*time.Millisecond); err != nil {
		t.Fatalf("owned group did not drain: %v", err)
	}
	if elapsed := time.Since(started); elapsed < 500*time.Millisecond {
		t.Fatalf("returned after %s, before the live witness departed", elapsed)
	}
}
