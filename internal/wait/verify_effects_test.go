package wait

// SOH-587 stage b3: the effects of the Verify: results at settle. The
// fixtures are the verify ones (verify_test.go): a composed brief with the
// Worktree: line and the Verify: lines under test, driven through WaitFor.
// The warnings land in the wait stderr with the "soho: warning: " prefix and
// in the recorded markers <agent>.verify-failed-warned and
// <agent>.verify-diverged-warned; the metrics effects land in metrics.jsonl
// under metrics=on.

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The report bodies of the effects fixtures: a clean report — no [partial],
// [env] or [skipped] item, so a failed run diverges from it — and one
// carrying each mark the divergence check reads. The [env] cell names a
// reason: an empty [env] counts as partial, not env.
const (
	verifyEffectsCleanReport   = "# Report\n\n| item | state |\n| --- | --- |\n| slice a | [done] |\n"
	verifyEffectsPartialReport = "# Report\n\n| item | state |\n| --- | --- |\n| slice a | [done] |\n| slice b | [partial] |\n"
	verifyEffectsSkippedReport = "# Report\n\n| item | state |\n| --- | --- |\n| slice a | [done] |\n| slice b | [skipped] |\n"
	verifyEffectsEnvReport     = "# Report\n\n| item | state |\n| --- | --- |\n| slice a | [done] |\n| slice b | [env] | no browser in this slice |\n"
)

// verifyEffectsFailedMsg is the exact verify-failed warning of F failed of
// the ran lines, with the run's evidence directory.
func verifyEffectsFailedMsg(failed, ran int, logDir string) string {
	return fmt.Sprintf("Verify of 'worker': %d of %d line(s) failed when soho ran them (%s): a failed line is not a pass; read them before commit, push or release", failed, ran, logDir)
}

// verifyEffectsDivergedMsg is the exact verify-diverged warning.
const verifyEffectsDivergedMsg = "report of 'worker' says ok (no partial, env or skipped item) but 1 Verify line(s) failed when soho ran them: the report and the run disagree"

// verifyMetricsLine reads the one metrics.jsonl line the fixture recorded,
// as the raw text and as the parsed object.
func verifyMetricsLine(t *testing.T, f *verifyFixture) (string, map[string]any) {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(f.sd, "metrics.jsonl"))
	if err != nil {
		t.Fatalf("metrics.jsonl: %v", err)
	}
	trimmed := strings.TrimRight(string(raw), "\n")
	lines := strings.Split(trimmed, "\n")
	if trimmed == "" || len(lines) != 1 {
		t.Fatalf("metrics.jsonl holds %d lines, want 1: %q", len(lines), trimmed)
	}
	var value map[string]any
	if err := json.Unmarshal([]byte(trimmed), &value); err != nil {
		t.Fatalf("metrics line is not JSON: %v: %q", err, trimmed)
	}
	return trimmed, value
}

// verifyMetricsCount reads one integer count of the metrics line, under the
// given object (the top level or items).
func verifyMetricsCount(t *testing.T, obj map[string]any, key string) float64 {
	t.Helper()
	got, ok := obj[key]
	if !ok {
		t.Fatalf("metrics object has no %s: %v", key, obj)
	}
	count, ok := got.(float64)
	if !ok {
		t.Fatalf("metrics %s = %v, want a count", key, got)
	}
	return count
}

