package briefscope

// SOH-821: the Scope query splitter. Every case goes through the exported
// SplitQuery or the Parse entry point the lint calls — the production path,
// never a copy of the splitter's rules.

import (
	"reflect"
	"strings"
	"testing"
)

func TestSplitQueryDoubleQuotePatternWithSpace(t *testing.T) {
	// F1.1: the double-quoted pattern stands as the one field the lint hands
	// git, the rest of the query around it split as usual.
	fields, reason := SplitQuery(`git grep -n -e "pattern with space" -- internal/`)
	if reason != "" {
		t.Fatalf("SplitQuery reason = %q, want none", reason)
	}
	want := []string{"git", "grep", "-n", "-e", "pattern with space", "--", "internal/"}
	if !reflect.DeepEqual(fields, want) {
		t.Errorf("SplitQuery = %q, want %q", fields, want)
	}
}

func TestSplitQuerySingleQuotePatternWithSpace(t *testing.T) {
	// F1.2: single quotes keep their content literally — the same pattern,
	// the same one field.
	fields, reason := SplitQuery(`git grep -n -e 'pattern with space' -- internal/`)
	if reason != "" {
		t.Fatalf("SplitQuery reason = %q, want none", reason)
	}
	want := []string{"git", "grep", "-n", "-e", "pattern with space", "--", "internal/"}
	if !reflect.DeepEqual(fields, want) {
		t.Errorf("SplitQuery = %q, want %q", fields, want)
	}
}

func TestSplitQueryDoubleQuoteBackslashEscapes(t *testing.T) {
	// F1.3: inside double quotes \" and \\ are the only escapes; any other
	// backslash stays literal content.
	for _, tc := range []struct {
		command string
		want    []string
	}{
		{command: `git grep -e "say \"hi\" now"`, want: []string{"git", "grep", "-e", `say "hi" now`}},
		{command: `git grep -e "a\\b"`, want: []string{"git", "grep", "-e", `a\b`}},
		{command: `git grep -e "a\qb"`, want: []string{"git", "grep", "-e", `a\qb`}},
		{command: `git grep -e 'say \"hi\"'`, want: []string{"git", "grep", "-e", `say \"hi\"`}},
	} {
		fields, reason := SplitQuery(tc.command)
		if reason != "" {
			t.Errorf("SplitQuery(%q) reason = %q, want none", tc.command, reason)
			continue
		}
		if !reflect.DeepEqual(fields, tc.want) {
			t.Errorf("SplitQuery(%q) = %q, want %q", tc.command, fields, tc.want)
		}
	}
}

func TestSplitQueryUnterminatedQuote(t *testing.T) {
	// F1.4: an open quote at the end of the command is the reason
	// "unterminated quote" and no fields — whatever the quote character.
	for _, command := range []string{
		`git grep -e "abc`,
		`git grep -e 'abc`,
		`git grep "abc'def`,
		`git grep -e "abc" "def`,
	} {
		fields, reason := SplitQuery(command)
		if reason != "unterminated quote" {
			t.Errorf("SplitQuery(%q) reason = %q, want %q", command, reason, "unterminated quote")
		}
		if fields != nil {
			t.Errorf("SplitQuery(%q) fields = %q, want none with the reason", command, fields)
		}
	}
}

func TestSplitQueryUnquotedMatchesFields(t *testing.T) {
	// F1.5: an unquoted command splits exactly as strings.Fields split it —
	// the same fields, in the same order, with no reason.
	for _, command := range []string{
		"git grep -l installer",
		"git grep   -n    installer",
		"git grep installer -- internal/ cmd/",
		"git ls-files -c --cached",
		"\tgit\tgrep\tfoo\t",
		"git grep  ",
		"",
		// Review F1: Unicode spaces separate as in strings.Fields.
		"git grep foo\u00a0internal/",
		"git grep foo\u2003internal/",
		"git grep foo\u3000internal/",
		"git grep foo\u0085internal/",
	} {
		want := strings.Fields(command)
		got, reason := SplitQuery(command)
		if reason != "" {
			t.Errorf("SplitQuery(%q) reason = %q, want none", command, reason)
		}
		if len(got) != len(want) {
			t.Errorf("SplitQuery(%q) = %q, want the strings.Fields result %q", command, got, want)
			continue
		}
		for i := range want {
			if got[i] != want[i] {
				t.Errorf("SplitQuery(%q) = %q, want the strings.Fields result %q", command, got, want)
				break
			}
		}
	}
}

