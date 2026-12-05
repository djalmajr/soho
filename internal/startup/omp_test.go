package startup

import (
	"os"
	"strings"
	"testing"
)

// ompWizardScreen is the retained macOS OMP 19.1.1 first-use frame.
const ompWizardScreen = `
                      ████████████
                         ██  ██
                         ██  ██
                         ▒▒  ██
                             ██
                           omp
                    Setup step 1 of 6

    Sign in to your providers
    Pick a provider to sign in — you can connect more
    than one.

    ╭─ Select provider to login ────────────────────╮
    │ ❯ Anthropic (Claude Pro/Max)                │ │
    │   GitHub Copilot                            │ │
    ╰───────────────────────────────────────────────╯

     ↑/↓ select · ⏎ confirm · ⎋ skip · ⌃C exit setup
`

// ompEditorScreen is the settled managed editor: the live composer footer
// with a stale wizard transcript drawn above it.
const ompEditorScreen = `
omp
Setup step 1 of 6
Sign in to your providers

π > ◔ Fixture Model > 🗑 work > ⑂ main ▶── 22% ── 33K─
╰─ ⇧⇥ to change thinking effort
`

// quoteScreen prefixes every line with a prompt quote, as ordinary agent
// output quoting an old wizard frame renders it.
func quoteScreen(screen string) string {
	return "> " + strings.ReplaceAll(screen, "\n", "\n> ")
}

func TestEvaluateOMPManagedScreen(t *testing.T) {
	for _, tc := range []struct {
		name     string
		screen   string
		screenOK bool
		verdict  string
		reason   string
	}{
		{"waiting wizard blocks", ompWizardScreen, true, VerdictBlocked, ReasonFirstUseWizard},
		{"stale wizard above the live editor", ompEditorScreen, true, VerdictObserved, ReasonVisibleOutput},
		{"live editor alone", "π > x\n╰─ ⇧⇥ to change thinking effort", true, VerdictObserved, ReasonVisibleOutput},
		{"quoted wizard transcript does not block", quoteScreen(ompWizardScreen), true, VerdictObserved, ReasonVisibleOutput},
		{"quoted step line alone does not hold", "last run showed:\n> Setup step 1 of 6\nπ > x\n╰─ ⇧⇥ to change thinking effort", true, VerdictObserved, ReasonVisibleOutput},
		{"clipped wizard frame is unverified", "\nomp\nSetup step 1 of 6\n", true, VerdictUnverified, ReasonScreenIncomplete},
		{"clipped wizard question is unverified", "Sign in to your providers\n", true, VerdictUnverified, ReasonScreenIncomplete},
		{"clipped picker header is unverified", "╭─ Select provider to login ────\n", true, VerdictUnverified, ReasonScreenIncomplete},
		{"failed read is unverified", "", false, VerdictUnverified, ReasonScreenUnavailable},
		{"valid read with a blank frame is unverified", "   \n", true, VerdictUnverified, ReasonEmptyScreen},
		{"valid read with no text is unverified", "", true, VerdictUnverified, ReasonEmptyScreen},
		{"ordinary startup output", "loading session…\n", true, VerdictObserved, ReasonVisibleOutput},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := EvaluateOMPManagedScreen(tc.screen, tc.screenOK)
			if got.Verdict != tc.verdict || got.Reason != tc.reason {
				t.Fatalf("EvaluateOMPManagedScreen() = %+v, want verdict %s reason %s", got, tc.verdict, tc.reason)
			}
		})
	}
	// Control for the stale-frame case: the very same transcript is the
	// blocking wizard while the composer has not drawn.
	if !OMPSetupWizard(ompWizardScreen) {
		t.Fatal("the wizard frame stopped matching as a whole frame")
	}
}

func TestOMPSetupWizardGrammar(t *testing.T) {
	for _, tc := range []struct {
		name   string
		screen string
		want   bool
	}{
		{"frame", ompWizardScreen, true},
		{"without the brand line the frame is not a wizard", strings.Replace(ompWizardScreen, "omp\n", "", 1), false},
		{"without the step line the frame is not a wizard", strings.Replace(ompWizardScreen, "Setup step 1 of 6", "Setup ready", 1), false},
		{"without the picker the frame is not a wizard", strings.Replace(ompWizardScreen, "╭─ Select provider to login ────────────────────╮", "╭─ something else ──────────────────────╮", 1), false},
		{"a later footer supersedes the frame", ompWizardScreen + "\nπ > x\n╰─ ⇧⇥ to change thinking effort", false},
		{"composer check ignores the frame above it", ompEditorScreen, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := OMPSetupWizard(tc.screen); got != tc.want {
				t.Fatalf("OMPSetupWizard = %v, want %v", got, tc.want)
			}
		})
	}
	if !OMPStartupComposer(ompEditorScreen) {
		t.Fatal("OMPStartupComposer must recognize the live footer with wizard history above it")
	}
	if OMPStartupComposer(ompWizardScreen) {
		t.Fatal("the wizard footer is not the composer")
	}
}

