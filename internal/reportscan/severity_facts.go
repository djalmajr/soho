package reportscan

import (
	"regexp"
	"strconv"
	"strings"
)

// Severity facts of a review finding (SOH-922).
//
// A reviewer states, on one line inside each finding's text after the line
// that opens it, how the defect is reached, what it costs and whether it is
// new: `Facts: reach=<v>; impact=<v>; baseline=<v>`, with the three keys in
// any order and `;` or `,` between them. The closed values are lower case:
// reach is normal, unusual-config, hostile-input, test-only or unknown;
// impact is data-lost, wrong-result, false-message, security, resource-leak,
// gate-broken, missing-test or none; baseline is new, regression or same.
// A missing, repeated or otherwise-valued key, an upper-case value or a
// `Facts:` with no value makes the line malformed, and two `Facts:` lines in
// one finding make the finding malformed. The level the facts give is the
// first rule that fits, in DeriveSeverity, and the same table lives in
// references/review-severity.md; a test compares both.
//
// The reader mirrors the P2 normal-path reader (internal/wait/review_reach.go):
// only a later line inside a finding's span counts — the span runs from the
// finding's line, or a later line or heading with its number, to the next one of
// another finding, the next level-2 heading
// or the end of the report — and a line inside fenced code, an HTML comment
// or ## Ruled out, on the finding's own line or before the finding, counts
// for no finding.

var (
	severityListPrefixRE     = regexp.MustCompile(`^[ \t]*(?:[-*+][ \t]+|[0-9]+[.)][ \t]+)?[ \t]*`)
	severityFindingHeadingRE = regexp.MustCompile(`^ {0,3}#{1,6}[ \t]+(?:\[F[0-9]+\]|F[0-9]+)`)
	severityHeading2RE       = regexp.MustCompile(`^ {0,3}##([ \t].*)?$`)
	severityPriorityRE       = regexp.MustCompile(`(^|[^A-Za-z0-9])P([0-3])($|[^A-Za-z0-9])`)
)

// SeverityFacts is one parsed `Facts:` line.
type SeverityFacts struct {
	Reach    string
	Impact   string
	Baseline string
}

// SeverityDiff is one finding whose declared level differs from the level
// its facts give.
type SeverityDiff struct {
	Finding  int
	Declared string // P0, P1, P2 or P3, as declared
	Derived  string // P2+, P3 or follow-up
	Why      string // the deciding fact, e.g. reach=unusual-config
}

// SeverityOutside is one `## Follow-ups` or `## Ruled out` item whose Facts
// line says reach=unknown with an impact other than none or missing-test.
type SeverityOutside struct {
	Section string // "## Follow-ups" or "## Ruled out"
	First   string // the item's opening line, list prefix stripped
	Facts   SeverityFacts
	// Malformed says that the item has no Facts to read.
	Malformed bool
}

// SeverityFactsResult is the settle's read of a review report's Facts lines.
type SeverityFactsResult struct {
	// Checked counts the counted findings carrying at least one Facts: line.
	Checked int
	// Differs holds, in report order, the findings whose declared level
	// differs from the level their valid Facts line gives.
	Differs []SeverityDiff
	// ToConfirm holds, in report order, the numbers of findings whose
	// valid Facts line says reach=unknown with an impact other than none
	// or missing-test and a baseline other than same.
	ToConfirm []int
	// Malformed holds, in report order, the numbers of findings with a
	// malformed Facts: line or with more than one Facts: line.
	Malformed []int
	// Missing holds, in report order, the numbers of P0 to P2 findings
	// with no Facts: line.
	Missing []int
	// ToConfirmOutside holds, in report order, the Follow-ups and Ruled
	// out items to be confirmed.
	ToConfirmOutside []SeverityOutside
	// MalformedOutside holds, in report order, the Follow-ups and Ruled out
	// items whose Facts: line is malformed or comes twice.
	MalformedOutside []SeverityOutside
	// AnyFacts reports whether the report carries any visible Facts: line,
	// in a finding or in Follow-ups or Ruled out, valid or malformed.
	AnyFacts bool
}

