package rounds

// The pending-findings ledger of one slice (SOH-562 stage b, decision 1):
// from the slice's rounds (List above), the open P0–P2 findings of the
// slice's last review round. The review header of that round gives the
// P0–P2 counts, the findings total and the verdict; the open ids are the
// review's marked P0–P2 finding ids — the numbers reportscan.FindingMarks
// reads, in report order — minus the ids the next author round answers
// fixed in ## Review responses. The review's P3 ids list apart in OpenP3
// on the same subtraction, so a P0–P2 guard over Open is not refused by a
// P3 alone while the P3 ids are not lost. A finding's priority is the
// P0–P3 token of the first valid report line that carries its [F<n>] — the
// lines the scan reads carry the same section bounds as
// reportscan.FindingMarks: outside fenced code blocks, HTML comments and
// ## Ruled out — and an id whose priority cannot be read stays in Open,
// conservative. A declined answer does not subtract (decision 2): declined
// ids are listed apart in Declined and stay open until the orchestrator
// records the acceptance (stage d decides the acceptance record). The ledger
// reads only: no guard, refusal, warning or CLI output (decision 3). A slice
// without a review round has an empty ledger; a report the ledger cannot
// read is an error value, never a panic. The finding recognition is the
// shared reportscan one (reportscan.FindingLines, the lines
// reportscan.FindingMarks counts); only the priority read lives in this
// file.

import (
	"fmt"
	"regexp"
	"strconv"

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
	// Open lists the review's marked finding ids of priority P0–P2 still
	// open, in review report order: the marked ids of those priorities
	// minus the ids the next author round answers fixed. An id whose
	// priority cannot be read stays here (conservative). A declined id
	// stays open (decision 2).
	Open []int
	// OpenP3 lists the review's marked P3 finding ids still open, in
	// review report order, apart from Open: the P3 ids minus the ids the
	// next author round answers fixed. A declined P3 id stays here too.
	OpenP3 []int
	// Declined and Fixed list the answer section's ids in answer order: the
	// ids answered declined — still open, listed apart — and the ids
	// answered fixed, which Open subtracts.
	Declined []int
	Fixed    []int
}

// LedgerOf builds the pending-findings ledger of one slice from the state
// dir: it lists the slice's rounds, reads the last review round's report
// and the last author round's report after it, and matches the two with
// reportscan, reading each finding's priority from its own report line so
// Open carries the P0–P2 ids and OpenP3 the P3 ones. A slice without a
// review round has an empty ledger and no error; a round that records no
// report path and any read failure are error values, never a panic. It is
// LedgerFrom over the rounds List reads (SOH-803): a caller that already
// read the rounds — the spawn advisory's single pass — calls LedgerFrom and
// pays no second walk of the state dir.
func LedgerOf(stateDir, sliceKey string) (Ledger, error) {
	return LedgerFrom(List(stateDir, sliceKey), sliceKey)
}

// LedgerFrom builds the same ledger as LedgerOf from rounds the caller
// already read, in the order List returns them: the last review round's
// report and the last author round's report after it are the only files read
// here, so a caller holding the rounds — the spawn advisory, which indexes
// every sidecar of the state dir once — costs one read per round's two
// reports instead of a fresh walk per slice (SOH-803). The rounds keep their
// recorded order and the same fields List fills, so the result is identical
// to LedgerOf's for the same slice; an empty or key-less round list gives an
// empty ledger and no error.
func LedgerFrom(rs []Round, sliceKey string) (Ledger, error) {
	out := Ledger{SliceKey: sliceKey, Open: []int{}, OpenP3: []int{}, Declined: []int{}, Fixed: []int{}}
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
	priorities := ledgerFindingPriorities(text)
	for _, n := range marks.Numbers {
		if fixed[n] {
			continue
		}
		if priority, ok := priorities[n]; ok && priority == 3 {
			out.OpenP3 = append(out.OpenP3, n)
			continue
		}
		out.Open = append(out.Open, n)
	}
	return out, nil
}

// The finding scan of ledger.go reads each marked finding's priority from
// its own report line. The lines it reads are the shared recognizer's —
// reportscan.FindingLines returns exactly the lines reportscan.FindingMarks
// counts (outside fenced code blocks, HTML comments and the ## Ruled out
// section, valid number and marks, each id once from its first valid line)
// — so the ledger and every other consumer recognize the same findings;
// only the priority read lives here.
var (
	// ledgerPriorityRE reads a finding line's priority: a standalone P0–P3
	// token, a non-alphanumeric character or the line edge on both sides.
	ledgerPriorityRE = regexp.MustCompile(`(^|[^A-Za-z0-9])P([0-3])($|[^A-Za-z0-9])`)
)

// ledgerFindingPriorities returns the priority of the first valid finding
// line of every marked id, from the lines reportscan.FindingLines counts:
// 0–3 for the P0–P3 token the line carries and -1 when the line carries no
// readable one.
func ledgerFindingPriorities(text string) map[int]int {
	priorities := map[int]int{}
	for _, fl := range reportscan.FindingLines(text) {
		priority := -1
		if m := ledgerPriorityRE.FindStringSubmatch(fl.Line); m != nil {
			priority, _ = strconv.Atoi(m[2])
		}
		priorities[fl.Number] = priority
	}
	return priorities
}

// readLedgerReport reads one round's report through the confined scratch
// read the sidecars use, decoded the way wait decodes a review: a round
// that records no report path and any read failure are errors (decision 3).
// The read goes through the package's seam so a read-count proof can count
// it without changing what production reads.
func readLedgerReport(rec Round, sliceKey string) (string, error) {
	if rec.Report == "" {
		return "", fmt.Errorf("round %d of slice %q records no report path", rec.Round, sliceKey)
	}
	data, err := ReadScratchReport(rec.Report)
	if err != nil {
		return "", fmt.Errorf("the report of round %d of slice %q cannot be read: %w", rec.Round, sliceKey, err)
	}
	return platform.DecodeText(data), nil
}
