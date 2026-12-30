package wait

// SOH-1017: a report a settle already read is not pending work. The
// settle mark (wait/<agent>.report-read: path + ReportIdentity) and an
// acceptance record answer AlreadyCompleteReport before the recorded
// role's final form, which stays the rule for a report nobody read.

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/platform"
)

const readReportPortuguese = "# Relatório\n\n## Arquivos alterados\n\n- internal/wait/wake.go — mudança\n\n<!-- soho:report-complete -->\n"

const readReportListItem = "# Report\n\n- Files changed: internal/wait/wake.go\n\n<!-- soho:report-complete -->\n"

type readReportState struct {
	sd     string
	ctx    *core.Config
	env    platform.Env
	report string
}

func newReadReportState(t *testing.T, role, body string) *readReportState {
	t.Helper()
	sd := t.TempDir()
	if err := os.MkdirAll(filepath.Join(sd, "wait"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(sd, "reports"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sd, "agents.tsv"), []byte("worker\tp0a\tclaude\t"+role+"\t\t\t\t\t\t\t\t\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	report := filepath.Join(sd, "reports", "worker.md")
	if err := os.WriteFile(report, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sd, "last-report-worker"), []byte(report+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return &readReportState{sd: sd, ctx: &core.Config{Entries: map[string]core.ConfigEntry{}}, env: platform.Env{"SOHO_TRANSPORT": "hc"}, report: report}
}

func (s *readReportState) complete(t *testing.T) (string, bool, bool) {
	t.Helper()
	return alreadyCompleteReportRead(s.sd, "worker", s.ctx, func() platform.Env { return s.env })
}

func (s *readReportState) seedMark(t *testing.T, report string) {
	t.Helper()
	id, ok := ReportIdentity(s.sd, "worker", report)
	if !ok {
		t.Fatal("ReportIdentity failed for seeded report")
	}
	writeWaitFile(s.sd, "worker", reportReadMarker, report+"\t"+id+"\n")
}

func (s *readReportState) rewrite(t *testing.T, body string) {
	t.Helper()
	if err := os.WriteFile(s.report, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestReadReportMarkMakesNonFinalFormAlreadyComplete(t *testing.T) {
	s := newReadReportState(t, "implementer", readReportPortuguese)
	if _, read, complete := s.complete(t); complete || read {
		t.Fatalf("unread Portuguese report complete=%v read=%v, want pending", complete, read)
	}
	s.seedMark(t, s.report)
	report, read, complete := s.complete(t)
	if !complete || !read || report != s.report {
		t.Fatalf("marked Portuguese report = %q read=%v complete=%v, want complete and read", report, read, complete)
	}
}

func TestReadReportMarkIdentityMismatchIsPending(t *testing.T) {
	s := newReadReportState(t, "implementer", readReportPortuguese)
	s.seedMark(t, s.report)
	s.rewrite(t, "# Relatório\n\n## Arquivos alterados\n\n- internal/wait/wake.go — outra mudança\n\n<!-- soho:report-complete -->\n")
	if _, read, complete := s.complete(t); complete || read {
		t.Fatalf("rewritten report complete=%v read=%v, want pending (identity changed)", complete, read)
	}
}

func TestReadReportListItemFormNeedsMark(t *testing.T) {
	s := newReadReportState(t, "implementer", readReportListItem)
	if _, _, complete := s.complete(t); complete {
		t.Fatal("- Files changed: list item counted as the section without a mark")
	}
	s.seedMark(t, s.report)
	if _, read, complete := s.complete(t); !complete || !read {
		t.Fatalf("marked list-item report read=%v complete=%v, want complete and read", read, complete)
	}
}

func TestReadReportMalformedMarksCountAbsent(t *testing.T) {
	for _, tc := range []struct{ name, mark string }{
		{"garbage", "garbage\n"},
		{"empty", ""},
		{"non-hex identity", "/x\tzzzz\n"},
		{"short identity", "/x\t" + strings.Repeat("a", 63) + "\n"},
		{"two fields, wrong path", "/some/other/report.md\t" + strings.Repeat("a", 64) + "\n"},
		{"three fields", "/x\t" + strings.Repeat("a", 64) + "\textra\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newReadReportState(t, "implementer", readReportPortuguese)
			writeWaitFile(s.sd, "worker", reportReadMarker, tc.mark)
			if _, read, complete := s.complete(t); complete || read {
				t.Fatalf("malformed mark %q counted complete", tc.mark)
			}
		})
	}
}

func TestReadReportAcceptedRecordMakesAlreadyComplete(t *testing.T) {
	s := newReadReportState(t, "implementer", readReportPortuguese)
	if err := os.MkdirAll(filepath.Join(s.sd, "accepted"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(s.sd, "accepted", "worker"), []byte(s.report+"\t2026-12-30T06:29:15Z\tkeep: reason\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	report, read, complete := s.complete(t)
	if !complete || !read || report != s.report {
		t.Fatalf("accepted report = %q read=%v complete=%v, want complete and read", report, read, complete)
	}
}

func TestReadReportMalformedAcceptedRecordsCountAbsent(t *testing.T) {
	for _, tc := range []struct{ name, record string }{
		{"other path", "/some/other/report.md\t2026-12-30T06:29:15Z\n"},
		{"bad time", "/x\tnot-a-time\n"},
		{"no time", "/x\n"},
		{"two lines", "/x\t2026-12-30T06:29:15Z\nextra\t2026-12-30T06:29:15Z\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newReadReportState(t, "implementer", readReportPortuguese)
			if err := os.MkdirAll(filepath.Join(s.sd, "accepted"), 0o700); err != nil {
				t.Fatal(err)
			}
			record := strings.Replace(tc.record, "/x", s.report, 1)
			if err := os.WriteFile(filepath.Join(s.sd, "accepted", "worker"), []byte(record), 0o600); err != nil {
				t.Fatal(err)
			}
			if _, read, complete := s.complete(t); complete || read {
				t.Fatalf("malformed accepted record counted complete")
			}
		})
	}
}

func TestReadReportMarkForOtherPathIsPending(t *testing.T) {
	s := newReadReportState(t, "implementer", readReportPortuguese)
	s.seedMark(t, s.report)
	// A new dispatch points at another path: the mark names the old one.
	if err := os.WriteFile(filepath.Join(s.sd, "last-report-worker"), []byte(filepath.Join(s.sd, "reports", "worker-2.md")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, read, complete := s.complete(t); complete || read {
		t.Fatalf("new dispatch path counted complete from the old mark")
	}
}

func TestReadReportMarkRejectsEmptyAndPart(t *testing.T) {
	s := newReadReportState(t, "implementer", "")
	if markReportRead(s.sd, "worker", s.report, "") {
		t.Fatal("empty report marked as read")
	}
	part := s.report + ".part"
	if markReportRead(s.sd, "worker", part, readReportPortuguese) {
		t.Fatal(".part staging file marked as read")
	}
	if _, ok := readWaitFile(s.sd, "worker", reportReadMarker); ok {
		t.Fatal("a mark was written for an empty or .part report")
	}
}

func TestReadReportMarkRoundTrip(t *testing.T) {
	s := newReadReportState(t, "implementer", readReportPortuguese)
	if !markReportRead(s.sd, "worker", s.report, readReportPortuguese) {
		t.Fatal("markReportRead refused a readable report")
	}
	if !reportAlreadyRead(s.sd, "worker", s.report) {
		t.Fatal("written mark does not answer reportAlreadyRead")
	}
}

func TestReadReportWithoutFinalForm(t *testing.T) {
	impl := newReadReportState(t, "implementer", readReportPortuguese)
	if !ReportWithoutFinalForm(impl.sd, "worker", impl.report) {
		t.Fatal("Portuguese implementer report does not lack its final form")
	}
	if ReportWithoutFinalForm(impl.sd, "worker", filepath.Join(impl.sd, "reports", "missing.md")) {
		t.Fatal("missing report counted as lacking its final form")
	}
	good := newReadReportState(t, "implementer", "# Report\n\n## Files changed\n\n- x\n")
	if ReportWithoutFinalForm(good.sd, "worker", good.report) {
		t.Fatal("report with the Files changed section counted as lacking it")
	}
	scout := newReadReportState(t, "scouter", "# Report\n\nWorking.\n")
	if ReportWithoutFinalForm(scout.sd, "worker", scout.report) {
		t.Fatal("scouter (no declared shape) counted as lacking a final form")
	}
}

func TestReadReportFinalFormWarning(t *testing.T) {
	for _, tc := range []struct {
		role, text, want string
	}{
		{"implementer", readReportPortuguese, "report of 'worker' has no \"## Files changed\" section; the role requires that exact title"},
		{"implementer", "# Report\n\n## Files changed (3)\n\n- x\n", ""},
		{"implementer", "# Report\n\n### files changed\n\n- x\n", ""},
		{"reviewer", "## Items\n- [done] x\n", "report of 'worker' has no review header on its first line; the role requires that exact first line"},
		{"validator", "findings: 0 (P0 0, P1 0, P2 0, P3 0) | verdict: pass\n", "report of 'worker' has no validation line; the role requires that exact line"},
		{"validator", "findings: 0 (P0 0, P1 0, P2 0, P3 0) | verdict: pass\nvalidation: PASS\n", ""},
		{"scouter", "no shape\n", ""},
	} {
		t.Run(tc.role+"/"+tc.want, func(t *testing.T) {
			got, lacks := finalFormWarning("worker", tc.role, tc.text)
			if tc.want == "" && (lacks || got != "") {
				t.Fatalf("warning = %q lacks=%v, want none", got, lacks)
			}
			if tc.want != "" && (got != tc.want || !lacks) {
				t.Fatalf("warning = %q lacks=%v, want %q", got, lacks, tc.want)
			}
		})
	}
}

// The settle read one text and the worker rewrote the file before the mark:
// the new text was never read, so the agent stays pending.
func TestReadReportRewrittenBeforeTheMarkIsPending(t *testing.T) {
	s := newReadReportState(t, "implementer", readReportPortuguese)
	s.rewrite(t, readReportPortuguese+"\nmais uma linha\n")
	if markReportRead(s.sd, "worker", s.report, readReportPortuguese) {
		t.Fatal("a report that changed after it was read got the mark")
	}
	if _, read, complete := s.complete(t); complete || read {
		t.Fatalf("complete=%v read=%v, want pending", complete, read)
	}
	if !markReportRead(s.sd, "worker", s.report, readReportPortuguese+"\nmais uma linha\n") {
		t.Fatal("the text that is there now got no mark")
	}
	if _, read, complete := s.complete(t); !complete || !read {
		t.Fatalf("complete=%v read=%v, want read", complete, read)
	}
}
