package reportscan

import (
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func behaviorCitation(path string, line int, text string) BehaviorChangeCitation {
	return BehaviorChangeCitation{Path: path, OldLine: line, Line: text}
}

// TestBehaviorChangeCitations covers the explicit disclosure grammar of the
// ## Behavior changes section: exact literal pairs, same file different line,
// spaces in names, CRLF, malformed references, duplicates, section opening and
// closing bounds, fences, indentation, quotes, comments and no-change markers.
func TestBehaviorChangeCitations(t *testing.T) {
	tests := []struct {
		name      string
		text      string
		found     bool
		citations []BehaviorChangeCitation
		truncated bool
	}{
		{
			name:  "cited old line and same file different line",
			text:  "## Behavior changes\n\n- `internal/a.go:12`: first change\n- `internal/a.go:34`: second change\n",
			found: true,
			citations: []BehaviorChangeCitation{
				behaviorCitation("internal/a.go", 12, "- `internal/a.go:12`: first change"),
				behaviorCitation("internal/a.go", 34, "- `internal/a.go:34`: second change"),
			},
		},
		{
			name:  "names with spaces and final colon",
			text:  "## Behavior changes\n- `dir/my file.go:7`: changed\n- `dir/a: b/c.go:9`: changed\n",
			found: true,
			citations: []BehaviorChangeCitation{
				behaviorCitation("dir/my file.go", 7, "- `dir/my file.go:7`: changed"),
				behaviorCitation("dir/a: b/c.go", 9, "- `dir/a: b/c.go:9`: changed"),
			},
		},
		{
			name:  "CRLF line endings",
			text:  "## Behavior changes\r\n\r\n- `a.go:3`: crlf\r\n",
			found: true,
			citations: []BehaviorChangeCitation{
				behaviorCitation("a.go", 3, "- `a.go:3`: crlf"),
			},
		},
		{
			name: "malformed references",
			text: strings.Join([]string{
				"## Behavior changes",
				"- `/etc/passwd:1`: absolute",
				"- `../x.go:1`: traversal",
				"- `a/../b.go:1`: traversal",
				"- `a\\b.go:1`: backslash",
				"- `C:/x.go:1`: drive absolute",
				"- `a//b.go:1`: empty component",
				"- `a/:1`: trailing slash",
				"- `a.go:0`: zero",
				"- `a.go:01`: leading zero",
				"- `a.go:-1`: negative",
				"- `a.go:x`: not a number",
				"- `a.go:999999999999999999999999`: overflow",
				"- `:1`: empty path",
				"- `a.go`: no line",
				"- `a.go:1`:",
				"- `a.go:1`:   ",
				"- a.go:1: no backticks",
				"- `a.go:1` no colon: description",
				"- `a.go:1: description without close",
				"    - `a.go:2`: indented code",
				"* `a.go:3`: star bullet",
				"> - `a.go:4`: quoted example",
			}, "\n") + "\n",
			found: true,
		},
		{
			name:  "duplicate entry keeps the first",
			text:  "## Behavior changes\n- `a.go:1`: first\n- `a.go:1`: again\n- `a.go:2`: other\n",
			found: true,
			citations: []BehaviorChangeCitation{
				behaviorCitation("a.go", 1, "- `a.go:1`: first"),
				behaviorCitation("a.go", 2, "- `a.go:2`: other"),
			},
		},
		{
			name:  "opening and closing bounds",
			text:  "   ## Behavior changes ###\n- `a.go:1`: three-space heading\n### Note\n- `a.go:2`: deeper heading keeps the section\n# Top\n- `a.go:3`: level one ends\n",
			found: true,
			citations: []BehaviorChangeCitation{
				behaviorCitation("a.go", 1, "- `a.go:1`: three-space heading"),
				behaviorCitation("a.go", 2, "- `a.go:2`: deeper heading keeps the section"),
			},
		},
		{
			name:  "four-space heading does not open",
			text:  "    ## Behavior changes\n- `a.go:1`: no section\n",
			found: false,
		},
		{
			name:  "level-one heading does not open",
			text:  "# Behavior changes\n- `a.go:1`: no section\n",
			found: false,
		},
		{
			name:  "case-insensitive title and closing hashes",
			text:  "## BEHAVIOR CHANGES ##\n- `a.go:1`: x\n",
			found: true,
			citations: []BehaviorChangeCitation{
				behaviorCitation("a.go", 1, "- `a.go:1`: x"),
			},
		},
		{
			name:  "fenced code",
			text:  "## Behavior changes\n```\n- `a.go:2`: fenced\n```\n~~~\n- `a.go:3`: tilde fenced\n~~~\n- `a.go:1`: after\n",
			found: true,
			citations: []BehaviorChangeCitation{
				behaviorCitation("a.go", 1, "- `a.go:1`: after"),
			},
		},
		{
			name:  "shorter fence does not close a longer fence",
			text:  "## Behavior changes\n````\n- `a.go:1`: inside\n```\n- `a.go:2`: still inside\n````\n- `a.go:3`: after\n",
			found: true,
			citations: []BehaviorChangeCitation{
				behaviorCitation("a.go", 3, "- `a.go:3`: after"),
			},
		},
		{
			name:  "indentation",
			text:  "## Behavior changes\n    - `a.go:1`: four spaces\n   - `a.go:2`: three spaces\n\t- `a.go:3`: tab\n",
			found: true,
			citations: []BehaviorChangeCitation{
				behaviorCitation("a.go", 2, "- `a.go:2`: three spaces"),
			},
		},
		{
			name:  "quoted examples do not count or end the section",
			text:  "## Behavior changes\n> - `a.go:1`: quoted\n> ## Other\n- `a.go:2`: real\n",
			found: true,
			citations: []BehaviorChangeCitation{
				behaviorCitation("a.go", 2, "- `a.go:2`: real"),
			},
		},
		{
			name:  "comments",
			text:  "## Behavior changes\n<!--\n- `a.go:1`: hidden\n## Other\n-->\n- `a.go:2`: visible\n<!-- note --> - `a.go:3`: not an entry\n- `a.go:4`: visible <!-- trailing -->\n",
			found: true,
			citations: []BehaviorChangeCitation{
				behaviorCitation("a.go", 2, "- `a.go:2`: visible"),
				behaviorCitation("a.go", 4, "- `a.go:4`: visible <!-- trailing -->"),
			},
		},
		{
			name:  "successive comment transitions",
			text:  "## Behavior changes\n<!-- one\n--> <!-- two\n- `a.go:1`: hidden\n-->\n<!-- --> <!--\n- `a.go:2`: hidden\n-->\n- `a.go:3`: visible\n",
			found: true,
			citations: []BehaviorChangeCitation{
				behaviorCitation("a.go", 3, "- `a.go:3`: visible"),
			},
		},
		{
			name:  "hidden heading marker does not open",
			text:  "<!--\n## Behavior changes\n-->\n- `a.go:1`: no section\n",
			found: false,
		},
		{
			name:  "commented heading does not close",
			text:  "## Behavior changes\n<!--\n## Other\n-->\n- `a.go:1`: still in section\n",
			found: true,
			citations: []BehaviorChangeCitation{
				behaviorCitation("a.go", 1, "- `a.go:1`: still in section"),
			},
		},
		{
			name:  "missing section",
			text:  "# Report\n- `a.go:1`: x\n",
			found: false,
		},
		{
			name:  "empty section",
			text:  "## Behavior changes\n\n## Next\n",
			found: true,
		},
		{
			name:  "no-change marker",
			text:  "## Behavior changes\n\n- n/a\n\nn/a\n",
			found: true,
		},
		{
			name:  "Files changed does not count",
			text:  "## Behavior changes\n- `a.go:1`: real\n## Files changed\n- `b.go:2`: not a citation\n",
			found: true,
			citations: []BehaviorChangeCitation{
				behaviorCitation("a.go", 1, "- `a.go:1`: real"),
			},
		},
		{
			name:  "explicit path before the section does not count",
			text:  "## Findings\n- `z.go:5`: finding\n## Behavior changes\n- `a.go:1`: real\n",
			found: true,
			citations: []BehaviorChangeCitation{
				behaviorCitation("a.go", 1, "- `a.go:1`: real"),
			},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := BehaviorChangeCitations(tc.text)
			if got.Found != tc.found {
				t.Fatalf("Found = %v, want %v", got.Found, tc.found)
			}
			want := tc.citations
			if want == nil {
				want = []BehaviorChangeCitation{}
			}
			if !reflect.DeepEqual(got.Citations, want) {
				t.Fatalf("Citations = %#v, want %#v", got.Citations, want)
			}
			if got.Truncated != tc.truncated {
				t.Fatalf("Truncated = %v, want %v", got.Truncated, tc.truncated)
			}
		})
	}
}

