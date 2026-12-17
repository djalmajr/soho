package wait

// SOH-783 item 2: a citation that is not a file at the worktree root is
// tried against the resolution bases — the brief's Owned files (the
// caller's variadic bases) and the report's own Files changed paths —
// before the "not a file in the worktree" warning stands.

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/jsonjs"
	"github.com/djalmajr/soho/internal/taskreport"
)

// soh783Tree writes the fixture worktree of the given slash-separated
// files and returns its root.
func soh783Tree(t *testing.T, files map[string]string) string {
	t.Helper()
	root := t.TempDir()
	for rel, content := range files {
		path := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

// soh783Lines renders n one-word lines ending in a newline.
func soh783Lines(n int) string {
	lines := make([]string, n)
	for i := range lines {
		lines[i] = "line"
	}
	return strings.Join(lines, "\n") + "\n"
}

// TestSoh783CitationOwnedBaseResolves: a report citing `tests/foo.ts:12`
// with the brief's Owned `packages/ui/tests/foo.ts` does not warn (the
// caller hands the Owned files in as bases); a citation that resolves
// nowhere still warns; a hostile `..` Owned base is dropped, so it
// neither rescues the nowhere citation nor opens anything outside the
// root.
func TestSoh783CitationOwnedBaseResolves(t *testing.T) {
	root := soh783Tree(t, map[string]string{
		"packages/ui/tests/foo.ts": soh783Lines(20),
	})
	got := CitationWarnings("worker", "# Report\n\n- subpackage-relative `tests/foo.ts:12`.\n", root, "packages/ui/tests/foo.ts")
	if len(got) != 0 {
		t.Fatalf("warnings = %v, want none: the citation resolves under the Owned file's directory chain", got)
	}
	nowhere := "# Report\n\n- nowhere `nope/nothere.ts:1`.\n"
	got = CitationWarnings("worker", nowhere, root, "packages/ui/tests/foo.ts")
	if len(got) != 1 || !strings.Contains(got[0].Message, "`nope/nothere.ts:1`") {
		t.Fatalf("warnings = %v, want exactly the nowhere citation", got)
	}
	// A hostile `..` Owned base is dropped: the nowhere citation still
	// warns, and no lookup can leave the worktree root.
	got = CitationWarnings("worker", nowhere, root, "../../outside/base.ts")
	if len(got) != 1 || !strings.Contains(got[0].Message, "`nope/nothere.ts:1`") {
		t.Fatalf("warnings = %v, want the nowhere citation to stand against a hostile base", got)
	}
}

// TestSoh783CitationFilesChangedBase: the report's own Files changed
// section is a resolution base without the caller supplying anything (the
// settle path hands CitationWarnings the report text alone): a citation
// relative to a changed file's directory chain — including a grandparent,
// the ancestor case — resolves, and a citation that resolves nowhere
// still warns.
func TestSoh783CitationFilesChangedBase(t *testing.T) {
	root := soh783Tree(t, map[string]string{
		"packages/ui/tests/foo.ts": soh783Lines(20),
		"packages/ui/other.go":     "package ui\n",
	})
	text := "# Report\n\n" +
		"- subpackage-relative `tests/foo.ts:12`.\n" +
		"- grandparent-relative `ui/other.go:1`.\n" +
		"- nowhere `nope/nothere.ts:1`.\n" +
		"## Files changed\n\n" +
		"- `packages/ui/tests/foo.ts:1` — the edited module.\n"
	got := CitationWarnings("worker", text, root)
	if len(got) != 1 || !strings.Contains(got[0].Message, "`nope/nothere.ts:1`") {
		t.Fatalf("warnings = %v, want exactly the nowhere citation", got)
	}
}

// TestSoh783CitationFilesChangedFenced: a Files changed path inside a
// fenced block is structure, not a base, so the subpackage-relative
// claim warns.
func TestSoh783CitationFilesChangedFenced(t *testing.T) {
	root := soh783Tree(t, map[string]string{"packages/ui/tests/foo.ts": soh783Lines(20)})
	text := "# Report\n\n" +
		"- claim `tests/foo.ts:12`.\n" +
		"## Files changed\n\n" +
		"```\n- `packages/ui/tests/foo.ts`\n```\n"
	got := CitationWarnings("worker", text, root)
	if len(got) != 1 || !strings.Contains(got[0].Message, "`tests/foo.ts:12`") {
		t.Fatalf("warnings = %v, want the fenced Files changed path to earn no base", got)
	}
}

// TestSoh783CitationHostileFilesChangedBasesWarn: an escaping and an
// absolute Files changed path are dropped as bases — the warning stands
// and no lookup can leave the worktree root.
func TestSoh783CitationHostileFilesChangedBasesWarn(t *testing.T) {
	root := soh783Tree(t, map[string]string{"packages/ui/tests/foo.ts": soh783Lines(20)})
	text := "# Report\n\n" +
		"- claim `tests/foo.ts:12`.\n" +
		"## Files changed\n\n" +
		"- `../outside/foo.ts`\n- `/etc/hosts`\n"
	got := CitationWarnings("worker", text, root)
	if len(got) != 1 || !strings.Contains(got[0].Message, "`tests/foo.ts:12`") {
		t.Fatalf("warnings = %v, want the claim to stand against hostile bases", got)
	}
}

// TestSoh783SettleOwnedBaseWiring: the production settle path — the
// settled report analysis, the entry AnalyzeReport serves with the same
// CitationWarnings wiring wait's settle path uses — hands the composed
// brief's Owned files to the citation check: a settled implementer
// report citing `tests/foo.ts:12`, whose citation resolves only through
// the composed brief's Owned file, gives no citation warning; the mirror
// case whose brief carries no Owned line warns. Mutant M1 (both settle
// call sites reduced to CitationWarnings(..., root)) fails this test.
func TestSoh783SettleOwnedBaseWiring(t *testing.T) {
	worktree := soh783Tree(t, map[string]string{"packages/ui/tests/foo.ts": soh783Lines(20)})
	sd := t.TempDir()
	if err := os.MkdirAll(filepath.Join(sd, "briefs"), 0o700); err != nil {
		t.Fatal(err)
	}
	report := filepath.Join(sd, "reports", "soh783.md")
	sidecar := fmt.Sprintf(`{"task_report":"stable/task.md","role":"implementer","submission":"accepted","arrival":"received","git_tree":%q}`, worktree)
	if err := os.WriteFile(filepath.Join(sd, "briefs", "soh783.dispatch.json"), []byte(sidecar), 0o600); err != nil {
		t.Fatal(err)
	}
	pointer := jsonjs.O("version", 1, "task_report", "stable/task.md", "current", report, "role", "implementer", "history", []any{})
	if err := taskreport.WriteTaskReportPointer(sd, "worker", pointer); err != nil {
		t.Fatal(err)
	}
	text := "# Report\n\n- subpackage-relative `tests/foo.ts:12`.\n"
	analyze := func(t *testing.T, brief string) []ReportWarning {
		t.Helper()
		if err := os.WriteFile(filepath.Join(sd, "briefs", "soh783.md"), []byte(brief), 0o600); err != nil {
			t.Fatal(err)
		}
		analysis := AnalyzeReport(ReportWarningContext{Agent: "worker", Report: report, Text: text, StateDir: sd, Role: "implementer", Env: soh544Env()})
		warnings := []ReportWarning{}
		for _, w := range analysis.Warnings {
			if w.Kind == WarningCitation {
				warnings = append(warnings, w)
			}
		}
		return warnings
	}
	t.Run("owned-base-resolves", func(t *testing.T) {
		if got := analyze(t, "# Brief\n\n## Owned files\n\n- `packages/ui/tests/foo.ts`\n"); len(got) != 0 {
			t.Fatalf("citation warnings = %v, want none: the composed brief's Owned file rescues the subpackage-relative claim", got)
		}
	})
	t.Run("mirror-without-owned-line-warns", func(t *testing.T) {
		got := analyze(t, "# Brief\n\n## Goal\n\nDo the work.\n")
		if len(got) != 1 || !strings.Contains(got[0].Message, "`tests/foo.ts:12`") {
			t.Fatalf("citation warnings = %v, want exactly the unrescued claim without the Owned line", got)
		}
	})
}

// TestSoh783ProbeSpanPastEndViaBase is the review's probe (correction
// F3): a citation resolved through a base keeps the length check — a
// span past the resolved file's end warns as at the baseline, naming
// the resolved path and its length.
func TestSoh783ProbeSpanPastEndViaBase(t *testing.T) {
	root := soh783Tree(t, map[string]string{"packages/ui/tests/foo.ts": soh783Lines(20)})
	got := CitationWarnings("worker", "# R\n\n- `tests/foo.ts:999`.\n", root, "packages/ui/tests/foo.ts")
	if len(got) == 0 {
		t.Fatalf("no warning for line 999 of a 20-line file resolved through a base")
	}
	if !strings.Contains(got[0].Message, "packages/ui/tests/foo.ts") || !strings.Contains(got[0].Message, "(20 lines)") {
		t.Fatalf("warnings = %v, want the span warning naming the resolved path and its length", got)
	}
}

// TestSoh783WaitSettleOwnedBaseWiring pins the wait settle call site
// itself (review F1 of round 2): WaitFor on a settled implementer report
// hands the composed brief's Owned files to the citation check, so a
// claim resolved only through an Owned file draws no warning, while the
// same report under a brief without an Owned line warns once. Dropping
// OwnedFilesFromBrief at the wait.go settle call (mutant M1b) fails it.
func TestSoh783WaitSettleOwnedBaseWiring(t *testing.T) {
	run := func(t *testing.T, brief string) string {
		t.Helper()
		worktree := soh783Tree(t, map[string]string{"packages/ui/tests/foo.ts": soh783Lines(20)})
		// The roster's cwd column (the citation root without a sidecar)
		// is the worker's tree.
		roster := strings.Replace(metricsImplementerRoster, "anthropic\t\t\t", "anthropic\t\t"+worktree+"\t", 1)
		m := newMetricsFixture(t, "off", roster, "# Report\n\n- [done] subpackage-relative `tests/foo.ts:12`.\n", brief, "")
		_, stderr, code := m.run(t)
		if code != 0 {
			t.Fatalf("code=%d stderr=%q", code, stderr)
		}
		return stderr
	}
	t.Run("owned-base-resolves", func(t *testing.T) {
		if stderr := run(t, "# Brief\n\n## Owned files\n\n- `packages/ui/tests/foo.ts`\n"); strings.Contains(stderr, "tests/foo.ts:12") {
			t.Fatalf("wait warned about a claim the Owned file resolves: %q", stderr)
		}
	})
	t.Run("mirror-without-owned-line-warns", func(t *testing.T) {
		if stderr := run(t, "# Brief\n\n## Goal\n\nDo the work.\n"); strings.Count(stderr, "`tests/foo.ts:12`") != 1 {
			t.Fatalf("wait did not warn once about the unrescued claim: %q", stderr)
		}
	})
}
