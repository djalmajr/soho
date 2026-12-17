package cli

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/jsonjs"
	"github.com/djalmajr/soho/internal/platform"
)

// Scenario 13: the dispatch that waits copies the wait's review_responses
// key to its own result, on both paths — the fresh dispatch and the
// duplicate-dispatch history path — like the other review fields, the nested
// fixed_without_variant_evidence entry included.
func TestDispatchResultCopiesReviewResponses(t *testing.T) {
	last := jsonjs.O("status", "done", "report", "/tmp/report.md")
	last.Set("review_responses", jsonjs.O(
		"fixed", []any{2}, "declined", []any{3}, "missing", []any{4}, "unknown", []any{},
		"unmarked", 0, "unnumbered", 1,
		"fixed_without_variant_evidence", []any{jsonjs.O(
			"finding", 1, "expected", 2, "covered", 1,
			"missing", []any{"F1.2"}, "ambiguous", []any{"F1.1"}, "repeated", []any{}, "truncated", true,
		)},
	))
	want := `{"fixed":[2],"declined":[3],"missing":[4],"unknown":[],"unmarked":0,"unnumbered":1,"fixed_without_variant_evidence":[{"finding":1,"expected":2,"covered":1,"missing":["F1.2"],"ambiguous":["F1.1"],"repeated":[],"truncated":true}]}`

	t.Run("emitDispatchResult copies the key", func(t *testing.T) {
		root := t.TempDir()
		old := platform.Stdout
		var out bytes.Buffer
		platform.Stdout = &out
		code := emitDispatchResult("worker", "implementer", "implement", "brief.md", "/tmp/report.md", "", "done", false, last, 0, root, false, false)
		platform.Stdout = old
		if code != 0 {
			t.Fatalf("code=%d out=%s", code, out.String())
		}
		assertForwardedReviewResponses(t, out.String(), want)
	})
	t.Run("emitDuplicateDispatchResult copies the key", func(t *testing.T) {
		report := t.TempDir() + "/report.md"
		writeRoleFixture(t, report, "<!-- report: completed -->\n")
		dup := &dispatchDuplicate{report: report, composed: "brief.md", duplicateOf: "original.md"}
		old := platform.Stdout
		var out bytes.Buffer
		platform.Stdout = &out
		code := emitDuplicateDispatchResult("worker", "implementer", "implement", dup, last, 0, t.TempDir(), dispatchWriter{})
		platform.Stdout = old
		if code != 0 {
			t.Fatalf("code=%d out=%s", code, out.String())
		}
		assertForwardedReviewResponses(t, out.String(), want)
	})
	t.Run("a wait line without the key keeps none", func(t *testing.T) {
		plain := jsonjs.O("status", "done", "report", "/tmp/report.md")
		old := platform.Stdout
		var out bytes.Buffer
		platform.Stdout = &out
		code := emitDispatchResult("worker", "implementer", "implement", "brief.md", "/tmp/report.md", "", "done", false, plain, 0, t.TempDir(), false, false)
		platform.Stdout = old
		if code != 0 {
			t.Fatalf("code=%d", code)
		}
		if strings.Contains(out.String(), "review_responses") {
			t.Fatalf("review_responses invented for a wait line without it: %s", out.String())
		}
	})
}

// assertForwardedReviewResponses decodes the one result line and asserts the
// whole review_responses object, then each child field of the nested
// fixed_without_variant_evidence entry by name.
func assertForwardedReviewResponses(t *testing.T, out, want string) {
	t.Helper()
	var line map[string]any
	if err := json.Unmarshal([]byte(strings.TrimSpace(out)), &line); err != nil {
		t.Fatalf("the dispatch result is not one JSON line: %v: %q", err, out)
	}
	got, ok := line["review_responses"].(map[string]any)
	if !ok {
		t.Fatalf("the dispatch result has no review_responses: %q", out)
	}
	var expected map[string]any
	if err := json.Unmarshal([]byte(want), &expected); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, expected) {
		gotRaw, _ := json.Marshal(got)
		t.Fatalf("review_responses = %s, want %s", gotRaw, want)
	}
	entries, ok := got["fixed_without_variant_evidence"].([]any)
	if !ok || len(entries) != 1 {
		t.Fatalf("fixed_without_variant_evidence = %#v, want one entry", got["fixed_without_variant_evidence"])
	}
	entry, ok := entries[0].(map[string]any)
	if !ok {
		t.Fatalf("fixed_without_variant_evidence[0] = %#v, want an object", entries[0])
	}
	for field, wantValue := range map[string]any{
		"finding":   1.0,
		"expected":  2.0,
		"covered":   1.0,
		"missing":   []any{"F1.2"},
		"ambiguous": []any{"F1.1"},
		"repeated":  []any{},
		"truncated": true,
	} {
		if !reflect.DeepEqual(entry[field], wantValue) {
			t.Fatalf("fixed_without_variant_evidence[0].%s = %#v, want %#v", field, entry[field], wantValue)
		}
	}
}

// The strict refusal must not read the text of a warning that never refuses: a
// Review: value can hold the phrase the path check uses. The Class variants
// section is valid, so the invalid path stays a warning (SOH-534).
func TestDispatchStrictDoesNotRefuseAReviewWarning(t *testing.T) {
	h := newTM3bHarness(t, tm3bFullBrief()+"Review: `which the worker in review.md`\n## Class variants\n- F1.1: the warning text stays a warning\n")
	h.env["SOHO_BRIEF_LINT"] = "strict"
	code, _, stderr := h.run(t, "build", h.brief, "--no-wait")
	if code != 0 || !strings.Contains(stderr, "has a Review: line that is not an absolute path") {
		t.Fatalf("code=%d stderr=%s", code, stderr)
	}
}

// A strict fix brief without the Class variants section is refused before
// anything is sent: the new fault rides the strict refusal, while the invalid
// Review: path alone would only warn (the control above).
func TestDispatchStrictRequiresClassVariants(t *testing.T) {
	h := newTM3bHarness(t, tm3bFullBrief()+"Review: `which the worker in review.md`\n")
	h.env["SOHO_BRIEF_LINT"] = "strict"
	var recovered any
	func() {
		defer func() { recovered = recover() }()
		h.run(t, "build", h.brief, "--no-wait")
	}()
	exit, ok := recovered.(*platform.ExitError)
	if !ok || exit.Code != 2 {
		t.Fatalf("strict refusal = %#v, want an exit 2", recovered)
	}
	for _, want := range []string{"has no '## Class variants' section", "add the heading", "(brief_lint=strict)"} {
		if !strings.Contains(exit.Msg, want) {
			t.Fatalf("refusal %q, want it to contain %q", exit.Msg, want)
		}
	}
	for _, name := range []string{"briefs", "reports", "wait", "task-build"} {
		if _, err := os.Stat(filepath.Join(h.ws, name)); !os.IsNotExist(err) {
			t.Errorf("%s exists after the strict refusal: %v", name, err)
		}
	}
}
