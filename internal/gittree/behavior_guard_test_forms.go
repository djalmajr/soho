package gittree

import (
	"hash/fnv"
	"path"
	"regexp"
	"sort"
	"strings"
)

// This file is the table of the forms that declare or disable a test, one
// entry for each language. It is a scan of names, not a language parser: the
// contents are data and nothing is executed.
//
// Known limits. Strings are followed over their lines, and a closing bracket
// recovers from an opening one that was misread. A test whose end still cannot
// be told gives no entry for its skips. A test whose name is not a literal at
// the call is not seen. Subtests (t.Run) are not declarations. A build tag,
// runIf and @EnabledIf... are not read as a skip. The context of a JavaScript
// test is known only by the names t, ctx and this.

// testDecl is one declared test: its name and the lines of the declaration and
// of the name. from is the offset where the declaration opens (its annotations,
// when they come first), at the offset of the name, block the offset of the
// bracket that opens the body or the call, and end the offset after it. unsure
// marks a test whose end cannot be told. skips are the forms that disable this
// test, on the declaration or in its body, and its focus.
type testDecl struct {
	name   string
	line   int
	last   int
	from   int
	at     int
	block  int
	end    int
	unsure bool
	skips  []testSkip
}

// skipKind tells what a form disables: its test always, its test under a
// condition or only a part of it, or the other tests (.only).
type skipKind int

const (
	skipAlways skipKind = iota
	skipSometimes
	skipFocus
	skipKinds
)

// testSkip is one form that disables a test: its line, the trimmed text of the
// line and its kind. offset is where the form is, and anchor where the list of
// annotations that holds it can be read from, or the whole call of a JavaScript
// form. inBody marks a call whose kind also depends on the block around it.
// suite is the offset of the suite that the form disables, one more than it, or
// zero.
//
// key, title and the scope belong to a skip that no test holds. key is the
// identity of its suite or class, zero for the others, and title its own name.
// place names where it stands when its suite was renamed. The scope is the range
// that the form disables: the suite, or the whole file for a form at the top
// level. It is empty for a helper.
type testSkip struct {
	line   int
	text   string
	kind   skipKind
	offset int
	anchor int
	inBody bool
	suite  int

	key       uint64
	title     string
	place     int
	scopeFrom int
	scopeEnd  int
}

// testSuite is a named group of tests, a describe or a class. key identifies it
// by its name and the names of the suites around it.
type testSuite struct {
	name string
	at   int
	end  int
	key  uint64
}

// testScan is the content of one side of a file. loose are the skips that no
// declaration holds. doubt are the ones that come after a test without an end,
// which may be its own.
type testScan struct {
	decls  []testDecl
	suites []testSuite
	loose  []testSkip
	doubt  []testSkip
	skips  []testSkip
}

// testLanguage is one row of the table. quotes are the string delimiters that
// end on their line, multiline the ones that do not, triple the ones that also
// have a triple form, and lineComment and blockComment the comment forms. regex
// marks a language with regular expression literals, and rust the raw strings
// and character literals of Rust. scan reads the masked text. annotated returns
// the offset after a list of annotations and the offset of the function name
// under it, or -1. classes finds the name of each class, and indent marks a
// language whose blocks are indented.
type testLanguage struct {
	testPath     func(relPath string) bool
	quotes       string
	multiline    string
	triple       string
	regex        bool
	rust         bool
	lineComment  string
	blockComment bool
	scan         func(s *testSource)
	annotated    func(s *testSource, i int) (read, name int)
	classes      *regexp.Regexp
	indent       bool
}

var (
	goTests     = &testLanguage{testPath: goTestPath, quotes: "\"'", multiline: "`", lineComment: "//", blockComment: true, scan: scanGoTests}
	jsTests     = &testLanguage{testPath: jsTestPath, quotes: "\"'", multiline: "`", regex: true, lineComment: "//", blockComment: true, scan: scanJSTests}
	pythonTests = &testLanguage{testPath: pythonTestPath, quotes: "\"'", triple: "\"'", lineComment: "#", scan: scanPythonTests, annotated: pythonAnnotated, classes: pythonClass, indent: true}
	// Rust keeps its unit tests inside the normal source files.
	rustTests  = &testLanguage{testPath: func(string) bool { return true }, multiline: "\"", rust: true, lineComment: "//", blockComment: true, scan: scanRustTests, annotated: rustAnnotated}
	jvmTests   = &testLanguage{testPath: jvmTestPath, quotes: "\"'`", triple: "\"", lineComment: "//", blockComment: true, scan: scanJVMTests, annotated: annotatedName, classes: braceClass}
	swiftTests = &testLanguage{testPath: swiftTestPath, quotes: "\"", triple: "\"", lineComment: "//", blockComment: true, scan: scanSwiftTests, annotated: annotatedName, classes: braceClass}
)

// testLanguageOf returns the language of a path that holds test code by the
// convention of that language, or nil.
func testLanguageOf(relPath string) *testLanguage {
	var language *testLanguage
	switch path.Ext(relPath) {
	case ".go":
		language = goTests
	case ".js", ".jsx", ".mjs", ".cjs", ".ts", ".tsx", ".mts", ".cts":
		language = jsTests
	case ".py":
		language = pythonTests
	case ".rs":
		language = rustTests
	case ".java", ".kt", ".kts":
		language = jvmTests
	case ".swift":
		language = swiftTests
	default:
		return nil
	}
	if !language.testPath(relPath) {
		return nil
	}
	return language
}

func goTestPath(relPath string) bool {
	return strings.HasSuffix(relPath, "_test.go")
}

// jsTestPath follows the default patterns of node:test, bun, Jest, Vitest and
// Playwright, with the e2e and cy infixes in common use.
func jsTestPath(relPath string) bool {
	name := strings.TrimSuffix(path.Base(relPath), path.Ext(relPath))
	if name == "test" || strings.HasPrefix(name, "test-") {
		return true
	}
	for _, suffix := range []string{".test", ".spec", ".e2e", ".cy", "_test", "_spec", "-test"} {
		if strings.HasSuffix(name, suffix) {
			return true
		}
	}
	return testDir(relPath, func(dir string) bool {
		switch dir {
		case "test", "tests", "__tests__", "spec", "specs", "e2e":
			return true
		}
		return false
	})
}

