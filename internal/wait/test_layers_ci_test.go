package wait

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/jsonjs"
	"github.com/djalmajr/soho/internal/reportscan"
)

// SOH-734 part A: CI-only lines and the test_layers.ci project key silence
// only the NOT RUN warning (E1, E4, E5); without the key, NOT RUN behaves
// exactly as before (E6).

func TestLayerCIOnlyWarningSilent(t *testing.T) {
	layers := reportscan.TestLayers("## Test layers\n- unit: PASS\n- e2e: CI-only: e2e-linux job\n")
	if layers.CIOnly != 1 || len(layers.NonPass) != 0 {
		t.Fatalf("layers=%+v, want CIOnly 1 and no NonPass", layers)
	}
	if got := TestLayerWarnings("worker", layers, "", false, false); len(got) != 0 {
		t.Fatalf("CI-only line warned: %q", messagesOf(got))
	}
}

func TestLayerCIKeyWarnings(t *testing.T) {
	parse := func(body string) reportscan.TestLayersResult {
		return reportscan.TestLayers(body)
	}
	t.Run("E4: NOT RUN on a CI layer is silent, another NOT RUN still warns", func(t *testing.T) {
		layers := parse("## Test layers\n- e2e: NOT RUN: CI runs it\n")
		if got := TestLayerWarningsWithCI("worker", layers, nil, []string{"e2e"}, "", false, false); len(got) != 0 {
			t.Fatalf("CI-key NOT RUN warned: %q", messagesOf(got))
		}
		both := parse("## Test layers\n- e2e: NOT RUN: CI runs it\n- unit: NOT RUN: x\n")
		got := TestLayerWarningsWithCI("worker", both, nil, []string{"e2e"}, "", false, false)
		if len(got) != 1 || !strings.Contains(got[0].Message, "(unit NOT RUN)") {
			t.Fatalf("warnings=%q, want only unit NOT RUN", messagesOf(got))
		}
	})
	t.Run("E5: FAIL and BLOCKED on a CI layer still warn", func(t *testing.T) {
		layers := parse("## Test layers\n- e2e: FAIL: x\n- coverage: BLOCKED: y\n")
		got := TestLayerWarningsWithCI("worker", layers, nil, []string{"e2e", "coverage"}, "", false, false)
		if len(got) != 1 || !strings.Contains(got[0].Message, "(e2e FAIL, coverage BLOCKED)") {
			t.Fatalf("warnings=%q, want e2e FAIL and coverage BLOCKED", messagesOf(got))
		}
	})
	t.Run("E6: without the key, NOT RUN warns declared and undeclared alike", func(t *testing.T) {
		layers := parse("## Test layers\n- e2e: NOT RUN: x\n")
		warns := func(got []ReportWarning) bool {
			return len(got) == 1 && strings.Contains(got[0].Message, "(e2e NOT RUN)")
		}
		if !warns(TestLayerWarnings("worker", layers, "", false, false)) {
			t.Fatal("plain NOT RUN did not warn")
		}
		if !warns(TestLayerWarningsWithDeclared("worker", layers, []string{"e2e"}, "", false, false)) {
			t.Fatal("declared NOT RUN did not warn")
		}
		if !warns(TestLayerWarningsWithCI("worker", layers, []string{"e2e"}, nil, "", false, false)) {
			t.Fatal("NOT RUN with an empty CI key did not warn")
		}
		// Control from SOH-442, unchanged: a declared list without e2e hides
		// its NOT RUN whether or not a CI key is consulted.
		if got := TestLayerWarningsWithDeclared("worker", layers, []string{"unit"}, "", false, false); len(got) != 0 {
			t.Fatalf("undeclared-by-brief NOT RUN warned: %q", messagesOf(got))
		}
	})
}

// TestLayerAnalyzeReportCIHonorsTestLayersCI is the reviewer's F1 probe
// as a real test: AnalyzeReport promises the warnings wait would print
// now, so a CI-layer NOT RUN silenced by wait must not warn here either
// (E1), and without the key it still warns (E2 control). The raw layer
// counts AnalyzeReport returns are unchanged by the CI key.
func TestLayerAnalyzeReportCIHonorsTestLayersCI(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, ".agents"), 0o700); err != nil {
		t.Fatal(err)
	}
	writeConf := func(text string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(root, ".agents", "soho.conf"), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	sidecar := jsonjs.Stringify(jsonjs.O("git_head", strings.Repeat("a", 40), "git_branch", "main", "git_tree", root))
	const report = "# Report\n\n## Test layers\n- unit: PASS\n- e2e: NOT RUN: CI runs it\n"
	analyze := func(t *testing.T) ReportAnalysis {
		t.Helper()
		f := newMetricsFixture(t, "off", metricsImplementerRoster, report, metricsBriefBackend, sidecar)
		return AnalyzeReport(ReportWarningContext{
			Agent: "worker", Report: f.report, Text: report, StateDir: f.sd, Role: "implementer", Env: f.env,
		})
	}

	t.Run("E1: with test_layers.ci=e2e, AnalyzeReport does not warn on the CI-layer NOT RUN", func(t *testing.T) {
		writeConf("test_layers.ci=e2e\n")
		analysis := analyze(t)
		for _, w := range analysis.Warnings {
			if strings.Contains(w.Message, "e2e NOT RUN") {
				t.Fatalf("AnalyzeReport warned on a CI-layer NOT RUN that wait silences: %q", w.Message)
			}
		}
		// The counts projection is unchanged: the raw NOT RUN count stands.
		if analysis.Layers.NotRun != 1 || analysis.Layers.CIOnly != 0 {
			t.Fatalf("AnalyzeReport layer counts changed: not_run=%d ci_only=%d, want 1/0", analysis.Layers.NotRun, analysis.Layers.CIOnly)
		}
	})
	t.Run("E2: without the key, AnalyzeReport still warns on that line", func(t *testing.T) {
		writeConf("max_workers=3\n")
		analysis := analyze(t)
		found := false
		for _, w := range analysis.Warnings {
			if strings.Contains(w.Message, "(e2e NOT RUN)") {
				found = true
			}
		}
		if !found {
			t.Fatalf("AnalyzeReport did not warn without test_layers.ci: %q", messagesOf(analysis.Warnings))
		}
	})
}

