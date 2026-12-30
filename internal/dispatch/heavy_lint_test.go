package dispatch

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/core"
)

func heavyLintCtx(prefixes string) *core.Config {
	entries := map[string]core.ConfigEntry{}
	if prefixes != "" {
		entries["queue_heavy"] = core.ConfigEntry{Value: prefixes, Source: "project"}
	}
	return &core.Config{Entries: entries}
}

func heavyLint(brief string, mode string, prefixes string) BriefLintResult {
	return BriefLintFindings(brief, heavyLintCtx(prefixes), sliceSizeTestEnv(filepath.Dir(brief), mode), BriefLintOptions{})
}

func TestHeavyLintWarns(t *testing.T) {
	withPlatform(t, "darwin")
	root := t.TempDir()
	brief := writeVerifyBrief(t, root,
		"Verify: cargo clippy --workspace → ok",
		"Verify: nice -n 15 cargo test --workspace → ok",
		"Verify: npx e2e explore \"x\" → ok",
		"Verify: make e2e → ok",
		"Hard verify: tear test → ok",
	)
	want := []string{
		fmt.Sprintf("brief %s: Verify line 12 runs a heavy command outside the queue (cargo clippy --workspace); leave it to CI or write: soho queue run --label <name> -- cargo clippy --workspace", brief),
		fmt.Sprintf("brief %s: Verify line 13 runs a heavy command outside the queue (nice -n 15 cargo test --workspace); leave it to CI or write: soho queue run --label <name> -- nice -n 15 cargo test --workspace", brief),
		fmt.Sprintf("brief %s: Verify line 14 runs a heavy command outside the queue (npx e2e explore \"x\"); leave it to CI or write: soho queue run --label <name> -- npx e2e explore \"x\"", brief),
		fmt.Sprintf("brief %s: Verify line 14 quotes an argument (npx e2e explore \"x\"); Verify lines run without a shell, so the quotes become part of the argument: remove them", brief),
		fmt.Sprintf("brief %s: Verify line 15 runs a heavy command outside the queue (make e2e); leave it to CI or write: soho queue run --label <name> -- make e2e", brief),
		fmt.Sprintf("brief %s: Hard verify line 16 runs a heavy command outside the queue (tear test); leave it to CI or write: soho queue run --label <name> -- tear test", brief),
	}
	for _, mode := range []string{"warn", "strict"} {
		result := heavyLint(brief, mode, "make e2e")
		if len(result.Warnings) != len(want) {
			t.Fatalf("%s: Warnings = %q, want %q", mode, result.Warnings, want)
		}
		for i := range want {
			if result.Warnings[i] != want[i] {
				t.Errorf("%s warning %d = %q, want %q", mode, i, result.Warnings[i], want[i])
			}
		}
		if result.MissingMessage != "" {
			t.Errorf("%s: heavy warning must never refuse: %q", mode, result.MissingMessage)
		}
	}
}

