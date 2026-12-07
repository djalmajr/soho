package dispatch

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/text"
)

// SOH-534: a fix brief (an edit-role brief that declares a Review: line)
// lists the neighboring cases its fix must preserve under one Class variants
// section. This slice reads and lints that section; matching the report
// evidence per variant is a later slice.

// classVariantsTitle is the title of the section a fix brief lists its
// neighboring cases under (SOH-534). Only a level-two heading with exactly
// this title opens it: case-insensitively, with the optional Markdown closing
// hashes, and never with an extension of the title or at another level.
const classVariantsTitle = "Class variants"

// classVariantBulletRE is a Markdown list line in the section, with any of the
// three bullet markers. Only "-" starts a valid entry (classVariantEntryRE),
// so a "*" or "+" item is reported as malformed instead of silently ignored.
var classVariantBulletRE = regexp.MustCompile(`^[-*+][ \t]+`)

// classVariantEntryRE is the only valid entry form: "- F<n>.<m>: <scenario>",
// with at least one space or tab after the bullet marker. The numbers are
// validated after the match (positive and canonical, see positiveDecimal).
var classVariantEntryRE = regexp.MustCompile(`^-[ \t]+F([0-9]+)\.([0-9]+):(.*)$`)

// classVariant is one parsed entry: variant m of finding n, with the scenario
// it must keep working. The numbers are kept apart so a later report check
// can match F<n>.<m> evidence.
type classVariant struct {
	Finding  int
	Variant  int
	Scenario string
	// Line is the 1-based line of the entry in the brief.
	Line int
}

// ID returns the canonical identifier of the entry: F<n>.<m>.
func (v classVariant) ID() string {
	return fmt.Sprintf("F%d.%d", v.Finding, v.Variant)
}

// classVariantsResult is the parsed Class variants inventory of one brief.
type classVariantsResult struct {
	// Sections is the number of Class variants headings outside fenced code.
	Sections int
	// Variants are the valid entries in brief order, the first entry of a
	// repeated ID kept, so their IDs and order are stable for later checks.
	Variants []classVariant
	// Problems are the malformed entries and duplicate IDs, in brief order,
	// as sentence fragments the diagnostic prefixes with the brief's name.
	Problems []string
}

// parseClassVariants reads every Class variants section of a brief body: a
// section is a level-two heading titled exactly classVariantsTitle outside a
// fenced code block (classVariantsHeading), it ends at the next actual ATX
// heading of any level outside a fence, and only its own lines are read. A
// line is an entry when it is a Markdown list item (leading spaces and tabs
// allowed): a valid entry is kept, a malformed one is reported, and a
// repeated ID keeps its first entry and is reported. Fenced lines are
// examples and are never read.
func parseClassVariants(body string) classVariantsResult {
	lines := strings.Split(body, "\n")
	fenced := briefFenceMask(lines)
	out := classVariantsResult{Variants: []classVariant{}}
	firstLine := map[string]int{}
	inSection := false
	for i, raw := range lines {
		if fenced[i] {
			continue
		}
		line := strings.TrimSuffix(raw, "\r")
		if _, ok := classVariantATXHeading(line); ok {
			inSection = classVariantsHeading(line)
			if inSection {
				out.Sections++
			}
			continue
		}
		if !inSection {
			continue
		}
		trimmed := strings.TrimLeft(line, " \t")
		if !classVariantBulletRE.MatchString(trimmed) {
			continue
		}
		entry, ok := parseClassVariantEntry(trimmed, i+1)
		if !ok {
			out.Problems = append(out.Problems, fmt.Sprintf("line %d is malformed: '%s'; expected '- F<n>.<m>: <scenario>' with positive numbers and a nonblank scenario", i+1, text.SanitizeCause(trimmed)))
			continue
		}
		if at, duplicate := firstLine[entry.ID()]; duplicate {
			out.Problems = append(out.Problems, fmt.Sprintf("has duplicate ID %s (lines %d and %d); keep one entry per variant", entry.ID(), at, entry.Line))
			continue
		}
		firstLine[entry.ID()] = entry.Line
		out.Variants = append(out.Variants, entry)
	}
	return out
}

// classVariantsHeading reports whether line opens the Class variants section:
// an ATX heading of exactly level two whose title, after the optional
// Markdown closing hashes, is classVariantsTitle case-insensitively. Another
// level, another title and an extension of the title do not open it.
func classVariantsHeading(line string) bool {
	level, ok := classVariantATXHeading(line)
	if !ok || level != 2 {
		return false
	}
	title, ok := briefHeadingTitle(line)
	if !ok {
		return false
	}
	return normalizeBriefHeading(trimClosingHashes(title)) == normalizeBriefHeading(classVariantsTitle)
}

// classVariantATXHeading reads an ATX heading of any level (1-6) at column
// zero: one to six '#' followed by a space, a tab or the end of the line.
// Seven '#' and '#text' are not headings.
func classVariantATXHeading(line string) (int, bool) {
	level := 0
	for level < len(line) && level < 6 && line[level] == '#' {
		level++
	}
	if level == 0 || (level < len(line) && line[level] != ' ' && line[level] != '\t') {
		return 0, false
	}
	return level, true
}

