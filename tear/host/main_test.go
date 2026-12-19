package main

// The host's own tests (SOH-853, SOH-858): close's fallback path over the
// real fake core (the live record's child and supervisor gone when close
// returns, the finished record's supervisor gone by verified identity, an
// unverified pid never signalled) and the roster release act's verdict over
// the handler path with a failing dependency. Every child environment here
// is built through testutil.CleanEnv (the internal/archtest environment
// boundary) by the shared launch helpers.

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"testing"
)

// ---------------------------------------------------------------------------------------------
// Close's fallback path (SOH-853).

// TestCloseFallbackWaitsForWakeChildren holds SOH-853's live-record rule on
// the supported fallback paths — no fake hc built, and the fake hc's kill
// failing: close signals the wake child and its supervisor and then waits,
// bounded, for both to leave the process table, so nothing of the trial
// outlives close. The probe that found the defect recorded both processes
// alive immediately after close on exactly these variants.
func TestCloseFallbackWaitsForWakeChildren(t *testing.T) {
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
				// The fake kill fails: a stand-in for the fake hc that
				// refuses every command, so close falls back to its own
				// signals exactly as it does when the kill errors.
				script := filepath.Join(t.TempDir(), "refusing-hc")
				if err := os.WriteFile(script, []byte("#!/bin/sh\nexit 1\n"), 0o755); err != nil {
					t.Fatal(err)
				}
				h.hcBin = script
			}
			h.trial = &trial{coreDir: core}
			h.closeTrial()
			if processAlive(rec.Pid) || processAlive(supPid) {
				t.Fatalf("close returned with child alive=%v supervisor alive=%v (mode %s)", processAlive(rec.Pid), processAlive(supPid), mode)
			}
		})
	}
}

// TestCloseFinishedRecordSupervisorGone holds SOH-853's finished-record rule
// on the fallback path: a finished record's supervisor may still be exiting,
// and close answers only once it is gone — signalled by its verified
// identity, the lock it holds. The lingering window here is the fake core's
// own (the supervisor held 1.5 s past its finished record).
func TestCloseFinishedRecordSupervisorGone(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the fake core's child runs /bin/sh; Windows has no such shell here (SOH-848)")
	}
	bin := buildFakehc(t)
	log := filepath.Join(t.TempDir(), "fakehc.log")
	core := t.TempDir()
	supPid := startFinishedLingering(t, bin, log, core)
	h := &host{hcBin: ""} // the fallback: no fake hc to kill with
	h.trial = &trial{coreDir: core}
	h.closeTrial()
	if processAlive(supPid) {
		t.Fatalf("close returned while the finished record's supervisor (pid %d) was alive", supPid)
	}
}

// TestCloseUnverifiedSupervisorNotSignalled holds SOH-853's identity rule: a
// finished record whose sidecar names a live process that holds no lock —
// a record written without a verified supervisor — is never signalled. The
// pid may belong to any process by now, so close leaves it and the signal
// seam records nothing.
func TestCloseUnverifiedSupervisorNotSignalled(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the unverified stand-in runs sleep; Windows has no such program here (SOH-848)")
	}
	original := killProcess
	var signaled []*os.Process
	killProcess = func(p *os.Process) error {
		signaled = append(signaled, p)
		return nil
	}
	t.Cleanup(func() { killProcess = original })
	other := exec.Command("sleep", "30")
	if err := other.Start(); err != nil {
		t.Fatalf("start the unverified stand-in: %v", err)
	}
	t.Cleanup(func() {
		_ = other.Process.Kill()
		_ = other.Wait()
	})
	core := t.TempDir()
	if err := os.MkdirAll(filepath.Join(core, "terminals"), 0o700); err != nil {
		t.Fatal(err)
	}
	rec, _ := json.Marshal(map[string]any{"name": "wake-orphan", "state": "finished", "pid": 0})
	if err := os.WriteFile(filepath.Join(core, "terminals", "wake-orphan.json"), rec, 0o600); err != nil {
		t.Fatal(err)
	}
	// The sidecar names a live process; no lock file stands behind it.
	if err := os.WriteFile(filepath.Join(core, "terminals", "wake-orphan.sup"), []byte(itoa(other.Process.Pid)), 0o600); err != nil {
		t.Fatal(err)
	}
	h := &host{hcBin: ""}
	h.trial = &trial{coreDir: core}
	h.closeTrial()
	if len(signaled) != 0 {
		t.Fatalf("close signalled %d process(es) without a verified supervisor, want none", len(signaled))
	}
	if !processAlive(other.Process.Pid) {
		t.Fatalf("close ended the unverified pid %d", other.Process.Pid)
	}
}

