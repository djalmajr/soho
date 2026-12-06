package briefscope

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/briefverify"
)

// TestTemplateDeclaresNoScopeOrVerifyLines is review F1 and its class
// sweep: the shipped brief template carries examples of the scope and
// Verify: lines, but none of them may stand at column 0 outside fenced
// code — a brief copied from the template would otherwise declare them for
// real (a malformed query faults under strict, a `Sweep: report` silently
// binds a value the brief never chose, and a `Verify:` line runs at settle
// time). The examples live inside HTML comments, where both parsers see
// nothing.
func TestTemplateDeclaresNoScopeOrVerifyLines(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("..", "..", "skills", "soho", "templates", "brief.md"))
	if err != nil {
		t.Fatal(err)
	}
	body := string(data)
	scope := Parse(body)
	if len(scope.Queries) != 0 || len(scope.Removes) != 0 || scope.Sweep != nil || len(scope.Malformed) != 0 {
		t.Errorf("the template declares scope lines: queries=%#v removes=%#v sweep=%#v malformed=%#v", scope.Queries, scope.Removes, scope.Sweep, scope.Malformed)
	}
	verifies, malformed := briefverify.Parse(body)
	if len(verifies) != 0 || len(malformed) != 0 {
		t.Errorf("the template declares Verify: lines: verifies=%#v malformed=%#v", verifies, malformed)
	}
}

// TestParseValidLines is the parser table for the well-formed lines (the
// brief's Expected result: "cada linha válida"): each of the three kinds in
// its valid shapes, with the exact values the lint reads.
func TestParseValidLines(t *testing.T) {
	for _, tc := range []struct {
		name string
		body string
		want Scope
	}{
		{
			name: "one scope query",
			body: "Scope query: git grep -l installer",
			want: Scope{Queries: []ScopeQuery{{Line: 1, Command: "git grep -l installer"}}},
		},
		{
			name: "scope query without the space after the colon",
			body: "Scope query:git ls-files '*.go'",
			want: Scope{Queries: []ScopeQuery{{Line: 1, Command: "git ls-files '*.go'"}}},
		},
		{
			name: "two scope queries keep the line order",
			body: "Scope query: git grep -l foo\nbefore\nScope query: git ls-files bar.go",
			want: Scope{Queries: []ScopeQuery{{Line: 1, Command: "git grep -l foo"}, {Line: 3, Command: "git ls-files bar.go"}}},
		},
		{
			name: "grouped allowed shorts",
			body: "Scope query: git grep -il needle",
			want: Scope{Queries: []ScopeQuery{{Line: 1, Command: "git grep -il needle"}}},
		},
		{
			name: "allowed shorts and long options",
			body: "Scope query: git grep -n -F --ignore-case --files-with-matches needle",
			want: Scope{Queries: []ScopeQuery{{Line: 1, Command: "git grep -n -F --ignore-case --files-with-matches needle"}}},
		},
		{
			name: "-e pattern, separator and a relative pathspec",
			body: "Scope query: git grep -e needle -- a.txt",
			want: Scope{Queries: []ScopeQuery{{Line: 1, Command: "git grep -e needle -- a.txt"}}},
		},
		{
			name: "pattern combinators",
			body: "Scope query: git grep -e alpha --and -e beta",
			want: Scope{Queries: []ScopeQuery{{Line: 1, Command: "git grep -e alpha --and -e beta"}}},
		},
		{
			name: "ls-files allowed options and a pathspec",
			body: "Scope query: git ls-files -c --cached --exclude-standard *.go",
			want: Scope{Queries: []ScopeQuery{{Line: 1, Command: "git ls-files -c --cached --exclude-standard *.go"}}},
		},
		{
			name: "removes with one identifier",
			body: "Removes: provisionUser",
			want: Scope{Removes: []Removes{{Line: 1, Identifiers: []string{"provisionUser"}}}},
		},
		{
			name: "removes with comma-separated identifiers, each trimmed",
			body: "Removes:  alpha, beta,gamma  , \tdelta ",
			want: Scope{Removes: []Removes{{Line: 1, Identifiers: []string{"alpha", "beta", "gamma", "delta"}}}},
		},
		{
			name: "sweep report",
			body: "Sweep: report",
			want: Scope{Sweep: &Sweep{Line: 1, Value: SweepReport}},
		},
		{
			name: "sweep fix-owned",
			body: "Sweep: fix-owned",
			want: Scope{Sweep: &Sweep{Line: 1, Value: SweepFixOwned}},
		},
		{
			name: "the three kinds in one body",
			body: "Scope query: git grep -l installer\nRemoves: alpha, beta\nSweep: fix-owned",
			want: Scope{
				Queries: []ScopeQuery{{Line: 1, Command: "git grep -l installer"}},
				Removes: []Removes{{Line: 2, Identifiers: []string{"alpha", "beta"}}},
				Sweep:   &Sweep{Line: 3, Value: SweepFixOwned},
			},
		},
		{
			name: "a body without scope lines",
			body: "# Goal\nMirror the reference.\n",
			want: Scope{},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := Parse(tc.body)
			if len(got.Queries) != len(tc.want.Queries) || len(got.Removes) != len(tc.want.Removes) || len(got.Malformed) != len(tc.want.Malformed) {
				t.Fatalf("Parse(%q) = %#v, want %#v", tc.body, got, tc.want)
			}
			for i, query := range got.Queries {
				if query != tc.want.Queries[i] {
					t.Errorf("query %d = %#v, want %#v", i, query, tc.want.Queries[i])
				}
			}
			for i, removes := range got.Removes {
				if removes.Line != tc.want.Removes[i].Line || strings.Join(removes.Identifiers, ",") != strings.Join(tc.want.Removes[i].Identifiers, ",") {
					t.Errorf("removes %d = %#v, want %#v", i, removes, tc.want.Removes[i])
				}
			}
			switch {
			case tc.want.Sweep == nil && got.Sweep != nil:
				t.Errorf("sweep = %#v, want none", got.Sweep)
			case tc.want.Sweep != nil && got.Sweep == nil:
				t.Errorf("sweep = none, want %#v", tc.want.Sweep)
			case tc.want.Sweep != nil && *got.Sweep != *tc.want.Sweep:
				t.Errorf("sweep = %#v, want %#v", got.Sweep, tc.want.Sweep)
			}
			if len(got.Malformed) != 0 {
				t.Errorf("malformed = %#v, want none", got.Malformed)
			}
		})
	}
}

