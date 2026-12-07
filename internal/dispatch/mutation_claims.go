package dispatch

import (
	"regexp"
	"strings"
)

// SOH-530: a pure checker linking each expected-behavior entry of a brief to a
// mutation that names the same claim ID. It reads a brief body only: no I/O,
// no subprocess, no writes, and the freeform descriptions are inert text that
// is never executed or interpreted. Wiring the diagnostics into lint and
// explaining the contract in the roles follow in later slices, so nothing here
// changes lint severity or an existing consumer.

// mutationClaimInventoryLimit bounds each section's inventory: the checker
// keeps at most this many attempted claim and mutation entries per section and
// signals truncation beyond it.
const mutationClaimInventoryLimit = 64

// mutationListPattern captures the content of one top-level Markdown list
// item: the list grammar of listContentPattern with the content kept, and the
// brief's named-claim contract, a bullet with zero to three leading spaces.
// Deeper indentation is supporting detail or an indented code example.
var mutationListPattern = regexp.MustCompile(`^ {0,3}(?:[-*+]|\d{1,9}[.)])\s+(.*)$`)

// mutationClaimIDPattern is the claim ID grammar: uppercase E and a canonical
// positive decimal (no sign, no fraction, no leading zero).
var mutationClaimIDPattern = regexp.MustCompile(`^E[1-9][0-9]*$`)

// mutationLabelPattern captures the first bracketed token of a list item.
var mutationLabelPattern = regexp.MustCompile(`^\[([^\]]*)\]`)

// mutationClaimEntry is one attempted claim entry of the result section: a
// list item, or one unstructured prose block of legacy results.
type mutationClaimEntry struct {
	line         int    // one-based line of the item or the block's first line
	id           string // canonical claim ID, "" when unlabelled or malformed
	description  bool   // the entry carries a nonblank description
	unstructured bool   // a prose block, not a list item
}

// mutationEntry is one attempted mutation entry of the Mutations section: a
// list item with an optional claim ID and description.
type mutationEntry struct {
	line        int
	id          string
	description bool
}

// mutationClaimMiss is one expected-behavior entry no mutation covers, in
// document order: its one-based line and its claim ID when it carried a
// well-formed one.
type mutationClaimMiss struct {
	Line int
	ID   string
}

// mutationClaimCoverage is the checker's whole answer. Uncovered keeps the
// uncovered entries in document order; the two booleans say that a section
// held more attempted entries than the inventory bound keeps.
type mutationClaimCoverage struct {
	Uncovered          []mutationClaimMiss
	ClaimsTruncated    bool
	MutationsTruncated bool
}

// briefMutationClaimCoverage checks one brief body. It reads the first
// Expected result section (English headings, Portuguese ones or the caller's
// aliases) and the first Mutations section ("Mutations" or "Mutações"), and
// answers with the expected entries no mutation covers, in document order.
//
// An expected entry is covered only by a mutation that names its exact claim
// ID, with a nonblank description, in the same brief. An unlabelled bullet, a
// malformed or duplicate claim ID, an empty mutation and a mutation naming a
// different or unknown ID establish no coverage; prose, fences, quoted lines,
// comments, other sections and the brief title never do either. The two
// sections are inventoried independently, bounded by
// mutationClaimInventoryLimit.
func briefMutationClaimCoverage(body string, aliases map[string][]string) mutationClaimCoverage {
	visible := mutationVisibleLines(strings.Split(body, "\n"))
	var out mutationClaimCoverage
	claims, claimsTruncated := mutationClaimEntries(visible, aliases)
	mutations, mutationsTruncated := mutationEntries(visible)
	out.ClaimsTruncated, out.MutationsTruncated = claimsTruncated, mutationsTruncated

	// A claim ID repeated by two expected entries is ambiguous: neither can
	// establish coverage, and a mutation naming it covers nothing.
	counts := make(map[string]int, len(claims))
	for _, claim := range claims {
		if claim.id != "" {
			counts[claim.id]++
		}
	}
	covered := make(map[string]bool, len(mutations))
	for _, mutation := range mutations {
		if mutation.id != "" && mutation.description {
			covered[mutation.id] = true
		}
	}
	for _, claim := range claims {
		if claim.id != "" && claim.description && !claim.unstructured && counts[claim.id] == 1 && covered[claim.id] {
			continue
		}
		out.Uncovered = append(out.Uncovered, mutationClaimMiss{Line: claim.line, ID: claim.id})
	}
	return out
}