func pythonTestPath(relPath string) bool {
	name := strings.TrimSuffix(path.Base(relPath), ".py")
	if strings.HasPrefix(name, "test_") || strings.HasSuffix(name, "_test") || name == "tests" || name == "conftest" {
		return true
	}
	return testDir(relPath, func(dir string) bool { return dir == "test" || dir == "tests" })
}

// jvmTestPath accepts the Maven and Gradle source sets (test, androidTest,
// commonTest) and the class names that Surefire and Failsafe select.
func jvmTestPath(relPath string) bool {
	name := strings.TrimSuffix(path.Base(relPath), path.Ext(relPath))
	for _, suffix := range []string{"Test", "Tests", "TestCase", "IT"} {
		if strings.HasSuffix(name, suffix) {
			return true
		}
	}
	return testDir(relPath, func(dir string) bool {
		return dir == "test" || dir == "tests" || strings.HasSuffix(dir, "Test")
	})
}

func swiftTestPath(relPath string) bool {
	name := strings.TrimSuffix(path.Base(relPath), ".swift")
	if strings.HasSuffix(name, "Test") || strings.HasSuffix(name, "Tests") {
		return true
	}
	return testDir(relPath, func(dir string) bool { return strings.HasSuffix(dir, "Tests") })
}

// testDir reports whether a directory of the path satisfies match.
func testDir(relPath string, match func(dir string) bool) bool {
	dirs := strings.Split(relPath, "/")
	for _, dir := range dirs[:len(dirs)-1] {
		if match(dir) {
			return true
		}
	}
	return false
}

// testSource is one file under scan. masked has the length and the line breaks
// of text, with comments blanked and the content of strings replaced, so an
// offset found in masked reads the real name from text.
type testSource struct {
	text      string
	masked    string
	multi     [][2]int // ranges of the strings that span lines
	broken    []int    // where a string opens that never closes
	starts    []int    // offset of each line
	continued []bool   // lines that start inside a string
	pairs     map[int]int
	opens     map[int]int
	parents   []int
	out       testScan
}

// scanTestSource lists the declarations and the disabling forms of one file, in
// source order. A path that is not test code has none.
func scanTestSource(relPath string, lines []string) testScan {
	language := testLanguageOf(relPath)
	if language == nil || len(lines) == 0 {
		return testScan{}
	}
	s := &testSource{text: strings.Join(lines, "\n")}
	s.mask(language)
	offset := 0
	for _, line := range lines {
		s.starts = append(s.starts, offset)
		offset += len(line) + 1
	}
	s.continued = make([]bool, len(lines)+1)
	for _, span := range s.multi {
		for line := s.line(span[0]) + 1; line <= s.line(span[1]-1); line++ {
			s.continued[line] = true
		}
	}
	s.pairBrackets()
	language.scan(s)
	if language.classes != nil {
		for _, m := range language.classes.FindAllStringSubmatchIndex(s.masked, -1) {
			if name := s.text[m[2]:m[3]]; name != "func" {
				_, end := s.body(language, m[3], false)
				s.out.suites = append(s.out.suites, testSuite{name: name, at: m[2], end: end})
			}
		}
	}
	sort.SliceStable(s.out.decls, func(i, j int) bool { return s.out.decls[i].at < s.out.decls[j].at })
	sort.SliceStable(s.out.suites, func(i, j int) bool { return s.out.suites[i].at < s.out.suites[j].at })
	sort.SliceStable(s.out.skips, func(i, j int) bool { return s.out.skips[i].offset < s.out.skips[j].offset })
	s.measure(language)
	s.attachSkips(language)
	return s.out
}

// measure finds the end of each test and the identity of each suite.
func (s *testSource) measure(language *testLanguage) {
	for i := range s.out.decls {
		decl := &s.out.decls[i]
		if decl.block == 0 {
			decl.block, decl.end = s.body(language, decl.at+len(decl.name), true)
		}
		first := sort.SearchInts(s.broken, decl.from)
		decl.unsure = decl.end == 0 || first < len(s.broken) && s.broken[first] < decl.end
	}
	var open []int
	for i := range s.out.suites {
		suite := &s.out.suites[i]
		for len(open) > 0 && s.out.suites[open[len(open)-1]].end <= suite.at {
			open = open[:len(open)-1]
		}
		hash := fnv.New64a()
		if n := len(open); n > 0 {
			parent := s.out.suites[open[n-1]].key
			for shift := 0; shift < 64; shift += 8 {
				hash.Write([]byte{byte(parent >> shift)})
			}
		}
		hash.Write([]byte(suite.name))
		suite.key = hash.Sum64() | 1
		open = append(open, i)
	}
}

// attachSkips gives each skip to the test it disables: the innermost test whose
// body or call holds it, or the function under its list of annotations. The
// others are loose: a skip of a whole suite, class or file, or one in a helper.
// One pass over the sorted lists and the brackets keeps it linear.
func (s *testSource) attachSkips(language *testLanguage) {
	decls := s.out.decls
	declAt := make(map[int]int, len(decls))
	for i := range decls {
		declAt[decls[i].at] = i
	}
	suiteAt := make(map[int]int, len(s.out.suites))
	for i := range s.out.suites {
		suiteAt[s.out.suites[i].at] = i
	}
	var open, brackets []int
	next, bracket, read, under := 0, 0, 0, -1
	for _, skip := range s.out.skips {
		for ; next < len(decls) && decls[next].from <= skip.offset; next++ {
			open = append(open, next)
		}
		for len(open) > 0 && decls[open[len(open)-1]].end <= skip.offset {
			open = open[:len(open)-1]
		}
		for ; bracket < skip.offset; bracket++ {
			if _, ok := s.pairs[bracket]; ok {
				brackets = append(brackets, bracket)
			} else if _, ok := s.opens[bracket]; ok {
				brackets = brackets[:len(brackets)-1]
			}
		}
		owner := -1
		if n := len(open); n > 0 {
			owner = open[n-1]
		}
		annotated := language.annotated != nil && s.at(skip.anchor) != 0 && strings.IndexByte("@#", s.at(skip.anchor)) >= 0
		if annotated {
			if skip.anchor >= read {
				read, under = language.annotated(s, skip.anchor)
			}
			if i, ok := declAt[under]; ok && under >= 0 {
				owner = i
			} else if m := s.classUnder(read); m >= 0 {
				owner, skip.suite = -1, m+1
			}
		}
		if skip.suite > 0 {
			owner = -1
			if i, ok := suiteAt[skip.suite-1]; ok {
				suite := s.out.suites[i]
				skip.key, skip.title, skip.scopeFrom, skip.scopeEnd = suite.key, suite.name, suite.at, suite.end
			}
		}
		if skip.inBody && !s.direct(language, skip, owner, brackets) {
			skip.kind = skipSometimes
		}
		switch {
		case owner >= 0:
			decls[owner].skips = append(decls[owner].skips, skip)
			continue
		case skip.suite > 0 || annotated:
		case next > 0 && decls[next-1].end == 0:
			s.out.doubt = append(s.out.doubt, skip)
			continue
		case language.indent && s.parent(s.line(skip.offset)) == 0, !language.indent && len(brackets) == 0:
			skip.scopeEnd = len(s.text)
		}
		s.out.loose = append(s.out.loose, skip)
	}
}

