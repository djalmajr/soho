package reportscan

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"unicode"
)

// Class variant evidence (SOH-534): a fix report cites, per variant the brief
// listed under ## Class variants, the named test case that proves it. This
// file reads that evidence and compares it with the expected variants of one
// finding. It never executes a name and never opens a file: the section is
// untrusted text.

// classVariantEvidenceLimit is the inventory bound: at most 64 attempted
// entries are read, valid or malformed. A further list line only sets
// Truncated, because an omitted line may duplicate an ID already read.
const classVariantEvidenceLimit = 64

// classVariantEvidenceTitle is the level-two heading that opens the section,
// compared case-insensitively and without its optional closing hashes.
const classVariantEvidenceTitle = "Class variant evidence"

// classVariantEvidenceEntryRE is the only valid entry form:
// "- F<n>.<m>: `<TestName/subtest>`". The numbers are validated after the
// match (positive and canonical), and the test name must be nonblank.
var classVariantEvidenceEntryRE = regexp.MustCompile("^- F([0-9]+)\\.([0-9]+):[ \\t]+`([^`]+)`[ \\t]*$")

// ClassVariantID identifies one variant of one finding: F<n>.<m>, the
// canonical spelling the brief's ## Class variants section uses.
type ClassVariantID struct {
	Finding int
	Variant int
}

// String returns the canonical identifier: F<n>.<m>.
func (id ClassVariantID) String() string {
	return fmt.Sprintf("F%d.%d", id.Finding, id.Variant)
}

// ClassVariantEntry is one valid evidence entry: the variant it cites, the
// named test case, and the 1-based line of the entry in the report.
type ClassVariantEntry struct {
	ID   ClassVariantID
	Test string
	Line int
}

// ClassVariantEvidenceResult is the parsed ## Class variant evidence section
// of a report.
type ClassVariantEvidenceResult struct {
	// Found reports a Class variant evidence heading outside fences and
	// comments, even when the section is empty.
	Found bool
	// Entries are every valid entry in report order, a repeated ID included:
	// the repeat is listed in Duplicates and Coverage refuses the ID.
	Entries []ClassVariantEntry
	// Malformed are the 1-based lines of list lines that are not the entry
	// form, within the inventory bound.
	Malformed []int
	// Duplicates are the 1-based lines of valid entries whose ID was already
	// cited by an earlier line.
	Duplicates []int
	// Truncated reports more than classVariantEvidenceLimit attempted
	// entries: the inventory is incomplete and cannot prove coverage.
	Truncated bool
}

