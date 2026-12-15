package dispatch

import (
	"fmt"
	"regexp"
	"strings"
	"unicode"
)

// DJA-685: the per-`Type:` sections of an edit-role brief. The lint warns
// (never refuses, not under brief_lint=strict) when the brief lacks the
// section its Type: line requires, or the Mutations section for backend and
// security. Read-only roles and amendments (PathsOnly) get no warning; the
// check reads the brief only. SOH-443: `Type: test` (a slice that changes
// only tests, fixtures or test CI) requires no Risk markers section and
// Mutations is optional, a mutant list in any section.

type typeSectionSpec struct {
	title   string // English title: the warning name and the match prefix
	synonym string // the Portuguese synonym, matched alike
	reason  string // literal reason of the missing-section warning
	markers []struct {
		marker string
		reason string
	}
	content bool // require a table data row or list item (or whole-section n/a)
	anyText bool // with content: any non-blank text counts, prose included
}

var typeSectionSpecs = map[string]typeSectionSpec{
	"backend": {
		title:   "Risk markers",
		synonym: "Marcadores de risco",
		reason:  "nothing makes the slice state its risks",
		markers: []struct{ marker, reason string }{
			{"boundary", "limits, empties and sizes are not covered"},
			{"lifetime", "what opens and who closes it is not covered"},
			{"shared", "state other callers touch is not covered"},
			{"identity", "who owns what, and a reused id, are not covered"},
			{"hostile", "input built to break it is not covered"},
		},
	},
	"security": {
		title:   "Input and response",
		synonym: "Entrada e resposta",
		reason:  "nothing lists the inputs and the expected response",
		content: true,
	},
	"ui": {
		title:   "UI lifecycle",
		synonym: "Ciclo de vida da interface",
		reason:  "nothing covers async states or what the tests cannot reproduce",
		markers: []struct{ marker, reason string }{
			{"async", "loading, late and failed states are not covered"},
			{"test-env", "what the test environment does not reproduce is not named"},
		},
	},
}

var mutationSectionSpec = typeSectionSpec{
	title:   "Mutations",
	synonym: "Mutações",
	reason:  "name the mutation and the case that must fail, for each rule",
	content: true,
	anyText: true,
}

// mutationTypes need the Mutations section in addition to their own.
var mutationTypes = map[string]bool{"backend": true, "security": true}

// TypeSectionWarnings returns, for an edit-role brief, the per-`Type:`
// section warnings in check order: the section required by the Type: line
// (Risk markers, Input and response or UI lifecycle, English or Portuguese
// synonym, a level 1-3 title), then the Mutations section for backend and
// security. Warnings only: the caller appends them to Warnings, never to the
// refusal message.
func TypeSectionWarnings(briefPath, body string) []string {
	lines := strings.Split(body, "\n")
	mask := briefFenceMask(lines)
	// SOH-443: `test` joins the shared Type vocabulary, but that vocabulary
	// lives in internal/wait (BriefType); until it lists `test`, this
	// exemption reads the first Type line itself so a test-only brief is
	// never asked for Risk markers or Mutations.
	if firstTypeLineValue(lines, mask) == "test" {
		return nil
	}
	typ := BriefType(body)
	spec, ok := typeSectionSpecs[typ]
	if !ok {
		return nil
	}
	var out []string
	check := func(spec typeSectionSpec) {
		start, end, found := findTypeSection(lines, mask, spec.title, spec.synonym)
		if !found {
			out = append(out, fmt.Sprintf("brief %s has Type: %s and no '## %s' section (or '## %s', heading level 1–3): %s", briefPath, typ, spec.title, spec.synonym, spec.reason))
			return
		}
		if sectionWholeNA(lines, mask, start, end) {
			return
		}
		if spec.content {
			has := sectionHasTableOrListContent(lines, mask, start, end)
			if spec.anyText {
				has = has || sectionHasText(lines, mask, start, end)
			}
			if !has {
				if sectionHasText(lines, mask, start, end) {
					// Prose is there, but this section needs one list or table
					// item per entry (SOH-303): "is empty" misled the author.
					out = append(out, fmt.Sprintf("brief %s '%s' section has text but no list or table item: %s", briefPath, spec.title, spec.reason))
				} else {
					out = append(out, fmt.Sprintf("brief %s '%s' section is empty", briefPath, spec.title))
				}
			}
			return
		}
		for _, marker := range spec.markers {
			if !sectionHasMarker(lines, mask, start, end, marker.marker) {
				out = append(out, fmt.Sprintf("brief %s '%s' section has no [%s]: %s", briefPath, spec.title, marker.marker, marker.reason))
			}
		}
	}
	check(spec)
	if mutationTypes[typ] {
		check(mutationSectionSpec)
	}
	return out
}

