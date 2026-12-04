package startup

// OMP first-use evidence. The managed native OMP launch reaches reported
// idle while the first-run setup wizard (provider sign-in, "Setup step N
// of 6") is still on the screen: the wizard waits at idle. These
// classifiers are shared between the legacy spawn observation window and
// the hc readiness gate so both read one grammar. The evidence is narrow
// by construction: the classifiers match the wizard's own lines, so
// ordinary output that quotes a "Setup step" transcript does not match,
// and a wizard frame that scrolled above the live composer never
// suppresses the real editor.

import (
	"regexp"
	"slices"
	"strings"
)

// OMPVisibleLines returns the non-blank visible lines, each trimmed. It is
// exported for the OMP startup animation classifier in the spawn package.
func OMPVisibleLines(screen string) []string {
	var lines []string
	for _, line := range strings.Split(screen, "\n") {
		if line = strings.TrimSpace(line); line != "" {
			lines = append(lines, line)
		}
	}
	return lines
}

// OMPStartupComposer checks the live editor footer, without interpreting
// the model or any text drawn above it.
func OMPStartupComposer(screen string) bool {
	lines := OMPVisibleLines(screen)
	if len(lines) < 2 {
		return false
	}
	status, hint := lines[len(lines)-2], lines[len(lines)-1]
	return strings.HasPrefix(status, "π > ") && strings.HasPrefix(hint, "╰─") &&
		strings.HasSuffix(hint, "⇧⇥ to change thinking effort")
}

// OMPSetupWizard requires the captured first-run frame, including the
// provider selector and setup footer as the last visible content.
func OMPSetupWizard(screen string) bool {
	lines := OMPVisibleLines(screen)
	brand := slices.Index(lines, "omp")
	if brand < 0 || len(lines)-brand < 5 || lines[brand+1] != "Setup step 1 of 6" || lines[brand+2] != "Sign in to your providers" {
		return false
	}
	for _, line := range lines[:brand] {
		if strings.Trim(line, " █▒") != "" {
			return false
		}
	}
	pickerStart := brand + 3
	footer := len(lines) - 1
	picker := slices.IndexFunc(lines[pickerStart:footer], func(line string) bool {
		return strings.HasPrefix(line, "╭─ Select provider to login ") && strings.HasSuffix(line, "╮")
	})
	if picker < 0 {
		return false
	}
	switch lines[footer] {
	case "↑/↓ select · ⏎ confirm · ⎋ skip · ⌃C exit setup", "↑/↓ select · ⏎ confirm · ⎋ skip · Ctrl+C exit setup":
		return true
	case "press ⏎ to skip":
		body := lines[pickerStart+picker+1 : footer]
		// A partially cleared Linux overlay can leave the selected provider
		// and ordinary provider rows visible above the artwork.
		if len(body) > 0 && strings.HasPrefix(body[0], "│ ❯ ") && strings.HasSuffix(body[0], " █ │") {
			body = body[1:]
			for len(body) > 0 && strings.HasPrefix(body[0], "│   ") && strings.HasSuffix(body[0], " │ │") {
				body = body[1:]
			}
		}
		return OMPSetupSplash(body)
	default:
		return false
	}
}

// OMPSetupSplash recognizes artwork made of shaded blocks and sparkles.
// It is exported for the OMP startup animation classifier in the spawn
// package.
func OMPSetupSplash(lines []string) bool {
	var shading, sparkle bool
	for _, line := range lines {
		if strings.Trim(line, " ░▒▓█✦✧·") != "" {
			return false
		}
		shading = shading || strings.ContainsAny(line, "░▒▓")
		sparkle = sparkle || strings.ContainsAny(line, "✦✧")
	}
	return shading && sparkle
}

