package gittree

import (
	"path"
	"strings"
)

// guardCategory is the fixed vocabulary of removed guard and assertion
// categories that the diff audit reports under Behavior changes. The zero
// value means the line is not a recognized guard or assertion.
type guardCategory string

const (
	guardNone           guardCategory = ""
	guardAlways         guardCategory = "always()"
	guardWorkflowIf     guardCategory = "if:"
	guardGoIf           guardCategory = "if"
	guardJSIf           guardCategory = "if ("
	guardJSExpect       guardCategory = "expect("
	guardJSAssert       guardCategory = "assert("
	guardJSAssertMember guardCategory = "assert.*("
	guardSQLWhere       guardCategory = "WHERE"

	// The test categories come from the test audit (collectGuardTests), never
	// from removedBehaviorGuard.
	guardTestSkipped guardCategory = "test skipped"
	guardTestRemoved guardCategory = "test removed"
)

// removedBehaviorGuard classifies one removed old-side diff line from its
// repository-relative path and the line without its diff marker, reporting
// the first matching guard category or guardNone. It is a conservative line
// heuristic: it uses only its two arguments, with no language parsing, file
// reads, subprocesses or mutable state, and unknown files, blank lines,
// comment-only lines and bare text are ignored. Line contents are data: they
// are never executed.
func removedBehaviorGuard(relPath, oldLine string) guardCategory {
	line := strings.TrimSpace(oldLine)
	if line == "" {
		return guardNone
	}
	switch {
	case workflowPath(relPath):
		return workflowGuard(line)
	case path.Ext(relPath) == ".go":
		return goGuard(line)
	case jsPath(relPath):
		return jsGuard(line)
	case path.Ext(relPath) == ".sql":
		return sqlGuard(line)
	}
	return guardNone
}

// workflowPath reports a GitHub workflow file directly under
// .github/workflows; nested files there are not workflows GitHub runs.
func workflowPath(relPath string) bool {
	if path.Dir(relPath) != ".github/workflows" {
		return false
	}
	switch path.Ext(relPath) {
	case ".yml", ".yaml":
		return true
	}
	return false
}

// jsPath reports a JavaScript or TypeScript source extension.
func jsPath(relPath string) bool {
	switch path.Ext(relPath) {
	case ".js", ".jsx", ".mjs", ".cjs", ".ts", ".tsx":
		return true
	}
	return false
}

// workflowGuard detects the workflow condition key and always(). Only an
// if: line carries a category: always() counts only as a call in its value,
// so a name: or run: value never becomes condition evidence. A complete YAML
// quoted scalar around the whole value is unwrapped first, since YAML
// removes those quotes before the expression is evaluated; a quoted
// always() inside the expression or one in an inline comment leaves the
// category at if:. always() wins over if: so a line carrying both stays
// visible as the known regression, even when if: comes first in the line. A
// comment-only line, also behind a list marker, carries no guard.
func workflowGuard(line string) guardCategory {
	content := line
	if strings.HasPrefix(content, "- ") {
		content = strings.TrimLeft(content[2:], " \t")
	}
	if strings.HasPrefix(content, "#") {
		return guardNone
	}
	value, ok := workflowIfValue(content)
	if !ok {
		return guardNone
	}
	if strings.HasPrefix(value, "'") || strings.HasPrefix(value, `"`) {
		scalar, ok := yamlScalar(value)
		if !ok {
			return guardWorkflowIf
		}
		value = scalar
	}
	if hasConditionCall(value, "always") {
		return guardAlways
	}
	return guardWorkflowIf
}

// workflowIfValue returns the value of a YAML if: key at the start of
// content, with a key boundary after the colon. Inline text such as a run:
// value is not a condition.
func workflowIfValue(content string) (string, bool) {
	rest, ok := strings.CutPrefix(content, "if:")
	if !ok {
		return "", false
	}
	if rest != "" && rest[0] != ' ' && rest[0] != '\t' {
		return "", false
	}
	return strings.TrimLeft(rest, " \t"), true
}

// yamlScalar returns the content of a complete single-line quoted YAML
// scalar at the start of value, with an optional trailing comment, resolving
// YAML doubled single quotes. The caller supplies a value starting with a
// quote. Other escapes and incomplete scalars cannot supply call evidence.
func yamlScalar(value string) (string, bool) {
	end, ok := yamlScalarEnd(value)
	if !ok || !yamlScalarTail(value[end:]) {
		return "", false
	}
	content := value[1 : end-1]
	if value[0] == '\'' {
		content = strings.ReplaceAll(content, "''", "'")
	} else if strings.ContainsRune(content, '\\') {
		return "", false
	}
	return content, true
}

// yamlScalarEnd returns the index just after the quote that closes the scalar
// starting at value[0], and whether it closed. Inside double quotes a
// backslash escapes the next byte; inside single quotes YAML escapes a quote
// by doubling it, so a doubled pair is not a close.
func yamlScalarEnd(value string) (int, bool) {
	quote := value[0]
	for i := 1; i < len(value); i++ {
		switch value[i] {
		case '\\':
			if quote == '"' {
				i++
			}
		case quote:
			if quote == '\'' && i+1 < len(value) && value[i+1] == '\'' {
				i++
				continue
			}
			return i + 1, true
		}
	}
	return len(value), false
}

