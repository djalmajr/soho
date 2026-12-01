package wait

// SOH-547: the stable-screen grace sidecars (screen/since) survive into the
// next wait process, so a later wait — foreground or the `wait --wake`
// observer — can report settled-no-report from an observation that predates
// the worker resuming. A settlement is reported only if, at report time, the
// status read still shows the worker not working and the screen hash still
// equals the hash the settlement was observed with. Otherwise the persisted
// grace is discarded (since restarts at now with the current hash) and the
// wait keeps waiting.

import (
	"bytes"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/testutil/fakecli"
)

// staleScreenText is the visible screen the fixture's fake hc reads always
// return, so the probe's stable-screen hash is computable here: the seeded
// marker is the hash a real settling probe would have written.
const staleScreenText = "command output"

func staleSettleMarkerHash() string {
	return strconv.FormatUint(uint64(CksumField(staleScreenText)), 10)
}

// seedStaleSettlement writes the settlement record an earlier wait process
// left behind: the stable-screen marker of the fake screen and a grace clock
// so old that even a 120 s settled_grace has long passed.
func seedStaleSettlement(t *testing.T, f *hcWakeFixture) {
	t.Helper()
	f.ctx.Entries["settled_grace"] = core.ConfigEntry{Value: "120"}
	for name, value := range map[string]string{"screen": staleSettleMarkerHash() + "\n", "since": "1\n"} {
		if err := os.WriteFile(filepath.Join(f.sd, "wait", "worker."+name), []byte(value), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

// settledSinceReset reports whether the grace clock restarted at a fresh
// timestamp (the seed value 1 replaced by a real unix seconds).
func settledSinceReset(t *testing.T, f *hcWakeFixture) bool {
	t.Helper()
	raw, ok := readWaitFile(f.sd, "worker", "since")
	if !ok {
		return false
	}
	since, err := strconv.ParseFloat(strings.TrimSpace(raw), 64)
	return err == nil && since > 1
}

// settledAtMarkerValue is the record waitFor writes when it reports
// settled-no-report: the settlement time and the screen hash it was observed
// with. SOH-547 F1: this marker, not the age of the screen/since pair (which
// every working poll rewrites), is what a duplicate re-dispatch consults.
func settledAtMarkerValue() string {
	return "1700000060 " + staleSettleMarkerHash() + "\n"
}

func seedSettledAtMarker(t *testing.T, f *hcWakeFixture) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(f.sd, "wait", "worker.settled-at"), []byte(settledAtMarkerValue()), 0o600); err != nil {
		t.Fatal(err)
	}
}

func readSettledAtMarker(t *testing.T, f *hcWakeFixture) (string, bool) {
	t.Helper()
	return readWaitFile(f.sd, "worker", "settled-at")
}

// The control the fix must not break: a recorded settlement that still
// stands — the status read still says idle and the screen still hashes to
// the marker — is reported settled-no-report with exit 6, exactly as before.
// SOH-547 F1 adds the record this reporting leaves behind: the settled-at
// marker (settlement time and observed screen hash) that a later duplicate
// re-dispatch consults.
func TestWaitSettlementStillReportsWhenItStandsAtReportTime(t *testing.T) {
	f := newHcWakeFixture(t, "1", "none")
	seedStaleSettlement(t, f)
	f.installHc(t,
		fakecli.Rule{Argv: []string{"get", "worker", "--json"}, Stdout: hcWakeIdle7},
		fakecli.Rule{Argv: []string{"wait", "worker"}, ArgvPrefix: true, Stdout: hcWakeWaitTurn(7)},
	)
	code, out, stderr := f.runWait(t, true, 0)
	if code != 6 || !strings.Contains(out, `"status":"settled-no-report"`) {
		t.Fatalf("code=%d out=%q stderr=%q, want the fresh settled-no-report exit 6", code, out, stderr)
	}
	// The fake clock advances one minute per worker state read; the write
	// follows the probe read and the report-time re-read, so it lands at
	// base+2 minutes beside the hash this settlement was observed with.
	got, ok := readSettledAtMarker(t, f)
	if !ok || got != "1700000120 "+staleSettleMarkerHash() {
		t.Fatalf("settled-at marker=%q ok=%v, want %q", got, ok, "1700000120 "+staleSettleMarkerHash())
	}
	f.assertNoHerdr(t)
}

// installResumedWorker drives the fake hc for the wait that starts after an
// out-of-band continuation resumed the worker: the settle probe reads the
// still-idle state word (call 1, deciding settled from the persisted
// grace), and the report-time re-read sees the worker working (call 2). The
// report then appears while the first wake is in flight, as in the wake
// done test, so the wait that discarded the stale settlement ends done.
func installResumedWorker(t *testing.T, f *hcWakeFixture) {
	t.Helper()
	f.installHc(t,
		fakecli.Rule{Argv: []string{"get", "worker", "--json"}, Call: 1, Stdout: hcWakeIdle7},
		fakecli.Rule{Argv: []string{"get", "worker", "--json"}, Call: 2, Stdout: hcWakeWorking5},
		fakecli.Rule{Argv: []string{"get", "worker", "--json"}, Stdout: hcWakeIdle7},
		fakecli.Rule{Argv: []string{"wait", "worker", "--timeout", "10", "--json"}, Call: 1, WaitFile: f.report, Stdout: hcWakeWaitTurn(7)},
		fakecli.Rule{Argv: []string{"wait", "worker", "--timeout", "10", "--json"}, ArgvPrefix: true, Stdout: hcWakeWaitTurn(7)},
	)
}

// SOH-547 acceptance (foreground wait): a settlement observed by an earlier
// process is not reported at once when the worker has resumed: the
// report-time status read says working, the persisted grace is discarded,
// and the wait keeps waiting and reports done once the report appears.
// SOH-547 F1: the discard branch also removes the settled-at marker, so a
// later duplicate re-dispatch of the resumed worker never refuses.
func TestWaitStaleSettlementRevalidatedAtReportTime(t *testing.T) {
	f := newHcWakeFixture(t, "1", "pointer")
	seedStaleSettlement(t, f)
	seedSettledAtMarker(t, f)
	installResumedWorker(t, f)
	go f.writeReportOnce(t, 1)
	code, out, stderr := f.runWait(t, true, 0)
	if code != 0 || !strings.Contains(out, `"status":"done"`) {
		t.Fatalf("code=%d out=%q stderr=%q, want the wait to discard the stale settlement, keep waiting and report done", code, out, stderr)
	}
	if strings.Contains(out, `"status":"settled-no-report"`) {
		t.Fatalf("the stale settlement was reported: out=%q", out)
	}
	if !settledSinceReset(t, f) {
		t.Fatal("the discarded grace did not reset the since sidecar")
	}
	if _, ok := readSettledAtMarker(t, f); ok {
		t.Fatal("the discard branch left the settled-at marker behind")
	}
	if got := f.getPolls(t); got < 2 {
		t.Fatalf("polls=%d, want the settle probe and the report-time re-read (>=2)", got)
	}
	f.assertNoHerdr(t)
}

// SOH-547 acceptance (the `wait --wake` observer): the observer child runs
// the same waitFor with observe, so the same report-time revalidation keeps
// it waiting instead of delivering a stale settled-no-report wake line.
func TestWaitStaleSettlementRevalidatedAtReportTimeForTheWakeObserver(t *testing.T) {
	f := newHcWakeFixture(t, "1", "pointer")
	seedStaleSettlement(t, f)
	installResumedWorker(t, f)
	go f.writeReportOnce(t, 1)
	code, out, stderr := runObserveWait(t, f)
	if code != 0 || !strings.Contains(out, `"status":"done"`) || !strings.Contains(out, `"observe":true`) {
		t.Fatalf("observer code=%d out=%q stderr=%q, want the observe done line after the revalidation", code, out, stderr)
	}
	if strings.Contains(out, `"status":"settled-no-report"`) {
		t.Fatalf("the observer reported the stale settlement: out=%q", out)
	}
	if !settledSinceReset(t, f) {
		t.Fatal("the discarded grace did not reset the since sidecar")
	}
	f.assertNoHerdr(t)
}

// runObserveWait runs waitFor with observe=true (what the `wait --wake`
// child runs) under the fixture's fake writers and fake clock.
func runObserveWait(t *testing.T, f *hcWakeFixture) (int, string, string) {
	t.Helper()
	var out, errb bytes.Buffer
	oldNow, oldOut, oldErr, oldFriction := platform.Now, platform.Stdout, platform.Stderr, frictionLogFile
	platform.Stdout, platform.Stderr = &out, &errb
	SetFrictionLogFile(filepath.Join(f.base, "friction.log"))
	platform.Now = func() time.Time {
		return time.Unix(1700000000, 0).Add(time.Duration(f.getPolls(t)) * time.Minute)
	}
	t.Cleanup(func() {
		platform.Now, platform.Stdout, platform.Stderr = oldNow, oldOut, oldErr
		SetFrictionLogFile(oldFriction)
	})
	code := waitFor([]string{"worker"}, f.sd, f.ctx, f.env, float64((100*time.Minute)/time.Millisecond), false, true, f.base)
	platform.Stdout, platform.Stderr = oldOut, oldErr
	return code, out.String(), errb.String()
}

// SOH-547 F1 (the discard branch, on its own): the report-time re-read finds
// the worker working, the settlement is discarded, and the settled-at marker
// an earlier wait recorded is removed — here the wait never reaches a done
// report, so only the discard branch can take the marker away.
func TestWaitDiscardedSettlementRemovesTheSettledAtMarker(t *testing.T) {
	f := newHcWakeFixture(t, "1", "none")
	seedStaleSettlement(t, f)
	seedSettledAtMarker(t, f)
	f.installHc(t,
		fakecli.Rule{Argv: []string{"get", "worker", "--json"}, Call: 1, Stdout: hcWakeIdle7},
		fakecli.Rule{Argv: []string{"get", "worker", "--json"}, Stdout: hcWakeWorking5},
		fakecli.Rule{Argv: []string{"wait", "worker"}, ArgvPrefix: true, Stdout: hcWakeWaitTurn(5)},
	)
	code, out, stderr := f.runWait(t, false, 300)
	if code != 9 || strings.Contains(out, `"status":"settled-no-report"`) {
		t.Fatalf("code=%d out=%q stderr=%q, want the discarded settlement to keep waiting to the timeout", code, out, stderr)
	}
	if _, ok := readSettledAtMarker(t, f); ok {
		t.Fatal("the discard branch left the settled-at marker behind")
	}
	if !settledSinceReset(t, f) {
		t.Fatal("the discarded grace did not reset the since sidecar")
	}
	f.assertNoHerdr(t)
}

// SOH-547 F1 (the done branch, on its own): a later report that reaches done
// removes a settled-at marker still on disk, so the duplicate path stops
// refusing a task that did end with a report.
func TestWaitDoneRemovesTheSettledAtMarker(t *testing.T) {
	f := newHcWakeFixture(t, "1", "file")
	seedSettledAtMarker(t, f)
	f.installHc(t,
		fakecli.Rule{Argv: []string{"get", "worker", "--json"}, Stdout: hcWakeIdle7},
		fakecli.Rule{Argv: []string{"wait", "worker"}, ArgvPrefix: true, Stdout: hcWakeWaitTurn(7)},
	)
	code, out, stderr := f.runWait(t, true, 0)
	if code != 0 || !strings.Contains(out, `"status":"done"`) {
		t.Fatalf("code=%d out=%q stderr=%q, want the done report", code, out, stderr)
	}
	if _, ok := readSettledAtMarker(t, f); ok {
		t.Fatal("the done report left the settled-at marker behind")
	}
	f.assertNoHerdr(t)
}

// SOH-547 F1: SettledWithoutReport decides from the recorded settled-at
// marker plus a fresh status read that is not working. The screen/since pair
// alone — which every working poll rewrites — never decides, and a marker
// beside a working (or unreadable) worker never refuses.
func TestSettledWithoutReportRequiresTheMarkerAndAFreshNotWorkingRead(t *testing.T) {
	t.Run("marker present and the fresh read says idle: settled", func(t *testing.T) {
		f := newHcWakeFixture(t, "1", "none")
		seedSettledAtMarker(t, f)
		f.installHc(t, fakecli.Rule{Argv: []string{"get", "worker", "--json"}, Stdout: hcWakeIdle7})
		if !SettledWithoutReport(f.sd, "worker", f.env) {
			t.Fatal("the recorded settlement beside a not-working worker must still refuse the duplicate")
		}
		f.assertNoHerdr(t)
	})
	t.Run("marker present but the fresh read says working: not settled", func(t *testing.T) {
		f := newHcWakeFixture(t, "1", "none")
		seedSettledAtMarker(t, f)
		f.installHc(t, fakecli.Rule{Argv: []string{"get", "worker", "--json"}, Stdout: hcWakeWorking5})
		if SettledWithoutReport(f.sd, "worker", f.env) {
			t.Fatal("a still-working worker must never be refused as settled without a report")
		}
		f.assertNoHerdr(t)
	})
	t.Run("marker present but the state read fails: not settled", func(t *testing.T) {
		f := newHcWakeFixture(t, "1", "none")
		seedSettledAtMarker(t, f)
		f.installHc(t, fakecli.Rule{Argv: []string{"get", "worker", "--json"}, Code: 1, Stderr: "core is unavailable"})
		if SettledWithoutReport(f.sd, "worker", f.env) {
			t.Fatal("an unreadable state must not be decided as not working")
		}
		f.assertNoHerdr(t)
	})
	t.Run("marker present but the record proves no status word: not settled", func(t *testing.T) {
		f := newHcWakeFixture(t, "1", "none")
		seedSettledAtMarker(t, f)
		f.installHc(t, fakecli.Rule{Argv: []string{"get", "worker", "--json"}, Stdout: `{"address":"t7","name":"worker","state":"live"}`})
		if SettledWithoutReport(f.sd, "worker", f.env) {
			t.Fatal("an unknown state must not be decided as not working")
		}
		f.assertNoHerdr(t)
	})
	t.Run("marker present and the worker is gone: settled", func(t *testing.T) {
		f := newHcWakeFixture(t, "1", "none")
		seedSettledAtMarker(t, f)
		f.installHc(t, fakecli.Rule{Argv: []string{"get", "worker", "--json"}, Stdout: `{"address":"t7","name":"worker","state":"finished"}`})
		if !SettledWithoutReport(f.sd, "worker", f.env) {
			t.Fatal("a gone worker is a definite not-working read and keeps the recorded settlement")
		}
		f.assertNoHerdr(t)
	})
	t.Run("no marker, only the aged pair a working poll wrote: not settled", func(t *testing.T) {
		f := newHcWakeFixture(t, "1", "none")
		seedStaleSettlement(t, f)
		f.installHc(t, fakecli.Rule{Argv: []string{"get", "worker", "--json"}, Stdout: hcWakeIdle7})
		if SettledWithoutReport(f.sd, "worker", f.env) {
			t.Fatal("the age of the screen/since pair alone must never decide a settlement")
		}
		f.assertNoHerdr(t)
	})
	t.Run("malformed marker: not settled", func(t *testing.T) {
		f := newHcWakeFixture(t, "1", "none")
		f.installHc(t, fakecli.Rule{Argv: []string{"get", "worker", "--json"}, Stdout: hcWakeIdle7})
		for _, value := range []string{"not a marker\n", "1700000060\n", "\n"} {
			if err := os.WriteFile(filepath.Join(f.sd, "wait", "worker.settled-at"), []byte(value), 0o600); err != nil {
				t.Fatal(err)
			}
			if SettledWithoutReport(f.sd, "worker", f.env) {
				t.Fatalf("marker %q must not decide a settlement", value)
			}
		}
		f.assertNoHerdr(t)
	})
}
