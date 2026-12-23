package reportscan

import (
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

// maxChangedValues bounds the declared values one report contributes; later
// entries are not read.
const maxChangedValues = 64

var (
	changedValueArrowRE   = regexp.MustCompile(`^[ \t]*(?:→|->|=>)[ \t]*`)
	changedValueRemovedRE = regexp.MustCompile(`(?i)^(?:removed|renamed):?[ \t]+`)
	changedValueNextRE    = regexp.MustCompile(`^[ \t]*(?:[,;][ \t]*(?:and[ \t]+)?|and[ \t]+)`)
	changedValueAnswerRE  = regexp.MustCompile("^[ \\t]*(?:$|[.]$|:|(?:(?:[,;(\\x{2013}\\x{2014}-]|and[ \\t])+[ \\t]*)?`?[^\\s`]*(?:/[^\\s`]|\\.[A-Za-z][A-Za-z0-9]{0,4}(?::[0-9]|`|$|[\\s:)])))")
	changedValuePathRE    = regexp.MustCompile(`/|\.[A-Za-z][A-Za-z0-9]{0,4}(?::[0-9]|$)`)
	staleLineSuffixRE     = regexp.MustCompile(`^:([0-9]+)(?:-([0-9]+))?`)
	staleLineMoreRE       = regexp.MustCompile(`^,[ \t]*([0-9]+)(?:-([0-9]+))?`)
	staleItemStateRE      = regexp.MustCompile(`\[[^\]\n]*\]`)
	staleReasonWordRE     = regexp.MustCompile(`\p{L}{3,}`)
)

// StaleAnswer is one line of ## Changed values or ## Sweep that can answer for
// a leftover of an old value. old holds the values the line itself declares,
// and text is what follows them.
type StaleAnswer struct {
	text string
	old  []string
}

// ChangedValuesResult is what a report says about the values it changed: the
// old values declared under ## Changed values, in report order without
// repeats, and the lines that may explain a leftover.
type ChangedValuesResult struct {
	Old     []string
	Answers []StaleAnswer
}

// ChangedValues reads the level-two sections "## Changed values" and
// "## Sweep", outside fenced code and HTML comments. A declared value is a
// bullet that starts with a code span followed by an arrow and a second code
// span ("- `116` → `117`"), or with the word removed or renamed and a code span
// ("- removed `old-id`"). One bullet can declare more after a comma, a
// semicolon or "and": another pair, another span with its own word, or bare
// spans after removed or renamed. Bare spans count only when their list ends
// the bullet or when ":" or a path follows it: "- removed `old`; `new` replaces
// it" declares one value. Values are literal and have no minimum length.
func ChangedValues(text string) ChangedValuesResult {
	var out ChangedValuesResult
	seen := map[string]bool{}
	section := ""
	visible := VisibleLines(text)
	for i := 0; i < len(visible); i++ {
		line := visible[i]
		if heading := limitHeadingRE.FindStringSubmatch(line); heading != nil {
			section = ""
			if len(heading[1]) == 2 {
				section = lowerASCII(strings.TrimSpace(heading[2]))
			}
			continue
		}
		if section != "changed values" && section != "sweep" || strings.TrimSpace(line) == "" {
			continue
		}
		answer := StaleAnswer{text: line}
		if section == "changed values" {
			bullet, lines := wholeBullet(visible[i:])
			if old, rest := declaredOldValues(bullet); len(old) > 0 {
				// The lines that continue the bullet belong to this answer only.
				i += lines - 1
				answer = StaleAnswer{text: rest, old: old}
				for _, value := range old {
					if !seen[value] && len(out.Old) < maxChangedValues {
						seen[value] = true
						out.Old = append(out.Old, value)
					}
				}
			}
		}
		out.Answers = append(out.Answers, answer)
	}
	return out
}

// wholeBullet joins the first line with the lines that continue it, indented or
// not, up to a blank line, a heading or another list item, and returns how many
// lines it took.
func wholeBullet(lines []string) (bullet string, taken int) {
	bullet = lines[0]
	for taken = 1; taken < len(lines); taken++ {
		line := strings.TrimSpace(lines[taken])
		if line == "" || layerHeadingRE.MatchString(line) || listItemRE.MatchString(line) {
			break
		}
		bullet += " " + line
	}
	return bullet, taken
}

// declaredOldValues reads the declarations that start a bullet and returns the
// old values with the rest of the bullet.
func declaredOldValues(line string) (old []string, rest string) {
	trim := strings.TrimSpace(line)
	bullet := layerBulletRE.FindString(trim)
	if bullet == "" {
		return nil, ""
	}
	value, rest, word, ok := declaredOldValue(strings.TrimSpace(trim[len(bullet):]))
	if !ok {
		return nil, ""
	}
	old = append(old, value)
	for {
		next := changedValueNextRE.FindString(rest)
		if next == "" {
			return old, rest
		}
		if value, after, own, ok := declaredOldValue(rest[len(next):]); ok {
			old, rest, word = append(old, value), after, own
			continue
		}
		if !word {
			return old, rest
		}
		more, after := bareOldValues(rest)
		if len(more) == 0 {
			return old, rest
		}
		old, rest = append(old, more...), after
	}
}

// declaredOldValue reads one declaration of its own: a span after removed or
// renamed (word is true), or a pair.
func declaredOldValue(body string) (old, rest string, word, ok bool) {
	prefix := changedValueRemovedRE.FindString(body)
	old, rest, ok = leadingCodeSpan(body[len(prefix):])
	if !ok {
		return "", "", false, false
	}
	if arrow := changedValueArrowRE.FindString(rest); arrow != "" {
		if _, after, pair := leadingCodeSpan(rest[len(arrow):]); pair {
			return old, after, prefix != "", true
		}
	}
	return old, rest, prefix != "", prefix != ""
}

// bareOldValues reads the list of bare spans that starts at a separator. It
// returns none of them when other words follow the list. A span that looks
// like a path is not a value: it belongs to an answer.
func bareOldValues(text string) (old []string, rest string) {
	rest = text
	for {
		next := changedValueNextRE.FindString(rest)
		if next == "" {
			break
		}
		if _, _, _, ok := declaredOldValue(rest[len(next):]); ok {
			return old, rest
		}
		value, after, ok := leadingCodeSpan(rest[len(next):])
		if !ok || changedValuePathRE.MatchString(value) {
			break
		}
		old, rest = append(old, value), after
	}
	if !changedValueAnswerRE.MatchString(rest) {
		return nil, text
	}
	return old, rest
}

// leadingCodeSpan reads the code span that starts s. One space of padding on
// both sides is dropped, as Markdown does for a value that holds a backtick.
func leadingCodeSpan(s string) (value, rest string, ok bool) {
	run := len(s) - len(strings.TrimLeft(s, "`"))
	if run == 0 {
		return "", "", false
	}
	for i := run; i < len(s); {
		if s[i] != '`' {
			i++
			continue
		}
		end := i
		for end < len(s) && s[end] == '`' {
			end++
		}
		if end-i == run {
			value = s[run:i]
			if run > 1 && len(value) > 2 && value[0] == ' ' && value[len(value)-1] == ' ' {
				value = value[1 : len(value)-1]
			}
			return value, s[end:], strings.TrimSpace(value) != ""
		}
		i = end
	}
	return "", "", false
}

// Explains reports whether one answer line names path with a reason. A name
// with line numbers ("docs/a.md:12", "docs/a.md:12-14, 20") answers for those
// lines only; a bare name answers for the file. The path is relative to root;
// "./docs/a.md" and an absolute path inside root name it too. A line that
// declares old values answers only for a value that is one of them or holds one
// of them as a whole word. A path without words of explanation explains
// nothing.
func (r ChangedValuesResult) Explains(root, path string, line int, value string) bool {
	if path == "" {
		return false
	}
	if windowsRoot(root) {
		// relativeAnswer turns every backslash of the answer, the ones of an
		// escaped control character too.
		path = strings.ReplaceAll(path, `\`, "/")
	}
	for _, answer := range r.Answers {
		if len(answer.old) > 0 && !holdsAny(value, answer.old) {
			continue
		}
		text := relativeAnswer(answer.text, root)
		if namesPathLine(text, path, line) && hasStaleReason(text, path) {
			return true
		}
	}
	return false
}

func holdsAny(value string, words []string) bool {
	for _, word := range words {
		for from := 0; ; {
			at := strings.Index(value[from:], word)
			if at < 0 {
				break
			}
			at += from
			if WholeWordAt(value, at, at+len(word)) {
				return true
			}
			from = at + 1
		}
	}
	return false
}

// WholeWordAt reports whether text[from:to] is not a part of a longer word: a
// letter, a digit or "_" at its edge has no other one beside it. The letter of
// an escape before it, such as "\\n", is not a part of the word.
func WholeWordAt(text string, from, to int) bool {
	if from >= to {
		return false
	}
	first, _ := utf8.DecodeRuneInString(text[from:to])
	last, _ := utf8.DecodeLastRuneInString(text[from:to])
	before, _ := utf8.DecodeLastRuneInString(text[:from])
	after, _ := utf8.DecodeRuneInString(text[to:])
	if wordRune(first) && wordRune(before) && !escapedLetter(text, from-1) {
		return false
	}
	return !(wordRune(last) && wordRune(after))
}

// escapedLetter reports whether text[at] is the letter of an escape: a line
// break or a tab after an odd number of backslashes, or a PowerShell escape
// after an odd number of back quotes. The second counts only inside double
// quotes on its line, because a back quote also starts a code span.
func escapedLetter(text string, at int) bool {
	letters, mark := "nrt", byte('\\')
	if at > 0 && text[at-1] == '`' {
		letters, mark = "0abefnrtv", '`'
	}
	if strings.IndexByte(letters, text[at]) < 0 {
		return false
	}
	start := at
	for start > 0 && text[start-1] == mark {
		start--
	}
	if (at-start)%2 == 0 {
		return false
	}
	line := text[strings.LastIndexByte(text[:start], '\n')+1 : start]
	return mark == '\\' || strings.Count(line, `"`)%2 == 1
}

func wordRune(r rune) bool {
	return r != utf8.RuneError && (r == '_' || unicode.IsLetter(r) || unicode.IsDigit(r))
}

// relativeAnswer drops root and "./" where they start a path. A root with a
// drive letter is a Windows path, which a report can write with backslashes.
func relativeAnswer(text, root string) string {
	if windowsRoot(root) {
		root, text = strings.ReplaceAll(root, `\`, "/"), strings.ReplaceAll(text, `\`, "/")
	}
	if root = strings.TrimRight(root, "/"); root != "" {
		text = dropPathStart(text, root+"/")
	}
	return dropPathStart(text, "./")
}

func windowsRoot(root string) bool { return len(root) > 1 && root[1] == ':' }

func dropPathStart(text, start string) string {
	var out strings.Builder
	for i := 0; i < len(text); {
		if strings.HasPrefix(text[i:], start) && (i == 0 || !stalePathByte(text[i-1])) {
			i += len(start)
			for strings.HasPrefix(text[i:], "./") {
				i += 2
			}
			continue
		}
		out.WriteByte(text[i])
		i++
	}
	return out.String()
}

func namesPathLine(text, path string, line int) bool {
	for from := 0; ; {
		at := strings.Index(text[from:], path)
		if at < 0 {
			return false
		}
		at += from
		end := at + len(path)
		from = at + 1
		if at > 0 && stalePathByte(text[at-1]) || end < len(text) && stalePathByte(text[end]) &&
			(text[end] != '.' || end+1 < len(text) && stalePathByte(text[end+1])) {
			continue
		}
		rest := text[end:]
		suffix := staleLineSuffixRE.FindStringSubmatch(rest)
		if suffix == nil {
			return true
		}
		for suffix != nil {
			if lineInRange(suffix, line) {
				return true
			}
			rest = rest[len(suffix[0]):]
			suffix = staleLineMoreRE.FindStringSubmatch(rest)
		}
	}
}

func lineInRange(match []string, line int) bool {
	start, ok := canonicalPositiveLine(match[1])
	if !ok {
		return false
	}
	end := start
	if match[2] != "" {
		if end, ok = canonicalPositiveLine(match[2]); !ok {
			return false
		}
	}
	return line >= start && line <= end
}

func stalePathByte(b byte) bool {
	return b == '_' || b == '-' || b == '.' || b == '/' || b >= 0x80 || isASCIILetter(b) || b >= '0' && b <= '9'
}

// hasStaleReason looks for words outside code spans, item states and the path.
func hasStaleReason(text, path string) bool {
	for _, span := range backtickSpans(text) {
		text = strings.ReplaceAll(text, "`"+span+"`", " ")
	}
	text = strings.ReplaceAll(text, path, " ")
	text = staleItemStateRE.ReplaceAllString(text, " ")
	text = strings.TrimLeftFunc(text, func(r rune) bool { return !unicode.IsLetter(r) })
	text = changedValueRemovedRE.ReplaceAllString(text, " ")
	return staleReasonWordRE.MatchString(text)
}
