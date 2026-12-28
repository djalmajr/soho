package once

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/testutil"
)

// unwrapCases: the four wrapped forms have one key, two different
// commands never do. The proof is a second call answering already
// passed after a wrapped first call.
func TestOnceWrapperFormsShareKey(t *testing.T) {
	if _, err := exec.LookPath("nice"); err != nil {
		t.Skip("nice not available")
	}
	repo := initRepo(t)
	state := filepath.Join(t.TempDir(), "state")
	counter := filepath.Join(t.TempDir(), "count")
	script := counterScript(t, counter, 0)
	// Run the plain script once, then each wrapped form must answer
	// already passed (same key after unwrapping).
	run := func(argv []string) runResult {
		env := platform.Env{"HOME": filepath.Join(t.TempDir(), "home"), "XDG_STATE_HOME": state, "PATH": testutil.HostPath()}
		var out, errOut bytes.Buffer
		code := Run(Options{Env: env, Cwd: repo, Stdout: &out, Stderr: &errOut, Argv: argv, AllowWrite: true, MaxAgeDays: DefaultMaxAgeDays})
		return runResult{code, out.String(), errOut.String()}
	}
	if r := run([]string{script}); r.code != 0 {
		t.Fatalf("plain first %v", r)
	}
	wrapped := [][]string{
		{"nice", "-n", "15", script},
		{"soho", "queue", "run", "--label", "a", "--", script},
		{"soho", "gate", "p", "5m", "--", script},
		{"soho", "queue", "run", "--label", "a", "--", "soho", "gate", "p", "5m", "--", script},
		{"nice", "-n", "15", "soho", "queue", "run", "--label", "a", "--", "nice", "-n", "19", script},
	}
	for _, argv := range wrapped {
		if r := run(argv); r.code != 0 || !strings.Contains(r.err, "already passed") {
			t.Errorf("wrapped %v: code=%d err=%q, want already passed", argv, r.code, r.err)
		}
	}
	// A different argument list never shares the key.
	if r := run([]string{script, "different"}); r.code != 0 || strings.Contains(r.err, "already passed") {
		t.Errorf("different args %v", r)
	}
}

func TestUnwrapArgv(t *testing.T) {
	cases := []struct {
		in, want []string
	}{
		{[]string{"go", "test", "./x/"}, []string{"go", "test", "./x/"}},
		{[]string{"nice", "-n", "15", "go", "test"}, []string{"go", "test"}},
		{[]string{"nice", "-n15", "go", "test"}, []string{"go", "test"}},
		{[]string{"nice", "-15", "go", "test"}, []string{"go", "test"}},
		{[]string{"nice", "--adjustment=15", "go", "test"}, []string{"go", "test"}},
		{[]string{"soho", "queue", "run", "--label", "a", "--", "go", "test"}, []string{"go", "test"}},
		{[]string{"soho", "gate", "p", "5m", "--", "go", "test"}, []string{"go", "test"}},
		{[]string{"nice", "-n", "15", "soho", "queue", "run", "--", "nice", "-n", "19", "soho", "gate", "p", "5m", "--", "go", "test"}, []string{"go", "test"}},
		{[]string{"soho", "queue", "run", "--label", "a", "go", "test"}, []string{"soho", "queue", "run", "--label", "a", "go", "test"}},
		{[]string{"soho", "other", "--", "go", "test"}, []string{"soho", "other", "--", "go", "test"}},
		{[]string{"soho", "queue", "run", "--"}, []string{"soho", "queue", "run", "--"}},
	}
	for _, tc := range cases {
		if got := unwrapArgv(tc.in); strings.Join(got, " ") != strings.Join(tc.want, " ") {
			t.Errorf("unwrapArgv(%v) = %v, want %v", tc.in, got, tc.want)
		}
	}
}

// TestOnceGoTestNoRunNotRecorded: `go test -run` matching nothing
// exits 0, runs, says so on stderr and records nothing.
func TestOnceGoTestNoRunNotRecorded(t *testing.T) {
	repo := initRepo(t)
	// A package with one test, run through a wrapper that names the
	// go-test shape but prints a no-test output and exits 0.
	script := filepath.Join(t.TempDir(), "fake-go-test.sh")
	if err := os.WriteFile(script, []byte("#!/bin/sh\nprintf 'ok  \\texample/x\\t0.01s [no tests to run]\\n'\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	state := filepath.Join(t.TempDir(), "state")
	run := func(argv []string) runResult {
		env := platform.Env{"HOME": filepath.Join(t.TempDir(), "home"), "XDG_STATE_HOME": state, "PATH": testutil.HostPath()}
		var out, errOut bytes.Buffer
		code := Run(Options{Env: env, Cwd: repo, Stdout: &out, Stderr: &errOut, Argv: argv, AllowWrite: true, MaxAgeDays: DefaultMaxAgeDays})
		return runResult{code, out.String(), errOut.String()}
	}
	argv := []string{script, "test", "./x/", "-run", "Nothing"}
	if r := run(argv); r.code != 0 || !strings.Contains(r.err, "no test matched -run") || !strings.Contains(r.out, "[no tests to run]") {
		t.Fatalf("no-run %v, want stderr note and copied output", r)
	}
	if r := run(argv); r.code != 0 || strings.Contains(r.err, "already passed") {
		t.Fatalf("second no-run %v, want a run again", r)
	}
}

// TestOnceListShowsReusableOnly: after a pass on the present content,
// --list shows it; after a byte change it does not; JSON carries
// schema, passes and skipped.
func TestOnceListShowsReusableOnly(t *testing.T) {
	repo := initRepo(t)
	state := filepath.Join(t.TempDir(), "state")
	script := filepath.Join(t.TempDir(), "ok.sh")
	if err := os.WriteFile(script, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	run := func(list, listJSON bool, argv []string) runResult {
		env := platform.Env{"HOME": filepath.Join(t.TempDir(), "home"), "XDG_STATE_HOME": state, "PATH": testutil.HostPath()}
		var out, errOut bytes.Buffer
		code := Run(Options{Env: env, Cwd: repo, Stdout: &out, Stderr: &errOut, Argv: argv, List: list, JSON: listJSON, AllowWrite: true, MaxAgeDays: DefaultMaxAgeDays})
		return runResult{code, out.String(), errOut.String()}
	}
	if r := run(false, false, []string{script}); r.code != 0 {
		t.Fatalf("first run %v", r)
	}
	if r := run(true, false, nil); r.code != 0 || !strings.Contains(r.out, script) {
		t.Fatalf("list %v, want the pass", r)
	}
	if r := run(true, true, nil); r.code != 0 {
		t.Fatalf("list json code=%d out=%q", r.code, r.out)
	} else {
		var obj struct {
			Schema int `json:"schema"`
			Passes []struct {
				Command string `json:"command"`
			} `json:"passes"`
			Skipped int `json:"skipped"`
		}
		if err := json.Unmarshal([]byte(strings.TrimSpace(r.out)), &obj); err != nil {
			t.Fatalf("list json: %v (%q)", err, r.out)
		}
		if obj.Schema != 3 || len(obj.Passes) != 1 || !strings.Contains(obj.Passes[0].Command, "ok.sh") {
			t.Fatalf("list json = %+v", obj)
		}
	}
	if err := os.WriteFile(filepath.Join(repo, "tracked.txt"), []byte("two\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if r := run(true, false, nil); r.code != 0 || !strings.Contains(r.out, "no recorded passes") {
		t.Fatalf("list after change %v, want no recorded passes", r)
	}
}
