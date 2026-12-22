package rounds

// SOH-562 stage b: the pending-findings ledger reads the slice's rounds and
// the two reports they name — the last review's and the next author round's
// — and matches them with reportscan. The fixtures are the sidecar records
// the dispatch writes (internal/cli/dispatch.go) plus the report files they
// point at, all under the test's temp root: the review header and finding
// marks of the review report, the ## Review responses section of the answer
// report. Each finding's priority comes from its own report line, so Open
// carries the P0–P2 ids and OpenP3 the P3 ones.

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
		// Quoted, not rewritten: a dispatch records the native path, and the
		// ledger must return it as recorded.
		fields += ",\n\t\t\"report\": " + strconv.Quote(report)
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

// TestSoh562LedgerP3IdsListApartInOpenP3 covers correction finding F1:
// Open lists only the P0–P2 ids. A pass review whose findings are all P3
// has an empty Open and lists its ids in OpenP3 — the review's probe — and
// a fail review mixing P1, P2 and P3 keeps the declined P2 open, subtracts
// the fixed P1 and P3, and never lets the P3 id join Open.
func TestSoh562LedgerP3IdsListApartInOpenP3(t *testing.T) {
	state := soh562State(t)
	pass := "findings: 2 (P0 0, P1 0, P2 0, P3 2) | verdict: pass\n\n## Findings\n\n" +
		"- [F1] [origin: impl] [class: doc-drift] P3 — the doc drifted\n" +
		"- [F2] [origin: brief] [class: error-swallowed] P3 — the error is dropped\n"
	soh562LedgerRound(t, state, "soh562-p3-pass", "reviewer", "20261217T100000", 1, "reviewer", pass)

	got, err := LedgerOf(state, "soh562-p3-pass")
	if err != nil {
		t.Fatalf("LedgerOf failed: %v", err)
	}
	if got.Findings != 2 || got.P0 != 0 || got.P1 != 0 || got.P2 != 0 || got.Verdict != "pass" {
		t.Fatalf("header = findings %d P0 %d P1 %d P2 %d verdict %q, want findings 2 P0 0 P1 0 P2 0 verdict pass",
			got.Findings, got.P0, got.P1, got.P2, got.Verdict)
	}
	if len(got.Open) != 0 {
		t.Fatalf("Open = %v, want empty: a pass review with P0–P2 = 0 lists no open P0–P2 id", got.Open)
	}
	if want := []int{1, 2}; !reflect.DeepEqual(got.OpenP3, want) {
		t.Fatalf("OpenP3 = %v, want %v: the P3 ids list apart, not lost", got.OpenP3, want)
	}

	mixed := "findings: 3 (P0 0, P1 1, P2 1, P3 1) | verdict: fail\n\n## Findings\n\n" +
		"- [F1] [origin: impl] [class: missing-bound] P1 — the bound is absent\n" +
		"- [F2] [origin: impl] [class: follows-link] P2 — the link is followed\n" +
		"- [F3] [origin: brief] [class: doc-drift] P3 — the doc drifted\n"
	soh562LedgerRound(t, state, "soh562-p3-fail", "reviewer", "20261217T100000", 1, "reviewer", mixed)
	answers := "# fix\n\n## Review responses\n\n- F1: fixed: proof ran\n- F2: declined: out of scope for this baseline\n- F3: fixed\n"
	soh562LedgerRound(t, state, "soh562-p3-fail", "worker", "20261217T110000", 2, "author", answers)

	got, err = LedgerOf(state, "soh562-p3-fail")
	if err != nil {
		t.Fatalf("LedgerOf failed: %v", err)
	}
	if want := []int{2}; !reflect.DeepEqual(got.Open, want) {
		t.Fatalf("Open = %v, want %v: the declined P2 stays open, the fixed P1 does not, and the P3 never joins", got.Open, want)
	}
	if len(got.OpenP3) != 0 {
		t.Fatalf("OpenP3 = %v, want empty: the fixed P3 subtracts like any fixed id", got.OpenP3)
	}
	if want := []int{2}; !reflect.DeepEqual(got.Declined, want) {
		t.Fatalf("Declined = %v, want %v", got.Declined, want)
	}
	if want := []int{1, 3}; !reflect.DeepEqual(got.Fixed, want) {
		t.Fatalf("Fixed = %v, want %v", got.Fixed, want)
	}
}

