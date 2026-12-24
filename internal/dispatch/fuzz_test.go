package dispatch

// SOH-824 stage 1: fuzz and property tests for the brief declaration
// readers internal/dispatch owns — the slice size facts (slice_size.go) and
// the Worktree:, Review:, Baseline:, Reference: and Scope query: readers —
// plus the git argv builder of one Scope query line. Every target holds the
// SOH-824 input bound (inputs over 64 KiB are skipped), asserts no panic and
// determinism for the same input, and asserts the fence rule: a line inside
// a fenced code block never yields a declaration. The fenced check wraps the
// input in a fence character the input cannot contain; an input holding both
// fence characters skips only the fenced check.

import (
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"

	"pgregory.net/rapid"

	"github.com/djalmajr/soho/internal/briefscope"
)

// fuzzInputMaxBytes is the SOH-824 [boundary] bound.
const fuzzInputMaxBytes = 64 * 1024

// fenceFor picks a fence character absent from data so wrapping data in it
// fences every line of it; ok is false when data holds both fence
// characters and the caller must skip the fenced check.
func fenceFor(data string) (fence string, ok bool) {
	switch {
	case strings.Contains(data, "`") && strings.Contains(data, "~"):
		return "", false
	case strings.Contains(data, "`"):
		return "~~~", true
	default:
		return "```", true
	}
}

func wrapFenced(fence, data string) string {
	return fence + "\n" + data + "\n" + fence + "\n"
}

func fuzzSeedsBrief() []string {
	return []string{
		// Generic declaration lines — placeholder paths under /repo/... and
		// placeholder names, no project-private identifier.
		"Worktree: /repo/.worktrees/example\n",
		"Review: /repo/.soho/run-1/reports/worker-rev-20260101T000000.md\n",
		"Baseline: origin/release/0.8.9\n",
		"Reference: /repo/upstream@abc1234def:defs.go\n",
		"Scope query: git grep -l installer\nScope query: git ls-files '*.go'\n",
		// The fenced and quoted forms.
		"```\nWorktree: /repo/.worktrees/example\n```\n",
		"Worktree: `/repo/.worktrees/example` rest of the line\n",
		// An Owned files section, generic items.
		"## Owned files\n- internal/wait/report_settle_warnings.go\n- `skills/soho/`\n",
		"Slice size: large — stage one proof\n",
	}
}

// FuzzBriefSliceSizeFacts feeds arbitrary bodies to the slice size counter.
func FuzzBriefSliceSizeFacts(f *testing.F) {
	for _, seed := range fuzzSeedsBrief() {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, data string) {
		if len(data) > fuzzInputMaxBytes {
			t.Skipf("input of %d bytes over the 64 KiB fuzz bound", len(data))
		}
		got := briefSliceSizeFacts(data, nil, "")
		if again := briefSliceSizeFacts(data, nil, ""); got != again {
			t.Fatalf("briefSliceSizeFacts is not deterministic")
		}
		if fence, ok := fenceFor(data); ok {
			wrapped := briefSliceSizeFacts(wrapFenced(fence, data), nil, "")
			if wrapped != (sliceSizeFacts{}) {
				t.Errorf("fenced body yielded slice facts %+v", wrapped)
			}
		}
	})
}

// FuzzDeclaredWorktree feeds arbitrary bodies to the Worktree: readers.
// Beyond determinism it holds the reader's contract: a tree it returns is
// always absolute, and a fenced line declares none.
func FuzzDeclaredWorktree(f *testing.F) {
	for _, seed := range fuzzSeedsBrief() {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, data string) {
		if len(data) > fuzzInputMaxBytes {
			t.Skipf("input of %d bytes over the 64 KiB fuzz bound", len(data))
		}
		got := DeclaredWorktree(data)
		if again := DeclaredWorktree(data); got != again {
			t.Fatalf("DeclaredWorktree is not deterministic")
		}
		if line := declaredWorktreeLine(data); line != declaredWorktreeLine(data) {
			t.Fatalf("declaredWorktreeLine is not deterministic")
		}
		if got != "" && !filepath.IsAbs(got) {
			t.Errorf("DeclaredWorktree returned the relative path %q", got)
		}
		if fence, ok := fenceFor(data); ok {
			if DeclaredWorktree(wrapFenced(fence, data)) != "" {
				t.Errorf("fenced Worktree: line declared a tree")
			}
			if declaredWorktreeLine(wrapFenced(fence, data)) != "" {
				t.Errorf("fenced Worktree: line was read as the declared line")
			}
		}
	})
}

