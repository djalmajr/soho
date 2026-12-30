// The verify model's Go tests (SOH-998 stage 3): each invariant fails on a
// snapshot that breaks it and holds on the one next to it, and the actions run
// through the handler over the real soho and the fake core.
package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/djalmajr/soho/internal/core"
)

func wantVerify(t *testing.T, want string, snap verifySnap, events ...verifyEvent) {
	t.Helper()
	if name, message, _, _ := checkVerify(&snap, events); name != want || (name != "") != (message != "") {
		t.Fatalf("checkVerify = %q (%s), want %q", name, message, want)
	}
}

func TestVerifyFailedNeverAccepted(t *testing.T) {
	for how, want := range map[string]string{"passed": "", "failed": "failed-never-accepted", "running": "failed-never-accepted", "did not run": "failed-never-accepted"} {
		wantVerify(t, want, verifySnap{}, verifyEvent{Accept: true, Ended: []string{"passed", how}})
		wantVerify(t, "", verifySnap{}, verifyEvent{Accept: true, Exit: hardVerifyExit, Ended: []string{how}})
	}
}

func TestVerifyOneRunPerReport(t *testing.T) {
	wantVerify(t, "", verifySnap{Lines: []verifySnapLine{{Line: 1, Base: 2, Runs: 4, Allowed: 4}}})
	wantVerify(t, "one-run-per-report", verifySnap{Lines: []verifySnapLine{{Line: 1, Base: 2, Runs: 4, Allowed: 3}}})
}

func TestVerifyNoOldResult(t *testing.T) {
	for _, tc := range []struct {
		name, want string
		line       verifySnapLine
	}{
		{"no_result_yet", "", verifySnapLine{Base: 2, Runs: 2, Allowed: 3}},
		{"run_after_the_change", "", verifySnapLine{Base: 2, Runs: 3, Allowed: 3, Answered: true, Result: 3}},
		{"run_before_the_change", "no-old-result", verifySnapLine{Base: 2, Runs: 2, Allowed: 3, Answered: true, Result: 2}},
		{"no_run_at_all", "no-old-result", verifySnapLine{Allowed: 1, Answered: true}},
	} {
		t.Run(tc.name, func(t *testing.T) { wantVerify(t, tc.want, verifySnap{Lines: []verifySnapLine{tc.line}}) })
	}
}

func TestVerifyWaitsAgree(t *testing.T) {
	wantVerify(t, "", verifySnap{}, verifyEvent{Pair: true, First: "exit 0 done", Second: "exit 0 done"})
	wantVerify(t, "waits-agree", verifySnap{}, verifyEvent{Pair: true, First: "exit 0 done", Second: "exit 16 done, line 1 failed"})
}

func TestVerifyNothingStays(t *testing.T) {
	wantVerify(t, "", verifySnap{Shut: 1, Alive: 1})
	wantVerify(t, "nothing-stays", verifySnap{Alive: 1})
	wantVerify(t, "nothing-stays", verifySnap{Shut: 1, Alive: 1, Locks: 1})
}

func TestVerifyExitsFollowTheLines(t *testing.T) {
	wantVerify(t, "", verifySnap{}, verifyEvent{Op: "wait", Exit: hardVerifyExit, Want: hardVerifyExit})
	wantVerify(t, "act-wait-exit", verifySnap{}, verifyEvent{Op: "wait", Exit: 0, Want: hardVerifyExit})
}

// Beside an accept that closed the worker, a wait may end only in the known ways.
func TestVerifyGoneIsNarrow(t *testing.T) {
	for _, tc := range []struct {
		code int
		out  string
		want bool
	}{
		{3, "", true}, {6, "", true}, {0, "", false}, {1, "", false},
		{16, `{"reason":"worktree  does not exist","status":"not-run"}`, false},
		{16, `{"reason":"exit 3","status":"failed"}`, false},
	} {
		if got := verifyGone(tc.code, tc.out); got != tc.want {
			t.Errorf("exit %d with %q: %v, want %v", tc.code, tc.out, got, tc.want)
		}
	}
}

func TestVerifyShownNamesTheLines(t *testing.T) {
	got := verifyShown(&copiesCommand{code: 16, out: "noise\n" + `{"agent":"` + verifyWorker + `","status":"done","hard_failed":[{"line":9,"command":"verifyline ../lines/2","status":"failed","reason":"exit 3, expected 0"}]}` + "\n"})
	if want := "exit 16 done, line 2 failed"; got != want {
		t.Fatalf("verifyShown = %q, want %q", got, want)
	}
}

