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
	// localhost:8080 is a parse candidate with no dot or slash; the
	// warning layer drops it when no such file resolves in the tree.
	want := []Citation{
		{Path: "internal/wait/report_warnings.go", Start: 42, End: 42, ReportLine: 2, Raw: "internal/wait/report_warnings.go:42"},
		{Path: "internal/core/procs.go", Start: 10, End: 20, ReportLine: 3, Raw: "internal/core/procs.go:10-20"},
		{Path: "localhost", Start: 8080, End: 8080, ReportLine: 4, Raw: "localhost:8080"},
	}
	if got := Citations(text); !reflect.DeepEqual(got, want) {
		t.Fatalf("Citations() = %#v, want %#v", got, want)
	}
}

// TestSoh44CitationForms: double-backtick spans count like single
// ones, an extensionless Makefile citation is a candidate, a same-line
// HTML comment hides its span, and a citation after a multi-line
// comment closes on its line is visible again.
func TestSoh44CitationForms(t *testing.T) {
	text := "- double ``ghost.go:1`` and make `Makefile:99` count.\n" +
		"- <!-- `hidden.go:1` same line hidden --> `shown.go:2` after it counts.\n" +
		"<!--\n- `hidden2.go:1` inside\n--> `after.go:3` counts.\n" +
		"- host `host:22` is a candidate the warning layer drops.\n"
	want := []Citation{
		{Path: "ghost.go", Start: 1, End: 1, ReportLine: 1, Raw: "ghost.go:1"},
		{Path: "Makefile", Start: 99, End: 99, ReportLine: 1, Raw: "Makefile:99"},
		{Path: "shown.go", Start: 2, End: 2, ReportLine: 2, Raw: "shown.go:2"},
		{Path: "after.go", Start: 3, End: 3, ReportLine: 5, Raw: "after.go:3"},
		{Path: "host", Start: 22, End: 22, ReportLine: 6, Raw: "host:22"},
	}
	if got := Citations(text); !reflect.DeepEqual(got, want) {
		t.Fatalf("Citations() = %#v, want %#v", got, want)
	}
}

// TestSoh804CommandSpans pins the SOH-804 stage 2 correction: the parser
// keeps its origin/release/0.8.9 rule (the shared validEvidencePath
// allows ordinary spaces and rejects only control characters), and the
// command silence lives in the consumer (CitationWarnings), tested in
// internal/wait. What still holds at the parser level stays pinned here.
func TestSoh804CommandSpans(t *testing.T) {
	t.Run("F1_1_command_span", func(t *testing.T) {
		// Adapted: with the parser rule restored, the spaced command
		// forms parse as citations of their last word (the component
		// split leaves "go test ." a non-"." component), and the
		// consumer silence — the SOH-804 stage 2 correction — keeps
		// them warning nothing (TestSoh804SpacedPathsResolveOrCommand-
		// Silence in internal/wait).
		text := "- `go test ./x -run Y foo.go:12` and `go test -run Y foo.go:12`.\n"
		want := []Citation{
			{Path: "go test ./x -run Y foo.go", Start: 12, End: 12, ReportLine: 1, Raw: "go test ./x -run Y foo.go:12"},
			{Path: "go test -run Y foo.go", Start: 12, End: 12, ReportLine: 1, Raw: "go test -run Y foo.go:12"},
		}
		if got := Citations(text); !reflect.DeepEqual(got, want) {
			t.Fatalf("Citations() = %#v, want %#v: the parser rule is unchanged and the consumer owns the silence", got, want)
		}
	})
	t.Run("F1_2_plain_paths_stay_citations", func(t *testing.T) {
		text := "- `internal/wait/wait.go:12` and `a/b.go:3-9` stay citations.\n"
		want := []Citation{
			{Path: "internal/wait/wait.go", Start: 12, End: 12, ReportLine: 1, Raw: "internal/wait/wait.go:12"},
			{Path: "a/b.go", Start: 3, End: 9, ReportLine: 1, Raw: "a/b.go:3-9"},
		}
		if got := Citations(text); !reflect.DeepEqual(got, want) {
			t.Fatalf("Citations() = %#v, want %#v", got, want)
		}
	})
	t.Run("F1_3_tab_in_path", func(t *testing.T) {
		// A tab is a control character: the shared rule rejects it, so
		// the tabbed command span never reaches the consumer.
		text := "- `go\tbuild\tfoo.go:5` is not a citation.\n"
		if got := Citations(text); len(got) != 0 {
			t.Fatalf("Citations() = %#v, want none: a tab in the path part is not a citation", got)
		}
	})
	t.Run("F1_4_whitespace_after_colon", func(t *testing.T) {
		text := "- `a.go: 12` is not a citation: the line number does not parse.\n"
		if got := Citations(text); len(got) != 0 {
			t.Fatalf("Citations() = %#v, want none: whitespace after the colon fails the line parse", got)
		}
	})
	t.Run("F1_5_spaced_paths_parse_with_their_spaces", func(t *testing.T) {
		// The adapted cases: the parser rule allows ordinary spaces
		// (unchanged), so a real spaced path and the spaced command
		// forms all parse here with the space kept in the path; the
		// consumer decides which of them warn (TestSoh804SpacedPaths-
		// ResolveOrCommandSilence in internal/wait).
		text := "- `dir with space/file name.go:3`, `go test -run Y foo.go:12`, " +
			"` a.go:2` and `b.go :3`.\n"
		want := []Citation{
			{Path: "dir with space/file name.go", Start: 3, End: 3, ReportLine: 1, Raw: "dir with space/file name.go:3"},
			{Path: "go test -run Y foo.go", Start: 12, End: 12, ReportLine: 1, Raw: "go test -run Y foo.go:12"},
			{Path: " a.go", Start: 2, End: 2, ReportLine: 1, Raw: " a.go:2"},
			{Path: "b.go ", Start: 3, End: 3, ReportLine: 1, Raw: "b.go :3"},
		}
		if got := Citations(text); !reflect.DeepEqual(got, want) {
			t.Fatalf("Citations() = %#v, want %#v", got, want)
		}
	})
}

