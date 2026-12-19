package dispatch

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/platform"
)

// SOH-835 stage 1: the composed prompt carries the four test-strength rules
// for the three roles that write or run the slice's tests, rules 3 and 4 only
// under their conditions, `test_strength=off` removes them, and the brief lint
// asks an edit-role brief for its `Test layers:` line.

const (
	soh835Production = "- Every new test goes through the production path; it does not copy a guard, constant or formula from the code under test, and its oracle never derives from that code.\n"
	soh835Obligation = "- The oracle asserts the obligation in both directions: what must happen and what must not. For each new or changed behavior, a suppression mutation (\"it never happens\") is killed by a named test; the report lists each one under `## Obligation mutants` as `- <behavior>: <mutation> → killed by `<test>` (<log>)`.\n"
	soh835Sweep      = "- Only when the brief has a `Review:` line outside fenced code: sweep the class of each finding `F<n>` in the neighboring code and list what was covered under `## Sweep`.\n"
	soh835E2E        = "- Only when the brief declares an `e2e` test layer (`Test layers:`) or `Type: ui`: scoped locators; wait for a visible state, never a fixed sleep; a deadline longer than the debounce.\n"
)

// soh835LintLayers is the sentence the lint owes a brief without the line.
const soh835LintLayers = "has no Test layers: line; name the layers that apply (unit, mutation, e2e, …)"

