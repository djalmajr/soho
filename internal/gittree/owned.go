package gittree

import (
	"fmt"
	"strings"
)

// SOH-593: the brief lint's anchored Owned item reader. A backticked name
// counts as a path item only when the item is anchored at its start: the
// item starts with a backticked path, or with a bare or glob path token.
// Backticked names inside a parenthesized note, or after prose that opens
// the item ("(só os campos novos do `dispatch.json`)"), are not path
// items. Every form the lint accepts today at the start of an item stays
// accepted: a backticked path, a bare path, a glob, "- inherit: previous
// brief" and "- None.". The settled audit reader (OwnedItemPaths in
// diffreport.go) keeps the wider historical rule; the lint applies this
// anchored rule through the three readers below, which mask the
// ineligible spans to the non-path token `x` and reuse the shared token
// rule, so warning text still names the original item.

// maskAnchoredOwnedLine returns line with every ineligible backticked
// span replaced by `x`: spans inside parentheses, and — when the item is
// not anchored by a path at its start — every span.
func maskAnchoredOwnedLine(line string) string {
	anchored := ownedItemAnchored(line)
	matches := diffTokenRE.FindAllStringSubmatchIndex(line, -1)
	if len(matches) == 0 {
		return line
	}
	var out strings.Builder
	last := 0
	for _, m := range matches {
		depth := 0
		for _, r := range line[:m[0]] {
			switch r {
			case '(':
				depth++
			case ')':
				if depth > 0 {
					depth--
				}
			}
		}
		out.WriteString(line[last:m[0]])
		if depth > 0 || !anchored {
			out.WriteString("`x`")
		} else {
			out.WriteString(line[m[0]:m[1]])
		}
		last = m[1]
	}
	out.WriteString(line[last:])
	return out.String()
}

// ownedItemAnchored reports whether the item (after its list marker and
// an optional positive section label) starts with a backticked span or a
// plain path-shaped token such as a bare path or a glob.
func ownedItemAnchored(line string) bool {
	item := strings.TrimSpace(diffBulletRE.ReplaceAllString(line, ""))
	item = strings.TrimSpace(diffOwnedItemLabelRE.ReplaceAllString(item, ""))
	if item == "" {
		return false
	}
	if strings.HasPrefix(item, "`") {
		return true
	}
	first := item
	if fields := strings.Fields(item); len(fields) > 0 {
		first = fields[0]
	}
	return ownedPlainTokenIsPath(first)
}

func ownedLintTokensAnchored(line, root string) ([]string, bool) {
	return ownedItemLintTokens(maskAnchoredOwnedLine(line), root)
}

// OwnedItemLintMessagesAnchored is OwnedItemLintMessages with the
// anchored item rule: a line whose only backticked names sit in a
// parenthesized note or after prose names no path.
func OwnedItemLintMessagesAnchored(lines []string, root string) []string {
	var out []string
	for _, line := range lines {
		tokens, skip := ownedLintTokensAnchored(line, root)
		if skip {
			continue
		}
		if len(tokens) == 0 {
			item := strings.TrimSpace(diffBulletRE.ReplaceAllString(line, ""))
			out = append(out, fmt.Sprintf("'%s' names no path", diffOwnedCut(item, 60)))
		}
	}
	return out
}

// OwnedBareNamesAnchored is OwnedBareNames with the anchored item rule.
func OwnedBareNamesAnchored(lines []string, root string) []string {
	var out []string
	seen := map[string]bool{}
	for _, line := range lines {
		tokens, skip := ownedLintTokensAnchored(line, root)
		if skip {
			continue
		}
		for _, token := range tokens {
			if token == "" || strings.ContainsAny(token, `/\\*?[]`) || seen[token] {
				continue
			}
			seen[token] = true
			out = append(out, token)
		}
	}
	return out
}

// OwnedSectionDeclaresScopeAnchored is OwnedSectionDeclaresScope with
// the anchored item rule: a parenthesized backticked name alone declares
// no scope.
func OwnedSectionDeclaresScopeAnchored(lines []string, root string) bool {
	for _, line := range lines {
		item := strings.TrimSpace(diffBulletRE.ReplaceAllString(line, ""))
		if item == "" {
			continue
		}
		if diffOwnedDeclaresNoFiles(item) || diffNewTestsItemRE.MatchString(item) || strings.TrimSpace(line) == "- inherit: previous brief" {
			return true
		}
		// Mirror OwnedSectionDeclaresScope: a plain (unbulleted) line
		// still declares scope through its plain path tokens.
		masked := maskAnchoredOwnedLine(line)
		maskedItem := strings.TrimSpace(diffBulletRE.ReplaceAllString(masked, ""))
		if matches := diffTokenRE.FindAllStringSubmatch(masked, -1); len(matches) > 0 {
			tokens := make([]string, 0, len(matches))
			for _, m := range matches {
				tokens = append(tokens, m[1])
			}
			if len(OwnedItemPaths(maskedItem, tokens, root, nil)) > 0 {
				return true
			}
			continue
		}
		if len(OwnedPlainPaths(maskedItem)) > 0 {
			return true
		}
	}
	return false
}