// ClassVariantEvidence parses the report's ## Class variant evidence section,
// a level-two heading titled exactly ClassVariantEvidenceTitle
// case-insensitively (optional closing hashes allowed), outside fenced code
// blocks and HTML comments. An active fence or comment is handled before
// either opener, so a marker inside one excluded context never activates the
// other, and every comment transition of a line is tracked, not only the
// first: a close may be followed by another opener on the same line. A
// heading, an entry or a comment opener indented by four or more columns (a
// tab counts to the next stop) is Markdown indented code and is ignored, while
// a closing marker of an already-active comment may be indented. The section
// ends at the next level-one or level-two heading; deeper headings stay inside
// it and are not entries. A
// line is an attempted entry when it is a Markdown list line (bullet, ordered
// item or table row, the table separator row excepted): the exact form
// "- F<n>.<m>: `<test>`" is valid with positive canonical numbers (no zero, no
// leading zero) and a nonblank test name without whitespace (a named test case,
// not a command line); any other list line is malformed. At most
// classVariantEvidenceLimit attempted entries are read. A missing section is
// no evidence, and the scan is bounded and side-effect free.
func ClassVariantEvidence(text string) ClassVariantEvidenceResult {
	out := ClassVariantEvidenceResult{Entries: []ClassVariantEntry{}, Malformed: []int{}, Duplicates: []int{}}
	inFence, fenceChar, fenceLen := false, byte(0), 0
	inComment := false
	inSection := false
	seen := map[ClassVariantID]bool{}
	attempts := 0
	for index, raw := range strings.Split(text, "\n") {
		line := strings.TrimSuffix(raw, "\r")
		if inFence {
			if close := fenceClose.FindStringSubmatch(line); close != nil && close[1][0] == fenceChar && len(close[1]) >= fenceLen {
				inFence = false
			}
			continue
		}
		if inComment {
			inComment = advanceHTMLComment(line, true)
			continue
		}
		if open := fenceOpen.FindStringSubmatch(line); open != nil {
			inFence, fenceChar, fenceLen = true, open[1][0], len(open[1])
			continue
		}
		if indentedCode(line) {
			continue
		}
		inComment = advanceHTMLComment(line, false)
		if inComment {
			continue
		}
		trim := strings.TrimSpace(line)
		if heading := limitHeadingRE.FindStringSubmatch(line); heading != nil {
			switch len(heading[1]) {
			case 1:
				inSection = false
			case 2:
				inSection = lowerASCII(strings.TrimSpace(heading[2])) == lowerASCII(classVariantEvidenceTitle)
				if inSection {
					out.Found = true
				}
			}
			continue
		}
		if !inSection || layerIsStructuralRow(trim) || !layerIsListLine(trim) {
			continue
		}
		if attempts >= classVariantEvidenceLimit {
			out.Truncated = true
			continue
		}
		attempts++
		entry, ok := parseClassVariantEvidenceEntry(trim, index+1)
		if !ok {
			out.Malformed = append(out.Malformed, index+1)
			continue
		}
		if seen[entry.ID] {
			out.Duplicates = append(out.Duplicates, index+1)
		} else {
			seen[entry.ID] = true
		}
		out.Entries = append(out.Entries, entry)
	}
	return out
}

// indentedCode reports whether line starts as a Markdown indented code block:
// four or more columns of leading whitespace, a tab advancing to the next
// multiple of four, so a leading tab or a tab after one to three spaces is
// code too. Such a line is an example for this grammar: never a heading, an
// entry or a comment opener.
func indentedCode(line string) bool {
	column := 0
	for _, r := range line {
		switch r {
		case ' ':
			column++
		case '\t':
			return true
		default:
			return column >= 4
		}
	}
	return column >= 4
}

// advanceHTMLComment scans line for HTML comment markers, starting from the
// given state, and returns the state at the end of the line. Every transition
// is followed, so a closing marker may be followed by another opener on the
// same line. A closer inside an active comment is found anywhere, indentation
// included; an opener outside one is markup only when the caller has ruled out
// indented code.
func advanceHTMLComment(line string, inComment bool) bool {
	rest := line
	for {
		if inComment {
			end := strings.Index(rest, "-->")
			if end < 0 {
				return true
			}
			inComment = false
			rest = rest[end+3:]
			continue
		}
		at := strings.Index(rest, "<!--")
		if at < 0 {
			return false
		}
		inComment = true
		rest = rest[at+4:]
	}
}

// parseClassVariantEvidenceEntry validates one list line against the entry
// grammar.
func parseClassVariantEvidenceEntry(trim string, line int) (ClassVariantEntry, bool) {
	m := classVariantEvidenceEntryRE.FindStringSubmatch(trim)
	if m == nil || !classVariantPositive(m[1]) || !classVariantPositive(m[2]) {
		return ClassVariantEntry{}, false
	}
	finding, findingErr := strconv.Atoi(m[1])
	variant, variantErr := strconv.Atoi(m[2])
	if findingErr != nil || variantErr != nil || !classVariantTestName(m[3]) {
		return ClassVariantEntry{}, false
	}
	return ClassVariantEntry{ID: ClassVariantID{Finding: finding, Variant: variant}, Test: m[3], Line: line}, true
}

// classVariantPositive accepts the canonical spelling of a positive decimal:
// at least one digit and no leading zero, so F0.1 is never an ID and F01.1
// cannot name the same variant as F1.1.
func classVariantPositive(digits string) bool {
	return digits != "" && digits[0] != '0'
}

