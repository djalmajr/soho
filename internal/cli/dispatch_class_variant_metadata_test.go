package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/dispatch"
)

// classVariantsBriefHeader is the fixed part of a correction brief; each case
// appends its own Review: declaration and Class variants. It declares no owned
// files, so the same body is admissible for an edit role and a review role.
const classVariantsBriefHeader = `# Goal
Fix the finding.
# Expected result
The variant keeps working.
# Forbidden
No commit or push.
# Report
Write the report.
`

// TestDispatchClassVariantsIDs covers the ingress parser of SOH-534: the
// canonical IDs a correction brief declares, only when its Review:
// declaration is an absolute path, in brief order and with the parser's
// existing de-duplication.
func TestDispatchClassVariantsIDs(t *testing.T) {
	section := "## Class variants\n- F2.1: owner report\n- F1.10: retry path\n- F2.1: duplicate keeps the first\n- F3.1:\n- F01.1: leading zero\n- * F4.1: wrong bullet\n```\n- F5.1: fenced example\n```\n"
	cases := []struct {
		name string
		body string
		want []string
	}{
		{"absolute review keeps valid entries in brief order", classVariantsBriefHeader + "Review: /tmp/review-F1.md\n" + section, []string{"F2.1", "F1.10"}},
		{"backticked absolute review", classVariantsBriefHeader + "Review: `/tmp/review F1.md`\n## Class variants\n- F7.2: quoted path\n", []string{"F7.2"}},
		{"relative review has none", classVariantsBriefHeader + "Review: review-F1.md\n## Class variants\n- F1.1: relative\n", nil},
		{"no review has none", classVariantsBriefHeader + "## Class variants\n- F1.1: no review\n", nil},
		{"fenced review has none", classVariantsBriefHeader + "```\nReview: /tmp/review-F1.md\n```\n## Class variants\n- F1.1: fenced review\n", nil},
		{"no section has none", classVariantsBriefHeader + "Review: /tmp/review-F1.md\n", nil},
		{"section without a valid entry has none", classVariantsBriefHeader + "Review: /tmp/review-F1.md\n## Class variants\n- F0.1: zero\n", nil},
		{"fenced entries only have none", classVariantsBriefHeader + "Review: /tmp/review-F1.md\n## Class variants\n```\n- F1.1: example\n```\n", nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := dispatch.ClassVariantIDs(tc.body); !slices.Equal(got, tc.want) {
				t.Fatalf("ClassVariantIDs = %#v, want %#v", got, tc.want)
			}
		})
	}
}

// writeClassVariantsBrief writes one brief body to path and returns its bytes,
// the digest input the sidecar records.
func writeClassVariantsBrief(t *testing.T, path, body string) []byte {
	t.Helper()
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return []byte(body)
}

// classVariantSidecar returns the sidecar of the dispatch whose brief digest
// is brief, decoded as a plain object so the assertions read the recorded
// fields directly.
func classVariantSidecar(t *testing.T, state string, brief []byte) map[string]any {
	t.Helper()
	paths, err := filepath.Glob(filepath.Join(state, "ws", "briefs", "worker-*.dispatch.json"))
	if err != nil || len(paths) == 0 {
		t.Fatalf("no dispatch sidecar: %v", err)
	}
	digest := sha256Hex(brief)
	for _, path := range paths {
		var side map[string]any
		if err := json.Unmarshal([]byte(mustRead(t, path)), &side); err != nil {
			t.Fatalf("%s: %v", path, err)
		}
		if side["brief_sha256"] == digest {
			return side
		}
	}
	t.Fatalf("no sidecar carries the brief digest %s among %v", digest, paths)
	return nil
}

// decodeClassVariantIDs reads class_variant_ids from a decoded sidecar,
// failing on a value that is not an array of strings.
func decodeClassVariantIDs(t *testing.T, side map[string]any) []string {
	t.Helper()
	value, ok := side["class_variant_ids"]
	if !ok {
		return nil
	}
	items, ok := value.([]any)
	if !ok {
		t.Fatalf("class_variant_ids is %T, want an array", value)
	}
	ids := make([]string, 0, len(items))
	for _, item := range items {
		id, ok := item.(string)
		if !ok {
			t.Fatalf("class_variant_ids entry %#v is not a string", item)
		}
		ids = append(ids, id)
	}
	return ids
}

