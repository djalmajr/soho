package cli

import (
	"testing"

	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/transport"
)

// TestLegacyGeminiCloseIgnoresOtherKinds is the routing guard that only the
// gemini kind enters the legacy Gemini close path, and it must hold on every
// platform. It runs ungated: the trusted worker-exit primitives of the rest
// of the legacy close path are gated with release_legacy_gemini_test.go
// (//go:build (darwin && !ios) || (linux && !android)), while this refusal
// happens before any of them is touched.
func TestLegacyGeminiCloseIgnoresOtherKinds(t *testing.T) {
	handled, closed, err := tryManagedLegacyGeminiClose("", "w1:p2", "grok", platform.Env{}, transport.Services{})
	if err != nil || handled || closed {
		t.Fatalf("handled=%t closed=%t err=%v", handled, closed, err)
	}
}