func TestVerifyEffectsFailedWarnsOnceEach(t *testing.T) { // mutation: the marker absent repeats the warnings on the next settle
	resetVerifyConfigWarned(t)
	verifyPOSIXOnly(t)
	dir := t.TempDir()
	brief := verifyBrief(dir, "Verify: true → ok\nVerify: false → ok")
	f := newVerifyFixture(t, metricsImplementerRoster, verifyEffectsCleanReport, brief)
	out, errText, _, code := f.run(t)
	if code != 0 {
		t.Fatalf("code=%d", code)
	}
	value := verifyDoneLine(t, out)
	logDir := verifyEvidenceDir(t, value)
	failedMsg := verifyEffectsFailedMsg(1, 2, logDir)
	if n := strings.Count(errText, failedMsg); n != 1 {
		t.Fatalf("verify-failed warning count = %d, want 1: stderr=%q", n, errText)
	}
	if n := strings.Count(errText, verifyEffectsDivergedMsg); n != 1 {
		t.Fatalf("verify-diverged warning count = %d, want 1: stderr=%q", n, errText)
	}
	// Both warnings are recorded once per report: the marker holds the report.
	for _, kind := range []string{WarningVerifyFailed, WarningVerifyDiverged} {
		marker, ok := readWaitFile(f.sd, "worker", kind+"-warned")
		if !ok || marker != f.report {
			t.Fatalf("marker %s = %q (ok %v), want %q", kind, marker, ok, f.report)
		}
	}
	// Settling the same report again: the claim refuses a second run, so the
	// line carries no verify and neither warning repeats.
	out2, errText2, _, code2 := f.run(t)
	if code2 != 0 {
		t.Fatalf("code=%d", code2)
	}
	if _, ok := verifyDoneLine(t, out2)["verify"]; ok {
		t.Fatalf("the second settle ran the verification again: %v", verifyDoneLine(t, out2))
	}
	if n := strings.Count(errText2, failedMsg) + strings.Count(errText2, verifyEffectsDivergedMsg); n != 0 {
		t.Fatalf("the second settle repeated a verify warning: %q", errText2)
	}
}

func TestVerifyEffectsMarkerSuppressesRepeatWithoutClaim(t *testing.T) { // mutation: the marker absent repeats the warning when the claim is gone
	resetVerifyConfigWarned(t)
	verifyPOSIXOnly(t)
	dir := t.TempDir()
	brief := verifyBrief(dir, "Verify: false → ok")
	f := newVerifyFixture(t, metricsImplementerRoster, verifyEffectsCleanReport, brief)
	out, errText, _, code := f.run(t)
	if code != 0 {
		t.Fatalf("code=%d", code)
	}
	logDir := verifyEvidenceDir(t, verifyDoneLine(t, out))
	if n := strings.Count(errText, verifyEffectsFailedMsg(1, 1, logDir)); n != 1 {
		t.Fatalf("verify-failed warning count = %d, want 1: stderr=%q", n, errText)
	}
	if n := strings.Count(errText, verifyEffectsDivergedMsg); n != 1 {
		t.Fatalf("verify-diverged warning count = %d, want 1: stderr=%q", n, errText)
	}
	// The claim normally refuses a second run of the same report. Removing it
	// isolates the marker as the warnings' once-per-report guard: the run
	// happens again, yet the recorded marker refuses both warnings again. The
	// failed message is matched by its prefix because the new run carries a
	// new evidence directory.
	if err := os.Remove(verifyClaimFile(f.sd, "worker", f.report)); err != nil {
		t.Fatal(err)
	}
	out2, errText2, _, code2 := f.run(t)
	if code2 != 0 {
		t.Fatalf("code=%d", code2)
	}
	items := verifyItems(t, verifyDoneLine(t, out2))
	if len(items) != 1 || items[0]["status"] != "failed" {
		t.Fatalf("the second settle did not run the verification again: %v", items)
	}
	if n := strings.Count(errText2, "Verify of 'worker': 1 of 1 line(s) failed when soho ran them ("); n != 0 {
		t.Fatalf("the marker did not suppress the repeated verify-failed warning: %q", errText2)
	}
	if n := strings.Count(errText2, verifyEffectsDivergedMsg); n != 0 {
		t.Fatalf("the marker did not suppress the repeated verify-diverged warning: %q", errText2)
	}
}

