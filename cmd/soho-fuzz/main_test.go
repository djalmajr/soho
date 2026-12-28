package main

import (
	"bytes"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

// all takes every target.
var all = regexp.MustCompile("")

// writeModule creates a module with no dependency; files maps a path to its
// content.
func writeModule(t *testing.T, files map[string]string) string {
	t.Helper()
	root := t.TempDir()
	files["go.mod"] = "module example.com/m\n\ngo 1.25\n"
	for name, content := range files {
		path := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

// fuzzFile is a test file with one target; body runs for every input s.
func fuzzFile(name, body string) string {
	return "package p\n\nimport \"testing\"\n\nfunc " + name + "(f *testing.F) {\n\tf.Fuzz(func(t *testing.T, s string) {" + body + "})\n}\n"
}

// TestListReadsTheCode adds a target to a listed package and a target in a new
// package: both enter the list with no other edit.
func TestListReadsTheCode(t *testing.T) {
	t.Parallel()
	files := map[string]string{
		"a/a_test.go":    fuzzFile("FuzzOne", ""),
		"none/x_test.go": "package none\n",
	}
	list := func() []string {
		var out bytes.Buffer
		if err := run(t.Context(), writeModule(t, files), options{guarded: []string{"a"}, list: true, each: time.Second, jobs: 1, only: all}, &out); err != nil {
			t.Fatal(err)
		}
		return strings.Split(strings.TrimSpace(out.String()), "\n")
	}
	if got, want := list(), []string{"example.com/m/a FuzzOne"}; !slices.Equal(got, want) {
		t.Fatalf("list = %q, want %q", got, want)
	}
	files["a/b_test.go"] = fuzzFile("FuzzTwo", "")
	files["new/deep/c_test.go"] = fuzzFile("FuzzThree", "")
	want := []string{"example.com/m/a FuzzOne", "example.com/m/a FuzzTwo", "example.com/m/new/deep FuzzThree"}
	if got := list(); !slices.Equal(got, want) {
		t.Errorf("list = %q, want %q", got, want)
	}
}

// TestListFailsWithoutTargets removes the targets of a guarded package, in
// the ways that can happen: the functions, the files and the package.
func TestListFailsWithoutTargets(t *testing.T) {
	t.Parallel()
	for name, files := range map[string]map[string]string{
		"functions": {"a/a_test.go": "package p\n", "b/b_test.go": fuzzFile("FuzzB", "")},
		"files":     {"a/a.go": "package p\n", "b/b_test.go": fuzzFile("FuzzB", "")},
		"package":   {"b/b_test.go": fuzzFile("FuzzB", "")},
	} {
		t.Run(name, func(t *testing.T) {
			var out bytes.Buffer
			err := run(t.Context(), writeModule(t, files), options{guarded: []string{"a"}, list: true, each: time.Second, jobs: 1, only: all}, &out)
			if err == nil || !strings.Contains(err.Error(), "a has no fuzz target") {
				t.Errorf("run = %v with output %q, want a failure that names the package", err, out.String())
			}
		})
	}
}

// TestSearchPrintsTheFailingInput searches a target that fails for every
// input but the empty one, next to one that never fails.
func TestSearchPrintsTheFailingInput(t *testing.T) {
	t.Parallel()
	root := writeModule(t, map[string]string{
		"a/a_test.go": fuzzFile("FuzzBad", " if len(s) > 0 { t.Fatal(\"found\") } "),
		"b/b_test.go": fuzzFile("FuzzGood", ""),
	})
	var out bytes.Buffer
	err := run(t.Context(), root, options{each: 5 * time.Second, grace: endGrace, jobs: 2, only: all}, &out)
	if err == nil || !strings.Contains(err.Error(), "1 of 2 targets failed: FuzzBad") {
		t.Fatalf("run = %v, want only FuzzBad to fail\n%s", err, out.String())
	}
	inputs, _ := filepath.Glob(filepath.Join(root, "a", "testdata", "fuzz", "FuzzBad", "*"))
	if len(inputs) != 1 {
		t.Fatalf("Go wrote %d input files, want one\n%s", len(inputs), out.String())
	}
	input, err := os.ReadFile(inputs[0])
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{filepath.Join("testdata", "fuzz", "FuzzBad", filepath.Base(inputs[0])), string(input), "ok   example.com/m/b FuzzGood"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("the output does not hold %q:\n%s", want, out.String())
		}
	}
}

// TestSearchThatDidNotHappen runs targets that Go passes: one that hangs on
// its first input, one that hangs later, one that skips and one that never
// starts to search are failures, and a slow healthy one is not. They run at
// the same time, for about twice stallLimit.
func TestSearchThatDidNotHappen(t *testing.T) {
	t.Parallel()
	// The loops end on their own, long after the search, in case a failed
	// test leaves one behind.
	const hang = "for end := time.Now().Add(2 * time.Minute); time.Now().Before(end); { }"
	file := func(name, before, body string) string {
		return "package p\n\nimport (\n\t\"testing\"\n\t\"time\"\n)\n\nvar started = time.Now()\n\nfunc " + name + "(f *testing.F) {\n\t" +
			before + "\n\tf.Fuzz(func(t *testing.T, s string) { _ = started\n" + body + " })\n}\n"
	}
	root := writeModule(t, map[string]string{
		"first/a_test.go": file("FuzzHangsFirst", "", hang),
		"later/a_test.go": file("FuzzHangsLater", "f.Add(\"seed\")", "if time.Since(started) > 2*time.Second { "+hang+" }"),
		"never/a_test.go": file("FuzzNeverStarts", hang, ""),
		"skip/a_test.go":  file("FuzzSkips", "f.Skip(\"not today\")", ""),
		"slow/a_test.go":  file("FuzzSlow", "", "time.Sleep(300 * time.Millisecond)"),
		// New coverage that only an input of full length keeps: Go tries to
		// take out each of its bytes, and counts nothing meanwhile.
		"small/a_test.go": file("FuzzMinimizes", "f.Add(string(make([]byte, 6000)))", `time.Sleep(2 * time.Millisecond)
	if len(s) < 6000 { return }
	for i := range len(s) { if s[i] != 0 { started = time.Now(); break } }`),
	})
	var out bytes.Buffer
	err := run(t.Context(), root, options{each: 10 * time.Second, grace: 10 * time.Second, jobs: 6, only: all}, &out)
	if err == nil || !strings.Contains(err.Error(), "4 of 6 targets failed: FuzzHangsFirst, FuzzHangsLater, FuzzNeverStarts, FuzzSkips") {
		t.Errorf("run = %v, want the two healthy targets alone to pass", err)
	}
	for _, want := range []string{
		"FAIL example.com/m/first FuzzHangsFirst: no new input was tried after the first 0",
		"FAIL example.com/m/later FuzzHangsLater: the search stopped at ",
		"FAIL example.com/m/never FuzzNeverStarts: did not end 10s after its time",
		"FAIL example.com/m/skip FuzzSkips: nothing was searched",
		"ok   example.com/m/slow FuzzSlow",
		"ok   example.com/m/small FuzzMinimizes",
	} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("the output does not hold %q", want)
		}
	}
	if t.Failed() {
		t.Log(out.String())
	}
}

