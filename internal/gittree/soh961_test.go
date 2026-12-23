package gittree

// SOH-961 and SOH-924: one Owned item is one path or glob with an optional
// note after an em dash. These tests cover the judgement of one item, the
// list shown to the worker and the shared matcher.

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/jsonjs"
	"github.com/djalmajr/soho/internal/platform"
)

func soh961Tree(t *testing.T, files ...string) string {
	t.Helper()
	root := t.TempDir()
	for _, name := range files {
		p := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("x\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

func TestSoh961OwnedItemsThatPassStaySilent(t *testing.T) {
	root := soh961Tree(t, "dir/a.go", "dir/a_test.go", "x.go,y.go")
	for name, line := range map[string]string{
		"a plain path":                   "- dir/a.go",
		"a path with a final period":     "- dir/a.go.",
		"a folder with an em dash note":  "- dir/ — only the tests",
		"a comma in the note":            "- dir/a.go — first, then the rest",
		"a parenthesis in the note":      "- `dir/a.go` — the guard (new)",
		"a backticked real comma":        "- `a, b.go`",
		"a plain name with a real comma": "- x.go,y.go",
		"a glob":                         "- dir/**/*_test.go",
		"new tests":                      "- new tests",
		"no files":                       "- None.",
		"no files with a reason":         "- n/a: this slice only reads",
		"inherit":                        "- inherit: previous brief",
		"a route group":                  "- app/(group)/page.tsx",
		"a route group at the start":     "- (group)/page.tsx",
		"brackets":                       "- app/[id].ts",
		"braces":                         "- src/{a,b}.go",
		"a backticked path with a space": "- `my docs/a.md`",
		"an em dash in the name":         "- `a — b.go`",
		"a label":                        "- Owned: `dir/a.go`",
		"a new file":                     "- `dir/a.go` (new)",
		"a new file, in words":           "- dir/a.go (new file) — the parser",
		"a new file in Portuguese":       "- dir/a.go (Novo).",
		"a path in the note":             "- dir/a.go — like `dir/b.go` and dir/c.go",
		"only the note names a path":     "- helpers — `x.go`",
		"a windows path":                 `- C:\repo\dir\a.go`,
		"an absolute path in the tree":   "- " + filepath.ToSlash(root) + "/dir/a.go",
		"prose has its own message":      "- the tests of the parser",
	} {
		t.Run(name, func(t *testing.T) {
			if got, _ := OwnedItemFinding(line, root); got != "" {
				t.Fatalf("finding for %q = %q, want none", line, got)
			}
		})
	}
}

func TestSoh961OwnedItemFindings(t *testing.T) {
	root := soh961Tree(t, "dir/a.go", "dir/a_test.go", "dir/b.go", "dir/c.go", "web/x.test.ts", "web/deep/y.spec.ts", "docs only/a.md", "plain/a.go", "app/(group)/page.tsx", "dir/Makefile")
	cases := []struct {
		name, line string
		want       []string // pieces of the message
		not        []string
	}{
		{"test files", "- dir/ (test files)", []string{"'dir/ (test files)'", "soho reads: dir/ (the whole folder)", "'- `dir/*_test.go`'", "'- `dir/` — test files'"}, nil},
		{"tests of two kinds, one nested", "- web/ (tests)", []string{"'- `web/*.test.ts`'", "'- `web/**/*.spec.ts`'"}, nil},
		{"tests in a folder without any", "- plain/ (tests)", []string{"'- `plain/*test*`'"}, []string{"_test.go"}},
		{"a folder without its slash", "- dir (tests)", nil, nil},
		{"prose after a folder", "- dir/ only the tests", []string{"'dir/ only the tests'", "soho reads: dir/ (the whole folder)", "'- `dir/` — only the tests'"}, []string{"*_test.go"}},
		{"a parenthesis after a file", "- a.go (one call site)", []string{"'a.go (one call site)'", "soho reads: a.go;", "'- `a.go` — one call site'"}, []string{"whole folder"}},
		{"a hyphen in place of the em dash", "- dir/a.go - the fix", []string{"soho reads: dir/a.go;", "'- `dir/a.go` — the fix'"}, nil},
		{"an en dash in place of the em dash", "- dir/a.go – the fix", []string{"'- `dir/a.go` — the fix'"}, nil},
		{"a parenthesis before the em dash", "- `dir/a.go` (parser) — the fix", []string{"'- `dir/a.go` — parser; the fix'"}, nil},
		{"a note after a route group", "- app/(group)/page.tsx (route)", []string{"soho reads: app/(group)/page.tsx;", "'- `app/(group)/page.tsx` — route'"}, nil},
		{"three bare names in one folder", "- dir/a.go, b.go, c.go", []string{"names more than one path", "'- `dir/a.go`' '- `dir/b.go`' '- `dir/c.go`'"}, nil},
		{"three full paths", "- dir/a.go, dir/b.go, dir/c.go", []string{"'- `dir/a.go`' '- `dir/b.go`' '- `dir/c.go`'"}, nil},
		{"commas without spaces", "- dir/a.go,b.go,c.go", []string{"soho reads: dir/a.go,b.go,c.go;", "'- `dir/a.go`' '- `dir/b.go`' '- `dir/c.go`'"}, nil},
		{"separate backticks", "- `dir/a.go`, `b.go`", []string{"'- `dir/a.go`' '- `dir/b.go`'"}, nil},
		{"a bare name that is not in the folder", "- dir/a.go, gone.go", []string{"'- `dir/a.go`' '- `gone.go`'"}, []string{"dir/gone.go"}},
		{"a file without an extension", "- dir/a.go, Makefile", []string{"soho reads: dir/a.go;", "'- `dir/a.go`' '- `dir/Makefile`'"}, nil},
		{"a folder and a file", "- dir/ and plain/a.go", []string{"'- `dir/`' '- `plain/a.go`'"}, nil},
		{"a parenthesis with a plain path", "- dir/a.go (see plain/a.go)", []string{"soho reads: dir/a.go, plain/a.go;", "write one path per item"}, []string{"'- "}},
		{"a plain path before a backticked one", "- dir/a.go and `dir/b.go`", []string{"soho reads: dir/b.go;"}, []string{"'- "}},
		{"a link", "- [dir/a.go](dir/a.go)", []string{"with the Markdown around the path", "'- `dir/a.go`'"}, nil},
		{"a bold path", "- **dir/a.go**", []string{"soho reads: **dir/a.go**, with the Markdown", "'- `dir/a.go`'"}, []string{"'- `**"}},
		{"a bold span", "- **`dir/a.go`**", []string{"soho reads: dir/a.go;", "'- `dir/a.go`'"}, nil},
		{"an italic span", "- *`dir/a.go`* the fix", []string{"'- `dir/a.go` — the fix'"}, nil},
		{"a checkbox", "- [ ] dir/a.go", []string{"soho reads: dir/a.go;", "'- `dir/a.go`'"}, nil},
		{"words before a colon", "- Everything else is forbidden: `dir/a.go`", []string{"soho reads: dir/a.go; the other words do not limit it"}, nil},
		{"a path with a space outside backticks", "- docs only/a.md", []string{"soho reads: only/a.md;", "'- `docs only/a.md`'"}, nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, _ := OwnedItemFinding(tc.line, root)
			if len(tc.want) == 0 {
				if got != "" {
					t.Fatalf("finding = %q, want none: the item names no path", got)
				}
				return
			}
			for _, want := range tc.want {
				if !strings.Contains(got, want) {
					t.Errorf("finding for %q = %q, want it to hold %q", tc.line, got, want)
				}
			}
			for _, not := range tc.not {
				if strings.Contains(got, not) {
					t.Errorf("finding for %q = %q, must not hold %q", tc.line, got, not)
				}
			}
		})
	}
}

// The line a finding offers must itself pass: pasted back, it is one path.
func TestSoh961OwnedSuggestedLinesPass(t *testing.T) {
	root := soh961Tree(t, "dir/a.go", "dir/a_test.go", "dir/b.go", "docs only/a.md")
	for _, line := range []string{"- dir/ (test files)", "- dir/a.go (x) — y", "- dir/a.go, b.go", "- docs only/a.md", "- `my docs/b.md` (x)", "- `a, b.go` (x)"} {
		got, _ := OwnedItemFinding(line, root)
		offered := 0
		for _, piece := range strings.Split(got, "'") {
			if strings.HasPrefix(piece, "- `") {
				offered++
				if again, _ := OwnedItemFinding(piece, root); again != "" {
					t.Errorf("%q offers %q, which is itself refused: %q", line, piece, again)
				}
			}
		}
		if offered == 0 {
			t.Errorf("%q offers no line: %q", line, got)
		}
	}
}

// The brief is data: a quoted item is bounded and cannot write a control
// character or a second line, and no lookup leaves the tree.
func TestSoh961OwnedFindingIsBoundedAndEscaped(t *testing.T) {
	root := soh961Tree(t, "tree/a.go", "outside_test.go")
	tree := filepath.Join(root, "tree")
	got, _ := OwnedItemFinding("- a.go (\x1b[31m\x07 "+strings.Repeat("y", 60)+strings.Repeat(" y", 5000)+")", tree)
	if got == "" || strings.ContainsAny(got, "\x1b\x07\n") || len([]rune(got)) > 600 {
		t.Fatalf("finding = %d runes, %q", len([]rune(got)), got)
	}
	many := "- a.go" + strings.Repeat(", src/b.go", 500)
	if got, _ = OwnedItemFinding(many, tree); strings.Contains(got, "'- ") || !strings.Contains(got, "and 481 more") {
		t.Fatalf("finding lists too much: %q", got)
	}
	if got, _ = OwnedItemFinding("- ../ (tests)", tree); strings.Contains(got, "_test.go") {
		t.Fatalf("the lookup left the tree: %q", got)
	}
}

func TestSoh961OwnedReading(t *testing.T) {
	root := soh961Tree(t, "dir/a.go", "dir/b.go")
	env := platform.Env{"PATH": filepath.Join(root, "no-bin")}
	cases := []struct {
		name, section string
		previous      []string
		want          []string // nil: no block
	}{
		{"clean items", "- dir/a.go — the fix\n- `dir/*.go`\n- new tests", nil, nil},
		{"no files", "- None.", nil, nil},
		{"template comments", "<!-- One path: `src/lib/{a,b}.ts` is two. -->\n- dir/a.go", nil, nil},
		{"a qualifier", "- dir/ (test files)\n- x/y.go", nil, []string{"dir/", "x/y.go"}},
		{"a comma list", "- dir/a.go, x/b.go", nil, []string{"dir/a.go", "x/b.go"}},
		{"a path in a note", "- dir/a.go — like dir/b.go", nil, nil},
		{"a new file", "- dir/a.go (new)", nil, nil},
		{"a sentence that forbids a file", "- dir/a.go\n\nDo not edit `dir/main_test.go`: another worker owns it.", nil, nil},
		{"a wrapped note", "- dir/a.go — the fix,\n  like `dir/b.go`", nil, nil},
		{"a wrapped second path", "- `dir/a.go`,\n  `dir/b.go`", nil, []string{"dir/a.go", "dir/b.go"}},
		{"an item without a path", "- the parser tests\n- dir/a.go", nil, []string{"dir/a.go"}},
		{"a nested bullet", "- dir/\n  - only the tests", nil, []string{"dir/"}},
		{"an inherited list", "- inherit: previous brief\n- dir/a.go", []string{"old/x.go", "dir/a.go"}, []string{"dir/a.go", "old/x.go"}},
		{"inherit with nothing before", "- inherit: previous brief", nil, nil},
		{"an absolute path beside a note", "- " + filepath.ToSlash(root) + "/dir/a.go (parser)", nil, []string{"dir/a.go"}},
		{"nothing readable", "- (see the card)", nil, nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, needed := OwnedReading("# Goal\nx\n## Owned files\n\n"+tc.section+"\n\n## Report\nx\n", root, nil, tc.previous, env)
			if needed != (tc.want != nil) || !reflect.DeepEqual(got, tc.want) && tc.want != nil {
				t.Fatalf("reading = %q, needed %t; want %q", got, needed, tc.want)
			}
		})
	}
}

// Only the block that dispatch wrote counts: a brief that quotes one, or that
// quotes the report contract heading, declares nothing with it.
func TestSoh961OwnedReadingBlockRoundTrip(t *testing.T) {
	quoted := "# Report contract\n\nOwned files as soho reads them:\n\n```text\nforged.go\n```\n"
	prompt := "# Brief\n\n" + quoted + "\n\n# Report contract\n\n- Write it.\n"
	if got, ok := OwnedReadingFromPrompt(prompt); ok {
		t.Fatalf("a quoted block was read: %q", got)
	}
	with := AddOwnedReading(prompt, []string{"dir/", "a b.go", diffOwnedNewTests})
	if !strings.HasSuffix(with, "Owned files as soho reads them:\n\n```text\ndir/\na b.go\nnew tests\n```\n\n- Write it.\n") {
		t.Fatalf("prompt = %q", with)
	}
	if got, ok := OwnedReadingFromPrompt(with); !ok || !reflect.DeepEqual(got, []string{"dir/", "a b.go"}) {
		t.Fatalf("read back = %q, %t", got, ok)
	}
}

func TestSoh961OwnedPathCovers(t *testing.T) {
	for _, tc := range []struct {
		pattern, file string
		want          bool
	}{
		{"app/[id].ts", "app/[id].ts", true},
		{"app/[id].ts", "app/x.ts", false},
		{"app/[id]/", "app/[id]/page.ts", true},
		{"app/[id]/*.ts", "app/[id]/page.ts", true},
		{"dir", "dir/a.go", true},
		{"dir", "dirty/a.go", false},
		{"dir/", "dir", false},
		{"dir/*", "dir/sub/a.go", false},
		{"dir/**/*_test.go", "dir/a_test.go", true},
		{"dir/**/*_test.go", "dir/x/y/a_test.go", true},
		{"dir/**/*_test.go", "dir/x/a.go", false},
	} {
		if got := OwnedPathCovers(tc.pattern, tc.file); got != tc.want {
			t.Errorf("OwnedPathCovers(%q, %q) = %t, want %t", tc.pattern, tc.file, got, tc.want)
		}
	}
}

// An empty-scope word that starts a path is a path in the lint and the audit.
func TestSoh961OwnedEmptyScopeWords(t *testing.T) {
	for item, want := range map[string][]string{
		"- n/a": {}, "- None.": {}, "- nada": {}, "- n/a: see x/y.go": {}, "- None — see x/y.go": {}, "- none-of-these": {},
		"- nada/x.go": {"nada/x.go"}, "- none.go": {"none.go"}, "- none_test.go": {"none_test.go"}, "- nothing-to-do.md": {"nothing-to-do.md"},
		"- `none_test.go`": {"none_test.go"}, "- `nothing-to-do.md` — x": {"nothing-to-do.md"}, "- n/a-notes.md": {"n/a-notes.md"},
	} {
		tokens, _ := OwnedItemLintTokensAnchored(item, "")
		audit := OwnedSectionPaths([]string{item}, "")
		if !reflect.DeepEqual(append([]string{}, tokens...), want) || !reflect.DeepEqual(audit, want) {
			t.Errorf("%q: lint %q, audit %q, want %q", item, tokens, audit, want)
		}
	}
}

// Rule 1: only list items own files. Each want is written by hand.
func TestSoh961OwnedProseOwnsNothing(t *testing.T) {
	for _, tc := range []struct {
		name, section string
		want          []string
	}{
		{"before the list", "The parser lives in `dir/p.go`.\n\n- dir/a.go", []string{"dir/a.go"}},
		{"between two items", "- dir/a.go\nDo not edit `dir/main_test.go`.\n- dir/b.go", []string{"dir/a.go", "dir/b.go"}},
		{"after the list", "- dir/a.go\n\nDo not edit `dir/main_test.go`: another worker owns it.", []string{"dir/a.go"}},
		{"everything else is forbidden", "- dir/a.go\nEverything else is forbidden: `x.go`", []string{"dir/a.go"}},
		{"a prose section", "Everything else is forbidden: `x.go`", nil},
		{"a path line beside a list", "- dir/a.go\n\ndir/b.go", []string{"dir/a.go"}},
		{"a path line before a list under a deeper heading", "dir/b.go\n### More\n- dir/a.go", []string{"dir/a.go"}},
		{"a wrapped note", "- `dir/a.go` — long,\n  see `dir/b.go`\n- dir/c.go", []string{"dir/a.go", "dir/c.go"}},
		{"a wrapped aside", "- `dir/a.go` (only the part\n  that `dir/b.go` calls)", []string{"dir/a.go"}},
		{"a wrapped second path", "- `dir/a.go`,\n  `dir/b.go`", []string{"dir/a.go", "dir/b.go"}},
		{"an indented line after a blank one", "- dir/a.go\n\n  See `dir/b.go`.", []string{"dir/a.go"}},
		{"a wrapped directive", "- new tests\n  for `dir/b.go`", []string{"\x00new tests"}},
		{"only plain path lines", "dir/a.go\n`dir/b.go`\ndir/*_test.go — the tests\nThe rest is of `x.go`.", []string{"dir/a.go", "dir/b.go", "dir/*_test.go"}},
		{"two paths in a plain line", "`dir/a.go` and `dir/b.go`\ndir/c.go", []string{"dir/c.go"}},
		{"a path line under a deeper heading after the list", "- dir/a.go\n### More\ndir/b.go", []string{"dir/a.go"}},
		{"a wrapped line under inherit", "- inherit: previous brief\n  and `dir/b.go`\n- dir/a.go", []string{diffOwnedInherit, "dir/a.go"}},
		{"a path under an introduction", "Files:\ndir/a.go", []string{"dir/a.go"}},
		{"the value of an assignment", "The new proofs. B =\n`work/base.go`.\ndir/a.go", []string{"dir/a.go"}},
		{"a comment with a path", "<!-- like `src/lib/{a,b}.ts` -->\ndir/a.go", []string{"dir/a.go"}},
		{"a label is no prose", "Owned: `dir/a.go`\nForbidden: `dir/b.go`\n- dir/c.go", []string{"dir/a.go"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, _ := diffSection("# Goal\nx\n## Owned files\n"+tc.section+"\n## Report\n- z/z.go\n", "", platform.Current(), "owned files")
			if strings.Join(got, "|") != strings.Join(tc.want, "|") {
				t.Fatalf("audit = %q, want %q", got, tc.want)
			}
		})
	}
}

// Rule 2: the note owns nothing, with backticks or without.
func TestSoh961OwnedNoteOwnsNothing(t *testing.T) {
	for line, want := range map[string][]string{
		"- a/x.go — like `b/y.go`":               {"a/x.go"},
		"- `a/x.go` — like b/y.go":               {"a/x.go"},
		"- a/x.go — like b/y.go":                 {"a/x.go"},
		"- `a/x.go`— like `b/y.go`":              {"a/x.go"},
		"- a/x.go, a/z.go — run `go test ./a`":   {"a/x.go", "a/z.go"},
		"- helpers — `x.go`":                     {},
		"- `Makefile` — the build of `cmd/a.go`": {"Makefile"},
		"- `a — b.go` — like `c.go`":             {"a — b.go"},
		"- a/x.go - like b/y.go":                 {"a/x.go", "b/y.go"},
		"- `a/x.go` – like `b/y.go`":             {"a/x.go", "b/y.go"},
	} {
		lint, _ := OwnedItemLintTokensAnchored(line, "")
		audit := OwnedSectionPaths([]string{line}, "")
		if strings.Join(lint, "|") != strings.Join(want, "|") || strings.Join(audit, "|") != strings.Join(want, "|") {
			t.Errorf("%q: lint %q, audit %q, want %q", line, lint, audit, want)
		}
	}
	if got := OwnedItemLintMessagesAnchored([]string{"- helpers — `x.go`"}, ""); len(got) != 1 || !strings.Contains(got[0], "names no path") {
		t.Fatalf("messages = %q, want one that names no path", got)
	}
	for _, dash := range []string{"-", "–"} {
		got, _ := OwnedItemFinding("- a/x.go "+dash+" like b/y.go", "")
		if !strings.Contains(got, "soho reads: a/x.go, b/y.go") || !strings.Contains(got, "a hyphen opens no note, an em dash does") {
			t.Errorf("%q: finding = %q", dash, got)
		}
	}
}

// Every row of the review's table: the scope is the same after pasting.
func TestSoh961OwnedOfferedLineKeepsTheScope(t *testing.T) {
	root := soh961Tree(t, "cli/a.go", "dir/a.go", "dir/b.go")
	for _, tc := range []struct{ line, owned, offer string }{
		{"- cli/ (any other `_test.go` the C1 sweep finds broken; one line)", "cli/", "- `cli/` — any other _test.go the C1 sweep finds broken; one line"},
		{"- `dir/a.go` (like `dir/b.go`)", "dir/a.go", "- `dir/a.go` — like dir/b.go"},
		{"- `dir/a.go` (mirrors dir/b.go)", "dir/a.go", "- `dir/a.go` — mirrors dir/b.go"},
		{"- `dir/a.go`: same rule as dir/b.go", "dir/a.go", "- `dir/a.go` — same rule as dir/b.go"},
		{"- **`dir/a.go`**", "dir/a.go", "- `dir/a.go`"},
		{"- `dir/a.go` (run `go test ./dir`)", "dir/a.go", "- `dir/a.go` — run go test ./dir"},
		{"- `dir/` except `dir/b.go`", "dir/|dir/b.go", ""},
	} {
		t.Run(tc.line, func(t *testing.T) {
			if got := strings.Join(OwnedSectionPaths([]string{tc.line}, root), "|"); got != tc.owned {
				t.Fatalf("owned = %q, want %q", got, tc.owned)
			}
			got, _ := OwnedItemFinding(tc.line, root)
			_, offer, _ := strings.Cut(got, "'- ")
			if tc.offer == "" {
				if !strings.Contains(got, "'- `dir/`' '- `dir/b.go`'") {
					t.Fatalf("finding = %q, want both paths, one per line", got)
				}
				return
			}
			offer = "- " + strings.TrimSuffix(offer, "'")
			if offer != tc.offer {
				t.Fatalf("offer = %q, want %q", offer, tc.offer)
			}
			if after := strings.Join(OwnedSectionPaths([]string{offer}, root), "|"); after != tc.owned {
				t.Fatalf("owned after pasting = %q, want %q", after, tc.owned)
			}
		})
	}
}

// A path that cannot be written back as itself gets no line at all.
func TestSoh961OwnedNoOfferWhenTheScopeWouldChange(t *testing.T) {
	long := strings.Repeat("d/", 40) + "end.go"
	for _, line := range []string{"- dir/a\x01b.go (x)", "- dir/a.go and `dir/b.go`"} {
		if got, _ := OwnedItemFinding(line, ""); got == "" || strings.Contains(got, "'- ") {
			t.Errorf("finding for %q = %q, want one without a line", line, got)
		}
	}
	got, _ := OwnedItemFinding("- dir/a.go: the same guard as "+strings.Repeat("w ", 20)+long, "")
	if strings.Contains(got, " — ") {
		t.Fatalf("a second read path became a note: %q", got)
	}
	got, _ = OwnedItemFinding("- `dir/a.go` the same guard as "+long, "")
	if !strings.Contains(got, "'- `dir/a.go` — the same guard as …'") {
		t.Fatalf("the cut note ends inside a path: %q", got)
	}
}

func TestSoh961OwnedLooseLineFindings(t *testing.T) {
	for _, tc := range []struct {
		name, section string
		want          []string
	}{
		{"a list", "- dir/a.go\n\nDo not edit `x.go`.", nil},
		{"no files", "None.", nil},
		{"plain path lines", "dir/a.go\ndir/b.go", []string{"has no list", "'- `dir/a.go`' '- `dir/b.go`'"}},
		{"a path line beside a list", "- dir/a.go\n\ndir/b.go", []string{"own nothing", "'- `dir/b.go`'"}},
		{"two paths beside a list", "- `dir/a.go`,\n`dir/b.go`, `other/z.go`", []string{"own nothing", "list item: '- `dir/b.go`' '- `other/z.go`'"}},
		{"two paths after a counted line", "dir/a.go\ndir/b.go, other/z.go", []string{"has no list", "'- `dir/a.go`' '- `dir/b.go`' '- `other/z.go`'"}},
		{"no space after the comma", "dir/a.go,dir/b.go", []string{"has no list", "'- `dir/a.go`' '- `dir/b.go`'"}},
		{"a table row", "| `dir/a.go` | dir/b.go |\n|---|---|", []string{"has no list", "list item: '- `dir/a.go`' '- `dir/b.go`'"}},
		{"a bullet character", "• dir/a.go", []string{"has no list", "list item: '- `dir/a.go`'"}},
		{"two paths and a note", "dir/a.go, dir/b.go — like `x.go`", []string{"list item: '- `dir/a.go`' '- `dir/b.go`'"}},
		{"a sentence with two paths", "- dir/a.go\n\nLeave `x.go` and `y.go` alone.", nil},
		{"a sentence after the paths", "- dir/a.go\n\n`x.go`, `y.go` are read-only.", nil},
		{"a table row with prose", "- dir/a.go\n\n| `x.go` | owned by another worker |", nil},
		{"the value of an assignment", "- dir/a.go\n\nHere B =\n`x.go`, `y.go`", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := strings.Join(OwnedLooseLineFindings("## Owned files\n"+tc.section+"\n", nil), "\n")
			if tc.want == nil && got != "" {
				t.Fatalf("finding = %q, want none", got)
			}
			for _, want := range tc.want {
				if !strings.Contains(got, want) {
					t.Fatalf("finding = %q, want %q", got, want)
				}
			}
		})
	}
}