// TestParseMalformedLines is the parser table for every malformed reason of
// decision 1: empty query, a query that does not start with git grep or git
// ls-files, shell syntax, git grep -O/--open-files-in-pager, Removes without
// an identifier, a Removes identifier that is not allowed (SOH-622) and Sweep
// with another value or more than one line.
func TestParseMalformedLines(t *testing.T) {
	for _, tc := range []struct {
		name       string
		body       string
		wantKind   string
		wantReason string
	}{
		{name: "empty query", body: "Scope query:", wantKind: KindScopeQuery, wantReason: "empty query"},
		{name: "blank query", body: "Scope query:    \t ", wantKind: KindScopeQuery, wantReason: "empty query"},
		{name: "query without git", body: "Scope query: rg installer", wantKind: KindScopeQuery, wantReason: "query must start with git grep or git ls-files"},
		{name: "query with the wrong git subcommand", body: "Scope query: git show HEAD", wantKind: KindScopeQuery, wantReason: "query must start with git grep or git ls-files"},
		{name: "query with a misspelled subcommand", body: "Scope query: git greep -l installer", wantKind: KindScopeQuery, wantReason: "query must start with git grep or git ls-files"},
		{name: "query that is only git", body: "Scope query: git", wantKind: KindScopeQuery, wantReason: "query must start with git grep or git ls-files"},
		{name: "pipe", body: "Scope query: git grep -l installer | wc -l", wantKind: KindScopeQuery, wantReason: "shell syntax is not allowed (|)"},
		{name: "and-chain", body: "Scope query: git grep -l foo && git grep -l bar", wantKind: KindScopeQuery, wantReason: "shell syntax is not allowed (&&)"},
		{name: "or-chain", body: "Scope query: git grep -l foo || true", wantKind: KindScopeQuery, wantReason: "shell syntax is not allowed (||)"},
		{name: "semicolon", body: "Scope query: git grep -l foo; rm -rf /", wantKind: KindScopeQuery, wantReason: "shell syntax is not allowed (;)"},
		{name: "output redirect", body: "Scope query: git grep -l foo > out.txt", wantKind: KindScopeQuery, wantReason: "shell syntax is not allowed (>)"},
		{name: "input redirect", body: "Scope query: git grep -l foo < in.txt", wantKind: KindScopeQuery, wantReason: "shell syntax is not allowed (<)"},
		{name: "command substitution", body: "Scope query: git grep -l $(cat word)", wantKind: KindScopeQuery, wantReason: "shell syntax is not allowed ($()"},
		{name: "backtick", body: "Scope query: git grep -l `cat word`", wantKind: KindScopeQuery, wantReason: "shell syntax is not allowed (`)"},
		{name: "git grep -O with the command attached", body: "Scope query: git grep -Oless installer", wantKind: KindScopeQuery, wantReason: "option -Oless is not allowed in a Scope query"},
		{name: "git grep bare -O", body: "Scope query: git grep -O installer", wantKind: KindScopeQuery, wantReason: "option -O is not allowed in a Scope query"},
		{name: "git grep --open-files-in-pager", body: "Scope query: git grep --open-files-in-pager installer", wantKind: KindScopeQuery, wantReason: "option --open-files-in-pager is not allowed in a Scope query"},
		{name: "git grep --open-files-in-pager with the pager attached", body: "Scope query: git grep --open-files-in-pager=less installer", wantKind: KindScopeQuery, wantReason: "option --open-files-in-pager=less is not allowed in a Scope query"},
		{name: "grouped short hiding the pager option (review F1)", body: "Scope query: git grep -nOcat needle", wantKind: KindScopeQuery, wantReason: "option -nOcat is not allowed in a Scope query"},
		{name: "grouped short with a letter outside the set", body: "Scope query: git grep -nf needle", wantKind: KindScopeQuery, wantReason: "option -nf is not allowed in a Scope query"},
		{name: "pattern file outside the tree (review F2)", body: "Scope query: git grep -f /x", wantKind: KindScopeQuery, wantReason: "option -f is not allowed in a Scope query"},
		{name: "exclude file outside the tree (review F2)", body: "Scope query: git ls-files --exclude-from=/x", wantKind: KindScopeQuery, wantReason: "option --exclude-from=/x is not allowed in a Scope query"},
		{name: "recurse submodules (review F2)", body: "Scope query: git grep --recurse-submodules needle", wantKind: KindScopeQuery, wantReason: "option --recurse-submodules is not allowed in a Scope query"},
		{name: "no-index (review F2)", body: "Scope query: git grep --no-index needle", wantKind: KindScopeQuery, wantReason: "option --no-index is not allowed in a Scope query"},
		{name: "git-level option after the subcommand", body: "Scope query: git grep -C /x needle", wantKind: KindScopeQuery, wantReason: "option -C is not allowed in a Scope query"},
		{name: "absolute pathspec", body: "Scope query: git grep -l needle /x", wantKind: KindScopeQuery, wantReason: "pathspec /x is not allowed in a Scope query"},
		{name: "absolute pathspec after --", body: "Scope query: git grep -l needle -- /x", wantKind: KindScopeQuery, wantReason: "pathspec /x is not allowed in a Scope query"},
		{name: "parent pathspec", body: "Scope query: git grep -l needle ../x", wantKind: KindScopeQuery, wantReason: "pathspec ../x is not allowed in a Scope query"},
		{name: "pathspec magic", body: "Scope query: git grep -l needle :(top)x", wantKind: KindScopeQuery, wantReason: "pathspec :(top)x is not allowed in a Scope query"},
		{name: "absolute pathspec in ls-files", body: "Scope query: git ls-files /x", wantKind: KindScopeQuery, wantReason: "pathspec /x is not allowed in a Scope query"},
		{name: "-e without its pattern", body: "Scope query: git grep -l -e", wantKind: KindScopeQuery, wantReason: "option -e expects a pattern"},
		{name: "ls-files keeps -O out of the rule", body: "Scope query: git ls-files", wantKind: "", wantReason: ""},
		{name: "removes without identifier", body: "Removes:", wantKind: KindRemoves, wantReason: "no identifier"},
		{name: "removes with blank identifier", body: "Removes:   \t ", wantKind: KindRemoves, wantReason: "no identifier"},
		{name: "removes with only commas", body: "Removes: , ,", wantKind: KindRemoves, wantReason: "no identifier"},
		{name: "removes with an identifier holding a space", body: "Removes: foo bar", wantKind: KindRemoves, wantReason: "Removes identifier foo bar is not allowed (space)"},
		{name: "removes with an identifier holding a single quote", body: "Removes: a'b", wantKind: KindRemoves, wantReason: "Removes identifier a'b is not allowed (single quote)"},
		{name: "removes with an identifier holding a shell token", body: "Removes: a|b", wantKind: KindRemoves, wantReason: "Removes identifier a|b is not allowed (shell syntax (|))"},
		{name: "removes with an identifier holding a control character", body: "Removes: a\x01b", wantKind: KindRemoves, wantReason: "Removes identifier a\x01b is not allowed (control character)"},
		{name: "sweep with another value", body: "Sweep: yes", wantKind: KindSweep, wantReason: "value must be report or fix-owned"},
		{name: "sweep with an empty value", body: "Sweep:", wantKind: KindSweep, wantReason: "value must be report or fix-owned"},
		{name: "sweep value is case-sensitive", body: "Sweep: Report", wantKind: KindSweep, wantReason: "value must be report or fix-owned"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := Parse(tc.body)
			if tc.wantKind == "" {
				if len(got.Malformed) != 0 {
					t.Fatalf("Parse(%q) malformed = %#v, want none", tc.body, got.Malformed)
				}
				return
			}
			if len(got.Malformed) != 1 {
				t.Fatalf("Parse(%q) malformed = %#v, want exactly one", tc.body, got.Malformed)
			}
			m := got.Malformed[0]
			if m.Line != 1 || m.Kind != tc.wantKind || m.Reason != tc.wantReason {
				t.Fatalf("Parse(%q) malformed = %#v, want line 1 %s %q", tc.body, m, tc.wantKind, tc.wantReason)
			}
			if len(got.Queries) != 0 || len(got.Removes) != 0 {
				t.Errorf("Parse(%q) read a well-formed entry from a malformed line: %#v", tc.body, got)
			}
		})
	}
}

