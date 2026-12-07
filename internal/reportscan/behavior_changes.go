package reportscan

import (
	"regexp"
	"strconv"
	"strings"
)

// BehaviorChangeCitation is one explicit behavior-change disclosure: the
// repo-relative path and canonical positive old-side line read from the
// backticks, and the report line as written (trimmed of surrounding whitespace
// and CR). The path is literal: it is never opened, and the description is
// never executed.
type BehaviorChangeCitation struct {
	Path    string
	OldLine int
	Line    string
}

// BehaviorChangeCitationsResult is the parsed ## Behavior changes section:
// whether the section exists, the explicit citations de-duplicated in report
// order, and whether an attempted bullet entry after the inspection bound was
// left unread. Truncated is separate from an empty citation list on purpose: a
// later consumer can tell unavailable disclosure evidence from a missing
// citation.
type BehaviorChangeCitationsResult struct {
	Found     bool
	Citations []BehaviorChangeCitation
	Truncated bool
}

// behaviorEntryBulletRE is a dash bullet at the entry indentation. It is the
// only marker an entry can use; a star or plus bullet is a list line without
// the form, not an attempted entry.
var behaviorEntryBulletRE = regexp.MustCompile(`^ {0,3}-[ \t]+`)

// maxBehaviorChangeEntries bounds how many attempted bullet entries the reader
// inspects: the 129th attempt is reported as truncation and never parsed.
const maxBehaviorChangeEntries = 128

// behaviorLineWalker tracks the fenced code block, indented code and HTML
// comment state of a report while the Behavior changes section is read. It is
// local to this reader so the shared section walker keeps its behavior.
type behaviorLineWalker struct {
	inFence   bool
	fenceChar byte
	fenceLen  int
	inComment bool
}

// advance updates the walker for one report line (without its line ending) and
// reports whether the line is visible content: not inside a fenced code block,
// an indented code line, or an HTML comment that started earlier or opens here.
func (w *behaviorLineWalker) advance(line string) bool {
	if w.inFence {
		if close := fenceClose.FindStringSubmatch(line); close != nil && close[1][0] == w.fenceChar && len(close[1]) >= w.fenceLen {
			w.inFence = false
		}
		return false
	}
	if w.inComment {
		// A line that starts hidden stays hidden even when the comment closes
		// midway, but every transition is followed so a consecutive
		// "--><!--" leaves the walker inside the second comment.
		w.scanComments(line)
		return false
	}
	if behaviorIndentedCode(line) {
		return false
	}
	if open := fenceOpen.FindStringSubmatch(line); open != nil {
		w.inFence, w.fenceChar, w.fenceLen = true, open[1][0], len(open[1])
		return false
	}
	w.scanComments(line)
	return true
}

// scanComments follows every HTML comment transition on the line in order.
func (w *behaviorLineWalker) scanComments(line string) {
	for i := 0; i < len(line); {
		if w.inComment {
			end := strings.Index(line[i:], "-->")
			if end < 0 {
				return
			}
			w.inComment = false
			i += end + 3
			continue
		}
		open := strings.Index(line[i:], "<!--")
		if open < 0 {
			return
		}
		w.inComment = true
		i += open + 4
	}
}

// behaviorIndentedCode reports a line indented four columns or more: four
// leading spaces, or tabs expanded to the next multiple of four.
func behaviorIndentedCode(line string) bool {
	width := 0
	for i := 0; i < len(line); i++ {
		switch line[i] {
		case ' ':
			width++
		case '\t':
			width += 4 - width%4
		default:
			return width >= 4
		}
	}
	return false
}