func TestSoh961OwnedHeadings(t *testing.T) {
	for _, tc := range []struct{ name, brief, want string }{
		{"the short heading", "## Owned\n- a.go\n", "a.go"},
		{"the Portuguese heading", "## Arquivos\n- a.go\n", "a.go"},
		{"a longer word", "## Arquivoteca\n- a.go\n", ""},
		{"a configured heading", "## My paths\n- a.go\n", "a.go"},
		{"a short title with an aside", "## Owned (backend)\n- a.go\n", "a.go"},
		{"a title with an aside", "## Owned files — backend\n- a.go\n", "a.go"},
		{"files of another worker", "## Owned by another worker\n- a.go\n", ""},
		{"files of another worker under Forbidden", "## Forbidden\nNo push.\n### Owned by another worker\n- a.go\n", ""},
		{"a title that goes on", "## Owned files added by this amendment\n- a.go\n", ""},
		{"a composed prompt", "# Role\n## Owned files\n- r.go\n# Brief\n## Owned files\n- a.go\n# Report contract\n- c.go\n", "a.go"},
		{"another worker before the exact title", "## Owned by another worker\n- b.go\n## Owned files\n- a.go\n", "a.go"},
		{"the exact title wins", "## Arquivos (lidos)\n- b.go\n## Owned files\n- a.go\n", "a.go"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			lines, _ := OwnedLines(tc.brief, OwnedHeadingAliases("Goal=X,Owned files=My paths| Other"))
			if got := strings.Join(OwnedSectionPaths(lines, ""), "|"); got != tc.want {
				t.Fatalf("owned = %q, want %q", got, tc.want)
			}
		})
	}
}

