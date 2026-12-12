package dispatch

import (
	"fmt"
	"regexp"
	"sort"
	"strings"

	"github.com/djalmajr/soho/internal/briefverify"
	"github.com/djalmajr/soho/internal/text"
)

// SOH-718: the closed list of state-changing commands a read-only role must
// not be asked to run. Matching is on the command's leading words (after
// optional VAR=value assignments and an optional sudo), case-sensitive like
// a shell. Test and build commands are deliberately absent: review roles
// run the project's gates by design.
var stateChangingCommands = [][]string{
	// Dependency installs.
	{"npm", "install"}, {"npm", "i"}, {"npm", "ci"},
	{"pnpm", "install"}, {"pnpm", "i"}, {"pnpm", "add"},
	{"yarn", "install"}, {"yarn", "add"},
	{"bun", "install"}, {"bun", "i"}, {"bun", "add"},
	{"pip", "install"}, {"pip3", "install"},
	{"uv", "sync"}, {"uv", "add"}, {"uv", "pip", "install"},
	{"go", "install"}, {"go", "get"},
	{"cargo", "install"},
	{"brew", "install"},
	{"apt", "install"}, {"apt-get", "install"},
	// Dev servers and containers.
	{"npm", "run", "dev"}, {"npm", "start"},
	{"pnpm", "dev"}, {"pnpm", "run", "dev"}, {"pnpm", "start"},
	{"yarn", "dev"}, {"yarn", "start"},
	{"bun", "dev"}, {"bun", "run", "dev"},
	{"vite"},
	{"next", "dev"},
	{"docker", "compose", "up"}, {"docker-compose", "up"}, {"docker", "run"},
	// Git writes.
	{"git", "commit"}, {"git", "push"}, {"git", "merge"}, {"git", "rebase"},
	{"git", "checkout"}, {"git", "switch"}, {"git", "reset"}, {"git", "stash"},
}

var envAssignment = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*=`)

// isStateChangingCommand reports whether command's leading words (after
// optional VAR=value assignments and an optional sudo) match the closed
// list. Words are whole fields, so "npm installer-check" does not match
// "npm install" and "vitest" does not match "vite".
func isStateChangingCommand(command string) bool {
	fields := strings.Fields(command)
	i := 0
	for i < len(fields) && (fields[i] == "sudo" || envAssignment.MatchString(fields[i])) {
		i++
	}
	fields = fields[i:]
	for _, prefix := range stateChangingCommands {
		if len(fields) < len(prefix) {
			continue
		}
		match := true
		for j, word := range prefix {
			if fields[j] != word {
				match = false
				break
			}
		}
		if match {
			return true
		}
	}
	return false
}

type stateCommandHit struct {
	command string
	line    int
}

// stateChangingHits collects, in brief order, the state-changing commands a
// brief asks for: the command of each Verify: line and each inline code span
// or fenced code line inside the Expected result section. Other sections
// (Forbidden included) are never scanned.
func stateChangingHits(body string, verifies []briefverify.Verify, aliases map[string][]string) []stateCommandHit {
	var hits []stateCommandHit
	for _, v := range verifies {
		if isStateChangingCommand(v.Command) {
			hits = append(hits, stateCommandHit{command: strings.TrimSpace(v.Command), line: v.Line})
		}
	}
	hits = append(hits, expectedResultStateCommands(body, aliases)...)
	sort.SliceStable(hits, func(i, j int) bool { return hits[i].line < hits[j].line })
	return hits
}

var inlineCodeSpan = regexp.MustCompile("`([^`]+)`")

func expectedResultStateCommands(body string, aliases map[string][]string) []stateCommandHit {
	lines := strings.Split(body, "\n")
	fenced := briefFenceMask(lines)
	var hits []stateCommandHit
	inExpected := false
	level := 0
	for i, line := range lines {
		if !fenced[i] {
			if title, ok := briefHeadingTitle(line); ok {
				if BriefSectionTitleMatches(title, "Expected result", aliases) {
					inExpected, level = true, briefHeadingLevel(line)
					continue
				}
				if inExpected && briefHeadingLevel(line) <= level {
					inExpected = false
				}
			}
		}
		if !inExpected {
			continue
		}
		if fenced[i] {
			if isFenceDelimiter(line) {
				continue
			}
			if command := strings.TrimSpace(line); isStateChangingCommand(command) {
				hits = append(hits, stateCommandHit{command: command, line: i + 1})
			}
			continue
		}
		for _, span := range inlineCodeSpan.FindAllStringSubmatch(line, -1) {
			if command := strings.TrimSpace(span[1]); isStateChangingCommand(command) {
				hits = append(hits, stateCommandHit{command: command, line: i + 1})
			}
		}
	}
	return hits
}

// isFenceDelimiter reports whether line opens or closes a fenced block: up
// to three leading spaces, then three or more ` or ~ marks.
func isFenceDelimiter(line string) bool {
	indent := 0
	for indent < len(line) && indent < 4 && line[indent] == ' ' {
		indent++
	}
	if indent > 3 || indent >= len(line) || (line[indent] != '`' && line[indent] != '~') {
		return false
	}
	end := indent
	for end < len(line) && line[end] == line[indent] {
		end++
	}
	return end-indent >= 3
}

// stateChangingCommandWarning renders the one-per-brief warning, or "" when
// nothing matched. It rides the Warnings channel in warn and strict alike:
// never a refusal.
func stateChangingCommandWarning(brief, body string, verifies []briefverify.Verify, aliases map[string][]string) string {
	hits := stateChangingHits(body, verifies, aliases)
	if len(hits) == 0 {
		return ""
	}
	shown := hits
	if len(shown) > 3 {
		shown = shown[:3]
	}
	parts := make([]string, 0, len(shown))
	for _, hit := range shown {
		command := hit.command
		if runes := []rune(command); len(runes) > 60 {
			command = string(runes[:60])
		}
		parts = append(parts, fmt.Sprintf("'%s' (line %d)", text.QuoteControls(command), hit.line))
	}
	warning := fmt.Sprintf("brief %s: a read-only role cannot run state-changing commands the brief asks for: %s", brief, strings.Join(parts, ", "))
	if len(hits) > len(shown) {
		warning += fmt.Sprintf(", and %d more", len(hits)-len(shown))
	}
	return warning + "; use an edit role (--role implementer) or remove them"
}