func TestLayerCITestLayersCIForReport(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, ".agents"), 0o700); err != nil {
		t.Fatal(err)
	}
	writeConf := func(text string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(root, ".agents", "soho.conf"), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	sidecar := func() string {
		return jsonjs.Stringify(jsonjs.O("git_head", strings.Repeat("a", 40), "git_branch", "main", "git_tree", root))
	}
	const report = "# Report\n\n## Test layers\n- unit: PASS\n- e2e: NOT RUN: CI runs it\n\n## Items\n| item | state |\n| --- | --- |\n| slice a | [done] |\n"

	t.Run("E4: the project key moves NOT RUN to ci_only on the wait line, silently", func(t *testing.T) {
		writeConf("test_layers.ci=e2e\n")
		f := newMetricsFixture(t, "off", metricsImplementerRoster, report, metricsBriefBackend, sidecar())
		out, errText, rc := f.run(t)
		if rc != 0 {
			t.Fatalf("rc=%d err=%q", rc, errText)
		}
		if !strings.Contains(out, `"ci_only":1`) || !strings.Contains(out, `"not_run":0`) {
			t.Fatalf("wait line counts wrong: %q", out)
		}
		if strings.Contains(errText, "did not pass") {
			t.Fatalf("CI-layer NOT RUN warned: %q", errText)
		}
	})
	t.Run("E5: the project key does not silence FAIL", func(t *testing.T) {
		writeConf("test_layers.ci=e2e\n")
		failReport := strings.Replace(report, "- e2e: NOT RUN: CI runs it", "- e2e: FAIL: it broke", 1)
		f := newMetricsFixture(t, "off", metricsImplementerRoster, failReport, metricsBriefBackend, sidecar())
		out, errText, rc := f.run(t)
		if rc != 0 {
			t.Fatalf("rc=%d err=%q", rc, errText)
		}
		if !strings.Contains(out, `"ci_only":0`) || !strings.Contains(out, `"fail":1`) {
			t.Fatalf("wait line counts wrong: %q", out)
		}
		if !strings.Contains(errText, "(e2e FAIL)") {
			t.Fatalf("FAIL on a CI layer did not warn: %q", errText)
		}
	})
	t.Run("E6: without the key the wait line and warning are unchanged apart from ci_only", func(t *testing.T) {
		writeConf("max_workers=3\n")
		f := newMetricsFixture(t, "off", metricsImplementerRoster, report, metricsBriefBackend, sidecar())
		out, errText, rc := f.run(t)
		if rc != 0 {
			t.Fatalf("rc=%d err=%q", rc, errText)
		}
		if !strings.Contains(out, `"not_run":1`) || !strings.Contains(out, `"ci_only":0`) {
			t.Fatalf("wait line counts wrong: %q", out)
		}
		if !strings.Contains(errText, "(e2e NOT RUN)") {
			t.Fatalf("NOT RUN without the key did not warn: %q", errText)
		}
	})
	t.Run("E1: an explicit CI-only line counts ci_only on the wait line", func(t *testing.T) {
		writeConf("max_workers=3\n")
		ciReport := strings.Replace(report, "- e2e: NOT RUN: CI runs it", "- e2e: CI-only: e2e-linux job", 1)
		f := newMetricsFixture(t, "off", metricsImplementerRoster, ciReport, metricsBriefBackend, sidecar())
		out, errText, rc := f.run(t)
		if rc != 0 {
			t.Fatalf("rc=%d err=%q", rc, errText)
		}
		if !strings.Contains(out, `"ci_only":1`) || !strings.Contains(out, `"not_run":0`) {
			t.Fatalf("wait line counts wrong: %q", out)
		}
		if strings.Contains(errText, "did not pass") {
			t.Fatalf("CI-only line warned: %q", errText)
		}
	})
}
