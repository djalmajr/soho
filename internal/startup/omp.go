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
// failed read, a blank frame, or a clipped first-use frame are
// unverified under the same conservative semantics the cursor gate
// uses). A visible composer outranks any wizard history drawn above it,
// and ordinary non-empty output without first-use evidence keeps the
// established ready policy.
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
	if PartialOMPSetupWizard(screen) {
		return Evaluation{Verdict: VerdictUnverified, Reason: ReasonScreenIncomplete, Source: SourceVisible}
	}
	return observed
}
