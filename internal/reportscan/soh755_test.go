package reportscan

import (
	"reflect"
	"testing"
)

// TestSoh755BlockedScopeFirstLineDecides pins SOH-755.1: in one pass in
// head order, the first :<line> candidate followed by a comma, a
// backtick, a space, a tab or the end of the head decides the file, so
// words after the first :line that end in a second file:line (or a
// comma) never move the boundary to the later candidate.
func TestSoh755BlockedScopeFirstLineDecides(t *testing.T) {
	for _, tc := range []struct {
		name string
		text string
		want []string
	}{
		{"second_file_at_head_end", "blocked-by-scope: a.go:3 extra b.go:4 \u2014 edit\n", []string{"a.go"}},
		{"second_file_with_comma", "blocked-by-scope: a.go:3 extra b.go:4, more \u2014 edit\n", []string{"a.go"}},
		{"tab_after_first_line", "blocked-by-scope: a.go:3\textra b.go:4 \u2014 edit\n", []string{"a.go"}},
		{"comma_list_first_path_only", "blocked-by-scope: a.go:3, b.go:4 \u2014 edit\n", []string{"a.go"}},
		{"spaced_path_earlier_digit_segment_slash", "blocked-by-scope: my dir:2/a b.go:3 \u2014 edit\n", []string{"my dir:2/a b.go"}},
		{"spaced_path_trailing_line", "blocked-by-scope: a b.go:3 extra \u2014 edit\n", []string{"a b.go"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := BlockedByScopeFiles(tc.text); !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("BlockedByScopeFiles(%q) = %q, want %q", tc.text, got, tc.want)
			}
		})
	}
}