// FuzzDeclaredReview feeds arbitrary bodies to the Review: readers.
func FuzzDeclaredReview(f *testing.F) {
	for _, seed := range fuzzSeedsBrief() {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, data string) {
		if len(data) > fuzzInputMaxBytes {
			t.Skipf("input of %d bytes over the 64 KiB fuzz bound", len(data))
		}
		value, found := declaredReviewValue(data)
		if again, againFound := declaredReviewValue(data); value != again || found != againFound {
			t.Fatalf("declaredReviewValue is not deterministic")
		}
		if review := DeclaredReview(data); review != DeclaredReview(data) {
			t.Fatalf("DeclaredReview is not deterministic")
		}
		if review := DeclaredReview(data); review != "" && !filepath.IsAbs(review) {
			t.Errorf("DeclaredReview returned the relative path %q", review)
		}
		if fence, ok := fenceFor(data); ok {
			if value, found := declaredReviewValue(wrapFenced(fence, data)); value != "" || found {
				t.Errorf("fenced Review: line read as value %q found %v", value, found)
			}
			if DeclaredReview(wrapFenced(fence, data)) != "" {
				t.Errorf("fenced Review: line declared a review")
			}
		}
	})
}

// FuzzDeclaredBaseline feeds arbitrary bodies to the Baseline: reader.
func FuzzDeclaredBaseline(f *testing.F) {
	for _, seed := range fuzzSeedsBrief() {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, data string) {
		if len(data) > fuzzInputMaxBytes {
			t.Skipf("input of %d bytes over the 64 KiB fuzz bound", len(data))
		}
		value, found := declaredBaselineValue(data)
		if again, againFound := declaredBaselineValue(data); value != again || found != againFound {
			t.Fatalf("declaredBaselineValue is not deterministic")
		}
		if fence, ok := fenceFor(data); ok {
			if value, found := declaredBaselineValue(wrapFenced(fence, data)); value != "" || found {
				t.Errorf("fenced Baseline: line read as value %q found %v", value, found)
			}
		}
	})
}

// FuzzDeclaredReferences feeds arbitrary bodies to the Reference: reader.
// Beyond determinism it holds the reader's contract on every valid
// declaration: an absolute repo, a hex commit of 7 to 40 characters.
func FuzzDeclaredReferences(f *testing.F) {
	for _, seed := range fuzzSeedsBrief() {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, data string) {
		if len(data) > fuzzInputMaxBytes {
			t.Skipf("input of %d bytes over the 64 KiB fuzz bound", len(data))
		}
		refs, malformed := declaredReferences(data)
		refsAgain, malformedAgain := declaredReferences(data)
		if !reflect.DeepEqual(refs, refsAgain) || !reflect.DeepEqual(malformed, malformedAgain) {
			t.Fatalf("declaredReferences is not deterministic")
		}
		if single := DeclaredReferences(data); !reflect.DeepEqual(single, refs) {
			t.Errorf("DeclaredReferences disagrees with declaredReferences")
		}
		for _, ref := range refs {
			if !filepath.IsAbs(ref.Repo) {
				t.Errorf("reference repo %q is not absolute", ref.Repo)
			}
			if len(ref.Commit) < 7 || len(ref.Commit) > 40 {
				t.Errorf("reference commit %q outside 7 to 40 characters", ref.Commit)
			}
		}
		if fence, ok := fenceFor(data); ok {
			if refs, malformed := declaredReferences(wrapFenced(fence, data)); len(refs) != 0 || len(malformed) != 0 {
				t.Errorf("fenced Reference: lines yielded %d references and %d malformed", len(refs), len(malformed))
			}
		}
	})
}