// direct reports a call that runs whenever its test or helper runs: it stands
// in the first block of the function, under no condition. The brackets are the
// ones open around it.
func (s *testSource) direct(language *testLanguage, skip testSkip, owner int, brackets []int) bool {
	if language.indent {
		return s.directLine(skip.offset)
	}
	if language == jsTests && s.jsGuarded(skip.anchor) {
		return false
	}
	if len(brackets) == 0 {
		return true
	}
	inner := brackets[len(brackets)-1]
	if owner >= 0 {
		block := s.out.decls[owner].block
		// The body of a JavaScript test is the block, or the expression, of a
		// function inside its call.
		return inner == block || language == jsTests && s.at(inner) == '{' && len(brackets) > 1 && brackets[len(brackets)-2] == block
	}
	if s.at(inner) != '{' {
		return false
	}
	// A semicolon inside the line is part of the header: if err := f(); err != nil.
	header := s.masked[max(0, inner-256):inner]
	start := max(strings.LastIndexAny(header, "{}"), strings.LastIndex(header, ";\n"))
	return !blockCondition.MatchString(header[start+1:])
}

// blockCondition is a word that makes the block after it conditional.
var blockCondition = regexp.MustCompile(`\b(?:if|else|for|while|switch|case|guard|catch|select)\b`)

// directLine is direct for an indented language: no condition before the call on
// its line, and only functions, classes, with and try around it.
func (s *testSource) directLine(offset int) bool {
	line := s.line(offset)
	switch strings.TrimSpace(s.masked[s.starts[line-1]:offset]) {
	case "", "raise", "return", "await":
	default:
		return false
	}
	for range 64 {
		if line = s.parent(line); line == 0 {
			return true
		}
		header := s.starts[line-1]
		if first := s.space(header); s.at(first) == ')' {
			// The last line of a signature that spans lines.
			if open, ok := s.opens[first]; ok {
				header = s.starts[s.line(open)-1]
			}
		}
		switch identPrefix(strings.TrimLeft(s.window(header), " \t")) {
		case "def", "class":
			return true
		case "async", "with", "try":
			// async def, async with: the block itself runs always.
		default:
			return false
		}
	}
	return false
}

// indentOf is the indentation of a line, or -1 for one that opens no statement:
// blank, or inside a string that spans lines.
func (s *testSource) indentOf(line int) int {
	i := s.starts[line-1]
	for s.at(i) == ' ' || s.at(i) == '\t' {
		i++
	}
	if c := s.at(i); s.continued[line] || c == '\n' || c == '\r' || c == 0 {
		return -1
	}
	return i - s.starts[line-1]
}

// parent is the closest line above with a smaller indentation, or zero.
func (s *testSource) parent(line int) int {
	if s.parents == nil {
		s.parents = make([]int, len(s.starts)+1)
		var open []int
		for n := 1; n <= len(s.starts); n++ {
			width := s.indentOf(n)
			if width < 0 {
				continue
			}
			for len(open) > 0 && s.indentOf(open[len(open)-1]) >= width {
				open = open[:len(open)-1]
			}
			if len(open) > 0 {
				s.parents[n] = open[len(open)-1]
			}
			open = append(open, n)
		}
	}
	return s.parents[line]
}

// body returns the bracket that opens the block of a function or class whose
// name ends at i, and the offset after the block. A function without a block
// ends where the next statement starts. The end is zero when it cannot be told.
func (s *testSource) body(language *testLanguage, i int, function bool) (block, end int) {
	if language.indent {
		return -1, s.indentBody(i)
	}
	if function {
		open := strings.IndexByte(s.window(i), '(')
		if open < 0 {
			return -1, 0
		}
		i += open
	}
	limit := min(len(s.masked), i+testWindow)
	for i < limit {
		switch s.masked[i] {
		case '(', '[':
			after, ok := s.closing(i)
			if !ok {
				return -1, 0
			}
			i = after
			continue
		case '{':
			after, ok := s.closing(i)
			if !ok {
				return -1, 0
			}
			return i, after
		case ';', '}', '@', '#':
			return -1, i
		}
		i++
	}
	if i >= len(s.masked) {
		return -1, len(s.masked)
	}
	return -1, 0
}

// indentBody is the end of the lines after a Python def or class that are
// indented more than it.
func (s *testSource) indentBody(nameEnd int) int {
	line := s.line(nameEnd)
	own := s.indentOf(line)
	if i := s.space(nameEnd); s.at(i) == '(' {
		if end, ok := s.closing(i); ok {
			line = s.line(end - 1)
		}
	}
	for line++; line <= len(s.starts); line++ {
		if width := s.indentOf(line); width >= 0 && width <= own {
			return s.starts[line-1]
		}
	}
	return len(s.text) + 1
}

// line is the 1-based line of an offset.
func (s *testSource) line(offset int) int {
	return sort.SearchInts(s.starts, offset+1)
}

