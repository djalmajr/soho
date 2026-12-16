package dispatch

import (
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/platform"
)

// SOH-748: an amendment carries the soho paths block, the PathsOnly lint
// runs the SOH-602 warning, a Forbidden: label makes its following items
// candidates, and an invalid copies_dir is named in the block.

func soh748PathsBlock(reportDir, copies string) string {
	return fmt.Sprintf("- Soho paths that stay allowed whatever the brief's Forbidden says:\n  - the report directory `%s`;\n  - mutation copies under `%s`;\n  - `.tmp/<task>/` inside the worktree.\n", reportDir, copies)
}

func TestSoh748AmendmentCarriesPathsBlock(t *testing.T) {
	root := t.TempDir()
	copiesDir := filepath.Join(root, "my-copies")
	report := filepath.Join(root, "reports", "r.md")
	env := composeEnv(t)
	env["TMPDIR"] = filepath.Join(root, "tmpdir")
	ctx := &core.Config{Entries: map[string]core.ConfigEntry{
		"copies_dir": {Value: copiesDir},
	}}
	want := soh748PathsBlock(filepath.Dir(report), copiesDir)
	for _, role := range []string{"implementer", "reviewer"} {
		amend := ComposeAmendment("# Amend\nFix it.\n", report, "", role, ctx, env, "codex", "", "", false)
		if !strings.Contains(amend, want) {
			t.Fatalf("role %s: amendment missing the paths block %q:\n%s", role, want, amend)
		}
		if idx := strings.Index(amend, want); idx < strings.Index(amend, "# Amendment") || idx > strings.Index(amend, "# Amend\nFix it.") {
			t.Fatalf("role %s: paths block must sit before the amendment text:\n%s", role, amend)
		}
		if strings.Count(amend, "Soho paths that stay allowed") != 1 {
			t.Fatalf("role %s: paths block repeated:\n%s", role, amend)
		}
	}
	// A role that neither edits nor reviews gets no block, as on a full brief.
	amend := ComposeAmendment("# Amend\nFix it.\n", report, "", "scouter", ctx, env, "codex", "", "", false)
	if strings.Contains(amend, "Soho paths that stay allowed") {
		t.Fatalf("scouter amendment carries the edit/review paths block:\n%s", amend)
	}
}

func TestSoh748PathsOnlyLintWarnsForbiddenTmp(t *testing.T) {
	ctx := &core.Config{Entries: map[string]core.ConfigEntry{}}
	count := func(warnings []string) int {
		n := 0
		for _, w := range warnings {
			if strings.Contains(w, "a Forbidden line denies a path soho needs") {
				n++
			}
		}
		return n
	}
	body := "# Goal\nDo it.\n# Expected result\nTests pass.\n# Owned files\nsrc/a.go\n# Forbidden\nTemporaries only in .tmp/, never /tmp.\n# Report\nWrite the report.\n## Checklist\n- [ ] one\n"
	file := soh568LintBrief(t, body)
	if n := count(BriefLintFindings(file, ctx, platform.Env{}, BriefLintOptions{PathsOnly: true}).Warnings); n != 1 {
		t.Fatalf("PathsOnly lint of an amendment forbidding /tmp: paths warnings=%d want 1", n)
	}
	// The full lint warns once too (no double from the two call sites).
	if n := count(BriefLintFindings(file, ctx, platform.Env{}, BriefLintOptions{}).Warnings); n != 1 {
		t.Fatalf("full lint: paths warnings=%d want 1", n)
	}
	// A benign Forbidden under PathsOnly stays silent.
	clean := soh568LintBrief(t, strings.Replace(body, "Temporaries only in .tmp/, never /tmp.", "No commit/push.", 1))
	if n := count(BriefLintFindings(clean, ctx, platform.Env{}, BriefLintOptions{PathsOnly: true}).Warnings); n != 0 {
		t.Fatalf("PathsOnly lint with a benign Forbidden warned %d time(s)", n)
	}
}

