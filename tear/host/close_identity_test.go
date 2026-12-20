package main

// The fallback close's identity rule (SOH-864, found in the PR #896 review):
// every signal close's fallback sends is bound to a proof of the target's
// identity — on Unix the supervisor's lock — and an unproven pid is never
// signalled: its leftover is reported in close's result instead. The foreign
// processes here are the test's own children (a `sleep` each), started and
// stopped by the test; nothing else is signalled.

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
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
// TestCloseUnverifiedSupervisorNotSignalled.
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
