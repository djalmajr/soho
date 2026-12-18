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

// readSOH811Fixture reads one of the two real first-run captures of
// internal/startup/testdata (byte-identical to the real screens, per the
// SOH-811 review's fixture-parity check).
func readSOH811Fixture(t *testing.T, name string) string {
	t.Helper()
	data, err := os.ReadFile("testdata/" + name)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// TestClaudeFirstRunCaptureBlocks pins class variant F1.1: each real
// capture blocks while the dialog owns the bottom of the frame — its own
// key-hint line is the last non-empty line of the frame. Trailing blank
// lines are ignored when finding that line.
func TestClaudeFirstRunCaptureBlocks(t *testing.T) {
	apiKey := readSOH811Fixture(t, "claude-first-run-api-key.txt")
	theme := readSOH811Fixture(t, "claude-first-run-theme.txt")
	for _, tc := range []struct {
		name, screen string
		reason       string
	}{
		{"api key capture", apiKey, ReasonSignInRequired},
		{"api key capture with trailing blank lines", apiKey + "\n\n\n", ReasonSignInRequired},
		{"theme capture", theme, ReasonFirstUseWizard},
		{"theme capture with trailing blank lines", theme + "\n\n\n", ReasonFirstUseWizard},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := EvaluateClaudeFirstRun(tc.screen, true)
			if !got.Refuses() || got.Reason != tc.reason {
				t.Fatalf("EvaluateClaudeFirstRun(%q) = %+v, want blocked %s", tc.screen, got, tc.reason)
			}
		})
	}
}

// TestClaudeFirstRunComposerAfterCaptureStaysReady pins class variant
// F1.2: a ready composer after a first-run capture means the frame has
// moved on — the dialog no longer owns the bottom — so the spawn stays
// ready. This is the false positive the three-line tail count produced.
func TestClaudeFirstRunComposerAfterCaptureStaysReady(t *testing.T) {
	const composer = "❯ Try \"add a feature\" or describe a task\n\n? for shortcuts · ← for agents\n"
	for _, tc := range []struct{ name, screen string }{
		{"api key capture above composer", readSOH811Fixture(t, "claude-first-run-api-key.txt") + composer},
		{"theme capture above composer", readSOH811Fixture(t, "claude-first-run-theme.txt") + composer},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := EvaluateClaudeFirstRun(tc.screen, true); got.Refuses() {
				t.Fatalf("EvaluateClaudeFirstRun(%q) = %+v, want observed (composer owns the frame)", tc.screen, got)
			}
		})
	}
}

// TestClaudeFirstRunOutputAfterCaptureStaysReady pins class variant F1.3:
// one line of command output after a first-run capture also means the
// frame has moved on — not blocked.
func TestClaudeFirstRunOutputAfterCaptureStaysReady(t *testing.T) {
	for _, tc := range []struct{ name, screen string }{
		{"api key capture above output", readSOH811Fixture(t, "claude-first-run-api-key.txt") + "compiled 42 packages in 1.2s\n"},
		{"theme capture above output", readSOH811Fixture(t, "claude-first-run-theme.txt") + "✻ Brewed for 3s\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := EvaluateClaudeFirstRun(tc.screen, true); got.Refuses() {
				t.Fatalf("EvaluateClaudeFirstRun(%q) = %+v, want observed (output owns the frame)", tc.screen, got)
			}
		})
	}
}

// TestClaudeFirstRunWrappedHintBlocks pins class variants F1.1 and F1.2
// of the round-2 correction (E1): a narrow terminal wraps the footer's
// key hint over two lines. The hint owns the frame bottom when the last
// non-empty line, or the last two non-empty lines joined with one space,
// equals or ends with the full hint — so a wrapped hint still refuses.
// The reviewer's probe variants (wrapped after "esc to" and after
// "enter to") are the first two cases; the separator wrap is another
// point of the same class.
func TestClaudeFirstRunWrappedHintBlocks(t *testing.T) {
	apiKey := readSOH811Fixture(t, "claude-first-run-api-key.txt")
	theme := readSOH811Fixture(t, "claude-first-run-theme.txt")
	for _, tc := range []struct {
		name, screen string
		reason       string
	}{
		{"api key hint wrapped after esc to", strings.Replace(apiKey, "enter to confirm · esc to cancel", "enter to confirm · esc to\ncancel", 1), ReasonSignInRequired},
		{"api key hint wrapped after the separator", strings.Replace(apiKey, "enter to confirm · esc to cancel", "enter to confirm ·\nesc to cancel", 1), ReasonSignInRequired},
		{"theme hint wrapped after enter to", strings.Replace(theme, "↑/↓ to navigate · enter to continue · ctrl+t to disable highlighting", "↑/↓ to navigate · enter to\ncontinue · ctrl+t to disable highlighting", 1), ReasonFirstUseWizard},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := EvaluateClaudeFirstRun(tc.screen, true)
			if !got.Refuses() || got.Reason != tc.reason {
				t.Fatalf("EvaluateClaudeFirstRun(%q) = %+v, want blocked %s", tc.screen, got, tc.reason)
			}
		})
	}
}

// TestClaudeFirstRunTripleWrappedHintStaysReady pins the join boundary of
// the wrapped-hint rule: only the last two non-empty lines ever join, so
// a hint split over three lines does not own the frame bottom and the
// spawn stays ready.
func TestClaudeFirstRunTripleWrappedHintStaysReady(t *testing.T) {
	apiKey := strings.Replace(readSOH811Fixture(t, "claude-first-run-api-key.txt"), "enter to confirm · esc to cancel", "enter to confirm · esc\nto\ncancel", 1)
	if got := EvaluateClaudeFirstRun(apiKey, true); got.Refuses() {
		t.Fatalf("three-line wrapped hint was refused: %+v", got)
	}
}

// TestClaudeFirstRunWrappedCaptureWithComposerStaysReady pins class
// variant F1.4 for the wrapped captures: a ready composer after a wrapped
// first-run dialog means the frame has moved on — the spawn stays ready.
func TestClaudeFirstRunWrappedCaptureWithComposerStaysReady(t *testing.T) {
	const composer = "❯ Try \"add a feature\" or describe a task\n"
	for _, tc := range []struct{ name, screen string }{
		{"wrapped api key capture above composer", strings.Replace(readSOH811Fixture(t, "claude-first-run-api-key.txt"), "enter to confirm · esc to cancel", "enter to confirm · esc to\ncancel", 1) + composer},
		{"wrapped theme capture above composer", strings.Replace(readSOH811Fixture(t, "claude-first-run-theme.txt"), "↑/↓ to navigate · enter to continue · ctrl+t to disable highlighting", "↑/↓ to navigate · enter to\ncontinue · ctrl+t to disable highlighting", 1) + composer},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := EvaluateClaudeFirstRun(tc.screen, true); got.Refuses() {
				t.Fatalf("EvaluateClaudeFirstRun(%q) = %+v, want observed (composer owns the frame)", tc.screen, got)
			}
		})
	}
}