// FuzzScopeQueryDeclarations feeds arbitrary bodies to the Scope query:
// reader (internal/briefscope, briefscope.go:91 — the parser the dispatch
// lint calls) and builds the git argv of every query it read through
// scopeQueryFields (lint.go:1708). Every parsed command must hold the
// git grep or git ls-files grammar the parser promises, and the argv keeps
// the paths-only reading.
func FuzzScopeQueryDeclarations(f *testing.F) {
	for _, seed := range fuzzSeedsBrief() {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, data string) {
		if len(data) > fuzzInputMaxBytes {
			t.Skipf("input of %d bytes over the 64 KiB fuzz bound", len(data))
		}
		got := briefscope.Parse(data)
		if again := briefscope.Parse(data); !reflect.DeepEqual(got, again) {
			t.Fatalf("briefscope.Parse is not deterministic")
		}
		for _, q := range got.Queries {
			// The parser promises the git grep or git ls-files grammar: the
			// first two fields decide (a bare "git grep" with no pattern is
			// valid grammar the whitelist accepts).
			fields := strings.Fields(q.Command)
			if len(fields) < 2 || fields[0] != "git" || (fields[1] != "grep" && fields[1] != "ls-files") {
				t.Errorf("parsed Scope query command %q outside the git grammar", q.Command)
				continue
			}
			argv := scopeQueryFields(q.Command)
			if len(argv) < 2 || (argv[0] != "grep" && argv[0] != "ls-files") {
				t.Errorf("scopeQueryFields(%q) = %q", q.Command, argv)
				continue
			}
			if argv[0] == "grep" && (len(argv) < 3 || argv[1] != "-l" || argv[2] != "-z") {
				t.Errorf("grep argv %q lost the paths-only reading", argv)
			}
			if argv[0] == "ls-files" && argv[1] != "-z" {
				t.Errorf("ls-files argv %q lost the -z reading", argv)
			}
		}
		if fence, ok := fenceFor(data); ok {
			if scope := briefscope.Parse(wrapFenced(fence, data)); !reflect.DeepEqual(scope, briefscope.Scope{}) {
				t.Errorf("fenced scope lines yielded %+v", scope)
			}
		}
	})
}

// TestRapidSliceSizeFacts is the SOH-824 E2 property for the slice size
// counter: for a generated Owned files section, the counted paths equal the
// path tokens the items contribute — zero, one and several tokens per item,
// duplicates across items included — so the count never exceeds the
// section's total backticked or bare path tokens; the counted directories
// are the distinct ones the paths span; and fenced copies of the section
// (the items re-fenced inside the section, and the whole section fenced
// after it) change nothing.
func TestRapidSliceSizeFacts(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		count := rapid.IntRange(0, 12).Draw(rt, "items")
		// A small pool so duplicate tokens across items occur.
		poolSize := rapid.IntRange(1, 4).Draw(rt, "pool")
		pool := make([]string, poolSize)
		for i := range pool {
			segments := rapid.IntRange(1, 3).Draw(rt, "segments")
			parts := make([]string, segments)
			for j := range parts {
				parts[j] = rapid.StringMatching("[a-z][a-z0-9]{0,6}").Draw(rt, "segment")
			}
			pool[i] = strings.Join(parts, "/") + ".go"
		}
		items := make([]string, 0, count)
		tokens := 0 // path tokens the items contribute, one per contribution
		dirs := make(map[string]bool)
		for i := 0; i < count; i++ {
			switch rapid.IntRange(0, 2).Draw(rt, "itemShape") {
			case 0:
				// A prose item contributes no path.
				items = append(items, "- see the design doc")
			case 1:
				p := pool[rapid.IntRange(0, poolSize-1).Draw(rt, "token")]
				items = append(items, "- `"+p+"`")
				tokens++
				dirs[filepath.Dir(p)] = true
			default:
				// Several path tokens in one item, drawn with repetition
				// from the pool: duplicates within and across items.
				shape := rapid.IntRange(2, 3).Draw(rt, "tokenCount")
				line := "- "
				for j := 0; j < shape; j++ {
					if j > 0 {
						line += " and "
					}
					p := pool[rapid.IntRange(0, poolSize-1).Draw(rt, "token")]
					line += "`" + p + "`"
					tokens++
					dirs[filepath.Dir(p)] = true
				}
				items = append(items, line)
			}
		}
		section := "## Owned files\n" + strings.Join(items, "\n") + "\n"
		body := "# Brief\n\n" + section
		withException := rapid.IntRange(0, 1).Draw(rt, "exception") == 1
		if withException {
			body += "\nSlice size: large \u2014 stage proof\n"
		}
		facts := briefSliceSizeFacts(body, nil, "")
		// The bound: the count never exceeds the section's path tokens —
		// every generated path token is backticked and counted once per
		// contribution, and the prose item names none.
		if facts.Paths > tokens {
			t.Fatalf("Paths = %d over the %d path tokens the items contribute", facts.Paths, tokens)
		}
		// The exact count: each contribution counts, duplicates across
		// items included (sliceOwnedPaths appends per line without dedup).
		if facts.Paths != tokens {
			t.Fatalf("Paths = %d for %d contributed path tokens over %d items", facts.Paths, tokens, count)
		}
		if facts.Dirs != len(dirs) {
			t.Errorf("Dirs = %d, want the %d distinct directories", facts.Dirs, len(dirs))
		}
		if facts.Exception.Declared != withException || (withException && facts.Exception.Reason != "stage proof") {
			t.Errorf("Exception = %+v, declared %v with reason %q", facts.Exception, withException, "stage proof")
		}
		// The items re-fenced inside the section change nothing: the fenced
		// lines never reach the counter.
		fencedSection := "## Owned files\n" + strings.Join(items, "\n") + "\n```\n" + strings.Join(items, "\n") + "\n```\n"
		fencedBody := "# Brief\n\n" + fencedSection
		if withException {
			fencedBody += "\nSlice size: large \u2014 stage proof\n"
		}
		if again := briefSliceSizeFacts(fencedBody, nil, ""); again != facts {
			t.Errorf("inside-section fenced copy changed the facts: %+v vs %+v", again, facts)
		}
		// A fenced copy of the whole section — heading and items inside a
		// fence after the real section, exception line inside the fence —
		// changes nothing either: the fenced heading never starts a section
		// and the fenced lines never reach the counter.
		wholeCopy := body + "\n```\n" + section + "Slice size: large \u2014 fenced copy\n```\n"
		if again := briefSliceSizeFacts(wholeCopy, nil, ""); again != facts {
			t.Errorf("whole-section fenced copy changed the facts: %+v vs %+v", again, facts)
		}
	})
}

