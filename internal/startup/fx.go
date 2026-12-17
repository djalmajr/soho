package startup

import (
	"strings"

	"github.com/djalmajr/soho/internal/text"
)

// EvaluateFxSignIn classifies a visible read of an fx screen. It recognizes
// the fx sign-in menu — the "Welcome to fx" title block that owns the sign-in
// option choices — and refuses only while that block owns the visible frame:
// the title line, then the "Choose a sign-in option below, or add your own
// API key." control line, then the sign-in choices, then the
// "esc to set up later · explore all commands with /help" hint, with at most
// three non-empty lines after the hint (the status footer). The strings come
// from the fx 0.0.20 sign-in screen; matching is on the visible (ANSI-free)
// lines, case-insensitive, following EvaluatePiLogin's conventions: the last
// title in the frame decides, so an earlier quoted menu above a live composer
// never satisfies the block, and a failed read never refuses. Spawn maps a
// refusing verdict onto its own warning only; the verdict never changes a
// spawn status or exit code.
func EvaluateFxSignIn(screen string, screenOK bool) Evaluation {
	observed := Evaluation{Verdict: VerdictObserved, Reason: ReasonVisibleOutput, Source: SourceVisible}
	if !screenOK {
		return observed
	}
	lines := make([]string, 0, 16)
	for _, raw := range strings.Split(screen, "\n") {
		line := strings.Join(strings.Fields(text.ASCIILower(raw)), " ")
		line = strings.Trim(line, " ─┌┐└┘╭╮╯╰│┃║━═┬┴├┤┼+→›▶⚠︎")
		if line == "" || strings.Trim(line, " ─┌┐└┘╭╮╯╰│┃║━═┬┴├┤┼+") == "" {
			continue
		}
		lines = append(lines, line)
	}
	// The last title in the frame decides: an earlier quoted or scrolled
	// menu above a live composer must not satisfy the block on its behalf.
	title := -1
	for i, line := range lines {
		if line == "welcome to fx" {
			title = i
		}
	}
	if title < 0 {
		return observed
	}
	// The control lines of the menu block, in order. The lines between them
	// are the menu's own content (the provider note, the "Get started"
	// heading and the sign-in choices), which vary with the fx version and
	// the selected option; only the title and the two control lines pin the
	// block.
	choose, hint := -1, -1
	for i := title + 1; i < len(lines); i++ {
		line := lines[i]
		if choose < 0 && line == "choose a sign-in option below, or add your own api key." {
			choose = i
			continue
		}
		if choose >= 0 && line == "esc to set up later · explore all commands with /help" {
			hint = i
			break
		}
	}
	if choose < 0 || hint < 0 {
		return observed
	}
	// Bound: the menu must own the tail of the visible frame. At most three
	// non-empty lines may follow the hint (the status footer); anything more
	// is a live composer under a previous menu's scrollback.
	if len(lines)-1-hint > 3 {
		return observed
	}
	return Evaluation{Verdict: VerdictBlocked, Reason: ReasonSignInRequired, Source: SourceVisible}
}
