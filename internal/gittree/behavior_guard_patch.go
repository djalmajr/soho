package gittree

import (
	"fmt"
	"math"
	"strings"
)

// removedGuard is one removed behavior guard line from a patch: its old-side
// line number and category. The line text is intentionally not kept.
type removedGuard struct {
	oldLine  int
	category guardCategory
}

// guardPatchAudit is the result of reading one file's unified patch.
type guardPatchAudit struct {
	// removals lists the removed guards still absent from the file, in patch
	// order, with one removed occurrence suppressed per identical added line.
	removals []removedGuard
	// complete reports whether the whole patch was interpreted: every hunk
	// consumed exactly its declared old and new counts. It is false for a
	// binary diff, whose text cannot be audited; an empty or metadata-only
	// diff is complete with no removals.
	complete bool
}

// removedBehaviorGuards reads one file's unified Git patch, for the trusted
// repository-relative path supplied separately, and returns the removed
// behavior guards in patch order. Only deletion lines inside parsed hunks are
// classified, and diff metadata is never used as a file system input: the
// path argument alone decides the language, and hunk content is data that is
// never executed. A removed guard line that is re-added identically elsewhere
// in the same file (a move) counts as still present, one removed occurrence
// per added one; an altered replacement stays a removal.
//
// A malformed, overflowing, incomplete or combined patch is refused with an
// error and an empty audit, so a caller never sees partial conclusions.
func removedBehaviorGuards(relPath, patch string) (guardPatchAudit, error) {
	p := guardPatchParser{relPath: relPath}
	if err := p.parse(patch); err != nil {
		return guardPatchAudit{}, err
	}
	return p.audit(), nil
}

// patchRemoval carries one removed guard line during parsing, with its
// trimmed whole-line text for the moved/re-added pairing; only the pairing
// uses it, and the returned audit drops it.
type patchRemoval struct {
	oldLine  int
	category guardCategory
	text     string
}

// guardPatchParser holds the state of one single-file unified patch scan.
type guardPatchParser struct {
	relPath string

	// Hunk state: the next old-side line number and how many old and new
	// lines the current hunk still expects.
	oldLine int
	newLine int
	oldLeft int
	newLeft int
	inHunk  bool

	// onLine, when set, receives every hunk line with its marker and the
	// old-side and new-side numbers it starts at; the test audit rebuilds both
	// sides of the file from it.
	onLine func(marker byte, oldLine, newLine int, content string)

	hunks       int
	fileSeen    bool
	oldHeader   bool
	newHeader   bool
	binary      bool
	binaryTail  bool
	binaryText  bool // a binary marker without opaque payload was seen; nothing may follow
	lastContent bool // the previous line was hunk content, for the no-newline marker

	removed []patchRemoval
	added   []string
}

// audit matches removed lines against identical added lines by count, one
// added occurrence per removed one, and reports the unmatched guard removals
// in patch order. Both passes are linear in the hunk content: additions are
// counted once by their trimmed whole-line text, then removals are consumed
// in order, so no addition counts twice and a duplicated line keeps the later
// removal visible when fewer additions exist.
func (p *guardPatchParser) audit() guardPatchAudit {
	added := make(map[string]int, len(p.added))
	for _, text := range p.added {
		added[text]++
	}
	audit := guardPatchAudit{complete: !p.binary}
	for _, removal := range p.removed {
		if added[removal.text] > 0 {
			added[removal.text]--
			continue
		}
		audit.removals = append(audit.removals, removedGuard{oldLine: removal.oldLine, category: removal.category})
	}
	return audit
}

// parse scans the patch line by line and refuses anything that leaves the
// hunk counts half consumed or the file headers unbalanced.
func (p *guardPatchParser) parse(patch string) error {
	lines := strings.Split(patch, "\n")
	// A trailing newline yields one empty final element, which is not a line.
	if n := len(lines); n > 0 && lines[n-1] == "" {
		lines = lines[:n-1]
	}
	for i, line := range lines {
		if err := p.line(i+1, line); err != nil {
			return err
		}
	}
	if p.oldLeft != 0 || p.newLeft != 0 {
		return fmt.Errorf("gittree: patch ends inside a hunk: %d old and %d new lines missing", p.oldLeft, p.newLeft)
	}
	if p.oldHeader != p.newHeader {
		return fmt.Errorf("gittree: patch ends inside a file header")
	}
	return nil
}

