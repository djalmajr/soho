package startup

import (
	"os"
	"strings"
	"testing"
)

// TestEvaluateClaudeFirstRun pins SOH-811 E1: claude's first-run API-key
// question ("Detected a custom API key in your environment … Do you want
// to use this API key?") refuses with sign-in-required, and the onboarding
// theme screen refuses with first-use-wizard. Like EvaluatePiLogin, each
// block must own the tail of the visible frame: the same block above a
// live composer does not refuse, and a failed read never refuses.
func TestEvaluateClaudeFirstRun(t *testing.T) {
	apiKeyFixture, err := os.ReadFile("testdata/claude-first-run-api-key.txt")
	if err != nil {
		t.Fatal(err)
	}
	themeFixture, err := os.ReadFile("testdata/claude-first-run-theme.txt")
	if err != nil {
		t.Fatal(err)
	}
	// F1.3: the API-key block in scrolled history above a ready prompt.
	// More than the tail bound of lines follows the footer, so the frame
	// belongs to the composer and the spawn is not blocked.
	apiKeyScrollback := string(apiKeyFixture) +
		"❯ Try \"add a feature\" or describe a task\n" +
		"? for shortcuts · ← for agents\n" +
		"one more line\n" +
		"yet another line\n"
	// The theme block in scrolled history above a live composer: same
	// bound, same verdict.
	themeScrollback := string(themeFixture) +
		"❯ Try \"add a feature\" or describe a task\n" +
		"? for shortcuts · ← for agents\n" +
		"one more line\n" +
		"yet another line\n"
	// The question alone, without the options and footer, is not the
	// first-run question owning the frame.
	const questionOnly = "Detected a custom API key in your environment\n\nDo you want to use this API key?\n"
	const composer = "Claude Code v2.1.352\n\n❯ Try \"add a feature\" or describe a task\n\n? for shortcuts · ← for agents\n"
	for _, tc := range []struct {
		name, screen string
		read         bool
		blocked      bool
		reason       string
	}{
		{"api key fixture", string(apiKeyFixture), true, true, ReasonSignInRequired},
		{"api key uppercase", strings.ToUpper(string(apiKeyFixture)), true, true, ReasonSignInRequired},
		{"theme fixture", string(themeFixture), true, true, ReasonFirstUseWizard},
		{"api key scrollback above composer", apiKeyScrollback, true, false, ""},
		{"theme scrollback above composer", themeScrollback, true, false, ""},
		{"question only", questionOnly, true, false, ""},
		{"composer", composer, true, false, ""},
		{"api key read failure", string(apiKeyFixture), false, false, ""},
		{"theme read failure", string(themeFixture), false, false, ""},
		{"empty", "", true, false, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := EvaluateClaudeFirstRun(tc.screen, tc.read)
			if got.Refuses() != tc.blocked {
				t.Fatalf("EvaluateClaudeFirstRun(%q, %t) = %+v, blocked=%t", tc.screen, tc.read, got, tc.blocked)
			}
			if tc.blocked && (got.Verdict != VerdictBlocked || got.Reason != tc.reason || got.Source != SourceVisible) {
				t.Fatalf("EvaluateClaudeFirstRun(%q, %t) = %+v, want reason %s", tc.screen, tc.read, got, tc.reason)
			}
		})
	}
}