// mutationVisibleLines returns each line with fenced code, indented code and
// HTML comments removed, keeping one entry per source line so every outcome
// keeps its one-based line. The outer context is established first: inside a
// fence only a fence closer is syntax (a comment opener is inert), and inside a
// comment only a comment closer is syntax (a fence marker is inert). Outside
// both, an indented code line is opaque, and a fence opener at the line start
// wins over a comment opener later on the line.
func mutationVisibleLines(lines []string) []string {
	out := make([]string, len(lines))
	inFence, fenceChar, fenceLen := false, byte(0), 0
	inComment := false
	for i, line := range lines {
		switch {
		case inFence:
			out[i] = ""
			if mutationFenceCloses(line, fenceChar, fenceLen) {
				inFence = false
			}
		case inComment:
			residue, still := stripHTMLComments(line, true)
			out[i], inComment = residue, still
		default:
			// An indented code example is opaque: it opens no fence and no
			// comment, and its content is not Markdown.
			if mutationIndentedCode(line) {
				out[i] = ""
				continue
			}
			if char, n, ok := mutationFenceOpen(line); ok {
				inFence, fenceChar, fenceLen = true, char, n
				out[i] = ""
				continue
			}
			residue, still := stripHTMLComments(line, false)
			out[i], inComment = residue, still
		}
	}
	return out
}

// mutationFenceOpen reports the fence marker opening a line: three or more `
// or ~ after at most three spaces.
func mutationFenceOpen(line string) (byte, int, bool) {
	indent := 0
	for indent < len(line) && indent < 4 && line[indent] == ' ' {
		indent++
	}
	if indent > 3 || indent >= len(line) || (line[indent] != '`' && line[indent] != '~') {
		return 0, 0, false
	}
	end := indent
	for end < len(line) && line[end] == line[indent] {
		end++
	}
	if end-indent < 3 {
		return 0, 0, false
	}
	return line[indent], end - indent, true
}

// mutationFenceCloses reports whether line closes a fence opened with char
// repeated at least n times: the same character, at least as many marks, and
// nothing after them but spaces or tabs.
func mutationFenceCloses(line string, char byte, n int) bool {
	indent := 0
	for indent < len(line) && indent < 4 && line[indent] == ' ' {
		indent++
	}
	if indent > 3 || indent >= len(line) || line[indent] != char {
		return false
	}
	end := indent
	for end < len(line) && line[end] == char {
		end++
	}
	return end-indent >= n && strings.Trim(line[end:], " \t\r") == ""
}

// mutationIndentedCode reports whether line is Markdown indented code: its
// first content character sits at column four or beyond. A tab advances to the
// next multiple of four, so any tab in the leading whitespace makes the line
// code; four or more leading spaces do too. A blank line is not code.
func mutationIndentedCode(line string) bool {
	column := 0
	for i := 0; i < len(line); i++ {
		switch line[i] {
		case ' ':
			column++
		case '\t':
			return true
		default:
			return column >= 4
		}
	}
	return false
}

