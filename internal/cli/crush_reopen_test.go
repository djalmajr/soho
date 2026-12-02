package cli

// Issue 565: a reopen re-injects the roster row's model and effort as
// explicit spawn flags. For a crush worker only the selection the crush
// launch actually pinned may make that trip: promoting an inherited default
// the opening spawn merely warned about (a role effort of xhigh, an alias
// model) back to explicit would refuse the replacement, so the carry is
// trimmed before any --model/--effort override is applied.

import "testing"

func TestCrushReopenCarry(t *testing.T) {
	for _, tc := range []struct {
		name          string
		kind, mcp     string
		model, effort string
		wantModel     string
		wantEffort    string
	}{
		{name: "other kind passes through", kind: "grok", mcp: "none", model: "grok-4.7", effort: "xhigh", wantModel: "grok-4.7", wantEffort: "xhigh"},
		{name: "pinned pair carries", kind: "crush", mcp: "none", model: "openai/gpt-5", effort: "medium", wantModel: "openai/gpt-5", wantEffort: "medium"},
		{name: "pinned model alone carries", kind: "crush", mcp: "none", model: "anthropic/claude", wantModel: "anthropic/claude"},
		{name: "inherited effort is not promoted", kind: "crush", mcp: "none", model: "openai/gpt-5", effort: "xhigh", wantModel: "openai/gpt-5"},
		{name: "inherited effort without a pin drops both", kind: "crush", mcp: "none", effort: "xhigh"},
		{name: "unpinnable model drops both", kind: "crush", mcp: "none", model: "auto", effort: "xhigh"},
		{name: "inherit never pinned", kind: "crush", mcp: "inherit", model: "openai/gpt-5", effort: "medium"},
		{name: "row without the mcp column never pins", kind: "crush", model: "openai/gpt-5", effort: "medium"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			model, effort := crushReopenCarry(tc.kind, tc.mcp, tc.model, tc.effort)
			if model != tc.wantModel || effort != tc.wantEffort {
				t.Fatalf("crushReopenCarry(%q,%q,%q,%q)=(%q,%q), want (%q,%q)", tc.kind, tc.mcp, tc.model, tc.effort, model, effort, tc.wantModel, tc.wantEffort)
			}
		})
	}
}
