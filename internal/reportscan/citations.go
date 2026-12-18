package reportscan

import (
	"strconv"
	"strings"
)

// Citation is one backticked `path:line` or `path:start-end` claim of a
// report, outside fenced code and HTML comments: the tree-relative path,
// the claimed one-based line span and the one-based report line carrying
// it. Raw is the span as written, without the backticks. An extensionless
// path (Makefile, LICENSE) is a candidate here; whether it is checked
// depends on the worktree, so callers that warn must apply the existence
// rule of the citation check (a token with no dot and no slash that is
// not a file in the tree, such as localhost:8080, stays silent).
type Citation struct {
	Path       string
	Start, End int
	ReportLine int
	Raw        string
}

// Citations parses every backticked file:line claim of a report, in report
// order. A span is a citation when its path is a tree-relative file path
// (the same rule as an explicit evidence reference: no leading slash, no
// "..", "." or ".git" component, no backslash or colon), the path carries
// no whitespace (a space or a tab anywhere in the path part, leading or
// trailing included, marks the span a command rather than a citation of
// its last word: a backticked `go test ./x -run Y foo.go:12` is not a
// citation of foo.go), and the part after the final colon is a bare
// positive decimal or a positive decimal range with end >= start. Absolute
// paths and parent-relative paths are outside the worktree and are
// ignored, never read. Spans inside fenced
// code or HTML comments (including a comment that opens and closes on
// the citation's own line) are ignored, and so are the explicit
// Test/Mutation reference entries, which the evidence audit already
// checks. Parsing reads no file.
func Citations(text string) []Citation {
	var out []Citation
	walker := sectionWalker{}
	reportLine := 0
	for raw := range strings.SplitSeq(text, "\n") {
		reportLine++
		wasInComment := walker.inComment
		_, content := walker.advance(raw)
		if !content {
			continue
		}
		line, visible := visibleCitationLine(strings.TrimSuffix(raw, "\r"), wasInComment)
		if !visible {
			continue
		}
		if isExplicitEvidenceLine(line) {
			continue
		}
		for _, span := range backtickSpans(line) {
			if cit, ok := parseCitation(span); ok {
				cit.ReportLine = reportLine
				out = append(out, cit)
			}
		}
	}
	return out
}

// VisibleLines returns the report lines outside fenced code, with HTML
// comment spans removed (the same masking Citations applies): a line that
// opens a comment hides the rest of that span, text after a carried
// comment closes is visible again, and fence markers or fenced lines
// yield nothing. It lets callers scan cited paths without warning on a
// path quoted inside a fence or a comment (SOH-430 correction, F5).
func VisibleLines(text string) []string {
	out := []string{}
	walker := sectionWalker{}
	for raw := range strings.SplitSeq(text, "\n") {
		wasInComment := walker.inComment
		_, content := walker.advance(raw)
		if !content {
			continue
		}
		line, visible := visibleCitationLine(strings.TrimSuffix(raw, "\r"), wasInComment)
		if !visible {
			continue
		}
		out = append(out, line)
	}
	return out
}

// visibleCitationLine strips HTML comment spans from one content line for
// the citation scan only (the shared walker and its other scans keep
// their baseline behavior): a line that opens a comment hides the rest
// of the line, a same-line comment hides only its own span, and text
// after the close of a comment carried from an earlier line is visible
// again. visible is false when the line holds no visible text at all.
func visibleCitationLine(line string, wasInComment bool) (string, bool) {
	if wasInComment {
		end := strings.Index(line, "-->")
		if end < 0 {
			return "", false
		}
		line = line[end+3:]
	}
	for {
		open := strings.Index(line, "<!--")
		if open < 0 {
			return line, true
		}
		close := strings.Index(line[open+4:], "-->")
		if close < 0 {
			return line[:open], true
		}
		line = line[:open] + line[open+4+close+3:]
	}
}

// isExplicitEvidenceLine reports whether line is an explicit test or
// mutation reference entry, already audited by EvidenceReferences.
func isExplicitEvidenceLine(line string) bool {
	trim := strings.TrimSpace(line)
	return strings.HasPrefix(trim, evidenceTestMarker) || strings.HasPrefix(trim, evidenceMutationMarker)
}

// backtickSpans returns the contents of every backticked span of line,
// in order, single or double backticks alike: an opening run of n
// backticks closes at the next run of exactly n. An unterminated run
// ends the scan.
func backtickSpans(line string) []string {
	var out []string
	for {
		open := strings.IndexByte(line, '`')
		if open < 0 {
			return out
		}
		run := 1
		for open+run < len(line) && line[open+run] == '`' {
			run++
		}
		rest := line[open+run:]
		closeAt := -1
		for i := 0; i < len(rest); {
			if rest[i] != '`' {
				i++
				continue
			}
			j := i + 1
			for j < len(rest) && rest[j] == '`' {
				j++
			}
			if j-i == run {
				closeAt = i
				break
			}
			i = j
		}
		if closeAt < 0 {
			return out
		}
		out = append(out, rest[:closeAt])
		line = rest[closeAt+run:]
	}
}

// parseCitation parses one backtick span as `path:line` or
// `path:start-end`. Anything else — a bare word, a URL, a host:port, a
// command whose path part carries whitespace (SOH-804), a range spelled
// backwards — is not a citation.
func parseCitation(span string) (Citation, bool) {
	colon := strings.LastIndexByte(span, ':')
	if colon <= 0 || colon == len(span)-1 {
		return Citation{}, false
	}
	path, spec := span[:colon], span[colon+1:]
	// SOH-804 stage 2: a path part carrying whitespace is a backticked
	// command, not a citation of its last word. The check lives here, not
	// in the shared validEvidencePath, which the explicit evidence
	// references keep unchanged.
	if strings.ContainsAny(path, " \t") {
		return Citation{}, false
	}
	if !validEvidencePath(path) {
		return Citation{}, false
	}
	startText, endText, hasRange := strings.Cut(spec, "-")
	start, ok := citationLine(startText)
	if !ok {
		return Citation{}, false
	}
	end := start
	if hasRange {
		if end, ok = citationLine(endText); !ok || end < start {
			return Citation{}, false
		}
	}
	return Citation{Path: path, Start: start, End: end, Raw: span}, true
}

// citationLine parses a bare positive decimal line number.
func citationLine(text string) (int, bool) {
	if text == "" {
		return 0, false
	}
	for i := 0; i < len(text); i++ {
		if text[i] < '0' || text[i] > '9' {
			return 0, false
		}
	}
	n, err := strconv.Atoi(text)
	if err != nil || n < 1 {
		return 0, false
	}
	return n, true
}
