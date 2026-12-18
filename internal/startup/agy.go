package startup

import (
	"strings"
)

// EvaluateAgyTrust classifies a visible read of a fresh agy screen. It
// refuses only the folder-trust screen agy 1.6.0 asks in an untrusted
// workspace: "Do you trust the contents of this project?" with the
// permission line, the "Yes, I trust this folder" / "No, exit" options and
// the navigate/confirm footer, when the block owns the tail of the visible
// frame with the same bound EvaluatePiLogin uses. The question is agy's
// own — claude's folder-trust dialog asks about "the files in this
// folder" and never matches here. A failed read never refuses.
func EvaluateAgyTrust(screen string, screenOK bool) Evaluation {
	observed := Evaluation{Verdict: VerdictObserved, Reason: ReasonVisibleOutput, Source: SourceVisible}
	if !screenOK {
		return observed
	}
	lines := frameLines(screen)
	question := -1
	for i, line := range lines {
		if strings.Contains(line, "do you trust the contents of this project?") {
			question = i
		}
	}
	if question < 0 {
		return observed
	}
	permission, yes := false, false
	for i := question + 1; i < len(lines); i++ {
		line := lines[i]
		switch {
		case strings.Contains(line, "antigravity cli requires permission"):
			permission = true
		case optionLine(line) == "yes, i trust this folder":
			yes = true
		case optionLine(line) == "no, exit":
			// The block's second option.
		case strings.Contains(line, "navigate") && strings.Contains(line, "confirm"):
			// Bound: the footer must own the frame tail, with at most the
			// three trailing lines EvaluatePiLogin allows after its block
			// (agy's status line sits right below it).
			if len(lines)-1-i > 3 || !permission || !yes {
				return observed
			}
			return Evaluation{Verdict: VerdictBlocked, Reason: ReasonWorkspaceTrust, Source: SourceVisible}
		default:
			return observed
		}
	}
	return observed
}
