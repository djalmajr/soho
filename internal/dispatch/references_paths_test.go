package dispatch

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/platform"
)

// referenceSkillDir builds a throwaway skill tree holding the given
// reference files and returns its dir and the env pointing at it.
func referenceSkillDir(t *testing.T, names ...string) (string, platform.Env) {
	t.Helper()
	skill := t.TempDir()
	for _, name := range names {
		path := filepath.Join(skill, "references", filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("# Reference\n"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	return skill, platform.Env{"SOHO_SKILL_DIR": skill}
}

func referenceRoleFile(t *testing.T, body string) string {
	t.Helper()
	role := filepath.Join(t.TempDir(), "reviewer.md")
	if err := os.WriteFile(role, []byte("---\nname: reviewer\n---\n"+body), 0600); err != nil {
		t.Fatal(err)
	}
	return role
}

func composeReferencePrompt(t *testing.T, roleFile string, env platform.Env) string {
	t.Helper()
	ctx := &core.Config{Entries: map[string]core.ConfigEntry{}}
	return ComposePrompt(roleFile, "reviewer", "worker", "# Goal\nrun", "/report.md", ctx, env, "codex", "", "", false)
}

// TestComposePromptReferencePathsAreAbsolute is E1: a composed reviewer
// prompt carries no relative `](../references/` target, and each rewritten
// target is an absolute path that exists in the test's skill dir, anchor
// preserved.
func TestComposePromptReferencePathsAreAbsolute(t *testing.T) {
	skill, env := referenceSkillDir(t, "review-severity.md", "mutation-copies.md")
	role := referenceRoleFile(t, "Severity: [review-severity.md](../references/review-severity.md).\n"+
		"Copy: [sequence](../references/mutation-copies.md#safely-enter-a-mutation-copy).\n")
	prompt := composeReferencePrompt(t, role, env)
	if strings.Contains(prompt, "](../references/") {
		t.Fatalf("prompt still carries a relative references target:\n%s", prompt)
	}
	for _, name := range []string{"review-severity.md", "mutation-copies.md"} {
		want := filepath.Join(skill, "references", name)
		if !filepath.IsAbs(want) {
			t.Fatalf("expected path %q is not absolute", want)
		}
		if !strings.Contains(prompt, want) {
			t.Fatalf("prompt misses rewritten target %q:\n%s", want, prompt)
		}
		if _, err := os.Stat(want); err != nil {
			t.Fatalf("rewritten target %q does not exist: %v", want, err)
		}
	}
	if !strings.Contains(prompt, "#safely-enter-a-mutation-copy") {
		t.Fatalf("prompt lost the anchor:\n%s", prompt)
	}
}

// TestComposePromptReferencePathsMissingStaysRelative is the E2 control: a
// target whose file is missing in the skill dir stays relative, with no
// error.
func TestComposePromptReferencePathsMissingStaysRelative(t *testing.T) {
	_, env := referenceSkillDir(t, "review-severity.md")
	role := referenceRoleFile(t, "Missing: [nope](../references/nope-missing.md).\n"+
		"Present: [severity](../references/review-severity.md).\n")
	prompt := composeReferencePrompt(t, role, env)
	if !strings.Contains(prompt, "](../references/nope-missing.md)") {
		t.Fatalf("missing target was rewritten:\n%s", prompt)
	}
	skill := env.Get("SOHO_SKILL_DIR")
	if strings.Contains(prompt, filepath.Join(skill, "references", "nope-missing.md")) {
		t.Fatalf("missing target gained an absolute path:\n%s", prompt)
	}
}

// TestRewriteReferencePathsRelativeSkillDirIsAbsolutized is E3: a relative
// SOHO_SKILL_DIR that exists from the test working directory rewrites to
// an absolute target.
func TestRewriteReferencePathsRelativeSkillDirIsAbsolutized(t *testing.T) {
	root := t.TempDir()
	rel := filepath.Join(root, "skill")
	ref := filepath.Join(rel, "references", "review-severity.md")
	if err := os.MkdirAll(filepath.Dir(ref), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(ref, []byte("# Reference\n"), 0600); err != nil {
		t.Fatal(err)
	}
	t.Chdir(root)
	env := platform.Env{"SOHO_SKILL_DIR": "skill"}
	got := RewriteReferencePaths("Link [severity](../references/review-severity.md).\n", env)
	want := "Link [severity](" + ref + ").\n"
	if got != want {
		t.Fatalf("relative SOHO_SKILL_DIR rewrite mismatch:\n got: %q\nwant: %q", got, want)
	}
	if !filepath.IsAbs(ref) {
		t.Fatalf("expected target %q is not absolute", ref)
	}
}

// TestRewriteReferencePathsPrecedingPathByteGuardsPrefix is E4: the
// ../references/ prefix right after a path byte is not a link target,
// while the same prefix at a boundary rewrites.
func TestRewriteReferencePathsPrecedingPathByteGuardsPrefix(t *testing.T) {
	skill, env := referenceSkillDir(t, "review-severity.md")
	abs := filepath.Join(skill, "references", "review-severity.md")
	body := "glued x../references/review-severity.md kept; " +
		"bare xreferences/review-severity.md kept; " +
		"plain ../references/review-severity.md rewritten.\n"
	got := RewriteReferencePaths(body, env)
	want := "glued x../references/review-severity.md kept; " +
		"bare xreferences/review-severity.md kept; " +
		"plain " + abs + " rewritten.\n"
	if got != want {
		t.Fatalf("preceding-byte guard mismatch:\n got: %q\nwant: %q", got, want)
	}
}

// TestRewriteReferencePathsDoubleBacktickSpanClosesOnlyOnSameRun is E5: a
// two-backtick span holding a single backtick stays code until the
// two-backtick run closes it; the path after the span rewrites.
func TestRewriteReferencePathsDoubleBacktickSpanClosesOnlyOnSameRun(t *testing.T) {
	skill, env := referenceSkillDir(t, "review-severity.md")
	abs := filepath.Join(skill, "references", "review-severity.md")
	body := "span ``code ` ../references/review-severity.md `` " +
		"after ../references/review-severity.md end.\n"
	got := RewriteReferencePaths(body, env)
	want := "span ``code ` ../references/review-severity.md `` " +
		"after " + abs + " end.\n"
	if got != want {
		t.Fatalf("code-span closing mismatch:\n got: %q\nwant: %q", got, want)
	}
	// A longer inner run (three backticks inside a two-backtick span) does
	// not close the span either: only a run of the same length does.
	longer := "span ``a ``` ../references/review-severity.md `` " +
		"after ../references/review-severity.md end.\n"
	wantLonger := "span ``a ``` ../references/review-severity.md `` " +
		"after " + abs + " end.\n"
	if got := RewriteReferencePaths(longer, env); got != wantLonger {
		t.Fatalf("longer inner run closed the span:\n got: %q\nwant: %q", got, wantLonger)
	}
}

// TestRewriteReferencePathsLeavesCodeSpans is E3: a `../references/` string
// inside inline code is unchanged while the same target outside code is
// rewritten. The shipped role files hold no such case, so the helper is
// exercised directly.
func TestRewriteReferencePathsLeavesCodeSpans(t *testing.T) {
	skill, env := referenceSkillDir(t, "review-severity.md", "heavy-queue.md")
	abs := filepath.Join(skill, "references", "review-severity.md")
	body := "Link [severity](../references/review-severity.md) rewritten; " +
		"code span `../references/review-severity.md` kept; " +
		"code link `[severity](../references/heavy-queue.md)` kept; " +
		"double `` ../references/heavy-queue.md `` kept; " +
		"other [x](../other/thing.md) kept; " +
		"plain ../references/review-severity.md rewritten.\n"
	got := RewriteReferencePaths(body, env)
	want := "Link [severity](" + abs + ") rewritten; " +
		"code span `../references/review-severity.md` kept; " +
		"code link `[severity](../references/heavy-queue.md)` kept; " +
		"double `` ../references/heavy-queue.md `` kept; " +
		"other [x](../other/thing.md) kept; " +
		"plain " + abs + " rewritten.\n"
	if got != want {
		t.Fatalf("rewritten body mismatch:\n got: %q\nwant: %q", got, want)
	}
}
