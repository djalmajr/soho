package dispatch

import (
	"os"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/platform"
)

func TestConfigDefaultsConsumerDispatchEmpty(t *testing.T) {
	ctx := &core.Config{Entries: map[string]core.ConfigEntry{}}
	body := classVariantsBase + "Review: `review.md`\n"
	brief := writeClassVariantsBrief(t, body)
	result := BriefLintFindings(brief, ctx, platform.Env{}, BriefLintOptions{})
	if result.Mode != "warn" {
		t.Fatalf("BriefLintFindings empty mode = %q, want warn", result.Mode)
	}
	if got := testStrengthRulesFor("implementer", "", ctx, platform.Env{}); got == "" {
		t.Fatal("test strength rules disappeared with the empty configuration")
	}
	if got := testStrengthRulesFor("reviewer", "", ctx, platform.Env{}); got != "" {
		t.Fatalf("test strength rules leaked into a reviewer prompt: %q", got)
	}
}

func TestConfigDefaultsConsumerDispatchDoesNotReadAnotherKey(t *testing.T) {
	ctx := &core.Config{Entries: map[string]core.ConfigEntry{}}
	body := classVariantsBase + "Review: `review.md`\n"
	brief := writeClassVariantsBrief(t, body)
	if got := ClassVariantsRefusal(brief, body, ctx, platform.Env{"SOHO_AUTO_APPROVE": "strict"}); got != "" {
		t.Fatalf("class-variant refusal changed when only auto_approve was set: %q", got)
	}
}

func TestConfigDefaultsConsumerSliceSizeEmpty(t *testing.T) {
	root := t.TempDir()
	brief := writeSliceSizeBrief(t, root, sliceSizePaths(100), "")
	raw, err := os.ReadFile(brief)
	if err != nil {
		t.Fatal(err)
	}
	advisory, malformed := SliceSizeAdvisory(brief, string(raw), root, &core.Config{Entries: map[string]core.ConfigEntry{}}, platform.Env{})
	if advisory == "" || malformed {
		t.Fatalf("oversized brief advisory = %q, malformed=%v; want a warning", advisory, malformed)
	}
}

func TestConfigDefaultsConsumerDispatchDoesNotReadAnotherKeySliceSize(t *testing.T) {
	root := t.TempDir()
	brief := writeSliceSizeBrief(t, root, sliceSizePaths(100), "")
	raw, err := os.ReadFile(brief)
	if err != nil {
		t.Fatal(err)
	}
	advisory, _ := SliceSizeAdvisory(brief, string(raw), root, &core.Config{Entries: map[string]core.ConfigEntry{}}, platform.Env{"SOHO_AUTO_APPROVE": "off"})
	if !strings.Contains(advisory, "slice size") {
		t.Fatalf("slice-size advisory changed when only auto_approve was set: %q", advisory)
	}
}
