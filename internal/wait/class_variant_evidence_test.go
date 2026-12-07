package wait

// SOH-534: a fixed answer of a known correction finding stands only when the
// report cites every class variant the accepted dispatch recorded. These
// tests drive the existing review-response fixture through ordinary wait,
// a repeat poll and observe-then-settle, and assert the parsed JSON field and
// the warning directly.

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/reportscan"
)

// variantSidecarJSON marshals one dispatch sidecar body.
func variantSidecarJSON(t *testing.T, fields map[string]any) string {
	t.Helper()
	data, err := json.Marshal(fields)
	if err != nil {
		t.Fatal(err)
	}
	return string(data) + "\n"
}

// acceptedVariantSidecar is the sidecar of an accepted implementer dispatch
// that recorded ids: the shape the dispatch writes.
func acceptedVariantSidecar(ids ...string) map[string]any {
	return map[string]any{
		"submission":        "accepted",
		"role":              "implementer",
		"brief_sha256":      "digest",
		"class_variant_ids": ids,
	}
}

// writerVariantSidecar is the complete sidecar of an accepted dispatch in the
// shape the normal writer records: the attempt fields of
// dispatch.WriteSidecar (internal/dispatch/dispatch.go) plus the durable task
// report, brief digest, role and Class variants IDs that
// writeDispatchSidecarAttempt and addTaskToSidecarWithClassVariants append
// (internal/cli/dispatch.go). The wait reader takes only submission, role,
// brief_sha256 and class_variant_ids from it.
func writerVariantSidecar(role string, ids ...string) map[string]any {
	return map[string]any{
		"version":           1,
		"kind":              "claude",
		"model":             "claude-opus",
		"effort":            "high",
		"submission":        "accepted",
		"arrival":           "queued",
		"session":           "20260930T210000",
		"task_report":       "/state/reports/worker.current.md",
		"brief_sha256":      "digest",
		"role":              role,
		"class_variant_ids": ids,
	}
}

// assertVariantIDs compares a reader result with the exact expected IDs.
func assertVariantIDs(t *testing.T, got []reportscan.ClassVariantID, want ...reportscan.ClassVariantID) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("class variant IDs = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("class variant IDs = %v, want %v", got, want)
		}
	}
}

// newVariantFixture is the existing review-response fixture with a review of
// n findings and no sidecar yet; the caller writes the sidecar it needs.
func newVariantFixture(t *testing.T, findings int, reportBody string) *metricsFixture {
	t.Helper()
	dir := t.TempDir()
	reviewPath := filepath.Join(dir, "review.md")
	writeReviewFile(t, reviewPath, markedReview(findings))
	return newMetricsFixture(t, "off", metricsImplementerRoster, reportBody, reviewBrief(reviewPath), "")
}

// variantReport is a correction report with the given response lines and an
// optional class variant evidence body (nil omits the section).
func variantReport(responses string, evidence *string) string {
	body := "# Report\n\n## Review responses\n\n" + responses + "\n"
	if evidence != nil {
		body += "## Class variant evidence\n\n" + *evidence + "\n"
	}
	return body + "## Items\n\n| item | state |\n| --- | --- |\n| slice | [done] |\n"
}

// variantEvidence returns a pointer to an evidence body for variantReport.
func variantEvidence(lines ...string) *string {
	body := strings.Join(lines, "\n")
	return &body
}

