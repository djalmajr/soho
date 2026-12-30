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
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/djalmajr/soho/internal/platform"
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
			// The record first: close reads it as soon as the identity proves
			// the new holder, and a record that comes later is not seen.
			if rewritten {
				writeLiveRecordAt(t, core, "wake-hg", member.Process.Pid)
			}
			writeSupervisorIdentityAt(t, core, "wake-hg", leader.Process.Pid, runningIdentity(t, leader.Process.Pid))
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
			} else {
				// memberDone already owns the only Wait of this process.
				select {
				case <-memberDone:
					t.Fatalf("the single-pid signal ended the member %d without a record rewrite", member.Process.Pid)
				case <-time.After(250 * time.Millisecond):
				}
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

// The PR #928 review's F2 (class false-handoff-wait) probes run below as
// tests, with the obligation they only measured: the bounded handoff wait
// enters only for a handoff a live holder can still finish — the lock held
// and the named holder a process the kernel still reads a start identity
// from — so a zombie (exited, unreaped; kill(pid, 0) answers for it) or a
// stale sidecar with no lock concludes as the baseline does. The bound is
// the reviewer's measurement: 3.04 s baseline (close's own 3 s child-naming
// loop) against 8.05 s when the wait entered on the false shapes; 5 s sits
// between the two and fails the false shape with room to spare under load.

// TestCloseZombieHolderConcludesPromptly holds F2 on the reviewer's zombie
// probe shape: a replacement that exited before writing its identity and
// stays a zombie until its parent reaps it, with no lock behind the name.
// Close concludes promptly, reports the zombie as the leftover and signals
// nothing; the mutant that gates the wait on kill(pid, 0) alone waits the
// full closeHandoffWait and fails the bound.
func TestCloseZombieHolderConcludesPromptly(t *testing.T) {
	zombie := exec.Command("/bin/sh", "-c", "exit 0")
	if err := zombie.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = zombie.Process.Kill()
		_ = zombie.Wait()
	})
	deadline := time.Now().Add(2 * time.Second)
	for {
		_, _, live := platform.ProcStartIdentity(zombie.Process.Pid, platform.EnvFromOS())
		if live == platform.ProcGone {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("child did not become a zombie")
		}
		time.Sleep(10 * time.Millisecond)
	}
	other := startForeignSleeper(t)
	core := t.TempDir()
	writeLiveRecordAt(t, core, "wake-zo", 0)
	if err := os.WriteFile(filepath.Join(core, "terminals", "wake-zo.sup"), []byte(itoa(zombie.Process.Pid)), 0o600); err != nil {
		t.Fatal(err)
	}
	writeSupervisorIdentityAt(t, core, "wake-zo", other.Process.Pid, "stale")
	h := &host{hcBin: ""}
	h.trial = &trial{coreDir: core}
	start := time.Now()
	reply := closeViaHandler(t, h)
	elapsed := time.Since(start)
	t.Logf("zombie holder without a lock: elapsed=%s result=%+v", elapsed, reply.Result)
	if elapsed >= 5*time.Second {
		t.Fatalf("close waited %s for a zombie holder with no lock: the handoff wait entered on a dead holder", elapsed)
	}
	if !foreignStillRunning(t, other, 250*time.Millisecond) {
		t.Fatalf("close ended the unproven pid %d", other.Process.Pid)
	}
	got, ok := leftoverOf(t, reply, "supervisor")
	if !ok || got.Pid != zombie.Process.Pid {
		t.Fatalf("close result = %+v, want the zombie supervisor %d reported as the leftover", reply.Result, zombie.Process.Pid)
	}
}

