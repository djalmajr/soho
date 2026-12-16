package core

import "testing"

// TestSoh742ProcRowKeyCanonical pins the canonical process identity:
// pid + start time. Other fields may differ between a registry row and
// a queued row for the same process without changing the key; the same
// pid with another start time is a different process.
func TestSoh742ProcRowKeyCanonical(t *testing.T) {
	registry := ProcRow{Pid: 42, Started: "mon 10:00:01 2026", Name: "sleep", Owner: "worker", Pane: "t1", Created: "2026-12-15T10:00:01Z"}
	queued := ProcRow{Pid: 42, Started: "mon 10:00:01 2026", Name: "sleep", Owner: "-", Pane: "-", Created: ""}
	if registry.Key() != queued.Key() {
		t.Fatalf("same pid+started: Key() %q != %q, want equal", registry.Key(), queued.Key())
	}
	reused := registry
	reused.Started = "mon 11:00:01 2026"
	if registry.Key() == reused.Key() {
		t.Fatalf("same pid, different started: Key() %q == %q, want different processes", registry.Key(), reused.Key())
	}
	otherPid := registry
	otherPid.Pid++
	if registry.Key() == otherPid.Key() {
		t.Fatalf("different pid, same started: Key() %q == %q, want different keys", registry.Key(), otherPid.Key())
	}
}
