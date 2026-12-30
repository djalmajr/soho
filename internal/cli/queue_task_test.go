package cli

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/djalmajr/soho/internal/gate"
	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/queue"
	"github.com/djalmajr/soho/internal/tasks"
	"github.com/djalmajr/soho/internal/worktask"
)

// TestQueueTaskGateHelperPrint is the program a `soho gate` run
// below starts: it prints the handed task number.
func TestQueueTaskGateHelperPrint(t *testing.T) {
	if platform.EnvFromOS().Get("SOHO_QUEUE_TASK_GATE_HELPER") != "1" {
		t.Skip("only a program run by the gate task test")
	}
	_, _ = os.Stdout.WriteString(platform.EnvFromOS().Get(gate.QueueTaskEnvVar) + "\n")
}

// A worker-started `soho gate` hands the gate the worker's task
// number through the process environment.
func TestQueueTaskGateHandsTask(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("gate queue handling differs on Windows")
	}
	env, _, want := queueTaskFixture(t)
	env["HERDR_PANE_ID"] = "pane-1"
	t.Setenv("SOHO_QUEUE_TASK_GATE_HELPER", "1")
	prefix := filepath.Join(t.TempDir(), "run")
	code, _, errOut := runIn(t, []string{"gate", prefix, "1m", "--", os.Args[0], "-test.run=^TestQueueTaskGateHelperPrint$", "-test.count=1"}, env, t.TempDir())
	if code != 0 {
		t.Fatalf("gate code=%d stderr=%q", code, errOut)
	}
	data, err := os.ReadFile(prefix + ".stdout")
	if err != nil {
		t.Fatal(err)
	}
	first, _, _ := strings.Cut(string(data), "\n")
	if strings.TrimSpace(first) != strconv.FormatInt(want, 10) {
		t.Fatalf("gate child saw task %q, want %d", strings.TrimSpace(first), want)
	}
}

