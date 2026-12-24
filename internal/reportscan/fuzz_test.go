package reportscan

// SOH-834: fuzz and property tests for the readers of report text.
//
// Each Fuzz target takes raw bytes. It asserts no panic, the same answer
// twice, a bound on the size of the answer, that the same text inside a fence
// (and inside an HTML comment, for the readers that promise it) yields
// nothing, and that a fixed valid declaration placed before the bytes is read
// with its exact value.
//
// Each TestRapid test generates a report: valid declarations with known
// values, among prose, fences and comments that hold decoys. The expected
// value is what the generator wrote. No oracle calls the reader under test,
// or one of its regular expressions, to compute it.

import (
	"fmt"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	"pgregory.net/rapid"
)

// fuzzInputMaxBytes is the [boundary] bound the other fuzz targets hold: an
// input over 64 KiB is skipped, never parsed.
const fuzzInputMaxBytes = 64 * 1024

// addReportSeeds seeds every target with the same generic reports, so that a
// form one reader knows also reaches the others.
func addReportSeeds(f *testing.F) {
	f.Helper()
	for _, seed := range []string{
		"",
		"- [done] shipped\n- [partial] one left\n- [env] no runner here\n| a | [skipped] |\n",
		"findings: 1 (p0 0, p1 1, p2 0, p3 0) | verdict: fail\nvalidation: PASS\n\n### [F1] [origin: impl] [class: lost-write]\n",
		"## Test layers\n- unit: PASS\n  - 3 of 3\n- e2e: NOT RUN: no browser\n1. lint: PASS\n",
		"- [partial] blocked-by-scope: `docs/a b.md:12` — add a line\nblocked-by-scope: none\n",
		"## Changed values\n- `116` → `117`\n- removed `old-id`, `old-name`\n\n## Sweep\n- docs/a.md:3 stays on purpose\n",
		"## Tests and checks\n- Test reference: `a/b_test.go:12` → `TestExample/one case`\n## Mutations\n- Mutation reference: `a/b.go:7`\n",
		"See `a/b.go:12` and ``c/d.go:3-9``, not `localhost:80`.\r\n",
		"## Review responses\n- F1: fixed\n- **F2** — declined (kept on purpose)\n- F3 done\n",
		"```\n- [done] fenced\n~~~\n```\n~~~~\n<!-- opens in a fence\n~~~\n~~~~\n",
		"<!-- a\n--> <!-- b\n- [done] hidden\n-->\n## Ruled out\n- nothing\n",
		"caf\xff `a\xff.go:1`\n",
	} {
		f.Add(seed)
	}
}

// fuzzReader runs the checks that every raw target shares. read returns the
// answer of the reader and how many entries it holds. heading opens the
// section that the reader needs, or is empty. hidesComments says that the
// reader promises to ignore HTML comments.
func fuzzReader[T any](t *testing.T, data, heading string, hidesComments bool, most int, read func(string) (T, int)) {
	t.Helper()
	got, size := read(data)
	if again, _ := read(data); !reflect.DeepEqual(got, again) {
		t.Fatalf("two reads differ: %+v and %+v", got, again)
	}
	if size > most {
		t.Errorf("%d entries, over the bound of %d", size, most)
	}
	for _, fence := range []string{"```", "~~~"} {
		if strings.Contains(data, fence[:1]) {
			continue // a line of data could close the fence
		}
		if got, size := read(heading + fence + "\n" + data + "\n" + fence + "\n"); size != 0 {
			t.Errorf("text inside a %s fence was read: %+v", fence, got)
		}
	}
	// With a marker inside, the wrapped text is not one comment.
	if hidesComments && !strings.Contains(data, "-->") && !strings.Contains(data, "<!--") {
		if got, size := read(heading + "<!--\n" + data + "\n-->\n"); size != 0 {
			t.Errorf("text inside a comment was read: %+v", got)
		}
	}
}

func skipOverBound(t *testing.T, data string) {
	t.Helper()
	if len(data) > fuzzInputMaxBytes {
		t.Skipf("input of %d bytes over the 64 KiB fuzz bound", len(data))
	}
}

func lineCount(data string) int { return strings.Count(data, "\n") + 1 }

func FuzzItems(f *testing.F) {
	addReportSeeds(f)
	f.Fuzz(func(t *testing.T, data string) {
		skipOverBound(t, data)
		// A line can state partial, env and decision at the same time.
		fuzzReader(t, data, "", false, 3*lineCount(data), func(text string) ([]Item, int) {
			items := Items(text)
			return items, len(items)
		})
		got := Items("- [done] shipped\n" + data)
		if want := (Item{Line: 1, Mark: "done", Text: "- [done] shipped"}); len(got) == 0 || got[0] != want {
			t.Errorf("Items = %+v, want %+v first", got, want)
		}
	})
}

