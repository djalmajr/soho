//go:build !windows

package main

// The fallback close's identity rule (SOH-864, found in the PR #896 review;
// SOH-874, the PR #904 review follow-up): every signal close's fallback
// sends is bound to a proof of the target's identity — on Unix the start
// identity the supervisor leaves under its lock — and an unproven pid is
// never signalled: its leftover is reported in close's result instead. The
// foreign processes here are the test's own children (a `sleep` each),
// started and stopped by the test; nothing else is signalled. The file is
// Unix-only: the group signals and the supervisor lock are Unix primitives,
// and every test in it already skips on Windows (SOH-848).

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/djalmajr/soho/internal/platform"
)

// startForeignSleeper starts one `sleep 30` the test owns: the stand-in for
// a pid the kernel reused — the record names it, but the process behind it
// now belongs to someone else. The test stops it in its cleanup, whatever
// the assertion did.
func startForeignSleeper(t *testing.T) *exec.Cmd {
	t.Helper()
	cmd := exec.Command("sleep", "30")
	if err := cmd.Start(); err != nil {
		t.Fatalf("start the foreign stand-in: %v", err)
	}
	t.Cleanup(func() {
		// Only the kill: the reaping belongs to foreignStillRunning's Wait,
		// which outlives this cleanup for the process it still blocks on.
		_ = cmd.Process.Kill()
	})
	return cmd
}

// foreignStillRunning reports whether the test's child is still running: the
// test is its parent, so the only proof the child ended is Wait returning —
// a child killed by a wrong signal lingers as an unreaped zombie the
// kernel's liveness probe still answers for, and the probe alone cannot tell
// a survivor from a victim. The bound covers the probe only: a signal close
// sent is synchronous, so a victim is reaped well inside it.
func foreignStillRunning(t *testing.T, cmd *exec.Cmd, bound time.Duration) bool {
	t.Helper()
	done := make(chan struct{})
	go func() {
		_ = cmd.Wait()
		close(done)
	}()
	select {
	case <-done:
		return false
	case <-time.After(bound):
		return true
	}
}

// writeLiveRecordAt writes one live core record of the fake core's shape:
// the name live, the pid the test names, no supervisor and no lock behind it
// (the sidecar and lock files stay absent unless the test writes them).
func writeLiveRecordAt(t *testing.T, core, name string, pid int) {
	t.Helper()
	if err := os.MkdirAll(filepath.Join(core, "terminals"), 0o700); err != nil {
		t.Fatal(err)
	}
	rec, _ := json.Marshal(map[string]any{"name": name, "state": "live", "pid": pid})
	if err := os.WriteFile(filepath.Join(core, "terminals", name+".json"), rec, 0o600); err != nil {
		t.Fatal(err)
	}
}

// closeViaHandler runs close through the production handler and fails the
// test when the reply is not an OK one.
func closeViaHandler(t *testing.T, h *host) *Reply {
	t.Helper()
	reply, err := h.handle(Request{ID: 7, Op: "close", Raw: map[string]json.RawMessage{}})
	if err != nil {
		t.Fatalf("close: %v", err)
	}
	if !reply.OK {
		t.Fatalf("close reply = %+v, want OK", reply)
	}
	return reply
}

// leftoverOf finds the leftover of one role in the close reply's result.
func leftoverOf(t *testing.T, reply *Reply, role string) (leftover, bool) {
	t.Helper()
	result, ok := reply.Result.(map[string]any)
	if !ok {
		return leftover{}, false
	}
	items, _ := result["leftovers"].([]leftover)
	for _, l := range items {
		if l.Role == role {
			return l, true
		}
	}
	return leftover{}, false
}

