package dispatch

// SOH-634 review F3: neighboring variants of the bare-Owned-name
// resolution (root untracked file, the >10-candidate ellipsis, the read-only channel).

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestOwnedBareVariantBareRootUntrackedAmbiguous(t *testing.T) {
	repo, env := scopeFixtureRepo(t, map[string]string{"internal/a/x.go": "package a\n"})
	if err := os.WriteFile(filepath.Join(repo, "x.go"), []byte("package x\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	env["SOHO_BRIEF_LINT"] = "warn"
	file, _ := scopeFixtureBrief(t, repo, []string{"`x.go`"}, nil)
	got := BriefLintFindings(file, scopeLintCtx(), env, BriefLintOptions{})
	if !strings.Contains(got.MissingMessage, "candidates: x.go, internal/a/x.go") {
		t.Fatalf("untracked root + nested tracked: MissingMessage = %q", got.MissingMessage)
	}
}

func TestOwnedBareVariantBareManyCandidatesEllipsis(t *testing.T) {
	files := map[string]string{}
	for i := 0; i < 12; i++ {
		files[fmt.Sprintf("d%02d/x.go", i)] = "package x\n"
	}
	repo, env := scopeFixtureRepo(t, files)
	env["SOHO_BRIEF_LINT"] = "warn"
	file, _ := scopeFixtureBrief(t, repo, []string{"`x.go`"}, nil)
	got := BriefLintFindings(file, scopeLintCtx(), env, BriefLintOptions{})
	if !strings.Contains(got.MissingMessage, "d09/x.go") || !strings.Contains(got.MissingMessage, "…") {
		t.Fatalf("12 candidates must list 10 then …: %q", got.MissingMessage)
	}
	if strings.Contains(got.MissingMessage, "d10/x.go") {
		t.Fatalf("11th candidate must be elided: %q", got.MissingMessage)
	}
}

func TestOwnedBareVariantBareAmbiguousReadOnly(t *testing.T) {
	repo, env := scopeFixtureRepo(t, map[string]string{
		"internal/a/x.go": "package a\n",
		"internal/b/x.go": "package b\n",
	})
	env["SOHO_BRIEF_LINT"] = "strict"
	file, _ := scopeFixtureBrief(t, repo, []string{"`x.go`"}, nil)
	got := BriefLintFindings(file, scopeLintCtx(), env, BriefLintOptions{ReadOnly: true})
	if got.MissingMessage != "" {
		t.Fatalf("read-only must never fault: %q", got.MissingMessage)
	}
	found := false
	for _, warning := range got.Warnings {
		found = found || strings.Contains(warning, "ambiguous")
	}
	if !found {
		t.Fatalf("read-only ambiguous bare name must warn: %q", got.Warnings)
	}
}