func FuzzPartialAndEnvCount(f *testing.F) {
	addReportSeeds(f)
	f.Fuzz(func(t *testing.T, data string) {
		skipOverBound(t, data)
		for name, count := range map[string]func(string) int{"PartialCount": PartialCount, "EnvCount": EnvCount} {
			fuzzReader(t, data, "", false, lineCount(data), func(text string) (int, int) {
				n := count(text)
				return n, n
			})
			most := 2 + lineCount(data)
			if got := count("- [partial] one left\n- [env] no runner\n" + data); got < 1 || got > most {
				t.Errorf("%s = %d after one valid item, want 1 to %d", name, got, most)
			}
		}
	})
}

func FuzzReviewHeader(f *testing.F) {
	addReportSeeds(f)
	f.Fuzz(func(t *testing.T, data string) {
		skipOverBound(t, data)
		fuzzReader(t, data, "", true, 1, func(text string) (*ReviewHeaderResult, int) {
			header := ReviewHeader(text)
			if header == nil {
				return nil, 0
			}
			return header, 1
		})
		// Nothing after the first line can change the header.
		got := ReviewHeader("findings: 10 (p0 1, p1 2, p2 3, p3 4) | verdict: fail\n" + data)
		want := ReviewHeaderResult{Findings: 10, Severity: map[string]float64{"P0": 1, "P1": 2, "P2": 3, "P3": 4}, Verdict: "fail"}
		if got == nil || !reflect.DeepEqual(*got, want) {
			t.Errorf("ReviewHeader = %+v, want %+v", got, want)
		}
	})
}

func FuzzTestLayers(f *testing.F) {
	addReportSeeds(f)
	f.Fuzz(func(t *testing.T, data string) {
		skipOverBound(t, data)
		fuzzReader(t, data, "## Test layers\n", false, lineCount(data), func(text string) (TestLayersResult, int) {
			got := TestLayers(text)
			return got, got.Pass + got.Fail + got.NotRun + got.Blocked + got.CIOnly + got.NA + got.Unmarked
		})
		got := TestLayers("## Test layers\n- unit: PASS\n- e2e: FAIL: it broke\n" + data)
		want := LayerResult{Name: "e2e", Result: "FAIL"}
		if !got.Found || got.Pass < 1 || got.Fail < 1 || len(got.NonPass) == 0 || got.NonPass[0] != want {
			t.Errorf("TestLayers = %+v, want one PASS and %+v first", got, want)
		}
	})
}

func FuzzBlockedByScopeFiles(f *testing.F) {
	addReportSeeds(f)
	f.Fuzz(func(t *testing.T, data string) {
		skipOverBound(t, data)
		fuzzReader(t, data, "", false, lineCount(data), func(text string) ([]string, int) {
			files := BlockedByScopeFiles(text)
			return files, len(files)
		})
		for _, file := range BlockedByScopeFiles(data) {
			if strings.TrimSpace(file) == "" || !strings.Contains(data, file) {
				t.Errorf("file %q is blank or not in the report", file)
			}
		}
		got := BlockedByScopeFiles("- [partial] blocked-by-scope: docs/a b.md:12 — add a line\n" + data)
		if len(got) == 0 || got[0] != "docs/a b.md" {
			t.Errorf("BlockedByScopeFiles = %q, want %q first", got, "docs/a b.md")
		}
	})
}

func FuzzChangedValues(f *testing.F) {
	addReportSeeds(f)
	f.Fuzz(func(t *testing.T, data string) {
		skipOverBound(t, data)
		fuzzReader(t, data, "## Changed values\n", true, maxChangedValuesWant+lineCount(data), func(text string) (ChangedValuesResult, int) {
			got := ChangedValues(text)
			return got, len(got.Old) + len(got.Answers)
		})
		got := ChangedValues("## Changed values\n- `old id` → `new id`\n\n" + data)
		if len(got.Old) == 0 || got.Old[0] != "old id" || len(got.Old) > maxChangedValuesWant || len(got.Answers) == 0 {
			t.Errorf("ChangedValues = %+v, want %q first and at most %d values", got, "old id", maxChangedValuesWant)
		}
	})
}

func FuzzEvidenceReferences(f *testing.F) {
	addReportSeeds(f)
	f.Fuzz(func(t *testing.T, data string) {
		skipOverBound(t, data)
		read := func(text string) (EvidenceReferenceSet, int) {
			got := EvidenceReferences(text)
			return got, len(got.References) + len(got.MalformedLines)
		}
		fuzzReader(t, data, "## Tests and checks\n", true, maxEvidenceWant, read)
		fuzzReader(t, data, "## Mutations\n", true, maxEvidenceWant, read)
		got := EvidenceReferences("## Mutations\n- Mutation reference: `a/b.go:7`\n" + data)
		want := EvidenceReference{Kind: "mutation", Path: "a/b.go", Line: 7, ReportLine: 2}
		if len(got.References) == 0 || got.References[0] != want {
			t.Errorf("EvidenceReferences = %+v, want %+v first", got, want)
		}
	})
}

