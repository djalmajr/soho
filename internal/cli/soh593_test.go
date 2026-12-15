package cli

// SOH-593: `soho lint --aliases` lists the accepted section headings.

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/testutil"
)

func TestSoh593LintAliasesFlag(t *testing.T) {
	root := t.TempDir()
	skillDir, err := filepath.Abs(filepath.Join(packageDir, "..", "..", "skills", "soho"))
	if err != nil {
		t.Fatal(err)
	}
	oldCwd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(root); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.Chdir(oldCwd) }()
	for _, dir := range []string{"home", "config", "state"} {
		if err := os.Mkdir(filepath.Join(root, dir), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	env := platform.Env{
		"PATH":            testutil.HostPath(),
		"HOME":            filepath.Join(root, "home"),
		"XDG_CONFIG_HOME": filepath.Join(root, "config"),
		"SOHO_DIR":        filepath.Join(root, "state"),
		"SOHO_SKILL_DIR":  skillDir,
	}
	oldOut, oldErr := platform.Stdout, platform.Stderr
	var stdout, stderr bytes.Buffer
	platform.Stdout, platform.Stderr = &stdout, &stderr
	defer func() { platform.Stdout, platform.Stderr = oldOut, oldErr }()

	if code := Run([]string{"lint", "--aliases"}, env); code != 0 {
		t.Fatalf("lint --aliases: code=%d stderr=%q", code, stderr.String())
	}
	out := stdout.String()
	for _, want := range []string{
		"Goal: Goal, Objetivo, Meta",
		"Expected result: Expected result, Acceptance, Definition of done, Resultado esperado",
		"Owned files: Owned files, Owned, Arquivos",
		"Report: Report, Relatório",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("aliases output missing %q:\n%s", want, out)
		}
	}
	if stderr.Len() != 0 {
		t.Fatalf("lint --aliases wrote to stderr: %q", stderr.String())
	}
	// A repeated flag is a usage error, like the other lint flags.
	stdout.Reset()
	stderr.Reset()
	if code := Run([]string{"lint", "--aliases", "--aliases"}, env); code != 2 || stdout.Len() != 0 {
		t.Fatalf("repeated --aliases: code=%d stdout=%q stderr=%q", code, stdout.String(), stderr.String())
	}
}

// SOH-593/F3: the listing reveals the read-only Expected-result headings
// on their own line, and a dropped configured alias (empty or invalid)
// is named once on stderr instead of silently vanishing.
func TestSoh593FixLintAliasesReadOnlyAndDropped(t *testing.T) {
	root := t.TempDir()
	skillDir, err := filepath.Abs(filepath.Join(packageDir, "..", "..", "skills", "soho"))
	if err != nil {
		t.Fatal(err)
	}
	oldCwd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(root); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.Chdir(oldCwd) }()
	for _, dir := range []string{"home", "config", "state"} {
		if err := os.Mkdir(filepath.Join(root, dir), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	env := platform.Env{
		"PATH":                    testutil.HostPath(),
		"HOME":                    filepath.Join(root, "home"),
		"XDG_CONFIG_HOME":         filepath.Join(root, "config"),
		"SOHO_DIR":                filepath.Join(root, "state"),
		"SOHO_SKILL_DIR":          skillDir,
		"SOHO_BRIEF_LINT_ALIASES": "Goal=,Bogus",
	}
	oldOut, oldErr := platform.Stdout, platform.Stderr
	var stdout, stderr bytes.Buffer
	platform.Stdout, platform.Stderr = &stdout, &stderr
	defer func() { platform.Stdout, platform.Stderr = oldOut, oldErr }()
	if code := Run([]string{"lint", "--aliases"}, env); code != 0 {
		t.Fatalf("lint --aliases: code=%d stderr=%q", code, stderr.String())
	}
	out := stdout.String()
	wantLine := "Expected result (read-only roles): Questions, What to check, Perguntas, O que conferir"
	if !strings.Contains(out, wantLine+"\n") {
		t.Fatalf("aliases output missing own read-only line %q:\n%s", wantLine, out)
	}
	for _, dropped := range []string{"brief_lint_aliases: ignored 'Goal='", "brief_lint_aliases: ignored 'Bogus'"} {
		if n := strings.Count(stderr.String(), dropped); n != 1 {
			t.Fatalf("dropped alias %q named %d times on stderr, want 1: %q", dropped, n, stderr.String())
		}
	}
}

// SOH-593/F1: the dispatch scope reader reads the probe brief the way the
// lint and the audit do — [real.go] only.
func TestSoh593LintScopeReaderProbeBrief(t *testing.T) {
	body := "# Brief\n# Owned files\n- real.go\n- (só os campos novos do `dispatch.json`)\n# Report\nDone.\n"
	if got, want := ownedPathsIn(body, nil, "", false), []string{"real.go"}; strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("scope paths = %q, want %q", got, want)
	}
	variant := "# Brief\n# Owned files\n- `a.go` (note `b.go`)\n# Report\nDone.\n"
	if got, want := ownedPathsIn(variant, nil, "", false), []string{"a.go"}; strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("scope variant paths = %q, want %q", got, want)
	}
}
