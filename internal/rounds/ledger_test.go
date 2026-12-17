package rounds

// SOH-562 stage b: the pending-findings ledger reads the slice's rounds and
// the two reports they name — the last review's and the next author round's
// — and matches them with reportscan. The fixtures are the sidecar records
// the dispatch writes (internal/cli/dispatch.go) plus the report files they
// point at, all under the test's temp root: the review header and finding
// marks of the review report, the ## Review responses section of the answer
// report.

import (
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"testing"
)

// soh562LedgerSidecar writes one round's sidecar recording the given report
// path verbatim; an empty report omits the field (the round records no
// report path).
func soh562LedgerSidecar(t *testing.T, state, sliceKey, agent, stamp string, round int, roleKind, report string) {
	t.Helper()
	fields := `"slice": {"key": "` + sliceKey + `", "declared": true}, "round": ` + strconv.Itoa(round) +
		",\n\t\t\"role_kind\": \"" + roleKind + "\""
	if report != "" {
		fields += ",\n\t\t\"report\": \"" + filepath.ToSlash(report) + "\""
	}
	soh562WriteSidecar(t, state, "briefs", agent+"-"+stamp+".dispatch.json",
		`{
		"version": 1, "kind": "codex", "submission": "accepted",
		`+fields+`}`)
}

