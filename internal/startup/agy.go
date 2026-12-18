package startup

import (
	"strings"
)

// agyTrustHint is the folder-trust screen's navigate/confirm footer in
// frameLines' normalized form. A narrow terminal wraps it over two lines
// (SOH-811 round 2, F1), so the detector matches the full hint against
// the frame tail, wrapped or not.
const agyTrustHint = "↑/↓ navigate · enter confirm"

// EvaluateAgyTrust classifies a visible read of a fresh agy screen. It
// refuses only the folder-trust screen agy 1.6.0 asks in an untrusted
// workspace: "Do you trust the contents of this project?" with the
// permission line, BOTH options "Yes, I trust this folder" / "No, exit"
// (SOH-811 F3) and the navigate/confirm footer, when the dialog owns the
// bottom of the visible frame (SOH-811 F1): the footer's hint owns the
// bottom — as the last non-empty line or wrapped over the last two — or
// agy's status row — the capture's last line, in the "auto · <model> ·
// <effort>" form — sits right below it. Any other content after the hint
// means the frame moved on. The question is agy's own — claude's
// folder-trust dialog asks about "the files in this folder" and never
// matches here. A failed read never refuses.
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
	// agy's optional status row may sit below the hint: set it aside and
	// let the hint own the bottom of what remains (SOH-811 F1).
	tail := len(lines)
	if tail > 0 && agyStatusLine(lines[tail-1]) {
		tail--
	}
	hintAt := hintOwnsTail(lines[:tail], agyTrustHint)
	if hintAt <= question {
		return observed
	}
	permission, yes, no := false, false, false
	for i := question + 1; i < hintAt; i++ {
		line := lines[i]
		switch {
		case strings.Contains(line, "antigravity cli requires permission"):
			permission = true
		case optionLine(line) == "yes, i trust this folder":
			yes = true
		case optionLine(line) == "no, exit":
			no = true
		default:
			return observed
		}
	}
	// SOH-811 F3: both options are part of the complete trust dialog; a
	// frame missing "No, exit" never refuses.
	if !permission || !yes || !no {
		return observed
	}
	return Evaluation{Verdict: VerdictBlocked, Reason: ReasonWorkspaceTrust, Source: SourceVisible}
}

// agyStatusLine reports whether line is agy's status row, the capture's
// last line under the navigate/confirm hint, in the "auto · <model> ·
// <effort>" form: three "·"-separated fields with the model selector
// "auto" first.
func agyStatusLine(line string) bool {
	return strings.HasPrefix(line, "auto · ") && strings.Count(line, "·") == 2
}