// OMPStartupAnimation recognizes the full startup splash on its own: the
// splash artwork with the OMP logo beams and the skip hint as the last
// visible line. The captured frames carry the hint alone or inset in
// shading on both sides; the shaded parts carry nothing but spaces and
// light shading, so ordinary output drawn beside or below the hint never
// matches. GitHub #62: the splash reports idle before the first-use wizard
// settles, so it is startup evidence, not ordinary output. This is the
// legacy spawn grammar and the one the legacy observation window runs: a
// hint shaded on one side only keeps the decision the legacy window made
// before the managed gate existed, admitting the frame; the managed path
// holds those frames through ompManagedStartupArtwork instead.
func OMPStartupAnimation(screen string) bool {
	lines := OMPVisibleLines(screen)
	if len(lines) < 5 {
		return false
	}
	art := lines[:len(lines)-1]
	footer := lines[len(art)]
	// Linux renders the skip hint on its own line. macOS insets it in
	// shading on both sides.
	if footer != "press ⏎ to skip" {
		left, right, ok := strings.Cut(footer, " press ⏎ to skip ")
		if !ok || strings.Trim(left, " ░") != "" || strings.Trim(right, " ░") != "" ||
			!strings.ContainsRune(left, '░') || !strings.ContainsRune(right, '░') {
			return false
		}
	}
	if !OMPSetupSplash(art) {
		return false
	}
	const beam = "████████████████████████"
	const columns = "████    ████"
	logo := [...]string{beam, beam, columns, columns}
	for i := 0; i+len(logo) <= len(art); i++ {
		if slices.EqualFunc(art[i:i+len(logo)], logo[:], func(line, want string) bool {
			return strings.Trim(line, " ✦✧·") == want
		}) {
			return true
		}
	}
	return false
}

// ompManagedStartupArtwork is the managed-OMP-only startup hold: a frame
// of pure startup artwork (every line restricted to the observed splash
// palette) whose last line is the exact skip hint, optionally shaded or
// sparkling at its sides. Random glow layouts render the beams and columns
// in arbitrary fragments, so the managed gate does not demand a fully
// drawn logo; any ordinary text anywhere defeats it. GitHub #62: such
// frames report idle while setup still owns the screen, and the later
// wizard or editor decides on the next read. The legacy spawn classifier
// keeps its stricter logo grammar unchanged.
func ompManagedStartupArtwork(screen string) bool {
	lines := OMPVisibleLines(screen)
	if len(lines) < 5 {
		return false
	}
	left, right, hasHint := strings.Cut(lines[len(lines)-1], "press ⏎ to skip")
	return hasHint &&
		strings.Trim(left, " ░▒▓█✦✧·") == "" &&
		strings.Trim(right, " ░▒▓█✦✧·") == "" &&
		OMPSetupSplash(lines[:len(lines)-1])
}

// OMPComposerEvidence is affirmative live-editor evidence: the composer
// footer drawn directly under the live editor status line. Unlike
// OMPStartupComposer it does not depend on the thinking-effort hint, which
// real captures omit when the footer has no room, so the managed check
// must not hang recovery on an optional decoration; the adjacency of the
// two shapes is what proves the editor. A starfield, a "Setup saved" toast
// or any other content that misses the composer shape proves nothing.
// GitHub #62: recovering a first-use-pending binding requires this evidence
// before its mark comes off or any input is written; the generic non-empty
// fallback of EvaluateOMPManagedScreen is not evidence.
func OMPComposerEvidence(screen string) bool {
	lines := OMPVisibleLines(screen)
	if len(lines) < 2 {
		return false
	}
	status, footer := lines[len(lines)-2], lines[len(lines)-1]
	return strings.HasPrefix(status, "π > ") && strings.HasPrefix(footer, "╰─")
}

// ompWizardStepLine matches the wizard's own step line and nothing else:
// a quoted transcript carries a prompt or quote prefix and fails the
// whole-line match.
var ompWizardStepLine = regexp.MustCompile(`^Setup step [0-9]+ of [0-9]+$`)

