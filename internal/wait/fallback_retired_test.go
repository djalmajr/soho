package wait

import "testing"

// The refusal advice never proposes reopening a retired kind: a persisted
// fallback selector naming Cursor or Gemini degrades to the default active
// kind, exactly like an unset value.
func TestFallbackCommandNeverProposesRetiredKind(t *testing.T) {
	for _, tc := range []struct {
		name, agent, kind, configured, want string
	}{
		{"configured kind", "worker", "grok", "grok sol ultra", "soho reopen worker --kind grok --model sol --effort ultra --redispatch"},
		{"empty configured uses the default", "worker", "grok", "", "soho reopen worker --kind claude --redispatch"},
		{"claude worker defaults to codex", "worker", "claude", "", "soho reopen worker --kind codex --redispatch"},
		{"retired cursor falls back to the default", "worker", "grok", "cursor grok-4.7-xhigh xhigh", "soho reopen worker --kind claude --redispatch"},
		{"retired gemini falls back to the default", "worker", "claude", "gemini fast high", "soho reopen worker --kind codex --redispatch"},
		{"malformed configured uses the default", "worker", "grok", "grok onlytwo", "soho reopen worker --kind claude --redispatch"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := fallbackCommand(tc.agent, tc.kind, tc.configured); got != tc.want {
				t.Fatalf("got %q, want %q", got, tc.want)
			}
		})
	}
}
