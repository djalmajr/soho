package rounds

// SOH-803: LedgerFrom builds the ledger LedgerOf builds from rounds the
// caller already read, and reads only the two reports it needs — the last
// review's and the last author round's after it — so a caller holding the
// rounds (the spawn advisory's single pass) pays no second walk of the state
// dir per slice. The fixtures are the sidecar records the dispatch writes
// plus the report files they point at, all under the test's own temp root:
// nothing here reads or writes a real state dir, a real Herdr/Core or a real
// repository. Every case runs the same state dir through both entry points
// and compares the two ledgers field by field.

import (
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"
)

const (
	// soh803OpenReview is a fail review with three marked findings, one of
	// each of P0–P2: the ledger's Open carries all three before the answers.
	soh803OpenReview = "findings: 3 (P0 1, P1 1, P2 1, P3 0) | verdict: fail\n\n## Findings\n\n" +
		"- [F1] [origin: impl] [class: missing-bound] P0 — the bound is absent\n" +
		"- [F2] [origin: brief] [class: error-swallowed] P1 — the error is dropped\n" +
		"- [F3] [origin: impl] [class: follows-link] P2 — the link is followed\n"
	// soh803P3Review is a review whose only marked finding is P3.
	soh803P3Review = "findings: 1 (P0 0, P1 0, P2 0, P3 1) | verdict: pass\n\n## Findings\n\n" +
		"- [F1] [origin: impl] [class: doc-drift] P3 — the doc drifted\n"
	// soh803Answers answers F1 fixed and an id the review does not carry.
	soh803Answers = "# fix round 2\n\n## Review responses\n\n- F1: fixed: ran the proof\n- F9: fixed\n"
)

// soh803Fixture writes the four round chains the parity cases compare: an
// answered review, a P3-only review, a slice without a review round and a
// review whose report does not exist, plus a foreign slice's round and a
// malformed sidecar so the round list every case shares is the real one. The
// agent names stay distinct per chain: the sidecar and the report file names
// are the agent and the stamp, so two chains sharing a name would overwrite
// each other's record.
func soh803Fixture(t *testing.T) string {
	t.Helper()
	state := soh562State(t)
	soh562LedgerRound(t, state, "soh803-answered", "ans-worker", "20261217T090000", 1, "author",
		"# fix round 1\n\n- [done] delivered\n")
	soh562LedgerRound(t, state, "soh803-answered", "ans-reviewer", "20261217T100000", 2, "reviewer", soh803OpenReview)
	soh562LedgerRound(t, state, "soh803-answered", "ans-answer", "20261217T110000", 2, "author", soh803Answers)
	soh562LedgerRound(t, state, "soh803-p3", "p3-worker", "20261217T090000", 1, "author",
		"# fix round 1\n\n- [done] delivered\n")
	soh562LedgerRound(t, state, "soh803-p3", "p3-reviewer", "20261217T100000", 2, "reviewer", soh803P3Review)
	soh562LedgerRound(t, state, "soh803-noReview", "nr-worker", "20261217T090000", 1, "author",
		"# fix round 1\n\n- [done] delivered\n")
	soh562LedgerSidecar(t, state, "soh803-unreadable", "un-reviewer", "20261217T100000", 2, "reviewer",
		filepath.Join(state, "reports", "un-reviewer-20261217T100000.md"))
	soh562LedgerRound(t, state, "soh803-foreign", "fo-worker", "20261217T090000", 1, "author",
		"# fix round 1\n\n- [done] delivered\n")
	soh562WriteSidecar(t, state, "reports", "broken-20261217T120000.dispatch.json", "{ not json")
	return state
}

