// Package reportscan reads completion and review markers from worker reports.
package reportscan

import (
	"regexp"
	"strconv"
	"strings"
	"unicode"

	"github.com/djalmajr/soho/internal/platform"
)

var (
	blockedScopeRE      = regexp.MustCompile(`blocked-by-scope: (\S.*:[0-9]+ [—–] \S.*)$`)
	blockedScopeLooseRE = regexp.MustCompile(`blocked-by-scope: (\S.*)$`)
	blockedLineRE       = regexp.MustCompile(`:[0-9]+(?:-[0-9]+)?$`)
	blockedLineCandRE   = regexp.MustCompile(`:[0-9]+(?:-[0-9]+)?`)
	partialMarker       = regexp.MustCompile("[`*]*\\[partial\\][`*]*")
	envMarker           = regexp.MustCompile("[`*]*\\[env\\][`*]*")
	doneMarker          = regexp.MustCompile("[`*]*\\[done\\][`*]*")
	skippedMarker       = regexp.MustCompile("[`*]*\\[skipped\\][`*]*")
	decisionMarker      = regexp.MustCompile("[`*]*\\[decision\\][`*]*")
	anyItemState        = regexp.MustCompile(`\[(?:done|partial|env|skipped|decision)\]`)
	stateBefore         = regexp.MustCompile(`^[ \t]*(?:[-*+][ \t]+|[0-9]+\.[ \t]+|#{1,6}[ \t]+|>[ \t]*|\[[ xX]\][ \t]+)?[ \t]*$`)
	cellBefore          = regexp.MustCompile(`\|[ \t]*$`)
	cellAfter           = regexp.MustCompile(`^[ \t]*(?:\||$)`)
	dashBefore          = regexp.MustCompile("[:\\x{2014}\\x{2013}-][`*]*[ \\t]+$")
	fenceOpen           = regexp.MustCompile("^ {0,3}(`{3,}|~{3,})")
	fenceClose          = regexp.MustCompile("^ {0,3}(`{3,}|~{3,})[ \\t\\r]*$")
	anyDone             = regexp.MustCompile(`\[done\]`)
	anySkipped          = regexp.MustCompile(`\[skipped\]`)
	reviewHeaderRE      = regexp.MustCompile(`^findings: ([0-9]+) \(p0 ([0-9]+), p1 ([0-9]+), p2 ([0-9]+), p3 ([0-9]+)\) \| verdict: (pass|fail)$`)
	layerHeadingRE      = regexp.MustCompile(`^#{1,6}[ \t]+`)
	// An ATX heading of level 1 or 2: up to three spaces of indentation
	// (four is code), an optional closing sequence, and an empty title
	// allowed. Setext headings are not recognized (R572).
	limitHeadingRE   = regexp.MustCompile(`^ {0,3}(#{1,2})(?:[ \t]+(.*?))?(?:[ \t]+#+)?[ \t]*$`)
	listItemRE       = regexp.MustCompile(`^(?:[-*+][ \t]+|[0-9]+[.)][ \t]+)`)
	layerBulletRE    = regexp.MustCompile(`^[-*+][ \t]+`)
	ruledOutBulletRE = regexp.MustCompile(`^[-*+][ \t]+`)
	layerNumberRE    = regexp.MustCompile(`^[0-9]+[.)][ \t]+`)
)

// BlockedByScope returns actionable scope markers outside fenced examples
// and the Ruled out section. Only the well-formed form
// `<file>:<line> — <change>` is a marker here: a no-line or no-dash
// spelling stays out of this summary (and therefore out of the verify
// skip that reads it), exactly as before the owned-files warning
// learned the looser forms. A marker quoted inside an inline code span
// is not a marker (SOH-753); a backticked file name after the marker
// still counts. Follow-ups stays on its baseline behavior here.
func BlockedByScope(text string) []string {
	var result []string
	walker := sectionWalker{}
	for _, line := range strings.Split(text, "\n") {
		section, content := walker.advance(line)
		if !content || section == sectionRuledOut {
			continue
		}
		if match := blockedScopeMatch(blockedScopeRE, strings.TrimSpace(line)); match != nil {
			result = append(result, "blocked by scope: "+match[1])
		}
	}
	return result
}

