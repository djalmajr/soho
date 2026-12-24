// Command verifyline is the program of a `Hard verify:` line in the verify
// model (tear/host/verify.go). soho starts it, through `soho gate`, with one
// argument: the path prefix of its line, relative to the project folder.
//
//   - <prefix>.runs gets one line at the start: pid, process start identity
//     and "held" or "free". The number of that line is the number of the run,
//     and its presence is the model's proof that the run started.
//   - <prefix>.hold asks the next run to wait. The run that removes the file
//     is held until <prefix>.open-<pid> exists, or for 60 seconds.
//   - <prefix>.code is the exit code, read at the end.
//   - <prefix>.ends gets one line at the end: pid and exit code. The output
//     names the line and the pid, so the evidence that soho keeps says which
//     run a result came from.
package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/djalmajr/soho/internal/platform"
)

const (
	// gateBound ends a held run that nobody opens.
	gateBound = 60 * time.Second
	gatePoll  = 10 * time.Millisecond
	// expiredExit is the code of a run that nobody opened.
	expiredExit = 75
	usageExit   = 64
)

func main() { os.Exit(run(os.Args[1:])) }

func run(args []string) int {
	if len(args) != 1 {
		fmt.Fprintln(os.Stderr, "usage: verifyline <prefix>")
		return usageExit
	}
	prefix, pid := args[0], strconv.Itoa(os.Getpid())
	identity, _, live := platform.ProcStartIdentity(os.Getpid(), platform.EnvFromOS())
	if live != platform.ProcRunning || identity == "" {
		fmt.Fprintln(os.Stderr, "verifyline: this process has no start identity")
		return usageExit
	}
	gate := "free"
	if os.Remove(prefix+".hold") == nil {
		gate = "held"
	}
	if err := appendLine(prefix+".runs", pid+"\t"+identity+"\t"+gate); err != nil {
		fmt.Fprintln(os.Stderr, "verifyline:", err)
		return usageExit
	}
	code := 0
	if gate == "held" && !opened(prefix+".open-"+pid) {
		code = expiredExit
	} else {
		data, err := os.ReadFile(prefix + ".code")
		if err == nil {
			code, err = strconv.Atoi(strings.TrimSpace(string(data)))
		}
		if err != nil {
			fmt.Fprintln(os.Stderr, "verifyline:", err)
			code = usageExit
		}
	}
	if err := appendLine(prefix+".ends", pid+"\t"+strconv.Itoa(code)); err != nil {
		fmt.Fprintln(os.Stderr, "verifyline:", err)
		return usageExit
	}
	fmt.Println("run " + filepath.Base(prefix) + " " + pid)
	return code
}

// opened waits for the gate; false when the bound passed first.
func opened(gate string) bool {
	for deadline := time.Now().Add(gateBound); time.Now().Before(deadline); time.Sleep(gatePoll) {
		if _, err := os.Stat(gate); err == nil {
			return true
		}
	}
	return false
}

// appendLine writes one whole line with one write, so two runs at once never
// mix theirs.
func appendLine(path, line string) error {
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	_, err = f.WriteString(line + "\n")
	if closed := f.Close(); err == nil {
		err = closed
	}
	return err
}
