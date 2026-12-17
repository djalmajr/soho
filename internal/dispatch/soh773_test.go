package dispatch

// SOH-773 (P3 of the SOH-623 stage c2 review): an Owned item that is the
// tree root itself, and a glob item with a trailing slash, must fault a
// Read-only path they cover, under warn and strict alike. The four variants
// are the failing probe cases of the review
// (soh623c2-rev-20261216T082346.probe-owned.log).

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/platform"
)

// [E1] The four probe variants fault under warn and refuse under strict: a
// glob dir keeps its trailing slash through normalization (decision 2), and
// the tree root covers every Read-only path (decision 1). The two controls
// bound the fix: a glob without the trailing slash stays a plain glob and
// covers no child, and a glob dir with the trailing slash covers its
// children, not the directory itself (scopeOwnedMatch directory semantics).
func TestSoh773LintReadOnlyRootAndGlobDir(t *testing.T) {
	tree := t.TempDir()
	cases := []struct {
		name      string
		ownedLine string
		path      string
		wantFault bool
	}{
		{"glob_dir_trailing_slash_inside", "- internal/*/", "internal/dir/gate.sh", true},
		{"abs_root_owned", "- " + tree, "internal/x.go", true},
		{"abs_root_owned_trailing_slash", "- " + tree + "/", "internal/x.go", true},
		{"plain_abs_root_owned", tree, "internal/x.go", true},
		{"question_glob_dir_trailing_slash_inside", "- internal/?/", "internal/d/gate.sh", true},
		{"class_glob_dir_trailing_slash_inside", "- internal/[a-z]/", "internal/d/gate.sh", true},
		{"glob_dir_no_slash_inside", "- internal/*", "internal/dir/gate.sh", false},
		{"glob_dir_trailing_slash_equal_child", "- internal/*/", "internal/dir", false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			body := "# Goal\nDo.\n# Expected result\nDone.\n# Owned files\n" + c.ownedLine + "\n# Forbidden\nNo commit/push.\n# Report\nR.\n## Checklist\n- [ ] x\nRead-only: " + c.path + "\n"
			file := filepath.Join(tree, "brief.md")
			if err := os.WriteFile(file, []byte(body), 0o600); err != nil {
				t.Fatal(err)
			}
			var warn, strict BriefLintResult
			for _, mode := range []struct {
				name string
				env  platform.Env
			}{
				{"warn", platform.Env{}},
				{"strict", platform.Env{"SOHO_BRIEF_LINT": "strict"}},
			} {
				got := soh623Lint(t, file, tree, mode.env)
				if got.Mode != mode.name {
					t.Errorf("%s: Mode = %q, want %q", mode.name, got.Mode, mode.name)
				}
				flagged := strings.Contains(got.MissingMessage, "overlaps Owned files item")
				if flagged != c.wantFault {
					t.Errorf("%s: MissingMessage = %q, overlap flagged=%v want %v", mode.name, got.MissingMessage, flagged, c.wantFault)
				}
				if mode.name == "warn" {
					warn = got
				} else {
					strict = got
				}
			}
			if warn.MissingMessage != strict.MissingMessage {
				t.Fatalf("warn/strict findings differ: warn=%q strict=%q", warn.MissingMessage, strict.MissingMessage)
			}
		})
	}
}
