package startup

import (
	"strings"

	"github.com/djalmajr/soho/internal/text"
)

// EvaluatePiLogin classifies a visible read of a pi screen. It refuses
// only when the selector pi opens for sign-in owns the tail of the
// visible frame: the "Select authentication method" title line followed
// immediately by at least one "Sign in with" option line, with no live
// composer content below the selector block. Matching is on the visible
// (ANSI-free) lines, case-insensitive, following EvaluateAgyLogin's
// conventions. A failed read never refuses.
func EvaluatePiLogin(screen string, screenOK bool) Evaluation {
	observed := Evaluation{Verdict: VerdictObserved, Reason: ReasonVisibleOutput, Source: SourceVisible}
	if !screenOK {
		return observed
	}
	lines := make([]string, 0, 16)
	for _, raw := range strings.Split(screen, "\n") {
		line := strings.Join(strings.Fields(text.ASCIILower(raw)), " ")
		line = strings.TrimPrefix(line, "→ ")
		if line == "" || strings.Trim(line, " ─┌┐└┘╭╮╯╰│┃║━═┬┴├┤┼+") == "" {
			continue
		}
		lines = append(lines, line)
	}
	// The last title in the frame decides: an earlier quoted or scrolled
	// selector above a live one must not satisfy the block on its behalf.
	title := -1
	for i, line := range lines {
		if strings.HasPrefix(line, "select authentication method") {
			title = i
		}
	}
	if title < 0 {
		return observed
	}
	options := 0
	end := title
	for i := title + 1; i < len(lines); i++ {
		line := lines[i]
		switch {
		case strings.HasPrefix(line, "sign in with "):
			options++
		case strings.Contains(line, "navigate") && strings.Contains(line, "cancel"):
			// The selector's own navigation hint belongs to the block.
		default:
			goto blockDone
		}
		end = i
	}
blockDone:
	if options == 0 {
		return observed
	}
	// Bound: the selector must own the tail of the visible frame. At most
	// two non-empty lines (the footer) may follow the block; anything
	// more is a live composer under a previous login's scrollback.
	if len(lines)-1-end > 2 {
		return observed
	}
	return Evaluation{Verdict: VerdictBlocked, Reason: ReasonSignInRequired, Source: SourceVisible}
}
