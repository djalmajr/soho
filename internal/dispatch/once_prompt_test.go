package dispatch

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/core"
)

func oncePromptRole(t *testing.T) string {
	t.Helper()
	file := filepath.Join(t.TempDir(), "role.md")
	if err := os.WriteFile(file, []byte("---\nname: Implementer\n---\nRole.\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return file
}

func TestOncePromptLines(t *testing.T) {
	role := oncePromptRole(t)
	env := composeEnv(t)
	verifyBrief := "# Goal\nrun\n\nVerify: go test ./x -count=1 → ok\n"
	// A worktree is an absolute path in the form of the host: "/work/repo" has
	// no volume and is not one on Windows.
	worktree := "/work/repo"
	if runtime.GOOS == "windows" {
		worktree = `C:\work\repo`
	}
	worktreeBrief := "# Goal\nrun\n\nWorktree: " + worktree + "\n"
	ctx := func(entries map[string]core.ConfigEntry) *core.Config {
		return &core.Config{Entries: entries}
	}
	cases := []struct {
		name  string
		role  string
		brief string
		ctx   *core.Config
		line  string
		count int
	}{
		{"edit with Verify", "implementer", verifyBrief, ctx(nil), onceVerifyPromptLine, 1},
		{"edit without Verify", "implementer", "# Goal\nrun\n", ctx(nil), onceVerifyPromptLine, 0},
		{"read-only with Worktree", "reviewer", worktreeBrief, ctx(nil), onceListPromptLine, 1},
		{"read-only without Worktree", "reviewer", "# Goal\nrun\n", ctx(nil), onceListPromptLine, 0},
		{"validator with Worktree gets no line", "validator", worktreeBrief, ctx(nil), onceListPromptLine, 0},
		{"edit with Verify, verify_once off", "implementer", verifyBrief, ctx(map[string]core.ConfigEntry{"verify_once": {Value: "off"}}), onceVerifyPromptLine, 0},
		{"read-only, verify_once off", "reviewer", worktreeBrief, ctx(map[string]core.ConfigEntry{"verify_once": {Value: "off"}}), onceListPromptLine, 0},
		{"edit with Verify, invalid verify_once counts as on", "implementer", verifyBrief, ctx(map[string]core.ConfigEntry{"verify_once": {Value: "bogus"}}), onceVerifyPromptLine, 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			prompt := ComposePrompt(role, tc.role, "worker", tc.brief, "/report.md", tc.ctx, env, "codex", "", "", false)
			if got := strings.Count(prompt, tc.line); got != tc.count {
				t.Fatalf("line count=%d, want %d\nprompt:\n%s", got, tc.count, prompt)
			}
		})
	}
	// The two lines never appear together.
	prompt := ComposePrompt(role, "implementer", "worker", verifyBrief, "/report.md", ctx(nil), env, "codex", "", "", false)
	if strings.Contains(prompt, onceListPromptLine) {
		t.Fatal("edit role prompt gained the read-only line")
	}
}
