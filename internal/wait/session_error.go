package wait

// SOH-976: a provider that refuses the history of a session answers every new
// message with the same error, so a push cannot move that worker. The signal
// is general and reads no provider text: the nudge soho itself typed is on the
// recent screen, the same error stands before and after it, and nothing the
// assistant wrote follows the second one. An error that speaks of a passing
// condition is no such signal: the push may work a little later. A TUI may
// close a turn with one line that ends in its duration, and Core wraps what
// another terminal types in `<hc from="…">`. The same reading names the last
// error of a stopped worker in the nudge warning and in `soho status`.
//
// The screen is untrusted text: the reads are bounded, control characters are
// dropped, and what leaves here is redacted and shortened like every other
// provider cause.

import (
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/djalmajr/soho/internal/provider"
	"github.com/djalmajr/soho/internal/text"
)

const (
	// sessionScreenLines bounds the recent screen read of this evidence.
	sessionScreenLines = 40
	// errorBlockMaxLines bounds one error with the lines it wraps onto; a
	// longer run of text is not read as one error.
	errorBlockMaxLines = 6
	// boxBorders and echoMarks are what a TUI draws before a line: the sides
	// of a message box and the marks of an echoed prompt.
	boxBorders = "┃│"
	echoMarks  = ">›❯"
	// errorGlyphs are the status marks an error line can carry, the set the
	// provider scan accepts before an Error prefix.
	errorGlyphs = "■✗✘×⚠●•⎿"

	sessionUnusableCause = "the session answered the nudge with the same error: "
	screenErrorLabel     = "last error on screen: "
)

var errorLineRE = regexp.MustCompile(`(?i)^(error:|api error($|[^a-z]))`)

// turnLineRE is the end of the line a TUI closes a turn with: a duration after
// a "·" separator or after the word "for". It only runs on one screen line.
var turnLineRE = regexp.MustCompile(`(?:·|(?:^|\s)for\s)\s*(?:\d+h(?: \d+m)?(?: \d+s)?|\d+m(?: \d+s)?|\d+(?:\.\d+)?(?:ms|s))$`)

// passingConditions name what passes on its own: limits, overload, network,
// time, a full disk and a failure inside the server. They are general words,
// never a provider's sentence.
var passingConditions = []string{
	`(?:^|[^a-z])rate[\s_-]*limit`,
	`too[\s_-]*many[\s_-]*requests`,
	`throttl`,
	`rate[\s_-]*exceeded`,
	`overload`,
	`capacity`,
	`network`,
	`connect`,
	`econnrefused`,
	`econnreset`,
	`econnaborted`,
	`socket`,
	`unreach`,
	`epipe`,
	`broken[\s_-]*pipe`,
	`fetch[\s_-]*failed`,
	`getaddrinfo`,
	`enotfound`,
	`eai_again`,
	`(?:^|[^a-z])dns(?:[^a-z]|$)`,
	`name[\s_-]*resolution`,
	`resolve[\s_-]*host`,
	`tim(?:e|ed|es)[\s_-]*out(?:s|ed|error|exception)?(?:[^a-z]|$)`,
	`deadline[\s_-]*exceeded`,
	`premature[\s_-]*close`,
	`unexpected[\s_-]*eof`,
	`temporar`,
	`try[\s_-]*again`,
	`no[\s_-]*space[\s_-]*left`,
	`enospc`,
	`server[\s_-]*(?:had[\s_-]*an[\s_-]*)?error`,
	`internal[\s_-]*error`,
	`bad[\s_-]*gateway`,
	`unavailable`,
	`server[\s_-]*is[\s_-]*busy`,
	`too[\s_-]*early`,
}

var passingConditionRE = regexp.MustCompile(`(?i)` + strings.Join(passingConditions, "|"))

// A number counts as an HTTP status only where a status stands: after a label,
// alone in parentheses, or right after the error prefix. statusEnd keeps out
// a longer number, a decimal and a number glued to a unit.
const (
	passingStatus = `(?:408|425|429|5\d\d)`
	statusEnd     = `(?:$|[^a-z0-9.,]|[.,](?:$|[^0-9]))`
)