var (
	severityReachValues = map[string]bool{
		"normal": true, "unusual-config": true, "hostile-input": true, "test-only": true, "unknown": true,
	}
	severityImpactValues = map[string]bool{
		"data-lost": true, "wrong-result": true, "false-message": true, "security": true,
		"resource-leak": true, "gate-broken": true, "missing-test": true, "none": true,
	}
	severityBaselineValues = map[string]bool{"new": true, "regression": true, "same": true}
)

// ParseSeverityFactsLine reads a masked line as a `Facts:` line. The second
// result reports whether the line is a Facts: line at all, and the third
// whether it is well formed: a Facts: line with a missing, repeated or
// otherwise-valued key, an upper-case value or no value is a Facts: line
// that is not well formed.
func ParseSeverityFactsLine(masked string) (SeverityFacts, bool, bool) {
	// A comment on the line is masked with NUL bytes: they read as spaces.
	rest := severityListPrefixRE.ReplaceAllString(strings.ReplaceAll(masked, "\x00", " "), "")
	if !strings.HasPrefix(rest, "Facts:") {
		return SeverityFacts{}, false, false
	}
	value := strings.TrimSpace(strings.TrimPrefix(rest, "Facts:"))
	if value == "" {
		return SeverityFacts{}, true, false
	}
	var facts SeverityFacts
	seen := map[string]bool{}
	for _, segment := range severitySplitSegments(value) {
		if segment == "" {
			return SeverityFacts{}, true, false
		}
		eq := strings.Index(segment, "=")
		if eq < 0 || strings.Index(segment[eq+1:], "=") >= 0 {
			return SeverityFacts{}, true, false
		}
		key, val := strings.TrimSpace(segment[:eq]), strings.TrimSpace(segment[eq+1:])
		if seen[key] {
			return SeverityFacts{}, true, false
		}
		seen[key] = true
		switch key {
		case "reach":
			if !severityReachValues[val] {
				return SeverityFacts{}, true, false
			}
			facts.Reach = val
		case "impact":
			if !severityImpactValues[val] {
				return SeverityFacts{}, true, false
			}
			facts.Impact = val
		case "baseline":
			if !severityBaselineValues[val] {
				return SeverityFacts{}, true, false
			}
			facts.Baseline = val
		default:
			return SeverityFacts{}, true, false
		}
	}
	if len(seen) != 3 {
		return SeverityFacts{}, true, false
	}
	return facts, true, true
}

// severitySplitSegments splits on `;` and `,` keeping empty segments, so a
// leading, trailing or doubled separator is a malformed line.
func severitySplitSegments(value string) []string {
	var segments []string
	start := 0
	for i := 0; i < len(value); i++ {
		if value[i] == ';' || value[i] == ',' {
			segments = append(segments, strings.TrimSpace(value[start:i]))
			start = i + 1
		}
	}
	return append(segments, strings.TrimSpace(value[start:]))
}

// DeriveSeverity returns the level the facts give, the first rule that fits,
// and the deciding fact. The level is `P2+` (the facts do not tell P0, P1 and
// P2 apart), `P3` or `follow-up`. hasCommandLayer reports whether the
// reviewed tree's VALIDATION.md declares a test layer with a command; it
// decides only the missing-test rule.
func DeriveSeverity(f SeverityFacts, hasCommandLayer bool) (level, why string) {
	switch {
	case f.Baseline == "same":
		return "follow-up", "baseline=same"
	case f.Impact == "none":
		return "P3", "impact=none"
	case f.Impact == "missing-test":
		if hasCommandLayer {
			return "P2+", "impact=missing-test"
		}
		return "P3", "impact=missing-test"
	case f.Reach == "normal":
		return "P2+", "reach=normal"
	case f.Reach == "hostile-input" && (f.Impact == "security" || f.Impact == "data-lost"):
		return "P2+", "reach=hostile-input"
	case (f.Impact == "data-lost" || f.Impact == "security") && f.Reach == "unusual-config":
		return "P2+", "reach=unusual-config"
	case f.Reach == "unknown":
		return "P3", "reach=unknown"
	default:
		return "P3", "reach=" + f.Reach
	}
}