// TestSoh562LedgerUnreadablePriorityStaysOpen covers the conservative rule
// of correction decision 4: a finding line whose priority cannot be read
// keeps its id in Open — even in a pass review — while the P3 line of the
// same review lists in OpenP3.
func TestSoh562LedgerUnreadablePriorityStaysOpen(t *testing.T) {
	state := soh562State(t)
	review := "findings: 2 (P0 0, P1 0, P2 0, P3 1) | verdict: pass\n\n## Findings\n\n" +
		"- [F1] [origin: impl] [class: missing-bound] — the bound is absent\n" +
		"- [F2] [origin: brief] [class: doc-drift] P3 — the doc drifted\n"
	soh562LedgerRound(t, state, "soh562-unreadable", "reviewer", "20261217T100000", 1, "reviewer", review)

	got, err := LedgerOf(state, "soh562-unreadable")
	if err != nil {
		t.Fatalf("LedgerOf failed: %v", err)
	}
	if want := []int{1}; !reflect.DeepEqual(got.Open, want) {
		t.Fatalf("Open = %v, want %v: the unreadable priority stays in Open", got.Open, want)
	}
	if want := []int{2}; !reflect.DeepEqual(got.OpenP3, want) {
		t.Fatalf("OpenP3 = %v, want %v", got.OpenP3, want)
	}

	// The first valid line decides: a second valid line's priority does not
	// rescue an unreadable first one.
	state = soh562State(t)
	review = "findings: 1 (P0 0, P1 0, P2 0, P3 1) | verdict: pass\n\n## Findings\n\n" +
		"- [F1] [origin: impl] [class: missing-bound] — no priority token\n" +
		"- [F1] [origin: impl] [class: doc-drift] P3 — a second valid line\n"
	soh562LedgerRound(t, state, "soh562-first-line", "reviewer", "20261217T100000", 1, "reviewer", review)
	got, err = LedgerOf(state, "soh562-first-line")
	if err != nil {
		t.Fatalf("LedgerOf failed: %v", err)
	}
	if want := []int{1}; !reflect.DeepEqual(got.Open, want) {
		t.Fatalf("Open = %v, want %v: the first valid line decides, its unreadable priority stays in Open", got.Open, want)
	}
	if len(got.OpenP3) != 0 {
		t.Fatalf("OpenP3 = %v, want empty: the second valid line does not rescue the first", got.OpenP3)
	}
}

// TestSoh562LedgerPriorityScanSkipsFencesAndRuledOut covers the scan's
// section bounds (correction decision 4): a finding line inside a fenced
// code block or the ## Ruled out section does not decide an id's priority
// even when it comes first — the real line outside both does — the same
// lines reportscan.FindingMarks scans.
func TestSoh562LedgerPriorityScanSkipsFencesAndRuledOut(t *testing.T) {
	state := soh562State(t)
	review := "findings: 2 (P0 0, P1 1, P2 1, P3 0) | verdict: fail\n\n" +
		"## Ruled out\n\n" +
		"- [F1] [origin: impl] [class: missing-bound] P3 — ruled out, not a finding\n" +
		"\n## Findings\n\n" +
		"```\n" +
		"- [F1] [origin: impl] [class: missing-bound] P3 — fenced, not a finding\n" +
		"```\n" +
		"- [F1] [origin: impl] [class: missing-bound] P1 — the bound is absent\n" +
		"- [F2] [origin: impl] [class: follows-link] P2 — the link is followed\n"
	soh562LedgerRound(t, state, "soh562-bounds", "reviewer", "20261217T100000", 1, "reviewer", review)

	got, err := LedgerOf(state, "soh562-bounds")
	if err != nil {
		t.Fatalf("LedgerOf failed: %v", err)
	}
	if want := []int{1, 2}; !reflect.DeepEqual(got.Open, want) {
		t.Fatalf("Open = %v, want %v: the fenced and ruled-out lines do not decide the priority", got.Open, want)
	}
	if len(got.OpenP3) != 0 {
		t.Fatalf("OpenP3 = %v, want empty: the fake P3 lines never count", got.OpenP3)
	}
}

