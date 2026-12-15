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
