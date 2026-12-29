// Package gotest decides, from a command's argument list and its output,
// whether a `go test` run actually ran a test. `soho once` and the wait's
// Verify: run share the decision: a `go test -run <x>` that matches no
// test ends with exit 0, so exit 0 alone never proves a test ran.
package gotest

import (
	"encoding/json"
	"strings"
)

// IsGoTestRunCommand reports whether argv is a go test run filtered by
// -run, or any go test run: the direct `go test` form, `go -C <dir> test`
// and `go -C=<dir> test`, or a contained wrapper whose arguments carry
// the literal token `test` followed by more arguments and a `-run` flag
// among them.
func IsGoTestRunCommand(argv []string) bool {
	if isGoTest(argv) {
		return true
	}
	hasRun := false
	hasTest := false
	for i, field := range argv {
		if field == "-run" || strings.HasPrefix(field, "-run=") || field == "--run" || strings.HasPrefix(field, "--run=") {
			hasRun = true
		}
		if field == "test" && i+1 < len(argv) {
			hasTest = true
		}
	}
	return hasRun && hasTest
}

// isGoTest reports whether argv starts with `go test`, allowing a `-C`
// directory pair between `go` and `test`.
func isGoTest(argv []string) bool {
	if len(argv) < 2 || baseName(argv[0]) != "go" {
		return false
	}
	j := 1
	if j < len(argv) && argv[j] == "-C" && j+1 < len(argv) {
		j += 2
	} else if j < len(argv) && strings.HasPrefix(argv[j], "-C=") {
		j++
	}
	return j < len(argv) && argv[j] == "test"
}

func baseName(word string) string {
	if i := strings.LastIndexAny(word, `/`); i >= 0 {
		return word[i+1:]
	}
	if i := strings.LastIndexAny(word, `\`); i >= 0 {
		return word[i+1:]
	}
	return word
}

// IsJSONCommand reports whether a go test command's arguments include -json.
func IsJSONCommand(argv []string) bool {
	for _, field := range argv {
		if field == "-json" || field == "--json" || strings.HasPrefix(field, "-json=") || strings.HasPrefix(field, "--json=") {
			return true
		}
	}
	return false
}

// NoTestRan decides the no-run from the command's output form: -json
// output is read from its JSON events, anything else keeps the text
// rules of NoTestRanText.
func NoTestRan(argv []string, output string) bool {
	if IsJSONCommand(argv) {
		return NoTestRanJSON(output)
	}
	return NoTestRanText(output)
}

// NoTestRanJSON reports whether -json output ran no test: at least one
// run/pass/fail event with a non-empty Test field means a test ran;
// lines that do not parse as JSON are ignored, and a package-level
// run/pass/fail or skip event (empty Test) with no test event at all is
// a no-run — a package-level skip is the real `go test -json` event
// for a package with no test files. A test-level skip (non-empty
// Test) does not mean the test ran.
func NoTestRanJSON(output string) bool {
	ran := false
	seen := false
	for _, line := range strings.Split(output, "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			continue
		}
		var event struct {
			Action string `json:"Action"`
			Test   string `json:"Test"`
		}
		if err := json.Unmarshal([]byte(trimmed), &event); err != nil {
			continue
		}
		switch event.Action {
		case "run", "pass", "fail":
			seen = true
			if event.Test != "" {
				ran = true
			}
		case "skip":
			if event.Test == "" {
				seen = true
			}
		}
	}
	return seen && !ran
}

// NoTestRanText reports whether output shows that no package ran a test:
// every package line is `ok … [no tests to run]` or `? … [no test
// files]`, or the output carries `testing: warning: no tests to run`,
// and no `ok …` line without `[no tests to run]` exists. A run where at
// least one package ran tests is not a no-run.
func NoTestRanText(output string) bool {
	ran := false
	noTest := false
	for _, line := range strings.Split(output, "\n") {
		trimmed := strings.TrimSpace(strings.TrimSuffix(line, "\r"))
		if strings.Contains(trimmed, "testing: warning: no tests to run") {
			noTest = true
			continue
		}
		isOK := strings.HasPrefix(trimmed, "ok ") || strings.HasPrefix(trimmed, "ok\t")
		isUnknown := strings.HasPrefix(trimmed, "? ") || strings.HasPrefix(trimmed, "?\t")
		if !isOK && !isUnknown {
			continue
		}
		if strings.Contains(trimmed, "[no tests to run]") || strings.Contains(trimmed, "[no test files]") {
			noTest = true
			continue
		}
		if isOK {
			ran = true
		}
	}
	if ran {
		return false
	}
	return noTest
}
