package gittree

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/djalmajr/soho/internal/platform"
)

// weakFixture is one committed set of files with an accepted dispatch bound to
// it, so every case below runs the exported audit over real Git.
type weakFixture struct {
	*baselineFixture
}

// newWeakFixture commits files, applies dirty before the dispatch snapshot and
// binds the dispatch.
func newWeakFixture(t *testing.T, files, dirty map[string]string) *weakFixture {
	t.Helper()
	f := &weakFixture{newBaselineFixture(t)}
	for name, content := range files {
		f.repo.write(t, name, content)
	}
	f.repo.run(t, "add", "-A")
	f.repo.run(t, "commit", "-q", "--allow-empty", "-m", "tests")
	f.head = f.repo.run(t, "rev-parse", "HEAD")
	for name, content := range dirty {
		f.repo.write(t, name, content)
	}
	f.auditBound(t, auditMarker)
	return f
}

func (f *weakFixture) remove(t *testing.T, name string) {
	t.Helper()
	if err := os.Remove(filepath.Join(f.tree, filepath.FromSlash(name))); err != nil {
		t.Fatal(err)
	}
}

func (f *weakFixture) audit(t *testing.T, citations ...string) ([]RemovedBehaviorOmission, bool) {
	t.Helper()
	got, _, ok := AuditRemovedBehavior(context.Background(), f.repo.env, f.sidecar, f.repo.tree, auditReport(citations...), (&auditMatcher{}).match)
	return got, ok
}

func (f *weakFixture) want(t *testing.T, want []RemovedBehaviorOmission, citations ...string) {
	t.Helper()
	got, ok := f.audit(t, citations...)
	if want == nil {
		want = []RemovedBehaviorOmission{}
	}
	auditWantAvailable(t, got, ok, want)
}

func skippedAt(path string, line int) RemovedBehaviorOmission {
	return RemovedBehaviorOmission{Path: path, NewLine: line, Category: "test skipped"}
}

func removedAt(path string, line int) RemovedBehaviorOmission {
	return RemovedBehaviorOmission{Path: path, OldLine: line, Category: "test removed"}
}

// goTest is one small Go test file; body goes inside its only test.
func goTest(name, body string) string {
	return "package a\n\nimport \"testing\"\n\nfunc " + name + "(t *testing.T) {\n" + body + "\tuse(t)\n}\n"
}

// formCase is one changed file with the lines that the audit must report.
type formCase struct {
	name, path, before, after string
	want                      []entry
}

type entry struct {
	old, new int
}

// runFormCases audits the cases as real changes. The test names of one case are
// its own, so no case explains another.
func runFormCases(t *testing.T, cases []formCase) {
	t.Helper()
	// A few files for each audit: every one of them costs a Git child, and a
	// loaded machine must not reach the time budget here.
	for group := range slices.Chunk(cases, 8) {
		before := map[string]string{}
		for _, tc := range group {
			before[tc.path] = tc.before
		}
		f := newWeakFixture(t, before, nil)
		for _, tc := range group {
			f.repo.write(t, tc.path, tc.after)
		}
		all, ok := f.audit(t)
		if !ok {
			t.Fatal("audit unavailable")
		}
		got := map[string][]entry{}
		for _, omission := range all {
			if !omission.IsTest() {
				continue
			}
			category := "test skipped"
			if omission.OldLine > 0 {
				category = "test removed"
			}
			if omission.Category != category || (omission.OldLine > 0) == (omission.NewLine > 0) {
				t.Errorf("%+v: the category does not match its line", omission)
			}
			got[omission.Path] = append(got[omission.Path], entry{omission.OldLine, omission.NewLine})
		}
		for _, tc := range group {
			t.Run(tc.name, func(t *testing.T) {
				if !reflect.DeepEqual(got[tc.path], tc.want) {
					t.Fatalf("%s = %+v, want %+v\n--- before\n%s--- after\n%s", tc.path, got[tc.path], tc.want, tc.before, tc.after)
				}
			})
		}
	}
}

