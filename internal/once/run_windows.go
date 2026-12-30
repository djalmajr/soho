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

// runPayloadTee runs argv like runPayload, but copies its stdout and
// stderr through while watching them for a go test run with no test.
// A descendant that keeps a stream open never holds the call back
// for more than 2s after the process exits.
func runPayloadTee(argv []string, cwd string, envList []string, stdout, stderr io.Writer) (int, bool) {
	outR, outW, err1 := os.Pipe()
	if err1 != nil {
		fmt.Fprintf(stderr, "soho once: cannot run %s: %v\n", argv[0], err1)
		return 125, false
	}
	errR, errW, err2 := os.Pipe()
	if err2 != nil {
		_ = outR.Close()
		_ = outW.Close()
		fmt.Fprintf(stderr, "soho once: cannot run %s: %v\n", argv[0], err2)
		return 125, false
	}
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Dir = cwd
	cmd.Env = envList
	cmd.Stdin = os.Stdin
	cmd.Stdout = outW
	cmd.Stderr = errW
	if err := cmd.Start(); err != nil {
		_ = outR.Close()
		_ = outW.Close()
		_ = errR.Close()
		_ = errW.Close()
		fmt.Fprintf(stderr, "soho once: cannot run %s: %v\n", argv[0], err)
		return 125, false
	}
	_ = outW.Close()
	_ = errW.Close()
	det := newTeeDetector(argv)
	tracker := newTeePumpTracker()
	pumpDone := make(chan struct{}, 2)
	go func() { pumpTee(outR, stdout, det, tracker); pumpDone <- struct{}{} }()
	go func() { pumpTee(errR, stderr, det, tracker); pumpDone <- struct{}{} }()
	waitErr := cmd.Wait()
	// The 2s count only while both pumps wait in a read, as on Unix.
	// No signal arrives on Windows.
	_, _ = waitTeePumps(tracker, pumpDone, nil, func() {
		_ = outR.Close()
		_ = errR.Close()
	}, nil)
	if waitErr != nil {
		if cmd.ProcessState != nil && cmd.ProcessState.ExitCode() >= 0 {
			return cmd.ProcessState.ExitCode(), det.noTest()
		}
		return 125, false
	}
	return 0, det.noTest()
}
