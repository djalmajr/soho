package gittree

import (
	"path"
	"regexp"
	"sort"
	"strings"
)

// This file is the table of the forms that declare or disable a test, one
// entry for each language. It is a scan of names, not a language parser: the
// contents are data and nothing is executed.
//
// Known limits. Comments and strings that open and close on one line are
// hidden. A string that spans lines is not tracked, so a test form alone on a
// line inside it (a Go raw string, a template literal, a docstring) counts as
// code. A test whose name is not a literal at the call is not seen. Subtests
// (t.Run) are not declarations. A build tag, runIf and @EnabledIf... are not
// read as a skip. The context of a JavaScript test is known only by the names
// t, ctx and this.

// testDecl is one declared test: its name, the line of the declaration and the
// range of lines that decides whether the patch touched it (from the
// annotation, when there is one, to the name). from is the offset where the
// declaration opens, at the offset of the name and end the offset after the body, zero when the body was not found. skips are the
// forms that disable this test, on the declaration or in its body.
type testDecl struct {
	name  string
	line  int
	first int
	last  int
	from  int
	at    int
	end   int
	skips []testSkip
}

// testSkip is one form that disables a test: its line, the trimmed text of the
// line and, when the form is part of a declaration, the name of the test.
// focus marks .only, which disables the other tests of the file instead of its
// own. offset is where the form is, and anchor where the list of annotations
// that holds it can be read from. scope is the offset after the suite or class
// that the form disables, zero when it is not one.
type testSkip struct {
	line   int
	text   string
	name   string
	focus  bool
	offset int
	anchor int
	scope  int
}

// key pairs a skip that belongs to no test: a suite by its title, everything
// else by the text of the line.
func (s testSkip) key() string {
	kind := "off\x00"
	if s.focus {
		kind = "only\x00"
	}
	if s.name != "" {
		return kind + "name\x00" + s.name
	}
	return kind + "text\x00" + s.text
}

// testScan is the content of one side of a file. loose are the skips that no
// declaration holds and every focus, which disables the other tests.
type testScan struct {
	decls []testDecl
	loose []testSkip
	skips []testSkip
}

// testLanguage is one row of the table. quotes are the string delimiters, and
// lineComment and blockComment the comment forms. scan reads the masked text.
// body returns the end of the test whose name ends at an offset; it is nil when
// scan already sets it. annotated returns the offset after a list of annotations
// and the offset of the function name under it, or -1. classBody returns the end
// of the class that starts there, or zero.
type testLanguage struct {
	testPath     func(relPath string) bool
	quotes       string
	rawBacktick  bool
	charLiteral  bool
	lineComment  string
	blockComment bool
	scan         func(s *testSource)
	body         func(s *testSource, nameEnd int) int
	annotated    func(s *testSource, i int) (read, name int)
	classBody    func(s *testSource, i int) int
}

var (
	goTests     = &testLanguage{testPath: goTestPath, quotes: "\"'`", rawBacktick: true, lineComment: "//", blockComment: true, scan: scanGoTests, body: (*testSource).braceBody}
	jsTests     = &testLanguage{testPath: jsTestPath, quotes: "\"'`", lineComment: "//", blockComment: true, scan: scanJSTests}
	pythonTests = &testLanguage{testPath: pythonTestPath, quotes: "\"'", lineComment: "#", scan: scanPythonTests, body: (*testSource).indentBody, annotated: pythonAnnotated, classBody: pythonClassBody}
	// Rust keeps its unit tests inside the normal source files.
	rustTests  = &testLanguage{testPath: func(string) bool { return true }, quotes: "\"", charLiteral: true, lineComment: "//", blockComment: true, scan: scanRustTests, body: (*testSource).braceBody, annotated: rustAnnotated}
	jvmTests   = &testLanguage{testPath: jvmTestPath, quotes: "\"'", lineComment: "//", blockComment: true, scan: scanJVMTests, body: (*testSource).braceBody, annotated: annotatedName, classBody: (*testSource).braceClass}
	swiftTests = &testLanguage{testPath: swiftTestPath, quotes: "\"", lineComment: "//", blockComment: true, scan: scanSwiftTests, body: (*testSource).braceBody, annotated: annotatedName, classBody: (*testSource).braceClass}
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
	text   string
	masked string
	starts []int       // offset of each line
	pairs  map[int]int // offset of an opening bracket to its closing one
	out    testScan
}