// declare records a test named by text[start:end], with its form opening at
// first.
func (s *testSource) declare(first, start, end, line int) {
	s.out.decls = append(s.out.decls, testDecl{name: s.text[start:end], line: s.line(line), last: s.line(start), from: first, at: start})
}

// testTextLimit bounds the text kept for the line of a skip. The comparison
// reads it once for each skip, and one line can hold thousands of them.
const testTextLimit = 256

// skip records a disabling form at an offset.
func (s *testSource) skip(offset int, kind skipKind) *testSkip {
	line := s.line(offset)
	text := s.text[s.starts[line-1]:]
	if line < len(s.starts) {
		text = s.text[s.starts[line-1]:s.starts[line]]
	}
	text = strings.TrimSpace(text)
	text = text[:min(len(text), testTextLimit)]
	s.out.skips = append(s.out.skips, testSkip{line: line, text: text, kind: kind, offset: offset, anchor: offset})
	return &s.out.skips[len(s.out.skips)-1]
}

// kindOf is the kind of a form that takes a condition as its first argument:
// always when the condition is written as true. i is before the arguments.
func (s *testSource) kindOf(i int) skipKind {
	if alwaysTrue.MatchString(s.window(i)) {
		return skipAlways
	}
	return skipSometimes
}

var alwaysTrue = regexp.MustCompile(`^\s*\(\s*(?:condition\s*=\s*)?[Tt]rue\s*[,)]`)

// testStringByte replaces every byte inside a masked string.
const testStringByte = '\x01'

// maskMaxOpen bounds the searches for the end of a string that never closes, so
// hostile input cannot make the mask quadratic.
const maskMaxOpen = 8

// mask blanks the comments and hides the content of the strings. A string of one
// line that never closes hides the rest of its line. One that can span lines and
// never closes is handled in the same way, and its place is kept, because
// nothing after it is certain.
func (s *testSource) mask(language *testLanguage) {
	text := s.text
	out := []byte(text)
	hide := func(from, to int, with byte) {
		for ; from < to; from++ {
			if text[from] != '\n' {
				out[from] = with
			}
		}
	}
	blockCloses := language.blockComment
	last := -1 // the last byte of code, for the start of a regular expression
	for i := 0; i < len(text); {
		c := text[i]
		if blockCloses && strings.HasPrefix(text[i:], "/*") {
			if end := strings.Index(text[i+2:], "*/"); end >= 0 {
				hide(i, i+end+4, ' ')
				i += end + 4
				continue
			}
			blockCloses = false
		}
		if strings.HasPrefix(text[i:], language.lineComment) {
			end := lineEnd(text, i)
			hide(i, end, ' ')
			i = end
			continue
		}
		if language.regex && c == '/' && regexCanStart(out, last) {
			if end := regexEnd(text, i); end > 0 {
				hide(i+1, end-1, testStringByte)
				last, i = end-1, end
				continue
			}
		}
		open, long := stringAt(text, i, language)
		if open == 0 {
			if c != ' ' && c != '\t' && c != '\r' && c != '\n' {
				last = i
			}
			i++
			continue
		}
		start, end, close := i+open, -1, 0
		if long {
			if len(s.broken) < maskMaxOpen {
				end, close = longStringEnd(text, i, open, language)
			}
			if end < 0 {
				s.broken = append(s.broken, i)
			}
		}
		if end < 0 {
			end, close = shortStringEnd(text, start, text[start-1])
		}
		hide(start, end, testStringByte)
		if strings.IndexByte(text[start:end], '\n') >= 0 {
			s.multi = append(s.multi, [2]int{i, end + close})
		}
		i = end + close
		last = i - 1
	}
	s.masked = string(out)
}

// lineEnd is the offset of the line break after i, or the end of the text.
func lineEnd(text string, i int) int {
	if end := strings.IndexByte(text[i:], '\n'); end >= 0 {
		return i + end
	}
	return len(text)
}

// stringAt returns the length of the delimiter that opens a string at i, zero
// when none does, and whether the string can span lines.
func stringAt(text string, i int, language *testLanguage) (open int, long bool) {
	c := text[i]
	if language.rust {
		if c == '\'' && i+2 < len(text) && (text[i+1] == '\\' || text[i+2] == '\'') {
			// A character, not a lifetime.
			return 1, false
		}
		if c == 'r' && (i == 0 || !identByte(text[i-1]) || text[i-1] == 'b' && (i == 1 || !identByte(text[i-2]))) {
			j := i + 1
			for j < len(text) && text[j] == '#' {
				j++
			}
			if j < len(text) && text[j] == '"' {
				return j + 1 - i, true
			}
		}
	}
	switch {
	case strings.IndexByte(language.triple, c) >= 0 && i+2 < len(text) && text[i+1] == c && text[i+2] == c:
		return 3, true
	case strings.IndexByte(language.multiline, c) >= 0:
		return 1, true
	case strings.IndexByte(language.quotes, c) >= 0:
		return 1, false
	}
	return 0, false
}

// shortStringEnd is the end of the content of a string of one line and the
// length of its closing quote, zero when the line ends first.
func shortStringEnd(text string, i int, quote byte) (end, close int) {
	for ; i < len(text) && text[i] != '\n'; i++ {
		if text[i] == quote {
			return i, 1
		}
		if text[i] == '\\' && i+1 < len(text) && text[i+1] != '\n' {
			i++
		}
	}
	return i, 0
}

// longStringEnd is shortStringEnd for a string that can span lines, with -1
// when it never closes.
func longStringEnd(text string, at, open int, language *testLanguage) (end, close int) {
	start := at + open
	switch {
	case language.regex:
		return templateEnd(text, start), 1
	case language == goTests:
		if end := strings.IndexByte(text[start:], '`'); end >= 0 {
			return start + end, 1
		}
		return -1, 0
	case text[at] == 'r':
		// The raw string of Rust: the same number of # closes it.
		mark := `"` + text[at+1:start-1]
		if end := strings.Index(text[start:], mark); end >= 0 {
			return start + end, len(mark)
		}
		return -1, 0
	}
	mark := text[at:start]
	for i := start; i < len(text); i++ {
		if text[i] == '\\' {
			i++
		} else if strings.HasPrefix(text[i:], mark) {
			return i, open
		}
	}
	return -1, 0
}

