package startup

import (
	"os"
	"strconv"
	"strings"
	"testing"
	"unicode/utf8"
)

// TestEvaluateClaudeFirstRun pins SOH-811 E1: claude's first-run API-key
// question ("Detected a custom API key in your environment … Do you want
// to use this API key?") refuses with sign-in-required, and the onboarding
// theme screen refuses with first-use-wizard. Like EvaluatePiLogin, a
// failed read never refuses, and the block must own the bottom of the
// visible frame: the whole dialog — anchor, its own lines in order and the
// key hint — must parse completely from the last anchor to the end of the
// frame (SOH-811b E1), so the same block above a live composer, or any
// other text after it, does not refuse.
func TestEvaluateClaudeFirstRun(t *testing.T) {
	apiKeyFixture, err := os.ReadFile("testdata/claude-first-run-api-key.txt")
	if err != nil {
		t.Fatal(err)
	}
	themeFixture, err := os.ReadFile("testdata/claude-first-run-theme.txt")
	if err != nil {
		t.Fatal(err)
	}
	// The API-key block in scrolled history above a ready prompt: output
	// after the dialog means the frame belongs to the composer.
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

// readSOH811Fixture reads one of the real first-run captures of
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

// wrapAt splits text at the rune boundary idx — the shape a terminal wrap
// leaves at one column. Whitespace-insensitive whole-block matching must
// rejoin every such split (SOH-811b E1).
func wrapAt(text string, idx int) string {
	return text[:idx] + "\n" + text[idx:]
}

// runeSplitPoints returns every interior rune-boundary offset of text — the
// columns a terminal can wrap at.
func runeSplitPoints(text string) []int {
	var points []int
	for i := 0; i < len(text); {
		_, size := utf8.DecodeRuneInString(text[i:])
		i += size
		if i < len(text) {
			points = append(points, i)
		}
	}
	return points
}

// replaceOnce is strings.Replace restricted to the first occurrence, the
// shape every wrap fixture below uses (each anchor and hint appears once
// per capture).
func replaceOnce(screen, old, new string) string {
	return strings.Replace(screen, old, new, 1)
}

// TestClaudeFirstRunCaptureBlocks pins class variant R.1: each real
// capture blocks as captured while the dialog owns the bottom of the
// frame. Trailing blank lines are invisible to the matchers and ignored.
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

// TestClaudeFirstRunComposerAfterCaptureStaysReady pins the ready-frame
// guard: a ready composer after a first-run capture means the frame has
// moved on — the dialog no longer owns the bottom — so the spawn stays
// ready.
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

// TestClaudeFirstRunOutputAfterCaptureStaysReady pins the output guard:
// command output after a first-run capture also means the frame has moved
// on — not blocked.
func TestClaudeFirstRunOutputAfterCaptureStaysReady(t *testing.T) {
	for _, tc := range []struct{ name, screen string }{
		{"api key capture above output", readSOH811Fixture(t, "claude-first-run-api-key.txt") + "compiled 42 packages in 1.2s\n"},
		{"theme capture above output", readSOH811Fixture(t, "claude-first-run-theme.txt") + "✻ Brewed for 3s\n"},
		{"api key capture above other line", readSOH811Fixture(t, "claude-first-run-api-key.txt") + "done\n"},
		{"theme capture above other line", readSOH811Fixture(t, "claude-first-run-theme.txt") + "done\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := EvaluateClaudeFirstRun(tc.screen, true); got.Refuses() {
				t.Fatalf("EvaluateClaudeFirstRun(%q) = %+v, want observed (output owns the frame)", tc.screen, got)
			}
		})
	}
}