// TestFallbackCloseLeavesUnprovenPidAlone holds SOH-864's rule on a live
// record whose pid now belongs to a foreign process: the fallback close (no
// fake hc) signals nothing — no proof stands behind the record — the foreign
// process survives, and the leftover is reported in close's result, never
// silently ignored. The mutant that signals without the proof (the old
// bare-pid fallback) ends the foreign `sleep` and fails this test; the
// mutant that stops reporting the leftover empties the result and fails it
// too. Two shapes: no supervisor at all, and a sidecar naming a second
// foreign process — the supervisor pid is gated by the same proof.
func TestFallbackCloseLeavesUnprovenPidAlone(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the identity proof is the supervisor's lock; Windows keeps its baseline until SOH-848")
	}
	for _, mode := range []string{"no_supervisor", "foreign_supervisor"} {
		t.Run(mode, func(t *testing.T) {
			child := startForeignSleeper(t)
			core := t.TempDir()
			writeLiveRecordAt(t, core, "wake-x0", child.Process.Pid)
			var sup *exec.Cmd
			if mode == "foreign_supervisor" {
				sup = startForeignSleeper(t)
				if err := os.WriteFile(filepath.Join(core, "terminals", "wake-x0.sup"), []byte(itoa(sup.Process.Pid)), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			h := &host{hcBin: ""} // the fallback: no fake hc to kill with
			h.trial = &trial{coreDir: core}
			reply := closeViaHandler(t, h)

			// The foreign processes survive: nothing was signalled.
			if !foreignStillRunning(t, child, time.Second) {
				t.Fatalf("close ended the foreign pid %d without a proof", child.Process.Pid)
			}
			if sup != nil && !foreignStillRunning(t, sup, time.Second) {
				t.Fatalf("close ended the foreign supervisor pid %d without a proof", sup.Process.Pid)
			}
			// The leftover is reported, by role and pid.
			got, ok := leftoverOf(t, reply, "child")
			if !ok || got.Name != "wake-x0" || got.Pid != child.Process.Pid {
				t.Fatalf("close result = %+v, want the child %d of wake-x0 reported as a leftover", reply.Result, child.Process.Pid)
			}
			if sup != nil {
				got, ok := leftoverOf(t, reply, "supervisor")
				if !ok || got.Name != "wake-x0" || got.Pid != sup.Process.Pid {
					t.Fatalf("close result = %+v, want the supervisor %d of wake-x0 reported as a leftover", reply.Result, sup.Process.Pid)
				}
			}
			// The report rides the wire, not only the Go value.
			line, err := reply.line()
			if err != nil || !strings.Contains(line, `"leftovers"`) {
				t.Fatalf("close line = %q (err %v), want the leftovers field on the wire", line, err)
			}
		})
	}
}

// TestFallbackCloseStopsProvenChild holds the other direction of SOH-864's
// rule: a live record whose pid is the real child — the fake core's
// supervisor started it and holds its lock — is stopped by the fallback
// close, with nothing left to report. Both supported fallback modes run it:
// no fake hc built, and the fake hc's kill failing. The mutant that never
// signals (even with the proof) leaves the child alive and fails this test.
func TestFallbackCloseStopsProvenChild(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the fake core's child runs /bin/sh; Windows has no such shell here (SOH-848)")
	}
	bin := buildFakehc(t)
	for _, mode := range []string{"no_fakehc", "failing_kill"} {
		t.Run(mode, func(t *testing.T) {
			log := filepath.Join(t.TempDir(), "fakehc.log")
			core := t.TempDir()
			argv := []string{"/bin/sh", "-c", "echo child-ran; sleep 30"}
			stdin := connectFrame(1, "hello", "") + connectFrame(2, "terminal.run", wakeRunParamsRaw(t, "wake-w0", argv))
			if code, _, _ := runFakehcCore(t, bin, log, core, stdin, "connect", "--json"); code != 0 {
				t.Fatalf("connect exited %d", code)
			}
			waitFor(t, "the child's pid", func() bool {
				rec, ok := coreRecordOf(core, "wake-w0")
				return ok && rec.State == "live" && rec.Pid > 0
			})
			rec, _ := coreRecordOf(core, "wake-w0")
			supPid := supervisorSidecarPid(t, core, "wake-w0")
			h := &host{hcBin: bin}
			if mode == "no_fakehc" {
				h.hcBin = ""
			} else {
				// The fake kill fails: a stand-in that refuses every
				// command, so close falls back exactly as it does when the
				// kill errors.
				script := filepath.Join(t.TempDir(), "refusing-hc")
				if err := os.WriteFile(script, []byte("#!/bin/sh\nexit 1\n"), 0o755); err != nil {
					t.Fatal(err)
				}
				h.hcBin = script
			}
			h.trial = &trial{coreDir: core}
			reply := closeViaHandler(t, h)
			if reply.Result != nil {
				t.Fatalf("close result = %+v, want no leftover over a proven live record", reply.Result)
			}
			if processAlive(rec.Pid) || processAlive(supPid) {
				t.Fatalf("close returned with child alive=%v supervisor alive=%v (mode %s)", processAlive(rec.Pid), processAlive(supPid), mode)
			}
		})
	}
}

