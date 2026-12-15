package wait

import (
	"reflect"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/core"
)

// TestSoh742BlockedOwnedWarningsSpacedPaths: a blocked-by-scope marker
// naming an owned file with spaces, a trailing comma, or none:3 warns,
// because BlockedByScopeFiles now extracts the whole file part.
func TestSoh742BlockedOwnedWarningsSpacedPaths(t *testing.T) {
	for _, tc := range []struct {
		name  string
		text  string
		owned []string
		want  int
	}{
		{"spaces", "blocked-by-scope: my dir/a b.go:3 \u2014 edit\n", []string{"my dir/a b.go"}, 1},
		{"trailing_comma", "blocked-by-scope: my dir/a b.go:3, \u2014 edit\n", []string{"my dir/a b.go"}, 1},
		{"backticked_spaces_comma", "blocked-by-scope: `my dir/a b.go:3`, \u2014 edit\n", []string{"my dir/a b.go"}, 1},
		{"none_with_line", "blocked-by-scope: none:3 \u2014 edit\n", []string{"none"}, 1},
		{"spaces_not_owned", "blocked-by-scope: my dir/a b.go:3 \u2014 edit\n", []string{"other/a b.go"}, 0},
		{"bare_none_not_owned_file", "blocked-by-scope: none \u2014 nothing blocked\n", []string{"none"}, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := BlockedOwnedWarnings("worker", tc.text, tc.owned)
			if len(got) != tc.want {
				t.Fatalf("BlockedOwnedWarnings() = %v, want %d warning(s)", got, tc.want)
			}
			if tc.want == 1 && (got[0].Kind != WarningBlockedOwned || !strings.Contains(got[0].Message, "'"+tc.owned[0]+"'")) {
				t.Fatalf("BlockedOwnedWarnings() = %v, want one blocked-by-scope-owned naming %q", got, tc.owned[0])
			}
		})
	}
}

// TestSoh742MergeProcRowsDedupByCanonicalKey: a registry row and a
// queued row for the same process (same pid + start time, other fields
// differing) merge into one row keeping the richer one; the same pid
// with a different start time stays two processes.
func TestSoh742MergeProcRowsDedupByCanonicalKey(t *testing.T) {
	sparse := core.ProcRow{Pid: 42, Started: "t1", Name: "sleep", Owner: "-", Pane: "-", Created: ""}
	rich := core.ProcRow{Pid: 42, Started: "t1", Name: "sleep", Owner: "worker", Pane: "t1", Created: "2026-12-15T10:00:01Z"}
	other := core.ProcRow{Pid: 7, Started: "t0", Name: "sleep", Owner: "worker", Pane: "t2", Created: "2026-12-15T09:00:01Z"}

	t.Run("queued_richer_replaces_sparse_registry_at_first_position", func(t *testing.T) {
		got := MergeProcRows([]core.ProcRow{other, sparse}, []core.ProcRow{rich})
		want := []core.ProcRow{other, rich}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("MergeProcRows() = %+v, want %+v", got, want)
		}
	})
	t.Run("registry_richer_kept_over_sparse_queue", func(t *testing.T) {
		got := MergeProcRows([]core.ProcRow{rich}, []core.ProcRow{sparse})
		want := []core.ProcRow{rich}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("MergeProcRows() = %+v, want %+v", got, want)
		}
	})
	t.Run("equal_richness_keeps_registry_and_fills_owner", func(t *testing.T) {
		reg := core.ProcRow{Pid: 42, Started: "t1", Name: "sleep", Owner: "-", Pane: "p1", Created: "c"}
		queued := core.ProcRow{Pid: 42, Started: "t1", Name: "sleep", Owner: "worker", Pane: "-", Created: "c"}
		got := MergeProcRows([]core.ProcRow{reg}, []core.ProcRow{queued})
		want := []core.ProcRow{{Pid: 42, Started: "t1", Name: "sleep", Owner: "worker", Pane: "p1", Created: "c"}}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("MergeProcRows() = %+v, want %+v", got, want)
		}
	})
	t.Run("equal_richness_keeps_registry_and_fills_created", func(t *testing.T) {
		reg := core.ProcRow{Pid: 42, Started: "t1", Name: "sleep", Owner: "other", Pane: "p1", Created: ""}
		queued := core.ProcRow{Pid: 42, Started: "t1", Name: "sleep", Owner: "worker", Pane: "-", Created: "c"}
		got := MergeProcRows([]core.ProcRow{reg}, []core.ProcRow{queued})
		want := []core.ProcRow{{Pid: 42, Started: "t1", Name: "sleep", Owner: "other", Pane: "p1", Created: "c"}}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("MergeProcRows() = %+v, want %+v", got, want)
		}
	})
	t.Run("exact_duplicate_still_one_row", func(t *testing.T) {
		got := MergeProcRows([]core.ProcRow{rich}, []core.ProcRow{rich})
		want := []core.ProcRow{rich}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("MergeProcRows() = %+v, want %+v", got, want)
		}
	})
	t.Run("same_pid_different_started_are_two_processes", func(t *testing.T) {
		reused := rich
		reused.Started = "t2"
		got := MergeProcRows([]core.ProcRow{rich}, []core.ProcRow{reused})
		want := []core.ProcRow{rich, reused}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("MergeProcRows() = %+v, want %+v (one row per process)", got, want)
		}
	})
}