// soh562LedgerRound writes one round's report file under the state dir's
// reports directory and the sidecar that records it.
func soh562LedgerRound(t *testing.T, state, sliceKey, agent, stamp string, round int, roleKind, body string) {
	t.Helper()
	reportPath := filepath.Join(state, "reports", agent+"-"+stamp+".md")
	if err := os.WriteFile(reportPath, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	soh562LedgerSidecar(t, state, sliceKey, agent, stamp, round, roleKind, reportPath)
}

// TestSoh562LedgerOpenIdsOfLastReviewMinusFixed covers E1 on a fail review
// with a partial answer: the ledger carries the last review round's header
// numbers (P0–P2 counts, findings total, verdict), and Open lists the
// review's marked ids minus the ids the next author round answers fixed —
// an answer to a number the review does not have (F9) subtracts nothing.
func TestSoh562LedgerOpenIdsOfLastReviewMinusFixed(t *testing.T) {
	state := soh562State(t)
	soh562LedgerRound(t, state, "soh562-ledger", "worker", "20261217T090000", 1, "author",
		"# fix round 1\n\n- [done] delivered\n")
	review := "findings: 3 (P0 1, P1 1, P2 1, P3 0) | verdict: fail\n\n## Findings\n\n" +
		"- [F1] [origin: impl] [class: missing-bound] P0 — the bound is absent\n" +
		"- [F2] [origin: brief] [class: error-swallowed] P1 — the error is dropped\n" +
		"- [F3] [origin: impl] [class: follows-link] P2 — the link is followed\n"
	soh562LedgerRound(t, state, "soh562-ledger", "reviewer", "20261217T100000", 2, "reviewer", review)
	answers := "# fix round 2\n\n## Review responses\n\n- F1: fixed: ran the proof\n- F9: fixed\n"
	soh562LedgerRound(t, state, "soh562-ledger", "worker", "20261217T110000", 2, "author", answers)

	got, err := LedgerOf(state, "soh562-ledger")
	if err != nil {
		t.Fatalf("LedgerOf failed: %v", err)
	}
	wantReport := filepath.Join(state, "reports", "reviewer-20261217T100000.md")
	if got.SliceKey != "soh562-ledger" || got.ReviewRound != 2 || got.ReviewReport != wantReport {
		t.Fatalf("ledger identity = slice %q round %d report %s, want slice soh562-ledger round 2 report %s",
			got.SliceKey, got.ReviewRound, got.ReviewReport, wantReport)
	}
	if got.Findings != 3 || got.P0 != 1 || got.P1 != 1 || got.P2 != 1 || got.Verdict != "fail" {
		t.Fatalf("header = findings %d P0 %d P1 %d P2 %d verdict %q, want findings 3 P0 1 P1 1 P2 1 verdict fail",
			got.Findings, got.P0, got.P1, got.P2, got.Verdict)
	}
	if want := []int{2, 3}; !reflect.DeepEqual(got.Open, want) {
		t.Fatalf("Open = %v, want %v: F1 fixed subtracted, F9 unknown subtracts nothing", got.Open, want)
	}
	if want := []int{1, 9}; !reflect.DeepEqual(got.Fixed, want) {
		t.Fatalf("Fixed = %v, want %v", got.Fixed, want)
	}
	if len(got.Declined) != 0 {
		t.Fatalf("Declined = %v, want empty", got.Declined)
	}
}

// TestSoh562LedgerPassReviewFullAnswers covers E1 on a pass review: with
// every marked id answered fixed, Open stays empty and the header keeps its
// own numbers (P0–P2 zero, verdict pass).
func TestSoh562LedgerPassReviewFullAnswers(t *testing.T) {
	state := soh562State(t)
	review := "findings: 2 (P0 0, P1 0, P2 0, P3 2) | verdict: pass\n\n## Findings\n\n" +
		"- [F1] [origin: impl] [class: doc-drift] P3 — the doc drifted\n" +
		"- [F2] [origin: brief] [class: error-swallowed] P3 — the error is dropped\n"
	soh562LedgerRound(t, state, "soh562-ledger", "reviewer", "20261217T100000", 1, "reviewer", review)
	answers := "# fix\n\n## Review responses\n\n- F1: fixed\n- F2: fixed: proof ran\n"
	soh562LedgerRound(t, state, "soh562-ledger", "worker", "20261217T110000", 2, "author", answers)

	got, err := LedgerOf(state, "soh562-ledger")
	if err != nil {
		t.Fatalf("LedgerOf failed: %v", err)
	}
	if got.Findings != 2 || got.P0 != 0 || got.P1 != 0 || got.P2 != 0 || got.Verdict != "pass" {
		t.Fatalf("header = findings %d P0 %d P1 %d P2 %d verdict %q, want findings 2 P0 0 P1 0 P2 0 verdict pass",
			got.Findings, got.P0, got.P1, got.P2, got.Verdict)
	}
	if len(got.Open) != 0 {
		t.Fatalf("Open = %v, want empty: every marked id answered fixed", got.Open)
	}
	if want := []int{1, 2}; !reflect.DeepEqual(got.Fixed, want) {
		t.Fatalf("Fixed = %v, want %v", got.Fixed, want)
	}
}

// TestSoh562LedgerDeclinedStaysOpenApart covers E2 and decision 2: a
// declined answer does not subtract — the declined id stays in Open and is
// listed apart in Declined until the orchestrator records the acceptance.
func TestSoh562LedgerDeclinedStaysOpenApart(t *testing.T) {
	state := soh562State(t)
	review := "findings: 3 (P0 0, P1 1, P2 2, P3 0) | verdict: fail\n\n## Findings\n\n" +
		"- [F1] [origin: impl] [class: missing-bound] P1 — the bound is absent\n" +
		"- [F2] [origin: impl] [class: follows-link] P2 — the link is followed\n" +
		"- [F3] [origin: brief] [class: error-swallowed] P2 — the error is dropped\n"
	soh562LedgerRound(t, state, "soh562-ledger", "reviewer", "20261217T100000", 1, "reviewer", review)
	answers := "# fix\n\n## Review responses\n\n- F1: fixed: proof ran\n- F2: declined: out of scope for this baseline\n"
	soh562LedgerRound(t, state, "soh562-ledger", "worker", "20261217T110000", 2, "author", answers)

	got, err := LedgerOf(state, "soh562-ledger")
	if err != nil {
		t.Fatalf("LedgerOf failed: %v", err)
	}
	if want := []int{2, 3}; !reflect.DeepEqual(got.Open, want) {
		t.Fatalf("Open = %v, want %v: the declined F2 stays open", got.Open, want)
	}
	if want := []int{2}; !reflect.DeepEqual(got.Declined, want) {
		t.Fatalf("Declined = %v, want %v", got.Declined, want)
	}
	if want := []int{1}; !reflect.DeepEqual(got.Fixed, want) {
		t.Fatalf("Fixed = %v, want %v", got.Fixed, want)
	}
}

// TestSoh562LedgerEmptyWithoutReviewRound covers E3's first half: a slice
// without a review round — author rounds only, no sidecars at all, or a
// state dir without the directories — has an empty ledger and no error.
func TestSoh562LedgerEmptyWithoutReviewRound(t *testing.T) {
	state := soh562State(t)
	soh562LedgerRound(t, state, "soh562-ledger", "worker", "20261217T090000", 1, "author", "# round 1\n")
	soh562LedgerRound(t, state, "soh562-ledger", "worker", "20261217T100000", 1, "author", "# round 1 amended\n")

	for _, dir := range []string{state, soh562State(t)} {
		got, err := LedgerOf(dir, "soh562-ledger")
		if err != nil {
			t.Fatalf("LedgerOf failed: %v", err)
		}
		if got.ReviewRound != 0 || got.ReviewReport != "" || got.Findings != 0 || got.Verdict != "" {
			t.Fatalf("ledger identity/header = round %d report %q findings %d verdict %q, want zero",
				got.ReviewRound, got.ReviewReport, got.Findings, got.Verdict)
		}
		if len(got.Open) != 0 || len(got.Declined) != 0 || len(got.Fixed) != 0 {
			t.Fatalf("ledger lists findings without a review: Open %v Declined %v Fixed %v", got.Open, got.Declined, got.Fixed)
		}
	}
	// An empty state dir and an absent slice list nothing either.
	if got, err := LedgerOf(soh562State(t), "soh562-other"); err != nil || len(got.Open) != 0 {
		t.Fatalf("an unknown slice returned err %v Open %v, want no error and no findings", err, got.Open)
	}
	if got, err := LedgerOf(t.TempDir(), "soh562-ledger"); err != nil || got.ReviewRound != 0 {
		t.Fatalf("a state dir without directories returned err %v round %d, want no error and no review", err, got.ReviewRound)
	}
}

// TestSoh562LedgerUnreadableReportIsError covers E3's second half: a review
// report that cannot be read, an answer report that cannot be read, and a
// round that records no report path are error values, never a panic and
// never a silent empty ledger.
func TestSoh562LedgerUnreadableReportIsError(t *testing.T) {
	// The review report is gone.
	state := soh562State(t)
	soh562LedgerSidecar(t, state, "soh562-ledger", "reviewer", "20261217T100000", 1, "reviewer",
		filepath.Join(state, "reports", "gone-review.md"))
	if got, err := LedgerOf(state, "soh562-ledger"); err == nil {
		t.Fatalf("an unreadable review report returned err nil with %+v, want an error", got)
	}
	// The answer report is gone: the review reads, the answers do not.
	state = soh562State(t)
	review := "findings: 1 (P0 1, P1 0, P2 0, P3 0) | verdict: fail\n\n" +
		"- [F1] [origin: impl] [class: missing-bound] P0 — the bound is absent\n"
	soh562LedgerRound(t, state, "soh562-ledger", "reviewer", "20261217T100000", 1, "reviewer", review)
	soh562LedgerSidecar(t, state, "soh562-ledger", "worker", "20261217T110000", 2, "author",
		filepath.Join(state, "reports", "gone-answers.md"))
	if got, err := LedgerOf(state, "soh562-ledger"); err == nil {
		t.Fatalf("an unreadable answer report returned err nil with %+v, want an error", got)
	}
	// A review round that records no report path.
	state = soh562State(t)
	soh562LedgerSidecar(t, state, "soh562-ledger", "reviewer", "20261217T100000", 1, "reviewer", "")
	if got, err := LedgerOf(state, "soh562-ledger"); err == nil {
		t.Fatalf("a round without a report path returned err nil with %+v, want an error", got)
	}
}

// TestSoh562LedgerWithoutAnswersKeepsAllOpen covers the answer-less chain:
// a slice whose last review has no author round after it, and one whose
// next author report carries no ## Review responses section, keep every
// marked id open.
func TestSoh562LedgerWithoutAnswersKeepsAllOpen(t *testing.T) {
	state := soh562State(t)
	review := "findings: 2 (P0 0, P1 1, P2 1, P3 0) | verdict: fail\n\n" +
		"- [F1] [origin: impl] [class: missing-bound] P1 — the bound is absent\n" +
		"- [F2] [origin: impl] [class: follows-link] P2 — the link is followed\n"
	soh562LedgerRound(t, state, "soh562-a", "worker", "20261217T090000", 1, "author", "# round 1\n")
	soh562LedgerRound(t, state, "soh562-a", "reviewer", "20261217T100000", 2, "reviewer", review)
	soh562LedgerRound(t, state, "soh562-b", "second-reviewer", "20261217T110000", 1, "reviewer", review)
	soh562LedgerRound(t, state, "soh562-b", "worker", "20261217T120000", 2, "author",
		"# fix round 2\n\nThe section is named differently.\n")

	for _, key := range []string{"soh562-a", "soh562-b"} {
		got, err := LedgerOf(state, key)
		if err != nil {
			t.Fatalf("LedgerOf(%s) failed: %v", key, err)
		}
		if want := []int{1, 2}; !reflect.DeepEqual(got.Open, want) {
			t.Fatalf("slice %s Open = %v, want %v: no answer subtracts nothing", key, got.Open, want)
		}
		if len(got.Fixed) != 0 || len(got.Declined) != 0 {
			t.Fatalf("slice %s lists answers without a section: Fixed %v Declined %v", key, got.Fixed, got.Declined)
		}
	}
}

// TestSoh562LedgerReviewWithoutHeaderKeepsMarkedIds pins the degraded
// review: a review report without the header line still lists its marked
// ids in Open, and the header numbers stay zero and empty.
func TestSoh562LedgerReviewWithoutHeaderKeepsMarkedIds(t *testing.T) {
	state := soh562State(t)
	review := "# review\n\nNo header line here.\n\n" +
		"- [F1] [origin: impl] [class: missing-bound] P0 — the bound is absent\n" +
		"- [F2] [origin: impl] [class: follows-link] P2 — the link is followed\n"
	soh562LedgerRound(t, state, "soh562-ledger", "reviewer", "20261217T100000", 1, "reviewer", review)

	got, err := LedgerOf(state, "soh562-ledger")
	if err != nil {
		t.Fatalf("LedgerOf failed: %v", err)
	}
	if got.Findings != 0 || got.P0 != 0 || got.P1 != 0 || got.P2 != 0 || got.Verdict != "" {
		t.Fatalf("header numbers = findings %d P0 %d P1 %d P2 %d verdict %q, want zero",
			got.Findings, got.P0, got.P1, got.P2, got.Verdict)
	}
	if want := []int{1, 2}; !reflect.DeepEqual(got.Open, want) {
		t.Fatalf("Open = %v, want %v: the marked ids still list", got.Open, want)
	}
}
