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
	if !strings.Contains(out, "soho queue run [--priority release|e2e|normal] [--label <text>] [--max-hold <duration>] [--stop] [--lock <name>]... [--alone] [--parallel] [--memory <N>M|G] [--memory-max <N>M|G] [--cores <N>] [--short] [--max-wait <duration>] [--once] [--test] -- <command> [args…]") || !strings.Contains(out, "soho queue status [--json]") || !strings.Contains(out, "soho queue weights [--json]") {
		t.Fatalf("queue --help out=%q, want the queue usage block listing all forms", out)
	}
	// SOH-687: the CLI help (internal/cli/usage.go), not only
	// queue.QueueUsage, carries the background-foregrounding sentence.
	// In usage.go the sentence ends with ";" before "usage errors
	// exit 2" (QueueUsage ends it with "."), so assert the wording
	// without the trailing punctuation.
	const bgFgSentence = "A command started in the background keeps its own process group: bring it to the foreground before its turn if it reads the terminal"
	if !strings.Contains(out, bgFgSentence) {
		t.Fatalf("queue --help out=%q, want it to contain %q", out, bgFgSentence)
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
	if runtime.GOOS == "windows" {
		if code != 2 || !strings.Contains(errOut, "not supported on Windows") {
			t.Fatalf("windows bare queue code=%d err=%q, want unsupported at 2", code, errOut)
		}
	} else if code != 2 || !strings.Contains(errOut, "usage: soho queue run") {
		t.Fatalf("bare queue code=%d err=%q, want usage at 2", code, errOut)
	}

	code, out, errOut = runIn(t, []string{"queue", "status"}, env, cwd)
	if runtime.GOOS == "windows" {
		if code != 2 || !strings.Contains(errOut, "not supported on Windows") {
			t.Fatalf("windows queue status code=%d out=%q err=%q, want unsupported at 2", code, out, errOut)
		}
	} else if code != 0 || !strings.Contains(out, "free") || !strings.Contains(out, "waiting: none") {
		t.Fatalf("queue status code=%d out=%q err=%q, want the empty-queue view at 0", code, out, errOut)
	}
}