// scanTestSource lists the declarations and the disabling forms of one file, in
// source order. A path that is not test code has none.
func scanTestSource(relPath string, lines []string) testScan {
	language := testLanguageOf(relPath)
	if language == nil || len(lines) == 0 {
		return testScan{}
	}
	s := &testSource{text: strings.Join(lines, "\n")}
	s.masked = maskTestSource(s.text, language)
	offset := 0
	for _, line := range lines {
		s.starts = append(s.starts, offset)
		offset += len(line) + 1
	}
	language.scan(s)
	sort.SliceStable(s.out.decls, func(i, j int) bool { return s.out.decls[i].at < s.out.decls[j].at })
	sort.SliceStable(s.out.skips, func(i, j int) bool { return s.out.skips[i].offset < s.out.skips[j].offset })
	s.attachSkips(language)
	return s.out
}

// attachSkips gives each skip to the test it disables: the innermost test whose
// body or call holds it, or the function under its list of annotations. The
// others are loose: a skip of a whole suite, class or file, or one in a helper.
// One pass over both sorted lists keeps it linear.
func (s *testSource) attachSkips(language *testLanguage) {
	decls := s.out.decls
	byName := make(map[int]int, len(decls))
	for i := range decls {
		byName[decls[i].at] = i
		if language.body != nil {
			decls[i].end = language.body(s, decls[i].at+len(decls[i].name))
		}
	}
	var open []int
	next, read, under, scope := 0, 0, -1, 0
	for _, skip := range s.out.skips {
		if skip.focus {
			s.out.loose = append(s.out.loose, skip)
			continue
		}
		for ; next < len(decls) && decls[next].from <= skip.offset; next++ {
			open = append(open, next)
		}
		for len(open) > 0 && decls[open[len(open)-1]].end <= skip.offset {
			open = open[:len(open)-1]
		}
		owner := -1
		if n := len(open); n > 0 {
			owner = open[n-1]
		}
		if language.annotated != nil && s.at(skip.anchor) != 0 && strings.IndexByte("@#", s.at(skip.anchor)) >= 0 {
			if skip.anchor >= read {
				read, under = language.annotated(s, skip.anchor)
				scope = 0
				if language.classBody != nil && under < 0 {
					scope = language.classBody(s, read)
				}
			}
			if i, ok := byName[under]; ok && under >= 0 {
				owner = i
			} else {
				skip.scope = scope
			}
		}
		if owner >= 0 {
			decls[owner].skips = append(decls[owner].skips, skip)
		} else {
			s.out.loose = append(s.out.loose, skip)
		}
	}
}

// braceBody is the end of the first block after the parameters of a function.
func (s *testSource) braceBody(nameEnd int) int {
	i := strings.IndexByte(s.window(nameEnd), '(')
	if i < 0 {
		return 0
	}
	i, ok := s.closing(nameEnd + i)
	if !ok {
		return 0
	}
	block := strings.IndexAny(s.window(i), "{};@#")
	if block < 0 || s.at(i+block) != '{' {
		return 0
	}
	end, ok := s.closing(i + block)
	if !ok {
		return 0
	}
	return end
}

// braceClass is the end of the block of the class declared at i.
func (s *testSource) braceClass(i int) int {
	block := strings.IndexAny(s.window(i), "{;}@")
	if block < 0 || s.at(i+block) != '{' {
		return 0
	}
	end, ok := s.closing(i + block)
	if !ok {
		return 0
	}
	return end
}