var statusLabels = []string{
	`http(?:/\d(?:\.\d)?)?`,
	`status(?:[\s_-]*code)?`,
	`response[\s_-]*code`,
	`error[\s_-]*code`,
	`"code"`,
}

var (
	labeledStatusRE = regexp.MustCompile(`(?i)(?:` + strings.Join(statusLabels, "|") + `)["']?\s*[:=]?\s*` + passingStatus + statusEnd)
	bracketStatusRE = regexp.MustCompile(`\(\s*` + passingStatus + `\s*\)`)
	leadingStatusRE = regexp.MustCompile(`(?i)^(?:error|api error)\s*:?\s*` + passingStatus + statusEnd)
	// leadingCountRE is a number after the prefix that counts something.
	leadingCountRE = regexp.MustCompile(`(?i)^(?:error|api error)\s*:?\s*` + passingStatus + `\s+(?:tokens?|bytes?|chars?|characters|lines?|files?|items?|messages?|ms|s|seconds?)(?:$|[^a-z])`)
)

// The wrapper Core puts around a message of another terminal, as squash reads
// it.
const (
	wrapperOpen  = `<hcfrom="`
	wrapperClose = `</hc>`
)

func isBoxOrSpace(r rune) bool {
	return unicode.IsSpace(r) || (r >= 0x2500 && r <= 0x259f)
}

// screenRows cleans each screen line: control characters, box borders and an
// echo mark followed by a space are removed, and a line of box drawing alone
// is "". A mark with no space after it stays: a wrap can put the ">" of a
// wrapper at the start of a line.
func screenRows(screen string) []string {
	lines := strings.Split(strings.ReplaceAll(screen, "\r\n", "\n"), "\n")
	for i, line := range lines {
		line = strings.Map(func(r rune) rune {
			switch {
			case r == '\t':
				return ' '
			case unicode.IsControl(r):
				return -1
			}
			return r
		}, line)
		line = strings.TrimSpace(strings.TrimRight(strings.TrimSpace(line), boxBorders))
		for line != "" {
			r, size := utf8.DecodeRuneInString(line)
			rest := line[size:]
			if !strings.ContainsRune(boxBorders, r) && !(strings.ContainsRune(echoMarks, r) && strings.TrimLeft(rest, " ") != rest) {
				break
			}
			line = strings.TrimSpace(rest)
		}
		if strings.TrimFunc(line, isBoxOrSpace) == "" {
			line = ""
		}
		lines[i] = line
	}
	return lines
}

// screenContents reduces each screen line to what it says: screenRows without
// any gutter left.
func screenContents(screen string) []string {
	lines := screenRows(screen)
	for i, line := range lines {
		for line != "" {
			r, size := utf8.DecodeRuneInString(line)
			if !strings.ContainsRune(boxBorders+echoMarks, r) {
				break
			}
			line = strings.TrimSpace(line[size:])
		}
		if strings.TrimFunc(line, isBoxOrSpace) == "" {
			line = ""
		}
		lines[i] = line
	}
	return lines
}

// errorText reports whether the content line starts an error, and returns it
// without its status glyph.
func errorText(line string) (string, bool) {
	if r, size := utf8.DecodeRuneInString(line); line != "" && strings.ContainsRune(errorGlyphs, r) {
		line = strings.TrimSpace(line[size:])
	}
	return line, errorLineRE.MatchString(line)
}

// squash joins lines and drops all white space, so the same text compares
// equal however the terminal wrapped it.
func squash(lines ...string) string {
	return strings.Join(strings.Fields(strings.Join(lines, "")), "")
}

// isFence reports a code fence line: it ends an error and is content of its
// own.
func isFence(line string) bool {
	return strings.HasPrefix(line, "```") || strings.HasPrefix(line, "~~~")
}

