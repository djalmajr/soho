package wait

// SOH-676 / SOH-670: a go test Verify: line that ran no test is failed. A
// blocked-by-scope report with no recorded edits, or any report whose Files
// changed is only None, runs no Verify: line at settle; real edits still run.

import (
	"github.com/djalmajr/soho/internal/gotest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// writeFakeGateScript writes an executable script that prints the canned
// stdout (and stderr, when given) and exits 0. The Verify: command names it
// followed by `test ./x/ -run ...` tokens, so the settle's go-test detector
// sees the wrapper form while the script ignores its arguments.
func writeFakeGateScript(t *testing.T, dir, stdout, stderr string) string {
	t.Helper()
	var b strings.Builder
	b.WriteString("#!/bin/sh\n")
	if stdout != "" {
		b.WriteString("cat <<'EOF'\n" + stdout + "EOF\n")
	}
	if stderr != "" {
		b.WriteString("cat <<'EOF' >&2\n" + stderr + "EOF\n")
	}
	b.WriteString("exit 0\n")
	path := filepath.Join(dir, "fakegate")
	if err := os.WriteFile(path, []byte(b.String()), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestVerifyNoTestsSinglePackageNoRun(t *testing.T) { // E1; mutation: remove the no-tests check
	resetVerifyConfigWarned(t)
	verifyPOSIXOnly(t)
	dir := t.TempDir()
	script := writeFakeGateScript(t, dir, "ok  \texample/x\t0.01s [no tests to run]\n", "")
	brief := verifyBrief(dir, "Verify: "+script+" test ./x/ -run '^TestMissing$' → ok")
	f := newVerifyFixture(t, metricsImplementerRoster, metricsImplementerReport, brief)
	out, _, _, code := f.run(t)
	if code != 0 {
		t.Fatalf("code=%d", code)
	}
	items := verifyItems(t, verifyDoneLine(t, out))
	if len(items) != 1 {
		t.Fatalf("want 1 item, got %v", items)
	}
	assertStatus(t, items[0], "failed", "no test matched -run")
}

func TestVerifyNoTestsMixedPackagesVerified(t *testing.T) { // E2; mutation: fail when any package has no tests
	resetVerifyConfigWarned(t)
	verifyPOSIXOnly(t)
	dir := t.TempDir()
	script := writeFakeGateScript(t, dir, "ok  \texample/x\t0.02s\nok  \texample/y\t0.01s [no tests to run]\n", "")
	brief := verifyBrief(dir, "Verify: "+script+" test ./x/ ./y/ -run '^TestThing$' → ok")
	f := newVerifyFixture(t, metricsImplementerRoster, metricsImplementerReport, brief)
	out, _, _, code := f.run(t)
	if code != 0 {
		t.Fatalf("code=%d", code)
	}
	items := verifyItems(t, verifyDoneLine(t, out))
	if len(items) != 1 {
		t.Fatalf("want 1 item, got %v", items)
	}
	assertVerified(t, items[0], 7, script+" test ./x/ ./y/ -run '^TestThing$'")
}

func TestVerifyNoTestsWarningOnly(t *testing.T) { // E3; mutation: match only the [no tests to run] form
	resetVerifyConfigWarned(t)
	verifyPOSIXOnly(t)
	dir := t.TempDir()
	script := writeFakeGateScript(t, dir, "", "testing: warning: no tests to run\nPASS\n")
	brief := verifyBrief(dir, "Verify: "+script+" test ./x/ -run '^TestMissing$' → ok")
	f := newVerifyFixture(t, metricsImplementerRoster, metricsImplementerReport, brief)
	out, _, _, code := f.run(t)
	if code != 0 {
		t.Fatalf("code=%d", code)
	}
	items := verifyItems(t, verifyDoneLine(t, out))
	if len(items) != 1 {
		t.Fatalf("want 1 item, got %v", items)
	}
	assertStatus(t, items[0], "failed", "no test matched -run")
}

func TestVerifyNoTestsNonGoTestControl(t *testing.T) { // E4 control: a non-go-test line is untouched
	resetVerifyConfigWarned(t)
	verifyPOSIXOnly(t)
	dir := t.TempDir()
	script := writeFakeGateScript(t, dir, "ok  \texample/x\t0.01s [no tests to run]\n", "")
	brief := verifyBrief(dir, "Verify: "+script+" → ok")
	f := newVerifyFixture(t, metricsImplementerRoster, metricsImplementerReport, brief)
	out, _, _, code := f.run(t)
	if code != 0 {
		t.Fatalf("code=%d", code)
	}
	items := verifyItems(t, verifyDoneLine(t, out))
	if len(items) != 1 {
		t.Fatalf("want 1 item, got %v", items)
	}
	assertVerified(t, items[0], 7, script)
}

func TestVerifyNoTestsDetectionTable(t *testing.T) {
	commands := map[string]bool{
		"go test ./x/ -run '^TestA$'": true,
		"go test ./x/":                true,
		"/tmp/contained-go.sh /tree test ./x/ -run '^TestA$'": true,
		"/tmp/contained-go.sh /tree test ./x/":                false,
		"/tmp/fakegate":                                       false,
		"true":                                                false,
	}
	for command, want := range commands {
		if got := gotest.IsGoTestRunCommand(strings.Fields(command)); got != want {
			t.Errorf("verifyGoTestRunCommand(%q) = %v, want %v", command, got, want)
		}
	}
	outputs := map[string]bool{
		"ok  \texample/x\t0.01s [no tests to run]\n":                         true,
		"?   \texample/x\t[no test files]\n":                                 true,
		"testing: warning: no tests to run\n":                                true,
		"ok  \texample/x\t0.02s\nok  \texample/y\t0.01s [no tests to run]\n": false,
		"ok  \texample/x\t(cached)\n":                                        false,
		"testing: warning: no tests to run\nok  \texample/x\t0.01s\n":        false,
		"": false,
	}
	for output, want := range outputs {
		if got := gotest.NoTestRanText(output); got != want {
			t.Errorf("verifyNoTestRan(%q) = %v, want %v", output, got, want)
		}
	}
}

func TestVerifySkipBlockedByScope(t *testing.T) { // E5 + lifetime; mutation: remove the blocked-by-scope skip
	resetVerifyConfigWarned(t)
	verifyPOSIXOnly(t)
	dir := t.TempDir()
	marker := filepath.Join(dir, "ran")
	brief := verifyBrief(dir, "Verify: touch "+marker+" → ok")
	report := "# Report\n\n- [done] attempted\n\nblocked-by-scope: internal/other/file.go:12 — needs a change outside owned files\n"
	f := newVerifyFixture(t, metricsImplementerRoster, report, brief)
	out, errText, _, code := f.run(t)
	if code != 0 {
		t.Fatalf("code=%d", code)
	}
	items := verifyItems(t, verifyDoneLine(t, out))
	if len(items) != 1 {
		t.Fatalf("want 1 item, got %v", items)
	}
	assertStatus(t, items[0], "not-run", "report is blocked by scope")
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatalf("gate ran despite blocked-by-scope report (stat err=%v)", err)
	}
	if strings.Contains(errText, "verify-diverged") || strings.Contains(errText, "Verify of 'worker'") {
		t.Fatalf("a skipped run warned verify-diverged/failed: %q", errText)
	}
	// Lifetime: the one-run claim was taken, so a later settle runs nothing.
	if _, err := os.Stat(verifyClaimFile(f.sd, "worker", f.report)); err != nil {
		t.Fatalf("claim file missing after skip: %v", err)
	}
	out2, _, _, code2 := f.run(t)
	if code2 != 0 {
		t.Fatalf("second code=%d", code2)
	}
	if _, ok := verifyDoneLine(t, out2)["verify"]; ok {
		t.Fatalf("second settle re-ran a skipped verification: %v", verifyDoneLine(t, out2))
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatalf("gate ran on the second settle (stat err=%v)", err)
	}
}

func TestVerifyBlockedByScopeWithChangesRuns(t *testing.T) { // F1: mixed report; mutation: restore the marker-only skip
	resetVerifyConfigWarned(t)
	verifyPOSIXOnly(t)
	dir := t.TempDir()
	marker := filepath.Join(dir, "ran")
	brief := verifyBrief(dir, "Verify: touch "+marker+" → ok")
	report := "# Report\n\nblocked-by-scope: internal/other/file.go:12 — needs a change outside owned files\n\n## Files changed\n- `internal/wait/verify.go` — touched\n"
	f := newVerifyFixture(t, metricsImplementerRoster, report, brief)
	out, _, _, code := f.run(t)
	if code != 0 {
		t.Fatalf("code=%d", code)
	}
	items := verifyItems(t, verifyDoneLine(t, out))
	if len(items) != 1 {
		t.Fatalf("want 1 item, got %v", items)
	}
	assertVerified(t, items[0], 7, "touch "+marker)
	if _, err := os.Stat(marker); err != nil {
		t.Fatalf("a blocked report with real changes did not run its Verify line: %v", err)
	}
}

func TestVerifyBlockedByScopeFilesChangedNoneSkips(t *testing.T) { // F1: marker plus None; mutation: ignore the None condition
	resetVerifyConfigWarned(t)
	verifyPOSIXOnly(t)
	dir := t.TempDir()
	marker := filepath.Join(dir, "ran")
	brief := verifyBrief(dir, "Verify: touch "+marker+" → ok")
	report := "# Report\n\nblocked-by-scope: internal/other/file.go:12 — needs a change outside owned files\n\n## Files changed\n- None\n"
	f := newVerifyFixture(t, metricsImplementerRoster, report, brief)
	out, _, _, code := f.run(t)
	if code != 0 {
		t.Fatalf("code=%d", code)
	}
	items := verifyItems(t, verifyDoneLine(t, out))
	if len(items) != 1 {
		t.Fatalf("want 1 item, got %v", items)
	}
	assertStatus(t, items[0], "not-run", "report is blocked by scope")
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatalf("gate ran despite a blocked report with no edits (stat err=%v)", err)
	}
}

func TestVerifySkipFilesChangedNone(t *testing.T) { // E6; mutation: remove the Files changed None skip
	resetVerifyConfigWarned(t)
	verifyPOSIXOnly(t)
	dir := t.TempDir()
	marker := filepath.Join(dir, "ran")
	brief := verifyBrief(dir, "Verify: touch "+marker+" → ok")
	report := "# Report\n\n- [partial] stopped on a scope block\n\n## Files changed\n\nNone\n"
	f := newVerifyFixture(t, metricsImplementerRoster, report, brief)
	out, errText, _, code := f.run(t)
	if code != 0 {
		t.Fatalf("code=%d", code)
	}
	items := verifyItems(t, verifyDoneLine(t, out))
	if len(items) != 1 {
		t.Fatalf("want 1 item, got %v", items)
	}
	assertStatus(t, items[0], "not-run", "report changed nothing")
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatalf("gate ran despite Files changed None (stat err=%v)", err)
	}
	if strings.Contains(errText, "verify-diverged") || strings.Contains(errText, "Verify of 'worker'") {
		t.Fatalf("a skipped run warned verify-diverged/failed: %q", errText)
	}
	if _, err := os.Stat(verifyClaimFile(f.sd, "worker", f.report)); err != nil {
		t.Fatalf("claim file missing after skip: %v", err)
	}
}