// blockedScopeMatch returns the submatches of the first `re` match whose
// `blocked-by-scope:` starts outside an inline code span on the line, or
// nil. Each occurrence is tried in order anchored at its own start, so a
// quoted marker that the regex would otherwise swallow to the end of the
// line never hides a real marker after the closed span (SOH-753).
func blockedScopeMatch(re *regexp.Regexp, line string) []string {
	for from := 0; from < len(line); {
		at := strings.Index(line[from:], "blocked-by-scope:")
		if at < 0 {
			return nil
		}
		at += from
		if !blockedScopeInCode(line, at) {
			sub := line[at:]
			if loc := re.FindStringSubmatchIndex(sub); loc != nil && loc[0] == 0 {
				match := make([]string, len(loc)/2)
				for i := range match {
					if loc[2*i] >= 0 {
						match[i] = sub[loc[2*i]:loc[2*i+1]]
					}
				}
				return match
			}
		}
		from = at + 1
	}
	return nil
}

// blockedScopeInCode reports whether byte offset pos on line lies inside
// an inline code span: a maximal backtick run opens a span that a later
// run of the same length on the line closes, a run with no such later run
// is literal text and opens no span (SOH-762), and a backslash-escaped
// run outside a span opens nothing.
func blockedScopeInCode(line string, pos int) bool {
	inSpan, spanLen := false, 0
	for i := 0; i < pos; {
		if line[i] != '`' {
			i++
			continue
		}
		run := 1
		for i+run < len(line) && line[i+run] == '`' {
			run++
		}
		if !inSpan {
			if blockedScopeEscaped(line, i) {
				i += run
				continue
			}
			if !blockedScopeRunPaired(line, i+run, run) {
				i += run
				continue
			}
			inSpan, spanLen = true, run
		} else if run == spanLen {
			inSpan, spanLen = false, 0
		}
		i += run
	}
	return inSpan
}

// blockedScopeRunPaired reports whether the line holds another run of
// exactly runLen backticks at or after from, mirroring the forward scan
// of indexOutsideCode in internal/dispatch: a run with no later run of
// the same length on the line is literal text and opens no span
// (SOH-762). The search covers the whole line, so a span whose closing
// run sits after pos still covers pos and keeps a marker inside it
// suppressed (SOH-753).
func blockedScopeRunPaired(line string, from, runLen int) bool {
	for j := from; j < len(line); {
		if line[j] != '`' {
			j++
			continue
		}
		run := 1
		for j+run < len(line) && line[j+run] == '`' {
			run++
		}
		if run == runLen {
			return true
		}
		j += run
	}
	return false
}

// blockedScopeEscaped reports whether the byte at i is preceded by an odd
// number of backslashes, so a backtick run there is escaped literal text.
func blockedScopeEscaped(line string, i int) bool {
	escaped := false
	for j := i - 1; j >= 0 && line[j] == '\\'; j-- {
		escaped = !escaped
	}
	return escaped
}

// BlockedByScopeFiles returns the file part of each actionable
// blocked-by-scope marker in report order: the file the marker names,
// without any `:line` and without the change. This loose reader feeds
// only the owned-files warning, so it recognizes the no-line form
// BlockedByScope leaves out of the summary. The file is everything up
// to the `:<line>` boundary before the earliest ` — `, ` – ` or
// ` - ` separator (or the end), with backticks stripped and a
// trailing comma removed, so a path with spaces comes out whole and a
// second path later on the same line never joins the first file's
// name. A marker inside an inline code span is skipped (SOH-753).
// A `blocked-by-scope: none` statement (`none`, `None.`,
// `none — nothing blocked`) is not a marker anywhere and yields no
// file; `none:<line>` names a file called none and does yield it.
func BlockedByScopeFiles(text string) []string {
	var result []string
	walker := sectionWalker{}
	for _, line := range strings.Split(text, "\n") {
		section, content := walker.advance(line)
		if !content || section == sectionRuledOut {
			continue
		}
		match := blockedScopeMatch(blockedScopeLooseRE, strings.TrimSpace(line))
		if match == nil {
			continue
		}
		if file, ok := blockedScopeFile(match[1]); ok {
			result = append(result, file)
		}
	}
	return result
}

