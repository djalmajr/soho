// Package briefscope reads the scope lines of a dispatch brief (SOH-597
// stage 1): the Scope query:, Removes: and Sweep: lines the brief lint checks
// against Owned files. It is a leaf package — it imports no other soho
// package — and it never runs a command: reading the lines is all this stage
// does. The dispatch lint runs the queries.
package briefscope

import (
	"strings"
)

// The Sweep: values (decision 1): report is the default and only reports a
// sweep outside the Owned files; fix-owned may fix what the sweep finds
// inside them.
const (
	SweepReport   = "report"
	SweepFixOwned = "fix-owned"
)

// The line kinds a scope line may be, as the lint names them.
const (
	KindScopeQuery = "Scope query"
	KindRemoves    = "Removes"
	KindSweep      = "Sweep"
)

// ScopeQuery is one well-formed Scope query: line: the 1-based line it was
// read from and the command as written, trimmed. The command starts with
// git grep or git ls-files and holds no shell syntax; the lint runs it with
// git directly, never a shell.
type ScopeQuery struct {
	Line    int
	Command string
}

// Removes is one well-formed Removes: line: the 1-based line it was read
// from and its identifiers, comma-separated and trimmed, in order.
type Removes struct {
	Line        int
	Identifiers []string
}

// Sweep is the one well-formed Sweep: line: the 1-based line it was read
// from and its value, SweepReport or SweepFixOwned.
type Sweep struct {
	Line  int
	Value string
}

// Malformed is one scope line the parser could not read: the 1-based line,
// the kind of line it is and the reason it is malformed, in the pattern of
// briefverify.Malformed.
type Malformed struct {
	Line   int
	Kind   string
	Reason string
}

// Scope is what one brief body declares: the queries, the removal lines and
// the sweep value — nil when no line declares one — plus every malformed
// line. Each group keeps the body's line order.
type Scope struct {
	Queries   []ScopeQuery
	Removes   []Removes
	Sweep     *Sweep
	Malformed []Malformed
}

// Parse reads every Scope query:, Removes: and Sweep: line of body outside
// fenced code blocks, in line order. The grammar is column 0, the way the
// Worktree: and Verify: lines are read: a line outside fenced code that
// starts with the prefix. Scope query: takes one command per line; Removes:
// takes comma-separated identifiers, each trimmed; Sweep: takes report or
// fix-owned and stands at most once — a second Sweep: line is malformed
// whatever the first one was. A line that breaks any rule is malformed with
// its reason and the rest of the body still parses.
func Parse(body string) Scope {
	var scope Scope
	lines := strings.Split(body, "\n")
	fenced := briefFenceMask(lines)
	sweepSeen := false
	for i, line := range lines {
		if fenced[i] {
			continue
		}
		switch {
		case strings.HasPrefix(line, "Scope query:"):
			parseScopeQuery(i+1, strings.TrimPrefix(line, "Scope query:"), &scope)
		case strings.HasPrefix(line, "Removes:"):
			parseRemoves(i+1, strings.TrimPrefix(line, "Removes:"), &scope)
		case strings.HasPrefix(line, "Sweep:"):
			parseSweep(i+1, strings.TrimPrefix(line, "Sweep:"), sweepSeen, &scope)
			sweepSeen = true
		}
	}
	return scope
}

// parseScopeQuery reads one Scope query: line: the command must start with
// git grep or git ls-files, hold none of the shell constructs the Verify:
// gate refuses, and — for git grep — carry neither -O nor
// --open-files-in-pager, which run a program.
func parseScopeQuery(line int, value string, scope *Scope) {
	command := strings.TrimSpace(value)
	if command == "" {
		scope.Malformed = append(scope.Malformed, Malformed{line, KindScopeQuery, "empty query"})
		return
	}
	fields := strings.Fields(command)
	isGrep := len(fields) >= 2 && fields[0] == "git" && fields[1] == "grep"
	isLsFiles := len(fields) >= 2 && fields[0] == "git" && fields[1] == "ls-files"
	if !isGrep && !isLsFiles {
		scope.Malformed = append(scope.Malformed, Malformed{line, KindScopeQuery, "query must start with git grep or git ls-files"})
		return
	}
	if token := scopeShellSyntax(command); token != "" {
		scope.Malformed = append(scope.Malformed, Malformed{line, KindScopeQuery, "shell syntax is not allowed (" + token + ")"})
		return
	}
	if isGrep {
		for _, field := range fields {
			if strings.HasPrefix(field, "-O") || strings.HasPrefix(field, "--open-files-in-pager") {
				scope.Malformed = append(scope.Malformed, Malformed{line, KindScopeQuery, "git grep may not carry -O or --open-files-in-pager: they run a program"})
				return
			}
		}
	}
	scope.Queries = append(scope.Queries, ScopeQuery{Line: line, Command: command})
}

// parseRemoves reads one Removes: line: the identifiers are comma-separated
// and trimmed; a line without a single identifier is malformed.
func parseRemoves(line int, value string, scope *Scope) {
	var identifiers []string
	for _, part := range strings.Split(value, ",") {
		if identifier := strings.TrimSpace(part); identifier != "" {
			identifiers = append(identifiers, identifier)
		}
	}
	if len(identifiers) == 0 {
		scope.Malformed = append(scope.Malformed, Malformed{line, KindRemoves, "no identifier"})
		return
	}
	scope.Removes = append(scope.Removes, Removes{Line: line, Identifiers: identifiers})
}

// parseSweep reads one Sweep: line: the value is report or fix-owned and a
// second Sweep: line is malformed whatever the first one was (decision 1:
// at most one).
func parseSweep(line int, value string, seen bool, scope *Scope) {
	value = strings.TrimSpace(value)
	switch {
	case seen:
		scope.Malformed = append(scope.Malformed, Malformed{line, KindSweep, "more than one Sweep: line"})
	case value == SweepReport || value == SweepFixOwned:
		scope.Sweep = &Sweep{Line: line, Value: value}
	default:
		scope.Malformed = append(scope.Malformed, Malformed{line, KindSweep, "value must be report or fix-owned"})
	}
}

// scopeShellTokens are the shell constructs a Scope query may not hold — the
// same tokens the Verify: gate of SOH-587 refuses, because the lint starts
// git directly, so an operator would reach git as an argument instead of
// chaining, piping or redirecting. The two-character tokens are listed first
// so a left-to-right scan names && and || before |.
var scopeShellTokens = []string{"&&", "||", "$(", "|", ";", ">", "<", "`"}

// scopeShellSyntax returns the first shell construct the command holds,
// scanning left to right, or "" when it holds none.
func scopeShellSyntax(command string) string {
	for i := 0; i < len(command); i++ {
		for _, token := range scopeShellTokens {
			if strings.HasPrefix(command[i:], token) {
				return token
			}
		}
	}
	return ""
}

// briefFenceMask is the fenced code block detection of internal/dispatch's
// briefFenceMask, reproduced here so the parser stays a leaf package the lint
// and a stage b runner can import as well: a line belongs to a block when it
// is a fence line (three or more ` or ~, up to three leading spaces) or sits
// inside one. A fence closes only with the same character, at least as many
// marks, and nothing after but spaces or tabs.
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