// line interprets one patch line outside a hunk.
func (p *guardPatchParser) line(n int, line string) error {
	if p.inHunk {
		return p.hunkLine(n, line)
	}
	if p.binaryTail {
		// The base85 body of a binary patch is opaque data; nothing after it
		// can carry a text conclusion.
		return nil
	}
	if p.binaryText {
		return fmt.Errorf("gittree: patch line %d: text after the binary marker", n)
	}
	switch {
	case line == "":
		return fmt.Errorf("gittree: patch line %d: blank line outside a hunk", n)
	case strings.HasPrefix(line, "\\"):
		if !strings.HasPrefix(line, `\ No newline at end of file`) || !p.lastContent {
			return fmt.Errorf("gittree: patch line %d: unexpected no-newline marker", n)
		}
		p.lastContent = false
	case strings.HasPrefix(line, "diff --git "):
		if p.fileSeen {
			return fmt.Errorf("gittree: patch line %d: more than one file in the patch", n)
		}
		p.fileSeen = true
	case strings.HasPrefix(line, "diff --cc "), strings.HasPrefix(line, "diff --combined "):
		return fmt.Errorf("gittree: patch line %d: combined diff is not supported", n)
	case strings.HasPrefix(line, "--- "):
		if p.oldHeader {
			return fmt.Errorf("gittree: patch line %d: duplicate old file header", n)
		}
		p.oldHeader = true
		p.fileSeen = true
	case strings.HasPrefix(line, "+++ "):
		if !p.oldHeader || p.newHeader {
			return fmt.Errorf("gittree: patch line %d: new file header without its old header", n)
		}
		p.newHeader = true
	case strings.HasPrefix(line, "@@"):
		if !p.oldHeader || !p.newHeader {
			return fmt.Errorf("gittree: patch line %d: hunk without a file header", n)
		}
		oldStart, oldCount, newStart, newCount, err := parseGuardHunkHeader(line)
		if err != nil {
			return fmt.Errorf("gittree: patch line %d: %w", n, err)
		}
		p.oldLine, p.newLine = oldStart, newStart
		p.oldLeft, p.newLeft = oldCount, newCount
		p.hunks++
		p.inHunk = p.oldLeft != 0 || p.newLeft != 0
		p.lastContent = false
	case binaryPatchLine(line):
		if !p.fileSeen || p.hunks > 0 {
			return fmt.Errorf("gittree: patch line %d: misplaced binary marker", n)
		}
		p.binary = true
		p.binaryText = true
	case line == "GIT binary patch":
		if !p.fileSeen || p.hunks > 0 {
			return fmt.Errorf("gittree: patch line %d: misplaced binary marker", n)
		}
		p.binary = true
		p.binaryTail = true
	case metadataPatchLine(line):
		// Header metadata carries no text conclusion.
		if !p.fileSeen {
			return fmt.Errorf("gittree: patch line %d: metadata without a file header", n)
		}
	default:
		return fmt.Errorf("gittree: patch line %d: unrecognized line %q", n, clipPatchLine(line))
	}
	return nil
}

// hunkLine interprets one line of the current hunk. The marker decides the
// side of the diff, so content beginning with '--' or '++' stays content: it
// is never re-read as a file header.
func (p *guardPatchParser) hunkLine(n int, line string) error {
	if line == "" {
		return fmt.Errorf("gittree: patch line %d: missing diff marker inside a hunk", n)
	}
	marker, content := line[0], line[1:]
	oldLine, newLine := p.oldLine, p.newLine
	switch marker {
	case ' ':
		if p.oldLeft == 0 || p.newLeft == 0 {
			return fmt.Errorf("gittree: patch line %d: context line overflows the hunk", n)
		}
		p.oldLine++
		p.newLine++
		p.oldLeft--
		p.newLeft--
		p.lastContent = true
	case '-':
		if p.oldLeft == 0 {
			return fmt.Errorf("gittree: patch line %d: deletion line overflows the hunk", n)
		}
		if category := removedBehaviorGuard(p.relPath, content); category != guardNone {
			p.removed = append(p.removed, patchRemoval{oldLine: p.oldLine, category: category, text: strings.TrimSpace(content)})
		}
		p.oldLine++
		p.oldLeft--
		p.lastContent = true
	case '+':
		if p.newLeft == 0 {
			return fmt.Errorf("gittree: patch line %d: addition line overflows the hunk", n)
		}
		p.added = append(p.added, strings.TrimSpace(content))
		p.newLine++
		p.newLeft--
		p.lastContent = true
	case '\\':
		if !strings.HasPrefix(line, `\ No newline at end of file`) || !p.lastContent {
			return fmt.Errorf("gittree: patch line %d: unexpected no-newline marker", n)
		}
		p.lastContent = false
	default:
		return fmt.Errorf("gittree: patch line %d: invalid diff marker %q inside a hunk", n, marker)
	}
	if p.onLine != nil && marker != '\\' {
		p.onLine(marker, oldLine, newLine, content)
	}
	if p.oldLeft == 0 && p.newLeft == 0 {
		p.inHunk = false
	}
	return nil
}

