//go:build !windows

package main

// The handoff close (SOH-882, PR #917 review F1, class identity-handoff): a
// re-arm can leave the previous supervisor holding the name's lock and its
// identity file while the sidecar already names the new one, so close's
// proof fails for a pid that is simply not the holder yet. Close must not
// conclude "no proven holder" a moment before the holder proves itself: it
// waits, bounded, for the handoff to finish and re-reads the identity, and
// only then signals — or, unproven at the bound, reports the newest named
// supervisor as the leftover it always was, never signalled. The races here
// are the fake core's own: FAKEHC_EXIT_DELAY_MS holds the first supervisor
// past close's reads (tests only, its existing exit-delay knob), the second
// supervisor blocks on the lock until the first exits, and every process
// named is one the test started through the fake core and stops in its
// cleanup. The file is Unix-only: the lock, the group signal and the
// start identity are Unix primitives (SOH-848).

import (
	"encoding/json"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

// waitForGone polls cond until it holds or the bound passes, failing the
// test with what it waited for. The bound covers the reap alone: a process
// close signalled leaves the table at once.
func waitForGone(t *testing.T, what string, bound time.Duration, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(bound)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// stopTestStartedPid signals one pid only while the kernel still knows it:
// every pid passed here names a process the test started through the fake
// core, and a pid already gone is never signalled again.
func stopTestStartedPid(pid int) {
	if pid > 0 && processAlive(pid) {
		_ = syscall.Kill(pid, syscall.SIGKILL)
	}
}

// stopTestStartedGroup signals a pid's whole group while it runs: the fake
// core's supervisors lead a session of their own, so the group signal ends
// the supervisor and its child at once when an assertion failed and the
// handoff is still running.
func stopTestStartedGroup(pid int) {
	if pid > 0 && processAlive(pid) {
		_ = syscall.Kill(-pid, syscall.SIGKILL)
	}
}

// readHandoffIdentity reads the identity file the supervisor leaves under
// its lock, failing the test when it cannot be read (SOH-874's shape).
func readHandoffIdentity(t *testing.T, core, name string) supervisorIdentity {
	t.Helper()
	data, err := os.ReadFile(supervisorIdentityPath(core, name))
	if err != nil {
		t.Fatalf("read the identity file: %v", err)
	}
	var id supervisorIdentity
	if err := json.Unmarshal(data, &id); err != nil {
		t.Fatalf("identity file %q: %v", data, err)
	}
	return id
}

// TestCloseDuringSupervisorHandoff holds the PR #917 review's F1: a close
// during a re-arm handoff must not orphan the new supervisor and its child.
// The first supervisor is held past close's reads and child wait by the
// fake core's exit-delay knob; the re-arm's sidecar already names the
// second supervisor, which blocks on the lock while the first still holds
// it and its identity. Close must wait the handoff out, prove the second
// supervisor and end its group — neither the supervisor nor its child is
// alive when the handoff has run, and nothing is reported as a leftover.
// The mutant that drops the bounded wait (the baseline's single proof)
// signals nothing and fails this test with both processes alive.
func TestCloseDuringSupervisorHandoff(t *testing.T) {
	bin := buildFakehc(t)
	core := t.TempDir()
	log := filepath.Join(t.TempDir(), "fakehc.log")
	name := "wake-ho"
	firstParams := wakeRunParamsRaw(t, name, []string{"/bin/sh", "-c", "echo first"})
	stdin := connectFrame(1, "hello", "") + connectFrame(2, "terminal.run", firstParams)
	if code := runFakehcCoreDelayed(t, bin, log, core, stdin, 5000, "connect", "--json"); code != 0 {
		t.Fatalf("first connect exited %d", code)
	}
	waitFor(t, "the first finished record", func() bool {
		rec, ok := coreRecordOf(core, name)
		return ok && rec.State == "finished"
	})
	firstSup := supervisorSidecarPid(t, core, name)
	if !processAlive(firstSup) {
		t.Fatalf("the first supervisor (pid %d) is gone before the re-arm: the exit-delay knob did not hold it", firstSup)
	}
	// The re-arm: the record turns live again, the sidecar names the second
	// supervisor, which blocks on the lock the first still holds.
	secondParams := wakeRunParamsRaw(t, name, []string{"/bin/sh", "-c", "sleep 30"})
	stdin = connectFrame(1, "hello", "") + connectFrame(2, "terminal.run", secondParams)
	if code := runFakehcCoreDelayed(t, bin, log, core, stdin, 0, "connect", "--json"); code != 0 {
		t.Fatalf("second connect exited %d", code)
	}
	var secondSup int
	waitFor(t, "the sidecar to name the second supervisor", func() bool {
		secondSup = supervisorSidecarPid(t, core, name)
		return secondSup != firstSup
	})
	if !processAlive(secondSup) {
		t.Fatalf("the second supervisor (pid %d) is gone before the close", secondSup)
	}
	// The race state close must wait out: the identity file under the lock
	// still names the previous generation.
	if id := readHandoffIdentity(t, core, name); id.Pid != firstSup {
		t.Fatalf("identity file names pid %d, want the first supervisor %d: the handoff is not in flight", id.Pid, firstSup)
	}
	t.Cleanup(func() {
		// Only the processes this test started through the fake core.
		stopTestStartedGroup(secondSup)
		stopTestStartedPid(secondSup)
		stopTestStartedPid(firstSup)
		if rec, ok := coreRecordOf(core, name); ok {
			stopTestStartedPid(rec.Pid)
		}
	})
	h := &host{hcBin: ""} // the fallback: no fake hc to kill with
	h.trial = &trial{coreDir: core}
	reply := closeViaHandler(t, h)
	t.Logf("close during the handoff: result=%+v", reply.Result)
	// The handoff ran and close ended it: the second supervisor — blocked on
	// the lock until the first exited — is gone, and a child it named before
	// the group signal went down with its group. Close may prove the holder
	// the moment the new identity lands, before the child is named: the
	// record names no child then, and no child stands behind the dead group
	// either way.
	waitForGone(t, "the second supervisor to be gone", 3*time.Second, func() bool {
		return !processAlive(secondSup)
	})
	if rec, ok := coreRecordOf(core, name); ok && rec.Pid > 0 {
		childPid := rec.Pid
		waitForGone(t, "the second child to be gone", 3*time.Second, func() bool {
			return !processAlive(childPid)
		})
	}
	if reply.Result != nil {
		t.Fatalf("close result = %+v, want no leftover over a handoff close waited out", reply.Result)
	}
}

// TestCloseFinishedRecordDuringHandoff holds the F1 class on the finished
// record's branch: a re-arm landing between close's record read and its
// sidecar read — the window the read seam opens — leaves close holding the
// finished record over a sidecar that already names the blocked second
// supervisor, while the first still holds the lock and its identity. The
// same bounded wait must let the handoff finish: the second supervisor is
// proven and signalled once it takes the lock, and is gone when close
// returns. The mutant that drops the wait on this branch signals nothing
// and fails with the second supervisor alive.
func TestCloseFinishedRecordDuringHandoff(t *testing.T) {
	bin := buildFakehc(t)
	core := t.TempDir()
	log := filepath.Join(t.TempDir(), "fakehc.log")
	name := "wake-hf"
	firstParams := wakeRunParamsRaw(t, name, []string{"/bin/sh", "-c", "echo first"})
	stdin := connectFrame(1, "hello", "") + connectFrame(2, "terminal.run", firstParams)
	if code := runFakehcCoreDelayed(t, bin, log, core, stdin, 3000, "connect", "--json"); code != 0 {
		t.Fatalf("first connect exited %d", code)
	}
	waitFor(t, "the first finished record", func() bool {
		rec, ok := coreRecordOf(core, name)
		return ok && rec.State == "finished"
	})
	firstSup := supervisorSidecarPid(t, core, name)
	if !processAlive(firstSup) {
		t.Fatalf("the first supervisor (pid %d) is gone before the close: the exit-delay knob did not hold it", firstSup)
	}
	secondParams := wakeRunParamsRaw(t, name, []string{"/bin/sh", "-c", "sleep 30"})
	// The seam opens the window: close reads the finished record, the re-arm
	// runs between the record read and the sidecar read, and close proceeds
	// over the record it holds with the sidecar's new name.
	hookOriginal := coreRecordsReadHook
	var secondSup int
	coreRecordsReadHook = func() {
		secondStdin := connectFrame(1, "hello", "") + connectFrame(2, "terminal.run", secondParams)
		if code := runFakehcCoreDelayed(t, bin, log, core, secondStdin, 0, "connect", "--json"); code != 0 {
			t.Fatalf("second connect exited %d", code)
		}
		waitFor(t, "the sidecar to name the second supervisor", func() bool {
			secondSup = supervisorSidecarPid(t, core, name)
			return secondSup != firstSup
		})
		if id := readHandoffIdentity(t, core, name); id.Pid != firstSup {
			t.Fatalf("identity file names pid %d, want the first supervisor %d: the handoff is not in flight", id.Pid, firstSup)
		}
	}
	t.Cleanup(func() {
		coreRecordsReadHook = hookOriginal
		// Only the processes this test started through the fake core.
		stopTestStartedGroup(secondSup)
		stopTestStartedPid(secondSup)
		stopTestStartedPid(firstSup)
		if rec, ok := coreRecordOf(core, name); ok {
			stopTestStartedPid(rec.Pid)
		}
	})
	h := &host{hcBin: ""} // the fallback: no fake hc to kill with
	h.trial = &trial{coreDir: core}
	reply := closeViaHandler(t, h)
	t.Logf("close over a finished record during the handoff: result=%+v", reply.Result)
	waitForGone(t, "the second supervisor to be gone", 3*time.Second, func() bool {
		return !processAlive(secondSup)
	})
	// The handoff's child must not outlive its supervisor: when the second
	// generation named it before close's signal, the group signal ended it
	// with its leader (SOH-882). A supervisor killed before naming its
	// child leaves no child to name — the record stays without a pid and
	// nothing stands behind the dead group either way.
	if rec, ok := coreRecordOf(core, name); ok && rec.Pid > 0 {
		childPid := rec.Pid
		waitForGone(t, "the handoff's child to be gone", 3*time.Second, func() bool {
			return !processAlive(childPid)
		})
	}
	if reply.Result != nil {
		t.Fatalf("close result = %+v, want no leftover over a handoff close waited out", reply.Result)
	}
}

// TestCloseFinishedHandoffRewriteSignalsGroup holds the decision SOH-882
// settled for the finished branch's residual, deterministically: the wait
// runs, the handoff finishes underneath it — the lock frees, the new holder
// writes its identity, and the record is rewritten with the child it
// started — and the proven holder's whole group ends, the new generation's
// child included. The stand-ins are the test's own: a group leader stands
// in for the new supervisor, its member for the child the session carries,
// and the test releases and re-takes the lock exactly as the previous
// supervisor's exit frees it. The mutant that restores the single-pid
// signal fails the rewritten case with the member alive; the mutant that
// escalates for every record fails the unchanged case, which keeps the
// baseline's single-pid signal (SOH-853's lingering supervisor).
func TestCloseFinishedHandoffRewriteSignalsGroup(t *testing.T) {
	for _, rewritten := range []bool{false, true} {
		mode := "record_unchanged"
		if rewritten {
			mode = "record_rewritten"
		}
		t.Run(mode, func(t *testing.T) {
			core := t.TempDir()
			terminals := filepath.Join(core, "terminals")
			if err := os.MkdirAll(terminals, 0o700); err != nil {
				t.Fatal(err)
			}
			leader := startForeignGroupLeader(t)
			member := startForeignGroupMember(t, leader)
			// The reap is the liveness proof: a signalled child lingers as an
			// unreaped zombie the kernel's probe still answers for.
			leaderDone := make(chan struct{})
			go func() { _ = leader.Wait(); close(leaderDone) }()
			memberDone := make(chan struct{})
			go func() { _ = member.Wait(); close(memberDone) }()
			// The lock the test holds for the handoff: released mid-wait and
			// re-taken in the new holder's name.
			lock, err := os.OpenFile(filepath.Join(terminals, "wake-hg.sup.lock"), os.O_CREATE|os.O_RDWR, 0o600)
			if err != nil {
				t.Fatal(err)
			}
			if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX); err != nil {
				_ = lock.Close()
				t.Fatalf("take the name's lock: %v", err)
			}
			t.Cleanup(func() {
				_ = syscall.Flock(int(lock.Fd()), syscall.LOCK_UN)
				_ = lock.Close()
			})
			rec, _ := json.Marshal(map[string]any{"name": "wake-hg", "state": "finished", "pid": 0})
			if err := os.WriteFile(filepath.Join(terminals, "wake-hg.json"), rec, 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(terminals, "wake-hg.sup"), []byte(itoa(leader.Process.Pid)), 0o600); err != nil {
				t.Fatal(err)
			}
			// The stale identity: another generation still stands on file, so
			// the branch waits instead of concluding.
			writeSupervisorIdentityAt(t, core, "wake-hg", leader.Process.Pid+1, "stale-identity")
			done := make(chan []leftover, 1)
			go func() {
				done <- signalFinishedSupervisor(core, "wake-hg", leader.Process.Pid)
			}()
			// The wait is polling; let the handoff finish underneath it.
			time.Sleep(200 * time.Millisecond)
			_ = syscall.Flock(int(lock.Fd()), syscall.LOCK_UN)
			if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX); err != nil {
				t.Fatalf("re-take the name's lock for the handoff: %v", err)
			}
			writeSupervisorIdentityAt(t, core, "wake-hg", leader.Process.Pid, runningIdentity(t, leader.Process.Pid))
			if rewritten {
				writeLiveRecordAt(t, core, "wake-hg", member.Process.Pid)
			}
			var left []leftover
			select {
			case left = <-done:
			case <-time.After(10 * time.Second):
				t.Fatal("signalFinishedSupervisor did not return after the handoff")
			}
			if len(left) != 0 {
				t.Fatalf("signalFinishedSupervisor returned %+v, want no leftover over the proven holder", left)
			}
			select {
			case <-leaderDone:
			case <-time.After(3 * time.Second):
				t.Fatalf("the proven handoff supervisor (pid %d) survived", leader.Process.Pid)
			}
			if rewritten {
				select {
				case <-memberDone:
				case <-time.After(3 * time.Second):
					t.Fatalf("the handoff's child (pid %d) outlived its supervisor: the group signal did not end it", member.Process.Pid)
				}
			} else if !foreignStillRunning(t, member, 250*time.Millisecond) {
				t.Fatalf("the single-pid signal ended the member %d without a record rewrite", member.Process.Pid)
			}
		})
	}
}

