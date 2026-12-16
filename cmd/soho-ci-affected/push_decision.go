package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"strings"
)

// pushDecisionInput is the JSON the push-decision subcommand reads on
// stdin. The workflow gathers the fields with git and gh api and passes
// them in; every field is untrusted and any doubt fails safe to "run".
//
//	{
//	  "parents": ["<first parent>", "<second parent (HEAD^2)>"],
//	  "tree": "<HEAD^{tree}>",
//	  "head2_tree": "<HEAD^2^{tree}>",
//	  "check_runs": [{"name": "...", "status": "...", "conclusion": "..."}]
//	}
type pushDecisionInput struct {
	Parents   []string          `json:"parents"`
	Tree      string            `json:"tree"`
	Head2Tree string            `json:"head2_tree"`
	CheckRuns []pushDecisionRun `json:"check_runs"`
}

type pushDecisionRun struct {
	Name       string `json:"name"`
	Status     string `json:"status"`
	Conclusion string `json:"conclusion"`
}

// soh739MatrixEntry is one matrix entry of check.yml. PullRequest is
// false for the entries the workflow's matrix exclude drops on
// pull_request (macos-15/race/<shard> today): they run only on a push
// to main, were never run by HEAD^2 as a pull request, and are
// therefore never counted as passed (F1.3) — a future entry excluded
// the same way gets the same treatment from this one table.
type soh739MatrixEntry struct {
	OS          string
	Suite       string
	Shard       string
	PullRequest bool
}

func (e soh739MatrixEntry) CheckName() string {
	return "Go (" + e.OS + ", " + e.Suite + ", " + e.Shard + ")"
}

func (e soh739MatrixEntry) Triple() string { return e.OS + "/" + e.Suite + "/" + e.Shard }

// soh739Matrix is the push-to-main matrix of check.yml: every os
// (ubuntu-24.04, macos-15, windows-2025) crossed with every suite
// (native, race) and every shard (cli, rest; SOH-282). A check run of
// HEAD^2 with any other Go (<os>, <suite>, <shard>) name is an extra
// entry and also fails safe to "run".
var soh739Matrix = func() []soh739MatrixEntry {
	var out []soh739MatrixEntry
	for _, osName := range []string{"ubuntu-24.04", "macos-15", "windows-2025"} {
		for _, suite := range []string{"native", "race"} {
			for _, shard := range []string{"cli", "rest"} {
				out = append(out, soh739MatrixEntry{
					OS:          osName,
					Suite:       suite,
					Shard:       shard,
					PullRequest: !(osName == "macos-15" && suite == "race"),
				})
			}
		}
	}
	return out
}()

// soh739PullRequestEntries derives the pull-request set — the matrix
// minus every push-only exclusion — in this one place.
func soh739PullRequestEntries() []soh739MatrixEntry {
	var out []soh739MatrixEntry
	for _, e := range soh739Matrix {
		if e.PullRequest {
			out = append(out, e)
		}
	}
	return out
}

// runPushDecision prints "skip <HEAD^2> <os>/<suite>/<shard> …" listing
// the pull-request entries HEAD^2 already passed, only when the pushed
// commit has exactly two parents, HEAD and HEAD^2 have equal trees, and
// every pull-request matrix check run of HEAD^2 completed with success.
// Push-only entries HEAD^2 did not run (macos-15/race/<shard>) are not
// listed and still run on the push. Anything else prints "run". It
// always exits 0 (a write failure aside): the workflow must run the
// matrix, never fail, on malformed input.
func runPushDecision(stdin io.Reader, stdout io.Writer) error {
	decision := "run"
	if data, err := io.ReadAll(stdin); err == nil {
		if input, ok := parsePushDecisionInput(data); ok {
			decision = decidePush(input)
		}
	}
	_, err := fmt.Fprintln(stdout, decision)
	return err
}

func parsePushDecisionInput(data []byte) (pushDecisionInput, bool) {
	var input pushDecisionInput
	if len(bytes.TrimSpace(data)) == 0 {
		return input, false
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&input); err != nil {
		return pushDecisionInput{}, false
	}
	// Trailing data after the object is malformed input, not a decision.
	var extra any
	if err := decoder.Decode(&extra); err != io.EOF {
		return pushDecisionInput{}, false
	}
	return input, true
}

func decidePush(input pushDecisionInput) string {
	if len(input.Parents) != 2 {
		return "run"
	}
	for _, parent := range input.Parents {
		if !isPushDecisionSHA(parent) {
			return "run"
		}
	}
	if input.Tree == "" || input.Head2Tree == "" || input.Tree != input.Head2Tree {
		return "run"
	}
	if len(input.CheckRuns) == 0 {
		return "run"
	}

	known := make(map[string]soh739MatrixEntry, len(soh739Matrix))
	for _, e := range soh739Matrix {
		known[e.CheckName()] = e
	}
	seen := make(map[string]bool, len(soh739Matrix))
	for _, run := range input.CheckRuns {
		if run.Name == "" {
			return "run"
		}
		if !isMatrixCheckName(run.Name) {
			continue
		}
		if _, ok := known[run.Name]; !ok {
			return "run"
		}
		if run.Status != "completed" || run.Conclusion != "success" {
			return "run"
		}
		seen[run.Name] = true
	}
	var passed []string
	for _, e := range soh739PullRequestEntries() {
		if !seen[e.CheckName()] {
			return "run"
		}
		passed = append(passed, e.Triple())
	}
	return "skip " + input.Parents[1] + " " + strings.Join(passed, " ")
}

// isMatrixCheckName reports whether name has the Go (<os>, <suite>,
// <shard>) shape of a matrix job. Other check runs (scoped, image,
// third-party) are not matrix entries and do not count either way.
func isMatrixCheckName(name string) bool {
	return strings.HasPrefix(name, "Go (") && strings.HasSuffix(name, ")") && strings.Contains(name, ", ")
}

// isPushDecisionSHA accepts a hex object id of 7..64 characters with no
// whitespace, so a hostile parents entry cannot inject into the output.
func isPushDecisionSHA(s string) bool {
	if len(s) < 7 || len(s) > 64 {
		return false
	}
	for _, c := range s {
		switch {
		case c >= '0' && c <= '9', c >= 'a' && c <= 'f', c >= 'A' && c <= 'F':
		default:
			return false
		}
	}
	return true
}