// TestCloseZombieHolderWithLockConcludesPromptly holds F2's liveness seam
// on its own: the lock IS held (the test stands in for a supervisor that
// stands behind the name) while the named holder is a zombie — the shape a
// re-arm leaves when the generation it named exited before writing its
// identity. The lock alone must not earn the wait: the kernel reads no
// start identity from the zombie, so close concludes promptly. The mutant
// that keeps kill(pid, 0) as the liveness seam (a zombie "runs") waits the
// full closeHandoffWait and fails the bound.
func TestCloseZombieHolderWithLockConcludesPromptly(t *testing.T) {
	zombie := exec.Command("/bin/sh", "-c", "exit 0")
	if err := zombie.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = zombie.Process.Kill()
		_ = zombie.Wait()
	})
	deadline := time.Now().Add(2 * time.Second)
	for {
		_, _, live := platform.ProcStartIdentity(zombie.Process.Pid, platform.EnvFromOS())
		if live == platform.ProcGone {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("child did not become a zombie")
		}
		time.Sleep(10 * time.Millisecond)
	}
	other := startForeignSleeper(t)
	core := t.TempDir()
	writeLiveRecordAt(t, core, "wake-zl", 0)
	if err := os.WriteFile(filepath.Join(core, "terminals", "wake-zl.sup"), []byte(itoa(zombie.Process.Pid)), 0o600); err != nil {
		t.Fatal(err)
	}
	writeSupervisorIdentityAt(t, core, "wake-zl", other.Process.Pid, "stale")
	holdNameLock(t, core, "wake-zl")
	h := &host{hcBin: ""}
	h.trial = &trial{coreDir: core}
	start := time.Now()
	reply := closeViaHandler(t, h)
	elapsed := time.Since(start)
	t.Logf("zombie holder with the lock held: elapsed=%s result=%+v", elapsed, reply.Result)
	if elapsed >= 5*time.Second {
		t.Fatalf("close waited %s for a zombie holder behind a held lock: the wait's liveness seam answers for a zombie", elapsed)
	}
	if !foreignStillRunning(t, other, 250*time.Millisecond) {
		t.Fatalf("close ended the unproven pid %d", other.Process.Pid)
	}
	got, ok := leftoverOf(t, reply, "supervisor")
	if !ok || got.Pid != zombie.Process.Pid {
		t.Fatalf("close result = %+v, want the zombie supervisor %d reported as the leftover", reply.Result, zombie.Process.Pid)
	}
}

// TestCloseStaleSidecarWithoutLockConcludesPromptly holds F2 on the
// reviewer's no-lock probe shape: a stale sidecar — the identity file names
// another generation — with no lock behind the name is not a handoff, and
// the mismatched identity must not make close wait for one. Close
// concludes promptly, the unproven pid survives and is reported as the
// leftover; the mutant that drops the lock condition from the wait's gate
// waits the full closeHandoffWait and fails the bound.
func TestCloseStaleSidecarWithoutLockConcludesPromptly(t *testing.T) {
	target := startForeignSleeper(t)
	other := startForeignSleeper(t)
	core := t.TempDir()
	writeLiveRecordAt(t, core, "wake-sn", 0)
	if err := os.WriteFile(filepath.Join(core, "terminals", "wake-sn.sup"), []byte(itoa(target.Process.Pid)), 0o600); err != nil {
		t.Fatal(err)
	}
	writeSupervisorIdentityAt(t, core, "wake-sn", other.Process.Pid, runningIdentity(t, target.Process.Pid))
	h := &host{hcBin: ""}
	h.trial = &trial{coreDir: core}
	start := time.Now()
	reply := closeViaHandler(t, h)
	elapsed := time.Since(start)
	t.Logf("stale identity without a lock: elapsed=%s result=%+v", elapsed, reply.Result)
	if elapsed >= 5*time.Second {
		t.Fatalf("close waited %s for a stale sidecar with no lock: the handoff wait entered without a held lock", elapsed)
	}
	if !foreignStillRunning(t, target, 250*time.Millisecond) {
		t.Fatalf("close ended the unproven pid %d", target.Process.Pid)
	}
	got, ok := leftoverOf(t, reply, "supervisor")
	if !ok || got.Pid != target.Process.Pid {
		t.Fatalf("close result = %+v, want the unproven supervisor %d reported as the leftover", reply.Result, target.Process.Pid)
	}
}

// finishedHandoffStandIns sets one finished record over a group-leader
// stand-in and its member (SOH-882 review F1's fixture): the test holds the
// name's lock, the sidecar names the leader and the identity file carries
// the leader's true start identity — so close's proof succeeds at once and
// the only window left to exercise is the one between the proof and the
// group signal. The stand-ins are the test's own children, stopped in their
// cleanups whatever the assertion did.
func finishedHandoffStandIns(t *testing.T, name string) (core string, leader, member *exec.Cmd) {
	t.Helper()
	core = t.TempDir()
	if err := os.MkdirAll(filepath.Join(core, "terminals"), 0o700); err != nil {
		t.Fatal(err)
	}
	leader = startForeignGroupLeader(t)
	member = startForeignGroupMember(t, leader)
	holdNameLock(t, core, name)
	rec, _ := json.Marshal(map[string]any{"name": name, "state": "finished", "pid": 0})
	if err := os.WriteFile(filepath.Join(core, "terminals", name+".json"), rec, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(core, "terminals", name+".sup"), []byte(itoa(leader.Process.Pid)), 0o600); err != nil {
		t.Fatal(err)
	}
	writeSupervisorIdentityAt(t, core, name, leader.Process.Pid, runningIdentity(t, leader.Process.Pid))
	return core, leader, member
}

