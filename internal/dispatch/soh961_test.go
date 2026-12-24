package dispatch

// SOH-961 and SOH-924 in the brief lint: the finding rides the channel that
// warns under warn and refuses under strict.

import (
	"fmt"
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
		{"comma list", "dir/a.go, b.go, c.go", "'- `dir/a.go`' '- `dir/b.go`' '- `dir/c.go`'"},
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
	if !strings.Contains(got.MissingMessage, "'dir/ (test files)' is not one path alone") || !strings.Contains(got.MissingMessage, "'- `dir/*test*`'") {
		t.Fatalf("MissingMessage = %q", got.MissingMessage)
	}
}

// Lines outside a list: the lint asks for a list and never refuses, and a
// sentence that names a file is silent and adds no path to any reader.
func TestSoh961OwnedLinesOutsideAList(t *testing.T) {
	repo, env := scopeFixtureRepo(t, map[string]string{"dir/a.go": "x", "dir/b.go": "x", "dir/main_test.go": "x"})
	lint := func(section string) BriefLintResult {
		t.Helper()
		file, _ := scopeFixtureBrief(t, repo, []string{"dir/a.go"}, nil)
		raw, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Count(string(raw), "- dir/a.go\n") != 1 {
			t.Fatalf("fixture changed: %s", raw)
		}
		if err := os.WriteFile(file, []byte(strings.Replace(string(raw), "- dir/a.go\n", section+"\n", 1)), 0o600); err != nil {
			t.Fatal(err)
		}
		return BriefLintFindings(file, scopeLintCtx(), env, BriefLintOptions{})
	}
	env["SOHO_BRIEF_LINT"] = "strict"
	got := lint("dir/a.go\n`dir/b.go`")
	if all := strings.Join(got.Warnings, "\n"); !strings.Contains(all, "the section has no list") || !strings.Contains(all, "'- `dir/a.go`' '- `dir/b.go`'") {
		t.Fatalf("warnings = %q, want the request for a list", got.Warnings)
	}
	if got.MissingMessage != "" || len(got.UnseenPaths) != 0 {
		t.Fatalf("strict refuses: %q %q", got.MissingMessage, got.UnseenPaths)
	}
	got = lint("- dir/a.go\n\nDo not edit `dir/main_test.go`: another worker owns it.")
	if all := got.MissingMessage + strings.Join(got.Warnings, "\n"); strings.Contains(all, "Owned files:") || strings.Contains(all, "main_test") {
		t.Fatalf("the sentence was read: %q", all)
	}
	body := "Read-only: dir/main_test.go\n\n## Owned files\n- dir/a.go\n\nDo not edit `dir/main_test.go`.\n"
	if facts := briefSliceSizeFacts(body, nil, repo); facts.Paths != 1 {
		t.Errorf("slice size counts %d paths, want 1", facts.Paths)
	}
	if owned := scopeOwnedItems(body, nil, repo); strings.Join(owned, "|") != "dir/a.go" {
		t.Errorf("scope check reads %q", owned)
	}
	if faults := readOnlyLintFindings("b.md", body, nil, repo); len(faults) != 0 {
		t.Errorf("read-only overlap: %q", faults)
	}
}

// An inherited section passes on its items, not its sentences.
func TestSoh961OwnedInheritDropsProse(t *testing.T) {
	entries, _ := inheritOwnedEntries("## Owned files\n- `dir/a.go`,\n  `dir/b.go`\n\nOnly `dir/c.go` has another owner.\ndir/d.go\n", nil)
	if got := strings.Join(entries, "|"); got != "- `dir/a.go`, `dir/b.go`" {
		t.Fatalf("entries = %q", got)
	}
}

// The exact title wins in the target of an inherit and in the brief that
// holds the directive.
func TestSoh961OwnedInheritTakesTheExactTitle(t *testing.T) {
	two := "## Arquivos (lidos)\n- %s\n## Owned files\n- %s\n"
	entries, _ := inheritOwnedEntries(fmt.Sprintf(two, "dir/b.go", "dir/a.go"), nil)
	if got := strings.Join(entries, "|"); got != "- dir/a.go" {
		t.Fatalf("entries = %q", got)
	}
	body := fmt.Sprintf(two, "inherit: /x/no.md", "inherit: /x/yes.md")
	found := inheritPathDirectives(body, nil)
	if len(found) != 1 || found[0].target != "/x/yes.md" || strings.Split(body, "\n")[found[0].line] != "- inherit: /x/yes.md" {
		t.Fatalf("directives = %+v", found)
	}
}

// An amendment with a heading that nobody reads gets one warning, never a
// refusal.
func TestSoh961OwnedUnreadHeadingIsNamedOnce(t *testing.T) {
	repo, env := scopeFixtureRepo(t, map[string]string{"dir/a.go": "x"})
	env["SOHO_BRIEF_LINT"] = "strict"
	lint := func(heading string) BriefLintResult {
		file := filepath.Join(repo, "amend.md")
		if err := os.WriteFile(file, []byte(heading+"\n- dir/a.go\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		return BriefLintFindings(file, scopeLintCtx(), env, BriefLintOptions{PathsOnly: true})
	}
	got := lint("## Owned files added by this amendment")
	all := strings.Join(got.Warnings, "\n")
	if strings.Count(all, "'Owned files added by this amendment' is not read") != 1 || !strings.Contains(all, "title it 'Owned files'") || got.MissingMessage != "" || len(got.UnseenPaths) != 0 {
		t.Fatalf("findings = %+v", got)
	}
	for _, heading := range []string{"## Owned files", "## Owned by another worker"} {
		if all := strings.Join(lint(heading).Warnings, "\n"); strings.Contains(all, "is not read") {
			t.Errorf("%s: %s", heading, all)
		}
	}
}
