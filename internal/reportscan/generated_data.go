package reportscan

import (
	"strings"
)

// GeneratedDataOrigins returns the paths of the `## Generated data` section
// whose item says something after the path: `- <path>: from <input>, with
// <command>` or `- <path>: synthetic, asked by the brief`. An item with only
// the path (or only a separator after it) names no origin and is left out.
// The section opens on an ATX heading (one to three `#`, then a space) whose
// title is "generated data" and closes on a heading of the same or a lower
// level; fenced code does not count. Paths are slash-normalized and a
// leading `./` is dropped, so the same file written either way matches.
func GeneratedDataOrigins(text string) map[string]bool {
	origins := map[string]bool{}
	inSection, sectionLevel := false, 0
	fence := ""
	for _, raw := range strings.Split(text, "\n") {
		if fence != "" {
			if close := fenceClose.FindStringSubmatch(raw); close != nil && close[1][0] == fence[0] && len(close[1]) >= len(fence) {
				fence = ""
			}
			continue
		}
		if open := fenceOpen.FindStringSubmatch(raw); open != nil {
			fence = open[1]
			continue
		}
		trim := strings.TrimSpace(raw)
		if level, title := generatedDataHeading(trim); level > 0 {
			if title == "generated data" {
				inSection, sectionLevel = true, level
			} else if inSection && level <= sectionLevel {
				inSection = false
			}
			continue
		}
		if !inSection || trim == "" {
			continue
		}
		if path, ok := generatedDataItem(trim); ok {
			origins[normalizeGeneratedDataPath(path)] = true
		}
	}
	return origins
}

// generatedDataHeading reports an ATX heading of level one to three and its
// normalized title (lower-cased, trailing closing hashes dropped).
func generatedDataHeading(trim string) (int, string) {
	level := 0
	for level < len(trim) && level < 4 && trim[level] == '#' {
		level++
	}
	if level < 1 || level > 3 || level >= len(trim) || trim[level] != ' ' {
		return 0, ""
	}
	return level, lowerASCII(strings.TrimSpace(strings.TrimRight(trim[level:], "# \t")))
}

// generatedDataItem reads one list item of the section: the path in its first
// backticked span, or its first field when unquoted, and whether something
// (a letter or a digit) follows the path once one leading separator
// (`:`, `-`, `—`, `–`) is dropped.
func generatedDataItem(trim string) (string, bool) {
	if !listItemRE.MatchString(trim) {
		return "", false
	}
	body := strings.TrimSpace(trim[listItemRE.FindStringIndex(trim)[1]:])
	if body == "" {
		return "", false
	}
	var path, rest string
	if body[0] == '`' {
		run := 0
		for run < len(body) && body[run] == '`' {
			run++
		}
		end := strings.Index(body[run:], strings.Repeat("`", run))
		if end < 0 {
			return "", false
		}
		path, rest = body[run:run+end], body[run+end+run:]
	} else {
		path, rest = body, ""
		if at := strings.IndexAny(body, " \t"); at >= 0 {
			path, rest = body[:at], body[at:]
		}
		path = strings.TrimSuffix(path, ":")
	}
	path = generatedDataPathToken(path)
	rest = strings.TrimSpace(rest)
	rest = strings.TrimPrefix(rest, ":")
	rest = strings.TrimSpace(rest)
	for _, sep := range []string{"-", "—", "–"} {
		if strings.HasPrefix(rest, sep) {
			rest = strings.TrimSpace(strings.TrimPrefix(rest, sep))
			break
		}
	}
	if path == "" || !strings.ContainsFunc(rest, func(r rune) bool {
		return (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r > 127
	}) {
		return "", false
	}
	return path, true
}

// generatedDataPathToken drops a trailing `:<line>` or `:<start>-<end>`
// citation tail and a trailing comma from a path token.
func generatedDataPathToken(path string) string {
	path = strings.TrimSuffix(path, ",")
	if at := strings.LastIndex(path, ":"); at > 0 {
		tail := path[at+1:]
		isNumber := func(s string) bool {
			return s != "" && strings.IndexFunc(s, func(r rune) bool { return r < '0' || r > '9' }) < 0
		}
		if start, _, hasRange := strings.Cut(tail, "-"); isNumber(start) && (!hasRange || isNumber(tail[len(start)+1:])) {
			path = path[:at]
		}
	}
	return path
}

func normalizeGeneratedDataPath(path string) string {
	path = strings.ReplaceAll(path, "\\", "/")
	return strings.TrimPrefix(path, "./")
}

// HasBlockedMissingInput reports whether a visible line of the report
// pairs a BLOCKED marker with a missing input: the line names BLOCKED and
// one of the missing-input phrases (`missing`, `absent`, `not found`,
// `does not exist`, `no input`), as in `- [partial] BLOCKED: missing input
// ...` or `BLOCKED: data/raw.csv is missing`. A BLOCKED line with none of
// the phrases does not count.
func HasBlockedMissingInput(text string) bool {
	for _, line := range VisibleLines(text) {
		lower := lowerASCII(line)
		if !strings.Contains(lower, "blocked") {
			continue
		}
		for _, phrase := range []string{"missing", "absent", "not found", "does not exist", "no input"} {
			if strings.Contains(lower, phrase) {
				return true
			}
		}
	}
	return false
}
