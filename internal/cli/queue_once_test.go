package cli

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/once"
	"github.com/djalmajr/soho/internal/platform"
)

func TestQueueOnceCLI(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("queue is not supported on Windows")
	}
	env, cwd := commandFixture(t)
	bin := buildSohoBinaryForTest(t, t.TempDir(), env)
	queueDir := filepath.Join(t.TempDir(), "queue")
	writeConfigFile(t, platform.UserConfigPath(platform.Current(), env),
		"queue_dir="+queueDir+"\nqueue_slots=1\nqueue_pressure_wait_minutes=0\n")
	if err := os.WriteFile(filepath.Join(cwd, "a.txt"), []byte("a\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"add", "a.txt"}, {"commit", "-q", "-m", "initial"}} {
		// The host may have no author for a commit.
		git := exec.Command("git", append([]string{"-c", "user.name=test", "-c", "user.email=test@example.invalid"}, args...)...)
		git.Dir = cwd
		if out, err := git.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %s: %v", args, out, err)
		}
	}
	runBin := func(args ...string) (int, string, string) {
		t.Helper()
		cmd := exec.Command(bin, args...)
		cmd.Dir = cwd
		cmd.Env = env.List()
		var out, errBuf bytes.Buffer
		cmd.Stdout = &out
		cmd.Stderr = &errBuf
		err := cmd.Run()
		if err == nil {
			return 0, out.String(), errBuf.String()
		}
		var exitErr *exec.ExitError
		if strings.Contains(err.Error(), "exit status") {
			_ = exitErr
			return cmd.ProcessState.ExitCode(), out.String(), errBuf.String()
		}
		t.Fatalf("running %v: %v", args, err)
		return -1, "", ""
	}
	marker := filepath.Join(t.TempDir(), "runs.txt")
	script := "echo run >> " + marker + "; exit 0"
	code, _, errOut := runBin("queue", "run", "--once", "--label", "once-cli", "--", "sh", "-c", script)
	if code != 0 {
		t.Fatalf("first queue --once code=%d err=%q", code, errOut)
	}
	if data, _ := os.ReadFile(marker); string(data) != "run\n" {
		t.Fatalf("marker after first=%q, want one run", data)
	}
	code, out, errOut := runBin("queue", "run", "--once", "--label", "once-cli", "--", "sh", "-c", script)
	if code != 0 || !strings.Contains(out, "already passed on this content") {
		t.Fatalf("second queue --once code=%d out=%q err=%q, want the once line", code, out, errOut)
	}
	if data, _ := os.ReadFile(marker); string(data) != "run\n" {
		t.Fatalf("marker after second=%q, want still one run", data)
	}
	code, out, errOut = runBin("once", "--", "sh", "-c", script)
	if code != 0 || !strings.Contains(out+errOut, "already passed on this content") {
		t.Fatalf("plain once code=%d out=%q err=%q, want the same key's pass", code, out, errOut)
	}
	// A failing command is not recorded: it runs again.
	code, _, _ = runBin("queue", "run", "--once", "--label", "fail-cli", "--", "sh", "-c", "exit 3")
	if code != 3 {
		t.Fatalf("failing queue --once code=%d, want 3", code)
	}
	code, _, _ = runBin("queue", "run", "--once", "--label", "fail-cli", "--", "sh", "-c", "exit 3")
	if code != 3 {
		t.Fatalf("failing queue --once again code=%d, want 3 (no record)", code)
	}
	// F1.1: a command that does not exist ends 125.
	code, _, _ = runBin("queue", "run", "--once", "--label", "no-such", "--", "soho-no-such-program-xyz")
	if code != 125 {
		t.Fatalf("nonexistent command code=%d, want 125", code)
	}
	// F1.1: an argument with spaces and `--` as an argument go as a
	// list, never through a shell.
	spaced := filepath.Join(t.TempDir(), "runs spaced.txt")
	code, _, errOut = runBin("queue", "run", "--once", "--label", "spaced", "--", "sh", "-c", "echo run >> \"$1\"", "sh", spaced, "--")
	if code != 0 {
		t.Fatalf("spaced argument code=%d err=%q", code, errOut)
	}
	if data, _ := os.ReadFile(spaced); string(data) != "run\n" {
		t.Fatalf("spaced marker=%q, want one run", data)
	}
	// --once with a command already `soho once` is a usage error.
	code, _, errOut = runBin("queue", "run", "--once", "--", "soho", "once", "--", "true")
	if code != 2 || !strings.Contains(errOut, "usage: soho queue run") {
		t.Fatalf("--once soho once code=%d err=%q, want usage at 2", code, errOut)
	}
	// Invalid --max-wait values exit 2.
	for _, v := range []string{"0", "500ms", "25h", "abc"} {
		code, _, errOut = runBin("queue", "run", "--max-wait", v, "--", "true")
		if code != 2 || !strings.Contains(errOut, "usage: soho queue run") {
			t.Fatalf("--max-wait %s code=%d err=%q, want usage at 2", v, code, errOut)
		}
	}
	// --short runs normally.
	code, _, errOut = runBin("queue", "run", "--short", "--label", "short-cli", "--", "true")
	if code != 0 {
		t.Fatalf("--short run code=%d err=%q, want 0", code, errOut)
	}
}

func TestQueueOnceLookupSilent(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("queue is not supported on Windows")
	}
	env, cwd := commandFixture(t)
	var out, errBuf bytes.Buffer
	if queueOnceLookup([]string{"sh", "-c", "true"}, cwd, env, &out, &errBuf) {
		t.Fatal("lookup without a record: want miss")
	}
	if out.String() != "" || errBuf.String() != "" {
		t.Fatalf("miss wrote out=%q err=%q, want silent on both streams", out.String(), errBuf.String())
	}
	if code := once.Run(once.Options{Env: env, Cwd: cwd, Stdout: &out, Stderr: &errBuf, Argv: []string{"sh", "-c", "true"}, MaxAgeDays: once.DefaultMaxAgeDays, AllowWrite: true}); code != 0 {
		t.Fatalf("seeding once run code=%d", code)
	}
	out.Reset()
	errBuf.Reset()
	if !queueOnceLookup([]string{"sh", "-c", "true"}, cwd, env, &out, &errBuf) {
		t.Fatal("lookup after a pass: want hit")
	}
	if !strings.Contains(out.String(), "already passed on this content") || errBuf.String() != "" {
		t.Fatalf("hit out=%q err=%q, want the once line on stdout only", out.String(), errBuf.String())
	}
}