func FuzzCitations(f *testing.F) {
	addReportSeeds(f)
	f.Fuzz(func(t *testing.T, data string) {
		skipOverBound(t, data)
		// The shortest citation is `a:1`, five bytes with its backticks.
		fuzzReader(t, data, "", true, len(data)/5, func(text string) ([]Citation, int) {
			got := Citations(text)
			return got, len(got)
		})
		for _, c := range Citations(data) {
			if c.Start < 1 || c.End < c.Start || c.ReportLine < 1 || c.ReportLine > lineCount(data) || !strings.HasPrefix(c.Raw, c.Path+":") {
				t.Errorf("citation out of its own bounds: %+v", c)
			}
		}
		got := Citations("See `a/b.go:3-9`.\n" + data)
		want := Citation{Path: "a/b.go", Start: 3, End: 9, ReportLine: 1, Raw: "a/b.go:3-9"}
		if len(got) == 0 || got[0] != want {
			t.Errorf("Citations = %+v, want %+v first", got, want)
		}
	})
}

func FuzzReviewResponses(f *testing.F) {
	addReportSeeds(f)
	f.Fuzz(func(t *testing.T, data string) {
		skipOverBound(t, data)
		fuzzReader(t, data, "## Review responses\n", false, lineCount(data), func(text string) (ReviewResponsesResult, int) {
			got := ReviewResponses(text)
			return got, len(got.Fixed) + len(got.Declined) + got.Unmarked
		})
		got := ReviewResponses("## Review responses\n- F7: fixed\n- F8: declined: kept on purpose\n" + data)
		if !got.Found || len(got.Fixed) == 0 || got.Fixed[0] != 7 || len(got.Declined) == 0 || got.Declined[0] != 8 {
			t.Errorf("ReviewResponses = %+v, want F7 fixed and F8 declined first", got)
		}
	})
}

func FuzzFindingMarks(f *testing.F) {
	addReportSeeds(f)
	f.Fuzz(func(t *testing.T, data string) {
		skipOverBound(t, data)
		header := &ReviewHeaderResult{Findings: 3}
		fuzzReader(t, data, "", true, lineCount(data), func(text string) (FindingMarksResult, int) {
			got := FindingMarks(text, header)
			return got, len(got.Numbers)
		})
		got := FindingMarks("### [F7] [origin: impl] [class: lost-write]\n"+data, header)
		classes := 0
		for _, n := range got.Classes {
			classes += n
		}
		counted := got.Brief + got.Impl + got.Unknown
		if len(got.Numbers) == 0 || got.Numbers[0] != 7 || got.Impl < 1 || got.Classes["lost-write"] < 1 {
			t.Errorf("FindingMarks = %+v, want F7 first, from impl and lost-write", got)
		}
		if counted != len(got.Numbers) || classes != counted || got.Unmarked != max(0, 3-counted) {
			t.Errorf("FindingMarks counts disagree: %+v", got)
		}
	})
}

// The documented limits of the two bounded readers. TestRapidLimits fails when
// a reader changes its own.
const (
	maxChangedValuesWant = 64
	maxEvidenceWant      = 64
)

// report builds a generated report line by line, so that a test knows the
// line number of everything it wrote.
type report struct {
	rt    *rapid.T
	lines []string
	// decoys are lines the reader would count if it saw them. They are only
	// written where the reader promises not to look.
	decoys []string
	// comments says that the reader promises to ignore HTML comments.
	comments bool
}

// add writes one visible line and returns its one-based number.
func (r *report) add(line string) int {
	r.lines = append(r.lines, line)
	return len(r.lines)
}

// noise writes up to three blocks, each closed and followed by a blank line,
// so that the next line starts in plain text.
func (r *report) noise() {
	r.add("")
	for range rapid.IntRange(0, 3).Draw(r.rt, "noiseBlocks") {
		kinds := []string{"prose", "fence"}
		if r.comments {
			kinds = append(kinds, "comment", "reopened comment", "one-line comment")
		}
		switch rapid.SampledFrom(kinds).Draw(r.rt, "noiseKind") {
		case "prose":
			r.add(rapid.SampledFrom([]string{
				"plain words", "ação e reação", "caf\xe9 is not UTF-8", "> quoted words", "`code words`",
				"an open ` tick", "\ttabbed words", "https://example.com/a?b=c", "日本語",
				// Openings that are only text, quoted or never closed.
				"the `<!--` marker", "the ``<!-- ` `` marker", "<!-- never closed", "words <!-- in prose",
			}).Draw(r.rt, "prose"))
		case "fence":
			r.fence(true)
		case "comment":
			r.add("<!-- note")
			r.add(rapid.SampledFrom([]string{"", "```", "~~~", "words"}).Draw(r.rt, "commentLine"))
			r.add(r.decoy())
			r.add("-->")
		case "reopened comment":
			r.add("<!-- one")
			r.add("--> <!-- two")
			r.add(r.decoy())
			r.add("-->")
		case "one-line comment":
			r.add("<!-- " + r.decoy() + " -->")
		}
		r.add("")
	}
}

