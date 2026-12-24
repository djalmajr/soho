package cli

import (
	"encoding/json"
	"flag"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/testutil"
)

// The tests below run this binary again: one process has one recorder, and
// the suite itself may be the one being measured.
const (
	coverageChildArg = "coverage-child="
	coverageSecret   = "s3cr3t-/private/path"
)

type coverageUse struct{ Surface, ID, Outcome string }

// TestCoverageChild makes the calls that the parent named. It is not a test
// of its own.
func TestCoverageChild(t *testing.T) {
	mode, named := strings.CutPrefix(flag.Arg(0), coverageChildArg)
	if !named {
		t.Skip("runs only as the child of the recorder tests")
	}
	platform.Stdout, platform.Stderr = io.Discard, io.Discard
	env := platform.EnvFromOS()
	// The suite works in a directory that it removes, so only this process
	// can see a file written there.
	defer func() {
		if found, err := filepath.Glob("surface-*"); err != nil || len(found) > 0 {
			t.Errorf("written in the working directory: %v %v", found, err)
		}
		if coverageDir == "" && runObserver != nil {
			t.Error("the observer is set without the variable")
		}
	}()
	switch mode {
	case "calls":
		Run([]string{"promote"}, env)                                  // retired; ends by a panic with a code
		Run([]string{"pressure", coverageSecret}, env)                 // ends by a panic with a code
		Run([]string{"pressure", "--json"}, env)                       // ends by return
		Run([]string{coverageSecret, coverageSecret}, env)             // unknown
		Run([]string{"not-ported"}, env)                               // known only to the tests
		Run([]string{"--version", coverageSecret}, env)                // unknown
		Run([]string{"plugin", coverageSecret}, env)                   // private entry
		Run([]string{"evidence", coverageSecret, coverageSecret}, env) // usage error by return
	case "help":
		Run(nil, env)
		Run([]string{"help"}, env)
		Run([]string{"help", "spawn"}, env)
		Run([]string{"--help"}, env)
		Run([]string{"-h"}, env)
		Run([]string{"spawn", "--help"}, env)
		Run([]string{"spawn", "-h"}, env)
		Run([]string{"--version"}, env)
	case "function":
		cmdPressure([]string{"--json"})
		cmdPressure([]string{"--help"})
	case "exit":
		os.Exit(Run([]string{"promote"}, env))
	case "panic", "goexit":
		stop := func() { panic("not an exit error") }
		if mode == "goexit" {
			stop = runtime.Goexit
		}
		old := platform.Stdout
		platform.Stdout = writerFunc(func([]byte) (int, error) { stop(); return 0, nil })
		done := make(chan struct{})
		go func() {
			defer close(done)
			defer func() { _ = recover() }()
			Run([]string{"pressure", "--json"}, env)
		}()
		<-done
		platform.Stdout = old
	case "parallel":
		var group sync.WaitGroup
		for range 8 {
			group.Go(func() {
				for range 200 {
					recordCoverageUse(coverageDir, []string{"promote"}, 2, true)
				}
			})
		}
		group.Wait()
	}
}

type writerFunc func([]byte) (int, error)

func (f writerFunc) Write(p []byte) (int, error) { return f(p) }

func startCoverageChild(t *testing.T, mode, dir string) *exec.Cmd {
	t.Helper()
	cmd := exec.Command(os.Args[0], "-test.run=^TestCoverageChild$", "-test.count=1", coverageChildArg+mode)
	cmd.Dir = t.TempDir()
	for _, entry := range testutil.CleanEnv(t) {
		if !strings.HasPrefix(entry, coverageDirEnv+"=") {
			cmd.Env = append(cmd.Env, entry)
		}
	}
	if dir != "" {
		cmd.Env = append(cmd.Env, coverageDirEnv+"="+dir)
	}
	return cmd
}

