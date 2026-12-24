package cli

import (
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
)

// The recorder of docs/usage-coverage.md: with COVERAGE_DIR set, each call of
// Run in this test binary appends one line, a command and its exit code, to
// $COVERAGE_DIR/surface-<pid>.jsonl.

const coverageDirEnv = "COVERAGE_DIR"

// Ids of the uses that are not a command of knownCommands. What a test typed
// as an unknown command is data, so its text is never recorded.
const (
	coverageHelp    = "help"            // help, --help, -h, no argument, <command> --help
	coverageVersion = "--version"       //
	coveragePlugin  = "plugin"          // the private entry of the Herdr plugin
	coverageUnknown = "unknown-command" // any other word
)

// coverageNoCode is the outcome of a call that ended by a panic or by
// runtime.Goexit (t.Fatal) and so has no exit code.
const coverageNoCode = "no-code"

// Package variables are set before every init function of the package. Some of
// those run a command and exit (a re-executed test binary), and one adds a
// test-only name to knownCommands: both would be too late in TestMain.
var (
	productCommands = maps.Clone(knownCommands)
	coverageDir     = installCoverageRecorder()
)

func installCoverageRecorder() string {
	dir := os.Getenv(coverageDirEnv)
	if dir != "" {
		runObserver = func(args []string, code int) {
			recordCoverageUse(dir, args, code, runReturned())
		}
	}
	return dir
}

// runReturned tells a call of Run that returned from one that a panic or
// Goexit is unwinding: the runtime function is then between Run and its
// deferred observer. Frames above Run belong to its caller.
func runReturned() bool {
	pcs := make([]uintptr, 64)
	frames := runtime.CallersFrames(pcs[:runtime.Callers(2, pcs)])
	for {
		frame, more := frames.Next()
		switch frame.Function {
		case "runtime.gopanic", "runtime.Goexit":
			return false
		case "github.com/djalmajr/soho/internal/cli.Run":
			return true
		}
		if !more {
			return true
		}
	}
}

func coverageID(args []string, code int) string {
	if len(args) == 0 {
		return coverageHelp
	}
	switch args[0] {
	case "", "help", "--help", "-h":
		return coverageHelp
	case "--version":
		if len(args) == 1 {
			return coverageVersion
		}
		return coverageUnknown
	case "plugin":
		return coveragePlugin
	}
	if !productCommands[args[0]] {
		return coverageUnknown
	}
	// Printing the help of a command does not use the command.
	if len(args) > 1 && (args[1] == "--help" || args[1] == "-h") && code == 0 {
		return coverageHelp
	}
	return args[0]
}

func recordCoverageUse(dir string, args []string, code int, returned bool) {
	outcome := coverageNoCode
	if returned {
		outcome = strconv.Itoa(code)
	}
	line, err := json.Marshal(map[string]string{"surface": "command", "id": coverageID(args, code), "outcome": outcome})
	if err == nil {
		err = appendCoverageLine(filepath.Join(dir, fmt.Sprintf("surface-%d.jsonl", os.Getpid())), line)
	}
	if err != nil {
		panic(fmt.Sprintf("the use of a command was not recorded: %v", err)) // Only a measured run gets here.
	}
}

// appendCoverageLine opens and closes the file for each line, and writes the
// line in one call: parallel tests never mix lines, and a killed process
// loses no line that was already written.
func appendCoverageLine(path string, line []byte) error {
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	_, err = file.Write(append(line, '\n'))
	if closeErr := file.Close(); err == nil {
		err = closeErr
	}
	return err
}

// withCoverage gives COVERAGE_DIR to a child that runs a command with an
// environment of its own. Without the variable, env is returned as it is.
func withCoverage(env []string) []string { return addCoverageDir(env, coverageDir) }

func addCoverageDir(env []string, dir string) []string {
	if dir == "" {
		return env
	}
	out := make([]string, 0, len(env)+1)
	for _, entry := range env {
		if !strings.HasPrefix(entry, coverageDirEnv+"=") {
			out = append(out, entry)
		}
	}
	return append(out, coverageDirEnv+"="+dir)
}
