package reportscan

import (
	"regexp"
	"strconv"
	"strings"
)

// BehaviorChangeCitation is one explicit behavior-change disclosure: the
// repo-relative path and canonical positive line read from the backticks, and
// the report line as written (trimmed of surrounding whitespace and CR). The
// line is the one before the change, except for a disabled test, where it is
// the line of the skip after it; the reader cannot tell them apart and stores both in
// OldLine. The path is literal: it is never opened, and the description is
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

// behaviorEntryBulletRE is a dash bullet at the entry indentation. Only a dash
// can introduce a citation; a star or plus bullet is an attempt without the
// citation form.
var behaviorEntryBulletRE = regexp.MustCompile(`^ {0,3}-[ \t]+`)

// behaviorAttemptBulletRE is any Markdown list bullet at the entry
// indentation. Every match consumes one bounded attempt, even when the entry is
// malformed, because the inventory counts attempted entries, not citations.
var behaviorAttemptBulletRE = regexp.MustCompile(`^ {0,3}[-*+][ \t]+`)

// maxBehaviorChangeEntries bounds how many attempted bullet entries the reader
// inspects: the 129th attempt is reported as truncation and never parsed.
const maxBehaviorChangeEntries = 128

// behaviorHidden marks a byte of a masked line that belongs to an HTML comment
// outside an inline code span.
const behaviorHidden byte = 0

// behaviorLineWalker tracks the fenced code block, indented code and HTML
// comment state of a report while the Behavior changes section is read. It is
// local to this reader so the shared section walker keeps its behavior.
type behaviorLineWalker struct {
	inFence   bool
	fenceChar byte
	fenceLen  int
	inComment bool
}

// behaviorSpan is a half-open byte range of a report line.
type behaviorSpan struct {
	start int
	end   int
}

// advance updates the walker for one report line (without its line ending) and
// reports whether the line starts visible together with the line where every
// HTML comment outside a complete inline code span is masked by behaviorHidden.
// Comment delimiters inside a code span stay literal, and a backtick run
// without an equal-length closing run stays literal too.
func (w *behaviorLineWalker) advance(line string) (bool, string) {
	if w.inFence {
		if close := fenceClose.FindStringSubmatch(line); close != nil && close[1][0] == w.fenceChar && len(close[1]) >= w.fenceLen {
			w.inFence = false
		}
		return false, ""
	}
	startsHidden := w.inComment
	if !startsHidden {
		if behaviorIndentedCode(line) {
			return false, ""
		}
		if open := fenceOpen.FindStringSubmatch(line); open != nil {
			w.inFence, w.fenceChar, w.fenceLen = true, open[1][0], len(open[1])
			return false, ""
		}
	}
	return !startsHidden, w.maskComments(line)
}

// behaviorBacktickRun is one maximal backtick run of a line.
type behaviorBacktickRun struct {
	start  int
	length int
}

// maskComments replaces every HTML comment on the line outside a complete
// inline code span with behaviorHidden and follows every transition in order,
// so consecutive "--><!--" sequences leave the walker in the second comment. A
// run of n backticks opens a span only when a later run of exactly n backticks
// closes it; the next equal run of each length is precomputed, so the scan
// stays linear in the line length even with many unmatched runs.
func (w *behaviorLineWalker) maskComments(line string) string {
	runs := behaviorBacktickRuns(line)
	closing := behaviorEqualRunClosers(runs)
	hiddenFrom := -1
	if w.inComment {
		hiddenFrom = 0
	}
	var hidden []behaviorSpan
	run := 0
	for i := 0; i < len(line); {
		if w.inComment {
			end := strings.Index(line[i:], "-->")
			if end < 0 {
				break
			}
			w.inComment = false
			i += end + 3
			hidden = append(hidden, behaviorSpan{hiddenFrom, i})
			hiddenFrom = -1
			continue
		}
		for run < len(runs) && runs[run].start < i {
			run++
		}
		if run < len(runs) && runs[run].start == i {
			if close := closing[run]; close >= 0 {
				i = runs[close].start + runs[close].length
				run = close + 1
			} else {
				i += runs[run].length
				run++
			}
			continue
		}
		if strings.HasPrefix(line[i:], "<!--") {
			w.inComment = true
			hiddenFrom = i
			i += 4
			continue
		}
		i++
	}
	if w.inComment && hiddenFrom >= 0 {
		hidden = append(hidden, behaviorSpan{hiddenFrom, len(line)})
	}
	if len(hidden) == 0 {
		return line
	}
	masked := []byte(line)
	for _, span := range hidden {
		for i := span.start; i < span.end; i++ {
			masked[i] = behaviorHidden
		}
	}
	return string(masked)
}

// behaviorBacktickRuns lists the maximal backtick runs of a line in order.
func behaviorBacktickRuns(line string) []behaviorBacktickRun {
	var runs []behaviorBacktickRun
	for i := 0; i < len(line); {
		if line[i] != '`' {
			i++
			continue
		}
		start := i
		for i < len(line) && line[i] == '`' {
			i++
		}
		runs = append(runs, behaviorBacktickRun{start: start, length: i - start})
	}
	return runs
}

// behaviorEqualRunClosers returns, for each run, the index of the next run with
// the same length, or -1. A run inside a span closed earlier is never an
// opener because the scan skips it.
func behaviorEqualRunClosers(runs []behaviorBacktickRun) []int {
	closing := make([]int, len(runs))
	next := map[int]int{}
	for i := len(runs) - 1; i >= 0; i-- {
		closer, ok := next[runs[i].length]
		if !ok {
			closer = -1
		}
		closing[i] = closer
		next[runs[i].length] = i
	}
	return closing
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
// outside fenced and indented code, HTML comments and complete inline code
// spans. The heading is case-insensitive with an optional closing hash
// sequence, and the section ends at the next visible level-one or level-two
// heading. Entries and headings take zero to three leading ASCII spaces. The
// backticked content is a single repo-relative slash-separated path and a
// canonical positive old-side line, split at the final colon, so ordinary file
// names with spaces work; absolute paths, traversal components and backslashes
// are rejected. The description must have visible nonblank text. The reader is
// pure: it opens no path and runs no description text. Pairs are returned
// literally and de-duplicated in report order; at most 128 attempted entries
// are inspected, counting every visible Markdown dash, star or plus bullet even
// when malformed, while only a dash bullet can yield a citation. A missing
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
		visible, masked := walker.advance(line)
		if !visible {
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
		if !inSection || !behaviorAttemptBulletRE.MatchString(masked) {
			continue
		}
		attempts++
		if attempts > maxBehaviorChangeEntries {
			out.Truncated = true
			break
		}
		citation, ok := parseBehaviorChangeCitation(masked)
		if !ok {
			continue
		}
		citation.Line = strings.TrimSpace(line)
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

// parseBehaviorChangeCitation reads one masked entry line: a dash bullet, one
// backticked literal, a colon and a description with visible text. Comment
// text is masked, so a fully hidden description does not count, and a mask
// inside the backticked literal rejects the entry instead of assembling a
// citation from tokens separated by a comment. The caller restores the
// original source line.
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
	if rest == "" || rest[0] != ':' {
		return BehaviorChangeCitation{}, false
	}
	if strings.TrimSpace(strings.ReplaceAll(rest[1:], string(behaviorHidden), "")) == "" {
		return BehaviorChangeCitation{}, false
	}
	if strings.IndexByte(content, behaviorHidden) >= 0 {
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
	return BehaviorChangeCitation{Path: path, OldLine: oldLine}, true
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
