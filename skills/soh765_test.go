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

// TestSoh765ItemStatesAndNoDaemonPins pins the SOH-765 sentences the
// orchestrator aligned by hand (soh765a review F1 and F2): every item-state
// list names the five states reportscan counts, and the --no-daemon rule keeps
// its condition, including the --remote clause, in every copy of it.
func TestSoh765ItemStatesAndNoDaemonPins(t *testing.T) {
	const noDaemon = "Start or resume Codex orchestrators with `--no-daemon` only when the installed Codex supports it — `soho spawn` adds the flag to a codex worker only when `codex --help` lists it, and `--remote` in the args turns it off — never unconditionally."
	for _, tc := range []struct{ file, want, gone string }{
		{"skills/soho/SKILL.md", noDaemon, "Start or resume Codex orchestrators with `--no-daemon`. "},
		{"skills/soho/references/troubleshooting.md", noDaemon, "Start or resume Codex orchestrators with `--no-daemon`. "},
		{"docs/guide.md", noDaemon, "Start or resume Codex orchestrators with `--no-daemon`. "},
		{"docs/guide.md", "per-item with five states (`[done]` / `[partial]` / `[env]` / `[skipped]` / `[decision]` + reason)", "three states"},
		{"skills/soho/roles/job-orchestrator.md", "`[done]`, `[partial]`, `[env]`, `[skipped]` or `[decision]` plus the reason", "`[done]`, `[partial]` or `[skipped]`"},
		{"skills/soho/references/orchestration-contract.md", "**Per-item report with five states:** `[done]` / `[partial]` / `[env]` / `[skipped]` / `[decision]` + reason.", "three states"},
		{"skills/soho/roles/implementer.md", "`[done]` / `[partial]` / `[env]` / `[skipped]` / `[decision]` + reason", "three states"},
		{"skills/soho/roles/critical-implementer.md", "`[done]` / `[partial]` / `[env]` / `[skipped]` / `[decision]` + reason", "three states"},
		{"skills/soho/roles/designer.md", "`[done]` / `[partial]` / `[env]` / `[skipped]` / `[decision]` + reason", "`[env]` / `[skipped]` + reason"},
	} {
		data, err := os.ReadFile(filepath.Join("..", tc.file))
		if err != nil {
			t.Fatalf("%s: %v", tc.file, err)
		}
		if !strings.Contains(string(data), tc.want) {
			t.Errorf("%s misses %q", tc.file, tc.want)
		}
		if strings.Contains(string(data), tc.gone) {
			t.Errorf("%s still carries the corrected-away %q", tc.file, tc.gone)
		}
	}
}
