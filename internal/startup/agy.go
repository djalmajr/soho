package startup

import (
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/djalmajr/soho/internal/text"
)

// agyTrustAnchor and agyTrustBody are the folder-trust dialog's anchor
// (its question) and its body, written from the real capture in
// internal/startup/testdata/agy-folder-trust.txt in screenLines' kept form
// — see the block comment in claude.go for the format. The body is the
// question, the permission line, BOTH options ("Yes, I trust this folder"
// and "No, exit" — a frame missing either is not the complete dialog) and
// the navigate/confirm hint. Below the hint agy may draw its status row —
// the capture's last line, "auto · <model> · <effort>", whose model and
// effort are the variable text the capture shows and are never matched;
// the row is checked below the hint in EvaluateAgyTrust (agyStatusTail),
// not by the body pattern, so any other content below the hint — a
// composer row, an output line, a box-only rule — stays rejected.
const agyTrustAnchor = "doyoutrustthecontentsofthisproject?"

var agyTrustBody = regexp.MustCompile(`^doyoutrustthecontentsofthisproject\?antigravityclirequirespermissiontoread,edit,andexecutefileshere\.[❯✔>]*yes,itrustthisfolder[❯✔>]*no,exit↑/↓navigate·enterconfirm`)

// EvaluateAgyTrust classifies a visible read of a fresh agy screen. It
// refuses only the folder-trust screen agy 1.6.0 asks in an untrusted
// workspace: "Do you trust the contents of this project?" with the
// permission line, BOTH options "Yes, I trust this folder" / "No, exit"
// and the navigate/confirm footer, when the dialog's whole block owns the
// bottom of the frame (SOH-811b E1, design B): the whitespace-stripped
// text from the last occurrence of the question to the end of the kept
// text must parse completely as the block — anchor, the dialog's own lines
// in order, the hint last — so a terminal wrap anywhere (a wrap only
// inserts or removes whitespace) leaves the match intact, while a composer,
// output or a second hint below the dialog means the frame moved on. The
// one exception below the hint is agy's status row, matched the same
// stripped way, wrap or not (agyStatusTail): at most two lines join, and
// the effort field must be one of the fixed levels agy offers. Box-only
// lines are dropped above the hint only; below it they are output and keep
// the spawn ready (correction F3.2). The question is agy's own — claude's
// folder-trust dialog asks about "the files in this folder" and never
// matches here. A failed read never refuses.
func EvaluateAgyTrust(screen string, screenOK bool) Evaluation {
	observed := Evaluation{Verdict: VerdictObserved, Reason: ReasonVisibleOutput, Source: SourceVisible}
	if !screenOK {
		return observed
	}
	raw, kept, rawIdx := screenLines(screen)
	joined := strings.Join(kept, "")
	start := strings.LastIndex(joined, agyTrustAnchor)
	if start < 0 {
		return observed
	}
	loc := agyTrustBody.FindStringSubmatchIndex(joined[start:])
	if loc == nil {
		return observed
	}
	// The body must end exactly at the end of a kept line: the dialog's
	// hint is the block's bottom, and text after it — on the same line or
	// on any line below — is not the dialog.
	end := start + loc[1]
	tailFrom, atLineEnd := -1, false
	acc := 0
	for i, line := range kept {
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
	// The raw lines below the dialog's hint line are the frame's tail;
	// trailing blank lines are the read's tail and invisible, but a
	// box-only rule, a short word or an output line there is not the
	// status row and means ready (corrections F3.1, F3.2).
	tail := trimTrailingBlanks(raw[rawIdx[tailFrom-1]+1:])
	if len(tail) > 0 && !agyStatusTail(tail) {
		return observed
	}
	return Evaluation{Verdict: VerdictBlocked, Reason: ReasonWorkspaceTrust, Source: SourceVisible}
}

// agyStatusTail reports whether tail — the raw lines below the trust
// dialog's hint — are agy's status row and nothing else: "auto ·
// <model> · <effort>" in the capture's form, exactly two "·" separators.
// The model is the variable text the capture shows and is never matched;
// the effort field is one of the fixed levels agy offers — the repository
// pins them in internal/kinds (EffortRank low/medium/high/xhigh/max, and
// agy's ceiling KindEffortCeiling("agy") is "high", KindEffortArgs passes
// them as --effort), so the row shows low, medium or high. A narrow
// terminal wraps the row over several lines: the wrap only changes
// whitespace, so the fragments rejoin into the same shape; a box-only line or any
// other content below the hint stays rejected; whitespace-only fragments are the wrapped
// indentation of the right-aligned row.
var agyStatusTailShape = regexp.MustCompile(`^auto·[^·❯>]+·(low|medium|high)$`)

// agyStatusTailMaxRunes bounds the joined status text, not the raw lines: a
// narrow terminal wraps the right-aligned row (indentation included) over
// any number of lines, and the frame read already bounds how many there are
// (SOH-811c). The row itself is about 31 runes; a model name stays far below
// the bound.
const agyStatusTailMaxRunes = 256

func agyStatusTail(tail []string) bool {
	// A wrapped row joins whatever the terminal width makes of it; the exact
	// shape below still rejects any other trailing output.
	var b strings.Builder
	for _, line := range tail {
		// A whitespace-only fragment is a wrap inside the row's right-aligned
		// indentation (SOH-811b review round 2 F1).
		b.WriteString(stripWhitespace(text.ASCIILower(line)))
	}
	joined := b.String()
	if utf8.RuneCountInString(joined) > agyStatusTailMaxRunes {
		return false
	}
	return agyStatusTailShape.MatchString(joined)
}
