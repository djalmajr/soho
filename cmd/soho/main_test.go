package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/workerexit"
)

// TestWorkerExitEntryRouting builds the real executable and proves the private
// marker reaches the worker-exit supervisor before CLI, config or transport
// work. A malformed invocation exits with the fixed refusal status and a
// fixed, value-free diagnostic; there is no user-facing command behind it.
func TestWorkerExitEntryRouting(t *testing.T) {
	// go build writes the binary at the exact -o path; Windows exec only
	// runs a name that carries the .exe suffix.
	name := "soho"
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	bin := filepath.Join(t.TempDir(), name)
	build := exec.Command("go", "build", "-o", bin, ".")
	if output, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build: %v\n%s", err, output)
	}
	cmd := exec.Command(bin, workerexit.Mode)
	output, err := cmd.CombinedOutput()
	if err == nil {
		t.Fatalf("expected a refusal exit, got %q", output)
	}
	exit, ok := err.(*exec.ExitError)
	if !ok || exit.ExitCode() != 125 {
		t.Fatalf("exit %v want 125; output %q", err, output)
	}
	if !strings.Contains(string(output), workerexit.ErrMalformed.Error()) {
		t.Fatalf("diagnostic %q is not the fixed malformed invocation error", output)
	}
	if _, err := os.Stat(bin); err != nil {
		t.Fatal(err)
	}
}
