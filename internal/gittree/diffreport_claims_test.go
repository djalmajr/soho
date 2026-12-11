package gittree_test

// SOH-541: the uncited-changed file claim check. A worker-attributable
// worktree change the report's Files changed section does not cite is named in
// the uncited_changed field and one bounded warning; the existing
// cited-unchanged check keeps its behavior, and a report without a recognized
// section stays silent.

import (
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/djalmajr/soho/internal/gittree"
	"github.com/djalmajr/soho/internal/platform"
)

// The claim comparison takes the selected system, so the win32 fold and the
// POSIX case-sensitive rule run on every host: the same table proves both
// without a Windows machine.
func TestClaimCoversBySystem(t *testing.T) {
	type claim struct {
		path   string
		folder bool
	}
	index := func(goos string, claims ...claim) map[string]bool {
		out := map[string]bool{}
		for _, c := range claims {
			key := platform.CanonPath(c.path, goos)
			out[key] = out[key] || c.folder
		}
		return out
	}
	cases := []struct {
		name   string
		goos   string
		file   string
		claims []claim
		want   bool
	}{
		{"win32 exact folds case and separators", "win32", "src/a.go", []claim{{`SRC\A.GO`, false}}, true},
		{"win32 exact folds the changed path too", "win32", "SRC/A.GO", []claim{{"src/a.go", false}}, true},
		{"win32 ancestor folds case", "win32", "src/sub/a.go", []claim{{"SRC", true}}, true},
		{"win32 ancestor folds the changed path too", "win32", "SRC/Sub/A.GO", []claim{{"src", true}}, true},
		{"win32 neighboring prefix is not an ancestor", "win32", "src2/a.go", []claim{{"src", true}}, false},
		{"win32 ancestor needs the folder marker", "win32", "src/a.go", []claim{{"src", false}}, false},
		{"win32 root folder covers the tree", "win32", "src/a.go", []claim{{".", true}}, true},
		{"win32 backslash is a separator", "win32", "src/a.go", []claim{{`src\a.go`, false}}, true},
		{"posix exact keeps its spelling", "darwin", "src/a.go", []claim{{"src/a.go", false}}, true},
		{"posix exact is case-sensitive", "darwin", "src/a.go", []claim{{"SRC/A.GO", false}}, false},
		{"posix ancestor is case-sensitive", "linux", "src/sub/a.go", []claim{{"SRC", true}}, false},
		{"posix ancestor", "darwin", "src/sub/a.go", []claim{{"src", true}}, true},
		{"posix neighboring prefix is not an ancestor", "linux", "src2/a.go", []claim{{"src", true}}, false},
		{"posix backslash is a name character", "darwin", "src/a.go", []claim{{`src\a.go`, false}}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := gittree.ClaimCovers(index(tc.goos, tc.claims...), tc.file, tc.goos); got != tc.want {
				t.Fatalf("ClaimCovers(%v, %q, %q) = %v; want %v", tc.claims, tc.file, tc.goos, got, tc.want)
			}
		})
	}
}