// readOMPTestdata returns a captured frame committed from the observation
// evidence of GitHub #62 (splash gate read, live worker splash, mixed
// transitional frame, settled wizard, settled editor).
func readOMPTestdata(t *testing.T, name string) string {
	t.Helper()
	input, err := os.ReadFile("testdata/" + name)
	if err != nil {
		t.Fatalf("read testdata/%s: %v", name, err)
	}
	return string(input)
}

// TestEvaluateOMPManagedScreenCapturedFrames replays the real captured
// frames of the first-use startup, in the order they were observed: the
// splash animation holds as unverified, the mixed transitional frame holds,
// the settled wizard blocks, and only the editor verifies.
func TestEvaluateOMPManagedScreenCapturedFrames(t *testing.T) {
	for _, tc := range []struct {
		name    string
		file    string
		verdict string
		reason  string
	}{
		{"splash gate read holds as animation", "omp-splash-gate.txt", VerdictUnverified, ReasonStartupAnimation},
		{"live worker splash holds as animation", "omp-splash-worker1.txt", VerdictUnverified, ReasonStartupAnimation},
		{"partially rendered logo holds as animation", "omp-splash-variant.txt", VerdictUnverified, ReasonStartupAnimation},
		{"pure artwork with shaded skip hint holds", "omp-splash-plainart.txt", VerdictUnverified, ReasonStartupAnimation},
		{"mixed transitional frame holds", "omp-splash-mixed11.txt", VerdictUnverified, ReasonScreenIncomplete},
		{"captured wizard blocks", "omp-wizard-captured.txt", VerdictBlocked, ReasonFirstUseWizard},
		{"captured editor verifies", "omp-editor-captured.txt", VerdictObserved, ReasonVisibleOutput},
		// The frame captured right after the operator's last Escape: the
		// wizard is gone and the editor has not drawn yet, so the generic
		// verdict reads it as ordinary output. It is exactly one generic
		// observed that must not recover a pending binding; the dispatch
		// gate requires OMPComposerEvidence on top of this verdict.
		{"setup-saved transition frame is settled output", "omp-setupsaved.txt", VerdictObserved, ReasonVisibleOutput},
		{"captured editor without the effort hint verifies", "omp-editor-nohint.txt", VerdictObserved, ReasonVisibleOutput},
	} {
		t.Run(tc.name, func(t *testing.T) {
			screen := readOMPTestdata(t, tc.file)
			got := EvaluateOMPManagedScreen(screen, true)
			if got.Verdict != tc.verdict || got.Reason != tc.reason {
				t.Fatalf("EvaluateOMPManagedScreen(testdata/%s) = %+v, want verdict %s reason %s", tc.file, got, tc.verdict, tc.reason)
			}
		})
	}
	// The captured editor is ordinary output for the animation matcher: a
	// frame that merely mentions OMP or shows an update banner must never
	// hold startup forever.
	if OMPStartupAnimation(readOMPTestdata(t, "omp-editor-captured.txt")) {
		t.Fatal("the settled editor frame must not classify as the startup animation")
	}
	if OMPStartupAnimation(ompWizardScreen) {
		t.Fatal("the settled wizard frame must not classify as the startup animation")
	}
	if OMPStartupAnimation("loading session…\nπ > x\n╰─ ⇧⇥ to change thinking effort") {
		t.Fatal("ordinary startup output must not classify as the startup animation")
	}
}

// ompSplashWithFooter rebuilds the captured splash frame with its skip-hint
// footer line replaced, so the animation grammar can be probed on the
// footer variants the two transports render.
func ompSplashWithFooter(t *testing.T, footer string) string {
	t.Helper()
	lines := strings.Split(readOMPTestdata(t, "omp-splash-gate.txt"), "\n")
	at := -1
	for i := len(lines) - 1; i >= 0; i-- {
		if strings.Contains(lines[i], "press ⏎ to skip") {
			at = i
			break
		}
	}
	if at < 0 {
		t.Fatal("fixture lost the skip-hint footer")
	}
	lines[at] = footer
	return strings.Join(lines, "\n")
}

