package cli

// SOH-562 stage c: the round guard of the dispatch path. The fixtures drive
// the real dispatch entry point with the fake worker, so every case runs the
// guard the dispatch runs: the ledger the guard reads is the sidecar record
// stage a writes plus the report files of stage b, seeded under the fixture's
// state dir; the correction briefs extend the structurally complete stage a
// base with their declaration lines. Each case asserts the guard's own line
// and the dispatch's effect — the sidecar, the task pointer and the send — so
// a passing case proves the mode behavior (warn, strict, off) and the ledger
// branch (open findings, last review named, older review, unreadable ledger,
// review role, review-less slice).

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/testutil/fakecli"
)

// soh562cReviewBody is a fail review with two open P0–P2 findings: the ledger
// reads Open [1 2] from it with no author round after the review.
const soh562cReviewBody = "findings: 2 (P0 0, P1 1, P2 1, P3 0) | verdict: fail\n\n## Findings\n\n" +
	"- [F1] [origin: impl] [class: missing-bound] P1 — the bound is absent\n" +
	"- [F2] [origin: impl] [class: follows-link] P2 — the link is followed\n"

// soh562cOlderReviewBody is an older fail review of the same slice: one open
// P1 finding. The last review of the seeded slices is soh562cReviewBody, so a
// brief naming this one names another report (decision 1).
const soh562cOlderReviewBody = "findings: 1 (P0 0, P1 1, P2 0, P3 0) | verdict: fail\n\n## Findings\n\n" +
	"- [F1] [origin: impl] [class: error-swallowed] P1 — the error is dropped\n"

// soh562cClassVariants is the Class variants section an edit-role brief that
// declares a Review: line must carry (SOH-534): without it the lint faults
// the brief itself and the case could no longer tell the guards apart.
const soh562cClassVariants = "## Class variants\n- F1.1: the owner report stays its own\n"

// soh562cSeedSidecar writes one round's sidecar under the fixture's state dir
// briefs directory, recording the given report path verbatim (an empty path
// omits the field): the shape rounds.LedgerOf reads — the slice key, the
// round number, the role kind and the report.
func soh562cSeedSidecar(t *testing.T, f *dispatchArrivalFixture, sliceKey, agent, stamp string, round int, roleKind, report string) {
	t.Helper()
	fields := `"slice": {"key": "` + sliceKey + `", "declared": true}, "round": ` + strconv.Itoa(round) +
		",\n\t\"role_kind\": \"" + roleKind + "\""
	if report != "" {
		fields += ",\n\t\"report\": \"" + filepath.ToSlash(report) + "\""
	}
	sidecar := "{\n\t\"version\": 1, \"kind\": \"codex\", \"submission\": \"accepted\",\n\t" + fields + "\n}\n"
	path := filepath.Join(f.state, "ws", "briefs", agent+"-"+stamp+".dispatch.json")
	if err := os.WriteFile(path, []byte(sidecar), 0o600); err != nil {
		t.Fatal(err)
	}
}