// templateEnd is the closing backtick of a template literal, with the
// expressions, strings and templates inside it, or -1.
func templateEnd(text string, i int) int {
	const inTemplate = -1
	state := []int{inTemplate}
	for ; i < len(text); i++ {
		top := len(state) - 1
		c := text[i]
		if state[top] == inTemplate {
			switch {
			case c == '\\':
				i++
			case c == '`':
				if top == 0 {
					return i
				}
				state = state[:top]
			case c == '$' && i+1 < len(text) && text[i+1] == '{':
				i++
				state = append(state, 0)
			}
			continue
		}
		switch c {
		case '`':
			state = append(state, inTemplate)
		case '{':
			state[top]++
		case '}':
			if state[top] == 0 {
				state = state[:top]
			} else {
				state[top]--
			}
		case '\'', '"':
			end, close := shortStringEnd(text, i+1, c)
			if close > 0 {
				i = end
			}
		}
	}
	return -1
}

// regexCanStart tells a regular expression from a division by the code before
// the slash.
func regexCanStart(out []byte, last int) bool {
	if last < 0 {
		return true
	}
	if strings.IndexByte("(,=:[!&|?{;", out[last]) >= 0 || out[last] == '>' && last > 0 && out[last-1] == '=' {
		return true
	}
	start := last + 1
	for start > 0 && last-start < 8 && identByte(out[start-1]) {
		start--
	}
	switch string(out[start : last+1]) {
	case "return", "typeof", "case", "in", "of", "do", "else", "void", "throw", "await", "yield":
		return true
	}
	return false
}

// regexWindow bounds a regular expression, for the same reason as testWindow.
const regexWindow = 512

// regexEnd is the offset after the slash that closes the regular expression at
// i, on its line, or zero.
func regexEnd(text string, i int) int {
	class := false
	for j := i + 1; j < min(len(text), i+regexWindow) && text[j] != '\n'; j++ {
		switch text[j] {
		case '\\':
			j++
		case '[':
			class = true
		case ']':
			class = false
		case '/':
			if !class {
				return j + 1
			}
		}
	}
	return 0
}

// space skips white space in the masked text.
func (s *testSource) space(i int) int {
	for i < len(s.masked) && strings.IndexByte(" \t\r\n", s.masked[i]) >= 0 {
		i++
	}
	return i
}

// at reports the masked byte at i, or zero past the end.
func (s *testSource) at(i int) byte {
	if i < 0 || i >= len(s.masked) {
		return 0
	}
	return s.masked[i]
}

// pairBrackets pairs the brackets of the whole file once, so the scan stays
// linear. A closing bracket recovers: when it matches a deeper opening one, the
// unclosed ones above it are dropped. One that matches none is ignored.
func (s *testSource) pairBrackets() {
	s.pairs, s.opens = map[int]int{}, map[int]int{}
	var open []int
	count := map[byte]int{}
	for i := 0; i < len(s.masked); i++ {
		c := s.masked[i]
		if strings.IndexByte("([{", c) >= 0 {
			open = append(open, i)
			count[c]++
			continue
		}
		kind := strings.IndexByte(")]}", c)
		if kind < 0 || count["([{"[kind]] == 0 {
			continue
		}
		for {
			top := open[len(open)-1]
			open = open[:len(open)-1]
			count[s.masked[top]]--
			if s.masked[top] == "([{"[kind] {
				s.pairs[top], s.opens[i] = i, top
				break
			}
		}
	}
}

// closing returns the offset after the bracket that closes the one at i.
func (s *testSource) closing(i int) (int, bool) {
	end, ok := s.pairs[i]
	return end + 1, ok
}

// literal returns the range of the string content that starts at i and closes
// on its line.
func (s *testSource) literal(i int) (start, end int, ok bool) {
	quote := s.at(i)
	if quote != '"' && quote != '\'' && quote != '`' {
		return 0, 0, false
	}
	end = i + 1
	for s.at(end) == testStringByte {
		end++
	}
	return i + 1, end, s.at(end) == quote
}

// testWindow bounds the text read after one annotation or inside one options
// object, so hostile input cannot make the scan quadratic.
const testWindow = 4096

// window is the masked text from i, at most testWindow bytes.
func (s *testSource) window(i int) string {
	return s.masked[i:min(len(s.masked), i+testWindow)]
}

// Go: package testing, "func TestXxx(*testing.T)" with Xxx not starting with a
// lowercase letter, and the Skip, Skipf and SkipNow methods of T, B, F and TB.
var (
	goTestDecl   = regexp.MustCompile(`(?m)^func[ \t]+((?:Test|Fuzz|Benchmark|Example)(?:[^a-z\s(][^\s(]*)?)[ \t]*\(`)
	goTestHandle = regexp.MustCompile(`([\pL_][\pL\pN_]*)\s+(?:\*\s*testing\s*\.\s*[TBF]|testing\s*\.\s*TB)\b`)
	goTestSkip   = regexp.MustCompile(`(?:([\pL_][\pL\pN_]*)|\.\s*T\s*\(\s*\))\s*\.\s*(Skip|Skipf|SkipNow)\s*\(`)
)

func scanGoTests(s *testSource) {
	for _, m := range goTestDecl.FindAllStringSubmatchIndex(s.masked, -1) {
		// TestMain is the entry point of the package, not a test.
		if s.text[m[2]:m[3]] != "TestMain" {
			s.declare(m[0], m[2], m[3], m[0])
		}
	}
	handles := map[string]bool{}
	for _, m := range goTestHandle.FindAllStringSubmatch(s.masked, -1) {
		handles[m[1]] = true
	}
	for _, m := range goTestSkip.FindAllStringSubmatchIndex(s.masked, -1) {
		// Skip is a common method name; only a value declared as a test handle
		// in the file, or the T() of a suite, disables a test.
		if m[2] < 0 || handles[s.masked[m[2]:m[3]]] {
			s.skip(m[4], skipAlways).inBody = true
		}
	}
}