// isTurnLine reports the line that closes a turn; an error line is never one.
func isTurnLine(line string) bool {
	_, isError := errorText(line)
	return !isError && turnLineRE.MatchString(line)
}

// errorBlockAt is the error that starts at lines[start] with the lines it
// wraps onto, up to the next separator, code fence or turn line; nil when
// lines[start] is no error.
func errorBlockAt(lines []string, start int) []string {
	first, ok := errorText(lines[start])
	if !ok {
		return nil
	}
	block := []string{first}
	for i := start + 1; i < len(lines) && lines[i] != "" && !isFence(lines[i]) && !isTurnLine(lines[i]); i++ {
		block = append(block, lines[i])
	}
	if len(block) > errorBlockMaxLines {
		return nil
	}
	return block
}

// contentEnd is the length of lines without the blank ones at the end.
func contentEnd(lines []string) int {
	end := len(lines)
	for end > 0 && lines[end-1] == "" {
		end--
	}
	return end
}

// tailErrorBlock is the error that ends the content of lines, with at most one
// turn line after it, or nil.
func tailErrorBlock(lines []string) []string {
	end := contentEnd(lines)
	if end > 0 && isTurnLine(lines[end-1]) {
		end = contentEnd(lines[:end-1])
	}
	for i := end - 1; i >= 0 && lines[i] != "" && !isFence(lines[i]) && !isTurnLine(lines[i]); i-- {
		if _, ok := errorText(lines[i]); ok {
			return errorBlockAt(lines[:end], i)
		}
	}
	return nil
}

// headErrorBlock is the error that opens the content of lines and what stands
// after it, or nils.
func headErrorBlock(lines []string) (block, rest []string) {
	for i, line := range lines {
		if line != "" {
			if block = errorBlockAt(lines, i); block != nil {
				rest = lines[i+len(block):]
			}
			return block, rest
		}
	}
	return nil, nil
}

// onlyTurnLine reports whether lines hold nothing but at most one turn line:
// anything else after the second error means the assistant went on.
func onlyTurnLine(lines []string) bool {
	seen := false
	for _, line := range lines {
		if line == "" {
			continue
		}
		if seen || !isTurnLine(line) {
			return false
		}
		seen = true
	}
	return true
}

// lastNudge finds the last place where whole rows, taken together, are exactly
// the message, bare or in one `<hc from="…">` wrapper: a text that only quotes
// it shares its row with other words. A longer message that quotes it on rows
// of its own closes after it, and that is content the caller refuses. The
// white space is dropped, so a wrap can fall anywhere, and the search is one
// pass over the joined rows.
func lastNudge(rows []string, message string) (start, end int, ok bool) {
	want := squash(message)
	var joined strings.Builder
	startsAt, endsAt := map[int]int{}, map[int]int{}
	for i, row := range rows {
		if value := squash(row); value != "" {
			startsAt[joined.Len()] = i
			joined.WriteString(value)
			endsAt[joined.Len()] = i
		}
	}
	all := joined.String()
	for limit := len(all); want != ""; {
		at := strings.LastIndex(all[:limit], want)
		if at < 0 {
			break
		}
		limit = at + len(want) - 1
		from, to := at, at+len(want)
		if head, found := strings.CutSuffix(all[:at], `">`); found && strings.HasPrefix(all[to:], wrapperClose) {
			quote := strings.LastIndexByte(head, '"')
			if quote < 0 || !strings.HasSuffix(head[:quote+1], wrapperOpen) {
				continue
			}
			from, to = quote+1-len(wrapperOpen), to+len(wrapperClose)
		}
		start, startOK := startsAt[from]
		end, endOK := endsAt[to]
		if !startOK || !endOK {
			continue
		}
		for _, row := range rows[start : end+1] {
			if row == "" {
				startOK = false
			}
		}
		if startOK {
			return start, end, true
		}
	}
	return 0, 0, false
}

