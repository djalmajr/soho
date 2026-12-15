package dispatch

import (
	"strings"
)

// SOH-593: a read-only role's brief states its questions instead of an
// Expected result. These headings satisfy the Expected result check for
// read-only roles only (BriefMissingSections); an edit role still needs a
// real Expected result heading.
var readOnlyExpectedResultEnglish = []string{"Questions", "What to check"}
var readOnlyExpectedResultPortuguese = []string{"Perguntas", "O que conferir"}

func hasReadOnlyExpectedResultHeading(body string) bool {
	for _, line := range strings.Split(body, "\n") {
		title, ok := briefHeadingTitle(line)
		if !ok {
			continue
		}
		if startsWithHeadingPrefix(title, readOnlyExpectedResultEnglish, false) ||
			startsWithHeadingPrefix(title, readOnlyExpectedResultPortuguese, true) {
			return true
		}
	}
	return false
}

// acceptedHeadingsFor returns the accepted headings of one lint section:
// the English headings, the Portuguese headings and the configured
// aliases, deduplicated with the same normalization heading matching
// uses, in that order.
func acceptedHeadingsFor(label string, aliases map[string][]string) []string {
	seen := map[string]bool{}
	var headings []string
	for _, group := range [][]string{briefSectionHeadings[label], briefSectionPortugueseHeadings[label], aliases[label]} {
		for _, heading := range group {
			key := normalizeBriefHeading(heading)
			if key != "" && !seen[key] {
				seen[key] = true
				headings = append(headings, heading)
			}
		}
	}
	return headings
}

// BriefAcceptedHeadings lists the accepted headings per lint section, one
// "Section: heading, heading" line per section in lint order, Checklist
// last. It backs `soho lint --aliases` (SOH-593): the list the
// missing-section warning used to spell out in full. The read-only
// Expected-result headings get their own line right after Expected
// result, marked read-only: they satisfy the check for read-only roles
// only, so the hinted command can reveal them.
func BriefAcceptedHeadings(aliases map[string][]string) []string {
	sections := append([]string{}, lintSectionOrder...)
	sections = append(sections, "Checklist")
	out := make([]string, 0, len(sections))
	for _, label := range sections {
		out = append(out, label+": "+strings.Join(acceptedHeadingsFor(label, aliases), ", "))
		if label == "Expected result" {
			readOnly := append(append([]string{}, readOnlyExpectedResultEnglish...), readOnlyExpectedResultPortuguese...)
			out = append(out, "Expected result (read-only roles): "+strings.Join(readOnly, ", "))
		}
	}
	return out
}

// hasStandardMissingSection reports whether a missing-sections list names
// at least one standard section (the no-git marker alone does not).
func hasStandardMissingSection(missing string) bool {
	for _, match := range missingSectionPattern.FindAllStringSubmatch(missing, -1) {
		if _, ok := briefSectionHeadings[match[1]]; ok {
			return true
		}
	}
	return false
}

// hasCanonicalSourcesLine reports whether the body carries a
// "Canonical sources: <paths>" line outside fenced code (SOH-542).
func hasCanonicalSourcesLine(body string) bool {
	lines := strings.Split(body, "\n")
	mask := briefFenceMask(lines)
	for i, line := range lines {
		if mask[i] {
			continue
		}
		trimmed := strings.TrimSpace(line)
		trimmed = strings.TrimPrefix(trimmed, "- ")
		trimmed = strings.TrimPrefix(trimmed, "* ")
		rest, ok := strings.CutPrefix(strings.ToLower(trimmed), "canonical sources:")
		if ok && strings.TrimSpace(rest) != "" {
			return true
		}
	}
	return false
}