// firstTypeLineValue returns the trimmed value of the first `Type:` line
// outside fenced code (the line may be indented), or "" when there is
// none. It mirrors BriefType's first-line rule for the `test` value the
// shared vocabulary does not list yet (SOH-443).
func firstTypeLineValue(lines []string, mask []bool) string {
	for i, line := range lines {
		if mask[i] {
			continue
		}
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "Type:") {
			return strings.TrimSpace(strings.TrimPrefix(trimmed, "Type:"))
		}
	}
	return ""
}

// typeSectionTitleMatches accepts the title, case- and accent-insensitively,
// alone or followed by a parenthesis, as in the template's "Risk markers (Type:
// backend)". A title that only begins with it, like "Risk markers review", is
// another section.
func typeSectionTitleMatches(heading string, want []string) bool {
	title := normalizeBriefHeading(heading)
	for _, candidate := range want {
		if rest, ok := strings.CutPrefix(title, candidate); ok && (rest == "" || strings.HasPrefix(rest, " (")) {
			return true
		}
	}
	return false
}

// findTypeSection locates the first level 1-3 heading (outside a fenced
// block) whose title matches the English title or the Portuguese synonym, and
// returns the section's body
// range (the lines after the title up to the next heading of the same level
// or higher). As in FailureMatrixMissing, when two titles are equal the
// first one wins.
func findTypeSection(lines []string, mask []bool, title, synonym string) (int, int, bool) {
	want := []string{normalizeBriefHeading(title), normalizeBriefHeading(synonym)}
	start, level := -1, 0
	for i, line := range lines {
		if mask[i] {
			continue
		}
		heading, gotLevel, ok := lintHeading(line)
		if !ok {
			continue
		}
		if typeSectionTitleMatches(heading, want) {
			start, level = i, gotLevel
			break
		}
	}
	if start < 0 {
		return 0, 0, false
	}
	end := len(lines)
	for i := start + 1; i < len(lines); i++ {
		if mask[i] {
			continue
		}
		if gotLevel, ok := lintHeadingPrefix(lines[i]); ok && gotLevel <= level {
			end = i
			break
		}
	}
	return start, end, true
}

// naReasonValid reports whether the text after `n/a:` carries at least one
// letter or digit (any kind, Unicode): `n/a:` alone, or with only
// punctuation, counts as absent.
func naReasonValid(reason string) bool {
	for _, r := range strings.TrimSpace(reason) {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			return true
		}
	}
	return false
}

// sectionWholeNA reports whether the section's first non-empty line outside
// a fenced block is `n/a: <reason>` with a valid reason.
func sectionWholeNA(lines []string, mask []bool, start, end int) bool {
	for i := start + 1; i < end; i++ {
		if mask[i] {
			continue
		}
		line := strings.TrimSpace(lines[i])
		if line == "" {
			continue
		}
		if !strings.HasPrefix(line, "n/a:") {
			return false
		}
		return naReasonValid(strings.TrimPrefix(line, "n/a:"))
	}
	return false
}

// sectionHasMarker reports whether the section body (outside fenced blocks)
// carries the marker in its exact form: the bare `[marker]`, or
// `[marker] n/a:` with a valid reason on the same line. A different case
// ([Boundary]) and an `n/a:` without a valid reason do not count.
func sectionHasMarker(lines []string, mask []bool, start, end int, marker string) bool {
	token := "[" + marker + "]"
	for i := start + 1; i < end; i++ {
		if mask[i] {
			continue
		}
		line := lines[i]
		from := 0
		for {
			pos := strings.Index(line[from:], token)
			if pos < 0 {
				break
			}
			rest := strings.TrimSpace(line[from+pos+len(token):])
			if strings.HasPrefix(rest, "n/a:") {
				if naReasonValid(strings.TrimPrefix(rest, "n/a:")) {
					return true
				}
			} else {
				return true
			}
			from += pos + len(token)
		}
	}
	return false
}

var listContentPattern = regexp.MustCompile(`^\s*(?:[-*+]|\d{1,9}[.)])\s+\S`)

// sectionHasTableOrListContent reports whether the section body (outside
// fenced blocks) carries at least one table data row or list item. The
// table's separator row and the header row directly above it do not count,
// and a row or item without text counts as nothing.
func sectionHasTableOrListContent(lines []string, mask []bool, start, end int) bool {
	for i := start + 1; i < end; i++ {
		if mask[i] {
			continue
		}
		if listContentPattern.MatchString(lines[i]) || isTableDataLine(lines, mask, i) {
			return true
		}
	}
	return false
}