// soh562cSeedRound writes one round's report file under the state dir reports
// directory and the sidecar that records it, and returns the report path.
func soh562cSeedRound(t *testing.T, f *dispatchArrivalFixture, sliceKey, agent, stamp string, round int, roleKind, body string) string {
	t.Helper()
	reportPath := filepath.Join(f.state, "ws", "reports", agent+"-"+stamp+".md")
	if err := os.WriteFile(reportPath, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	soh562cSeedSidecar(t, f, sliceKey, agent, stamp, round, roleKind, reportPath)
	return reportPath
}

// soh562cSeedOpenSlice seeds the slice with its last review round: a fail
// review with two open P0–P2 findings and no author round after it, the shape
// the guard faults on. It returns the review report path.
func soh562cSeedOpenSlice(t *testing.T, f *dispatchArrivalFixture, sliceKey string) string {
	t.Helper()
	return soh562cSeedRound(t, f, sliceKey, "reviewer", "20261217T100000", 1, "reviewer", soh562cReviewBody)
}

// soh562cGuardPhrase is the round fault's invariable core: the line names the
// slice key, the last review path and the open ids around it.
const soh562cGuardPhrase = "has open P0–P2 findings"

// soh562cTaskFiles returns the task-state paths of the fixture's worker: the
// attempt sidecars, the composed briefs, the task pointer and the last-report
// file, in the state directory the dispatch writes.
func soh562cTaskFiles(t *testing.T, f *dispatchArrivalFixture) (sidecars, composed []string, pointer, lastReport string) {
	t.Helper()
	var err error
	if sidecars, err = filepath.Glob(filepath.Join(f.state, "ws", "briefs", "worker-*.dispatch.json")); err != nil {
		t.Fatal(err)
	}
	if composed, err = filepath.Glob(filepath.Join(f.state, "ws", "briefs", "worker-*.md")); err != nil {
		t.Fatal(err)
	}
	pointer = filepath.Join(f.state, "ws", "task-report-worker.json")
	lastReport = filepath.Join(f.state, "ws", "last-report-worker")
	return sidecars, composed, pointer, lastReport
}

// TestSoh562RoundGuardWarnsAndDispatchesWithoutReview covers E1 under warn:
// an edit-role brief of a slice whose ledger carries open P0–P2 findings and
// no Review: line prints the one stderr line naming the slice key, the last
// review path and the open ids, and the dispatch goes on — the sidecar is
// written and the round recorded.
func TestSoh562RoundGuardWarnsAndDispatchesWithoutReview(t *testing.T) {
	f := newDispatchArrivalFixture(t, "idle", 5, 5, "", "0")
	f.env["SOHO_BRIEF_LINT"] = "warn"
	review := soh562cSeedOpenSlice(t, f, "soh562-guard")
	brief := soh562WriteBrief(t, f.brief, "Slice: soh562-guard\n"+soh562BriefBase)
	code, out, errText := f.run(t, "worker", f.brief, "--no-wait")
	if code != 15 {
		t.Fatalf("code=%d out=%s stderr=%s", code, out, errText)
	}
	// The guard prints the ledger's report path — the sidecar's slash form —
	// so both sides fold with filepath.ToSlash (SOH-806).
	want := "soho: dispatch: slice 'soh562-guard' " + soh562cGuardPhrase + " (F1, F2) in " + filepath.ToSlash(review) + "; name it on a Review: line"
	if !strings.Contains(filepath.ToSlash(errText), want) {
		t.Fatalf("stderr = %q, want the round fault line %q", errText, want)
	}
	side := soh562Sidecar(t, f.state, brief)
	if side["role_kind"] != "author" {
		t.Fatalf("role_kind = %v, want author: the guard ran the edit-role dispatch", side["role_kind"])
	}
}

// TestSoh562RoundGuardStrictRefusesWithoutReview covers E1 under strict: the
// same fault refuses with exit 2 before any task file, sidecar, composed
// brief, task pointer or send — the worker keeps its exact state.
func TestSoh562RoundGuardStrictRefusesWithoutReview(t *testing.T) {
	f := newDispatchArrivalFixture(t, "idle", 5, 5, "", "0")
	f.env["SOHO_BRIEF_LINT"] = "strict"
	review := soh562cSeedOpenSlice(t, f, "soh562-guard")
	soh562WriteBrief(t, f.brief, "Slice: soh562-guard\n"+soh562BriefBase)
	code, out, errText := f.run(t, "worker", f.brief, "--no-wait")
	if code != 2 {
		t.Fatalf("code=%d out=%s stderr=%s", code, out, errText)
	}
	// The refusal line carries the ledger's slash-form report path; both
	// sides fold with filepath.ToSlash (SOH-806).
	want := "soho: dispatch: slice 'soh562-guard' " + soh562cGuardPhrase + " (F1, F2) in " + filepath.ToSlash(review) + "; name it on a Review: line"
	if !strings.Contains(filepath.ToSlash(errText), want) {
		t.Fatalf("stderr = %q, want the round fault line %q", errText, want)
	}
	sidecars, composed, pointer, lastReport := soh562cTaskFiles(t, f)
	if len(sidecars) != 0 || len(composed) != 0 {
		t.Fatalf("the refused dispatch wrote task files: sidecars %v composed %v", sidecars, composed)
	}
	if _, err := os.Stat(pointer); !os.IsNotExist(err) {
		t.Fatalf("the refused dispatch wrote the task pointer %s (stat err %v)", pointer, err)
	}
	if _, err := os.Stat(lastReport); !os.IsNotExist(err) {
		t.Fatalf("the refused dispatch wrote %s (stat err %v)", lastReport, err)
	}
	// The refusal precedes the first transport call: the fake CLI's call log
	// stays absent, and a call made at all never carries a send.
	callsPath := filepath.Join(f.bin, "herdr.calls.jsonl")
	if _, err := os.Stat(callsPath); err == nil {
		calls, err := fakecli.ReadCalls(callsPath)
		if err != nil {
			t.Fatal(err)
		}
		for _, call := range calls {
			if len(call.Argv) > 1 && (call.Argv[1] == "prompt" || call.Argv[1] == "send-keys") {
				t.Fatalf("the refused dispatch sent input: %#v", call.Argv)
			}
		}
	}
}

// TestSoh562RoundGuardOffChecksNothing covers E1 under off: brief_lint=off
// checks nothing — the open findings, the missing Review: line and the
// dispatch's silence: no round fault line, and the dispatch goes on.
func TestSoh562RoundGuardOffChecksNothing(t *testing.T) {
	f := newDispatchArrivalFixture(t, "idle", 5, 5, "", "0")
	f.env["SOHO_BRIEF_LINT"] = "off"
	soh562cSeedOpenSlice(t, f, "soh562-guard")
	brief := soh562WriteBrief(t, f.brief, "Slice: soh562-guard\n"+soh562BriefBase)
	code, out, errText := f.run(t, "worker", f.brief, "--no-wait")
	if code != 15 {
		t.Fatalf("code=%d out=%s stderr=%s", code, out, errText)
	}
	if strings.Contains(errText, soh562cGuardPhrase) || strings.Contains(errText, "cannot be read") {
		t.Fatalf("off checked the round guard anyway: %q", errText)
	}
	soh562Sidecar(t, f.state, brief)
}

// TestSoh562RoundGuardAcceptsLastReview covers E2's passing half under
// strict: a slice with two review rounds and a correction brief whose Review:
// line names the LAST review passes silently — no round fault line — and the
// dispatch goes on, its round one more than the highest recorded round.
func TestSoh562RoundGuardAcceptsLastReview(t *testing.T) {
	f := newDispatchArrivalFixture(t, "idle", 5, 5, "", "0")
	f.env["SOHO_BRIEF_LINT"] = "strict"
	soh562cSeedRound(t, f, "soh562-guard", "reviewer", "20261217T090000", 1, "reviewer", soh562cOlderReviewBody)
	last := soh562cSeedRound(t, f, "soh562-guard", "reviewer", "20261217T100000", 2, "reviewer", soh562cReviewBody)
	brief := soh562WriteBrief(t, f.brief, "Slice: soh562-guard\nReview: "+last+"\n"+soh562BriefBase+soh562cClassVariants)
	code, out, errText := f.run(t, "worker", f.brief, "--no-wait")
	if code != 15 {
		t.Fatalf("code=%d out=%s stderr=%s", code, out, errText)
	}
	if strings.Contains(errText, soh562cGuardPhrase) {
		t.Fatalf("the guard faulted a brief naming the last review: %q", errText)
	}
	side := soh562Sidecar(t, f.state, brief)
	if got := soh562Int(t, side, "round"); got != 3 {
		t.Fatalf("round = %d, want 3: one more than the highest recorded round", got)
	}
}

// TestSoh562RoundGuardFaultsOlderReview covers E2's faulting half: a
// correction brief whose Review: line names an OLDER review of the same slice
// is the round fault — the line names the last review, not the declared one —
// and under warn the dispatch goes on after the line.
func TestSoh562RoundGuardFaultsOlderReview(t *testing.T) {
	f := newDispatchArrivalFixture(t, "idle", 5, 5, "", "0")
	f.env["SOHO_BRIEF_LINT"] = "warn"
	soh562cSeedRound(t, f, "soh562-guard", "reviewer", "20261217T090000", 1, "reviewer", soh562cOlderReviewBody)
	last := soh562cSeedRound(t, f, "soh562-guard", "reviewer", "20261217T100000", 2, "reviewer", soh562cReviewBody)
	brief := soh562WriteBrief(t, f.brief, "Slice: soh562-guard\nReview: "+filepath.Join(f.state, "ws", "reports", "reviewer-20261217T090000.md")+"\n"+soh562BriefBase+soh562cClassVariants)
	code, out, errText := f.run(t, "worker", f.brief, "--no-wait")
	if code != 15 {
		t.Fatalf("code=%d out=%s stderr=%s", code, out, errText)
	}
	// The fault line names the last review by the ledger's slash-form path;
	// both sides fold with filepath.ToSlash (SOH-806).
	want := "soho: dispatch: slice 'soh562-guard' " + soh562cGuardPhrase + " (F1, F2) in " + filepath.ToSlash(last) + "; name it on a Review: line"
	if !strings.Contains(filepath.ToSlash(errText), want) {
		t.Fatalf("stderr = %q, want the round fault line naming the last review %q", errText, want)
	}
	if strings.Contains(errText, "reviewer-20261217T090000.md; name it") {
		t.Fatalf("the fault line names the older review as the one to name: %q", errText)
	}
	soh562Sidecar(t, f.state, brief)
}

// TestSoh562RoundGuardLedgerErrorWarnsAndDispatches covers E3's ledger
// branch: a review round whose report cannot be read makes the ledger an
// error value — the guard never refuses on it: one warning line naming the
// slice, and the dispatch goes on.
func TestSoh562RoundGuardLedgerErrorWarnsAndDispatches(t *testing.T) {
	f := newDispatchArrivalFixture(t, "idle", 5, 5, "", "0")
	f.env["SOHO_BRIEF_LINT"] = "warn"
	soh562cSeedSidecar(t, f, "soh562-guard", "reviewer", "20261217T100000", 1, "reviewer",
		filepath.Join(f.state, "ws", "reports", "gone-review.md"))
	brief := soh562WriteBrief(t, f.brief, "Slice: soh562-guard\n"+soh562BriefBase)
	code, out, errText := f.run(t, "worker", f.brief, "--no-wait")
	if code != 15 {
		t.Fatalf("code=%d out=%s stderr=%s", code, out, errText)
	}
	if !strings.Contains(errText, "soho: warning:") || !strings.Contains(errText, "soh562-guard") || !strings.Contains(errText, "cannot be read") {
		t.Fatalf("stderr = %q, want one warning line naming the slice and the unreadable ledger", errText)
	}
	if strings.Contains(errText, soh562cGuardPhrase) {
		t.Fatalf("an unreadable ledger faulted the round guard: %q", errText)
	}
	soh562Sidecar(t, f.state, brief)
}

// TestSoh562RoundGuardReviewRoleUnchanged covers E3's role branch: a
// review-role dispatch of the same slice — open findings, no Review: line —
// is unchanged: no round fault line under strict, and the dispatch goes on
// with the reviewer role kind recorded.
func TestSoh562RoundGuardReviewRoleUnchanged(t *testing.T) {
	f := newDispatchArrivalFixture(t, "idle", 5, 5, "", "0")
	f.env["SOHO_BRIEF_LINT"] = "strict"
	soh562cSeedOpenSlice(t, f, "soh562-guard")
	if err := os.WriteFile(filepath.Join(f.root, "roles", "reviewer.md"), []byte("---\nname: Reviewer\nmode: read-only\n---\nRole body.\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	roster := "# name\tpane\tkind\trole\tfamily\tcreated_pane\tcwd\tstarted\tmodel\tapprovals\troles\tlane\tmode\targs\teffort\nworker\tw0test:p0a\tcodex\treviewer\topenai\t0\t\tnow\tgpt-5\ttask\treviewer\t\t\t\thigh\n"
	if err := os.WriteFile(filepath.Join(f.state, "ws", "agents.tsv"), []byte(roster), 0o600); err != nil {
		t.Fatal(err)
	}
	brief := soh562WriteBrief(t, f.brief, "Slice: soh562-guard\n"+soh562BriefBase)
	code, out, errText := f.run(t, "worker", f.brief, "--no-wait")
	if code != 15 {
		t.Fatalf("code=%d out=%s stderr=%s", code, out, errText)
	}
	if strings.Contains(errText, soh562cGuardPhrase) {
		t.Fatalf("the guard faulted a review-role dispatch: %q", errText)
	}
	side := soh562Sidecar(t, f.state, brief)
	if side["role_kind"] != "reviewer" {
		t.Fatalf("role_kind = %v, want reviewer", side["role_kind"])
	}
}

// TestSoh562RoundGuardReviewlessSliceUnchanged covers E3's slice branch: a
// slice whose rounds are author-only has an empty ledger — no review round to
// guard — and an edit-role brief without a Review: line dispatches as before.
func TestSoh562RoundGuardReviewlessSliceUnchanged(t *testing.T) {
	f := newDispatchArrivalFixture(t, "idle", 5, 5, "", "0")
	f.env["SOHO_BRIEF_LINT"] = "strict"
	soh562cSeedRound(t, f, "soh562-guard", "worker", "20261217T090000", 1, "author", "# round 1\n")
	soh562cSeedRound(t, f, "soh562-guard", "worker", "20261217T100000", 1, "author", "# round 1 amended\n")
	brief := soh562WriteBrief(t, f.brief, "Slice: soh562-guard\n"+soh562BriefBase)
	code, out, errText := f.run(t, "worker", f.brief, "--no-wait")
	if code != 15 {
		t.Fatalf("code=%d out=%s stderr=%s", code, out, errText)
	}
	if strings.Contains(errText, soh562cGuardPhrase) {
		t.Fatalf("the guard faulted a review-less slice: %q", errText)
	}
	soh562Sidecar(t, f.state, brief)
}

// TestSoh562RoundGuardNoWaitJSONCarriesReason covers E4: the --no-wait
// consumer of the strict refusal reads one JSON line on stdout carrying the
// same reason — the fault line in raw, the refusal's own cause token, and the
// pre-write fields empty with report_exists false.
func TestSoh562RoundGuardNoWaitJSONCarriesReason(t *testing.T) {
	f := newDispatchArrivalFixture(t, "idle", 5, 5, "", "0")
	f.env["SOHO_BRIEF_LINT"] = "strict"
	review := soh562cSeedOpenSlice(t, f, "soh562-guard")
	soh562WriteBrief(t, f.brief, "Slice: soh562-guard\n"+soh562BriefBase)
	code, out, errText := f.run(t, "worker", f.brief, "--no-wait")
	if code != 2 {
		t.Fatalf("code=%d out=%s stderr=%s", code, out, errText)
	}
	line := strings.TrimSpace(out)
	if line == "" || !strings.HasPrefix(line, "{") {
		t.Fatalf("stdout carries no JSON line: %q (stderr %q)", out, errText)
	}
	var receipt map[string]any
	if err := json.Unmarshal([]byte(line), &receipt); err != nil {
		t.Fatalf("the receipt %q does not parse: %v", line, err)
	}
	if receipt["wait_status"] != "error" {
		t.Fatalf("wait_status = %v, want error", receipt["wait_status"])
	}
	if receipt["agent"] != "worker" || receipt["role"] != "implementer" || receipt["kind"] != "codex" {
		t.Fatalf("receipt identity = %v/%v/%v, want worker/implementer/codex", receipt["agent"], receipt["role"], receipt["kind"])
	}
	if receipt["cause"] != openFindingsReviewCause {
		t.Fatalf("cause = %v, want %s", receipt["cause"], openFindingsReviewCause)
	}
	raw, _ := receipt["raw"].(string)
	// The receipt's raw carries the same slash-form fault line; both sides
	// fold with filepath.ToSlash (SOH-806).
	if !strings.Contains(filepath.ToSlash(raw), "slice 'soh562-guard' "+soh562cGuardPhrase+" (F1, F2) in "+filepath.ToSlash(review)+"; name it on a Review: line") {
		t.Fatalf("raw = %q, want the fault line of the stderr refusal", raw)
	}
	if receipt["report_exists"] != false || receipt["composed_prompt"] != "" || receipt["report"] != "" || receipt["task_report"] != "" {
		t.Fatalf("the refusal names task state that does not exist yet: %#v", receipt)
	}
}

// TestSoh562RoundGuardAmendGuardedByTaskLineage covers the amendment branch
// of decision 1: an amendment without a declared Slice: line derives its key
// from the task lineage — the open task's stable report — so a correction
// amendment of a slice with open P0–P2 findings and no Review: line faults
// too, naming the derived key.
func TestSoh562RoundGuardAmendGuardedByTaskLineage(t *testing.T) {
	f := newDispatchArrivalFixture(t, "idle", 5, 5, "", "0")
	f.env["SOHO_BRIEF_LINT"] = "warn"
	first := soh562WriteBrief(t, f.brief, soh562BriefBase)
	code, out, errText := f.run(t, "worker", f.brief, "--no-wait")
	if code != 15 {
		t.Fatalf("first dispatch: code=%d out=%s stderr=%s", code, out, errText)
	}
	side := soh562Sidecar(t, f.state, first)
	taskReport, _ := side["task_report"].(string)
	if taskReport == "" {
		t.Fatalf("the sidecar carries no task_report: %#v", side)
	}
	key := strings.TrimSuffix(filepath.Base(taskReport), ".current.md")
	// The first dispatch's own report stands where its sidecar recorded it,
	// and the review round carries a stamp the dispatch clock cannot reach:
	// the ledger then reads the review as the slice's last round whatever the
	// host clock did, and never mistakes the first dispatch's round for an
	// answer after it.
	if report, _ := side["report"].(string); report != "" {
		if err := os.WriteFile(report, []byte("# round 1 report\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	review := soh562cSeedRound(t, f, key, "reviewer", "20991231T235959", 2, "reviewer", soh562cReviewBody)
	soh562WriteBrief(t, f.brief, "# Amendment\n"+soh562BriefBase)
	code, out, errText = f.run(t, "worker", f.brief, "--amend", "--no-wait")
	if code != 15 {
		t.Fatalf("amendment: code=%d out=%s stderr=%s", code, out, errText)
	}
	// The fault line names the derived key and the last review by the
	// ledger's slash-form path; both sides fold with filepath.ToSlash
	// (SOH-806).
	want := "soho: dispatch: slice '" + key + "' " + soh562cGuardPhrase + " (F1, F2) in " + filepath.ToSlash(review) + "; name it on a Review: line"
	if !strings.Contains(filepath.ToSlash(errText), want) {
		t.Fatalf("stderr = %q, want the round fault line naming the derived key %q", errText, want)
	}
}