// TestRapidSliceSizeFactsFenceCopies pins the fence-invariance cases on
// fixed fixtures: a whole-section fenced copy with an exception line inside
// the fence declares nothing, the inside-section case keeps holding, and
// the boundary sections — empty and fence-only — count zero.
func TestRapidSliceSizeFactsFenceCopies(t *testing.T) {
	items := []string{"- `a.go`", "- `a.go` and `b/c.go`", "- see the design doc"}
	section := "## Owned files\n" + strings.Join(items, "\n") + "\n"
	body := "# Brief\n\n" + section
	facts := briefSliceSizeFacts(body, nil, "")
	if facts.Paths != 3 || facts.Dirs != 2 {
		t.Fatalf("plain section: Paths = %d, Dirs = %d; want 3 and 2", facts.Paths, facts.Dirs)
	}
	if facts.Exception.Declared {
		t.Errorf("plain section declared an exception: %+v", facts.Exception)
	}
	wholeCopy := "# Brief\n\n" + section + "\n```\n" + section + "Slice size: large \u2014 fenced copy\n```\n"
	if again := briefSliceSizeFacts(wholeCopy, nil, ""); again != facts {
		t.Errorf("whole-section fenced copy changed the facts: %+v vs %+v", again, facts)
	}
	inside := "# Brief\n\n## Owned files\n" + strings.Join(items, "\n") + "\n```\n" + strings.Join(items, "\n") + "\n```\n"
	if again := briefSliceSizeFacts(inside, nil, ""); again != facts {
		t.Errorf("inside-section fenced copy changed the facts: %+v vs %+v", again, facts)
	}
	if got := briefSliceSizeFacts("# Brief\n\n## Owned files\n", nil, ""); got.Paths != 0 || got.Dirs != 0 {
		t.Errorf("empty section: %+v", got)
	}
	if got := briefSliceSizeFacts("# Brief\n\n## Owned files\n```\n- `a.go`\n```\n", nil, ""); got.Paths != 0 || got.Dirs != 0 {
		t.Errorf("fence-only section: %+v", got)
	}
}

// The SOH-834 positive oracles: a generated valid declaration among noise
// returns the value the generator wrote. The expected value never comes from
// the reader or from its regular expression.

// absRoot is an absolute folder on this platform: a declared path must be
// absolute where the test runs.
func absRoot() string {
	if runtime.GOOS == "windows" {
		return "C:/"
	}
	return "/"
}

// brief builds a generated brief line by line, so that a test knows the line
// number of everything it wrote. decoys are declarations with another value,
// written only where the readers must not look.
type brief struct {
	rt     *rapid.T
	lines  []string
	decoys []string
}

func (b *brief) add(line string) int {
	b.lines = append(b.lines, line)
	return len(b.lines)
}