// writeVariantSidecar writes a dispatch sidecar at path.
func writeVariantSidecar(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

// reportSidecar is the sidecar beside the fixture report.
func reportSidecar(f *metricsFixture) string {
	return filepath.Join(filepath.Dir(f.report), "worker.dispatch.json")
}

// stateSidecar is the sidecar in the state briefs directory.
func stateSidecar(f *metricsFixture) string {
	return filepath.Join(f.sd, "briefs", "worker.dispatch.json")
}

// settledReviewResponses parses the settled JSON line and returns its
// review_responses object as a consumer sees it after JSON decoding.
func settledReviewResponses(t *testing.T, out string) map[string]any {
	t.Helper()
	for _, raw := range strings.Split(strings.TrimSpace(out), "\n") {
		var line map[string]any
		if err := json.Unmarshal([]byte(raw), &line); err != nil || line["status"] == nil {
			continue
		}
		responses, ok := line["review_responses"].(map[string]any)
		if !ok {
			t.Fatalf("the settled line has no review_responses: %q", raw)
		}
		return responses
	}
	t.Fatalf("no settled JSON line in %q", out)
	return nil
}

// reviewObject decodes an expected review_responses literal.
func reviewObject(t *testing.T, raw string) map[string]any {
	t.Helper()
	var value map[string]any
	if err := json.Unmarshal([]byte(raw), &value); err != nil {
		t.Fatal(err)
	}
	return value
}

func assertReviewResponses(t *testing.T, out, want string) {
	t.Helper()
	got := settledReviewResponses(t, out)
	expected := reviewObject(t, want)
	if !reflect.DeepEqual(got, expected) {
		gotRaw, _ := json.Marshal(got)
		t.Fatalf("review_responses = %s, want %s", gotRaw, want)
	}
}

const variantWarningFragment = "without complete class variant evidence"

func hasVariantWarning(text string) bool {
	return strings.Contains(text, variantWarningFragment)
}

func TestWaitReviewClassVariantEvidence(t *testing.T) {
	t.Run("wait: distinct subtests keep the fixed answer and add no field", func(t *testing.T) {
		f := newVariantFixture(t, 1, variantReport("- F1: fixed\n", variantEvidence("- F1.1: `TestA`", "- F1.2: `TestA/sub`")))
		writeVariantSidecar(t, reportSidecar(f), variantSidecarJSON(t, acceptedVariantSidecar("F1.1", "F1.2")))
		out, errText, rc := f.run(t)
		if rc != 0 {
			t.Fatalf("rc=%d err=%q", rc, errText)
		}
		assertReviewResponses(t, out, `{"fixed":[1],"declined":[],"missing":[],"unknown":[],"unmarked":0,"unnumbered":0}`)
		if hasVariantWarning(errText) {
			t.Fatalf("complete evidence warned: %q", errText)
		}
	})

	t.Run("wait: a missing evidence section withholds the fixed answer", func(t *testing.T) {
		f := newVariantFixture(t, 1, variantReport("- F1: fixed\n", nil))
		writeVariantSidecar(t, reportSidecar(f), variantSidecarJSON(t, acceptedVariantSidecar("F1.1", "F1.2")))
		out, errText, rc := f.run(t)
		if rc != 0 {
			t.Fatalf("rc=%d err=%q", rc, errText)
		}
		assertReviewResponses(t, out, `{"fixed":[],"declined":[],"missing":[],"unknown":[],"unmarked":0,"unnumbered":0,"fixed_without_variant_evidence":[{"finding":1,"expected":2,"covered":0,"missing":["F1.1","F1.2"],"ambiguous":[],"repeated":[],"truncated":false}]}`)
		want := "report of 'worker' marks 1 finding(s) fixed without complete class variant evidence (F1)"
		if !strings.Contains(errText, want) || !strings.Contains(errText, "## Class variant evidence") {
			t.Fatalf("missing the variant warning: %q", errText)
		}
	})

	t.Run("wait: one uncited variant withholds the fixed answer", func(t *testing.T) {
		f := newVariantFixture(t, 1, variantReport("- F1: fixed\n", variantEvidence("- F1.1: `TestA`")))
		writeVariantSidecar(t, reportSidecar(f), variantSidecarJSON(t, acceptedVariantSidecar("F1.1", "F1.2")))
		out, errText, rc := f.run(t)
		if rc != 0 {
			t.Fatalf("rc=%d err=%q", rc, errText)
		}
		assertReviewResponses(t, out, `{"fixed":[],"declined":[],"missing":[],"unknown":[],"unmarked":0,"unnumbered":0,"fixed_without_variant_evidence":[{"finding":1,"expected":2,"covered":1,"missing":["F1.2"],"ambiguous":[],"repeated":[],"truncated":false}]}`)
		if !hasVariantWarning(errText) {
			t.Fatalf("incomplete evidence did not warn: %q", errText)
		}
	})

	t.Run("wait: a duplicate citation is ambiguous", func(t *testing.T) {
		f := newVariantFixture(t, 1, variantReport("- F1: fixed\n", variantEvidence("- F1.1: `TestA`", "- F1.1: `TestB`", "- F1.2: `TestC`")))
		writeVariantSidecar(t, reportSidecar(f), variantSidecarJSON(t, acceptedVariantSidecar("F1.1", "F1.2")))
		out, _, rc := f.run(t)
		if rc != 0 {
			t.Fatalf("rc=%d", rc)
		}
		assertReviewResponses(t, out, `{"fixed":[],"declined":[],"missing":[],"unknown":[],"unmarked":0,"unnumbered":0,"fixed_without_variant_evidence":[{"finding":1,"expected":2,"covered":1,"missing":[],"ambiguous":["F1.1"],"repeated":[],"truncated":false}]}`)
	})

	t.Run("wait: one test name for two variants is repeated", func(t *testing.T) {
		f := newVariantFixture(t, 1, variantReport("- F1: fixed\n", variantEvidence("- F1.1: `TestA`", "- F1.2: `TestA`")))
		writeVariantSidecar(t, reportSidecar(f), variantSidecarJSON(t, acceptedVariantSidecar("F1.1", "F1.2")))
		out, _, rc := f.run(t)
		if rc != 0 {
			t.Fatalf("rc=%d", rc)
		}
		assertReviewResponses(t, out, `{"fixed":[],"declined":[],"missing":[],"unknown":[],"unmarked":0,"unnumbered":0,"fixed_without_variant_evidence":[{"finding":1,"expected":2,"covered":0,"missing":[],"ambiguous":[],"repeated":["F1.1","F1.2"],"truncated":false}]}`)
	})

	t.Run("wait: truncated evidence never proves completeness", func(t *testing.T) {
		lines := []string{"- F1.1: `TestA`"}
		for i := 1; i <= 64; i++ {
			lines = append(lines, fmt.Sprintf("- F9.%d: `Test%d`", i, i))
		}
		f := newVariantFixture(t, 1, variantReport("- F1: fixed\n", variantEvidence(lines...)))
		writeVariantSidecar(t, reportSidecar(f), variantSidecarJSON(t, acceptedVariantSidecar("F1.1")))
		out, _, rc := f.run(t)
		if rc != 0 {
			t.Fatalf("rc=%d", rc)
		}
		assertReviewResponses(t, out, `{"fixed":[],"declined":[],"missing":[],"unknown":[],"unmarked":0,"unnumbered":0,"fixed_without_variant_evidence":[{"finding":1,"expected":1,"covered":1,"missing":[],"ambiguous":[],"repeated":[],"truncated":true}]}`)
	})

	t.Run("wait: findings are judged independently", func(t *testing.T) {
		f := newVariantFixture(t, 2, variantReport("- F1: fixed\n- F2: fixed\n", variantEvidence("- F1.1: `TestA`", "- F1.2: `TestB`")))
		writeVariantSidecar(t, reportSidecar(f), variantSidecarJSON(t, acceptedVariantSidecar("F1.1", "F1.2", "F2.1")))
		out, errText, rc := f.run(t)
		if rc != 0 {
			t.Fatalf("rc=%d err=%q", rc, errText)
		}
		assertReviewResponses(t, out, `{"fixed":[1],"declined":[],"missing":[],"unknown":[],"unmarked":0,"unnumbered":0,"fixed_without_variant_evidence":[{"finding":2,"expected":1,"covered":0,"missing":["F2.1"],"ambiguous":[],"repeated":[],"truncated":false}]}`)
		if !strings.Contains(errText, "(F2)") {
			t.Fatalf("the warning does not name F2: %q", errText)
		}
	})

	t.Run("wait: declined and unknown answers keep their meaning", func(t *testing.T) {
		f := newVariantFixture(t, 2, variantReport("- F1: declined: out of scope\n- F9: fixed\n", variantEvidence("- F1.1: `TestA`")))
		writeVariantSidecar(t, reportSidecar(f), variantSidecarJSON(t, acceptedVariantSidecar("F1.1")))
		out, errText, rc := f.run(t)
		if rc != 0 {
			t.Fatalf("rc=%d err=%q", rc, errText)
		}
		assertReviewResponses(t, out, `{"fixed":[9],"declined":[1],"missing":[2],"unknown":[9],"unmarked":0,"unnumbered":0}`)
		if hasVariantWarning(errText) {
			t.Fatalf("a declined or unknown answer warned about variants: %q", errText)
		}
	})

	t.Run("wait: a legacy current sidecar is not completed from the older copy", func(t *testing.T) {
		f := newVariantFixture(t, 1, variantReport("- F1: fixed\n", variantEvidence("- F1.1: `TestA`")))
		legacy := map[string]any{"submission": "accepted", "role": "implementer", "brief_sha256": "digest"}
		writeVariantSidecar(t, stateSidecar(f), variantSidecarJSON(t, legacy))
		writeVariantSidecar(t, reportSidecar(f), variantSidecarJSON(t, acceptedVariantSidecar("F1.1", "F1.2")))
		out, errText, rc := f.run(t)
		if rc != 0 {
			t.Fatalf("rc=%d err=%q", rc, errText)
		}
		assertReviewResponses(t, out, `{"fixed":[1],"declined":[],"missing":[],"unknown":[],"unmarked":0,"unnumbered":0}`)
		if hasVariantWarning(errText) {
			t.Fatalf("a legacy sidecar warned: %q", errText)
		}
	})

	t.Run("wait: the state sidecar's inventory is the current one", func(t *testing.T) {
		f := newVariantFixture(t, 1, variantReport("- F1: fixed\n", variantEvidence("- F1.1: `TestA`")))
		writeVariantSidecar(t, stateSidecar(f), variantSidecarJSON(t, acceptedVariantSidecar("F1.1")))
		writeVariantSidecar(t, reportSidecar(f), variantSidecarJSON(t, acceptedVariantSidecar("F1.2")))
		out, errText, rc := f.run(t)
		if rc != 0 {
			t.Fatalf("rc=%d err=%q", rc, errText)
		}
		assertReviewResponses(t, out, `{"fixed":[1],"declined":[],"missing":[],"unknown":[],"unmarked":0,"unnumbered":0}`)
		if hasVariantWarning(errText) {
			t.Fatalf("the older copy's inventory was used: %q", errText)
		}
	})

	t.Run("wait: an attempted dispatch supplies no IDs, the accepted one does", func(t *testing.T) {
		f := newVariantFixture(t, 1, variantReport("- F1: fixed\n", nil))
		attempted := acceptedVariantSidecar("F1.1")
		attempted["submission"] = "attempted"
		writeVariantSidecar(t, reportSidecar(f), variantSidecarJSON(t, attempted))
		out, errText, rc := f.run(t)
		if rc != 0 {
			t.Fatalf("rc=%d err=%q", rc, errText)
		}
		assertReviewResponses(t, out, `{"fixed":[1],"declined":[],"missing":[],"unknown":[],"unmarked":0,"unnumbered":0}`)
		if hasVariantWarning(errText) {
			t.Fatalf("an attempted dispatch warned: %q", errText)
		}
		writeVariantSidecar(t, reportSidecar(f), variantSidecarJSON(t, acceptedVariantSidecar("F1.1")))
		out, errText, rc = f.run(t)
		if rc != 0 {
			t.Fatalf("rc=%d err=%q", rc, errText)
		}
		assertReviewResponses(t, out, `{"fixed":[],"declined":[],"missing":[],"unknown":[],"unmarked":0,"unnumbered":0,"fixed_without_variant_evidence":[{"finding":1,"expected":1,"covered":0,"missing":["F1.1"],"ambiguous":[],"repeated":[],"truncated":false}]}`)
		if !hasVariantWarning(errText) {
			t.Fatalf("the accepted dispatch did not warn: %q", errText)
		}
	})

	t.Run("wait: a sidecar without a recorded role or digest supplies no IDs", func(t *testing.T) {
		for name, fields := range map[string]map[string]any{
			"no role":   {"submission": "accepted", "brief_sha256": "digest", "class_variant_ids": []string{"F1.1"}},
			"no digest": {"submission": "accepted", "role": "implementer", "class_variant_ids": []string{"F1.1"}},
		} {
			f := newVariantFixture(t, 1, variantReport("- F1: fixed\n", nil))
			writeVariantSidecar(t, reportSidecar(f), variantSidecarJSON(t, fields))
			out, errText, rc := f.run(t)
			if rc != 0 {
				t.Fatalf("%s: rc=%d err=%q", name, rc, errText)
			}
			assertReviewResponses(t, out, `{"fixed":[1],"declined":[],"missing":[],"unknown":[],"unmarked":0,"unnumbered":0}`)
			if hasVariantWarning(errText) {
				t.Fatalf("%s: warned: %q", name, errText)
			}
		}
	})

	t.Run("wait: a non-canonical inventory is unavailable as a whole", func(t *testing.T) {
		for name, inventory := range map[string]any{
			"leading zero": []string{"F01.1"},
			"zero variant": []string{"F1.0"},
			"mixed":        []any{"F1.2", 42},
			"not an array": "F1.1",
		} {
			f := newVariantFixture(t, 1, variantReport("- F1: fixed\n", nil))
			fields := acceptedVariantSidecar()
			fields["class_variant_ids"] = inventory
			writeVariantSidecar(t, reportSidecar(f), variantSidecarJSON(t, fields))
			out, errText, rc := f.run(t)
			if rc != 0 {
				t.Fatalf("%s: rc=%d err=%q", name, rc, errText)
			}
			assertReviewResponses(t, out, `{"fixed":[1],"declined":[],"missing":[],"unknown":[],"unmarked":0,"unnumbered":0}`)
			if hasVariantWarning(errText) {
				t.Fatalf("%s: a partially decoded inventory warned: %q", name, errText)
			}
		}
	})

	t.Run("wait: observe leaves the report unsettled, the settle warns once", func(t *testing.T) {
		f := newVariantFixture(t, 1, variantReport("- F1: fixed\n", nil))
		writeVariantSidecar(t, reportSidecar(f), variantSidecarJSON(t, acceptedVariantSidecar("F1.1")))
		for round := 1; round <= 2; round++ {
			out, errText, rc := f.runObserve(t)
			if rc != 0 {
				t.Fatalf("observe round %d: rc=%d err=%q", round, rc, errText)
			}
			if strings.Contains(out, "review_responses") || hasVariantWarning(errText) {
				t.Fatalf("observe round %d settled the review response: out=%q err=%q", round, out, errText)
			}
			if _, err := os.Stat(filepath.Join(f.sd, "wait", "worker.review-responses-warned")); !os.IsNotExist(err) {
				t.Fatalf("observe round %d wrote the review marker: %v", round, err)
			}
		}
		out, errText, rc := f.run(t)
		if rc != 0 {
			t.Fatalf("settle: rc=%d err=%q", rc, errText)
		}
		assertReviewResponses(t, out, `{"fixed":[],"declined":[],"missing":[],"unknown":[],"unmarked":0,"unnumbered":0,"fixed_without_variant_evidence":[{"finding":1,"expected":1,"covered":0,"missing":["F1.1"],"ambiguous":[],"repeated":[],"truncated":false}]}`)
		if !hasVariantWarning(errText) {
			t.Fatalf("the settle did not warn: %q", errText)
		}
		out, errText, rc = f.run(t)
		if rc != 0 {
			t.Fatalf("repeat: rc=%d err=%q", rc, errText)
		}
		assertReviewResponses(t, out, `{"fixed":[],"declined":[],"missing":[],"unknown":[],"unmarked":0,"unnumbered":0,"fixed_without_variant_evidence":[{"finding":1,"expected":1,"covered":0,"missing":["F1.1"],"ambiguous":[],"repeated":[],"truncated":false}]}`)
		if hasVariantWarning(errText) {
			t.Fatalf("the repeat warned again: %q", errText)
		}
	})

	// A citation that looks like a shell command is not a named test case:
	// the evidence parser refuses it, nothing runs it, and it proves no
	// variant. The sentinel is fixture-owned, and the raw entry never reaches
	// stderr (the warning prints only derived finding numbers).
	t.Run("wait: a shell-looking citation proves nothing and runs nothing", func(t *testing.T) {
		dir := t.TempDir()
		sentinel := filepath.Join(dir, "sentinel")
		citation := "$(touch " + sentinel + ")"
		f := newVariantFixture(t, 1, variantReport("- F1: fixed\n", variantEvidence("- F1.1: `"+citation+"`")))
		writeVariantSidecar(t, reportSidecar(f), variantSidecarJSON(t, acceptedVariantSidecar("F1.1")))
		out, errText, rc := f.run(t)
		if rc != 0 {
			t.Fatalf("rc=%d err=%q", rc, errText)
		}
		assertReviewResponses(t, out, `{"fixed":[],"declined":[],"missing":[],"unknown":[],"unmarked":0,"unnumbered":0,"fixed_without_variant_evidence":[{"finding":1,"expected":1,"covered":0,"missing":["F1.1"],"ambiguous":[],"repeated":[],"truncated":false}]}`)
		if _, err := os.Stat(sentinel); !os.IsNotExist(err) {
			t.Fatalf("the citation created %s: %v", sentinel, err)
		}
		if strings.Contains(errText, citation) || strings.Contains(errText, sentinel) {
			t.Fatalf("the raw citation reached stderr: %q", errText)
		}
		if !hasVariantWarning(errText) {
			t.Fatalf("the withheld answer did not warn: %q", errText)
		}
	})
}

// TestClassVariantExpectedIDs drives the narrow sidecar reader through the
// hostile metadata cases: only the accepted sidecar of the settled role, with
// a recorded digest and a canonical inventory, supplies IDs, and only from the
// exact report stem. The two read locations are the state briefs dir (the wait
// mirror's destination) and the report dir (where the dispatch writes).
func TestClassVariantExpectedIDs(t *testing.T) {
	fixture := func(t *testing.T) *metricsFixture {
		t.Helper()
		return newVariantFixture(t, 1, variantReport("- F1: fixed\n", nil))
	}
	wantF11 := []reportscan.ClassVariantID{{Finding: 1, Variant: 1}}

	t.Run("reader: the accepted writer metadata at either location supplies the IDs", func(t *testing.T) {
		for name, location := range map[string]func(*metricsFixture) string{"state briefs dir": stateSidecar, "report dir": reportSidecar} {
			t.Run(name, func(t *testing.T) {
				f := fixture(t)
				writeVariantSidecar(t, location(f), variantSidecarJSON(t, writerVariantSidecar("implementer", "F1.1")))
				assertVariantIDs(t, classVariantExpectedIDs(f.sd, f.report, "implementer"), wantF11...)
			})
		}
	})

	t.Run("reader: absent at both locations supplies none", func(t *testing.T) {
		f := fixture(t)
		assertVariantIDs(t, classVariantExpectedIDs(f.sd, f.report, "implementer"))
	})

	t.Run("reader: a malformed first-readable candidate does not borrow the second copy", func(t *testing.T) {
		f := fixture(t)
		writeVariantSidecar(t, stateSidecar(f), `{"submission":"accepted",`)
		writeVariantSidecar(t, reportSidecar(f), variantSidecarJSON(t, writerVariantSidecar("implementer", "F1.1")))
		assertVariantIDs(t, classVariantExpectedIDs(f.sd, f.report, "implementer"))
	})

	t.Run("reader: a missing primary lets the scratch copy supply the IDs", func(t *testing.T) {
		f := fixture(t)
		writeVariantSidecar(t, reportSidecar(f), variantSidecarJSON(t, writerVariantSidecar("implementer", "F1.1")))
		assertVariantIDs(t, classVariantExpectedIDs(f.sd, f.report, "implementer"), wantF11...)
	})

	t.Run("reader: an over-limit sidecar supplies none", func(t *testing.T) {
		f := fixture(t)
		// The valid object precedes the padding: a reader that truncated
		// instead of refusing the file would parse it and borrow the IDs.
		body := variantSidecarJSON(t, writerVariantSidecar("implementer", "F1.1"))
		padded := body + strings.Repeat(" ", classVariantSidecarLimit+1-len(body))
		writeVariantSidecar(t, reportSidecar(f), padded)
		assertVariantIDs(t, classVariantExpectedIDs(f.sd, f.report, "implementer"))
	})

	t.Run("reader: a symlinked sidecar supplies none", func(t *testing.T) {
		f := fixture(t)
		target := filepath.Join(f.sd, "briefs", "target.dispatch.json")
		writeVariantSidecar(t, target, variantSidecarJSON(t, writerVariantSidecar("implementer", "F1.1")))
		if err := os.MkdirAll(filepath.Dir(reportSidecar(f)), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(target, reportSidecar(f)); err != nil {
			t.Skipf("the test user cannot create symlinks: %v", err)
		}
		assertVariantIDs(t, classVariantExpectedIDs(f.sd, f.report, "implementer"))
	})

	t.Run("reader: an unreadable sidecar supplies none", func(t *testing.T) {
		if runtime.GOOS == "windows" || os.Geteuid() == 0 {
			t.Skip("chmod 000 does not deny reads on Windows or for root")
		}
		f := fixture(t)
		path := reportSidecar(f)
		writeVariantSidecar(t, path, variantSidecarJSON(t, writerVariantSidecar("implementer", "F1.1")))
		if err := os.Chmod(path, 0); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(path, 0o600) })
		assertVariantIDs(t, classVariantExpectedIDs(f.sd, f.report, "implementer"))
	})

	t.Run("reader: a wrong recorded role supplies none, the exact role supplies them", func(t *testing.T) {
		f := fixture(t)
		writeVariantSidecar(t, stateSidecar(f), variantSidecarJSON(t, writerVariantSidecar("reviewer", "F1.1")))
		assertVariantIDs(t, classVariantExpectedIDs(f.sd, f.report, "implementer"))
		writeVariantSidecar(t, stateSidecar(f), variantSidecarJSON(t, writerVariantSidecar("implementer", "F1.1")))
		assertVariantIDs(t, classVariantExpectedIDs(f.sd, f.report, "implementer"), wantF11...)
	})

	t.Run("reader: an older per-attempt stem supplies none", func(t *testing.T) {
		f := fixture(t)
		writeVariantSidecar(t, filepath.Join(f.sd, "briefs", "worker-20260929T000000.dispatch.json"), variantSidecarJSON(t, writerVariantSidecar("implementer", "F1.1")))
		assertVariantIDs(t, classVariantExpectedIDs(f.sd, f.report, "implementer"))
	})

	t.Run("reader: the wait mirror preserves the writer's IDs at the state location", func(t *testing.T) {
		ctx, env, state, _, stem := privateMirror(t)
		source := variantSidecarJSON(t, writerVariantSidecar("implementer", "F1.1"))
		writeFiles(t, map[string]string{stem + ".md": "report\n", stem + ".brief.md": "brief\n", stem + ".dispatch.json": source})
		stderr := captureStderr(t)
		mirrorReport(state, "worker", stem+".md", ctx, env, "")
		if stderr.Len() != 0 {
			t.Fatalf("mirror stderr=%q", stderr.String())
		}
		mirrored, err := os.ReadFile(filepath.Join(state, "briefs", filepath.Base(stem)+".dispatch.json"))
		if err != nil {
			t.Fatalf("the mirror did not publish the sidecar: %v", err)
		}
		if string(mirrored) != source {
			t.Fatalf("mirrored sidecar = %q, want %q", mirrored, source)
		}
		var decoded map[string]any
		if err := json.Unmarshal(mirrored, &decoded); err != nil {
			t.Fatal(err)
		}
		if got := decoded["class_variant_ids"]; !reflect.DeepEqual(got, []any{"F1.1"}) {
			t.Fatalf("mirrored class_variant_ids = %#v, want [F1.1]", got)
		}
		// With the scratch copy gone, only the state mirror can supply them.
		if err := os.Remove(stem + ".dispatch.json"); err != nil {
			t.Fatal(err)
		}
		assertVariantIDs(t, classVariantExpectedIDs(state, stem+".md", "implementer"), wantF11...)
	})
}

// runObserve drives one observe pass of the fixture, the probe the --wake
// child runs: same loop, no settling side effect.
func (m *metricsFixture) runObserve(t *testing.T) (string, string, int) {
	t.Helper()
	var stdout, stderr bytes.Buffer
	oldOut, oldErr := platform.Stdout, platform.Stderr
	platform.Stdout, platform.Stderr = &stdout, &stderr
	code := waitFor([]string{"worker"}, m.sd, m.ctx, m.env, 5000, false, true, "")
	platform.Stdout, platform.Stderr = oldOut, oldErr
	return stdout.String(), stderr.String(), code
}