func TestOMPStartupAnimationGrammar(t *testing.T) {
	splash := readOMPTestdata(t, "omp-splash-gate.txt")
	// The legacy differential (GitHub #62 review F2): the captured gate
	// frame shades the hint on one side only. The legacy spawn window
	// admitted that frame before the managed gate existed, and it still
	// must: the managed hold covers it through the artwork rule instead.
	if OMPStartupAnimation(splash) {
		t.Fatal("a one-sided shaded hint must keep the decision the legacy window made before the managed gate")
	}
	if !ompManagedStartupArtwork(splash) {
		t.Fatal("the managed artwork rule must hold the one-sided splash frame")
	}
	// The two hint forms the legacy grammar recognizes on the full-logo
	// splash: Linux's standalone hint and macOS's inset both-sided hint.
	if !OMPStartupAnimation(ompSplashWithFooter(t, "press ⏎ to skip")) {
		t.Fatal("the animation matcher must accept the standalone hint")
	}
	bothSided := ompSplashWithFooter(t, "░░ press ⏎ to skip ░░")
	if !OMPStartupAnimation(bothSided) {
		t.Fatal("the animation matcher must accept the centered both-sided hint")
	}
	// Dropping the skip-hint footer leaves plain shaded output: not the
	// animation, so an idle screen with leftover art cannot hold forever.
	lines := strings.Split(splash, "\n")
	footer := -1
	for i := len(lines) - 1; i >= 0; i-- {
		if strings.Contains(lines[i], "press ⏎ to skip") {
			footer = i
			break
		}
	}
	if OMPStartupAnimation(strings.Join(append(lines[:footer], lines[footer+1:]...), "\n")) {
		t.Fatal("splash art without the skip-hint footer is not the animation")
	}
	// A one-word hint without the splash art is not the animation either.
	if OMPStartupAnimation("some agent output\npress ⏎ to skip\n") {
		t.Fatal("a skip hint alone is not the startup animation")
	}
	// The legacy negative grammar is preserved: a sparkle fused INSIDE a
	// block run splits that run (it is not a column gap), so the frame is
	// ordinary shaded output, not the animation. The negatives rebuild on
	// the both-sided footer so only the logo shapes are under test.
	splitBeam := strings.Replace(bothSided, strings.Repeat("█", 24), strings.Repeat("█", 12)+"✧"+strings.Repeat("█", 12), 1)
	if OMPStartupAnimation(splitBeam) {
		t.Fatal("a sparkle fused inside a beam must not classify as the animation")
	}
	splitColumn := strings.Replace(bothSided, "████    ████", "█████ ✧ ████", 1)
	if OMPStartupAnimation(splitColumn) {
		t.Fatal("an intact five-block column beside a gap sparkle is not the logo column shape")
	}
}

// TestOMPComposerEvidence pins the affirmative recovery proof: the captured
// editor proves the composer with or without the optional effort hint, and
// the transition frames between wizard and editor do not.
func TestOMPComposerEvidence(t *testing.T) {
	// Fixture precondition (review F1): the capture must really lack the
	// optional effort hint, or the proof silently degrades to the hinted
	// footer geometry the other fixtures already cover.
	if hinted := readOMPTestdata(t, "omp-editor-nohint.txt"); strings.Contains(hinted, "⇧⇥ to change thinking effort") {
		t.Fatal("fixture precondition: the nohint capture must not carry the thinking-effort hint")
	}
	if !OMPComposerEvidence(readOMPTestdata(t, "omp-editor-nohint.txt")) {
		t.Fatal("the captured editor without the effort hint must prove the composer")
	}
	if !OMPComposerEvidence(readOMPTestdata(t, "omp-editor-captured.txt")) {
		t.Fatal("the captured editor with the effort hint must prove the composer")
	}
	if !OMPComposerEvidence(ompEditorScreen) {
		t.Fatal("the settled editor fixture must prove the composer")
	}
	if OMPComposerEvidence(readOMPTestdata(t, "omp-setupsaved.txt")) {
		t.Fatal("the setup-saved transition frame must not prove the composer")
	}
	if OMPComposerEvidence(ompWizardScreen) {
		t.Fatal("the wizard footer is not the composer")
	}
	if OMPComposerEvidence("│   GitHub Copilot                            │ │\n╰───────────────────────────────────────────────╯\n") {
		t.Fatal("a picker box closing line is not the composer")
	}
	if OMPComposerEvidence("π > x\nolder output\n╰─ y\n") {
		t.Fatal("the status line and the composer footer must be adjacent")
	}
	if OMPComposerEvidence("╰─ ⇧⇥ to change thinking effort\n") {
		t.Fatal("a lone composer footer proves nothing without the live status line")
	}
}