func TestVerifyOpenRefusesAnotherBug(t *testing.T) {
	h := &host{tmp: t.TempDir()}
	reply, _ := h.handle(Request{ID: 1, Op: "open", Raw: map[string]json.RawMessage{
		"test": json.RawMessage(`"verify"`), "bug": json.RawMessage(`"lost-row"`),
	}})
	if reply.OK || h.trial != nil {
		t.Fatalf("open = %+v, want the other test's bug refused", reply)
	}
}

// verifyDriver runs verify actions through the handler, as tear does.
type verifyDriver struct{ *comebackDriver }

// step acts and returns the invariant the check then names.
func (d verifyDriver) step(a verifyAction) string {
	d.t.Helper()
	action, _ := json.Marshal(a)
	if reply := d.handle("act", map[string]json.RawMessage{"node": json.RawMessage(`"soho"`), "action": action}); !reply.OK {
		d.t.Fatalf("%s = %+v", action, reply.Error)
	}
	if look := d.handle("settle", nil); !look.OK {
		d.t.Fatalf("settle after %s = %+v", action, look.Error)
	}
	if check := d.handle("check", nil); !check.OK {
		return check.Error.Failure.Name + ": " + check.Error.Message
	}
	return ""
}

func (d verifyDriver) clean(actions ...verifyAction) {
	d.t.Helper()
	for _, a := range actions {
		if broken := d.step(a); broken != "" {
			d.t.Fatalf("%+v broke %s", a, broken)
		}
	}
}

// wantRuns compares how many times each line ran in the whole trial.
func (d verifyDriver) wantRuns(want ...int) {
	d.t.Helper()
	if got, err := d.h.trial.verifyCounts(); err != nil || !slices.Equal(got, want) {
		d.t.Fatalf("the lines ran %v times (%v), want %v", got, err, want)
	}
}