// TestAuditTestForms runs every language form through the audit of a real
// change: each case is one file, and its test names are its own, so no case
// explains another. A nil want is the negative direction.
func TestAuditTestForms(t *testing.T) {
	runFormCases(t, []formCase{
		// Go.
		{"go skip", "go/skip_test.go", goTest("TestGoSkip", ""), goTest("TestGoSkip", "\tt.Skip(\"flaky\")\n"), []entry{{new: 6}}},
		{"go skipf", "go/skipf_test.go", goTest("TestGoSkipf", ""), goTest("TestGoSkipf", "\tt.Skipf(\"%d\", 1)\n"), []entry{{new: 6}}},
		{"go skipnow", "go/skipnow_test.go", goTest("TestGoSkipNow", ""), goTest("TestGoSkipNow", "\tt.SkipNow()\n"), []entry{{new: 6}}},
		{"go conditional skip on one line", "go/cond_test.go", goTest("TestGoCond", ""), goTest("TestGoCond", "\tif testing.Short() { t.Skip() }\n"), []entry{{new: 6}}},
		{"go suite handle", "go/suite_test.go", "package a\n", "package a\n\nfunc (s *S) TestX() { s.T().Skip() }\n", []entry{{new: 3}}},
		{"go skip of another value", "go/other_test.go", goTest("TestGoOther", ""), goTest("TestGoOther", "\treader.Skip(3)\n"), nil},
		{"go comment and string", "go/hidden_test.go", goTest("TestGoHidden", ""), goTest("TestGoHidden", "\t// t.Skip()\n\t_ = \"t.Skip()\"\n\t_ = `t.Skip()` /* t.Skip() */\n\t/*\n\t\tt.Skip()\n\t*/\n"), nil},
		{"go skip after a multi-line string with a glob", "go/glob_test.go", goTest("TestGoGlob", ""), goTest("TestGoGlob", "\t_ = `\nsrc/*\n`\n\tt.Skip()\n\t_ = 1 /* c */\n"), []entry{{new: 9}}},
		{"go production file", "go/prod.go", goTest("TestGoProd", ""), "package a\n\nimport \"testing\"\n\nfunc other(t *testing.T) {\n\tt.Skip()\n}\n", nil},
		{"go declarations", "go/decl_test.go", "package a\n\nfunc FuzzGone(f *testing.F) {}\nfunc BenchmarkGone(b *testing.B) {}\nfunc ExampleGone() {}\nfunc Testify(t *testing.T) {}\nfunc TestMain(m *testing.M) {}\nfunc helper() {}\n", "package a\n", []entry{{old: 3}, {old: 4}, {old: 5}}},
		{"go declaration split over lines", "go/split_test.go", "package a\n\nfunc TestGoSplit(\n\tt *testing.T,\n) {\n}\n", "package a\n", []entry{{old: 3}}},
		{"go signature split in place", "go/resplit_test.go", "package a\n\nfunc TestGoResplit(t *testing.T) {\n}\n", "package a\n\nfunc TestGoResplit(\n\tt *testing.T,\n) {\n}\n", nil},
		{"go renamed test", "go/rename_test.go", goTest("TestGoOldName", ""), goTest("TestGoNewName", ""), []entry{{old: 5}}},
		{"go moved skip line", "go/moved_test.go", "package a\n\nfunc TestGoMoveA(t *testing.T) {\n\tt.Skip(\"os\")\n\tone()\n\ttwo()\n}\n", "package a\n\nfunc TestGoMoveA(t *testing.T) {\n\tone()\n\ttwo()\n\tt.Skip(\"os\")\n}\n", nil},
		{"go second copy of a skip line", "go/copied_test.go", "package a\n\nfunc TestGoCopyA(t *testing.T) {\n\tt.Skip(\"os\")\n}\n\nfunc TestGoCopyB(t *testing.T) {\n}\n", "package a\n\nfunc TestGoCopyA(t *testing.T) {\n\tt.Skip(\"os\")\n}\n\nfunc TestGoCopyB(t *testing.T) {\n\tt.Skip(\"os\")\n}\n", []entry{{new: 8}}},
		{"go crlf", "go/crlf_test.go", strings.ReplaceAll(goTest("TestGoCRLF", ""), "\n", "\r\n"), strings.ReplaceAll(goTest("TestGoCRLF", "\tt.Skip()\n"), "\n", "\r\n"), []entry{{new: 6}}},
		{"go line endings only", "go/eol_test.go", goTest("TestGoEOL", "\tt.Skip()\n"), strings.ReplaceAll(goTest("TestGoEOL", "\tt.Skip()\n"), "\n", "\r\n"), nil},
		{"go path with spaces", "go/with space_test.go", goTest("TestGoSpace", ""), goTest("TestGoSpace", "\tt.Skip()\n"), []entry{{new: 6}}},

		{"go new test with a platform skip", "go/new_test.go", goTest("TestGoOlder", ""), goTest("TestGoOlder", "") + "\nfunc TestGoNewer(t *testing.T) {\n\tif runtime.GOOS == \"windows\" {\n\t\tt.Skip(\"posix\")\n\t}\n}\n", nil},
		{"go skip beside a new test", "go/beside_test.go", goTest("TestGoBeside", ""), goTest("TestGoBeside", "\tt.Skip()\n") + "\nfunc TestGoBesideNew(t *testing.T) {\n\tt.Skip()\n}\n", []entry{{new: 6}}},
		{"go new reason", "go/reason_test.go", goTest("TestGoReason", "\tt.Skip(\"a\")\n"), goTest("TestGoReason", "\tt.Skipf(\"b %d\", 1)\n"), nil},
		{"go swapped marker", "go/swap_test.go", "package a\n\nfunc TestGoSwapA(t *testing.T) {\n\tt.SkipNow()\n}\n\nfunc TestGoSwapB(t *testing.T) {\n}\n", "package a\n\nfunc TestGoSwapA(t *testing.T) {\n}\n\nfunc TestGoSwapB(t *testing.T) {\n\tt.SkipNow()\n}\n", []entry{{new: 7}}},
		{"go two skips lose one", "go/lose_test.go", goTest("TestGoLose", "\tt.Skip(\"a\")\n\tt.Skip(\"b\")\n"), goTest("TestGoLose", "\tt.Skip(\"c\")\n"), nil},
		{"go two skips gain one", "go/gain_test.go", goTest("TestGoGain", "\tt.Skip(\"a\")\n\tt.Skip(\"b\")\n"), goTest("TestGoGain", "\tt.Skip(\"c\")\n\tt.Skip(\"b\")\n\tt.Skip(\"d\")\n"), []entry{{new: 8}}},
		{"go skip pulled out to a helper", "go/pull_test.go", goTest("TestGoPull", "\tt.Skip(\"a\")\n\tone()\n\ttwo()\n\tthree()\n"), goTest("TestGoPull", "\tneed(t)\n\tone()\n\ttwo()\n\tthree()\n") + "\nfunc need(t *testing.T) {\n\tt.Skip(\"a\")\n}\n", nil},
		{"java skip widened to the class", "src/test/java/JTest.java", "class JTest {\n  @Disabled\n  @Test void javaJ1() {}\n  @Test void javaJ2() {}\n}\n", "@Disabled\nclass JTest {\n  @Test void javaJ1() {}\n  @Test void javaJ2() {}\n}\n", []entry{{new: 1}}},
		{"go condition with a statement pulled out", "go/pull3_test.go", goTest("TestGoPull3", "\tif err := f(); err != nil {\n\t\tt.Skip(\"a\")\n\t}\n\tone()\n\ttwo()\n\tthree()\n\tfour()\n"), goTest("TestGoPull3", "\tneed(t)\n\tone()\n\ttwo()\n\tthree()\n\tfour()\n") + "\nfunc need(t *testing.T) {\n\tif err := f(); err != nil {\n\t\tt.Skip(\"a\")\n\t}\n}\n", nil},
		{"go skip pulled out of a renamed test", "go/pull2_test.go", goTest("TestGoPullOld", "\tt.Skip(\"a\")\n\tone()\n\ttwo()\n\tthree()\n"), goTest("TestGoPullNew", "\tneed(t)\n\tone()\n\ttwo()\n\tthree()\n") + "\nfunc need(t *testing.T) {\n\tt.Skip(\"a\")\n}\n", []entry{{old: 5}}},
		{"go skip added above the old one", "go/above_test.go", goTest("TestGoAbove", "\tone()\n\tt.Skip(\"a\")\n"), goTest("TestGoAbove", "\tt.Skip(\"a\")\n\tone()\n\tt.Skip(\"a\")\n"), []entry{{new: 6}}},
		{"go helper skip", "go/helper_test.go", "package a\n\nfunc need(t *testing.T) {\n\tt.Skip(\"a\")\n\tone()\n}\n", "package a\n\nfunc need(t *testing.T) {\n\tone()\n\tt.Skip(\"a\")\n\tt.Skip(\"b\")\n}\n", []entry{{new: 6}}},

		// JavaScript and TypeScript.
		{"js test.skip is one entry", "js/a.test.ts", "test(\"js a\", () => {});\n", "test.skip(\"js a\", () => {});\n", []entry{{new: 1}}},
		{"js skip taken out", "js/b.test.ts", "test.skip(\"js b\", () => {});\n", "test(\"js b\", () => {});\n", nil},
		{"js rewritten skipped test", "js/c.test.ts", "test.skip(\"js c\", () => {});\n", "test.skip(\"js c\", async () => {});\n", nil},
		{"js removed skipped test", "js/d.test.ts", "test.skip(\"js d\", () => {});\nkeep();\n", "keep();\n", []entry{{old: 1}}},
		{"js it.todo", "js/e.spec.js", "it('js e', () => {});\n", "it.todo('js e');\n", []entry{{new: 1}}},
		{"js fixme and describe.skip", "js/f.e2e.ts", "test(`js f`, f);\ndescribe('js f suite', f);\n", "test.fixme(`js f`, f);\ntest.describe.skip('js f suite', f);\n", []entry{{new: 1}, {new: 2}}},
		{"js failing", "js/g.test.js", "test('js g', f);\n", "test.failing('js g', f);\n", []entry{{new: 1}}},
		{"js skipIf", "js/h.test.ts", "test('js h', f);\n", "test.skipIf(process.platform === 'win32')('js h', f);\n", []entry{{new: 1}}},
		{"js x forms", "js/i.test.js", "it('js i1', f);\ntest('js i2', f);\ndescribe('js i3', f);\n", "xit('js i1', f);\nxtest('js i2', f);\nxdescribe('js i3', f);\n", []entry{{new: 1}, {new: 2}, {new: 3}}},
		{"js only", "js/j.test.ts", "test('js j', f);\n", "test.only('js j', f);\n", []entry{{new: 1}}},
		{"js skip to only", "js/k.test.ts", "test.skip('js k', f);\n", "test.only('js k', f);\n", []entry{{new: 1}}},
		{"js node options", "tests/l.mjs", "test('js l1', f);\ntest('js l2', f);\ntest('js l3', f);\ntest('js l4', f);\n", "test('js l1', { skip: true }, f);\ntest('js l2', {\n  todo: true,\n}, f);\ntest('js l3', { skip: false }, f);\ntest('js l4', { skip: 'reason' }, f);\n", []entry{{new: 1}, {new: 3}, {new: 6}}},
		{"js options of another call", "js/m.test.ts", "run();\n", "run({ skip: true });\n", nil},
		{"js skip as a value", "js/n.test.ts", "const run = test;\n", "const run = ready ? test : test.skip;\n", []entry{{new: 1}}},
		{"js member named test", "js/o.test.ts", "run();\n", "/x/.test('js o');\nt.test.skip('js o');\nexpect(test.skip).toBe(1);\n", nil},
		{"js comment and string", "js/p.test.ts", "run();\n", "// test.skip('a', f)\nlog(\"test.skip('a', f)\");\n/* it.only('a', f) */\n", nil},
		{"js production file", "src/q.ts", "test('js q', f);\n", "test.skip('js q', f);\n", nil},
		{"js declaration split over lines", "js/r.test.ts", "test(\n  'js r',\n  f,\n);\n", "test\n  .skip(\n    'js r',\n    f,\n  );\n", []entry{{new: 2}}},
		{"js split declaration removed", "js/s.test.ts", "run();\ntest(\n  'js s',\n  f,\n);\n", "run();\n", []entry{{old: 2}}},
		{"js each table", "js/t.test.ts", "test.each([\n  [1, 2],\n])('js t %i', f);\n", "run();\n", []entry{{old: 1}}},
		{"js step and hook are not tests", "js/u.test.ts", "test.step('js u', f);\ntest.beforeEach(f);\ndescribe('js u suite', f);\n", "run();\n", nil},
		{"js modifier swapped in place", "js/v.test.ts", "test('js v', f);\n", "test.concurrent('js v', f);\n", nil},
		{"js playwright skip in the body", "js/w.spec.ts", "test('js w', f);\n", "test('js w', f);\ntest.skip(({ browserName }) => browserName !== 'x', 'why');\n", []entry{{new: 2}}},

		{"js context skips", "js/x.test.ts", "test('js x', f);\nit('js x2', f);\nit('js x3', f);\n", "test('js x', (t) => {\n  t.skip('why');\n});\nit('js x2', (ctx) => {\n  ctx.skip();\n});\nit('js x3', function () {\n  this.skip();\n});\n", []entry{{new: 2}, {new: 5}, {new: 8}}},
		{"js skip of another object", "js/y.test.ts", "run();\n", "stream.skip();\nquery.skip(10);\nthis.query.skip(10);\nrow.t.skip();\n$t.skip();\n", nil},
		{"js context skip hidden", "js/z.test.ts", "run();\n", "// t.skip()\nlog('ctx.skip()'); /* this.skip() */\n", nil},
		{"js context skip in production", "src/z.ts", "run();\n", "t.skip();\nctx.skip();\nthis.skip();\n", nil},

		{"js new skipped test", "js/aa.test.ts", "test('js aa', f);\n", "test('js aa', f);\ntest.skip('js aa new', f);\ntest('js aa ctx', (t) => { t.skip(); });\ntest('js aa opt', { skip: true }, f);\n", nil},
		{"js new focused test", "js/ab.test.ts", "test('js ab', f);\n", "test('js ab', f);\ntest.only('js ab new', f);\n", []entry{{new: 2}}},
		{"js prettier wraps options", "js/ac.test.ts", "test('js ac', { skip: 'a' }, f);\n", "test(\n  \"js ac\",\n  {\n    skip: \"a\",\n  },\n  f,\n);\n", nil},
		{"js quotes changed around an escape", "js/ad.test.ts", "test('js doesn\\'t \\\\ fail', f);\ntest('js \"q\"', f);\n", "test(\"js doesn't \\\\ fail\", f);\ntest(`js \\\"q\\\"`, f);\n", nil},
		{"js template name", "js/ae.test.ts", "test(`js ${a} \\`b\\``, f);\n", "test.skip(`js ${a} \\`b\\``, f);\n", []entry{{new: 1}}},
		{"js escaped name is another name", "js/af.test.ts", "test('js af\\n', f);\n", "test('js afn', f);\n", []entry{{old: 1}}},
		{"js suite pairs by title", "js/ag.test.ts", "describe.skip('js ag', f);\ndescribe('js ag2', f);\n", "describe.skip(\"js ag\", async f);\ndescribe.skip('js ag2', f);\n", []entry{{new: 2}}},
		{"js suite of new tests", "js/ah.test.ts", "test('js ah', f);\n", "test('js ah', f);\ndescribe.skip('js ah new', () => {\n  test('js ah in', f);\n});\n", nil},
		{"js suite wrapped around a test", "js/ai.test.ts", "test('js ai', f);\n", "describe.skip('js ai suite', () => {\n  test('js ai new', f);\n  test('js ai', f);\n});\n", []entry{{new: 1}}},

		// Python.
		{"py new test with a platform skip", "py/test_g.py", "def test_g1():\n    pass\n", "def test_g1():\n    pass\n\n@pytest.mark.skipif(win, reason='x')\ndef test_g2():\n    pass\n\n@pytest.mark.parametrize('a', [pytest.param(1, marks=pytest.mark.skip)])\ndef test_g3(a):\n    pytest.skip('x')\n", nil},
		{"py black wraps a mark", "py/test_h.py", "@pytest.mark.skipif(win, reason='a')\ndef test_h1():\n    pass\n\n@pytest.mark.parametrize('a', [pytest.param(1, marks=pytest.mark.skip)])\ndef test_h2(a):\n    pass\n", "@pytest.mark.skipif(\n    win,\n    reason=\"a\",\n)\ndef test_h1():\n    pass\n\n@pytest.mark.parametrize(\n    \"a\",\n    [pytest.param(1, marks=pytest.mark.skip)],\n)\ndef test_h2(a):\n    pass\n", nil},
		{"py class of new tests", "py/test_i.py", "a = 1\n", "a = 1\n\n@unittest.skip('x')\nclass TestI(unittest.TestCase):\n    def test_i(self):\n        pass\n", nil},
		{"py class with a known test", "py/test_j.py", "class TestJ(unittest.TestCase):\n    def test_j(self):\n        pass\n", "@unittest.skip('x')\nclass TestJ(unittest.TestCase):\n    def test_j(self):\n        pass\n", []entry{{new: 1}}},
		{"py skipTest and SkipTest", "py/test_e.py", "import unittest\n", "import unittest\nself.skipTest('x')\nraise unittest.SkipTest('x')\n", []entry{{new: 2}, {new: 3}}},
		{"py skipTest hidden or on another object", "py/test_f.py", "a = 1\n", "# self.skipTest('x')\nb = \"raise unittest.SkipTest('x')\"\nother.skipTest('x')\nexcept_ = unittest.SkipTest\n", nil},
		{"py skipTest in production", "py/lib.py", "a = 1\n", "self.skipTest('x')\nraise unittest.SkipTest('x')\n", nil},
		{"py marks", "py/test_a.py", "import pytest\n\ndef test_a1():\n    pass\n\ndef test_a2():\n    pass\n\ndef test_a3():\n    pass\n", "import pytest\n\n@pytest.mark.skip\ndef test_a1():\n    pass\n\n@pytest.mark.skipif(True, reason='x')\ndef test_a2():\n    pass\n\n@pytest.mark.xfail\ndef test_a3():\n    pass\n", []entry{{new: 3}, {new: 7}, {new: 11}}},
		{"py calls and unittest", "py/b_test.py", "import unittest\n", "import unittest\n@unittest.skip('x')\n@unittest.skipIf(a, 'x')\n@unittest.skipUnless(a, 'x')\n@skipIf(a, 'x')\nclass A: pass\npytest.skip('x')\n", []entry{{new: 2}, {new: 3}, {new: 4}, {new: 5}, {new: 7}}},
		{"py hidden and production", "py/test_c.py", "a = 1\n", "a = 1  # pytest.mark.skip\nb = 'pytest.mark.skip'\n", nil},
		{"py production", "py/app.py", "def test_prod():\n    pass\n", "pytest.skip('x')\n", nil},
		{"py declarations", "py/test_d.py", "def test_d1():\n    pass\nclass T:\n    async def test_d2(self):\n        pass\ndef helper():\n    pass\n", "a = 1\n", []entry{{old: 1}, {old: 4}}},

		// Rust.
		{"rust ignore in a source file", "rs/lib.rs", "#[test]\nfn rs_a() {}\n", "#[test]\n#[ignore = \"slow\"]\nfn rs_a() {}\n", []entry{{new: 2}}},
		{"rust conditional ignore", "rs/cfg.rs", "#[test]\nfn rs_b() {}\n", "#[test]\n#[cfg_attr(windows, ignore)]\nfn rs_b() {}\n", []entry{{new: 2}}},
		{"rust removed function", "rs/gone.rs", "fn keep<'a>(x: &'a str) {}\n\n#[test]\n#[should_panic(expected = \"x\")]\nfn rs_c() {}\n\nfn plain() {}\n", "fn keep<'a>(x: &'a str) {}\n", []entry{{old: 5}}},
		{"rust removed attribute", "rs/attr.rs", "#[test]\nfn rs_d() {}\n", "fn rs_d() {}\n", []entry{{old: 2}}},
		{"rust runner swapped", "rs/runner.rs", "#[test]\nfn rs_e() {}\n", "#[tokio::test]\nasync fn rs_e() {}\n", nil},
		{"rust comment", "rs/comment.rs", "fn a() {}\n", "fn a() {} // #[ignore]\n", nil},

		{"rust new ignored test and new reason", "rs/new.rs", "#[test]\n#[ignore = \"a\"]\nfn rs_f() {}\n", "#[test]\n#[ignore = \"b\"]\nfn rs_f() {}\n\n#[ignore]\n#[test]\nfn rs_g() {}\n", nil},

		// Java and Kotlin.
		{"java new test and new reason", "src/test/java/FTest.java", "class FTest {\n  @Test\n  @Disabled(\"a\")\n  void javaF() {}\n}\n", "class FTest {\n  @Test\n  @Disabled(\"b\")\n  void javaF() {}\n\n  @Test\n  @DisabledOnOs(OS.WINDOWS)\n  void javaF2() {}\n}\n", nil},
		{"java swapped marker", "src/test/java/GTest.java", "class GTest {\n  @Disabled\n  @Test void javaG1() {}\n  @Test void javaG2() {}\n}\n", "class GTest {\n  @Test void javaG1() {}\n  @Disabled\n  @Test void javaG2() {}\n}\n", []entry{{new: 3}}},
		{"java class disabled", "src/test/java/HTest.java", "class HTest {\n  @Test void javaH() {}\n}\n", "@Disabled(\"x\")\nclass HTest {\n  @Test void javaH() {}\n}\n", []entry{{new: 1}}},
		{"kotlin names with code words", "src/test/kotlin/KTest.kt", "class KTest {\n  @Test fun `returns class name`() {}\n  @Test\n  fun `decodes object identifier`() {}\n  @Test fun `saves record to disk`() {}\n  @Test fun `doesn't fail`() { run(1) }\n  @Test fun `kept class member`() {}\n}\n", "class KTest {\n  @Test fun `kept class member`() {}\n}\n", []entry{{old: 2}, {old: 4}, {old: 5}, {old: 6}}},
		{"kotlin new disabled name with a code word", "src/test/kotlin/LTest.kt", "class LTest {\n  @Test fun `kotlin l`() {}\n}\n", "class LTest {\n  @Test fun `kotlin l`() {}\n  @Disabled\n  @Test fun `returns class l`() {}\n}\n", nil},
		{"kotlin known name with a code word disabled", "src/test/kotlin/MTest.kt", "class MTest {\n  @Test fun `returns class m`() {}\n}\n", "class MTest {\n  @Disabled\n  @Test fun `returns class m`() {}\n}\n", []entry{{new: 2}}},
		{"kotlin new reason", "src/test/kotlin/ITest.kt", "class ITest {\n  @Disabled(\"a\") @Test fun kotlinI() {}\n}\n", "class ITest {\n  @Disabled(\"b\") @Test fun kotlinI() {}\n}\n", nil},
		{"java disabled", "src/test/java/ATest.java", "class ATest {\n  @Test\n  void javaA() {}\n}\n", "class ATest {\n  @Test\n  @DisabledOnOs(OS.WINDOWS)\n  void javaA() {}\n}\n", []entry{{new: 3}}},
		{"java ignore", "src/test/java/BTest.java", "class BTest {\n  @Test public void javaB() {}\n}\n", "class BTest {\n  @Ignore(\"x\") @Test public void javaB() {}\n}\n", []entry{{new: 2}}},
		{"java removed methods", "src/test/java/CTest.java", "class CTest {\n  @Test\n  @DisplayName(\"a (b)\")\n  public void javaC() throws Exception {}\n\n  @ParameterizedTest\n  void javaC2(int a) {}\n\n  void helper() {}\n}\n", "class CTest {\n}\n", []entry{{old: 4}, {old: 7}}},
		{"java annotation swapped", "src/test/java/DTest.java", "class DTest {\n  @Test\n  void javaD() {}\n}\n", "class DTest {\n  @RepeatedTest(3)\n  void javaD() {}\n}\n", nil},
		{"java production", "src/main/java/App.java", "class App {}\n", "@Disabled class App {}\n", nil},
		{"kotlin", "src/test/kotlin/ETest.kt", "class ETest {\n  @Test\n  fun `kotlin e works`() {}\n  @Test fun kotlinE2() {}\n}\n", "class ETest {\n  @Test @Disabled fun kotlinE2() {}\n}\n", []entry{{old: 3}, {new: 2}}},

		// Swift.
		{"swift xctskip", "Tests/AppTests/A.swift", "func testSwiftA() throws {\n}\n", "func testSwiftA() throws {\n  throw XCTSkip(\"x\")\n}\nfunc more() throws { try XCTSkipIf(true) }\n", []entry{{new: 2}, {new: 3 + 1}}},
		{"swift trait", "Tests/AppTests/B.swift", "@Test(\"name\") func swiftB() {}\n", "@Test(\"name\", .disabled(\"x\")) func swiftB() {}\n", []entry{{new: 1}}},
		{"swift new reason and new test", "Tests/AppTests/F.swift", "@Test(.disabled(\"a\")) func swiftF() {}\n", "@Test(.disabled(\"b\")) func swiftF() {}\n@Test(.disabled(\"c\")) func swiftF2() {}\n", nil},
		{"swift view modifier", "Tests/AppTests/C.swift", "let a = 1\n", "let a = Button().disabled(true)\n", nil},
		{"swift removed", "Tests/AppTests/D.swift", "func testSwiftD1() {}\n@Test @MainActor\nfunc swiftD2() async {}\nfunc testHelper(a: Int) {}\n", "let a = 1\n", []entry{{old: 1}, {old: 3}}},
		{"swift production", "Sources/App/E.swift", "let a = 1\n", "func testX() { throw XCTSkip() }\n", nil},
	})
}