func TestVerifyEffectsWithPartialReportWarnsFailedOnly(t *testing.T) { // mutation: the divergence ignores the [partial] item
	resetVerifyConfigWarned(t)
	verifyPOSIXOnly(t)
	dir := t.TempDir()
	brief := verifyBrief(dir, "Verify: false → ok")
	f := newVerifyFixture(t, metricsImplementerRoster, verifyEffectsPartialReport, brief)
	out, errText, _, code := f.run(t)
	if code != 0 {
		t.Fatalf("code=%d", code)
	}
	logDir := verifyEvidenceDir(t, verifyDoneLine(t, out))
	if n := strings.Count(errText, verifyEffectsFailedMsg(1, 1, logDir)); n != 1 {
		t.Fatalf("verify-failed warning count = %d, want 1: stderr=%q", n, errText)
	}
	if n := strings.Count(errText, verifyEffectsDivergedMsg); n != 0 {
		t.Fatalf("a report with a [partial] item still diverged: %q", errText)
	}
	// The report's own partial warning still fires, counting what the report marked.
	if n := strings.Count(errText, "report of 'worker' marks 1 item(s) partial"); n != 1 {
		t.Fatalf("partial warning count = %d, want 1: stderr=%q", n, errText)
	}
}

func TestVerifyEffectsWithSkippedReportNoDivergence(t *testing.T) { // mutation: the divergence ignores [skipped]
	resetVerifyConfigWarned(t)
	verifyPOSIXOnly(t)
	dir := t.TempDir()
	brief := verifyBrief(dir, "Verify: false → ok")
	f := newVerifyFixture(t, metricsImplementerRoster, verifyEffectsSkippedReport, brief)
	out, errText, _, code := f.run(t)
	if code != 0 {
		t.Fatalf("code=%d", code)
	}
	logDir := verifyEvidenceDir(t, verifyDoneLine(t, out))
	if n := strings.Count(errText, verifyEffectsFailedMsg(1, 1, logDir)); n != 1 {
		t.Fatalf("verify-failed warning count = %d, want 1: stderr=%q", n, errText)
	}
	if n := strings.Count(errText, verifyEffectsDivergedMsg); n != 0 {
		t.Fatalf("a report with a [skipped] item still diverged: %q", errText)
	}
}

func TestVerifyEffectsWithEnvReportNoDivergence(t *testing.T) { // mutation: the divergence ignores the [env] item
	resetVerifyConfigWarned(t)
	verifyPOSIXOnly(t)
	dir := t.TempDir()
	brief := verifyBrief(dir, "Verify: false → ok")
	f := newVerifyFixture(t, metricsImplementerRoster, verifyEffectsEnvReport, brief)
	out, errText, _, code := f.run(t)
	if code != 0 {
		t.Fatalf("code=%d", code)
	}
	logDir := verifyEvidenceDir(t, verifyDoneLine(t, out))
	if n := strings.Count(errText, verifyEffectsFailedMsg(1, 1, logDir)); n != 1 {
		t.Fatalf("verify-failed warning count = %d, want 1: stderr=%q", n, errText)
	}
	if n := strings.Count(errText, verifyEffectsDivergedMsg); n != 0 {
		t.Fatalf("a report with an [env] item still diverged: %q", errText)
	}
}

func TestVerifyEffectsNotRunOnlyNoWarnings(t *testing.T) { // mutation: not-run counted as failed
	resetVerifyConfigWarned(t)
	verifyPOSIXOnly(t)
	dir := t.TempDir()
	brief := verifyBrief(dir, "Verify: echo a | echo b → ok")
	f := newVerifyFixture(t, metricsImplementerRoster, verifyEffectsCleanReport, brief)
	out, errText, _, code := f.run(t)
	if code != 0 {
		t.Fatalf("code=%d", code)
	}
	items := verifyItems(t, verifyDoneLine(t, out))
	// The fixture ran nothing: the shell-syntax line is not-run, and a
	// not-run item counts toward no warning.
	assertStatus(t, items[0], "not-run", "shell syntax is not run (|)")
	if strings.Contains(errText, "Verify of 'worker'") {
		t.Fatalf("a not-run-only run warned verify-failed: %q", errText)
	}
	if strings.Contains(errText, "says ok (no partial, env or skipped item)") {
		t.Fatalf("a not-run-only run warned verify-diverged: %q", errText)
	}
}

