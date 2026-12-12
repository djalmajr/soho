package dispatch

// SOH-718: a read-only role whose brief asks for a state-changing command in
// a Verify: line or in Expected result code gets one warning (never a
// refusal), naming the commands and an edit role.

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/platform"
)

func writeStateCommandBrief(t *testing.T, body string) string {
	t.Helper()
	brief := filepath.Join(t.TempDir(), "brief.md")
	if err := os.WriteFile(brief, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return brief
}

func lintStateCommandBrief(brief string, mode string, readOnly bool) BriefLintResult {
	return BriefLintFindings(brief, &core.Config{Entries: map[string]core.ConfigEntry{}}, platform.Env{"SOHO_BRIEF_LINT": mode}, BriefLintOptions{ReadOnly: readOnly})
}

func stateCommandWarnings(result BriefLintResult) []string {
	var out []string
	for _, w := range result.Warnings {
		if strings.Contains(w, "a read-only role cannot run state-changing commands") {
			out = append(out, w)
		}
	}
	return out
}

// stateCommandBrief assembles a complete read-only brief; extra lines are
// appended after the Report section (line 9 onward).
func stateCommandBrief(extra ...string) string {
	body := "# Goal\nDo it.\n# Expected result\nDone.\n# Forbidden\nNo commit or push.\n# Report\nDone.\n"
	for _, line := range extra {
		body += line + "\n"
	}
	return body
}

func TestStateCommandVerifyWarnsReadOnly(t *testing.T) {
	// E1
	brief := writeStateCommandBrief(t, stateCommandBrief("Verify: npm ci \u2192 ok"))
	result := lintStateCommandBrief(brief, "warn", true)
	want := fmt.Sprintf("brief %s: a read-only role cannot run state-changing commands the brief asks for: 'npm ci' (line 9); use an edit role (--role implementer) or remove them", brief)
	got := stateCommandWarnings(result)
	if len(got) != 1 || got[0] != want {
		t.Fatalf("E1 warnings = %q, want [%q] (all %q)", got, want, result.Warnings)
	}
	if result.MissingMessage != "" {
		t.Errorf("E1 MissingMessage = %q, want empty", result.MissingMessage)
	}
}

func TestStateCommandExpectedResultInlineAndFenced(t *testing.T) {
	// E2
	body := "# Goal\nDo it.\n# Expected result\n- `pnpm dev` works.\n```\ndocker compose up -d\n```\n# Forbidden\nNo commit or push.\n# Report\nDone.\n"
	brief := writeStateCommandBrief(t, body)
	result := lintStateCommandBrief(brief, "warn", true)
	want := fmt.Sprintf("brief %s: a read-only role cannot run state-changing commands the brief asks for: 'pnpm dev' (line 4), 'docker compose up -d' (line 6); use an edit role (--role implementer) or remove them", brief)
	got := stateCommandWarnings(result)
	if len(got) != 1 || got[0] != want {
		t.Fatalf("E2 warnings = %q, want [%q] (all %q)", got, want, result.Warnings)
	}
}

func TestStateCommandForbiddenOnlyNoWarning(t *testing.T) {
	// E3
	body := "# Goal\nDo it.\n# Expected result\nDone.\n# Forbidden\n- `git push` is forbidden.\n# Report\nDone.\nVerify: go test ./internal/x -run Foo \u2192 ok\n"
	brief := writeStateCommandBrief(t, body)
	result := lintStateCommandBrief(brief, "warn", true)
	if got := stateCommandWarnings(result); len(got) != 0 {
		t.Errorf("E3 warnings = %q, want none", got)
	}
}

func TestStateCommandGoTestNoWarning(t *testing.T) {
	// E4
	brief := writeStateCommandBrief(t, stateCommandBrief("Verify: go test ./internal/x -run Foo \u2192 ok"))
	result := lintStateCommandBrief(brief, "warn", true)
	if got := stateCommandWarnings(result); len(got) != 0 {
		t.Errorf("E4 warnings = %q, want none", got)
	}
}

func TestStateCommandEditRoleNoWarning(t *testing.T) {
	// E5
	brief := writeStateCommandBrief(t, stateCommandBrief("Verify: npm ci \u2192 ok"))
	result := lintStateCommandBrief(brief, "warn", false)
	if got := stateCommandWarnings(result); len(got) != 0 {
		t.Errorf("E5 warnings = %q, want none", got)
	}
}

func TestStateCommandStrictStillWarnsNeverRefuses(t *testing.T) {
	// E6
	brief := writeStateCommandBrief(t, stateCommandBrief("Verify: npm ci \u2192 ok"))
	result := lintStateCommandBrief(brief, "strict", true)
	got := stateCommandWarnings(result)
	if len(got) != 1 {
		t.Fatalf("E6 warnings = %q, want one state-command warning (all %q)", got, result.Warnings)
	}
	if strings.Contains(result.MissingMessage, "state-changing") || strings.Contains(strings.Join(result.UnseenPaths, "\n"), "state-changing") {
		t.Errorf("E6 must warn, never refuse: MissingMessage=%q UnseenPaths=%q", result.MissingMessage, result.UnseenPaths)
	}
}

func TestStateCommandOffSilences(t *testing.T) {
	brief := writeStateCommandBrief(t, stateCommandBrief("Verify: npm ci \u2192 ok"))
	result := lintStateCommandBrief(brief, "off", true)
	if got := stateCommandWarnings(result); len(got) != 0 {
		t.Errorf("brief_lint=off warnings = %q, want none", got)
	}
}

func TestStateCommandCapsAtThreeAndCountsMore(t *testing.T) {
	// E7
	brief := writeStateCommandBrief(t, stateCommandBrief(
		"Verify: npm ci \u2192 ok",
		"Verify: pnpm dev \u2192 ok",
		"Verify: docker run x \u2192 ok",
		"Verify: git push \u2192 ok",
		"Verify: vite \u2192 ok",
	))
	result := lintStateCommandBrief(brief, "warn", true)
	got := stateCommandWarnings(result)
	if len(got) != 1 {
		t.Fatalf("E7 warnings = %q, want one (all %q)", got, result.Warnings)
	}
	for _, want := range []string{"'npm ci' (line 9)", "'pnpm dev' (line 10)", "'docker run x' (line 11)", "and 2 more"} {
		if !strings.Contains(got[0], want) {
			t.Errorf("E7 warning %q missing %q", got[0], want)
		}
	}
	for _, notWant := range []string{"git push", "vite"} {
		if strings.Contains(got[0], notWant) {
			t.Errorf("E7 warning %q must cap at three, contains %q", got[0], notWant)
		}
	}
}

func TestStateCommandLeadingWordsOnly(t *testing.T) {
	// E8
	cases := []struct {
		name    string
		command string
		wantHit bool
	}{
		{"assignment and sudo", "FOO=1 sudo npm install", true},
		{"sudo only", "sudo npm ci", true},
		{"assignment only", "CI=1 pnpm install", true},
		{"word boundary install", "npm installer-check", false},
		{"not leading", "echo npm install", false},
		{"vitest is not vite", "vitest", false},
		{"case sensitive", "NPM INSTALL", false},
		{"vite exact", "vite --host 127.0.0.1", true},
		{"go test not listed", "go test ./internal/x -run Foo", false},
		{"make not listed", "make build", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			brief := writeStateCommandBrief(t, stateCommandBrief("Verify: "+tc.command+" \u2192 ok"))
			result := lintStateCommandBrief(brief, "warn", true)
			got := len(stateCommandWarnings(result)) == 1
			if got != tc.wantHit {
				t.Errorf("command %q hit=%v want %v (warnings %q)", tc.command, got, tc.wantHit, result.Warnings)
			}
		})
	}
}