// TestAuditTestStrings keeps a skip with its test when the body holds a string or
// an expression that a scan of lines misreads. Each language has the test with a
// new reason, which is silent only when the scan knows whose skip it is, and a
// disabling form inside the string, which is text.
func TestAuditTestStrings(t *testing.T) {
	raw := "\twrite(t, \"a\", `\nfoo)\n\tt.Skip()\n`)\n"
	skip := func(reason string) string { return "\tt.Skip(\"" + reason + "\")\n" }
	runFormCases(t, []formCase{
		{"go raw string", "go/a_test.go", goTest("TestSA", skip("old")), goTest("TestSA", skip("new")+raw), nil},
		{"go raw string in a new test", "go/b_test.go", goTest("TestSB", ""), goTest("TestSB", "") + "\nfunc TestSB2(t *testing.T) {\n\tif win {\n\t\tt.Skip()\n\t}\n" + raw + "}\n", nil},
		{"go raw strings and a swap", "go/c_test.go", goTest("TestSC", "\tt.SkipNow()\n"+raw) + "\nfunc TestSC2(t *testing.T) {\n\ttwo()\n" + raw + "}\n", goTest("TestSC", raw) + "\nfunc TestSC2(t *testing.T) {\n\tt.SkipNow()\n\ttwo()\n" + raw + "}\n", []entry{{new: 14}}},
		{"js template literal", "js/a.test.ts", "test('sa', (t) => {\n  t.skip('old');\n});\n", "test('sa', (t) => {\n  t.skip('new');\n  run(`\n  t.skip()) ${f({ a: `}` })}\n  `);\n});\n", nil},
		{"js stray bracket in a template", "js/b.test.ts", "test('sb', (t) => {\n  run(`\n  )\n  `);\n  t.skip('old');\n});\n", "test('sb', (t) => {\n  run(`\n  )\n  `);\n  t.skip('new');\n});\n", nil},
		{"js new suite with a template", "js/c.test.ts", "test('sc', f);\n", "test('sc', f);\ndescribe.skip('sc suite', () => {\n  test('sc2', () => { run(`\n  x\n  `); });\n});\n", nil},
		{"js regular expression", "js/d.test.ts", "test('sd', (t) => {\n  t.skip('old');\n});\n", "test('sd', (t) => {\n  t.skip('new');\n  expect(x).toMatch(/foo\\(['\"`[/]/);\n  const half = a / b; t.log(c / d);\n});\n", nil},
		{"js regular expression before a real change", "js/e.test.ts", "test('se', (t) => {\n  x.match(/\\(`/);\n});\ntest('se2', (t) => {\n  t.skip();\n});\n", "test('se', (t) => {\n  x.match(/\\(`/);\n  t.skip();\n});\ntest('se2', (t) => {\n});\n", []entry{{new: 3}}},
		{"js regular expression after return", "js/h.test.ts", "test('sh', (t) => {\n  t.skip();\n  each(x => { return /[`(]/.test(x); });\n});\ntest('sh2', (t) => {\n  each(x => { return /[`(]/.test(x); });\n});\n", "test('sh', (t) => {\n  each(x => { return /[`(]/.test(x); });\n});\ntest('sh2', (t) => {\n  t.skip();\n  each(x => { return /[`(]/.test(x); });\n});\n", []entry{{new: 5}}},
		{"js apostrophe in markup", "js/f.test.tsx", "test('sf', (t) => {\n  render(<p>don't</p>);\n  t.skip('old');\n});\n", "test('sf', (t) => {\n  render(<p>don't</p>);\n  t.skip('new');\n});\n", nil},
		{"js comment with a quote", "js/g.test.ts", "test('sg', (t) => {\n  run(a/* don't */); // it's\n  t.skip('old');\n});\n", "test('sg', (t) => {\n  run(a/* don't */); // it's\n  t.skip('new');\n});\n", nil},
		{"py triple quotes", "py/test_a.py", "def test_sa():\n    x = \"\"\"\nfoo\n\"\"\"\n    pytest.skip('old')\n", "def test_sa():\n    x = \"\"\"\nfoo it's\npytest.skip('x')\n\"\"\"\n    pytest.skip('new')\n", nil},
		{"py docstring and a new test", "py/test_b.py", "def test_sb():\n    pass\n", "def test_sb():\n    pass\n\ndef test_sb2():\n    '''\nDoc.\n'''\n    if win:\n        pytest.skip('x')\n", nil},
		{"java text block", "ATest.java", "class A {\n  @Test void sa() {\n    run(1);\n  }\n}\n", "class A {\n  @Test void sa() {\n    run(\"\"\"\n      @Disabled foo(\n      \"\"\");\n  }\n  @Disabled\n  @Test void sa2() {}\n}\n", nil},
		{"kotlin raw string", "BTest.kt", "class B {\n  @Test fun sb() {\n    run(1)\n  }\n}\n", "class B {\n  @Test fun sb() {\n    run(\"\"\"\n      @Ignore }\n      \"\"\")\n  }\n}\n", nil},
		{"rust strings", "a.rs", "#[test]\nfn sa() {\n    run(1);\n}\n", "#[test]\nfn sa() {\n    run(\"\n#[ignore]\n)\");\n    run(r#\"\n\"}\n#[ignore]\n\"#);\n    let c = '\"'; let d = b'}';\n}\n", nil},
		{"swift multi-line string", "Tests/A.swift", "func testSA() throws {\n  throw XCTSkip(\"old\")\n}\n", "func testSA() throws {\n  throw XCTSkip(\"new\")\n  run(\"\"\"\n  XCTSkip( foo\n  \"\"\")\n}\n", nil},

		// A bracket that never closes does not take the end of the test away.
		{"go unfinished call", "rec/a_test.go", goTest("TestRA", "\tcall(\n"), goTest("TestRA", "\tcall(\n"+skip("x")), []entry{{new: 7}}},
		{"js unfinished call", "rec/a.test.ts", "test('ra', (t) => {\n  call(;\n});\n", "test('ra', (t) => {\n  call(;\n  t.skip('x');\n});\n", []entry{{new: 3}}},
		{"swift unfinished call", "Tests/R.swift", "func testRA() throws {\n  call(\n}\n", "func testRA() throws {\n  call(\n  throw XCTSkip(\"x\")\n}\n", []entry{{new: 3}}},
		{"java unfinished call", "RTest.java", "class R {\n  @Disabled(\"old\")\n  @Nested\n  class In {\n    @Test void ra() { call(; }\n  }\n}\n", "class R {\n  @Disabled(\"new\")\n  @Nested\n  class In {\n    @Test void ra() { call(; }\n    @Test void ra2() {}\n  }\n}\n", nil},
		{"java unfinished call in a new class", "R2Test.java", "class R2 {\n}\n", "class R2 {\n  @Disabled\n  class In2 {\n    @Test void rb() { call(; }\n  }\n}\n", nil},

		{"kotlin unfinished call", "R3Test.kt", "class R3 {\n  @Test fun rc() { call(; }\n}\n", "class R3 {\n  @Disabled\n  @Test fun rc() { call(; }\n}\n", []entry{{new: 2}}},
		{"rust unfinished call", "rec/a.rs", "#[test]\nfn rd() { call(; }\n", "#[test]\n#[ignore]\nfn rd() { call(; }\n", []entry{{new: 2}}},
		{"py unfinished signature", "rec/test_a.py", "def test_re(\n    a=[1,\n):\n    pytest.skip('old')\n", "def test_re(\n    a=[1,\n):\n    pytest.skip('new')\n", nil},

		// The end of the test cannot be told: a doubt is silent.
		{"go string that never closes", "open/a_test.go", goTest("TestOA", skip("old")) + "\nfunc TestOA2(t *testing.T) {\n}\n", goTest("TestOA", "\ts := `\n") + "\nfunc TestOA2(t *testing.T) {\n\tt.Skip()\n}\n", []entry{{new: 11}}},
		{"go string that never closes and a skip", "open/b_test.go", goTest("TestOB", ""), goTest("TestOB", "\ts := `\n"+skip("x")), nil},
		{"go test without an end", "open/c_test.go", goTest("TestOC", ""), "package a\n\nfunc TestOC(t *testing.T) {\n\tt.Skip()\n", nil},
		{"js test without an end", "open/a.test.ts", "test('oa', (t) => {\n});\n", "test('oa', (t) => {\n  t.skip();\n", nil},
	})
}