// indentBody is the end of the lines after a Python def or class that are indented more
// than it.
func (s *testSource) indentBody(nameEnd int) int {
	indent := func(line int) int {
		text := s.masked[s.starts[line-1]:]
		width := len(text) - len(strings.TrimLeft(text, " \t"))
		if c := s.at(s.starts[line-1] + width); c == '\n' || c == '\r' || c == 0 {
			return -1
		}
		return width
	}
	line := s.line(nameEnd)
	own := indent(line)
	if i := s.space(nameEnd); s.at(i) == '(' {
		if end, ok := s.closing(i); ok {
			line = s.line(end - 1)
		}
	}
	for line++; line <= len(s.starts); line++ {
		if width := indent(line); width >= 0 && width <= own {
			return s.starts[line-1]
		}
	}
	return len(s.text)
}

// line is the 1-based line of an offset.
func (s *testSource) line(offset int) int {
	return sort.SearchInts(s.starts, offset+1)
}

// declare records a test named by text[start:end], with its form opening at
// first.
func (s *testSource) declare(first, start, end, line int) {
	s.out.decls = append(s.out.decls, testDecl{name: s.text[start:end], line: s.line(line), first: s.line(first), last: s.line(start), from: first, at: start})
}

// skip records a disabling form at an offset.
func (s *testSource) skip(offset int, name string, focus bool) {
	line := s.line(offset)
	end := len(s.text)
	if line < len(s.starts) {
		end = s.starts[line]
	}
	s.out.skips = append(s.out.skips, testSkip{line: line, text: strings.TrimSpace(s.text[s.starts[line-1]:end]), name: name, focus: focus, offset: offset, anchor: offset})
}

// skipAll records every match of a form that carries no test name.
func (s *testSource) skipAll(form *regexp.Regexp) {
	for _, m := range form.FindAllStringIndex(s.masked, -1) {
		s.skip(m[0], "", false)
	}
}

// testStringByte replaces every byte inside a masked string.
const testStringByte = '\x01'

// maskTestSource blanks the comments and hides the content of the strings that
// close on their own line. A quote that never closes hides the rest of its line
// only.
//
// A block comment must open where a token can start and must close somewhere:
// the /* of a glob inside a multi-line string would otherwise hide the rest of
// the file.
func maskTestSource(text string, language *testLanguage) string {
	out := []byte(text)
	blockCloses := language.blockComment
	for i := 0; i < len(text); {
		c := text[i]
		switch {
		case blockCloses && strings.HasPrefix(text[i:], "/*") && commentStart(text, i):
			end := strings.Index(text[i+2:], "*/")
			if end < 0 {
				blockCloses = false
				i += 2
				continue
			}
			end += i + 4
			for ; i < end; i++ {
				if text[i] != '\n' {
					out[i] = ' '
				}
			}
		case strings.HasPrefix(text[i:], language.lineComment):
			for ; i < len(text) && text[i] != '\n'; i++ {
				out[i] = ' '
			}
		case strings.IndexByte(language.quotes, c) >= 0, language.charLiteral && charLiteralAt(text, i):
			escapes := c != '`' || !language.rawBacktick
			for i++; i < len(text) && text[i] != '\n' && text[i] != c; i++ {
				out[i] = testStringByte
				if escapes && text[i] == '\\' && i+1 < len(text) && text[i+1] != '\n' {
					i++
					out[i] = testStringByte
				}
			}
			if i < len(text) && text[i] == c {
				i++
			}
		default:
			i++
		}
	}
	return string(out)
}

// commentStart reports that a token can start at i.
func commentStart(text string, i int) bool {
	return i == 0 || strings.IndexByte(" \t\r\n;,(){}[]", text[i-1]) >= 0
}

