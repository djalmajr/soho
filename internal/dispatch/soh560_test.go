package dispatch

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/core"
)

// SOH-560 item 1: every composed prompt carries the write-scope standing
// rule — writes stay inside the worktree, the report directory and the
// temporaries the brief names, following symlink destinations, with no
// wrapper, shim or link around an interpreter or binary to get past a
// gate, and an environment-blocked gate reported as [env].

const soh560WriteScopeRule = "- Write files only inside the worktree, the report directory, the temporaries the brief names and the copy and cache locations this prompt allows (your mutation copy, the toolchain's default build cache); resolve a symlink's destination before writing through it and treat a destination outside those areas as outside; never create a wrapper, shim or link for an interpreter or binary to get past a gate; a gate blocked by the environment is reported as `[env]` with the command and its output.\n"

func TestSoh560ComposeCarriesWriteScopeRule(t *testing.T) {
	role := filepath.Join(t.TempDir(), "role.md")
	if err := os.WriteFile(role, []byte("---\nname: Tester\n---\nRole.\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	ctx := &core.Config{Entries: map[string]core.ConfigEntry{}}
	env := composeEnv(t)
	for name, prompt := range map[string]string{
		"initial":   ComposePrompt(role, "implementer", "worker", "# Goal\nDo it.\n", "/report.md", ctx, env, "codex", "", "", false),
		"amendment": ComposeAmendment("# Amend\nFix it.\n", "/report.md", "", "implementer", ctx, env, "codex", "", "", false),
	} {
		if got := strings.Count(prompt, soh560WriteScopeRule); got != 1 {
			t.Errorf("%s: write-scope rule count=%d, want exactly 1", name, got)
		}
		for _, needle := range []string{
			"resolve a symlink's destination before writing through it",
			"never create a wrapper, shim or link for an interpreter or binary to get past a gate",
			"reported as `[env]` with the command and its output",
		} {
			if !strings.Contains(prompt, needle) {
				t.Errorf("%s: prompt misses %q", name, needle)
			}
		}
	}
}
