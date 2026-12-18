package startup

import (
	"regexp"
	"strings"
)

// agyTrustAnchor and agyTrustBody are the folder-trust dialog's anchor
// (its question) and its body, written from the real capture in
// internal/startup/testdata/agy-folder-trust.txt in blockLines' form — see
// the block comment in claude.go for the format. The body is the question,
// the permission line, BOTH options ("Yes, I trust this folder" and "No,
// exit" — a frame missing either is not the complete dialog) and the
// navigate/confirm hint. Below the hint agy may draw its status row — the
// capture's last line, "auto · <model> · <effort>", whose model and effort
// are the variable text the capture shows and are never matched; the row is
// checked line-aware in EvaluateAgyTrust (agyStatusTail), not by the body
// pattern, so any other content below the hint stays rejected.
const agyTrustAnchor = "doyoutrustthecontentsofthisproject?"

var agyTrustBody = regexp.MustCompile(`^doyoutrustthecontentsofthisproject\?antigravityclirequirespermissiontoread,edit,andexecutefileshere\.[❯✔>]*yes,itrustthisfolder[❯✔>]*no,exit↑/↓navigate·enterconfirm`)

// EvaluateAgyTrust classifies a visible read of a fresh agy screen. It
// refuses only the folder-trust screen agy 1.6.0 asks in an untrusted
// workspace: "Do you trust the contents of this project?" with the
// permission line, BOTH options "Yes, I trust this folder" / "No, exit"
// and the navigate/confirm footer, when the dialog's whole block owns the
// bottom of the frame (SOH-811b E1, design B): the whitespace-stripped
// text from the last occurrence of the question to the end of the frame
// must parse completely as the block — anchor, the dialog's own lines in
// order, the hint last — so a terminal wrap anywhere (a wrap only inserts
// or removes whitespace) leaves the match intact, while a composer, output
// or a second hint below the dialog means the frame moved on. The one
// exception below the hint is agy's status row, matched the same stripped
// way, wrap or not (agyStatusTail). The question is agy's own — claude's
// folder-trust dialog asks about "the files in this folder" and never
// matches here. A failed read never refuses.
func EvaluateAgyTrust(screen string, screenOK bool) Evaluation {
	observed := Evaluation{Verdict: VerdictObserved, Reason: ReasonVisibleOutput, Source: SourceVisible}
	if !screenOK {
		return observed
	}
	lines := blockLines(screen)
	joined := strings.Join(lines, "")
	start := strings.LastIndex(joined, agyTrustAnchor)
	if start < 0 {
		return observed
	}
	loc := agyTrustBody.FindStringSubmatchIndex(joined[start:])
	if loc == nil {
		return observed
	}
	// The body must end exactly at the end of a frame line: the dialog's
	// hint is the frame's bottom, and text after it — on the same line or
	// on any line below — is not the dialog.
	end := start + loc[1]
	tailFrom, atLineEnd := -1, false
	acc := 0
	for i, line := range lines {
		acc += len(line)
		switch {
		case acc == end:
			tailFrom, atLineEnd = i+1, true
		case acc > end:
			atLineEnd = false
		}
		if acc >= end {
			break
		}
	}
	if !atLineEnd {
		return observed
	}
	if tail := lines[tailFrom:]; len(tail) > 0 && !agyStatusTail(tail) {
		return observed
	}
	return Evaluation{Verdict: VerdictBlocked, Reason: ReasonWorkspaceTrust, Source: SourceVisible}
}

// agyStatusTail reports whether lines — everything below the trust
// dialog's hint — are agy's status row and nothing else: "auto ·
// <model> · <effort>" in the capture's form, exactly two "·" separators.
// The model and effort are the variable text the capture shows and are
// never matched; the effort field is bounded to the short single tokens
// agy shows (the capture's "medium"), so a status row followed by any
// other line — a composer row, an output line, a longer tail — stays
// rejected. A narrow terminal wraps the row over two or three lines
// (SOH-811b F2.1): the wrap only changes whitespace, and the wrapped
// fragments rejoin into the same shape, so every wrap point of the row
// still matches.
var agyStatusTailShape = regexp.MustCompile(`^auto·[^·❯>]+·[^·❯>]{0,8}$`)

func agyStatusTail(lines []string) bool {
	return agyStatusTailShape.MatchString(strings.Join(lines, ""))
}
