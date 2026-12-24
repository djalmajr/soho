package reportscan

import (
	"strconv"
	"strings"
	"unicode"
)

// EvidenceReference is one explicit test or mutation reference of a report:
// the kind ("test" or "mutation"), the tree-relative source path and line it
// names, the test name of a test reference (empty for a mutation), and the
// one-based report line that carries it.
type EvidenceReference struct {
	Kind       string
	Path       string
	Line       int
	Test       string
	ReportLine int
}

// EvidenceReferenceSet is the explicit references of a report in report
// order, the one-based report lines of the malformed explicit entries in the
// correct section, and whether more explicit entries were present than the
// processed limit.
type EvidenceReferenceSet struct {
	References     []EvidenceReference
	MalformedLines []int
	Truncated      bool
}

// evidenceReferenceLimit bounds the explicit entries processed, valid or
// malformed; a further one only marks truncation.
const evidenceReferenceLimit = 64

// The entry markers of the two reference sections, without the trailing
// space the grammar requires.
const (
	evidenceTestMarker     = "- Test reference:"
	evidenceMutationMarker = "- Mutation reference:"
)

type evidenceSection uint8

const (
	evidenceOutside evidenceSection = iota
	evidenceTests
	evidenceMutations
)

// EvidenceReferences parses the explicit file/line claims of a report, in
// the exact forms
//
//   - Test reference: `relative/path:123` → `test name`
//   - Mutation reference: `relative/path:123`
//
// as column-zero lines under a column-zero level-two "## Tests and checks"
// or "## Mutations" heading (the title matches case-insensitively). The
// spaces and markers are literal. The section ends at the next ATX Markdown
// heading, nested ones included. Fenced code and HTML comments are ignored
// through the shared section walker, and so are quoted or indented lines,
// prose, markers in the wrong section and reports without the sections.
// Lines are split on "\n" and a final CR is trimmed for CRLF input. A source
// path is a non-empty slash-separated tree-relative path with no backslash,
// colon or control character, no leading slash, and no empty, "." , ".." or
// ".git" (case-insensitive) component; the line after its final colon is a
// bare positive decimal that fits an int. A test name is non-empty, without
// control characters or surrounding whitespace. Parsing reads no file: the
// named paths are never opened.
func EvidenceReferences(text string) EvidenceReferenceSet {
	var out EvidenceReferenceSet
	walker := sectionWalker{}
	section := evidenceOutside
	entries := 0
	// SplitSeq walks the lines without allocating a slice of all of them:
	// a report may be large, and only the entries are kept.
	reportLine := 0
	for raw := range strings.SplitSeq(text, "\n") {
		reportLine++
		// Inside a comment, a fence marker is just text, even on the
		// line that closes the comment, which can also open the next one.
		if walker.inComment {
			_, walker.inComment = commentSpan(raw, true)
			continue
		}
		_, content := walker.advance(raw)
		if walker.hiddenLine {
			continue
		}
		line := strings.TrimSuffix(raw, "\r")
		level, title, columnZero, heading := evidenceHeading(line)
		if walker.inFence || (!content && !heading) {
			continue
		}
		if heading {
			switch {
			case columnZero && level == 2 && lowerASCII(title) == "tests and checks":
				section = evidenceTests
			case columnZero && level == 2 && lowerASCII(title) == "mutations":
				section = evidenceMutations
			default:
				section = evidenceOutside
			}
			continue
		}
		kind, rest, ok := evidenceEntry(line, section)
		if !ok {
			continue
		}
		if entries >= evidenceReferenceLimit {
			out.Truncated = true
			break
		}
		entries++
		ref, valid := parseEvidenceReference(kind, rest)
		if !valid {
			out.MalformedLines = append(out.MalformedLines, reportLine)
			continue
		}
		ref.ReportLine = reportLine
		out.References = append(out.References, ref)
	}
	return out
}

// evidenceHeading matches an ATX Markdown heading: up to three spaces of
// indentation (four is code), one to six "#" followed by a space, a tab or
// the end of the line, an optional closing sequence, and the title.
// columnZero reports that the heading starts at column zero, which the two
// section titles require; the title is trimmed and has its closing sequence
// removed.
func evidenceHeading(line string) (level int, title string, columnZero, ok bool) {
	indent := 0
	for indent < len(line) && line[indent] == ' ' {
		indent++
	}
	if indent > 3 {
		return 0, "", false, false
	}
	end := indent
	for end < len(line) && end-indent < 6 && line[end] == '#' {
		end++
	}
	level = end - indent
	if level == 0 || (end < len(line) && line[end] != ' ' && line[end] != '\t') {
		return 0, "", false, false
	}
	return level, evidenceHeadingTitle(line[end:]), indent == 0, true
}

