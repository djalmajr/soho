package core

import (
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/platform"
)

func TestRetiredKindRefusalMessages(t *testing.T) {
	const want = "worker kind 'cursor' is retired; choose an active kind from 'soho kinds'"
	for _, key := range []string{"role.implementer.kind", "lane.build.kind"} {
		if got := RetiredKindRefusal(key, "cursor"); got != want {
			t.Errorf("RetiredKindRefusal(%q, \"cursor\")=%q, want %q", key, got, want)
		}
	}
	if got := RetiredKindRefusal("role.reviewer.kind", "gemini"); got != "worker kind 'gemini' is retired; choose an active kind from 'soho kinds'" {
		t.Errorf("gemini role refusal=%q", got)
	}
	// Per-kind dotted keys name the retired kind in the key itself.
	for _, key := range []string{"model.cursor.worker", "args.gemini", "effort.cursor", "context_window.gemini", "background_patterns.cursor"} {
		if got := RetiredKindRefusal(key, "anything"); !strings.Contains(got, "is retired") {
			t.Errorf("RetiredKindRefusal(%q, …)=%q, want the retirement diagnostic", key, got)
		}
	}
	// A fallback selector naming a retired kind in its first field.
	if got := RetiredKindRefusal("fallback_edit", "cursor grok high"); !strings.Contains(got, "is retired") {
		t.Errorf("fallback refusal=%q", got)
	}
	// Active kinds and unrelated keys keep the generic invalid-value wording.
	for _, tc := range []struct{ key, value string }{
		{"role.implementer.kind", "grok"},
		{"model.grok.worker", "x"},
		{"max_effort", "cursor"},
		{"fallback_edit", "grok"},
		{"fallback_edit", "cursor"},
	} {
		if got := RetiredKindRefusal(tc.key, tc.value); got != "" {
			t.Errorf("RetiredKindRefusal(%q, %q)=%q, want \"\"", tc.key, tc.value, got)
		}
	}
}

func TestPersistedRetiredKindKeys(t *testing.T) {
	env := platform.Env{}
	ctx := &Config{Entries: map[string]ConfigEntry{
		"model_cursor_worker": {Value: "grok-4.7", Source: "project"},
		"effort_gemini":       {Value: "high", Source: "user"},
		"model_grok_worker":   {Value: "grok-4.7", Source: "project"},
		"model_claude_worker": {Value: "opus", Source: "defaults"},
		"args_cursor":         {Value: "--trust", Source: "builtin"},
		"fallback_edit":       {Value: "cursor fast high", Source: "project"},
		"fallback_review":     {Value: "grok fast high", Source: "project"},
	}}
	got := strings.Join(PersistedRetiredKindKeys(ctx, env), "\n")
	for _, want := range []string{
		"model.cursor.worker (project)",
		"effort.gemini (user)",
		"fallback_edit selects cursor",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in %q", want, got)
		}
	}
	for _, not := range []string{
		"model.grok", "model.claude", "args.cursor", "fallback_review",
	} {
		if strings.Contains(got, not) {
			t.Errorf("unexpected %q in %q", not, got)
		}
	}
	// An env-layer retired selection is reported with its source too.
	ctx.Entries["args_gemini"] = ConfigEntry{Value: "--yolo", Source: "defaults"}
	if got := PersistedRetiredKindKeys(ctx, platform.Env{"SOHO_ARGS_GEMINI": "--yolo"}); !strings.Contains(strings.Join(got, "\n"), "args.gemini (env)") {
		t.Errorf("env-layer key not reported: %v", got)
	}
}