// trimClosingHashes removes the Markdown closing hash sequence of an ATX
// heading title: a trailing run of '#' preceded by a space or tab (or the
// whole title when it is hashes only). Without that separating whitespace the
// hashes belong to the title, the way Markdown reads them.
func trimClosingHashes(title string) string {
	trimmed := strings.TrimRight(title, " \t")
	start := len(trimmed)
	for start > 0 && trimmed[start-1] == '#' {
		start--
	}
	if start == len(trimmed) {
		return trimmed
	}
	if start == 0 || trimmed[start-1] == ' ' || trimmed[start-1] == '\t' {
		return strings.TrimRight(trimmed[:start], " \t")
	}
	return trimmed
}

// parseClassVariantEntry validates one list line against the entry grammar.
func parseClassVariantEntry(line string, number int) (classVariant, bool) {
	m := classVariantEntryRE.FindStringSubmatch(line)
	if m == nil || !positiveDecimal(m[1]) || !positiveDecimal(m[2]) {
		return classVariant{}, false
	}
	finding, err := strconv.Atoi(m[1])
	if err != nil {
		return classVariant{}, false
	}
	variant, err := strconv.Atoi(m[2])
	if err != nil {
		return classVariant{}, false
	}
	scenario := strings.TrimSpace(m[3])
	if scenario == "" {
		return classVariant{}, false
	}
	return classVariant{Finding: finding, Variant: variant, Scenario: scenario, Line: number}, true
}

// positiveDecimal accepts the canonical spelling of a positive decimal: at
// least one digit and no leading zero. Zero and a leading zero are refused so
// F0.1 is never an ID, and F01.1 cannot name the same variant as F1.1.
func positiveDecimal(digits string) bool {
	return digits != "" && digits[0] != '0'
}

// ClassVariantIDs returns the canonical F<n>.<m> identifiers of the Class
// variants a correction brief declares, in brief order, for the dispatch
// sidecar a later stage compares with the report: only when the brief's
// Review: declaration is an absolute path (DeclaredReview), and only the
// valid entries the parser keeps, with its existing de-duplication. The
// scenario text stays in the brief: an ID is all the sidecar records. A
// brief without that declaration, without a section or without a valid
// entry has none. The caller owns the role and amendment exemptions.
func ClassVariantIDs(body string) []string {
	if DeclaredReview(body) == "" {
		return nil
	}
	parsed := parseClassVariants(body)
	if len(parsed.Variants) == 0 {
		return nil
	}
	ids := make([]string, 0, len(parsed.Variants))
	for _, variant := range parsed.Variants {
		ids = append(ids, variant.ID())
	}
	return ids
}

// classVariantsFindings applies the Class variants rule to one brief body: a
// brief that declares a Review: line outside fenced code (the existing
// declaredReviewValue parser, so the declaration is recognized the same way
// the wait reads it) must carry exactly one Class variants section with at
// least one valid entry. The findings join the structured lint fault list:
// brief_lint=warn warns, strict refuses and off never reaches this check.
// The caller owns the role and amendment exemptions: a read-only role and a
// paths-only amendment keep their behavior, and this function only reads the
// body.
func classVariantsFindings(brief, body string) []string {
	if _, found := declaredReviewValue(body); !found {
		return nil
	}
	parsed := parseClassVariants(body)
	var findings []string
	if parsed.Sections == 0 {
		findings = append(findings, fmt.Sprintf("brief %s names a review but has no '## Class variants' section; add the heading and one entry per neighboring case the fix must preserve, for example '- F2.1: correct owner still keeps its existing report'", brief))
	}
	if parsed.Sections > 1 {
		findings = append(findings, fmt.Sprintf("brief %s has %d '## Class variants' sections; keep exactly one", brief, parsed.Sections))
	}
	for _, problem := range parsed.Problems {
		findings = append(findings, fmt.Sprintf("brief %s: Class variants %s", brief, problem))
	}
	if parsed.Sections > 0 && len(parsed.Variants) == 0 {
		findings = append(findings, fmt.Sprintf("brief %s: '## Class variants' has no valid entry; add at least one, for example '- F2.1: correct owner still keeps its existing report'", brief))
	}
	return findings
}

// ClassVariantsRefusal reports the refusal the strict lint gives a brief that
// declares a Review: line and breaks the Class variants rule, or "" when it
// passes: brief_lint not strict, no review declaration, or no finding. reopen
// calls it before it closes a worker, so a redispatch the strict lint would
// refuse never leaves the replacement without its brief. It records nothing
// in the dispatch sidecar and warns nothing: ordinary dispatch keeps the
// warning path, so reopen never emits it twice.
func ClassVariantsRefusal(brief, body string, ctx *core.Config, env platform.Env) string {
	if core.Cfg(ctx, "brief_lint", "warn", env) != "strict" {
		return ""
	}
	findings := classVariantsFindings(brief, body)
	if len(findings) == 0 {
		return ""
	}
	return strings.Join(findings, "; ")
}