func TestStateCommandClosedList(t *testing.T) {
	listed := []string{
		"npm install", "npm i", "npm ci", "pnpm install", "pnpm i", "pnpm add",
		"yarn install", "yarn add", "bun install", "bun i", "bun add",
		"pip install", "pip3 install", "uv sync", "uv add", "uv pip install",
		"go install", "go get", "cargo install", "brew install", "apt install", "apt-get install",
		"npm run dev", "npm start", "pnpm dev", "pnpm run dev", "pnpm start",
		"yarn dev", "yarn start", "bun dev", "bun run dev", "vite", "next dev",
		"docker compose up", "docker-compose up", "docker run",
		"git commit", "git push", "git merge", "git rebase", "git checkout", "git switch", "git reset", "git stash",
	}
	for _, command := range listed {
		if !isStateChangingCommand(command) {
			t.Errorf("listed command %q not matched", command)
		}
		if !isStateChangingCommand(command + " --flag") {
			t.Errorf("listed command %q with args not matched", command)
		}
	}
	notListed := []string{"go test ./...", "npm test", "go build ./...", "make", "git status", "docker ps", "npm run build", "yarn build", "bun test"}
	for _, command := range notListed {
		if isStateChangingCommand(command) {
			t.Errorf("unlisted command %q matched", command)
		}
	}
}

func TestStateCommandTruncatesAndQuotesControls(t *testing.T) {
	long := "docker compose up " + strings.Repeat("x", 80)
	brief := writeStateCommandBrief(t, stateCommandBrief("Verify: "+long+" \u2192 ok"))
	result := lintStateCommandBrief(brief, "warn", true)
	got := stateCommandWarnings(result)
	if len(got) != 1 {
		t.Fatalf("warnings = %q, want one", result.Warnings)
	}
	if !strings.Contains(got[0], "'"+long[:60]+"'") {
		t.Errorf("warning %q does not cut the command at 60 characters", got[0])
	}

	tabbed := writeStateCommandBrief(t, stateCommandBrief("Verify: npm\tci \u2192 ok"))
	result = lintStateCommandBrief(tabbed, "warn", true)
	got = stateCommandWarnings(result)
	if len(got) != 1 || !strings.Contains(got[0], `'npm\tci'`) {
		t.Errorf("control-quoted warning = %q, want one naming 'npm\\tci'", got)
	}
}

// TestStateCommandMixedSourcesKeepBriefOrder pins decision 5's brief order
// when both sources hit: Verify hits are collected first, so without the
// final sort an Expected result command on an earlier line would be listed
// after them (review F1).
func TestStateCommandMixedSourcesKeepBriefOrder(t *testing.T) {
	body := "# Goal\nDo it.\n# Expected result\nRun `pnpm dev`.\n# Forbidden\nNo commit or push.\n# Report\nDone.\nVerify: npm ci → ok\n"
	brief := writeStateCommandBrief(t, body)
	got := stateCommandWarnings(lintStateCommandBrief(brief, "warn", true))
	if len(got) != 1 || !strings.Contains(got[0], "'pnpm dev' (line 4), 'npm ci' (line 9)") {
		t.Fatalf("warnings = %q, want 'pnpm dev' (line 4) before 'npm ci' (line 9)", got)
	}
}
