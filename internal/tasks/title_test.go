package tasks

import (
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// abs gives a path that is absolute on this system: "/p" is not one on
// Windows.
func abs(path string) string {
	if runtime.GOOS == "windows" {
		return `C:` + filepath.FromSlash(path)
	}
	return path
}

func TestCleanTitleLineSeparatorsAndCut(t *testing.T) {
	for _, c := range []struct{ name, in, want string }{
		{"line separator", "a\u2028b", "a b"},
		{"paragraph separator", "a\u2029b", "a b"},
		{"only separators", "\u2028\u2029", ""},
		{"space at the cut", strings.Repeat("x", 199) + " yy", strings.Repeat("x", 199)},
	} {
		if got := cleanTitle(c.in); got != c.want {
			t.Errorf("%s: got %q, want %q", c.name, got, c.want)
		}
	}
}
