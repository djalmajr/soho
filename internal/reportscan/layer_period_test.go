package reportscan

import "testing"

// SOH-709 item 2 (E1): a period followed by a space and text is a separator
// after the result word, reading like ": "; a bare trailing period still
// parses; no space or a comma does not.
func TestLayerPeriodSeparator(t *testing.T) {
	for _, tc := range []struct {
		rest   string
		result string
		reason string
		ok     bool
	}{
		{"PASS. Command and output are above.", "PASS", "Command and output are above.", true},
		{"FAIL. the build broke", "FAIL", "the build broke", true},
		{"PASS.", "PASS", "", true},
		{"PASS.Command", "", "", false},
		{"PASS, done", "", "", false},
	} {
		result, reason, ok := matchLayerResult(tc.rest)
		if result != tc.result || reason != tc.reason || ok != tc.ok {
			t.Errorf("matchLayerResult(%q) = (%q, %q, %v), want (%q, %q, %v)",
				tc.rest, result, reason, ok, tc.result, tc.reason, tc.ok)
		}
	}

	// The section-level counts carry the same verdicts.
	passed := TestLayers("## Test layers\n- unit: PASS. Command and output are above.\n")
	if passed.Pass != 1 || passed.Unmarked != 0 || passed.Fail != 0 {
		t.Errorf("- unit: PASS. Command and output are above.: %+v, want one PASS, none unmarked", passed)
	}
	failed := TestLayers("## Test layers\n- unit: FAIL. the build broke\n")
	if failed.Fail != 1 || failed.Unmarked != 0 || len(failed.NonPass) != 1 ||
		failed.NonPass[0] != (LayerResult{Name: "unit", Result: "FAIL"}) {
		t.Errorf("- unit: FAIL. the build broke: %+v, want one FAIL for unit, none unmarked", failed)
	}
	for _, line := range []string{"- unit: PASS.Command", "- unit: PASS, done"} {
		got := TestLayers("## Test layers\n" + line + "\n")
		if got.Unmarked != 1 || got.Pass != 0 {
			t.Errorf("%q: %+v, want unmarked", line, got)
		}
	}
}
