package wait

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/djalmajr/soho/internal/core"
)

// TestSoh755MergeProcRowsPaneTieFill pins SOH-755.2: on a richness tie
// MergeProcRows keeps the registry row but fills its empty Pane from
// the queued row. Removing the Pane fill makes this test fail.
func TestSoh755MergeProcRowsPaneTieFill(t *testing.T) {
	t.Run("pane_filled_from_queued_on_tie", func(t *testing.T) {
		reg := core.ProcRow{Pid: 42, Started: "t1", Name: "sleep", Owner: "worker", Pane: "-", Created: "c1"}
		queued := core.ProcRow{Pid: 42, Started: "t1", Name: "sleep", Owner: "-", Pane: "p9", Created: "c1"}
		got := MergeProcRows([]core.ProcRow{reg}, []core.ProcRow{queued})
		want := []core.ProcRow{{Pid: 42, Started: "t1", Name: "sleep", Owner: "worker", Pane: "p9", Created: "c1"}}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("MergeProcRows() = %+v, want %+v", got, want)
		}
	})
	t.Run("empty_pane_filled_from_queued_on_tie", func(t *testing.T) {
		reg := core.ProcRow{Pid: 42, Started: "t1", Name: "sleep", Owner: "worker", Pane: "", Created: "c1"}
		queued := core.ProcRow{Pid: 42, Started: "t1", Name: "sleep", Owner: "-", Pane: "p9", Created: "c1"}
		got := MergeProcRows([]core.ProcRow{reg}, []core.ProcRow{queued})
		want := []core.ProcRow{{Pid: 42, Started: "t1", Name: "sleep", Owner: "worker", Pane: "p9", Created: "c1"}}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("MergeProcRows() = %+v, want %+v", got, want)
		}
	})
}

// TestSoh753BlockedByScopeInlineCodeVerifyRuns pins SOH-753 at the wait
// layer: a report whose only blocked-by-scope text is quoted inside
// backticks is not blocked, so its Verify lines run.
func TestSoh753BlockedByScopeInlineCodeVerifyRuns(t *testing.T) {
	resetVerifyConfigWarned(t)
	verifyPOSIXOnly(t)
	dir := t.TempDir()
	marker := filepath.Join(dir, "ran")
	brief := verifyBrief(dir, "Verify: touch "+marker+" \u2192 ok")
	report := "# Report\n\n- [done] attempted\n\n- `BlockedByScopeFiles(\"blocked-by-scope: a.go:1 \u2014 edit \u2014 reason\\n\")`\n\n## Files changed\n- `internal/wait/verify.go` \u2014 touched\n"
	f := newVerifyFixture(t, metricsImplementerRoster, report, brief)
	out, _, _, code := f.run(t)
	if code != 0 {
		t.Fatalf("code=%d", code)
	}
	items := verifyItems(t, verifyDoneLine(t, out))
	if len(items) != 1 {
		t.Fatalf("want 1 item, got %v", items)
	}
	assertVerified(t, items[0], 7, "touch "+marker)
	if _, err := os.Stat(marker); err != nil {
		t.Fatalf("Verify line did not run for an inline-code blocked-by-scope quotation: %v", err)
	}
}