// TestOMPManagedStartupArtwork pins the managed-only hold: pure artwork
// with the exact shaded skip hint holds regardless of the logo, ordinary
// text anywhere defeats it, and the legacy classifier's stricter grammar
// stays the only one the legacy spawn window uses.
func TestOMPManagedStartupArtwork(t *testing.T) {
	plain := readOMPTestdata(t, "omp-splash-plainart.txt")
	if !ompManagedStartupArtwork(plain) {
		t.Fatal("the pure-artwork frame with the shaded skip hint must hold the managed gate")
	}
	if OMPStartupAnimation(plain) {
		t.Fatal("control: this frame is held by the managed artwork rule, not the legacy logo grammar")
	}
	if ompManagedStartupArtwork("loading session…\n" + plain) {
		t.Fatal("any ordinary text defeats the pure-artwork hold")
	}
	if ompManagedStartupArtwork("░░▒▒\npress ⏎ to skip\nsome output\n") {
		t.Fatal("the skip hint must be the last visible line")
	}
	if ompManagedStartupArtwork("press ⏎ to skip\n") {
		t.Fatal("a bare hint without artwork is not a splash")
	}
	// The legacy grammar recognizes the full-logo splash on its own hint
	// forms; the captured one-sided gate frame above is deliberately not
	// one of them (the managed artwork rule holds it instead).
	if !OMPStartupAnimation(ompSplashWithFooter(t, "░░ press ⏎ to skip ░░")) {
		t.Fatal("the legacy classifier must still recognize the full-logo splash with the inset hint")
	}
}

// TestEvaluateOMPFreshStartScreenCapturedFrames pins the fresh managed
// start's admission (GitHub #62 review F1) on the captured frames: the
// setup-saved transition frame — ordinary output for the established
// policy — holds a fresh start as unverified, the editor admits with or
// without the optional effort hint, and the wizard, animation and clipped
// holds are the shared grammar unchanged.
func TestEvaluateOMPFreshStartScreenCapturedFrames(t *testing.T) {
	for _, tc := range []struct {
		name    string
		file    string
		verdict string
		reason  string
	}{
		{"setup-saved transition frame holds a fresh start", "omp-setupsaved.txt", VerdictUnverified, ReasonComposerUnproven},
		{"captured editor admits the fresh start", "omp-editor-captured.txt", VerdictObserved, ReasonVisibleOutput},
		{"hint-free captured editor admits the fresh start", "omp-editor-nohint.txt", VerdictObserved, ReasonVisibleOutput},
		{"captured wizard still blocks", "omp-wizard-captured.txt", VerdictBlocked, ReasonFirstUseWizard},
		{"splash still holds as animation", "omp-splash-gate.txt", VerdictUnverified, ReasonStartupAnimation},
		{"clipped wizard frame still holds", "omp-splash-mixed11.txt", VerdictUnverified, ReasonScreenIncomplete},
	} {
		t.Run(tc.name, func(t *testing.T) {
			screen := readOMPTestdata(t, tc.file)
			got := EvaluateOMPFreshStartScreen(screen, true)
			if got.Verdict != tc.verdict || got.Reason != tc.reason {
				t.Fatalf("EvaluateOMPFreshStartScreen(testdata/%s) = %+v, want verdict %s reason %s", tc.file, got, tc.verdict, tc.reason)
			}
			// The fresh rule tightens only the ordinary-observed edge: every
			// verdict that is not observed stays exactly as the shared
			// grammar gave it, so the established path and the fresh path
			// cannot disagree about holds and blocks.
			if tc.verdict != VerdictObserved && tc.reason != ReasonComposerUnproven {
				if shared := EvaluateOMPManagedScreen(screen, true); shared != got {
					t.Fatalf("the fresh rule changed a non-observed verdict: shared %+v fresh %+v", shared, got)
				}
			}
		})
	}
	// A failed read stays the same unverified verdict on both paths.
	if got := EvaluateOMPFreshStartScreen("ignored", false); got.Verdict != VerdictUnverified || got.Reason != ReasonScreenUnavailable {
		t.Fatalf("failed read under the fresh rule = %+v, want unverified screen-unavailable", got)
	}
	// The control that separates the two policies: the exact frame whose
	// observed verdict the established policy keeps must carry composer
	// evidence, and the setup-saved frame must be the one that loses it.
	if !OMPComposerEvidence(readOMPTestdata(t, "omp-editor-nohint.txt")) {
		t.Fatal("control: the admitted fresh-start frame proves the composer")
	}
	if OMPComposerEvidence(readOMPTestdata(t, "omp-setupsaved.txt")) {
		t.Fatal("control: the held fresh-start frame proves no composer")
	}
}
