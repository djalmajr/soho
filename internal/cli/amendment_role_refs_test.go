package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/platform"
)

// SOH-631: the role body an amendment prepends cites skill references by an
// absolute path the worker can open, like the first dispatch.
func TestAmendmentRoleHeaderRewritesReferencePaths(t *testing.T) {
	skill := t.TempDir()
	if err := os.MkdirAll(filepath.Join(skill, "references"), 0o755); err != nil {
		t.Fatal(err)
	}
	ref := filepath.Join(skill, "references", "mutation-copies.md")
	if err := os.WriteFile(ref, []byte("# copies\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	roleFile := filepath.Join(t.TempDir(), "reviewer.md")
	body := "---\nname: reviewer\n---\nFollow [the recipe](../references/mutation-copies.md) and [missing](../references/absent.md).\n"
	if err := os.WriteFile(roleFile, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	got := amendmentRoleHeader(roleFile, "reviewer", "x-rev", platform.Env{"SOHO_SKILL_DIR": skill})
	if !strings.Contains(got, "]("+ref+")") {
		t.Fatalf("amendment role body does not cite %s:\n%s", ref, got)
	}
	if !strings.Contains(got, "](../references/absent.md)") {
		t.Fatalf("a missing reference must stay relative:\n%s", got)
	}
}
