package startup

import (
	"regexp"
	"strings"
	"unicode"

	"github.com/djalmajr/soho/internal/text"
)

// blockBorderRunes are the box-drawing and rule characters a frame may draw
// with; a line made only of them carries no dialog text and is dropped
// before the block matchers run (the theme capture's "╌" preview rules
// included, so their width cannot matter).
const blockBorderRunes = "─┌┐└┘╭╮╯╰│┃║━═┬┴├┤┼╌┄┅┈┉+"

// blockLines normalizes a visible screen read for the SOH-811b whole-block
// matchers: lowercased, every Unicode whitespace rune removed, and empty or
// box-only lines dropped. A terminal wrap only inserts or removes
// whitespace (SOH-811b E1), so the whitespace-free text of a dialog is the
// same at any width and at any wrap point, and the matchers compare that
// text — never individual lines — from the dialog's anchor to the end of
// the frame.
func blockLines(screen string) []string {
	lines := make([]string, 0, 16)
	for _, raw := range strings.Split(screen, "\n") {
		line := stripWhitespace(text.ASCIILower(raw))
		if line == "" || strings.Trim(line, blockBorderRunes) == "" {
			continue
		}
		lines = append(lines, line)
	}
	return lines
}

// stripWhitespace removes every Unicode whitespace rune from value.
func stripWhitespace(value string) string {
	var b strings.Builder
	b.Grow(len(value))
	for _, r := range value {
		if !unicode.IsSpace(r) {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// blockRegion returns the frame's whitespace-stripped text from the last
// occurrence of anchor to the end of the frame — the stretch the
// whole-block matchers parse — or "" when the frame carries no anchor. The
// last occurrence is what keeps a dialog quoted in scrolled history or in
// command output from deciding: the region starting there must still parse
// completely as the dialog.
func blockRegion(lines []string, anchor string) string {
	joined := strings.Join(lines, "")
	start := strings.LastIndex(joined, anchor)
	if start < 0 {
		return ""
	}
	return joined[start:]
}

// The SOH-811b first-run dialog blocks, written from the real captures in
// internal/startup/testdata in blockLines' form: lowercased, every
// whitespace rune removed. A block is its anchor (question or title), the
// dialog's own lines in order and its key hint; an option line may differ
// only in the selection marker (the character class below) and in the
// option label text the capture shows as variable — the API key's echo
// value, never matched. The pattern must match the whole region from the
// anchor to the end of the frame: any other text in that stretch, a second
// hint included, means the frame is not that dialog (SOH-811b E1).
var (
	// claudeAPIKeyAnchor is the API-key question's title line; the block
	// runs from it through the confirm/cancel hint.
	claudeAPIKeyAnchor = "detectedacustomapikeyinyourenvironment"
	claudeAPIKeyBlock  = regexp.MustCompile(`^detectedacustomapikeyinyourenvironment(?:(?:anthropic_api_key|anthropic_auth_token).*?)?doyouwanttousethisapikey\?[❯✔>]*yes[❯✔>]*no\(recommended\)entertoconfirm·esctocancel$`)
	// claudeThemeAnchor is the theme picker's title line; the block runs
	// from it through the seven style options, the preview diff and the
	// navigate/continue hint.
	claudeThemeAnchor = "choosethetextstylethatlooksbestwithyourterminal"
	claudeThemeBlock  = regexp.MustCompile(`^choosethetextstylethatlooksbestwithyourterminaltochangethislater,run/theme[❯✔>]*auto\(matchterminal\)[❯✔>]*darkmode[❯✔>]*lightmode[❯✔>]*darkmode\(colorblind-friendly\)[❯✔>]*lightmode\(colorblind-friendly\)[❯✔>]*darkmode\(ansicolorsonly\)[❯✔>]*lightmode\(ansicolorsonly\)1functiongreet\(\)\{2-console\.log\("hello,world!"\);2\+console\.log\("hello,claude!"\);3\}↑/↓tonavigate·entertocontinue·ctrl\+ttodisablehighlighting$`)
)

// EvaluateClaudeFirstRun classifies a visible read of a fresh claude
// screen. It refuses only the two first-run screens claude 2.1.352 asks
// before the composer, each when its whole dialog block owns the bottom of
// the frame (SOH-811b E1, design B): the whitespace-stripped text from the
// last occurrence of the block's anchor to the end of the frame must parse
// completely as the block — anchor, the dialog's own lines in order, the
// key hint last — so a terminal wrap anywhere (it only inserts or removes
// whitespace) leaves the match intact, while a composer, output or a second
// hint after the dialog means the frame has moved on and the spawn stays
// ready. The API-key question ("Detected a custom API key in your
// environment … Do you want to use this API key?" with the Yes / No
// (recommended) options and the "enter to confirm · esc to cancel" footer)
// refuses with sign-in-required, and the onboarding theme screen ("Choose
// the text style …" with its seven style options, the preview diff and the
// "enter to continue" footer) refuses with first-use-wizard. The echoed key
// line is part of the block but its value is never matched, and a failed
// read never refuses.
func EvaluateClaudeFirstRun(screen string, screenOK bool) Evaluation {
	observed := Evaluation{Verdict: VerdictObserved, Reason: ReasonVisibleOutput, Source: SourceVisible}
	if !screenOK {
		return observed
	}
	lines := blockLines(screen)
	// The theme screen decides first: the two blocks never share a frame,
	// and the order only keeps the verdicts deterministic.
	if claudeThemeBlock.MatchString(blockRegion(lines, claudeThemeAnchor)) {
		return Evaluation{Verdict: VerdictBlocked, Reason: ReasonFirstUseWizard, Source: SourceVisible}
	}
	if claudeAPIKeyBlock.MatchString(blockRegion(lines, claudeAPIKeyAnchor)) {
		return Evaluation{Verdict: VerdictBlocked, Reason: ReasonSignInRequired, Source: SourceVisible}
	}
	return observed
}