// TestBehaviorChangeCitationsBound pins the 128/129 boundary: at most 128
// attempted bullet entries are inspected, and a later attempt reports
// truncation instead of a silently missing citation.
func TestBehaviorChangeCitationsBound(t *testing.T) {
	entries := func(n int) string {
		var b strings.Builder
		b.WriteString("## Behavior changes\n\n")
		for i := 1; i <= n; i++ {
			fmt.Fprintf(&b, "- `file.go:%d`: change %d\n", i, i)
		}
		return b.String()
	}
	for _, tc := range []struct {
		n         int
		wantLen   int
		truncated bool
	}{
		{n: 127, wantLen: 127},
		{n: 128, wantLen: 128},
		{n: 129, wantLen: 128, truncated: true},
		{n: 130, wantLen: 128, truncated: true},
	} {
		t.Run(fmt.Sprintf("%d entries", tc.n), func(t *testing.T) {
			got := BehaviorChangeCitations(entries(tc.n))
			if len(got.Citations) != tc.wantLen {
				t.Fatalf("len(Citations) = %d, want %d", len(got.Citations), tc.wantLen)
			}
			if got.Truncated != tc.truncated {
				t.Fatalf("Truncated = %v, want %v", got.Truncated, tc.truncated)
			}
			if tc.wantLen > 0 {
				last := got.Citations[tc.wantLen-1]
				if last.Path != "file.go" || last.OldLine != tc.wantLen {
					t.Fatalf("last citation = %+v", last)
				}
			}
		})
	}

	// The bound counts attempted bullet entries, not only accepted citations:
	// 128 malformed attempts exhaust it before the valid entry is read.
	malformed := "## Behavior changes\n" + strings.Repeat("- not a citation\n", 128) + "- `a.go:1`: later\n"
	got := BehaviorChangeCitations(malformed)
	if !got.Truncated || len(got.Citations) != 0 {
		t.Fatalf("got %+v, want truncation and no citations", got)
	}
}