func TestVerifySkipFencedBlockedRuns(t *testing.T) { // hostile: blocked-by-scope inside a fence must not skip
	resetVerifyConfigWarned(t)
	verifyPOSIXOnly(t)
	dir := t.TempDir()
	marker := filepath.Join(dir, "ran")
	brief := verifyBrief(dir, "Verify: touch "+marker+" → ok")
	report := "# Report\n\n```\nblocked-by-scope: internal/other/file.go:12 — quoted in a fence\n```\n\n## Files changed\n- `internal/wait/verify.go` — touched\n"
	f := newVerifyFixture(t, metricsImplementerRoster, report, brief)
	out, _, _, code := f.run(t)
	if code != 0 {
		t.Fatalf("code=%d", code)
	}
	items := verifyItems(t, verifyDoneLine(t, out))
	if len(items) != 1 {
		t.Fatalf("want 1 item, got %v", items)
	}
	assertVerified(t, items[0], 7, "touch "+marker)
	if _, err := os.Stat(marker); err != nil {
		t.Fatalf("a fenced blocked-by-scope line wrongly skipped the run: %v", err)
	}
}

func TestVerifySkipControlRealChangeRuns(t *testing.T) { // E7 control: a real change with no block runs as today
	resetVerifyConfigWarned(t)
	verifyPOSIXOnly(t)
	dir := t.TempDir()
	marker := filepath.Join(dir, "ran")
	brief := verifyBrief(dir, "Verify: touch "+marker+" → ok")
	report := "# Report\n\n## Files changed\n- `internal/wait/verify.go` — touched\n"
	f := newVerifyFixture(t, metricsImplementerRoster, report, brief)
	out, _, _, code := f.run(t)
	if code != 0 {
		t.Fatalf("code=%d", code)
	}
	items := verifyItems(t, verifyDoneLine(t, out))
	if len(items) != 1 {
		t.Fatalf("want 1 item, got %v", items)
	}
	assertVerified(t, items[0], 7, "touch "+marker)
	if _, err := os.Stat(marker); err != nil {
		t.Fatalf("a real-change report did not run its Verify line: %v", err)
	}
}

