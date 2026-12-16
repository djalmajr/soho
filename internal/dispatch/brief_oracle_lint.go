package dispatch

import (
	"fmt"
	"strings"
	"unicode"
)

// SOH-599: two brief-lint warnings that never refuse (not under
// brief_lint=strict either; brief_lint=off returns before this file runs):
//
//   - Round trip: an edit-role brief with Type: backend whose Goal or
//     Expected result (outside fenced code) speaks of writing state as whole
//     words, and that carries no Round trip: line, warns that the check must
//     run the real reader on what the real writer wrote.
//   - Oracle: a brief whose Expected result (outside fenced code) claims an
//     equivalent result as a whole phrase, case- and accent-insensitively,
//     and that carries no Oracle: line, warns that the compared surface and
//     what is left out must be named.
//
// Both match whole words/phrases only: "formatter" never matches "format",
// a path or identifier neighbour (`internal/cache/store.go`, `write_file`)
// is a continuation, not a boundary, and text inside backticks never
// counts as a trigger.

var roundTripWords = []string{
	"persist", "write", "writes", "save", "saved", "state file", "cache",
	"format", "grava", "gravar", "escreve", "escrever", "estado", "formato",
}

var oraclePhrases = []string{
	"equivalent to", "equivalent behavior", "equivalent behaviour",
	"equivalent result", "equivalent output", "behaves the same",
	"same as before", "same behavior", "same behaviour",
	"unchanged behavior", "equivalente a", "equivalente ao",
	"equivalente à", "equivalentes a", "comportamento equivalente",
	"resultado equivalente", "saída equivalente", "igual a antes",
	"mesmo comportamento",
}

// briefOracleWarnings returns the Round trip: and Oracle: warnings of one
// edit-role brief, in that order. The caller appends them to Warnings only.
func briefOracleWarnings(briefPath, body string, aliases map[string][]string) []string {
	var out []string
	lines := strings.Split(body, "\n")
	mask := briefFenceMask(lines)
	if BriefType(body) == "backend" {
		text := normalizeOracleText(sectionText(lines, mask, "Goal", aliases) + "\n" + sectionText(lines, mask, "Expected result", aliases))
		if text != "" && hasWholePhrase(text, roundTripWords) && !hasRoundTripLine(lines, mask) {
			out = append(out, fmt.Sprintf("brief %s writes state and has no 'Round trip: <writer> → <reader>' line: the check must run the real reader on what the real writer wrote", briefPath))
		}
	}
	expected := normalizeOracleText(sectionText(lines, mask, "Expected result", aliases))
	if expected != "" && hasWholePhrase(expected, oraclePhrases) && !hasOracleLine(lines, mask) {
		out = append(out, fmt.Sprintf("brief %s asks for an equivalent result and has no 'Oracle: <what is compared>; out: <what is left out>' line", briefPath))
	}
	return out
}

// sectionText returns the body lines (outside fenced code) of the first
// level 1-3 section whose title matches label under the lint's heading
// rules (English, Portuguese synonyms and configured aliases), up to the
// next heading of the same level or higher.
func sectionText(lines []string, mask []bool, label string, aliases map[string][]string) string {
	start, level := -1, 0
	for i, line := range lines {
		if mask[i] {
			continue
		}
		title, gotLevel, ok := lintHeading(line)
		if ok && BriefSectionTitleMatches(title, label, aliases) {
			start, level = i, gotLevel
			break
		}
	}
	if start < 0 {
		return ""
	}
	var body []string
	for i := start + 1; i < len(lines); i++ {
		if !mask[i] {
			if gotLevel, ok := lintHeadingPrefix(lines[i]); ok && gotLevel <= level {
				break
			}
		}
		if !mask[i] {
			body = append(body, maskSweepInlineCode(lines[i]))
		}
	}
	return strings.Join(body, "\n")
}

// normalizeOracleText folds case and accents (the heading normalizer) and
// collapses every whitespace run to one space, so a phrase match does not
// depend on line breaks or spacing.
func normalizeOracleText(s string) string {
	return strings.Join(strings.Fields(normalizeBriefHeading(s)), " ")
}