// blockedScopeLineFile finds the :<line> boundary in a head that a
// separator already ended, in one pass in head order (SOH-755): the
// first candidate followed by a comma, a backtick, a space, a tab or
// the end of the head decides the file. A later candidate therefore
// never wins over an earlier spaced one, even when the words after the
// first :line end in a second file:line or a comma. A spaced path whose
// earlier digit segment is followed by a slash still keeps its
// trailing :line, because that segment is not a candidate here.
func blockedScopeLineFile(head string) (string, bool) {
	locs := blockedLineCandRE.FindAllStringIndex(head, -1)
	pick := -1
	for i, loc := range locs {
		if loc[1] == len(head) || head[loc[1]] == ',' || head[loc[1]] == '`' || head[loc[1]] == ' ' || head[loc[1]] == '\t' {
			pick = i
			break
		}
	}
	if pick < 0 {
		return "", false
	}
	file := strings.Trim(strings.TrimSuffix(strings.TrimSpace(head[:locs[pick][0]]), ","), "`")
	return file, true
}

// blockedScopeFile extracts the file part from the text after
// `blocked-by-scope: `. The earliest ` — `, ` – ` or ` - ` separator
// (in spaced or end-of-line form), when present, ends the file head,
// so a spaced path is taken whole up to that separator; without a
// separator only a trailing `:<line>` at the end anchors a spaced
// path, and the first-token form keeps the no-dash spelling parsed
// before. With a separator the `:<line>` boundary is the first
// candidate in head order followed by a comma, a backtick, a space,
// a tab or the end of the head (SOH-755), so a comma list keeps its
// first path and extra words after the `:line` never move the
// boundary to a later candidate. A trailing comma or backtick after
// the `:line` (or at the end of the head) is stripped before the line.
func blockedScopeFile(rest string) (string, bool) {
	s := strings.TrimSpace(rest)
	if s == "" {
		return "", false
	}
	head, hasSeparator := s, false
	sepAt := -1
	for _, sep := range []string{" \u2014", " \u2013", " -"} {
		if at := strings.Index(s, sep); at >= 0 && (sepAt < 0 || at < sepAt) {
			sepAt = at
		}
	}
	if sepAt >= 0 {
		head, hasSeparator = s[:sepAt], true
	}
	head = strings.TrimSpace(head)
	if hasSeparator {
		if file, found := blockedScopeLineFile(head); found {
			return file, file != ""
		}
		for {
			trimmed := strings.TrimRight(strings.TrimSpace(head), "`,")
			if trimmed == head {
				break
			}
			head = trimmed
		}
		file := strings.Trim(strings.TrimSuffix(head, ","), "`")
		if file != "" && strings.TrimSpace(file) != "" && !blockedNoneFile(file) {
			return file, true
		}
		return "", false
	}
	// A trailing comma or backtick may sit after the `:line` (or after a
	// backticked path), so strip both repeatedly before looking for it.
	for {
		trimmed := strings.TrimRight(strings.TrimSpace(head), "`,")
		if trimmed == head {
			break
		}
		head = trimmed
	}
	if loc := blockedLineRE.FindStringIndex(head); loc != nil {
		file := strings.Trim(strings.TrimSuffix(strings.TrimSpace(head[:loc[0]]), ","), "`")
		// A `:line` makes the head a file marker even when the file is
		// literally called `none` (`none:3`): only the bare none
		// statement is suppressed below.
		return file, file != ""
	}
	fields := strings.Fields(s)
	if len(fields) == 0 {
		return "", false
	}
	file := blockedLineRE.ReplaceAllString(strings.Trim(fields[0], "`"), "")
	file = strings.TrimSuffix(file, ",")
	if file != "" && !blockedNoneFile(file) {
		return file, true
	}
	return "", false
}

// blockedNoneFile reports whether an extracted marker file is the
// `none` statement rather than a file: the token `none` in any case,
// with a trailing sentence dot (None.), after its `:line` was stripped.
func blockedNoneFile(file string) bool {
	return lowerASCII(strings.TrimSuffix(file, ".")) == "none"
}

// PartialCount counts report lines that state a [partial] item outside fenced
// code blocks. A line counts at most once.
func PartialCount(text string) int {
	partial, _, _ := limitCounts(text)
	return partial
}

// EnvCount counts reason-bearing environment limitations in item positions.
func EnvCount(text string) int {
	_, env, _ := limitCounts(text)
	return env
}