// TestCloseSupervisorPathUnchanged holds SOH-864's last acceptance: the
// finished record's supervisor path is unchanged — the lingering supervisor
// of a finished record is signalled by its verified identity (the lock it
// holds) and gone when close returns, with no leftover reported. The
// unverified sidecar's negative rule stays pinned by
// TestCloseUnverifiedSupervisorNotSignalled; the unproven sidecar's
// leftover report stays pinned by
// TestCloseReportsUnprovenFinishedSupervisor.
func TestCloseSupervisorPathUnchanged(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the fake core's child runs /bin/sh; Windows has no such shell here (SOH-848)")
	}
	bin := buildFakehc(t)
	log := filepath.Join(t.TempDir(), "fakehc.log")
	core := t.TempDir()
	supPid := startFinishedLingering(t, bin, log, core)
	h := &host{hcBin: ""} // the fallback: no fake hc to kill with
	h.trial = &trial{coreDir: core}
	reply := closeViaHandler(t, h)
	if reply.Result != nil {
		t.Fatalf("close result = %+v, want no leftover over the proven finished supervisor", reply.Result)
	}
	if processAlive(supPid) {
		t.Fatalf("close returned while the finished record's supervisor (pid %d) was alive", supPid)
	}
}

// holdNameLock takes one terminal's supervisor lock for the test process
// and holds it until the test ends: the stand-in for a live supervisor the
// sidecar does not name (SOH-874). The kernel frees the lock when the
// holder exits; closing the file here releases it.
func holdNameLock(t *testing.T, core, name string) {
	t.Helper()
	f, err := os.OpenFile(filepath.Join(core, "terminals", name+".sup.lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		t.Fatalf("open the name's lock: %v", err)
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
		_ = f.Close()
		t.Fatalf("take the name's lock: %v", err)
	}
	t.Cleanup(func() { _ = f.Close() })
}

// startForeignGroupLeader starts one `sleep 30` as the leader of a session
// of its own: the stand-in for the foreign group leader a stale sidecar
// names (SOH-874). The test stops it in its cleanup, whatever the
// assertion did.
func startForeignGroupLeader(t *testing.T) *exec.Cmd {
	t.Helper()
	cmd := exec.Command("sleep", "30")
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		t.Fatalf("start the foreign leader: %v", err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill() })
	return cmd
}

// startForeignGroupMember starts one `sleep 30` in the leader's process
// group — the foreign group's second member, so a group signal has someone
// else to end (SOH-874).
func startForeignGroupMember(t *testing.T, leader *exec.Cmd) *exec.Cmd {
	t.Helper()
	cmd := exec.Command("sleep", "30")
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true, Pgid: leader.Process.Pid}
	if err := cmd.Start(); err != nil {
		t.Fatalf("start the foreign member: %v", err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill() })
	return cmd
}