// TestAuditTestKinds covers a skip that ran on a condition, or for a part of the
// test, and now disables all of it. The other direction and a new condition are
// silent.
func TestAuditTestKinds(t *testing.T) {
	guard := func(cond, reason string) string {
		return "\tif " + cond + " {\n\t\tt.Skip(\"" + reason + "\")\n\t}\n"
	}
	runFormCases(t, []formCase{
		{"py skipif to skip", "k/test_a.py", "@pytest.mark.skipif(win, reason='r')\ndef test_ka():\n    pass\n", "@pytest.mark.skip(reason='flaky')\ndef test_ka():\n    pass\n", []entry{{new: 1}}},
		{"java DisabledOnOs to Disabled", "k/ATest.java", "class A {\n @Test\n @DisabledOnOs(OS.WINDOWS)\n void ka() {}\n}\n", "class A {\n @Test\n @Disabled\n void ka() {}\n}\n", []entry{{new: 3}}},
		{"js skipIf to skip", "k/a.test.ts", "test.skipIf(win)('ka', f);\n", "test.skip('ka', f);\n", []entry{{new: 1}}},
		{"rust cfg_attr to ignore", "k/a.rs", "#[test]\n#[cfg_attr(windows, ignore)]\nfn ka() {}\n", "#[test]\n#[ignore]\nfn ka() {}\n", []entry{{new: 2}}},
		{"go guard to always", "k/a_test.go", goTest("TestKA", guard("win", "a")), goTest("TestKA", "\tt.Skip(\"a\")\n"), []entry{{new: 6}}},
		{"py one case to the whole test", "k/test_b.py", "@pytest.mark.parametrize('a', [1, pytest.param(2, marks=pytest.mark.skip)])\ndef test_kb(a):\n    pass\n", "@pytest.mark.skip\n@pytest.mark.parametrize('a', [1, 2])\ndef test_kb(a):\n    pass\n", []entry{{new: 1}}},
		{"go subtest to the whole test", "k/b_test.go", goTest("TestKB", "\tt.Run(\"w\", func(t *testing.T) {\n\t\tt.Skip(\"w\")\n\t})\n"), goTest("TestKB", "\tt.Skip(\"w\")\n\tt.Run(\"w\", func(t *testing.T) {\n\t})\n"), []entry{{new: 6}}},

		{"swift XCTSkipIf to XCTSkip", "Tests/K.swift", "func testKA() throws {\n  try XCTSkipIf(old)\n}\n", "func testKA() throws {\n  throw XCTSkip(\"x\")\n}\n", []entry{{new: 2}}},
		{"swift trait condition dropped", "Tests/K2.swift", "@Test(.disabled(if: win)) func kb() {}\n", "@Test(.disabled(\"x\")) func kb() {}\n", []entry{{new: 1}}},
		{"py guard to always in the body", "k/test_c.py", "def test_kc():\n    if win:\n        pytest.skip('a')\n", "def test_kc():\n    with x:\n        pytest.skip('a')\n", []entry{{new: 3}}},
		{"py condition written as true", "k/test_d.py", "@pytest.mark.skipif(win, reason='r')\ndef test_kd():\n    pass\n", "@pytest.mark.skipif(True, reason='r')\ndef test_kd():\n    pass\n", []entry{{new: 1}}},
		{"py xfail condition dropped", "k/test_e.py", "@pytest.mark.xfail(win, reason='r')\ndef test_ke():\n    pass\n", "@pytest.mark.xfail(reason='r')\ndef test_ke():\n    pass\n", []entry{{new: 1}}},
		{"js guard without a block", "k/b.test.ts", "test('kb', (t) => {\n  if (win) t.skip();\n});\ntest('kb2', (t) => {\n  win && t.skip();\n});\n", "test('kb', (t) => {\n  t.skip();\n});\ntest('kb2', (t) => {\n  run()\n  t.skip()\n});\n", []entry{{new: 2}, {new: 6}}},
		{"js guards before the whole call", "k/e.test.ts", "test('ke', () => {\n  if (win) test.skip();\n});\ntest('ke2', () => {\n  if (win) test.fixme();\n});\ntest('ke3', () => {\n  win && test.skip();\n});\ntest('ke4', function () {\n  if (win) this.skip();\n});\n", "test('ke', () => {\n  test.skip();\n});\ntest('ke2', () => {\n  test.fixme();\n});\ntest('ke3', () => {\n  test.skip();\n});\ntest('ke4', function () {\n  this.skip();\n});\n", []entry{{new: 2}, {new: 5}, {new: 8}, {new: 11}}},
		{"js guard that returns the call", "k/f.test.ts", "test('kf', (t) => {\n  if (win) return t.skip();\n});\ntest('kf2', () => {\n  if (win) return test.skip();\n});\n", "test('kf', (t) => {\n  t.skip();\n});\ntest('kf2', () => {\n  test.skip();\n});\n", []entry{{new: 2}, {new: 5}}},
		{"js guard that loses its block", "k/g.test.ts", "test('kg', () => {\n  if (win) { test.skip(); }\n});\ntest('kg2', () => {\n  test.skip(win, 'r');\n});\n", "test('kg', () => {\n  if (win) test.skip();\n});\ntest('kg2', () => {\n  if (win) test.skip();\n});\n", nil},
		{"go switch in a helper dropped", "k/h_test.go", "package a\n\nfunc need(t *testing.T) {\n\tswitch os {\n\tcase 1:\n\t\tt.Skip(\"a\")\n\t}\n}\n", "package a\n\nfunc need(t *testing.T) {\n\tt.Skip(\"a\")\n}\n", []entry{{new: 4}}},
		{"js option condition dropped", "k/c.test.ts", "test('kc', { skip: win }, f);\n", "test('kc', { skip: true }, f);\n", []entry{{new: 1}}},
		{"js suite condition dropped", "k/d.test.ts", "describe.skipIf(win)('kd', f);\n", "describe.skip('kd', f);\n", []entry{{new: 1}}},
		{"java class condition dropped", "k/BTest.java", "@DisabledOnOs(OS.WINDOWS)\nclass KB {\n @Test void kb() {}\n}\n", "@Disabled\nclass KB {\n @Test void kb() {}\n}\n", []entry{{new: 1}}},
		{"go helper condition dropped", "k/c_test.go", "package a\n\nfunc need(t *testing.T) {\n\tif win {\n\t\tt.Skip(\"a\")\n\t}\n}\n", "package a\n\nfunc need(t *testing.T) {\n\tt.Skip(\"a\")\n}\n", []entry{{new: 4}}},

		{"go new condition", "k/d_test.go", goTest("TestKD", guard("win", "a")), goTest("TestKD", guard("linux || mac", "b")), nil},
		{"java new condition", "k/CTest.java", "class C {\n @Test\n @DisabledOnOs(OS.WINDOWS)\n void kc() {}\n}\n", "class C {\n @Test\n @DisabledIf(\"x\")\n void kc() {}\n}\n", nil},
		{"go always to a condition", "k/e_test.go", goTest("TestKE", "\tt.Skip(\"a\")\n"), goTest("TestKE", guard("win", "a")), nil},
		{"go one of each kind, one lost", "k/f_test.go", goTest("TestKF", "\tt.Skip(\"a\")\n"+guard("win", "b")), goTest("TestKF", guard("mac", "c")), nil},
		{"go one of each kind, one gained", "k/g_test.go", goTest("TestKG", guard("win", "a")+guard("mac", "b")), goTest("TestKG", guard("win", "a")+"\tt.Skip(\"b\")\n"), []entry{{new: 9}}},
	})
}