// DecisionCount counts report lines that state a [decision] item outside
// fenced code blocks (SOH-439): an open decision for the owner or the
// orchestrator, counted apart from partial and env. A line counts at most
// once.
func DecisionCount(text string) int {
	_, _, decision := limitCounts(text)
	return decision
}

type reportSection uint8

const (
	sectionOutside reportSection = iota
	sectionFollowups
	sectionRuledOut
)

// sectionWalker is the one fence, comment and heading walker for the
// Follow-ups and Ruled out sections. advance reports the active section after
// the line and whether the line is content for the scanners. Fence markers
// and section openers are not content; every other line, including a heading
// that closes a section, still is, so marker classification is unchanged.
// scanLine is the line with every HTML comment span masked by behaviorHidden:
// the text the finding recognizer reads, empty when a comment carries the
// whole line. hiddenLine keeps the line-level view the other scans use —
// true for every line a comment was open on when it started.
type sectionWalker struct {
	inFence    bool
	fenceChar  byte
	fenceLen   int
	inComment  bool
	inListItem bool
	section    reportSection
	hiddenLine bool
	scanLine   string
}

func (w *sectionWalker) advance(raw string) (reportSection, bool) {
	w.hiddenLine = false
	w.scanLine = ""
	// The HTML comment state is tracked before fences (SOH-491): a fence
	// opener inside a comment that later closes hides nothing, so no fence
	// opens while a comment is open.
	if w.inComment {
		w.hiddenLine = true
		// The comment hides only its own span: what follows its close on
		// this line is visible again, and the line stays hidden when the
		// comment runs past it.
		// One span transition gives both the masked line and the comment
		// state after it (SOH-816 review round 3 F1): a later "<!--" on the
		// closing line can open a new comment.
		w.scanLine, w.inComment = commentSpan(raw, true)
		return w.section, true
	}
	if open := fenceOpen.FindStringSubmatch(raw); !w.inFence && open != nil {
		w.inFence, w.fenceChar, w.fenceLen = true, open[1][0], len(open[1])
		return w.section, false
	}
	if w.inFence {
		if close := fenceClose.FindStringSubmatch(raw); close != nil && close[1][0] == w.fenceChar && len(close[1]) >= w.fenceLen {
			w.inFence = false
		}
		return w.section, false
	}
	line := strings.TrimRight(raw, "\r")
	w.scanLine, w.inComment = commentSpan(line, false)
	if strings.TrimSpace(line) == "" {
		w.inListItem = false
		return w.section, true
	}
	indent := len(line) - len(strings.TrimLeft(line, " "))
	m := limitHeadingRE.FindStringSubmatch(line)
	// A heading indented two or more spaces as a tight list continuation
	// (SOH-491) belongs to the item, not a section boundary; a blank line
	// ends the tight item, so an indented heading after one still ends or
	// opens a section as before.
	if w.inListItem && indent >= 2 && m != nil {
		return w.section, true
	}
	if listItemRE.MatchString(line) {
		w.inListItem = true
	} else if indent < 2 {
		w.inListItem = false
	}
	if m == nil {
		return w.section, true
	}
	if len(m[1]) == 2 {
		switch lowerASCII(strings.TrimSpace(m[2])) {
		case "follow-ups", "follow ups", "followups":
			w.section = sectionFollowups
			return w.section, false
		case "ruled out":
			w.section = sectionRuledOut
			return w.section, false
		}
	}
	if len(m[1]) <= 2 {
		w.section = sectionOutside
		w.inListItem = false
	}
	return w.section, true
}

// commentMaskedLine returns line with every HTML comment span replaced by
// behaviorHidden, following every transition in order: a comment that opens
// and closes on one line hides only its own delimiters and text, several
// comments on one line each hide their own span, and a comment that opens
// without closing hides the rest of the line. inComment reports a comment
// that was already open when the line started, so the text up to its close
// is hidden too. A stray "-->" with no open comment is literal text, and so
// is a "<!--" the fence rules never reach: the walker's own comment rule.
func commentMaskedLine(line string, inComment bool) string {
	masked, _ := commentSpan(line, inComment)
	return masked
}