func (b *brief) decoy() string { return rapid.SampledFrom(b.decoys).Draw(b.rt, "decoy") }

// noise writes up to three blocks that declare nothing.
func (b *brief) noise() {
	for range rapid.IntRange(0, 3).Draw(b.rt, "noiseBlocks") {
		switch rapid.IntRange(0, 2).Draw(b.rt, "noiseKind") {
		case 0:
			b.add(rapid.SampledFrom([]string{"", "plain words", "ação: é", "caf\xe9 is not UTF-8", "## Heading", "an open ` tick", "日本語"}).Draw(b.rt, "prose"))
		case 1:
			// These declarations start at column zero; a list item is prose.
			b.add("- " + b.decoy())
		case 2:
			b.fence(true)
		}
	}
}

// fence writes a fenced block of decoys and of lines that look like its end.
func (b *brief) fence(closed bool) {
	char, other := "`", "~~~~~~"
	if rapid.Bool().Draw(b.rt, "tildes") {
		char, other = "~", "``````"
	}
	marks := strings.Repeat(char, rapid.IntRange(3, 5).Draw(b.rt, "fenceSize"))
	b.add(strings.Repeat(" ", rapid.IntRange(0, 3).Draw(b.rt, "fenceIndent")) + marks + rapid.SampledFrom([]string{"", "text"}).Draw(b.rt, "fenceInfo"))
	for range rapid.IntRange(1, 3).Draw(b.rt, "fencedLines") {
		b.add(rapid.SampledFrom([]string{"<!-- opens in a fence", other, marks[1:], marks + " text", "words"}).Draw(b.rt, "nearFence"))
		b.add(b.decoy())
	}
	if closed {
		b.add(marks + rapid.SampledFrom([]string{"", char, "  "}).Draw(b.rt, "fenceEnd"))
	}
}

// text ends the brief, one time in two with a fence that never closes, and
// returns it with LF or CRLF line ends.
func (b *brief) text() string {
	b.noise()
	if rapid.Bool().Draw(b.rt, "unclosedFence") {
		b.fence(false)
	}
	return strings.Join(b.lines, rapid.SampledFrom([]string{"\n", "\r\n"}).Draw(b.rt, "lineEnd"))
}

// drawRelPath returns one to three folder names; a name can hold a space when
// spaces is set.
func drawRelPath(rt *rapid.T, spaces bool) string {
	parts := make([]string, rapid.IntRange(1, 3).Draw(rt, "parts"))
	for i := range parts {
		parts[i] = rapid.StringMatching(`[a-z][a-z0-9._-]{0,6}[a-z0-9]`).Draw(rt, "part") + rapid.SampledFrom([]string{"", "ção", "日"}).Draw(rt, "partEnd")
		if spaces && rapid.Bool().Draw(rt, "space") {
			parts[i] += " x"
		}
	}
	return strings.Join(parts, "/")
}

// drawValue writes value the ways a one-value declaration accepts it: bare,
// or between backticks when it holds a space, then text that is ignored.
func drawValue(rt *rapid.T, value string) string {
	if strings.Contains(value, " ") || rapid.Bool().Draw(rt, "quoted") {
		value = "`" + value + "`"
	}
	return rapid.SampledFrom([]string{"", " ", "  \t"}).Draw(rt, "before") + value +
		rapid.SampledFrom([]string{"", " ", "  \t", " ação (see `x`)"}).Draw(rt, "after")
}

func TestRapidDeclaredWorktree(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		b := &brief{rt: rt, decoys: []string{"Worktree: " + absRoot() + "decoy", "Worktree: `" + absRoot() + "decoy`"}}
		b.noise()
		want := absRoot() + drawRelPath(rt, true)
		line := "Worktree:" + drawValue(rt, want)
		b.add(line)
		b.noise()
		b.add(b.decoy()) // the first declaration decides
		text := b.text()
		if got := DeclaredWorktree(text); got != want {
			rt.Fatalf("DeclaredWorktree(%q) = %q, want %q", text, got, want)
		}
		if got := declaredWorktreeLine(text); got != line {
			rt.Errorf("declaredWorktreeLine = %q, want %q", got, line)
		}
	})
}

