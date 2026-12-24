package briefverify

// SOH-824 stage 1: fuzz and property tests for the Verify: line parser.
// Every target holds the SOH-824 input bound (inputs over 64 KiB are
// skipped), asserts no panic and determinism for the same input, and asserts
// the fence rule: a line inside a fenced code block never yields a
// declaration. The fenced check wraps the input in a fence character the
// input cannot contain, so no line of it can open or close a block; an input
// holding both fence characters skips only the fenced check.

import (
	"reflect"
	"strconv"
	"strings"
	"testing"

	"pgregory.net/rapid"
)

// fuzzInputMaxBytes is the SOH-824 [boundary] bound: a fuzz input over
// 64 KiB is skipped, never parsed.
const fuzzInputMaxBytes = 64 * 1024

// fenceFor picks a fence character absent from data so wrapping data in it
// fences every line of it; ok is false when data holds both fence
// characters and the caller must skip the fenced check.
func fenceFor(data string) (fence string, ok bool) {
	switch {
	case strings.Contains(data, "`") && strings.Contains(data, "~"):
		return "", false
	case strings.Contains(data, "`"):
		return "~~~", true
	default:
		return "```", true
	}
}

func wrapFenced(fence, data string) string {
	return fence + "\n" + data + "\n" + fence + "\n"
}

// FuzzParse feeds arbitrary bodies to Parse. Generic lines in the shape of
// the release briefs' Verify: lines seed the corpus — test names and paths
// are placeholders, no project-private identifier — plus the fenced block
// and the malformed forms the parser names.
func FuzzParse(f *testing.F) {
	for _, seed := range []string{
		// Generic Verify lines (placeholder test names, repo-relative paths).
		"Verify: go test ./internal/wait -run TestExample -count=1 → ok\nVerify: go vet ./internal/wait → ok\n",
		"Verify: go test ./internal/wait -run TestWorker -count=1 → ok",
		// A fenced block holding a Verify: line yields nothing.
		"```bash\nVerify: go test ./... → ok\n```\n",
		// The malformed forms: no separator, empty command, bad exit number.
		"Verify: go test ./internal/wait\n",
		"Verify:  → ok\n",
		"Verify: go test ./... → exit 300\n",
		// The ASCII separator and the exit form.
		"Verify: go vet ./internal/wait -> exit 0\n",
		"Verify: go test ./internal/wait -run TestLast -count=1 → exit 3\n",
	} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, data string) {
		if len(data) > fuzzInputMaxBytes {
			t.Skipf("input of %d bytes over the 64 KiB fuzz bound", len(data))
		}
		got, gotMalformed := Parse(data)
		again, againMalformed := Parse(data)
		if !reflect.DeepEqual(got, again) || !reflect.DeepEqual(gotMalformed, againMalformed) {
			t.Fatalf("Parse is not deterministic for the same input")
		}
		lines := strings.Count(data, "\n") + 1
		for _, v := range got {
			if v.Line < 1 || v.Line > lines {
				t.Errorf("verify line %d outside the body's %d lines", v.Line, lines)
			}
		}
		for _, m := range gotMalformed {
			if m.Line < 1 || m.Line > lines {
				t.Errorf("malformed line %d outside the body's %d lines", m.Line, lines)
			}
			if m.Reason == "" {
				t.Errorf("malformed finding with no reason")
			}
		}
		if fence, ok := fenceFor(data); ok {
			fencedVerifies, fencedMalformed := Parse(wrapFenced(fence, data))
			if len(fencedVerifies) != 0 || len(fencedMalformed) != 0 {
				t.Errorf("fenced Verify: lines yielded %d verifies and %d malformed findings",
					len(fencedVerifies), len(fencedMalformed))
			}
		}
	})
}

