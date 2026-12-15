package reportscan

import (
	"strconv"
	"strings"
)

// Citation is one backticked `path:line` or `path:start-end` claim of a
// report, outside fenced code and HTML comments: the tree-relative path,
// the claimed one-based line span and the one-based report line carrying
// it. Raw is the span as written, without the backticks.
type Citation struct {
	Path       string
	Start, End int
	ReportLine int
	Raw        string
}

// Citations parses every backticked file:line claim of a report, in report
// order. A span is a citation only when its path is a tree-relative file
// path (the same rule as an explicit evidence reference: no leading slash,
// no "..", "." or ".git" component, no backslash or colon) whose last
// component names a file (it carries a dot), and the part after the final
// colon is a bare positive decimal or a positive decimal range with
// end >= start. Absolute paths and parent-relative paths are outside the
// worktree and are ignored, never read. Spans inside fenced code or HTML
// comments are ignored, and so are the explicit Test/Mutation reference
// entries, which the evidence audit already checks. Parsing reads no file.
func Citations(text string) []Citation {
	var out []Citation
	walker := sectionWalker{}
	reportLine := 0
	for raw := range strings.SplitSeq(text, "\n") {
		reportLine++
		_, content := walker.advance(raw)
		if !content || walker.hiddenLine {
			continue
		}
		line := strings.TrimSuffix(raw, "\r")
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

// isExplicitEvidenceLine reports whether line is an explicit test or
// mutation reference entry, already audited by EvidenceReferences.
func isExplicitEvidenceLine(line string) bool {
	trim := strings.TrimSpace(line)
	return strings.HasPrefix(trim, evidenceTestMarker) || strings.HasPrefix(trim, evidenceMutationMarker)
}

// backtickSpans returns the contents of every single-backtick span of line,
// in order. An unterminated backtick ends the scan.
func backtickSpans(line string) []string {
	var out []string
	for {
		open := strings.IndexByte(line, '`')
		if open < 0 {
			return out
		}
		line = line[open+1:]
		close := strings.IndexByte(line, '`')
		if close < 0 {
			return out
		}
		out = append(out, line[:close])
		line = line[close+1:]
	}
}

// parseCitation parses one backtick span as `path:line` or
// `path:start-end`. Anything else — a bare word, a URL, a host:port, a
// range spelled backwards — is not a citation.
func parseCitation(span string) (Citation, bool) {
	colon := strings.LastIndexByte(span, ':')
	if colon <= 0 || colon == len(span)-1 {
		return Citation{}, false
	}
	path, spec := span[:colon], span[colon+1:]
	if !validEvidencePath(path) {
		return Citation{}, false
	}
	base := path[strings.LastIndexByte(path, '/')+1:]
	if !strings.Contains(base, ".") {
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