// TestClaudeFirstRunWrappedHintBlocks pins class variant F1.1 and the
// round-2 wrap cases: a narrow terminal wraps the key hint over two lines,
// possibly mid-word ("cance"/"l", "Conf"/"irm"-shaped splits). Whitespace
// only ever changes by the wrap, so every two-line wrap of the hint still
// refuses.
func TestClaudeFirstRunWrappedHintBlocks(t *testing.T) {
	apiKey := readSOH811Fixture(t, "claude-first-run-api-key.txt")
	theme := readSOH811Fixture(t, "claude-first-run-theme.txt")
	const apiHint = "enter to confirm · esc to cancel"
	const themeHint = "↑/↓ to navigate · enter to continue · ctrl+t to disable highlighting"
	for _, tc := range []struct {
		name, screen string
		reason       string
	}{
		{"api key hint wrapped after esc to", replaceOnce(apiKey, apiHint, "enter to confirm · esc to\ncancel"), ReasonSignInRequired},
		{"api key hint wrapped after the separator", replaceOnce(apiKey, apiHint, "enter to confirm ·\nesc to cancel"), ReasonSignInRequired},
		{"api key hint wrapped mid-word", replaceOnce(apiKey, apiHint, "enter to confirm · esc to cance\nl"), ReasonSignInRequired},
		{"theme hint wrapped after enter to", replaceOnce(theme, themeHint, "↑/↓ to navigate · enter to\ncontinue · ctrl+t to disable highlighting"), ReasonFirstUseWizard},
		{"theme hint wrapped mid-word", replaceOnce(theme, themeHint, "↑/↓ to navigate · enter to continue · ctrl+t to disable high\nlighting"), ReasonFirstUseWizard},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := EvaluateClaudeFirstRun(tc.screen, true)
			if !got.Refuses() || got.Reason != tc.reason {
				t.Fatalf("EvaluateClaudeFirstRun(%q) = %+v, want blocked %s", tc.screen, got, tc.reason)
			}
		})
	}
}

// TestClaudeFirstRunTripleWrappedHintBlocks pins class variant F1.2: a
// hint split over three lines is still the same whitespace-free text, so
// the dialog still refuses. (The round-3 review's two-line join boundary
// made these stay ready; the whole-block match removed that boundary.)
func TestClaudeFirstRunTripleWrappedHintBlocks(t *testing.T) {
	apiKey := readSOH811Fixture(t, "claude-first-run-api-key.txt")
	theme := readSOH811Fixture(t, "claude-first-run-theme.txt")
	for _, tc := range []struct {
		name, screen string
		reason       string
	}{
		{"api key hint wrapped over three lines", replaceOnce(apiKey, "enter to confirm · esc to cancel", "enter to confirm · esc\nto\ncancel"), ReasonSignInRequired},
		{"theme hint wrapped over three lines", replaceOnce(theme, "↑/↓ to navigate · enter to continue · ctrl+t to disable highlighting", "↑/↓ to navigate ·\nenter to continue ·\nctrl+t to disable highlighting"), ReasonFirstUseWizard},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := EvaluateClaudeFirstRun(tc.screen, true)
			if !got.Refuses() || got.Reason != tc.reason {
				t.Fatalf("EvaluateClaudeFirstRun(%q) = %+v, want blocked %s", tc.screen, got, tc.reason)
			}
		})
	}
}

// TestClaudeFirstRunAnchorWrapsBlock pins class variant F2.1: a wrapped
// dialog anchor — the API-key echo value, the API question, the theme
// title — is the same whitespace-free text, so the block still parses.
func TestClaudeFirstRunAnchorWrapsBlock(t *testing.T) {
	apiKey := readSOH811Fixture(t, "claude-first-run-api-key.txt")
	theme := readSOH811Fixture(t, "claude-first-run-theme.txt")
	for _, tc := range []struct {
		name, screen string
		reason       string
	}{
		{"api key echo split inside value", replaceOnce(apiKey, "ANTHROPIC_API_KEY: sk-ant-...sk-ant-dummy-soh811", "ANTHROPIC_API_KEY: sk-ant-...sk-ant-\ndummy-soh811"), ReasonSignInRequired},
		{"api question split", replaceOnce(apiKey, "Do you want to use this API key?", "Do you want to use this\nAPI key?"), ReasonSignInRequired},
		{"api title split", replaceOnce(apiKey, "Detected a custom API key in your environment", "Detected a custom API key in your\nenvironment"), ReasonSignInRequired},
		{"theme title split", replaceOnce(theme, "Choose the text style that looks best with your terminal", "Choose the text style that looks best with your\nterminal"), ReasonFirstUseWizard},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := EvaluateClaudeFirstRun(tc.screen, true)
			if !got.Refuses() || got.Reason != tc.reason {
				t.Fatalf("EvaluateClaudeFirstRun(%q) = %+v, want blocked %s", tc.screen, got, tc.reason)
			}
		})
	}
}