func TestSplitQueryEmptyQuotesStayOneField(t *testing.T) {
	// Boundary: an empty pair of quotes is one empty argument, and trailing
	// whitespace never adds a field.
	for _, tc := range []struct {
		command string
		want    []string
	}{
		{command: `git grep -e "" -- .`, want: []string{"git", "grep", "-e", "", "--", "."}},
		{command: "git grep -e \"\" \t ", want: []string{"git", "grep", "-e", ""}},
		{command: `git grep ''`, want: []string{"git", "grep", ""}},
	} {
		got, reason := SplitQuery(tc.command)
		if reason != "" {
			t.Errorf("SplitQuery(%q) reason = %q, want none", tc.command, reason)
			continue
		}
		if !reflect.DeepEqual(got, tc.want) {
			t.Errorf("SplitQuery(%q) = %q, want %q", tc.command, got, tc.want)
		}
	}
}

func TestSplitQueryQuoteJoinsAdjacentText(t *testing.T) {
	// A quote need not stand alone: it joins the text around it into the one
	// field (-e"a b" is -ea b).
	for _, tc := range []struct {
		command string
		want    []string
	}{
		{command: `git grep -e"a b"`, want: []string{"git", "grep", "-ea b"}},
		{command: `a'b'c`, want: []string{"abc"}},
		{command: `git "grep" foo`, want: []string{"git", "grep", "foo"}},
	} {
		got, reason := SplitQuery(tc.command)
		if reason != "" {
			t.Errorf("SplitQuery(%q) reason = %q, want none", tc.command, reason)
			continue
		}
		if !reflect.DeepEqual(got, tc.want) {
			t.Errorf("SplitQuery(%q) = %q, want %q", tc.command, got, tc.want)
		}
	}
}

func TestSplitQueryHostileBytesStayLiteral(t *testing.T) {
	// Hostile class: brief text is worker-written and no shell is ever
	// invoked — $, backticks and globs inside quotes are content the splitter
	// copies, never something it interprets.
	command := "git grep -e '$(whoami) `whoami` $HOME *'"
	got, reason := SplitQuery(command)
	if reason != "" {
		t.Fatalf("SplitQuery(%q) reason = %q, want none", command, reason)
	}
	want := []string{"git", "grep", "-e", "$(whoami) `whoami` $HOME *"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("SplitQuery(%q) = %q, want %q", command, got, want)
	}
}

func TestParseScopeQueryQuotedPatternAccepted(t *testing.T) {
	// The parser admits the quoted query and keeps the command as written.
	scope := Parse(`Scope query: git grep -n -e "pattern with space" -- internal/`)
	if len(scope.Malformed) != 0 {
		t.Fatalf("Parse malformed = %#v, want none", scope.Malformed)
	}
	if len(scope.Queries) != 1 || scope.Queries[0].Command != `git grep -n -e "pattern with space" -- internal/` {
		t.Errorf("Parse queries = %#v, want the one query as written", scope.Queries)
	}
}

func TestParseScopeQueryUnterminatedQuoteIsMalformed(t *testing.T) {
	// F1.4 at the parser: the unterminated quote is the malformed reason and
	// the query never enters the run list.
	scope := Parse(`Scope query: git grep -e "pattern with space`)
	if len(scope.Queries) != 0 {
		t.Errorf("Parse queries = %#v, want none", scope.Queries)
	}
	if len(scope.Malformed) != 1 || scope.Malformed[0].Kind != KindScopeQuery || scope.Malformed[0].Reason != "unterminated quote" {
		t.Errorf("Parse malformed = %#v, want one Scope query finding %q", scope.Malformed, "unterminated quote")
	}
}

func TestParseScopeQueryShellSyntaxInsideQuotesStillRefused(t *testing.T) {
	// Decision 2: the shell-syntax check still scans the raw command, so a ;
	// inside a quoted pattern is refused even though the splitter keeps it.
	scope := Parse(`Scope query: git grep -e "a;b"`)
	if len(scope.Queries) != 0 {
		t.Errorf("Parse queries = %#v, want none", scope.Queries)
	}
	if len(scope.Malformed) != 1 || scope.Malformed[0].Reason != "shell syntax is not allowed (;)" {
		t.Errorf("Parse malformed = %#v, want the shell-syntax refusal", scope.Malformed)
	}
}

func TestParseScopeQueryShellSyntaxBeforeUnterminatedQuote(t *testing.T) {
	// Review F2: the raw shell-syntax scan runs before the split, so an
	// unterminated quote holding ; is named as shell syntax, as before.
	for _, tc := range []struct{ query, token string }{
		{`git grep -e "abc;`, ";"},
		{`git grep -e 'abc;`, ";"},
		{`git grep -e "abc && x`, "&&"},
	} {
		scope := Parse("Scope query: " + tc.query)
		want := "shell syntax is not allowed (" + tc.token + ")"
		if len(scope.Queries) != 0 || len(scope.Malformed) != 1 || scope.Malformed[0].Reason != want {
			t.Errorf("Parse(%q) queries=%#v malformed=%#v, want one finding %q", tc.query, scope.Queries, scope.Malformed, want)
		}
	}
}