func TestDiffReportUncitedChangedClaims(t *testing.T) {
	cases := []struct {
		name    string
		owned   string
		report  string
		edits   []string
		prior   []string
		uncited any
		cited   any
		warn    []string
		quiet   []string
	}{
		{
			name:   "exact claims cover every change",
			report: "Completed.\n\n## Files changed\n- `src/a.go`\n- `src/b.go`\n",
			edits:  []string{"src/a.go", "src/b.go"},
			quiet:  []string{"omits worktree changes", "cites files the tree shows unchanged"},
		},
		{
			name:    "an omitted change is reported once",
			report:  "Completed.\n\n## Files changed\n- `src/b.go`\n",
			edits:   []string{"src/a.go", "src/b.go"},
			uncited: []any{"src/a.go"},
			warn:    []string{"report of 'worker' omits worktree changes it did not cite: src/a.go"},
		},
		{
			name:    "several omitted changes are sorted",
			report:  "Completed.\n\n## Files changed\n- nothing to add\n",
			edits:   []string{"src/b.go", "src/a.go"},
			uncited: []any{"src/a.go", "src/b.go"},
		},
		{
			name:   "an existing directory claim covers its files",
			report: "Completed.\n\n## Files changed\n- `src/`\n",
			edits:  []string{"src/a.go", "src/b.go"},
			quiet:  []string{"omits worktree changes"},
		},
		{
			name:    "a directory without the folder marker covers nothing",
			report:  "Completed.\n\n## Files changed\n- `src`\n",
			edits:   []string{"src/a.go"},
			uncited: []any{"src/a.go"},
		},
		{
			name:    "a directory that does not exist covers nothing",
			report:  "Completed.\n\n## Files changed\n- `missing/`\n",
			edits:   []string{"src/a.go"},
			uncited: []any{"src/a.go"},
		},
		{
			name:    "an explicit section without citations leaves the changes uncited",
			report:  "Completed.\n\n## Files changed\n- nothing to add\n",
			edits:   []string{"src/a.go"},
			uncited: []any{"src/a.go"},
		},
		{
			name:   "a report without the section stays silent",
			report: "Completed `src/a.go`.\n",
			edits:  []string{"src/a.go"},
			quiet:  []string{"omits worktree changes"},
		},
		{
			name:   "a fenced example is not a section",
			report: "Completed.\n\n```\n## Files changed\n- `src/a.go`\n```\n",
			edits:  []string{"src/a.go"},
			quiet:  []string{"omits worktree changes"},
		},
		{
			name:   "a nested Forbidden example is not a section",
			report: "## Forbidden\n### Examples\n#### Files changed\n- `src/a.go`\n",
			edits:  []string{"src/a.go"},
			quiet:  []string{"omits worktree changes", "cites files the tree shows unchanged"},
		},
		{
			name:    "a peer heading ends Forbidden scope",
			report:  "## Forbidden\n### Files changed\n- `src/a.go`\n## Files changed\n",
			edits:   []string{"src/a.go"},
			uncited: []any{"src/a.go"},
		},
		{
			name:    "a real section ignores claims in nested Forbidden scope",
			report:  "## Files changed\n- `src/b.go`\n### Forbidden\n#### Files changed\n- `src/a.go`\n",
			edits:   []string{"src/a.go", "src/b.go"},
			uncited: []any{"src/a.go"},
		},
		{
			name:   "a peer note after a nested example does not cite an unchanged file",
			report: "## Files changed\n- `src/b.go`\n### Forbidden\n#### Files changed\n### Notes\n- See `src/a.go`.\n",
			edits:  []string{"src/b.go"},
			quiet:  []string{"omits worktree changes", "cites files the tree shows unchanged"},
		},
		{
			name:    "a peer note after a nested example does not cover an omitted edit",
			report:  "## Files changed\n- `src/b.go`\n### Forbidden\n#### Files changed\n### Notes\n- See `src/a.go`.\n",
			edits:   []string{"src/a.go", "src/b.go"},
			uncited: []any{"src/a.go"},
		},
		{
			name:    "escaping and wrong-tree tokens cite nothing",
			report:  "Completed.\n\n## Files changed\n- `../src/a.go`\n- `/outside-tree/src/a.go`\n",
			edits:   []string{"src/a.go"},
			uncited: []any{"src/a.go"},
		},
		{
			name:   "an absolute in-tree claim cites its file",
			report: "Completed.\n\n## Files changed\n- `%TREE%/src/a.go`\n",
			edits:  []string{"src/a.go"},
			quiet:  []string{"omits worktree changes"},
		},
		{
			name:   "the existing cited-unchanged warning is kept",
			report: "Completed.\n\n## Files changed\n- `src/a.go`\n- `src/b.go`\n",
			edits:  []string{"src/b.go"},
			cited:  []any{"src/a.go"},
			warn:   []string{"report of 'worker' cites files the tree shows unchanged: src/a.go"},
			quiet:  []string{"omits worktree changes"},
		},
		{
			name:   "a pre-existing dirty path is not attributed",
			report: "Completed.\n\n## Files changed\n- `src/b.go`\n",
			edits:  []string{"src/a.go", "src/b.go"},
			prior:  []string{"src/a.go"},
			quiet:  []string{"omits worktree changes"},
		},
		{
			name:    "an outside-Owned change is still an omission",
			owned:   "# Owned files\n- src/a.go\n",
			report:  "Completed.\n\n## Files changed\n- `src/a.go`\n",
			edits:   []string{"src/b.go"},
			uncited: []any{"src/b.go"},
			cited:   []any{"src/a.go"},
			warn:    []string{"omits worktree changes it did not cite: src/b.go", "outside its Owned files: src/b.go"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			owned := tc.owned
			if owned == "" {
				owned = "# Owned files\n- src/\n"
			}
			f := newDiffFixture(t, owned, tc.report, "implementer")
			if strings.Contains(tc.report, "%TREE%") {
				diffWrite(t, f.report, strings.ReplaceAll(tc.report, "%TREE%", f.tree))
			}
			for _, name := range tc.edits {
				diffWrite(t, filepath.Join(f.tree, filepath.FromSlash(name)), "changed "+name+"\n")
			}
			for _, name := range tc.prior {
				old := time.Unix(1700000000, 0) // before the fixture's brief cutoff
				if err := os.Chtimes(filepath.Join(f.tree, filepath.FromSlash(name)), old, old); err != nil {
					t.Fatal(err)
				}
			}
			value, _, stderr := f.wait(t)
			if tc.uncited == nil {
				if value["uncited_changed"] != nil {
					t.Fatalf("uncited_changed=%v, want none", value["uncited_changed"])
				}
			} else if !reflect.DeepEqual(value["uncited_changed"], tc.uncited) {
				t.Fatalf("uncited_changed=%v, want %v", value["uncited_changed"], tc.uncited)
			}
			if tc.cited == nil {
				if value["cited_unchanged"] != nil {
					t.Fatalf("cited_unchanged=%v, want none", value["cited_unchanged"])
				}
			} else if !reflect.DeepEqual(value["cited_unchanged"], tc.cited) {
				t.Fatalf("cited_unchanged=%v, want %v", value["cited_unchanged"], tc.cited)
			}
			for _, want := range tc.warn {
				if !strings.Contains(stderr, want) {
					t.Fatalf("stderr %q lacks %q", stderr, want)
				}
			}
			for _, unwanted := range tc.quiet {
				if strings.Contains(stderr, unwanted) {
					t.Fatalf("stderr %q carries %q", stderr, unwanted)
				}
			}
		})
	}
}