func (r *report) decoy() string { return rapid.SampledFrom(r.decoys).Draw(r.rt, "decoy") }

// fence writes a fenced block of decoys and of lines that look like its end.
func (r *report) fence(closed bool) {
	char, other := "`", "~~~~~~"
	if rapid.Bool().Draw(r.rt, "tildes") {
		char, other = "~", "``````"
	}
	size := rapid.IntRange(3, 5).Draw(r.rt, "fenceSize")
	marks := strings.Repeat(char, size)
	indent := strings.Repeat(" ", rapid.IntRange(0, 3).Draw(r.rt, "fenceIndent"))
	r.add(indent + marks + rapid.SampledFrom([]string{"", "text"}).Draw(r.rt, "fenceInfo"))
	for range rapid.IntRange(1, 3).Draw(r.rt, "fencedLines") {
		r.add(rapid.SampledFrom([]string{"<!-- opens in a fence", other, marks[1:], marks + " text", "words"}).Draw(r.rt, "nearFence"))
		r.add(r.decoy())
	}
	if closed {
		r.add(marks + strings.Repeat(char, rapid.IntRange(0, 2).Draw(r.rt, "longerClose")) + "  ")
	}
}

// text ends the report, one time in two with a fence that never closes, and
// returns it with LF or CRLF line ends.
func (r *report) text() string {
	r.noise()
	if rapid.Bool().Draw(r.rt, "unclosedFence") {
		r.fence(false)
	}
	return strings.Join(r.lines, rapid.SampledFrom([]string{"\n", "\r\n"}).Draw(r.rt, "lineEnd"))
}

func drawTrail(rt *rapid.T) string {
	return rapid.SampledFrom([]string{"", " ", "  \t"}).Draw(rt, "trailingSpace")
}

func drawWord(rt *rapid.T) string {
	return rapid.StringMatching(`[a-z][a-z0-9]{0,6}`).Draw(rt, "word") + rapid.SampledFrom([]string{"", "ção", "日"}).Draw(rt, "wordEnd")
}

// drawPath returns a relative path of one to three parts, with a space in the
// file name when spaces is set.
func drawPath(rt *rapid.T, spaces bool) string {
	path := ""
	for range rapid.IntRange(0, 2).Draw(rt, "folders") {
		path += drawWord(rt) + "/"
	}
	path += drawWord(rt)
	if spaces && rapid.Bool().Draw(rt, "spacedPath") {
		path += " " + drawWord(rt)
	}
	return path + rapid.SampledFrom([]string{".go", ".md", ".test.ts"}).Draw(rt, "extension")
}

func drawLine(rt *rapid.T) int { return rapid.IntRange(1, 99999).Draw(rt, "line") }

// TestBlankLineKeepsCommentOpen is the first defect that FuzzChangedValues and
// FuzzFindingMarks found: an empty line inside a comment closed it.
func TestBlankLineKeepsCommentOpen(t *testing.T) {
	text := "## Changed values\n<!--\n\n- `hidden` → `x`\n### [F1] [origin: impl] [class: hidden]\n`a/b.go:1`\n-->\n- `seen` → `x`\n### [F2] [origin: impl] [class: seen]\n`c/d.go:2`\n"
	if got := ChangedValues(text).Old; !slices.Equal(got, []string{"seen"}) {
		t.Errorf("ChangedValues = %q, want only %q", got, "seen")
	}
	if got := FindingMarks(text, nil).Numbers; !slices.Equal(got, []int{2}) {
		t.Errorf("FindingMarks = %v, want only F2", got)
	}
	if got := Citations(text); len(got) != 1 || got[0].Raw != "c/d.go:2" {
		t.Errorf("Citations = %+v, want only c/d.go:2", got)
	}
}

// TestEvidenceReferencesReopenedComment is the second defect, found by
// TestRapidEvidenceReferences: the line that closes a comment can open the
// next one, and what follows is still hidden.
func TestEvidenceReferencesReopenedComment(t *testing.T) {
	text := "## Mutations\n<!-- one\n--> <!-- two\n- Mutation reference: `hidden.go:1`\n-->\n- Mutation reference: `seen.go:2`\n"
	want := []EvidenceReference{{Kind: "mutation", Path: "seen.go", Line: 2, ReportLine: 6}}
	if got := EvidenceReferences(text); !reflect.DeepEqual(got.References, want) || got.MalformedLines != nil {
		t.Errorf("EvidenceReferences = %+v, want only %+v", got, want)
	}
}