// mutationClaimEntries inventories the first Expected result section: one
// entry per list item, plus one entry per prose block (consecutive non-blank
// lines that are not a list item, a heading, a quoted line or a fenced line).
// A section whose only visible content is one valid `n/a: <reason>` line holds
// no entry; several such markers do not add up to one exemption and leave a
// single unlabelled entry at the first marker. A block's first line is its
// entry line.
func mutationClaimEntries(visible []string, aliases map[string][]string) ([]mutationClaimEntry, bool) {
	start, end, ok := findMutationResultSection(visible, aliases)
	if !ok {
		return nil, false
	}
	naCount, naFirst := mutationSectionNAOnly(visible, start, end)
	if naCount > 1 {
		// One marker can exempt the section, several cannot: report one
		// result for the repeated markers, not one per marker.
		return []mutationClaimEntry{{line: naFirst, unstructured: true}}, false
	}
	if naCount == 1 {
		return nil, false
	}
	var entries []mutationClaimEntry
	truncated := false
	proseStart := 0
	closeProse := func() {
		if proseStart == 0 {
			return
		}
		if len(entries) >= mutationClaimInventoryLimit {
			truncated = true
		} else {
			entries = append(entries, mutationClaimEntry{line: proseStart, unstructured: true})
		}
		proseStart = 0
	}
	for i := start + 1; i < end; i++ {
		line := visible[i]
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, ">") {
			closeProse()
			continue
		}
		if mutationLineNA(line) {
			// An `n/a: <reason>` line is an exemption marker, never a claim
			// of its own, even when other content keeps the section from
			// being wholly n/a.
			closeProse()
			continue
		}
		if _, ok := mutationHeadingPrefix(line); ok {
			closeProse()
			continue
		}
		content, isItem := mutationListContent(line)
		if !isItem {
			if proseStart == 0 {
				proseStart = i + 1
			}
			continue
		}
		closeProse()
		if len(entries) >= mutationClaimInventoryLimit {
			return entries, true
		}
		id, rest, _ := mutationClaimLabel(content)
		entries = append(entries, mutationClaimEntry{line: i + 1, id: id, description: strings.TrimSpace(rest) != ""})
	}
	closeProse()
	return entries, truncated
}

// mutationEntries inventories the first Mutations section: one entry per list
// item. Prose, table rows, headings, quoted lines and fenced lines are not
// entries and satisfy no claim.
func mutationEntries(visible []string) ([]mutationEntry, bool) {
	start, end, ok := findMutationSection(visible)
	if !ok || mutationSectionWholeNA(visible, start, end) {
		return nil, false
	}
	var entries []mutationEntry
	for i := start + 1; i < end; i++ {
		line := visible[i]
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, ">") {
			continue
		}
		content, isItem := mutationListContent(line)
		if !isItem {
			continue
		}
		if len(entries) >= mutationClaimInventoryLimit {
			return entries, true
		}
		id, rest, _ := mutationClaimLabel(content)
		entries = append(entries, mutationEntry{line: i + 1, id: id, description: strings.TrimSpace(rest) != ""})
	}
	return entries, false
}

// mutationHeading reads one visible line as a level 1-3 ATX heading with
// Markdown's permitted indentation: zero to three ASCII spaces. A tab or four
// spaces before the hashes is not a heading.
func mutationHeading(line string) (string, int, bool) {
	unindented, ok := mutationUnindent(line)
	if !ok {
		return "", 0, false
	}
	return lintHeading(unindented)
}

// mutationHeadingPrefix is mutationHeading for the heading level alone.
func mutationHeadingPrefix(line string) (int, bool) {
	unindented, ok := mutationUnindent(line)
	if !ok {
		return 0, false
	}
	return lintHeadingPrefix(unindented)
}

// mutationUnindent drops Markdown's permitted heading indentation, zero to
// three ASCII spaces. It reports false when a tab or four or more spaces
// precede the content.
func mutationUnindent(line string) (string, bool) {
	indent := 0
	for indent < len(line) && indent < 4 && line[indent] == ' ' {
		indent++
	}
	if indent > 3 {
		return "", false
	}
	return line[indent:], true
}

// findMutationResultSection locates the first level 1-3 heading that matches
// the Expected result forms, and returns the body range of that section. As
// with findTypeSection, the first match wins.
func findMutationResultSection(visible []string, aliases map[string][]string) (int, int, bool) {
	for i, line := range visible {
		title, level, ok := mutationHeading(line)
		if !ok || !BriefSectionTitleMatches(title, "Expected result", aliases) {
			continue
		}
		return i, mutationSectionEnd(visible, i, level), true
	}
	return 0, 0, false
}

