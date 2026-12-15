package dispatch

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/platform"
)

func soh427Write(t *testing.T, path, body string) string {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func soh427CompleteBrief(owned string) string {
	return "# Goal\nDo it.\n# Expected result\nDone.\n# Owned files\n" + owned + "\n# Forbidden\nNo commit or push.\n# Report\nDone.\n## Checklist\n- [ ] one\n"
}

func TestSoh427ExpandInheritPathOwned(t *testing.T) {
	root := t.TempDir()
	target := soh427Write(t, filepath.Join(root, "b1.md"), "# Brief\n## Owned files\n- `src/a.txt` — first\n- src/b.txt\n## Forbidden\nNo commit or push.\n")
	briefPath := filepath.Join(root, "brief.md")
	body := soh427CompleteBrief("- inherit: `" + target + "`\n- `src/own.txt`")
	soh427Write(t, briefPath, body)
	expanded, warnings, failures := ExpandInheritOwned(briefPath, body, nil)
	if len(failures) != 0 || len(warnings) != 0 {
		t.Fatalf("warnings=%q failures=%q", warnings, failures)
	}
	if strings.Contains(expanded, "inherit:") {
		t.Fatalf("expanded still has the directive:\n%s", expanded)
	}
	a := strings.Index(expanded, "- `src/a.txt`")
	b := strings.Index(expanded, "- src/b.txt")
	own := strings.Index(expanded, "- `src/own.txt`")
	if a < 0 || b < a || own < b {
		t.Fatalf("entries missing or out of order a=%d b=%d own=%d:\n%s", a, b, own, expanded)
	}
}

func TestSoh427ExpandNestedInheritDropped(t *testing.T) {
	root := t.TempDir()
	other := soh427Write(t, filepath.Join(root, "other.md"), "# Owned files\n- src/other.txt\n")
	target := soh427Write(t, filepath.Join(root, "b1.md"), "# Owned files\n- src/a.txt\n- inherit: "+other+"\n- inherit: previous brief\n- src/b.txt\n")
	briefPath := filepath.Join(root, "brief.md")
	body := soh427CompleteBrief("- inherit: " + target)
	expanded, warnings, failures := ExpandInheritOwned(briefPath, body, nil)
	if len(failures) != 0 {
		t.Fatalf("failures=%q", failures)
	}
	want := "brief " + briefPath + ": inherit target " + target + " itself inherits; that line was not followed"
	found := 0
	for _, w := range warnings {
		if w == want {
			found++
		}
	}
	if found != 1 {
		t.Fatalf("warnings=%q want exactly one %q", warnings, want)
	}
	if strings.Contains(expanded, "src/other.txt") || strings.Contains(expanded, "inherit:") {
		t.Fatalf("nested inherit leaked into expansion:\n%s", expanded)
	}
	if !strings.Contains(expanded, "- src/a.txt") || !strings.Contains(expanded, "- src/b.txt") {
		t.Fatalf("real entries missing:\n%s", expanded)
	}
}

func TestSoh427InheritFailures(t *testing.T) {
	root := t.TempDir()
	missing := filepath.Join(root, "missing.md")
	dirTarget := filepath.Join(root, "adir")
	if err := os.MkdirAll(dirTarget, 0o755); err != nil {
		t.Fatal(err)
	}
	noOwned := soh427Write(t, filepath.Join(root, "noowned.md"), "# Goal\nNo owned section here.\n")
	emptyOwned := soh427Write(t, filepath.Join(root, "empty.md"), "# Owned files\n\n# Forbidden\nNo commit or push.\n")
	overTarget := filepath.Join(root, "over.md")
	big := "# Owned files\n- src/a.txt\n<!--" + strings.Repeat("x", inheritMaxBytes) + "-->\n"
	soh427Write(t, overTarget, big)
	cases := []struct {
		name   string
		target string
		reason string
	}{
		{"relative", "relative/b1.md", "not absolute"},
		{"missing", missing, "cannot be read"},
		{"directory", dirTarget, "not a regular file"},
		{"no owned", noOwned, "has no Owned files entries"},
		{"empty owned", emptyOwned, "has no Owned files entries"},
		{"over limit", overTarget, "larger than 1 MiB"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			briefPath := filepath.Join(root, "brief-"+strings.ReplaceAll(tc.name, " ", "_")+".md")
			body := soh427CompleteBrief("- inherit: " + tc.target)
			soh427Write(t, briefPath, body)
			expanded, warnings, failures := ExpandInheritOwned(briefPath, body, nil)
			if len(failures) != 1 {
				t.Fatalf("failures=%q warnings=%q", failures, warnings)
			}
			want := "brief " + briefPath + ": inherit target " + tc.target + ": "
			if !strings.HasPrefix(failures[0], want) || !strings.Contains(failures[0], tc.reason) {
				t.Fatalf("failure=%q want prefix %q containing %q", failures[0], want, tc.reason)
			}
			if strings.Contains(expanded, "inherit:") {
				t.Fatalf("failed directive not removed:\n%s", expanded)
			}
			for _, mode := range []string{"warn", "strict"} {
				result := BriefLintFindings(briefPath, &core.Config{Entries: map[string]core.ConfigEntry{}}, platform.Env{"SOHO_BRIEF_LINT": mode}, BriefLintOptions{})
				if !strings.Contains(result.MissingMessage, failures[0]) {
					t.Fatalf("mode=%s MissingMessage=%q want it to contain %q (warnings=%q)", mode, result.MissingMessage, failures[0], result.Warnings)
				}
			}
		})
	}
}

