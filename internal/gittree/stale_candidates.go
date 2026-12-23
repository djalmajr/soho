package gittree

import (
	"path"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/djalmajr/soho/internal/reportscan"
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
	// The places of the candidate cap that only strings can take, so that many
	// removed lines leave room for them.
	staleStringPlaces = 150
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
	// span is true when only code spans of prose lost the value.
	span bool
	// from is the first removed line that held the value, in the order of the
	// diff; at is its position there. A declared value has none.
	from stalePlace
	at   int
}

// stalePlace is one line of a file.
type stalePlace struct {
	path string
	line int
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
	ext := staleExt(name)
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
			if reportscan.WholeWordAt(line, at, at+len(form)) && accept(at, at+len(form)) {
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
// the whole removed lines, then their quoted strings. A derived value that the
// added lines still hold as a whole did not go away.
func staleCandidates(change staleChange, declared []string) []staleCandidate {
	var fixed, lines, texts []*staleCandidate
	known := map[string]*staleCandidate{}
	addedLines := map[string]bool{}
	for line := range strings.SplitSeq(change.added, "\n") {
		addedLines[strings.TrimSpace(line)] = true
	}
	unwrapped := staleUnwrap(change.added)
	add := func(list *[]*staleCandidate, value, source string, at int, span bool) {
		removed := change.removed[at]
		test := staleTestPath(removed.path)
		if candidate := known[value]; candidate != nil {
			if candidate.source != StaleSourceDeclared {
				candidate.test = candidate.test && test
				candidate.span = candidate.span && span
				if at < candidate.at {
					candidate.from, candidate.at = removed.place(), at
				}
			}
			return
		}
		if len(*list) >= staleMaxCandidates || len(value) > staleMaxValueBytes || !staleText(value) {
			return
		}
		candidate := &staleCandidate{value: value, source: source, forms: staleForms(value), test: test, span: span, from: removed.place(), at: at}
		if addedLines[value] || candidate.in(change.added) {
			return
		}
		if staleProseExts[staleExt(removed.path)] && (staleCandidate{forms: []string{staleUnwrap(value)}}).in(unwrapped) {
			return
		}
		if ext := staleExt(removed.path); source == StaleSourceLine && staleProgramExts[ext] {
			candidate.code = ext
		}
		known[value] = candidate
		*list = append(*list, candidate)
	}
	for _, value := range declared {
		if known[value] == nil && len(value) <= staleMaxValueBytes && staleText(value) {
			known[value] = &staleCandidate{value: value, source: StaleSourceDeclared, forms: staleForms(value)}
			fixed = append(fixed, known[value])
		}
	}
	for at, removed := range change.removed {
		if line := strings.TrimSpace(removed.text); !staleIgnoredPath(removed.path) && !staleImportLine(removed.path, line) && staleSpecificLine(line) {
			add(&lines, line, StaleSourceLine, at, false)
		}
	}
	var scan staleStringScanner
	for at, removed := range change.removed {
		if !removed.joined {
			scan = staleStringScanner{}
		}
		values := scan.line(removed.text)
		if staleIgnoredPath(removed.path) || staleImportLine(removed.path, removed.text) {
			continue
		}
		prose := staleProseExts[staleExt(removed.path)]
		for _, value := range values {
			for _, part := range staleStringParts(value.text, staleExt(removed.path)) {
				if staleSpecificString(part) {
					add(&texts, part, StaleSourceString, at, prose && value.quote == '`')
				}
			}
		}
	}
	room := staleMaxCandidates - len(fixed)
	texts = texts[:min(len(texts), max(staleStringPlaces, room-len(lines)))]
	lines = lines[:min(len(lines), room-len(texts))]
	out := make([]staleCandidate, 0, len(fixed)+len(lines)+len(texts))
	for _, list := range [][]*staleCandidate{fixed, lines, texts} {
		for _, candidate := range list {
			out = append(out, *candidate)
		}
	}
	return out
}

// staleUnwrap joins the lines of prose with one space and drops the quote
// marks at their start, so that a paragraph wrapped at another width compares
// equal.
func staleUnwrap(text string) string {
	var words []string
	for line := range strings.SplitSeq(text, "\n") {
		words = append(words, strings.Fields(strings.TrimLeft(line, "> \t"))...)
	}
	return strings.Join(words, " ")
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

// staleString is one quoted text and its quote.
type staleString struct {
	text  string
	quote byte
}

func (s *staleStringScanner) line(text string) []staleString {
	var out []staleString
	i := 0
	if s.open {
		end := staleQuoteEnd(text, 0, '`')
		if end < 0 {
			return []staleString{{strings.TrimSpace(text), '`'}}
		}
		out = append(out, staleString{strings.TrimSpace(text[:end]), '`'})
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
				return append(out, staleString{strings.TrimSpace(text[i+1:]), quote})
			}
			i++
			continue
		}
		out = append(out, staleString{text[i+1 : end], quote})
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

var stalePowerShellBreakRE = regexp.MustCompile("`([nrt])")

var stalePlaceholderRE = regexp.MustCompile(`\$\{[^}]*\}|%[-+# 0-9.*]*[a-zA-Z]|\\[nrt]`)

// staleStringParts returns the string and, when it has placeholders or line
// escapes, the fixed texts between them: a test pins the rendered message.
func staleStringParts(value, ext string) []string {
	value = strings.TrimSpace(value)
	if ext == ".ps1" {
		// PowerShell escapes with a back quote.
		value = stalePowerShellBreakRE.ReplaceAllString(value, `\$1`)
	}
	parts := []string{value}
	if stalePlaceholderRE.MatchString(value) {
		for _, part := range stalePlaceholderRE.Split(value, -1) {
			parts = append(parts, strings.Trim(part, " \t'\"`:,;()"))
		}
	}
	return parts
}

var staleLicenseRE = regexp.MustCompile(`(?i)\b(?:copyright|licen[sc]ed?|spdx-)`)

// The import lines of each language, by its own keyword. A grouped Go import
// has no keyword: it is a path, alone or after a name.
var (
	staleGoImportRE = regexp.MustCompile(`^\s*(?:import\b.*|(?:([\w.]+)\s+)?"[^"\s]+/[^"\s]+")\s*(?://.*)?$`)
	staleGoWordRE   = regexp.MustCompile(`^(?:return|case|default|goto|go|defer|else|range|const|var|type)$`)
	staleScriptRE   = regexp.MustCompile(`^\s*(?:import(?:\s|["'{*(])|export\b.*\bfrom\s*["']|\}\s*from\s*["']|(?:export\s+)?(?:const|let|var)\s[^=]*=\s*require\(|require\()`)
	stalePythonRE   = regexp.MustCompile(`^\s*(?:import\s+[\w.]|from\s+\S+\s+import\b)`)
	staleRustRE     = regexp.MustCompile(`^\s*(?:pub(?:\([^)]*\))?\s+)?(?:use\s+[\w:{]|extern\s+crate\s)`)
	staleJavaRE     = regexp.MustCompile(`^\s*(?:@\w+\s+)?import\s+[\w.*{` + "`" + `]`)
	staleSharpRE    = regexp.MustCompile(`^\s*(?:global\s+)?using\s+(?:static\s+)?[\w.]+(?:\s*=\s*[\w.<>]+)?\s*;`)
	staleIncludeRE  = regexp.MustCompile(`^\s*(?:#\s*(?:include|import)\b|@import\b)`)
	stalePHPRE      = regexp.MustCompile(`^\s*(?:use\s+[\w\\{]|(?:require|include)(?:_once)?\b)`)
	staleRubyRE     = regexp.MustCompile(`^\s*require(?:_relative)?[\s(]\s*["']`)
	staleLuaRE      = regexp.MustCompile(`^\s*(?:local\s+\w+\s*=\s*)?require\b`)
	staleDartRE     = regexp.MustCompile(`^\s*(?:import|export|part)\s+["']`)
	staleImportREs  = map[string]*regexp.Regexp{
		".js": staleScriptRE, ".jsx": staleScriptRE, ".mjs": staleScriptRE, ".cjs": staleScriptRE, ".ts": staleScriptRE,
		".tsx": staleScriptRE, ".mts": staleScriptRE, ".cts": staleScriptRE, ".vue": staleScriptRE, ".svelte": staleScriptRE,
		".py": stalePythonRE, ".rs": staleRustRE, ".java": staleJavaRE, ".kt": staleJavaRE, ".kts": staleJavaRE,
		".scala": staleJavaRE, ".swift": staleJavaRE, ".cs": staleSharpRE, ".php": stalePHPRE, ".rb": staleRubyRE,
		".lua": staleLuaRE, ".dart": staleDartRE, ".c": staleIncludeRE, ".h": staleIncludeRE, ".cc": staleIncludeRE,
		".cpp": staleIncludeRE, ".hpp": staleIncludeRE, ".m": staleIncludeRE, ".mm": staleIncludeRE,
	}
)

func staleImportLine(name, line string) bool {
	ext := staleExt(name)
	if ext == ".go" {
		match := staleGoImportRE.FindStringSubmatch(line)
		return match != nil && !staleGoWordRE.MatchString(match[1])
	}
	re := staleImportREs[ext]
	return re != nil && re.MatchString(line)
}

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
		!staleLicenseRE.MatchString(line)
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
// many files, only a test lost it while the product still has it, or only the
// prose lost a name that program code still has. hits holds only files that
// count.
func (c staleCandidate) common(hits []staleHit) bool {
	files := map[string]bool{}
	for _, hit := range hits {
		if c.test && !staleTestPath(hit.path) || c.span && staleProgramExts[staleExt(hit.path)] {
			return true
		}
		files[hit.path] = true
	}
	return len(files) > staleCommonFiles
}

var staleTestPathRE = regexp.MustCompile(`(?i)(?:^|/)(?:tests?|__tests__|e2e|specs?)/|[._-](?:test|spec)\.[a-z]+$|(?:^|/)test_[^/]*\.py$|Tests?\.(?:swift|java|kt|cs)$`)

func staleTestPath(name string) bool { return staleTestPathRE.MatchString(name) }

func staleExt(name string) string { return strings.ToLower(path.Ext(name)) }

var staleProseExts = map[string]bool{
	".md": true, ".markdown": true, ".mdx": true, ".txt": true, ".rst": true, ".adoc": true, ".asciidoc": true, ".org": true,
}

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
	"composer.lock": true, "gemfile.lock": true,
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
	// history.go is a program; history, history.md and history.txt are records.
	if ext := path.Ext(base); ext == "" || staleProseExts[ext] {
		stem, _, _ := strings.Cut(base, ".")
		switch stem {
		case "changelog", "changes", "history", "license", "licence", "copying", "notice":
			return true
		}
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