// commentSpan is commentMaskedLine plus the comment state at the end of the
// line: true when a comment is still open, which an empty line does not
// change. Every hidden span, including the
// carried prefix up to its close, is replaced by behaviorHidden, so text
// after a carried close never starts the scanned line (SOH-816 review round
// 3 F1).
func commentSpan(line string, inComment bool) (string, bool) {
	if !inComment && !strings.Contains(line, "<!--") {
		return line, false
	}
	var out strings.Builder
	out.Grow(len(line))
	hidden, i := inComment, 0
	for i < len(line) {
		if hidden {
			end := strings.Index(line[i:], "-->")
			if end < 0 {
				out.WriteString(strings.Repeat(string(rune(behaviorHidden)), len(line)-i))
				return out.String(), true
			}
			out.WriteString(strings.Repeat(string(rune(behaviorHidden)), end+3))
			i += end + 3
			hidden = false
			continue
		}
		open := strings.Index(line[i:], "<!--")
		if open < 0 {
			out.WriteString(line[i:])
			return out.String(), false
		}
		open += i
		out.WriteString(line[i:open])
		close := strings.Index(line[open+4:], "-->")
		if close < 0 {
			out.WriteString(strings.Repeat(string(rune(behaviorHidden)), len(line)-open))
			return out.String(), true
		}
		i = open + 4 + close + 3
		out.WriteString(strings.Repeat(string(rune(behaviorHidden)), i-open))
	}
	return out.String(), hidden
}

// OutsideRuledOutFlags reports, for each line of strings.Split(text, "\n"),
// whether the shared section walker places that line outside Ruled out.
// Callers that keep their own line grammar can use the flags without
// changing their fence or marker rules.
func OutsideRuledOutFlags(text string) []bool {
	flags := make([]bool, strings.Count(text, "\n")+1)
	walker := sectionWalker{}
	for index, line := range strings.Split(text, "\n") {
		section, _ := walker.advance(line)
		flags[index] = section != sectionRuledOut
	}
	return flags
}

// RuledOutCount counts visible top-level candidates in level-two
// "## Ruled out" sections. It uses the shared section walker and counts a
// column-zero line starting with -, * or + followed by a space or tab.
// Indented evidence and lines hidden inside an HTML comment do not count.
func RuledOutCount(text string) int {
	count := 0
	walker := sectionWalker{}
	for _, line := range strings.Split(text, "\n") {
		section, content := walker.advance(line)
		if section == sectionRuledOut && content && !walker.hiddenLine && ruledOutBulletRE.MatchString(line) {
			count++
		}
	}
	return count
}

func limitCounts(text string) (partial, env, decision int) {
	if text == "" {
		return
	}
	walker := sectionWalker{}
	for _, line := range strings.Split(text, "\n") {
		section, content := walker.advance(line)
		if !content || section != sectionOutside {
			continue
		}
		line = lowerASCII(line)
		marks := classifyLine(line)
		if marks["partial"] {
			partial++
		}
		if marks["env"] {
			env++
		}
		if marks["decision"] {
			decision++
		}
	}
	return
}

// EnvHasReason checks the text after the first env marker. Callers own fence
// and item-position validation; formatting or another state is not a reason.
func EnvHasReason(line string) bool {
	loc := envMarker.FindStringIndex(lowerASCII(line))
	return loc != nil && envReason(line[loc[1]:])
}

func envReason(after string) bool {
	reason := anyItemState.ReplaceAllString(lowerASCII(after), "")
	// A reason names something: it holds at least one letter or digit, so
	// whitespace, formatting or punctuation alone is no reason.
	return strings.IndexFunc(reason, func(r rune) bool {
		return unicode.IsLetter(r) || unicode.IsDigit(r)
	}) >= 0
}

// PartialCountFile counts partial markers in a report; unreadable files count 0.
func PartialCountFile(file string) int {
	text, err := platform.ReadTextFile(file)
	if err != nil {
		return 0
	}
	return PartialCount(text)
}

// LayerResult is a ## Test layers line whose result is not PASS or n/a.
type LayerResult struct {
	Name   string
	Result string // one of FAIL, NOT RUN or BLOCKED
}

