package dispatch

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/djalmajr/soho/internal/gittree"
	"github.com/djalmajr/soho/internal/platform"
)

// inheritMaxBytes is the largest inherit target dispatch reads (1 MiB).
const inheritMaxBytes = 1 << 20

type inheritDirective struct {
	line   int
	target string
}

// parseInheritLine recognizes an inherit bullet: "- inherit: previous brief"
// is the previous-brief form (isAny only); any other "- inherit: <path>" is
// the path form. A backticked path runs to its closing backtick, so it may
// contain spaces; an unquoted path is the first field.
func parseInheritLine(line string) (target string, isPath, isAny bool) {
	trimmed := strings.TrimSpace(strings.TrimSuffix(line, "\r"))
	if !strings.HasPrefix(trimmed, "- inherit:") {
		return "", false, false
	}
	rest := strings.TrimSpace(strings.TrimPrefix(trimmed, "- inherit:"))
	if rest == "previous brief" {
		return "", false, true
	}
	if rest == "" {
		return "", true, true
	}
	if rest[0] == '`' {
		if end := strings.Index(rest[1:], "`"); end >= 0 {
			return rest[1 : 1+end], true, true
		}
		return strings.TrimPrefix(rest, "`"), true, true
	}
	if fields := strings.Fields(rest); len(fields) > 0 {
		return fields[0], true, true
	}
	return "", true, true
}

type ownedSpan struct{ start, end int }

func ownedContentSpans(lines []string, aliases map[string][]string) []ownedSpan {
	mask := briefFenceMask(lines)
	var spans []ownedSpan
	for i := 0; i < len(lines); i++ {
		if mask[i] {
			continue
		}
		title, ok := briefHeadingTitle(strings.TrimSuffix(lines[i], "\r"))
		if !ok || !BriefSectionTitleMatches(title, "Owned files", aliases) {
			continue
		}
		level := briefHeadingLevel(lines[i])
		end := len(lines)
		for j := i + 1; j < len(lines); j++ {
			if mask[j] {
				continue
			}
			if lvl, isHeading := lintHeadingPrefix(strings.TrimSuffix(lines[j], "\r")); isHeading && lvl <= level {
				end = j
				break
			}
		}
		spans = append(spans, ownedSpan{start: i + 1, end: end})
		i = end - 1
	}
	return spans
}

// inheritPathDirectives lists the "- inherit: <path>" bullets inside the
// Owned files sections of body, after the shared Owned label filtering, so a
// directive under a negative label or in fenced code is not one.
func inheritPathDirectives(body string, aliases map[string][]string) []inheritDirective {
	lines := strings.Split(body, "\n")
	var out []inheritDirective
	for _, span := range ownedContentSpans(lines, aliases) {
		filtered, _ := OwnedSectionLines(lines[span.start:span.end])
		for offset, line := range filtered {
			if target, isPath, _ := parseInheritLine(line); isPath {
				out = append(out, inheritDirective{line: span.start + offset, target: target})
			}
		}
	}
	return out
}

// inheritOwnedEntries returns the Owned entries of a target brief text as
// "- <entry>" bullets in their original order. A nested inherit of either
// form is dropped and reported through nested; the caller warns once.
// An HTML comment is never an entry (SOH-759): a list item whose content,
// after the bullet and after an optional positive label, is only an HTML
// comment is dropped, and so is every line inside a multi-line comment.
// The rest of a line after a close is fed back through the same parsing, so
// an entry written after "-->" is kept — on the closing line of a multi-line
// comment and after a single-line comment that closes on the line (SOH-761).
// The shared gittree reader is unchanged; the filter lives here.
func inheritOwnedEntries(text string, aliases map[string][]string) (entries []string, nested bool) {
	lines := strings.Split(text, "\n")
	for _, span := range ownedContentSpans(lines, aliases) {
		section := lines[span.start:span.end]
		filtered := gittree.OwnedSectionLinesWithMask(section, briefFenceMask(section))
		// kept is the section without comments and nested directives, one
		// line per line, so a wrapped line keeps its indentation.
		kept := make([]string, len(filtered))
		inComment := false
		for i, line := range filtered {
			original := strings.TrimSpace(strings.TrimSuffix(line, "\r"))
			rest := strings.TrimSpace(strings.TrimSuffix(line, "\r"))
			for {
				if inComment {
					idx := strings.Index(rest, "-->")
					if idx < 0 {
						break // the line stays inside the comment
					}
					inComment = false
					// SOH-761: the rest of the line after the close is fed
					// back through the same parsing, so an entry written
					// after "-->" on the closing line is kept.
					rest = strings.TrimSpace(rest[idx+3:])
					continue
				}
				if rest == "" {
					break
				}
				onlyComment := htmlCommentOnlyItem(rest)
				inComment = scanHTMLCommentState(rest, false)
				if onlyComment {
					break
				}
				// SOH-761: a single-line comment that closes on the line feeds
				// the rest of the line back through the same parsing, so an
				// entry written after "-->" is kept there too.
				if remainder, ok := singleLineCommentRemainder(rest); ok {
					rest = remainder
				}
				if _, isHeading := lintHeadingPrefix(rest); isHeading {
					break
				}
				if _, _, isAny := parseInheritLine(rest); isAny {
					nested = true
					break
				}
				kept[i] = strings.TrimSuffix(line, "\r")
				if rest != original {
					// The entry stands after a comment: it is an item.
					kept[i] = inheritEntryBullet(rest)
				}
				break
			}
		}
		items, _ := gittree.OwnedItemLines(kept, kept, make([]bool, len(kept)), false)
		for _, item := range items {
			if item != "" {
				entries = append(entries, inheritEntryBullet(strings.TrimSpace(item)))
			}
		}
	}
	return entries, nested
}

