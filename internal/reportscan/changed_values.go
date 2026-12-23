package reportscan

import (
	"regexp"
	"strings"
	"unicode"
)

// maxChangedValues bounds the declared values one report contributes; later
// entries are not read.
const maxChangedValues = 64

var (
	changedValueArrowRE   = regexp.MustCompile(`^[ \t]*(?:→|->|=>)[ \t]*`)
	changedValueRemovedRE = regexp.MustCompile(`(?i)^removed:?[ \t]+`)
	staleLineSuffixRE     = regexp.MustCompile(`^:([0-9]+)(?:-([0-9]+))?`)
	staleLineMoreRE       = regexp.MustCompile(`^,[ \t]*([0-9]+)(?:-([0-9]+))?`)
	staleItemStateRE      = regexp.MustCompile(`\[[^\]\n]*\]`)
	staleReasonWordRE     = regexp.MustCompile(`\p{L}{3,}`)
)

// StaleAnswer is one line of ## Changed values or ## Sweep that can answer for
// a leftover of an old value. old is the value the line itself declares, empty
// for every other line.
type StaleAnswer struct {
	text string
	old  string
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
// span ("- `116` → `117`"), or with the word removed and a code span
// ("- removed `old-id`"). Values are literal and have no minimum length.
func ChangedValues(text string) ChangedValuesResult {
	var out ChangedValuesResult
	seen := map[string]bool{}
	section := ""
	for _, line := range VisibleLines(text) {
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
			if old, ok := declaredOldValue(line); ok {
				answer.old = old
				if !seen[old] && len(out.Old) < maxChangedValues {
					seen[old] = true
					out.Old = append(out.Old, old)
				}
			}
		}
		out.Answers = append(out.Answers, answer)
	}
	return out
}

func declaredOldValue(line string) (string, bool) {
	trim := strings.TrimSpace(line)
	bullet := layerBulletRE.FindString(trim)
	if bullet == "" {
		return "", false
	}
	body := strings.TrimSpace(trim[len(bullet):])
	if removed := changedValueRemovedRE.FindString(body); removed != "" {
		old, _, ok := leadingCodeSpan(body[len(removed):])
		return old, ok
	}
	old, rest, ok := leadingCodeSpan(body)
	if !ok {
		return "", false
	}
	arrow := changedValueArrowRE.FindString(rest)
	if arrow == "" {
		return "", false
	}
	_, _, ok = leadingCodeSpan(rest[len(arrow):])
	return old, ok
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
// lines only; a bare name answers for the file. A line that declares an old
// value answers for that value only. A path without words of explanation
// explains nothing.
func (r ChangedValuesResult) Explains(path string, line int, value string) bool {
	if path == "" {
		return false
	}
	for _, answer := range r.Answers {
		if answer.old != "" && answer.old != value {
			continue
		}
		if namesPathLine(answer.text, path, line) && hasStaleReason(answer.text, path) {
			return true
		}
	}
	return false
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