// TestLayersResult is the parsed ## Test layers section of a report: the counts by
// result and the layers that did not pass, in report order.
type TestLayersResult struct {
	Found    bool
	Pass     int
	Fail     int
	NotRun   int
	Blocked  int
	CIOnly   int
	NA       int
	Unmarked int
	// FirstUnmarked is the first list line of the section that has no
	// result in the exact form, as written (trimmed), for the warning.
	FirstUnmarked       string
	FirstUnmarkedReason string
	NonPass             []LayerResult
}

// TestLayers parses the report's ## Test layers section, outside fenced code
// blocks: one line per layer in the exact form `- <layer>: PASS|FAIL|NOT RUN|BLOCKED|CI-only|n/a`;
// FAIL, NOT RUN, BLOCKED and CI-only need a reason with at least one letter or digit
// after ": ", ". ", " — ", " – " or " (", and PASS and n/a accept an ignored note
// after the same separators. A parenthesized text closes with ")". Any
// other list line in the section is unmarked, except one indented by two
// columns or more than the last layer line, which is evidence of that layer and is skipped
// (layerLevel); the section ends at the
// next # or ## title. The form is exact on purpose: the report is not prose,
// so a formatted or free-text line is never a result.
func TestLayers(text string) TestLayersResult {
	out := TestLayersResult{}
	inFence, fenceChar, fenceLen := false, byte(0), 0
	inSection := false
	level := layerLevel{}
	for _, raw := range strings.Split(text, "\n") {
		if open := fenceOpen.FindStringSubmatch(raw); !inFence && open != nil {
			inFence, fenceChar, fenceLen = true, open[1][0], len(open[1])
			level.skips(raw, strings.TrimSpace(raw))
			continue
		}
		if inFence {
			if close := fenceClose.FindStringSubmatch(raw); close != nil && close[1][0] == fenceChar && len(close[1]) >= fenceLen {
				inFence = false
			}
			continue
		}
		trim := strings.TrimSpace(raw)
		if m := layerHeadingRE.FindStringIndex(trim); m != nil {
			level = layerLevel{}
			inSection = strings.TrimSpace(trim[m[0]:]) == "## Test layers"
			if inSection {
				out.Found = true
			}
			continue
		}
		if !inSection {
			continue
		}
		if level.skips(raw, trim) {
			continue
		}
		if !parseLayerLine(trim, &out) {
			if out.Unmarked == 0 {
				out.FirstUnmarked = trim
				out.FirstUnmarkedReason = layerRefusalReason(trim)
			}
			out.Unmarked++
		}
	}
	return out
}

// layerLevel is the indentation of the last layer line of a ## Test layers
// section, the one state TestLayers and TestLayerEntries share so both skip
// the same evidence (SOH-962). Its zero value has seen no layer line.
type layerLevel struct {
	seen   bool
	indent int
	blank  bool // the line before was blank
}

// skips reports whether a line of the section is no layer line: prose, a
// table separator, or a list line nested under the last layer line, which is
// its evidence. Nested means indented by two columns or more than it; one
// column more is a sibling, as Markdown shows it. Any other list line, with a
// result or not, is the new last layer line, so a list indented as a whole
// still counts whole. An unindented line that is no list line ends the list
// when a blank line comes before it, and the next list line sets the level
// again; right under a list line it is a wrapped part of that item, as
// Markdown reads it. A tab advances to the next
// multiple of four columns.
func (l *layerLevel) skips(raw, trim string) bool {
	afterBlank := l.blank
	l.blank = trim == ""
	if trim == "" || layerIsStructuralRow(trim) {
		return true
	}
	indent := 0
	for _, r := range raw {
		if !unicode.IsSpace(r) {
			break
		}
		if r == '\t' {
			indent += 4 - indent%4
		} else {
			indent++
		}
	}
	if !layerIsListLine(trim) {
		if indent == 0 && afterBlank {
			*l = layerLevel{}
		}
		return true
	}
	if l.seen && indent >= l.indent+2 {
		return true
	}
	l.seen, l.indent = true, indent
	return false
}

func layerIsListLine(trim string) bool {
	return layerBulletRE.MatchString(trim) || layerNumberRE.MatchString(trim) || strings.HasPrefix(trim, "|")
}

