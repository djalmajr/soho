//go:build !windows

package main

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// TestSignalStopsTheSearches sends a termination signal to the built command
// alone while its only target hangs. The target writes the PID of each of its
// processes, the one that Go starts and its worker, and none can be alive after
// the command ends.
func TestSignalStopsTheSearches(t *testing.T) {
	t.Parallel()
	pids := t.TempDir()
	root := writeModule(t, map[string]string{"a/a_test.go": `package p

import (
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"
)

` + "func FuzzHangs(f *testing.F) {" + ` // not at the start of a line of this file: it is no target here
	name := filepath.Join(` + strconv.Quote(pids) + `, strconv.Itoa(os.Getpid()))
	if err := os.WriteFile(name, nil, 0o600); err != nil {
		f.Fatal(err)
	}
	f.Fuzz(func(t *testing.T, s string) {
		_ = os.WriteFile(name+".hangs", nil, 0o600)
		for end := time.Now().Add(2 * time.Minute); time.Now().Before(end); {
		}
	})
}
`})
	binary := filepath.Join(t.TempDir(), "soho-fuzz")
	if output, err := exec.Command("go", "build", "-o", binary, ".").CombinedOutput(); err != nil {
		t.Fatalf("build: %v\n%s", err, output)
	}
	// The command guards packages of this module, which the fixture lacks.
	for _, name := range guarded {
		if err := os.MkdirAll(filepath.Join(root, name), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, name, "a_test.go"), []byte(fuzzFile("FuzzOther", "")), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	var output bytes.Buffer
	cmd := exec.Command(binary, "-time", "5m", "-target", "^FuzzHangs$")
	cmd.Dir, cmd.Stdout, cmd.Stderr = root, &output, &output
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	ended := make(chan error, 1)
	go func() { ended <- cmd.Wait() }()
	hangs := func() bool {
		found, _ := filepath.Glob(filepath.Join(pids, "*.hangs"))
		return len(found) > 0
	}
	// The first build of a search compiles the standard library again: on a
	// loaded runner that took more than 50 seconds.
	for deadline := time.Now().Add(4 * time.Minute); !hangs(); time.Sleep(20 * time.Millisecond) {
		select {
		case err := <-ended:
			t.Fatalf("the command ended before the target ran: %v\n%s", err, output.String())
		default:
		}
		if time.Now().After(deadline) {
			_ = cmd.Process.Kill()
			t.Fatal("the target never started to hang")
		}
	}
	if err := cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-ended:
		var exit *exec.ExitError
		if !errors.As(err, &exit) || exit.ExitCode() != 1 || !strings.Contains(output.String(), "stopped by a signal") {
			t.Errorf("the command ended with %v, want exit 1 and the reason:\n%s", err, output.String())
		}
	case <-time.After(20 * time.Second):
		_ = cmd.Process.Kill()
		t.Fatal("the command did not end after the signal")
	}
	entries, err := os.ReadDir(pids)
	if err != nil {
		t.Fatal(err)
	}
	processes := 0
	for _, entry := range entries {
		pid, err := strconv.Atoi(entry.Name())
		if err != nil {
			continue // the .hangs marker
		}
		processes++
		alive := func() bool { return !errors.Is(syscall.Kill(pid, 0), syscall.ESRCH) }
		// A killed process stays visible until its new parent collects it.
		for deadline := time.Now().Add(5 * time.Second); alive() && time.Now().Before(deadline); {
			time.Sleep(20 * time.Millisecond)
		}
		if alive() {
			t.Errorf("process %d of the search is alive after the command ended", pid)
		}
	}
	if processes < 2 {
		t.Errorf("the target ran in %d processes, want the search and its worker", processes)
	}
}
