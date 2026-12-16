package dispatch

// SOH-623 stage c2: a brief's Read-only: lines (column 0, outside fenced
// code, one relative path per line, no '..' component, not absolute) are
// parsed by ReadOnlyLines, and BriefLintFindings faults a malformed line
// or a path an Owned files item covers — warn warns, strict refuses, on
// the MissingMessage channel like the malformed Verify lines.

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/platform"
)

func soh623LintBrief(t *testing.T, body string) (string, string) {
	t.Helper()
	tree := t.TempDir()
	file := filepath.Join(tree, "brief.md")
	if err := os.WriteFile(file, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return file, tree
}

// soh623Lint lints one written brief under one mode, against its own
// tree as the worker cwd, so Owned paths resolve the way dispatch
// resolves them.
func soh623Lint(t *testing.T, file, tree string, env platform.Env) BriefLintResult {
	t.Helper()
	ctx := &core.Config{Entries: map[string]core.ConfigEntry{}}
	return BriefLintFindings(file, ctx, env, BriefLintOptions{WorkerCwd: tree})
}

const soh623BaseBrief = "# Goal\nDo the slice.\n# Expected result\nDone.\n# Owned files\ninternal/x.go\ninternal/dir/\n# Forbidden\nNo commit/push.\n# Report\nWrite the report.\n## Checklist\n- [ ] one\n"

func TestSoh623ReadOnlyLinesParse(t *testing.T) {
	body := "Read-only: gate.sh\n" +
		"Read-only: ./acceptance.txt\n" +
		"Read-only: sub//deep.md\n" +
		"```md\nRead-only: ../fenced.md\n```\n" +
		" Read-only: indented.md\n" +
		"note Read-only: midline.md\n" +
		"Read-only: ../escape.md\n" +
		"Read-only: /abs.md\n" +
		"Read-only:\n" +
		"Read-only: one.md two.md\n" +
		"Read-only: .\n"
	got := ReadOnlyLines(body)
	want := []ReadOnlyLine{
		{Path: "gate.sh", Line: 1},
		{Path: "acceptance.txt", Line: 2},
		{Path: "sub/deep.md", Line: 3},
		{Path: "", Line: 9, Malformed: "path holds a '..' component"},
		{Path: "", Line: 10, Malformed: "path is absolute"},
		{Path: "", Line: 11, Malformed: "empty path"},
		{Path: "", Line: 12, Malformed: "want one relative path"},
		{Path: "", Line: 13, Malformed: "path is the tree root, not a path inside the tree"},
	}
	if len(got) != len(want) {
		t.Fatalf("ReadOnlyLines = %#v, want %d lines", got, len(want))
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("line %d = %#v, want %#v", i, got[i], want[i])
		}
	}
}

// [E3] A Read-only path equal to an Owned file, or inside an Owned
// directory, faults in warn and strict alike (same MissingMessage).
func TestSoh623LintReadOnlyOverlapFaults(t *testing.T) {
	for name, body := range map[string]string{
		"equal to owned file":    soh623BaseBrief + "Read-only: internal/x.go\n",
		"inside owned directory": soh623BaseBrief + "Read-only: internal/dir/gate.sh\n",
	} {
		t.Run(name, func(t *testing.T) {
			file, tree := soh623LintBrief(t, body)
			warn := soh623Lint(t, file, tree, platform.Env{})
			strict := soh623Lint(t, file, tree, platform.Env{"SOHO_BRIEF_LINT": "strict"})
			for mode, got := range map[string]BriefLintResult{"warn": warn, "strict": strict} {
				if !strings.Contains(got.MissingMessage, "overlaps Owned files item") {
					t.Errorf("%s: MissingMessage = %q, want the overlap fault", mode, got.MissingMessage)
				}
			}
			if warn.Mode != "warn" || strict.Mode != "strict" || warn.MissingMessage != strict.MissingMessage {
				t.Fatalf("warn/strict findings differ: warn=%#v strict=%#v", warn, strict)
			}
		})
	}
}

// [E3] A malformed Read-only line faults in warn and strict alike.
func TestSoh623LintReadOnlyMalformedFaults(t *testing.T) {
	for name, line := range map[string]string{
		"dotdot":        "Read-only: ../escape.md\n",
		"absolute":      "Read-only: /abs.md\n",
		"empty":         "Read-only:\n",
		"two fields":    "Read-only: one.md two.md\n",
		"tree root":     "Read-only: .\n",
		"nested dotdot": "Read-only: sub/../x.md\n",
	} {
		t.Run(name, func(t *testing.T) {
			file, tree := soh623LintBrief(t, soh623BaseBrief+line)
			warn := soh623Lint(t, file, tree, platform.Env{})
			strict := soh623Lint(t, file, tree, platform.Env{"SOHO_BRIEF_LINT": "strict"})
			for mode, got := range map[string]BriefLintResult{"warn": warn, "strict": strict} {
				if !strings.Contains(got.MissingMessage, "malformed Read-only line") {
					t.Errorf("%s: MissingMessage = %q, want the malformed fault", mode, got.MissingMessage)
				}
			}
			if warn.MissingMessage != strict.MissingMessage {
				t.Fatalf("warn/strict findings differ: warn=%q strict=%q", warn.MissingMessage, strict.MissingMessage)
			}
		})
	}
}