// TestSoh562LedgerHeaderlessReviewListsP3Apart covers the headerless
// variant of correction finding F1: a review report without the header line
// still lists its marked ids, split by the priority on the lines themselves
// — the P0–P2 ids in Open, the P3 ids in OpenP3 — with the header numbers
// zero and empty.
func TestSoh562LedgerHeaderlessReviewListsP3Apart(t *testing.T) {
	state := soh562State(t)
	review := "# review\n\nNo header line here.\n\n" +
		"- [F1] [origin: impl] [class: missing-bound] P1 — the bound is absent\n" +
		"- [F2] [origin: impl] [class: doc-drift] P3 — the doc drifted\n"
	soh562LedgerRound(t, state, "soh562-headerless", "reviewer", "20261217T100000", 1, "reviewer", review)

	got, err := LedgerOf(state, "soh562-headerless")
	if err != nil {
		t.Fatalf("LedgerOf failed: %v", err)
	}
	if got.Findings != 0 || got.P0 != 0 || got.P1 != 0 || got.P2 != 0 || got.Verdict != "" {
		t.Fatalf("header numbers = findings %d P0 %d P1 %d P2 %d verdict %q, want zero",
			got.Findings, got.P0, got.P1, got.P2, got.Verdict)
	}
	if want := []int{1}; !reflect.DeepEqual(got.Open, want) {
		t.Fatalf("Open = %v, want %v", got.Open, want)
	}
	if want := []int{2}; !reflect.DeepEqual(got.OpenP3, want) {
		t.Fatalf("OpenP3 = %v, want %v", got.OpenP3, want)
	}
}

// TestSoh562LedgerEarlierAnswersDoNotSubtractLaterReview covers correction
// finding F2 mutant M3: the answer window opens after the last review, so
// an author round before the review — an earlier fix round answering an
// earlier review's F1 — never subtracts the ids of the later review. Round
// 1 answers F1 fixed; review 2 marks F1 and F2 again with no author after
// it; Open keeps both.
func TestSoh562LedgerEarlierAnswersDoNotSubtractLaterReview(t *testing.T) {
	state := soh562State(t)
	earlier := "# fix round 1\n\n## Review responses\n\n- F1: fixed: proof ran\n"
	soh562LedgerRound(t, state, "soh562-ledger", "worker", "20261217T090000", 1, "author", earlier)
	review := "findings: 2 (P0 0, P1 1, P2 1, P3 0) | verdict: fail\n\n## Findings\n\n" +
		"- [F1] [origin: impl] [class: missing-bound] P1 — the bound is absent\n" +
		"- [F2] [origin: impl] [class: follows-link] P2 — the link is followed\n"
	soh562LedgerRound(t, state, "soh562-ledger", "reviewer", "20261217T100000", 2, "reviewer", review)

	got, err := LedgerOf(state, "soh562-ledger")
	if err != nil {
		t.Fatalf("LedgerOf failed: %v", err)
	}
	if got.ReviewRound != 2 {
		t.Fatalf("ReviewRound = %d, want 2", got.ReviewRound)
	}
	if want := []int{1, 2}; !reflect.DeepEqual(got.Open, want) {
		t.Fatalf("Open = %v, want %v: the earlier round's answers sit before the review and subtract nothing", got.Open, want)
	}
	if len(got.Fixed) != 0 || len(got.Declined) != 0 {
		t.Fatalf("lists answers from before the review: Fixed %v Declined %v", got.Fixed, got.Declined)
	}
}

// TestSoh562LedgerOnlyLastReviewCounts covers correction finding F2 mutant
// M2: the ledger reads the slice's last review round, not the first. Review
// 1 marks F1, the author answers it fixed, and re-review 2 marks F2 and F3
// with no answer after it: the ledger carries review 2's round, report and
// header, and review 1's fixed F1 never appears.
func TestSoh562LedgerOnlyLastReviewCounts(t *testing.T) {
	state := soh562State(t)
	first := "findings: 1 (P0 0, P1 1, P2 0, P3 0) | verdict: fail\n\n## Findings\n\n" +
		"- [F1] [origin: impl] [class: missing-bound] P1 — the bound is absent\n"
	soh562LedgerRound(t, state, "soh562-ledger", "reviewer", "20261217T090000", 1, "reviewer", first)
	answers := "# fix\n\n## Review responses\n\n- F1: fixed: proof ran\n"
	soh562LedgerRound(t, state, "soh562-ledger", "worker", "20261217T100000", 1, "author", answers)
	last := "findings: 2 (P0 0, P1 0, P2 2, P3 0) | verdict: fail\n\n## Findings\n\n" +
		"- [F2] [origin: impl] [class: follows-link] P2 — the link is followed\n" +
		"- [F3] [origin: brief] [class: error-swallowed] P2 — the error is dropped\n"
	soh562LedgerRound(t, state, "soh562-ledger", "reviewer2", "20261217T110000", 2, "reviewer", last)

	got, err := LedgerOf(state, "soh562-ledger")
	if err != nil {
		t.Fatalf("LedgerOf failed: %v", err)
	}
	wantReport := filepath.Join(state, "reports", "reviewer2-20261217T110000.md")
	if got.ReviewRound != 2 || got.ReviewReport != wantReport {
		t.Fatalf("review identity = round %d report %s, want round 2 report %s", got.ReviewRound, got.ReviewReport, wantReport)
	}
	if got.Findings != 2 || got.P1 != 0 || got.P2 != 2 || got.Verdict != "fail" {
		t.Fatalf("header = findings %d P1 %d P2 %d verdict %q, want findings 2 P1 0 P2 2 verdict fail: the last review's header",
			got.Findings, got.P1, got.P2, got.Verdict)
	}
	if want := []int{2, 3}; !reflect.DeepEqual(got.Open, want) {
		t.Fatalf("Open = %v, want %v: the last review marks F2 and F3; the earlier fixed F1 is not this review's", got.Open, want)
	}
	if len(got.Fixed) != 0 {
		t.Fatalf("Fixed = %v, want empty: the answer before the last review sits outside its window", got.Fixed)
	}
}