// TestDispatchClassVariantsBriefSnapshot covers F1 of the SOH-534 review:
// the digest, the variant IDs and the composed prompt come from one snapshot
// of the brief, so an edit during the --compact phase cannot make the sidecar
// describe a different brief from the one sent.
func TestDispatchClassVariantsBriefSnapshot(t *testing.T) {
	first := classVariantsBriefHeader + "Review: /tmp/review-F1.md\n## Class variants\n- F2.1: owner report\n- F1.10: retry path\n"
	cases := []struct {
		name   string
		edited string
		absent []string
	}{
		{"IDs replaced after capture", classVariantsBriefHeader + "Review: /tmp/review-F9.md\n## Class variants\n- F9.9: other variant\n", []string{"F9.9", "review-F9"}},
		{"Review removed after capture", classVariantsBriefHeader + "## Class variants\n- F9.9: other variant\n", []string{"F9.9"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newDispatchArrivalFixture(t, "idle", 5, 5, "", "0")
			body := writeClassVariantsBrief(t, f.brief, first)
			saved := dispatchCompactPhase
			dispatchCompactPhase = func(o compactPhaseDispatchOptions) compactStepResult {
				if err := os.WriteFile(f.brief, []byte(tc.edited), 0o600); err != nil {
					t.Fatal(err)
				}
				return compactStepResult{Code: 0}
			}
			t.Cleanup(func() { dispatchCompactPhase = saved })
			code, out, errText := f.run(t, "worker", f.brief, "--no-wait", "--compact")
			if code != 15 {
				t.Fatalf("code=%d out=%s stderr=%s", code, out, errText)
			}
			composedPaths, err := filepath.Glob(filepath.Join(f.state, "ws", "briefs", "worker-*.md"))
			if err != nil || len(composedPaths) != 1 {
				t.Fatalf("composed briefs = %v (%v), want exactly one", composedPaths, err)
			}
			composed := mustRead(t, composedPaths[0])
			if !strings.Contains(composed, "Review: /tmp/review-F1.md") || !strings.Contains(composed, "- F2.1: owner report") {
				t.Fatalf("composed prompt does not carry the captured brief:\n%s", composed)
			}
			for _, absent := range tc.absent {
				if strings.Contains(composed, absent) {
					t.Fatalf("composed prompt carries the post-capture edit %q", absent)
				}
			}
			side := classVariantSidecar(t, f.state, body)
			if got := side["brief_sha256"]; got != sha256Hex(body) {
				t.Fatalf("brief_sha256 = %v, want the digest of the captured bytes %s", got, sha256Hex(body))
			}
			if got := decodeClassVariantIDs(t, side); !slices.Equal(got, []string{"F2.1", "F1.10"}) {
				t.Fatalf("class_variant_ids = %#v, want the first revision [F2.1 F1.10]", got)
			}
		})
	}
}

// readClassVariantSidecar decodes one sidecar path for the rewrite-boundary
// assertions.
func readClassVariantSidecar(t *testing.T, path string) map[string]any {
	t.Helper()
	var side map[string]any
	if err := json.Unmarshal([]byte(mustRead(t, path)), &side); err != nil {
		t.Fatalf("%s: %v", path, err)
	}
	return side
}

// TestDispatchClassVariantsRewriteIdentity covers F2 of the SOH-534 review:
// a submission or arrival rewrite takes the IDs only from a sidecar whose
// stored digest and role match the expected attempt; missing or mismatched
// identity supplies none, and the previous fields are preserved.
func TestDispatchClassVariantsRewriteIdentity(t *testing.T) {
	newAttempt := func(t *testing.T) string {
		t.Helper()
		path := filepath.Join(t.TempDir(), "worker-20260101T000000.dispatch.json")
		if err := writeDispatchSidecarAttempt(dispatchAuthorContext{}, path, "pi", "model", "high", "task", "digest-a", "session", "implementer", []string{"F2.1", "F1.10"}); err != nil {
			t.Fatal(err)
		}
		return path
	}
	cases := []struct {
		name   string
		digest string
		role   string
		want   []string
	}{
		{"same digest and role keeps the IDs", "digest-a", "implementer", []string{"F2.1", "F1.10"}},
		{"another brief digest transfers nothing", "digest-b", "implementer", nil},
		{"another role transfers nothing", "digest-a", "reviewer", nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			path := newAttempt(t)
			if err := writeDispatchSidecarWithTask(path, "pi", "model", "high", "task", tc.digest, "accepted", "queued", "session", tc.role); err != nil {
				t.Fatal(err)
			}
			side := readClassVariantSidecar(t, path)
			if got := decodeClassVariantIDs(t, side); !slices.Equal(got, tc.want) {
				t.Fatalf("class_variant_ids after the rewrite = %#v, want %#v", got, tc.want)
			}
			if got := side["brief_sha256"]; got != tc.digest {
				t.Fatalf("brief_sha256 = %v, want the rewrite's %s", got, tc.digest)
			}
			if got := side["role"]; got != tc.role {
				t.Fatalf("role = %v, want %s", got, tc.role)
			}
			if got := side["submission"]; got != "accepted" {
				t.Fatalf("submission = %v, want accepted", got)
			}
			if got := side["arrival"]; got != "queued" {
				t.Fatalf("arrival = %v, want queued", got)
			}
			if got := side["task_report"]; got != "task" {
				t.Fatalf("task_report = %v, want task", got)
			}
		})
	}

	t.Run("missing identity transfers nothing", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "worker-20260101T000001.dispatch.json")
		if err := writeDispatchSidecar(path, "pi", "model", "high", "attempted", "", "session"); err != nil {
			t.Fatal(err)
		}
		if err := addTaskToSidecarWithClassVariants(path, "", "", []string{"F2.1"}, ""); err != nil {
			t.Fatal(err)
		}
		if err := writeDispatchSidecarWithTask(path, "pi", "model", "high", "task", "digest-a", "accepted", "", "session", "implementer"); err != nil {
			t.Fatal(err)
		}
		if got := decodeClassVariantIDs(t, readClassVariantSidecar(t, path)); len(got) != 0 {
			t.Fatalf("a sidecar without digest and role transferred %#v", got)
		}
	})
}