// TestAuditTestSuites covers the identity of a suite and of a class.
func TestAuditTestSuites(t *testing.T) {
	runFormCases(t, []formCase{
		{"java marker swapped between classes", "s/ATest.java", "@Disabled\nclass SA {\n @Test void sa() {}\n}\nclass SB {\n @Test void sb() {}\n}\n", "class SA {\n @Test void sa() {}\n}\n@Disabled\nclass SB {\n @Test void sb() {}\n}\n", []entry{{new: 4}}},
		{"js one title in two outer suites", "s/a.test.ts", "describe('x', () => {\n  describe.skip('works', () => { test('sa1', f); });\n});\ndescribe('y', () => {\n  describe('works', () => { test('sa2', f); });\n});\n", "describe('x', () => {\n  describe('works', () => { test('sa1', f); });\n});\ndescribe('y', () => {\n  describe.skip('works', () => { test('sa2', f); });\n});\n", []entry{{new: 5}}},
		{"kotlin class with a constructor", "s/BTest.kt", "class SC(val x: Int = f()) {\n @Disabled\n @Test fun sc1() {}\n @Test fun sc2() {}\n}\n", "@Disabled\nclass SC(val x: Int = f()) {\n @Test fun sc1() {}\n @Test fun sc2() {}\n}\n", []entry{{new: 1}}},
		{"js new title in the same place", "s/b.test.ts", "run();\ndescribe.skip('old', () => {\n  test('sb1', f);\n});\n", "run();\ndescribe.skip('new', () => {\n  test('sb1', f);\n});\n", nil},
		{"js other title in another place", "s/c.test.ts", "describe.skip('gone', () => {\n  test('sc1', f);\n});\nrun();\nmore();\ntest('sc2', f);\n", "test('sc1', f);\nrun();\nmore();\ndescribe.skip('wrap', () => {\n  test('sc2', f);\n});\n", []entry{{new: 4}}},
		{"js suite moved into another suite", "s/d.test.ts", "describe.skip('in', () => {\n  test('sd1', f);\n});\n", "describe('out', () => {\n  run();\n  more();\n  describe.skip('in', () => {\n    test('sd1', f);\n  });\n});\n", nil},
		{"js suite moved down into another suite", "s/f.test.ts", "describe.skip('in', () => {\n  test('sf1', f);\n});\nrun();\nmore();\nlast();\nkeep();\n", "run();\nmore();\nlast();\nkeep();\ndescribe('out', () => {\n  describe.skip('in', () => {\n    test('sf1', f);\n  });\n});\n", nil},
		{"kotlin annotated class is not a test", "s/ETest.kt", "@Test\nclass SF(val x: Int) {\n fun sf() {}\n}\n", "class SF(val x: Int) {\n fun sf() {}\n}\n", nil},
		{"java class renamed under its marker", "s/CTest.java", "@Disabled\nclass SD {\n @Test void sd() {}\n}\n", "@Disabled\nclass SD2 {\n @Test void sd() {}\n}\n", nil},
		{"java new reason on a class", "s/DTest.java", "@Disabled(\"a\")\nclass SE {\n @Test void se() {}\n}\n", "@Disabled(\"b\")\nclass SE {\n @Test void se() {}\n}\n", nil},
		{"py marker swapped between classes", "s/test_a.py", "@unittest.skip('x')\nclass TestSA(T):\n    def test_sa1(self):\n        pass\nclass TestSB(T):\n    def test_sb1(self):\n        pass\n", "class TestSA(T):\n    def test_sa1(self):\n        pass\n@unittest.skip('x')\nclass TestSB(T):\n    def test_sb1(self):\n        pass\n", []entry{{new: 4}}},
		{"js focus swapped between tests of one title", "s/e.test.ts", "describe('x', () => {\n  test.only('se', f);\n});\ndescribe('y', () => {\n  test('se', g);\n});\n", "describe('x', () => {\n  test('se', f);\n});\ndescribe('y', () => {\n  test.only('se', g);\n});\n", []entry{{new: 5}}},
		{"py file mark moved out of a test", "s/test_b.py", "@pytest.mark.skip\ndef test_sb2():\n    pass\ndef test_sb3():\n    pass\n", "pytestmark = pytest.mark.skip\ndef test_sb2():\n    pass\ndef test_sb3():\n    pass\n", []entry{{new: 1}}},
	})
	t.Run("one class name in two files", func(t *testing.T) {
		on := "class A {\n @Test void %s() {}\n}\n"
		one, two := fmt.Sprintf(on, "a"), fmt.Sprintf(on, "b")
		f := newWeakFixture(t, map[string]string{"a/ATest.java": "@Disabled\n" + one, "b/ATest.java": two}, nil)
		f.repo.write(t, "a/ATest.java", one)
		f.repo.write(t, "b/ATest.java", "@Disabled\n"+two)
		f.want(t, []RemovedBehaviorOmission{skippedAt("b/ATest.java", 1)})
	})
	t.Run("disabled class is gone and its namesake is disabled", func(t *testing.T) {
		class := "class A {\n @Test void %s() {}\n}\n"
		f := newWeakFixture(t, map[string]string{"a/ATest.java": "@Disabled\n" + fmt.Sprintf(class, "a"), "b/ATest.java": fmt.Sprintf(class, "b")}, nil)
		f.remove(t, "a/ATest.java")
		f.repo.write(t, "b/ATest.java", "@Disabled\n"+fmt.Sprintf(class, "b"))
		f.want(t, []RemovedBehaviorOmission{removedAt("a/ATest.java", 3), skippedAt("b/ATest.java", 1)})
	})
	t.Run("class enabled and one test moved to a disabled namesake", func(t *testing.T) {
		f := newWeakFixture(t, map[string]string{"a/ATest.java": "@Disabled\nclass A {\n @Test void a() {}\n @Test void m() {}\n}\n", "b/ATest.java": "class B {}\n"}, nil)
		f.repo.write(t, "a/ATest.java", "class A {\n @Test void a() {}\n}\n")
		f.repo.write(t, "b/ATest.java", "class B {}\n@Disabled\nclass A {\n @Test void m() {}\n}\n")
		f.want(t, []RemovedBehaviorOmission{skippedAt("b/ATest.java", 2)})
	})
	t.Run("class moved to a tracked file and disabled", func(t *testing.T) {
		class := "class M {\n @Test void m() {}\n}\n"
		f := newWeakFixture(t, map[string]string{"ATest.java": "class A {}\n" + class, "BTest.java": "class B {\n}\n"}, nil)
		f.repo.write(t, "ATest.java", "class A {}\n")
		f.repo.write(t, "BTest.java", "class B {\n}\n@Disabled\n"+class)
		f.want(t, []RemovedBehaviorOmission{skippedAt("BTest.java", 3)})
	})
	t.Run("test moved from a dirty file into a skipped suite", func(t *testing.T) {
		f := newWeakFixture(t, map[string]string{"a.test.ts": "test('x', f);\nrun();\n", "b.test.ts": "run();\n"}, map[string]string{"a.test.ts": "test('x', f);\nrun(1);\n"})
		f.repo.write(t, "a.test.ts", "run(1);\n")
		f.repo.write(t, "b.test.ts", "run();\ndescribe.skip('s', () => {\n  test('x', f);\n});\n")
		f.want(t, []RemovedBehaviorOmission{skippedAt("b.test.ts", 2)})
	})
	t.Run("new helper in a new file", func(t *testing.T) {
		helper := "\nfunc need(t *testing.T) {\n\tt.Skip()\n}\n"
		f := newWeakFixture(t, map[string]string{"old_test.go": "package a\n"}, nil)
		f.repo.write(t, "new_test.go", goTest("TestNew", "\tneed(t)\n")+helper)
		f.repo.run(t, "add", "new_test.go")
		f.want(t, nil)
		f.repo.write(t, "old_test.go", "package a\n"+helper)
		f.want(t, []RemovedBehaviorOmission{skippedAt("old_test.go", 4)})
	})
	t.Run("file mark over a moved test in a new file", func(t *testing.T) {
		f := newWeakFixture(t, map[string]string{"test_a.py": "a = 1\ndef test_x():\n    pass\n"}, nil)
		f.repo.write(t, "test_a.py", "a = 1\n")
		f.repo.write(t, "test_b.py", "pytestmark = pytest.mark.skip\ndef test_x():\n    pass\n")
		f.repo.run(t, "add", "test_b.py")
		f.want(t, []RemovedBehaviorOmission{skippedAt("test_b.py", 1)})
	})
}