func soh835Role(t *testing.T, name string) string {
	t.Helper()
	file := filepath.Join(t.TempDir(), "role.md")
	body := "---\nname: " + name + "\n---\nRole body of " + name + ".\n"
	if err := os.WriteFile(file, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return file
}

func soh835Ctx(entries map[string]string) *core.Config {
	ctx := &core.Config{Entries: map[string]core.ConfigEntry{}}
	for key, value := range entries {
		ctx.Entries[key] = core.ConfigEntry{Value: value, Source: "test"}
	}
	return ctx
}

func soh835Count(t *testing.T, prompt, line string) int {
	t.Helper()
	return strings.Count(prompt, line)
}

// TestSoh835PromptCarriesTheFourRules is E1: the three roles get the four
// lines, rules 3 and 4 only under their conditions, and the block sits after
// the role's standing rules and before the brief.
func TestSoh835PromptCarriesTheFourRules(t *testing.T) {
	review := filepath.Join(t.TempDir(), "brief.md")
	cases := []struct {
		name                           string
		brief                          string
		wantProduction, wantObligation bool
		wantSweep, wantE2E             bool
	}{
		{"plain backend brief", "# Goal\nrun\n\nType: backend\n\nTest layers: unit, mutation\n", true, true, false, false},
		{"review line adds the sweep", "# Goal\nrun\n\nType: backend\n\nTest layers: unit\nReview: " + review + "\n", true, true, true, false},
		{"fenced review line adds nothing", "# Goal\nrun\n\nType: backend\n\nTest layers: unit\n\n```md\nReview: " + review + "\n```\n", true, true, false, false},
		{"indented review line adds nothing", "# Goal\nrun\n\nType: backend\n\nTest layers: unit\n\n  Review: " + review + "\n", true, true, false, false},
		{"e2e layer adds the browser rule", "# Goal\nrun\n\nType: backend\n\nTest layers: unit, e2e\n", true, true, false, true},
		{"upper case e2e layer adds the browser rule", "# Goal\nrun\n\nType: backend\n\nTest layers: unit, E2E\n", true, true, false, true},
		{"fenced e2e layer adds nothing", "# Goal\nrun\n\nType: backend\n\n```md\nTest layers: unit, e2e\n```\n", true, true, false, false},
		{"ui type adds the browser rule", "# Goal\nrun\n\nType: ui\n\nTest layers: unit\n", true, true, false, true},
		{"fenced ui type adds nothing", "# Goal\nrun\n\nType: backend\n\n```md\nType: ui\n```\n", true, true, false, false},
		{"both conditions add all four", "# Goal\nrun\n\nType: ui\n\nTest layers: e2e\nReview: " + review + "\n", true, true, true, true},
	}
	for _, role := range []string{"implementer", "critical-implementer", "tester"} {
		roleFile := soh835Role(t, role)
		for _, tc := range cases {
			t.Run(role+"/"+tc.name, func(t *testing.T) {
				prompt := ComposePrompt(roleFile, role, "worker", tc.brief, "/report.md", soh835Ctx(nil), composeEnv(t), "codex", "", "", false)
				for _, rule := range []struct {
					line string
					want bool
				}{{soh835Production, tc.wantProduction}, {soh835Obligation, tc.wantObligation}, {soh835Sweep, tc.wantSweep}, {soh835E2E, tc.wantE2E}} {
					if got := soh835Count(t, prompt, rule.line); got != boolCount(rule.want) {
						t.Fatalf("rule count=%d want %d: %q", got, boolCount(rule.want), prompt)
					}
				}
				if !tc.wantProduction {
					return
				}
				// The block sits after the role body and before the brief.
				body := strings.Index(prompt, "Role body of "+role+".")
				brief := strings.Index(prompt, "# Brief\n\n"+tc.brief)
				rule := strings.Index(prompt, soh835Production)
				if body < 0 || brief < 0 || rule < 0 || !(body < rule && rule < brief) {
					t.Fatalf("the rules sit outside the role body and the brief: body=%d rule=%d brief=%d", body, rule, brief)
				}
			})
		}
	}
}

// TestSoh835OtherRolesKeepThePrompt is E1's other half: the match is the
// resolved role string only, so no other role's prompt changes — with the
// switch on and with it off alike.
func TestSoh835OtherRolesKeepThePrompt(t *testing.T) {
	rules := []string{soh835Production, soh835Obligation, soh835Sweep, soh835E2E}
	brief := "# Goal\nrun\n\nType: ui\n\nTest layers: unit, e2e\nReview: /tmp/x/brief.md\n"
	for _, role := range []string{"reviewer", "security-reviewer", "scouter", "researcher", "tasker", "designer", "validator", "job-orchestrator", "planner", "Implementer", "implementer.append", ""} {
		t.Run("role="+role, func(t *testing.T) {
			roleFile := soh835Role(t, role)
			on := ComposePrompt(roleFile, role, "worker", brief, "/report.md", soh835Ctx(nil), composeEnv(t), "codex", "", "", false)
			off := ComposePrompt(roleFile, role, "worker", brief, "/report.md", soh835Ctx(map[string]string{"test_strength": "off"}), composeEnv(t), "codex", "", "", false)
			if on != off {
				t.Fatalf("test_strength changed the %s prompt", role)
			}
			for _, rule := range rules {
				if strings.Contains(on, rule) {
					t.Fatalf("the %s prompt carries a test-strength rule: %q", role, on)
				}
			}
			if strings.Contains(on, "Obligation mutants") || strings.Contains(on, "## Sweep") {
				t.Fatalf("the %s prompt carries a test-strength report section: %q", role, on)
			}
		})
	}
}

// TestSoh835TestStrengthSwitch is E2: only the exact value off removes the
// lines; the default on, an empty entry and any other value keep them, read
// with the same precedence worker_context uses (environment first).
func TestSoh835TestStrengthSwitch(t *testing.T) {
	roleFile := soh835Role(t, "implementer")
	brief := "# Goal\nrun\n\nType: backend\n\nTest layers: unit, mutation\n"
	for _, tc := range []struct {
		name    string
		entries map[string]string
		env     platform.Env
		want    bool
	}{
		{"default on", nil, platform.Env{"SOHO_SKILL_DIR": t.TempDir()}, true},
		{"on", map[string]string{"test_strength": "on"}, platform.Env{"SOHO_SKILL_DIR": t.TempDir()}, true},
		{"off", map[string]string{"test_strength": "off"}, platform.Env{"SOHO_SKILL_DIR": t.TempDir()}, false},
		{"empty entry falls back to on", map[string]string{"test_strength": ""}, platform.Env{"SOHO_SKILL_DIR": t.TempDir()}, true},
		{"upper case off is another value", map[string]string{"test_strength": "OFF"}, platform.Env{"SOHO_SKILL_DIR": t.TempDir()}, true},
		{"another word is another value", map[string]string{"test_strength": "no"}, platform.Env{"SOHO_SKILL_DIR": t.TempDir()}, true},
		{"zero is another value", map[string]string{"test_strength": "0"}, platform.Env{"SOHO_SKILL_DIR": t.TempDir()}, true},
		{"environment off", nil, platform.Env{"SOHO_SKILL_DIR": t.TempDir(), "SOHO_TEST_STRENGTH": "off"}, false},
		{"environment wins over the file", map[string]string{"test_strength": "off"}, platform.Env{"SOHO_SKILL_DIR": t.TempDir(), "SOHO_TEST_STRENGTH": "on"}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			prompt := ComposePrompt(roleFile, "implementer", "worker", brief, "/report.md", soh835Ctx(tc.entries), tc.env, "codex", "", "", false)
			if got := strings.Count(prompt, soh835Production); got != boolCount(tc.want) {
				t.Fatalf("production rule count=%d want %d", got, boolCount(tc.want))
			}
			if got := strings.Count(prompt, soh835Obligation); got != boolCount(tc.want) {
				t.Fatalf("obligation rule count=%d want %d", got, boolCount(tc.want))
			}
		})
	}
}

