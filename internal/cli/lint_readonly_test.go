package cli

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/testutil"
)

// SOH-287: `lint <brief> --role <read-only role>` reports the conflict the
// dispatch refuses (Type line and literal Owned files items, with the "None"
// exception); an edit role or no --role leaves the lint output unchanged.
func TestLintReadOnlyRoleReportsEditConflict(t *testing.T) {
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
		"SOHO_BRIEF_LINT": "warn",
	}
	run := func(args ...string) (int, string, string) {
		var stdout, stderr bytes.Buffer
		oldOut, oldErr := platform.Stdout, platform.Stderr
		platform.Stdout, platform.Stderr = &stdout, &stderr
		defer func() { platform.Stdout, platform.Stderr = oldOut, oldErr }()
		rc := Run(args, env)
		return rc, stdout.String(), stderr.String()
	}
	write := func(name, owned, typeLine string) string {
		p := filepath.Join(root, name)
		body := typeLine + "# Goal\nSurvey.\n# Expected result\nDone.\n# Owned files\n" + owned + "\n# Forbidden\nNo commit/push.\n# Report\nDone.\n## Checklist\n- [ ] one\nTest layers: unit\n"
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	listed := write("listed.md", "- internal/x.go", "")
	none := write("none.md", "Nenhum. Só leitura.", "")
	typed := write("typed.md", "None.", "Type: backend\n")

	// A listed path under a read-only role: the dispatch's conflict, exit 2.
	rc, out, errText := run("lint", listed, "--role", "scouter")
	want := "soho: lint: brief " + listed + " asks for edits (Owned files: line 6: '- internal/x.go') but 'scouter' is a read-only role; the dispatch would refuse it. Lint it with --role implementer to check it as an edit role, or rename the 'Owned files' title, or drop the edit sections from the brief\n"
	if rc != 2 || out != "" || errText != want {
		t.Fatalf("listed owned path: rc=%d out=%q stderr=%q", rc, out, errText)
	}
	// The Type line is the same signal the dispatch uses, and None does not hide it.
	rc, out, errText = run("lint", typed, "--role", "scouter")
	if rc != 2 || out != "" || !strings.Contains(errText, "asks for edits (Type: backend) but 'scouter' is a read-only role") || !strings.Contains(errText, "Lint it with --role implementer") || !strings.Contains(errText, "or drop the 'Type: backend' line and the edit sections from the brief") {
		t.Fatalf("typed brief: rc=%d out=%q stderr=%q", rc, out, errText)
	}
	// None: no conflict, the brief is ok.
	rc, out, errText = run("lint", none, "--role", "scouter")
	if rc != 0 || out != "brief "+none+": ok\n" || errText != "" {
		t.Fatalf("none declaration: rc=%d out=%q stderr=%q", rc, out, errText)
	}
	// An edit role or no --role: unchanged, the listed path is fine.
	for _, args := range [][]string{{"lint", listed}, {"lint", listed, "--role", "implementer"}} {
		rc, out, errText = run(args...)
		if rc != 0 || out != "brief "+args[1]+": ok\n" || errText != "" {
			t.Fatalf("%v: rc=%d out=%q stderr=%q", args, rc, out, errText)
		}
	}
	// An edit role keeps its own findings for a typed brief and gets no conflict.
	rc, out, errText = run("lint", typed, "--role", "implementer")
	if rc != 1 || out != "" || strings.Contains(errText, "asks for edits") || !strings.Contains(errText, "no '## Risk markers' section") {
		t.Fatalf("typed brief with an edit role: rc=%d out=%q stderr=%q", rc, out, errText)
	}

	// SOH-472: the closing line inside Owned files is named, and moving it
	// under Report makes the same brief lint clean for a read-only role.
	reported := filepath.Join(root, "reported.md")
	reportedBody := "Type: review\nBaseline: main\nWorktree: " + root + "\n# Goal\nSurvey.\n# Expected result\nDone.\n## Owned files\n\n- None.\n\nSem commit.\n# Forbidden\nNo commit/push.\n# Report\nDone.\n"
	if err := os.WriteFile(reported, []byte(reportedBody), 0o600); err != nil {
		t.Fatal(err)
	}
	rc, out, errText = run("lint", reported, "--role", "validator")
	if rc != 2 || out != "" || !strings.Contains(errText, "asks for edits (Owned files: line 12: 'Sem commit.'; that line belongs in Forbidden or Report, not in the file list) but 'validator' is a read-only role") {
		t.Fatalf("reported brief: rc=%d out=%q stderr=%q", rc, out, errText)
	}
	moved := filepath.Join(root, "moved.md")
	movedBody := strings.Replace(reportedBody, "\nSem commit.\n# Forbidden", "\n# Forbidden", 1)
	movedBody = strings.Replace(movedBody, "# Report\nDone.\n", "# Report\nSem commit.\nDone.\n", 1)
	if err := os.WriteFile(moved, []byte(movedBody), 0o600); err != nil {
		t.Fatal(err)
	}
	rc, out, errText = run("lint", moved, "--role", "validator")
	if rc != 0 || !strings.Contains(out, "brief "+moved+": ok") || strings.Contains(errText, "asks for edits") {
		t.Fatalf("moved closing line: rc=%d out=%q stderr=%q", rc, out, errText)
	}
}

