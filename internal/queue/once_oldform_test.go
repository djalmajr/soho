//go:build !windows

package queue

import (
	"bytes"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/djalmajr/soho/internal/platform"
)

func TestOnceCommandMode(t *testing.T) {
	mode, cmd, ok := onceCommandMode([]string{"soho", "once", "--", "sh", "-c", "x"})
	if !ok || mode != "run" || strings.Join(cmd, " ") != "sh -c x" {
		t.Fatalf("plain mode=%s cmd=%v ok=%v", mode, cmd, ok)
	}
	mode, cmd, ok = onceCommandMode([]string{"/usr/bin/soho", "once", "--check", "--json", "--", "go", "test"})
	if !ok || mode != "check" || strings.Join(cmd, " ") != "go test" {
		t.Fatalf("check mode=%s cmd=%v ok=%v", mode, cmd, ok)
	}
	mode, _, ok = onceCommandMode([]string{"soho", "once", "--again", "reason", "--", "true"})
	if !ok || mode != "again" {
		t.Fatalf("again mode=%s ok=%v", mode, ok)
	}
	if _, _, ok := onceCommandMode([]string{"soho", "once", "--", "true", "--check"}); !ok {
		t.Fatal("flags after -- are the command, not modes")
	}
	if _, _, ok := onceCommandMode([]string{"soho", "once"}); ok {
		t.Fatal("no -- separator: want not ok")
	}
	if _, _, ok := onceCommandMode([]string{"true"}); ok {
		t.Fatal("not a soho once command")
	}
}

