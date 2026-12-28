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

// unwrapProgramFields strips the launchers the heavy list reads through:
// npx, bunx, pnpm exec, pnpm dlx and nice -n <N> (also nice -<N> and
// nice --adjustment=<N>) count as the program itself.
func unwrapProgramFields(fields []string) []string {
	for len(fields) > 0 {
		switch {
		case fields[0] == "npx" || fields[0] == "bunx":
			if len(fields) < 2 {
				return fields[1:]
			}
			fields = fields[1:]
		case fields[0] == "pnpm" && len(fields) >= 3 && (fields[1] == "exec" || fields[1] == "dlx"):
			fields = fields[2:]
		case fields[0] == "nice":
			rest := fields[1:]
			if len(rest) >= 2 && rest[0] == "-n" {
				fields = rest[2:]
			} else if len(rest) >= 1 && len(rest[0]) > 1 && rest[0][0] == '-' && rest[0][1] >= '0' && rest[0][1] <= '9' {
				fields = rest[1:]
			} else if len(rest) >= 1 && strings.HasPrefix(rest[0], "--adjustment=") {
				fields = rest[1:]
			} else {
				return fields
			}
		default:
			return fields
		}
	}
	return fields
}

// hasHeavyPositional reports whether args carry a file argument: a token
// that is not a flag. A flag written as --name=value carries its value; a
// flag in the small value-taking set also consumes the next token.
var heavyValueFlags = map[string]bool{
	"--project": true, "--config": true, "--reporter": true, "--shard": true,
	"--timeout": true, "--cwd": true, "-c": true,
}

func hasHeavyPositional(args []string) bool {
	for i := 0; i < len(args); i++ {
		tok := args[i]
		if tok == "" {
			continue
		}
		if strings.HasPrefix(tok, "-") {
			if !strings.Contains(tok, "=") && heavyValueFlags[tok] && i+1 < len(args) {
				i++
			}
			continue
		}
		return true
	}
	return false
}

// IsHeavyCommand reports whether command is a heavy command: what
// IsUnfilteredSuite already finds, cargo test / nextest run / clippy / build
// with --workspace or --all, playwright test or e2e run with no file,
// e2e explore, tear test, or a command whose first words match one of the
// project-declared custom prefixes (compared word by word). Launchers
// (npx, bunx, pnpm exec, pnpm dlx, nice -n <N>) count as the program itself.
func IsHeavyCommand(command string, custom [][]string) bool {
	fields := strings.Fields(command)
	if len(fields) == 0 {
		return false
	}
	if IsUnfilteredSuite(command) {
		return true
	}
	program := unwrapProgramFields(fields)
	if len(program) == 0 {
		return false
	}
	for _, prefix := range custom {
		if len(prefix) == 0 || len(prefix) > len(program) {
			continue
		}
		match := true
		for i, word := range prefix {
			if program[i] != word {
				match = false
				break
			}
		}
		if match {
			return true
		}
	}
	switch program[0] {
	case "cargo":
		if len(program) >= 2 && (program[1] == "test" || program[1] == "clippy" || program[1] == "build") {
			for _, tok := range program[2:] {
				if tok == "--workspace" || strings.HasPrefix(tok, "--workspace=") || tok == "--all" || tok == "--all-packages" {
					return true
				}
			}
		}
		if len(program) >= 3 && program[1] == "nextest" && program[2] == "run" {
			for _, tok := range program[3:] {
				if tok == "--workspace" || strings.HasPrefix(tok, "--workspace=") || tok == "--all" || tok == "--all-packages" {
					return true
				}
			}
		}
	case "playwright":
		if len(program) >= 2 && program[1] == "test" && !hasHeavyPositional(program[2:]) {
			return true
		}
	case "e2e":
		if len(program) >= 2 && program[1] == "explore" {
			return true
		}
		if len(program) >= 2 && program[1] == "run" && !hasHeavyPositional(program[2:]) {
			return true
		}
	case "tear":
		if len(program) >= 2 && program[1] == "test" {
			return true
		}
	}
	return false
}

// IsQueuedOrGated reports whether command is already inside a queue or
// gate wrapper: it starts with `soho queue run` or `soho gate`, or a
// `soho queue run … --` separator appears anywhere in it.
func IsQueuedOrGated(command string) bool {
	fields := strings.Fields(command)
	for i := 0; i+1 < len(fields); i++ {
		if fields[i] != "soho" {
			continue
		}
		if fields[i+1] == "gate" && i == 0 {
			return true
		}
		if fields[i+1] == "queue" && i+2 < len(fields) && fields[i+2] == "run" {
			if i == 0 {
				return true
			}
			for _, tok := range fields[i+3:] {
				if tok == "--" {
					return true
				}
			}
		}
	}
	return false
}

// UnwrapQueueGate returns the payload after the first `--` of a
// `soho queue run` or `soho gate` wrapper, or command unchanged when it
// carries no such wrapper.
func UnwrapQueueGate(command string) string {
	fields := strings.Fields(command)
	for i := 0; i+1 < len(fields); i++ {
		if fields[i] != "soho" {
			continue
		}
		if fields[i+1] == "gate" || (fields[i+1] == "queue" && i+2 < len(fields) && fields[i+2] == "run") {
			for j := i + 2; j < len(fields); j++ {
				if fields[j] == "--" && j+1 < len(fields) {
					return strings.Join(fields[j+1:], " ")
				}
			}
			return command
		}
	}
	return command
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
