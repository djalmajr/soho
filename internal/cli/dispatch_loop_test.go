package cli

import (
	"bytes"
	"path/filepath"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/jsonjs"
	"github.com/djalmajr/soho/internal/platform"
)

// E7: a blocking dispatch forwards the wait line's next/refused and the
// looping status/cause, and maps looping to exit 6.
func TestDispatchForwardsLoopingAndFallbackNext(t *testing.T) {
	capture := func(t *testing.T, last *jsonjs.Object) (int, string) {
		t.Helper()
		root := t.TempDir()
		oldOut, oldErr, oldFriction := platform.Stdout, platform.Stderr, frictionLogPath
		var out, stderr bytes.Buffer
		platform.Stdout, platform.Stderr = &out, &stderr
		frictionLogPath = filepath.Join(root, "friction.log")
		t.Cleanup(func() { platform.Stdout, platform.Stderr, frictionLogPath = oldOut, oldErr, oldFriction })
		code := emitDispatchResult("worker", "implementer", "backend", "brief.md", "/tmp/report.md", "", "submitted", false, last, 0, root, false, false)
		return code, out.String()
	}

	t.Run("looping forwards next and cause at exit 6", func(t *testing.T) {
		last := jsonjs.O("status", "looping", "report", "/tmp/report.md",
			"cause", "repeating the same text without tool calls for 10 minutes",
			"next", "soho reopen worker --kind codex --model gpt-5 --effort high --redispatch")
		code, out := capture(t, last)
		if code != 6 {
			t.Fatalf("code=%d out=%s, want looping exit 6", code, out)
		}
		for _, want := range []string{
			`"wait_status":"looping"`,
			`"cause":"repeating the same text without tool calls for 10 minutes"`,
			`"next":"soho reopen worker --kind codex --model gpt-5 --effort high --redispatch"`,
		} {
			if !strings.Contains(out, want) {
				t.Fatalf("missing %q in dispatch output: %s", want, out)
			}
		}
		if strings.Contains(out, `"refused"`) {
			t.Fatalf("a looping line without refused invented the key: %s", out)
		}
	})

	t.Run("refused forwards with next at exit 6", func(t *testing.T) {
		last := jsonjs.O("status", "settled-no-report", "report", "/tmp/report.md",
			"cause", "the provider refused this task: marker",
			"next", "soho reopen worker --kind codex --redispatch")
		last.Set("refused", true)
		code, out := capture(t, last)
		if code != 6 {
			t.Fatalf("code=%d out=%s, want settled-no-report exit 6", code, out)
		}
		for _, want := range []string{`"refused":true`, `"next":"soho reopen worker --kind codex --redispatch"`} {
			if !strings.Contains(out, want) {
				t.Fatalf("missing %q in dispatch output: %s", want, out)
			}
		}
	})

	t.Run("keys absent from the wait line stay out", func(t *testing.T) {
		last := jsonjs.O("status", "looping", "report", "/tmp/report.md")
		code, out := capture(t, last)
		if code != 6 {
			t.Fatalf("code=%d out=%s, want looping exit 6 even without next", code, out)
		}
		if strings.Contains(out, `"next"`) || strings.Contains(out, `"refused"`) {
			t.Fatalf("keys invented for a wait line without them: %s", out)
		}
	})
}