// writeSohoShim puts a `soho` shim on PATH that skips its flags
// and execs the command after `--`, so a `queue run -- soho once`
// test runs a real payload without the once package.
func writeSohoShim(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	script := "#!/bin/sh\nwhile [ $# -gt 0 ]; do\n  if [ \"$1\" = \"--\" ]; then shift; break; fi\n  shift\ndone\nexec \"$@\"\n"
	if err := os.WriteFile(filepath.Join(dir, "soho"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestOnceOldFormMeasureRules(t *testing.T) {
	qdir, _ := queueDir(t)
	p := projectDir(t)
	shim := writeSohoShim(t)
	env := platform.EnvFromOS()
	env["SOHO_QUEUE_POLL_MS"] = "50"
	env["PATH"] = shim + string(os.PathListSeparator) + env["PATH"]
	marker := filepath.Join(t.TempDir(), "runs.txt")
	runOnce := func(args []string, reuse bool) int {
		var calls atomic.Int32
		lookup := func(_ []string, _ string, _ platform.Env, stdout, _ io.Writer) bool {
			calls.Add(1)
			if reuse {
				_, _ = io.WriteString(stdout, "line of the look-up\n")
			}
			return reuse
		}
		cfg := RunConfig{Dir: qdir, Slots: 1, Env: env, Cwd: p, OnceLookup: lookup}
		var out, errBuf bytes.Buffer
		code := Run(args, cfg, &out, &errBuf)
		// The command itself says that it reuses a pass.
		if strings.Contains(out.String(), "line of the look-up") {
			t.Fatalf("stdout=%q, want nothing from the look-up", out.String())
		}
		return code
	}
	weightRuns := func() int {
		// Label is the base of argv[0] when --label is absent;
		// the runs below pass --label old-lbl.
		return len(readWeightRuns(t, qdir, resolveRepoPath(p), "old-lbl"))
	}
	payload := []string{"sh", "-c", "echo run >> " + marker}
	// First run: lookup misses, the shim runs the payload and the
	// run is measured.
	code := runOnce(append([]string{"run", "--label", "old-lbl", "--", filepath.Join(shim, "soho"), "once", "--"}, payload...), false)
	if code != 0 || weightRuns() != 1 {
		t.Fatalf("first old-form code=%d weightRuns=%d, want 0 and 1", code, weightRuns())
	}
	// Reuse at the turn: runs as today, not measured.
	code = runOnce(append([]string{"run", "--label", "old-lbl", "--", filepath.Join(shim, "soho"), "once", "--"}, payload...), true)
	if code != 0 || weightRuns() != 1 {
		t.Fatalf("reuse old-form code=%d weightRuns=%d, want 0 and still 1", code, weightRuns())
	}
	// --check is never measured.
	code = runOnce(append([]string{"run", "--label", "old-lbl", "--", filepath.Join(shim, "soho"), "once", "--check", "--"}, payload...), false)
	if code != 0 || weightRuns() != 1 {
		t.Fatalf("--check code=%d weightRuns=%d, want 0 and still 1", code, weightRuns())
	}
	// --again always measures.
	code = runOnce(append([]string{"run", "--label", "old-lbl", "--", filepath.Join(shim, "soho"), "once", "--again", "why", "--"}, payload...), true)
	if code != 0 || weightRuns() != 2 {
		t.Fatalf("--again code=%d weightRuns=%d, want 0 and 2", code, weightRuns())
	}
	// --list is never measured.
	code = runOnce(append([]string{"run", "--label", "old-lbl", "--", filepath.Join(shim, "soho"), "once", "--list", "--"}, payload...), false)
	if code != 0 || weightRuns() != 2 {
		t.Fatalf("--list code=%d weightRuns=%d, want 0 and still 2", code, weightRuns())
	}
	if data, _ := os.ReadFile(marker); strings.Count(string(data), "run\n") != 5 {
		t.Fatalf("marker=%q, want 5 payload runs (shim runs the command each time)", data)
	}
}

func TestOnceCommandModeShapes(t *testing.T) {
	for _, tc := range []struct {
		argv, mode, cmd string
		ok              bool
	}{
		{"soho once -- go test", "run", "go test", true},
		{"/x/soho once --check --json -- go test", "check", "go test", true},
		{"soho once --again why -- go test", "again", "go test", true},
		{"soho once --list", "list", "", true},
		{"soho once --", "", "", false},
		{"soho once", "", "", false},
		{"soho wait x", "", "", false},
		{"go test", "", "", false},
	} {
		mode, cmd, ok := onceCommandMode(strings.Fields(tc.argv))
		if ok != tc.ok || (ok && mode != tc.mode) || strings.Join(cmd, " ") != tc.cmd {
			t.Errorf("%q = %q %q %v, want %q %q %v", tc.argv, mode, cmd, ok, tc.mode, tc.cmd, tc.ok)
		}
	}
}

func TestNestedOnceRecordsPass(t *testing.T) {
	bin := buildSohoBinaryForQueueTest(t)
	// Stable XDG_STATE_HOME across the two outer runs so both
	// `soho once` calls share one record directory.
	stateHome := t.TempDir()
	qdir, _ := queueDir(t)
	p := gitRepoForQueueTest(t)
	marker := filepath.Join(t.TempDir(), "nested.txt")
	runOuter := func() (int, string) {
		proc := startQueueRunEnv(t, p, qdir, 1, []string{"TEST_SOHO_BIN=" + bin, "XDG_STATE_HOME=" + stateHome}, nil,
			append([]string{"run", "--label", "nested-outer"}, append([]string{"--"}, payloadArgv("nested-once", "1", marker)...)...)...)
		return proc.waitCode(t), proc.stderr()
	}
	if code, errOut := runOuter(); code != 0 {
		t.Fatalf("first nested --once code=%d stderr=%q", code, errOut)
	}
	if data, _ := os.ReadFile(marker); string(data) != "run\n" {
		t.Fatalf("marker after first=%q, want one run", data)
	}
	code, errOut := runOuter()
	if code != 0 {
		t.Fatalf("second nested --once code=%d stderr=%q", code, errOut)
	}
	if data, _ := os.ReadFile(marker); string(data) != "run\n" {
		t.Fatalf("marker after second=%q, want still one run (pass recorded, reused)", data)
	}
}
