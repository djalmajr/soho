package dispatch

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/platform"
)

// SOH-530: the mutation-claim coverage checker wired into normal brief lint.
// Every case goes through BriefLintFindings with a complete brief, so the
// coverage diagnostics are the only variable: eligible types (backend and
// security) are advisory in warn and strict, silent in off, for read-only
// roles and amendments, and no other type runs them.

// mutationClaimBrief builds a complete edit-role brief of typ: every standard
// section, the Type's own section, and the given Expected result and Mutations
// bodies.
func mutationClaimBrief(typ, expected, mutations string) string {
	own := ""
	switch typ {
	case "backend":
		own = "# Risk markers\n- [boundary] sizes\n- [lifetime] close\n- [shared] state\n- [identity] ids\n- [hostile] input\n"
	case "security":
		own = "# Input and response\n- request: one hostile header is rejected\n"
	case "ui":
		own = "# UI lifecycle\n- [async] loading\n- [test-env] no browser\n"
	}
	return "Type: " + typ + "\n" +
		"# Goal\nDo the slice.\n" +
		"# Expected result\n" + expected + "\n" +
		"# Owned files\n- internal/dispatch/lint.go\n" +
		"# Forbidden\nDo not commit/push.\n" +
		"# Report\nWrite it.\n" +
		"## Checklist\n- [ ] one\n" +
		own +
		"# Mutations\n" + mutations + "\n"
}