// passingError reports an error block that speaks of a passing condition. A
// wrap can cut a word, so the block is read both with a space and with nothing
// at each wrap.
func passingError(block []string) bool {
	for _, reading := range []string{strings.Join(block, " "), strings.Join(block, "")} {
		if passingConditionRE.MatchString(reading) || labeledStatusRE.MatchString(reading) || bracketStatusRE.MatchString(reading) {
			return true
		}
		if leadingStatusRE.MatchString(reading) && !leadingCountRE.MatchString(reading) {
			return true
		}
	}
	return false
}

// shownError is the error block as soho prints it. A wrap can cut a secret, so
// a block of several lines where either reading of the wraps holds a secret
// prints none of its text. A bearer token needs its space to be recognized,
// and two cuts can leave neither reading with both: the word alone, read
// without any space, hides the block.
func shownError(block []string) string {
	if len(block) == 0 {
		return ""
	}
	spaced := strings.Join(block, " ")
	seamless := strings.Join(block, "")
	bearer := strings.Contains(strings.ToLower(squash(block...)), "bearer")
	if len(block) > 1 && (bearer || text.RedactSecrets(spaced) != spaced || text.RedactSecrets(seamless) != seamless) {
		return text.SanitizeCause(errorLineRE.FindString(block[0]) + " [redacted]")
	}
	return text.SanitizeCause(text.RedactSecrets(spaced))
}

// repeatedSessionError returns the error when the screen shows it before the
// last nudge and again as the first content after it, with at most one turn
// line after each, and the error does not speak of a passing condition. The
// screen does not tell the assistant's words from the CLI's error, so an
// answer that has this same shape reads as the error: an accepted limit.
func repeatedSessionError(screen, message string) (string, bool) {
	start, end, ok := lastNudge(screenRows(screen), message)
	if !ok {
		return "", false
	}
	lines := screenContents(screen)
	before := tailErrorBlock(lines[:start])
	after, rest := headErrorBlock(lines[end+1:])
	if before == nil || after == nil || !onlyTurnLine(rest) || squash(before...) != squash(after...) || passingError(after) {
		return "", false
	}
	return shownError(after), true
}

// openCodeComposerStart is the first row of the composer opencode draws at the
// bottom: rows behind a "┃" closed by a "╹▀" border, with at most one status
// row under it. ComposerRegionBounds has no such kind.
func openCodeComposerStart(rows []string) (int, bool) {
	border, below := -1, 0
	for i := len(rows) - 1; i >= 0 && border < 0 && below <= 1; i-- {
		switch row := strings.TrimSpace(rows[i]); {
		case strings.HasPrefix(row, "╹▀"):
			border = i
		case row != "":
			below++
		}
	}
	start := border
	for start > 0 && strings.HasPrefix(strings.TrimSpace(rows[start-1]), "┃") {
		start--
	}
	return start, border >= 0 && start < border
}

// composerless is the screen without the composer soho recognizes for the kind
// and what is under it: that is not content.
func composerless(screen, kind string) string {
	rows := strings.Split(strings.ReplaceAll(screen, "\r\n", "\n"), "\n")
	if kind == "opencode" {
		if start, ok := openCodeComposerStart(rows); ok {
			rows = rows[:start]
		}
	} else if start, _, ok := provider.ComposerRegionBounds(kind, screen); ok {
		// claude and pi report the line after their top border.
		if kind != "codex" && start > 0 {
			start--
		}
		rows = rows[:start]
	}
	return strings.Join(rows, "\n")
}

// lastScreenError is the error that is the last content of a settled screen,
// with at most one turn line after it, or "".
func lastScreenError(screen, kind string) string {
	return shownError(tailErrorBlock(screenContents(composerless(screen, kind))))
}

// lastErrorNote is what a warning about a stopped worker adds to name the
// error its screen ends with, or "".
func lastErrorNote(screen, kind string) string {
	if shown := lastScreenError(screen, kind); shown != "" {
		return "; " + screenErrorLabel + shown
	}
	return ""
}