// TestParseRemovesKeepsValidIdentifiers is SOH-622 decision 1: a malformed
// identifier is its own finding and never runs, while the valid identifiers
// of the same line still stand for the lint and the probe; a line whose
// identifiers are all malformed reports each one and no second "no
// identifier" finding.
func TestParseRemovesKeepsValidIdentifiers(t *testing.T) {
	body := "Removes: alpha, foo bar, beta"
	got := Parse(body)
	if len(got.Removes) != 1 || strings.Join(got.Removes[0].Identifiers, ",") != "alpha,beta" {
		t.Fatalf("Parse(%q) removes = %#v, want alpha and beta", body, got.Removes)
	}
	if len(got.Malformed) != 1 || got.Malformed[0].Reason != "Removes identifier foo bar is not allowed (space)" {
		t.Fatalf("Parse(%q) malformed = %#v, want the one identifier finding", body, got.Malformed)
	}
	body = "Removes: foo bar, a'b"
	got = Parse(body)
	if len(got.Removes) != 0 {
		t.Fatalf("Parse(%q) removes = %#v, want none", body, got.Removes)
	}
	want := []string{
		"Removes identifier foo bar is not allowed (space)",
		"Removes identifier a'b is not allowed (single quote)",
	}
	if len(got.Malformed) != len(want) {
		t.Fatalf("Parse(%q) malformed = %#v, want %#v", body, got.Malformed, want)
	}
	for i, reason := range want {
		if got.Malformed[i].Reason != reason {
			t.Errorf("malformed %d = %#v, want reason %q", i, got.Malformed[i], reason)
		}
	}
}

