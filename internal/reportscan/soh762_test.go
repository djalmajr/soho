package reportscan

import (
	"reflect"
	"testing"
)

// TestSoh762UnpairedRunBeforeMarkerCounts pins SOH-762: a backtick run
// with no later run of the same length on the line is literal text, so
// a real blocked-by-scope marker after it counts in both readers. The
// variants are the probe rows of soh753-rev-20261216T011344.probe.log
// whose runs close nowhere on the line, plus one single-opener case of
// the same shape.
func TestSoh762UnpairedRunBeforeMarkerCounts(t *testing.T) {
	for _, tc := range []struct {
		name  string
		text  string
		scope string // BlockedByScope capture, which runs to the end of the line
	}{
		{
			"unclosed_double_before_marker",
			"`` blocked-by-scope: a.go:1 \u2014 r\n",
			"blocked by scope: a.go:1 \u2014 r",
		},
		{
			"unclosed_triple_midline_before_marker",
			"- x ``` blocked-by-scope: a.go:1 \u2014 r\n",
			"blocked by scope: a.go:1 \u2014 r",
		},
		{
			"double_open_triple_close_attempt",
			"``a blocked-by-scope: a.go:1 \u2014 r ```\n",
			"blocked by scope: a.go:1 \u2014 r ```",
		},
		{
			"single_open_double_run_never_closes_it",
			"`a `` blocked-by-scope: a.go:1 \u2014 r\n",
			"blocked by scope: a.go:1 \u2014 r",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			wantFiles := []string{"a.go"}
			wantScope := []string{tc.scope}
			if got := BlockedByScopeFiles(tc.text); !reflect.DeepEqual(got, wantFiles) {
				t.Fatalf("BlockedByScopeFiles(%q) = %q, want %q", tc.text, got, wantFiles)
			}
			if got := BlockedByScope(tc.text); !reflect.DeepEqual(got, wantScope) {
				t.Fatalf("BlockedByScope(%q) = %q, want %q", tc.text, got, wantScope)
			}
		})
	}
}

// TestSoh762ClosedSpansStaySuppressed pins the SOH-753 guard set against
// the SOH-762 fix: a marker inside a closed span stays hidden, including
// when the opening run pairs with a closing run that sits after the
// marker, while a real marker after a closed span or an escaped tick
// inside a span still counts.
func TestSoh762ClosedSpansStaySuppressed(t *testing.T) {
	for _, tc := range []struct {
		name  string
		text  string
		want  []string // BlockedByScopeFiles result
		scope []string // BlockedByScope result
	}{
		{
			"double_span_contains_single_then_marker_inside",
			"``a ` blocked-by-scope: a.go:1 \u2014 r ``\n",
			nil, nil,
		},
		{
			"single_open_double_inside_marker",
			"`a `` blocked-by-scope: a.go:1 \u2014 r `\n",
			nil, nil,
		},
		{
			"paired_run_with_closing_run_after_marker",
			"\\\\`blocked-by-scope: a.go:1 \u2014 r`\n",
			nil, nil,
		},
		{
			"empty_double_span_then_marker",
			"`` `` blocked-by-scope: a.go:1 \u2014 r\n",
			[]string{"a.go"}, []string{"blocked by scope: a.go:1 \u2014 r"},
		},
		{
			"escaped_tick_inside_span_closes_it",
			"`a\\` blocked-by-scope: a.go:1 \u2014 r\n",
			[]string{"a.go"}, []string{"blocked by scope: a.go:1 \u2014 r"},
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
