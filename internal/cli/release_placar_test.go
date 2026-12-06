package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// seedPlacarSlice writes the accepted dispatch pair (composed brief +
// sidecar) of one agent into the fixture state dir, so the release reminder
// has a slice to print (SOH-584 fatia 3).
func seedPlacarSlice(t *testing.T, state, agent string) {
	t.Helper()
	briefs := filepath.Join(state, "briefs")
	if err := os.MkdirAll(briefs, 0o700); err != nil {
		t.Fatal(err)
	}
	ts := "20261201T100000"
	if err := os.WriteFile(filepath.Join(briefs, agent+"-"+ts+".md"), []byte("Type: backend\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	sidecar := `{"version":1,"kind":"grok","model":"grok-4.7","effort":"","submission":"accepted","role":"implementer"}`
	if err := os.WriteFile(filepath.Join(briefs, agent+"-"+ts+".dispatch.json"), []byte(sidecar), 0o600); err != nil {
		t.Fatal(err)
	}
}

// placarReminderWant is the exact reminder pair the closing release prints
// for the seeded slice: the scoreboard row of the agent's slice (the project
// is the fixture repository root name) plus the record reminder.
const placarReminderWant = "placar: | 2026-12-01 | repo | worker | backend | grok-4.7 | grok | — | 1 | — |  |  |  |\n" +
	"placar: record this slice in the scoreboard this turn (soho placar prints all of them)\n"

// TestReleaseCloseImplementerPrintsPlacarReminder: an accepted implementer
// closed with --close prints the slice line and the record reminder after
// `released`; the rest of the output and the exit code are unchanged
// (SOH-584 fatia 3).
func TestReleaseCloseImplementerPrintsPlacarReminder(t *testing.T) {
	f := newReleaseFixture(t, "", "")
	addReleaseReport(t, f.state, "worker", false)
	seedPlacarSlice(t, f.state, "worker")
	r := f.run(t, "worker", "--close")
	want := "closed pane p-worker\nreleased worker\n" + placarReminderWant
	if r.code != 0 || r.stdout != want || strings.Contains(r.stderr, "placar") {
		t.Fatalf("release status=%d stdout=%q stderr=%q want %q", r.code, r.stdout, r.stderr, want)
	}
}

// TestReleaseForceAbandonedPrintsPlacarReminder: the abandoned --force path
// prints the reminder too, with the same exit code as always.
func TestReleaseForceAbandonedPrintsPlacarReminder(t *testing.T) {
	f := newReleaseFixture(t, "", "")
	seedPlacarSlice(t, f.state, "worker")
	r := f.run(t, "worker", "--force")
	want := "released worker\n" + placarReminderWant
	if r.code != 0 || r.stdout != want || strings.Contains(r.stderr, "placar") {
		t.Fatalf("release status=%d stdout=%q stderr=%q want %q", r.code, r.stdout, r.stderr, want)
	}
}

// TestReleaseReviewerPrintsNoPlacarReminder: a non-edit roster role gets no
// reminder even when the agent's slice has a row.
func TestReleaseReviewerPrintsNoPlacarReminder(t *testing.T) {
	f := newReleaseFixture(t, "", "")
	if err := os.WriteFile(filepath.Join(f.state, "agents.tsv"), []byte("# header\n"+releaseRow("worker", "p-worker", "1", "reviewer", false, "/tmp/work")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	addReleaseReport(t, f.state, "worker", false)
	seedPlacarSlice(t, f.state, "worker")
	r := f.run(t, "worker", "--close")
	want := "closed pane p-worker\nreleased worker\n"
	if r.code != 0 || r.stdout != want || strings.Contains(r.stderr, "placar") {
		t.Fatalf("release status=%d stdout=%q stderr=%q want %q", r.code, r.stdout, r.stderr, want)
	}
}

// TestReleaseNoSidecarPrintsNoPlacarReminder: an implementer whose agent has
// no accepted dispatch prints nothing extra — the release itself is unchanged.
func TestReleaseNoSidecarPrintsNoPlacarReminder(t *testing.T) {
	f := newReleaseFixture(t, "", "")
	addReleaseReport(t, f.state, "worker", false)
	r := f.run(t, "worker", "--close")
	want := "closed pane p-worker\nreleased worker\n"
	if r.code != 0 || r.stdout != want || strings.Contains(r.stderr, "placar") {
		t.Fatalf("release status=%d stdout=%q stderr=%q want %q", r.code, r.stdout, r.stderr, want)
	}
}