func TestSoh748ForbiddenLabelListWarns(t *testing.T) {
	ctx := &core.Config{Entries: map[string]core.ConfigEntry{}}
	count := func(body string) int {
		file := soh568LintBrief(t, body)
		n := 0
		for _, w := range BriefLintFindings(file, ctx, platform.Env{}, BriefLintOptions{}).Warnings {
			if strings.Contains(w, "a Forbidden line denies a path soho needs") {
				n++
			}
		}
		return n
	}
	head := "# Goal\nDo it.\n# Expected result\nTests pass.\n# Owned files\nsrc/a.go\n"
	tail := "# Report\nWrite the report.\n## Checklist\n- [ ] one\n"
	cases := []struct {
		name string
		body string
		want int
	}{
		{
			"label alone, list item follows",
			head + "Forbidden:\n- never /tmp for temporaries.\n" + tail,
			1,
		},
		{
			"blank line between label and item",
			head + "Forbidden:\n\n- never /tmp for temporaries.\n" + tail,
			1,
		},
		{
			"bullet label alone, list item follows",
			head + "- Forbidden:\n- never /tmp for temporaries.\n" + tail,
			1,
		},
		{
			"same text not under a forbidden label",
			"# Goal\nTemporaries: never /tmp for temporaries.\n# Expected result\nTests pass.\n# Owned files\nsrc/a.go\n# Forbidden\nNo commit/push.\n" + tail,
			0,
		},
		{
			"a positive label ends the label scope",
			head + "Forbidden:\n- src/x.go\nOwned:\n- never /tmp for temporaries.\n" + tail,
			0,
		},
		{
			"a heading ends the label scope",
			"# Goal\nDo it.\nForbidden:\n- src/x.go\n# Expected result\nTests pass.\n# Owned files\nsrc/a.go\n# Report\n- never /tmp for temporaries.\n## Checklist\n- [ ] one\n",
			0,
		},
		{
			"label line itself denying a path still warns",
			head + "- Forbidden: never /tmp for temporaries.\n" + tail,
			1,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := count(tc.body); got != tc.want {
				t.Fatalf("paths warnings=%d want %d\nbody:\n%s", got, tc.want, tc.body)
			}
		})
	}
}

func TestSoh748InvalidCopiesDirNamesKey(t *testing.T) {
	roleFile := soh568RoleFile(t)
	root := t.TempDir()
	tmpdir := filepath.Join(root, "resolved-tmp")
	report := filepath.Join(root, "reports", "r.md")
	env := composeEnv(t)
	env["TMPDIR"] = tmpdir

	// Invalid copies_dir: the block names the key and the CopiesParent
	// reason, and never points at TMPDIR.
	invalidCtx := &core.Config{Entries: map[string]core.ConfigEntry{
		"copies_dir": {Value: "relative/copies"},
	}}
	for name, prompt := range map[string]string{
		"brief":     ComposePrompt(roleFile, "implementer", "worker", "# Goal\nDo it.\n", report, invalidCtx, env, "codex", "", "", false),
		"amendment": ComposeAmendment("# Amend\nFix it.\n", report, "", "implementer", invalidCtx, env, "codex", "", "", false),
	} {
		for _, want := range []string{"`copies_dir` is invalid", "must be absolute or start with ~/", "the report directory `" + filepath.Dir(report) + "`", ".tmp/<task>/"} {
			if !strings.Contains(prompt, want) {
				t.Fatalf("%s with invalid copies_dir: block missing %q:\n%s", name, want, prompt)
			}
		}
		if strings.Contains(prompt, tmpdir) || strings.Contains(prompt, "mutation copies under `") {
			t.Fatalf("%s with invalid copies_dir: block still points at a copies location:\n%s", name, prompt)
		}
	}

	// A valid copies_dir keeps today's block byte for byte.
	copiesDir := filepath.Join(root, "my-copies")
	validCtx := &core.Config{Entries: map[string]core.ConfigEntry{
		"copies_dir": {Value: copiesDir},
	}}
	prompt := ComposePrompt(roleFile, "implementer", "worker", "# Goal\nDo it.\n", report, validCtx, env, "codex", "", "", false)
	if !strings.Contains(prompt, soh748PathsBlock(filepath.Dir(report), copiesDir)) {
		t.Fatalf("valid copies_dir: block changed:\n%s", prompt)
	}
	if strings.Contains(prompt, "copies_dir` is invalid") {
		t.Fatalf("valid copies_dir reported invalid:\n%s", prompt)
	}

	// An unset copies_dir keeps today's block byte for byte (TMPDIR).
	unsetCtx := &core.Config{Entries: map[string]core.ConfigEntry{}}
	prompt = ComposePrompt(roleFile, "implementer", "worker", "# Goal\nDo it.\n", report, unsetCtx, env, "codex", "", "", false)
	if !strings.Contains(prompt, soh748PathsBlock(filepath.Dir(report), tmpdir)) {
		t.Fatalf("unset copies_dir: block changed:\n%s", prompt)
	}
}