// TestClaudeFirstRunWrappedCaptureWithComposerStaysReady pins the
// ready-frame guard for the wrapped captures: a ready composer after a
// wrapped first-run dialog means the frame has moved on — ready.
func TestClaudeFirstRunWrappedCaptureWithComposerStaysReady(t *testing.T) {
	const composer = "❯ Try \"add a feature\" or describe a task\n"
	for _, tc := range []struct{ name, screen string }{
		{"wrapped api key capture above composer", replaceOnce(readSOH811Fixture(t, "claude-first-run-api-key.txt"), "enter to confirm · esc to cancel", "enter to confirm · esc to\ncancel") + composer},
		{"wrapped theme capture above composer", replaceOnce(readSOH811Fixture(t, "claude-first-run-theme.txt"), "↑/↓ to navigate · enter to continue · ctrl+t to disable highlighting", "↑/↓ to navigate · enter to\ncontinue · ctrl+t to disable highlighting") + composer},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := EvaluateClaudeFirstRun(tc.screen, true); got.Refuses() {
				t.Fatalf("EvaluateClaudeFirstRun(%q) = %+v, want observed (composer owns the frame)", tc.screen, got)
			}
		})
	}
}

// TestClaudeFirstRunWrapSweep is the SOH-811b E4 sweep for the two claude
// dialogs: every wrap point of each hint and of each anchor (every
// character boundary) still blocks, and the frame that is not the dialog —
// text between the last dialog line and the hint, output quoting the hint,
// the whole block followed by any other line — stays ready.
func TestClaudeFirstRunWrapSweep(t *testing.T) {
	const apiHint = "enter to confirm · esc to cancel"
	const themeHint = "↑/↓ to navigate · enter to continue · ctrl+t to disable highlighting"
	const apiAnchor = "Detected a custom API key in your environment"
	const themeAnchor = "Choose the text style that looks best with your terminal"
	for _, dialog := range []struct {
		name, fixture, hint, anchor string
		reason                      string
	}{
		{"api key", readSOH811Fixture(t, "claude-first-run-api-key.txt"), apiHint, apiAnchor, ReasonSignInRequired},
		{"theme", readSOH811Fixture(t, "claude-first-run-theme.txt"), themeHint, themeAnchor, ReasonFirstUseWizard},
	} {
		for _, pt := range runeSplitPoints(dialog.hint) {
			t.Run(dialog.name+" hint wrap at "+strconv.Itoa(pt), func(t *testing.T) {
				assertBlocked(t, EvaluateClaudeFirstRun(replaceOnce(dialog.fixture, dialog.hint, wrapAt(dialog.hint, pt)), true), dialog.reason)
			})
		}
		for _, pt := range runeSplitPoints(dialog.anchor) {
			t.Run(dialog.name+" anchor wrap at "+strconv.Itoa(pt), func(t *testing.T) {
				assertBlocked(t, EvaluateClaudeFirstRun(replaceOnce(dialog.fixture, dialog.anchor, wrapAt(dialog.anchor, pt)), true), dialog.reason)
			})
		}
		// A wrap into three lines: split the hint at two interior rune
		// boundaries, near the one-third and two-thirds points.
		ps := runeSplitPoints(dialog.hint)
		third, twoThirds := ps[len(ps)/3], ps[2*len(ps)/3]
		t.Run(dialog.name+" hint wrapped over three lines", func(t *testing.T) {
			// Insert the later boundary first so the earlier offset stays
			// valid (the newline shifts every byte after it).
			wrapped := wrapAt(wrapAt(dialog.hint, twoThirds), third)
			assertBlocked(t, EvaluateClaudeFirstRun(replaceOnce(dialog.fixture, dialog.hint, wrapped), true), dialog.reason)
		})
		// Text between the last dialog line and the hint is not the
		// dialog: the block must parse completely, ending with the hint.
		t.Run(dialog.name+" text before the hint is not the dialog", func(t *testing.T) {
			var out []string
			inserted := false
			for _, line := range strings.Split(dialog.fixture, "\n") {
				if !inserted && strings.Contains(line, dialog.hint) {
					out = append(out, "  compiled 42 packages")
					inserted = true
				}
				out = append(out, line)
			}
			if !inserted {
				t.Fatalf("fixture did not contain the hint line")
			}
			if got := EvaluateClaudeFirstRun(strings.Join(out, "\n"), true); got.Refuses() {
				t.Fatalf("EvaluateClaudeFirstRun = %+v, want observed", got)
			}
		})
		// Output quoting the hint, and the whole block followed by any
		// other line, stay ready (F3.1, F3.2).
		t.Run(dialog.name+" hint quoted in output", func(t *testing.T) {
			if got := EvaluateClaudeFirstRun(dialog.fixture+"output: "+dialog.hint+"\n", true); got.Refuses() {
				t.Fatalf("EvaluateClaudeFirstRun = %+v, want observed", got)
			}
		})
		t.Run(dialog.name+" block followed by another line", func(t *testing.T) {
			if got := EvaluateClaudeFirstRun(dialog.fixture+"✻ Brewed for 3s\n", true); got.Refuses() {
				t.Fatalf("EvaluateClaudeFirstRun = %+v, want observed", got)
			}
		})
	}
}