// writeSupervisorIdentityAt writes the identity file the supervisor writes
// under its lock — the pid and the start identity the proof checks (SOH-
// 874) — the shape the test's stale sidecars carry.
func writeSupervisorIdentityAt(t *testing.T, core, name string, pid int, identity string) {
	t.Helper()
	data, err := json.Marshal(map[string]any{"pid": pid, "identity": identity})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(core, "terminals", name+".supid"), data, 0o600); err != nil {
		t.Fatal(err)
	}
}

// runningIdentity reads the start identity of one running process the test
// started, failing the test when it does not read as running (SOH-874).
func runningIdentity(t *testing.T, pid int) string {
	t.Helper()
	identity, _, live := platform.ProcStartIdentity(pid, platform.EnvFromOS())
	if live != platform.ProcRunning || identity == "" {
		t.Fatalf("pid %d did not read as running (liveness %d)", pid, live)
	}
	return identity
}

// TestFallbackCloseLeavesForeignGroupAlone holds the PR #904 review's F1 on
// the reviewer's own probe: a stale sidecar — the record's supervisor
// sidecar names a foreign process group while a lock the sidecar does not
// prove stands behind the name — must not take the group signal. The test
// holds the name's lock itself (the stand-in for a live supervisor the
// sidecar does not name), then stale-ens the sidecar in four shapes the
// proof has to reject: no identity file at all, a stale identity recorded
// for a process that is gone, an identity of another pid than the sidecar
// names, and a pid that is not a group leader. In every shape close signals
// nothing — the foreign leader and its member survive — and names the
// leftover in its result. The mutants: signalling on the lock alone ends the
// foreign group (no_identity_file fails); dropping the start-identity check
// (stale_identity); dropping the sidecar-to-identity pid binding
// (mismatched_pid).
func TestFallbackCloseLeavesForeignGroupAlone(t *testing.T) {
	for _, mode := range []string{"no_identity_file", "stale_identity", "mismatched_pid", "non_leader"} {
		t.Run(mode, func(t *testing.T) {
			core := t.TempDir()
			terminals := filepath.Join(core, "terminals")
			if err := os.MkdirAll(terminals, 0o700); err != nil {
				t.Fatal(err)
			}
			holdNameLock(t, core, "wake-fg")
			if !supervisorLockHeld(core, "wake-fg") {
				t.Fatalf("the test does not hold the probe lock")
			}
			// The foreign group: the stale sidecar's target — a leader of
			// its own and one member, the test's own children.
			leader := startForeignGroupLeader(t)
			member := startForeignGroupMember(t, leader)
			// The stale sidecar: the record's supervisor sidecar names the
			// foreign leader — the shape the review's probe wrote — over a
			// record with no child of its own.
			writeLiveRecordAt(t, core, "wake-fg", 0)
			target := leader.Process.Pid
			if err := os.WriteFile(filepath.Join(terminals, "wake-fg.sup"), []byte(itoa(target)), 0o600); err != nil {
				t.Fatal(err)
			}
			switch mode {
			case "no_identity_file":
				// Nothing was ever written under the lock: the proof has
				// nothing to bind the sidecar to.
			case "stale_identity":
				writeSupervisorIdentityAt(t, core, "wake-fg", target, goneProcessIdentity(t))
			case "mismatched_pid":
				// The identity file names another pid than the sidecar
				// while carrying the sidecar target's own identity: the
				// proof binds the two pids, not only the identity.
				other := startForeignSleeper(t)
				writeSupervisorIdentityAt(t, core, "wake-fg", other.Process.Pid, runningIdentity(t, leader.Process.Pid))
			case "non_leader":
				// The sidecar and the identity name one process that is
				// not a group leader: the group signal has no proven
				// target (the pgid check).
				x := startForeignSleeper(t)
				target = x.Process.Pid
				if err := os.WriteFile(filepath.Join(terminals, "wake-fg.sup"), []byte(itoa(target)), 0o600); err != nil {
					t.Fatal(err)
				}
				writeSupervisorIdentityAt(t, core, "wake-fg", target, runningIdentity(t, target))
			}
			h := &host{hcBin: ""} // the fallback: no fake hc to kill with
			h.trial = &trial{coreDir: core}
			reply := closeViaHandler(t, h)
			// Nothing foreign was signalled: the group survives whole.
			if !foreignStillRunning(t, leader, 250*time.Millisecond) {
				t.Fatalf("close killed the foreign group leader %d", leader.Process.Pid)
			}
			if !foreignStillRunning(t, member, 250*time.Millisecond) {
				t.Fatalf("close killed the foreign group member %d", member.Process.Pid)
			}
			// The leftover is reported, by role and pid: the sidecar's
			// target, still running. The record names no child (pid 0):
			// no child leftover.
			got, ok := leftoverOf(t, reply, "supervisor")
			if !ok || got.Name != "wake-fg" || got.Pid != target {
				t.Fatalf("close result = %+v, want the supervisor %d of wake-fg reported as a leftover", reply.Result, target)
			}
			if _, ok := leftoverOf(t, reply, "child"); ok {
				t.Fatalf("close result = %+v, want no child leftover over a record without a pid", reply.Result)
			}
			// The report rides the wire, not only the Go value.
			line, err := reply.line()
			if err != nil || !strings.Contains(line, `"leftovers"`) {
				t.Fatalf("close line = %q (err %v), want the leftovers field on the wire", line, err)
			}
		})
	}
}