// stripListMarker removes one leading list marker — "- ", "* ", "+ " or a
// numbered "N. "/"N) " (SOH-761) — and reports the content after it. A
// decimal point is not a marker: the digit must be followed by "." or ")"
// and a space.
func stripListMarker(content string) (string, bool) {
	for _, marker := range []string{"- ", "* ", "+ "} {
		if strings.HasPrefix(content, marker) {
			return strings.TrimSpace(content[len(marker):]), true
		}
	}
	digits := 0
	for digits < len(content) && content[digits] >= '0' && content[digits] <= '9' {
		digits++
	}
	if digits > 0 && digits+1 < len(content) && (content[digits] == '.' || content[digits] == ')') && content[digits+1] == ' ' {
		return strings.TrimSpace(content[digits+2:]), true
	}
	return content, false
}

// htmlCommentOnlyItem reports whether a line's content — after an optional
// list bullet (or numbered marker, SOH-761) and an optional positive Owned
// label — is only an HTML comment (or several in a row), terminated or
// still open at the end of the line. A comment beside real content is not
// comment-only.
func htmlCommentOnlyItem(trimmed string) bool {
	content, _ := stripListMarker(trimmed)
	if _, positive, rest := ownedLabel(content); positive && rest != "" {
		content = strings.TrimSpace(rest)
	}
	found := false
	for {
		content = strings.TrimSpace(content)
		if !strings.HasPrefix(content, "<!--") {
			break
		}
		found = true
		// The close is searched from two characters in, so it may overlap
		// the opener's trailing "--": "<!-->" and "<!--->" are abrupt empty
		// comments closed on the spot (SOH-761).
		end := strings.Index(content[2:], "-->")
		if end < 0 {
			return true
		}
		content = content[2+end+3:]
	}
	return found && content == ""
}

// singleLineCommentRemainder reports the content after the leading HTML
// comment of a line's item — read like htmlCommentOnlyItem, after an
// optional list marker and an optional positive Owned label — when the
// comment closes on the line and content follows it (SOH-761): the rest of
// a line after a close is fed back through the same parsing. Several closed
// comments in a row are split off one after another. It reports false when
// the item has no leading comment, when the leading comment is still open at
// the end of the line, or when nothing follows it.
func singleLineCommentRemainder(trimmed string) (string, bool) {
	content, _ := stripListMarker(trimmed)
	if _, positive, rest := ownedLabel(content); positive && rest != "" {
		content = strings.TrimSpace(rest)
	}
	// The close is searched from two characters in, like
	// htmlCommentOnlyItem, so "<!-->" and "<!--->" close on the spot.
	found := false
	for strings.HasPrefix(content, "<!--") {
		end := strings.Index(content[2:], "-->")
		if end < 0 {
			return "", false
		}
		found = true
		content = strings.TrimSpace(content[2+end+3:])
	}
	if !found || content == "" {
		return "", false
	}
	return content, true
}

// scanHTMLCommentState folds one line into the multi-line HTML comment
// state: it reports whether the line ends inside a comment, following
// every `<!--` and `-->` token in order (a close followed by a new open
// on the same line re-enters the comment). A close may overlap the
// opener's trailing "--": "<!-->" and "<!--->" are abrupt empty comments
// closed on the spot (SOH-761).
func scanHTMLCommentState(line string, inComment bool) bool {
	rest := line
	for {
		if inComment {
			idx := strings.Index(rest, "-->")
			if idx < 0 {
				return true
			}
			rest = rest[idx+3:]
			inComment = false
		} else {
			idx := strings.Index(rest, "<!--")
			if idx < 0 {
				return false
			}
			if end := strings.Index(rest[idx+2:], "-->"); end >= 0 {
				// The close overlaps the opener or follows it directly:
				// the comment ends here, abrupt or not.
				rest = rest[idx+2+end+3:]
				inComment = false
				continue
			}
			rest = rest[idx+4:]
			inComment = true
		}
	}
}

func inheritEntryBullet(trimmed string) string {
	if content, ok := stripListMarker(trimmed); ok {
		return "- " + content
	}
	return "- " + trimmed
}