// evidenceHeadingTitle trims a heading's title and drops a closing sequence
// of "#": a final run of hashes preceded by a space or tab (or the whole
// title), as Markdown reads it.
func evidenceHeadingTitle(rest string) string {
	title := strings.TrimSpace(rest)
	if trimmed := strings.TrimRight(title, "#"); trimmed != title {
		if trimmed == "" || strings.HasSuffix(trimmed, " ") || strings.HasSuffix(trimmed, "\t") {
			title = strings.TrimSpace(trimmed)
		}
	}
	return title
}

// evidenceEntry reports whether line carries the explicit entry marker of
// the section, and the text after the marker: a wrong-section marker is not
// an entry, and the returned text still starts with the literal space the
// grammar requires.
func evidenceEntry(line string, section evidenceSection) (kind, rest string, ok bool) {
	var marker string
	switch section {
	case evidenceTests:
		kind, marker = "test", evidenceTestMarker
	case evidenceMutations:
		kind, marker = "mutation", evidenceMutationMarker
	default:
		return "", "", false
	}
	if line == marker {
		return kind, "", true
	}
	if !strings.HasPrefix(line, marker+" ") {
		return "", "", false
	}
	return kind, line[len(marker):], true
}

// parseEvidenceReference parses the text after an entry marker, one space
// included. A test reference needs the quoted location, the literal " → "
// and a quoted test name; a mutation reference is only the quoted location.
func parseEvidenceReference(kind, rest string) (EvidenceReference, bool) {
	if !strings.HasPrefix(rest, " ") {
		return EvidenceReference{}, false
	}
	location, tail, ok := evidenceQuoted(rest[1:])
	if !ok {
		return EvidenceReference{}, false
	}
	path, line, ok := parseEvidenceLocation(location)
	if !ok {
		return EvidenceReference{}, false
	}
	ref := EvidenceReference{Kind: kind, Path: path, Line: line}
	if kind == "mutation" {
		return ref, tail == ""
	}
	const arrow = " → "
	if !strings.HasPrefix(tail, arrow) {
		return EvidenceReference{}, false
	}
	name, tail, ok := evidenceQuoted(tail[len(arrow):])
	if !ok || tail != "" || !validEvidenceTestName(name) {
		return EvidenceReference{}, false
	}
	ref.Test = name
	return ref, true
}

// evidenceQuoted reads one backtick-delimited field at the start of s and
// returns its content and the text after the closing backtick.
func evidenceQuoted(s string) (value, rest string, ok bool) {
	if !strings.HasPrefix(s, "`") {
		return "", "", false
	}
	end := strings.IndexByte(s[1:], '`')
	if end < 0 {
		return "", "", false
	}
	return s[1 : 1+end], s[2+end:], true
}

// parseEvidenceLocation splits a path:line claim at its final colon. The
// path follows validEvidencePath and the line is a bare positive decimal
// that fits an int.
func parseEvidenceLocation(text string) (string, int, bool) {
	colon := strings.LastIndexByte(text, ':')
	if colon <= 0 || colon == len(text)-1 {
		return "", 0, false
	}
	path, number := text[:colon], text[colon+1:]
	if !validEvidencePath(path) {
		return "", 0, false
	}
	for i := 0; i < len(number); i++ {
		if number[i] < '0' || number[i] > '9' {
			return "", 0, false
		}
	}
	line, err := strconv.Atoi(number)
	if err != nil || line < 1 {
		return "", 0, false
	}
	return path, line, true
}

// validEvidencePath accepts a non-empty slash-separated tree-relative path:
// no backslash, colon or control character, no leading slash, and no empty,
// "." , ".." or ".git" (case-insensitive) component. Ordinary spaces inside a
// component are allowed.
func validEvidencePath(path string) bool {
	if path == "" || strings.HasPrefix(path, "/") || strings.ContainsAny(path, "\\:") {
		return false
	}
	if strings.IndexFunc(path, unicode.IsControl) >= 0 {
		return false
	}
	for _, component := range strings.Split(path, "/") {
		if component == "" || component == "." || component == ".." || strings.EqualFold(component, ".git") {
			return false
		}
	}
	return true
}

// validEvidenceTestName accepts a non-empty name with no control character
// and no surrounding whitespace.
func validEvidenceTestName(name string) bool {
	return name != "" && strings.TrimSpace(name) == name && strings.IndexFunc(name, unicode.IsControl) < 0
}
