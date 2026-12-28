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
		if baseName(fields[i]) != "go" {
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

// baseName returns the last part of a path word, on either separator.
func baseName(word string) string {
	if i := strings.LastIndexAny(word, "/\\"); i >= 0 {
		return word[i+1:]
	}
	return word
}

// skipNiceAdjustment reports how many words a nice adjustment at fields[i]
// consumes, or 0 when fields[i] is not an adjustment form. The forms are
// -n N, -nN, -N, --adjustment=N, --adjustment N and a lone --.
func skipNiceAdjustment(fields []string, i int) int {
	if i >= len(fields) {
		return 0
	}
	tok := fields[i]
	switch {
	case tok == "--":
		return 1
	case tok == "-n" && i+1 < len(fields):
		return 2
	case strings.HasPrefix(tok, "-n") && len(tok) > 2 && tok[2] >= '0' && tok[2] <= '9':
		return 1
	case len(tok) > 1 && tok[0] == '-' && tok[1] >= '0' && tok[1] <= '9':
		return 1
	case strings.HasPrefix(tok, "--adjustment="):
		return 1
	case tok == "--adjustment" && i+1 < len(fields):
		return 2
	}
	return 0
}

// skipLauncherOption reports how many words a launcher option at fields[i]
// consumes, or 0 when fields[i] is not an option. Value options take the
// next word unless the value rides on the same word (-pfoo, --package=x).
func skipLauncherOption(fields []string, i int) int {
	if i >= len(fields) {
		return 0
	}
	tok := fields[i]
	switch tok {
	case "-p", "--package", "-C", "--dir", "--filter":
		if i+1 < len(fields) && !strings.HasPrefix(fields[i+1], "-") {
			return 2
		}
		return 1
	case "--":
		return 1
	}
	if strings.HasPrefix(tok, "--package=") || strings.HasPrefix(tok, "--dir=") || strings.HasPrefix(tok, "--filter=") || strings.HasPrefix(tok, "-p") && len(tok) > 2 || strings.HasPrefix(tok, "-C") && len(tok) > 2 {
		return 1
	}
	if strings.HasPrefix(tok, "-") && tok != "-" {
		return 1
	}
	return 0
}

// cargoGlobalValueOpts are the cargo global options that take a value.
var cargoGlobalValueOpts = map[string]bool{
	"--manifest-path": true, "--config": true, "--color": true, "-Z": true, "-C": true,
}

func skipCargoGlobal(fields []string, i int) int {
	if i >= len(fields) {
		return 0
	}
	tok := fields[i]
	if strings.HasPrefix(tok, "+") && tok != "+" {
		return 1
	}
	if cargoGlobalValueOpts[tok] && i+1 < len(fields) && !strings.HasPrefix(fields[i+1], "-") {
		return 2
	}
	if strings.HasPrefix(tok, "-") && tok != "-" {
		return 1
	}
	return 0
}

// programFields gives the program and its arguments from the words of a
// command: launchers (npx, bunx, pnpm exec, pnpm dlx, pnpm with options
// before exec), nice in every form, and cargo (a +toolchain word and global
// options before the subcommand) are skipped, and the program compares by
// the last part of its path. The returned first word is the program name
// (for cargo, "cargo" followed by the subcommand).
func programFields(fields []string) []string {
	for len(fields) > 0 {
		switch baseName(fields[0]) {
		case "npx", "bunx":
			i := 1
			for i < len(fields) {
				if fields[i] == "--" {
					i++
					break
				}
				if n := skipLauncherOption(fields, i); n > 0 {
					i += n
					continue
				}
				break
			}
			if i >= len(fields) {
				return nil
			}
			fields = fields[i:]
		case "pnpm":
			i := 1
			for i < len(fields) && strings.HasPrefix(fields[i], "-") {
				if n := skipLauncherOption(fields, i); n > 0 {
					i += n
					continue
				}
				break
			}
			if i < len(fields) && (fields[i] == "exec" || fields[i] == "dlx") {
				i++
				for i < len(fields) {
					if fields[i] == "--" {
						i++
						break
					}
					if n := skipLauncherOption(fields, i); n > 0 {
						i += n
						continue
					}
					break
				}
				if i >= len(fields) {
					return nil
				}
				fields = fields[i:]
			} else {
				return fields
			}
		case "nice":
			i := 1
			for i < len(fields) {
				if n := skipNiceAdjustment(fields, i); n > 0 {
					i += n
					continue
				}
				break
			}
			if i >= len(fields) {
				return nil
			}
			fields = fields[i:]
		case "cargo":
			i := 1
			for i < len(fields) {
				if n := skipCargoGlobal(fields, i); n > 0 {
					i += n
					continue
				}
				break
			}
			if i >= len(fields) {
				return []string{"cargo"}
			}
			out := make([]string, 0, len(fields)-i+1)
			out = append(out, "cargo")
			out = append(out, fields[i:]...)
			return out
		default:
			return fields
		}
	}
	return nil
}

// sourceExtensions are the extensions that make a word a source file.
var sourceExtensions = map[string]bool{
	".ts": true, ".tsx": true, ".js": true, ".jsx": true, ".mjs": true, ".cjs": true,
	".mts": true, ".cts": true, ".go": true, ".py": true, ".rs": true, ".java": true,
	".rb": true, ".php": true, ".cs": true, ".swift": true, ".kt": true, ".kts": true,
	".scala": true, ".sh": true, ".coffee": true, ".vue": true, ".svelte": true,
	".lua": true, ".pl": true, ".r": true, ".cpp": true, ".cc": true, ".cxx": true,
	".h": true, ".hpp": true, ".c": true,
}

// isHeavyFileWord reports whether a bare word is a file: it carries a path
// separator or a source-file extension, with an optional :line suffix.
func isHeavyFileWord(word string) bool {
	base := word
	if at := strings.LastIndexByte(base, ':'); at >= 0 && at+1 < len(base) {
		allDigits := true
		for _, r := range base[at+1:] {
			if r < '0' || r > '9' {
				allDigits = false
				break
			}
		}
		if allDigits {
			base = base[:at]
		}
	}
	if strings.ContainsAny(base, "/\\") {
		return true
	}
	if at := strings.LastIndexByte(base, '.'); at > 0 {
		return sourceExtensions[base[at:]]
	}
	return false
}

// fileValueOptions are the options whose value looks like a file (--shard 1/4
// has a separator too) and is not a test to run.
var fileValueOptions = map[string]bool{
	"-c": true, "--config": true, "--tsconfig": true, "--reporter": true, "--output": true,
	"--shard": true, "--cwd": true,
}

// hasHeavyFile reports whether args carry a file argument: a word judged by
// isHeavyFileWord that is not the value of one of fileValueOptions. A file
// after an option with no value (--headed) counts.
func hasHeavyFile(args []string) bool {
	for i := 0; i < len(args); i++ {
		tok := args[i]
		if tok == "--" {
			continue
		}
		if strings.HasPrefix(tok, "-") && tok != "-" {
			if fileValueOptions[tok] {
				i++
			}
			continue
		}
		if isHeavyFileWord(tok) {
			return true
		}
	}
	return false
}

func heavyHasWorkspace(args []string) bool {
	for _, tok := range args {
		if tok == "--workspace" || strings.HasPrefix(tok, "--workspace=") || tok == "--all" || tok == "--all-packages" {
			return true
		}
	}
	return false
}

// IsHeavyCommand reports whether command is a heavy command: what
// IsUnfilteredSuite already finds, cargo test / nextest run / clippy /
// build with --workspace or --all, playwright test or e2e run with no
// file, e2e explore, tear test, or a command whose first words match one
// of the project-declared custom prefixes (compared word by word). The
// program is found by programFields, so launchers, nice forms, cargo
// toolchains and global options and path-qualified programs count the
// same as their bare forms.
func IsHeavyCommand(command string, custom [][]string) bool {
	fields := strings.Fields(command)
	if len(fields) == 0 {
		return false
	}
	if IsUnfilteredSuite(command) {
		return true
	}
	program := programFields(fields)
	if len(program) == 0 {
		return false
	}
	normalized := make([]string, len(program))
	copy(normalized, program)
	normalized[0] = baseName(normalized[0])
	for _, prefix := range custom {
		if len(prefix) == 0 {
			continue
		}
		if wordsMatchPrefix(program, prefix) || wordsMatchPrefix(normalized, prefix) {
			return true
		}
	}
	switch baseName(program[0]) {
	case "cargo":
		if len(program) >= 2 && (program[1] == "test" || program[1] == "clippy" || program[1] == "build") {
			return heavyHasWorkspace(program[2:])
		}
		if len(program) >= 3 && program[1] == "nextest" && program[2] == "run" {
			return heavyHasWorkspace(program[3:])
		}
	case "playwright":
		if len(program) >= 2 && program[1] == "test" && !hasHeavyFile(program[2:]) {
			return true
		}
	case "e2e":
		if len(program) >= 2 && program[1] == "explore" {
			return true
		}
		if len(program) >= 2 && program[1] == "run" && !hasHeavyFile(program[2:]) {
			return true
		}
	case "tear":
		if len(program) >= 2 && program[1] == "test" {
			return true
		}
	}
	return false
}

// wordsMatchPrefix reports whether words start with the prefix, word by
// word. The second form matches a prefix whose first word is the program
// basename when words hold a path-qualified program.
func wordsMatchPrefix(words, prefix []string) bool {
	if len(prefix) > len(words) {
		return false
	}
	for i, word := range prefix {
		if words[i] != word {
			return false
		}
	}
	return true
}

// skipNicePrefix returns the index after any leading nice adjustments,
// or -1 when a leading nice carries no adjustment form.
func skipNicePrefix(fields []string) int {
	i := 0
	for i < len(fields) && baseName(fields[i]) == "nice" {
		if i+1 >= len(fields) {
			return -1
		}
		j := i + 1
		for j < len(fields) {
			if n := skipNiceAdjustment(fields, j); n > 0 {
				j += n
				continue
			}
			break
		}
		i = j
	}
	return i
}

// wrapperAtStart reports whether fields start (after nice adjustments of
// any form) with `soho queue run` or `soho gate`, returning the payload
// after the first `--` when one appears. A wrapper anywhere else in the
// command never counts.
func wrapperAtStart(fields []string) (payload []string, ok bool) {
	i := skipNicePrefix(fields)
	if i < 0 {
		return nil, false
	}
	if i+1 >= len(fields) || baseName(fields[i]) != "soho" {
		return nil, false
	}
	if fields[i+1] != "gate" && !(fields[i+1] == "queue" && i+2 < len(fields) && fields[i+2] == "run") {
		return nil, false
	}
	for j := i + 2; j < len(fields); j++ {
		if fields[j] == "--" && j+1 < len(fields) {
			return fields[j+1:], true
		}
	}
	return nil, false
}

// IsQueuedOrGated reports whether command starts (after nice adjustments)
// with `soho queue run` or `soho gate`.
func IsQueuedOrGated(command string) bool {
	fields := strings.Fields(command)
	if len(fields) == 0 {
		return false
	}
	if _, ok := wrapperAtStart(fields); ok {
		return true
	}
	// A wrapper at the start with no `--` payload still counts as queued:
	// it is a wrapper invocation, not a payload command.
	i := skipNicePrefix(fields)
	if i < 0 {
		return false
	}
	return i+1 < len(fields) && baseName(fields[i]) == "soho" && (fields[i+1] == "gate" || (fields[i+1] == "queue" && i+2 < len(fields) && fields[i+2] == "run"))
}

// UnwrapQueueGate returns the innermost payload after unwrapping queue
// and gate wrappers at the start of the command (after nice adjustments),
// or command unchanged when it carries no such wrapper.
func UnwrapQueueGate(command string) string {
	fields := strings.Fields(command)
	for {
		payload, ok := wrapperAtStart(fields)
		if !ok {
			return command
		}
		fields = payload
		command = strings.Join(fields, " ")
	}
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
