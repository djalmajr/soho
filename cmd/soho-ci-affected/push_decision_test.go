package main

import (
	"encoding/json"
	"fmt"
	"os/exec"
	"strings"
	"testing"
)

// Soh739 decision constants: independent of the implementation's own list so
// a change to the expected matrix set in production code fails here.
// soh739TestPRChecks is the pull-request matrix: every entry except the
// push-only macos-15/race exclusion in check.yml, in matrix order
// (os, then suite, then shard since SOH-282).
var soh739TestPRChecks = []string{
	"Go (ubuntu-24.04, native, cli)",
	"Go (ubuntu-24.04, native, rest)",
	"Go (ubuntu-24.04, race, cli)",
	"Go (ubuntu-24.04, race, rest)",
	"Go (macos-15, native, cli)",
	"Go (macos-15, native, rest)",
	"Go (windows-2025, native, cli)",
	"Go (windows-2025, native, rest)",
	"Go (windows-2025, race, cli)",
	"Go (windows-2025, race, rest)",
}

const soh739TestPassedList = "ubuntu-24.04/native/cli ubuntu-24.04/native/rest ubuntu-24.04/race/cli ubuntu-24.04/race/rest macos-15/native/cli macos-15/native/rest windows-2025/native/cli windows-2025/native/rest windows-2025/race/cli windows-2025/race/rest"

const (
	soh739Tree    = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	soh739Parent1 = "1111111111111111111111111111111111111111"
	soh739Parent2 = "2222222222222222222222222222222222222222"
)

type soh739Run struct {
	Name       string `json:"name"`
	Status     string `json:"status"`
	Conclusion string `json:"conclusion"`
}

func soh739Runs(names []string) []soh739Run {
	runs := make([]soh739Run, 0, len(names))
	for _, n := range names {
		runs = append(runs, soh739Run{Name: n, Status: "completed", Conclusion: "success"})
	}
	return runs
}

func soh739Input(parents []string, tree, head2Tree string, runs []soh739Run) string {
	if runs == nil {
		runs = []soh739Run{}
	}
	data, err := json.Marshal(map[string]any{
		"parents":    parents,
		"tree":       tree,
		"head2_tree": head2Tree,
		"check_runs": runs,
	})
	if err != nil {
		panic(err)
	}
	return string(data)
}

func soh739RunBinary(t *testing.T, input string) (string, int) {
	t.Helper()
	cmd := exec.Command(testBinary, "push-decision")
	cmd.Stdin = strings.NewReader(input)
	out, err := cmd.CombinedOutput()
	code := 0
	if err != nil {
		if exitErr, ok := err.(*exec.ExitError); ok {
			code = exitErr.ExitCode()
		} else {
			t.Fatalf("run push-decision: %v\n%s", err, out)
		}
	}
	return string(out), code
}

func soh739WantRun(t *testing.T, input string) {
	t.Helper()
	out, code := soh739RunBinary(t, input)
	if code != 0 {
		t.Fatalf("exit = %d, want 0 (fail-safe); output %q", code, out)
	}
	if strings.TrimSpace(out) != "run" {
		t.Fatalf("decision = %q, want %q", strings.TrimSpace(out), "run")
	}
}

// F1.1/E1: two parents, equal trees, every pull-request matrix check of
// HEAD^2 success (macos-15/race never ran on the pull request) -> skip
// listing exactly the ten passed entries.
func TestSoh739F11TenPullRequestEntriesSkip(t *testing.T) {
	input := soh739Input(
		[]string{soh739Parent1, soh739Parent2},
		soh739Tree, soh739Tree,
		soh739Runs(soh739TestPRChecks),
	)
	out, code := soh739RunBinary(t, input)
	if code != 0 {
		t.Fatalf("exit = %d, want 0; output %q", code, out)
	}
	want := "skip " + soh739Parent2 + " " + soh739TestPassedList
	if strings.TrimSpace(out) != want {
		t.Fatalf("decision = %q, want %q", strings.TrimSpace(out), want)
	}
}

