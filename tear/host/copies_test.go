// The copies model's Go tests (SOH-998 stage 2): each invariant fails on a
// snapshot that breaks it and holds on the one next to it, and the actions run
// through the handler over the real soho and the fake core.
package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"
)

func wantCopies(t *testing.T, want string, snap copiesSnap, events ...copiesEvent) {
	t.Helper()
	if name, message, _, _ := checkCopies(&snap, events); name != want || (name != "") != (message != "") {
		t.Fatalf("checkCopies = %q (%s), want %q", name, message, want)
	}
}

func TestCopiesLiveOwnerKeepsItsCopy(t *testing.T) {
	wantCopies(t, "", copiesSnap{}, copiesEvent{})
	wantCopies(t, "live-owner-keeps-its-copy", copiesSnap{}, copiesEvent{}, copiesEvent{Taken: []string{"c1"}})
}

func TestCopiesForeignStays(t *testing.T) {
	wantCopies(t, "", copiesSnap{})
	wantCopies(t, "foreign-copy-stays", copiesSnap{ForeignGone: true})
}

func TestCopiesNoLostRow(t *testing.T) {
	for lines, want := range map[int]string{0: "no-lost-row", 1: "", 2: "no-lost-row"} {
		wantCopies(t, want, copiesSnap{Copies: []copiesSnapCopy{{ID: "c1", Lines: lines, OnDisk: true}}})
	}
}

func TestCopiesNoRowWithoutReason(t *testing.T) {
	for _, tc := range []struct {
		name, want string
		snap       copiesSnap
	}{
		{"removed_whole", "", copiesSnap{Copies: []copiesSnapCopy{{ID: "c1", Removed: true}}}},
		{"removed_line_stays", "no-row-without-reason", copiesSnap{Copies: []copiesSnapCopy{{ID: "c1", Removed: true, Lines: 1}}}},
		{"removed_folder_stays", "no-row-without-reason", copiesSnap{Copies: []copiesSnapCopy{{ID: "c1", Removed: true, OnDisk: true}}}},
		{"line_of_a_folder_that_left", "no-row-without-reason", copiesSnap{Copies: []copiesSnapCopy{{ID: "c1", Lines: 1}}}},
		{"line_of_no_copy", "no-row-without-reason", copiesSnap{Unknown: 1}},
	} {
		t.Run(tc.name, func(t *testing.T) { wantCopies(t, tc.want, tc.snap) })
	}
}

func TestCopiesRefusedChangesNothing(t *testing.T) {
	refusal := copiesEvent{Refusal: true, Copy: "c1", Exit: 2, Want: 2}
	wantCopies(t, "", copiesSnap{}, refusal)
	changed, accepted := refusal, refusal
	changed.Changed, accepted.Exit = true, 0
	wantCopies(t, "refused-changes-nothing", copiesSnap{}, changed)
	wantCopies(t, "refused-changes-nothing", copiesSnap{}, accepted)
}

// TestCopiesChoices holds what is left out: no ageless gc while a released
// worker that is still open owns a copy, and no pair whose end would tell
// which command came first.
func TestCopiesChoices(t *testing.T) {
	offers := func(m *copiesModel, want func(copiesAction) bool) bool {
		return slices.ContainsFunc(m.choices(), func(c any) bool {
			return want(c.(map[string]any)["action"].(copiesAction))
		})
	}
	ageless := func(a copiesAction) bool {
		return a.Op == "gc" && a.All || a.With != nil && a.With.Op == "gc" && a.With.All
	}
	pair := func(a copiesAction) bool { return a.With != nil }
	m := newCopiesModel()
	k0 := m.worker("soh998-k0")
	k0.Rostered, k0.Open = true, true
	m.copies = []*copiesCopy{{ID: "c1", Owner: "soh998-k0", Terminal: "soh998-k0"}}
	if !offers(m, ageless) || !offers(m, pair) {
		t.Fatal("a worker in the team: the ageless gc and the pairs are not offered")
	}
	k0.Rostered = false
	if offers(m, ageless) || !offers(m, func(a copiesAction) bool { return a.Op == "gc" }) {
		t.Fatal("a released worker still open owns a copy: only the default gc may run")
	}
	if offers(m, func(a copiesAction) bool { return pair(a) && a.Who == "soh998-k0" }) {
		t.Fatal("gc closes a released worker: no pair may run as it")
	}
	k0.Rostered = true
	m.copies[0].Owner = noOwner
	if offers(m, func(a copiesAction) bool { return a.Op == "release" && a.With != nil && a.With.All }) {
		t.Fatal("the release ends the terminal that holds c1: no ageless gc beside it")
	}
}