func TestHeavyLintSilentCases(t *testing.T) {
	withPlatform(t, "darwin")
	root := t.TempDir()
	// Named tests, inside queue/gate, partial-word prefix, fenced heavy line.
	brief := writeVerifyBrief(t, root,
		"Verify: e2e run tests/a.e2e.ts → ok",
		"Verify: playwright test tests/a.spec.ts → ok",
		"Verify: cargo test -p x name → ok",
		"Verify: soho queue run --label a -- go test ./... → ok",
		"Verify: soho queue run -- nice -n 15 cargo test --workspace → ok",
		"Verify: soho gate p 5m -- go test ./... → ok",
		"Verify: make e2e-docs → ok",
		"```\nVerify: cargo clippy --workspace → ok\n```",
	)
	result := heavyLint(brief, "warn", "make e2e")
	if len(result.Warnings) != 0 {
		t.Errorf("silent cases warned: %q", result.Warnings)
	}
	if result.MissingMessage != "" {
		t.Errorf("silent cases refused: %q", result.MissingMessage)
	}
	// CRLF body: a heavy line still warns, with its line number.
	crlf := filepath.Join(root, "crlf.md")
	body := "# Goal\r\nDo it.\r\n# Expected result\r\nDone.\r\n# Owned files\r\n- `internal/a/1.go`\r\n\r\n# Forbidden\r\nNo commit or push.\r\n# Report\r\nDone.\r\nVerify: cargo clippy --workspace → ok\r\n## Checklist\r\n- [ ] one\r\n"
	if err := os.WriteFile(crlf, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	got := heavyLint(crlf, "warn", "")
	if len(got.Warnings) == 0 || !strings.Contains(got.Warnings[0], "Verify line 12 runs a heavy command") {
		t.Errorf("CRLF heavy warnings = %q", got.Warnings)
	}
	// A wrapper after echo is not a wrapper: the whole-suite warning fires.
	echoBrief := writeVerifyBrief(t, root, "Verify: echo soho queue run -- go test ./... → ok")
	if got := heavyLint(echoBrief, "warn", ""); len(got.Warnings) != 1 || !strings.Contains(got.Warnings[0], "runs a whole suite") {
		t.Errorf("echo wrapper warnings = %q", got.Warnings)
	}
	// Two heavy lines warn twice; brief_lint=off silences all.
	two := writeVerifyBrief(t, root, "Verify: cargo clippy --workspace → ok", "Verify: tear test → ok")
	if got := heavyLint(two, "warn", ""); len(got.Warnings) != 2 {
		t.Errorf("two heavy lines warnings = %q, want 2", got.Warnings)
	}
	if got := heavyLint(two, "off", ""); len(got.Warnings) != 0 {
		t.Errorf("brief_lint=off warned: %q", got.Warnings)
	}
}

func TestHeavyLintWindowsSilent(t *testing.T) {
	withPlatform(t, "win32")
	root := t.TempDir()
	brief := writeVerifyBrief(t, root, "Verify: cargo clippy --workspace → ok")
	if got := heavyLint(brief, "warn", ""); len(got.Warnings) != 0 {
		t.Errorf("Windows heavy warning = %q, want none", got.Warnings)
	}
}

func TestHeavyLintInvalidQueueHeavy(t *testing.T) {
	withPlatform(t, "darwin")
	root := t.TempDir()
	brief := writeVerifyBrief(t, root, "Verify: make e2e → ok")
	for _, mode := range []string{"warn", "strict"} {
		result := heavyLint(brief, mode, "make e2e; bad")
		if len(result.Warnings) != 1 || !strings.Contains(result.Warnings[0], "queue.heavy has an invalid item \"make e2e; bad\"; no prefix of queue.heavy counts") {
			t.Errorf("%s: Warnings = %q, want one invalid queue.heavy warning", mode, result.Warnings)
		}
		if result.MissingMessage != "" {
			t.Errorf("%s: invalid queue.heavy must never refuse: %q", mode, result.MissingMessage)
		}
	}
	// An empty item is said too, and no prefix counts.
	empty := heavyLint(brief, "warn", "make e2e,,scripts/full.sh")
	if len(empty.Warnings) != 1 || !strings.Contains(empty.Warnings[0], "queue.heavy has an invalid item \"\"") {
		t.Errorf("empty item Warnings = %q", empty.Warnings)
	}
	// A valid value stays quiet.
	if got := heavyLint(brief, "warn", "make e2e"); len(got.Warnings) != 1 || !strings.Contains(got.Warnings[0], "runs a heavy command") {
		t.Errorf("valid queue.heavy Warnings = %q, want the heavy warning", got.Warnings)
	}
}

func TestHeavyPromptLine(t *testing.T) {
	role := filepath.Join(t.TempDir(), "implementer.md")
	if err := os.WriteFile(role, []byte("---\nname: Implementer\n---\n\nRole text.\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	ctx := &core.Config{Entries: map[string]core.ConfigEntry{}}
	env := composeEnv(t)
	withPlatform(t, "darwin")
	heavy := "# Goal\nrun\n\nVerify: cargo clippy --workspace → ok\n"
	if got := strings.Count(ComposePrompt(role, "implementer", "worker", heavy, "/report.md", ctx, env, "codex", "", "", false), heavyQueuePromptLine); got != 1 {
		t.Errorf("heavy brief prompt line count=%d, want 1", got)
	}
	queued := "# Goal\nrun\n\nVerify: soho queue run --label a -- cargo clippy --workspace → ok\n"
	if got := strings.Count(ComposePrompt(role, "implementer", "worker", queued, "/report.md", ctx, env, "codex", "", "", false), heavyQueuePromptLine); got != 1 {
		t.Errorf("queued heavy brief prompt line count=%d, want 1", got)
	}
	plain := "# Goal\nrun\n\nVerify: go test ./internal/wait/ → ok\n"
	if got := strings.Count(ComposePrompt(role, "implementer", "worker", plain, "/report.md", ctx, env, "codex", "", "", false), heavyQueuePromptLine); got != 0 {
		t.Errorf("plain brief prompt line count=%d, want 0", got)
	}
	// A custom prefix from the project file also counts.
	pctx := heavyLintCtx("make e2e")
	if got := strings.Count(ComposePrompt(role, "implementer", "worker", "# Goal\nrun\n\nVerify: make e2e → ok\n", "/report.md", pctx, env, "codex", "", "", false), heavyQueuePromptLine); got != 1 {
		t.Errorf("queue.heavy brief prompt line count=%d, want 1", got)
	}
	// Amendment carries the line for a heavy amendment.
	if got := strings.Count(ComposeAmendment("# Amend\n\nVerify: tear test → ok\n", "/report.md", "", "implementer", ctx, env, "codex", "", "", false), heavyQueuePromptLine); got != 1 {
		t.Errorf("amendment heavy prompt line count=%d, want 1", got)
	}
}

func TestHeavyPromptLineWindowsSilent(t *testing.T) {
	withPlatform(t, "win32")
	role := filepath.Join(t.TempDir(), "implementer.md")
	if err := os.WriteFile(role, []byte("---\nname: Implementer\n---\n\nRole text.\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	ctx := &core.Config{Entries: map[string]core.ConfigEntry{}}
	prompt := ComposePrompt(role, "implementer", "worker", "# Goal\nrun\n\nVerify: cargo clippy --workspace → ok\n", "/report.md", ctx, composeEnv(t), "codex", "", "", false)
	if strings.Contains(prompt, heavyQueuePromptLine) {
		t.Error("Windows prompt carries the heavy-queue line")
	}
}