// TestCloseRevalidatesHolderBeforeGroupSignal holds the PR #928 review's F1
// (class pid-reuse-toctou) deterministically through the seam between the
// bounded proof and the group signal: no real pid reuse is needed — the
// test swaps the holder's state inside the window the review traced (proof,
// then recordRewritten's read, then the signal), and the re-check next to
// the signal must withhold the signal. Every shape asserts the obligation in
// both directions: the stand-ins survive and the leftover is reported, and
// close does not stall on a pid it never signalled. The mutant that signals
// right after the proof — the baseline's shape — ends the stand-ins and
// fails every subtest.
func TestCloseRevalidatesHolderBeforeGroupSignal(t *testing.T) {
	t.Run("finished_identity_swap", func(t *testing.T) {
		core, leader, member := finishedHandoffStandIns(t, "wake-rs")
		preGroupSignalHook = func(dir, name string, supPid int) {
			// The window's swap: the identity file now names another
			// generation, and the record is rewritten with the child the new
			// generation started — the group-signal shape.
			writeSupervisorIdentityAt(t, dir, name, supPid+1, "swapped-after-proof")
			writeLiveRecordAt(t, dir, name, member.Process.Pid)
		}
		t.Cleanup(func() { preGroupSignalHook = nil })
		h := &host{hcBin: ""}
		h.trial = &trial{coreDir: core}
		start := time.Now()
		reply := closeViaHandler(t, h)
		elapsed := time.Since(start)
		t.Logf("identity swapped after the proof: elapsed=%s result=%+v", elapsed, reply.Result)
		if elapsed >= 5*time.Second {
			t.Fatalf("close waited %s after withholding the signal: the exit wait ran for a pid it never signalled", elapsed)
		}
		if !foreignStillRunning(t, leader, 250*time.Millisecond) {
			t.Fatalf("close signalled the holder %d after the identity file stopped naming it", leader.Process.Pid)
		}
		if !foreignStillRunning(t, member, 250*time.Millisecond) {
			t.Fatalf("close signalled the holder's group %d after the identity file stopped naming it", member.Process.Pid)
		}
		got, ok := leftoverOf(t, reply, "supervisor")
		if !ok || got.Pid != leader.Process.Pid {
			t.Fatalf("close result = %+v, want the withheld holder %d reported as the leftover", reply.Result, leader.Process.Pid)
		}
	})
	t.Run("finished_holder_gone", func(t *testing.T) {
		core, leader, member := finishedHandoffStandIns(t, "wake-rg")
		preGroupSignalHook = func(dir, name string, supPid int) {
			// The window's other shape: the holder exits between the proof
			// and the signal — the start identity the kernel reads from the
			// pid no longer matches the record (a reused pid reads another
			// one) — and the record is rewritten: the group-signal shape.
			// The poll is the fixture's determinism: the re-check runs when
			// the hook returns, so the holder must read as gone by then,
			// never mid-teardown (a dying process still reads as running).
			_ = leader.Process.Kill()
			deadline := time.Now().Add(2 * time.Second)
			for {
				_, _, live := platform.ProcStartIdentity(leader.Process.Pid, platform.EnvFromOS())
				if live == platform.ProcGone {
					break
				}
				if time.Now().After(deadline) {
					t.Fatal("holder did not read as gone before the re-check")
				}
				time.Sleep(10 * time.Millisecond)
			}
			writeLiveRecordAt(t, dir, name, member.Process.Pid)
		}
		t.Cleanup(func() { preGroupSignalHook = nil })
		h := &host{hcBin: ""}
		h.trial = &trial{coreDir: core}
		start := time.Now()
		reply := closeViaHandler(t, h)
		elapsed := time.Since(start)
		t.Logf("holder gone after the proof: elapsed=%s result=%+v", elapsed, reply.Result)
		if !foreignStillRunning(t, member, 250*time.Millisecond) {
			t.Fatalf("close signalled the group %d of a holder that was gone at signal time", member.Process.Pid)
		}
		if elapsed >= 5*time.Second {
			t.Fatalf("close waited %s after withholding the signal: the exit wait ran for a pid it never signalled", elapsed)
		}
		// The gone holder still answers kill(pid, 0) as an unreaped zombie,
		// so it stays the reported leftover — close reports, never signals.
		got, ok := leftoverOf(t, reply, "supervisor")
		if !ok || got.Pid != leader.Process.Pid {
			t.Fatalf("close result = %+v, want the withheld holder %d reported as the leftover", reply.Result, leader.Process.Pid)
		}
	})
	t.Run("live_identity_swap", func(t *testing.T) {
		core := t.TempDir()
		if err := os.MkdirAll(filepath.Join(core, "terminals"), 0o700); err != nil {
			t.Fatal(err)
		}
		leader := startForeignGroupLeader(t)
		member := startForeignGroupMember(t, leader)
		holdNameLock(t, core, "wake-rl")
		writeLiveRecordAt(t, core, "wake-rl", member.Process.Pid)
		if err := os.WriteFile(filepath.Join(core, "terminals", "wake-rl.sup"), []byte(itoa(leader.Process.Pid)), 0o600); err != nil {
			t.Fatal(err)
		}
		writeSupervisorIdentityAt(t, core, "wake-rl", leader.Process.Pid, runningIdentity(t, leader.Process.Pid))
		preGroupSignalHook = func(dir, name string, supPid int) {
			writeSupervisorIdentityAt(t, dir, name, supPid+1, "swapped-after-proof")
		}
		t.Cleanup(func() { preGroupSignalHook = nil })
		h := &host{hcBin: ""}
		h.trial = &trial{coreDir: core}
		start := time.Now()
		reply := closeViaHandler(t, h)
		elapsed := time.Since(start)
		t.Logf("live record, identity swapped after the proof: elapsed=%s result=%+v", elapsed, reply.Result)
		if elapsed >= 5*time.Second {
			t.Fatalf("close waited %s after withholding the signal: the exit wait ran for a pid it never signalled", elapsed)
		}
		if !foreignStillRunning(t, leader, 250*time.Millisecond) {
			t.Fatalf("close signalled the holder %d of a live record after the identity stopped matching it", leader.Process.Pid)
		}
		if !foreignStillRunning(t, member, 250*time.Millisecond) {
			t.Fatalf("close signalled the live holder's group %d after the identity stopped matching it", member.Process.Pid)
		}
		if got, ok := leftoverOf(t, reply, "supervisor"); !ok || got.Pid != leader.Process.Pid {
			t.Fatalf("close result = %+v, want the withheld supervisor %d reported as the leftover", reply.Result, leader.Process.Pid)
		}
		if got, ok := leftoverOf(t, reply, "child"); !ok || got.Pid != member.Process.Pid {
			t.Fatalf("close result = %+v, want the withheld child %d reported as the leftover", reply.Result, member.Process.Pid)
		}
	})
	t.Run("finished_same_pid_other_identity", func(t *testing.T) {
		core, leader, member := finishedHandoffStandIns(t, "wake-rs-same")
		preGroupSignalHook = func(dir, name string, supPid int) {
			// The file and the kernel now disagree about the start identity
			// while the pid and its group stay the same: only the live-read
			// half can withhold this group signal.
			writeSupervisorIdentityAt(t, dir, name, supPid, "other-start-identity")
			writeLiveRecordAt(t, dir, name, member.Process.Pid)
		}
		t.Cleanup(func() { preGroupSignalHook = nil })
		h := &host{hcBin: ""}
		h.trial = &trial{coreDir: core}
		reply := closeViaHandler(t, h)
		t.Logf("same pid, other start identity: result=%+v", reply.Result)
		if !foreignStillRunning(t, leader, 250*time.Millisecond) {
			t.Fatalf("close signalled the holder %d after its live start identity stopped matching", leader.Process.Pid)
		}
		if !foreignStillRunning(t, member, 250*time.Millisecond) {
			t.Fatalf("close signalled the holder's group %d after its live start identity stopped matching", member.Process.Pid)
		}
		if got, ok := leftoverOf(t, reply, "supervisor"); !ok || got.Pid != leader.Process.Pid {
			t.Fatalf("close result = %+v, want the withheld supervisor %d reported as the leftover", reply.Result, leader.Process.Pid)
		}
	})
	t.Run("live_same_pid_other_identity", func(t *testing.T) {
		core := t.TempDir()
		if err := os.MkdirAll(filepath.Join(core, "terminals"), 0o700); err != nil {
			t.Fatal(err)
		}
		leader := startForeignGroupLeader(t)
		member := startForeignGroupMember(t, leader)
		holdNameLock(t, core, "wake-rl-same")
		writeLiveRecordAt(t, core, "wake-rl-same", member.Process.Pid)
		if err := os.WriteFile(filepath.Join(core, "terminals", "wake-rl-same.sup"), []byte(itoa(leader.Process.Pid)), 0o600); err != nil {
			t.Fatal(err)
		}
		writeSupervisorIdentityAt(t, core, "wake-rl-same", leader.Process.Pid, runningIdentity(t, leader.Process.Pid))
		preGroupSignalHook = func(dir, name string, supPid int) {
			writeSupervisorIdentityAt(t, dir, name, supPid, "other-start-identity")
		}
		t.Cleanup(func() { preGroupSignalHook = nil })
		h := &host{hcBin: ""}
		h.trial = &trial{coreDir: core}
		reply := closeViaHandler(t, h)
		t.Logf("live record, same pid and other start identity: result=%+v", reply.Result)
		if !foreignStillRunning(t, leader, 250*time.Millisecond) {
			t.Fatalf("close signalled the live holder %d after its start identity stopped matching", leader.Process.Pid)
		}
		if !foreignStillRunning(t, member, 250*time.Millisecond) {
			t.Fatalf("close signalled the live holder's group %d after its start identity stopped matching", member.Process.Pid)
		}
		if got, ok := leftoverOf(t, reply, "supervisor"); !ok || got.Pid != leader.Process.Pid {
			t.Fatalf("close result = %+v, want the withheld supervisor %d reported as the leftover", reply.Result, leader.Process.Pid)
		}
		if got, ok := leftoverOf(t, reply, "child"); !ok || got.Pid != member.Process.Pid {
			t.Fatalf("close result = %+v, want the withheld child %d reported as the leftover", reply.Result, member.Process.Pid)
		}
	})
	t.Run("live_pgid_self_move", func(t *testing.T) {
		core := t.TempDir()
		if err := os.MkdirAll(filepath.Join(core, "terminals"), 0o700); err != nil {
			t.Fatal(err)
		}
		leader, move, ack, leaderDone := startClosePgidStandIn(t)
		leaderPid := leader.Process.Pid
		if pgid, err := syscall.Getpgid(leaderPid); err != nil || pgid != leaderPid {
			t.Fatalf("stand-in did not start as its own group leader: pgid=%d err=%v", pgid, err)
		}
		member := startForeignGroupMember(t, leader)
		holdNameLock(t, core, "wake-rl-pgid")
		writeLiveRecordAt(t, core, "wake-rl-pgid", member.Process.Pid)
		if err := os.WriteFile(filepath.Join(core, "terminals", "wake-rl-pgid.sup"), []byte(itoa(leaderPid)), 0o600); err != nil {
			t.Fatal(err)
		}
		writeSupervisorIdentityAt(t, core, "wake-rl-pgid", leaderPid, runningIdentity(t, leaderPid))
		preGroupSignalHook = func(dir, name string, supPid int) {
			if _, err := move.Write([]byte{1}); err != nil {
				t.Fatalf("ask the stand-in to move itself: %v", err)
			}
			if err := ack.SetReadDeadline(time.Now().Add(2 * time.Second)); err != nil {
				t.Fatalf("set the stand-in acknowledgement deadline: %v", err)
			}
			var reply [1]byte
			n, err := ack.Read(reply[:])
			if err != nil || n != 1 || reply[0] != 'M' {
				t.Fatalf("stand-in did not move itself (n=%d err=%v reply=%q)", n, err, reply)
			}
			pgid, err := syscall.Getpgid(supPid)
			if err != nil || pgid == supPid {
				t.Fatalf("stand-in is not outside its original group: pgid=%d supPid=%d err=%v", pgid, supPid, err)
			}
		}
		t.Cleanup(func() { preGroupSignalHook = nil })
		h := &host{hcBin: ""}
		h.trial = &trial{coreDir: core}
		reply := closeViaHandler(t, h)
		t.Logf("holder moved out of its group after the proof: result=%+v", reply.Result)
		if !foreignStillRunning(t, member, 250*time.Millisecond) {
			t.Fatalf("close signalled the original group %d after the holder left it", member.Process.Pid)
		}
		select {
		case <-leaderDone:
			t.Fatalf("close ended the moved holder %d", leaderPid)
		case <-time.After(250 * time.Millisecond):
		}
		if got, ok := leftoverOf(t, reply, "child"); !ok || got.Pid != member.Process.Pid {
			t.Fatalf("close result = %+v, want the original group member %d reported as the leftover", reply.Result, member.Process.Pid)
		}
		if got, ok := leftoverOf(t, reply, "supervisor"); !ok || got.Pid != leaderPid {
			t.Fatalf("close result = %+v, want the moved holder %d reported as the leftover", reply.Result, leaderPid)
		}
	})
}