func TestRapidItemsAndCounts(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		r := &report{rt: rt, decoys: []string{"- [done] decoy", "- [partial] decoy", "- [env] decoy", "| a | [skipped] |"}}
		want, partial, env := []Item{}, 0, 0
		for range rapid.IntRange(1, 6).Draw(rt, "items") {
			r.noise()
			mark := rapid.SampledFrom([]string{"done", "partial", "env", "skipped", "decision"}).Draw(rt, "mark")
			written := "[" + mark + "]"
			switch rapid.IntRange(0, 3).Draw(rt, "markStyle") {
			case 1:
				written = "`" + written + "`"
			case 2:
				written = "**" + written + "**"
			case 3:
				written = strings.ToUpper(written)
			}
			prefix := rapid.SampledFrom([]string{"", "- ", "* ", "2. ", "  - ", "### ", "> ", "- the readers: ", "- ação — "}).Draw(rt, "prefix")
			line := prefix + written + " " + drawWord(rt)
			if mark == "env" && rapid.Bool().Draw(rt, "noReason") {
				// A limit without a reason counts as partial.
				line, mark = prefix+written+" —", "partial"
			}
			if mark == "partial" {
				partial++
			}
			if mark == "env" {
				env++
			}
			at := r.add(line + drawTrail(rt))
			want = append(want, Item{Line: at, Mark: mark, Text: strings.TrimLeft(line, " ")})
		}
		// Two states of an item in one line, and a state in the middle of
		// prose, are no item.
		r.add("")
		r.add("- [done] or [skipped]")
		r.add("the word [partial] in prose")
		r.add("## Follow-ups")
		r.add("- [partial] later")
		r.add("## Results")
		text := r.text()
		if got := Items(text); !reflect.DeepEqual(got, want) {
			rt.Fatalf("Items(%q)\n got %+v\nwant %+v", text, got, want)
		}
		if got := PartialCount(text); got != partial {
			rt.Errorf("PartialCount = %d, want %d", got, partial)
		}
		if got := EnvCount(text); got != env {
			rt.Errorf("EnvCount = %d, want %d", got, env)
		}
	})
}

func TestRapidReviewHeader(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		var n [5]int
		for i := range n {
			n[i] = rapid.IntRange(0, 9999).Draw(rt, "number")
		}
		verdict := rapid.SampledFrom([]string{"pass", "fail"}).Draw(rt, "verdict")
		header := fmt.Sprintf("findings: %d (p0 %d, p1 %d, p2 %d, p3 %d) | verdict: %s", n[0], n[1], n[2], n[3], n[4], verdict)
		if rapid.Bool().Draw(rt, "upper") {
			header = strings.ToUpper(header)
		}
		r := &report{rt: rt, comments: true, decoys: []string{"findings: 1 (p0 0, p1 0, p2 0, p3 1) | verdict: pass"}}
		for range rapid.IntRange(0, 2).Draw(rt, "comments") {
			r.add(rapid.SampledFrom([]string{"", "<!-- mark -->", "<!-- " + r.decoys[0] + " -->", "<!--\n" + r.decoys[0] + "\n-->"}).Draw(rt, "before"))
		}
		visible := rapid.SampledFrom([]string{"", "", "", "ação", "```", "- item"}).Draw(rt, "firstLine")
		if visible != "" {
			r.add(visible)
		}
		r.add(header + drawTrail(rt))
		got := ReviewHeader(r.text())
		if visible != "" {
			if got != nil {
				rt.Fatalf("a header after the line %q was read: %+v", visible, got)
			}
			return
		}
		want := &ReviewHeaderResult{
			Findings: float64(n[0]),
			Severity: map[string]float64{"P0": float64(n[1]), "P1": float64(n[2]), "P2": float64(n[3]), "P3": float64(n[4])},
			Verdict:  verdict,
		}
		if !reflect.DeepEqual(got, want) {
			rt.Fatalf("ReviewHeader(%q)\n got %+v\nwant %+v", header, got, want)
		}
	})
}

