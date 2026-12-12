package kinds

import (
	"reflect"
	"testing"
)

// TestParseGrokModelsLowercaseHeaderFallsBackToRegex pins the exact,
// case-sensitive `Available models:` header: a lower-case header is not
// recognized, so the historical grok-… regex fallback runs and the custom
// id in the list body is not collected. The exact header is the control.
func TestParseGrokModelsLowercaseHeaderFallsBackToRegex(t *testing.T) {
	lower := "available models:\n- qwen-x\n- grok-4.7\n"
	if got := ParseGrokModels(lower); !reflect.DeepEqual(got, []string{"grok-4.7"}) {
		t.Fatalf("ParseGrokModels(lower-case header) = %q, want [grok-4.7]", got)
	}
	exact := "Available models:\n- qwen-x\n- grok-4.7\n"
	if got := ParseGrokModels(exact); !reflect.DeepEqual(got, []string{"grok-4.7", "qwen-x"}) {
		t.Fatalf("ParseGrokModels(exact header) = %q, want [grok-4.7 qwen-x]", got)
	}
}
