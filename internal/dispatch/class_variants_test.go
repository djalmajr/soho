package dispatch

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/platform"
)

// classVariantsBase is a full edit-role brief body with no finding of its
// own: every required section, one owned path and a no-git line.
const classVariantsBase = "# Goal\nDo the slice.\n# Expected result\nDone.\n# Owned files\n- internal/dispatch/class_variants.go\n# Forbidden\nNo commit/push.\n# Report\nWrite the report.\n## Checklist\n- [ ] one\n"

// classVariantsReviewFile writes an existing review file the Review: line can
// name, so the Review: path warnings stay out of these tests.
func classVariantsReviewFile(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "review.md")
	if err := os.WriteFile(path, []byte("findings: 2 (p0 0, p1 0, p2 2, p3 0) | verdict: fail\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// writeClassVariantsBrief writes one brief body to a fresh temporary file.
func writeClassVariantsBrief(t *testing.T, body string) string {
	t.Helper()
	file := filepath.Join(t.TempDir(), "brief.md")
	if err := os.WriteFile(file, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return file
}

// lintClassVariants runs BriefLintFindings on one brief body.
func lintClassVariants(t *testing.T, body string, env platform.Env, options BriefLintOptions) BriefLintResult {
	t.Helper()
	return BriefLintFindings(writeClassVariantsBrief(t, body), &core.Config{Entries: map[string]core.ConfigEntry{}}, env, options)
}

// TestBriefClassVariants is the focused result test of the SOH-534 rule: the
// diagnostic and its strict refusal for a missing, empty, malformed and
// duplicated section, the exemptions (no Review:, read-only role, paths-only
// amendment, lint off) and the unchanged legacy control.
func TestBriefClassVariants(t *testing.T) {
	fix := func(t *testing.T, section string) string {
		t.Helper()
		return classVariantsBase + "Review: `" + classVariantsReviewFile(t) + "`\n" + section
	}
	const example = "'- F2.1: correct owner still keeps its existing report'"

	t.Run("missing section warns and strict refuses with the same fault", func(t *testing.T) {
		file := writeClassVariantsBrief(t, fix(t, ""))
		ctx := &core.Config{Entries: map[string]core.ConfigEntry{}}
		warn := BriefLintFindings(file, ctx, platform.Env{}, BriefLintOptions{})
		strict := BriefLintFindings(file, ctx, platform.Env{"SOHO_BRIEF_LINT": "strict"}, BriefLintOptions{})
		for name, got := range map[string]BriefLintResult{"warn": warn, "strict": strict} {
			for _, want := range []string{"names a review but has no '## Class variants' section", "add the heading", example} {
				if !strings.Contains(got.MissingMessage, want) {
					t.Errorf("%s: MissingMessage = %q, want it to contain %q", name, got.MissingMessage, want)
				}
			}
			if len(got.Warnings) != 0 {
				t.Errorf("%s: warnings = %#v, want none from the base brief", name, got.Warnings)
			}
		}
		if warn.Mode != "warn" || strict.Mode != "strict" || warn.MissingMessage != strict.MissingMessage {
			t.Fatalf("warn/strict findings differ: warn=%#v strict=%#v", warn, strict)
		}
	})

	t.Run("empty section is refused", func(t *testing.T) {
		got := lintClassVariants(t, fix(t, "## Class variants\n\nNothing yet.\n"), platform.Env{}, BriefLintOptions{})
		if !strings.Contains(got.MissingMessage, "has no valid entry") || !strings.Contains(got.MissingMessage, example) {
			t.Fatalf("MissingMessage = %q, want the empty-section diagnostic with an example", got.MissingMessage)
		}
	})

	t.Run("valid entries pass", func(t *testing.T) {
		got := lintClassVariants(t, fix(t, "## Class variants\n- F1.1: owner report\n- F2.10: retry path\n"), platform.Env{}, BriefLintOptions{})
		if got.MissingMessage != "" || len(got.Warnings) != 0 {
			t.Fatalf("a valid section warned: MissingMessage=%q warnings=%#v", got.MissingMessage, got.Warnings)
		}
	})

	t.Run("malformed entries are each reported", func(t *testing.T) {
		section := "## Class variants\n- F0.1: zero finding\n- F1.0: zero variant\n- F01.1: leading zero\n- F1: no variant\n- F1.1 no colon\n- F1.1:   \n- f1.1: lowercase\n* F1.1: star bullet\n"
		got := lintClassVariants(t, fix(t, section), platform.Env{}, BriefLintOptions{})
		if n := strings.Count(got.MissingMessage, "is malformed"); n != 8 {
			t.Fatalf("MissingMessage = %q, want 8 malformed entries", got.MissingMessage)
		}
		if parsed := parseClassVariants(section); len(parsed.Variants) != 0 {
			t.Fatalf("malformed entries were accepted: %#v", parsed.Variants)
		}
	})

	t.Run("duplicate IDs are refused and the first entry is kept", func(t *testing.T) {
		section := "## Class variants\n- F1.1: first scenario\n- F1.1: second scenario\n"
		got := lintClassVariants(t, fix(t, section), platform.Env{}, BriefLintOptions{})
		if !strings.Contains(got.MissingMessage, "has duplicate ID F1.1") {
			t.Fatalf("MissingMessage = %q, want the duplicate-ID diagnostic", got.MissingMessage)
		}
		parsed := parseClassVariants(section)
		if len(parsed.Variants) != 1 || parsed.Variants[0].Scenario != "first scenario" {
			t.Fatalf("variants = %#v, want the first entry kept", parsed.Variants)
		}
	})

	t.Run("fenced examples are ignored", func(t *testing.T) {
		section := "## Class variants\n```text\n- F1.1: fenced example\n```\n- F2.1: real entry\n"
		got := lintClassVariants(t, fix(t, section), platform.Env{}, BriefLintOptions{})
		if got.MissingMessage != "" {
			t.Fatalf("fenced example with one real entry: MissingMessage = %q", got.MissingMessage)
		}
		if parsed := parseClassVariants(section); len(parsed.Variants) != 1 || parsed.Variants[0].ID() != "F2.1" {
			t.Fatalf("variants = %#v, want only F2.1", parsed.Variants)
		}
		// A heading that only appears in a fence is not a section.
		fenced := fix(t, "```text\n## Class variants\n- F1.1: fenced example\n```\n")
		if got := lintClassVariants(t, fenced, platform.Env{}, BriefLintOptions{}); !strings.Contains(got.MissingMessage, "has no '## Class variants' section") {
			t.Fatalf("a fenced heading satisfied the section: %q", got.MissingMessage)
		}
	})

	t.Run("another section is not read as part of this one", func(t *testing.T) {
		section := "## Neighbor cases\n- F9.9: outside before\n## Class variants\n- F1.1: inside\n## Other\n- F8.8: outside after\n"
		if parsed := parseClassVariants(section); len(parsed.Variants) != 1 || parsed.Variants[0].ID() != "F1.1" {
			t.Fatalf("variants = %#v, want only F1.1", parsed.Variants)
		}
	})

	t.Run("two sections are refused", func(t *testing.T) {
		section := "## Class variants\n- F1.1: one\n## Class variants\n- F2.1: two\n"
		got := lintClassVariants(t, fix(t, section), platform.Env{}, BriefLintOptions{})
		if !strings.Contains(got.MissingMessage, "has 2 '## Class variants' sections; keep exactly one") {
			t.Fatalf("MissingMessage = %q, want the two-sections diagnostic", got.MissingMessage)
		}
	})

	t.Run("a brief without Review: keeps the legacy behavior", func(t *testing.T) {
		got := lintClassVariants(t, classVariantsBase, platform.Env{}, BriefLintOptions{})
		if got.MissingMessage != "" || strings.Contains(strings.Join(got.Warnings, "\n"), "Class variants") {
			t.Fatalf("a first-pass brief got the fix-brief rule: %#v", got)
		}
	})

	t.Run("a read-only role is exempt", func(t *testing.T) {
		got := lintClassVariants(t, fix(t, ""), platform.Env{"SOHO_BRIEF_LINT": "strict"}, BriefLintOptions{ReadOnly: true})
		if strings.Contains(got.MissingMessage, "Class variants") {
			t.Fatalf("a read-only role got the fix-brief rule: %q", got.MissingMessage)
		}
	})

	t.Run("a paths-only amendment is exempt", func(t *testing.T) {
		got := lintClassVariants(t, fix(t, ""), platform.Env{"SOHO_BRIEF_LINT": "strict"}, BriefLintOptions{PathsOnly: true})
		if strings.Contains(got.MissingMessage, "Class variants") {
			t.Fatalf("a paths-only amendment got the fix-brief rule: %q", got.MissingMessage)
		}
	})

	t.Run("off has no diagnostic", func(t *testing.T) {
		got := lintClassVariants(t, fix(t, ""), platform.Env{"SOHO_BRIEF_LINT": "off"}, BriefLintOptions{})
		if got.Mode != "off" || got.MissingMessage != "" || len(got.Warnings) != 0 {
			t.Fatalf("off findings = %#v", got)
		}
	})
}

// TestBriefClassVariantsParse covers the entry grammar and the section
// boundaries the result test builds on: the accepted and refused line forms,
// the stable order of the parsed IDs, the heading spellings and levels, and
// the CRLF lines of a brief written on Windows.
func TestParseClassVariants(t *testing.T) {
	t.Run("entry grammar", func(t *testing.T) {
		for _, line := range []string{
			"- F1.1: owner report",
			"-   F2.10: keeps the retry path",
			"-\tF3.2: tab after the marker",
			"  - F4.5: indented bullet",
			"- F6.7: fix: nested: colons",
		} {
			entry, ok := parseClassVariantEntry(strings.TrimLeft(line, " \t"), 1)
			if !ok || entry.ID() == "" || entry.Scenario == "" {
				t.Errorf("%q was refused: %#v ok=%v", line, entry, ok)
			}
		}
		for _, line := range []string{
			"- F0.1: zero finding",
			"- F1.0: zero variant",
			"- F01.1: leading zero",
			"- F1.01: leading zero",
			"- F1: no variant",
			"- F1.1",
			"- F1.1:",
			"- F1.1:   ",
			"- f1.1: lowercase prefix",
			"* F1.1: star bullet",
			"+ F1.1: plus bullet",
			"-F1.1: no space after the bullet",
			"- F1.1x: suffix",
			"- F1.1 : space before the colon",
		} {
			if entry, ok := parseClassVariantEntry(line, 1); ok {
				t.Errorf("%q was accepted: %#v", line, entry)
			}
		}
	})

	t.Run("variant IDs keep the brief order and the first duplicate", func(t *testing.T) {
		parsed := parseClassVariants("## Class variants\n- F2.1: a\n- F1.2: b\n- F2.1: c\n")
		var ids []string
		for _, entry := range parsed.Variants {
			ids = append(ids, entry.ID())
		}
		if got := strings.Join(ids, ","); got != "F2.1,F1.2" {
			t.Fatalf("IDs = %s, want F2.1,F1.2", got)
		}
	})

	t.Run("heading spellings and levels", func(t *testing.T) {
		for _, heading := range []string{"## Class variants", "## CLASS VARIANTS", "## Class variants ##", "## Class variants #", "## Class variants  ###  "} {
			if parsed := parseClassVariants(heading + "\n- F1.1: x\n"); parsed.Sections != 1 || len(parsed.Variants) != 1 {
				t.Errorf("%q was not a section: %#v", heading, parsed)
			}
		}
		for _, heading := range []string{"# Class variants", "### Class variants", "#### Class variants", "## Class variants (from F2)", "## Class variants:", "## Class variantsX", "## Class variants##", "##Class variants", "Class variants"} {
			if parsed := parseClassVariants(heading + "\n- F1.1: x\n"); parsed.Sections != 0 || len(parsed.Variants) != 0 {
				t.Errorf("%q was a section: %#v", heading, parsed)
			}
		}
	})

	t.Run("the next heading at any level ends the section", func(t *testing.T) {
		for _, next := range []string{"# Next", "## Next", "### Details", "#### Deep", "##### Five", "###### Deeper"} {
			parsed := parseClassVariants("## Class variants\n- F1.1: kept\n" + next + "\n- F2.2: outside\n")
			if len(parsed.Variants) != 1 || parsed.Variants[0].ID() != "F1.1" {
				t.Errorf("%q did not end the section: %#v", next, parsed.Variants)
			}
		}
	})

	t.Run("a fenced heading neither opens nor ends the section", func(t *testing.T) {
		parsed := parseClassVariants("## Class variants\n```\n## Other\n```\n- F1.1: after the fenced heading\n")
		if len(parsed.Variants) != 1 || parsed.Variants[0].ID() != "F1.1" {
			t.Fatalf("variants = %#v, want the fenced heading ignored", parsed.Variants)
		}
		if parsed := parseClassVariants("```\n## Class variants\n```\n- F1.1: example\n"); parsed.Sections != 0 || len(parsed.Variants) != 0 {
			t.Fatalf("a fenced heading opened the section: %#v", parsed)
		}
	})

	t.Run("CRLF lines are read", func(t *testing.T) {
		parsed := parseClassVariants("## Class variants\r\n- F1.1: windows line\r\n")
		if len(parsed.Variants) != 1 || parsed.Variants[0].Scenario != "windows line" {
			t.Fatalf("variants = %#v, want the CRLF entry", parsed.Variants)
		}
	})
}