func TestRapidTestLayers(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		r := &report{rt: rt, decoys: []string{"- decoy: PASS", "- decoy: FAIL: no", "- decoy", "## Other"}}
		r.add("- before: PASS")
		r.noise()
		r.add("## Test layers" + drawTrail(rt))
		want := TestLayersResult{Found: true}
		for range rapid.IntRange(1, 6).Draw(rt, "layers") {
			r.noise()
			name := drawWord(rt)
			if rapid.Bool().Draw(rt, "quotedName") {
				name = "`" + name + "`"
			}
			result := rapid.SampledFrom([]string{"PASS", "FAIL", "NOT RUN", "BLOCKED", "CI-only", "n/a", "maybe"}).Draw(rt, "result")
			note := rapid.SampledFrom([]string{": why", ". why", " — why", " – ação", " (why)"}).Draw(rt, "note")
			if result == "PASS" || result == "n/a" {
				note = rapid.SampledFrom([]string{"", ".", note}).Draw(rt, "optionalNote")
			}
			line := "- " + name + ": " + result + note
			r.add(line + drawTrail(rt))
			switch result {
			case "PASS":
				want.Pass++
			case "CI-only":
				want.CIOnly++
			case "n/a":
				want.NA++
			case "maybe":
				if want.Unmarked == 0 {
					want.FirstUnmarked = line
				}
				want.Unmarked++
			case "FAIL":
				want.Fail++
			case "NOT RUN":
				want.NotRun++
			case "BLOCKED":
				want.Blocked++
			}
			if result == "FAIL" || result == "NOT RUN" || result == "BLOCKED" {
				want.NonPass = append(want.NonPass, LayerResult{Name: name, Result: result})
			}
			if rapid.Bool().Draw(rt, "evidence") {
				r.add("  - " + drawWord(rt) + ": FAIL: only evidence")
			}
		}
		r.noise()
		r.add("## Next")
		r.add("- after: PASS")
		text := r.text()
		got := TestLayers(text)
		// The words of the diagnosis have their own unit tests.
		got.FirstUnmarkedReason = ""
		if !reflect.DeepEqual(got, want) {
			rt.Fatalf("TestLayers(%q)\n got %+v\nwant %+v", text, got, want)
		}
	})
}

func TestRapidBlockedByScopeFiles(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		r := &report{rt: rt, decoys: []string{"- blocked-by-scope: decoy.go:1 — no", "blocked-by-scope: decoy.go"}}
		var want []string
		for range rapid.IntRange(1, 5).Draw(rt, "markers") {
			r.noise()
			path := drawPath(rt, true)
			place := path + ":" + strconv.Itoa(drawLine(rt))
			switch rapid.IntRange(0, 2).Draw(rt, "place") {
			case 1:
				place += "-" + strconv.Itoa(drawLine(rt))
			case 2:
				place = path
			}
			if rapid.Bool().Draw(rt, "quotedPlace") {
				place = "`" + place + "`"
			}
			change := rapid.SampledFrom([]string{" — ", " – ", " - "}).Draw(rt, "dash") + drawWord(rt) + " other.go:3"
			prefix := rapid.SampledFrom([]string{"", "- [partial] ", "  * ação: ", "**[partial]** `x` "}).Draw(rt, "prefix")
			r.add(prefix + "blocked-by-scope: " + place + change + drawTrail(rt))
			want = append(want, path)
		}
		r.add("")
		r.add("- quoted `blocked-by-scope: decoy.go:1 — no` marker")
		r.add("- blocked-by-scope: none — nothing blocked")
		r.add("## Ruled out")
		r.add("- blocked-by-scope: decoy.go:1 — no")
		r.add("## Next")
		text := r.text()
		if got := BlockedByScopeFiles(text); !slices.Equal(got, want) {
			rt.Fatalf("BlockedByScopeFiles(%q)\n got %q\nwant %q", text, got, want)
		}
	})
}

func TestRapidChangedValues(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		r := &report{rt: rt, comments: true, decoys: []string{"- `decoy` → `x`", "- removed `decoy`", "## Other"}}
		r.add("- `outside` → `x`")
		r.noise()
		r.add(rapid.SampledFrom([]string{"## Changed values", "## changed VALUES ##"}).Draw(rt, "heading") + drawTrail(rt))
		var want []string
		// span draws a new old value and returns it as a code span.
		span := func() string {
			value := drawWord(rt) + rapid.SampledFrom([]string{"", " two", "-x", "=é", "\xff"}).Draw(rt, "valueEnd")
			ticks := "`"
			if rapid.IntRange(0, 3).Draw(rt, "tick") == 0 {
				value, ticks = value+"`q", "``"
			}
			if !slices.Contains(want, value) {
				want = append(want, value)
			}
			return ticks + value + ticks
		}
		for range rapid.IntRange(1, 5).Draw(rt, "bullets") {
			r.noise()
			line := "- "
			switch rapid.IntRange(0, 2).Draw(rt, "form") {
			case 0:
				line += span() + rapid.SampledFrom([]string{" → ", " -> ", " => ", "→"}).Draw(rt, "arrow") + "`new`: words"
			case 1:
				line += "removed " + span() + ", " + span() + " and " + span()
			case 2:
				line += "renamed " + span() + "; `new` replaces it"
			}
			r.add(line + drawTrail(rt))
		}
		r.noise()
		r.add("- `alone` has no arrow")
		r.add("")
		r.add("## Next")
		r.add("- `after` → `x`")
		text := r.text()
		if got := ChangedValues(text); !slices.Equal(got.Old, want) {
			rt.Fatalf("ChangedValues(%q)\n got %q\nwant %q", text, got.Old, want)
		}
	})
}