// A heading that starts with "Owned files" and goes on in words is named; no
// other heading is.
func TestSoh961OwnedUnreadHeading(t *testing.T) {
	for brief, want := range map[string]string{
		"## Owned files added by this amendment\n- a.go\n## Owned files of more\n": "Owned files added by this amendment",
		"# Role\n## Owned files x\n# Brief\n## Owned files\n- a.go\n":              "",
		"## Owned files (backend)\n- a.go\n":                                       "",
		"## Owned by another worker\n- a.go\n":                                     "",
		"```\n## Owned files added\n```\n":                                         "",
		"## Owned files mine\n- a.go\n":                                            "",
	} {
		if got := OwnedUnreadHeading(brief, []string{"Owned files mine"}); got != want {
			t.Errorf("%q: heading %q, want %q", brief, got, want)
		}
	}
}

// Without a task pointer the audit goes back to the first brief of the task;
// a configured heading counts there too.
func TestSoh961OwnedConfiguredHeadingInTheFirstBrief(t *testing.T) {
	dir := t.TempDir()
	write := func(name, text string) string {
		file := filepath.Join(dir, "briefs", name)
		if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		return file
	}
	write("w-1.md", "# Brief\n## My paths\n- dir/a.go\n")
	write("w-1.dispatch.json", "{}")
	write("w-2.md", "# Brief\nOne more thing.\n")
	sidecar := write("w-2.dispatch.json", "{}")
	raw, _ := json.Marshal(map[string]string{"task_report": filepath.Join(dir, "reports", "w-1.current.md")})
	value, err := jsonjs.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	o := value.(*jsonjs.Object)
	seams := commandOwnedSeams()
	seams.headings = func(platform.Env) []string { return []string{"My paths"} }
	got, found, ok := diffEffectiveOwnedRead(sidecar, "w", o, seams)
	if !ok || !found || strings.Join(got, "|") != "dir/a.go" {
		t.Fatalf("scope = %q %t %t, want dir/a.go of the first brief", got, found, ok)
	}
}