// ---------------------------------------------------------------------------------------------
// The roster release act's verdict (SOH-858).

// TestRosterReleaseFailureIsPlainAssertion holds SOH-858: a roster release —
// the handler path the roster trial runs, always in the closing form — that
// exits nonzero is a plain named assertion, never an OK reply: a name nobody
// spawned released, refused or unavailable (exit 4), passes the trial
// vacuously today and must fail it. The product's own working refusal of
// the closing form (exit 3) stays the expected reply — the name stays live,
// nothing recorded — and a successful release (exit 0) records it. The
// suppression mutant (accept any nonzero again) turns the exit-4 reply OK
// and this test fails; the over-strict mutant (refuse exit 3 too) fails the
// refusal case.
func TestRosterReleaseFailureIsPlainAssertion(t *testing.T) {
	for _, tc := range []struct {
		code   int
		assert string // the named assertion the reply must carry ("" = OK)
		record bool   // whether the release is recorded
	}{
		{4, "act-release-failed", false},
		{25, "act-release-failed", false},
		{3, "", false},
		{0, "", true},
	} {
		h := fakeSohoHost(t, tc.code)
		if _, err := h.handle(Request{ID: 1, Op: "open", Raw: map[string]json.RawMessage{
			"test": json.RawMessage(`"roster"`),
		}}); err != nil {
			t.Fatal(err)
		}
		action, _ := json.Marshal(map[string]any{"op": "release", "name": "soh823-w0"})
		reply, _ := h.handle(Request{ID: 2, Op: "act", Raw: map[string]json.RawMessage{
			"node":   json.RawMessage(`"soho"`),
			"action": action,
		}})
		switch {
		case tc.assert != "":
			if reply.OK || reply.Error == nil || reply.Error.Failure == nil || reply.Error.Failure.Name != tc.assert {
				t.Fatalf("release exit %d = %+v, want the %q assertion", tc.code, reply, tc.assert)
			}
			if slices.Contains(h.trial.released, "soh823-w0") {
				t.Fatalf("release exit %d recorded the release, want nothing recorded", tc.code)
			}
		case tc.record:
			if !reply.OK || !slices.Contains(h.trial.released, "soh823-w0") {
				t.Fatalf("exit 0 release = %+v released %v, want OK and the name recorded", reply, h.trial.released)
			}
		default:
			// The product's expected refusal: an OK reply over the state
			// the act left unchanged.
			if !reply.OK {
				t.Fatalf("release exit %d = %+v, want the expected refusal to stay OK", tc.code, reply)
			}
			if slices.Contains(h.trial.released, "soh823-w0") {
				t.Fatalf("the refusal recorded the release: %v", h.trial.released)
			}
		}
		// The settle and the check hold over the roster the act left: the
		// never-spawned name was never rostered, live or released.
		if reply, _ := h.handle(Request{ID: 3, Op: "settle", Raw: map[string]json.RawMessage{"node": json.RawMessage(`"soho"`)}}); !reply.OK {
			t.Fatalf("settle after release exit %d: %+v", tc.code, reply)
		}
		if reply, _ := h.handle(Request{ID: 4, Op: "check", Raw: map[string]json.RawMessage{}}); !reply.OK {
			t.Fatalf("check after release exit %d: %+v", tc.code, reply)
		}
		h.closeTrial()
	}
}