// severityToConfirm reports whether valid facts need a human to confirm how
// the defect is reached: reach=unknown with an impact other than none or
// missing-test, on a baseline other than same (the earlier rules decide
// those, and a same baseline is a follow-up, not a confirmation).
func severityToConfirm(f SeverityFacts) bool {
	return f.Reach == "unknown" && f.Baseline != "same" && f.Impact != "none" && f.Impact != "missing-test"
}

// severityPriority returns the finding line's priority (0–3 for the P0–P3
// token it carries, -1 when it carries no readable one).
func severityPriority(line string) int {
	m := severityPriorityRE.FindStringSubmatch(line)
	if m == nil {
		return -1
	}
	priority, _ := strconv.Atoi(m[2])
	return priority
}

// SeverityFactsFor reads the report's Facts lines. hasCommandLayer is the
// reviewed tree's VALIDATION.md fact for the missing-test rule.
func SeverityFactsFor(text string, hasCommandLayer bool) SeverityFactsResult {
	out := SeverityFactsResult{
		Differs:          []SeverityDiff{},
		ToConfirm:        []int{},
		Malformed:        []int{},
		Missing:          []int{},
		ToConfirmOutside: []SeverityOutside{},
	}
	if text == "" {
		return out
	}
	fls := FindingLines(text)
	ruledOut := OutsideRuledOutFlags(text)
	priorities := make([]int, len(fls))
	for i, fl := range fls {
		priorities[i] = severityPriority(fl.Line)
	}
	type findingFacts struct {
		count int
		facts SeverityFacts
		ok    bool
	}
	factsOf := make([]findingFacts, len(fls))
	index := make(map[int]int, len(fls))
	for i, fl := range fls {
		index[fl.Number] = i
	}
	open := -1
	for i, masked := range MaskedLines(text) {
		if masked == "" || i >= len(ruledOut) || !ruledOut[i] {
			continue
		}
		if n, ok := severityFindingStart(masked); ok {
			open = -1
			if at, known := index[n]; known {
				open = at
			}
			continue
		}
		if severityHeading2RE.MatchString(masked) {
			open = -1
			continue
		}
		if open < 0 {
			continue
		}
		facts, isFacts, ok := ParseSeverityFactsLine(masked)
		if !isFacts {
			continue
		}
		factsOf[open].count++
		if factsOf[open].count == 1 {
			factsOf[open].facts, factsOf[open].ok = facts, ok
		}
	}
	for i, fl := range fls {
		if factsOf[i].count == 0 {
			if priorities[i] >= 0 && priorities[i] <= 2 {
				out.Missing = append(out.Missing, fl.Number)
			}
			continue
		}
		out.Checked++
		out.AnyFacts = true
		if factsOf[i].count != 1 || !factsOf[i].ok {
			out.Malformed = append(out.Malformed, fl.Number)
			continue
		}
		f := factsOf[i].facts
		if severityToConfirm(f) {
			out.ToConfirm = append(out.ToConfirm, fl.Number)
		}
		if priorities[i] < 0 {
			continue
		}
		declared := "P" + strconv.Itoa(priorities[i])
		derived, why := DeriveSeverity(f, hasCommandLayer)
		if !severityAgrees(declared, derived) {
			out.Differs = append(out.Differs, SeverityDiff{Finding: fl.Number, Declared: declared, Derived: derived, Why: why})
		}
	}
	out.ToConfirmOutside, out.MalformedOutside = severityOutsideConfirms(text)
	for range out.ToConfirmOutside {
		out.AnyFacts = true
	}
	// Outside items also carry AnyFacts when their Facts line is malformed
	// or not to be confirmed: severityOutsideConfirms only returns the
	// confirms, so re-scan the sections for any Facts: line.
	if !out.AnyFacts {
		out.AnyFacts = severityAnyOutsideFacts(text)
	}
	return out
}

