package gittree

import (
	"fmt"
	"io/fs"
	"os"
	"path"
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/jsonjs"
	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/text"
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
	// The note owns nothing: its spans go with it, and a head without a span
	// is read as the plain item it is.
	item, noted := ownedCutNote(item)
	if noted && !diffTokenRE.MatchString(item) {
		return OwnedPlainPaths(item)
	}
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

// OwnedPathCovers is the settled audit's matcher: it reports whether one
// Owned pattern covers a tree-relative, slash-separated file.
func OwnedPathCovers(pattern, file string) bool {
	return diffOwnedMatch(pattern, file)
}

// OwnedSectionPaths reads the lines of one Owned files section with the
// settled audit's item reader and returns its path patterns. The `inherit`
// and `new tests` items are not paths and are left out.
func OwnedSectionPaths(lines []string, tree string) []string {
	out := []string{}
	items, _ := ownedItemLines(lines)
	for _, line := range items {
		if strings.TrimSpace(line) == "- inherit: previous brief" {
			continue
		}
		for _, p := range diffSectionLinePaths(line, tree, nil, platform.Current(), true) {
			if p != diffOwnedNewTests {
				out = append(out, p)
			}
		}
	}
	return out
}

// The rules of the Owned files section (SOH-961, SOH-924), for every reader:
//
//  1. Only list items own files. An indented line right under an item is part
//     of that item; any other line is prose. A section without a list still
//     counts a line that is one path or glob and nothing else (OwnedItemLines).
//  2. The text after an em dash is a note, and a note owns nothing
//     (ownedCutNote).
//
// An item should hold one path or glob. The readers still count every path
// they find before the note; the functions below name such an item to the
// author (OwnedItemFinding) and show the worker what was read (OwnedReading).

// OwnedHeadings are the built-in headings of the Owned files section. Each one
// must end the title or stand before a character that is no letter and no
// digit: "Owned files (backend)" is the section, "Owned by another worker" is
// not.
var OwnedHeadings = []string{"Owned files", "Owned", "Arquivos"}

// OwnedHeadingMatches reports whether a title opens an Owned files section:
// a built-in heading, or one that starts with a configured heading.
func OwnedHeadingMatches(title string, configured []string) bool {
	return HeadingHasPrefix(title, OwnedHeadings, true) || HeadingHasPrefix(title, configured, false)
}

// OwnedUnreadHeading returns the first heading of a brief that starts with
// "Owned files" but goes on in words, so no reader takes it for the section.
func OwnedUnreadHeading(brief string, configured []string) string {
	lines := diffMarkdown(brief)
	from, to := diffBriefBounds(lines)
	for _, line := range lines[from:to] {
		title, level := diffHeading(line)
		if level >= 1 && level <= 3 && HeadingHasPrefix(title, OwnedHeadings[:1], false) && !OwnedHeadingMatches(title, configured) {
			return ownedShow(strings.TrimSpace(strings.TrimLeft(strings.TrimSpace(line), "#")), ownedShownItem)
		}
	}
	return ""
}

// HeadingHasPrefix compares a heading title with prefixes, without case and
// marks. With strict, the prefix must be a whole word.
func HeadingHasPrefix(title string, prefixes []string, strict bool) bool {
	fold := func(s string) string { return text.JSLower(text.StripMarksNFD(s)) }
	title = fold(title)
	for _, prefix := range prefixes {
		prefix = fold(prefix)
		rest, ok := strings.CutPrefix(title, prefix)
		if prefix == "" || !ok {
			continue
		}
		rest = strings.TrimLeftFunc(rest, func(r rune) bool { return unicode.IsSpace(r) || r == '\ufeff' })
		if r, _ := utf8.DecodeRuneInString(rest); !strict || rest == "" || !unicode.IsLetter(r) && !unicode.IsNumber(r) {
			return true
		}
	}
	return false
}

// OwnedHeadingAliases returns the headings that a brief_lint_aliases value
// (Section=Heading|Heading, …) gives to the Owned files section.
func OwnedHeadingAliases(value string) []string {
	var out []string
	for _, item := range strings.Split(value, ",") {
		list, ok := strings.CutPrefix(item, "Owned files=")
		if !ok {
			continue
		}
		var headings []string
		for _, heading := range strings.Split(list, "|") {
			if heading = strings.TrimLeft(heading, " "); heading != "" {
				headings = append(headings, heading)
			}
		}
		if len(headings) > 0 {
			out = headings
		}
	}
	return out
}

func configuredOwnedHeadings(env platform.Env) []string {
	if env == nil {
		env = platform.EnvFromOS()
	}
	ctx := core.LoadConfig(env, "")
	return OwnedHeadingAliases(core.Cfg(&ctx, "brief_lint_aliases", "", env))
}

// OwnedLines returns the items of the Owned files sections of a brief, one
// line each, and whether there is such a section. headings are the configured
// ones.
func OwnedLines(brief string, headings []string) ([]string, bool) {
	sections := diffSectionBodies(brief, "owned files", headings)
	out := []string{}
	for _, lines := range sections {
		items, _ := ownedItemLines(lines)
		out = append(out, items...)
	}
	return out, len(sections) > 0
}

func ownedItemLines(lines []string) (items, loose []string) {
	mask := diffFenceMask(lines)
	return OwnedItemLines(lines, OwnedSectionLinesWithMask(lines, mask), mask)
}

// OwnedItemLines reduces the lines of one Owned files section to its list
// items and keeps the positions: every other line comes back empty. lines are
// the section as written, labeled the same lines after
// OwnedSectionLinesWithMask. A wrapped line joins its item. A plain line that
// is one path, `new tests` or an empty scope becomes an item when the section
// has no list; with a list it owns nothing. loose holds the plain lines that
// name paths and nothing else, whether they count or not, for the lint.
func OwnedItemLines(lines, labeled []string, fenced []bool) (items, loose []string) {
	list := false
	for i, line := range lines {
		list = list || !fenced[i] && diffBulletRE.MatchString(line)
	}
	items = make([]string, len(lines))
	open := -1 // the item that an indented line continues
	for i, line := range labeled {
		content := strings.TrimSpace(line)
		_, heading := diffHeading(line)
		switch {
		case fenced[i] || content == "" || heading != 0:
			open = -1
		case diffBulletRE.MatchString(line):
			items[i], open = strings.TrimRight(line, " \t\r"), i
			if item := strings.TrimSpace(diffBulletRE.ReplaceAllString(line, "")); strings.HasPrefix(item, "inherit:") || diffNewTestsItemRE.MatchString(item) {
				open = -1 // a directive is one line
			}
		case open >= 0 && (lines[i][0] == ' ' || lines[i][0] == '\t'):
			items[open] += " " + content
		default:
			open = -1
			if i > 0 && ownedAssignmentRE.MatchString(lines[i-1]) {
				continue // the value of "B =" on the line before
			}
			one := ownedPathLine(content)
			if one || len(ownedLoosePaths(content)) > 0 {
				loose = append(loose, content)
			}
			if one && !list {
				items[i] = "- " + content
			}
		}
	}
	return items, loose
}

// ownedAssignmentRE matches a line that ends in "B =": the path on the next
// line is the value of a definition.
var ownedAssignmentRE = regexp.MustCompile(`(?:^|[^\p{L}\p{N}_])[A-Za-z_][A-Za-z0-9_]*[ \t]*=[ \t\r]*$`)

// ownedPathLine reports whether a line outside a list is one path or glob, with
// an optional note, and no prose; `new tests` and an empty scope count too.
func ownedPathLine(line string) bool {
	if diffNewTestsItemRE.MatchString(line) || diffOwnedDeclaresNoFiles(line) {
		return true
	}
	head, _ := ownedCutNote(line)
	read, _ := OwnedItemLintTokensAnchored("- "+line, "")
	return len(read) == 1 && ownedHeadIsOnePath(head, "")
}

// ownedLoosePaths lists the paths of a line that holds paths and separators
// and nothing else: a comma list, a table row, a line that starts with "•".
// One word of prose and the line is a sentence: nil.
func ownedLoosePaths(line string) []string {
	head, _ := ownedCutNote(line)
	var out []string
	plain := func(part string) bool {
		for _, word := range strings.Fields(strings.ReplaceAll(part, "|", " ")) {
			switch word = strings.Trim(word, ".,;:•-–"); word {
			case "", "and", "e", "&", "+":
				continue
			}
			for _, piece := range ownedCommaPaths(word, "") {
				if !ownedPlainTokenIsPath(piece) {
					return false
				}
				out = append(out, piece)
			}
		}
		return true
	}
	last := 0
	for _, m := range diffTokenRE.FindAllStringSubmatchIndex(head, -1) {
		if token := head[m[2]:m[3]]; !plain(head[last:m[0]]) || !ownedTokenIsPath(token) {
			return nil
		} else {
			out = append(out, token)
		}
		last = m[1]
	}
	if !plain(head[last:]) {
		return nil
	}
	return out
}

// OwnedLooseLineFindings names the lines of the Owned files section that hold
// a path but are not list items. In a section without a list they count and
// the lint asks for a list; beside a list they own nothing.
func OwnedLooseLineFindings(brief string, headings []string) []string {
	var out []string
	for _, lines := range diffSectionBodies(brief, "owned files", headings) {
		_, loose := ownedItemLines(lines)
		var paths []string
		for _, line := range loose {
			read := ownedLoosePaths(line)
			if ownedPathLine(line) {
				read, _ = OwnedItemLintTokensAnchored("- "+line, "")
			}
			paths = append(paths, read...)
		}
		if len(paths) == 0 {
			continue
		}
		why := "only list items own files, so these lines own nothing"
		if !slices.ContainsFunc(lines, diffBulletRE.MatchString) {
			why = "the section has no list; soho reads only a line that is one path and nothing else"
		}
		out = append(out, why+"; write each path as a list item: "+ownedShowList(paths, " ", func(p string) string { return "'" + text.QuoteControls(ownedPasteLine(p, "")) + "'" }))
	}
	return out
}

// ownedNoteStart is the byte offset of the em dash that opens the note of an
// item, or -1: an em dash outside backticks, after a space or a closed span.
func ownedNoteStart(item string) int {
	spans := diffTokenRE.FindAllStringIndex(item, -1)
	for i, r := range item {
		if r != '—' || i == 0 || !strings.ContainsRune(" \t`", rune(item[i-1])) {
			continue
		}
		quoted := false
		for _, span := range spans {
			quoted = quoted || i > span[0] && i < span[1]
		}
		if !quoted {
			return i
		}
	}
	return -1
}

// ownedForeignLabel reports whether an item opens with words and a colon that
// are no label of the section ("Everything else is forbidden: `x.go`"). The
// readers skip such words and count the path, so the item is not a path alone.
func ownedForeignLabel(line string) bool {
	item := strings.TrimSpace(diffBulletRE.ReplaceAllString(line, ""))
	label := strings.ToLower(strings.Trim(diffOwnedItemLabelRE.FindString(item), " \t*_:"))
	_, positive := OwnedItemLabel(item)
	return label != "" && !positive && label != "new" && label != "novo"
}

// ownedCutNote returns the item without its note.
func ownedCutNote(item string) (string, bool) {
	at := ownedNoteStart(item)
	if at < 0 {
		return item, false
	}
	return strings.TrimSpace(item[:at]), true
}

// ownedItemParts strips the list marker and a label from a line and splits
// the item into the text before the note and the note.
func ownedItemParts(line string) (head, note string) {
	item := strings.TrimSpace(diffBulletRE.ReplaceAllString(line, ""))
	item = strings.TrimSpace(diffOwnedItemLabelRE.ReplaceAllString(item, ""))
	if at := ownedNoteStart(item); at >= 0 {
		return strings.TrimSpace(item[:at]), strings.TrimSpace(item[at+len("—"):])
	}
	return item, ""
}

// ownedNewFileRE matches the one remark that needs no em dash: it says that
// the file is new and cannot be read as a limit.
var ownedNewFileRE = regexp.MustCompile(`(?i)[ \t]+\((?:new|new file|novo)\)[.,;: \t]*$`)

// ownedHeadIsOnePath reports whether the text before the note is a single
// backticked span or a single plain word that is not a comma list or a link.
func ownedHeadIsOnePath(head, root string) bool {
	head = strings.TrimRight(ownedNewFileRE.ReplaceAllString(head, ""), ".,;: \t")
	if ownedUndecorated(head) != head {
		return false
	}
	if span := diffTokenRE.FindString(head); span != "" {
		return span == head
	}
	return len(strings.Fields(head)) == 1 && len(ownedCommaPaths(head, root)) == 1
}

// ownedCommaPaths splits a plain word such as "a.go,b.go" at the commas that
// no bracket or brace holds. The word stays whole when a piece is no path or
// when the tree has a file of exactly that name.
func ownedCommaPaths(word, root string) []string {
	var pieces []string
	depth, start := 0, 0
	for i, r := range word {
		switch r {
		case '{', '[', '(':
			depth++
		case '}', ']', ')':
			depth--
		case ',':
			if depth == 0 {
				pieces = append(pieces, word[start:i])
				start = i + 1
			}
		}
	}
	pieces = append(pieces, word[start:])
	var out []string
	for _, piece := range pieces {
		if piece == "" {
			continue
		}
		if !ownedPlainTokenIsPath(piece) {
			return []string{word}
		}
		out = append(out, piece)
	}
	if len(out) < 2 || ownedTreeEntry(root, word) != nil {
		return []string{word}
	}
	return out
}

// ownedTreeEntry stats an entry of the tree without leaving it: nil when the
// root is unknown or the entry is missing or outside.
func ownedTreeEntry(root, entry string) os.FileInfo {
	if root == "" {
		return nil
	}
	rel := TreeRelative(entry, root, platform.Current())
	if rel == "" {
		return nil
	}
	r, err := os.OpenRoot(root)
	if err != nil {
		return nil
	}
	defer r.Close()
	info, err := r.Stat(rel)
	if err != nil {
		return nil
	}
	return info
}

// ownedHeadPaths lists the paths the author wrote before the note, in order:
// backticked spans and plain words, a comma list split, and nothing inside a
// parenthesized aside. A bare name after the first path is resolved against
// that path's folder when the file exists there; resolved holds those names.
func ownedHeadPaths(head, root string) (paths, resolved []string) {
	folder := ""
	add := func(token string, shaped bool) {
		bare := !strings.ContainsAny(token, `/\*?[]`)
		if len(paths) > 0 && bare && folder != "" {
			if info := ownedTreeEntry(root, folder+token); info != nil && !info.IsDir() {
				paths = append(paths, folder+token)
				resolved = append(resolved, token)
				return
			}
		}
		if !shaped {
			return
		}
		if len(paths) == 0 {
			separators := "/"
			if platform.Current() == "win32" {
				separators = `/\`
			}
			folder = token[:strings.LastIndexAny(token, separators)+1]
			if info := ownedTreeEntry(root, token); info != nil && info.IsDir() && !OwnedEntryIsFolder(token, platform.Current()) {
				folder = token + "/"
			}
		}
		paths = append(paths, token)
	}
	depth := 0
	plain := func(text string) {
		for _, word := range strings.Fields(text) {
			trimmed := strings.TrimRight(word, ".,;:")
			aside := strings.HasPrefix(word, "(") && (strings.Count(word, "(") != strings.Count(word, ")") || strings.HasSuffix(trimmed, ")"))
			if depth > 0 || aside {
				depth = max(0, depth+strings.Count(word, "(")-strings.Count(word, ")"))
				continue
			}
			for _, piece := range ownedCommaPaths(trimmed, root) {
				token := diffOwnedPlainToken(piece)
				if token != "" {
					add(token, ownedPlainTokenIsPath(token))
				}
			}
		}
	}
	last := 0
	for _, m := range diffTokenRE.FindAllStringSubmatchIndex(head, -1) {
		plain(head[last:m[0]])
		if depth == 0 {
			token := head[m[2]:m[3]]
			add(token, ownedTokenIsPath(token) || ownedRootEntryExists(root, nil, token))
		}
		last = m[1]
	}
	plain(head[last:])
	return paths, resolved
}

const (
	ownedShownItem  = 80  // runes of the quoted item
	ownedShownPath  = 300 // runes of one path
	ownedShownPaths = 20  // paths of one message
)

// ownedShow bounds a piece of the brief and escapes its control characters.
func ownedShow(value string, limit int) string {
	cut := diffOwnedCut(value, limit)
	if cut != value {
		cut += "…"
	}
	return text.QuoteControls(cut)
}

var (
	ownedLinkRE     = regexp.MustCompile(`\[[^\[\]]*\]\(([^()\s]+)\)`)
	ownedBoldRE     = regexp.MustCompile(`(^|\s)\*\*([^*\s]+)\*\*([\s.,;:]|$)`)
	ownedHyphenRE   = regexp.MustCompile(`[ \t][-–][ \t]`)
	ownedCheckboxRE = regexp.MustCompile(`^\[[ xX]\][ \t]+`)
)

// ownedUndecorated removes the Markdown around the paths of an item: a
// checkbox, a link (its target stays), a bold pair around a plain word and
// marks that touch a backticked span.
func ownedUndecorated(head string) string {
	head = ownedCheckboxRE.ReplaceAllString(head, "")
	head = ownedLinkRE.ReplaceAllString(head, "`$1`")
	head = ownedBoldRE.ReplaceAllString(head, "$1$2$3")
	var out strings.Builder
	last := 0
	for _, span := range append(diffTokenRE.FindAllStringIndex(head, -1), []int{len(head), len(head)}) {
		between := head[last:span[0]]
		if last > 0 {
			between = strings.TrimLeft(between, "*_")
		}
		if span[0] < len(head) {
			between = strings.TrimRight(between, "*_")
		}
		out.WriteString(between + head[span[0]:span[1]])
		last = span[1]
	}
	return strings.TrimSpace(out.String())
}

// ownedPasteLine writes one path as an Owned item: the path in backticks, the
// note without any, so the line reads as this path alone. A long note ends
// after a whole word.
func ownedPasteLine(p, note string) string {
	line := "- `" + p + "`"
	note = strings.Join(strings.Fields(strings.ReplaceAll(note, "`", "")), " ")
	if cut := diffOwnedCut(note, ownedShownItem); cut != note {
		note = ""
		if end := strings.LastIndexByte(cut, ' '); end > 0 {
			note = cut[:end] + " …"
		}
	}
	if note != "" {
		line += " — " + note
	}
	return line
}

// ownedOffer returns the lines for the message when pasting them owns exactly
// want, or "". It reads them with the shared reader, as they would be printed.
func ownedOffer(paths []string, note, root string, want []string) string {
	if len(paths) > ownedShownPaths {
		return ""
	}
	var shown []string
	got := map[string]bool{}
	for _, p := range paths {
		line := text.QuoteControls(ownedPasteLine(p, note))
		read, _ := OwnedItemLintTokensAnchored(line, root)
		if finding := !ownedHeadIsOnePath("`"+p+"`", root); finding || len(read) != 1 {
			return ""
		}
		got[read[0]] = true
		shown = append(shown, "'"+line+"'")
	}
	for _, p := range want {
		if !got[p] {
			return ""
		}
		delete(got, p)
	}
	if len(got) != 0 {
		return ""
	}
	return strings.Join(shown, " ")
}

func ownedShowList(values []string, separator string, show func(string) string) string {
	var out []string
	for i, value := range values {
		if i == ownedShownPaths {
			out = append(out, fmt.Sprintf("… and %d more", len(values)-i))
			break
		}
		out = append(out, show(value))
	}
	return strings.Join(out, separator)
}

// OwnedItemFinding judges one line of an Owned files section and returns the
// message for an item that is not one path or glob with an optional note
// after an em dash, or "". It never changes what the readers count: the
// message says what they read and, when pasting them keeps that scope, which
// lines to write. resolved lists the bare names it found in the folder of the
// item's first path. An item that names no path has its own message
// (OwnedItemLintMessagesAnchored).
func OwnedItemFinding(line, root string) (message string, resolved []string) {
	read, skip := OwnedItemLintTokensAnchored(line, root)
	if skip || len(read) == 0 {
		return "", nil
	}
	head, note := ownedItemParts(line)
	if ownedHeadIsOnePath(head, root) && !ownedForeignLabel(line) {
		return "", nil
	}
	item := ownedShow(strings.TrimSpace(diffBulletRE.ReplaceAllString(line, "")), ownedShownItem)
	reads := ownedShowList(read, ", ", func(p string) string {
		shown := ownedShow(p, ownedShownPath)
		if ownedIsFolder(p, root) {
			shown += " (the whole folder)"
		}
		return shown
	})
	if !strings.Contains(head, "`") && ownedTreeEntry(root, head) != nil {
		return ownedMessage(item, "is one path with a space or a comma, but soho reads: "+reads, "put it in backticks", ownedOffer([]string{head}, note, root, []string{head})), nil
	}
	// The decoration is no part of a path. When the reader took it for one,
	// the message says so and the offer keeps the path inside it.
	clean := ownedUndecorated(head)
	want := read
	if clean != head {
		if want, _ = OwnedItemLintTokensAnchored("- "+clean, root); strings.Join(want, "\x00") != strings.Join(read, "\x00") {
			reads += ", with the Markdown around the path"
		}
	}
	paths, resolved := ownedHeadPaths(clean, root)
	if len(paths) > 1 {
		// The message explains two differences: a name found in the folder
		// of the first path, and a comma list that was read as one path.
		var listed []string
		for _, p := range want {
			switch pieces := ownedCommaPaths(p, root); {
			case slices.Contains(resolved, p):
			case len(pieces) > 1:
				for _, piece := range pieces {
					if !slices.Contains(resolved, piece) {
						listed = append(listed, piece)
					}
				}
			default:
				listed = append(listed, p)
			}
		}
		for _, p := range paths {
			if at := strings.LastIndexAny(p, `/\`); at >= 0 && slices.Contains(resolved, p[at+1:]) && !slices.Contains(listed, p) {
				listed = append(listed, p)
			}
		}
		if offer := ownedOffer(paths, "", root, listed); offer != "" {
			if ownedHyphenRE.MatchString(clean) {
				reads += "; a hyphen opens no note, an em dash does"
			}
			return ownedMessage(item, "names more than one path; soho reads: "+reads, "write one line per path", offer), resolved
		}
		resolved = nil
	}
	state := "is not one path alone; soho reads: " + reads + "; the other words do not limit it"
	if len(want) != 1 || len(paths) == 0 || paths[0] != want[0] {
		return ownedMessage(item, state, "write one path per item and a note after an em dash", ""), resolved
	}
	p := want[0]
	rest := strings.TrimSpace(strings.TrimLeft(strings.Replace(strings.Replace(clean, "`"+p+"`", "", 1), p, "", 1), " \t.,;:"))
	switch strings.ToLower(rest) {
	case "(test files)", "(tests)":
		if ownedIsFolder(p, root) {
			globs := ownedTestGlobs(p, root)
			if offer := ownedOffer(globs, "", root, globs); offer != "" {
				state += "; for the tests only, write " + offer
			}
		}
	}
	rest = strings.TrimSpace(strings.TrimLeft(rest, "-– \t"))
	if inner := strings.TrimSuffix(strings.TrimPrefix(rest, "("), ")"); len(inner) == len(rest)-2 && !strings.ContainsAny(inner, "()") {
		rest = inner
	}
	if note != "" {
		rest = strings.TrimPrefix(rest+"; "+note, "; ")
	}
	return ownedMessage(item, state, "a note goes after an em dash", ownedOffer([]string{p}, rest, root, want)), resolved
}

func ownedMessage(item, state, advice, offer string) string {
	message := fmt.Sprintf("'%s' %s; %s", item, state, advice)
	if offer != "" {
		message += ": " + offer
	}
	return message
}

func ownedIsFolder(p, root string) bool {
	if OwnedEntryIsFolder(p, platform.Current()) {
		return true
	}
	info := ownedTreeEntry(root, p)
	return info != nil && info.IsDir()
}

// ownedTestGlobs suggests the globs for the test files of a folder: one per
// test-name pattern the folder holds, recursive when a match is in a
// subfolder, or a generic one when none is found. The walk is bounded.
func ownedTestGlobs(folder, root string) []string {
	const maxEntries, maxGlobs = 5000, 3
	base := strings.TrimRight(folder, `/`)
	if platform.Current() == "win32" {
		base = strings.TrimRight(folder, `/\`)
	}
	generic := []string{base + "/*test*"}
	rel := TreeRelative(folder, root, platform.Current())
	if rel == "" || root == "" {
		return generic
	}
	r, err := os.OpenRoot(root)
	if err != nil {
		return generic
	}
	defer r.Close()
	nested := map[string]bool{}
	var order []string
	entries := 0
	_ = fs.WalkDir(r.FS(), rel, func(name string, entry fs.DirEntry, err error) error {
		entries++
		if err != nil || entries > maxEntries {
			return fs.SkipAll
		}
		if entry.IsDir() {
			if name != rel && (entry.Name() == ".git" || entry.Name() == "node_modules") {
				return fs.SkipDir
			}
			return nil
		}
		pattern := ownedTestPattern(entry.Name())
		if pattern == "" {
			return nil
		}
		if _, seen := nested[pattern]; !seen {
			order = append(order, pattern)
		}
		nested[pattern] = nested[pattern] || path.Dir(name) != rel
		return nil
	})
	var out []string
	for _, pattern := range order {
		if len(out) == maxGlobs {
			break
		}
		if nested[pattern] {
			pattern = "**/" + pattern
		}
		out = append(out, base+"/"+pattern)
	}
	if len(out) == 0 {
		return generic
	}
	return out
}

// ownedTestPattern is the glob of a test file's name in its language, or "".
func ownedTestPattern(name string) string {
	if !diffNewTestFile(name) {
		return ""
	}
	ext := path.Ext(name)
	stem := strings.TrimSuffix(name, ext)
	switch {
	case strings.HasSuffix(stem, "_test"):
		return "*_test" + ext
	case ext == ".py" && strings.HasPrefix(stem, "test_"):
		return "test_*.py"
	case strings.HasSuffix(stem, ".test"):
		return "*.test" + ext
	case strings.HasSuffix(stem, ".spec"):
		return "*.spec" + ext
	}
	return ""
}

// OwnedReading returns the list soho works with when an Owned files section
// needs one to be shown: an item is not one path with an optional note, an
// item names no path, or the section inherits.
// needed is false when every item already says exactly what is read. The list
// is the settled audit's own: previous is the inherited scope dispatch
// records, and a bare name resolves to its only tracked file at HEAD.
// headings are the configured headings of the section.
func OwnedReading(body, tree string, headings, previous []string, env platform.Env) (paths []string, needed bool) {
	lines, _ := OwnedLines("# Brief\n\n"+body, headings)
	for _, line := range lines {
		if strings.TrimSpace(line) == "- inherit: previous brief" {
			needed = true
			continue
		}
		if _, skip := OwnedItemLintTokensAnchored(line, tree); skip {
			continue // no item, new tests, or an explicit empty scope
		}
		head, _ := ownedItemParts(line)
		needed = needed || !ownedHeadIsOnePath(head, tree) || ownedForeignLabel(line) || len(diffSectionLinePaths(line, tree, nil, platform.Current(), true)) != 1
	}
	if !needed {
		return nil, false
	}
	inherits := false
	for _, line := range lines {
		if strings.TrimSpace(line) == "- inherit: previous brief" {
			inherits = true
			continue
		}
		paths = append(paths, diffSectionLinePaths(line, tree, nil, platform.Current(), true)...)
	}
	if inherits {
		paths = append(paths, previous...)
	}
	for _, p := range paths {
		if IsBareOwnedName(p) {
			head, _ := gitOutput(env, tree, "rev-parse", "HEAD")
			seams := auditOwnedSeams(env)
			paths = seams.resolveBareOwnedAtHead(jsonjs.O("git_tree", tree, "git_head", strings.TrimSpace(head)), paths)
			break
		}
	}
	seen := map[string]bool{}
	out := []string{}
	for _, p := range paths {
		if !seen[p] {
			seen[p] = true
			out = append(out, p)
		}
	}
	return out, len(out) > 0
}

const (
	ownedReadingContract = "# Report contract"
	ownedReadingTitle    = "Owned files as soho reads them:"
	ownedReadingNewTests = "new tests"
)

// AddOwnedReading puts the list right after the brief, as the first block
// under the prompt's own report contract heading: no reader of the brief's
// sections goes past that heading, so the block never becomes brief text.
func AddOwnedReading(prompt string, paths []string) string {
	heading := "\n" + ownedReadingContract + "\n\n"
	at := strings.LastIndex(prompt, heading)
	if at < 0 || len(paths) == 0 {
		return prompt
	}
	at += len(heading)
	var block strings.Builder
	block.WriteString(ownedReadingTitle + "\n\n```text\n")
	for _, p := range paths {
		if p == diffOwnedNewTests {
			p = ownedReadingNewTests
		}
		block.WriteString(text.QuoteControls(p) + "\n")
	}
	block.WriteString("```\n\n")
	return prompt[:at] + block.String() + prompt[at:]
}

// OwnedReadingFromPrompt reads the list AddOwnedReading recorded in a
// composed prompt. Only the block that opens the last report contract counts,
// so a brief that quotes one declares nothing. `new tests` is left out, as in
// OwnedSectionPaths.
func OwnedReadingFromPrompt(prompt string) ([]string, bool) {
	prompt = strings.ReplaceAll(prompt, "\r\n", "\n")
	heading := "\n" + ownedReadingContract + "\n\n"
	at := strings.LastIndex(prompt, heading)
	if at < 0 {
		return nil, false
	}
	block, ok := strings.CutPrefix(prompt[at+len(heading):], ownedReadingTitle+"\n\n```text\n")
	if !ok {
		return nil, false
	}
	block, _, ok = strings.Cut(block, "\n```\n")
	if !ok {
		return nil, false
	}
	out := []string{}
	for _, p := range strings.Split(block, "\n") {
		if p != ownedReadingNewTests {
			out = append(out, p)
		}
	}
	return out, true
}