// TestSearchProblem reads progress lines as Go 1.27 prints them.
func TestSearchProblem(t *testing.T) {
	t.Parallel()
	coverage := "fuzz: elapsed: 0s, gathering baseline coverage: 0/212 completed\nfuzz: elapsed: 1s, gathering baseline coverage: 212/212 completed, now fuzzing with 1 workers\n"
	line := func(elapsed, execs string) string {
		return "fuzz: elapsed: " + elapsed + ", execs: " + execs + " (71/sec), new interesting: 0 (total: 212)\n"
	}
	for _, tt := range []struct{ name, output, want string }{
		{"no line", "PASS\n", "nothing was searched"},
		{"coverage only", coverage + "PASS\n", "nothing was searched"},
		{"hangs after the coverage", coverage + line("3s", "212") + line("22s", "212"), "no new input was tried after the first 212"},
		{"hangs without a corpus", line("0s", "0") + line("3s", "0"), "no new input was tried after the first 0"},
		{"hangs later", coverage + line("57s", "900") + line("1m0s", "900") + line("1m3s", "900"), "stopped at 900 inputs, 6s before its end"},
		{"ends right after a report", coverage + line("18s", "900") + line("20s", "900"), ""},
		{"slow inputs", coverage + line("15s", "213") + line("18s", "213") + line("20s", "214"), ""},
		{"healthy", coverage + line("3s", "4000") + line("20s", "90000"), ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			err := searchProblem(tt.output)
			if (err == nil) != (tt.want == "") || err != nil && !strings.Contains(err.Error(), tt.want) {
				t.Errorf("searchProblem = %v, want %q", err, tt.want)
			}
		})
	}
}