// findMutationSection locates the first level 1-3 heading matching the
// Mutations forms, English or Portuguese, and returns its body range. It is
// findTypeSection's matching rule over the visible lines: the shared helper
// reads raw lines, so a heading inside a comment would open the section there.
func findMutationSection(visible []string) (int, int, bool) {
	want := []string{normalizeBriefHeading(mutationSectionSpec.title), normalizeBriefHeading(mutationSectionSpec.synonym)}
	for i, line := range visible {
		title, level, ok := mutationHeading(line)
		if !ok || !typeSectionTitleMatches(title, want) {
			continue
		}
		return i, mutationSectionEnd(visible, i, level), true
	}
	return 0, 0, false
}

// mutationSectionEnd bounds a section opened at start with the given heading
// level: the next heading of the same level or higher, or the end of the body.
func mutationSectionEnd(visible []string, start, level int) int {
	for i := start + 1; i < len(visible); i++ {
		if gotLevel, ok := mutationHeadingPrefix(visible[i]); ok && gotLevel <= level {
			return i
		}
	}
	return len(visible)
}

// mutationSectionNAOnly reports the section's visible content when it is only
// valid `n/a: <reason>` lines: how many there are and the first one's one-based
// line. Blank lines and hidden lines (fenced code, comments, indented code) do
// not count; any other visible line means the section holds real content, and
// the answer is zero.
func mutationSectionNAOnly(visible []string, start, end int) (count, first int) {
	for i := start + 1; i < end; i++ {
		if strings.TrimSpace(visible[i]) == "" {
			continue
		}
		if !mutationLineNA(visible[i]) {
			return 0, 0
		}
		count++
		if first == 0 {
			first = i + 1
		}
	}
	return count, first
}

// mutationSectionWholeNA reports whether the section's only visible content is
// exactly one `n/a: <reason>` line with a valid reason: the marker that can
// exempt a whole section. Several markers are not one exemption.
func mutationSectionWholeNA(visible []string, start, end int) bool {
	count, _ := mutationSectionNAOnly(visible, start, end)
	return count == 1
}

// mutationLineNA reports whether line is a standalone `n/a: <reason>` with a
// valid reason: the marker that can exempt a whole section.
func mutationLineNA(line string) bool {
	trimmed := strings.TrimSpace(line)
	return strings.HasPrefix(trimmed, "n/a:") && naReasonValid(strings.TrimPrefix(trimmed, "n/a:"))
}

// mutationListContent returns the content of one Markdown list item. A bare
// marker, or one followed only by blanks, is not an entry.
func mutationListContent(line string) (string, bool) {
	match := mutationListPattern.FindStringSubmatch(line)
	if match == nil || strings.TrimSpace(match[1]) == "" {
		return "", false
	}
	return match[1], true
}

// mutationClaimLabel splits the leading claim label of a list item's content.
// attempted reports that the item opens with a bracketed token that tries to
// be a claim ID (E or e, then the end, a digit, a sign or a blank); id is the
// canonical ID only when the token is exactly E<positive decimal>. rest is the
// content after the label, or the whole content when there is none.
func mutationClaimLabel(content string) (id, rest string, attempted bool) {
	match := mutationLabelPattern.FindStringSubmatchIndex(content)
	if match == nil {
		return "", content, false
	}
	token := content[match[2]:match[3]]
	if !mutationClaimIDAttempt(token) {
		return "", content, false
	}
	rest = content[match[1]:]
	if mutationClaimIDPattern.MatchString(token) {
		id = token
	}
	return id, rest, true
}

// mutationClaimIDAttempt reports whether a bracketed token tries to be a claim
// ID. A token starting with another letter, like [note] or [Example], is
// ordinary description text, not a malformed ID.
func mutationClaimIDAttempt(token string) bool {
	if token == "" || (token[0] != 'E' && token[0] != 'e') {
		return false
	}
	if len(token) == 1 {
		return true
	}
	switch {
	case token[1] >= '0' && token[1] <= '9':
		return true
	case token[1] == '+' || token[1] == '-' || token[1] == ' ' || token[1] == '\t':
		return true
	}
	return false
}