// TestCopiesPairThatCannotStart holds the failure in the middle of a pair: the
// second command does not start, the first is ended, and the folder goes.
func TestCopiesPairThatCannotStart(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the stand-in runs sleep; Windows has no such program here")
	}
	h := &host{tmp: t.TempDir()}
	h.sohoBin = filepath.Join(h.tmp, "slow")
	if err := os.WriteFile(h.sohoBin, []byte("#!/bin/sh\nexec sleep 60\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	previous := theHost
	theHost = h
	t.Cleanup(func() { theHost = previous })
	openTrialOf(t, h, copiesTestID, "")
	trial, start := h.trial, time.Now()
	err := trial.sohoTogether([]*copiesCommand{{args: []string{"first"}}, {args: []string{"second"}, env: []string{"BAD=\x00"}}})
	if err == nil || len(trial.procs) != 1 {
		t.Fatalf("err=%v with %d processes, want the second start to fail", err, len(trial.procs))
	}
	if first := trial.procs[0]; !first.done || processAlive(first.cmd.Process.Pid) || time.Since(start) > 30*time.Second {
		t.Fatalf("the first command was left running (done=%v)", first.done)
	}
	h.closeTrial()
	if _, err := os.Stat(trial.dir); !os.IsNotExist(err) {
		t.Fatalf("the trial's folder is still there: %v", err)
	}
}

func TestCopiesOpenRefusesAnotherBug(t *testing.T) {
	h := &host{tmp: t.TempDir()}
	reply, _ := h.handle(Request{ID: 1, Op: "open", Raw: map[string]json.RawMessage{
		"test": json.RawMessage(`"copies"`), "bug": json.RawMessage(`"stale-roster"`),
	}})
	if reply.OK || h.trial != nil {
		t.Fatalf("open = %+v, want the other test's bug refused", reply)
	}
}

// copiesDriver runs copies actions through the handler, as tear does.
type copiesDriver struct{ *comebackDriver }

// step acts and returns the invariant the check then names.
func (d copiesDriver) step(a copiesAction) string {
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

func (d copiesDriver) clean(actions ...copiesAction) {
	d.t.Helper()
	for _, a := range actions {
		if broken := d.step(a); broken != "" {
			d.t.Fatalf("%+v broke %s", a, broken)
		}
	}
}

// wantCopies reads the registry soho wrote and the folders, and compares the
// copies that are there.
func (d copiesDriver) wantCopies(want string) {
	d.t.Helper()
	data, _ := os.ReadFile(filepath.Join(d.h.trial.stateDir, "tear-fake-session", "copies.tsv"))
	got := []string{}
	for _, c := range d.h.trial.copies.copies {
		_, err := os.Stat(filepath.Join(c.Path, "one.txt"))
		if lines := strings.Count(string(data), c.Path+"\t"); lines == 1 && err == nil {
			got = append(got, c.ID)
		} else if lines != 0 || err == nil {
			d.t.Fatalf("%s has %d lines and its folder says %v", c.ID, lines, err)
		}
	}
	if strings.Join(got, " ") != want {
		d.t.Fatalf("the copies are %q, want %q", got, want)
	}
}

// TestCopiesOverTheRealSoho drives fixed orders through the handler, with soho
// and the fake core built from this tree.
func TestCopiesOverTheRealSoho(t *testing.T) {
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
	const k0, k1 = "soh998-k0", "soh998-k1"
	spawn := func(name string) copiesAction { return copiesAction{Op: "spawn", Name: name} }
	made := func(who string) copiesAction { return copiesAction{Op: "register", Who: who} }
	added := func(who string) copiesAction { return copiesAction{Op: "register", Who: who, Add: true} }
	drop := func(who, id string) copiesAction { return copiesAction{Op: "drop", Who: who, Copy: id} }
	gc, ageless := copiesAction{Op: "gc"}, copiesAction{Op: "gc", All: true}
	with := func(a, b copiesAction) copiesAction { a.With = &b; return a }
	open := func(t *testing.T, bug string) copiesDriver {
		return copiesDriver{openTrialOf(t, &host{tmp: h.tmp, hcBin: h.hcBin}, copiesTestID, bug)}
	}

	// Alone and first, and nothing runs after a failure: the gc of this host
	// is shielded from the machine.
	if !t.Run("gc_does_not_look_at_this_machine", func(t *testing.T) {
		name := gcRootVariable
		defer func() { gcRootVariable = name }()
		gcRootVariable += "Renamed"
		if err := (&host{root: root, tmp: t.TempDir()}).build(); err == nil || !strings.Contains(err.Error(), gcRootVariable) {
			t.Fatalf("build = %v, want it to refuse a soho without %s", err, gcRootVariable)
		}
		d := open(t, "")
		d.clean(gc)
		if !h.gcShielded {
			t.Fatal("gc ran before the shield was proved")
		}
	}) {
		return
	}
	t.Run("orders", func(t *testing.T) {
		t.Run("gc_takes_only_the_copies_of_the_dead", func(t *testing.T) {
			t.Parallel()
			d := open(t, "")
			d.clean(spawn(k0), spawn(k1), made(k0), added(""), made(k1), ageless)
			d.wantCopies("c1 c2 c3")
			d.clean(copiesAction{Op: "end", Name: k1}, gc)
			d.wantCopies("c1 c2 c3")
			d.clean(ageless)
			d.wantCopies("c1 c2")
		})
		t.Run("only_the_owner_releases_a_copy", func(t *testing.T) {
			t.Parallel()
			d := open(t, "")
			d.clean(spawn(k0), spawn(k1), made(k0), made(""), drop(k1, "c1"), drop("", "c1"), drop(k0, "c2"))
			d.wantCopies("c1 c2")
			d.clean(drop(k0, "c1"), drop("", "c2"))
			d.wantCopies("")
		})
		t.Run("release_of_a_worker", func(t *testing.T) {
			t.Parallel()
			d := open(t, "")
			d.clean(spawn(k0), spawn(k1), made(k0), added(k1), copiesAction{Op: "release", Name: k0})
			d.wantCopies("c2")
			// Kept, and out of reach of the default gc, which closes k1.
			d.clean(copiesAction{Op: "release", Name: k1, Keep: true}, gc)
			d.wantCopies("c2")
			if d.h.trial.copies.worker(k1).Open {
				t.Fatal("gc left the terminal of a released worker open")
			}
			d.clean(ageless)
			d.wantCopies("")
		})
		// The spawn of k1 drops the row of k0, whose terminal ended: k0 is no
		// longer in the team, and its copy waits for gc.
		t.Run("spawn_drops_a_dead_worker", func(t *testing.T) {
			t.Parallel()
			d := open(t, "")
			d.clean(spawn(k0), made(k0), copiesAction{Op: "end", Name: k0}, spawn(k1))
			if d.h.trial.copies.worker(k0).Rostered {
				t.Fatal("the dead worker is still in the team")
			}
			d.wantCopies("c1")
			// The core still holds the name k0: the worker gets the next one.
			d.clean(spawn(k0), copiesAction{Op: "end", Name: k1}, ageless)
			d.wantCopies("")
			if w := d.h.trial.copies.worker(k0 + "-2"); w == nil || !w.Rostered {
				t.Fatalf("the workers are %+v, want %s-2 in the team", d.h.trial.copies.workers, k0)
			}
		})
		t.Run("two_at_once", func(t *testing.T) {
			t.Parallel()
			d := open(t, "")
			d.clean(spawn(k0), spawn(k1), with(added(k0), added("")), with(made(k1), made(k1)), with(made(k0), ageless))
			d.wantCopies("c1 c2 c3 c4 c5")
			d.clean(with(drop(k0, "c1"), ageless), with(copiesAction{Op: "release", Name: k1, Close: true}, ageless))
			d.wantCopies("c2 c5")
		})
		t.Run("queued", func(t *testing.T) {
			t.Parallel()
			d := open(t, "")
			queued := added(k0)
			queued.Queued = true
			d.clean(spawn(k0), queued)
			queue := filepath.Join(d.h.trial.tmpHome, "soho", "tear-fake-session", "copies.pending.tsv")
			if data, _ := os.ReadFile(queue); !strings.Contains(string(data), d.h.trial.copies.copies[0].Path) {
				t.Fatalf("the queue holds %q", data)
			}
			d.clean(gc)
			d.wantCopies("c1")
		})
		t.Run("foreign", func(t *testing.T) {
			t.Parallel()
			d := open(t, "")
			d.clean(copiesAction{Op: "foreign"}, ageless)
			if err := os.WriteFile(d.h.trial.copies.foreign+originMarker, nil, 0o600); err != nil {
				t.Fatal(err)
			}
			if broken := d.step(gc); !strings.HasPrefix(broken, "foreign-copy-stays") {
				t.Fatalf("the marker of the other project is empty and the check says %q", broken)
			}
		})
		// F1.1: whatever is left at the path of a removed copy is reported.
		for name, files := range map[string]int{"empty_folder_left": 0, "half_of_the_files_left": 1, "all_of_it_left": 2} {
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				d := open(t, "")
				d.clean(made(""), drop("", "c1"))
				path := d.h.trial.copies.copies[0].Path
				if err := os.Mkdir(path, 0o700); err != nil {
					t.Fatal(err)
				}
				for _, file := range []string{"one.txt", "two.txt"}[:files] {
					if err := os.WriteFile(filepath.Join(path, file), nil, 0o600); err != nil {
						t.Fatal(err)
					}
				}
				if broken := d.step(gc); !strings.HasPrefix(broken, "no-row-without-reason") {
					t.Fatalf("the check says %q, want no-row-without-reason", broken)
				}
			})
		}
		t.Run("a_refusal_keeps_the_marker", func(t *testing.T) {
			t.Parallel()
			d := open(t, "")
			d.clean(made(""))
			before, _ := d.h.trial.copiesRaw()
			if err := os.Remove(d.h.trial.copies.copies[0].Path + originMarker); err != nil {
				t.Fatal(err)
			}
			if after, err := d.h.trial.copiesRaw(); err != nil || before == after {
				t.Fatalf("the marker is gone and the picture is the same (%v)", err)
			}
		})
		t.Run("planted_lost_row", func(t *testing.T) {
			t.Parallel()
			d := open(t, copiesBugName)
			d.clean(gc)
			if broken := d.step(made("")); !strings.HasPrefix(broken, "no-lost-row") {
				t.Fatalf("the planted bug broke %q, want no-lost-row", broken)
			}
		})
	})
}