// layerIsStructuralRow is a table separator row (a | --- | row): pure
// markdown structure, not a layer line; every other table row in the
// section is a list line without the form and so unmarked.
func layerIsStructuralRow(trim string) bool {
	if !strings.HasPrefix(trim, "|") {
		return false
	}
	return strings.IndexFunc(trim, func(r rune) bool {
		return r != '|' && r != '-' && r != ':' && r != ' ' && r != '\t'
	}) < 0
}

// parseLayerLine accepts only the bullet form `- <layer>: <result>`; a
// numbered or table row is a list line without the form, and so is a layer
// line whose result does not match the exact grammar.
func parseLayerLine(trim string, out *TestLayersResult) bool {
	if anyItemState.MatchString(lowerASCII(trim)) {
		return false
	}
	m := layerBulletRE.FindStringIndex(trim)
	if m == nil {
		return false
	}
	body := strings.TrimSpace(trim[m[1]:])
	idx := strings.Index(body, ": ")
	if idx <= 0 {
		return false
	}
	name := strings.TrimSpace(body[:idx])
	if name == "" {
		return false
	}
	result, reason, ok := matchLayerResult(strings.TrimSpace(body[idx+2:]))
	if !ok {
		return false
	}
	switch result {
	case "PASS":
		out.Pass++
	case "CI-only":
		if !layerReasonOK(reason) {
			return false
		}
		out.CIOnly++
	case "n/a":
		out.NA++
	case "FAIL", "NOT RUN", "BLOCKED":
		if !layerReasonOK(reason) {
			return false
		}
		switch result {
		case "FAIL":
			out.Fail++
		case "NOT RUN":
			out.NotRun++
		case "BLOCKED":
			out.Blocked++
		}
		out.NonPass = append(out.NonPass, LayerResult{Name: name, Result: result})
	}
	return true
}

// matchLayerResult matches the exact result form: the bare result, or the
// result followed by an accepted separator and a reason or note. A
// parenthesized text is the note or the reason, and it closes with ")". Free
// text without a separator is not the form.
func matchLayerResult(rest string) (result, reason string, ok bool) {
	for _, candidate := range []string{"NOT RUN", "PASS", "FAIL", "BLOCKED", "CI-only", "n/a"} {
		if rest == candidate || rest == candidate+"." {
			return candidate, "", true
		}
		for _, separator := range []string{": ", ". ", " — ", " – ", " ("} {
			if !strings.HasPrefix(rest, candidate+separator) {
				continue
			}
			text := strings.TrimSpace(rest[len(candidate)+len(separator):])
			if separator == " (" {
				if !strings.HasSuffix(text, ")") {
					return "", "", false
				}
				text = strings.TrimSpace(strings.TrimSuffix(text, ")"))
			}
			return candidate, text, true
		}
	}
	return "", "", false
}

// layerRefusalReason diagnoses only recognizable invalid layer lines. An
// unknown result word names the token the line was read with, so the warning
// quotes what the report actually wrote; every other refusal keeps its reason.
func layerRefusalReason(line string) string {
	if anyItemState.MatchString(lowerASCII(line)) {
		return "an item state does not belong on a layer line"
	}
	m := layerBulletRE.FindStringIndex(line)
	if m == nil {
		return ""
	}
	body := strings.TrimSpace(line[m[1]:])
	idx := strings.Index(body, ": ")
	if idx <= 0 {
		return ""
	}
	rest := strings.TrimSpace(body[idx+2:])
	result, reason, ok := matchLayerResult(rest)
	if ok && result == "CI-only" && !layerReasonOK(reason) {
		return "no reason after CI-only"
	}
	if ok && (result == "FAIL" || result == "NOT RUN" || result == "BLOCKED") && !layerReasonOK(reason) {
		return "no reason after FAIL/NOT RUN/BLOCKED"
	}
	if !ok {
		if rest == "CI-only:" {
			return "no reason after CI-only"
		}
		for _, result := range []string{"FAIL", "NOT RUN", "BLOCKED"} {
			if rest == result+":" {
				return "no reason after FAIL/NOT RUN/BLOCKED"
			}
		}
		if token := refusalToken(rest); token != "" {
			return "unknown result word '" + token + "'"
		}
		return "unknown result word"
	}
	return ""
}