var bareListMarkerPattern = regexp.MustCompile(`^(?:[-*+]|\d{1,9}[.)])$`)

// mutationsTemplateInstruction is the instruction line of the Mutations
// section in skills/soho/templates/brief.md, word for word. Left unedited it
// is boilerplate, not content; a test keeps it equal to the template's.
const mutationsTemplateInstruction = "One row per rule the slice adds or changes: the mutation (what the rule stops doing) and the case that must fail when it does. Say `n/a: <reason>` on the first line when the slice adds no rule worth mutating."

// indexOutsideCode returns the index of the first delimiter in line that is
// not inside an inline code span (a backtick run closed by a run of the same
// length on the same line; an unclosed run is literal), or -1.
func indexOutsideCode(line, delim string) int {
	for i := 0; i < len(line); {
		if line[i] == '`' {
			slashes := 0
			for j := i - 1; j >= 0 && line[j] == '\\'; j-- {
				slashes++
			}
			if slashes%2 == 1 {
				i++
				continue
			}
			n := 1
			for i+n < len(line) && line[i+n] == '`' {
				n++
			}
			ticks := line[i : i+n]
			end := -1
			for j := i + n; j < len(line); {
				if line[j] != '`' {
					j++
					continue
				}
				m := 1
				for j+m < len(line) && line[j+m] == '`' {
					m++
				}
				if m == n {
					end = j
					break
				}
				j += m
			}
			if end >= 0 {
				i = end + len(ticks)
			} else {
				i += n
			}
			continue
		}
		if strings.HasPrefix(line[i:], delim) {
			return i
		}
		i++
	}
	return -1
}

// stripHTMLComments removes the HTML comments from a line; inComment carries
// an unclosed comment over to the next line. A `<!--` inside an inline code
// span is literal text, not a comment opener.
func stripHTMLComments(line string, inComment bool) (string, bool) {
	var out strings.Builder
	for line != "" {
		if inComment {
			_, rest, found := strings.Cut(line, "-->")
			if !found {
				return out.String(), true
			}
			line, inComment = rest, false
			continue
		}
		idx := indexOutsideCode(line, "<!--")
		if idx < 0 {
			out.WriteString(line)
			break
		}
		out.WriteString(line[:idx])
		line, inComment = line[idx+len("<!--"):], true
	}
	return out.String(), inComment
}

// sectionHasText reports whether the section body (outside fenced blocks)
// carries any non-blank text: prose or a list item. Blank lines, a heading
// of the section's own sub-structure, a list marker without text, a table's
// header and separator rows, an HTML comment, an `n/a:` without a valid
// reason and the template's unedited instruction line do not count, and a
// placeholder (TBD or TODO, any case) alone on the only text line counts as
// nothing.
func sectionHasText(lines []string, mask []bool, start, end int) bool {
	var text []string
	inComment := false
	for i := start + 1; i < end; i++ {
		if mask[i] {
			continue
		}
		line, still := stripHTMLComments(lines[i], inComment)
		inComment = still
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || bareListMarkerPattern.MatchString(trimmed) {
			continue
		}
		if _, ok := lintHeadingPrefix(line); ok {
			continue
		}
		if isTableSeparatorLine(line) {
			continue
		}
		if strings.Contains(line, "|") && i+1 < len(lines) && !mask[i+1] && isTableSeparatorLine(lines[i+1]) {
			continue // the header row directly above the separator
		}
		if strings.HasPrefix(trimmed, "n/a:") && !naReasonValid(strings.TrimPrefix(trimmed, "n/a:")) {
			continue
		}
		if strings.Join(strings.Fields(trimmed), " ") == mutationsTemplateInstruction {
			continue
		}
		text = append(text, trimmed)
	}
	if len(text) == 1 && (strings.EqualFold(text[0], "TBD") || strings.EqualFold(text[0], "TODO")) {
		return false
	}
	return len(text) > 0
}

func isTableDataLine(lines []string, mask []bool, i int) bool {
	line := lines[i]
	if !strings.Contains(line, "|") || isTableSeparatorLine(line) {
		return false
	}
	if i+1 < len(lines) && !mask[i+1] && isTableSeparatorLine(lines[i+1]) {
		return false // the header row directly above the separator
	}
	for _, r := range line {
		if r != '|' && !unicode.IsSpace(r) {
			return true
		}
	}
	return false
}

func isTableSeparatorLine(line string) bool {
	trimmed := strings.TrimSpace(line)
	if !strings.Contains(trimmed, "|") || !strings.Contains(trimmed, "-") {
		return false
	}
	for _, r := range trimmed {
		if r != '|' && r != '-' && r != ':' && !unicode.IsSpace(r) {
			return false
		}
	}
	return true
}
