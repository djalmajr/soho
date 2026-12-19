package dispatch

// SOH-826 (E2): the composed prompt's worktree rule. When the brief
// declares an absolute `Worktree:` line (the amendment's own or, when it
// declares none, the original brief's), the prompt carries one line: every
// edit and every test run happens under that path; the state directory and
// the report path are not the edit tree. A brief without a declaration —
// including one whose Worktree: line sits inside a fenced block — keeps
// the prompt byte-identical to before.

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/core"
)

// soh826WorktreeLine is the SOH-826 prompt line with %s for the declared
// tree; the marker the F2.2 test counts is its closing clause.
const soh826WorktreeLine = "- The brief declares `Worktree: %s`: every edit and every test run happens under that path; the state directory and the report path are not the edit tree.\n"

const soh826Marker = "not the edit tree"

func soh826RoleFile(t *testing.T) string {
	t.Helper()
	role := filepath.Join(t.TempDir(), "implementer.md")
	if err := os.WriteFile(role, []byte("---\nname: Implementer\n---\n\nRole text.\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return role
}

// TestSoh826ComposePromptWorktreeLine is F2.1: a brief with a Worktree:
// declaration carries the line exactly once, naming the declared path.
func TestSoh826ComposePromptWorktreeLine(t *testing.T) {
	ctx := &core.Config{Entries: map[string]core.ConfigEntry{}}
	tree := strings.ReplaceAll(filepath.Join(t.TempDir(), "slice"), " ", "_")
	prompt := ComposePrompt(soh826RoleFile(t), "implementer", "worker", "# Brief\n\nType: backend\nWorktree: "+tree+"\n", "/report.md", ctx, composeEnv(t), "codex", "", "", false)
	if got := strings.Count(prompt, soh826Marker); got != 1 {
		t.Fatalf("worktree line count=%d, want 1:\n%s", got, prompt)
	}
	if !strings.Contains(prompt, "- The brief declares `Worktree: "+tree+"`:") {
		t.Fatalf("prompt does not name the declared tree:\n%s", prompt)
	}
	// The line sits inside the report contract, after the brief.
	if strings.Index(prompt, "- The brief declares `Worktree:") < strings.Index(prompt, "# Report contract") {
		t.Fatal("the worktree line precedes the report contract")
	}
}

// TestSoh826ComposeAmendmentWorktreeLine is F2.1 for the amendment: the
// line appears once — from the amendment's own declaration, else from the
// original brief's preserved one.
func TestSoh826ComposeAmendmentWorktreeLine(t *testing.T) {
	ctx := &core.Config{Entries: map[string]core.ConfigEntry{}}
	own := strings.ReplaceAll(filepath.Join(t.TempDir(), "amended"), " ", "_")
	original := strings.ReplaceAll(filepath.Join(t.TempDir(), "slice"), " ", "_")
	prompt := ComposeAmendment("# Amend\n\nFix it.\n", "/report.md", "Type: backend\nWorktree: "+original+"\n", "implementer", ctx, composeEnv(t), "codex", "", "", false)
	if got := strings.Count(prompt, soh826Marker); got != 1 {
		t.Fatalf("amendment worktree line count=%d, want 1:\n%s", got, prompt)
	}
	if !strings.Contains(prompt, "- The brief declares `Worktree: "+original+"`:") {
		t.Fatalf("amendment does not carry the original's tree:\n%s", prompt)
	}
	// The amendment's own declaration wins.
	prompt = ComposeAmendment("Worktree: "+own+"\nFix it.\n", "/report.md", "Worktree: "+original+"\n", "implementer", ctx, composeEnv(t), "codex", "", "", false)
	if got := strings.Count(prompt, soh826Marker); got != 1 {
		t.Fatalf("amendment worktree line count=%d, want 1:\n%s", got, prompt)
	}
	if !strings.Contains(prompt, "- The brief declares `Worktree: "+own+"`:") || strings.Contains(prompt, "- The brief declares `Worktree: "+original+"`") {
		t.Fatalf("the amendment's own tree must win:\n%s", prompt)
	}
}

// TestSoh826ComposePromptNoWorktreeUnchanged is F2.2: no declaration —
// and no declaration a fenced block would fake — keeps the prompt free of
// the line, byte-identical to the composition the card's baseline made.
func TestSoh826ComposePromptNoWorktreeUnchanged(t *testing.T) {
	ctx := &core.Config{Entries: map[string]core.ConfigEntry{}}
	brief := "# Brief\n\nType: backend\n# Goal\nDo the thing.\n"
	for name, raw := range map[string]string{
		"no declaration":       brief,
		"fenced declaration":   brief + "\n```\nWorktree: " + strings.ReplaceAll(filepath.Join(t.TempDir(), "wt"), " ", "_") + "\n```\n",
		"relative declaration": brief + "\nWorktree: relative/wt\n",
	} {
		prompt := ComposePrompt(soh826RoleFile(t), "implementer", "worker", raw, "/report.md", ctx, composeEnv(t), "codex", "", "", false)
		if got := strings.Count(prompt, soh826Marker); got != 0 {
			t.Fatalf("%s: worktree line count=%d, want 0:\n%s", name, got, prompt)
		}
		if !strings.Contains(prompt, "# Brief\n"+strings.SplitN(raw, "\n", 2)[1]) && name == "no declaration" {
			t.Fatalf("%s: the brief was not kept verbatim", name)
		}
	}
	// The amendment twin: neither the amendment nor the original declares
	// one, so the line stays out.
	prompt := ComposeAmendment("Fix it.\n", "/report.md", "# Brief\n\nType: backend\n", "implementer", ctx, composeEnv(t), "codex", "", "", false)
	if got := strings.Count(prompt, soh826Marker); got != 0 {
		t.Fatalf("amendment without a declaration: count=%d, want 0:\n%s", got, prompt)
	}
}
