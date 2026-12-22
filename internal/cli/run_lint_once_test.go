package cli

// SOH-850: `soho run` prints each brief-lint diagnostic exactly once.
// The pre-spawn lint half (runLintBeforeSpawn) and the final dispatch lint
// both read the same findings, so under brief_lint=warn the pre-spawn half
// prints nothing and the dispatch lint after the spawn is the sole emitter;
// under brief_lint=strict the pre-spawn refusals still stop the run before
// any worker is spawned, with the same exit code and message as before.
// `soho dispatch` keeps printing each diagnostic once, as always.

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// soh850WarningMarker and soh850FaultMarker name the two diagnostics the
// SOH-850 brief carries, one on each lint channel: a generic warning
// (Review: line that is not an absolute path, on Warnings) and a
// class-variant fault (Review: declared with no '## Class variants'
// section, on the MissingMessage fault list).
const (
	soh850WarningMarker = "has a Review: line that is not an absolute path"
	soh850FaultMarker   = "names a review but has no '## Class variants' section"
)

// soh850Brief is an edit-role brief the lint flags in exactly these two
// ways and nothing else: every other check passes, so the counted
// occurrences are the two diagnostics alone. The Checklist section keeps
// the SOH-568 warning out, the single Owned path keeps the Owned-no-path
// refusal out, and the missing Type: line keeps the Type-section,
// Mutations-claim and review-Baseline warnings out.
func soh850Brief() string {
	return "# Goal\n\nDo the work.\nReview: relative-review.md\n\n" +
		"# Expected result\n\nDone.\n\n" +
		"# Owned files\n\n- internal/a.go\n\n" +
		"# Forbidden\n\nNo commit or push.\n\n" +
		"# Report\n\ndone\n\n" +
		"## Checklist\n\n- [ ] one item\n"
}

// soh850CountEachOnce asserts both diagnostics appear exactly once in
// stderr. The count is the obligation itself: one copy per diagnostic,
// neither from the pre-spawn lint nor from the dispatch lint twice.
func soh850CountEachOnce(t *testing.T, stderr string) {
	t.Helper()
	for _, marker := range []string{soh850WarningMarker, soh850FaultMarker} {
		if got := strings.Count(stderr, marker); got != 1 {
			t.Fatalf("stderr has %d copies of %q, want exactly 1; stderr=%q", got, marker, stderr)
		}
	}
}

// [E1] Under brief_lint=warn the `soho run` production path prints the
// generic warning and the class-variant fault exactly once each: the
// final dispatch lint is the sole emitter, the pre-spawn lint prints
// nothing.
func TestSoh850RunLintWarnPrintsEachDiagnosticOnce(t *testing.T) {
	h := newTM3bHarness(t, soh850Brief())
	prepareRunHarness(t, &h)
	h.env["SOHO_BRIEF_LINT"] = "warn"
	oldFriction := frictionLogPath
	frictionLogPath = ""
	defer func() { frictionLogPath = oldFriction }()
	t.Chdir(h.root)
	code, out, errText := runForTest(t, h, "--no-wait")
	if code != 0 || !strings.Contains(out, `"submitted"`) {
		t.Fatalf("code=%d out=%q stderr=%q; want the warn run to complete", code, out, errText)
	}
	soh850CountEachOnce(t, errText)
}

// [E2] The same brief under brief_lint=strict is refused before spawn by
// the pre-spawn lint: dispatch's lint exit 2, the strict refusal message,
// no spawn JSON, no worker and no roster row.
func TestSoh850RunLintStrictRefusesBeforeSpawn(t *testing.T) {
	h := newTM3bHarness(t, soh850Brief())
	prepareRunHarness(t, &h)
	h.env["SOHO_BRIEF_LINT"] = "strict"
	oldFriction := frictionLogPath
	frictionLogPath = ""
	defer func() { frictionLogPath = oldFriction }()
	t.Chdir(h.root)
	code, out, errText := runForTest(t, h, "--no-wait")
	if code != 2 || out != "" {
		t.Fatalf("code=%d out=%q stderr=%q; want the strict lint exit 2 with no spawn JSON", code, out, errText)
	}
	if !strings.Contains(errText, soh850FaultMarker) || !strings.Contains(errText, "(brief_lint=strict)") {
		t.Fatalf("stderr=%q; want the strict refusal of the class-variant fault", errText)
	}
	soh592NoSpawnCall(t, filepath.Join(h.root, "bin", "herdr.calls.jsonl"))
	roster, err := os.ReadFile(filepath.Join(h.ws, "agents.tsv"))
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range strings.Split(string(roster), "\n") {
		if strings.HasPrefix(line, "implementer\t") {
			t.Fatalf("a roster row was written for a refused run:\n%s", roster)
		}
	}
}

// [E3] `soho dispatch` with the same brief under brief_lint=warn is
// unchanged: each diagnostic prints exactly once, as the dispatch lint
// always did.
func TestSoh850DispatchLintWarnPrintsEachDiagnosticOnce(t *testing.T) {
	h := newTM3bHarness(t, soh850Brief())
	h.env["SOHO_BRIEF_LINT"] = "warn"
	oldFriction := frictionLogPath
	frictionLogPath = ""
	defer func() { frictionLogPath = oldFriction }()
	t.Chdir(h.root)
	code, out, errText := h.run(t, "build", h.brief, "--no-wait")
	if code != 0 || !strings.Contains(out, `"submitted"`) {
		t.Fatalf("code=%d out=%q stderr=%q; want the dispatch to complete", code, out, errText)
	}
	soh850CountEachOnce(t, errText)
}