// TestParseMalformedFirstSweepKeepsTheValue proves the second Sweep: line is
// malformed whatever the first one was, while the first valid line still
// stands as the sweep: the value the lint and the prompt read is the first
// line's.
func TestParseMalformedFirstSweepKeepsTheValue(t *testing.T) {
	got := Parse("Sweep: report\nbefore\nSweep: fix-owned")
	if got.Sweep == nil || got.Sweep.Line != 1 || got.Sweep.Value != SweepReport {
		t.Fatalf("sweep = %#v, want line 1 report", got.Sweep)
	}
	if len(got.Malformed) != 1 || got.Malformed[0].Line != 3 || got.Malformed[0].Reason != "more than one Sweep: line" {
		t.Fatalf("malformed = %#v, want one line-3 finding", got.Malformed)
	}
	// A malformed first line does not open a value: the second line is
	// malformed as the duplicate, and no sweep stands.
	got = Parse("Sweep: yes\nSweep: report")
	if got.Sweep != nil {
		t.Fatalf("sweep = %#v, want none", got.Sweep)
	}
	want := []Malformed{
		{1, KindSweep, "value must be report or fix-owned"},
		{2, KindSweep, "more than one Sweep: line"},
	}
	if len(got.Malformed) != len(want) {
		t.Fatalf("malformed = %#v, want %#v", got.Malformed, want)
	}
	for i := range want {
		if got.Malformed[i] != want[i] {
			t.Errorf("malformed %d = %#v, want %#v", i, got.Malformed[i], want[i])
		}
	}
}

