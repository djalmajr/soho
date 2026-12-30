package wait

// SOH-922: the severity_facts field and warning of settled review reports.
// Every test runs the production wait path (metricsFixture.run calls
// WaitFor, the same entry the CLI settles through; internal/wait/wait.go
// calls checkFindingMarks, which calls checkSeverityFacts after
// checkReviewReach). The oracle is the brief's table and field shape, and
// the exit code, verdict and other fields never change.

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/jsonjs"
)

// severityFactsFixture builds a reviewer fixture, optionally with a
// recorded reviewed tree carrying a VALIDATION.md.
func severityFactsFixture(t *testing.T, reportBody, validation string) *metricsFixture {
	t.Helper()
	soh837IsolateHome(t)
	sidecar := ""
	if validation != "" {
		root := t.TempDir()
		if err := os.WriteFile(filepath.Join(root, "VALIDATION.md"), []byte(validation), 0o600); err != nil {
			t.Fatal(err)
		}
		sidecar = jsonjs.Stringify(jsonjs.O("git_head", strings.Repeat("a", 40), "git_branch", "main", "git_tree", root))
	}
	return soh837MetricsFixture(t, "off", metricsReviewerRoster, reportBody, metricsBriefBackend, sidecar)
}

func severityFactsReport(header, body string) string {
	return header + "\n\n## Findings\n\n" + body
}