// JavaScript and TypeScript: the chained modifiers of node:test, bun, Jest,
// Vitest and Playwright. The value of jsTestWords tells whether the word takes
// its own argument group before the call that names the test.
var (
	jsTestRoot  = regexp.MustCompile(`\b(?:x?(?:test|it|describe))\b`)
	jsTestWords = map[string]bool{
		"skip": false, "todo": false, "fixme": false, "failing": false, "only": false,
		"fail": false, "fails": false, "concurrent": false, "sequential": false, "serial": false, "shuffle": false,
		"skipIf": true, "runIf": true, "todoIf": true, "failingIf": true, "if": true, "each": true, "for": true,
	}
	jsTestOff    = map[string]bool{"skip": true, "todo": true, "fixme": true, "failing": true, "skipIf": true, "todoIf": true}
	jsTestOption = regexp.MustCompile(`\b(?:skip|todo)\s*:\s*`)
	jsTestFalse  = regexp.MustCompile(`^(?:false|undefined|null)\b`)
	jsTestTrue   = regexp.MustCompile("^(?:true\\b|[\"'`])")
	// The skip method of the test context: t of node:test, ctx of Vitest, this
	// of Mocha. Any other object with a skip method is not a test.
	jsContextSkip = regexp.MustCompile(`\b(?:t|ctx|this)\s*\.\s*skip\s*\(`)
)

func scanJSTests(s *testSource) {
	for _, m := range jsTestRoot.FindAllStringIndex(s.masked, -1) {
		// A member (/re/.test("x"), t.test) and a longer identifier are not the
		// global function.
		if before := s.at(m[0] - 1); before == '.' || before == '$' || before >= 0x80 {
			continue
		}
		s.jsTest(m[0], m[1])
	}
	for _, m := range jsContextSkip.FindAllStringIndex(s.masked, -1) {
		if before := s.at(m[0] - 1); before != '.' && before != '$' && before < 0x80 {
			s.skip(m[0], skipAlways).inBody = true
		}
	}
}

// jsGuarded reports a call behind a condition without a block: if (x) t.skip(),
// x && t.skip().
func (s *testSource) jsGuarded(i int) bool {
	for range 4 {
		for i--; i >= 0 && strings.IndexByte(" \t\r\n", s.masked[i]) >= 0; i-- {
		}
		if i < 0 {
			return false
		}
		if c := s.masked[i]; c == ')' {
			open, ok := s.opens[i]
			if !ok {
				return false
			}
			for open--; open >= 0 && s.masked[open] == ' '; open-- {
			}
			i = open
		} else if !identByte(c) {
			return strings.IndexByte("?:|&", c) >= 0
		}
		start := i + 1
		for start > 0 && i-start < 8 && identByte(s.masked[start-1]) {
			start--
		}
		switch s.masked[start : i+1] {
		case "if", "while", "for", "else":
			return true
		case "return", "await":
			i = start
		default:
			return false
		}
	}
	return false
}

// jsTest reads one root with its chain, its argument groups and its call.
func (s *testSource) jsTest(root, end int) {
	word := strings.TrimPrefix(s.masked[root:end], "x")
	suite := word == "describe"
	declares, called := !suite, false
	off, only := -1, -1
	if s.masked[root] == 'x' {
		off = root
	}
	kind, inBody := skipAlways, false
	last := ""
	i := s.space(end)
	for {
		if s.at(i) == '.' {
			start := s.space(i + 1)
			last = identPrefix(s.masked[start:min(len(s.masked), start+64)])
			if last == "" {
				return
			}
			if _, known := jsTestWords[last]; !known {
				declares = false
			}
			if jsTestOff[last] && off < 0 {
				off = start
			}
			if last == "only" && only < 0 {
				only = start
			}
			i = s.space(start + len(last))
			continue
		}
		if s.at(i) == '<' {
			// Type arguments, on one line.
			if close := strings.IndexAny(s.window(i), "(\n"); close > 0 && s.at(i+close) == '(' && s.at(i+close-1) == '>' {
				i += close
			}
		}
		if jsTestWords[last] {
			after, ok := s.closing(i)
			if s.at(i) == '`' {
				for after = i + 1; s.at(after) == testStringByte || s.at(after) == '\n'; after++ {
				}
				ok = s.at(after) == '`'
				after++
			}
			if ok {
				called = true
				if jsTestOff[last] {
					kind = s.kindOf(i)
				}
				last = ""
				i = s.space(after)
				continue
			}
		}
		break
	}
	named := false
	if s.at(i) == '(' {
		called = true
		arg := s.space(i + 1)
		if start, end, ok := s.literal(arg); ok {
			named = true
			name := unescapeTestName(s.text[start:end])
			after, ok := s.closing(i)
			if !ok {
				after = 0
			}
			if declares {
				s.declare(root, start, end, root)
				decl := &s.out.decls[len(s.out.decls)-1]
				decl.name, decl.block, decl.end = name, i, after
			} else if suite {
				s.out.suites = append(s.out.suites, testSuite{name: name, at: root, end: after})
			}
			if arg = s.space(end + 1); s.at(arg) == ',' {
				arg = s.space(arg + 1)
			}
		}
		if off < 0 && s.at(arg) == '{' {
			off, kind = s.jsOption(arg)
		} else if off >= 0 && !named {
			// The call form of Playwright: test.skip() or test.skip(condition).
			if inBody = true; s.at(arg) != ')' {
				kind = s.kindOf(i)
			}
		}
	}
	if !called {
		if !s.jsChoice(root) {
			return
		}
		kind = skipSometimes
	}
	if off < 0 {
		if only < 0 {
			return
		}
		off, kind, inBody = only, skipFocus, false
	}
	skip := s.skip(off, kind)
	skip.inBody, skip.anchor = inBody, root
	if suite && called {
		skip.suite = root + 1
	}
}

// unescapeTestName removes the backslash before a quote or a backslash, so a
// name keeps its identity when a formatter changes its quotes. Any other escape
// stays apart from the same characters written plainly.
func unescapeTestName(name string) string {
	if strings.IndexByte(name, '\\') < 0 {
		return name
	}
	var out strings.Builder
	for i := 0; i < len(name); i++ {
		if name[i] == '\\' && i+1 < len(name) {
			i++
			if strings.IndexByte("\"'`\\", name[i]) < 0 {
				out.WriteByte(0)
			}
		}
		out.WriteByte(name[i])
	}
	return out.String()
}

