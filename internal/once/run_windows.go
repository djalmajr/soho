//go:build windows

package once

import (
	"fmt"
	"io"
	"os"
	"os/exec"
)

// osVersion has no standard-library source on Windows; the key still
// carries the OS and architecture, and the version field stays empty.
// armSignalGuard is a no-op on Windows: there is no signal
// disposition to restore during key computation.
func armSignalGuard() (stop func()) { return func() {} }

func osVersion() (string, error) { return "", nil }

func ownedByCurrentUser(info os.FileInfo) bool { return true }

func enforcePrivateDir(dir string) {}

// runPayload starts argv[0] directly (no shell) in cwd with the given
// environment, stdin inherited and stdout/stderr on the caller's streams.
func runPayload(argv []string, cwd string, envList []string, stdout, stderr io.Writer) int {
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Dir = cwd
	cmd.Env = envList
	cmd.Stdin = os.Stdin
	cmd.Stdout = stdout
	cmd.Stderr = stderr
	if err := cmd.Start(); err != nil {
		fmt.Fprintf(stderr, "soho once: cannot run %s: %v\n", argv[0], err)
		return 125
	}
	if err := cmd.Wait(); err != nil {
		if cmd.ProcessState != nil && cmd.ProcessState.ExitCode() >= 0 {
			return cmd.ProcessState.ExitCode()
		}
		return 125
	}
	return 0
}