// TestAuditTestOmissions covers the files, the moves, the disclosures and the
// limits of the test audit.
func TestAuditTestOmissions(t *testing.T) {
	two := "package a\n\nfunc TestOne(t *testing.T) {\n}\n\nfunc TestTwo(t *testing.T) {\n}\n"
	one := "package a\n\nfunc TestOne(t *testing.T) {\n}\n"
	moved := "package a\n\nfunc TestTwo(t *testing.T) {\n}\n"

	t.Run("only an added skip", func(t *testing.T) {
		f := newWeakFixture(t, map[string]string{"a_test.go": goTest("TestA", "")}, nil)
		f.repo.write(t, "a_test.go", goTest("TestA", "\tt.Skip()\n"))
		f.want(t, []RemovedBehaviorOmission{skippedAt("a_test.go", 6)})
	})
	t.Run("removed function and deleted file", func(t *testing.T) {
		f := newWeakFixture(t, map[string]string{"a_test.go": two, "b_test.go": strings.ReplaceAll(two, "Test", "TestB")}, nil)
		f.repo.write(t, "a_test.go", one)
		f.remove(t, "b_test.go")
		f.want(t, []RemovedBehaviorOmission{removedAt("a_test.go", 6), removedAt("b_test.go", 3), removedAt("b_test.go", 6)})
	})
	t.Run("skip in a file that lost a guard", func(t *testing.T) {
		f := newWeakFixture(t, map[string]string{"a_test.go": goTest("TestA", "\tif x {\n\t}\n")}, nil)
		f.repo.write(t, "a_test.go", goTest("TestA", "\tt.Skip()\n"))
		f.want(t, []RemovedBehaviorOmission{{Path: "a_test.go", OldLine: 6, Category: "if"}, skippedAt("a_test.go", 6)})
	})
	t.Run("move to a tracked file", func(t *testing.T) {
		f := newWeakFixture(t, map[string]string{"a_test.go": two, "z_test.go": "package a\n"}, nil)
		f.repo.write(t, "a_test.go", one)
		f.repo.write(t, "z_test.go", moved)
		f.want(t, nil)
	})
	t.Run("move to a tracked file dirty at dispatch", func(t *testing.T) {
		f := newWeakFixture(t, map[string]string{"a_test.go": two, "z_test.go": "package a\n"}, map[string]string{"z_test.go": "package a\n\n"})
		f.repo.write(t, "a_test.go", one)
		f.repo.write(t, "z_test.go", moved)
		f.want(t, nil)
	})
	t.Run("move to an untracked file", func(t *testing.T) {
		f := newWeakFixture(t, map[string]string{"a_test.go": two}, nil)
		f.repo.write(t, "a_test.go", one)
		f.repo.write(t, "new dir/z_test.go", moved)
		f.want(t, nil)
	})
	t.Run("untracked file without the test", func(t *testing.T) {
		f := newWeakFixture(t, map[string]string{"a_test.go": two}, nil)
		f.repo.write(t, "a_test.go", one)
		f.repo.write(t, "z_test.go", "package a\n\n// func TestTwo(t *testing.T) {}\n")
		f.repo.write(t, "z.go", moved)
		f.want(t, []RemovedBehaviorOmission{removedAt("a_test.go", 6)})
	})
	t.Run("ignored file is not a destination", func(t *testing.T) {
		f := newWeakFixture(t, map[string]string{"a_test.go": two, ".gitignore": "out/\n"}, nil)
		f.repo.write(t, "a_test.go", one)
		f.repo.write(t, "out/z_test.go", moved)
		f.want(t, []RemovedBehaviorOmission{removedAt("a_test.go", 6)})
	})
	t.Run("renamed file", func(t *testing.T) {
		f := newWeakFixture(t, map[string]string{"a_test.go": two}, nil)
		f.repo.run(t, "mv", "a_test.go", "b_test.go")
		f.want(t, nil)
	})
	t.Run("renamed to a name that is not test code", func(t *testing.T) {
		f := newWeakFixture(t, map[string]string{"a_test.go": two}, nil)
		f.repo.run(t, "mv", "a_test.go", "a_test.go.off")
		f.want(t, []RemovedBehaviorOmission{removedAt("a_test.go", 3), removedAt("a_test.go", 6)})
	})
	t.Run("moved with its skip", func(t *testing.T) {
		f := newWeakFixture(t, map[string]string{"a.test.ts": "test.skip('x', f);\nrun();\n", "b.test.ts": "run();\n"}, nil)
		f.repo.write(t, "a.test.ts", "run();\n")
		f.repo.write(t, "b.test.ts", "run();\ntest.skip('x', async f);\n")
		f.want(t, nil)
	})
	t.Run("moved and skipped on the way", func(t *testing.T) {
		f := newWeakFixture(t, map[string]string{"a.test.ts": "test('x', f);\nrun();\n", "b.test.ts": "run();\n"}, nil)
		f.repo.write(t, "a.test.ts", "run();\n")
		f.repo.write(t, "b.test.ts", "run();\ntest.skip('x', f);\n")
		f.want(t, []RemovedBehaviorOmission{skippedAt("b.test.ts", 2)})
	})
	t.Run("moved to a tracked file with a skip it had", func(t *testing.T) {
		f := newWeakFixture(t, map[string]string{"a_test.go": goTest("TestA", "\tt.Skip(\"a\")\n"), "b_test.go": "package a\n"}, nil)
		f.remove(t, "a_test.go")
		f.repo.write(t, "b_test.go", goTest("TestA", "\tif short {\n\t\tt.Skip(\"b\")\n\t}\n"))
		// The deleted file had no guard, so nothing at all is left to say.
		f.want(t, nil)
	})
	t.Run("moved to a tracked file and skipped there", func(t *testing.T) {
		f := newWeakFixture(t, map[string]string{"a_test.go": goTest("TestA", ""), "b_test.go": "package a\n"}, nil)
		f.remove(t, "a_test.go")
		f.repo.write(t, "b_test.go", goTest("TestA", "\tt.Skip(\"b\")\n"))
		f.want(t, []RemovedBehaviorOmission{skippedAt("b_test.go", 6)})
	})
	t.Run("moved from a file dirty at dispatch and skipped", func(t *testing.T) {
		f := newWeakFixture(t, map[string]string{"a_test.go": two, "b_test.go": "package a\n"}, map[string]string{"a_test.go": two + "\n"})
		f.repo.write(t, "a_test.go", one)
		f.repo.write(t, "b_test.go", goTest("TestTwo", "\tt.Skip()\n"))
		f.want(t, []RemovedBehaviorOmission{skippedAt("b_test.go", 6)})
	})
	t.Run("skip taken from another test of another file", func(t *testing.T) {
		f := newWeakFixture(t, map[string]string{"a_test.go": goTest("TestA", "\tt.Skip()\n"), "b_test.go": goTest("TestB", "")}, nil)
		f.remove(t, "a_test.go")
		f.repo.write(t, "b_test.go", goTest("TestB", "\tt.Skip()\n"))
		f.want(t, []RemovedBehaviorOmission{removedAt("a_test.go", 5), skippedAt("b_test.go", 6)})
	})
	t.Run("renamed file keeps its class and helper skips", func(t *testing.T) {
		java := "@Disabled(\"x\")\nclass A {\n  @Test void a() {}\n}\n"
		f := newWeakFixture(t, map[string]string{"ATest.java": java, "h_test.go": "package a\n\nfunc need(t *testing.T) {\n\tt.Skip()\n}\n"}, nil)
		f.repo.run(t, "mv", "ATest.java", "BTest.java")
		f.repo.run(t, "mv", "h_test.go", "i_test.go")
		f.want(t, nil)
	})
	t.Run("same name in two files, one removed", func(t *testing.T) {
		f := newWeakFixture(t, map[string]string{"a/x_test.go": two, "b/x_test.go": two}, nil)
		f.repo.write(t, "a/x_test.go", one)
		// The other file rewrites its own declaration: that added line is the
		// test it already had, not the one that is gone.
		f.repo.write(t, "b/x_test.go", strings.Replace(two, "TestTwo(t *testing.T)", "TestTwo(tt *testing.T)", 1))
		f.want(t, []RemovedBehaviorOmission{removedAt("a/x_test.go", 6)})
	})
	t.Run("same name twice in one file, one removed", func(t *testing.T) {
		f := newWeakFixture(t, map[string]string{"a.test.ts": "test('x', f);\nrun();\ntest('x', g);\n"}, nil)
		f.repo.write(t, "a.test.ts", "run();\ntest('x', g);\n")
		f.want(t, []RemovedBehaviorOmission{removedAt("a.test.ts", 1)})
	})
	t.Run("disclosures", func(t *testing.T) {
		f := newWeakFixture(t, map[string]string{"a_test.go": two, "b_test.go": goTest("TestB", "")}, nil)
		f.repo.write(t, "a_test.go", one)
		f.repo.write(t, "b_test.go", goTest("TestB", "\tt.Skip()\n"))
		gone, off := removedAt("a_test.go", 6), skippedAt("b_test.go", 6)
		f.want(t, nil, "`a_test.go:6`: removed", "`b_test.go:6`: skipped")
		f.want(t, []RemovedBehaviorOmission{off}, "`a_test.go:6`: removed", "`b_test.go:5`: wrong line")
		f.want(t, []RemovedBehaviorOmission{gone}, "`a_test.go:3`: wrong line", "`b_test.go:6`: skipped")
	})
	t.Run("file dirty at dispatch", func(t *testing.T) {
		f := newWeakFixture(t, map[string]string{"a_test.go": two}, map[string]string{"a_test.go": two + "\n"})
		f.repo.write(t, "a_test.go", goTest("TestOne", "\tt.Skip()\n"))
		f.want(t, nil)
	})
	t.Run("binary test file", func(t *testing.T) {
		f := newWeakFixture(t, map[string]string{"a_test.go": two + "\x00\n", "b_test.go": two}, nil)
		f.repo.write(t, "a_test.go", "\x00\n")
		f.repo.write(t, "b_test.go", strings.Replace(two, "\n}\n", "\n\tt.Skip()\n}\n", 1))
		f.want(t, []RemovedBehaviorOmission{skippedAt("b_test.go", 4)})
	})
	t.Run("large test file is silent and keeps the guards", func(t *testing.T) {
		big := "// " + strings.Repeat("x", 1<<20) + "\n"
		f := newWeakFixture(t, map[string]string{"a_test.go": two + big, "src/g.go": auditGuarded}, nil)
		f.repo.write(t, "a_test.go", one+big)
		f.repo.write(t, "src/g.go", auditUnguarded)
		f.want(t, []RemovedBehaviorOmission{{Path: "src/g.go", OldLine: 4, Category: "if"}})
	})

	t.Run("moved to an untracked file and disabled there", func(t *testing.T) {
		for _, tc := range []struct {
			name, from, to, before, after string
			line                          int
		}{
			{"go body", "a_test.go", "z_test.go", goTest("TestX", ""), goTest("TestNew", "\tt.Skip()\n") + "\nfunc TestX(t *testing.T) {\n\tif short {\n\t\tt.Skip()\n\t}\n}\n", 12},
			{"js declaration", "a.test.ts", "z.test.ts", "test('x', f);\n", "test.skip('new', f);\ntest.skip('x', f);\n", 2},
			{"js context", "a.test.ts", "z.test.ts", "test('x', f);\n", "test('x', (t) => {\n  t.skip();\n});\n", 2},
			{"js options", "a.test.ts", "z.test.ts", "test('x', f);\n", "test('x', { skip: true }, f);\n", 1},
			{"python decorator", "test_a.py", "test_z.py", "def test_x():\n    pass\n", "@pytest.mark.skip(reason='r')\n@other\ndef test_x():\n    pass\n", 1},
			{"python body", "test_a.py", "test_z.py", "class A:\n    def test_x(self):\n        pass\n", "class A:\n    def test_new(self):\n        self.skipTest('n')\n\n    def test_x(\n        self,\n    ):\n        a = 1\n\n        self.skipTest('r')\n", 10},
			{"rust attribute", "a.rs", "z.rs", "#[test]\nfn x() {}\n", "#[ignore]\n#[test]\nfn x() {}\n", 1},
			{"java annotation", "ATest.java", "ZTest.java", "class A {\n  @Test void x() {}\n}\n", "class Z {\n  @Test\n  @Disabled(\"r\")\n  void x() {}\n}\n", 3},
			{"swift trait", "Tests/ATests.swift", "Tests/ZTests.swift", "@Test func x() {}\n", "@Test(.disabled(\"r\")) func x() {}\n", 1},
			{"swift body", "Tests/ATests.swift", "Tests/ZTests.swift", "func testX() {}\n", "func testX() throws {\n  throw XCTSkip(\"r\")\n}\n", 2},
		} {
			t.Run(tc.name, func(t *testing.T) {
				f := newWeakFixture(t, map[string]string{tc.from: tc.before}, nil)
				f.remove(t, tc.from)
				f.repo.write(t, tc.to, tc.after)
				f.want(t, []RemovedBehaviorOmission{skippedAt(tc.to, tc.line)})
				f.want(t, nil, fmt.Sprintf("`%s:%d`: disabled", tc.to, tc.line))
			})
		}
	})
	t.Run("silent skips of an untracked file", func(t *testing.T) {
		moves := func(t *testing.T, before, after string, dirty map[string]string) {
			t.Helper()
			f := newWeakFixture(t, map[string]string{"a.test.ts": before}, dirty)
			f.repo.write(t, "a.test.ts", "run();\n")
			f.repo.write(t, "new/z.test.ts", after)
			f.want(t, nil)
		}
		t.Run("new skipped test beside a moved one", func(t *testing.T) {
			moves(t, "test('x', f);\n", "test('x', f);\ntest.skip('new', f);\ntest('new too', (t) => { t.skip(); });\n", nil)
		})
		t.Run("new skipped test alone", func(t *testing.T) {
			moves(t, "run(1);\n", "test.skip('new', f);\n", nil)
		})
		t.Run("skip that moved with the test", func(t *testing.T) {
			moves(t, "test('x', (t) => {\n  t.skip('os');\n});\ntest.skip('y', f);\n", "test.skip('y', async f);\ntest('x', (t) => {\n  t.skip('os');\n});\n", nil)
		})
		t.Run("focused test", func(t *testing.T) {
			moves(t, "test('x', f);\n", "test.only('x', f);\n", nil)
		})
		t.Run("same name enabled too", func(t *testing.T) {
			moves(t, "test('x', f);\n", "test.skip('x', f);\ntest('x', g);\n", nil)
		})
		t.Run("file untracked at dispatch", func(t *testing.T) {
			moves(t, "test('x', f);\n", "test.skip('x', f);\n", map[string]string{"new/z.test.ts": "test.skip('x', f);\n"})
		})
	})
	t.Run("one name lost by two files and added once", func(t *testing.T) {
		f := newWeakFixture(t, map[string]string{"a.test.ts": "test('x', f);\n", "b.test.ts": "test('x', g);\n"}, nil)
		f.remove(t, "a.test.ts")
		f.remove(t, "b.test.ts")
		f.repo.write(t, "z.test.ts", "test('x', f);\n")
		f.want(t, nil)
	})

	t.Run("Kotlin name with a code word in a new file", func(t *testing.T) {
		f := newWeakFixture(t, map[string]string{"ATest.kt": "class A {\n  @Test fun `returns class name`() {}\n}\n"}, nil)
		f.remove(t, "ATest.kt")
		f.repo.write(t, "BTest.kt", "class A {\n  @Test fun `returns class name`() {}\n}\n")
		f.want(t, nil)
		f.repo.write(t, "BTest.kt", "class A {\n  @Disabled\n  @Test fun `returns class name`() {}\n}\n")
		f.want(t, []RemovedBehaviorOmission{skippedAt("BTest.kt", 2)})
	})
	t.Run("thousands of skips on one line", func(t *testing.T) {
		f := newWeakFixture(t, map[string]string{"a_test.go": goTest("TestA", "")}, nil)
		f.repo.write(t, "a_test.go", goTest("TestA", "\t"+strings.Repeat("t.Skip();", 7000)+"\n"))
		f.want(t, []RemovedBehaviorOmission{skippedAt("a_test.go", 6)})
	})
	t.Run("move to a tracked file past the byte cap", func(t *testing.T) {
		big := "// " + strings.Repeat("x", 1<<20) + "\n"
		f := newWeakFixture(t, map[string]string{"a_test.go": two, "z_test.go": "package a\n" + big, "src/g.go": auditGuarded}, nil)
		f.repo.write(t, "a_test.go", one)
		f.repo.write(t, "z_test.go", moved+big)
		f.repo.write(t, "src/g.go", auditUnguarded)
		f.want(t, []RemovedBehaviorOmission{{Path: "src/g.go", OldLine: 4, Category: "if"}})
	})

	many := func(n int) string {
		var b strings.Builder
		b.WriteString("package a\n")
		for i := 0; i < n; i++ {
			fmt.Fprintf(&b, "func TestMany%d(t *testing.T) {}\n", i)
		}
		return b.String()
	}
	t.Run("removed tests at the cap", func(t *testing.T) {
		f := newWeakFixture(t, map[string]string{"a_test.go": many(128)}, nil)
		f.remove(t, "a_test.go")
		got, ok := f.audit(t)
		if !ok || len(got) != 128 || got[127] != removedAt("a_test.go", 129) {
			t.Fatalf("audit = %d entries, available %t; want 128 up to line 129", len(got), ok)
		}
	})
	t.Run("removed tests past the cap", func(t *testing.T) {
		f := newWeakFixture(t, map[string]string{"a_test.go": many(129)}, nil)
		f.remove(t, "a_test.go")
		f.want(t, nil)
	})
	t.Run("more guards than the cap do not hide a deleted file", func(t *testing.T) {
		f := newWeakFixture(t, map[string]string{"a_test.go": goTest("TestA", strings.Repeat("\tif x {\n\t}\n", 129))}, nil)
		f.remove(t, "a_test.go")
		f.want(t, []RemovedBehaviorOmission{removedAt("a_test.go", 5)})
	})
	for name, untracked := range map[string]func(t *testing.T, f *weakFixture){
		"untracked file past the byte cap": func(t *testing.T, f *weakFixture) {
			f.repo.write(t, "z_test.go", "package a\n// "+strings.Repeat("x", 1<<20)+"\n")
		},
		"more untracked files than the cap": func(t *testing.T, f *weakFixture) {
			for i := 0; i < 129; i++ {
				f.repo.write(t, fmt.Sprintf("n/z%d_test.go", i), "package a\n")
			}
		},
		"untracked symlink": func(t *testing.T, f *weakFixture) {
			if runtime.GOOS == "windows" {
				t.Skip("symlink creation needs a privilege on Windows")
			}
			if err := os.Symlink("a_test.go", filepath.Join(f.tree, "z_test.go")); err != nil {
				t.Fatal(err)
			}
		},
	} {
		t.Run(name+" silences only the removal", func(t *testing.T) {
			f := newWeakFixture(t, map[string]string{"a_test.go": two, "b_test.go": goTest("TestB", "")}, nil)
			f.repo.write(t, "a_test.go", one)
			f.repo.write(t, "b_test.go", goTest("TestB", "\tt.Skip()\n"))
			untracked(t, f)
			f.want(t, []RemovedBehaviorOmission{skippedAt("b_test.go", 6)})
		})
	}
	t.Run("tracked symlink is not followed", func(t *testing.T) {
		if runtime.GOOS == "windows" {
			t.Skip("symlink creation needs a privilege on Windows")
		}
		f := newWeakFixture(t, map[string]string{"a.txt": two}, nil)
		link := filepath.Join(f.tree, "l_test.go")
		if err := os.Symlink("a.txt", link); err != nil {
			t.Fatal(err)
		}
		f.repo.run(t, "add", "-A")
		f.repo.run(t, "commit", "-q", "-m", "link")
		f.head = f.repo.run(t, "rev-parse", "HEAD")
		f.auditBound(t, auditMarker)
		f.repo.write(t, "a.txt", "gone\n")
		f.remove(t, "l_test.go")
		f.want(t, nil)
	})
}

