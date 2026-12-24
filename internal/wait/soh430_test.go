package wait

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/platform"
)

// soh430Registry writes a copies.tsv in sd with one copy owned by owner
// and returns the copy path.
func soh430Registry(t *testing.T, sd, owner string) string {
	t.Helper()
	copyDir := filepath.Join(sd, "copyA")
	if err := os.MkdirAll(filepath.Join(copyDir, "logs"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(copyDir, "logs", "run.log"), []byte("log\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	rows := []core.CopyRow{{Path: copyDir, Owner: owner, Pane: "p1", Created: "2026-01-01T00:00:00Z", Source: "-", Origin: "mutation-copy"}}
	if err := core.WriteCopies(sd, rows); err != nil {
		t.Fatal(err)
	}
	return copyDir
}

// soh430Warnings is the settle that keeps nothing (SOHO_NOWRITE=1), through
// the function wait calls: its warning only names the first cited path.
func soh430Warnings(t *testing.T, agent, text, sd string) []ReportWarning {
	t.Helper()
	kept, warnings := settleCopyEvidence(sd, agent, filepath.Join(sd, "reports", "worker.md"), text, &core.Config{}, platform.Env{"SOHO_NOWRITE": "1"}, "")
	if kept != 0 {
		t.Fatalf("a settle under SOHO_NOWRITE=1 kept %d files", kept)
	}
	return warnings
}

// TestSoh430OwnCopyCitationWarnsOnce: a report citing paths inside its
// own registered copy earns exactly one warning naming the first cited
// path (without its :line) and saying the copy is removed at release
// (E3).
func TestSoh430OwnCopyCitationWarnsOnce(t *testing.T) {
	sd := t.TempDir()
	copyDir := soh430Registry(t, sd, "worker")
	first := filepath.Join(copyDir, "logs", "run.log")
	text := "- first `" + first + ":12` and again `" + first + "`\n" +
		"- second `" + filepath.Join(copyDir, "logs", "other.log") + "`\n"
	got := soh430Warnings(t, "worker", text, sd)
	if len(got) != 1 {
		t.Fatalf("warnings = %v, want exactly one per report", got)
	}
	if got[0].Kind != WarningCopyEvidence {
		t.Fatalf("kind = %q, want %q", got[0].Kind, WarningCopyEvidence)
	}
	for _, want := range []string{first, "removed at release", "beside the report"} {
		if !strings.Contains(got[0].Message, want) {
			t.Fatalf("warning %q lacks %q", got[0].Message, want)
		}
	}
	if strings.Contains(got[0].Message, "other.log") {
		t.Fatalf("warning %q names a second cited path; want the first only", got[0].Message)
	}
}

// TestSoh430OtherCopyAndNoCopyStaySilent (E3 control): a path in another
// agent's copy, in an ownerless copy, in a sibling directory sharing the
// copy's prefix, or with no registry at all warns nothing.
func TestSoh430OtherCopyAndNoCopyStaySilent(t *testing.T) {
	sd := t.TempDir()
	copyDir := soh430Registry(t, sd, "other-worker")
	cited := filepath.Join(copyDir, "logs", "run.log")
	text := "- cited `" + cited + "`\n"
	if got := soh430Warnings(t, "worker", text, sd); len(got) != 0 {
		t.Fatalf("another agent's copy warned: %v", got)
	}
	rows := []core.CopyRow{{Path: copyDir, Owner: "-", Pane: "p1", Created: "c", Source: "-", Origin: "mutation-copy"}}
	if got := CopyEvidenceWarnings("worker", text, rows); len(got) != 0 {
		t.Fatalf("ownerless copy warned: %v", got)
	}
	if got := soh430Warnings(t, "worker", text, t.TempDir()); len(got) != 0 {
		t.Fatalf("no registry warned: %v", got)
	}
	sibling := copyDir + "-evil"
	rows = []core.CopyRow{{Path: copyDir, Owner: "worker", Pane: "p1", Created: "c", Source: "-", Origin: "mutation-copy"}}
	siblingText := "- cited `" + filepath.Join(sibling, "logs", "run.log") + "`\n"
	if got := CopyEvidenceWarnings("worker", siblingText, rows); len(got) != 0 {
		t.Fatalf("prefix-sibling path warned: %v", got)
	}
}

// TestSoh430CitedPathMaskedShapesStaySilent (F5): a cited path inside a
// fenced code block or inside an HTML comment earns no warning; only
// visible citations count.
func TestSoh430CitedPathMaskedShapesStaySilent(t *testing.T) {
	sd := t.TempDir()
	copyDir := soh430Registry(t, sd, "worker")
	cited := filepath.Join(copyDir, "logs", "run.log")
	for name, text := range map[string]string{
		"fenced":            "```\n- cited `" + cited + "`\n```\n",
		"comment":           "<!-- cited `" + cited + "` -->\n- [done] nothing cited\n",
		"multiline-comment": "<!--\n`" + cited + "`\n-->\n- [done] nothing cited\n",
	} {
		t.Run(name, func(t *testing.T) {
			if got := soh430Warnings(t, "worker", text, sd); len(got) != 0 {
				t.Fatalf("hidden citation warned: %v", got)
			}
		})
	}
}

// TestSoh430CitedPathRangeTailAndCommaSplit (F5): a `:12-20` tail is
// stripped so the warning names the clean path, and a comma-joined pair
// splits into separate tokens so the warning names the first path alone,
// never the joined token.
func TestSoh430CitedPathRangeTailAndCommaSplit(t *testing.T) {
	sd := t.TempDir()
	copyDir := soh430Registry(t, sd, "worker")
	first := filepath.Join(copyDir, "logs", "run.log")
	second := filepath.Join(copyDir, "logs", "other.log")
	cases := []struct{ name, text, absent string }{
		{"range-tail", "- cited `" + first + ":12-20`\n", ":12-20"},
		{"comma-joined", "- cited `" + first + "," + second + "`\n", second},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := soh430Warnings(t, "worker", tc.text, sd)
			if len(got) != 1 {
				t.Fatalf("warnings = %v, want exactly one", got)
			}
			if !strings.Contains(got[0].Message, "'"+first+"'") {
				t.Fatalf("warning %q does not name the clean first path %q", got[0].Message, first)
			}
			if tc.absent != "" && strings.Contains(got[0].Message, tc.absent) {
				t.Fatalf("warning %q still carries %q", got[0].Message, tc.absent)
			}
		})
	}
}

// soh430SettleFixture builds a metrics fixture (worker implementer)
// whose report cites first inside its own registered copy in sd. The cited
// log is not there: one that is there is kept, with no warning (SOH-838).
func soh430SettleFixture(t *testing.T) (*metricsFixture, string) {
	t.Helper()
	m := newMetricsFixture(t, "off", metricsImplementerRoster, "# Report\n", metricsBriefBackend, "")
	copyDir := soh430Registry(t, m.sd, "worker")
	first := filepath.Join(copyDir, "logs", "missing.log")
	body := "# Report\n\n- [done] cited `" + first + "`\n"
	if err := os.WriteFile(m.report, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return m, first
}

// TestSoh430SettleWarnsForOwnCopyCitation (F3): the settle consumer
// itself emits exactly one copy-evidence warning naming the cited path
// inside the worker's own registered copy. Deleting the settle loop in
// wait.go (mutant D) must fail this test.
func TestSoh430SettleWarnsForOwnCopyCitation(t *testing.T) {
	m, first := soh430SettleFixture(t)
	_, stderr, code := m.run(t)
	if code != 0 {
		t.Fatalf("code=%d stderr=%q", code, stderr)
	}
	if n := strings.Count(stderr, "inside a mutation copy registered"); n != 1 {
		t.Fatalf("copy-evidence warnings on stderr = %d, want 1: %q", n, stderr)
	}
	if !strings.Contains(stderr, first) || !strings.Contains(stderr, "removed at release") {
		t.Fatalf("warning lacks cited path or release clause: %q", stderr)
	}
}

// TestSoh430SettleCopyWarningOncePerReportSecondWaitSilent (F2): a
// second wait on the same report repeats no copy-evidence warning; the
// `-warned` marker gates it once per report like the partial warning.
func TestSoh430SettleCopyWarningOncePerReportSecondWaitSilent(t *testing.T) {
	m, _ := soh430SettleFixture(t)
	if _, stderr, code := m.run(t); code != 0 {
		t.Fatalf("first run code=%d stderr=%q", code, stderr)
	} else if n := strings.Count(stderr, "inside a mutation copy registered"); n != 1 {
		t.Fatalf("first wait copy-evidence warnings = %d, want 1: %q", n, stderr)
	}
	_, stderr, code := m.run(t)
	if code != 0 {
		t.Fatalf("second run code=%d stderr=%q", code, stderr)
	}
	if n := strings.Count(stderr, "inside a mutation copy registered"); n != 0 {
		t.Fatalf("second wait repeated the copy-evidence warning %d times: %q", n, stderr)
	}
}

// TestSoh430DotDotEscapeAndSymlinkedRegistry: a cited path whose `..`
// segments escape the copy never warns, and a symlinked copies.tsv is
// never followed (the settled read abstains) (E3, hostile).
func TestSoh430DotDotEscapeAndSymlinkedRegistry(t *testing.T) {
	sd := t.TempDir()
	copyDir := soh430Registry(t, sd, "worker")
	rows := []core.CopyRow{{Path: copyDir, Owner: "worker", Pane: "p1", Created: "c", Source: "-", Origin: "mutation-copy"}}
	for _, cited := range []string{
		filepath.Join(copyDir, "..", "outside.log"),
		copyDir + "/logs/../../outside.log",
	} {
		text := "- cited `" + cited + "`\n"
		if got := CopyEvidenceWarnings("worker", text, rows); len(got) != 0 {
			t.Fatalf("escaping citation %q warned: %v", cited, got)
		}
	}

	// A symlinked registry: the bounded reader refuses it and settle
	// abstains, reading nothing through the link.
	realDir := t.TempDir()
	realCopy := soh430Registry(t, realDir, "worker")
	linkDir := t.TempDir()
	if err := os.Symlink(filepath.Join(realDir, "copies.tsv"), filepath.Join(linkDir, "copies.tsv")); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	text := "- cited `" + filepath.Join(realCopy, "logs", "run.log") + "`\n"
	if got := soh430Warnings(t, "worker", text, linkDir); len(got) != 0 {
		t.Fatalf("symlinked copies.tsv warned (it must never be followed): %v", got)
	}
}
