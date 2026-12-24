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

var agyTrustBody = regexp.MustCompile(`^doyoutrustthecontentsofthisproject\?antigravityclirequirespermissiontoread,edit,andexecutefileshere\.([❯✔>]*)yes,itrustthisfolder([❯✔>]*)no,exit↑/↓navigate·enterconfirm`)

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
	if screenOK {
		if _, ok := ReadAgyTrust(screen); ok {
			return Evaluation{Verdict: VerdictBlocked, Reason: ReasonWorkspaceTrust, Source: SourceVisible}
		}
	}
	return Evaluation{Verdict: VerdictObserved, Reason: ReasonVisibleOutput, Source: SourceVisible}
}

// AgyTrust is what a complete folder-trust block shows besides its fixed
// text: which option is selected, the folder agy names and what the frame
// holds above the block. It is screen text, so it is compared, never printed.
type AgyTrust struct {
	// YesSelected is true when the selection mark is on "Yes, I trust this
	// folder" and on no other option.
	YesSelected bool
	// folder holds the lines between "Accessing workspace:" and the question,
	// several when the terminal wraps a long path; nil when the header is
	// missing.
	folder []string
	// above holds the raw lines over the header.
	above []string
}

// ReadAgyTrust parses the complete folder-trust block that owns the bottom of
// the frame; ok is false for every other screen.
func ReadAgyTrust(screen string) (AgyTrust, bool) {
	raw, kept, rawIdx := screenLines(screen)
	joined := strings.Join(kept, "")
	start := strings.LastIndex(joined, agyTrustAnchor)
	if start < 0 {
		return AgyTrust{}, false
	}
	loc := agyTrustBody.FindStringSubmatchIndex(joined[start:])
	if loc == nil {
		return AgyTrust{}, false
	}
	// The body must end exactly at the end of a kept line: the dialog's
	// hint is the block's bottom, and text after it — on the same line or
	// on any line below — is not the dialog.
	last, atLineEnd := keptLineEndingAt(kept, start+loc[1])
	if !atLineEnd {
		return AgyTrust{}, false
	}
	// The raw lines below the dialog's hint line are the frame's tail;
	// trailing blank lines are the read's tail and invisible, but a
	// box-only rule, a short word or an output line there is not the
	// status row and means ready (corrections F3.1, F3.2).
	if !agyFrameEnds(raw[rawIdx[last]+1:]) {
		return AgyTrust{}, false
	}
	body := joined[start:]
	yes, no := body[loc[2]:loc[3]], body[loc[4]:loc[5]]
	trust := AgyTrust{YesSelected: strings.ContainsAny(yes, "❯>") && !strings.ContainsAny(no, "❯>")}
	question := 0
	if start > 0 {
		before, whole := keptLineEndingAt(kept, start)
		if !whole {
			// Text on the question's own line: not the block agy draws.
			return trust, true
		}
		question = rawIdx[before+1]
	} else {
		question = rawIdx[0]
	}
	trust.folder, trust.above = agyTrustHeader(raw[:question])
	return trust, true
}

// keptLineEndingAt returns the index of the kept line on which the joined
// text reaches offset end, and whether that line ends exactly there.
func keptLineEndingAt(kept []string, end int) (int, bool) {
	acc := 0
	for i, line := range kept {
		acc += len(line)
		if acc >= end {
			return i, acc == end
		}
	}
	return -1, false
}

// agyFrameEnds reports whether tail, the raw lines below a dialog's hint,
// holds nothing but agy's status row.
func agyFrameEnds(tail []string) bool {
	tail = trimTrailingBlanks(tail)
	return len(tail) == 0 || agyStatusTail(tail)
}

// agyTrustHeader splits the lines over the question into the folder lines and
// the lines over "Accessing workspace:" (which may itself be wrapped). Without
// that header there is no folder, and above holds every line.
func agyTrustHeader(lines []string) (folder, above []string) {
	const header = "accessingworkspace:"
	for end := len(lines) - 1; end >= 0; end-- {
		joined := ""
		for from := end; from >= 0 && len(joined) < len(header); from-- {
			piece := stripWhitespace(text.ASCIILower(lines[from]))
			if piece == "" {
				break
			}
			joined = piece + joined
			if joined == header {
				folder = trimTrailingBlanks(lines[end+1:])
				for len(folder) > 0 && strings.TrimSpace(folder[0]) == "" {
					folder = folder[1:]
				}
				return folder, lines[:from]
			}
		}
	}
	return nil, lines
}

// Names reports whether the block names exactly folder. A wrap only cuts the
// path in lines, so each line must be the next piece of it; the reader drops
// the spaces at a line's end, so the spaces of the path are optional there and
// nowhere else. Case and every other space count.
func (a AgyTrust) Names(folder string) bool {
	if len(a.folder) == 0 || folder == "" {
		return false
	}
	rest := folder
	for i, line := range a.folder {
		piece := strings.TrimSpace(line)
		if piece == "" {
			return false
		}
		if i > 0 {
			rest = strings.TrimLeft(rest, " ")
		}
		if !strings.HasPrefix(rest, piece) {
			return false
		}
		rest = rest[len(piece):]
	}
	return rest == ""
}

// agyLaunchWord is the agy program as a word of a shell line.
var agyLaunchWord = regexp.MustCompile(`(?i)(?:^|[\s/\\"'])agy(?:\.exe|\.cmd)?(?:["'\s]|$)`)