// [E3] A well-formed Read-only path outside Owned files is clean, a fenced or
// indented line is not a declaration, and brief_lint=off silences the
// faults like every other finding.
func TestSoh623LintReadOnlyCleanAndOff(t *testing.T) {
	cleanFile, cleanTree := soh623LintBrief(t, soh623BaseBrief+"Read-only: docs/gate.md\n```\nRead-only: ../fenced.md\n```\n")
	if got := soh623Lint(t, cleanFile, cleanTree, platform.Env{"SOHO_BRIEF_LINT": "strict"}); strings.Contains(got.MissingMessage, "Read-only") {
		t.Fatalf("clean brief faulted: %q", got.MissingMessage)
	}
	offFile, offTree := soh623LintBrief(t, soh623BaseBrief+"Read-only: ../escape.md\n")
	off := soh623Lint(t, offFile, offTree, platform.Env{"SOHO_BRIEF_LINT": "off"})
	if off.Mode != "off" || off.MissingMessage != "" || len(off.Warnings) != 0 {
		t.Fatalf("off findings = %#v, want silence", off)
	}
}

// [E3] Review F1: every Owned spelling normalizes the same way a Read-only
// path is cleaned before the overlap check, so an owned file or directory
// covers the matching declared path under warn and strict alike.
func TestSoh623LintReadOnlyOverlapVariants(t *testing.T) {
	cases := []struct {
		name      string
		ownedLine string
		path      string
	}{
		{"file_equal", "- internal/x.go", "internal/x.go"},
		{"file_equal_backticked_bullet", "- `internal/x.go`", "internal/x.go"},
		{"file_equal_plain_unquoted", "internal/x.go", "internal/x.go"},
		{"file_equal_plain_backticked", "`internal/x.go`", "internal/x.go"},
		{"inside_dir_trailing_slash", "- internal/dir/", "internal/dir/gate.sh"},
		{"dir_equal_with_owned_trailing_slash", "- internal/dir/", "internal/dir"},
		{"dir_equal_both_trailing_slash", "- internal/dir/", "internal/dir/"},
		{"dir_equal_backticked_trailing_slash", "- `internal/dir/`", "internal/dir"},
		{"plain_unbulleted_dir_trailing_slash", "internal/dir/", "internal/dir"},
		{"dir_equal_no_trailing_slash", "- internal/dir", "internal/dir"},
		{"owned_dot_slash_prefix", "- ./internal/x.go", "internal/x.go"},
		{"read_only_dot_slash_prefix", "- internal/x.go", "./internal/x.go"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			body := "# Goal\nDo.\n# Expected result\nDone.\n# Owned files\n" + c.ownedLine + "\n# Forbidden\nNo commit/push.\n# Report\nR.\n## Checklist\n- [ ] x\nRead-only: " + c.path + "\n"
			file, tree := soh623LintBrief(t, body)
			for _, mode := range []struct {
				name string
				env  platform.Env
			}{
				{"warn", platform.Env{}},
				{"strict", platform.Env{"SOHO_BRIEF_LINT": "strict"}},
			} {
				got := soh623Lint(t, file, tree, mode.env)
				if !strings.Contains(got.MissingMessage, "overlaps Owned files item") {
					t.Errorf("%s: MissingMessage = %q, want the overlap fault", mode.name, got.MissingMessage)
				}
				if got.Mode != mode.name {
					t.Errorf("%s: Mode = %q, want %q", mode.name, got.Mode, mode.name)
				}
			}
		})
	}
}

// [E3] Review F1: an absolute Owned item inside the tree covers its
// tree-relative Read-only spelling for bulleted and plain lines, quoted
// or not; an absolute item outside the tree covers nothing.
func TestSoh623LintReadOnlyOverlapAbsoluteOwned(t *testing.T) {
	tree := t.TempDir()
	inside := filepath.Join(tree, "internal", "x.go")
	dirInside := filepath.Join(tree, "internal", "dir")
	for _, c := range []struct {
		name      string
		ownedLine string
		path      string
		wantFault bool
	}{
		{"bulleted_absolute_file", "- " + inside, "internal/x.go", true},
		{"backticked_bulleted_absolute_file", "- `" + inside + "`", "internal/x.go", true},
		{"plain_absolute_file", inside, "internal/x.go", true},
		{"plain_backticked_absolute_file", "`" + inside + "`", "internal/x.go", true},
		{"bulleted_absolute_dir_trailing_slash", "- " + dirInside + "/", "internal/dir", true},
		{"plain_backticked_absolute_dir", "`" + dirInside + "/`", "internal/dir/gate.sh", true},
		{"absolute_outside_tree", "- " + filepath.Join(filepath.Dir(tree), "outside623", "x.go"), "internal/x.go", false},
	} {
		t.Run(c.name, func(t *testing.T) {
			body := "# Goal\nDo.\n# Expected result\nDone.\n# Owned files\n" + c.ownedLine + "\n# Forbidden\nNo commit/push.\n# Report\nR.\n## Checklist\n- [ ] x\nRead-only: " + c.path + "\n"
			file := filepath.Join(tree, "brief.md")
			if err := os.WriteFile(file, []byte(body), 0o600); err != nil {
				t.Fatal(err)
			}
			for _, mode := range []struct {
				name string
				env  platform.Env
			}{
				{"warn", platform.Env{}},
				{"strict", platform.Env{"SOHO_BRIEF_LINT": "strict"}},
			} {
				got := soh623Lint(t, file, tree, mode.env)
				flagged := strings.Contains(got.MissingMessage, "overlaps Owned files item")
				if flagged != c.wantFault {
					t.Errorf("%s: MissingMessage = %q, overlap flagged=%v want %v", mode.name, got.MissingMessage, flagged, c.wantFault)
				}
			}
		})
	}
}
