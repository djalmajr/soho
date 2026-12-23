// Package briefverify reads the Verify: and Hard verify: lines of a brief
// (SOH-587 stage a): the parser the brief lint counts and the stage-b runner
// will import. It is a leaf package — it imports no other soho package — and
// it never runs a command: reading the lines is all this stage does.
package briefverify

import (
	"strconv"
	"strings"
)

// Verify is one well-formed Verify: line: the 1-based line it was read from,
// the command and the expected result it declares, and how the expectation is
// read — "exit" with the ExitCode it expects, or "text" with the literal Text.
type Verify struct {
	Line     int
	Command  string
	Expect   string
	ExitCode int
	Text     string
}

// Malformed is one Verify: line the parser could not read, with the 1-based
// line and the reason it is malformed.
type Malformed struct {
	Line   int
	Reason string
}

// Parse reads every Verify: line of body outside fenced code blocks, in line
// order. The grammar is the Worktree: one's (internal/dispatch/dispatch.go):
// a line outside fenced code that starts with Verify:. The value splits at
// the last occurrence of ' → ' or ' -> ': the left is the command, the right
// the expected result, both trimmed. An expected 'ok' is exit 0, 'exit <N>'
// with N from 0 to 255 is exit N, and any other non-empty expected result is
// literal text. A line without a separator, an empty command, an empty
// expected result or an exit with an invalid number is malformed; the rest of
// the body still parses.
func Parse(body string) (verifies []Verify, malformed []Malformed) {
	return parseLines(body, "Verify:")
}

// ParseHard reads every Hard verify: line (SOH-944) with the exact grammar
// of the Verify: ones: column 0, outside fenced code, the same separators,
// expectations and malformed reasons. The two kinds never read each other's
// lines, so an old binary ignores a Hard verify: line.
func ParseHard(body string) (verifies []Verify, malformed []Malformed) {
	return parseLines(body, "Hard verify:")
}

func parseLines(body, prefix string) (verifies []Verify, malformed []Malformed) {
	lines := strings.Split(body, "\n")
	fenced := briefFenceMask(lines)
	for i, line := range lines {
		if fenced[i] || !strings.HasPrefix(line, prefix) {
			continue
		}
		value := strings.TrimPrefix(line, prefix)
		command, expected, found := splitVerifyValue(value)
		if !found {
			malformed = append(malformed, Malformed{Line: i + 1, Reason: "missing the → <expected> part"})
			continue
		}
		command, expected = strings.TrimSpace(command), strings.TrimSpace(expected)
		if command == "" {
			malformed = append(malformed, Malformed{Line: i + 1, Reason: "empty command"})
			continue
		}
		if expected == "" {
			malformed = append(malformed, Malformed{Line: i + 1, Reason: "empty expected result"})
			continue
		}
		verifies = append(verifies, parseVerifyExpectation(i+1, command, expected, &malformed)...)
	}
	return verifies, malformed
}

// splitVerifyValue divides the value at the last occurrence of either
// separator; found is false when the value holds neither.
func splitVerifyValue(value string) (command, expected string, found bool) {
	at, separator := -1, ""
	if i := strings.LastIndex(value, " → "); i >= 0 {
		at, separator = i, " → "
	}
	if j := strings.LastIndex(value, " -> "); j > at {
		at, separator = j, " -> "
	}
	if at < 0 {
		return "", "", false
	}
	return value[:at], value[at+len(separator):], true
}

// parseVerifyExpectation reads the expected result: 'ok' is exit 0, the
// 'exit <N>' form is exit N with N from 0 to 255 — an exit with an invalid
// number is malformed — and any other text is the literal expectation.
func parseVerifyExpectation(line int, command, expected string, malformed *[]Malformed) []Verify {
	if expected == "ok" {
		return []Verify{{Line: line, Command: command, Expect: "exit", ExitCode: 0}}
	}
	if fields := strings.Fields(expected); len(fields) == 2 && fields[0] == "exit" {
		code, err := strconv.Atoi(fields[1])
		if err != nil || code < 0 || code > 255 {
			*malformed = append(*malformed, Malformed{Line: line, Reason: "exit expects an integer from 0 to 255"})
			return nil
		}
		return []Verify{{Line: line, Command: command, Expect: "exit", ExitCode: code}}
	}
	return []Verify{{Line: line, Command: command, Expect: "text", Text: expected}}
}

// IsUnfilteredSuite reports whether command runs a whole Go test suite: a
// 'go test' command with an ./... argument and no -run filter. A monorepo
// line may run the suite from a subdirectory with 'go -C <dir> test ...'
// (SOH-807), or the 'go -C=<dir> test ...' form the go command also
// accepts: the -C pair sits between go and test, so it is skipped when the
// pair is read — the directory itself is never resolved or read here, and a
// '-C' without its directory or without a test after it is no go test
// command. Only Go is read in this stage; other ecosystems are a follow-up.
func IsUnfilteredSuite(command string) bool {
	fields := strings.Fields(command)
	goTest := false
	for i := 0; i < len(fields); i++ {
		if fields[i] != "go" {
			continue
		}
		j := i + 1
		if j < len(fields) && fields[j] == "-C" && j+1 < len(fields) {
			j += 2
		} else if j < len(fields) && strings.HasPrefix(fields[j], "-C=") {
			j++
		}
		if j < len(fields) && fields[j] == "test" {
			goTest = true
			break
		}
	}
	if !goTest {
		return false
	}
	whole := false
	for _, field := range fields {
		if field == "./..." {
			whole = true
		}
		if strings.HasPrefix(field, "-run") {
			return false
		}
	}
	return whole
}

// briefFenceMask is the fenced code block detection of internal/dispatch's
// briefFenceMask, reproduced here so the parser stays a leaf package stage b
// can import as well: a line belongs to a block when it is a fence line
// (three or more ` or ~, up to three leading spaces) or sits inside one. A
// fence closes only with the same character, at least as many marks, and
// nothing after but spaces or tabs.
func briefFenceMask(lines []string) []bool {
	mask := make([]bool, len(lines))
	inFence := false
	fenceChar := byte(0)
	fenceLen := 0
	for i, line := range lines {
		indent := 0
		for indent < len(line) && indent < 4 && line[indent] == ' ' {
			indent++
		}
		if indent <= 3 && indent < len(line) && (line[indent] == '`' || line[indent] == '~') {
			end := indent
			for end < len(line) && line[end] == line[indent] {
				end++
			}
			if end-indent >= 3 {
				if !inFence {
					inFence, fenceChar, fenceLen = true, line[indent], end-indent
				} else if line[indent] == fenceChar && end-indent >= fenceLen && strings.Trim(line[end:], " \t\r") == "" {
					inFence = false
				}
				mask[i] = true
				continue
			}
		}
		mask[i] = inFence
	}
	return mask
}
