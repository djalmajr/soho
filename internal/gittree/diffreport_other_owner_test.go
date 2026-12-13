package gittree_test

import (
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

// addOtherTask records a second task in the same state dir briefs folder:
// its own composed brief (naming its agent the way dispatch composes it)
// and sidecar, and optionally a roster row. briefTime is the dispatch
// (brief mtime) the settle-time comparison reads.
func addOtherTask(t *testing.T, f *diffFixture, agent, stem string, inRoster bool, briefTime time.Time) {
	t.Helper()
	briefs := filepath.Dir(f.sidecar)
	brief := "# Role\n\nYou are running as the `implementer` role, agent name `" + agent + "`, inside a multi-agent run.\n# Brief\n# Owned files\n- `src/b.go`\n# Report contract\nComplete.\n"
	diffWrite(t, filepath.Join(briefs, stem+".md"), brief)
	if err := os.Chtimes(filepath.Join(briefs, stem+".md"), briefTime, briefTime); err != nil {
		t.Fatal(err)
	}
	diffWrite(t, filepath.Join(briefs, stem+".dispatch.json"), fmt.Sprintf(`{"git_tree":%q,"git_head":%q,"git_branch":"main","role":"implementer"}`, f.tree, f.head))
	if inRoster {
		roster := filepath.Join(f.state, "agents.tsv")
		rows, err := os.ReadFile(roster)
		if err != nil {
			t.Fatal(err)
		}
		row := agent + "\tp9\tcodex\timplementer\topenai\t0\t" + f.tree + "\tnow\n"
		diffWrite(t, roster, string(rows)+row)
	}
}

func otherOwnerFixture(t *testing.T) *diffFixture {
	t.Helper()
	owned := "# Owned files\n- `src/a.go`\n"
	report := "Done.\n\n## Files changed\n- `src/a.go`\n- `src/b.go`\n"
	f := newDiffFixture(t, owned, report, "implementer")
	diffWrite(t, filepath.Join(f.tree, "src", "a.go"), "package a\n// worker a\n")
	diffWrite(t, filepath.Join(f.tree, "src", "b.go"), "package b\n// worker b\n")
	return f
}

func TestDiffOtherOwnerMovedToOwnedByOther(t *testing.T) { // E1
	f := otherOwnerFixture(t)
	addOtherTask(t, f, "other-worker", "other-worker-fixture", true, time.Unix(1700000100, 0))
	value, _, stderr := f.wait(t)
	if value["outside_owned"] != nil {
		t.Fatalf("outside_owned=%v want absent (stderr=%q)", value["outside_owned"], stderr)
	}
	if want := map[string]any{"src/b.go": "other-worker"}; !reflect.DeepEqual(value["owned_by_other"], want) {
		t.Fatalf("owned_by_other=%v want %v (stderr=%q)", value["owned_by_other"], want, stderr)
	}
	wantLine := "worktree files changed during the task for 'worker' belong to other workers' Owned files: src/b.go (other-worker)"
	if !strings.Contains(stderr, wantLine) {
		t.Fatalf("stderr=%q want line %q", stderr, wantLine)
	}
	if strings.Contains(stderr, "outside its Owned files") {
		t.Fatalf("stderr=%q must not carry the outside warning", stderr)
	}
}

func TestDiffOtherOwnerRosterLeftKeepsOutside(t *testing.T) { // E2
	f := otherOwnerFixture(t)
	addOtherTask(t, f, "other-worker", "other-worker-fixture", false, time.Unix(1700000100, 0))
	value, _, stderr := f.wait(t)
	if want := []any{"src/b.go"}; !reflect.DeepEqual(value["outside_owned"], want) {
		t.Fatalf("outside_owned=%v want %v (stderr=%q)", value["outside_owned"], want, stderr)
	}
	if value["owned_by_other"] != nil {
		t.Fatalf("owned_by_other=%v want absent", value["owned_by_other"])
	}
	wantLine := "worktree files changed during the task for 'worker' outside its Owned files: src/b.go"
	if !strings.Contains(stderr, wantLine) {
		t.Fatalf("stderr=%q want line %q", stderr, wantLine)
	}
	if strings.Contains(stderr, "belong to other workers") {
		t.Fatalf("stderr=%q must not carry the other-owner warning", stderr)
	}
}

func TestDiffOtherOwnerUnownedFileStaysOutside(t *testing.T) { // E3 control
	f := otherOwnerFixture(t)
	addOtherTask(t, f, "other-worker", "other-worker-fixture", true, time.Unix(1700000100, 0))
	diffWrite(t, filepath.Join(f.tree, "forbidden.go"), "package forbidden\n// changed\n")
	value, _, stderr := f.wait(t)
	if want := []any{"forbidden.go"}; !reflect.DeepEqual(value["outside_owned"], want) {
		t.Fatalf("outside_owned=%v want %v (stderr=%q)", value["outside_owned"], want, stderr)
	}
	if want := map[string]any{"src/b.go": "other-worker"}; !reflect.DeepEqual(value["owned_by_other"], want) {
		t.Fatalf("owned_by_other=%v want %v (stderr=%q)", value["owned_by_other"], want, stderr)
	}
	if !strings.Contains(stderr, "outside its Owned files: forbidden.go") {
		t.Fatalf("stderr=%q want the outside warning for forbidden.go", stderr)
	}
}

func TestDiffOtherOwnerUnreadableSidecarSkipped(t *testing.T) { // E4
	f := otherOwnerFixture(t)
	addOtherTask(t, f, "other-worker", "other-worker-fixture", true, time.Unix(1700000100, 0))
	diffWrite(t, filepath.Join(filepath.Dir(f.sidecar), "other-worker-fixture.dispatch.json"), "not json{\n")
	value, _, stderr := f.wait(t)
	if want := []any{"src/b.go"}; !reflect.DeepEqual(value["outside_owned"], want) {
		t.Fatalf("outside_owned=%v want %v (stderr=%q)", value["outside_owned"], want, stderr)
	}
	if value["owned_by_other"] != nil {
		t.Fatalf("owned_by_other=%v want absent", value["owned_by_other"])
	}
}

func TestDiffOtherOwnerDispatchedAfterSettleKeepsOutside(t *testing.T) {
	f := otherOwnerFixture(t)
	// The other task's dispatch (its brief mtime) is after this report's
	// mtime, so it cannot own files changed during this task.
	addOtherTask(t, f, "other-worker", "other-worker-fixture", true, time.Now().Add(2*time.Hour))
	value, _, stderr := f.wait(t)
	if want := []any{"src/b.go"}; !reflect.DeepEqual(value["outside_owned"], want) {
		t.Fatalf("outside_owned=%v want %v (stderr=%q)", value["outside_owned"], want, stderr)
	}
	if value["owned_by_other"] != nil {
		t.Fatalf("owned_by_other=%v want absent", value["owned_by_other"])
	}
}

// addOtherReport writes the other task's report file under reports/ with
// the given mtime — the file whose presence/time decides whether that
// task was still open during this task (SOH-711 round 1, F2).
func addOtherReport(t *testing.T, f *diffFixture, stem string, mtime time.Time) {
	t.Helper()
	report := filepath.Join(f.state, "reports", stem+".md")
	diffWrite(t, report, "Other worker report.\n")
	if err := os.Chtimes(report, mtime, mtime); err != nil {
		t.Fatal(err)
	}
}

func TestDiffOtherOwnerOwnAgentPreviousTaskKeepsOutside(t *testing.T) { // E1/F1
	f := otherOwnerFixture(t)
	// This worker's own earlier task on the same worktree, still with no
	// report of its own: never "another worker".
	addOtherTask(t, f, "worker", "worker-previous", false, time.Unix(1600000000, 0))
	value, _, stderr := f.wait(t)
	if want := []any{"src/b.go"}; !reflect.DeepEqual(value["outside_owned"], want) {
		t.Fatalf("outside_owned=%v want %v (stderr=%q)", value["outside_owned"], want, stderr)
	}
	if value["owned_by_other"] != nil {
		t.Fatalf("owned_by_other=%v want absent", value["owned_by_other"])
	}
	if strings.Contains(stderr, "belong to other workers") {
		t.Fatalf("stderr=%q must not credit the worker's own previous task", stderr)
	}
}

func TestDiffOtherOwnerFinishedBeforeDispatchKeepsOutside(t *testing.T) { // E2/F2
	f := otherOwnerFixture(t)
	addOtherTask(t, f, "other-worker", "other-worker-old", true, time.Unix(1600000000, 0))
	// Its report was written long before this task was dispatched
	// (this task's dispatch cutoff is 1700000100): it was already
	// closed while this task ran, so it owns nothing here.
	addOtherReport(t, f, "other-worker-old", time.Unix(1600000500, 0))
	value, _, stderr := f.wait(t)
	if want := []any{"src/b.go"}; !reflect.DeepEqual(value["outside_owned"], want) {
		t.Fatalf("outside_owned=%v want %v (stderr=%q)", value["outside_owned"], want, stderr)
	}
	if value["owned_by_other"] != nil {
		t.Fatalf("owned_by_other=%v want absent", value["owned_by_other"])
	}
}

func TestDiffOtherOwnerReportAtDispatchCounts(t *testing.T) { // E3/F2 boundary
	f := otherOwnerFixture(t)
	addOtherTask(t, f, "other-worker", "other-worker-open", true, time.Unix(1600000000, 0))
	// Report written exactly at this task's dispatch time (1700000100):
	// the boundary counts as open during this task.
	addOtherReport(t, f, "other-worker-open", time.Unix(1700000100, 0))
	value, _, stderr := f.wait(t)
	if value["outside_owned"] != nil {
		t.Fatalf("outside_owned=%v want absent (stderr=%q)", value["outside_owned"], stderr)
	}
	if want := map[string]any{"src/b.go": "other-worker"}; !reflect.DeepEqual(value["owned_by_other"], want) {
		t.Fatalf("owned_by_other=%v want %v (stderr=%q)", value["owned_by_other"], want, stderr)
	}
}

// SOH-711 decision 2 [hostile]: an existing report path whose stat is
// refused (here a directory, which StatScratchReport refuses as not a
// regular file on every platform) counts the other task as closed, so its
// file stays outside.
func TestDiffOtherOwnerRefusedReportStatCountsClosed(t *testing.T) {
	f := otherOwnerFixture(t)
	addOtherTask(t, f, "other-worker", "other-worker-dir", true, time.Unix(1600000000, 0))
	if err := os.MkdirAll(filepath.Join(f.state, "reports", "other-worker-dir.md"), 0o700); err != nil {
		t.Fatal(err)
	}
	value, _, stderr := f.wait(t)
	if want := []any{"src/b.go"}; !reflect.DeepEqual(value["outside_owned"], want) {
		t.Fatalf("outside_owned=%v owned_by_other=%v, want the file outside: a refused report stat is closed (stderr=%q)", value["outside_owned"], value["owned_by_other"], stderr)
	}
	if _, present := value["owned_by_other"]; present {
		t.Fatalf("owned_by_other=%v, want absent", value["owned_by_other"])
	}
}
