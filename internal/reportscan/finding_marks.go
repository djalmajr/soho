package reportscan

import (
	"regexp"
	"strconv"
	"strings"
)

// FindingMarksResult is the origin and class breakdown of the findings of a
// review report, plus the header's findings without a valid mark, and the
// valid finding numbers in report order.
type FindingMarksResult struct {
	Brief    int
	Impl     int
	Unknown  int
	Classes  map[string]int
	Unmarked int
	Numbers  []int
}

var (
	findingIDRE     = regexp.MustCompile(`\[F([0-9]+)\]`)
	findingOriginRE = regexp.MustCompile(`\[origin: ([^\]]*)\]`)
	findingClassRE  = regexp.MustCompile(`\[class: ([^\]]*)\]`)
	classSlugRE     = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,40}$`)
	// headingFindingRE matches the bare finding number of an ATX heading:
	// up to three spaces of indentation (four is code), one to six #, a
	// space, then F<n> as the first token of the title. The token tail is
	// read separately, because RE2 has no lookahead: F1x is another token
	// and F1.2 is a class variant, not the finding ID F1.
	headingFindingRE     = regexp.MustCompile(`^ {0,3}#{1,6} +F([0-9]+)(.*)$`)
	headingFindingTailRE = regexp.MustCompile(`^([0-9A-Za-z_]|\.[0-9])`)
)

// FindingMarks scans the report outside fenced code blocks and the Ruled out
// section for the finding marks: a line counts only when it carries all three markers in the exact
// form — [F<n>] with n at least 1, [origin: brief|impl|unknown], and
// [class: <slug>] with the slug matching ^[a-z0-9][a-z0-9-]{0,40}$ — in any
// position of the line (heading, table row or list line alike). A heading
// may also carry the number bare: F<n> as the first token of an ATX heading
// (one to six # after up to three spaces, then a space) reads as [F<n>], and
// such a line needs the same origin and class marks. The bracketed form
// decides whenever the line carries one, so a bare number never overrides
// it; a class variant F<n>.<m> and a bare F<n> outside a heading are not the
// finding ID. Each line counts at most once, and the first marker of each
// kind on the line decides.
// A marker with an origin outside the list, a class outside the rule or a
// missing sibling is not the form, and the line does not count. F<n> is the
// finding's number in the report, so a number counts once: a summary and a
// detail that both carry it are one finding, and the first valid line decides.
// Unmarked is the header's finding total minus the counted lines, never
// negative; without a header the total is 0.
func FindingMarks(text string, header *ReviewHeaderResult) FindingMarksResult {
	out := FindingMarksResult{Classes: map[string]int{}}
	total := 0
	if header != nil {
		total = int(header.Findings)
	}
	if text != "" {
		walker := sectionWalker{}
		seen := map[int]bool{}
		for _, raw := range strings.Split(text, "\n") {
			section, content := walker.advance(raw)
			if !content || section == sectionRuledOut {
				continue
			}
			countFindingLine(raw, seen, &out)
		}
	}
	out.Unmarked = total - (out.Brief + out.Impl + out.Unknown)
	if out.Unmarked < 0 {
		out.Unmarked = 0
	}
	return out
}

// countFindingLine counts the line only when all three markers are valid;
// the first marker of each kind on the line decides. The form is exact:
// the markers are matched case-sensitively and the class slug against its
// rule, so an origin outside the list, a class outside the rule or a
// missing sibling makes the whole line not count. The number comes from the
// bracketed [F<n>] when the line carries one, and otherwise from a bare
// F<n> that is the first token of an ATX heading.
func countFindingLine(line string, seen map[int]bool, out *FindingMarksResult) {
	n, ok := findingLineNumber(line)
	if !ok || seen[n] {
		return
	}
	originMatch := findingOriginRE.FindStringSubmatch(line)
	classMatch := findingClassRE.FindStringSubmatch(line)
	if originMatch == nil || classMatch == nil || !classSlugRE.MatchString(classMatch[1]) {
		return
	}
	switch originMatch[1] {
	case "brief":
		out.Brief++
	case "impl":
		out.Impl++
	case "unknown":
		out.Unknown++
	default:
		return
	}
	seen[n] = true
	out.Classes[classMatch[1]]++
	out.Numbers = append(out.Numbers, n)
}

// findingLineNumber reads the finding number of the line: the bracketed
// [F<n>] when the line carries one, and otherwise the bare F<n> of an ATX
// heading. A number outside 1 and upward, a token that runs on (F1x) and a
// class variant (F1.2) are not a finding number, and false then.
func findingLineNumber(line string) (int, bool) {
	if id := findingIDRE.FindStringSubmatch(line); id != nil {
		n, err := strconv.Atoi(id[1])
		if err != nil || n < 1 {
			return 0, false
		}
		return n, true
	}
	m := headingFindingRE.FindStringSubmatch(line)
	if m == nil || headingFindingTailRE.MatchString(m[2]) {
		return 0, false
	}
	n, err := strconv.Atoi(m[1])
	if err != nil || n < 1 {
		return 0, false
	}
	return n, true
}