// F1.2/E2: only nine of the ten pull-request entries -> run everything.
func TestSoh739F12NinePullRequestEntriesRun(t *testing.T) {
	input := soh739Input(
		[]string{soh739Parent1, soh739Parent2},
		soh739Tree, soh739Tree,
		soh739Runs(soh739TestPRChecks[:9]),
	)
	soh739WantRun(t, input)
}

// F1.3: a pull-request-excluded entry is never counted as passed, even
// when its check run is present and successful; present but failed it
// still fails safe to run.
func TestSoh739F13PushOnlyEntryNeverCountedAsPassed(t *testing.T) {
	runs := append(soh739Runs(soh739TestPRChecks),
		soh739Run{Name: "Go (macos-15, race, cli)", Status: "completed", Conclusion: "success"},
		soh739Run{Name: "Go (macos-15, race, rest)", Status: "completed", Conclusion: "success"})
	out, code := soh739RunBinary(t, soh739Input([]string{soh739Parent1, soh739Parent2}, soh739Tree, soh739Tree, runs))
	if code != 0 {
		t.Fatalf("exit = %d, want 0; output %q", code, out)
	}
	want := "skip " + soh739Parent2 + " " + soh739TestPassedList
	if strings.TrimSpace(out) != want {
		t.Fatalf("decision = %q, want %q (push-only entry must not be listed)", strings.TrimSpace(out), want)
	}
	if strings.Contains(out, "macos-15/race/cli") || strings.Contains(out, "macos-15/race/rest") {
		t.Fatalf("decision %q counts a push-only entry as passed", out)
	}
	runs[len(runs)-1].Conclusion = "failure"
	soh739WantRun(t, soh739Input([]string{soh739Parent1, soh739Parent2}, soh739Tree, soh739Tree, runs))
}

// The pull-request set is derived in one place (soh739Matrix) that this
// test reads: exactly the ten entries above, macos-15/race/cli and
// macos-15/race/rest the only push-only entries.
func TestSoh739PullRequestSetDerivedFromMatrix(t *testing.T) {
	var pr, pushOnly []string
	for _, e := range soh739Matrix {
		if e.PullRequest {
			pr = append(pr, e.CheckName())
		} else {
			pushOnly = append(pushOnly, e.CheckName())
		}
	}
	if strings.Join(pr, "|") != strings.Join(soh739TestPRChecks, "|") {
		t.Fatalf("pull-request entries = %q, want %q", pr, soh739TestPRChecks)
	}
	wantPushOnly := []string{"Go (macos-15, race, cli)", "Go (macos-15, race, rest)"}
	if strings.Join(pushOnly, "|") != strings.Join(wantPushOnly, "|") {
		t.Fatalf("push-only entries = %q, want only %q", pushOnly, wantPushOnly)
	}
}

// E2: equal trees is required; different trees run.
func TestSoh739RefusesSkipWhenTreesDiffer(t *testing.T) {
	input := soh739Input(
		[]string{soh739Parent1, soh739Parent2},
		soh739Tree, strings.Repeat("b", 40),
		soh739Runs(soh739TestPRChecks),
	)
	soh739WantRun(t, input)
}