// FuzzIsUnfilteredSuite feeds arbitrary commands to the whole-suite
// classifier. It asserts determinism, and — the fence rule at the level the
// classifier is reached from — that a Verify: line holding the command
// inside a fenced block never reaches it: Parse reads nothing out of it.
func FuzzIsUnfilteredSuite(f *testing.F) {
	for _, seed := range []string{
		"go test ./...",
		"go test ./... -run TestExample",
		"go -C internal/wait test ./...",
		"go -C=internal/wait test ./...",
		"go test",
		"go build ./...",
		"node --test",
	} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, data string) {
		if len(data) > fuzzInputMaxBytes {
			t.Skipf("input of %d bytes over the 64 KiB fuzz bound", len(data))
		}
		got := IsUnfilteredSuite(data)
		if again := IsUnfilteredSuite(data); again != got {
			t.Fatalf("IsUnfilteredSuite is not deterministic")
		}
		if fence, ok := fenceFor(data); ok {
			verifies, _ := Parse(wrapFenced(fence, "Verify: "+data+" → ok"))
			if len(verifies) != 0 {
				t.Errorf("fenced Verify: line reached the suite classifier")
			}
		}
	})
}

// TestRapidVerifyRoundTrip is the SOH-824 E2 property for the parser: a
// generated well-formed 'Verify: <command> → <expected>' line round-trips to
// the same command and expectation. The command tokens hold no arrow, no
// separator and no newline, so the last-occurrence split cannot move; the
// three expectation forms are 'ok', 'exit <N>' with N from 0 to 255, and
// literal text.
func TestRapidVerifyRoundTrip(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		cmdTokens := rapid.SliceOfN(rapid.StringMatching(`[A-Za-z0-9_./=+]+`), 1, 3).Draw(rt, "command")
		command := strings.Join(cmdTokens, " ")
		separator := " → "
		if rapid.Bool().Draw(rt, "asciiSeparator") {
			separator = " -> "
		}
		expected := rapid.StringMatching(`[A-Za-z0-9_./=+]+`).Draw(rt, "expected")
		switch rapid.IntRange(0, 2).Draw(rt, "expectationForm") {
		case 0:
			expected = "ok"
		case 1:
			expected = "exit " + strconv.Itoa(rapid.IntRange(0, 255).Draw(rt, "exitCode"))
		}
		body := "Verify: " + command + separator + expected
		verifies, malformed := Parse(body)
		if len(malformed) != 0 {
			t.Fatalf("well-formed line %q malformed: %v", body, malformed)
		}
		if len(verifies) != 1 {
			t.Fatalf("line %q yielded %d verifies", body, len(verifies))
		}
		v := verifies[0]
		if v.Line != 1 {
			t.Errorf("Line = %d, want 1", v.Line)
		}
		if v.Command != command {
			t.Errorf("Command = %q, want %q", v.Command, command)
		}
		switch {
		case expected == "ok":
			if v.Expect != "exit" || v.ExitCode != 0 {
				t.Errorf("'ok' read as expect=%q exit=%d", v.Expect, v.ExitCode)
			}
		case strings.HasPrefix(expected, "exit "):
			if v.Expect != "exit" || strconv.Itoa(v.ExitCode) != expected[len("exit "):] {
				t.Errorf("%q read as expect=%q exit=%d", expected, v.Expect, v.ExitCode)
			}
		default:
			if v.Expect != "text" || v.Text != expected {
				t.Errorf("text %q read as expect=%q text=%q", expected, v.Expect, v.Text)
			}
		}
	})
}

// TestRapidIsUnfilteredSuite is the SOH-834 positive oracle of the
// classifier: a generated go test command is a whole suite when the generator
// wrote ./... and no -run, in every spelling of -C.
func TestRapidIsUnfilteredSuite(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		words := []string{"go"}
		goTest, whole, filtered := true, false, false
		switch rapid.IntRange(0, 3).Draw(rt, "form") {
		case 1:
			words = append(words, "-C", "ação/dir")
		case 2:
			words = append(words, "-C=dir")
		case 3:
			words, goTest = append(words, "vet"), false
		}
		words = append(words, "test")
		for range rapid.IntRange(0, 4).Draw(rt, "arguments") {
			word := rapid.SampledFrom([]string{"./...", "./internal/wait", "-count=1", "-race", "-run", "-run=TestOne", "./x/..."}).Draw(rt, "argument")
			whole = whole || word == "./..."
			filtered = filtered || strings.HasPrefix(word, "-run")
			words = append(words, word)
		}
		command := strings.Join(words, rapid.SampledFrom([]string{" ", "  ", "\t"}).Draw(rt, "space"))
		if got, want := IsUnfilteredSuite(command), goTest && whole && !filtered; got != want {
			rt.Fatalf("IsUnfilteredSuite(%q) = %v, want %v", command, got, want)
		}
	})
}