// charLiteralAt tells a Rust character literal from a lifetime.
func charLiteralAt(text string, i int) bool {
	return text[i] == '\'' && i+2 < len(text) && (text[i+1] == '\\' || text[i+2] == '\'')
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

// closing returns the offset after the bracket that closes the one at i. The
// pairs of the whole file are found once, so the scan stays linear.
func (s *testSource) closing(i int) (int, bool) {
	if s.pairs == nil {
		s.pairs = map[int]int{}
		var open []int
		for j := 0; j < len(s.masked); j++ {
			switch c := s.masked[j]; c {
			case '(', '[', '{':
				open = append(open, j)
			case ')', ']', '}':
				if n := len(open); n > 0 && strings.IndexByte("([{", s.masked[open[n-1]]) == strings.IndexByte(")]}", c) {
					s.pairs[open[n-1]] = j
					open = open[:n-1]
				}
			}
		}
	}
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
			s.skip(m[4], "", false)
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
			s.skip(m[0], "", false)
		}
	}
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
				_, after, ok = s.literal(i)
				after++
			}
			if ok {
				called = true
				last = ""
				i = s.space(after)
				continue
			}
		}
		break
	}
	name := ""
	if s.at(i) == '(' {
		called = true
		arg := s.space(i + 1)
		if start, end, ok := s.literal(arg); ok {
			name = unescapeTestName(s.text[start:end])
			if declares {
				s.declare(root, start, end, root)
				decl := &s.out.decls[len(s.out.decls)-1]
				decl.name = name
				if after, ok := s.closing(i); ok {
					decl.end = after
				}
			}
			if arg = s.space(end + 1); s.at(arg) == ',' {
				arg = s.space(arg + 1)
			}
		}
		if off < 0 && s.at(arg) == '{' {
			off = s.jsOption(arg)
		}
	}
	if !called && !s.jsChoice(root) {
		return
	}
	if off >= 0 {
		s.skip(off, name, false)
		if after, ok := s.closing(i); ok && suite {
			s.out.skips[len(s.out.skips)-1].scope = after
		}
	} else if only >= 0 {
		s.skip(only, name, true)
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
// written as false. Any other value disables the test, always or on a
// condition.
func (s *testSource) jsOption(i int) int {
	end, ok := s.closing(i)
	if !ok {
		return -1
	}
	body := s.window(i)
	body = body[:min(len(body), end-i)]
	for _, m := range jsTestOption.FindAllStringIndex(body, -1) {
		if !jsTestFalse.MatchString(body[m[1]:]) {
			return i + m[0]
		}
	}
	return -1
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
	s.skipAll(pythonTestSkip)
	for i := range s.out.skips {
		// The form starts after the @ when it is written with its module.
		if at := s.out.skips[i].offset; s.at(at-1) == '@' {
			s.out.skips[i].anchor = at - 1
		}
	}
}

var pythonClass = regexp.MustCompile(`^class\s+(\w+)`)

func pythonClassBody(s *testSource, i int) int {
	class := pythonClass.FindStringSubmatchIndex(s.window(i))
	if class == nil {
		return 0
	}
	return s.indentBody(i + class[3])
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
	s.skipAll(rustTestSkip)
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
)

func scanJVMTests(s *testSource) {
	s.skipAll(jvmTestSkip)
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
	if fn == nil {
		return 0, 0, false
	}
	return i + max(fn[2], fn[4]), i + max(fn[3], fn[5]), true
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
	swiftTestDecl  = regexp.MustCompile(`\bfunc\s+(test\w*)\s*\(\s*\)`)
	swiftTestAttr  = regexp.MustCompile(`@Test\b`)
)

func scanSwiftTests(s *testSource) {
	s.skipAll(swiftTestSkip)
	for _, m := range swiftTestTrait.FindAllStringIndex(s.masked, -1) {
		open := m[1] - 1
		end, ok := s.closing(open)
		if !ok {
			continue
		}
		traits := s.window(open)
		traits = traits[:min(len(traits), end-open)]
		if at := swiftDisabled.FindStringIndex(traits); at != nil {
			s.skip(open+at[0], "", false)
			s.out.skips[len(s.out.skips)-1].anchor = m[0]
		}
	}
	seen := map[int]bool{}
	for _, m := range swiftTestDecl.FindAllStringSubmatchIndex(s.masked, -1) {
		seen[m[2]] = true
		s.declare(m[0], m[2], m[3], m[2])
	}
	s.annotatedTests(swiftTestAttr, seen)
}