// jsOption finds skip or todo in the options object at i, unless its value is
// written as false. The value true or a reason disables the test always, and
// any other value on a condition.
func (s *testSource) jsOption(i int) (int, skipKind) {
	end, ok := s.closing(i)
	if !ok {
		return -1, skipAlways
	}
	body := s.window(i)
	body = body[:min(len(body), end-i)]
	for _, m := range jsTestOption.FindAllStringIndex(body, -1) {
		if value := body[m[1]:]; !jsTestFalse.MatchString(value) {
			if jsTestTrue.MatchString(value) {
				return i + m[0], skipAlways
			}
			return i + m[0], skipSometimes
		}
	}
	return -1, skipAlways
}

// jsChoice reports a modifier that is a value instead of a call, the operand of
// a conditional: "const run = ready ? test : test.skip".
func (s *testSource) jsChoice(i int) bool {
	for i--; i >= 0 && strings.IndexByte(" \t\r\n", s.masked[i]) >= 0; i-- {
	}
	return i >= 0 && strings.IndexByte("?:|&", s.masked[i]) >= 0
}

// Python: the pytest marks and functions and the unittest decorators, also when
// they are imported by name and used as a decorator.
var (
	pythonTestDecl  = regexp.MustCompile(`(?m)^[ \t]*(?:async[ \t]+)?def[ \t]+(test_\w*)[ \t]*\(`)
	pythonTestSkip  = regexp.MustCompile(`\b(?:pytest\s*\.\s*)?mark\s*\.\s*(?:skip|skipif|xfail)\b|\bpytest\s*\.\s*(?:skip|xfail)\s*\(|\bunittest\s*\.\s*(?:skip|skipIf|skipUnless)\b|@[ \t]*(?:skip|skipIf|skipUnless)\b|\bself\s*\.\s*skipTest\s*\(|\braise\s+unittest\s*\.\s*SkipTest\b`)
	pythonDecorator = regexp.MustCompile(`(?m)^[ \t]*(@)`)
	pythonTestFn    = regexp.MustCompile(`^(?:async\s+)?def\s+(\w+)`)
)

func scanPythonTests(s *testSource) {
	read := 0
	for _, m := range pythonTestDecl.FindAllStringSubmatchIndex(s.masked, -1) {
		s.declare(m[2], m[2], m[3], m[2])
	}
	byName := make(map[int]int, len(s.out.decls))
	for i, decl := range s.out.decls {
		byName[decl.at] = i
	}
	// The decorators open the test, so a mark inside their arguments is its own.
	for _, m := range pythonDecorator.FindAllStringSubmatchIndex(s.masked, -1) {
		if m[2] < read {
			continue
		}
		var name int
		read, name = pythonAnnotated(s, m[2])
		if i, ok := byName[name]; ok {
			s.out.decls[i].from = m[2]
		}
	}
	for _, m := range pythonTestSkip.FindAllStringIndex(s.masked, -1) {
		form := strings.TrimRight(s.masked[m[0]:m[1]], "( \t\r\n")
		mark := strings.Contains(form, "mark")
		call := !mark && form != s.masked[m[0]:m[1]] || strings.HasPrefix(form, "raise")
		skip := s.skip(m[0], skipAlways)
		// The form starts after the @ when it is written with its module.
		if s.at(m[0]-1) == '@' {
			skip.anchor = m[0] - 1
		}
		switch {
		case call:
			skip.inBody = true
		case strings.HasSuffix(form, "if"), strings.HasSuffix(form, "If"), strings.HasSuffix(form, "Unless"),
			strings.HasSuffix(form, "xfail") && s.pythonCondition(m[1]):
			skip.kind = s.kindOf(m[1])
		}
		// A mark in the arguments of a decorator disables one case of its test.
		if mark && s.at(skip.anchor) != '@' && !pythonFileMark.MatchString(s.masked[s.starts[s.line(m[0])-1]:m[0]]) {
			skip.kind = skipSometimes
		}
	}
}

var (
	pythonClass    = regexp.MustCompile(`(?m)^[ \t]*class[ \t]+(\w+)`)
	pythonKeyword  = regexp.MustCompile(`^(\w+)\s*=[^=]`)
	pythonFileMark = regexp.MustCompile(`^\s*pytestmark\b`)
)

// pythonCondition reports a condition as the first argument at i: a value
// without a name, or the one named condition.
func (s *testSource) pythonCondition(i int) bool {
	i = s.space(i)
	if s.at(i) != '(' {
		return false
	}
	i = s.space(i + 1)
	keyword := pythonKeyword.FindStringSubmatch(s.window(i))
	return s.at(i) != ')' && (keyword == nil || keyword[1] == "condition")
}

func pythonAnnotated(s *testSource, i int) (read, name int) {
	i = s.annotations(i)
	if fn := pythonTestFn.FindStringSubmatchIndex(s.window(i)); fn != nil {
		return i, i + fn[2]
	}
	return i, -1
}

// Rust: the ignore attribute, also behind cfg_attr, and the function under
// #[test] or a test attribute of the common runners.
var (
	rustTestSkip = regexp.MustCompile(`#\s*\[\s*(?:ignore\b|cfg_attr\s*\([^\]]*\bignore\b)`)
	rustTestAttr = regexp.MustCompile(`#\s*\[\s*(?:\w+\s*::\s*)*(?:test|rstest|test_case|wasm_bindgen_test)\b`)
	rustTestFn   = regexp.MustCompile(`^(?:pub\s*(?:\([^)]*\)\s*)?)?(?:(?:async|const|unsafe)\s+)*fn\s+(\w+)`)
)

func scanRustTests(s *testSource) {
	for _, m := range rustTestSkip.FindAllStringIndex(s.masked, -1) {
		kind := skipAlways
		if strings.Contains(s.masked[m[0]:m[1]], "cfg_attr") {
			kind = skipSometimes
		}
		s.skip(m[0], kind)
	}
	read := 0
	for _, m := range rustTestAttr.FindAllStringIndex(s.masked, -1) {
		// A second test attribute of the same list names the same function.
		if m[0] < read {
			continue
		}
		i := s.attributes(m[0])
		read = i
		if fn := rustTestFn.FindStringSubmatchIndex(s.window(i)); fn != nil {
			s.declare(m[0], i+fn[2], i+fn[3], i+fn[2])
		}
	}
}