// SOH-559: `lint --role` reports exactly the dispatch's decision for a
// `Type: ui` brief: a review-classified read-only role admits it without a
// literal Owned files item, a literal owned item is the conflict, and a
// non-review read-only role still sees the Type line as the conflict.
func TestLintReadOnlyUIBriefDecision(t *testing.T) {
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
		"SOHO_BRIEF_LINT": "warn",
	}
	run := func(args ...string) (int, string, string) {
		var stdout, stderr bytes.Buffer
		oldOut, oldErr := platform.Stdout, platform.Stderr
		platform.Stdout, platform.Stderr = &stdout, &stderr
		defer func() { platform.Stdout, platform.Stderr = oldOut, oldErr }()
		rc := Run(args, env)
		return rc, stdout.String(), stderr.String()
	}
	// The Worktree line keeps the review role's measurement advisory out of
	// the assertions; the owned item is line 8 of the body.
	write := func(name, owned string) string {
		p := filepath.Join(root, name)
		body := "Type: ui\nWorktree: " + root + "\n# Goal\nLook at the panel.\n# Expected result\nFindings.\n# Owned files\n" + owned + "\n# Forbidden\nNo commit/push.\n# Report\nDone.\n"
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	noneUI := write("ui-none.md", "None.")
	emptyUI := write("ui-empty.md", "")
	listedUI := write("ui-listed.md", "- internal/x.go")

	for _, role := range []string{"reviewer", "ui-reviewer"} {
		for _, brief := range []string{noneUI, emptyUI} {
			rc, out, errText := run("lint", brief, "--role", role)
			if rc != 0 || out != "brief "+brief+": ok\n" || errText != "" {
				t.Fatalf("%s %s: rc=%d out=%q stderr=%q", role, brief, rc, out, errText)
			}
		}
	}
	// The literal owned item is the conflict the dispatch refuses.
	rc, out, errText := run("lint", listedUI, "--role", "reviewer")
	if rc != 2 || out != "" || !strings.Contains(errText, "asks for edits (Owned files: line 8: '- internal/x.go') but 'reviewer' is a read-only role") || !strings.Contains(errText, "Lint it with --role implementer") {
		t.Fatalf("literal owned item: rc=%d out=%q stderr=%q", rc, out, errText)
	}
	// A non-review read-only role keeps the Type line as the conflict.
	rc, out, errText = run("lint", noneUI, "--role", "scouter")
	if rc != 2 || out != "" || !strings.Contains(errText, "asks for edits (Type: ui) but 'scouter' is a read-only role") || !strings.Contains(errText, "Lint it with --role implementer") {
		t.Fatalf("scouter typed ui: rc=%d out=%q stderr=%q", rc, out, errText)
	}
}