// checkBehaviorCitations asserts the whole result of one report text.
func checkBehaviorCitations(t *testing.T, text string, found bool, citations []BehaviorChangeCitation, truncated bool) {
	t.Helper()
	got := BehaviorChangeCitations(text)
	if got.Found != found {
		t.Fatalf("Found = %v, want %v", got.Found, found)
	}
	want := citations
	if want == nil {
		want = []BehaviorChangeCitation{}
	}
	if !reflect.DeepEqual(got.Citations, want) {
		t.Fatalf("Citations = %#v, want %#v", got.Citations, want)
	}
	if got.Truncated != truncated {
		t.Fatalf("Truncated = %v, want %v", got.Truncated, truncated)
	}
}

// TestBehaviorChangeCitationsCommentVisibility covers the hidden-comment class
// variants: comment-only descriptions never disclose, inline code spans keep a
// comment marker literal, a marker in a literal path is preserved, and an
// unmatched delimiter leaves a real comment in force.
func TestBehaviorChangeCitationsCommentVisibility(t *testing.T) {
	t.Run("F1.1", func(t *testing.T) {
		// A closed and an open comment give no visible description; the open
		// one still hides later lines until it closes.
		text := "## Behavior changes\n" +
			"- `a.go:1`: <!-- hidden -->\n" +
			"- `a.go:2`: <!-- open\n" +
			"-->\n" +
			"- `a.go:3`: visible\n"
		checkBehaviorCitations(t, text, true, []BehaviorChangeCitation{
			behaviorCitation("a.go", 3, "- `a.go:3`: visible"),
		}, false)
	})

	t.Run("F1.2", func(t *testing.T) {
		// Complete code spans, including a multi-backtick delimiter, keep the
		// opener literal so later citations and the section boundary stay
		// visible.
		text := "## Behavior changes\n" +
			"- `a.go:1`: example `<!--` stays literal\n" +
			"- `a.go:2`: multi ``x <!-- y`` stays literal\n" +
			"## Next `<!--`\n" +
			"- `b.go:3`: outside the section\n"
		checkBehaviorCitations(t, text, true, []BehaviorChangeCitation{
			behaviorCitation("a.go", 1, "- `a.go:1`: example `<!--` stays literal"),
			behaviorCitation("a.go", 2, "- `a.go:2`: multi ``x <!-- y`` stays literal"),
		}, false)
	})

	t.Run("F1.3", func(t *testing.T) {
		// A marker inside the path's code span is literal and keeps the exact
		// path; a trailing comment preserves the visible disclosure and its
		// original source line.
		text := "## Behavior changes\n" +
			"- `dir/a.go<!--x:1`: marker in path\n" +
			"- `b.go:2`: visible <!-- trailing -->\n"
		checkBehaviorCitations(t, text, true, []BehaviorChangeCitation{
			behaviorCitation("dir/a.go<!--x", 1, "- `dir/a.go<!--x:1`: marker in path"),
			behaviorCitation("b.go", 2, "- `b.go:2`: visible <!-- trailing -->"),
		}, false)
	})

	t.Run("F1.4", func(t *testing.T) {
		// An unmatched backtick run is literal and does not suppress the real
		// comment after it; transitions, fences outside comments and the final
		// visible line keep working.
		text := "## Behavior changes\n" +
			"- `a.go:1`: unmatched ` <!-- open\n" +
			"- `a.go:2`: hidden\n" +
			"--> <!-- again\n" +
			"- `a.go:3`: hidden\n" +
			"-->\n" +
			"```\n" +
			"- `a.go:4`: fenced <!-- no comment\n" +
			"```\n" +
			"- `a.go:5`: visible\n"
		checkBehaviorCitations(t, text, true, []BehaviorChangeCitation{
			behaviorCitation("a.go", 1, "- `a.go:1`: unmatched ` <!-- open"),
			behaviorCitation("a.go", 5, "- `a.go:5`: visible"),
		}, false)
	})
}

