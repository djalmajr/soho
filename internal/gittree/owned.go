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
// brief" and "- None.". One reader rule serves every bullet-item
// consumer: the lint, the settled audit (OwnedItemPathsAnchored for
// bullet items in diffreport.go), the slice-size counter and the
// dispatch scope reader all apply this anchored rule, so a path the
// lint masks cannot slip into scope through another reader. Plain
// (non-bullet) section lines keep the wide OwnedItemPaths reader in the
// audit and scope readers, as the historical cases pin.
// The lint readers below mask the ineligible spans to the non-path token
// `x` before reusing the shared token rule, so warning text still names
// the original item.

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

// OwnedItemLintTokensAnchored is the lint's token reader for one Owned
// item line, exported so the slice-size counter (internal/dispatch)
// counts exactly the paths the lint counts instead of mirroring the scan.
func OwnedItemLintTokensAnchored(line, root string) ([]string, bool) {
	return ownedLintTokensAnchored(line, root)
}

// OwnedItemPathsAnchored is OwnedItemPaths with the lint's anchored rule:
// the quoted tokens first pass anchoredOwnedQuoted, so an item that
// starts with prose or a parenthesis names no backticked path and a span
// inside parentheses never counts; the first-token fallback of
// OwnedItemPaths still names a plain path before a note. The audit's
// labeled branch and the dispatch scope reader call it for bullet items,
// so a bulleted Owned item reads the same in every reader.
func OwnedItemPathsAnchored(item string, quoted []string, root string, recordedRoots map[string]bool) []string {
	filtered := anchoredOwnedQuoted(item, quoted)
	if len(filtered) == 0 && len(quoted) > 0 {
		// Every span was masked, but a plain path before the note still
		// declares scope ("src/a.go (see `x`)"); OwnedItemPaths would
		// return nil for an empty token list instead of falling back.
		return ownedItemFirstTokenPath(item)
	}
	return OwnedItemPaths(item, filtered, root, recordedRoots)
}

// anchoredOwnedQuoted filters the backticked tokens of one Owned item to
// the spans the anchored rule admits: every span outside parentheses when
// the item starts with a path (backticked or plain), and no span when it
// starts with prose or a parenthesis. Parenthesis depth is counted over
// the item text before each span, exactly as maskAnchoredOwnedLine counts
// it over the line, so a `(` inside an earlier span masks later spans in
// every reader alike. Quoted tokens are matched to the admitted spans as
// a subsequence, so a caller that withheld a span (an assignment value in
// the dispatch scope reader) never gets it back, and a token the caller
// passed synthetically is dropped rather than widening scope. An item
// with no backticked span leaves the tokens untouched for such callers.
func anchoredOwnedQuoted(item string, quoted []string) []string {
	matches := diffTokenRE.FindAllStringSubmatchIndex(item, -1)
	if len(matches) == 0 {
		return quoted
	}
	anchored := ownedItemAnchored(item)
	var eligible []string
	for _, m := range matches {
		depth := 0
		for _, r := range item[:m[0]] {
			switch r {
			case '(':
				depth++
			case ')':
				if depth > 0 {
					depth--
				}
			}
		}
		if anchored && depth == 0 {
			eligible = append(eligible, item[m[2]:m[3]])
		}
	}
	out := make([]string, 0, len(quoted))
	j := 0
	for _, token := range quoted {
		for j < len(eligible) && eligible[j] != token {
			j++
		}
		if j >= len(eligible) {
			break
		}
		out = append(out, token)
		j++
	}
	return out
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