func coverageUses(t *testing.T, dir string) []coverageUse {
	t.Helper()
	paths, err := filepath.Glob(filepath.Join(dir, "surface-*.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	var uses []coverageUse
	for _, path := range paths {
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(data), "s3cr3t") || strings.Contains(string(data), "private") {
			t.Fatalf("an argument was recorded: %s", data)
		}
		for line := range strings.Lines(string(data)) {
			var fields map[string]string
			if err := json.Unmarshal([]byte(line), &fields); err != nil || !strings.HasSuffix(line, "\n") {
				t.Fatalf("not a whole line: %q: %v", line, err)
			}
			if len(fields) != 3 {
				t.Fatalf("the line has other fields: %q", line)
			}
			uses = append(uses, coverageUse{fields["surface"], fields["id"], fields["outcome"]})
		}
	}
	return uses
}

func TestCoverageRecorder(t *testing.T) {
	use := func(id, outcome string) coverageUse { return coverageUse{"command", id, outcome} }
	help := use("help", "0")
	for _, tc := range []struct {
		name, mode string
		exit       int
		want       []coverageUse
	}{
		{"return, panic with a code, retired and unknown commands", "calls", 0, []coverageUse{
			use("promote", "2"), use("pressure", "2"), use("pressure", "0"), use("unknown-command", "2"),
			use("unknown-command", "2"), use("unknown-command", "2"), use("plugin", "2"), use("evidence", "2"),
		}},
		{"help is not a use of the command", "help", 0, []coverageUse{help, help, help, help, help, help, help, use("--version", "0")}},
		{"a command function is not a use", "function", 0, nil},
		{"a process that ends by os.Exit", "exit", 2, []coverageUse{use("promote", "2")}},
		{"a panic without a code", "panic", 0, []coverageUse{use("pressure", "no-code")}},
		{"a goroutine that ends inside the command", "goexit", 0, []coverageUse{use("pressure", "no-code")}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			cmd := startCoverageChild(t, tc.mode, dir)
			output, err := cmd.CombinedOutput()
			if code := cmd.ProcessState.ExitCode(); code != tc.exit {
				t.Fatalf("exit %d, want %d: %v\n%s", code, tc.exit, err, output)
			}
			if got := coverageUses(t, dir); !slices.Equal(got, tc.want) {
				t.Fatalf("got  %v\nwant %v", got, tc.want)
			}
		})
	}
}

// Without the variable nothing is written, and the product has no observer.
func TestCoverageRecorderIsOffWithoutTheVariable(t *testing.T) {
	cmd := startCoverageChild(t, "calls", "")
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, output)
	}
	if found, err := filepath.Glob(filepath.Join(cmd.Dir, "*")); err != nil || len(found) > 0 {
		t.Errorf("written where the process started: %v %v", found, err)
	}
	env := []string{"A=1"}
	if coverageDir == "" && !slices.Equal(withCoverage(env), env) {
		t.Error("the environment of a child changed")
	}
}

// A child with an environment of its own gets the folder of the run, once.
func TestCoverageReachesAChildWithItsOwnEnvironment(t *testing.T) {
	env := []string{"PATH=/bin", coverageDirEnv + "=/old", "HOME=/h"}
	if got, want := addCoverageDir(env, "/new"), []string{"PATH=/bin", "HOME=/h", coverageDirEnv + "=/new"}; !slices.Equal(got, want) {
		t.Errorf("with a folder: %q, want %q", got, want)
	}
	if got := addCoverageDir(env, ""); !slices.Equal(got, env) {
		t.Errorf("without a folder: %q, want no change", got)
	}
}

// Several processes, each with parallel writers, leave whole lines only, and
// every one of them.
func TestCoverageRecorderKeepsWholeLines(t *testing.T) {
	dir := t.TempDir()
	var children []*exec.Cmd
	for range 3 {
		cmd := startCoverageChild(t, "parallel", dir)
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		children = append(children, cmd)
	}
	for _, cmd := range children {
		if err := cmd.Wait(); err != nil {
			t.Error(err)
		}
	}
	if got := len(coverageUses(t, dir)); got != 3*8*200 {
		t.Fatalf("%d lines, want %d", got, 3*8*200)
	}
}