// E8: machine keys — user file only, honored, validated, shown by get.
func TestQueueMachineKeys(t *testing.T) {
	env, cwd := commandFixture(t)
	userFile := platform.UserConfigPath(platform.Current(), env)
	queueDir := filepath.Join(t.TempDir(), "myqueue")
	writeConfigFile(t, userFile, "queue_dir="+queueDir+"\nqueue_slots=2\nqueue_aging_minutes=7\nqueue_max_hold_minutes=5\nqueue_pressure_wait_minutes=0\n")
	writeConfigFile(t, filepath.Join(cwd, ".agents", "soho.conf"), "queue_dir=/project/ignored\nqueue_slots=9\nqueue_aging_minutes=99\nqueue_max_hold_minutes=99\n")

	for key, want := range map[string]string{
		"queue_dir":              queueDir + "\n",
		"queue_slots":            "2\n",
		"queue_aging_minutes":    "7\n",
		"queue_max_hold_minutes": "5\n",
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
	writeConfigFile(t, userFile, "queue_slots=-1\n")
	code, _, errOut := runIn(t, []string{"queue", "run", "--", "true"}, env, cwd)
	if code != 2 || !strings.Contains(errOut, "queue_slots") {
		t.Fatalf("queue run with queue_slots=-1 code=%d err=%q, want 2 naming queue_slots", code, errOut)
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
	writeConfigFile(t, userFile, "queue_max_hold_minutes=2000\n")
	code, _, errOut = runIn(t, []string{"queue", "run", "--", "true"}, env, cwd)
	if code != 2 || !strings.Contains(errOut, "queue_max_hold_minutes") {
		t.Fatalf("queue run with queue_max_hold_minutes=2000 code=%d err=%q, want 2 naming the key", code, errOut)
	}

	// Defaults when the user file carries no queue keys.
	if err := os.Remove(userFile); err != nil {
		t.Fatal(err)
	}
	for key, want := range map[string]string{
		"queue_dir":               "\n",
		"queue_slots":             "0\n",
		"queue_aging_minutes":     "60\n",
		"queue_max_hold_minutes":  "60\n",
		"queue_reserve_percent":   "20\n",
		"queue_start_gap_seconds": "30\n",
	} {
		code, out, errOut := runIn(t, []string{"config", "get", key}, env, cwd)
		if code != 0 || out != want || errOut != "" {
			t.Fatalf("config get %s (defaults) code=%d out=%q err=%q, want %q", key, code, out, errOut, want)
		}
	}

	// config set refuses invalid values and accepts valid ones.
	code, _, errOut = runIn(t, []string{"config", "set", "queue_slots=-1"}, env, cwd)
	if code != 2 {
		t.Fatalf("config set queue_slots=-1 code=%d err=%q, want refusal at 2", code, errOut)
	}
	code, _, errOut = runIn(t, []string{"config", "set", "queue_slots=0"}, env, cwd)
	if code != 0 {
		t.Fatalf("config set queue_slots=0 code=%d err=%q, want accepted", code, errOut)
	}
	code, _, errOut = runIn(t, []string{"config", "set", "queue_slots=3"}, env, cwd)
	if code != 0 {
		t.Fatalf("config set queue_slots=3 code=%d err=%q, want accepted", code, errOut)
	}
}

// TestQueueLockUsageErrors: bad lock names, too many locks and
// --lock without a value exit 2 with usage; valid forms run.
func TestQueueLockUsageErrors(t *testing.T) {
	env, cwd := commandFixture(t)
	queueDir := filepath.Join(t.TempDir(), "queue")
	writeConfigFile(t, platform.UserConfigPath(platform.Current(), env), "queue_dir="+queueDir+"\nqueue_pressure_wait_minutes=0\n")
	if runtime.GOOS == "windows" {
		for _, args := range [][]string{
			{"queue", "run", "--lock", "Bad", "--", "true"},
			{"queue", "run", "--alone", "--", "true"},
		} {
			code, _, errOut := runIn(t, args, env, cwd)
			if code != 2 || !strings.Contains(errOut, "not supported on Windows") {
				t.Fatalf("windows %v code=%d err=%q, want unsupported at 2", args, code, errOut)
			}
		}
		return
	}
	many := []string{"queue", "run"}
	for i := 0; i < 9; i++ {
		many = append(many, "--lock", "l"+string(rune('a'+i)))
	}
	many = append(many, "--", "true")
	for _, args := range [][]string{
		{"queue", "run", "--lock", "Bad", "--", "true"},
		{"queue", "run", "--lock", "a/b", "--", "true"},
		{"queue", "run", "--lock"},
		many,
	} {
		code, _, errOut := runIn(t, args, env, cwd)
		if code != 2 || !strings.Contains(errOut, "usage: soho queue run") {
			t.Fatalf("%v code=%d err=%q, want usage at 2", args, code, errOut)
		}
	}
	code, _, errOut := runIn(t, []string{"queue", "run", "--lock", "port-9423", "--lock", "screen", "--alone", "--parallel", "--", "true"}, env, cwd)
	if code != 0 {
		t.Fatalf("valid lock/alone/parallel run code=%d err=%q, want 0", code, errOut)
	}
}

// E4/E5/E7: queue status under NOWRITE and on the hc transport, plus its
// usage errors. Status comes from the same user-config machine keys as
// run, so the fixture points queue_dir at a missing temp directory.
func TestQueueStatusNowriteHCAndUsage(t *testing.T) {
	if runtime.GOOS == "windows" {
		env, cwd := commandFixture(t)
		for _, args := range [][]string{{"queue", "status"}, {"queue", "status", "--json"}} {
			code, _, errOut := runIn(t, args, env, cwd)
			if code != 2 || !strings.Contains(errOut, "not supported on Windows") {
				t.Fatalf("windows %v code=%d err=%q, want unsupported at 2", args, code, errOut)
			}
		}
		return
	}
	env, cwd := commandFixture(t)
	queueDir := filepath.Join(t.TempDir(), "missing-queue")
	writeConfigFile(t, platform.UserConfigPath(platform.Current(), env), "queue_dir="+queueDir+"\nqueue_slots=2\n")

	clone := func(extra map[string]string) platform.Env {
		out := platform.Env{}
		for k, v := range env {
			out[k] = v
		}
		for k, v := range extra {
			out[k] = v
		}
		return out
	}

	// E4: NOWRITE admits both status forms; run keeps the generic refusal.
	nowrite := clone(map[string]string{"SOHO_NOWRITE": "1"})
	code, out, errOut := runIn(t, []string{"queue", "status"}, nowrite, cwd)
	if code != 0 || !strings.Contains(out, "waiting: none") {
		t.Fatalf("NOWRITE queue status code=%d out=%q err=%q, want 0", code, out, errOut)
	}
	code, out, errOut = runIn(t, []string{"queue", "status", "--json"}, nowrite, cwd)
	if code != 0 || !strings.Contains(out, `"slots":2`) || !strings.Contains(out, `"waiting":[]`) {
		t.Fatalf("NOWRITE queue status --json code=%d out=%q err=%q, want 0 with the empty JSON view", code, out, errOut)
	}
	code, _, errOut = runIn(t, []string{"queue", "run", "--", "true"}, nowrite, cwd)
	if code != 2 || !strings.Contains(errOut, "SOHO_NOWRITE=1 is read-only") {
		t.Fatalf("NOWRITE queue run code=%d err=%q, want the generic refusal at 2", code, errOut)
	}

	// E5: the hc transport admits status with no Herdr context.
	hc := clone(map[string]string{"SOHO_TRANSPORT": "hc"})
	code, out, errOut = runIn(t, []string{"queue", "status"}, hc, cwd)
	if code != 0 || !strings.Contains(out, "waiting: none") {
		t.Fatalf("hc queue status code=%d out=%q err=%q, want 0", code, out, errOut)
	}
	code, out, errOut = runIn(t, []string{"queue", "status", "--json"}, hc, cwd)
	if code != 0 || !strings.Contains(out, `"slots":2`) {
		t.Fatalf("hc queue status --json code=%d out=%q err=%q, want 0", code, out, errOut)
	}

	// E7: malformed status invocations exit 2 with usage.
	for _, args := range [][]string{{"queue", "status", "--bogus"}, {"queue", "status", "extra"}} {
		code, _, errOut = runIn(t, args, env, cwd)
		if code != 2 || !strings.Contains(errOut, "usage: soho queue") {
			t.Fatalf("%v code=%d err=%q, want usage at 2", args, code, errOut)
		}
	}

	// Status created nothing along the way.
	if _, err := os.Stat(queueDir); !os.IsNotExist(err) {
		t.Fatalf("queue dir %s after status: err=%v, want still absent", queueDir, err)
	}
}

// E6 (CLI level): --stop without an effective limit and invalid
// --max-hold values exit 2; the machine key gates --stop too.
func TestQueueMaxHoldCLIUsageErrors(t *testing.T) {
	env, cwd := commandFixture(t)
	queueDir := filepath.Join(t.TempDir(), "queue")
	writeConfigFile(t, platform.UserConfigPath(platform.Current(), env), "queue_dir="+queueDir+"\nqueue_max_hold_minutes=0\nqueue_pressure_wait_minutes=0\n")

	// Windows keeps exiting 2 for every queue form.
	if runtime.GOOS == "windows" {
		for _, args := range [][]string{
			{"queue", "run", "--stop", "--", "true"},
			{"queue", "run", "--max-hold", "abc", "--", "true"},
		} {
			code, _, errOut := runIn(t, args, env, cwd)
			if code != 2 || !strings.Contains(errOut, "not supported on Windows") {
				t.Fatalf("windows %v code=%d err=%q, want unsupported at 2", args, code, errOut)
			}
		}
		return
	}

	for _, args := range [][]string{
		{"queue", "run", "--stop", "--", "true"},
		{"queue", "run", "--max-hold", "25h", "--", "true"},
		{"queue", "run", "--max-hold", "abc", "--", "true"},
		{"queue", "run", "--max-hold", "0", "--stop", "--", "true"},
	} {
		code, _, errOut := runIn(t, args, env, cwd)
		if code != 2 || !strings.Contains(errOut, "usage: soho queue run") {
			t.Fatalf("%v code=%d err=%q, want usage at 2", args, code, errOut)
		}
	}
	// --stop with an explicit non-zero --max-hold is accepted and runs.
	code, _, errOut := runIn(t, []string{"queue", "run", "--max-hold", "1s", "--stop", "--", "true"}, env, cwd)
	if code != 0 {
		t.Fatalf("queue run --max-hold 1s --stop code=%d err=%q, want 0", code, errOut)
	}
}

// E6/E7 (CLI level): --memory and --cores usage errors exit 2 with
// the exact text; `queue weights` is read-only under SOHO_NOWRITE=1.
func TestQueueWeightsAndDeclaredUsage(t *testing.T) {
	env, cwd := commandFixture(t)
	queueDir := filepath.Join(t.TempDir(), "queue")
	writeConfigFile(t, platform.UserConfigPath(platform.Current(), env), "queue_dir="+queueDir+"\nqueue_pressure_wait_minutes=0\n")

	if runtime.GOOS == "windows" {
		for _, args := range [][]string{
			{"queue", "weights"},
			{"queue", "weights", "--json"},
			{"queue", "run", "--memory", "6", "--", "true"},
			{"queue", "run", "--memory-max", "6", "--", "true"},
		} {
			code, _, errOut := runIn(t, args, env, cwd)
			if code != 2 || !strings.Contains(errOut, "not supported on Windows") {
				t.Fatalf("windows %v code=%d err=%q, want unsupported at 2", args, code, errOut)
			}
		}
		return
	}

	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"queue", "run", "--memory", "6", "--", "true"}, `soho queue: invalid --memory "6": must be a whole number followed by M or G, from 1M to 1024G`},
		{[]string{"queue", "run", "--memory", "1025G", "--", "true"}, `soho queue: invalid --memory "1025G"`},
		{[]string{"queue", "run", "--cores", "1.25", "--", "true"}, `soho queue: invalid --cores "1.25"`},
		{[]string{"queue", "run", "--cores", "0", "--", "true"}, `soho queue: invalid --cores "0"`},
		{[]string{"queue", "run", "--memory"}, "soho queue: --memory needs a value"},
		{[]string{"queue", "run", "--memory-max", "6", "--", "true"}, `soho queue: invalid --memory-max "6": must be a whole number followed by M or G, from 1M to 1024G`},
		{[]string{"queue", "run", "--memory-max", "1025G", "--", "true"}, `soho queue: invalid --memory-max "1025G"`},
		{[]string{"queue", "run", "--memory-max"}, "soho queue: --memory-max needs a value"},
		{[]string{"queue", "run", "--memory", "2G", "--memory-max", "1G", "--", "true"}, "soho queue: --memory must not be above --memory-max"},
	} {
		code, _, errOut := runIn(t, tc.args, env, cwd)
		if code != 2 || !strings.Contains(errOut, tc.want) {
			t.Fatalf("%v code=%d err=%q, want 2 with %q", tc.args, code, errOut, tc.want)
		}
	}
	code, _, errOut := runIn(t, []string{"queue", "run", "--memory", "6G", "--cores", "1.5", "--", "true"}, env, cwd)
	if code != 0 {
		t.Fatalf("valid --memory/--cores run code=%d err=%q, want 0", code, errOut)
	}
	code, _, errOut = runIn(t, []string{"queue", "run", "--memory", "512M", "--memory-max", "1G", "--", "true"}, env, cwd)
	if code != 0 {
		t.Fatalf("valid --memory/--memory-max run code=%d err=%q, want 0", code, errOut)
	}

	nowrite := platform.Env{}
	for k, v := range env {
		nowrite[k] = v
	}
	nowrite["SOHO_NOWRITE"] = "1"
	code, out, errOut := runIn(t, []string{"queue", "weights"}, nowrite, cwd)
	if code != 0 || !strings.Contains(out, "REPOSITORY") {
		t.Fatalf("NOWRITE queue weights code=%d out=%q err=%q, want 0 with the header", code, out, errOut)
	}
	code, out, errOut = runIn(t, []string{"queue", "weights", "--json"}, nowrite, cwd)
	if code != 0 || !strings.Contains(out, `"schema":1`) || !strings.Contains(out, `"skipped":0`) || !strings.Contains(out, `"label":"true"`) {
		t.Fatalf("NOWRITE queue weights --json code=%d out=%q err=%q, want the measured true run listed", code, out, errOut)
	}
	code, _, errOut = runIn(t, []string{"queue", "weights", "--bogus"}, nowrite, cwd)
	if code != 2 || !strings.Contains(errOut, "usage: soho queue") {
		t.Fatalf("queue weights --bogus code=%d err=%q, want usage at 2", code, errOut)
	}
}