// The uncited_changed array is complete while its warning is capped at ten
// names, like the existing outside-Owned warning.
func TestDiffReportUncitedChangedWarningIsBounded(t *testing.T) {
	f := newDiffFixture(t, "# Owned files\n- src/\n", "Completed.\n\n## Files changed\n- `src/a.go`\n", "implementer")
	diffWrite(t, filepath.Join(f.tree, "src", "a.go"), "changed\n")
	for i := 0; i < 12; i++ {
		diffWrite(t, filepath.Join(f.tree, "other", fmt.Sprintf("f%02d.txt", i)), "new\n")
	}
	value, _, stderr := f.wait(t)
	uncited, ok := value["uncited_changed"].([]any)
	if !ok || len(uncited) != 12 || uncited[0] != "other/f00.txt" || uncited[11] != "other/f11.txt" {
		t.Fatalf("uncited_changed=%v, want the 12 sorted names", value["uncited_changed"])
	}
	if !strings.Contains(stderr, "omits worktree changes it did not cite: other/f00.txt") || !strings.Contains(stderr, ", … (+2 more)") || strings.Contains(stderr, "f10.txt") {
		t.Fatalf("warning not bounded: %q", stderr)
	}
}

// Committed-only drift joins the cited-unchanged widening, never the worker
// claim set the uncited check reads.
func TestDiffReportUncitedChangedIgnoresCommittedDrift(t *testing.T) {
	f := newDiffFixture(t, "# Owned files\n- src/\n", "Completed.\n\n## Files changed\n- `src/b.go`\n", "implementer")
	diffWrite(t, filepath.Join(f.tree, "scripts", "x.sh"), "committed\n")
	diffFixtureGit(t, f, "add", "scripts/x.sh")
	diffFixtureGit(t, f, "commit", "-m", "orchestrator")
	diffWrite(t, filepath.Join(f.tree, "src", "b.go"), "worker edit\n")
	value, _, stderr := f.wait(t)
	if !reflect.DeepEqual(value["committed_during_task"], []any{"scripts/x.sh"}) {
		t.Fatalf("committed_during_task=%v", value["committed_during_task"])
	}
	if value["uncited_changed"] != nil || strings.Contains(stderr, "omits worktree changes") {
		t.Fatalf("committed drift counted as a worker claim: value=%v stderr=%q", value, stderr)
	}
}