// binaryPatchLine reports the text form of a binary file change.
func binaryPatchLine(line string) bool {
	return strings.HasPrefix(line, "Binary files ") && strings.HasSuffix(line, " differ")
}

// metadataPatchLine reports extended header lines that describe a file change
// without text content.
func metadataPatchLine(line string) bool {
	for _, prefix := range []string{
		"index ",
		"old mode ",
		"new mode ",
		"new file mode ",
		"deleted file mode ",
		"similarity index ",
		"dissimilarity index ",
		"rename from ",
		"rename to ",
		"copy from ",
		"copy to ",
	} {
		if strings.HasPrefix(line, prefix) {
			return true
		}
	}
	return false
}

// parseGuardHunkHeader parses one unified hunk header
// "@@ -start[,count] +start[,count] @@", where an omitted count means one. A
// combined header (@@@) and a numeric overflow are refused.
func parseGuardHunkHeader(line string) (oldStart, oldCount, newStart, newCount int, err error) {
	if strings.HasPrefix(line, "@@@") {
		return 0, 0, 0, 0, fmt.Errorf("combined diff hunks are not supported")
	}
	const oldPrefix = "@@ -"
	if !strings.HasPrefix(line, oldPrefix) {
		return 0, 0, 0, 0, fmt.Errorf("malformed hunk header")
	}
	i := len(oldPrefix)
	var ok bool
	if oldStart, i, ok = patchNumber(line, i); !ok {
		return 0, 0, 0, 0, fmt.Errorf("malformed hunk header: old start")
	}
	oldCount = 1
	if i < len(line) && line[i] == ',' {
		if oldCount, i, ok = patchNumber(line, i+1); !ok {
			return 0, 0, 0, 0, fmt.Errorf("malformed hunk header: old count")
		}
	}
	const newPrefix = " +"
	if !strings.HasPrefix(line[i:], newPrefix) {
		return 0, 0, 0, 0, fmt.Errorf("malformed hunk header: new range")
	}
	i += len(newPrefix)
	if newStart, i, ok = patchNumber(line, i); !ok {
		return 0, 0, 0, 0, fmt.Errorf("malformed hunk header: new start")
	}
	newCount = 1
	if i < len(line) && line[i] == ',' {
		if newCount, i, ok = patchNumber(line, i+1); !ok {
			return 0, 0, 0, 0, fmt.Errorf("malformed hunk header: new count")
		}
	}
	if !strings.HasPrefix(line[i:], " @@") {
		return 0, 0, 0, 0, fmt.Errorf("malformed hunk header: missing closing @@")
	}
	if (oldCount > 0 && oldStart == 0) || (newCount > 0 && newStart == 0) {
		return 0, 0, 0, 0, fmt.Errorf("malformed hunk header: zero start with a non-empty range")
	}
	if oldStart > math.MaxInt-oldCount || newStart > math.MaxInt-newCount {
		return 0, 0, 0, 0, fmt.Errorf("hunk range overflows")
	}
	return oldStart, oldCount, newStart, newCount, nil
}

// patchNumber reads a decimal number at s[i:], refusing an empty run and
// arithmetic overflow.
func patchNumber(s string, i int) (value, next int, ok bool) {
	start := i
	for i < len(s) && s[i] >= '0' && s[i] <= '9' {
		digit := int(s[i] - '0')
		if value > (math.MaxInt-digit)/10 {
			return 0, start, false
		}
		value = value*10 + digit
		i++
	}
	if i == start {
		return 0, start, false
	}
	return value, i, true
}

// clipPatchLine bounds a patch line echoed in an error message.
func clipPatchLine(line string) string {
	const limit = 40
	if len(line) <= limit {
		return line
	}
	return line[:limit] + "..."
}