// TestSeverityFactsFieldAndWarning covers E2: the field, the one warning,
// the cap, the short warning for a report with no Facts: line, and the
// second wait staying quiet.
func TestSeverityFactsFieldAndWarning(t *testing.T) {
	t.Run("declared P2 with P3 facts differs and warns, second wait does not", func(t *testing.T) {
		body := "- [F1] [origin: impl] [class: missing-bound] P2 — a process left alive\n" +
			"  Facts: reach=unusual-config; impact=wrong-result; baseline=new\n"
		f := severityFactsFixture(t, severityFactsReport("findings: 1 (P0 0, P1 0, P2 1, P3 0) | verdict: fail", body), "")
		out, errText, rc := f.run(t)
		if rc != 0 || !strings.Contains(out, `"status":"done"`) || !strings.Contains(out, `"verdict":"fail"`) {
			t.Fatalf("rc=%d out=%q err=%q", rc, out, errText)
		}
		want := `"severity_facts":{"checked":1,"differs":[{"finding":1,"declared":"P2","derived":"P3","why":"reach=unusual-config"}],"to_confirm":[],"malformed":[],"missing":[],"to_confirm_outside":0}`
		if !strings.Contains(out, want) {
			t.Fatalf("severity_facts field missing or wrong: %q", out)
		}
		if !strings.Contains(errText, `review of 'worker': F1 says P2 and its facts give P3 (reach=unusual-config)`) {
			t.Fatalf("the severity-facts warning is missing: %q", errText)
		}
		_, err2, rc2 := f.run(t)
		if rc2 != 0 || strings.Contains(err2, "says P2 and its facts give") {
			t.Fatalf("the second wait warned again: rc=%d err=%q", rc2, err2)
		}
		if data, err := os.ReadFile(filepath.Join(f.sd, "wait", "worker.severity-facts-warned")); err != nil || strings.TrimSpace(string(data)) != f.report {
			t.Fatalf("the once-per-report marker is missing or wrong: %q %v", data, err)
		}
	})
	t.Run("declared P3 with P2+ facts differs, declared P1 with P2+ agrees", func(t *testing.T) {
		body := "- [F1] [origin: impl] [class: doc-drift] P3 — a wrong result\n" +
			"  Facts: reach=normal; impact=wrong-result; baseline=new\n" +
			"- [F2] [origin: impl] [class: error-swallowed] P1 — the main path fails\n" +
			"  Facts: reach=normal; impact=wrong-result; baseline=new\n"
		f := severityFactsFixture(t, severityFactsReport("findings: 2 (P0 0, P1 1, P2 0, P3 1) | verdict: fail", body), "")
		out, errText, rc := f.run(t)
		if rc != 0 || !strings.Contains(out, `"checked":2`) || !strings.Contains(out, `{"finding":1,"declared":"P3","derived":"P2+","why":"reach=normal"}`) || strings.Contains(out, `"finding":2`) {
			t.Fatalf("rc=%d out=%q err=%q", rc, out, errText)
		}
		if strings.Contains(errText, "F2 says") || strings.Contains(errText, "F2 is to be confirmed") {
			t.Fatalf("an agreeing finding warned: %q", errText)
		}
	})
	t.Run("baseline=same derives follow-up", func(t *testing.T) {
		body := "- [F1] [origin: brief] [class: doc-drift] P2 — old behavior\n" +
			"  Facts: reach=normal; impact=wrong-result; baseline=same\n"
		f := severityFactsFixture(t, severityFactsReport("findings: 1 (P0 0, P1 0, P2 1, P3 0) | verdict: fail", body), "")
		out, _, rc := f.run(t)
		if rc != 0 || !strings.Contains(out, `{"finding":1,"declared":"P2","derived":"follow-up","why":"baseline=same"}`) {
			t.Fatalf("rc=%d out=%q", rc, out)
		}
	})
	t.Run("a P2 finding without the line is missing, a P3 one is not", func(t *testing.T) {
		body := "- [F1] [origin: impl] [class: missing-bound] P2 — a process left alive\n" +
			"- [F2] [origin: impl] [class: doc-drift] P3 — a wrong result\n" +
			"  Facts: reach=test-only; impact=wrong-result; baseline=new\n" +
			"- [F3] [origin: impl] [class: doc-drift] P3 — a note without facts\n"
		f := severityFactsFixture(t, severityFactsReport("findings: 3 (P0 0, P1 0, P2 1, P3 2) | verdict: fail", body), "")
		out, errText, rc := f.run(t)
		if rc != 0 || !strings.Contains(out, `"missing":[1]`) || strings.Contains(out, `"missing":[1,2]`) {
			t.Fatalf("rc=%d out=%q", rc, out)
		}
		if !strings.Contains(errText, "F1 has no Facts line") {
			t.Fatalf("the missing segment is absent: %q", errText)
		}
	})
	t.Run("six differing findings name five and count the rest", func(t *testing.T) {
		var body strings.Builder
		for i := 1; i <= 6; i++ {
			body.WriteString("- [F" + itoa(i) + "] [origin: impl] [class: missing-bound] P2 — defect " + itoa(i) + "\n" +
				"  Facts: reach=unusual-config; impact=wrong-result; baseline=new\n")
		}
		f := severityFactsFixture(t, severityFactsReport("findings: 6 (P0 0, P1 0, P2 6, P3 0) | verdict: fail", body.String()), "")
		_, errText, rc := f.run(t)
		if rc != 0 || !strings.Contains(errText, "F5 says P2 and its facts give P3") || strings.Contains(errText, "F6 says P2") || !strings.Contains(errText, "and 1 more") {
			t.Fatalf("rc=%d err=%q", rc, errText)
		}
	})
	t.Run("a report with no Facts: line at all gives the short warning and no field", func(t *testing.T) {
		f := severityFactsFixture(t, severityFactsReport("findings: 2 (P0 0, P1 0, P2 2, P3 0) | verdict: fail", twoP2s), "")
		out, errText, rc := f.run(t)
		if rc != 0 || strings.Contains(out, `"severity_facts"`) {
			t.Fatalf("rc=%d out=%q", rc, out)
		}
		if !strings.Contains(errText, `review of 'worker' has 2 P0-P2 finding(s) without a 'Facts:' line (F1, F2)`) {
			t.Fatalf("the short warning is missing: %q", errText)
		}
	})
	t.Run("review_reach=off silences the warning but keeps the field", func(t *testing.T) {
		body := "- [F1] [origin: impl] [class: missing-bound] P2 — a process left alive\n" +
			"  Facts: reach=unusual-config; impact=wrong-result; baseline=new\n"
		soh837IsolateHome(t)
		soh837SetReach(t, "off")
		f := soh837MetricsFixture(t, "off", metricsReviewerRoster, severityFactsReport("findings: 1 (P0 0, P1 0, P2 1, P3 0) | verdict: fail", body), metricsBriefBackend, "")
		out, errText, rc := f.run(t)
		if rc != 0 || !strings.Contains(out, `"severity_facts"`) || strings.Contains(errText, "says P2 and its facts give") || strings.Contains(errText, "without a 'Facts:' line") {
			t.Fatalf("rc=%d out=%q err=%q", rc, out, errText)
		}
	})
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	digits := ""
	for n > 0 {
		digits = string(rune('0'+n%10)) + digits
		n /= 10
	}
	return digits
}

// TestSeverityFactsMissingTestValidation covers the missing-test rule's
// VALIDATION.md read: a command layer raises the level, n/a layers and no
// recorded tree do not.
func TestSeverityFactsMissingTestValidation(t *testing.T) {
	body := "- [F1] [origin: impl] [class: missing-bound] P3 — changed code with no test\n" +
		"  Facts: reach=test-only; impact=missing-test; baseline=new\n"
	header := "findings: 1 (P0 0, P1 0, P2 0, P3 1) | verdict: pass"
	const commandValidation = "## Test layers\n\n- unit: `go test ./...`\n- integration: n/a: no integration surface\n"
	const naValidation = "## Test layers\n\n- unit: n/a: no unit surface\n- integration: n/a: no integration surface\n"
	t.Run("a command layer derives P2+", func(t *testing.T) {
		f := severityFactsFixture(t, severityFactsReport(header, body), commandValidation)
		out, _, rc := f.run(t)
		if rc != 0 || !strings.Contains(out, `{"finding":1,"declared":"P3","derived":"P2+","why":"impact=missing-test"}`) {
			t.Fatalf("rc=%d out=%q", rc, out)
		}
	})
	t.Run("n/a layers derive P3 and agree with the declared P3", func(t *testing.T) {
		f := severityFactsFixture(t, severityFactsReport(header, body), naValidation)
		out, errText, rc := f.run(t)
		if rc != 0 || !strings.Contains(out, `"differs":[]`) || strings.Contains(errText, "says P3 and its facts give") {
			t.Fatalf("rc=%d out=%q err=%q", rc, out, errText)
		}
	})
	t.Run("no recorded tree derives P3", func(t *testing.T) {
		f := severityFactsFixture(t, severityFactsReport(header, body), "")
		out, _, rc := f.run(t)
		if rc != 0 || !strings.Contains(out, `"differs":[]`) {
			t.Fatalf("rc=%d out=%q", rc, out)
		}
	})
}

