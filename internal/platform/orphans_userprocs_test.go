//go:build darwin || linux

package platform

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

// TestCollectUserProcsFailsOnReadError is the review fix F1 invariant: a cwd
// read that fails for a reason other than the process being gone (ESRCH,
// ENOENT) fails the whole listing, so the worktree gate refuses instead of
// removing under a process it could not see. Ignoring the error instead would
// let the listing succeed with a partial view.
func TestCollectUserProcsFailsOnReadError(t *testing.T) {
	entries := []orphanEntry{
		{pid: 4242, identity: "i1", name: "sleep", started: time.Now()},
	}
	out, err := collectUserProcs(entries, func(pid int) (string, error) {
		return "", errors.New("permission denied")
	})
	if err == nil {
		t.Fatalf("out=%v; a cwd read error other than ESRCH/ENOENT must fail the whole listing", out)
	}
	if out != nil {
		t.Fatalf("out=%v; want no listing when the read fails", out)
	}
}

// TestCollectUserProcsSkipsVanishedPids covers the other half of the F1
// rule: a pid whose cwd is gone mid-scan (ESRCH, ENOENT) is left out and does
// not fail the list, while a readable pid is kept.
func TestCollectUserProcsSkipsVanishedPids(t *testing.T) {
	entries := []orphanEntry{
		{pid: 4242, identity: "i1", name: "gone", started: time.Now()},
		{pid: 4243, identity: "i2", name: "alive", started: time.Now()},
	}
	out, err := collectUserProcs(entries, func(pid int) (string, error) {
		switch pid {
		case 4242:
			return "", syscall.ENOENT
		case 4243:
			return "/worktrees/w1", nil
		default:
			return "", errors.New("unexpected pid")
		}
	})
	if err != nil {
		t.Fatalf("a vanished pid must be left out, not fail the list: %v", err)
	}
	if len(out) != 1 || out[0].Pid != 4243 || out[0].Cwd != "/worktrees/w1" {
		t.Fatalf("out=%v; want only the readable pid kept", out)
	}
}

// TestCollectUserProcsMarksUninspectablePids: a process of the user whose cwd
// the kernel will not show (EACCES or EPERM, a non-dumpable process such as
// sshd-session) is kept with CwdHidden instead of failing the list; on a
// Linux host where one always runs, failing would refuse every worktree
// removal (found by the Linux CI runner on PR #629).
func TestCollectUserProcsMarksUninspectablePids(t *testing.T) {
	entries := []orphanEntry{
		{pid: 4242, identity: "i1", name: "agent", started: time.Now()},
		{pid: 4243, identity: "i2", name: "setgid", started: time.Now()},
		{pid: 4244, identity: "i3", name: "alive", started: time.Now()},
	}
	out, err := collectUserProcs(entries, func(pid int) (string, error) {
		switch pid {
		case 4242:
			return "", &os.PathError{Op: "readlink", Path: "/proc/4242/cwd", Err: syscall.EACCES}
		case 4243:
			return "", syscall.EPERM
		case 4244:
			return "/worktrees/w1", nil
		default:
			return "", errors.New("unexpected pid")
		}
	})
	if err != nil {
		t.Fatalf("an uninspectable pid must not fail the list: %v", err)
	}
	if len(out) != 3 {
		t.Fatalf("out=%v; want all three pids", out)
	}
	for _, p := range out[:2] {
		if !p.CwdHidden || p.Cwd != "" {
			t.Fatalf("pid %d: want CwdHidden with an empty cwd, got %+v", p.Pid, p)
		}
	}
	if out[2].CwdHidden || out[2].Cwd != "/worktrees/w1" {
		t.Fatalf("the readable pid must keep its cwd: %+v", out[2])
	}
}

// TestUserProcessCwdsListsLiveNonOrphanProcess is the real F1 proof: a live
// child of this test has a live parent, so it is not an orphan and the orphan
// scan never sees it. UserProcessCwds lists every process of the user, so it
// finds the child with its cwd. If the listing fell back to the orphan filter
// this test would not find the child and would fail.
func TestUserProcessCwdsListsLiveNonOrphanProcess(t *testing.T) {
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	child := exec.Command("sleep", "600")
	child.Dir = dir
	if err := child.Start(); err != nil {
		t.Fatalf("starting the child: %v", err)
	}
	t.Cleanup(func() {
		_ = child.Process.Kill()
		_ = child.Wait()
	})
	// Wait until the child's cwd is readable, so the scan cannot miss it.
	deadline := time.Now().Add(10 * time.Second)
	for {
		cwd, err := ProcCwd(child.Process.Pid)
		if err == nil && cwd == dir {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the child %d cwd never became readable: %v", child.Process.Pid, err)
		}
		time.Sleep(10 * time.Millisecond)
	}
	var found *OrphanProc
	var list []OrphanProc
	deadline = time.Now().Add(10 * time.Second)
	for {
		list, err = UserProcessCwds()
		if err != nil {
			t.Fatalf("UserProcessCwds: %v", err)
		}
		found = nil
		for i := range list {
			if list[i].Pid == child.Process.Pid {
				found = &list[i]
			}
		}
		if found != nil || time.Now().After(deadline) {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if found == nil {
		t.Fatalf("the live child %d is not listed by UserProcessCwds; its parent is this test, so it is not an orphan", child.Process.Pid)
	}
	if found.Cwd != dir {
		t.Fatalf("cwd of %d = %q; want %q", child.Process.Pid, found.Cwd, dir)
	}
	// The same child is an orphan-scan miss: it has a live parent.
	orphanList, err := UserOrphanProcesses()
	if err != nil {
		t.Fatalf("UserOrphanProcesses: %v", err)
	}
	for _, entry := range orphanList {
		if entry.Pid == child.Process.Pid {
			t.Fatalf("the live child %d is unexpectedly listed as an orphan", child.Process.Pid)
		}
	}
}
