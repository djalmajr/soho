package reportscan

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

const (
	commentReviewHeader = "findings: 1 (p0 0, p1 1, p2 0, p3 0) | verdict: fail\n"
	commentLastLine     = "\n<!-- soho:report-complete -->\n"
	// commentRest is what a report says after the opening under test: one
	// finding, one citation, one partial item, one Ruled out item and one
	// entry for each section reader, with a fence and a Follow-ups section
	// whose items never count.
	commentRest = "\n### [F1] [origin: impl] [class: seen] `seen.go:1`\n- [partial] blocked-by-scope: seen.go:1 — add\n\n" +
		"```\n- [partial] fenced\n```\n\n## Changed values\n- `seen` → `x`\n\n## Mutations\n- Mutation reference: `seen.go:2`\n\n" +
		"## Behavior changes\n- `seen.go:3`: changed\n\n## Class variant evidence\n- F1.1: `TestSeen`\n\n" +
		"## Follow-ups\n- [partial] later\n\n## Ruled out\n- one\n"
)

// commentReading is what the readers get from commentRest.
type commentReading struct {
	findings, variants              []int
	citations, old, evidence, moved []string
	partial, ruledOut               int
}

func readComments(text string) commentReading {
	var got commentReading
	for _, line := range FindingLines(text) {
		got.findings = append(got.findings, line.Number)
	}
	for _, c := range Citations(text) {
		got.citations = append(got.citations, c.Raw)
	}
	got.old = ChangedValues(text).Old
	for _, ref := range EvidenceReferences(text).References {
		got.evidence = append(got.evidence, ref.Path+":"+strconv.Itoa(ref.Line))
	}
	for _, c := range BehaviorChangeCitations(text).Citations {
		got.moved = append(got.moved, c.Path+":"+strconv.Itoa(c.OldLine))
	}
	for _, entry := range ClassVariantEvidence(text).Entries {
		got.variants = append(got.variants, entry.ID.Variant)
	}
	got.partial, got.ruledOut = PartialCount(text), RuledOutCount(text)
	return got
}

// TestCommentRule holds the one comment rule in every reader at the same time:
// an opening that is only text hides nothing of what follows it, and a real
// comment hides all of its own text and nothing else. Every case ends with the
// completion marker, which must close nothing above it, and runs with LF and
// CRLF line ends.
func TestCommentRule(t *testing.T) {
	want := fmt.Sprintf("%+v", commentReading{
		findings: []int{1}, variants: []int{1}, partial: 1, ruledOut: 1,
		citations: []string{"seen.go:1", "seen.go:3"},
		old:       []string{"seen"}, evidence: []string{"seen.go:2"}, moved: []string{"seen.go:3"},
	})
	hidden := "### [F2] [origin: impl] [class: hidden] `hidden.go:1`\n"
	for _, tt := range []struct{ name, before, after string }{
		{"F1.1 opening in single backticks", "The reader takes `<!--` as an opening.\n", ""},
		{"F1.1 opening in double backticks", "The reader takes `` <!-- ` `` as an opening.\n", ""},
		{"F1.1 quoted opening and a later close", "It takes `<!--` or ``<!-- ` `` as an opening.\n", "An arrow a --> b.\n"},
		{"F1.1 opening in prose", "The reader takes <!-- as an opening.\n", ""},
		{"F1.2 opening at the start of a line", "<!-- never closed\n", ""},
		{"F1.2 opening inside a fence", "```\n<!-- fenced\n```\n", ""},
		{"F1.2 opening in indented code", "    <!-- indented\n", ""},
		{"F1.3 code span that never closes", "An open ` tick and <!-- after it.\n", ""},
		{"F1.3 comment after an unpaired tick", "An open ` tick, then <!-- a comment\n\n" + hidden + "\n-->\n", ""},
		{"F1.3 close in backticks inside a comment", "<!-- a comment ends at `-->` here.\n", ""},
		{"F1.4 empty line", "<!--\n\n" + hidden + "\n-->\n", ""},
		{"F1.4 fence", "<!--\n```\n" + hidden + "-->\n", ""},
		{"F1.4 heading", "<!--\n## Ruled out\n- hidden\n" + hidden + "-->\n", ""},
		{"F1.4 opens again on the closing line", "<!-- one\n--> <!-- two\n\n" + hidden + "-->\n", ""},
		{"opening before a later comment", "<!-- never closed\n\n<!--\n\n" + hidden + "-->\n", ""},
		{"close without an opening", "An arrow a --> b.\n", ""},
		{"abrupt markers", "<!--> <!---> <!-- -->\n", ""},
	} {
		for end, eol := range map[string]string{"LF": "\n", "F1.5 CRLF": "\r\n"} {
			t.Run(tt.name+"/"+end, func(t *testing.T) {
				text := strings.ReplaceAll(commentReviewHeader+"\n"+tt.before+commentRest+tt.after+commentLastLine, "\n", eol)
				if got := fmt.Sprintf("%+v", readComments(text)); got != want {
					t.Errorf("text %q\n got %s\nwant %s", tt.before, got, want)
				}
				if ReviewHeader(text) == nil {
					t.Error("the review header was lost")
				}
			})
		}
	}
}

