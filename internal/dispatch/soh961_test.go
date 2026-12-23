package dispatch

// SOH-961 and SOH-924 in the brief lint: the finding rides the channel that
// warns under warn and refuses under strict.

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSoh961OwnedLintModes(t *testing.T) {
	repo, env := scopeFixtureRepo(t, map[string]string{"dir/a.go": "x", "dir/b.go": "x", "dir/c.go": "x", "dir/a_test.go": "x", "other/b.go": "x"})
	for _, tc := range []struct{ name, item, want string }{
		{"qualifier", "dir/ (test files)", "Owned files: 'dir/ (test files)' is not one path alone; soho reads: dir/ (the whole folder)"},
		{"prose", "dir/ only the tests", "'dir/ only the tests' is not one path alone"},
		{"comma list", "dir/a.go, b.go, c.go", "'- dir/a.go' '- dir/b.go' '- dir/c.go'"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			file, _ := scopeFixtureBrief(t, repo, []string{tc.item}, nil)
			for _, mode := range []string{"warn", "strict"} {
				env["SOHO_BRIEF_LINT"] = mode
				got := BriefLintFindings(file, scopeLintCtx(), env, BriefLintOptions{})
				if got.Mode != mode || strings.Count(got.MissingMessage, tc.want) != 1 {
					t.Fatalf("%s: MissingMessage = %q, want %q once", mode, got.MissingMessage, tc.want)
				}
				// The names the list resolved in dir/ get no root-relative message.
				if all := got.MissingMessage + strings.Join(got.Warnings, "\n"); strings.Contains(all, "ambiguous") || strings.Contains(all, "resolved to") {
					t.Fatalf("%s: a second message contradicts the finding: %q", mode, all)
				}
			}
			env["SOHO_BRIEF_LINT"] = "warn"
			for name, options := range map[string]BriefLintOptions{"read-only": {ReadOnly: true}, "amendment": {PathsOnly: true}} {
				got := BriefLintFindings(file, scopeLintCtx(), env, options)
				if strings.Contains(got.MissingMessage, tc.want) || !strings.Contains(strings.Join(got.Warnings, "\n"), tc.want) {
					t.Fatalf("%s: want a plain warning; missing=%q warnings=%q", name, got.MissingMessage, got.Warnings)
				}
			}
			env["SOHO_BRIEF_LINT"] = "off"
			if got := BriefLintFindings(file, scopeLintCtx(), env, BriefLintOptions{}); got.MissingMessage != "" || len(got.Warnings) != 0 {
				t.Fatalf("off: %q %q", got.MissingMessage, got.Warnings)
			}
		})
	}
	env["SOHO_BRIEF_LINT"] = "strict"
	file, _ := scopeFixtureBrief(t, repo, []string{"dir/ — only the tests", "`dir/a.go`", "new tests"}, nil)
	if got := BriefLintFindings(file, scopeLintCtx(), env, BriefLintOptions{}); got.MissingMessage != "" {
		t.Fatalf("clean items refused: %q", got.MissingMessage)
	}
}

// `soho lint` without a worker knows no tree; the shape is still judged.
func TestSoh961OwnedLintWithoutTree(t *testing.T) {
	root := t.TempDir()
	brief := filepath.Join(root, "brief.md")
	if err := os.WriteFile(brief, []byte("# Owned files\n- dir/ (test files)\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, env := ownedLintTree(t)
	got := BriefLintFindings(brief, scopeLintCtx(), env, BriefLintOptions{})
	if !strings.Contains(got.MissingMessage, "'dir/ (test files)' is not one path alone") || !strings.Contains(got.MissingMessage, "'- dir/*test*'") {
		t.Fatalf("MissingMessage = %q", got.MissingMessage)
	}
}
