package dispatch

import (
	"strings"

	"github.com/djalmajr/soho/internal/gittree"
)

// ownedLabel and OwnedSectionLines are thin wrappers over the one Owned label
// normalizer. gittree is the lower package the audit lives in, so it owns the
// implementation; dispatch keeps its fence grammar in briefFenceMask.
func ownedLabel(line string) (negative, positive bool, remainder string) {
	return gittree.OwnedLabel(line)
}

func ownedLabelValue(value, labelEmphasis string) string {
	return gittree.OwnedLabelValue(value, labelEmphasis)
}

// OwnedSectionLines reduces an Owned section to its list items, retaining the
// line positions (gittree.OwnedItemLines). A negative label excludes itself
// and subsequent lines until a positive label; fenced lines never contribute
// or change the state. lines may run past the section, as the overlap reader
// passes them, so each part up to a heading is read alone and only knows
// about the lists before it.
func OwnedSectionLines(lines []string) ([]string, []bool) {
	mask := briefFenceMask(lines)
	labeled := gittree.OwnedSectionLinesWithMask(lines, mask)
	out := make([]string, 0, len(lines))
	list := false
	for start := 0; start < len(lines); {
		end := start + 1
		for end < len(lines) {
			if _, ok := lintHeadingPrefix(lines[end]); ok && !mask[end] {
				break
			}
			end++
		}
		items, _ := gittree.OwnedItemLines(lines[start:end], labeled[start:end], mask[start:end], list)
		for i := start; i < end; i++ {
			list = list || !mask[i] && readOnlyBulletRE.MatchString(lines[i])
		}
		out = append(out, items...)
		start = end
	}
	return out, mask
}

func hasForbiddenLabel(body string) bool {
	lines := strings.Split(body, "\n")
	mask := briefFenceMask(lines)
	for i, line := range lines {
		if !mask[i] {
			negative, _, _ := ownedLabel(line)
			if negative {
				return true
			}
		}
	}
	return false
}
