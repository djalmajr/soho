package wait

import (
	"bytes"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/platform"
)

// SOH-529: a report with the complete final shape for the worker's recorded
// role that keeps the same bytes while the terminal still shows working
// settles after settled_grace; everything else keeps report_working_max
// (SOH-131).

const (
	completeReviewerReport    = "findings: 0 (P0 0, P1 0, P2 0, P3 0) | verdict: pass\n\n## Items\n- [done] gate passes\n"
	completeImplementerReport = "## Items\n- [done] gate passes\n\n## Files changed\n- internal/wait/wait.go — settle rule\n"
	completeValidatorReport   = "findings: 0 (P0 0, P1 0, P2 0, P3 0) | verdict: pass\nvalidation: PASS\n"
	incompleteReviewerReport  = "## Items\n- [done] gate passes\n(no first line yet\n"
)

func setFixtureRole(t *testing.T, f *queuedProbeFixture, role string) {
	t.Helper()
	line := "# name\tpane\tkind\trole\tfamily\tcreated_pane\tcwd\tstarted\tmodel\tapprovals\troles\tlane\nworker\tp0a\tclaude\t" + role + "\t\t\t\t\t\t\t\t\n"
	if err := os.WriteFile(filepath.Join(f.sd, "agents.tsv"), []byte(line), 0600); err != nil {
		t.Fatal(err)
	}
}

// newSettleFixture pins the clock and stderr and puts the fixture agent in
// the named role with a working pane.
func newSettleFixture(t *testing.T, role, text string) (*queuedProbeFixture, string, *bytes.Buffer, *time.Time) {
	t.Helper()
	now := time.Unix(2_000_000_000, 0)
	oldNow, oldErr := platform.Now, platform.Stderr
	var stderr bytes.Buffer
	platform.Now = func() time.Time { return now }
	platform.Stderr = &stderr
	t.Cleanup(func() { platform.Now, platform.Stderr = oldNow, oldErr })
	f := newQueuedProbeFixture(t, "working", "5", "", nil)
	isolateReportEnv(t, f.env)
	setFixtureRole(t, f, role)
	report := filepath.Join(t.TempDir(), "report.md")
	if err := os.WriteFile(report, []byte(text), 0600); err != nil {
		t.Fatal(err)
	}
	return f, report, &stderr, &now
}

func TestReportCompleteShape(t *testing.T) {
	for _, role := range []string{"reviewer", "security-reviewer", "inspector", "ui-reviewer"} {
		if !reportIsComplete(role, completeReviewerReport) {
			t.Errorf("role=%s complete reviewer report not complete", role)
		}
		if reportIsComplete(role, incompleteReviewerReport) {
			t.Errorf("role=%s report without the first line counted complete", role)
		}
	}
	if reportIsComplete("validator", completeReviewerReport) {
		t.Error("validator report without the validation line counted complete")
	}
	if !reportIsComplete("validator", completeValidatorReport) {
		t.Error("complete validator report counted incomplete")
	}
	for _, role := range []string{"implementer", "critical-implementer", "designer", "documenter", "tasker", "tester"} {
		if !reportIsComplete(role, completeImplementerReport) {
			t.Errorf("role=%s complete files-changed report not complete", role)
		}
		if reportIsComplete(role, incompleteReviewerReport) {
			t.Errorf("role=%s report without Files changed counted complete", role)
		}
		if reportIsComplete(role, completeReviewerReport) {
			t.Errorf("role=%s reviewer-shaped report without Files changed counted complete", role)
		}
	}
	if !reportIsComplete("implementer", "## Items\n- [done] gate\n\n## Files changed #\n") {
		t.Error("level-2 heading with a closing sequence counted incomplete")
	}
	if reportIsComplete("implementer", "## Items\n\n```\n## Files changed\n- a — b\n```\n") {
		t.Error("Files changed quoted inside a fence counted complete")
	}
	if !reportIsComplete("implementer", "```\n## Files changed\n```\n\n## Files changed\n- a — b\n") {
		t.Error("heading after a closed fence counted incomplete")
	}
	if reportIsComplete("implementer", "## Items\n    ## Files changed\n") {
		t.Error("four-space indented code-line heading counted complete")
	}
	for _, indent := range []string{"\t", " \t", "   \t"} {
		if reportIsComplete("implementer", "## Items\n"+indent+"## Files changed\n") {
			t.Errorf("a code line indented with %q counted complete", indent)
		}
	}
	if !reportIsComplete("implementer", "### Files changed\n- a — b\n") {
		t.Error("level-3 heading counted incomplete (SOH-1017: levels 1 to 3)")
	}
	if !reportIsComplete("implementer", "## Files changed (3)\n- a — b\n") {
		t.Error("Files changed with a suffix counted incomplete")
	}
	if !reportIsComplete("implementer", "## FILES CHANGED\n- a — b\n") {
		t.Error("case-different Files changed heading counted incomplete")
	}
	if reportIsComplete("implementer", "## Items\n- Files changed: a — b\n") {
		t.Error("a list item naming Files changed counted complete")
	}
	// Roles whose contract names no checkable final shape, and unknown or
	// empty roles, are never complete by shape.
	for _, role := range []string{"planner", "scouter", "researcher", "job-orchestrator", "sub-orchestrator", "custom-reviewer", "REVIEWER", ""} {
		for _, text := range []string{completeReviewerReport, completeImplementerReport, completeValidatorReport} {
			if reportIsComplete(role, text) {
				t.Errorf("role=%q shape=%q counted complete", role, text[:12])
			}
		}
	}
}

