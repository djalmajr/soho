package skill

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestSoh765NoDaemonRuleStaysConditional pins the SOH-765 fix: the Shared
// Codex executor rule scopes `--no-daemon` to the installed Codex's support —
// the condition internal/spawn/native.go checks before adding the flag to a
// codex worker — so the corrected-away unconditional sentence fails a gate
// instead of surviving silently.
func TestSoh765NoDaemonRuleStaysConditional(t *testing.T) {
	root := ".."
	data, err := os.ReadFile(filepath.Join(root, "skills/soho/SKILL.md"))
	if err != nil {
		t.Fatalf("skills/soho/SKILL.md: %v", err)
	}
	skillMD := string(data)
	const fixed = "Start or resume Codex orchestrators with `--no-daemon` only when the installed Codex supports it"
	if !strings.Contains(skillMD, fixed) {
		t.Fatalf("skills/soho/SKILL.md misses the conditional no-daemon sentence %q", fixed)
	}
	const correctedAway = "Start or resume Codex orchestrators with `--no-daemon`."
	if strings.Contains(skillMD, correctedAway) {
		t.Fatalf("skills/soho/SKILL.md contains the corrected-away unconditional no-daemon sentence")
	}
}

// TestSoh765ScouterReadOnlyKeepsReportException pins the SOH-765 fix: the
// scouter read-only clause is scoped to the repository and keeps the report
// exception (the `<report>` section), so the old absolute "never write files"
// clause fails a gate instead of surviving silently.
func TestSoh765ScouterReadOnlyKeepsReportException(t *testing.T) {
	root := ".."
	data, err := os.ReadFile(filepath.Join(root, "skills/soho/roles/scouter.md"))
	if err != nil {
		t.Fatalf("skills/soho/roles/scouter.md: %v", err)
	}
	body := string(data)
	const fixed = "Read-only on the repository: never write, edit, or modify its files"
	if !strings.Contains(body, fixed) {
		t.Fatalf("skills/soho/roles/scouter.md misses the scoped read-only clause %q", fixed)
	}
	const correctedAway = "Read-only. Never write, edit, or modify files;"
	if strings.Contains(body, correctedAway) {
		t.Fatalf("skills/soho/roles/scouter.md contains the corrected-away absolute read-only clause")
	}
}