func TestSoh427RefusesSymlinkInheritTarget(t *testing.T) {
	root := t.TempDir()
	real := soh427Write(t, filepath.Join(root, "real.md"), "# Owned files\n- src/a.txt\n")
	link := filepath.Join(root, "link.md")
	if err := os.Symlink(real, link); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	briefPath := filepath.Join(root, "brief.md")
	body := soh427CompleteBrief("- inherit: " + link)
	soh427Write(t, briefPath, body)
	expanded, _, failures := ExpandInheritOwned(briefPath, body, nil)
	if len(failures) != 1 || !strings.Contains(failures[0], "symlink") || !strings.Contains(failures[0], link) {
		t.Fatalf("failures=%q expanded:\n%s", failures, expanded)
	}
	result := BriefLintFindings(briefPath, &core.Config{Entries: map[string]core.ConfigEntry{}}, platform.Env{}, BriefLintOptions{})
	if !strings.Contains(result.MissingMessage, failures[0]) {
		t.Fatalf("lint MissingMessage=%q want %q", result.MissingMessage, failures[0])
	}
}

func TestSoh427InheritBoundaryExactLimitCRLFAndSpacedPath(t *testing.T) {
	root := t.TempDir()
	// Exactly 1 MiB with CRLF endings: accepted, entries decoded.
	head := "# Owned files\r\n- src/crlf.txt\r\n<!--"
	tail := "-->\r\n"
	pad := inheritMaxBytes - len(head) - len(tail)
	exact := filepath.Join(root, "exact.md")
	soh427Write(t, exact, head+strings.Repeat("x", pad)+tail)
	if info, err := os.Stat(exact); err != nil || info.Size() != inheritMaxBytes {
		t.Fatalf("exact fixture size=%v err=%v", info, err)
	}
	briefPath := filepath.Join(root, "brief.md")
	body := soh427CompleteBrief("- inherit: " + exact)
	expanded, warnings, failures := ExpandInheritOwned(briefPath, body, nil)
	if len(failures) != 0 || len(warnings) != 0 || !strings.Contains(expanded, "- src/crlf.txt") {
		t.Fatalf("failures=%q warnings=%q expanded head:\n%.400s", failures, warnings, expanded)
	}
	// A backticked path with spaces.
	spaced := soh427Write(t, filepath.Join(root, "dir with spaces", "b 1.md"), "# Owned files\n- src/spaced.txt\n")
	body2 := soh427CompleteBrief("- inherit: `" + spaced + "`")
	expanded2, _, failures2 := ExpandInheritOwned(briefPath, body2, nil)
	if len(failures2) != 0 || !strings.Contains(expanded2, "- src/spaced.txt") {
		t.Fatalf("failures=%q expanded:\n%s", failures2, expanded2)
	}
}

func TestSoh427LintValidInheritTarget(t *testing.T) {
	root := t.TempDir()
	target := soh427Write(t, filepath.Join(root, "b1.md"), "# Owned files\n- src/a.txt\n- src/b.txt\n- src/c.txt\n")
	briefPath := filepath.Join(root, "brief.md")
	soh427Write(t, briefPath, soh427CompleteBrief("- inherit: `"+target+"`"))
	result := BriefLintFindings(briefPath, &core.Config{Entries: map[string]core.ConfigEntry{}}, platform.Env{}, BriefLintOptions{})
	if strings.Contains(result.MissingMessage, "inherit target") {
		t.Fatalf("MissingMessage=%q", result.MissingMessage)
	}
	for _, w := range result.Warnings {
		if strings.Contains(w, "inherit") && strings.Contains(w, target) {
			t.Fatalf("unexpected inherit warning %q (all=%q)", w, result.Warnings)
		}
		if strings.Contains(w, "names no path") {
			t.Fatalf("inherit directive warned as naming no path: %q (all=%q)", w, result.Warnings)
		}
	}
	// Standalone lint counts the directive as one path.
	if sidecarSliceRecord == nil || sidecarSliceRecord.Paths != 1 {
		t.Fatalf("standalone slice record=%+v want 1 path", sidecarSliceRecord)
	}
	// The expanded text (dispatch) counts the three entries.
	expanded, _, failures := ExpandInheritOwned(briefPath, soh427CompleteBrief("- inherit: `"+target+"`"), nil)
	if len(failures) != 0 {
		t.Fatalf("failures=%q", failures)
	}
	result2 := BriefLintFindings(briefPath, &core.Config{Entries: map[string]core.ConfigEntry{}}, platform.Env{}, BriefLintOptions{ExpandedBody: expanded})
	if strings.Contains(result2.MissingMessage, "inherit target") {
		t.Fatalf("expanded MissingMessage=%q", result2.MissingMessage)
	}
	if sidecarSliceRecord == nil || sidecarSliceRecord.Paths != 3 {
		t.Fatalf("expanded slice record=%+v want 3 paths", sidecarSliceRecord)
	}
}

