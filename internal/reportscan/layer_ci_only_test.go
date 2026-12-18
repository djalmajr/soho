package reportscan

import "testing"

// SOH-734 part A: a CI-only layer line is a marked result with its own
// count, never a non-pass layer; it needs a reason like FAIL/NOT RUN.
func TestLayerCIOnly(t *testing.T) {
	t.Run("E1: CI-only with a job counts ci_only and is not non-pass", func(t *testing.T) {
		got := TestLayers("## Test layers\n- e2e: CI-only: e2e-linux job\n")
		if !got.Found || got.CIOnly != 1 || got.NotRun != 0 || len(got.NonPass) != 0 || got.Unmarked != 0 {
			t.Fatalf("TestLayers=%+v, want CIOnly 1, no NonPass, none unmarked", got)
		}
		entries := TestLayerEntries("## Test layers\n- e2e: CI-only: e2e-linux job\n")
		if len(entries) != 1 || entries[0] != (LayerEntry{Name: "e2e", Result: "CI-only", Reason: "e2e-linux job"}) {
			t.Fatalf("TestLayerEntries=%+v, want one CI-only entry with its reason", entries)
		}
	})
	t.Run("E2: CI-only without a reason is unmarked with its refusal reason", func(t *testing.T) {
		for _, line := range []string{"- e2e: CI-only", "- e2e: CI-only:", "- e2e: CI-only ( )", "- e2e: CI-only: —"} {
			got := TestLayers("## Test layers\n" + line + "\n")
			if got.CIOnly != 0 || got.Unmarked != 1 || len(got.NonPass) != 0 {
				t.Fatalf("%q: TestLayers=%+v, want one unmarked, no CI-only", line, got)
			}
			if got.FirstUnmarkedReason != "no reason after CI-only" {
				t.Fatalf("%q: FirstUnmarkedReason=%q, want %q", line, got.FirstUnmarkedReason, "no reason after CI-only")
			}
		}
	})
	t.Run("E3: em dash, en dash and parenthesized forms parse as E1", func(t *testing.T) {
		for _, line := range []string{"- e2e: CI-only — nightly", "- e2e: CI-only – nightly", "- e2e: CI-only (nightly)", "- e2e: CI-only. nightly"} {
			got := TestLayers("## Test layers\n" + line + "\n")
			if got.CIOnly != 1 || got.Unmarked != 0 || len(got.NonPass) != 0 {
				t.Fatalf("%q: TestLayers=%+v, want CIOnly 1, none unmarked", line, got)
			}
		}
	})
	t.Run("exact case: a lower-case ci-only is an unknown result", func(t *testing.T) {
		got := TestLayers("## Test layers\n- e2e: ci-only: nightly\n")
		if got.CIOnly != 0 || got.Unmarked != 1 || got.FirstUnmarkedReason != "unknown result word 'ci-only:'" {
			t.Fatalf("TestLayers=%+v, want one unmarked (unknown result word)", got)
		}
	})
}
