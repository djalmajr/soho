package main

import (
	"bytes"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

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

func fuzzFile(name, body string) string {
	return "package p\n\nimport \"testing\"\n\nfunc " + name + "(f *testing.F) {\n\tf.Fuzz(func(t *testing.T, s string) {" + body + "})\n}\n"
}

// TestListReadsTheCode adds a target to a listed package and a target in a new
// package: both enter the list with no other edit.
func TestListReadsTheCode(t *testing.T) {
	files := map[string]string{
		"a/a_test.go":    fuzzFile("FuzzOne", ""),
		"none/x_test.go": "package none\n",
	}
	list := func() []string {
		var out bytes.Buffer
		if err := run(writeModule(t, files), []string{"a"}, true, time.Second, 1, "", &out); err != nil {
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
	for name, files := range map[string]map[string]string{
		"functions": {"a/a_test.go": "package p\n", "b/b_test.go": fuzzFile("FuzzB", "")},
		"files":     {"a/a.go": "package p\n", "b/b_test.go": fuzzFile("FuzzB", "")},
		"package":   {"b/b_test.go": fuzzFile("FuzzB", "")},
	} {
		t.Run(name, func(t *testing.T) {
			var out bytes.Buffer
			err := run(writeModule(t, files), []string{"a"}, true, time.Second, 1, "", &out)
			if err == nil || !strings.Contains(err.Error(), "a has no fuzz target") {
				t.Errorf("run = %v with output %q, want a failure that names the package", err, out.String())
			}
		})
	}
}

// TestSearchPrintsTheFailingInput searches a target that fails for every
// input but the empty one, next to one that never fails.
func TestSearchPrintsTheFailingInput(t *testing.T) {
	root := writeModule(t, map[string]string{
		"a/a_test.go": fuzzFile("FuzzBad", " if len(s) > 0 { t.Fatal(\"found\") } "),
		"b/b_test.go": fuzzFile("FuzzGood", ""),
	})
	var out bytes.Buffer
	err := run(root, nil, false, 5*time.Second, 2, "", &out)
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