func TestVerifySkipBlockedByScopeNoneStatementRuns(t *testing.T) { // round-1 E1/F1; mutation: restore prefix scan
	resetVerifyConfigWarned(t)
	verifyPOSIXOnly(t)
	dir := t.TempDir()
	marker := filepath.Join(dir, "ran")
	brief := verifyBrief(dir, "Verify: touch "+marker+" → ok")
	report := "# Report\n\nblocked-by-scope: none. The gate passes as-is and nothing is outside the slice.\n\n## Files changed\n- `internal/wait/verify.go` — touched\n"
	f := newVerifyFixture(t, metricsImplementerRoster, report, brief)
	out, _, _, code := f.run(t)
	if code != 0 {
		t.Fatalf("code=%d", code)
	}
	items := verifyItems(t, verifyDoneLine(t, out))
	if len(items) != 1 {
		t.Fatalf("want 1 item, got %v", items)
	}
	assertVerified(t, items[0], 7, "touch "+marker)
	if _, err := os.Stat(marker); err != nil {
		t.Fatalf("a blocked-by-scope: none report did not run its Verify line: %v", err)
	}
}

func TestVerifySkipListItemBlockedByScopeSkips(t *testing.T) { // round-1 E3/F1; mutation: ignore list items
	resetVerifyConfigWarned(t)
	verifyPOSIXOnly(t)
	dir := t.TempDir()
	marker := filepath.Join(dir, "ran")
	brief := verifyBrief(dir, "Verify: touch "+marker+" → ok")
	report := "# Report\n\n- blocked-by-scope: internal/other/file.go:3 — needs a change outside owned files\n\n## Files changed\n- None\n"
	f := newVerifyFixture(t, metricsImplementerRoster, report, brief)
	out, _, _, code := f.run(t)
	if code != 0 {
		t.Fatalf("code=%d", code)
	}
	items := verifyItems(t, verifyDoneLine(t, out))
	if len(items) != 1 {
		t.Fatalf("want 1 item, got %v", items)
	}
	assertStatus(t, items[0], "not-run", "report is blocked by scope")
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatalf("gate ran despite list-item blocked-by-scope report (stat err=%v)", err)
	}
}