// TestVerifyOverTheRealSoho drives fixed orders through the handler, with soho
// and the fake core built from this tree.
func TestVerifyOverTheRealSoho(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the Tear host runs on macOS and Linux only; no Windows job drives it")
	}
	root, err := repoRoot()
	if err != nil {
		t.Fatal(err)
	}
	h := &host{root: root, tmp: t.TempDir()}
	if err := h.build(); err != nil {
		t.Fatal(err)
	}
	previous := theHost
	theHost = h
	t.Cleanup(func() { theHost = previous })
	op := func(name string) verifyAction { return verifyAction{Op: name} }
	set := func(line int, pass bool) verifyAction { return verifyAction{Op: "set", Line: line, Pass: pass} }
	kill := func(line int, signal string, later bool) verifyAction {
		return verifyAction{Op: "kill", Line: line, Signal: signal, Later: later}
	}
	pair := func(name string) verifyAction { return verifyAction{Op: name, With: "wait"} }
	changed := func(name string) verifyAction { return verifyAction{Op: name, Line: 1, Change: true} }
	open := func(t *testing.T, bug string, lines int) verifyDriver {
		d := verifyDriver{openTrialOf(t, &host{tmp: h.tmp, hcBin: h.hcBin}, verifyTestID, bug)}
		d.clean(op("spawn"), verifyAction{Op: "dispatch", Lines: lines}, op("report"))
		return d
	}
	openWorktree := func(t *testing.T, lines int) verifyDriver {
		d := verifyDriver{openTrialOf(t, &host{tmp: h.tmp, hcBin: h.hcBin}, verifyTestID, "")}
		d.clean(op("spawn"), verifyAction{Op: "dispatch", Lines: lines, Worktree: true}, op("report"))
		return d
	}
	t.Run("orders", func(t *testing.T) {
		t.Run("a_result_lasts_until_the_report_changes", func(t *testing.T) {
			t.Parallel()
			d := open(t, "", 2)
			d.clean(op("wait"), set(1, false), op("wait"), pair("wait"))
			d.wantRuns(1, 1)
			d.clean(op("change"), op("wait"), op("accept"))
			d.wantRuns(2, 2)
			if !d.h.trial.verify.rostered {
				t.Fatal("accept closed a worker whose line failed")
			}
			d.clean(set(1, true), op("change"), op("accept"))
			d.wantRuns(3, 3)
			if d.h.trial.verify.rostered {
				t.Fatal("accept left the worker of a report that passed")
			}
		})
		for _, signal := range []string{"TERM", "KILL"} {
			t.Run("a_wait_killed_by_"+signal, func(t *testing.T) {
				t.Parallel()
				d := open(t, "", 2)
				d.clean(kill(1, signal, false))
				d.wantRuns(1, 0)
				d.clean(kill(2, signal, false))
				d.wantRuns(2, 1)
				d.clean(op("wait"))
				d.wantRuns(3, 2)
			})
		}
		t.Run("the_line_of_a_dead_wait_still_runs", func(t *testing.T) {
			t.Parallel()
			d := open(t, "", 1)
			d.clean(kill(1, "KILL", true))
			if alive, _ := d.h.trial.verifyAlive(); len(alive) != 1 {
				t.Fatalf("%d lines are alive behind the shut gate, want 1", len(alive))
			}
			// The change gives the next run the same child name.
			d.clean(op("change"), set(1, false), op("accept"), pair("accept"), op("open"))
			d.wantRuns(2, 0)
			if alive, _ := d.h.trial.verifyAlive(); len(alive) != 0 {
				t.Fatalf("%d lines are alive after the gate opened", len(alive))
			}
		})
		t.Run("two_at_once", func(t *testing.T) {
			t.Parallel()
			d := open(t, "", 1)
			d.clean(pair("wait"), op("change"), pair("accept"))
			d.wantRuns(2, 0)
			if d.h.trial.verify.rostered {
				t.Fatal("accept beside a wait left the worker of a report that passed")
			}
		})
		t.Run("release", func(t *testing.T) {
			t.Parallel()
			d := open(t, "", 1)
			d.clean(op("release"), op("spawn"))
			d.wantRuns(0, 0)
		})
		t.Run("a_report_changed_while_a_line_is_held", func(t *testing.T) {
			t.Parallel()
			d := openWorktree(t, 1)
			d.clean(changed("wait"))
			d.wantRuns(1, 0)
			d.clean(op("wait"))
			d.wantRuns(2, 0)
		})
		t.Run("an_accept_of_a_report_changed_while_a_line_is_held", func(t *testing.T) {
			t.Parallel()
			d := openWorktree(t, 1)
			d.clean(changed("accept"))
			d.wantRuns(1, 0)
			if !d.h.trial.verify.rostered {
				t.Fatal("accept closed a worker whose report changed during its settle")
			}
			d.clean(op("wait"), op("accept"))
			d.wantRuns(2, 0)
			if d.h.trial.verify.rostered {
				t.Fatal("accept left the worker of a report that passed")
			}
		})
		t.Run("the_check_keeps_the_lock_file_of_a_dead_wait", func(t *testing.T) {
			t.Parallel()
			d := open(t, "", 1)
			d.clean(kill(1, "KILL", false))
			locks, err := filepath.Glob(filepath.Join(d.h.trial.copiesSession(), "wait", "*.hard-verify-*.lock"))
			if err != nil || len(locks) != 1 {
				t.Fatalf("lock files %d (%v), want the one of the dead wait", len(locks), err)
			}
			d.clean(op("wait"))
		})
		t.Run("a_held_lock_is_seen", func(t *testing.T) {
			t.Parallel()
			d := open(t, "", 1)
			d.clean(op("wait"))
			release, err := core.TryLockPath(filepath.Join(d.h.trial.copiesSession(), "wait", verifyWorker+".hard-verify-x.lock"))
			if err != nil {
				t.Fatal(err)
			}
			defer release()
			if broken := d.step(set(1, false)); !strings.HasPrefix(broken, "nothing-stays") {
				t.Fatalf("a lock is held and the check says %q", broken)
			}
		})
		// The close ends the program of a line whose gate nobody opened, and the
		// one of a trial that failed in the middle.
		t.Run("a_close_ends_the_lines", func(t *testing.T) {
			t.Parallel()
			d := open(t, "", 1)
			d.clean(kill(1, "TERM", true))
			trial := d.h.trial
			runs, err := trial.verifyRuns(1)
			if err != nil || len(runs) != 1 || !runs[0].alive() {
				t.Fatalf("the runs are %+v (%v), want one alive", runs, err)
			}
			start := time.Now()
			if left := d.h.closeTrial(); len(left) != 0 || runs[0].alive() {
				t.Fatalf("the close left %+v, line alive: %v", left, runs[0].alive())
			}
			if spent := time.Since(start); spent > 15*time.Second {
				t.Fatalf("the close took %s: the line ended by its own bound", spent)
			}
			if _, err := os.Stat(trial.dir); !os.IsNotExist(err) {
				t.Fatalf("the trial's folder is still there: %v", err)
			}
		})
		t.Run("planted_old_result", func(t *testing.T) {
			t.Parallel()
			d := open(t, verifyBugName, 1)
			d.clean(op("wait"), op("change"))
			if broken := d.step(op("wait")); !strings.HasPrefix(broken, "no-old-result") {
				t.Fatalf("the planted bug broke %q, want no-old-result", broken)
			}
		})
	})
}

// TestVerifyRunIsItsOwnProcess holds that a pid without the start identity of
// the run is never taken for the run.
func TestVerifyRunIsItsOwnProcess(t *testing.T) {
	if (verifyRun{pid: os.Getpid(), identity: "another start"}).alive() {
		t.Fatal("the pid " + strconv.Itoa(os.Getpid()) + " is of another process than the run")
	}
}
