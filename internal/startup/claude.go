package startup

import (
	"strings"

	"github.com/djalmajr/soho/internal/text"
)

// frameLines normalizes a visible screen read into the comparison lines
// EvaluatePiLogin uses: lowercase, whitespace-collapsed, box-drawing-only
// and empty lines dropped and the selector's "→ " cursor prefix trimmed.
// Shared by the SOH-811 first-run detectors.
func frameLines(screen string) []string {
	lines := make([]string, 0, 16)
	for _, raw := range strings.Split(screen, "\n") {
		line := strings.Join(strings.Fields(text.ASCIILower(raw)), " ")
		line = strings.TrimPrefix(line, "→ ")
		if line == "" || strings.Trim(line, " ─┌┐└┘╭╮╯╰│┃║━═┬┴├┤┼+") == "" {
			continue
		}
		lines = append(lines, line)
	}
	return lines
}

// optionLine strips a list cursor from a normalized option line so the
// choices compare by their text: "❯ ✔ auto (match terminal)" and
// "> yes, i trust this folder" reduce to the option itself.
func optionLine(line string) string {
	line = strings.TrimSpace(line)
	for _, marker := range []string{"❯ ", "✔ ", "> "} {
		line = strings.TrimPrefix(line, marker)
	}
	return strings.Join(strings.Fields(line), " ")
}

// EvaluateClaudeFirstRun classifies a visible read of a fresh claude
// screen. It refuses only the two first-run screens claude 2.1.352 asks
// before the composer, each when its dialog owns the bottom of the frame:
// the dialog's own key-hint line is the last non-empty line of the frame
// (SOH-811 F1 — a ready composer or output after the hint means the frame
// has moved on and the spawn stays ready). The API-key question ("Detected
// a custom API key in your environment … Do you want to use this API key?"
// with the Yes / No (recommended) options and the "enter to confirm · esc
// to cancel" footer) refuses with sign-in-required, and the onboarding
// theme screen ("Let's get started. … Choose the text style …" with its
// style options and the "enter to continue" footer) refuses with
// first-use-wizard. The echoed key line is part of the block but its value
// is never matched, and a failed read never refuses.
func EvaluateClaudeFirstRun(screen string, screenOK bool) Evaluation {
	observed := Evaluation{Verdict: VerdictObserved, Reason: ReasonVisibleOutput, Source: SourceVisible}
	if !screenOK {
		return observed
	}
	lines := frameLines(screen)
	// The theme screen decides first: it carries no question anchors the
	// API-key block could claim, and the two never share a frame.
	if claudeThemeOwnsTail(lines) {
		return Evaluation{Verdict: VerdictBlocked, Reason: ReasonFirstUseWizard, Source: SourceVisible}
	}
	if claudeAPIKeyOwnsTail(lines) {
		return Evaluation{Verdict: VerdictBlocked, Reason: ReasonSignInRequired, Source: SourceVisible}
	}
	return observed
}

// claudeAPIKeyOwnsTail reports whether the last API-key question block in
// the frame owns the bottom of it: the title, the question, both options
// and the confirm/cancel footer, with the footer's hint line as the last
// non-empty line of the frame (SOH-811 F1). The "ANTHROPIC_API_KEY:" /
// "ANTHROPIC_AUTH_TOKEN:" echo line is tolerated inside the block (its
// value varies with the key and is never matched); any other line inside
// the block, or any frame content after the hint, leaves the verdict to
// the caller.
func claudeAPIKeyOwnsTail(lines []string) bool {
	title := -1
	for i, line := range lines {
		if strings.Contains(line, "detected a custom api key in your environment") {
			title = i
		}
	}
	if title < 0 {
		return false
	}
	question, yes, no := false, false, false
	for i := title + 1; i < len(lines); i++ {
		line := lines[i]
		switch {
		case strings.HasPrefix(line, "anthropic_api_key"), strings.HasPrefix(line, "anthropic_auth_token"):
			// The detected key's echo: part of the block, value never read.
		case strings.Contains(line, "do you want to use this api key?"):
			question = true
		case optionLine(line) == "yes":
			yes = true
		case optionLine(line) == "no (recommended)":
			no = true
		case strings.Contains(line, "enter to confirm") && strings.Contains(line, "esc to cancel"):
			// SOH-811 F1: the dialog owns the frame bottom when its own
			// key-hint line is the last non-empty line of the frame;
			// a composer or output after it means the frame moved on.
			return i == len(lines)-1 && question && yes && no
		default:
			return false
		}
	}
	return false
}

// claudeThemeOwnsTail reports whether the last onboarding theme screen in
// the frame owns the bottom of it: "Let's get started." above the
// style-choice title, at least one known style option and the "enter to
// continue" footer as the last non-empty line of the frame (SOH-811 F1).
// The frame between the title and the footer is decorative (the preview
// diff), so only the anchors and the hint-owns-the-bottom rule decide.
func claudeThemeOwnsTail(lines []string) bool {
	started := false
	for _, line := range lines {
		if strings.Contains(line, "let's get started.") {
			started = true
		}
	}
	if !started {
		return false
	}
	title := -1
	for i, line := range lines {
		if strings.Contains(line, "choose the text style that looks best with your terminal") {
			title = i
		}
	}
	if title < 0 {
		return false
	}
	option := false
	for i := title + 1; i < len(lines); i++ {
		line := lines[i]
		switch optionLine(line) {
		case "auto (match terminal)", "dark mode", "light mode",
			"dark mode (colorblind-friendly)", "light mode (colorblind-friendly)",
			"dark mode (ansi colors only)", "light mode (ansi colors only)":
			option = true
		}
		if strings.Contains(line, "enter to continue") {
			// SOH-811 F1: as in the API-key block, the hint owns the frame
			// bottom only as the last non-empty line; a composer or
			// output after it means the frame moved on.
			return i == len(lines)-1 && option
		}
	}
	return false
}