func TestBehaviorChangeCitationsDoNotJoinAcrossComments(t *testing.T) {
	text := "## Behavior changes\n" +
		"- <!-- split marker and reference --> `a.go:1`: description\n" +
		"- `a.go:2`<!-- split reference and colon -->: description\n" +
		"- `a.go:3`: <!-- before visible description --> description\n"
	checkBehaviorCitations(t, text, true, []BehaviorChangeCitation{
		behaviorCitation("a.go", 3, "- `a.go:3`: <!-- before visible description --> description"),
	}, false)
}

// TestBehaviorChangeCitationsAttemptInventory pins the attempted-entry
// inventory: every visible Markdown bullet marker consumes an attempt, while
// only a dash supplies a citation.
func TestBehaviorChangeCitationsAttemptInventory(t *testing.T) {
	section := func(entries ...string) string {
		return "## Behavior changes\n" + strings.Join(entries, "\n") + "\n"
	}
	repeated := func(line string, n int) []string {
		entries := make([]string, n)
		for i := range entries {
			entries[i] = fmt.Sprintf(line, i)
		}
		return entries
	}
	const valid = "- `a.go:1`: later"

	t.Run("F2.1", func(t *testing.T) {
		// 128 malformed star/plus attempts exhaust the inventory, so the
		// following valid-looking dash is not read.
		mixed := append(repeated("* malformed star %d", 64), repeated("+ malformed plus %d", 64)...)
		checkBehaviorCitations(t, section(append(mixed, valid)...), true, nil, true)

		// Control: as the 128th attempt the dash is still read.
		checkBehaviorCitations(t, section(append(mixed[:127], valid)...), true, []BehaviorChangeCitation{
			behaviorCitation("a.go", 1, valid),
		}, false)
	})

	t.Run("F2.2", func(t *testing.T) {
		// The exact boundary holds for alternate markers alone.
		checkBehaviorCitations(t, section(repeated("* malformed %d", 128)...), true, nil, false)
		checkBehaviorCitations(t, section(repeated("* malformed %d", 129)...), true, nil, true)

		// Mixed list entries share the inventory, and a citation-shaped star
		// or plus entry is an attempt, never a citation.
		mixed := repeated("* star %d", 42)
		mixed = append(mixed, repeated("+ plus %d", 42)...)
		mixed = append(mixed, repeated("- dash %d", 42)...)
		mixed = append(mixed[:126], "* `b.go:2`: star shape", "+ `c.go:3`: plus shape")
		checkBehaviorCitations(t, section(append(mixed, valid)...), true, nil, true)
		checkBehaviorCitations(t, section("* `b.go:2`: star shape", "+ `c.go:3`: plus shape"), true, nil, false)
	})
}

// TestBehaviorChangeCitationsLiteral proves the reference stays literal: a
// path is never opened and a description is never executed.
func TestBehaviorChangeCitationsLiteral(t *testing.T) {
	target := filepath.Join(t.TempDir(), "pwned")
	text := "## Behavior changes\n- `a.go:1`: $(touch " + target + ")\n"
	got := BehaviorChangeCitations(text)
	if len(got.Citations) != 1 || got.Citations[0].Path != "a.go" || got.Citations[0].OldLine != 1 {
		t.Fatalf("Citations = %#v", got.Citations)
	}
	if _, err := os.Stat(target); !os.IsNotExist(err) {
		t.Fatalf("the description ran: stat %s = %v", target, err)
	}
}