// TestCloseFinishedHandoffBoundReportsLeftover holds the bound's other end
// on the finished branch: the handoff never finishes — the test itself
// holds the lock (the stand-in for a previous supervisor that stays) and
// the identity file names another generation — so close waits out the bound
// and reports the newest named supervisor as the leftover, signalling
// nothing: an unproven pid is never killed, waiting or not. The mutants
// that suppress the leftover report at the bound or signal the unproven pid
// anyway fail this test.
func TestCloseFinishedHandoffBoundReportsLeftover(t *testing.T) {
	original := killProcess
	var signaled []*os.Process
	killProcess = func(p *os.Process) error {
		signaled = append(signaled, p)
		return nil
	}
	t.Cleanup(func() { killProcess = original })
	stand := startForeignSleeper(t)
	core := t.TempDir()
	if err := os.MkdirAll(filepath.Join(core, "terminals"), 0o700); err != nil {
		t.Fatal(err)
	}
	holdNameLock(t, core, "wake-hb")
	rec, _ := json.Marshal(map[string]any{"name": "wake-hb", "state": "finished", "pid": 0})
	if err := os.WriteFile(filepath.Join(core, "terminals", "wake-hb.json"), rec, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(core, "terminals", "wake-hb.sup"), []byte(itoa(stand.Process.Pid)), 0o600); err != nil {
		t.Fatal(err)
	}
	// The identity file names a generation other than the sidecar's: the
	// handoff shape, with the holder never exiting.
	writeSupervisorIdentityAt(t, core, "wake-hb", stand.Process.Pid+1, "stale-identity")
	h := &host{hcBin: ""}
	h.trial = &trial{coreDir: core}
	reply := closeViaHandler(t, h)
	if len(signaled) != 0 {
		t.Fatalf("close signalled %d process(es) without a proven supervisor, want none", len(signaled))
	}
	if !processAlive(stand.Process.Pid) {
		t.Fatalf("close ended the unproven pid %d at the bound", stand.Process.Pid)
	}
	got, ok := leftoverOf(t, reply, "supervisor")
	if !ok || got.Name != "wake-hb" || got.Pid != stand.Process.Pid {
		t.Fatalf("close result = %+v, want the unproven supervisor %d of wake-hb reported as a leftover", reply.Result, stand.Process.Pid)
	}
}