// TestFix2BlockedByScopeSummaryForms pins the split between the two
// readers: the summary (BlockedByScope, the old contract) lists only
// well-formed `<file>:<line> \u2014 <change>` markers, while the loose
// file reader behind the owned-files warning also takes the no-line
// form. A Windows path with spaces is well-formed for the summary.
func TestFix2BlockedByScopeSummaryForms(t *testing.T) {
	t.Run("well_formed", func(t *testing.T) {
		text := "blocked-by-scope: a.go:12 \u2014 edit one\n"
		if got := BlockedByScope(text); len(got) != 1 || got[0] != "blocked by scope: a.go:12 \u2014 edit one" {
			t.Fatalf("BlockedByScope() = %q, want the one well-formed marker", got)
		}
		if got := BlockedByScopeFiles(text); !reflect.DeepEqual(got, []string{"a.go"}) {
			t.Fatalf("BlockedByScopeFiles() = %q, want [a.go]", got)
		}
	})
	t.Run("no_line", func(t *testing.T) {
		text := "blocked-by-scope: bad.go \u2014 no line\n"
		if got := BlockedByScope(text); len(got) != 0 {
			t.Fatalf("BlockedByScope() = %q, want none: a no-line marker stays out of the summary", got)
		}
		if got := BlockedByScopeFiles(text); !reflect.DeepEqual(got, []string{"bad.go"}) {
			t.Fatalf("BlockedByScopeFiles() = %q, want [bad.go] for the owned-files warning", got)
		}
	})
	t.Run("no_dash", func(t *testing.T) {
		text := "blocked-by-scope: bad.go:4 no dash\n"
		if got := BlockedByScope(text); len(got) != 0 {
			t.Fatalf("BlockedByScope() = %q, want none: a no-dash marker stays out of the summary", got)
		}
	})
	t.Run("windows_path_with_spaces", func(t *testing.T) {
		text := "blocked-by-scope: C:\\src\\a b.go:12 \u2014 edit three\n"
		if got := BlockedByScope(text); len(got) != 1 || got[0] != "blocked by scope: C:\\src\\a b.go:12 \u2014 edit three" {
			t.Fatalf("BlockedByScope() = %q, want the Windows path with spaces listed verbatim", got)
		}
	})
}

// TestFix2BlockedByScopeNoneStatements: a `blocked-by-scope: none`
// statement, in each spelling workers write, is not a marker in either
// reader (summary, verify skip, owned-files warning).
func TestFix2BlockedByScopeNoneStatements(t *testing.T) {
	for _, tc := range []struct{ name, text string }{
		{"none", "blocked-by-scope: none\n"},
		{"None_dot", "blocked-by-scope: None. The gate passes as-is.\n"},
		{"none_dash", "blocked-by-scope: none \u2014 nothing blocked\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := BlockedByScope(tc.text); len(got) != 0 {
				t.Fatalf("BlockedByScope() = %q, want none for a none statement", got)
			}
			if got := BlockedByScopeFiles(tc.text); len(got) != 0 {
				t.Fatalf("BlockedByScopeFiles() = %q, want none for a none statement", got)
			}
		})
	}
}

// TestSoh44BlockedByScopeFiles covers the file part extraction the
// owned-files warning matches on, outside fenced examples.
func TestSoh44BlockedByScopeFiles(t *testing.T) {
	text := "- [partial] fix\nblocked-by-scope: internal/wait/report_warnings.go:10 — smallest change\n" +
		"blocked-by-scope: internal/wait/no_line.go — no line number\n" +
		"blocked-by-scope: internal/wait/first.go:10 — see internal/core/second.go:5 — two paths\n" +
		"```\nblocked-by-scope: fenced.go:1 — hidden\n```\n" +
		"- plain prose without a marker\n"
	want := []string{"internal/wait/report_warnings.go", "internal/wait/no_line.go", "internal/wait/first.go"}
	if got := BlockedByScopeFiles(text); !reflect.DeepEqual(got, want) {
		t.Fatalf("BlockedByScopeFiles() = %q, want %q", got, want)
	}
}