func TestVerifyEffectsAllVerifiedNoWarnings(t *testing.T) { // mutation: the failed warning also fires with no failure
	resetVerifyConfigWarned(t)
	verifyPOSIXOnly(t)
	dir := t.TempDir()
	brief := verifyBrief(dir, "Verify: true → ok\nVerify: echo hi → hi")
	f := newVerifyFixture(t, metricsImplementerRoster, verifyEffectsCleanReport, brief)
	out, errText, _, code := f.run(t)
	if code != 0 {
		t.Fatalf("code=%d", code)
	}
	items := verifyItems(t, verifyDoneLine(t, out))
	if len(items) != 2 {
		t.Fatalf("want 2 items, got %d: %v", len(items), items)
	}
	assertVerified(t, items[0], 7, "true")
	assertVerified(t, items[1], 8, "echo hi")
	if strings.Contains(errText, "Verify of 'worker'") || strings.Contains(errText, "says ok (no partial, env or skipped item)") {
		t.Fatalf("an all-verified run warned: %q", errText)
	}
}

func TestVerifyEffectsWarnModeWarns(t *testing.T) { // mutation: warn gives no warning
	resetVerifyConfigWarned(t)
	verifyPOSIXOnly(t)
	dir := t.TempDir()
	brief := verifyBrief(dir, "Verify: true → ok\nVerify: false → ok")
	f := newVerifyFixture(t, metricsImplementerRoster, verifyEffectsCleanReport, brief)
	f.set("verify", "warn")
	f.set("metrics", "on")
	out, errText, _, code := f.run(t)
	if code != 0 {
		t.Fatalf("code=%d", code)
	}
	logDir := verifyEvidenceDir(t, verifyDoneLine(t, out))
	if n := strings.Count(errText, verifyEffectsFailedMsg(1, 2, logDir)); n != 1 {
		t.Fatalf("verify-failed warning count = %d, want 1: stderr=%q", n, errText)
	}
	if n := strings.Count(errText, verifyEffectsDivergedMsg); n != 1 {
		t.Fatalf("verify-diverged warning count = %d, want 1: stderr=%q", n, errText)
	}
	// The partial effect does not apply under warn: the metrics count the
	// report's own items only, and the run's counts still join the line.
	_, metrics := verifyMetricsLine(t, f)
	items, _ := metrics["items"].(map[string]any)
	if items == nil {
		t.Fatalf("metrics line has no items: %v", metrics)
	}
	if got := verifyMetricsCount(t, items, "partial"); got != 0 {
		t.Fatalf("items.partial = %v under warn, want 0", got)
	}
	if got := verifyMetricsCount(t, metrics, "verify_verified"); got != 1 {
		t.Fatalf("verify_verified = %v, want 1", got)
	}
	if got := verifyMetricsCount(t, metrics, "verify_failed"); got != 1 {
		t.Fatalf("verify_failed = %v, want 1", got)
	}
	if got := verifyMetricsCount(t, metrics, "verify_not_run"); got != 0 {
		t.Fatalf("verify_not_run = %v, want 0", got)
	}
}

func TestVerifyEffectsPartialEffectOnlyUnderOn(t *testing.T) { // mutation: the partial effect also applies under warn
	resetVerifyConfigWarned(t)
	verifyPOSIXOnly(t)
	dir := t.TempDir()
	brief := verifyBrief(dir, "Verify: false → ok")
	cases := []struct {
		mode    string
		partial int
	}{
		// The report marks one partial item; the failed verify line joins
		// the metrics partial count only under on (decision 4).
		{"warn", 1},
		{"on", 2},
	}
	for _, tc := range cases {
		t.Run(tc.mode, func(t *testing.T) {
			f := newVerifyFixture(t, metricsImplementerRoster, verifyEffectsPartialReport, brief)
			f.set("verify", tc.mode)
			f.set("metrics", "on")
			out, errText, _, code := f.run(t)
			if code != 0 {
				t.Fatalf("code=%d", code)
			}
			verifyEvidenceDir(t, verifyDoneLine(t, out))
			_, metrics := verifyMetricsLine(t, f)
			items, _ := metrics["items"].(map[string]any)
			if items == nil {
				t.Fatalf("metrics line has no items: %v", metrics)
			}
			if got := verifyMetricsCount(t, items, "partial"); got != float64(tc.partial) {
				t.Fatalf("items.partial under %s = %v, want %d", tc.mode, got, tc.partial)
			}
			// The report's own partial warning counts only what the report
			// marked, whatever the metrics count.
			if n := strings.Count(errText, "report of 'worker' marks 1 item(s) partial"); n != 1 {
				t.Fatalf("partial warning count = %d, want 1: stderr=%q", n, errText)
			}
			if n := strings.Count(errText, "Verify of 'worker': 1 of 1 line(s) failed when soho ran them ("); n != 1 {
				t.Fatalf("verify-failed count under %s = %d, want 1: stderr=%q", tc.mode, n, errText)
			}
		})
	}
}

