package reportscan

import (
	"regexp"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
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

// FindingLine is one counted finding line of a review report: the finding
// number and the line its number and marks were read from, with the HTML
// comment spans of that line masked out.
type FindingLine struct {
	Number int
	Line   string
}

var (
	findingIDRE     = regexp.MustCompile(`\[F([0-9]+)\]`)
	findingOriginRE = regexp.MustCompile(`\[origin: ([^\]]*)\]`)
	findingClassRE  = regexp.MustCompile(`\[class: ([^\]]*)\]`)
	classSlugRE     = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,40}$`)
	// headingFindingRE matches the bare finding number of an ATX heading:
	// up to three spaces of indentation (four is code), one to six #, then
	// a space or a tab, then F<n> as the first token of the title, and the
	// rest of the line. The number is a token of its own: what follows it
	// must be a Unicode space (tokenBoundary, the end of the line included)
	// or nothing, so F1x is another token, F1.2 a class variant and F1!,
	// F1.foo, F1é, F1\u200b and F1/F2 are not the finding ID F1. RE2 has no
	// lookahead and its \s is ASCII-only, so the boundary is checked in Go
	// on the captured rest.
	headingFindingRE = regexp.MustCompile(`^ {0,3}#{1,6}[ \t]+F([0-9]+)(.*)$`)
)

// FindingMarks scans the report outside fenced code blocks, HTML comments
// and the Ruled out section for the finding marks: a line counts only when
// it carries all three markers in the exact
// form — [F<n>] with n at least 1, [origin: brief|impl|unknown], and
// [class: <slug>] with the slug matching ^[a-z0-9][a-z0-9-]{0,40}$ — in any
// position of the line (heading, table row or list line alike). A heading
// may also carry the number bare: F<n> as the first token of an ATX heading
// (one to six # after up to three spaces, then a space or a tab) reads as
// [F<n>], and such a line needs the same origin and class marks. The
// bracketed form decides whenever the line carries one, so a bare number
// never overrides it; a class variant F<n>.<m> and a bare F<n> outside a
// heading are not the finding ID. Each line counts at most once, and the
// first marker of each kind on the line decides.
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
	for _, fl := range FindingLines(text) {
		originMatch := findingOriginRE.FindStringSubmatch(fl.Line)
		classMatch := findingClassRE.FindStringSubmatch(fl.Line)
		switch originMatch[1] {
		case "brief":
			out.Brief++
		case "impl":
			out.Impl++
		case "unknown":
			out.Unknown++
		}
		out.Classes[classMatch[1]]++
		out.Numbers = append(out.Numbers, fl.Number)
	}
	out.Unmarked = total - (out.Brief + out.Impl + out.Unknown)
	if out.Unmarked < 0 {
		out.Unmarked = 0
	}
	return out
}

// FindingLines is the one finding recognizer of the report: it returns the
// lines FindingMarks counts, in report order and each number once from its
// first valid line — outside fenced code blocks, HTML comments and the
// Ruled out section, a line counts only when its number and its three
// marks are valid (countedFindingLine). Consumers that read the finding
// lines themselves (the rounds ledger's priority read) use this instead of
// a second regex, so every consumer recognizes the same findings. A comment
// hides only its own span: the visible text before and after it on the same
// line is read, and a line whose whole text a comment carries is skipped.
func FindingLines(text string) []FindingLine {
	out := []FindingLine{}
	if text == "" {
		return out
	}
	walker := newSectionWalker(text)
	seen := map[int]bool{}
	for _, raw := range strings.Split(text, "\n") {
		section, content := walker.advance(raw)
		// The walker skips fenced code lines (content false) and the Ruled
		// out section; scanLine is the line with every comment span masked,
		// empty when a comment carries its whole text.
		if !content || section == sectionRuledOut || walker.scanLine == "" {
			continue
		}
		n, ok := countedFindingLine(walker.scanLine)
		if !ok || seen[n] {
			continue
		}
		seen[n] = true
		out = append(out, FindingLine{Number: n, Line: walker.scanLine})
	}
	return out
}

// countedFindingLine counts the line only when all three markers are valid;
// the first marker of each kind on the line decides. The form is exact:
// the markers are matched case-sensitively and the class slug against its
// rule, so an origin outside the list, a class outside the rule or a
// missing sibling makes the whole line not count. The number comes from the
// bracketed [F<n>] when the line carries one, and otherwise from a bare
// F<n> that is the first token of an ATX heading.
func countedFindingLine(line string) (int, bool) {
	n, ok := findingLineNumber(line)
	if !ok {
		return 0, false
	}
	originMatch := findingOriginRE.FindStringSubmatch(line)
	classMatch := findingClassRE.FindStringSubmatch(line)
	if originMatch == nil || classMatch == nil || !classSlugRE.MatchString(classMatch[1]) {
		return 0, false
	}
	switch originMatch[1] {
	case "brief", "impl", "unknown":
		return n, true
	default:
		return 0, false
	}
}

// findingLineNumber reads the finding number of the line: the bracketed
// [F<n>] when the line carries one, and otherwise the bare F<n> of an ATX
// heading. A number outside 1 and upward, a token that runs on (F1x, F1!,
// F1.foo, F1é, F1\u200b, F1/F2) and a class variant (F1.2) are not a finding
// number, and false then.
func findingLineNumber(line string) (int, bool) {
	if id := findingIDRE.FindStringSubmatch(line); id != nil {
		n, err := strconv.Atoi(id[1])
		if err != nil || n < 1 {
			return 0, false
		}
		return n, true
	}
	m := headingFindingRE.FindStringSubmatch(line)
	if m == nil || !tokenBoundary(m[2]) {
		return 0, false
	}
	n, err := strconv.Atoi(m[1])
	if err != nil || n < 1 {
		return 0, false
	}
	return n, true
}

// tokenBoundary reports whether the text that follows a bare F<n> starts a
// new token: the end of the line, or a rune unicode.IsSpace accepts — the
// ASCII space, the vertical tab, the NEL, the NBSP and the Unicode spaces
// (U+2003 and the rest) alike. A letter, a digit, punctuation, a mark and
// the zero-width space are not spaces, so F1!, F1.foo, F1é, F1\u200b and
// F1/F2 stay one token and never read as the finding ID F1.
func tokenBoundary(rest string) bool {
	if rest == "" {
		return true
	}
	r, _ := utf8.DecodeRuneInString(rest)
	return unicode.IsSpace(r)
}