// TestSoh562LedgerLastAuthorAfterReviewAnswers covers correction finding F2
// mutant M4: when two author rounds follow the review, the last one's
// answers count — the report history rule the ledger's doc states. The
// first author answers nothing; the second fixes F2: Fixed carries F2 and
// Open keeps F1.
func TestSoh562LedgerLastAuthorAfterReviewAnswers(t *testing.T) {
	state := soh562State(t)
	review := "findings: 2 (P0 0, P1 1, P2 1, P3 0) | verdict: fail\n\n## Findings\n\n" +
		"- [F1] [origin: impl] [class: missing-bound] P1 — the bound is absent\n" +
		"- [F2] [origin: impl] [class: follows-link] P2 — the link is followed\n"
	soh562LedgerRound(t, state, "soh562-ledger", "reviewer", "20261217T090000", 1, "reviewer", review)
	first := "# fix round 1\n\nThe section is named differently.\n"
	soh562LedgerRound(t, state, "soh562-ledger", "worker", "20261217T100000", 1, "author", first)
	last := "# fix round 2\n\n## Review responses\n\n- F2: fixed: proof ran\n"
	soh562LedgerRound(t, state, "soh562-ledger", "worker", "20261217T110000", 1, "author", last)

	got, err := LedgerOf(state, "soh562-ledger")
	if err != nil {
		t.Fatalf("LedgerOf failed: %v", err)
	}
	if want := []int{2}; !reflect.DeepEqual(got.Fixed, want) {
		t.Fatalf("Fixed = %v, want %v: the last author round answers F2", got.Fixed, want)
	}
	if want := []int{1}; !reflect.DeepEqual(got.Open, want) {
		t.Fatalf("Open = %v, want %v: F1 stays open, the last author did not answer it", got.Open, want)
	}
}

// TestSoh562LedgerHeaderAssertsEveryField covers correction finding F2
// mutant M1: the header numbers are copied field by field from distinct
// values — findings 14, P0 2, P1 3, P2 5, P3 4, verdict fail — so a field
// read from the wrong severity key fails its own assertion. The marked
// lines need not match the header total: the ledger copies the header.
func TestSoh562LedgerHeaderAssertsEveryField(t *testing.T) {
	state := soh562State(t)
	review := "findings: 14 (P0 2, P1 3, P2 5, P3 4) | verdict: fail\n\n## Findings\n\n" +
		"- [F1] [origin: impl] [class: missing-bound] P1 — the bound is absent\n"
	soh562LedgerRound(t, state, "soh562-ledger", "reviewer", "20261217T100000", 1, "reviewer", review)

	got, err := LedgerOf(state, "soh562-ledger")
	if err != nil {
		t.Fatalf("LedgerOf failed: %v", err)
	}
	if got.Findings != 14 {
		t.Fatalf("Findings = %d, want 14", got.Findings)
	}
	if got.P0 != 2 {
		t.Fatalf("P0 = %d, want 2", got.P0)
	}
	if got.P1 != 3 {
		t.Fatalf("P1 = %d, want 3", got.P1)
	}
	if got.P2 != 5 {
		t.Fatalf("P2 = %d, want 5", got.P2)
	}
	if got.Verdict != "fail" {
		t.Fatalf("Verdict = %q, want fail", got.Verdict)
	}
	if want := []int{1}; !reflect.DeepEqual(got.Open, want) {
		t.Fatalf("Open = %v, want %v: the marked id still lists whatever the header says", got.Open, want)
	}
}