func assertBlocked(t *testing.T, got Evaluation, reason string) {
	t.Helper()
	if !got.Refuses() || got.Reason != reason {
		t.Fatalf("Evaluate = %+v, want blocked %s", got, reason)
	}
}

// TestClaudeFirstRunBoxTailStaysReady pins class variant F3.2 (SOH-811b
// correction round 1) for both claude captures: a box-only line below the
// hint — the frame's rule characters, "────" or "+" — means the frame
// moved on. The reviewed blockLines dropped box-only lines everywhere, so
// a rule below the dialog still blocked; box-only lines are dropped above
// the hint only. Trailing blank lines stay invisible (the read's tail), as
// TestClaudeFirstRunCaptureBlocks pins.
func TestClaudeFirstRunBoxTailStaysReady(t *testing.T) {
	for _, dialog := range []struct{ name, fixture string }{
		{"api key", readSOH811Fixture(t, "claude-first-run-api-key.txt")},
		{"theme", readSOH811Fixture(t, "claude-first-run-theme.txt")},
	} {
		for _, tail := range []string{"────────────────────────────────────────", "+", "╌╌╌╌╌╌╌╌", "││"} {
			t.Run(dialog.name+" box tail "+tail, func(t *testing.T) {
				if got := EvaluateClaudeFirstRun(dialog.fixture+tail+"\n", true); got.Refuses() {
					t.Fatalf("EvaluateClaudeFirstRun(%s+box tail) = %+v, want observed (box-only tail is not the dialog)", dialog.name, got)
				}
			})
		}
		t.Run(dialog.name+" box tail with blank lines stays ready", func(t *testing.T) {
			if got := EvaluateClaudeFirstRun(dialog.fixture+"────────\n\n\n", true); got.Refuses() {
				t.Fatalf("EvaluateClaudeFirstRun(%s+box tail+blanks) = %+v, want observed", dialog.name, got)
			}
		})
	}
}
