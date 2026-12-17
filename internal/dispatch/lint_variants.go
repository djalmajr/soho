package dispatch

import (
	"fmt"
	"strings"
)

// SOH-775: a brief-quality suggestion that never refuses (not under
// brief_lint=strict either; brief_lint=off returns before this file runs):
// an edit-role brief whose Goal or Expected result (outside fenced code)
// speaks of parsing or matching as whole words, and that carries no
// Review: line, no '## Class variants' section and no 'Variants:' line,
// is suggested to carry the section in its first brief — the appliance
// learned the neighboring variants in three review rounds without them.
//
// The trigger is the SOH-599 mechanism itself: whole words only inside the
// Goal and Expected result sections, text inside backticks or fenced code
// never counts, and a 'Variants:' line silences the warning with the
// SOH-758 grammar (`n/a: <reason>` with a letter or digit in the reason).
var variantSuggestWords = []string{
	"parse", "parser", "lexer", "tokenizer", "regex", "regular expression",
	"normalize", "normalise", "normalization", "matcher", "match", "glob",
	"analisar", "normalizar", "casar", "expressão regular",
}

// briefVariantsWarnings returns the SOH-775 warning of one edit-role brief.
// The caller appends it to Warnings only.
func briefVariantsWarnings(brief, body string, aliases map[string][]string) []string {
	lines := strings.Split(body, "\n")
	mask := briefFenceMask(lines)
	text := normalizeOracleText(sectionText(lines, mask, "Goal", aliases) + "\n" + sectionText(lines, mask, "Expected result", aliases))
	if text == "" || !hasWholePhrase(text, variantSuggestWords) {
		return nil
	}
	// A correction round names its review, and the Class variants rule of
	// that round already governs the section; the suggestion stands down.
	if _, found := declaredReviewValue(body); found {
		return nil
	}
	if parseClassVariants(body).Sections > 0 {
		return nil
	}
	if hasVariantsLine(lines, mask) {
		return nil
	}
	return []string{fmt.Sprintf("brief %s speaks of parsing or matching and carries no '## Class variants' section and no 'Variants:' line: add the section listing the neighboring variants (comment, prefix, substring of another item, another quote style, literal regex, nested template, trailing slash, absolute path or root, case and Unicode)", brief)}
}

// hasVariantsLine reports whether a Variants: line outside fenced code
// declares a value, or an n/a waiver in the only form that counts
// (SOH-758): `n/a: <reason>` with a letter or digit in the reason. An
// empty value, or any other value starting with n/a, does not count. The
// grammar is hasRoundTripLine's, for this prefix.
func hasVariantsLine(lines []string, mask []bool) bool {
	for i, line := range lines {
		if mask[i] {
			continue
		}
		value, ok := oracleLineValue(line, "variants:")
		if !ok {
			continue
		}
		if rest, isNA := cutOracleNA(value); isNA {
			if naReasonValid(rest) {
				return true
			}
			continue
		}
		if strings.TrimSpace(value) != "" {
			return true
		}
	}
	return false
}
