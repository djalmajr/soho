package dispatch

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/core"
)

// TestSoh439PromptOffersDecisionInBothComposedPrompts (F1): both composed
// prompt sites offer `[decision]` beside the four older states, with the
// clause that it is an open decision for the owner or the orchestrator,
// never a gap, so a worker can mark an open decision instead of forcing
// it into `[partial]`.
func TestSoh439PromptOffersDecisionInBothComposedPrompts(t *testing.T) {
	role := filepath.Join(t.TempDir(), "role.md")
	if err := os.WriteFile(role, []byte("---\nname: Tester\n---\nRole.\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	ctx := &core.Config{Entries: map[string]core.ConfigEntry{}}
	env := composeEnv(t)
	const clause = "`[done]`, `[partial]`, `[env]`, `[skipped]` or `[decision]` (an open decision for the owner or the orchestrator, never a gap)"
	for name, prompt := range map[string]string{
		"prompt":    ComposePrompt(role, "implementer", "worker", "# Goal\nrun", "/report.md", ctx, env, "codex", "", "", false),
		"amendment": ComposeAmendment("# Amend\nfix", "/report.md", "", "implementer", ctx, env, "codex", "", "", false),
	} {
		t.Run(name, func(t *testing.T) {
			if !strings.Contains(prompt, clause) {
				t.Fatalf("%s prompt lacks the [decision] offer beside the four states: %q", name, prompt)
			}
		})
	}
}
