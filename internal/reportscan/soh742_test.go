package reportscan

import (
	"reflect"
	"testing"
)

// TestSoh742BlockedByScopeFilesSpacedPaths pins the loose reader fix:
// a path with spaces, a trailing comma and none:3 come out whole (the
// file part, without its :line), while the bare none statement and the
// forms parsed before keep their result.
func TestSoh742BlockedByScopeFilesSpacedPaths(t *testing.T) {
	for _, tc := range []struct {
		name string
		text string
		want []string
	}{
		{"spaces_with_line_and_dash", "blocked-by-scope: my dir/a b.go:3 \u2014 edit\n", []string{"my dir/a b.go"}},
		{"spaces_no_line_with_dash", "blocked-by-scope: my dir/a b.go \u2014 edit\n", []string{"my dir/a b.go"}},
		{"trailing_comma_after_line", "blocked-by-scope: my dir/a b.go:3, \u2014 edit\n", []string{"my dir/a b.go"}},
		{"trailing_comma_at_end", "blocked-by-scope: a b.go:3,\n", []string{"a b.go"}},
		{"backticked_spaces", "blocked-by-scope: `my dir/a b.go:3` \u2014 edit\n", []string{"my dir/a b.go"}},
		{"backticked_trailing_comma", "blocked-by-scope: `my dir/a b.go:3`, \u2014 edit\n", []string{"my dir/a b.go"}},
		{"none_with_line", "blocked-by-scope: none:3 \u2014 edit\n", []string{"none"}},
		{"none_with_line_and_comma", "blocked-by-scope: none:3, \u2014 edit\n", []string{"none"}},
		{"windows_spaces", "blocked-by-scope: C:\\src\\a b.go:12 \u2014 edit\n", []string{`C:\src\a b.go`}},
		{"line_range", "blocked-by-scope: my dir/a b.go:10-20 \u2014 edit\n", []string{"my dir/a b.go"}},
		{"second_path_not_joined", "blocked-by-scope: first dir/a.go:1 \u2014 see other/b.go:2 \u2014 two\n", []string{"first dir/a.go"}},
		{"plain_line_kept", "blocked-by-scope: a.go:12 \u2014 edit\n", []string{"a.go"}},
		{"no_line_kept", "blocked-by-scope: bad.go \u2014 no line\n", []string{"bad.go"}},
		{"no_dash_kept", "blocked-by-scope: bad.go:4 no dash\n", []string{"bad.go"}},
		{"at_end_with_line", "blocked-by-scope: my dir/a b.go:3\n", []string{"my dir/a b.go"}},
		{"bare_none_suppressed", "blocked-by-scope: none \u2014 nothing blocked\n", nil},
		{"none_dot_suppressed", "blocked-by-scope: None. The gate passes.\n", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := BlockedByScopeFiles(tc.text)
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("BlockedByScopeFiles(%q) = %q, want %q", tc.text, got, tc.want)
			}
		})
	}
}