// attributes skips a list of Rust attributes.
func (s *testSource) attributes(i int) int {
	for s.at(i) == '#' {
		end, ok := s.closing(s.space(i + 1))
		if !ok {
			break
		}
		i = s.space(end)
	}
	return i
}

func rustAnnotated(s *testSource, i int) (read, name int) {
	i = s.attributes(i)
	if fn := rustTestFn.FindStringSubmatchIndex(s.window(i)); fn != nil {
		return i, i + fn[2]
	}
	return i, -1
}

// Java and Kotlin: the JUnit 4, JUnit Jupiter and kotlin.test annotations. The
// other Jupiter test annotations declare a test as @Test does, so a change from
// one to the other is not a removal.
var (
	jvmTestSkip = regexp.MustCompile(`@(?:\w+\.)*(?:Disabled\w*|Ignore)\b`)
	jvmTestAttr = regexp.MustCompile(`@(?:\w+\.)*(?:Test|ParameterizedTest|RepeatedTest|TestFactory|TestTemplate)\b`)
	annotatedFn = regexp.MustCompile("^[^(){};=@]*?(?:`([^`\n]+)`|([\\pL_$][\\pL\\pN_$]*))\\s*(?:<[^>(]*>\\s*)?\\(")
	annotation  = regexp.MustCompile(`^@[\w.:]+`)
	braceClass  = regexp.MustCompile(`\b(?:class|interface|object|struct|enum|record|actor|extension)\s+(\w+)`)
	classHeader = regexp.MustCompile(`^[^(){};=@]*?\b(?:class|interface|object|struct|enum|record|actor|extension)\s+(\w+)`)
)

func scanJVMTests(s *testSource) {
	for _, m := range jvmTestSkip.FindAllStringIndex(s.masked, -1) {
		// @DisabledOnOs and the like name a condition.
		kind := skipSometimes
		if form := s.masked[m[0]:m[1]]; strings.HasSuffix(form, "Disabled") || strings.HasSuffix(form, "Ignore") {
			kind = skipAlways
		}
		s.skip(m[0], kind)
	}
	s.annotatedTests(jvmTestAttr, map[int]bool{})
}

// annotatedTests declares the function under each test annotation: the first
// name followed by a parameter list after the annotations.
func (s *testSource) annotatedTests(form *regexp.Regexp, seen map[int]bool) {
	read := 0
	for _, m := range form.FindAllStringIndex(s.masked, -1) {
		// A second test annotation of the same list names the same function.
		if m[0] < read {
			continue
		}
		i := s.annotations(m[0])
		read = i
		start, end, ok := s.functionUnder(i)
		if ok && !seen[start] {
			seen[start] = true
			s.declare(m[0], start, end, start)
		}
	}
}

// annotations skips a list of annotations with their arguments.
func (s *testSource) annotations(i int) int {
	for {
		name := annotation.FindString(s.window(i))
		if name == "" {
			return i
		}
		i = s.space(i + len(name))
		if s.at(i) == '(' {
			end, ok := s.closing(i)
			if !ok {
				return i
			}
			i = s.space(end)
		}
	}
}

// functionUnder is the range of the function name after a list of annotations.
func (s *testSource) functionUnder(i int) (start, end int, ok bool) {
	fn := annotatedFn.FindStringSubmatchIndex(s.window(i))
	// A Kotlin class with a constructor looks like a function.
	if fn == nil || s.classUnder(i) >= 0 {
		return 0, 0, false
	}
	return i + max(fn[2], fn[4]), i + max(fn[3], fn[5]), true
}

// classUnder is the offset of the class name after a list of annotations, or -1.
func (s *testSource) classUnder(i int) int {
	class := classHeader.FindStringSubmatchIndex(s.window(i))
	if class == nil || s.masked[i+class[2]:i+class[3]] == "func" {
		return -1
	}
	return i + class[2]
}

func annotatedName(s *testSource, i int) (read, name int) {
	i = s.annotations(i)
	if start, _, ok := s.functionUnder(i); ok {
		return i, start
	}
	return i, -1
}

// Swift: the XCTSkip error and its functions, the disabled trait of Swift
// Testing inside @Test or @Suite, XCTest methods and functions under @Test.
var (
	swiftTestSkip  = regexp.MustCompile(`\bXCTSkip(?:If|Unless)?\s*\(`)
	swiftTestTrait = regexp.MustCompile(`@(?:Test|Suite)\s*\(`)
	swiftDisabled  = regexp.MustCompile(`\.\s*disabled\s*\(`)
	swiftCondition = regexp.MustCompile(`^\s*(?:if\s*:|\{)`)
	swiftTestDecl  = regexp.MustCompile(`\bfunc\s+(test\w*)\s*\(\s*\)`)
	swiftTestAttr  = regexp.MustCompile(`@Test\b`)
)

func scanSwiftTests(s *testSource) {
	for _, m := range swiftTestSkip.FindAllStringIndex(s.masked, -1) {
		kind := skipAlways
		if form := s.masked[m[0] : m[1]-1]; strings.Contains(form, "If") || strings.Contains(form, "Unless") {
			kind = s.kindOf(m[1] - 1)
		}
		s.skip(m[0], kind).inBody = true
	}
	for _, m := range swiftTestTrait.FindAllStringIndex(s.masked, -1) {
		open := m[1] - 1
		end, ok := s.closing(open)
		if !ok {
			continue
		}
		traits := s.window(open)
		traits = traits[:min(len(traits), end-open)]
		if at := swiftDisabled.FindStringIndex(traits); at != nil {
			kind := skipAlways
			if swiftCondition.MatchString(traits[at[1]:]) {
				kind = skipSometimes
			}
			s.skip(open+at[0], kind).anchor = m[0]
		}
	}
	seen := map[int]bool{}
	for _, m := range swiftTestDecl.FindAllStringSubmatchIndex(s.masked, -1) {
		seen[m[2]] = true
		s.declare(m[0], m[2], m[3], m[2])
	}
	s.annotatedTests(swiftTestAttr, seen)
}
