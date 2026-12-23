package dispatch

// SOH-587 (stage a, decision 4 and 5): the Verify: lines in the brief lint.
// One test per row of the brief's Expected result: a malformed line warns in
// brief_lint=warn and refuses in strict (MissingMessage is the refusal
// channel the CLI turns into exit 2), a whole-suite command warns and never
// refuses in strict alike, a brief without Verify: lines changes nothing, and
// the dispatch sidecar records verify_count when there is at least one.

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/core"
)

// writeVerifyBrief writes a complete brief without a Type: line and one owned
// path, with the given Verify: lines appended after Report (line 12 onward,
// outside fenced code). Without a Type: line and with the declared sections,
// the fixture produces no findings of its own.
func writeVerifyBrief(t *testing.T, dir string, verifyLines ...string) string {
	t.Helper()
	body := "# Goal\nDo it.\n# Expected result\nDone.\n# Owned files\n- `internal/a/1.go`\n\n# Forbidden\nNo commit or push.\n# Report\nDone.\n"
	for _, line := range verifyLines {
		body += line + "\n"
	}
	body += "## Checklist\n- [ ] one\n"
	brief := filepath.Join(dir, "brief.md")
	if err := os.WriteFile(brief, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return brief
}

func verifyTestLint(brief string, mode string, options BriefLintOptions) BriefLintResult {
	return BriefLintFindings(brief, &core.Config{Entries: map[string]core.ConfigEntry{}}, sliceSizeTestEnv(filepath.Dir(brief), mode), options)
}

func TestVerifyMalformedWarnsAndStrictRefuses(t *testing.T) {
	root := t.TempDir()
	brief := writeVerifyBrief(t, root, "Verify: echo ok", "Verify: → ok")
	want := "malformed Verify line 12: missing the → <expected> part; malformed Verify line 13: empty command"
	warn := verifyTestLint(brief, "warn", BriefLintOptions{})
	if warn.Mode != "warn" {
		t.Fatalf("mode = %q, want warn", warn.Mode)
	}
	if warn.MissingMessage != want {
		t.Errorf("warn MissingMessage = %q, want %q", warn.MissingMessage, want)
	}
	strict := verifyTestLint(brief, "strict", BriefLintOptions{})
	if strict.Mode != "strict" {
		t.Fatalf("mode = %q, want strict", strict.Mode)
	}
	// The CLI refuses on MissingMessage in strict mode (exit 2) and warns on
	// it in warn mode: the findings must ride the refusal channel in both.
	if strict.MissingMessage != want {
		t.Errorf("strict MissingMessage = %q, want %q", strict.MissingMessage, want)
	}
}

func TestVerifyWholeSuiteWarnsAndStrictNeverRefuses(t *testing.T) {
	root := t.TempDir()
	brief := writeVerifyBrief(t, root, "Verify: go test ./... → ok")
	want := fmt.Sprintf("brief %s: Verify line 12 runs a whole suite (go test ./...); name the packages or add a -run filter", brief)
	for _, mode := range []string{"warn", "strict"} {
		result := verifyTestLint(brief, mode, BriefLintOptions{})
		if len(result.Warnings) != 1 || result.Warnings[0] != want {
			t.Errorf("%s: Warnings = %q, want [%q]", mode, result.Warnings, want)
		}
		if result.MissingMessage != "" {
			t.Errorf("%s: the suite warning must never refuse, MissingMessage = %q", mode, result.MissingMessage)
		}
		for _, unseen := range result.UnseenPaths {
			if unseen == want {
				t.Errorf("%s: the suite warning must never join UnseenPaths", mode)
			}
		}
	}
}

func TestVerifyGoCDirWholeSuiteWarns(t *testing.T) {
	// SOH-807: a monorepo Verify line runs the suite from a subdirectory
	// with `go -C sub test ./...` — and the `go -C=sub test ./...` form the
	// go command also accepts: the whole-suite warning fires like the plain
	// form in warn and strict alike, a -run filter silences it, and the
	// boundary forms that are no go test command warn nothing.
	root := t.TempDir()
	brief := writeVerifyBrief(t, root,
		"Verify: go -C sub test ./... → ok",
		"Verify: go -C=sub test ./... → ok",
		"Verify: go -C sub test -run X ./... → ok",
		"Verify: go -C sub test ./internal/briefverify/ -count=1 → ok",
		"Verify: go -C → ok")
	want := []string{
		fmt.Sprintf("brief %s: Verify line 12 runs a whole suite (go -C sub test ./...); name the packages or add a -run filter", brief),
		fmt.Sprintf("brief %s: Verify line 13 runs a whole suite (go -C=sub test ./...); name the packages or add a -run filter", brief),
	}
	for _, mode := range []string{"warn", "strict"} {
		result := verifyTestLint(brief, mode, BriefLintOptions{})
		if len(result.Warnings) != 2 || result.Warnings[0] != want[0] || result.Warnings[1] != want[1] {
			t.Errorf("%s: Warnings = %q, want %q", mode, result.Warnings, want)
		}
		if result.MissingMessage != "" {
			t.Errorf("%s: the suite warning must never refuse, MissingMessage = %q", mode, result.MissingMessage)
		}
	}
}

func TestVerifyAbsentBriefUnchanged(t *testing.T) {
	root := t.TempDir()
	brief := writeVerifyBrief(t, root)
	result := verifyTestLint(brief, "warn", BriefLintOptions{})
	for _, warning := range result.Warnings {
		if strings.Contains(warning, "Verify") {
			t.Errorf("a brief without Verify: lines warned: %q", warning)
		}
	}
	if result.MissingMessage != "" {
		t.Errorf("a brief without Verify: lines refused: %q", result.MissingMessage)
	}
	sidecar := filepath.Join(root, "worker.dispatch.json")
	if err := WriteSidecar(sidecar, "codex", "m1", "high", "accepted", "", ""); err != nil {
		t.Fatal(err)
	}
	obj := sliceSizeSidecarObject(t, sidecar)
	if _, present := obj.Get("verify_count"); present {
		t.Error("a brief without Verify: lines records no verify_count")
	}
}

func TestVerifyCountSidecar(t *testing.T) {
	root := t.TempDir()
	brief := writeVerifyBrief(t, root, "Verify: go test ./internal/briefverify/ → ok", "Verify: echo hi → hi")
	verifyTestLint(brief, "warn", BriefLintOptions{})
	sidecar := filepath.Join(root, "worker.dispatch.json")
	if err := WriteSidecar(sidecar, "codex", "m1", "high", "accepted", "", ""); err != nil {
		t.Fatal(err)
	}
	obj := sliceSizeSidecarObject(t, sidecar)
	if got := fmt.Sprint(mustSidecarField(t, obj, "verify_count")); got != "2" {
		t.Errorf("verify_count=%s, want 2", got)
	}
}

func TestVerifyCountSidecarRecordsOffModeReadOnlyAndMalformedOnly(t *testing.T) {
	// The record follows the sidecarSliceRecord pattern: the mode silences
	// the findings, never the record, and decision 5 gates on the count, not
	// the role. Malformed lines are not Verify lines, so they record no count.
	root := t.TempDir()
	off := writeVerifyBrief(t, root, "Verify: echo a → ok")
	verifyTestLint(off, "off", BriefLintOptions{})
	offSidecar := filepath.Join(root, "off.dispatch.json")
	if err := WriteSidecar(offSidecar, "codex", "m1", "high", "accepted", "", ""); err != nil {
		t.Fatal(err)
	}
	offObj := sliceSizeSidecarObject(t, offSidecar)
	if got := fmt.Sprint(mustSidecarField(t, offObj, "verify_count")); got != "1" {
		t.Errorf("brief_lint=off: verify_count=%s, want 1", got)
	}
	if result := verifyTestLint(off, "off", BriefLintOptions{}); result.MissingMessage != "" || len(result.Warnings) != 0 {
		t.Errorf("brief_lint=off must silence the findings: missing=%q warnings=%q", result.MissingMessage, result.Warnings)
	}

	readOnly := writeVerifyBrief(t, root, "Verify: echo b → exit 3")
	verifyTestLint(readOnly, "warn", BriefLintOptions{ReadOnly: true})
	readOnlySidecar := filepath.Join(root, "read.dispatch.json")
	if err := WriteSidecar(readOnlySidecar, "codex", "m1", "high", "accepted", "", ""); err != nil {
		t.Fatal(err)
	}
	readOnlyObj := sliceSizeSidecarObject(t, readOnlySidecar)
	if got := fmt.Sprint(mustSidecarField(t, readOnlyObj, "verify_count")); got != "1" {
		t.Errorf("read-only role: verify_count=%s, want 1", got)
	}

	malformedOnly := writeVerifyBrief(t, root, "Verify: echo ok")
	findings := verifyTestLint(malformedOnly, "warn", BriefLintOptions{ReadOnly: true})
	if !strings.Contains(findings.MissingMessage, "malformed Verify line 12: missing the → <expected> part") {
		t.Errorf("a read-only brief reports malformed Verify lines too: %q", findings.MissingMessage)
	}
	malformedSidecar := filepath.Join(root, "malformed.dispatch.json")
	if err := WriteSidecar(malformedSidecar, "codex", "m1", "high", "accepted", "", ""); err != nil {
		t.Fatal(err)
	}
	malformedObj := sliceSizeSidecarObject(t, malformedSidecar)
	if _, present := malformedObj.Get("verify_count"); present {
		t.Error("a brief with only malformed Verify lines records no verify_count")
	}
}

// SOH-944: a Hard verify: line has the faults and warnings of Verify:, and a
// read-only role never runs it, so there the well-formed line is a fault too.
func TestVerifyHardLint(t *testing.T) {
	root := t.TempDir()
	brief := writeVerifyBrief(t, root, "Hard verify: echo ok", "Hard verify: go test ./... → ok", "Hard verify: echo 'a' → ok")
	malformed := "malformed Hard verify line 12: missing the → <expected> part"
	for _, mode := range []string{"warn", "strict"} {
		edit := verifyTestLint(brief, mode, BriefLintOptions{})
		if edit.MissingMessage != malformed {
			t.Errorf("%s: edit role faults = %q, want %q", mode, edit.MissingMessage, malformed)
		}
		warnings := strings.Join(edit.Warnings, "\n")
		for _, want := range []string{"Hard verify line 13 runs a whole suite", "Hard verify line 14 quotes an argument"} {
			if !strings.Contains(warnings, want) {
				t.Errorf("%s: warnings %q lack %q", mode, warnings, want)
			}
		}
		readOnly := verifyTestLint(brief, mode, BriefLintOptions{ReadOnly: true}).MissingMessage
		for _, want := range []string{malformed, "Hard verify line 13 never runs for a read-only role", "Hard verify line 14 never runs for a read-only role"} {
			if !strings.Contains(readOnly, want) {
				t.Errorf("%s: read-only faults %q lack %q", mode, readOnly, want)
			}
		}
	}
	control := verifyTestLint(writeVerifyBrief(t, root, "Verify: true → ok"), "strict", BriefLintOptions{ReadOnly: true})
	if control.MissingMessage != "" {
		t.Errorf("a Verify: line faults a read-only role: %q", control.MissingMessage)
	}
}