// goneProcessIdentity returns the start identity of a `sleep 30` the test
// starts, kills and reaps: the identity a stale sidecar still carries after
// its process ended (SOH-874).
func goneProcessIdentity(t *testing.T) string {
	t.Helper()
	cmd := exec.Command("sleep", "30")
	// The unix identity is the start time at one-second resolution: wait
	// for the second to tick over first, so this gone process cannot share
	// the identity of the foreign leader the caller started just before.
	time.Sleep(1100 * time.Millisecond)
	if err := cmd.Start(); err != nil {
		t.Fatalf("start the identity stand-in: %v", err)
	}
	identity := runningIdentity(t, cmd.Process.Pid)
	_ = cmd.Process.Kill()
	_ = cmd.Wait()
	return identity
}

// TestCloseReportsUnprovenFinishedSupervisor holds the PR #904 review's
// follow-up 3: a finished record whose supervisor cannot be proven — the
// sidecar names a live process no lock or identity stands behind — is
// reported in close's result as the record's leftover instead of being
// silently skipped, and is never signalled (the pid may belong to another
// process now). The mutant that skips the unproven supervisor without a
// leftover (the baseline) empties the result and fails this test; the
// mutant that signals without the proof ends the stand-in and fails it too.
func TestCloseReportsUnprovenFinishedSupervisor(t *testing.T) {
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
	rec, _ := json.Marshal(map[string]any{"name": "wake-fin", "state": "finished", "pid": 0})
	if err := os.WriteFile(filepath.Join(core, "terminals", "wake-fin.json"), rec, 0o600); err != nil {
		t.Fatal(err)
	}
	// The sidecar names a live process; no lock and no identity stand
	// behind it.
	if err := os.WriteFile(filepath.Join(core, "terminals", "wake-fin.sup"), []byte(itoa(stand.Process.Pid)), 0o600); err != nil {
		t.Fatal(err)
	}
	h := &host{hcBin: ""}
	h.trial = &trial{coreDir: core}
	reply := closeViaHandler(t, h)
	if len(signaled) != 0 {
		t.Fatalf("close signalled %d process(es) without a proven supervisor, want none", len(signaled))
	}
	if !foreignStillRunning(t, stand, time.Second) {
		t.Fatalf("close ended the unproven pid %d", stand.Process.Pid)
	}
	got, ok := leftoverOf(t, reply, "supervisor")
	if !ok || got.Name != "wake-fin" || got.Pid != stand.Process.Pid {
		t.Fatalf("close result = %+v, want the unproven supervisor %d of wake-fin reported as a leftover", reply.Result, stand.Process.Pid)
	}
}