// BehaviorChangeCitations reads the explicit disclosures under the level-two
// "## Behavior changes" section: bullet entries of the form
//
//   - `path/to/file.go:12`: description of the behavior change
//
// outside fenced and indented code and HTML comments. The heading is
// case-insensitive with an optional closing hash sequence, and the section
// ends at the next visible level-one or level-two heading. Entries and
// headings take zero to three leading ASCII spaces. The backticked content is
// a single repo-relative slash-separated path and a canonical positive
// old-side line, split at the final colon, so ordinary file names with spaces
// work; absolute paths, traversal components and backslashes are rejected. The
// description must be nonblank. The reader is pure: it opens no path and runs
// no description text. Pairs are returned literally and de-duplicated in
// report order; at most 128 attempted entries are inspected. A missing
// section, an empty section and an "n/a" line yield no citations.
func BehaviorChangeCitations(text string) BehaviorChangeCitationsResult {
	out := BehaviorChangeCitationsResult{Citations: []BehaviorChangeCitation{}}
	if text == "" {
		return out
	}
	walker := behaviorLineWalker{}
	inSection := false
	attempts := 0
	seen := map[struct {
		path string
		line int
	}]bool{}
	for _, raw := range strings.Split(text, "\n") {
		line := strings.TrimSuffix(raw, "\r")
		if !walker.advance(line) {
			continue
		}
		if heading := limitHeadingRE.FindStringSubmatch(line); heading != nil {
			if level := len(heading[1]); level <= 2 {
				inSection = level == 2 && lowerASCII(strings.TrimSpace(heading[2])) == "behavior changes"
				if inSection {
					out.Found = true
				}
			}
			continue
		}
		if !inSection || !behaviorEntryBulletRE.MatchString(line) {
			continue
		}
		attempts++
		if attempts > maxBehaviorChangeEntries {
			out.Truncated = true
			break
		}
		citation, ok := parseBehaviorChangeCitation(line)
		if !ok {
			continue
		}
		key := struct {
			path string
			line int
		}{citation.Path, citation.OldLine}
		if seen[key] {
			continue
		}
		seen[key] = true
		out.Citations = append(out.Citations, citation)
	}
	return out
}

// parseBehaviorChangeCitation reads one entry line: a dash bullet, one
// backticked literal, a colon and a nonblank description.
func parseBehaviorChangeCitation(line string) (BehaviorChangeCitation, bool) {
	bullet := behaviorEntryBulletRE.FindStringIndex(line)
	if bullet == nil {
		return BehaviorChangeCitation{}, false
	}
	body := strings.TrimSpace(line[bullet[1]:])
	if body == "" || body[0] != '`' {
		return BehaviorChangeCitation{}, false
	}
	end := strings.IndexByte(body[1:], '`')
	if end < 0 {
		return BehaviorChangeCitation{}, false
	}
	content := body[1 : 1+end]
	rest := body[2+end:]
	if rest == "" || rest[0] != ':' || strings.TrimSpace(rest[1:]) == "" {
		return BehaviorChangeCitation{}, false
	}
	colon := strings.LastIndexByte(content, ':')
	if colon <= 0 {
		return BehaviorChangeCitation{}, false
	}
	oldLine, ok := canonicalPositiveLine(content[colon+1:])
	if !ok {
		return BehaviorChangeCitation{}, false
	}
	path := content[:colon]
	if !repoRelativeCitationPath(path) {
		return BehaviorChangeCitation{}, false
	}
	return BehaviorChangeCitation{Path: path, OldLine: oldLine, Line: strings.TrimSpace(line)}, true
}

// canonicalPositiveLine accepts only the decimal form of a positive integer
// with no sign and no leading zeros.
func canonicalPositiveLine(value string) (int, bool) {
	if value == "" || value[0] == '0' {
		return 0, false
	}
	for i := 0; i < len(value); i++ {
		if value[i] < '0' || value[i] > '9' {
			return 0, false
		}
	}
	line, err := strconv.Atoi(value)
	if err != nil || line < 1 {
		return 0, false
	}
	return line, true
}

// repoRelativeCitationPath accepts a nonempty slash-separated path with no
// backslash, no absolute form (a leading slash or a drive letter) and no empty,
// current-directory or parent-directory component. The path is kept literally.
func repoRelativeCitationPath(path string) bool {
	if path == "" || strings.HasPrefix(path, "/") || strings.Contains(path, `\`) {
		return false
	}
	if len(path) >= 2 && path[1] == ':' && isASCIILetter(path[0]) {
		return false
	}
	for _, part := range strings.Split(path, "/") {
		if part == "" || part == "." || part == ".." {
			return false
		}
	}
	return true
}

func isASCIILetter(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z')
}