// TestParseIgnoresFencedLines is the brief's "linha dentro de bloco cercado
// ignorada": a scope line inside a fenced block — backtick or tilde fence —
// is never read, valid or malformed.
func TestParseIgnoresFencedLines(t *testing.T) {
	bodies := []string{
		"```\nScope query: git grep -l installer | wc\nRemoves: alpha\nSweep: report\n```",
		"~~~\nSweep: fix-owned\nScope query: rg foo\n~~~",
		"before\n```\nSweep: report\n```\nafter",
	}
	for _, body := range bodies {
		got := Parse(body)
		if len(got.Queries) != 0 || len(got.Removes) != 0 || got.Sweep != nil || len(got.Malformed) != 0 {
			t.Errorf("Parse(%q) = %#v, want nothing: every scope line sits inside a fence", body, got)
		}
	}
	// A line that follows a closed fence is read again, with its real line
	// number: the fenced copy never opens the sweep, so the outside line is
	// the first one seen.
	got := Parse("```\nSweep: report\n```\nSweep: fix-owned")
	if got.Sweep == nil || got.Sweep.Line != 4 || got.Sweep.Value != SweepFixOwned {
		t.Fatalf("sweep = %#v, want line 4 fix-owned", got.Sweep)
	}
	if len(got.Malformed) != 0 {
		t.Fatalf("malformed = %#v, want none: the fenced line was never seen", got.Malformed)
	}
}

// TestParseLineNumbers proves the 1-based line numbers of valid and malformed
// lines across a body that mixes prose, headings and all three kinds.
func TestParseLineNumbers(t *testing.T) {
	body := strings.Join([]string{
		"# Brief — example",          // 1
		"",                           // 2
		"Scope query: git grep -l x", // 3
		"",                           // 4
		"# Owned files",              // 5
		"- internal/a.go",            // 6
		"",                           // 7
		"Scope query: rg nope",       // 8  (malformed)
		"Removes:",                   // 9  (malformed)
		"Removes: alpha",             // 10
		"Sweep: report",              // 11
		"Sweep: report",              // 12 (malformed: more than one)
	}, "\n")
	got := Parse(body)
	if len(got.Queries) != 1 || got.Queries[0].Line != 3 {
		t.Fatalf("queries = %#v, want one at line 3", got.Queries)
	}
	if len(got.Removes) != 1 || got.Removes[0].Line != 10 {
		t.Fatalf("removes = %#v, want one at line 10", got.Removes)
	}
	if got.Sweep == nil || got.Sweep.Line != 11 {
		t.Fatalf("sweep = %#v, want line 11", got.Sweep)
	}
	wantMalformed := []Malformed{
		{8, KindScopeQuery, "query must start with git grep or git ls-files"},
		{9, KindRemoves, "no identifier"},
		{12, KindSweep, "more than one Sweep: line"},
	}
	if len(got.Malformed) != len(wantMalformed) {
		t.Fatalf("malformed = %#v, want %#v", got.Malformed, wantMalformed)
	}
	for i, want := range wantMalformed {
		if got.Malformed[i] != want {
			t.Errorf("malformed %d = %#v, want %#v", i, got.Malformed[i], want)
		}
	}
}

// TestParseColumnZero proves the grammar reads the lines at column 0 only:
// an indented scope line is prose, never a declaration.
func TestParseColumnZero(t *testing.T) {
	body := " Scope query: git grep -l installer\n\tRemoves: alpha\n  Sweep: report"
	got := Parse(body)
	if len(got.Queries) != 0 || len(got.Removes) != 0 || got.Sweep != nil || len(got.Malformed) != 0 {
		t.Fatalf("Parse(%q) = %#v, want nothing: every line is indented", body, got)
	}
}

// TestParseShellTokenScanOrder proves the left-to-right scan names the
// two-character tokens before the single-character one it contains: a "||"
// is reported as "||", never as the first "|".
func TestParseShellTokenScanOrder(t *testing.T) {
	got := Parse("Scope query: git grep a | b || c")
	if len(got.Malformed) != 1 || got.Malformed[0].Reason != "shell syntax is not allowed (|)" {
		t.Fatalf("malformed = %#v, want the first token (|) named", got.Malformed)
	}
	got = Parse("Scope query: git grep a || b")
	if len(got.Malformed) != 1 || got.Malformed[0].Reason != "shell syntax is not allowed (||)" {
		t.Fatalf("malformed = %#v, want || named before |", got.Malformed)
	}
	got = Parse("Scope query: git grep a && b")
	if len(got.Malformed) != 1 || got.Malformed[0].Reason != "shell syntax is not allowed (&&)" {
		t.Fatalf("malformed = %#v, want && named", got.Malformed)
	}
}
