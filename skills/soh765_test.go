package skill

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// TestSoh765NoDaemonRuleStaysConditional pins the SOH-765 fix: the Shared
// Codex executor rule scopes `--no-daemon` to the installed Codex's support —
// the condition internal/spawn/native.go checks before adding the flag to a
// codex worker — so the corrected-away unconditional sentence fails a gate
// instead of surviving silently. SOH-765 stage b moved the sentence from
// SKILL.md to references/configuration.md verbatim; the pin reads it from
// there.
func TestSoh765NoDaemonRuleStaysConditional(t *testing.T) {
	root := ".."
	data, err := os.ReadFile(filepath.Join(root, "skills/soho/references/configuration.md"))
	if err != nil {
		t.Fatalf("skills/soho/references/configuration.md: %v", err)
	}
	skillMD := string(data)
	const fixed = "Start or resume Codex orchestrators with `--no-daemon` only when the installed Codex supports it"
	if !strings.Contains(skillMD, fixed) {
		t.Fatalf("skills/soho/references/configuration.md misses the conditional no-daemon sentence %q", fixed)
	}
	const correctedAway = "Start or resume Codex orchestrators with `--no-daemon`."
	if strings.Contains(skillMD, correctedAway) {
		t.Fatalf("skills/soho/references/configuration.md contains the corrected-away unconditional no-daemon sentence")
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
		{"skills/soho/references/configuration.md", noDaemon, "Start or resume Codex orchestrators with `--no-daemon`. "},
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

// movedLinkPattern matches a markdown link target: [text](target).
var movedLinkPattern = regexp.MustCompile(`\]\(([^)\s]+)\)`)

// TestSoh765bMovedBodiesLiveInReferences pins the SOH-765 stage-b move: the
// Configuration and Commands bodies live in references/configuration.md and
// references/commands.md, SKILL.md keeps each heading plus one pointer
// paragraph that links its reference, the moved text keeps its boundaries,
// and every relative link the moved text carries resolves from the
// reference directory.
func TestSoh765bMovedBodiesLiveInReferences(t *testing.T) {
	root := ".."
	read := func(rel string) string {
		t.Helper()
		data, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(rel)))
		if err != nil {
			t.Fatalf("%s: %v", rel, err)
		}
		return string(data)
	}
	skillMD := read("skills/soho/SKILL.md")
	for _, sec := range []struct{ heading, name string }{
		{"## Configuration", "configuration.md"},
		{"## Commands", "commands.md"},
	} {
		_, rest, found := strings.Cut(skillMD, sec.heading+"\n")
		if !found {
			t.Fatalf("skills/soho/SKILL.md lost the %s heading", sec.heading)
		}
		body, _, _ := strings.Cut(rest, "\n## ")
		if strings.Contains(body, "```") {
			t.Errorf("skills/soho/SKILL.md %s still holds a fenced block: the body moved to references/%s", sec.heading, sec.name)
		}
		if want := "[references/" + sec.name + "](references/" + sec.name + ")"; !strings.Contains(body, want) {
			t.Errorf("skills/soho/SKILL.md %s section does not point at references/%s", sec.heading, sec.name)
		}
	}
	for _, ref := range []struct {
		path    string
		needles []string
	}{
		{
			"skills/soho/references/configuration.md",
			[]string{
				"Machine inventory is opt-in through the project's own `.agents/soho.conf`",
				"Start or resume Codex orchestrators with `--no-daemon` only when the installed Codex supports it",
				"**Resource pressure.** `spawn`, `wait` and `status` print one stderr line",
				"](orchestration.md)",
			},
		},
		{
			"skills/soho/references/commands.md",
			[]string{
				"When `spawn`, `run`, or `reopen` creates a worker pane",
				"soho spawn <role> [--name N]",
				"13 `kind-mismatch` for incompatible idle workers in a full lane",
				"All ordinary send exit 15 paths save the last available actual visible screen",
			},
		},
	} {
		body := read(ref.path)
		if !strings.HasPrefix(body, "# ") {
			t.Errorf("%s lost the reference heading", ref.path)
		}
		for _, needle := range ref.needles {
			if !strings.Contains(body, needle) {
				t.Errorf("%s lost the moved text %q", ref.path, needle)
			}
		}
		dir := filepath.Dir(filepath.Join(root, filepath.FromSlash(ref.path)))
		for _, m := range movedLinkPattern.FindAllStringSubmatch(body, -1) {
			target := strings.SplitN(m[1], "#", 2)[0]
			if target == "" || strings.Contains(m[1], "://") {
				continue
			}
			if _, err := os.Stat(filepath.Join(dir, filepath.FromSlash(target))); err != nil {
				t.Errorf("%s: link %q does not resolve: %v", ref.path, target, err)
			}
		}
	}
}