// severityAgrees reports whether a declared level agrees with a derived one:
// P2+ agrees with P0, P1 and P2, P3 agrees only with P3, and follow-up
// agrees with none.
func severityAgrees(declared, derived string) bool {
	switch derived {
	case "P2+":
		return declared == "P0" || declared == "P1" || declared == "P2"
	case "P3":
		return declared == "P3"
	}
	return false
}

// severityFindingStart names the finding whose text starts at the line: a
// counted finding line, or a heading that opens with the number. A report can
// list its findings and give each one its detail further down, so a number
// that comes again opens the same finding again.
func severityFindingStart(line string) (int, bool) {
	if n, ok := countedFindingLine(line); ok {
		return n, true
	}
	if severityFindingHeadingRE.MatchString(line) {
		return findingLineNumber(line)
	}
	return 0, false
}

type severityItem struct {
	section string
	first   string
	indent  int
	count   int
	facts   SeverityFacts
	ok      bool
}

// severityOutsideConfirms walks the `## Follow-ups` and `## Ruled out`
// sections and returns the items whose one well-formed Facts: line says
// reach=unknown with an impact other than none or missing-test. An item is
// a list line of the section; a Facts: line belongs to the most recent
// item, and a Facts: line before any item belongs to an implicit item with
// no first words.
func severityOutsideConfirms(text string) (confirm, malformed []SeverityOutside) {
	out := []SeverityOutside{}
	walker := newSectionWalker(text)
	var item *severityItem
	flush := func() {
		if item != nil && item.count > 0 && (item.count > 1 || !item.ok) {
			out = append(out, SeverityOutside{Section: item.section, First: item.first, Malformed: true})
		} else if item != nil && item.count == 1 && item.facts.Reach == "unknown" &&
			item.facts.Impact != "none" && item.facts.Impact != "missing-test" {
			out = append(out, SeverityOutside{Section: item.section, First: item.first, Facts: item.facts})
		}
		item = nil
	}
	last := sectionOutside
	for _, raw := range strings.Split(text, "\n") {
		section, content := walker.advance(raw)
		if section != last {
			// The next section does not speak of the item of this one.
			flush()
			last = section
		}
		if section == sectionOutside {
			continue
		}
		if !content || walker.scanLine == "" {
			continue
		}
		// A Facts: line with its own bullet still belongs to the item above.
		facts, isFacts, ok := ParseSeverityFactsLine(walker.scanLine)
		if !isFacts {
			// A list can be indented as a whole; a bullet deeper than the item
			// is a part of it.
			bare := strings.TrimLeft(walker.scanLine, " \t")
			indent := len(walker.scanLine) - len(bare)
			if listItemRE.MatchString(bare) && (item == nil || indent <= item.indent) {
				flush()
				item = &severityItem{first: strings.TrimSpace(severityListPrefixRE.ReplaceAllString(bare, "")), section: severitySectionName(section), indent: indent}
			}
			continue
		}
		if item == nil {
			item = &severityItem{section: severitySectionName(section)}
		}
		item.count++
		if item.count == 1 {
			item.facts, item.ok = facts, ok
		}
	}
	flush()
	confirm, malformed = []SeverityOutside{}, []SeverityOutside{}
	for _, item := range out {
		if item.Malformed {
			malformed = append(malformed, item)
		} else {
			confirm = append(confirm, item)
		}
	}
	return confirm, malformed
}

// severitySectionName names a Follow-ups or Ruled out section.
func severitySectionName(section reportSection) string {
	if section == sectionRuledOut {
		return "## Ruled out"
	}
	return "## Follow-ups"
}

// severityAnyOutsideFacts reports whether any Follow-ups or Ruled out
// section carries a visible Facts: line, valid or malformed.
func severityAnyOutsideFacts(text string) bool {
	walker := newSectionWalker(text)
	for _, raw := range strings.Split(text, "\n") {
		section, content := walker.advance(raw)
		if section == sectionOutside || !content || walker.scanLine == "" {
			continue
		}
		if _, isFacts, _ := ParseSeverityFactsLine(walker.scanLine); isFacts {
			return true
		}
	}
	return false
}