func TestVerifyNoTestsTextExpectationNoRunFails(t *testing.T) { // round-1 E4/F2; mutation: text-path condition false
	resetVerifyConfigWarned(t)
	verifyPOSIXOnly(t)
	dir := t.TempDir()
	script := writeFakeGateScript(t, dir, "", "testing: warning: no tests to run\nPASS\n")
	brief := verifyBrief(dir, "Verify: "+script+" test ./x/ -run '^TestMissing$' → PASS")
	f := newVerifyFixture(t, metricsImplementerRoster, metricsImplementerReport, brief)
	out, _, _, code := f.run(t)
	if code != 0 {
		t.Fatalf("code=%d", code)
	}
	items := verifyItems(t, verifyDoneLine(t, out))
	if len(items) != 1 {
		t.Fatalf("want 1 item, got %v", items)
	}
	assertStatus(t, items[0], "failed", "no test matched -run")
}

func TestVerifySkipFilesChangedNonePlusRealFileRuns(t *testing.T) { // round-1 E5/F2; mutation: len(items) >= 1
	resetVerifyConfigWarned(t)
	verifyPOSIXOnly(t)
	dir := t.TempDir()
	marker := filepath.Join(dir, "ran")
	brief := verifyBrief(dir, "Verify: touch "+marker+" → ok")
	report := "# Report\n\n## Files changed\n\nNone\n- `internal/wait/verify.go` — touched\n"
	f := newVerifyFixture(t, metricsImplementerRoster, report, brief)
	out, _, _, code := f.run(t)
	if code != 0 {
		t.Fatalf("code=%d", code)
	}
	items := verifyItems(t, verifyDoneLine(t, out))
	if len(items) != 1 {
		t.Fatalf("want 1 item, got %v", items)
	}
	assertVerified(t, items[0], 7, "touch "+marker)
	if _, err := os.Stat(marker); err != nil {
		t.Fatalf("a None-plus-real-file report did not run its Verify line: %v", err)
	}
}

