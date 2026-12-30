package dispatch

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// SOH-1021 (E3): a brief names its inputs with one `Input: <path>` line at
// column 0 outside fenced code, one path per line, relative to the
// Worktree: (the lint tree) or absolute. A path that does not exist, or an
// empty folder, warns; no other text of the brief is read for paths. The
// warning never refuses, not even under brief_lint=strict, and
// brief_lint=off returns before this file runs. The value is read the way
// declaredReviewValue reads Review:: the path between backticks when the
// value starts with one (an unclosed quote has no path), else the first
// field.
func inputLineWarnings(brief, body, lintTree string) []string {
	lines := strings.Split(body, "\n")
	mask := briefFenceMask(lines)
	var out []string
	for i, line := range lines {
		if mask[i] || !strings.HasPrefix(line, "Input:") {
			continue
		}
		value := strings.TrimSpace(strings.TrimPrefix(line, "Input:"))
		if value == "" {
			continue
		}
		path := ""
		if rest, quoted := strings.CutPrefix(value, "`"); quoted {
			ref, _, closed := strings.Cut(rest, "`")
			if !closed {
				continue
			}
			path = ref
		} else if fields := strings.Fields(value); len(fields) > 0 {
			path = fields[0]
		}
		if path == "" {
			continue
		}
		resolved := path
		if !filepath.IsAbs(resolved) {
			if lintTree == "" {
				continue
			}
			resolved = filepath.Join(lintTree, filepath.FromSlash(path))
		}
		info, err := os.Stat(resolved)
		if err != nil {
			out = append(out, fmt.Sprintf("brief %s line %d has an Input: line that names a path that does not exist: %s", brief, i+1, path))
			continue
		}
		if info.IsDir() {
			entries, err := os.ReadDir(resolved)
			if err == nil && len(entries) == 0 {
				out = append(out, fmt.Sprintf("brief %s line %d has an Input: line that names an empty folder: %s", brief, i+1, path))
			}
		}
	}
	return out
}
