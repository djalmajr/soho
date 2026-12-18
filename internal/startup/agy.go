package startup

import (
	"strings"
)

// EvaluateAgyTrust classifies a visible read of a fresh agy screen. It
// refuses only the folder-trust screen agy 1.6.0 asks in an untrusted
// workspace: "Do you trust the contents of this project?" with the
// permission line, BOTH options "Yes, I trust this folder" / "No, exit"
// (SOH-811 F3) and the navigate/confirm footer, when the dialog owns the
// bottom of the visible frame (SOH-811 F1): the footer's hint line is the
// last non-empty line, or agy's status row — the capture's last line, in
// the "auto · <model> · <effort>" form — sits right below it. Any other
// content after the hint means the frame moved on. The question is agy's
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
	permission, yes, no := false, false, false
	for i := question + 1; i < len(lines); i++ {
		line := lines[i]
		switch {
		case strings.Contains(line, "antigravity cli requires permission"):
			permission = true
		case optionLine(line) == "yes, i trust this folder":
			yes = true
		case optionLine(line) == "no, exit":
			no = true
		case strings.Contains(line, "navigate") && strings.Contains(line, "confirm"):
			// SOH-811 F3: both options are part of the complete trust
			// dialog; a frame missing "No, exit" never refuses.
			if !permission || !yes || !no {
				return observed
			}
			// SOH-811 F1: the dialog owns the frame bottom when its own
			// hint is the last non-empty line; agy's status row may
			// sit right below it, and nothing else.
			if i != len(lines)-1 && !(i == len(lines)-2 && agyStatusLine(lines[i+1])) {
				return observed
			}
			return Evaluation{Verdict: VerdictBlocked, Reason: ReasonWorkspaceTrust, Source: SourceVisible}
		default:
			return observed
		}
	}
	return observed
}

// agyStatusLine reports whether line is agy's status row, the capture's
// last line under the navigate/confirm hint, in the "auto · <model> ·
// <effort>" form: three "·"-separated fields with the model selector
// "auto" first.
func agyStatusLine(line string) bool {
	return strings.HasPrefix(line, "auto · ") && strings.Count(line, "·") == 2
}
