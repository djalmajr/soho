package core

import (
	"testing"

	"github.com/djalmajr/soho/internal/platform"
)

func TestConfigDefaultsConsumerCoreEmpty(t *testing.T) {
	ctx := &Config{Entries: map[string]ConfigEntry{}}
	if got := TrustCwdMode(ctx, platform.Env{}); got != "on" {
		t.Fatalf("TrustCwdMode empty = %q, want on", got)
	}
	if !LanesEnabled(ctx, platform.Env{}) {
		t.Fatal("LanesEnabled empty = false, want true")
	}
	if got := PanesValue(ctx, platform.Env{}); got != "4" {
		t.Fatalf("PanesValue empty = %q, want 4", got)
	}
}

func TestConfigDefaultsConsumerCoreDoesNotReadAnotherKey(t *testing.T) {
	ctx := &Config{Entries: map[string]ConfigEntry{}}
	if !LanesEnabled(ctx, platform.Env{"SOHO_LAYOUT": "off"}) {
		t.Fatal("lanes default changed when only the layout layer was set")
	}
	if got := PanesValue(ctx, platform.Env{"SOHO_LAYOUT": "2"}); got != "4" {
		t.Fatalf("PanesValue with only layout layer = %q, want 4", got)
	}
}
