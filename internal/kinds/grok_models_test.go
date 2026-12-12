package kinds

import (
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/testutil/fakecli"
)

const grokModelsFixture = "You are logged in with grok.com.\n" +
	"\n" +
	"Default model: qwen4-35b-a3b\n" +
	"\n" +
	"Available models:\n" +
	"  - grok-4.7\n" +
	"  - grok-4.7-build-fast\n" +
	"  - grok-4.6\n" +
	"  - grok-4.5\n" +
	"  * qwen4-35b-a3b (default)\n" +
	"  - qwen3.8-flash-next\n" +
	"  - hy4-flash\n"

var grokModelsWant = []string{
	"grok-4.5", "grok-4.6", "grok-4.7", "grok-4.7-build-fast",
	"hy4-flash", "qwen3.8-flash-next", "qwen4-35b-a3b",
}

func TestParseGrokModels(t *testing.T) {
	t.Run("E1 real grok models output lists custom ids", func(t *testing.T) {
		if got := ParseGrokModels(grokModelsFixture); !reflect.DeepEqual(got, grokModelsWant) {
			t.Fatalf("ParseGrokModels(real) = %q, want %q", got, grokModelsWant)
		}
	})
	t.Run("E2 headerless grok ids fall back to the grok regex", func(t *testing.T) {
		if got := ParseGrokModels("grok-4.7 grok-4.6 grok-4.7"); !reflect.DeepEqual(got, []string{"grok-4.6", "grok-4.7"}) {
			t.Fatalf("ParseGrokModels(headerless) = %q, want [grok-4.6 grok-4.7]", got)
		}
	})
	t.Run("E3 ANSI color codes around the items parse the same", func(t *testing.T) {
		var b strings.Builder
		for _, line := range strings.SplitAfter(grokModelsFixture, "\n") {
			trimmed := strings.TrimSpace(line)
			if strings.HasPrefix(trimmed, "- ") || strings.HasPrefix(trimmed, "* ") || trimmed == "Available models:" {
				b.WriteString("\x1b[1;32m" + strings.TrimSuffix(line, "\n") + "\x1b[0m\n")
			} else {
				b.WriteString(line)
			}
		}
		if got := ParseGrokModels(b.String()); !reflect.DeepEqual(got, grokModelsWant) {
			t.Fatalf("ParseGrokModels(ansi) = %q, want %q", got, grokModelsWant)
		}
	})
	t.Run("E4 Default model line with no list yields nothing", func(t *testing.T) {
		for _, in := range []string{
			"You are logged in with grok.com.\n\nDefault model: qwen3.8-flash-next\n",
			"Default model: grok-4.7\n",
			"Default model: qwen3.8-flash-next\n\nAvailable models:\n",
		} {
			if got := ParseGrokModels(in); len(got) != 0 {
				t.Fatalf("ParseGrokModels(%q) = %q, want empty", in, got)
			}
		}
	})
	t.Run("boundary blank line and note after the list change nothing", func(t *testing.T) {
		in := grokModelsFixture + "\nSome note mentioning grok-9.9\n"
		if got := ParseGrokModels(in); !reflect.DeepEqual(got, grokModelsWant) {
			t.Fatalf("ParseGrokModels(blank+note) = %q, want %q", got, grokModelsWant)
		}
	})
	t.Run("boundary trailing text after (default) is not part of the id", func(t *testing.T) {
		in := "Available models:\n  * qwen4-35b-a3b (default) pinned\n  - hy4-flash\n"
		want := []string{"hy4-flash", "qwen4-35b-a3b"}
		if got := ParseGrokModels(in); !reflect.DeepEqual(got, want) {
			t.Fatalf("ParseGrokModels(trailing) = %q, want %q", got, want)
		}
	})
	t.Run("hostile item with spaces inside is skipped", func(t *testing.T) {
		in := "Available models:\n  - qwen3.8 flash\n  - hy4-flash\n"
		if got := ParseGrokModels(in); !reflect.DeepEqual(got, []string{"hy4-flash"}) {
			t.Fatalf("ParseGrokModels(spaces) = %q, want [hy4-flash]", got)
		}
	})
	t.Run("items before the header are not collected", func(t *testing.T) {
		in := "  - grok-9.9\n" + grokModelsFixture
		if got := ParseGrokModels(in); !reflect.DeepEqual(got, grokModelsWant) {
			t.Fatalf("ParseGrokModels(before header) = %q, want %q", got, grokModelsWant)
		}
	})
	t.Run("duplicate items are de-duplicated", func(t *testing.T) {
		in := grokModelsFixture + "  - grok-4.7\n  * qwen4-35b-a3b (default)\n"
		if got := ParseGrokModels(in); !reflect.DeepEqual(got, grokModelsWant) {
			t.Fatalf("ParseGrokModels(duplicates) = %q, want %q", got, grokModelsWant)
		}
	})
}

// E5: the function behind `soho model` and doctor's unresolvedModel check.
// With the E1 catalog in the 1-hour copy, the custom id resolves without
// the no-match warning; a truly absent id still warns after the one
// source re-read (the fake grok CLI answers with the same real output).
func TestGrokModelsResolveCustomID(t *testing.T) {
	env, _ := fakeEnv(t, map[string][]fakecli.Rule{"grok": {{Argv: []string{"models"}, Stdout: grokModelsFixture}}})
	if err := os.WriteFile(ModelsCacheFile("grok", env), []byte(strings.Join(grokModelsWant, "\n")+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if got := ModelIDs("grok", env); !reflect.DeepEqual(got, grokModelsWant) {
		t.Fatalf("ModelIDs(grok) from copy = %q, want %q", got, grokModelsWant)
	}
	var warns []string
	got, err := ResolveModel("grok", "qwen3.8-flash-next", "medium", env, func(m string) { warns = append(warns, m) })
	if err != nil || got != "qwen3.8-flash-next" {
		t.Fatalf("ResolveModel(custom) = %q err=%v warns=%v", got, err, warns)
	}
	if len(warns) != 0 {
		t.Fatalf("custom id in catalog raised a warning: %v", warns)
	}
	warns = nil
	got, err = ResolveModel("grok", "qwen9-missing", "medium", env, func(m string) { warns = append(warns, m) })
	if err != nil || got != "qwen9-missing" {
		t.Fatalf("ResolveModel(missing) = %q err=%v", got, err)
	}
	if len(warns) != 1 || warns[0] != "no grok model matches 'qwen9-missing'; passing it through unchanged" {
		t.Fatalf("missing id warning = %v, want the no-match warning", warns)
	}
}

// A header followed by unbulleted `grok-… - description` rows (an older
// listing shape) falls back to the grok-… regex instead of listing nothing.
func TestParseGrokModelsHeaderWithoutBulletsFallsBack(t *testing.T) {
	listing := "Available models:\ngrok-4.7 - xAI Grok 4.7 (default)\ngrok-4.6 - older release\n"
	got := ParseGrokModels(listing)
	if len(got) != 2 {
		t.Fatalf("ParseGrokModels=%v, want grok-4.7 and grok-4.6", got)
	}
}
