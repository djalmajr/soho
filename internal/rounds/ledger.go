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
// reportscan.FindingMarks: outside fenced code blocks and ## Ruled out —
// and an id whose priority cannot be read stays in Open, conservative. A
// declined answer does not subtract (decision 2): declined ids are listed
// apart in Declined and stay open until the orchestrator records the
// acceptance (stage d decides the acceptance record). The ledger reads
// only: no guard, refusal, warning or CLI output (decision 3). A slice
// without a review round has an empty ledger; a report the ledger cannot
// read is an error value, never a panic. The parsing is the existing
// reportscan one, reused unchanged (decision 4); the priority scan lives
// in this file for the same reason.

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"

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
// report path and any read failure are error values, never a panic.
func LedgerOf(stateDir, sliceKey string) (Ledger, error) {
	out := Ledger{SliceKey: sliceKey, Open: []int{}, OpenP3: []int{}, Declined: []int{}, Fixed: []int{}}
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
// its own report line: decision 4 of the correction brief keeps
// internal/reportscan unchanged, so the scan lives here and mirrors the
// lines reportscan.FindingMarks reads — outside fenced code blocks and
// outside the ## Ruled out section — and the line validity its
// countFindingLine applies.
var (
	ledgerFindingIDRE     = regexp.MustCompile(`\[F([0-9]+)\]`)
	ledgerFindingOriginRE = regexp.MustCompile(`\[origin: ([^\]]*)\]`)
	ledgerFindingClassRE  = regexp.MustCompile(`\[class: ([^\]]*)\]`)
	ledgerClassSlugRE     = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,40}$`)
	// ledgerPriorityRE reads a finding line's priority: a standalone P0–P3
	// token, a non-alphanumeric character or the line edge on both sides.
	ledgerPriorityRE = regexp.MustCompile(`(^|[^A-Za-z0-9])P([0-3])($|[^A-Za-z0-9])`)
	// The section bounds mirror the reportscan walker's: the fence,
	// heading and list-item patterns are the ones sectionWalker applies.
	ledgerFenceOpen  = regexp.MustCompile("^ {0,3}(`{3,}|~{3,})")
	ledgerFenceClose = regexp.MustCompile("^ {0,3}(`{3,}|~{3,})[ \\t\\r]*$")
	ledgerHeadingRE  = regexp.MustCompile("^ {0,3}(#{1,2})(?:[ \\t]+(.*?))?(?:[ \\t]+#+)?[ \\t]*$")
	ledgerListItemRE = regexp.MustCompile("^(?:[-*+][ \\t]+|[0-9]+[.)][ \\t]+)")
)

// ledgerWalker mirrors the reportscan section walker for the finding scan:
// advance reports whether the line is content (not inside a fenced code
// block) and whether the ## Ruled out section is active after it, the two
// states reportscan.FindingMarks excludes. HTML comments and tight list
// items follow the walker's rules, including its section resets.
type ledgerWalker struct {
	inFence    bool
	fenceChar  byte
	fenceLen   int
	inComment  bool
	inListItem bool
	ruledOut   bool
}

// advance mirrors sectionWalker.advance in the same order — comment, fence,
// blank line, heading, list item — so the scan sees exactly the lines
// reportscan.FindingMarks counts.
func (w *ledgerWalker) advance(raw string) (content, ruledOut bool) {
	if w.inComment {
		if strings.Contains(raw, "-->") {
			w.inComment = false
		}
		return true, w.ruledOut
	}
	if open := ledgerFenceOpen.FindStringSubmatch(raw); !w.inFence && open != nil {
		w.inFence, w.fenceChar, w.fenceLen = true, open[1][0], len(open[1])
		return false, w.ruledOut
	}
	if w.inFence {
		if close := ledgerFenceClose.FindStringSubmatch(raw); close != nil && close[1][0] == w.fenceChar && len(close[1]) >= w.fenceLen {
			w.inFence = false
		}
		return false, w.ruledOut
	}
	if at := strings.Index(raw, "<!--"); at >= 0 && !strings.Contains(raw[at+4:], "-->") {
		w.inComment = true
	}
	line := strings.TrimRight(raw, "\r")
	if strings.TrimSpace(line) == "" {
		w.inListItem = false
		return true, w.ruledOut
	}
	indent := len(line) - len(strings.TrimLeft(line, " "))
	m := ledgerHeadingRE.FindStringSubmatch(line)
	// A heading indented two or more spaces as a tight list continuation
	// belongs to the item, not a section boundary.
	if w.inListItem && indent >= 2 && m != nil {
		return true, w.ruledOut
	}
	if ledgerListItemRE.MatchString(line) {
		w.inListItem = true
	} else if indent < 2 {
		w.inListItem = false
	}
	if m == nil {
		return true, w.ruledOut
	}
	if len(m[1]) == 2 {
		switch ledgerLowerASCII(strings.TrimSpace(m[2])) {
		case "follow-ups", "follow ups", "followups":
			w.ruledOut = false
			return false, w.ruledOut
		case "ruled out":
			w.ruledOut = true
			return false, w.ruledOut
		}
	}
	if len(m[1]) <= 2 {
		w.ruledOut = false
		w.inListItem = false
	}
	return true, w.ruledOut
}

// ledgerLowerASCII mirrors the reportscan lowerASCII for the section titles.
func ledgerLowerASCII(value string) string {
	bytes := []byte(value)
	for i, b := range bytes {
		if b >= 'A' && b <= 'Z' {
			bytes[i] = b + ('a' - 'A')
		}
	}
	return string(bytes)
}

// ledgerFindingPriorities scans the review report outside fenced code
// blocks and the ## Ruled out section — the same lines
// reportscan.FindingMarks scans — and returns the priority of the first
// valid finding line of every marked id: 0–3 for the P0–P3 token the line
// carries and -1 when the line carries no readable one. A line is valid
// exactly when reportscan's countFindingLine counts it — [F<n>] with n at
// least 1, [origin: brief|impl|unknown] and [class: <slug>] all present and
// well formed — and each id counts once, from its first valid line.
func ledgerFindingPriorities(text string) map[int]int {
	priorities := map[int]int{}
	if text == "" {
		return priorities
	}
	walker := ledgerWalker{}
	seen := map[int]bool{}
	for _, raw := range strings.Split(text, "\n") {
		content, ruledOut := walker.advance(raw)
		if !content || ruledOut {
			continue
		}
		id := ledgerFindingIDRE.FindStringSubmatch(raw)
		if id == nil {
			continue
		}
		n, err := strconv.Atoi(id[1])
		if err != nil || n < 1 || seen[n] {
			continue
		}
		origin := ledgerFindingOriginRE.FindStringSubmatch(raw)
		class := ledgerFindingClassRE.FindStringSubmatch(raw)
		if origin == nil || class == nil || !ledgerClassSlugRE.MatchString(class[1]) {
			continue
		}
		switch origin[1] {
		case "brief", "impl", "unknown":
		default:
			continue
		}
		seen[n] = true
		priority := -1
		if m := ledgerPriorityRE.FindStringSubmatch(raw); m != nil {
			priority, _ = strconv.Atoi(m[2])
		}
		priorities[n] = priority
	}
	return priorities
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
