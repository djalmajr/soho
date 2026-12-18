package startup

import (
	"regexp"
	"strings"
	"unicode"

	"github.com/djalmajr/soho/internal/text"
)

// blockBorderRunes are the box-drawing and rule characters a frame may draw
// with; a line made only of them carries no dialog text and is dropped
// ABOVE the dialog's hint, before the block matchers run (the theme
// capture's "╌" preview rules included, so their width cannot matter).
// Below the hint a box-only line is output like any other text and is
// never dropped (SOH-811b correction round 1, F3.2): it means the frame
// moved on, not that the dialog still owns the bottom.
const blockBorderRunes = "─┌┐└┘╭╮╯╰│┃║━═┬┴├┤┼╌┄┅┈┉+"

// screenLines splits a visible screen read for the SOH-811b whole-block
// matchers. It returns the raw lines (the single empty line a final
// newline produces is the read's tail, not content), the kept lines —
// lowercased, every Unicode whitespace rune removed, empty and box-only
// lines dropped — and the raw index of each kept line, so the tail below
// the block can be read line-aware. A terminal wrap only inserts or
// removes whitespace (SOH-811b E1), so the whitespace-free text of a
// dialog is the same at any width and at any wrap point, and the matchers
// compare that text — never individual lines — from the dialog's anchor to
// the end of the frame.
func screenLines(screen string) (raw, kept []string, rawIdx []int) {
	raw = strings.Split(screen, "\n")
	if n := len(raw); n > 0 && raw[n-1] == "" {
		raw = raw[:n-1]
	}
	for i, line := range raw {
		line := stripWhitespace(text.ASCIILower(line))
		if line == "" || strings.Trim(line, blockBorderRunes) == "" {
			continue
		}
		kept = append(kept, line)
		rawIdx = append(rawIdx, i)
	}
	return raw, kept, rawIdx
}

// trimTrailingBlanks removes the trailing blank raw lines of tail — the
// read's tail below the block — and returns what is left; blank lines are
// invisible to the matchers (a wrap only inserts or removes whitespace),
// so they never decide, but any non-blank line below the block does.
func trimTrailingBlanks(tail []string) []string {
	for len(tail) > 0 && strings.TrimSpace(tail[len(tail)-1]) == "" {
		tail = tail[:len(tail)-1]
	}
	return tail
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
// internal/startup/testdata in screenLines' kept form: lowercased, every
// whitespace rune removed. A block is its anchor (question or title), the
// dialog's own lines in order and its key hint; an option line may differ
// only in the selection marker (the character class below) and in the
// option label text the capture shows as variable — the API key's echo
// value, never matched. The pattern must match the whole region from the
// anchor to the end of the kept text: any other text in that stretch, a
// second hint included, means the frame is not that dialog (SOH-811b E1),
// and the raw lines below the block must be blank-only (correction F3.2).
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
// last occurrence of the block's anchor to the end of the kept text must
// parse completely as the block — anchor, the dialog's own lines in order,
// the key hint last — so a terminal wrap anywhere (it only inserts or
// removes whitespace) leaves the match intact, while a composer, output or
// a second hint after the dialog means the frame has moved on and the
// spawn stays ready. Below the block only blank lines may remain: a
// box-only rule, an output line or any other text under the hint is output
// and keeps the spawn ready (correction F3.2). The API-key question
// ("Detected a custom API key in your environment … Do you want to use
// this API key?" with the Yes / No (recommended) options and the "enter to
// confirm · esc to cancel" footer) refuses with sign-in-required, and the
// onboarding theme screen ("Choose the text style …" with its seven style
// options, the preview diff and the "enter to continue" footer) refuses
// with first-use-wizard. The echoed key line is part of the block but its
// value is never matched, and a failed read never refuses.
func EvaluateClaudeFirstRun(screen string, screenOK bool) Evaluation {
	observed := Evaluation{Verdict: VerdictObserved, Reason: ReasonVisibleOutput, Source: SourceVisible}
	if !screenOK {
		return observed
	}
	raw, kept, rawIdx := screenLines(screen)
	if len(rawIdx) == 0 {
		// No dialog text at all in the frame; nothing can match.
		return observed
	}
	if len(trimTrailingBlanks(raw[rawIdx[len(rawIdx)-1]+1:])) > 0 {
		// The block ends at the frame's last kept line; when a non-blank
		// raw line sits below it, the frame moved on — the block pattern
		// alone would still match the kept text (box-only lines are
		// dropped there), so the raw tail decides (F3.2).
		return observed
	}
	// The theme screen decides first: the two blocks never share a frame,
	// and the order only keeps the verdicts deterministic.
	if claudeThemeBlock.MatchString(blockRegion(kept, claudeThemeAnchor)) {
		return Evaluation{Verdict: VerdictBlocked, Reason: ReasonFirstUseWizard, Source: SourceVisible}
	}
	if claudeAPIKeyBlock.MatchString(blockRegion(kept, claudeAPIKeyAnchor)) {
		return Evaluation{Verdict: VerdictBlocked, Reason: ReasonSignInRequired, Source: SourceVisible}
	}
	return observed
}
