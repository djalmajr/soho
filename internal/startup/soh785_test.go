package startup

import (
	"strings"
	"testing"
)

// SOH-785 stage b: the fx sign-in screen evaluator. The positive fixture is
// the fx 0.0.20 sign-in screen, captured on 2026-12-17 from the installed
// fx 0.0.20 (fx --version reports 0.0.20) with tmux capture-pane -p in a
// 100x30 pane, HOME and FX_HOME pointed at a pristine temporary directory so
// no real state dir was read or written; trailing pane padding is stripped.
// The full capture is kept beside this slice's report as
// soh785b-impl-20261217T130727.probe.fx-screen.txt.

const fxSignInScreen020 = `𝒇x v0.0.20 · Run /help for commands

┃
────────────────────────────────────────────────────────────────────────────────────────────────────
   Welcome to fx

   fx can access AI models with an account, subscription, or API key.
   Choose a sign-in option below, or add your own API key.

   You can change this anytime with /provider.

   Get started
   › Sign in with Vercel
     Sign in with Google (AI Ultra)
     Gemini API key
     Sign in with Codex
     Sign in with Grok
     Add an API key
   ⚠︎ Note: fx is experimental and defaults to auto mode. Learn more


   esc to set up later · explore all commands with /help


────────────────────────────────────────────────────────────────────────────────────────────────────
auto · gemini-4-neon`

// fxComposerScreen020 is the same fx 0.0.20 capture with the sign-in menu
// block removed (every line from "Welcome to fx" through the
// "esc to set up later" hint): the frame a signed-in fx opens without the
// menu. A live signed-in composer capture needs real fx credentials, which
// this slice may not run, so the negative fixture is derived from the same
// capture rather than captured.
const fxComposerScreen020 = `𝒇x v0.0.20 · Run /help for commands

┃
────────────────────────────────────────────────────────────────────────────────────────────────────


────────────────────────────────────────────────────────────────────────────────────────────────────
auto · gemini-4-neon`

// fxSignInScreen018 is the observed fx v0.0.18 sign-in frame pinned by the
// native dispatch test (internal/cli/dispatch_hc_test.go:1701): the menu
// lines carry the transcript-box border prefix and the menu carries no
// choice line, proving the evaluator does not depend on one fx version's
// rendering.
const fxSignInScreen018 = "𝑧x v0.0.18 · Run /help for commands\n┃ Welcome to fx\n┃ Choose a sign-in option below, or add your own API key.\n┃ esc to set up later · explore all commands with /help\nask · grok-4.7 · high\n"

func TestSoh785FxSignInMenuIsRecognized(t *testing.T) {
	// [E2] the fixture sign-in screen refuses with the sign-in reason.
	ev := EvaluateFxSignIn(fxSignInScreen020, true)
	if !ev.Refuses() {
		t.Fatalf("verdict=%+v, want the sign-in menu to refuse", ev)
	}
	if ev.Verdict != VerdictBlocked || ev.Reason != ReasonSignInRequired || ev.Source != SourceVisible {
		t.Fatalf("evaluation=%+v, want blocked/sign-in-required/visible", ev)
	}
}

func TestSoh785FxOlderMenuShapeIsRecognized(t *testing.T) {
	// The fx v0.0.18 rendering (border prefixes, no choice line) refuses
	// the same way: the match rides the menu's stable control lines.
	ev := EvaluateFxSignIn(fxSignInScreen018, true)
	if !ev.Refuses() || ev.Reason != ReasonSignInRequired {
		t.Fatalf("evaluation=%+v, want blocked/sign-in-required for the v0.0.18 frame", ev)
	}
}

func TestSoh785FxComposerScreenIsSilent(t *testing.T) {
	// [E2] the same capture without the menu block stays observed.
	ev := EvaluateFxSignIn(fxComposerScreen020, true)
	if ev.Refuses() {
		t.Fatalf("verdict=%+v, want observed for the composer screen", ev)
	}
	if ev.Verdict != VerdictObserved || ev.Reason != ReasonVisibleOutput {
		t.Fatalf("evaluation=%+v, want observed/visible-agent-output", ev)
	}
}

func TestSoh785FxFailedReadAndEmptyScreenAreSilent(t *testing.T) {
	// A failed read never refuses, and an empty screen is not a menu.
	if ev := EvaluateFxSignIn(fxSignInScreen020, false); ev.Refuses() {
		t.Fatalf("failed read refused: %+v", ev)
	}
	if ev := EvaluateFxSignIn("", true); ev.Refuses() {
		t.Fatalf("empty screen refused: %+v", ev)
	}
}

func TestSoh785FxMenuUnderLiveComposerIsSilent(t *testing.T) {
	// A menu quoted in scrollback above a live composer does not own the
	// frame: more than three non-empty lines after the hint keep the
	// verdict observed.
	screen := fxSignInScreen020 + "\ncomposer line 1\ncomposer line 2\ncomposer line 3\ncomposer line 4\n"
	if ev := EvaluateFxSignIn(screen, true); ev.Refuses() {
		t.Fatalf("scrolled menu over a live composer refused: %+v", ev)
	}
}

func TestSoh785FxPartialMenuIsSilent(t *testing.T) {
	// The title alone, the control lines without the title, and the title
	// plus the choose line without the hint are not the menu: the block
	// needs all three lines, in order.
	titleOnly := "   Welcome to fx\n"
	withoutTitle := strings.Replace(fxSignInScreen020, "   Welcome to fx\n", "", 1)
	withoutHint := strings.Replace(fxSignInScreen020, "   esc to set up later \u00b7 explore all commands with /help\n", "", 1)
	if withoutTitle == fxSignInScreen020 || withoutHint == fxSignInScreen020 {
		t.Fatal("fixture line replacement did not change the screen")
	}
	for name, screen := range map[string]string{
		"title only": titleOnly,
		"no title":   withoutTitle,
		"no hint":    withoutHint,
	} {
		if ev := EvaluateFxSignIn(screen, true); ev.Refuses() {
			t.Fatalf("%s refused: %+v", name, ev)
		}
	}
}