func TestRapidDeclaredReview(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		b := &brief{rt: rt, decoys: []string{"Review: " + absRoot() + "decoy.md", "Review: `" + absRoot() + "decoy.md`"}}
		b.noise()
		value := drawRelPath(rt, true) + ".md"
		want := "" // a relative path is a value, and no review
		if rapid.Bool().Draw(rt, "absolute") {
			value = absRoot() + value
			want = value
		}
		b.add("Review:" + drawValue(rt, value))
		b.noise()
		b.add(b.decoy())
		text := b.text()
		if got, found := declaredReviewValue(text); got != value || !found {
			rt.Fatalf("declaredReviewValue(%q) = %q, %v, want %q", text, got, found, value)
		}
		if got := DeclaredReview(text); got != want {
			rt.Errorf("DeclaredReview = %q, want %q", got, want)
		}
	})
}

func TestRapidDeclaredBaseline(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		b := &brief{rt: rt, decoys: []string{"Baseline: decoy", "Baseline: `decoy`"}}
		b.noise()
		want := drawRelPath(rt, false)
		b.add("Baseline:" + drawValue(rt, want))
		b.noise()
		b.add(b.decoy())
		text := b.text()
		if got, found := declaredBaselineValue(text); got != want || !found {
			rt.Fatalf("declaredBaselineValue(%q) = %q, %v, want %q", text, got, found, want)
		}
	})
}

func TestRapidDeclaredReferences(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		b := &brief{rt: rt, decoys: []string{"Reference: " + absRoot() + "decoy@abcdef0", "Reference: broken"}}
		var want []Reference
		var malformed []int
		for range rapid.IntRange(1, 4).Draw(rt, "references") {
			b.noise()
			ref := Reference{
				Repo:   absRoot() + drawRelPath(rt, true),
				Commit: rapid.StringMatching(`[0-9a-fA-F]{7,40}`).Draw(rt, "commit"),
			}
			for range rapid.IntRange(0, 3).Draw(rt, "paths") {
				ref.Paths = append(ref.Paths, drawRelPath(rt, true))
			}
			repo, commit, paths := ref.Repo, ref.Commit, strings.Join(ref.Paths, ", ")
			bad := true
			switch rapid.IntRange(0, 7).Draw(rt, "defect") {
			case 0:
				repo = "relative/repo"
			case 1:
				commit = commit[:6]
			case 2:
				paths = "../up.go"
			default:
				bad = false
			}
			line := "Reference: " + repo + "@" + commit
			if paths != "" {
				line += ":" + paths
			}
			at := b.add(rapid.SampledFrom([]string{"", "  "}).Draw(rt, "indent") + line + rapid.SampledFrom([]string{"", "  \t"}).Draw(rt, "trail"))
			if bad {
				malformed = append(malformed, at)
			} else {
				want = append(want, ref)
			}
		}
		text := b.text()
		got, gotMalformed := declaredReferences(text)
		if !reflect.DeepEqual(got, want) || !reflect.DeepEqual(gotMalformed, malformed) {
			rt.Fatalf("declaredReferences(%q)\n got %+v malformed %v\nwant %+v malformed %v", text, got, gotMalformed, want, malformed)
		}
	})
}

// TestRapidScopeQueryArgv follows a generated query from the brief to the git
// argv that the lint runs, the two readers in the order of the lint.
func TestRapidScopeQueryArgv(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		b := &brief{rt: rt, decoys: []string{"Scope query: git grep decoy", "Scope query: git log"}}
		b.noise()
		pattern := rapid.StringMatching(`[a-zA-Z][a-zA-Z0-9 ._]{0,8}[a-z]`).Draw(rt, "pattern")
		path := drawRelPath(rt, true)
		command, want := "git grep -n -e '"+pattern+"' -- \""+path+"\"", []string{"grep", "-l", "-z", "-n", "-e", pattern, "--", path}
		if rapid.Bool().Draw(rt, "lsFiles") {
			command, want = "git ls-files '"+path+"'", []string{"ls-files", "-z", path}
		}
		at := b.add("Scope query: " + command + rapid.SampledFrom([]string{"", "  "}).Draw(rt, "trail"))
		text := b.text()
		scope := briefscope.Parse(text)
		if len(scope.Queries) != 1 || len(scope.Malformed) != 0 || scope.Queries[0] != (briefscope.ScopeQuery{Line: at, Command: command}) {
			rt.Fatalf("Parse(%q) = %+v, want only %q at line %d", text, scope, command, at)
		}
		if got := scopeQueryFields(scope.Queries[0].Command); !reflect.DeepEqual(got, want) {
			rt.Errorf("scopeQueryFields(%q) = %q, want %q", command, got, want)
		}
	})
}