// PartialOMPSetupWizard recognizes wizard lines that survive a clipped
// read of the frame (the step line, the question, or the picker header)
// when OMPSetupWizard's complete frame does not. It is inconclusive
// first-use evidence, never a verified wizard and never permission to
// type into the terminal.
func PartialOMPSetupWizard(screen string) bool {
	for _, line := range OMPVisibleLines(screen) {
		if ompWizardStepLine.MatchString(line) || line == "Sign in to your providers" ||
			strings.HasPrefix(line, "╭─ Select provider to login ") {
			return true
		}
	}
	return false
}

// EvaluateOMPManagedScreen classifies one visible read of a managed native
// OMP terminal whose record metadata already qualified as an ordinary
// startup success: the read either proves the live editor (observed),
// proves the waiting first-use wizard (blocked), or proves nothing (a
// failed read, a blank frame, the playing startup animation, or a
// clipped first-use frame are unverified under the same conservative
// semantics the cursor gate uses). A visible composer outranks any
// wizard or splash history drawn above it, and ordinary non-empty output
// without first-use evidence keeps the established ready policy. The
// fresh managed start applies a stricter admission on top of this
// grammar (EvaluateOMPFreshStartScreen); this established policy stays
// what dispatch runs on a worker whose start already completed.
func EvaluateOMPManagedScreen(screen string, screenOK bool) Evaluation {
	observed := Evaluation{Verdict: VerdictObserved, Reason: ReasonVisibleOutput, Source: SourceVisible}
	if !screenOK {
		return Evaluation{Verdict: VerdictUnverified, Reason: ReasonScreenUnavailable, Source: SourceVisible}
	}
	// A read the transport reported as valid can still carry no frame: the
	// hc reply's Valid flag says "a read record arrived", not "the screen
	// has content". A blank frame proves neither the wizard nor the editor,
	// and the cursor gate's own empty-screen semantics keep it unverified.
	if strings.TrimSpace(screen) == "" {
		return Evaluation{Verdict: VerdictUnverified, Reason: ReasonEmptyScreen, Source: SourceVisible}
	}
	if OMPStartupComposer(screen) {
		return observed
	}
	if OMPSetupWizard(screen) {
		return Evaluation{Verdict: VerdictBlocked, Reason: ReasonFirstUseWizard, Source: SourceVisible}
	}
	// The settled wizard and the wizard drawn under the splash both match
	// OMPSetupWizard above; a pure splash is the animation still playing,
	// and reporting ready in its gap is the same false-ready that would
	// type into the wizard a frame later. The managed hold does not demand
	// a fully drawn logo: any pure-artwork frame carrying the skip hint is
	// the animation mid-render, independent of glow layout.
	if OMPStartupAnimation(screen) || ompManagedStartupArtwork(screen) {
		return Evaluation{Verdict: VerdictUnverified, Reason: ReasonStartupAnimation, Source: SourceVisible}
	}
	if PartialOMPSetupWizard(screen) {
		return Evaluation{Verdict: VerdictUnverified, Reason: ReasonScreenIncomplete, Source: SourceVisible}
	}
	return observed
}

// EvaluateOMPFreshStartScreen is the fresh managed start's admission rule
// (GitHub #62 review F1), applied on the first managed start of a launch —
// spawn and the reopen replacement alike. It runs the shared grammar above
// and then tightens the ordinary-success edge: a frame that classifies as
// observed without affirmative composer evidence does not complete a fresh
// start. The captured transitional frame right after the operator's last
// Escape (the artwork with the "Setup saved" toast, the editor not drawn
// yet) is exactly such a frame; a fresh start that accepted it would
// register a ready worker whose composer cannot take input, and the first
// dispatch could type into it. The wizard hold, the animation hold and the
// clipped-frame hold are unchanged; the established-worker compatibility
// policy (ordinary settled output keeps ready) stays in
// EvaluateOMPManagedScreen.
func EvaluateOMPFreshStartScreen(screen string, screenOK bool) Evaluation {
	eval := EvaluateOMPManagedScreen(screen, screenOK)
	if eval.Verdict == VerdictObserved && !OMPComposerEvidence(screen) {
		return Evaluation{Verdict: VerdictUnverified, Reason: ReasonComposerUnproven, Source: SourceVisible}
	}
	return eval
}