// classVariantTestName accepts a named test case: nonblank, without leading
// or trailing space, and without whitespace inside, which a Go test name never
// keeps (subtest spaces are reported as underscores). A command line is
// therefore not a test name. The name stays a literal: nothing runs it.
func classVariantTestName(name string) bool {
	if name == "" || name != strings.TrimSpace(name) {
		return false
	}
	return strings.IndexFunc(name, unicode.IsSpace) < 0
}

// ClassVariantCoverageState is the coverage outcome for one finding.
type ClassVariantCoverageState uint8

const (
	// ClassVariantsNotRequired: the finding has no expected variant IDs, so
	// nothing is proved or missing. It is distinct from complete coverage.
	ClassVariantsNotRequired ClassVariantCoverageState = iota
	// ClassVariantsIncomplete: at least one expected variant is missing,
	// ambiguous or not distinct, or the inventory was truncated.
	ClassVariantsIncomplete
	// ClassVariantsComplete: every expected variant has a uniquely cited,
	// distinct test name, so a later fixed claim is permitted.
	ClassVariantsComplete
)

// ClassVariantCoverage compares the parsed evidence with the expected variant
// IDs of one finding.
type ClassVariantCoverage struct {
	State    ClassVariantCoverageState
	Finding  int
	Expected int
	Covered  int
	// Missing are the expected IDs with no evidence, in expected order.
	Missing []ClassVariantID
	// Ambiguous are the expected IDs cited by more than one entry.
	Ambiguous []ClassVariantID
	// Repeated are the expected IDs whose test name another expected variant
	// cites too: a single repeated name cannot establish distinct variants.
	Repeated []ClassVariantID
	// Truncated mirrors the inventory bound: an omitted line may duplicate an
	// earlier ID, so complete coverage cannot be proved.
	Truncated bool
}

// Coverage compares the evidence with expected variant IDs of the given
// finding. IDs of another finding and repeated expected IDs are ignored, and
// only the supplied expected IDs are matched: an unexpected ID in the evidence
// fills nothing, and evidence of another finding neither helps nor hurts. An
// ID is covered only when exactly one entry cites it and no other expected
// variant cites the same test name; distinct subtest names under one test
// function are distinct. A truncated inventory is never complete. With no
// expected IDs the state is ClassVariantsNotRequired, not complete.
func (r ClassVariantEvidenceResult) Coverage(finding int, expected []ClassVariantID) ClassVariantCoverage {
	out := ClassVariantCoverage{
		Finding:   finding,
		Missing:   []ClassVariantID{},
		Ambiguous: []ClassVariantID{},
		Repeated:  []ClassVariantID{},
		Truncated: r.Truncated,
	}
	ids := []ClassVariantID{}
	wanted := map[ClassVariantID]bool{}
	for _, id := range expected {
		if id.Finding != finding || wanted[id] {
			continue
		}
		wanted[id] = true
		ids = append(ids, id)
	}
	out.Expected = len(ids)
	if len(ids) == 0 {
		out.State = ClassVariantsNotRequired
		return out
	}
	occurrences := map[ClassVariantID][]ClassVariantEntry{}
	for _, entry := range r.Entries {
		occurrences[entry.ID] = append(occurrences[entry.ID], entry)
	}
	cited := map[ClassVariantID]string{}
	for _, id := range ids {
		switch entries := occurrences[id]; {
		case len(entries) == 0:
			out.Missing = append(out.Missing, id)
		case len(entries) > 1:
			out.Ambiguous = append(out.Ambiguous, id)
		default:
			cited[id] = entries[0].Test
		}
	}
	nameCount := map[string]int{}
	for _, name := range cited {
		nameCount[name]++
	}
	for _, id := range ids {
		name, ok := cited[id]
		if !ok {
			continue
		}
		if nameCount[name] > 1 {
			out.Repeated = append(out.Repeated, id)
			continue
		}
		out.Covered++
	}
	if out.Truncated || out.Covered != out.Expected {
		out.State = ClassVariantsIncomplete
	} else {
		out.State = ClassVariantsComplete
	}
	return out
}