// hasWholePhrase reports whether the normalized text holds any of the phrases
// as whole words, under the sweep neighbour rule (review F4/F1): a letter,
// digit or one of `/ . - _` before the match blocks it; after the match a
// letter, digit or one of `/ - _` blocks it, and `.` blocks only before a
// letter or digit, so the `.` ending a sentence still counts.
func hasWholePhrase(normalized string, phrases []string) bool {
	runes := []rune(normalized)
	for _, phrase := range phrases {
		needle := []rune(normalizeOracleText(phrase))
		if len(needle) == 0 || len(needle) > len(runes) {
			continue
		}
		for i := 0; i+len(needle) <= len(runes); i++ {
			match := true
			for j := range needle {
				if runes[i+j] != needle[j] {
					match = false
					break
				}
			}
			if !match {
				continue
			}
			if i > 0 && (unicode.IsLetter(runes[i-1]) || unicode.IsDigit(runes[i-1]) || strings.ContainsRune(sweepWordNeighbourChars, runes[i-1])) {
				continue
			}
			if end := i + len(needle); end < len(runes) {
				if unicode.IsLetter(runes[end]) || unicode.IsDigit(runes[end]) {
					continue
				}
				switch runes[end] {
				case '/', '-', '_':
					continue
				case '.':
					if end+1 < len(runes) && (unicode.IsLetter(runes[end+1]) || unicode.IsDigit(runes[end+1])) {
						continue
					}
				}
			}
			return true
		}
	}
	return false
}

// hasRoundTripLine reports whether a Round trip: line outside fenced code
// declares a writer and a reader, or an n/a waiver in the only form that
// counts (SOH-758): `n/a: <reason>` with a letter or digit in the reason.
// An empty value, or any other value starting with n/a, does not count.
func hasRoundTripLine(lines []string, mask []bool) bool {
	for i, line := range lines {
		if mask[i] {
			continue
		}
		value, ok := oracleLineValue(line, "round trip:")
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

// hasOracleLine reports whether an Oracle: line outside fenced code names a
// non-empty compared part: the text before the first ';' (the separator of
// out:/fora:), or the whole value when there is none. A compared part that
// starts with n/a counts only as the SOH-758 waiver `n/a: <reason>` with a
// letter or digit in the reason, exactly as in hasRoundTripLine.
func hasOracleLine(lines []string, mask []bool) bool {
	for i, line := range lines {
		if mask[i] {
			continue
		}
		value, ok := oracleLineValue(line, "oracle:")
		if !ok {
			continue
		}
		compared := value
		if before, _, found := strings.Cut(value, ";"); found {
			compared = before
		}
		if rest, isNA := cutOracleNA(compared); isNA {
			if naReasonValid(rest) {
				return true
			}
			continue
		}
		if strings.TrimSpace(compared) != "" {
			return true
		}
	}
	return false
}

// oracleLineValue returns the value of a `<prefix>` line starting at
// column 0 (matched case-insensitively), outside fenced code, like
// `Changes:`. An indented or list-item line never counts.
func oracleLineValue(line, prefix string) (string, bool) {
	lower := normalizeBriefHeading(line)
	if !strings.HasPrefix(lower, prefix) {
		return "", false
	}
	return strings.TrimSpace(line[len(prefix):]), true
}

// cutOracleNA reports whether value starts with `n/a` (any case, read on
// the folded copy) and returns the reason after `n/a:` when the value has
// that exact prefix, else an empty reason: `n/a`, `n/a.`, `n/a no state`
// and `n/a:`/`n/a: .` are n/a starts whose reason never validates, so
// only `n/a: <reason>` with a letter or digit in the reason counts
// (SOH-758). The reason is read from the folded copy: naReasonValid only
// asks for a letter or a digit.
func cutOracleNA(value string) (string, bool) {
	trimmed := strings.TrimSpace(value)
	lower := normalizeBriefHeading(trimmed)
	if !strings.HasPrefix(lower, "n/a") {
		return "", false
	}
	if rest, ok := strings.CutPrefix(lower, "n/a:"); ok {
		return rest, true
	}
	return "", true
}