// TestCommentBeforeTheHeader pins the one reader with a rule of its own: an
// opening before the header starts a comment, so a report that never closes it
// has no header, and a marker that repeats the opening keeps the header.
func TestCommentBeforeTheHeader(t *testing.T) {
	if got := ReviewHeader("<!-- mark\n\n" + commentReviewHeader + commentLastLine); got != nil {
		t.Errorf("a header inside an open comment was read: %+v", got)
	}
	if got := ReviewHeader("<!-- mark <!-- again -->\n\n" + commentReviewHeader); got == nil {
		t.Error("the header after a closed comment was lost")
	}
}

// TestMaskedLines pins what the readers outside the package get: one entry per
// line, empty for a fence, with only the comment masked.
func TestMaskedLines(t *testing.T) {
	text := "a <!-- b --> c\r\n```\nfenced\n```\n<!--\n\nx --> `<!--` y\n## Ruled out\n"
	want := []string{"a " + strings.Repeat("\x00", 10) + " c", "", "", "", "\x00\x00\x00\x00", "", strings.Repeat("\x00", 5) + " `<!--` y", "## Ruled out", ""}
	if got := MaskedLines(text); !slices.Equal(got, want) {
		t.Errorf("MaskedLines = %q\nwant %q", got, want)
	}
}

// TestCommentRuleIsLinear compares two sizes instead of a clock limit: with
// eight times the openings that never close, a linear reader takes about eight
// times as long and a quadratic one 64 times. The best of several runs counts,
// so that a busy machine does not decide.
func TestCommentRuleIsLinear(t *testing.T) {
	const small, factor, most = 1000, 8, 24
	for name, unit := range map[string]string{"one line": "a <!-- ", "a line each": "a <!--\n", "after code": "`` <!-- ` "} {
		t.Run(name, func(t *testing.T) {
			best := func(n int) time.Duration {
				text := strings.Repeat(unit, n)
				least := time.Duration(1<<63 - 1)
				for range 7 {
					// The Windows clock advances in steps of up to 16 ms, so a
					// quick read is repeated until the time is measurable.
					started, passes := time.Now(), 0
					total := time.Duration(0)
					for total < 40*time.Millisecond {
						MaskedLines(text)
						passes++
						total = time.Since(started)
					}
					least = min(least, total/time.Duration(passes))
				}
				return max(least, 1)
			}
			// One more try when the first ratio is high.
			ratio := best(small*factor) / best(small)
			if ratio > most {
				ratio = min(ratio, best(small*factor)/best(small))
			}
			if ratio > most {
				t.Errorf("%d times the openings took %d times as long, want at most %d", factor, ratio, most)
			}
		})
	}
}