// E3: missing, failed, cancelled, pending and extra matrix-shaped runs run.
func TestSoh739RefusesSkipWhenAMatrixRunIsMissingOrNotSuccessful(t *testing.T) {
	cases := []struct {
		name string
		runs []soh739Run
	}{
		{"missing windows race rest", soh739Runs(soh739TestPRChecks[:9])},
		{"no runs", []soh739Run{}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			soh739WantRun(t, soh739Input([]string{soh739Parent1, soh739Parent2}, soh739Tree, soh739Tree, tc.runs))
		})
	}

	mutate := func(name string, status, conclusion string) []soh739Run {
		runs := soh739Runs(soh739TestPRChecks)
		for i := range runs {
			if runs[i].Name == name {
				runs[i].Status = status
				runs[i].Conclusion = conclusion
			}
		}
		return runs
	}
	for _, tc := range []struct{ name, status, conclusion string }{
		{"Go (ubuntu-24.04, native, cli)", "completed", "failure"},
		{"Go (macos-15, native, rest)", "completed", "cancelled"},
		{"Go (windows-2025, race, rest)", "in_progress", ""},
		{"Go (windows-2025, race, rest)", "queued", ""},
		{"Go (ubuntu-24.04, race, cli)", "completed", "skipped"},
		{"Go (ubuntu-24.04, race, rest)", "completed", ""},
	} {
		t.Run(fmt.Sprintf("%s %s/%s", tc.name, tc.status, tc.conclusion), func(t *testing.T) {
			soh739WantRun(t, soh739Input([]string{soh739Parent1, soh739Parent2}, soh739Tree, soh739Tree, mutate(tc.name, tc.status, tc.conclusion)))
		})
	}

	t.Run("extra matrix-shaped run", func(t *testing.T) {
		runs := append(soh739Runs(soh739TestPRChecks), soh739Run{Name: "Go (plan9, native, cli)", Status: "completed", Conclusion: "success"})
		soh739WantRun(t, soh739Input([]string{soh739Parent1, soh739Parent2}, soh739Tree, soh739Tree, runs))
	})
	t.Run("duplicate failed attempt", func(t *testing.T) {
		runs := append(soh739Runs(soh739TestPRChecks), soh739Run{Name: "Go (ubuntu-24.04, native, rest)", Status: "completed", Conclusion: "failure"})
		soh739WantRun(t, soh739Input([]string{soh739Parent1, soh739Parent2}, soh739Tree, soh739Tree, runs))
	})
	t.Run("entry without name", func(t *testing.T) {
		runs := append(soh739Runs(soh739TestPRChecks), soh739Run{Status: "completed", Conclusion: "success"})
		soh739WantRun(t, soh739Input([]string{soh739Parent1, soh739Parent2}, soh739Tree, soh739Tree, runs))
	})
}

// E4: one parent (a direct push) always runs.
func TestSoh739RefusesSkipWithOneParent(t *testing.T) {
	soh739WantRun(t, soh739Input([]string{soh739Parent1}, soh739Tree, soh739Tree, soh739Runs(soh739TestPRChecks)))
	soh739WantRun(t, soh739Input(nil, soh739Tree, soh739Tree, soh739Runs(soh739TestPRChecks)))
	soh739WantRun(t, soh739Input([]string{soh739Parent1, soh739Parent2, strings.Repeat("3", 40)}, soh739Tree, soh739Tree, soh739Runs(soh739TestPRChecks)))
}

// SOH-282: the shard is part of every entry name, so HEAD^2 passing
// only the cli shards (or only the rest shards) of every pull-request
// entry is not a skip: the other shard never ran.
func TestSoh282PushDecisionRequiresBothShards(t *testing.T) {
	for _, shard := range []string{"cli", "rest"} {
		var names []string
		for _, name := range soh739TestPRChecks {
			if strings.HasSuffix(name, ", "+shard+")") {
				names = append(names, name)
			}
		}
		if len(names) != 5 {
			t.Fatalf("fixture: %d %s pull-request checks, want 5", len(names), shard)
		}
		soh739WantRun(t, soh739Input([]string{soh739Parent1, soh739Parent2}, soh739Tree, soh739Tree, soh739Runs(names)))
	}
}

// E5: malformed or empty input runs and exits 0.
func TestSoh739MalformedInputRunsAndExitsZero(t *testing.T) {
	for name, input := range map[string]string{
		"empty":            "",
		"whitespace":       "  \n",
		"not json":         "{not json",
		"array top level":  "[]",
		"wrong types":      `{"parents":"x","tree":1,"head2_tree":true,"check_runs":[{"name":42}]}`,
		"trailing junk":    soh739Input([]string{soh739Parent1, soh739Parent2}, soh739Tree, soh739Tree, soh739Runs(soh739TestPRChecks)) + " junk",
		"empty check runs": soh739Input([]string{soh739Parent1, soh739Parent2}, soh739Tree, soh739Tree, []soh739Run{}),
		"missing trees":    `{"parents":["` + soh739Parent1 + `","` + soh739Parent2 + `"],"check_runs":[]}`,
	} {
		t.Run(name, func(t *testing.T) { soh739WantRun(t, input) })
	}
}
