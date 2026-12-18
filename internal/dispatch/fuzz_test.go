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
		// Real declaration lines from .tmp/release-089/briefs, machine
		// paths rewritten to /repo/... — none of these held one.
		"Worktree: /repo/.worktrees/soh804\n",
		"Review: /repo/.soho/hc-t1dz8/reports/soh804-rev-20261218T153714.md\n",
		"Baseline: origin/release/0.8.9\n",
		"Reference: /repo/upstream@abc1234def:defs.go\n",
		"Scope query: git grep -l installer\nScope query: git ls-files '*.go'\n",
		// The fenced and quoted forms.
		"```\nWorktree: /repo/.worktrees/soh804\n```\n",
		"Worktree: `/repo/.worktrees/soh804` rest of the line\n",
		// An Owned files section, real items.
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
// counter: for a generated Owned files section whose items each name exactly
// one path, the counted paths equal the item count (so they never exceed
// it), the counted directories are the distinct ones the paths span, and
// adding a fenced copy of the section changes nothing.
func TestRapidSliceSizeFacts(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		count := rapid.IntRange(1, 12).Draw(rt, "items")
		items := make([]string, 0, count)
		dirs := make(map[string]bool)
		for i := 0; i < count; i++ {
			segments := rapid.IntRange(1, 3).Draw(rt, "segments")
			parts := make([]string, segments)
			for j := range parts {
				parts[j] = rapid.StringMatching("[a-z][a-z0-9]{0,6}").Draw(rt, "segment")
			}
			p := strings.Join(parts, "/") + ".go"
			items = append(items, "- `"+p+"`")
			dirs[filepath.Dir(p)] = true
		}
		section := "## Owned files\n" + strings.Join(items, "\n") + "\n"
		body := "# Brief\n\n" + section
		withException := rapid.IntRange(0, 1).Draw(rt, "exception") == 1
		if withException {
			body += "\nSlice size: large — stage proof\n"
		}
		facts := briefSliceSizeFacts(body, nil, "")
		if facts.Paths != count {
			t.Fatalf("Paths = %d for %d single-path items", facts.Paths, count)
		}
		if facts.Dirs != len(dirs) {
			t.Errorf("Dirs = %d, want the %d distinct directories", facts.Dirs, len(dirs))
		}
		if facts.Exception.Declared != withException || (withException && facts.Exception.Reason != "stage proof") {
			t.Errorf("Exception = %+v, declared %v with reason %q", facts.Exception, withException, "stage proof")
		}
		// Adding a fenced copy of the items inside the section changes
		// nothing: the fenced lines never reach the counter. (A fenced copy
		// as a second section proves less — the section scan stops at the
		// next heading before it — so the copy stands inside the section.)
		fencedSection := "## Owned files\n" + strings.Join(items, "\n") + "\n```\n" + strings.Join(items, "\n") + "\n```\n"
		fencedBody := "# Brief\n\n" + fencedSection
		if withException {
			fencedBody += "\nSlice size: large — stage proof\n"
		}
		if again := briefSliceSizeFacts(fencedBody, nil, ""); again != facts {
			t.Errorf("fenced copy changed the facts: %+v vs %+v", again, facts)
		}
	})
}
