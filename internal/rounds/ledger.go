package rounds

// The pending-findings ledger of one slice (SOH-562 stage b, decision 1):
// from the slice's rounds (List above), the open P0–P2 findings of the
// slice's last review round. The review header of that round gives the
// P0–P2 counts, the findings total and the verdict; the open ids are the
// review's marked finding ids — the numbers reportscan.FindingMarks reads,
// in report order — minus the ids the next author round answers fixed in
// ## Review responses. A declined answer does not subtract (decision 2):
// declined ids are listed apart in Declined and stay open until the
// orchestrator records the acceptance (stage d decides the acceptance
// record). The ledger reads only: no guard, refusal, warning or CLI output
// (decision 3). A slice without a review round has an empty ledger; a
// report the ledger cannot read is an error value, never a panic. The
// parsing is the existing reportscan one, reused unchanged (decision 4).

import (
	"fmt"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/reportscan"
)

// Ledger is the pending-findings ledger of one slice: what the slice's last
// review found, what the next author round has answered, and what stays
// open. The answers come from the last author round after that review — a
// later report covers the earlier ones of the same task (the task report
// history rule), so an amendment chain answers through its last report.
type Ledger struct {
	// SliceKey is the slice the ledger describes.
	SliceKey string
	// ReviewRound and ReviewReport are the round number and the report path
	// of the slice's last review round; both stay zero and empty when the
	// slice has no review round.
	ReviewRound  int
	ReviewReport string
	// Findings, P0, P1, P2 and Verdict are the review header's numbers: the
	// findings total, the P0–P2 counts and the pass/fail verdict. They stay
	// zero and empty when the review report carries no header; the marked
	// ids still list in Open.
	Findings int
	P0       int
	P1       int
	P2       int
	Verdict  string
	// Open lists the review's marked finding ids still open, in review
	// report order: the marked ids minus the ids the next author round
	// answers fixed. A declined id stays open (decision 2).
	Open []int
	// Declined and Fixed list the answer section's ids in answer order: the
	// ids answered declined — still open, listed apart — and the ids
	// answered fixed, which Open subtracts.
	Declined []int
	Fixed    []int
}

// LedgerOf builds the pending-findings ledger of one slice from the state
// dir: it lists the slice's rounds, reads the last review round's report
// and the last author round's report after it, and matches the two with
// reportscan. A slice without a review round has an empty ledger and no
// error; a round that records no report path and any read failure are
// error values, never a panic.
func LedgerOf(stateDir, sliceKey string) (Ledger, error) {
	out := Ledger{SliceKey: sliceKey, Open: []int{}, Declined: []int{}, Fixed: []int{}}
	rs := List(stateDir, sliceKey)
	reviewed := -1
	for i, rec := range rs {
		if rec.RoleKind == "reviewer" {
			reviewed = i
		}
	}
	if reviewed < 0 {
		return out, nil
	}
	rev := rs[reviewed]
	out.ReviewRound = rev.Round
	out.ReviewReport = rev.Report
	text, err := readLedgerReport(rev, sliceKey)
	if err != nil {
		return Ledger{}, err
	}
	header := reportscan.ReviewHeader(text)
	marks := reportscan.FindingMarks(text, header)
	if header != nil {
		out.Findings = int(header.Findings)
		out.P0 = int(header.Severity["P0"])
		out.P1 = int(header.Severity["P1"])
		out.P2 = int(header.Severity["P2"])
		out.Verdict = header.Verdict
	}
	answered := -1
	for i := reviewed + 1; i < len(rs); i++ {
		if rs[i].RoleKind == "author" {
			answered = i
		}
	}
	if answered >= 0 {
		atext, err := readLedgerReport(rs[answered], sliceKey)
		if err != nil {
			return Ledger{}, err
		}
		responses := reportscan.ReviewResponses(atext)
		out.Fixed = responses.Fixed
		out.Declined = responses.Declined
	}
	fixed := make(map[int]bool, len(out.Fixed))
	for _, n := range out.Fixed {
		fixed[n] = true
	}
	for _, n := range marks.Numbers {
		if !fixed[n] {
			out.Open = append(out.Open, n)
		}
	}
	return out, nil
}

// readLedgerReport reads one round's report through the confined scratch
// read the sidecars use, decoded the way wait decodes a review: a round
// that records no report path and any read failure are errors (decision 3).
func readLedgerReport(rec Round, sliceKey string) (string, error) {
	if rec.Report == "" {
		return "", fmt.Errorf("round %d of slice %q records no report path", rec.Round, sliceKey)
	}
	data, err := core.ReadScratchReport(rec.Report)
	if err != nil {
		return "", fmt.Errorf("the report of round %d of slice %q cannot be read: %w", rec.Round, sliceKey, err)
	}
	return platform.DecodeText(data), nil
}
