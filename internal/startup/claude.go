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

// The first-run footers the SOH-811 detectors match, in frameLines'
// normalized form (lowercase, single spaces). A narrow terminal wraps a
// footer's hint over two lines (SOH-811 round 2, F1), so the detectors
// match the full hint against the frame tail, wrapped or not.
const (
	claudeAPIKeyHint = "enter to confirm · esc to cancel"
	claudeThemeHint  = "↑/↓ to navigate · enter to continue · ctrl+t to disable highlighting"
)

// hintOwnsTail reports where the bottom of the frame carries the full
// hint: the last non-empty line equals or ends with the hint, or the last
// two non-empty lines — each trimmed, joined with one space — equal or
// end with it (SOH-811 F1: a narrow terminal wraps the hint, and only
// these two lines ever join). It returns the index of the hint's first
// line, or -1 when any other content owns the bottom.
func hintOwnsTail(lines []string, hint string) int {
	n := len(lines)
	if n == 0 {
		return -1
	}
	if tailCarriesHint(lines[n-1], hint) {
		return n - 1
	}
	if n >= 2 && tailCarriesHint(strings.Join([]string{strings.TrimSpace(lines[n-2]), strings.TrimSpace(lines[n-1])}, " "), hint) {
		return n - 2
	}
	return -1
}

// tailCarriesHint reports whether text is the full hint or ends with it.
func tailCarriesHint(text, hint string) bool {
	return text == hint || strings.HasSuffix(text, hint)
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
// the dialog's own key hint owns the frame bottom (SOH-811 F1 — the hint
// may wrap over the last two lines; a ready composer or output after it
// means the frame has moved on and the spawn stays ready). The API-key
// question ("Detected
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
// and the confirm/cancel footer, with the footer's hint owning the frame
// bottom — as its last line or wrapped over the last two (SOH-811 F1). A
// composer or output after the hint means the frame moved on. The
// "ANTHROPIC_API_KEY:" / "ANTHROPIC_AUTH_TOKEN:" echo line is tolerated
// inside the block (its value varies with the key and is never matched);
// any other line inside the block leaves the verdict to the caller.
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
	hintAt := hintOwnsTail(lines, claudeAPIKeyHint)
	if hintAt <= title {
		return false
	}
	question, yes, no := false, false, false
	for i := title + 1; i < hintAt; i++ {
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
		default:
			return false
		}
	}
	return question && yes && no
}

// claudeThemeOwnsTail reports whether the last onboarding theme screen in
// the frame owns the bottom of it: "Let's get started." above the
// style-choice title, at least one known style option and the "enter to
// continue" footer owning the frame bottom — as its last line or wrapped
// over the last two (SOH-811 F1). The frame between the title and the
// footer is decorative (the preview diff), so only the anchors and the
// hint-owns-the-bottom rule decide.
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
	hintAt := hintOwnsTail(lines, claudeThemeHint)
	if hintAt <= title {
		return false
	}
	option := false
	for i := title + 1; i < hintAt; i++ {
		switch optionLine(lines[i]) {
		case "auto (match terminal)", "dark mode", "light mode",
			"dark mode (colorblind-friendly)", "light mode (colorblind-friendly)",
			"dark mode (ansi colors only)", "light mode (ansi colors only)":
			option = true
		}
	}
	return option
}