// yamlScalarTail reports that rest after a closed scalar is empty, blank or a
// YAML comment separated by white space.
func yamlScalarTail(rest string) bool {
	if rest == "" {
		return true
	}
	if rest[0] != ' ' && rest[0] != '\t' {
		return false
	}
	rest = strings.TrimLeft(rest, " \t")
	return rest == "" || strings.HasPrefix(rest, "#")
}

// goGuard detects an if token at the start of a Go statement on the line.
func goGuard(line string) guardCategory {
	if startsToken(line, "if") {
		return guardGoIf
	}
	return guardNone
}

// jsGuard detects an if ( statement or an expect/assert call at the start of
// a JavaScript or TypeScript statement.
func jsGuard(line string) guardCategory {
	if startsIfParen(line) {
		return guardJSIf
	}
	if startsCall(line, "expect") {
		return guardJSExpect
	}
	return assertGuard(line)
}

// startsIfParen reports if followed by a parenthesized condition.
func startsIfParen(line string) bool {
	if !startsToken(line, "if") {
		return false
	}
	return strings.HasPrefix(strings.TrimLeft(line[len("if"):], " \t"), "(")
}

// startsCall reports name as a call at the start of the line.
func startsCall(line, name string) bool {
	if !startsToken(line, name) {
		return false
	}
	return strings.HasPrefix(strings.TrimLeft(line[len(name):], " \t"), "(")
}

// assertGuard detects assert(...) and assert.<member>(...) at the start of a
// statement, distinguishing the member call in the vocabulary.
func assertGuard(line string) guardCategory {
	if !startsToken(line, "assert") {
		return guardNone
	}
	rest := line[len("assert"):]
	member := false
	for {
		rest = strings.TrimLeft(rest, " \t")
		if strings.HasPrefix(rest, "(") {
			if member {
				return guardJSAssertMember
			}
			return guardJSAssert
		}
		if !strings.HasPrefix(rest, ".") {
			return guardNone
		}
		name := identPrefix(rest[1:])
		if name == "" {
			return guardNone
		}
		member = true
		rest = rest[1+len(name):]
	}
}

// sqlGuard detects the WHERE keyword at the start of a SQL clause on the
// line, case-insensitively.
func sqlGuard(line string) guardCategory {
	if startsFoldToken(line, "where") {
		return guardSQLWhere
	}
	return guardNone
}

// startsToken reports token at the start of line followed by a non-identifier
// byte or the end of the line, so iffy and iface do not match if.
func startsToken(line, token string) bool {
	if !strings.HasPrefix(line, token) {
		return false
	}
	return len(line) == len(token) || !identByte(line[len(token)])
}

// startsFoldToken is startsToken with an ASCII case-insensitive token.
func startsFoldToken(line, token string) bool {
	if len(line) < len(token) || !strings.EqualFold(line[:len(token)], token) {
		return false
	}
	return len(line) == len(token) || !identByte(line[len(token)])
}

// hasConditionCall reports name() as a whole token in value outside quoted
// strings and comments. It is a conservative line scan, not an expression
// parser: an unterminated quote hides the rest of the line, so an uncertain
// form stays an ordinary condition instead of being guessed a call.
func hasConditionCall(value, name string) bool {
	for i := 0; i < len(value); {
		switch c := value[i]; {
		case c == '\'':
			i = skipQuoted(value, i, '\'')
		case c == '"':
			i = skipQuoted(value, i, '"')
		case c == '#':
			return false
		default:
			if strings.HasPrefix(value[i:], name) && (i == 0 || !identByte(value[i-1])) {
				end := i + len(name)
				if end < len(value) && value[end] == '(' {
					close := end + 1
					for close < len(value) && (value[close] == ' ' || value[close] == '\t') {
						close++
					}
					if close < len(value) && value[close] == ')' {
						return true
					}
				}
			}
			i++
		}
	}
	return false
}

// skipQuoted returns the index just after the quoted span starting at start,
// or len(s) when the quote never closes. Backslash escapes apply inside
// double quotes; YAML single quotes escape by doubling, which the alternating
// scan handles as two adjacent spans.
func skipQuoted(s string, start int, quote byte) int {
	for i := start + 1; i < len(s); i++ {
		switch s[i] {
		case '\\':
			if quote == '"' {
				i++
			}
		case quote:
			return i + 1
		}
	}
	return len(s)
}

// identPrefix returns the leading identifier of s.
func identPrefix(s string) string {
	i := 0
	for i < len(s) && identByte(s[i]) {
		i++
	}
	return s[:i]
}

// identByte reports a byte that can continue an identifier in the supported
// languages. Non-ASCII bytes count as identifier bytes so a token is not
// matched in the middle of a longer word.
func identByte(b byte) bool {
	switch {
	case b >= 'a' && b <= 'z', b >= 'A' && b <= 'Z', b >= '0' && b <= '9':
		return true
	case b == '_' || b == '$' || b >= 0x80:
		return true
	}
	return false
}