func TestCompleteReportWorkingSettlesAfterGrace(t *testing.T) {
	f, report, stderr, now := newSettleFixture(t, "reviewer", completeReviewerReport)
	probe := func(want string) {
		t.Helper()
		if got := f.probe(report); got != want {
			t.Fatalf("now=%v got=%s want=%s stderr=%s", now.UTC(), got, want, stderr.String())
		}
	}
	probe("pending") // first observation records the size
	probe("pending") // stable: the grace clock starts
	*now = now.Add(45 * time.Second)
	probe("pending") // grace has not passed
	*now = now.Add(time.Second)
	probe("done") // 46 s: settles on the grace, not on 600 s
	want := "soho: wait: 'worker' complete report stable for 46s while the terminal still shows working; treating the report as final\n"
	if stderr.String() != want {
		t.Fatalf("stderr=%q want=%q", stderr.String(), want)
	}
	assertReportTimerAbsent(t, f)
	probe("done") // the final marker keeps later polls quiet
	if stderr.String() != want {
		t.Fatalf("repeat poll printed again: %q", stderr.String())
	}
}

func TestCompleteReportChangingDelaysSettle(t *testing.T) {
	f, report, stderr, now := newSettleFixture(t, "implementer", "## Items\n- [done] gate\n\n## Files changed\n- a — b\n")
	probe := func(want string) {
		t.Helper()
		if got := f.probe(report); got != want {
			t.Fatalf("now=%v got=%s want=%s stderr=%s", now.UTC(), got, want, stderr.String())
		}
	}
	write := func(text string) {
		t.Helper()
		if err := os.WriteFile(report, []byte(text), 0600); err != nil {
			t.Fatal(err)
		}
	}
	probe("pending")
	probe("pending") // stable at t0
	*now = now.Add(20 * time.Second)
	write("## Items\n- [done] gate\n\n## Files changed\n- a — b\n- c — d\n") // the report keeps growing
	probe("pending")                                                         // identity change resets the clock
	probe("pending")                                                         // stable again from now
	*now = now.Add(50 * time.Second)                                         // past a grace from the first clock
	write("## Items\n- [done] gate\n\n## Files changed\n- a — b\n- c — d\n- e — f\n")
	probe("pending") // the rewritten report is pending, not settled
	probe("pending") // stable from now
	if stderr.String() != "" {
		t.Fatalf("changing report settled early or warned: %q", stderr.String())
	}
	*now = now.Add(46 * time.Second)
	probe("done") // the last stable identity settles after its own grace
	want := "soho: wait: 'worker' complete report stable for 46s while the terminal still shows working; treating the report as final\n"
	if stderr.String() != want {
		t.Fatalf("stderr=%q want=%q", stderr.String(), want)
	}
}

