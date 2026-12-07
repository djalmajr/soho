package gate

// SOH-587 stage b1: the RunIn variant runs the program in the given
// directory and records it in command.json; Run keeps the caller's own
// working directory, unchanged.

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func runGateIn(t *testing.T, prefix, bound, dir string, argv ...string) outcome {
	t.Helper()
	var out, errOut bytes.Buffer
	args := append([]string{prefix, bound, "--"}, argv...)
	code := RunIn(dir, args, &out, &errOut)
	return outcome{code: code, out: out.String(), errOut: errOut.String(), prefix: prefix}
}

func commandCwd(t *testing.T, prefix string) string {
	t.Helper()
	var rec commandRecord
	if err := json.Unmarshal([]byte(readFile(t, prefix+".command.json")), &rec); err != nil {
		t.Fatal(err)
	}
	return rec.Cwd
}

func physical(t *testing.T, dir string) string {
	t.Helper()
	resolved, err := filepath.EvalSymlinks(dir)
	if err != nil {
		t.Fatal(err)
	}
	return resolved
}

func TestRunInStartsInTheGivenDirectory(t *testing.T) { // mutation: dropping cmd.Dir runs in the caller's directory instead
	dir := t.TempDir()
	caller := t.TempDir()
	t.Chdir(caller)
	prefix := filepath.Join(t.TempDir(), "run")
	got := runGateIn(t, prefix, "30s", dir, helperArgs("probe")...)
	if got.code != 0 || got.errOut != "" {
		t.Fatalf("code=%d stderr=%q", got.code, got.errOut)
	}
	// Go's exec hands the child PWD=<dir> (the gate leaves the environment
	// inherited), so the child's os.Getwd returns dir exactly as given.
	if text := readFile(t, prefix+".stdout"); !strings.Contains(text, "cwd="+dir+"\n") {
		t.Fatalf("stdout %q, want it to contain the working directory %s", text, dir)
	}
	if want := commandCwd(t, prefix); want != dir {
		t.Fatalf("command.json cwd %q, want %q", want, dir)
	}
}

func TestRunInEmptyDirIsRun(t *testing.T) { // mutation: an empty dir refuses instead of falling back to the caller's directory
	dir := t.TempDir()
	t.Chdir(dir)
	prefix := filepath.Join(t.TempDir(), "run")
	got := runGateIn(t, prefix, "30s", "", helperArgs("probe")...)
	if got.code != 0 || got.errOut != "" {
		t.Fatalf("code=%d stderr=%q", got.code, got.errOut)
	}
	wantCwd, _ := os.Getwd()
	if text := readFile(t, prefix+".stdout"); !strings.Contains(text, "cwd="+wantCwd+"\n") {
		t.Fatalf("stdout %q, want it to contain cwd=%s", text, wantCwd)
	}
	if want := commandCwd(t, prefix); want != wantCwd {
		t.Fatalf("command.json cwd %q, want %q", want, wantCwd)
	}
}

func TestRunInMissingDirDoesNotStart(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "no-such-dir")
	prefix := filepath.Join(t.TempDir(), "run")
	got := runGateIn(t, prefix, "30s", missing, helperArgs("probe")...)
	if got.code != 125 {
		t.Fatalf("code=%d stdout=%q stderr=%q", got.code, got.out, got.errOut)
	}
	res := readResult(t, prefix)
	if res.PID != 0 || res.StartError == "" || res.WaitJoined || res.ContextExpired {
		t.Fatalf("result = %+v", res)
	}
}

// TestRunStillStartsInTheCallersDirectory keeps Run's contract: with no dir
// the program runs in the caller's own working directory, as before SOH-587.
func TestRunStillStartsInTheCallersDirectory(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	prefix := filepath.Join(t.TempDir(), "run")
	got := runGate(t, prefix, "30s", helperArgs("probe")...)
	if got.code != 0 || got.errOut != "" {
		t.Fatalf("code=%d stderr=%q", got.code, got.errOut)
	}
	wantCwd, _ := os.Getwd()
	if text := readFile(t, prefix+".stdout"); !strings.Contains(text, "cwd="+wantCwd+"\n") {
		t.Fatalf("stdout %q, want it to contain cwd=%s", text, wantCwd)
	}
	if want := commandCwd(t, prefix); want != wantCwd {
		t.Fatalf("command.json cwd %q, want %q", want, wantCwd)
	}
}