// SOH-816 correction round 1, F1.1: a bare `### F<n>` heading carries its
// priority through the shared recognizer, so an unanswered P3 bare heading
// lands in OpenP3 and leaves Open empty — the release --close P0–P2 guard
// warns on nothing — while a bare P2 heading still lands in Open.
func TestSoh816BareHeadingPriorities(t *testing.T) {
	state := soh562State(t)
	review := "findings: 2 (P0 0, P1 0, P2 1, P3 1) | verdict: fail\n\n## Findings\n\n" +
		"### F1 — the doc drifted [origin: impl] [class: doc-drift] P3\n" +
		"### F2 — the error is dropped [origin: brief] [class: error-swallowed] P2\n"
	soh562LedgerRound(t, state, "soh816-ledger", "reviewer", "20261218T100000", 1, "reviewer", review)

	got, err := LedgerOf(state, "soh816-ledger")
	if err != nil {
		t.Fatalf("LedgerOf failed: %v", err)
	}
	if want := []int{2}; !reflect.DeepEqual(got.Open, want) {
		t.Fatalf("Open = %v, want %v: the bare P2 heading stays open", got.Open, want)
	}
	if want := []int{1}; !reflect.DeepEqual(got.OpenP3, want) {
		t.Fatalf("OpenP3 = %v, want %v: the bare P3 heading lists apart", got.OpenP3, want)
	}
}

// SOH-816 correction round 1, F1: the priority read takes the numbers the
// shared recognizer counts — a bare heading gets its priority, a heading
// whose F<n> is not a token of its own (F1!) takes none.
func TestSoh816LedgerPriorityReadsSharedNumbers(t *testing.T) {
	got := ledgerFindingPriorities("### F1 — x [origin: impl] [class: parser] P3\n### F2 — y [origin: impl] [class: parser]\n")
	if got[1] != 3 {
		t.Fatalf("F1 priority = %d, want 3 from the bare heading line", got[1])
	}
	if p, ok := got[2]; !ok || p != -1 {
		t.Fatalf("F2 priority = (%d, %v), want (-1, true): the line carries no P token", got[2], ok)
	}
	if got := ledgerFindingPriorities("### F1! — x [origin: impl] [class: parser] P3\n"); len(got) != 0 {
		t.Fatalf("F1! counted: priorities = %v", got)
	}
	if n := len(got); n != 2 {
		t.Fatalf("priorities = %v, want the two valid lines only", got)
	}
}

// SOH-816 correction round 2, F1 and F2: the ledger reads the priority of
// the lines the shared recognizer counts, so a bare heading whose number an
// NBSP ends carries its priority, and the priority of a line whose comment
// span hides a P token is the first one the visible text carries.
func TestSoh816UnicodeAndCommentSpanPriorities(t *testing.T) {
	got := ledgerFindingPriorities("### F1\u00a0— the doc drifted [origin: impl] [class: doc-drift] P3\n")
	if p, ok := got[1]; !ok || p != 3 {
		t.Fatalf("F1 priority = (%d, %v), want (3, true): the NBSP ends the token", got[1], ok)
	}
	got = ledgerFindingPriorities("- [F1] [origin: impl] [class: parser] x <!-- P2 --> P3\n")
	if p, ok := got[1]; !ok || p != 3 {
		t.Fatalf("F1 priority = (%d, %v), want (3, true): the P2 inside the comment span is hidden", got[1], ok)
	}
	got = ledgerFindingPriorities("<!--\nP2\n--> - [F1] [origin: impl] [class: parser] x P3\n")
	if p, ok := got[1]; !ok || p != 3 {
		t.Fatalf("F1 priority = (%d, %v), want (3, true) from the line after the comment closes", got[1], ok)
	}
	if len(got) != 1 {
		t.Fatalf("priorities = %v, want the one counted line", got)
	}
	// The comment's own marks stay hidden for the ledger too.
	if got := ledgerFindingPriorities("- [F1] [origin: impl] [class: parser] <!-- [F2] [origin: brief] [class: x] P1 -->\n"); len(got) != 1 {
		t.Fatalf("priorities = %v, want the one visible line only", got)
	}
}