// [E6] SOH-684: the three bare Skedly items end to end through settle: a
// worktree that changed exactly those files produces no omits warning.
func TestDiffReportUncitedChangedBareClaimsCoverEdits(t *testing.T) {
	report := "Completed.\n\n## Files changed\n" +
		"- playwright.config.ts — added the e2e config\n" +
		"- package.json — added the test script\n" +
		"- .github/workflows/e2e.yaml — runs e2e in CI\n"
	owned := "# Owned files\n- playwright.config.ts\n- package.json\n- .github/\n"
	f := newDiffFixture(t, owned, report, "implementer")
	for _, name := range []string{"playwright.config.ts", "package.json", ".github/workflows/e2e.yaml"} {
		diffWrite(t, filepath.Join(f.tree, filepath.FromSlash(name)), "changed "+name+"\n")
	}
	value, _, stderr := f.wait(t)
	if value["uncited_changed"] != nil || value["cited_unchanged"] != nil {
		t.Fatalf("[E6] value=%v, want no uncited or cited-unchanged files", value)
	}
	if strings.Contains(stderr, "omits worktree changes") || strings.Contains(stderr, "cites files the tree shows unchanged") {
		t.Fatalf("[E6] stderr=%q carries a false warning", stderr)
	}
}

// [E2] settle level: a sentence item is prose, so the README edit it never
// names as a first token stays uncited.
func TestDiffReportUncitedChangedBareSentenceStaysUncited(t *testing.T) {
	f := newDiffFixture(t, "# Owned files\n- README.md\n", "Completed.\n\n## Files changed\n- Updated the README to explain setup\n", "implementer")
	diffWrite(t, filepath.Join(f.tree, "README.md"), "changed\n")
	value, _, stderr := f.wait(t)
	if !reflect.DeepEqual(value["uncited_changed"], []any{"README.md"}) || !strings.Contains(stderr, "omits worktree changes it did not cite: README.md") {
		t.Fatalf("[E2] uncited_changed=%v stderr=%q", value["uncited_changed"], stderr)
	}
}

// A file the dispatch snapshot recorded and the worker removed is a
// snapshot-only change: it is in the task diff, so an uncited removal is
// reported.
func TestDiffReportUncitedChangedSnapshotOnly(t *testing.T) {
	f := newDiffFixture(t, "# Owned files\n- src/\n", "Completed.\n\n## Files changed\n- `src/b.go`\n", "implementer")
	scratch := filepath.Join(f.tree, "scratch.txt")
	diffWrite(t, scratch, "dispatch dirt\n")
	gittree.Preserve(f.sidecar, gittree.Snapshot(f.env, f.tree))
	if err := os.Remove(scratch); err != nil {
		t.Fatal(err)
	}
	diffWrite(t, filepath.Join(f.tree, "src", "b.go"), "worker edit\n")
	value, _, stderr := f.wait(t)
	if !reflect.DeepEqual(value["uncited_changed"], []any{"scratch.txt"}) || !strings.Contains(stderr, "omits worktree changes it did not cite: scratch.txt") {
		t.Fatalf("uncited_changed=%v stderr=%q", value["uncited_changed"], stderr)
	}
}

// SOH-684 review F1: a bare folder claim covers the files changed under it.
func TestDiffBareFolderClaimCoversChangedFiles(t *testing.T) {
	report := "Completed.\n\n## Files changed\n- docs/ — updated the docs\n"
	f := newDiffFixture(t, "# Owned files\n- docs/\n", report, "implementer")
	diffWrite(t, filepath.Join(f.tree, "docs", "a.md"), "x\n")
	value, _, stderr := f.wait(t)
	if value["uncited_changed"] != nil || strings.Contains(stderr, "omits worktree changes") {
		t.Fatalf("bare folder claim did not cover docs/a.md: value=%v stderr=%q", value, stderr)
	}
}