// TestSoh835OffRemovesConditionalRules is F2: `test_strength=off` removes all
// four rules — the two conditional rules included — and under `on` each
// conditional brief carries its own rule back (sweep only with a `Review:`
// line, browser only with an e2e layer).
func TestSoh835OffRemovesConditionalRules(t *testing.T) {
	roleFile := soh835Role(t, "implementer")
	cases := []struct {
		name               string
		brief              string
		wantSweep, wantE2E bool
	}{
		{"review brief", "# Goal\nrun\n\nType: backend\n\nTest layers: unit\nReview: /report.md\n", true, false},
		{"e2e brief", "# Goal\nrun\n\nType: backend\n\nTest layers: unit, e2e\n", false, true},
	}
	for _, tc := range cases {
		t.Run("off/"+tc.name, func(t *testing.T) {
			prompt := ComposePrompt(roleFile, "implementer", "worker", tc.brief, "/report.md", soh835Ctx(map[string]string{"test_strength": "off"}), composeEnv(t), "codex", "", "", false)
			for _, rule := range []string{soh835Production, soh835Obligation, soh835Sweep, soh835E2E} {
				if got := soh835Count(t, prompt, rule); got != 0 {
					t.Fatalf("under off the %s rule count=%d, want 0: %q", rule, got, prompt)
				}
			}
		})
		t.Run("on/"+tc.name, func(t *testing.T) {
			prompt := ComposePrompt(roleFile, "implementer", "worker", tc.brief, "/report.md", soh835Ctx(nil), composeEnv(t), "codex", "", "", false)
			for _, rule := range []struct {
				line string
				want int
			}{{soh835Production, 1}, {soh835Obligation, 1}, {soh835Sweep, boolCount(tc.wantSweep)}, {soh835E2E, boolCount(tc.wantE2E)}} {
				if got := soh835Count(t, prompt, rule.line); got != rule.want {
					t.Fatalf("under on the rule count=%d want %d: %q", got, rule.want, prompt)
				}
			}
		})
	}
}

// TestSoh835LintAsksForTestLayers is E3: the warning, on the three roles only,
// never a refusal, and silent under brief_lint=off.
func TestSoh835LintAsksForTestLayers(t *testing.T) {
	repo, env := scopeFixtureRepo(t, map[string]string{"a.txt": "x\n"})
	cases := []struct {
		name  string
		extra []string
		opts  BriefLintOptions
		want  bool
	}{
		{"implementer without the line", nil, BriefLintOptions{Role: "implementer"}, true},
		{"critical-implementer without the line", nil, BriefLintOptions{Role: "critical-implementer"}, true},
		{"tester without the line", nil, BriefLintOptions{Role: "tester"}, true},
		{"reviewer never warns", nil, BriefLintOptions{Role: "reviewer"}, false},
		{"no role never warns", nil, BriefLintOptions{}, false},
		{"a declared layer silences it", []string{"Test layers: unit, mutation"}, BriefLintOptions{Role: "implementer"}, false},
		{"an empty list still asks", []string{"Test layers:"}, BriefLintOptions{Role: "implementer"}, true},
		{"a fenced line still asks", []string{"```md", "Test layers: unit", "```"}, BriefLintOptions{Role: "implementer"}, true},
		{"a read-only role never warns", nil, BriefLintOptions{ReadOnly: true, Role: "implementer"}, false},
		{"an amendment keeps the original brief", nil, BriefLintOptions{PathsOnly: true, Role: "implementer"}, false},
	}
	for _, tc := range cases {
		for _, mode := range []string{"warn", "strict"} {
			t.Run(tc.name+"/"+mode, func(t *testing.T) {
				env["SOHO_BRIEF_LINT"] = mode
				file := soh599Brief(t, repo, "backend", "Do the slice.", "Done.", tc.extra, []string{"a.txt"})
				got := soh599Lint(t, file, env, tc.opts)
				if soh599Warns(got.Warnings, soh835LintLayers) != tc.want {
					t.Errorf("Warnings = %#v, want the Test layers warning=%v", got.Warnings, tc.want)
				}
				// E3: the suggestion never refuses, strict included.
				if strings.Contains(got.MissingMessage, "Test layers") {
					t.Errorf("MissingMessage = %q, want no Test layers refusal", got.MissingMessage)
				}
				for _, unseen := range got.UnseenPaths {
					if strings.Contains(unseen, "Test layers") {
						t.Errorf("UnseenPaths = %q, want no Test layers refusal", unseen)
					}
				}
			})
		}
	}
	env["SOHO_BRIEF_LINT"] = "off"
	file := soh599Brief(t, repo, "backend", "Do the slice.", "Done.", nil, []string{"a.txt"})
	if got := soh599Lint(t, file, env, BriefLintOptions{Role: "implementer"}); soh599Warns(got.Warnings, soh835LintLayers) {
		t.Errorf("off: Warnings = %#v, want silence", got.Warnings)
	}
}

// TestSoh835LintWarningNamesTheBrief pins the warning's shape: it names the
// brief it read, like the neighbouring brief-quality suggestions.
func TestSoh835LintWarningNamesTheBrief(t *testing.T) {
	repo, env := scopeFixtureRepo(t, map[string]string{"a.txt": "x\n"})
	env["SOHO_BRIEF_LINT"] = "warn"
	file := soh599Brief(t, repo, "backend", "Do the slice.", "Done.", nil, []string{"a.txt"})
	got := soh599Lint(t, file, env, BriefLintOptions{Role: "implementer"})
	want := "brief " + file + " " + soh835LintLayers
	if !soh599Warns(got.Warnings, want) {
		t.Fatalf("Warnings = %#v, want %q", got.Warnings, want)
	}
}