func TestSoh427PreviousBriefUnchanged(t *testing.T) {
	root := t.TempDir()
	briefPath := filepath.Join(root, "brief.md")
	body := soh427CompleteBrief("- inherit: previous brief")
	soh427Write(t, briefPath, body)
	expanded, warnings, failures := ExpandInheritOwned(briefPath, body, nil)
	if expanded != body || len(warnings) != 0 || len(failures) != 0 {
		t.Fatalf("expanded=%q warnings=%q failures=%q", expanded, warnings, failures)
	}
}

func TestSoh427SelfInheritConverges(t *testing.T) {
	root := t.TempDir()
	briefPath := filepath.Join(root, "brief.md")
	body := soh427CompleteBrief("- src/own.txt\n- inherit: " + briefPath)
	soh427Write(t, briefPath, body)
	expanded, warnings, failures := ExpandInheritOwned(briefPath, body, nil)
	if len(failures) != 0 {
		t.Fatalf("failures=%q warnings=%q", failures, warnings)
	}
	if strings.Contains(expanded, "inherit:") {
		t.Fatalf("self inherit not dropped:\n%s", expanded)
	}
	if !strings.Contains(expanded, "- src/own.txt") {
		t.Fatalf("own entry missing:\n%s", expanded)
	}
}

// F1: a target whose Owned heading is a configured brief_lint_aliases
// heading (Arquivos próprios, from the shipped defaults) expands; the
// alias must reach the target scan, not only the brief side.
func TestSoh427InheritAliasedTargetHeadingExpands(t *testing.T) {
	root := t.TempDir()
	target := soh427Write(t, filepath.Join(root, "b1.md"), "# Objetivo\nFazer.\n# Arquivos próprios\n- src/aliased.txt\n# Proibido\nSem commit.\n")
	briefPath := filepath.Join(root, "brief.md")
	body := soh427CompleteBrief("- inherit: " + target)
	soh427Write(t, briefPath, body)
	aliases, _ := ParseBriefLintAliases(shippedBriefLintDefaults(t)["brief_lint_aliases"])
	for _, mode := range []string{"warn", "strict"} {
		t.Run(mode, func(t *testing.T) {
			expanded, warnings, failures := ExpandInheritOwned(briefPath, body, aliases)
			if len(failures) != 0 || len(warnings) != 0 {
				t.Fatalf("mode=%s warnings=%q failures=%q", mode, warnings, failures)
			}
			if strings.Contains(expanded, "inherit:") || !strings.Contains(expanded, "- src/aliased.txt") {
				t.Fatalf("mode=%s expanded:\n%s", mode, expanded)
			}
			result := BriefLintFindings(briefPath, defaultsCtx(t, nil), platform.Env{"SOHO_BRIEF_LINT": mode}, BriefLintOptions{})
			if strings.Contains(result.MissingMessage, "inherit target") {
				t.Fatalf("mode=%s MissingMessage=%q", mode, result.MissingMessage)
			}
		})
	}
}

// F2a: the directive sits in the brief's second Owned section.
func TestSoh427InheritDirectiveInSecondOwnedSection(t *testing.T) {
	root := t.TempDir()
	target := soh427Write(t, filepath.Join(root, "b1.md"), "# Owned files\n- src/t1.txt\n")
	briefPath := filepath.Join(root, "brief.md")
	body := "# Goal\nDo it.\n# Owned files\n- src/own1.txt\n# Middle\ntext\n# Owned files\n- inherit: " + target + "\n- src/own2.txt\n# Forbidden\nNo commit or push.\n"
	soh427Write(t, briefPath, body)
	expanded, _, failures := ExpandInheritOwned(briefPath, body, nil)
	if len(failures) != 0 {
		t.Fatalf("failures=%q", failures)
	}
	if strings.Contains(expanded, "inherit:") {
		t.Fatalf("second-section directive not expanded:\n%s", expanded)
	}
	for _, want := range []string{"- src/own1.txt", "- src/t1.txt", "- src/own2.txt"} {
		if !strings.Contains(expanded, want) {
			t.Fatalf("expanded missing %q:\n%s", want, expanded)
		}
	}
	if !(strings.Index(expanded, "- src/own1.txt") < strings.Index(expanded, "- src/t1.txt") && strings.Index(expanded, "- src/t1.txt") < strings.Index(expanded, "- src/own2.txt")) {
		t.Fatalf("entries out of order:\n%s", expanded)
	}
}