// TestIncompleteReportKeepsWorkingCap covers both shapes of an incomplete
// report for a known role: the reviewer report without its first line and
// the implementer report that carries a reviewer header but no Files changed
// section. Both keep the report_working_max path with its own stderr line.
func TestIncompleteReportKeepsWorkingCap(t *testing.T) {
	for _, c := range []struct{ name, role, text string }{
		{"reviewer-without-header", "reviewer", incompleteReviewerReport},
		{"implementer-without-files-section", "implementer", completeReviewerReport},
	} {
		t.Run(c.name, func(t *testing.T) {
			f, report, stderr, now := newSettleFixture(t, c.role, c.text)
			probe := func(want string) {
				t.Helper()
				if got := f.probe(report); got != want {
					t.Fatalf("now=%v got=%s want=%s stderr=%s", now.UTC(), got, want, stderr.String())
				}
			}
			probe("pending")
			probe("pending")
			*now = now.Add(46 * time.Second)
			probe("pending") // the grace does not settle an incomplete report
			if stderr.String() != "" {
				t.Fatalf("incomplete report warned at the grace: %q", stderr.String())
			}
			*now = now.Add(555 * time.Second)
			probe("done") // 601 s: the report_working_max path still settles it
			want := "soho: wait: 'worker' wrote its report but its pane is still working after 601s; treating the report as final\n"
			if stderr.String() != want {
				t.Fatalf("stderr=%q want=%q", stderr.String(), want)
			}
		})
	}
}

// TestCompleteReportGraceAboveCap: when settled_grace is raised above
// report_working_max, a complete report still keeps the cap — the ceiling is
// the smaller bound, and the max line names it.
func TestCompleteReportGraceAboveCap(t *testing.T) {
	f, report, stderr, now := newSettleFixture(t, "reviewer", completeReviewerReport)
	f.ctx.Entries["settled_grace"] = core.ConfigEntry{Value: "1000"}
	probe := func(want string) {
		t.Helper()
		if got := f.probe(report); got != want {
			t.Fatalf("now=%v got=%s want=%s stderr=%s", now.UTC(), got, want, stderr.String())
		}
	}
	probe("pending")
	probe("pending")
	*now = now.Add(46 * time.Second)
	probe("pending") // inside the raised grace, and inside the cap
	*now = now.Add(555 * time.Second)
	probe("done") // 601 s: the cap settles it with its own line
	want := "soho: wait: 'worker' wrote its report but its pane is still working after 601s; treating the report as final\n"
	if stderr.String() != want {
		t.Fatalf("stderr=%q want=%q", stderr.String(), want)
	}
}

// TestUnknownRoleKeepsWorkingCap: a complete-looking report from a role the
// table does not know (or a known role whose contract names no final shape)
// keeps the report_working_max path.
func TestUnknownRoleKeepsWorkingCap(t *testing.T) {
	for _, role := range []string{"custom-worker", "planner"} {
		t.Run(role, func(t *testing.T) {
			f, report, stderr, now := newSettleFixture(t, role, completeReviewerReport)
			probe := func(want string) {
				t.Helper()
				if got := f.probe(report); got != want {
					t.Fatalf("now=%v got=%s want=%s stderr=%s", now.UTC(), got, want, stderr.String())
				}
			}
			probe("pending")
			probe("pending")
			*now = now.Add(46 * time.Second)
			probe("pending")
			if stderr.String() != "" {
				t.Fatalf("role=%s settled at the grace: %q", role, stderr.String())
			}
			*now = now.Add(555 * time.Second)
			probe("done")
			want := "soho: wait: 'worker' wrote its report but its pane is still working after 601s; treating the report as final\n"
			if stderr.String() != want {
				t.Fatalf("role=%s stderr=%q want=%q", role, stderr.String(), want)
			}
		})
	}
}

// TestUnreadableReportKeepsWorkingCap (review F2): the read-failure fail-safe
// of reportCompleteForTask ("a read failure keeps the ceiling") is pinned by
// an unreadable report: it never completes on the grace and still settles on
// the report_working_max ceiling with the cap line.
func TestUnreadableReportKeepsWorkingCap(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("chmod 000 does not deny reads on Windows or for root")
	}
	f, report, stderr, now := newSettleFixture(t, "reviewer", completeReviewerReport)
	if err := os.Chmod(report, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(report, 0o600) })
	probe := func(want string) {
		t.Helper()
		if got := f.probe(report); got != want {
			t.Fatalf("now=%v got=%s want=%s stderr=%s", now.UTC(), got, want, stderr.String())
		}
	}
	probe("pending")
	probe("pending") // stable: the grace clock starts
	*now = now.Add(46 * time.Second)
	probe("pending") // an unreadable report does not complete on the grace
	if stderr.String() != "" {
		t.Fatalf("unreadable report warned at the grace: %q", stderr.String())
	}
	*now = now.Add(555 * time.Second)
	probe("done") // 601 s: the ceiling still settles it, with the cap line
	want := "soho: wait: 'worker' wrote its report but its pane is still working after 601s; treating the report as final\n"
	if stderr.String() != want {
		t.Fatalf("stderr=%q want=%q", stderr.String(), want)
	}
}
