// Package briefscope reads the scope lines of a dispatch brief (SOH-597
// stage 1): the Scope query:, Removes: and Sweep: lines the brief lint checks
// against Owned files. It is a leaf package — it imports no other soho
// package — and it never runs a command: reading the lines is all this stage
// does. The dispatch lint runs the queries.
package briefscope

import (
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"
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
	KindChanges    = "Changes"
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

// Changes is one well-formed Changes: line (SOH-599): read exactly like a
// Removes: line, for identifiers whose semantics or contract change instead
// of disappearing.
type Changes struct {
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
	Changes   []Changes
	Sweep     *Sweep
	Malformed []Malformed
}

// Parse reads every Scope query:, Removes: and Sweep: line of body outside
// fenced code blocks, in line order. The grammar is column 0, the way the
// Worktree: and Verify: lines are read: a line outside fenced code that
// starts with the prefix. Scope query: takes one command per line; Removes:
// takes comma-separated identifiers, each trimmed, and an identifier the
// probe cannot quote safely — one holding a space, a control character, a
// single quote or a shell token — is its own malformed finding; Sweep: takes
// report or fix-owned and stands at most once — a second Sweep: line is
// malformed whatever the first one was. A line that breaks any rule is
// malformed with its reason and the rest of the body still parses.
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
		case strings.HasPrefix(line, "Changes:"):
			parseChanges(i+1, strings.TrimPrefix(line, "Changes:"), &scope)
		case strings.HasPrefix(line, "Sweep:"):
			parseSweep(i+1, strings.TrimPrefix(line, "Sweep:"), sweepSeen, &scope)
			sweepSeen = true
		}
	}
	return scope
}

// parseScopeQuery reads one Scope query: line: the command must start with
// git grep or git ls-files, hold none of the shell constructs the Verify:
// gate refuses, and every option and pathspec must stand on the subcommand's
// whitelist (review F1/F2): the lint runs the query with git directly, and an
// option outside the list can run a program (-O opens a pager, -nOcat hides
// it in a group) or read files outside the tree (-f, --exclude-from).
func parseScopeQuery(line int, value string, scope *Scope) {
	command := strings.TrimSpace(value)
	if command == "" {
		scope.Malformed = append(scope.Malformed, Malformed{line, KindScopeQuery, "empty query"})
		return
	}
	// The baseline order of the diagnostics stays: the command word, then
	// the raw shell-syntax scan, and only then the quote-aware split
	// (SOH-821 review F2), so a quoted `;` is still named as shell syntax.
	head := strings.Fields(command)
	isGrep := len(head) >= 2 && head[0] == "git" && head[1] == "grep"
	isLsFiles := len(head) >= 2 && head[0] == "git" && head[1] == "ls-files"
	if !isGrep && !isLsFiles {
		scope.Malformed = append(scope.Malformed, Malformed{line, KindScopeQuery, "query must start with git grep or git ls-files"})
		return
	}
	if token := scopeShellSyntax(command); token != "" {
		scope.Malformed = append(scope.Malformed, Malformed{line, KindScopeQuery, "shell syntax is not allowed (" + token + ")"})
		return
	}
	fields, reason := SplitQuery(command)
	if reason != "" {
		scope.Malformed = append(scope.Malformed, Malformed{line, KindScopeQuery, reason})
		return
	}
	if reason := scopeQueryArgumentsValid(fields[2:], isGrep); reason != "" {
		scope.Malformed = append(scope.Malformed, Malformed{line, KindScopeQuery, reason})
		return
	}
	scope.Queries = append(scope.Queries, ScopeQuery{Line: line, Command: command})
}

// SplitQuery splits one Scope query command into the fields the lint hands
// to git (SOH-821): outside quotes whitespace separates fields, single
// quotes keep their content literally, double quotes keep their content with
// \" and \\ the only escapes, and a quote joins the text around it into the
// one field (`-e"a b"` is the one field `-ea b`); an empty pair of quotes is
// one empty field. The splitter never runs a shell and interprets nothing
// else — $, backticks and globs stay content. An unterminated quote returns
// no fields and the reason "unterminated quote".
func SplitQuery(command string) (fields []string, reason string) {
	var cur strings.Builder
	started := false
	quote := byte(0)
	for i := 0; i < len(command); {
		c := command[i]
		if quote != 0 {
			if quote == '"' && c == '\\' && i+1 < len(command) && (command[i+1] == '"' || command[i+1] == '\\') {
				cur.WriteByte(command[i+1])
				i += 2
				continue
			}
			if c == quote {
				quote = 0
				i++
				continue
			}
			cur.WriteByte(c)
			i++
			continue
		}
		if c == '\'' || c == '"' {
			quote = c
			started = true
			i++
			continue
		}
		r, size := utf8.DecodeRuneInString(command[i:])
		if unicode.IsSpace(r) {
			// Any Unicode space separates, as strings.Fields does (SOH-821
			// review F1): a no-break space between a pattern and a pathspec
			// still yields two fields.
			if started {
				fields = append(fields, cur.String())
				cur.Reset()
				started = false
			}
			i += size
			continue
		}
		cur.WriteString(command[i : i+size])
		started = true
		i += size
	}
	if quote != 0 {
		return nil, "unterminated quote"
	}
	if started {
		fields = append(fields, cur.String())
	}
	return fields, ""
}

// The option whitelist of review F1/F2: a Scope query carries only these
// options. Everything else — an option that runs a program or reads files
// outside the tree — is malformed, with the option named in the reason.
const scopeGrepShortLetters = "iwvFEGPlnI"