func TestVerifyNoTestsJSONRanVerified(t *testing.T) { // round-1 E6/F3 ran; mutation: ignore -json
	resetVerifyConfigWarned(t)
	verifyPOSIXOnly(t)
	dir := t.TempDir()
	stdout := "{\"Action\":\"run\",\"Package\":\"example/x\",\"Test\":\"TestThing\"}\n" +
		"{\"Action\":\"pass\",\"Package\":\"example/x\",\"Test\":\"TestThing\",\"Elapsed\":0}\n" +
		"{\"Action\":\"output\",\"Package\":\"example/x\",\"Output\":\"testing: warning: no tests to run\\n\"}\n" +
		"{\"Action\":\"pass\",\"Package\":\"example/x\",\"Elapsed\":0.01}\n" +
		"not a json line\n"
	script := writeFakeGateScript(t, dir, stdout, "")
	brief := verifyBrief(dir, "Verify: "+script+" test ./x/ -json -run '^TestThing$' → ok")
	f := newVerifyFixture(t, metricsImplementerRoster, metricsImplementerReport, brief)
	out, _, _, code := f.run(t)
	if code != 0 {
		t.Fatalf("code=%d", code)
	}
	items := verifyItems(t, verifyDoneLine(t, out))
	if len(items) != 1 {
		t.Fatalf("want 1 item, got %v", items)
	}
	assertVerified(t, items[0], 7, script+" test ./x/ -json -run '^TestThing$'")
}

func TestVerifyNoTestsJSONNoRunFails(t *testing.T) { // round-1 E6/F3 no-run; mutation: ignore -json package events
	resetVerifyConfigWarned(t)
	verifyPOSIXOnly(t)
	dir := t.TempDir()
	stdout := "{\"Action\":\"run\",\"Package\":\"example/x\"}\n" +
		"{\"Action\":\"output\",\"Package\":\"example/x\",\"Output\":\"testing: warning: no tests to run\\n\"}\n" +
		"{\"Action\":\"pass\",\"Package\":\"example/x\",\"Elapsed\":0.01}\n"
	script := writeFakeGateScript(t, dir, stdout, "")
	brief := verifyBrief(dir, "Verify: "+script+" test ./x/ -json -run '^TestMissing$' → ok")
	f := newVerifyFixture(t, metricsImplementerRoster, metricsImplementerReport, brief)
	out, _, _, code := f.run(t)
	if code != 0 {
		t.Fatalf("code=%d", code)
	}
	items := verifyItems(t, verifyDoneLine(t, out))
	if len(items) != 1 {
		t.Fatalf("want 1 item, got %v", items)
	}
	assertStatus(t, items[0], "failed", "no test matched -run")
}
