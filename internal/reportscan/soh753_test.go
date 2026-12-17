package reportscan

import (
	"reflect"
	"testing"
)

// TestSoh753BlockedByScopeInlineCode pins SOH-753: a blocked-by-scope
// marker inside an inline code span is not a marker in either reader,
// while a plain marker and a marker whose file name is backticked after
// the marker still count.
func TestSoh753BlockedByScopeInlineCode(t *testing.T) {
	for _, tc := range []struct {
		name  string
		text  string
		want  []string // BlockedByScopeFiles result
		scope []string // BlockedByScope result
	}{
		{
			"quoted_in_backticks_only",
			"- `BlockedByScopeFiles(\"blocked-by-scope: a.go:1 \u2013 edit \u2014 reason\\n\")`\n",
			nil, nil,
		},
		{
			"plain_marker_counts",
			"- blocked-by-scope: a.go:1 \u2014 reason\n",
			[]string{"a.go"}, []string{"blocked by scope: a.go:1 \u2014 reason"},
		},
		{
			"backticked_filename_after_marker_counts",
			"- blocked-by-scope: `a.go`:1 \u2014 reason\n",
			[]string{"a.go"}, []string{"blocked by scope: `a.go`:1 \u2014 reason"},
		},
		{
			"marker_after_closed_span_counts",
			"- `example` blocked-by-scope: a.go:1 \u2014 reason\n",
			[]string{"a.go"}, []string{"blocked by scope: a.go:1 \u2014 reason"},
		},
		{
			"real_marker_after_quoted_marker_on_same_line_counts",
			"- `blocked-by-scope: x.go:1 \u2014 quoted` blocked-by-scope: a.go:1 \u2014 reason\n",
			[]string{"a.go"}, []string{"blocked by scope: a.go:1 \u2014 reason"},
		},
		{
			// SOH-762 flipped this case: an unmatched single run is
			// literal text, so the marker after it counts.
			"unclosed_backtick_before_marker_counts_as_literal",
			"- `example blocked-by-scope: a.go:1 \u2014 reason\n",
			[]string{"a.go"}, []string{"blocked by scope: a.go:1 \u2014 reason"},
		},
		{
			"double_backtick_span_is_not_a_marker",
			"- ``blocked-by-scope: a.go:1 \u2014 reason``\n",
			nil, nil,
		},
		{
			"escaped_backtick_does_not_open_a_span",
			"- \\`blocked-by-scope: a.go:1 \u2014 reason`\n",
			[]string{"a.go"}, []string{"blocked by scope: a.go:1 \u2014 reason`"},
		},
		{
			"quoted_then_real_on_next_line",
			"- `blocked-by-scope: x.go:1 \u2014 quoted`\n- blocked-by-scope: a.go:1 \u2014 reason\n",
			[]string{"a.go"}, []string{"blocked by scope: a.go:1 \u2014 reason"},
		},
		{
			"fenced_marker_is_not_a_marker",
			"```\nblocked-by-scope: a.go:1 \u2014 quoted\n```\n",
			nil, nil,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := BlockedByScopeFiles(tc.text); !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("BlockedByScopeFiles(%q) = %q, want %q", tc.text, got, tc.want)
			}
			if got := BlockedByScope(tc.text); !reflect.DeepEqual(got, tc.scope) {
				t.Fatalf("BlockedByScope(%q) = %q, want %q", tc.text, got, tc.scope)
			}
		})
	}
}