// TestDispatchClassVariantsMetadata covers the sidecar retention of
// SOH-534 from the real dispatch entry point: the IDs of the dispatched
// correction brief survive the submission and arrival rewrites of the same
// attempt, and another dispatch or an amendment without its own correction
// brief never inherits them.
func TestDispatchClassVariantsMetadata(t *testing.T) {
	correction := classVariantsBriefHeader + "Review: /tmp/review-F1.md\n## Class variants\n- F2.1: owner report\n- F1.10: retry path\n- F2.1: duplicate\n- F3.1:\n"

	t.Run("correction brief records IDs and keeps them through the accepted rewrite", func(t *testing.T) {
		// The fake idle worker never proves arrival, so the dispatch ends
		// not-received after the accepted submission: the sidecar still
		// carries both rewrites.
		f := newDispatchArrivalFixture(t, "idle", 5, 5, "", "0")
		body := writeClassVariantsBrief(t, f.brief, correction)
		code, out, errText := f.run(t, "worker", f.brief, "--no-wait")
		if code != 15 {
			t.Fatalf("code=%d out=%s stderr=%s", code, out, errText)
		}
		side := classVariantSidecar(t, f.state, body)
		if got := side["submission"]; got != "accepted" {
			t.Fatalf("submission = %v, want accepted", got)
		}
		if got := side["arrival"]; got != "not-received" {
			t.Fatalf("arrival = %v, want not-received", got)
		}
		if got := decodeClassVariantIDs(t, side); !slices.Equal(got, []string{"F2.1", "F1.10"}) {
			t.Fatalf("class_variant_ids = %#v, want [F2.1 F1.10]", got)
		}
	})

	t.Run("queued arrival rewrite keeps the IDs", func(t *testing.T) {
		stamp := pinComposedStamp(t)
		f := newDispatchArrivalFixture(t, "working", 5, 5, "old work output\nRead the file $ROOT/state/ws/briefs/worker-"+stamp+".md in full\n", "0")
		body := writeClassVariantsBrief(t, f.brief, correction)
		code, out, errText := f.run(t, "worker", f.brief, "--no-wait")
		if code != 0 {
			t.Fatalf("code=%d out=%s stderr=%s", code, out, errText)
		}
		side := classVariantSidecar(t, f.state, body)
		if got := side["arrival"]; got != "queued" {
			t.Fatalf("arrival = %v, want queued", got)
		}
		if got := decodeClassVariantIDs(t, side); !slices.Equal(got, []string{"F2.1", "F1.10"}) {
			t.Fatalf("class_variant_ids after the queued rewrite = %#v, want [F2.1 F1.10]", got)
		}
	})

	t.Run("a second dispatch in the same process does not inherit the IDs", func(t *testing.T) {
		f := newDispatchArrivalFixture(t, "idle", 5, 5, "", "0")
		first := writeClassVariantsBrief(t, f.brief, correction)
		if code, out, errText := f.run(t, "worker", f.brief, "--no-wait"); code != 15 {
			t.Fatalf("first dispatch: code=%d out=%s stderr=%s", code, out, errText)
		}
		plain := classVariantsBriefHeader + "## Notes\nNo correction here.\n"
		second := writeClassVariantsBrief(t, f.brief, plain)
		if code, out, errText := f.run(t, "worker", f.brief, "--no-wait"); code != 15 {
			t.Fatalf("second dispatch: code=%d out=%s stderr=%s", code, out, errText)
		}
		if got := decodeClassVariantIDs(t, classVariantSidecar(t, f.state, first)); !slices.Equal(got, []string{"F2.1", "F1.10"}) {
			t.Fatalf("first sidecar class_variant_ids = %#v", got)
		}
		if got := decodeClassVariantIDs(t, classVariantSidecar(t, f.state, second)); len(got) != 0 {
			t.Fatalf("second sidecar inherited class_variant_ids = %#v", got)
		}
	})

	t.Run("an amendment without its own correction brief records nothing", func(t *testing.T) {
		f := newDispatchArrivalFixture(t, "idle", 5, 5, "", "0")
		first := writeClassVariantsBrief(t, f.brief, correction)
		if code, out, errText := f.run(t, "worker", f.brief, "--no-wait"); code != 15 {
			t.Fatalf("first dispatch: code=%d out=%s stderr=%s", code, out, errText)
		}
		amendment := writeClassVariantsBrief(t, f.brief, "# Amendment\nKeep the owner report.\n")
		if code, out, errText := f.run(t, "worker", f.brief, "--amend", "--no-wait"); code != 15 {
			t.Fatalf("amendment: code=%d out=%s stderr=%s", code, out, errText)
		}
		if got := decodeClassVariantIDs(t, classVariantSidecar(t, f.state, first)); !slices.Equal(got, []string{"F2.1", "F1.10"}) {
			t.Fatalf("first sidecar class_variant_ids = %#v", got)
		}
		if got := decodeClassVariantIDs(t, classVariantSidecar(t, f.state, amendment)); len(got) != 0 {
			t.Fatalf("amendment sidecar inherited class_variant_ids = %#v", got)
		}
	})

	t.Run("an amendment carrying its own correction brief records its own IDs", func(t *testing.T) {
		f := newDispatchArrivalFixture(t, "idle", 5, 5, "", "0")
		first := writeClassVariantsBrief(t, f.brief, correction)
		if code, out, errText := f.run(t, "worker", f.brief, "--no-wait"); code != 15 {
			t.Fatalf("first dispatch: code=%d out=%s stderr=%s", code, out, errText)
		}
		amendment := writeClassVariantsBrief(t, f.brief, classVariantsBriefHeader+"Review: /tmp/review-F2.md\n## Class variants\n- F4.2: the corrected path\n")
		if code, out, errText := f.run(t, "worker", f.brief, "--amend", "--no-wait"); code != 15 {
			t.Fatalf("amendment: code=%d out=%s stderr=%s", code, out, errText)
		}
		if got := decodeClassVariantIDs(t, classVariantSidecar(t, f.state, first)); !slices.Equal(got, []string{"F2.1", "F1.10"}) {
			t.Fatalf("first sidecar class_variant_ids = %#v", got)
		}
		if got := decodeClassVariantIDs(t, classVariantSidecar(t, f.state, amendment)); !slices.Equal(got, []string{"F4.2"}) {
			t.Fatalf("amendment sidecar class_variant_ids = %#v, want [F4.2]", got)
		}
	})

	t.Run("a review role records nothing", func(t *testing.T) {
		f := newDispatchArrivalFixture(t, "idle", 5, 5, "", "0")
		if err := os.WriteFile(filepath.Join(f.root, "roles", "reviewer.md"), []byte("---\nname: Reviewer\nmode: read-only\n---\nRole body.\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(f.state, "ws", "agents.tsv"), []byte("# name\tpane\tkind\trole\tfamily\tcreated_pane\tcwd\tstarted\tmodel\tapprovals\troles\tlane\tmode\targs\teffort\nworker\tw0test:p0a\tcodex\treviewer\topenai\t0\t\tnow\tgpt-5\ttask\treviewer\t\t\t\thigh\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		body := writeClassVariantsBrief(t, f.brief, correction)
		code, out, errText := f.run(t, "worker", f.brief, "--no-wait")
		if code != 15 {
			t.Fatalf("code=%d out=%s stderr=%s", code, out, errText)
		}
		if got := decodeClassVariantIDs(t, classVariantSidecar(t, f.state, body)); len(got) != 0 {
			t.Fatalf("review sidecar recorded class_variant_ids = %#v", got)
		}
	})
}
