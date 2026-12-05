package wait

// SOH-504: the handoff closes the caller's recorded wakes through the
// exported StopCallerWakes. These tests drive it with the fake hc behind the
// real hc backend, never a live Core.

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/testutil/fakecli"
)

// plantWakeRecord plants one wake record in the fixture state dir.
func plantWakeRecord(t *testing.T, sd, address, agents string) {
	t.Helper()
	dir := filepath.Join(sd, "wakes")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, address), []byte(agents), 0o600); err != nil {
		t.Fatal(err)
	}
}

// wakeArgvs is the argv of every recorded fake hc call, joined.
func wakeArgvs(t *testing.T, f *hcWakeFixture) []string {
	t.Helper()
	var out []string
	for _, call := range f.hcCalls(t) {
		out = append(out, strings.Join(call.Argv, " "))
	}
	return out
}

// TestStopCallerWakesClosesOnlyTheCallersLiveRecordedWakes: the caller's own
// live recorded wake is closed (kill then rm through the transport) and its
// record removed; a live wake of another parent keeps its record and sees no
// kill or rm; a record Core no longer reports live loses only its record.
func TestStopCallerWakesClosesOnlyTheCallersLiveRecordedWakes(t *testing.T) {
	f := newHcWakeFixture(t, "1", "none")
	plantWakeRecord(t, f.sd, "t9", "w1\nw2\n") // live child of the caller
	plantWakeRecord(t, f.sd, "t10", "w3\n")    // live child of another terminal
	plantWakeRecord(t, f.sd, "t11", "w4\n")    // finished: not in the listing
	listing := `{"terminals":[` +
		`{"address":"t9","name":"wake-w1","state":"live","parent":"t1"},` +
		`{"address":"t10","name":"wake-w3","state":"live","parent":"t2"},` +
		`{"address":"tOther","name":"x","state":"live","parent":"t1"}` +
		`]}`
	f.installHc(t,
		fakecli.Rule{Argv: []string{"ls", "--json"}, Stdout: listing},
		fakecli.Rule{Argv: []string{"kill", "t9", "--json"}},
		fakecli.Rule{Argv: []string{"rm", "t9", "--json"}},
	)
	terminals, agents, err := StopCallerWakes(wakeServices(f.env), "t1", f.sd)
	if err != nil {
		t.Fatalf("StopCallerWakes: %v", err)
	}
	if !reflect.DeepEqual(terminals, []string{"t9"}) || !reflect.DeepEqual(agents, []string{"w1", "w2"}) {
		t.Fatalf("terminals=%v agents=%v", terminals, agents)
	}
	// The caller's wake was closed through the transport, in order.
	argvs := wakeArgvs(t, f)
	kill, rm := -1, -1
	for i, argv := range argvs {
		if argv == "kill t9 --json" {
			kill = i
		}
		if argv == "rm t9 --json" {
			rm = i
		}
		for _, forbidden := range []string{"kill t10", "rm t10", "kill t11", "rm t11", "kill tOther"} {
			if strings.HasPrefix(argv, forbidden) {
				t.Fatalf("a wake outside the caller's own live set was touched: %s (all: %v)", argv, argvs)
			}
		}
	}
	if kill < 0 || rm < 0 || kill > rm {
		t.Fatalf("kill/rm of t9 missing or out of order: %v", argvs)
	}
	// The closed wake's record is removed; the other parent's and the
	// unrecorded child's stay.
	for _, address := range []string{"t10"} {
		if _, err := os.Stat(filepath.Join(f.sd, "wakes", address)); err != nil {
			t.Fatalf("wake %s record missing: %v", address, err)
		}
	}
	if _, err := os.Stat(filepath.Join(f.sd, "wakes", "t9")); !os.IsNotExist(err) {
		t.Fatalf("the closed wake's record remains: %v", err)
	}
	// The stale record (finished terminal) loses only its record.
	if _, err := os.Stat(filepath.Join(f.sd, "wakes", "t11")); !os.IsNotExist(err) {
		t.Fatalf("the stale record remains: %v", err)
	}
}

// TestStopCallerWakesReportsAFailedClose: a kill that fails for a reason
// other than not-found stops the run with the error, and the wake's record
// stays for the next attempt.
func TestStopCallerWakesReportsAFailedClose(t *testing.T) {
	f := newHcWakeFixture(t, "1", "none")
	plantWakeRecord(t, f.sd, "t9", "w1\n")
	f.installHc(t,
		fakecli.Rule{Argv: []string{"ls", "--json"}, Stdout: `{"terminals":[{"address":"t9","name":"wake-w1","state":"live","parent":"t1"}]}`},
		fakecli.Rule{Argv: []string{"kill", "t9", "--json"}, Code: 5, Stderr: `{"error":{"kind":"other","message":"no room"}}`},
	)
	terminals, agents, err := StopCallerWakes(wakeServices(f.env), "t1", f.sd)
	if err == nil || !strings.Contains(err.Error(), "t9") {
		t.Fatalf("err=%v terminals=%v agents=%v", err, terminals, agents)
	}
	if _, err := os.Stat(filepath.Join(f.sd, "wakes", "t9")); err != nil {
		t.Fatalf("the failed wake's record was removed: %v", err)
	}
}

// TestStopCallerWakesWithoutRecordsIsQuiet: an empty or missing wakes dir
// closes nothing and reports nothing.
func TestStopCallerWakesWithoutRecordsIsQuiet(t *testing.T) {
	f := newHcWakeFixture(t, "1", "none")
	f.installHc(t, fakecli.Rule{Argv: []string{"ls", "--json"}, Stdout: `{"terminals":[]}`})
	terminals, agents, err := StopCallerWakes(wakeServices(f.env), "t1", f.sd)
	if err != nil || len(terminals) != 0 || len(agents) != 0 {
		t.Fatalf("terminals=%v agents=%v err=%v", terminals, agents, err)
	}
	for _, argv := range wakeArgvs(t, f) {
		if strings.HasPrefix(argv, "kill ") || strings.HasPrefix(argv, "rm ") {
			t.Fatalf("a terminal was closed with no wake records: %s", argv)
		}
	}
}
