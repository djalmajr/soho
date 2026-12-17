package wait

import (
	"strings"
	"testing"
)

// SOH-784: the settled-report metrics line records the verified effective
// effort from the roster column the pi spawn footer check (or model-set)
// wrote; the requested effort keeps its own value.

// soh784Roster builds a spawn-shaped roster row: the 16 base columns a fresh
// spawn writes (mcp last at column 15), padded to the effective-effort
// column 22 when effortEffective is not empty.
func soh784Roster(t *testing.T, effort, effortEffective string) string {
	t.Helper()
	f := []string{"worker", "p0a", "pi", "implementer", "", "", "", "20260930T210000", "codex/model", "task", "implementer", "build", "0", "", effort, ""}
	if effortEffective != "" {
		for len(f) < 23 {
			f = append(f, "")
		}
		f[22] = effortEffective
	}
	header := "# name\tpane\tkind\trole\tfamily\tcreated_pane\tcwd\tstarted\tmodel\tapprovals\troles\tlane\tburst\targs\teffort\tmcp\n"
	return header + strings.Join(f, "\t") + "\n"
}

// [E1] A settled report with metrics=on writes the verified effective effort
// to the line, next to the requested effort that keeps its meaning.
func TestSoh784MetricsLineRecordsEffortEffective(t *testing.T) {
	m := newMetricsFixture(t, "on", soh784Roster(t, "medium", "high"), metricsImplementerReport, metricsBriefBackend, metricsSidecarQueued)
	out, _, code := m.run(t)
	if code != 0 || !strings.Contains(out, `"status":"done"`) {
		t.Fatalf("code=%d out=%q", code, out)
	}
	lines := m.lines(t)
	if len(lines) != 1 {
		t.Fatalf("metrics lines=%q", lines)
	}
	line := parseMetricsLine(t, lines[0])
	if line["effort_effective"] != "high" {
		t.Fatalf("effort_effective=%v, want high; line=%s", line["effort_effective"], lines[0])
	}
	if line["effort"] != "medium" {
		t.Fatalf("effort=%v, want the requested medium; line=%s", line["effort"], lines[0])
	}
}

// [E2] A roster row without the column (every pre-SOH-784 and non-pi row):
// the line records no effort_effective and the wait settles without error.
func TestSoh784MetricsLineOmitsEffortEffectiveWhenRosterHasNoColumn(t *testing.T) {
	m := newMetricsFixture(t, "on", soh784Roster(t, "high", ""), metricsImplementerReport, metricsBriefBackend, metricsSidecarQueued)
	out, _, code := m.run(t)
	if code != 0 || !strings.Contains(out, `"status":"done"`) {
		t.Fatalf("code=%d out=%q", code, out)
	}
	lines := m.lines(t)
	if len(lines) != 1 {
		t.Fatalf("metrics lines=%q", lines)
	}
	line := parseMetricsLine(t, lines[0])
	if _, present := line["effort_effective"]; present {
		t.Fatalf("effort_effective recorded without a roster column; line=%s", lines[0])
	}
	if line["effort"] != "high" {
		t.Fatalf("effort=%v, want high; line=%s", line["effort"], lines[0])
	}
}