// TestSoh803LedgerFromEqualsLedgerOf covers E1: for every fixture chain
// LedgerFrom(List(...)) and LedgerOf return the same ledger — the identity,
// the header numbers, Open, OpenP3, Fixed and Declined — and fail the same
// way on a report that cannot be read. An empty round list gives the empty
// ledger an absent key gives.
func TestSoh803LedgerFromEqualsLedgerOf(t *testing.T) {
	state := soh803Fixture(t)
	for _, key := range []string{"soh803-answered", "soh803-p3", "soh803-noReview", "soh803-unreadable", "soh803-absent"} {
		want, wantErr := LedgerOf(state, key)
		got, gotErr := LedgerFrom(List(state, key), key)
		if (wantErr == nil) != (gotErr == nil) {
			t.Fatalf("%s: LedgerOf err=%v, LedgerFrom err=%v", key, wantErr, gotErr)
		}
		if wantErr != nil {
			if wantErr.Error() != gotErr.Error() {
				t.Fatalf("%s: errors differ:\nLedgerOf  = %v\nLedgerFrom = %v", key, wantErr, gotErr)
			}
			continue
		}
		if !reflect.DeepEqual(want, got) {
			t.Fatalf("%s: ledgers differ:\nLedgerOf  = %+v\nLedgerFrom = %+v", key, want, got)
		}
	}
	// The answered chain carries what the author report contributes: without
	// it the ledger would keep F1 open and Fixed empty.
	got, err := LedgerFrom(List(state, "soh803-answered"), "soh803-answered")
	if err != nil {
		t.Fatalf("LedgerFrom failed: %v", err)
	}
	if want := []int{1, 9}; !reflect.DeepEqual(got.Fixed, want) {
		t.Fatalf("Fixed = %v, want %v: the answer round's report was not read", got.Fixed, want)
	}
	if want := []int{2, 3}; !reflect.DeepEqual(got.Open, want) {
		t.Fatalf("Open = %v, want %v", got.Open, want)
	}
	if len(got.OpenP3) != 0 {
		t.Fatalf("OpenP3 = %v, want none: this review marks no P3", got.OpenP3)
	}
	// The P3 chain keeps its marked id apart: Open stays empty, so the advisory
	// owes no correction, and OpenP3 carries F1.
	p3, err := LedgerFrom(List(state, "soh803-p3"), "soh803-p3")
	if err != nil {
		t.Fatalf("LedgerFrom(p3) failed: %v", err)
	}
	if len(p3.Open) != 0 || !reflect.DeepEqual(p3.OpenP3, []int{1}) {
		t.Fatalf("p3 ledger Open = %v, OpenP3 = %v, want none and [1]", p3.Open, p3.OpenP3)
	}
	// Zero rounds behave as the absent key: the empty ledger, no error.
	empty, err := LedgerFrom(nil, "soh803-absent")
	if err != nil {
		t.Fatalf("LedgerFrom(nil) failed: %v", err)
	}
	absent, err := LedgerOf(state, "soh803-absent")
	if err != nil {
		t.Fatalf("LedgerOf(absent) failed: %v", err)
	}
	if !reflect.DeepEqual(empty, absent) {
		t.Fatalf("LedgerFrom(nil) = %+v, LedgerOf(absent) = %+v", empty, absent)
	}
}

// TestSoh803LedgerFromReadsOnlyTheTwoReports covers the read shape the
// advisory depends on: handed the rounds, LedgerFrom reads exactly the last
// review's report and the last author round's answer — each once — and no
// dispatch sidecar at all, so the caller's single pass stays the only walk of
// the state dir. The control counts LedgerOf on the same fixture: it reads
// every sidecar of the state dir on top of the two reports.
func TestSoh803LedgerFromReadsOnlyTheTwoReports(t *testing.T) {
	state := soh803Fixture(t)
	rs := List(state, "soh803-answered")
	if len(rs) == 0 {
		t.Fatal("the fixture recorded no rounds")
	}
	old := ReadScratchReport
	var reads []string
	ReadScratchReport = func(path string) ([]byte, error) {
		data, err := old(path)
		reads = append(reads, path)
		return data, err
	}
	t.Cleanup(func() { ReadScratchReport = old })

	if _, err := LedgerFrom(rs, "soh803-answered"); err != nil {
		t.Fatalf("LedgerFrom failed: %v", err)
	}
	want := []string{
		filepath.Join(state, "reports", "ans-reviewer-20261217T100000.md"),
		filepath.Join(state, "reports", "ans-answer-20261217T110000.md"),
	}
	sort.Strings(want)
	got := append([]string(nil), reads...)
	sort.Strings(got)
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("LedgerFrom read %v, want exactly the review and the answer report once each: %v", got, want)
	}
	for _, path := range reads {
		if strings.HasSuffix(path, ".dispatch.json") {
			t.Fatalf("LedgerFrom re-read the dispatch sidecar %s", path)
		}
	}

	// Control: LedgerOf on the same state dir reads the two reports plus every
	// sidecar of both directories, once each.
	reads = nil
	if _, err := LedgerOf(state, "soh803-answered"); err != nil {
		t.Fatalf("LedgerOf failed: %v", err)
	}
	sidecars := 0
	for _, dir := range []string{"briefs", "reports"} {
		entries, err := os.ReadDir(filepath.Join(state, dir))
		if err != nil {
			t.Fatal(err)
		}
		for _, entry := range entries {
			if strings.HasSuffix(entry.Name(), ".dispatch.json") {
				sidecars++
			}
		}
	}
	if sidecars == 0 {
		t.Fatal("the fixture recorded no sidecars")
	}
	counts := map[string]int{}
	for _, path := range reads {
		counts[path]++
	}
	if len(counts) != sidecars+len(want) {
		t.Fatalf("LedgerOf read %d distinct files, want the %d sidecars plus the 2 reports: %v", len(counts), sidecars, reads)
	}
	for path, n := range counts {
		if n != 1 {
			t.Fatalf("%s read %d times by LedgerOf, want once", path, n)
		}
	}
}