// TestAuditTestBudget stops the test audit at its share of the deadline: a Git
// that hangs on the first test read leaves the guards and their final
// verification alive.
func TestAuditTestBudget(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the slow Git of this fixture is a POSIX shell script")
	}
	f := newWeakFixture(t, map[string]string{"a_test.go": goTest("TestA", ""), "src/g.go": auditGuarded}, nil)
	f.repo.write(t, "a_test.go", goTest("TestA", "\tt.Skip()\n"))
	f.repo.write(t, "src/g.go", auditUnguarded)
	bin := t.TempDir()
	script := "#!/bin/sh\nfor a in \"$@\"; do case \"$a\" in -U1048576) exec /bin/sleep 30;; esac; done\nexec '" + f.repo.git + "' \"$@\"\n"
	if err := os.WriteFile(filepath.Join(bin, "git"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	env := platform.Env{}
	for key, value := range f.repo.env {
		env[key] = value
	}
	env["PATH"] = bin
	start := time.Now()
	got, checked, ok := AuditRemovedBehavior(context.Background(), env, f.sidecar, f.repo.tree, auditReport(), (&auditMatcher{}).match)
	auditWantAvailable(t, got, ok, []RemovedBehaviorOmission{{Path: "src/g.go", OldLine: 4, Category: "if"}})
	if !checked.Guards || checked.Tests {
		t.Fatalf("checked = %+v, want the guards only", checked)
	}
	if elapsed := time.Since(start); elapsed >= guardPatchTimeout {
		t.Fatalf("audit took %s, past its %s budget", elapsed, guardPatchTimeout)
	}
}

// TestAuditTestRace writes a move while the audit reads: a Git wrapper changes
// the tree right after the command that the audit has just used for its list.
// The audit must be silent about tests instead of reporting half of the move.
func TestAuditTestRace(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the Git wrapper of this fixture is a POSIX shell script")
	}
	two := "package a\n\nfunc TestOne(t *testing.T) {\n}\n\nfunc TestTwo(t *testing.T) {\n}\n"
	one := "package a\n\nfunc TestOne(t *testing.T) {\n}\n"
	moved := "package a\n\nfunc TestTwo(t *testing.T) {\n}\n"
	for _, tc := range []struct {
		name, after, dest string
		moved             bool
	}{
		// The first whole-file read of a_test.go follows the inventory.
		{"tracked destination", "-U1048576", "z_test.go", true},
		{"untracked destination", "ls-files", "new_test.go", true},
		// Workers can share a tree: a write to another file proves nothing.
		{"other tracked file", "-U1048576", "notes.txt", false},
		{"other untracked file", "ls-files", "more.txt", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newWeakFixture(t, map[string]string{"a_test.go": two, "z_test.go": "package a\n", "notes.txt": "a\n", "src/g.go": auditGuarded}, nil)
			f.repo.write(t, "a_test.go", one)
			f.repo.write(t, "src/g.go", auditUnguarded)
			guard := RemovedBehaviorOmission{Path: "src/g.go", OldLine: 4, Category: "if"}
			f.want(t, []RemovedBehaviorOmission{guard, removedAt("a_test.go", 6)})

			bin := t.TempDir()
			text := filepath.Join(bin, "moved")
			if err := os.WriteFile(text, []byte(moved), 0o600); err != nil {
				t.Fatal(err)
			}
			script := "#!/bin/sh\n'" + f.repo.git + "' \"$@\"\ncode=$?\nfor a in \"$@\"; do case \"$a\" in " + tc.after + ") /bin/cp '" + text + "' '" + filepath.Join(f.tree, tc.dest) + "';; esac; done\nexit $code\n"
			if err := os.WriteFile(filepath.Join(bin, "git"), []byte(script), 0o755); err != nil {
				t.Fatal(err)
			}
			env := f.repo.env.Clone()
			env["PATH"] = bin
			got, _, ok := AuditRemovedBehavior(context.Background(), env, f.sidecar, f.repo.tree, auditReport(), (&auditMatcher{}).match)
			want := []RemovedBehaviorOmission{guard}
			if !tc.moved {
				want = append(want, removedAt("a_test.go", 6))
			}
			auditWantAvailable(t, got, ok, want)
			f.want(t, want)
		})
	}
}

