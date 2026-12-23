package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/dispatch"
	"github.com/djalmajr/soho/internal/platform"
)

// SOH-618: a Previous: line names the worker's own earlier report as
// context for a retry brief. Dispatch attaches it to the prompt as
// context (never as a review to answer); Review: keeps its contract.

func TestSoh618PreviousAttachesAsContext(t *testing.T) {
	dir := t.TempDir()
	previous := filepath.Join(dir, "previous report.md")
	if err := os.WriteFile(previous, []byte("# Report\n\n[partial] earlier attempt\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	const prompt = "PROMPT\n"

	t.Run("an absolute Previous: path is attached as context", func(t *testing.T) {
		body := "Previous: `" + previous + "`\n"
		got := dispatchPreviousPrompt(prompt, body)
		if !strings.HasPrefix(got, prompt) || !strings.Contains(got, previous) {
			t.Fatalf("prompt = %q, want the original prompt plus the Previous: path", got)
		}
		if !strings.Contains(got, "not a review") {
			t.Fatalf("prompt = %q, want the context note to say it is not a review", got)
		}
	})
	t.Run("a bare absolute Previous: path attaches", func(t *testing.T) {
		bare := strings.ReplaceAll(previous, " ", "_")
		got := dispatchPreviousPrompt(prompt, "Previous: "+bare+" (retry)\n")
		if got == prompt || !strings.Contains(got, bare) {
			t.Fatalf("prompt = %q, want %q attached", got, bare)
		}
	})
	t.Run("no Previous: line leaves the prompt unchanged", func(t *testing.T) {
		if got := dispatchPreviousPrompt(prompt, "# Brief\n"); got != prompt {
			t.Fatalf("prompt = %q, want unchanged", got)
		}
	})
	t.Run("a relative Previous: path attaches nothing", func(t *testing.T) {
		if got := dispatchPreviousPrompt(prompt, "Previous: ../previous.md\n"); got != prompt {
			t.Fatalf("prompt = %q, want unchanged", got)
		}
	})
	t.Run("a fenced Previous: line is not a declaration", func(t *testing.T) {
		body := "```\nPrevious: `" + previous + "`\n```\n"
		if got := dispatchPreviousPrompt(prompt, body); got != prompt {
			t.Fatalf("prompt = %q, want unchanged", got)
		}
	})
	t.Run("Review: alone attaches no Previous: context (E2 control)", func(t *testing.T) {
		body := "Review: `" + previous + "`\n"
		if got := dispatchPreviousPrompt(prompt, body); got != prompt {
			t.Fatalf("prompt = %q, want unchanged", got)
		}
	})
	t.Run("both lines attach only the Previous: context", func(t *testing.T) {
		review := filepath.Join(dir, "review.md")
		body := "Previous: `" + previous + "`\nReview: `" + review + "`\n"
		got := dispatchPreviousPrompt(prompt, body)
		if !strings.Contains(got, previous) || strings.Contains(got, "review to answer): "+review) {
			t.Fatalf("prompt = %q, want Previous: attached and Review: not attached as context", got)
		}
	})
}

func TestSoh618DeclaredPrevious(t *testing.T) {
	dir := t.TempDir()
	abs := filepath.Join(dir, "a b.md")
	other := filepath.Join(dir, "other.md")
	// The bare case names an unquoted absolute path built with
	// filepath.Join: a literal /a/b/c.md is not absolute on Windows
	// (SOH-760).
	bare := filepath.Join(dir, "a", "b", "c.md")
	for _, tc := range []struct{ name, body, want string }{
		{name: "quoted", body: "Previous: `" + abs + "`", want: abs},
		{name: "bare", body: "Previous: " + bare, want: bare},
		{name: "relative", body: "Previous: ../prev.md"},
		{name: "fenced-then-real", body: "```\nPrevious: `" + other + "`\n```\nPrevious: `" + abs + "`", want: abs},
		{name: "fenced-only", body: "```\nPrevious: `" + other + "`\n```\n"},
		{name: "first-declaration", body: "Previous: `" + abs + "`\nPrevious: `" + other + "`", want: abs},
		{name: "invalid-first", body: "Previous: ../x.md\nPrevious: `" + abs + "`"},
		{name: "unclosed-quote", body: "Previous: `" + abs},
		{name: "empty", body: "Previous:"},
		{name: "indented", body: " Previous: `" + abs + "`"},
		{name: "lowercase", body: "previous: `" + abs + "`"},
		{name: "review-is-not-previous", body: "Review: `" + abs + "`"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := dispatch.DeclaredPrevious(tc.body); got != tc.want {
				t.Fatalf("DeclaredPrevious(%q) = %q, want %q", tc.body, got, tc.want)
			}
		})
	}
}

// E3: a bad Previous: path warns in the lint, never refuses — the same
// contract as Review:.
func TestSoh618PreviousLintWarns(t *testing.T) {
	wellFormed := "# Goal\nDo it.\n# Expected result\nTests pass.\n# Owned files\n- src/a.go\n# Forbidden\nNo commit/push.\n# Report\nWrite the report.\n## Checklist\n- [ ] one\n"
	writeBrief := func(t *testing.T, body string) string {
		t.Helper()
		file := filepath.Join(t.TempDir(), "brief.md")
		if err := os.WriteFile(file, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		return file
	}
	ctx := &core.Config{Entries: map[string]core.ConfigEntry{}}

	t.Run("a relative Previous: path warns is-not-an-absolute-path", func(t *testing.T) {
		file := writeBrief(t, wellFormed+"Previous: ../prev.md\n")
		got := dispatch.BriefLintFindings(file, ctx, platform.Env{}, dispatch.BriefLintOptions{})
		want := "brief " + file + " has a Previous: line that is not an absolute path: ../prev.md"
		if len(got.Warnings) != 1 || got.Warnings[0] != want {
			t.Fatalf("warnings = %#v, want exactly %#v", got.Warnings, want)
		}
		if got.MissingMessage != "" {
			t.Fatalf("a relative Previous: path must not refuse: %q", got.MissingMessage)
		}
	})
	t.Run("an absent Previous: file warns names-a-file-that-does-not-exist", func(t *testing.T) {
		absent := filepath.Join(t.TempDir(), "absent.md")
		file := writeBrief(t, wellFormed+"Previous: `"+absent+"`\n")
		got := dispatch.BriefLintFindings(file, ctx, platform.Env{}, dispatch.BriefLintOptions{})
		want := "brief " + file + " has a Previous: line that names a file that does not exist: " + absent
		if len(got.Warnings) != 1 || got.Warnings[0] != want {
			t.Fatalf("warnings = %#v, want exactly %#v", got.Warnings, want)
		}
		if got.MissingMessage != "" {
			t.Fatalf("an absent Previous: file must not refuse: %q", got.MissingMessage)
		}
	})
	t.Run("a valid Previous: path warns nothing and needs no Class variants", func(t *testing.T) {
		previous := filepath.Join(t.TempDir(), "previous.md")
		if err := os.WriteFile(previous, []byte("# Report\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		file := writeBrief(t, wellFormed+"Previous: `"+previous+"`\n")
		got := dispatch.BriefLintFindings(file, ctx, platform.Env{}, dispatch.BriefLintOptions{})
		if len(got.Warnings) != 0 {
			t.Fatalf("warnings = %#v, want none", got.Warnings)
		}
		if got.MissingMessage != "" {
			t.Fatalf("a Previous:-only brief must not refuse (no Class variants duty): %q", got.MissingMessage)
		}
	})
	t.Run("strict mode warns but never refuses for Previous:", func(t *testing.T) {
		file := writeBrief(t, wellFormed+"Previous: ../prev.md\n")
		got := dispatch.BriefLintFindings(file, ctx, platform.Env{"SOHO_BRIEF_LINT": "strict"}, dispatch.BriefLintOptions{})
		if got.MissingMessage != "" {
			t.Fatalf("strict must not turn the Previous: warning into a refusal: %q", got.MissingMessage)
		}
		want := "brief " + file + " has a Previous: line that is not an absolute path: ../prev.md"
		if len(got.Warnings) != 1 || got.Warnings[0] != want {
			t.Fatalf("warnings = %#v, want exactly %#v", got.Warnings, want)
		}
	})
	t.Run("a fenced Previous: line warns nothing", func(t *testing.T) {
		file := writeBrief(t, wellFormed+"```\nPrevious: ../prev.md\n```\n")
		got := dispatch.BriefLintFindings(file, ctx, platform.Env{}, dispatch.BriefLintOptions{})
		for _, warning := range got.Warnings {
			if strings.Contains(warning, "Previous:") {
				t.Fatalf("a fenced Previous: line warned: %#v", got.Warnings)
			}
		}
	})
	t.Run("Review: warning is unchanged beside a valid Previous: (E2)", func(t *testing.T) {
		previous := filepath.Join(t.TempDir(), "previous.md")
		if err := os.WriteFile(previous, []byte("# Report\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		body := wellFormed + "Previous: `" + previous + "`\nReview: ../review.md\n## Class variants\n- F1.1: the Review: warning keeps its behavior\n"
		file := writeBrief(t, body)
		got := dispatch.BriefLintFindings(file, ctx, platform.Env{}, dispatch.BriefLintOptions{})
		want := "brief " + file + " has a Review: line that is not an absolute path: ../review.md"
		if len(got.Warnings) != 1 || got.Warnings[0] != want {
			t.Fatalf("warnings = %#v, want exactly %#v", got.Warnings, want)
		}
	})
}