// OwnsFrame reports whether nothing sits over the block: text above it (a
// composer, the output of a command) means that the block can be quoted text.
// With shellLine, for a pane where a shell ran agy, the last lines above may
// be that launch, recognized by the agy command in them.
func (a AgyTrust) OwnsFrame(shellLine bool) bool {
	above := trimTrailingBlanks(a.above)
	if len(above) == 0 {
		return true
	}
	if !shellLine {
		return false
	}
	from := len(above)
	for from > 0 && strings.TrimSpace(above[from-1]) != "" {
		from--
	}
	return agyLaunchWord.MatchString(strings.Join(above[from:], "\n"))
}

// agyTrustPlain is agyTrustBody without the selection marks.
const agyTrustPlain = agyTrustAnchor + "antigravityclirequirespermissiontoread,edit,andexecutefileshere.yes,itrustthisfolderno,exit" + agyTrustHint

const agyTrustHint = "↑/↓navigate·enterconfirm"

var agySelectionMarks = strings.NewReplacer("❯", "", "✔", "", ">", "")

// AgyTrustPartial reports whether the bottom of the frame is a piece of the
// folder-trust block and not the complete one: a block still being drawn, one
// whose top left the screen, or one with a line this version does not know.
// It never allows input.
func AgyTrustPartial(screen string) bool {
	if _, complete := ReadAgyTrust(screen); complete {
		return false
	}
	raw, kept, rawIdx := screenLines(screen)
	joined := strings.Join(kept, "")
	start := strings.LastIndex(joined, agyTrustAnchor)
	if start >= 0 && agySelectionMarks.Replace(kept[len(kept)-1]) != "" {
		// A last line of marks alone is an input row under the text.
		if piece := agySelectionMarks.Replace(joined[start:]); len(piece) < len(agyTrustPlain) && strings.HasPrefix(agyTrustPlain, piece) {
			return true
		}
	}
	hint := strings.LastIndex(joined, agyTrustHint)
	if hint < 0 || start < 0 && !strings.Contains(joined, "yes,itrustthisfolder") {
		return false
	}
	last, atLineEnd := keptLineEndingAt(kept, hint+len(agyTrustHint))
	return atLineEnd && agyFrameEnds(raw[rawIdx[last]+1:])
}

var agySigningInText = regexp.MustCompile(`(?:^|[^a-z0-9])signing in ?(?:\.\.\.|…)`)

// AgySigningIn reports whether agy shows its sign-in in progress ("You are
// currently not signed in. Signing in..."). An input row, on that line or
// below it, means that the text is history.
func AgySigningIn(screen string, screenOK bool) bool {
	if !screenOK {
		return false
	}
	joined := ""
	var lines []string
	var starts []int
	for _, line := range strings.Split(screen, "\n") {
		line = strings.Join(strings.Fields(text.ASCIILower(line)), " ")
		if line == "" {
			continue
		}
		if joined != "" {
			joined += " "
		}
		lines, starts = append(lines, line), append(starts, len(joined))
		joined += line
	}
	matches := agySigningInText.FindAllStringIndex(joined, -1)
	if len(matches) == 0 {
		return false
	}
	at := matches[len(matches)-1][0]
	for i, line := range lines {
		if starts[i]+len(line) > at && (strings.HasPrefix(line, ">") || strings.HasPrefix(line, "❯")) {
			return false
		}
	}
	return true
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

// agyRuleMin is the least length of a rule of agy's composer, its wrapped
// pieces together.
const agyRuleMin = 10

// agyComposerFooter starts the line below the composer, without its spaces.
const agyComposerFooter = "?forshortcuts"

func agyRule(line string) bool { return line != "" && strings.Trim(line, "─━") == "" }

func agyInputRow(line string) bool {
	return strings.HasPrefix(line, ">") || strings.HasPrefix(line, "❯")
}

// AgyComposer reports whether agy's composer is at the bottom of the frame: a
// line that starts with ">" between two horizontal rules, with only the footer
// of the composer below: a menu can have the rules and the ">", but not that
// footer. The text after ">" can be a hint and can wrap, as the rules and the
// footer can. The option of the folder question is not a composer.
func AgyComposer(screen string) bool {
	var lines []string
	for _, line := range strings.Split(screen, "\n") {
		if line = strings.TrimSpace(line); line != "" {
			lines = append(lines, line)
		}
	}
	// rule returns the first line of the rule that ends at i, or -1.
	rule := func(i int) int {
		length := 0
		for ; i >= 0 && agyRule(lines[i]); i-- {
			length += utf8.RuneCountInString(lines[i])
		}
		if length < agyRuleMin {
			return -1
		}
		return i + 1
	}
	const footerLines, inputLines = 3, 6
	end := len(lines) - 1
	for ; end >= 0 && !agyRule(lines[end]); end-- {
		if len(lines)-end > footerLines || agyInputRow(lines[end]) {
			return false
		}
	}
	lower := rule(end)
	if lower < 0 || !strings.HasPrefix(stripWhitespace(text.ASCIILower(strings.Join(lines[end+1:], ""))), agyComposerFooter) {
		return false
	}
	row := lower - 1
	for ; row >= 0 && !agyInputRow(lines[row]); row-- {
		if lower-row >= inputLines || agyRule(lines[row]) {
			return false
		}
	}
	if row < 0 || !strings.HasPrefix(lines[row], ">") || strings.HasPrefix(stripWhitespace(text.ASCIILower(lines[row])), ">yes,itrustthisfolder") {
		return false
	}
	return rule(row-1) >= 0
}