func TestVerifyEffectsMetricsCountsNoPaths(t *testing.T) { // mutation: not-run counted as failed swaps the counts
	resetVerifyConfigWarned(t)
	verifyPOSIXOnly(t)
	dir := t.TempDir()
	brief := verifyBrief(dir, "Verify: true → ok\nVerify: false → ok\nVerify: echo a | echo b → ok")
	f := newVerifyFixture(t, metricsImplementerRoster, verifyEffectsCleanReport, brief)
	f.set("metrics", "on")
	out, _, _, code := f.run(t)
	if code != 0 {
		t.Fatalf("code=%d", code)
	}
	value := verifyDoneLine(t, out)
	logDir := verifyEvidenceDir(t, value)
	raw, metrics := verifyMetricsLine(t, f)
	if got := verifyMetricsCount(t, metrics, "verify_verified"); got != 1 {
		t.Fatalf("verify_verified = %v, want 1", got)
	}
	if got := verifyMetricsCount(t, metrics, "verify_failed"); got != 1 {
		t.Fatalf("verify_failed = %v, want 1", got)
	}
	if got := verifyMetricsCount(t, metrics, "verify_not_run"); got != 1 {
		t.Fatalf("verify_not_run = %v, want 1", got)
	}
	// verify=on counts the failed line as a partial item (decision 4).
	items, _ := metrics["items"].(map[string]any)
	if items == nil {
		t.Fatalf("metrics line has no items: %v", metrics)
	}
	if got := verifyMetricsCount(t, items, "partial"); got != 1 {
		t.Fatalf("items.partial = %v, want 1", got)
	}
	// The package contract: counts only — no path, no command.
	if strings.Contains(raw, logDir) {
		t.Fatalf("the metrics line carries the evidence directory: %s", raw)
	}
	if strings.Contains(raw, dir) {
		t.Fatalf("the metrics line carries the worktree path: %s", raw)
	}
	if strings.Contains(raw, "echo a | echo b") {
		t.Fatalf("the metrics line carries a command: %s", raw)
	}
}

func TestVerifyEffectsMetricsOmitCountsWithoutARun(t *testing.T) { // mutation: the counts are written when nothing ran
	resetVerifyConfigWarned(t)
	cases := map[string]struct {
		brief string
		mode  string
	}{
		"no Verify line": {brief: verifyBrief("", "")},
		"verify=off":     {brief: verifyBrief("", "Verify: true → ok"), mode: "off"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			resetVerifyConfigWarned(t)
			f := newVerifyFixture(t, metricsImplementerRoster, verifyEffectsCleanReport, tc.brief)
			f.set("metrics", "on")
			if tc.mode != "" {
				f.set("verify", tc.mode)
			}
			if _, _, _, code := f.run(t); code != 0 {
				t.Fatalf("code=%d", code)
			}
			_, metrics := verifyMetricsLine(t, f)
			for _, key := range []string{"verify_verified", "verify_failed", "verify_not_run"} {
				if _, present := metrics[key]; present {
					t.Fatalf("%s is in the metrics line though nothing ran: %v", key, metrics)
				}
			}
		})
	}
}