// TestEndedByDeadline reads the end of a search that Go fails for its own
// deadline, and the failures that look like it.
func TestEndedByDeadline(t *testing.T) {
	t.Parallel()
	const progress = "fuzz: elapsed: 18s, execs: 90685 (5344/sec), new interesting: 140 (total: 152)\nfuzz: elapsed: 20s, execs: 102079 (5580/sec), new interesting: 152 (total: 164)\n"
	const deadline = "--- FAIL: FuzzA (20.04s)\n    context deadline exceeded\nFAIL\n"
	for _, tt := range []struct {
		name, output string
		want         bool
	}{
		{"only the deadline", progress + deadline, true},
		{"only the deadline, on Windows", strings.ReplaceAll(progress+deadline, "\n", "\r\n"), true},
		{"before the time", progress + strings.Replace(deadline, "20.04s", "19.99s", 1), false},
		{"another target", progress + strings.Replace(deadline, "FuzzA", "FuzzAB", 1), false},
		{"an input was written", progress + strings.Replace(deadline, "exceeded\n", "exceeded\n    Failing input written to testdata/fuzz/FuzzA/1\n", 1), false},
		{"another reason first", progress + strings.Replace(deadline, "    context", "    a_test.go:9: wrong\n    context", 1), false},
		{"the target says the same words", progress + strings.Replace(deadline, "    context", "    a_test.go:9: context", 1), false},
		{"another failure before", "--- FAIL: FuzzB (20.10s)\n    wrong\n" + deadline, false},
		{"a panic after", progress + deadline + "panic: wrong\n", false},
		{"passed", progress + "PASS\n", false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if got := endedByDeadline(tt.output, "FuzzA", 20*time.Second); got != tt.want {
				t.Errorf("endedByDeadline = %v, want %v", got, tt.want)
			}
		})
	}
}

// TestSearchAcceptsOnlyTheDeadline runs test binaries that end like a search
// that Go fails for its own deadline: one searched until the end, and one
// stopped before it.
func TestSearchAcceptsOnlyTheDeadline(t *testing.T) {
	t.Parallel()
	file := func(last string) string {
		return "package p\n\nimport (\n\t\"fmt\"\n\t\"os\"\n\t\"slices\"\n\t\"testing\"\n)\n\nfunc TestMain(m *testing.M) {\n\tif !slices.Contains(os.Args, \"-test.fuzz\") { os.Exit(m.Run()) }\n\tfmt.Print(" +
			strconv.Quote("fuzz: elapsed: 3s, execs: 500 (9/sec), new interesting: 1 (total: 2)\n"+last+
				"--- FAIL: FuzzA (20.04s)\n    context deadline exceeded\nFAIL\n") +
			")\n\tos.Exit(1)\n}\n\nfunc FuzzA(f *testing.F) { f.Fuzz(func(*testing.T, string) {}) }\n"
	}
	root := writeModule(t, map[string]string{
		"whole/a_test.go":   file("fuzz: elapsed: 20s, execs: 900 (9/sec), new interesting: 1 (total: 2)\n"),
		"stopped/a_test.go": file("fuzz: elapsed: 20s, execs: 500 (0/sec), new interesting: 1 (total: 2)\n"),
	})
	var out bytes.Buffer
	err := run(t.Context(), root, options{each: time.Second, grace: endGrace, jobs: 2, only: all}, &out)
	if err == nil || !strings.Contains(err.Error(), "1 of 2 targets failed: FuzzA") ||
		!strings.Contains(out.String(), "ok   example.com/m/whole FuzzA") ||
		!strings.Contains(out.String(), "FAIL example.com/m/stopped FuzzA: the search stopped at 500 inputs") {
		t.Fatalf("run = %v, want only the stopped search to fail\n%s", err, out.String())
	}
}