// TestSeverityFactsOutside covers E3 through the wait: Follow-ups and
// Ruled out items to be confirmed warn and count in to_confirm_outside,
// while impact=none and impact=missing-test items do not.
func TestSeverityFactsOutside(t *testing.T) {
	body := "- [F1] [origin: impl] [class: missing-bound] P2 — a process left alive\n" +
		"  Facts: reach=normal; impact=wrong-result; baseline=new\n" +
		"\n## Follow-ups\n\n" +
		"- Pre-existing check to confirm later\n" +
		"  Facts: reach=unknown; impact=wrong-result; baseline=new\n" +
		"- Harmless note\n" +
		"  Facts: reach=unknown; impact=none; baseline=new\n" +
		"\n## Ruled out\n\n" +
		"- Ruled-out candidate with proof\n" +
		"  Facts: reach=unknown; impact=false-message; baseline=new\n"
	f := severityFactsFixture(t, severityFactsReport("findings: 1 (P0 0, P1 0, P2 1, P3 0) | verdict: fail", body), "")
	out, errText, rc := f.run(t)
	if rc != 0 || !strings.Contains(out, `"to_confirm_outside":2`) {
		t.Fatalf("rc=%d out=%q", rc, out)
	}
	for _, want := range []string{
		"an item of ## Follow-ups is to be confirmed (reach=unknown, impact=wrong-result): Pre-existing check to confirm later",
		"an item of ## Ruled out is to be confirmed (reach=unknown, impact=false-message): Ruled-out candidate with proof",
	} {
		if !strings.Contains(errText, want) {
			t.Fatalf("warning %q missing: %q", want, errText)
		}
	}
	if strings.Contains(errText, "Harmless note") {
		t.Fatalf("an impact=none item warned: %q", errText)
	}
}

// TestSeverityFactsOutsideFirstWordsAreCleaned covers the hostile risk
// marker: the item's first words reach the terminal cleaned and cut.
func TestSeverityFactsOutsideFirstWordsAreCleaned(t *testing.T) {
	body := "- [F1] [origin: impl] [class: missing-bound] P2 — a process left alive\n" +
		"  Facts: reach=normal; impact=wrong-result; baseline=new\n" +
		"\n## Follow-ups\n\n" +
		"- one\x01 two three four five six seven eight nine ten\n" +
		"  Facts: reach=unknown; impact=wrong-result; baseline=new\n"
	f := severityFactsFixture(t, severityFactsReport("findings: 1 (P0 0, P1 0, P2 1, P3 0) | verdict: fail", body), "")
	_, errText, rc := f.run(t)
	if rc != 0 || !strings.Contains(errText, "one two three four five six seven eight") || strings.Contains(errText, "nine") || strings.Contains(errText, "\x01") {
		t.Fatalf("rc=%d err=%q", rc, errText)
	}
}

func TestSeverityFactsMalformedOutsideWarns(t *testing.T) {
	body := "- [F1] [origin: impl] [class: missing-bound] P2 — a process left alive\n" +
		"  Facts: reach=normal; impact=resource-leak; baseline=new\n  Normal path: an ordinary run\n" +
		"\n## Follow-ups\n\n- Another process\n  Facts: reach=maybe; impact=none; baseline=new\n"
	f := severityFactsFixture(t, severityFactsReport("findings: 1 (P0 0, P1 0, P2 1, P3 0) | verdict: fail", body), "")
	_, errText, rc := f.run(t)
	if rc != 0 || !strings.Contains(errText, "an item of ## Follow-ups has a malformed 'Facts:' line: Another process") {
		t.Fatalf("rc=%d stderr=%q, want the malformed item", rc, errText)
	}
}

func TestSeverityFactsInTheConciseLine(t *testing.T) {
	line := jsonjs.O("agent", "worker", "status", "done", "severity_facts", jsonjs.O("checked", 2))
	if _, ok := conciseWaitObject(line).Get("severity_facts"); !ok {
		t.Fatal("the concise line lost severity_facts")
	}
}
