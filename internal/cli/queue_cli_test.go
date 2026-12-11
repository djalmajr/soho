package cli

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/platform"
)

// E9: CLI wiring — help block, NOWRITE refusal, bare/unknown subcommands.
func TestQueueCLIHelpAndRefusals(t *testing.T) {
	env, cwd := commandFixture(t)

	code, out, errOut := runIn(t, []string{"queue", "--help"}, env, cwd)
	if code != 0 || errOut != "" {
		t.Fatalf("queue --help code=%d err=%q, want 0 silent stderr", code, errOut)
	}
	if !strings.Contains(out, "soho queue run [--priority release|e2e|normal] [--label <text>] -- <command> [args…]") {
		t.Fatalf("queue --help out=%q, want the queue usage block", out)
	}
	if !strings.HasPrefix(out, "  soho queue run ") {
		t.Fatalf("queue --help out=%q, want only the queue usage block", out)
	}

	code, helpOut, errOut := runIn(t, []string{"help", "queue"}, env, cwd)
	if code != 0 || helpOut != out || errOut != "" {
		t.Fatalf("help queue code=%d out=%q err=%q, want the same block as queue --help", code, helpOut, errOut)
	}

	nowrite := platform.Env{}
	for k, v := range env {
		nowrite[k] = v
	}
	nowrite["SOHO_NOWRITE"] = "1"
	code, out, errOut = runIn(t, []string{"queue", "run", "--", "true"}, nowrite, cwd)
	if code != 2 || !strings.Contains(errOut, "SOHO_NOWRITE=1 is read-only") {
		t.Fatalf("NOWRITE queue run code=%d out=%q err=%q, want the generic refusal at 2", code, out, errOut)
	}

	code, _, errOut = runIn(t, []string{"queue"}, env, cwd)
	if code != 2 || !strings.Contains(errOut, "usage: soho queue run") {
		t.Fatalf("bare queue code=%d err=%q, want usage at 2", code, errOut)
	}

	code, _, errOut = runIn(t, []string{"queue", "status"}, env, cwd)
	if code != 2 || !strings.Contains(errOut, "usage: soho queue run") {
		t.Fatalf("queue status (slice 3) code=%d err=%q, want unknown-subcommand usage at 2", code, errOut)
	}
}

// E8: machine keys — user file only, honored, validated, shown by get.
func TestQueueMachineKeys(t *testing.T) {
	env, cwd := commandFixture(t)
	userFile := platform.UserConfigPath(platform.Current(), env)
	queueDir := filepath.Join(t.TempDir(), "myqueue")
	writeConfigFile(t, userFile, "queue_dir="+queueDir+"\nqueue_slots=2\nqueue_aging_minutes=7\n")
	writeConfigFile(t, filepath.Join(cwd, ".agents", "soho.conf"), "queue_dir=/project/ignored\nqueue_slots=9\nqueue_aging_minutes=99\n")

	for key, want := range map[string]string{
		"queue_dir":           queueDir + "\n",
		"queue_slots":         "2\n",
		"queue_aging_minutes": "7\n",
	} {
		code, out, errOut := runIn(t, []string{"config", "get", key}, env, cwd)
		if code != 0 || out != want || errOut != "" {
			t.Fatalf("config get %s code=%d out=%q err=%q, want %q from the user file", key, code, out, errOut, want)
		}
	}

	if runtime.GOOS != "windows" {
		// The user values are honored: the run creates its queue in
		// queue_dir (the project queue_dir is ignored) and runs.
		code, out, errOut := runIn(t, append([]string{"queue", "run", "--label", "cli-machine"}, append([]string{"--"}, gateProgram()...)...), env, cwd)
		if code != 0 {
			t.Fatalf("queue run with user machine keys code=%d out=%q err=%q", code, out, errOut)
		}
		if !strings.Contains(errOut, "running cli-machine (priority normal)") {
			t.Fatalf("queue run stderr=%q, want the running line", errOut)
		}
		if info, err := os.Stat(filepath.Join(queueDir, "waiting")); err != nil || !info.IsDir() {
			t.Fatalf("user queue_dir %s/waiting: info=%v err=%v, want a created queue dir", queueDir, info, err)
		}
	}

	// Invalid user values exit 2 naming the key.
	writeConfigFile(t, userFile, "queue_slots=0\n")
	code, _, errOut := runIn(t, []string{"queue", "run", "--", "true"}, env, cwd)
	if code != 2 || !strings.Contains(errOut, "queue_slots") {
		t.Fatalf("queue run with queue_slots=0 code=%d err=%q, want 2 naming queue_slots", code, errOut)
	}
	writeConfigFile(t, userFile, "queue_dir=relative/queue\n")
	code, _, errOut = runIn(t, []string{"queue", "run", "--", "true"}, env, cwd)
	if code != 2 || !strings.Contains(errOut, "queue_dir") {
		t.Fatalf("queue run with relative queue_dir code=%d err=%q, want 2 naming queue_dir", code, errOut)
	}
	writeConfigFile(t, userFile, "queue_aging_minutes=-1\n")
	code, _, errOut = runIn(t, []string{"queue", "run", "--", "true"}, env, cwd)
	if code != 2 || !strings.Contains(errOut, "queue_aging_minutes") {
		t.Fatalf("queue run with queue_aging_minutes=-1 code=%d err=%q, want 2 naming the key", code, errOut)
	}

	// Defaults when the user file carries no queue keys.
	if err := os.Remove(userFile); err != nil {
		t.Fatal(err)
	}
	for key, want := range map[string]string{
		"queue_dir":           "\n",
		"queue_slots":         "1\n",
		"queue_aging_minutes": "60\n",
	} {
		code, out, errOut := runIn(t, []string{"config", "get", key}, env, cwd)
		if code != 0 || out != want || errOut != "" {
			t.Fatalf("config get %s (defaults) code=%d out=%q err=%q, want %q", key, code, out, errOut, want)
		}
	}

	// config set refuses invalid values and accepts valid ones.
	code, _, errOut = runIn(t, []string{"config", "set", "queue_slots=0"}, env, cwd)
	if code != 2 {
		t.Fatalf("config set queue_slots=0 code=%d err=%q, want refusal at 2", code, errOut)
	}
	code, _, errOut = runIn(t, []string{"config", "set", "queue_slots=3"}, env, cwd)
	if code != 0 {
		t.Fatalf("config set queue_slots=3 code=%d err=%q, want accepted", code, errOut)
	}
}
