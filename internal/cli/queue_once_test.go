package cli

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/platform"
)

func TestQueueOnceCLI(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("queue is not supported on Windows")
	}
	env, cwd := commandFixture(t)
	queueDir := filepath.Join(t.TempDir(), "queue")
	writeConfigFile(t, platform.UserConfigPath(platform.Current(), env),
		"queue_dir="+queueDir+"\nqueue_slots=1\nqueue_pressure_wait_minutes=0\n")
	if err := os.WriteFile(filepath.Join(cwd, "a.txt"), []byte("a\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command("git", "add", "a.txt").CombinedOutput(); err != nil {
		t.Fatalf("git add: %s: %v", out, err)
	}
	if out, err := exec.Command("git", "commit", "-q", "-m", "initial").CombinedOutput(); err != nil {
		t.Fatalf("git commit: %s: %v", out, err)
	}
	marker := filepath.Join(t.TempDir(), "runs.txt")
	script := "echo run >> " + marker + "; exit 0"
	code, _, errOut := runIn(t, []string{"queue", "run", "--once", "--label", "once-cli", "--", "sh", "-c", script}, env, cwd)
	if code != 0 {
		t.Fatalf("first queue --once code=%d err=%q", code, errOut)
	}
	if data, _ := os.ReadFile(marker); string(data) != "run\n" {
		t.Fatalf("marker after first=%q, want one run", data)
	}
	// Second call: the pre-line pass answers, and so does plain
	// `soho once` on the same key.
	code, out, errOut := runIn(t, []string{"queue", "run", "--once", "--label", "once-cli", "--", "sh", "-c", script}, env, cwd)
	if code != 0 || !strings.Contains(out, "already passed on this content") {
		t.Fatalf("second queue --once code=%d out=%q err=%q, want the once line", code, out, errOut)
	}
	if data, _ := os.ReadFile(marker); string(data) != "run\n" {
		t.Fatalf("marker after second=%q, want still one run", data)
	}
	code, out, errOut = runIn(t, []string{"once", "--", "sh", "-c", script}, env, cwd)
	if code != 0 || !strings.Contains(out+errOut, "already passed on this content") {
		t.Fatalf("plain once code=%d out=%q err=%q, want the same key's pass", code, out, errOut)
	}
	// A failing command is not recorded: it runs again.
	code, _, _ = runIn(t, []string{"queue", "run", "--once", "--label", "fail-cli", "--", "sh", "-c", "exit 3"}, env, cwd)
	if code != 3 {
		t.Fatalf("failing queue --once code=%d, want 3", code)
	}
	code, _, _ = runIn(t, []string{"queue", "run", "--once", "--label", "fail-cli", "--", "sh", "-c", "exit 3"}, env, cwd)
	if code != 3 {
		t.Fatalf("failing queue --once again code=%d, want 3 (no record)", code)
	}
	// --once with a command already `soho once` is a usage error.
	code, _, errOut = runIn(t, []string{"queue", "run", "--once", "--", "soho", "once", "--", "true"}, env, cwd)
	if code != 2 || !strings.Contains(errOut, "usage: soho queue run") {
		t.Fatalf("--once soho once code=%d err=%q, want usage at 2", code, errOut)
	}
	// Invalid --max-wait values exit 2.
	for _, v := range []string{"0", "500ms", "25h", "abc"} {
		code, _, errOut = runIn(t, []string{"queue", "run", "--max-wait", v, "--", "true"}, env, cwd)
		if code != 2 || !strings.Contains(errOut, "usage: soho queue run") {
			t.Fatalf("--max-wait %s code=%d err=%q, want usage at 2", v, code, errOut)
		}
	}
	// --short runs normally.
	code, _, errOut = runIn(t, []string{"queue", "run", "--short", "--label", "short-cli", "--", "true"}, env, cwd)
	if code != 0 {
		t.Fatalf("--short run code=%d err=%q, want 0", code, errOut)
	}
}
