package reportscan

import "strings"

// commentReader is the one HTML comment rule of the report readers. A comment
// goes from its opening to the next close and hides everything between them,
// empty lines, headings, fences and backticks included. Two openings are plain
// text, because reports write about comments:
//
//   - an opening inside a complete inline code span;
//   - an opening without a close of its own: the end of the text, or another
//     opening, comes before the next close. So the completion marker on the
//     last line never closes an opening above it.
//
// The caller passes every line of the text in order, to mask or to skip, and
// keeps its own rule for the lines where no comment can open (fences,
// indented code). ReviewHeader does not use it: see headerLines.
type commentReader struct {
	// closed holds the offsets of the openings that have a close of their own.
	closed []int
	// at is the offset of the next line in the text.
	at        int
	inComment bool
	// carried says that the last line is hidden from its start to its end by a
	// comment from an earlier line.
	carried bool
	hidden  []behaviorSpan
}

func newCommentReader(text string) commentReader {
	return commentReader{closed: closedOpenings(text)}
}

// closedOpenings returns the offsets of the openings that are followed by a
// close before another opening. It reads the text once: both markers hold
// "--", and each step goes past the one it found.
func closedOpenings(text string) []int {
	var closed []int
	pending := -1
	for i := 0; ; {
		next := strings.Index(text[i:], "--")
		if next < 0 {
			return closed
		}
		i += next
		switch {
		case i >= 2 && text[i-2:i] == "<!":
			pending = i - 2
			i += 2
		case strings.HasPrefix(text[i+2:], ">"):
			if pending >= 0 {
				closed = append(closed, pending)
				pending = -1
			}
			i += 3
		default:
			i++
		}
	}
}

// skip passes over a line where no comment can open or close.
func (c *commentReader) skip(raw string) { c.at += len(raw) + 1 }

// mask returns the line with every byte of a comment replaced by
// behaviorHidden, and follows every transition in order: a line can close a
// comment and open the next one. The final CR is dropped from a line that
// starts visible.
func (c *commentReader) mask(raw string) string {
	base := c.at
	c.at += len(raw) + 1
	c.hidden = c.hidden[:0]
	c.carried = c.inComment
	line := raw
	if !c.inComment {
		line = strings.TrimRight(raw, "\r")
		if !strings.Contains(line, "<!--") {
			return line
		}
	}
	// A run of n backticks opens a code span only when a later run of exactly
	// n closes it. The closers are computed once per line, so the scan stays
	// linear in its length.
	runs := behaviorBacktickRuns(line)
	closing := behaviorEqualRunClosers(runs)
	from, run := 0, 0
	for i := 0; i < len(line); {
		if c.inComment {
			end := strings.Index(line[i:], "-->")
			if end < 0 {
				break
			}
			i += end + 3
			c.hidden = append(c.hidden, behaviorSpan{from, i})
			c.inComment, c.carried = false, false
			continue
		}
		for run < len(runs) && runs[run].start < i {
			run++
		}
		if run < len(runs) && runs[run].start == i {
			if close := closing[run]; close >= 0 {
				run = close
			}
			i = runs[run].start + runs[run].length
			run++
			continue
		}
		if strings.HasPrefix(line[i:], "<!--") {
			if c.closes(base + i) {
				c.inComment, from = true, i
			}
			i += 4
			continue
		}
		i++
	}
	if c.inComment {
		c.hidden = append(c.hidden, behaviorSpan{from, len(line)})
	}
	if len(c.hidden) == 0 {
		return line
	}
	masked := []byte(line)
	for _, span := range c.hidden {
		for i := span.start; i < span.end; i++ {
			masked[i] = behaviorHidden
		}
	}
	return string(masked)
}

// closes reports whether the opening at this offset has a close of its own.
// The offsets are asked in order.
func (c *commentReader) closes(offset int) bool {
	for len(c.closed) > 0 && c.closed[0] < offset {
		c.closed = c.closed[1:]
	}
	return len(c.closed) > 0 && c.closed[0] == offset
}

// visible returns the line that mask read last, given as mask returned it,
// without its comments. ok is false when a comment carries the whole line.
func (c *commentReader) visible(masked string) (line string, ok bool) {
	if c.carried {
		return "", false
	}
	if len(c.hidden) == 0 {
		return masked, true
	}
	var out strings.Builder
	from := 0
	for _, span := range c.hidden {
		out.WriteString(masked[from:span.start])
		from = span.end
	}
	out.WriteString(masked[from:])
	return out.String(), true
}

// MaskedLines returns one entry for each line of strings.Split(text, "\n"):
// the line with its HTML comments masked by NUL bytes, as FindingLines returns
// it, or an empty string for a fence line and a line inside a fence. A reader
// outside this package uses it instead of a copy of the fence and comment
// rules.
func MaskedLines(text string) []string {
	out := make([]string, 0, strings.Count(text, "\n")+1)
	walker := newSectionWalker(text)
	for raw := range strings.SplitSeq(text, "\n") {
		walker.advance(raw)
		out = append(out, walker.scanLine)
	}
	return out
}
