package main

import (
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"testing"

	"github.com/djalmajr/soho/internal/workerexit"
)

// TestWorkerExitEntryRouting builds the real executable and proves the private
// marker reaches the worker-exit supervisor before CLI, config or transport
// work. A malformed invocation exits with the fixed refusal status and a
// fixed, value-free diagnostic; there is no user-facing command behind it.
// On platforms where the supervisor itself is not built
// (workerexit/workerexit_other.go Supervise refuses with the fixed
// ErrUnsupported before parsing anything), the same private entry must
// produce that fixed fail-closed diagnostic with the same refusal status.
func TestWorkerExitEntryRouting(t *testing.T) {
	// go build writes the binary at the exact -o path; Windows exec only
	// runs a name that carries the .exe suffix.
	name := "soho"
	wantDiagnostic := workerexit.ErrMalformed
	if runtime.GOOS == "windows" {
		name += ".exe"
		wantDiagnostic = workerexit.ErrUnsupported
	}
	bin := filepath.Join(t.TempDir(), name)
	build := exec.Command("go", "build", "-o", bin, ".")
	if output, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build: %v\n%s", err, output)
	}
	// The refusal runs in an isolated working directory and home: it must
	// write nothing there, nor beside the executable.
	work, home := t.TempDir(), t.TempDir()
	binDir := filepath.Dir(bin)
	before := [3][]string{entryTree(t, work), entryTree(t, home), entryTree(t, binDir)}
	cmd := exec.Command(bin, workerexit.Mode)
	cmd.Dir = work
	cmd.Env = []string{
		"HOME=" + home, "USERPROFILE=" + home,
		"XDG_CONFIG_HOME=" + filepath.Join(home, ".config"),
		"XDG_STATE_HOME=" + filepath.Join(home, ".local", "state"),
	}
	output, err := cmd.CombinedOutput()
	if err == nil {
		t.Fatalf("expected a refusal exit, got %q", output)
	}
	exit, ok := err.(*exec.ExitError)
	if !ok || exit.ExitCode() != 125 {
		t.Fatalf("exit %v want 125; output %q", err, output)
	}
	// main prints exactly one line for a refused private entry.
	if want := "soho: " + wantDiagnostic.Error() + "\n"; string(output) != want {
		t.Fatalf("diagnostic %q is not the fixed refusal %q", output, want)
	}
	if _, err := os.Stat(bin); err != nil {
		t.Fatal(err)
	}
	after := [3][]string{entryTree(t, work), entryTree(t, home), entryTree(t, binDir)}
	if !reflect.DeepEqual(before, after) {
		t.Fatalf("the refused private entry wrote files:\nbefore %q\nafter  %q", before, after)
	}
}

// entryTree lists every path under root, relative to it, in walk order.
func entryTree(t *testing.T, root string) []string {
	t.Helper()
	var entries []string
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		entries = append(entries, rel)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return entries
}