// runMutationClaimLint writes one brief and lints it.
func runMutationClaimLint(t *testing.T, ctx *core.Config, env platform.Env, options BriefLintOptions, body string) BriefLintResult {
	t.Helper()
	file := filepath.Join(t.TempDir(), "brief.md")
	if err := os.WriteFile(file, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return BriefLintFindings(file, ctx, env, options)
}

// coverageWarnings filters the diagnostics of the coverage check, so a test
// asserts on them without depending on the order of unrelated warnings.
func coverageWarnings(result BriefLintResult) []string {
	var out []string
	for _, warning := range result.Warnings {
		if strings.Contains(warning, "without a matching mutation") ||
			strings.Contains(warning, "only the retained ones were checked") ||
			strings.Contains(warning, "the rest were not inspected") {
			out = append(out, warning)
		}
	}
	return out
}

func TestBriefLintMutationClaims(t *testing.T) {
	emptyCtx := func() *core.Config { return &core.Config{Entries: map[string]core.ConfigEntry{}} }

	t.Run("eligible types with valid coverage warn nothing", func(t *testing.T) {
		for _, typ := range []string{"backend", "security"} {
			body := mutationClaimBrief(typ, "- [E1] lock released\n- [E2] error path", "- [E2] return early on error\n- [E1] release before cleanup")
			got := runMutationClaimLint(t, emptyCtx(), platform.Env{}, BriefLintOptions{}, body)
			if len(got.Warnings) != 0 || got.MissingMessage != "" {
				t.Fatalf("%s valid coverage findings = %#v", typ, got)
			}
		}
	})

	t.Run("ineligible type is not checked", func(t *testing.T) {
		for _, typ := range []string{"ui", "docs", "review", "mechanical"} {
			body := mutationClaimBrief(typ, "- [E1] a", "- [E2] unrelated")
			got := runMutationClaimLint(t, emptyCtx(), platform.Env{}, BriefLintOptions{}, body)
			if warnings := coverageWarnings(got); len(warnings) != 0 {
				t.Fatalf("%s coverage warnings = %q", typ, warnings)
			}
		}
	})

	t.Run("wrong ID names the result line and canonical ID only", func(t *testing.T) {
		// The claim text is hostile-looking and must never be echoed or run.
		body := mutationClaimBrief("backend", "- [E1] $(touch /tmp/soh530-pwned)", "- [E2] release")
		got := runMutationClaimLint(t, emptyCtx(), platform.Env{}, BriefLintOptions{}, body)
		warnings := coverageWarnings(got)
		if len(warnings) != 1 {
			t.Fatalf("coverage warnings = %q", warnings)
		}
		if !strings.Contains(warnings[0], "line 5 [E1]") {
			t.Fatalf("warning does not identify the original line and ID: %q", warnings[0])
		}
		if strings.Contains(warnings[0], "touch") || strings.Contains(warnings[0], "pwned") {
			t.Fatalf("warning prints claim text: %q", warnings[0])
		}
		if got.MissingMessage != "" {
			t.Fatalf("advisory check refused: %q", got.MissingMessage)
		}
	})

	t.Run("unstructured result gets the labelling hint", func(t *testing.T) {
		body := mutationClaimBrief("backend", "The lock must be released.", "- [E1] release")
		got := runMutationClaimLint(t, emptyCtx(), platform.Env{}, BriefLintOptions{}, body)
		warnings := coverageWarnings(got)
		if len(warnings) != 1 {
			t.Fatalf("coverage warnings = %q", warnings)
		}
		for _, fragment := range []string{"line 5", "unlabelled", "give it and its mutation the same [E<n>] ID"} {
			if !strings.Contains(warnings[0], fragment) {
				t.Fatalf("warning %q lacks %q", warnings[0], fragment)
			}
		}
	})

	t.Run("aliases reach the result section", func(t *testing.T) {
		body := strings.Replace(mutationClaimBrief("backend", "- [E1] a", "- [E2] unrelated"), "# Expected result", "# Entrega", 1)
		ctx := defaultsCtx(t, map[string]string{"brief_lint_aliases": "Expected result=Entrega"})
		got := runMutationClaimLint(t, ctx, platform.Env{}, BriefLintOptions{}, body)
		warnings := coverageWarnings(got)
		if len(warnings) != 1 || !strings.Contains(warnings[0], "line 5 [E1]") {
			t.Fatalf("aliased coverage warnings = %q", warnings)
		}
		// Control: without the alias the heading is unknown, so no claim is
		// inventoried and the missing-section message carries the fault.
		control := runMutationClaimLint(t, emptyCtx(), platform.Env{}, BriefLintOptions{}, body)
		if warnings := coverageWarnings(control); len(warnings) != 0 {
			t.Fatalf("control coverage warnings = %q", warnings)
		}
		if !strings.Contains(control.MissingMessage, "[Expected result]") {
			t.Fatalf("control missing message = %q", control.MissingMessage)
		}
	})

	t.Run("strict stays advisory and off is silent", func(t *testing.T) {
		body := mutationClaimBrief("backend", "- [E1] a", "- [E2] unrelated")
		warn := runMutationClaimLint(t, emptyCtx(), platform.Env{}, BriefLintOptions{}, body)
		strict := runMutationClaimLint(t, emptyCtx(), platform.Env{"SOHO_BRIEF_LINT": "strict"}, BriefLintOptions{}, body)
		off := runMutationClaimLint(t, emptyCtx(), platform.Env{"SOHO_BRIEF_LINT": "off"}, BriefLintOptions{}, body)
		for name, got := range map[string]BriefLintResult{"warn": warn, "strict": strict} {
			warnings := coverageWarnings(got)
			if len(warnings) != 1 || !strings.Contains(warnings[0], "line 5 [E1]") {
				t.Fatalf("%s coverage warnings = %q", name, warnings)
			}
			if got.MissingMessage != "" {
				t.Fatalf("%s refused the advisory check: %q", name, got.MissingMessage)
			}
		}
		if len(off.Warnings) != 0 || off.MissingMessage != "" {
			t.Fatalf("off findings = %#v", off)
		}
	})

	t.Run("read-only role and amendment are silent", func(t *testing.T) {
		body := mutationClaimBrief("backend", "- [E1] a", "- [E2] unrelated")
		for name, options := range map[string]BriefLintOptions{"read-only": {ReadOnly: true}, "amendment": {PathsOnly: true}} {
			got := runMutationClaimLint(t, emptyCtx(), platform.Env{}, options, body)
			if warnings := coverageWarnings(got); len(warnings) != 0 {
				t.Fatalf("%s coverage warnings = %q", name, warnings)
			}
		}
	})

	t.Run("sole valid n/a keeps its meaning", func(t *testing.T) {
		body := mutationClaimBrief("backend", "n/a: no behavior changed", "n/a: no rule worth mutating")
		got := runMutationClaimLint(t, emptyCtx(), platform.Env{}, BriefLintOptions{}, body)
		if len(got.Warnings) != 0 || got.MissingMessage != "" {
			t.Fatalf("n/a findings = %#v", got)
		}
	})

	t.Run("existing section diagnostics are kept", func(t *testing.T) {
		body := strings.Replace(mutationClaimBrief("backend", "- [E1] a", "- [E1] x"), "# Mutations\n- [E1] x\n", "", 1)
		got := runMutationClaimLint(t, emptyCtx(), platform.Env{}, BriefLintOptions{}, body)
		found := false
		for _, warning := range got.Warnings {
			found = found || strings.Contains(warning, "has Type: backend and no '## Mutations' section")
		}
		if !found {
			t.Fatalf("the per-Type Mutations diagnostic is gone: %q", got.Warnings)
		}
		// The missing section is reported once: coverage adds no per-claim
		// duplicate when there is no Mutations inventory to link against.
		if warnings := coverageWarnings(got); len(warnings) != 0 {
			t.Fatalf("coverage duplicated the missing-section diagnostic: %q", warnings)
		}
	})

	t.Run("bound: a truncated mutation inventory hides its uninspected matches", func(t *testing.T) {
		var mutations []string
		for i := 2; i <= 65; i++ {
			mutations = append(mutations, fmt.Sprintf("- [E%d] mutation %d", i, i))
		}
		// The matching mutation is the 65th, past the inventory bound.
		mutations = append(mutations, "- [E1] mutation 1")
		body := mutationClaimBrief("backend", "- [E1] claim", strings.Join(mutations, "\n"))
		got := runMutationClaimLint(t, emptyCtx(), platform.Env{}, BriefLintOptions{}, body)
		warnings := coverageWarnings(got)
		if len(warnings) != 1 {
			t.Fatalf("coverage warnings = %q", warnings)
		}
		if !strings.Contains(warnings[0], "Mutations section has more than 64 entries") {
			t.Fatalf("bound not reported: %q", warnings[0])
		}
		if strings.Contains(warnings[0], "line 5") || strings.Contains(warnings[0], "[E1]") {
			t.Fatalf("an uninspected match is labelled absent: %q", warnings[0])
		}
	})

	t.Run("bound: a truncated claim inventory keeps precise misses", func(t *testing.T) {
		var claims []string
		for i := 1; i <= 65; i++ {
			claims = append(claims, fmt.Sprintf("- [E%d] behavior %d", i, i))
		}
		body := mutationClaimBrief("backend", strings.Join(claims, "\n"), "- [E1] mutation 1")
		got := runMutationClaimLint(t, emptyCtx(), platform.Env{}, BriefLintOptions{}, body)
		warnings := coverageWarnings(got)
		if len(warnings) != 2 {
			t.Fatalf("coverage warnings = %q", warnings)
		}
		if !strings.Contains(warnings[0], "Expected result section has more than 64 entries") {
			t.Fatalf("claim bound not reported first: %q", warnings[0])
		}
		for _, fragment := range []string{"line 6 [E2]", "line 7 [E3]", "line 8 [E4]", "… and 60 more"} {
			if !strings.Contains(warnings[1], fragment) {
				t.Fatalf("grouped warning %q lacks %q", warnings[1], fragment)
			}
		}
		if strings.Contains(warnings[1], "line 69") {
			t.Fatalf("an uninspected claim is reported: %q", warnings[1])
		}
	})

	t.Run("bound: the exact limit is complete", func(t *testing.T) {
		var claims, mutations []string
		for i := 1; i <= mutationClaimInventoryLimit; i++ {
			claims = append(claims, fmt.Sprintf("- [E%d] behavior %d", i, i))
			mutations = append(mutations, fmt.Sprintf("- [E%d] mutation %d", i, i))
		}
		body := mutationClaimBrief("backend", strings.Join(claims, "\n"), strings.Join(mutations, "\n"))
		got := runMutationClaimLint(t, emptyCtx(), platform.Env{}, BriefLintOptions{}, body)
		if warnings := coverageWarnings(got); len(warnings) != 0 {
			t.Fatalf("coverage warnings at the exact bound = %q", warnings)
		}
	})
}