// TestAuditTestLongLine bounds what the comparison reads for one line that holds
// many skips: the text kept for all of them together stays near the size of the
// line, and is not the line once for each skip.
func TestAuditTestLongLine(t *testing.T) {
	line := strings.Repeat("t.Skip();", 10000)
	scan := scanTestSource("a_test.go", strings.Split(goTest("TestA", line+"\n"), "\n"))
	if len(scan.decls) != 1 || len(scan.decls[0].skips) != 10000 {
		t.Fatalf("scan = %d tests, want one with 10000 skips", len(scan.decls))
	}
	kept := 0
	for _, skip := range scan.decls[0].skips {
		kept += len(skip.text)
	}
	if kept > 50*len(line) {
		t.Fatalf("the skips keep %d bytes of a line of %d", kept, len(line))
	}
}

// endingContext ends after a number of checks, and counts them.
type endingContext struct {
	context.Context
	left, checks int
}

func (c *endingContext) Err() error {
	if c.checks++; c.checks > c.left {
		return context.Canceled
	}
	return nil
}

// TestAuditTestComparisonStops ends the context in the middle of the comparison
// of a file with many tests.
func TestAuditTestComparisonStops(t *testing.T) {
	var lines []string
	for i := range 1000 {
		lines = append(lines, fmt.Sprintf("func TestStop%d(t *testing.T) { t.Skip() }", i))
	}
	side := testSide{lines: lines, peers: make([]int, len(lines))}
	ctx := &endingContext{Context: context.Background(), left: 10}
	if file, ok := compareTestSides(ctx, "a_test.go", side, side); ok {
		t.Fatalf("comparison went on after the context: %d tests", len(file.decls))
	}
	if ctx.checks != 11 {
		t.Fatalf("the context was read %d times, want 11: the comparison did not stop at its end", ctx.checks)
	}
	if _, ok := compareTestSides(context.Background(), "a_test.go", side, side); !ok {
		t.Fatal("comparison stopped without a reason")
	}
}

// TestAuditTestHostileSource proves that the scan of a file whose brackets,
// annotations and roots never close does not grow faster than the file. The same
// amount of input is scanned as many small files and as one large file: a linear
// scan takes about as long for both, and a quadratic one takes 16 times as long
// for the large file. Both runs last about the same, so a loaded machine or the
// race detector slows both, and there is no bound in seconds.
func TestAuditTestHostileSource(t *testing.T) {
	for path, unit := range map[string]string{
		"a.test.ts":                "test.each(",
		"b.test.ts":                "test('a',{skip:",
		"src/test/java/ATest.java": "@Test ",
		"c.rs":                     "#[test]",
		"d.test.ts":                "/* ",
		"d.rs":                     "#[ignore]",
		"src/test/java/BTest.java": "@Disabled ",
		"test_e.py":                "@skip\n",
		"test_f.py":                "def test_a():\n self.skipTest(\n",
		"e.test.ts":                "describe('a',()=>{",
		"f.test.ts":                "describe.skip('a',`${",
		"g.test.ts":                "=/[",
		"h_test.go":                "`",
		"test_g.py":                "\"\"\" ",
		"i.test.ts":                "if(a)t.skip();(",
	} {
		t.Run(path, func(t *testing.T) {
			const small, factor, bound = 4 << 10, 16, 5
			quickest := func(size, times int, best time.Duration) time.Duration {
				lines := strings.Split(strings.Repeat(unit, size/len(unit)), "\n")
				start, passes := time.Now(), 0
				var total time.Duration
				// The Windows clock advances in steps of up to 16 ms, so a
				// quick scan is repeated until the time is measurable.
				for total < 40*time.Millisecond {
					for range times {
						scanTestSource(path, lines)
					}
					passes++
					total = time.Since(start)
				}
				if elapsed := total / time.Duration(passes); best == 0 || elapsed < best {
					return elapsed
				}
				return best
			}
			var many, one time.Duration
			for range 8 {
				many = quickest(small, factor, many)
				one = quickest(small*factor, 1, one)
				if one < bound*many {
					t.Logf("%d small scans took %s and one large scan %s", factor, many, one)
					return
				}
				// Load does not explain a gap this wide, and another try at a
				// quadratic scan costs a minute.
				if one > 10*bound*many {
					break
				}
			}
			t.Fatalf("%d scans of %d bytes took %s and one scan of the same total %s: the scan grows faster than the input", factor, small, many, one)
		})
	}
}