func TestRapidEvidenceReferences(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		r := &report{rt: rt, comments: true, decoys: []string{
			"- Test reference: `decoy.go:1` → `TestDecoy`", "- Mutation reference: `decoy.go:1`", "- Test reference: broken", "- Mutation reference:", "## Other",
		}}
		r.add("- Test reference: `outside.go:1` → `TestOutside`")
		want := EvidenceReferenceSet{}
		for range rapid.IntRange(1, 4).Draw(rt, "sections") {
			tests := rapid.Bool().Draw(rt, "testSection")
			r.noise()
			if tests {
				r.add("## Tests and Checks")
			} else {
				r.add("## Mutations ##")
			}
			for range rapid.IntRange(1, 3).Draw(rt, "entries") {
				r.noise()
				ref := EvidenceReference{Kind: "mutation", Path: drawPath(rt, true), Line: drawLine(rt)}
				entry := fmt.Sprintf("- Mutation reference: `%s:%d`", ref.Path, ref.Line)
				if tests {
					ref.Kind, ref.Test = "test", "Test"+drawWord(rt)+"/a case"
					entry = fmt.Sprintf("- Test reference: `%s:%d` → `%s`", ref.Path, ref.Line, ref.Test)
				}
				// The form is exact: text after it makes the entry malformed.
				broken := rapid.SampledFrom([]string{"", "", " ", " é", "."}).Draw(rt, "afterEntry")
				ref.ReportLine = r.add(entry + broken)
				if broken == "" {
					want.References = append(want.References, ref)
				} else {
					want.MalformedLines = append(want.MalformedLines, ref.ReportLine)
				}
				r.add("  " + entry) // indented: no entry
			}
		}
		r.add("### Deeper")
		r.add("- Mutation reference: `after.go:1`")
		text := r.text()
		if got := EvidenceReferences(text); !reflect.DeepEqual(got, want) {
			rt.Fatalf("EvidenceReferences(%q)\n got %+v\nwant %+v", text, got, want)
		}
	})
}

func TestRapidCitations(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		r := &report{rt: rt, comments: true, decoys: []string{"see `decoy.go:1`", "`decoy.go:2-3`"}}
		var want []Citation
		for range rapid.IntRange(1, 5).Draw(rt, "lines") {
			r.noise()
			line := rapid.SampledFrom([]string{"", "- ", "  3. ", "ação", "| ", "\xff"}).Draw(rt, "prefix")
			var here []Citation
			for range rapid.IntRange(1, 3).Draw(rt, "citations") {
				c := Citation{Path: drawPath(rt, true), Start: drawLine(rt)}
				c.End = c.Start
				c.Raw = c.Path + ":" + strconv.Itoa(c.Start)
				if rapid.Bool().Draw(rt, "range") {
					c.End += rapid.IntRange(0, 50).Draw(rt, "rangeSize")
					c.Raw += "-" + strconv.Itoa(c.End)
				}
				ticks := rapid.SampledFrom([]string{"`", "``"}).Draw(rt, "ticks")
				line += ticks + c.Raw + ticks
				// Text right after the value, or a span that is no citation.
				line += rapid.SampledFrom([]string{"é ", ", ", " `/abs.go:1` ", " `../up.go:1` ", " `a.go:9-2` ", " `a.go:0` ", " `word` "}).Draw(rt, "between")
				here = append(here, c)
			}
			at := r.add(line + drawTrail(rt))
			for _, c := range here {
				c.ReportLine = at
				want = append(want, c)
			}
		}
		text := r.text()
		if got := Citations(text); !reflect.DeepEqual(got, want) {
			rt.Fatalf("Citations(%q)\n got %+v\nwant %+v", text, got, want)
		}
	})
}