// F2b: the target carries two Owned sections; both contribute, in order.
func TestSoh427InheritTargetSecondOwnedSection(t *testing.T) {
	root := t.TempDir()
	target := soh427Write(t, filepath.Join(root, "b1.md"), "# Owned files\n- src/t1.txt\n# Middle\ntext\n# Owned files\n- src/t2.txt\n# Forbidden\nNo commit or push.\n")
	briefPath := filepath.Join(root, "brief.md")
	body := soh427CompleteBrief("- inherit: " + target + "\n- src/own.txt")
	soh427Write(t, briefPath, body)
	// Brief directive in its second Owned section too, mirroring F2's fix shape.
	body2 := "# Goal\nDo it.\n# Owned files\n- src/own1.txt\n# Middle\ntext\n# Owned files\n- inherit: " + target + "\n# Forbidden\nNo commit or push.\n"
	expanded, _, failures := ExpandInheritOwned(briefPath, body2, nil)
	if len(failures) != 0 {
		t.Fatalf("failures=%q", failures)
	}
	if strings.Contains(expanded, "inherit:") {
		t.Fatalf("directive not expanded:\n%s", expanded)
	}
	for _, want := range []string{"- src/own1.txt", "- src/t1.txt", "- src/t2.txt"} {
		if !strings.Contains(expanded, want) {
			t.Fatalf("expanded missing %q:\n%s", want, expanded)
		}
	}
	if !(strings.Index(expanded, "- src/t1.txt") < strings.Index(expanded, "- src/t2.txt")) {
		t.Fatalf("target entries out of order:\n%s", expanded)
	}
	// The single-section brief form expands the same target entries.
	expanded1, _, failures1 := ExpandInheritOwned(briefPath, body, nil)
	if len(failures1) != 0 || !strings.Contains(expanded1, "- src/t1.txt") || !strings.Contains(expanded1, "- src/t2.txt") {
		t.Fatalf("single-section failures=%q expanded:\n%s", failures1, expanded1)
	}
}

// F4a: HTML guidance comments from the shipped template are not copied.
func TestSoh427InheritSkipsTemplateCommentEntries(t *testing.T) {
	root := t.TempDir()
	target := soh427Write(t, filepath.Join(root, "b1.md"), "# Owned files\n<!-- read-only roles (the reviewers, the inspector) may omit this section; the dispatch lint skips it for them -->\n<!-- One path per line, no brace expansion: `src/lib/{a,b}.ts` is two lines. -->\n- src/real.txt\n")
	briefPath := filepath.Join(root, "brief.md")
	body := soh427CompleteBrief("- inherit: " + target)
	soh427Write(t, briefPath, body)
	expanded, warnings, failures := ExpandInheritOwned(briefPath, body, nil)
	if len(failures) != 0 || len(warnings) != 0 {
		t.Fatalf("warnings=%q failures=%q", warnings, failures)
	}
	if strings.Contains(expanded, "<!--") {
		t.Fatalf("comment copied into expansion:\n%s", expanded)
	}
	if !strings.Contains(expanded, "- src/real.txt") {
		t.Fatalf("real entry missing:\n%s", expanded)
	}
}

// F4b: a target whose Owned section holds only comments has no entries.
func TestSoh427InheritCommentOnlyTargetHasNoEntries(t *testing.T) {
	root := t.TempDir()
	target := soh427Write(t, filepath.Join(root, "b1.md"), "# Owned files\n<!-- read-only roles (the reviewers, the inspector) may omit this section; the dispatch lint skips it for them -->\n<!-- One path per line, no brace expansion: `src/lib/{a,b}.ts` is two lines. -->\n")
	briefPath := filepath.Join(root, "brief.md")
	body := soh427CompleteBrief("- inherit: " + target)
	soh427Write(t, briefPath, body)
	_, _, failures := ExpandInheritOwned(briefPath, body, nil)
	if len(failures) != 1 || !strings.Contains(failures[0], "has no Owned files entries") {
		t.Fatalf("failures=%q", failures)
	}
	result := BriefLintFindings(briefPath, &core.Config{Entries: map[string]core.ConfigEntry{}}, platform.Env{}, BriefLintOptions{})
	if !strings.Contains(result.MissingMessage, failures[0]) {
		t.Fatalf("lint MissingMessage=%q want %q", result.MissingMessage, failures[0])
	}
}
