package reportscan

import (
	"reflect"
	"testing"
)

// TestSoh44Citations covers the arbitrary backticked file:line claims of a
// report: single lines, ranges, fenced spans ignored, and hostile paths
// (absolute, parent-relative) ignored rather than read.
func TestSoh44Citations(t *testing.T) {
	text := "# Report\n" +
		"- `internal/wait/report_warnings.go:42` — the builder.\n" +
		"- range `internal/core/procs.go:10-20` spans.\n" +
		"- host `localhost:8080` and url `https://example.invalid/x.go:1` are not citations.\n" +
		"- hostile `../outside.go:1` and `/abs/file.go:2` stay inside the worktree rule.\n" +
		"- Test reference: `internal/x_test.go:1` → `TestX` is the evidence audit's, not this checker's.\n" +
		"```\n- `missing.go:9` inside a fence does not count.\n```\n" +
		"- reversed `a.go:9-3` and zero `a.go:0` do not count.\n"
	want := []Citation{
		{Path: "internal/wait/report_warnings.go", Start: 42, End: 42, ReportLine: 2, Raw: "internal/wait/report_warnings.go:42"},
		{Path: "internal/core/procs.go", Start: 10, End: 20, ReportLine: 3, Raw: "internal/core/procs.go:10-20"},
	}
	if got := Citations(text); !reflect.DeepEqual(got, want) {
		t.Fatalf("Citations() = %#v, want %#v", got, want)
	}
}

// TestSoh44BlockedByScopeFiles covers the file part extraction the
// owned-files warning matches on, outside fenced examples.
func TestSoh44BlockedByScopeFiles(t *testing.T) {
	text := "- [partial] fix\nblocked-by-scope: internal/wait/report_warnings.go:10 — smallest change\n" +
		"```\nblocked-by-scope: fenced.go:1 — hidden\n```\n" +
		"- plain prose without a marker\n"
	want := []string{"internal/wait/report_warnings.go"}
	if got := BlockedByScopeFiles(text); !reflect.DeepEqual(got, want) {
		t.Fatalf("BlockedByScopeFiles() = %q, want %q", got, want)
	}
}