// startClosePgidStandIn starts the test binary itself as a process-group
// leader. The helper test waits for a byte on fd 3, joins the parent's group
// with setpgid, acknowledges on fd 4, and stays alive until the test cleanup
// kills it. The original group keeps its member, so a wrong group signal has
// an observable victim even after the leader has moved.
func startClosePgidStandIn(t *testing.T) (cmd *exec.Cmd, move *os.File, ack *os.File, done chan struct{}) {
	t.Helper()
	moveR, moveW, err := os.Pipe()
	if err != nil {
		t.Fatalf("create the stand-in move pipe: %v", err)
	}
	ackR, ackW, err := os.Pipe()
	if err != nil {
		_ = moveR.Close()
		_ = moveW.Close()
		t.Fatalf("create the stand-in acknowledgement pipe: %v", err)
	}
	exe, err := os.Executable()
	if err != nil {
		_ = moveR.Close()
		_ = moveW.Close()
		_ = ackR.Close()
		_ = ackW.Close()
		t.Fatalf("resolve the test binary: %v", err)
	}
	cmd = exec.Command(exe, "-test.run=^TestCloseRevalidatePgidStandIn$", "soh882-pgid-standin")
	// The helper is selected by an explicit argument, not by reading or
	// forwarding the parent's environment.
	cmd.Env = []string{}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.ExtraFiles = []*os.File{moveR, ackW}
	if err := cmd.Start(); err != nil {
		_ = moveR.Close()
		_ = moveW.Close()
		_ = ackR.Close()
		_ = ackW.Close()
		t.Fatalf("start the self-moving stand-in: %v", err)
	}
	_ = moveR.Close()
	_ = ackW.Close()
	done = make(chan struct{})
	go func() {
		_ = cmd.Wait()
		close(done)
	}()
	t.Cleanup(func() {
		select {
		case <-done:
			// Wait already reaped this exact child; its pid may have been reused.
		default:
			_ = cmd.Process.Kill()
			select {
			case <-done:
			case <-time.After(2 * time.Second):
				t.Errorf("self-moving stand-in %d did not exit after its cleanup kill", cmd.Process.Pid)
			}
		}
		_ = moveW.Close()
		_ = ackR.Close()
	})
	return cmd, moveW, ackR, done
}

// TestCloseRevalidatePgidStandIn is the child-half of the pgid stand-in.
// Without the marker it is a no-op in the parent's ordinary test run.
func TestCloseRevalidatePgidStandIn(t *testing.T) {
	if len(os.Args) == 0 || os.Args[len(os.Args)-1] != "soh882-pgid-standin" {
		return
	}
	control := os.NewFile(uintptr(3), "soh882-move")
	ack := os.NewFile(uintptr(4), "soh882-ack")
	var b [1]byte
	n, err := control.Read(b[:])
	if err != nil || n != 1 {
		_, _ = ack.Write([]byte("E"))
		return
	}
	parentPGID, err := syscall.Getpgid(os.Getppid())
	if err != nil || parentPGID == os.Getpid() {
		_, _ = ack.Write([]byte("E"))
		return
	}
	if err := syscall.Setpgid(0, parentPGID); err != nil {
		_, _ = ack.Write([]byte("E"))
		return
	}
	if pgid, err := syscall.Getpgid(0); err != nil || pgid != parentPGID {
		_, _ = ack.Write([]byte("E"))
		return
	}
	if _, err := ack.Write([]byte("M")); err != nil {
		return
	}
	for {
		time.Sleep(time.Second)
	}
}
