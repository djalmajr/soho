package wait

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/briefverify"
	"github.com/djalmajr/soho/internal/gate"
	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/tasks"
	"github.com/djalmajr/soho/internal/worktask"
)

// E8: the wait hands the gate child the task number of the agent
// whose report is checked, through gate.QueueTaskEnvVar.
func TestQueueTaskVerifyHandsTaskToGateChild(t *testing.T) {
	resetVerifyConfigWarned(t)
	root := t.TempDir()
	sd := filepath.Join(root, "state")
	if err := os.MkdirAll(sd, 0o700); err != nil {
		t.Fatal(err)
	}
	work := filepath.Join(root, "work")
	if err := os.MkdirAll(work, 0o700); err != nil {
		t.Fatal(err)
	}
	env := platform.Env{
		"HC_TERMINAL_ID": "t1",
		"HOME":           filepath.Join(root, "home"),
		"XDG_STATE_HOME": filepath.Join(root, "xdg-state"),
	}
	worktask.Begin(env, tasks.BeginRequest{
		Holder: tasks.Holder{State: sd, Agent: "worker"},
		New:    tasks.New{Project: work, Title: "work"},
		Key:    "slice:x",
	}, "test", nil)
	current, found, err := tasks.Current(context.Background(), env, tasks.Holder{State: sd, Agent: "worker"})
	if err != nil || !found {
		t.Fatalf("fixture Current=%+v found=%v err=%v", current, found, err)
	}
	t.Setenv(gate.QueueTaskEnvVar, "999")
	runner := &fakeVerifyRunner{address: "addr-1"}
	installVerifyCoreServices(t, runner)
	child := verifyCorePath(verifyCoreCtx(), env)
	if child == nil {
		t.Fatal("verifyCorePath returned nil, want the Core child path")
	}
	verifies := []briefverify.Verify{{Line: 7, Command: "true", Expect: "exit", ExitCode: 0}}
	items, _ := runVerifyItems(sd, "worker", "Worktree: "+work+"\n", verifies, 1, child, verifyCoreCtx(), env, false)
	if len(items) != 1 {
		t.Fatalf("items=%d, want 1", len(items))
	}
	runner.mu.Lock()
	runs := runner.runs
	runner.mu.Unlock()
	if len(runs) != 1 {
		t.Fatalf("%d ChildRuns recorded, want 1", len(runs))
	}
	if runs[0].QueueTask != current.ID {
		t.Fatalf("child QueueTask=%d, want %d", runs[0].QueueTask, current.ID)
	}
	// A backend refuses the reserved names in Env, and with them the child.
	for name := range runs[0].Env {
		if strings.HasPrefix(name, "SOHO_") {
			t.Fatalf("child Env carries the reserved name %s", name)
		}
	}
	if got := platform.EnvFromOS().Get(gate.QueueTaskEnvVar); got != "999" {
		t.Fatalf("QueueTaskEnvVar after runVerifyItems=%q, want the previous value restored", got)
	}
}
