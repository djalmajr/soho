package cli

import (
	"bytes"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/jsonjs"
	"github.com/djalmajr/soho/internal/platform"
)

// captureDispatchOutput runs emit with platform.Stdout captured and returns
// its exit code and printed line.
func captureDispatchOutput(t *testing.T, emit func() int) (int, string) {
	t.Helper()
	old := platform.Stdout
	var out bytes.Buffer
	platform.Stdout = &out
	defer func() { platform.Stdout = old }()
	return emit(), out.String()
}

// evidenceReferencesFixture is one settled wait object carrying the
// evidence_references projection of the wait: two checks in report order (a
// verified row and a contradicted one), an empty malformed array and the
// truncation flag. want is its exact serialization, so a forwarded object is
// compared whole, order included.
func evidenceReferencesFixture() (*jsonjs.Object, string) {
	last := jsonjs.O("status", "done", "report", "/tmp/report.md")
	last.Set("evidence_references", jsonjs.O(
		"checks", []any{
			jsonjs.O("report_line", 9, "kind", "test", "path", "alpha_test.go", "line", 3, "result", "verified"),
			jsonjs.O("report_line", 10, "kind", "test", "path", "alpha_test.go", "line", 3, "result", "test-name-mismatch"),
		},
		"malformed_lines", []any{},
		"truncated", true,
	))
	want := `"evidence_references":{"checks":[{"report_line":9,"kind":"test","path":"alpha_test.go","line":3,"result":"verified"},{"report_line":10,"kind":"test","path":"alpha_test.go","line":3,"result":"test-name-mismatch"}],"malformed_lines":[],"truncated":true}`
	return last, want
}

// SOH-541: the dispatch that waits copies the wait's evidence_references
// object unchanged to its own result, on both paths — the fresh dispatch and
// the duplicate-dispatch history path that forwards the same settlement
// fields.
func TestDispatchResultCopiesEvidenceReferences(t *testing.T) {
	last, want := evidenceReferencesFixture()
	t.Run("emitDispatchResult copies the object unchanged", func(t *testing.T) {
		code, out := captureDispatchOutput(t, func() int {
			return emitDispatchResult("worker", "implementer", "implement", "brief.md", "/tmp/report.md", "", "done", false, last, 0, t.TempDir(), false, false)
		})
		if code != 0 {
			t.Fatalf("code=%d out=%s", code, out)
		}
		if !strings.Contains(out, want) {
			t.Fatalf("missing evidence_references in dispatch output: %s", out)
		}
	})
	t.Run("emitDuplicateDispatchResult copies the object unchanged", func(t *testing.T) {
		report := t.TempDir() + "/report.md"
		writeRoleFixture(t, report, "<!-- report: completed -->\n")
		dup := &dispatchDuplicate{report: report, composed: "brief.md", duplicateOf: "original.md"}
		code, out := captureDispatchOutput(t, func() int {
			return emitDuplicateDispatchResult("worker", "implementer", "implement", dup, last, 0, t.TempDir(), dispatchWriter{})
		})
		if code != 0 {
			t.Fatalf("code=%d out=%s", code, out)
		}
		if !strings.Contains(out, want) {
			t.Fatalf("missing evidence_references in duplicate dispatch output: %s", out)
		}
	})
	t.Run("a wait line without the key keeps none", func(t *testing.T) {
		plain := jsonjs.O("status", "done", "report", "/tmp/report.md")
		report := t.TempDir() + "/report.md"
		writeRoleFixture(t, report, "<!-- report: completed -->\n")
		dup := &dispatchDuplicate{report: report, composed: "brief.md", duplicateOf: "original.md"}
		for name, emit := range map[string]func() int{
			"dispatch": func() int {
				return emitDispatchResult("worker", "implementer", "implement", "brief.md", "/tmp/report.md", "", "done", false, plain, 0, t.TempDir(), false, false)
			},
			"duplicate": func() int {
				return emitDuplicateDispatchResult("worker", "implementer", "implement", dup, plain, 0, t.TempDir(), dispatchWriter{})
			},
		} {
			code, out := captureDispatchOutput(t, emit)
			if code != 0 {
				t.Fatalf("%s: code=%d out=%s", name, code, out)
			}
			if strings.Contains(out, "evidence_references") {
				t.Fatalf("%s: evidence_references invented for a wait line without it: %s", name, out)
			}
		}
	})
}