// refusalToken is the token a refused layer line was read with: the first
// word of the text after the layer name, split on any Unicode space (the
// ASCII space and tab included, so NBSP, U+2003, U+0085 and the vertical
// tab end the token too). The line's own text goes into the warning, so
// every rune that is not printable — the C0 controls, DEL and the C1 range
// included — is replaced with '?', and the token is cut to 40 runes; it is
// empty when there is no token, and the refusal then stays the plain
// "unknown result word".
func refusalToken(rest string) string {
	token := rest
	if i := strings.IndexFunc(token, unicode.IsSpace); i >= 0 {
		token = token[:i]
	}
	out := make([]rune, 0, len(token))
	for _, r := range token {
		if !unicode.IsPrint(r) {
			r = '?'
		}
		out = append(out, r)
		if len(out) == 40 {
			break
		}
	}
	return string(out)
}

// layerReasonOK holds when the reason names something: at least one letter
// or digit, in any language; whitespace, formatting or punctuation alone is
// no reason.
func layerReasonOK(reason string) bool {
	return strings.IndexFunc(reason, func(r rune) bool {
		return unicode.IsLetter(r) || unicode.IsDigit(r)
	}) >= 0
}

// ValidationLine reads the validator's result: the second non-empty line of
// the report in the exact form `validation: PASS|FAIL|NOT RUN|BLOCKED`, and
// only when the first non-empty line is the review header.
func ValidationLine(text string) (string, bool) {
	if ReviewHeader(text) == nil {
		return "", false
	}
	lines := headerLines(text)
	if len(lines) < 2 {
		return "", false
	}
	for _, result := range []string{"PASS", "FAIL", "NOT RUN", "BLOCKED"} {
		if lines[1] == "validation: "+result {
			return result, true
		}
	}
	return "", false
}

// headerLines returns the report's first two non-empty lines, trimmed, after
// any HTML comments that open the report (a project's own report marker such
// as "<!-- security-review:report sha=… -->", on one line or several): the
// review header and the validation line are read after them (SOH-325).
func headerLines(text string) []string {
	out := []string{}
	inComment, leading := false, true
	for _, raw := range strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n") {
		line := strings.TrimFunc(raw, isJSTrimSpace)
		for leading && line != "" {
			if inComment {
				end := strings.Index(line, "-->")
				if end < 0 {
					line = ""
					break
				}
				inComment = false
				line = strings.TrimFunc(line[end+3:], isJSTrimSpace)
				continue
			}
			if strings.HasPrefix(line, "<!--") {
				inComment = true
				line = line[4:]
				continue
			}
			leading = false
		}
		if line == "" {
			continue
		}
		out = append(out, line)
		if len(out) == 2 {
			break
		}
	}
	return out
}

// ReviewHeader is the parsed first-line review summary.
type ReviewHeaderResult struct {
	Findings float64            `json:"findings"`
	Severity map[string]float64 `json:"severity"`
	Verdict  string             `json:"verdict"`
}

// ReviewHeader recognizes a review header only on the first non-empty line
// after any HTML comments that open the report.
func ReviewHeader(text string) *ReviewHeaderResult {
	lines := headerLines(text)
	if len(lines) == 0 {
		return nil
	}
	match := reviewHeaderRE.FindStringSubmatch(lowerASCII(lines[0]))
	if match == nil {
		return nil
	}
	return &ReviewHeaderResult{
		Findings: jsNumber(match[1]),
		Severity: map[string]float64{"P0": jsNumber(match[2]), "P1": jsNumber(match[3]), "P2": jsNumber(match[4]), "P3": jsNumber(match[5])},
		Verdict:  strings.ToLower(match[6]),
	}
}

func lowerASCII(value string) string {
	bytes := []byte(value)
	for i, b := range bytes {
		if b >= 'A' && b <= 'Z' {
			bytes[i] = b + ('a' - 'A')
		}
	}
	return string(bytes)
}

func isJSTrimSpace(r rune) bool {
	return r == '\t' || r == '\n' || r == '\v' || r == '\f' || r == '\r' || r == ' ' ||
		r == '\u00A0' || r == '\u1680' || (r >= '\u2000' && r <= '\u200A') ||
		r == '\u2028' || r == '\u2029' || r == '\u202F' || r == '\u205F' ||
		r == '\u3000' || r == '\uFEFF'
}

func jsNumber(value string) float64 {
	n, _ := strconv.ParseFloat(value, 64)
	return n
}
