package gittree

import (
	"path"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

// The limits that keep a derived value specific. They were set against the
// merges of this repository (SOH-893).
const (
	staleLineMinRunes = 20
	// The fixed text of a string, without placeholders and edge punctuation.
	// Below staleStringFreeRunes a hit in program code must be the whole
	// quoted string: a short phrase also occurs inside unrelated text.
	staleStringMinRunes  = 12
	staleStringFreeRunes = 20
	staleMinLetters      = 10
	staleMaxValueBytes   = 1000
	// A derived value in more unchanged files than this is common.
	staleCommonFiles = 3
)

// staleCandidate is one old value to search: its text, where it came from and
// the spellings that mean the same text inside a quoted string.
type staleCandidate struct {
	value  string
	source string
	forms  []string
	// code is the extension of the program file a removed line came from.
	code string
	// test is true when only test files lost the value.
	test bool
}

// in reports whether the line holds the value as a whole: a value that starts
// or ends with a letter, a digit or "_" does not match inside a longer word.
func (c staleCandidate) in(line string) bool {
	return c.each(line, func(int, int) bool { return true })
}

// means reports whether a hit can be a leftover of the value and not a
// coincidence. A line of code that another file of the same language also has
// is an idiom, so it counts only inside a string there. A short string counts
// in program code only as a whole quoted string.
func (c staleCandidate) means(name, line string) bool {
	ext := strings.ToLower(path.Ext(name))
	switch {
	case c.source == StaleSourceLine && c.code != "" && c.code == ext:
		return c.each(line, func(from, _ int) bool { return staleInsideQuotes(line[:from]) })
	case c.source == StaleSourceString && staleProgramExts[ext] && utf8.RuneCountInString(staleFixedText(c.value)) < staleStringFreeRunes:
		return c.each(line, func(from, to int) bool {
			before := strings.TrimSuffix(line[:from], `\`)
			after := strings.TrimPrefix(line[to:], `\`)
			return before != "" && after != "" && staleQuote(line[from-1]) && staleQuote(after[0])
		})
	}
	return true
}

func staleQuote(b byte) bool { return b == '"' || b == '\'' || b == '`' }

// staleInsideQuotes reports whether a quote is open at the end of prefix.
func staleInsideQuotes(prefix string) bool {
	open := byte(0)
	for i := 0; i < len(prefix); i++ {
		switch b := prefix[i]; {
		case b == '\\':
			i++
		case open == 0 && staleQuote(b):
			open = b
		case b == open:
			open = 0
		}
	}
	return open != 0
}

// each calls accept with the byte range of every whole occurrence until one
// is accepted.
func (c staleCandidate) each(line string, accept func(from, to int) bool) bool {
	for _, form := range c.forms {
		for from := 0; ; {
			at := strings.Index(line[from:], form)
			if at < 0 {
				break
			}
			at += from
			before, _ := utf8.DecodeLastRuneInString(line[:at])
			after, _ := utf8.DecodeRuneInString(line[at+len(form):])
			first, _ := utf8.DecodeRuneInString(form)
			last, _ := utf8.DecodeLastRuneInString(form)
			if !(staleWordRune(first) && staleWordRune(before) && at > 0) &&
				!(staleWordRune(last) && staleWordRune(after)) && accept(at, at+len(form)) {
				return true
			}
			from = at + 1
		}
	}
	return false
}

func staleWordRune(r rune) bool {
	return r != utf8.RuneError && (r == '_' || unicode.IsLetter(r) || unicode.IsDigit(r))
}

// staleCandidates lists the values to search: the declared ones first, then
// the whole removed lines, then their quoted strings. A derived value that an
// added line still holds did not go away.
func staleCandidates(change staleChange, declared []string) []staleCandidate {
	var out []staleCandidate
	index := map[string]int{}
	add := func(value, source, code string, test bool) {
		if at, seen := index[value]; seen {
			out[at].test = out[at].test && test
			return
		}
		if len(out) >= staleMaxCandidates || len(value) > staleMaxValueBytes || !staleText(value) {
			return
		}
		candidate := staleCandidate{value: value, source: source, forms: staleForms(value), code: code, test: test}
		if source != StaleSourceDeclared {
			for _, form := range candidate.forms {
				if strings.Contains(change.added, form) {
					return
				}
			}
		}
		index[value] = len(out)
		out = append(out, candidate)
	}
	for _, value := range declared {
		add(value, StaleSourceDeclared, "", false)
	}
	for _, removed := range change.removed {
		if line := strings.TrimSpace(removed.text); !staleIgnoredPath(removed.path) && staleSpecificLine(line) {
			code := strings.ToLower(path.Ext(removed.path))
			if !staleProgramExts[code] {
				code = ""
			}
			add(line, StaleSourceLine, code, staleTestPath(removed.path))
		}
	}
	var scan staleStringScanner
	for _, removed := range change.removed {
		if !removed.joined {
			scan = staleStringScanner{}
		}
		values := scan.line(removed.text)
		if staleIgnoredPath(removed.path) || staleImportLine(removed.text) {
			continue
		}
		for _, value := range values {
			for _, part := range staleStringParts(value) {
				if staleSpecificString(part) {
					add(part, StaleSourceString, "", staleTestPath(removed.path))
				}
			}
		}
	}
	return out
}

// staleForms returns the value and its spellings on the other side of a quote:
// with the quotes escaped, and with the escapes resolved.
func staleForms(value string) []string {
	forms := []string{value}
	if strings.Contains(value, `"`) && !strings.Contains(value, `\"`) {
		forms = append(forms, strings.ReplaceAll(value, `"`, `\"`))
	}
	if plain := staleUnescape.Replace(value); plain != value {
		forms = append(forms, plain)
	}
	return forms
}

var staleUnescape = strings.NewReplacer(`\"`, `"`, `\'`, `'`, "\\`", "`")

// staleStringScanner reads the quoted strings of consecutive removed lines. A
// back quote left open continues on the next line.
type staleStringScanner struct {
	open bool
}

func (s *staleStringScanner) line(text string) []string {
	var out []string
	i := 0
	if s.open {
		end := staleQuoteEnd(text, 0, '`')
		if end < 0 {
			return []string{strings.TrimSpace(text)}
		}
		out = append(out, strings.TrimSpace(text[:end]))
		s.open = false
		i = end + 1
	}
	for i < len(text) {
		quote := text[i]
		if quote == '\\' {
			i += 2
			continue
		}
		if quote != '"' && quote != '\'' && quote != '`' {
			i++
			continue
		}
		run := 1
		for i+run < len(text) && text[i+run] == quote {
			run++
		}
		if run == 2 {
			i += 2
			continue
		}
		if run > 2 {
			// A code fence or a triple quote is not a string of this line.
			i += run
			continue
		}
		// An apostrophe inside a word opens nothing.
		if quote == '\'' && i > 0 {
			if before, _ := utf8.DecodeLastRuneInString(text[:i]); staleWordRune(before) {
				i++
				continue
			}
		}
		end := staleQuoteEnd(text, i+1, quote)
		if end < 0 {
			if quote == '`' {
				s.open = true
				return append(out, strings.TrimSpace(text[i+1:]))
			}
			i++
			continue
		}
		out = append(out, text[i+1:end])
		i = end + 1
	}
	return out
}

func staleQuoteEnd(text string, from int, quote byte) int {
	for i := from; i < len(text); i++ {
		switch text[i] {
		case '\\':
			i++
		case quote:
			return i
		}
	}
	return -1
}

var stalePlaceholderRE = regexp.MustCompile(`\$\{[^}]*\}|%[-+# 0-9.*]*[a-zA-Z]|\\[nrt]`)

// staleStringParts returns the string and, when it has placeholders or line
// escapes, the fixed texts between them: a test pins the rendered message.
func staleStringParts(value string) []string {
	value = strings.TrimSpace(value)
	parts := []string{value}
	if stalePlaceholderRE.MatchString(value) {
		for _, part := range stalePlaceholderRE.Split(value, -1) {
			parts = append(parts, strings.Trim(part, " \t'\"`:,;()"))
		}
	}
	return parts
}

var (
	staleImportRE  = regexp.MustCompile(`^\s*(?:import\b|from\s+\S+\s+import\b|export\b.*\bfrom\s|\}\s*from\s|(?:[\w.]+\s+)?"[^"\s]+/[^"\s]+"\s*$|#include\b|use\s+[\w:]+|.*\brequire\()`)
	staleLicenseRE = regexp.MustCompile(`(?i)\b(?:copyright|licen[sc]ed?|spdx-)`)
)

func staleImportLine(line string) bool { return staleImportRE.MatchString(line) }

func staleLetters(value string) int {
	count := 0
	for _, r := range value {
		if unicode.IsLetter(r) {
			count++
		}
	}
	return count
}

func staleSpecificLine(line string) bool {
	return utf8.RuneCountInString(line) >= staleLineMinRunes && staleLetters(line) >= staleMinLetters &&
		staleLetters(line)*3 >= utf8.RuneCountInString(line) &&
		!staleImportLine(line) && !staleLicenseRE.MatchString(line)
}

func staleSpecificString(value string) bool {
	fixed := staleFixedText(value)
	return utf8.RuneCountInString(fixed) >= staleStringMinRunes && staleLetters(fixed) >= staleMinLetters &&
		staleLetters(fixed)*2 >= utf8.RuneCountInString(fixed) && !staleLicenseRE.MatchString(value)
}

// staleFixedText is the value without placeholders and edge punctuation.
func staleFixedText(value string) string {
	return strings.TrimFunc(stalePlaceholderRE.ReplaceAllString(value, ""), func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r)
	})
}

// common reports a derived value that says nothing about this change: it is in
// many files, or only a test lost it while the product still has it.
func (c staleCandidate) common(hits []staleHit) bool {
	files := map[string]bool{}
	for _, hit := range hits {
		if c.test && !staleTestPath(hit.path) {
			return true
		}
		files[hit.path] = true
	}
	return len(files) > staleCommonFiles
}

var staleTestPathRE = regexp.MustCompile(`(?i)(?:^|/)(?:tests?|__tests__|e2e|specs?)/|[._-](?:test|spec)\.[a-z]+$|(?:^|/)test_[^/]*\.py$|Tests?\.(?:swift|java|kt|cs)$`)

func staleTestPath(name string) bool { return staleTestPathRE.MatchString(name) }

// staleProgramExts are the languages whose lines are code, not configuration
// or prose.
var staleProgramExts = map[string]bool{
	".go": true, ".js": true, ".jsx": true, ".mjs": true, ".cjs": true, ".ts": true, ".tsx": true, ".mts": true, ".cts": true,
	".vue": true, ".svelte": true, ".py": true, ".rb": true, ".rs": true, ".swift": true, ".java": true, ".kt": true, ".kts": true,
	".cs": true, ".c": true, ".h": true, ".cc": true, ".cpp": true, ".hpp": true, ".m": true, ".mm": true, ".php": true,
	".scala": true, ".ex": true, ".exs": true, ".lua": true, ".dart": true, ".zig": true, ".sh": true, ".bash": true, ".zsh": true,
	".ps1": true, ".sql": true, ".css": true, ".scss": true,
}

var staleIgnoredDirs = map[string]bool{
	"vendor": true, "node_modules": true, "third_party": true, "testdata": true, "fixtures": true, "__fixtures__": true,
	"__snapshots__": true, "snapshots": true, "golden": true, "goldens": true, "dist": true, "generated": true, "__generated__": true,
}

var staleIgnoredNames = map[string]bool{
	"go.sum": true, "package-lock.json": true, "npm-shrinkwrap.json": true, "pnpm-lock.yaml": true, "bun.lockb": true,
	"composer.lock": true, "gemfile.lock": true, "license": true, "notice": true, "copying": true,
}

// staleIgnoredPath reports a path that does not count: a lock file, vendored
// or generated code, a changelog, a license or a frozen fixture.
func staleIgnoredPath(name string) bool {
	parts := strings.Split(strings.ToLower(name), "/")
	for _, dir := range parts[:len(parts)-1] {
		if staleIgnoredDirs[dir] {
			return true
		}
	}
	base := parts[len(parts)-1]
	stem, _, _ := strings.Cut(base, ".")
	switch stem {
	case "changelog", "changes", "history", "license", "licence", "copying", "notice":
		return true
	}
	if staleIgnoredNames[base] || strings.Contains(base, ".gen.") || strings.Contains(base, ".generated.") || strings.Contains(base, ".min.") {
		return true
	}
	switch path.Ext(base) {
	case ".lock", ".snap", ".golden", ".map":
		return true
	}
	return strings.HasSuffix(base, ".pb.go") || strings.HasSuffix(base, "_generated.go")
}
