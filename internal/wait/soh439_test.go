package wait

import (
	"strings"
	"testing"
)

// TestSoh439DecisionCountedApartNeverFailsVerdict: a review report whose
// only open items are [decision] settles with decisions: 2 on the wait
// line and in the metrics items, no partial key, verdict_effective pass,
// and no warning line about the decisions (E1).
func TestSoh439DecisionCountedApartNeverFailsVerdict(t *testing.T) {
	body := "findings: 0 (P0 0, P1 0, P2 0, P3 0) | verdict: pass\n\n" +
		"- [decision] owner picks A or B\n" +
		"- [decision] orchestrator confirms the budget\n" +
		"```text\n- [decision] fenced, not counted\n```\n" +
		"- [done] everything else\n"
	m := newMetricsFixture(t, "on", metricsReviewerRoster, body, metricsBriefBackend, "")
	out, stderr, code := m.run(t)
	if code != 0 {
		t.Fatalf("code=%d out=%q stderr=%q", code, out, stderr)
	}
	if !strings.Contains(out, `"decisions":2`) {
		t.Fatalf("wait line lacks decisions:2: %q", out)
	}
	if strings.Contains(out, `"partial":`) {
		t.Fatalf("wait line carries partial for decision-only items: %q", out)
	}
	if !strings.Contains(out, `"verdict_effective":"pass"`) {
		t.Fatalf("wait line verdict_effective is not pass: %q", out)
	}
	if strings.Contains(strings.ToLower(stderr), "decision") {
		t.Fatalf("wait prints a warning about decisions beyond the count: %q", stderr)
	}
	lines := m.lines(t)
	if len(lines) != 1 {
		t.Fatalf("want exactly 1 metrics line, got %d", len(lines))
	}
	line := parseMetricsLine(t, lines[0])
	if line["verdict_effective"] != "pass" {
		t.Fatalf("metrics verdict_effective = %v, want pass: %q", line["verdict_effective"], lines[0])
	}
	items, _ := line["items"].(map[string]any)
	if items == nil || items["decisions"] != 2.0 || items["partial"] != 0.0 {
		t.Fatalf("metrics items wrong: %q", lines[0])
	}
}
