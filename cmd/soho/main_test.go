package main

import (
	"fmt"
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
	wantDiagnostic := workerexit.ErrMalformed
	if runtime.GOOS == "windows" {
		wantDiagnostic = workerexit.ErrUnsupported
	}
	bin := buildSoho(t)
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

// buildSoho builds the real executable. go build writes it at the exact -o
// path; Windows exec only runs a name that carries the .exe suffix.
func buildSoho(t *testing.T) string {
	t.Helper()
	name := "soho"
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	bin := filepath.Join(t.TempDir(), name)
	if output, err := exec.Command("go", "build", "-o", bin, ".").CombinedOutput(); err != nil {
		t.Fatalf("build: %v\n%s", err, output)
	}
	return bin
}

// runMeasured runs one command of the built program and returns its exit
// code. The program has no recorder, so with dir set this parent appends the
// use: id is the name of the command in the list of docs/usage-coverage.md,
// never what the test typed.
func runMeasured(t *testing.T, bin, dir, id string, args ...string) int {
	t.Helper()
	home := t.TempDir()
	cmd := exec.Command(bin, args...)
	cmd.Dir = t.TempDir()
	// COVERAGE_DIR goes to the program too, to prove that it ignores it.
	cmd.Env = []string{
		"HOME=" + home, "USERPROFILE=" + home, "COVERAGE_DIR=" + dir,
		"XDG_CONFIG_HOME=" + filepath.Join(home, ".config"),
		"XDG_STATE_HOME=" + filepath.Join(home, ".local", "state"),
	}
	output, err := cmd.CombinedOutput()
	if _, exited := err.(*exec.ExitError); err != nil && !exited {
		t.Fatalf("%v\n%s", err, output)
	}
	code := cmd.ProcessState.ExitCode()
	if dir == "" {
		return code
	}
	file, err := os.OpenFile(filepath.Join(dir, fmt.Sprintf("surface-%d.jsonl", os.Getpid())), os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	_, err = fmt.Fprintf(file, "{\"surface\":\"command\",\"id\":%q,\"outcome\":\"%d\"}\n", id, code)
	if closeErr := file.Close(); err != nil || closeErr != nil {
		t.Fatal(err, closeErr)
	}
	return code
}

// TestCoverageOfTheBuiltProgram starts the real executable: the exit codes
// reach the system, the test says what it used, and the program itself writes
// nothing for COVERAGE_DIR.
func TestCoverageOfTheBuiltProgram(t *testing.T) {
	bin := buildSoho(t)
	uses := []struct {
		id   string
		args []string
		code int
	}{
		{"pressure", []string{"pressure", "--json"}, 0},
		{"promote", []string{"promote"}, 2},
		{"unknown-command", []string{"no-such-command"}, 2},
	}
	own := t.TempDir()
	var want string
	for _, use := range uses {
		if code := runMeasured(t, bin, own, use.id, use.args...); code != use.code {
			t.Errorf("%s ended with %d, want %d", use.id, code, use.code)
		}
		want += fmt.Sprintf("{\"surface\":\"command\",\"id\":%q,\"outcome\":\"%d\"}\n", use.id, use.code)
	}
	mine := fmt.Sprintf("surface-%d.jsonl", os.Getpid())
	if got := entryTree(t, own); !reflect.DeepEqual(got, []string{".", mine}) {
		t.Fatalf("the program wrote into COVERAGE_DIR: %q", got)
	}
	data, err := os.ReadFile(filepath.Join(own, mine))
	if err != nil || string(data) != want {
		t.Fatalf("recorded %q, want %q: %v", data, want, err)
	}
	// A measured run of the suite gets the same lines.
	if dir := os.Getenv("COVERAGE_DIR"); dir != "" {
		for _, use := range uses {
			runMeasured(t, bin, dir, use.id, use.args...)
		}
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