// queueTaskFixture creates a state folder with one roster row and a
// held task for that agent, returning the fixture env, the state
// folder and the task number.
func queueTaskFixture(t *testing.T) (platform.Env, string, int64) {
	t.Helper()
	env, cwd := commandFixture(t)
	sd := filepath.Join(t.TempDir(), "state")
	if err := os.MkdirAll(sd, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sd, "agents.tsv"), []byte("worker\tpane-1\tclaude\timplementer\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	env["SOHO_REGISTRY_DIR"] = sd
	worktask.Begin(env, tasks.BeginRequest{
		Holder: tasks.Holder{State: sd, Agent: "worker"},
		New:    tasks.New{Project: cwd, Title: "work"},
		Key:    "slice:x",
	}, "test", nil)
	current, found, err := tasks.Current(context.Background(), env, tasks.Holder{State: sd, Agent: "worker"})
	if err != nil || !found {
		t.Fatalf("fixture Current=%+v found=%v err=%v", current, found, err)
	}
	return env, sd, current.ID
}

func TestQueueTaskForEnvLegacyPane(t *testing.T) {
	env, _, want := queueTaskFixture(t)
	env["HERDR_PANE_ID"] = "pane-1"
	if got := queueTaskForEnv(env); got != want {
		t.Fatalf("queueTaskForEnv legacy pane=%d, want %d", got, want)
	}
	// The orchestrator's pane is not in the roster.
	env["HERDR_PANE_ID"] = "pane-orchestrator"
	if got := queueTaskForEnv(env); got != 0 {
		t.Fatalf("queueTaskForEnv unknown pane=%d, want 0", got)
	}
	// No registry destination, no task.
	delete(env, "SOHO_REGISTRY_DIR")
	if got := queueTaskForEnv(env); got != 0 {
		t.Fatalf("queueTaskForEnv without registry=%d, want 0", got)
	}
	env["SOHO_REGISTRY_DIR"] = "relative/state"
	if got := queueTaskForEnv(env); got != 0 {
		t.Fatalf("queueTaskForEnv relative registry=%d, want 0", got)
	}
}

// E3: with no SOHO_REGISTRY_DIR there is no task, even when the
// caller's default state folder has a roster row and a held task.
func TestQueueTaskForEnvNoRegistryNoTask(t *testing.T) {
	env, _, want := queueTaskFixture(t)
	defaultSD := env["SOHO_DIR"]
	if err := os.WriteFile(filepath.Join(defaultSD, "agents.tsv"), []byte("worker\tpane-1\tclaude\timplementer\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	worktask.Begin(env, tasks.BeginRequest{
		Holder: tasks.Holder{State: defaultSD, Agent: "worker"},
		New:    tasks.New{Project: t.TempDir(), Title: "work"},
		Key:    "slice:default",
	}, "test", nil)
	env["HERDR_PANE_ID"] = "pane-1"
	if got := queueTaskForEnv(env); got != want {
		t.Fatalf("precondition queueTaskForEnv=%d, want %d", got, want)
	}
	delete(env, "SOHO_REGISTRY_DIR")
	env["HERDR_PANE_ID"] = "pane-1"
	if got := queueTaskForEnv(env); got != 0 {
		t.Fatalf("queueTaskForEnv without registry=%d, want 0 (no fallback to the default state folder)", got)
	}
}

func TestQueueTaskForEnvNativeAgent(t *testing.T) {
	env, _, want := queueTaskFixture(t)
	env["SOHO_TRANSPORT"] = "hc"
	env["SOHO_AGENT"] = "worker"
	if got := queueTaskForEnv(env); got != want {
		t.Fatalf("queueTaskForEnv hc agent=%d, want %d", got, want)
	}
	// On native Core the pane alone does not name the agent.
	env["SOHO_AGENT"] = "unknown"
	env["HERDR_PANE_ID"] = "pane-1"
	if got := queueTaskForEnv(env); got != 0 {
		t.Fatalf("queueTaskForEnv hc with pane only=%d, want 0", got)
	}
}

func TestQueueTaskBuildQueueRunConfigGivesTask(t *testing.T) {
	env, _, want := queueTaskFixture(t)
	env["HERDR_PANE_ID"] = "pane-1"
	cfg, code := buildQueueRunConfig(env)
	if code != 0 {
		t.Fatalf("buildQueueRunConfig code=%d", code)
	}
	if cfg.Task == nil {
		t.Fatal("buildQueueRunConfig Task is nil, want the caller lookup")
	}
	if got := cfg.Task(); got != want {
		t.Fatalf("cfg.Task()=%d, want %d", got, want)
	}
}

// E1/E2 end to end: a worker's `queue run` enters the line with its
// task number, observed in the waiting ticket while a holder blocks
// the only slot; without the worker environment it enters with none.
func TestQueueTaskRunEntersLineWithTask(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("queue is not supported on Windows")
	}
	env, _, want := queueTaskFixture(t)
	env["HERDR_PANE_ID"] = "pane-1"
	qdir := filepath.Join(t.TempDir(), "queue")
	writeConfigFile(t, platform.UserConfigPath(platform.Current(), env),
		"queue_dir="+qdir+"\nqueue_slots=1\nqueue_pressure_wait_minutes=0\n")
	// Hold the only slot so the run below waits.
	o := queue.Options{Dir: qdir, Slots: 1, Env: env}
	blocker, err := queue.EnqueueWith(o, queue.PriorityNormal, "blocker", "proj", queue.EnqueueSpec{})
	if err != nil {
		t.Fatal(err)
	}
	hold, err := queue.Acquire(context.Background(), o, blocker, 10*time.Millisecond, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = hold.Release() }()

	type result struct {
		code int
		err  string
	}
	done := make(chan result, 1)
	go func() {
		code, _, errOut := runIn(t, []string{"queue", "run", "--max-wait", "10s", "--", "true"}, env, t.TempDir())
		done <- result{code, errOut}
	}()
	deadline := time.Now().Add(10 * time.Second)
	seen := false
	for time.Now().Before(deadline) {
		entries, _ := os.ReadDir(filepath.Join(qdir, "waiting"))
		for _, e := range entries {
			data, _ := os.ReadFile(filepath.Join(qdir, "waiting", e.Name()))
			if strings.Contains(string(data), `"task":`+strconv.FormatInt(want, 10)) {
				seen = true
			}
		}
		if seen {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	_ = hold.Release()
	res := <-done
	if !seen {
		t.Fatalf("waiting ticket never carried task %d; run code=%d err=%q", want, res.code, res.err)
	}
	if res.code != 0 {
		t.Fatalf("queue run code=%d err=%q, want 0 after the slot freed", res.code, res.err)
	}
}

// A `soho queue run` inside a Verify: line has the task that the check handed
// to its gate; the task of a worker that calls comes first.
func TestQueueTaskForEnvHandedByACheck(t *testing.T) {
	env, _, want := queueTaskFixture(t)
	env[gate.QueueTaskEnvVar] = "4242"
	if got := queueTaskForEnv(env); got != 4242 {
		t.Fatalf("below a check = %d, want the handed 4242", got)
	}
	env["HERDR_PANE_ID"] = "pane-1"
	if got := queueTaskForEnv(env); got != want {
		t.Fatalf("a worker below a check = %d, want its own %d", got, want)
	}
	delete(env, "HERDR_PANE_ID")
	env[gate.QueueTaskEnvVar] = "-3"
	if got := queueTaskForEnv(env); got != 0 {
		t.Fatalf("a wrong handed value = %d, want 0", got)
	}
}

// A worker of the roster with no task of its own keeps the handed number.
func TestQueueTaskForEnvHandedToWorkerWithoutTask(t *testing.T) {
	env, sd, _ := queueTaskFixture(t)
	env["HERDR_PANE_ID"] = "pane-1"
	worktask.End(env, tasks.Holder{State: sd, Agent: "worker"}, true, nil)
	env[gate.QueueTaskEnvVar] = "4242"
	if got := queueTaskForEnv(env); got != 4242 {
		t.Fatalf("worker without a task below a check = %d, want 4242", got)
	}
}