var scopeGrepLongOptions = map[string]bool{
	"--ignore-case":        true,
	"--word-regexp":        true,
	"--invert-match":       true,
	"--fixed-strings":      true,
	"--extended-regexp":    true,
	"--basic-regexp":       true,
	"--perl-regexp":        true,
	"--files-with-matches": true,
	"--line-number":        true,
	"--cached":             true,
	"--untracked":          true,
	"--and":                true,
	"--or":                 true,
	"--not":                true,
}

const scopeLsFilesShortLetters = "com"

var scopeLsFilesLongOptions = map[string]bool{
	"--cached":           true,
	"--others":           true,
	"--modified":         true,
	"--exclude-standard": true,
}

// scopeQueryArgumentsValid checks the arguments after the subcommand against
// the whitelist: options must be on the list for the subcommand (a grouped
// short option only when every letter is allowed; -e takes the next field as
// its pattern), and every pathspec — a positional after the pattern in a
// grep, every positional in ls-files, everything after '--' — must be
// relative and free of pathspec magic. The reason names the first offending
// token; "" when every argument is allowed.
func scopeQueryArgumentsValid(args []string, isGrep bool) string {
	seenSeparator := false
	patternSet := false
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if seenSeparator {
			if reason := scopePathspecReason(arg); reason != "" {
				return reason
			}
			continue
		}
		if arg == "--" {
			seenSeparator = true
			continue
		}
		if strings.HasPrefix(arg, "--") {
			allowed := scopeGrepLongOptions
			if !isGrep {
				allowed = scopeLsFilesLongOptions
			}
			if !allowed[arg] {
				return fmt.Sprintf("option %s is not allowed in a Scope query", arg)
			}
			continue
		}
		if len(arg) > 1 && arg[0] == '-' {
			if isGrep && arg == "-e" {
				i++
				if i >= len(args) {
					return "option -e expects a pattern"
				}
				patternSet = true
				continue
			}
			allowed := scopeGrepShortLetters
			if !isGrep {
				allowed = scopeLsFilesShortLetters
			}
			for _, letter := range arg[1:] {
				if !strings.ContainsRune(allowed, letter) {
					return fmt.Sprintf("option %s is not allowed in a Scope query", arg)
				}
			}
			continue
		}
		// A positional: the grep pattern stands first, the pathspecs after
		// it; every ls-files positional is a pathspec.
		if isGrep && !patternSet {
			patternSet = true
			continue
		}
		if reason := scopePathspecReason(arg); reason != "" {
			return reason
		}
	}
	return ""
}

// scopePathspecReason rejects a pathspec that is absolute, opens with ':' —
// the pathspec magic — or carries '..' as a component: "" when the pathspec
// is allowed. A backslash is a separator where git reads one, so both
// spellings are checked (review F1/F2).
func scopePathspecReason(p string) string {
	if strings.HasPrefix(p, "/") || strings.HasPrefix(p, ":") || strings.HasPrefix(p, `\`) {
		return fmt.Sprintf("pathspec %s is not allowed in a Scope query", p)
	}
	for _, component := range strings.FieldsFunc(p, func(r rune) bool { return r == '/' || r == '\\' }) {
		if component == ".." {
			return fmt.Sprintf("pathspec %s is not allowed in a Scope query", p)
		}
	}
	return ""
}

// parseRemoves reads one Removes: line: the identifiers are comma-separated
// and trimmed; a line without a single identifier is malformed. An identifier
// that is not allowed is its own malformed finding — the reason names the
// identifier and what it holds — and the identifiers that are allowed still
// stand: the malformed one never runs in the lint nor enters the probe
// (SOH-622 decision 1).
func parseRemoves(line int, value string, scope *Scope) {
	if identifiers := parseIdentList(line, value, KindRemoves, &scope.Malformed); len(identifiers) > 0 {
		scope.Removes = append(scope.Removes, Removes{Line: line, Identifiers: identifiers})
	}
}

// parseChanges reads one Changes: line (SOH-599) with the same identifier
// rule as parseRemoves.
func parseChanges(line int, value string, scope *Scope) {
	if identifiers := parseIdentList(line, value, KindChanges, &scope.Malformed); len(identifiers) > 0 {
		scope.Changes = append(scope.Changes, Changes{Line: line, Identifiers: identifiers})
	}
}

// parseIdentList reads the comma-separated identifiers of one Removes: or
// Changes: line, appending one malformed finding per refused identifier (and
// one for a line with no identifier at all) and returning the allowed ones.
func parseIdentList(line int, value, kind string, malformed *[]Malformed) []string {
	var identifiers []string
	sawToken := false
	for _, part := range strings.Split(value, ",") {
		identifier := strings.TrimSpace(part)
		if identifier == "" {
			continue
		}
		sawToken = true
		if reason := removesIdentifierReason(identifier); reason != "" {
			*malformed = append(*malformed, Malformed{line, kind, fmt.Sprintf("%s identifier %s is not allowed (%s)", kind, identifier, reason)})
			continue
		}
		identifiers = append(identifiers, identifier)
	}
	if len(identifiers) == 0 && !sawToken {
		*malformed = append(*malformed, Malformed{line, kind, "no identifier"})
	}
	return identifiers
}

// removesIdentifierReason returns why one Removes identifier is not allowed,
// or "" when it is allowed (SOH-622 decision 1): scanning left to right, the
// first offending element — a shell token of the list Scope query already
// refuses, a space, a single quote or a control character. The probe prints
// the identifier between single quotes (decision 2), so any of these would
// change the meaning of the line the worker runs.
func removesIdentifierReason(identifier string) string {
	for i, r := range identifier {
		for _, token := range scopeShellTokens {
			if strings.HasPrefix(identifier[i:], token) {
				return "shell syntax (" + token + ")"
			}
		}
		switch r {
		case ' ':
			return "space"
		case '\'':
			return "single quote"
		}
		if unicode.IsControl(r) {
			return "control character"
		}
	}
	return ""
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