func TestRapidReviewResponses(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		r := &report{rt: rt, decoys: []string{"- F999: fixed", "- F999: declined: no", "- words", "## Other"}}
		r.add("- F998: fixed")
		r.noise()
		r.add("## Review responses" + drawTrail(rt))
		want := ReviewResponsesResult{Found: true, Fixed: []int{}, Declined: []int{}}
		for range rapid.IntRange(1, 6).Draw(rt, "answers") {
			r.noise()
			// A small range, so that a repeated number occurs.
			n := rapid.IntRange(1, 8).Draw(rt, "finding")
			id := "F" + strconv.Itoa(n)
			if rapid.Bool().Draw(rt, "bold") {
				id = "**" + id + "**"
			}
			id += rapid.SampledFrom([]string{": ", " — ", " – "}).Draw(rt, "separator")
			known := slices.Contains(want.Fixed, n) || slices.Contains(want.Declined, n)
			line := ""
			switch rapid.IntRange(0, 2).Draw(rt, "answer") {
			case 0:
				line = "- " + id + rapid.SampledFrom([]string{"fixed", "fixed: ação", "fixed (in the reader)", "fixed — done"}).Draw(rt, "fixed")
				if !known {
					want.Fixed = append(want.Fixed, n)
				}
			case 1:
				line = "- " + id + rapid.SampledFrom([]string{"declined: é assim", "declined — kept", "declined (kept)"}).Draw(rt, "declined")
				if !known {
					want.Declined = append(want.Declined, n)
				}
			case 2:
				line = rapid.SampledFrom([]string{"- " + id + "declined", "- " + id + "Fixed", "- F0: fixed", "* " + id + "fixed", "- [F1]: fixed"}).Draw(rt, "noForm")
				if want.Unmarked == 0 {
					want.FirstUnmarked = line
				}
				want.Unmarked++
			}
			r.add(line + drawTrail(rt))
		}
		r.noise()
		r.add("## Next")
		r.add("- F997: fixed")
		text := r.text()
		if got := ReviewResponses(text); !reflect.DeepEqual(got, want) {
			rt.Fatalf("ReviewResponses(%q)\n got %+v\nwant %+v", text, got, want)
		}
	})
}

// TestRapidLimits writes more entries than each bounded reader takes: it
// returns exactly the first 64 and says when it left some out.
func TestRapidLimits(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		n := rapid.IntRange(60, 70).Draw(rt, "entries")
		values, references := "## Changed values\n", "## Mutations\n"
		var wantOld []string
		var wantRefs []EvidenceReference
		for i := 1; i <= n; i++ {
			value := "old-" + strconv.Itoa(i)
			values += "- `" + value + "` → `new`\n"
			references += "- Mutation reference: `a/b.go:" + strconv.Itoa(i) + "`\n"
			if i <= 64 {
				wantOld = append(wantOld, value)
				wantRefs = append(wantRefs, EvidenceReference{Kind: "mutation", Path: "a/b.go", Line: i, ReportLine: i + 1})
			}
		}
		if got := ChangedValues(values).Old; !slices.Equal(got, wantOld) {
			rt.Errorf("ChangedValues of %d values returned %d, want the first %d", n, len(got), len(wantOld))
		}
		got := EvidenceReferences(references)
		if !slices.Equal(got.References, wantRefs) || got.Truncated != (n > 64) {
			rt.Errorf("EvidenceReferences of %d entries returned %d, truncated %v, want the first %d", n, len(got.References), got.Truncated, len(wantRefs))
		}
	})
}

func TestRapidFindingMarks(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		r := &report{rt: rt, comments: true, decoys: []string{"- [F999] [origin: brief] [class: decoy]", "### F998 [origin: impl] [class: decoy]"}}
		want := FindingMarksResult{Classes: map[string]int{}}
		for range rapid.IntRange(0, 6).Draw(rt, "findings") {
			r.noise()
			n := rapid.IntRange(1, 8).Draw(rt, "finding")
			origin := rapid.SampledFrom([]string{"brief", "impl", "unknown", "other"}).Draw(rt, "origin")
			class := rapid.StringMatching(`[a-z0-9][a-z0-9-]{0,12}`).Draw(rt, "class")
			id := rapid.SampledFrom([]string{"### [F%d] ", "- ação [F%d] ", "| [F%d] | ", "### F%d ", "# F%d\u00a0", "[F%d]"}).Draw(rt, "idForm")
			marks := fmt.Sprintf("[origin: %s] é [class: %s]", origin, class)
			r.add(fmt.Sprintf(id, n) + marks + drawTrail(rt))
			if origin == "other" || slices.Contains(want.Numbers, n) {
				continue
			}
			want.Numbers = append(want.Numbers, n)
			want.Classes[class]++
			switch origin {
			case "brief":
				want.Brief++
			case "impl":
				want.Impl++
			case "unknown":
				want.Unknown++
			}
		}
		r.add("")
		r.add("- F9 [origin: impl] [class: not-a-heading]")
		r.add("### F9.1 [origin: impl] [class: variant]")
		r.add("- [F9] [origin: impl]")
		r.add("## Ruled out")
		r.add(r.decoys[0])
		r.add("## Next")
		total := rapid.IntRange(0, 9).Draw(rt, "headerTotal")
		want.Unmarked = max(0, total-len(want.Numbers))
		text := r.text()
		if got := FindingMarks(text, &ReviewHeaderResult{Findings: float64(total)}); !reflect.DeepEqual(got, want) {
			rt.Fatalf("FindingMarks(%q)\n got %+v\nwant %+v", text, got, want)
		}
	})
}