func inheritPathIsAbsolute(path string) bool {
	if filepath.IsAbs(path) {
		return true
	}
	if len(path) >= 3 && path[1] == ':' && (path[2] == '\\' || path[2] == '/') &&
		((path[0] >= 'A' && path[0] <= 'Z') || (path[0] >= 'a' && path[0] <= 'z')) {
		return true
	}
	return strings.HasPrefix(path, `\\`)
}

// readInheritTarget reads and decodes one inherit target within the dispatch
// (opened, read and closed here): an absolute path to a regular file of at
// most 1 MiB whose final component is not a symlink. problem is the full
// message naming the brief, the target and the reason, or "" on success.
func readInheritTarget(brief, target string, aliases map[string][]string) (entries []string, nested bool, problem string) {
	problemAt := func(reason string) string {
		return fmt.Sprintf("brief %s: inherit target %s: %s", brief, target, reason)
	}
	if !inheritPathIsAbsolute(target) {
		return nil, false, problemAt("path is not absolute")
	}
	info, err := os.Lstat(target)
	if err != nil {
		return nil, false, problemAt("cannot be read")
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return nil, false, problemAt("is a symlink")
	}
	if !info.Mode().IsRegular() {
		return nil, false, problemAt("is not a regular file")
	}
	if info.Size() > inheritMaxBytes {
		return nil, false, problemAt("is larger than 1 MiB")
	}
	file, err := os.Open(target)
	if err != nil {
		return nil, false, problemAt("cannot be read")
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, inheritMaxBytes+1))
	if err != nil {
		return nil, false, problemAt("cannot be read")
	}
	if len(data) > inheritMaxBytes {
		return nil, false, problemAt("is larger than 1 MiB")
	}
	entries, nested = inheritOwnedEntries(platform.DecodeText(data), aliases)
	if len(entries) == 0 {
		return nil, nested, problemAt("has no Owned files entries")
	}
	return entries, nested, ""
}

// inheritValidationProblems is the standalone lint's check of every inherit
// path directive in body: the target exists, is a regular file under the
// limit and has Owned entries. It does not expand anything.
func inheritValidationProblems(brief, body string, aliases map[string][]string) []string {
	var problems []string
	for _, directive := range inheritPathDirectives(body, aliases) {
		if _, _, problem := readInheritTarget(brief, directive.target, aliases); problem != "" {
			problems = append(problems, problem)
		}
	}
	return problems
}

// ExpandInheritOwned replaces every "- inherit: <path>" line inside the
// Owned files sections of body by the target brief's Owned entries as
// bullets, in place. A nested inherit in a target is dropped with a warning;
// a target that cannot be read or has no entries drops the directive line
// and its problem joins failures (and warnings). "- inherit: previous brief"
// is untouched.
func ExpandInheritOwned(brief, body string, aliases map[string][]string) (string, []string, []string) {
	directives := inheritPathDirectives(body, aliases)
	if len(directives) == 0 {
		return body, nil, nil
	}
	replacements := map[int][]string{}
	var warnings, failures []string
	for _, directive := range directives {
		entries, nested, problem := readInheritTarget(brief, directive.target, aliases)
		if nested {
			warnings = append(warnings, fmt.Sprintf("brief %s: inherit target %s itself inherits; that line was not followed", brief, directive.target))
		}
		if problem != "" {
			failures = append(failures, problem)
			warnings = append(warnings, problem)
			replacements[directive.line] = nil
			continue
		}
		replacements[directive.line] = entries
	}
	lines := strings.Split(body, "\n")
	var out []string
	for i, line := range lines {
		if replacement, ok := replacements[i]; ok {
			out = append(out, replacement...)
			continue
		}
		out = append(out, line)
	}
	return strings.Join(out, "\n"), warnings, failures
}

// adjustSliceFactsForInherit makes an unexpanded inherit directive count as
// exactly one path in the standalone slice-size measurement.
func adjustSliceFactsForInherit(body string, aliases map[string][]string, tree string, facts sliceSizeFacts) sliceSizeFacts {
	directives := inheritPathDirectives(body, aliases)
	if len(directives) == 0 {
		return facts
	}
	lines := strings.Split(body, "\n")
	paths := sliceOwnedPaths(ownedBriefSectionLines(body, aliases), tree)
	for _, directive := range directives {
		tokens := sliceOwnedItemTokens(lines[directive.line], tree)
		switch {
		case len(tokens) == 0:
			paths = append(paths, directive.target)
		case len(tokens) > 1:
			// The directive counts once however many tokens its line named.
			var trimmed []string
			removed := 0
			for _, p := range paths {
				if removed < len(tokens)-1 && containsString(tokens, p) {
					removed++
					continue
				}
				trimmed = append(trimmed, p)
			}
			paths = trimmed
		}
	}
	facts.Paths = len(paths)
	facts.Dirs = sliceOwnedDirs(paths)
	return facts
}
