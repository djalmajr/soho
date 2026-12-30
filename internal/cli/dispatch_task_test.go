package cli

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/djalmajr/soho/internal/kinds"
	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/tasks"
	"github.com/djalmajr/soho/internal/testutil/fakecli"
	"github.com/djalmajr/soho/internal/worktask"
)

func createDispatchTask(t *testing.T, env platform.Env, project, title, createdBy string, needs ...int64) int64 {
	t.Helper()
	store, err := tasks.Open(context.Background(), env, "test")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = store.Close() }()
	id, err := store.Create(context.Background(), tasks.New{Project: project, Title: title, CreatedBy: createdBy, Needs: needs})
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func getDispatchTask(t *testing.T, env platform.Env, id int64) tasks.Task {
	t.Helper()
	task, err := tasks.Get(context.Background(), env, id)
	if err != nil {
		t.Fatal(err)
	}
	return task
}

func takeDispatchTaskFor(t *testing.T, env platform.Env, id int64, holder tasks.Holder) tasks.Claim {
	t.Helper()
	store, err := tasks.Open(context.Background(), env, "test")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = store.Close() }()
	claim, err := store.Take(context.Background(), id, holder, 2*time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	return claim
}

func dispatchTaskSD(f *dispatchArrivalFixture) string {
	return filepath.Join(f.state, "ws")
}

// E1: a task in To do is handed to the worker by number: the number
// stays, no other task is made, and the queue sees it as the worker's
// current task.
func TestDispatchTaskHandsTodoTaskToWorker(t *testing.T) {
	f := newDispatchArrivalFixture(t, "idle", 1, 2, "", "0")
	id := createDispatchTask(t, f.env, f.root, "asked by another project", "asker")
	code, out, stderr := workerTaskDispatch(t, f, "worker", f.brief, "--no-wait", "--task", strconv.FormatInt(id, 10))
	if code != 0 {
		t.Fatalf("dispatch code=%d out=%s stderr=%s", code, out, stderr)
	}
	list := workerTaskList(t, f.env)
	if len(list) != 1 || list[0].ID != id {
		t.Fatalf("tasks = %+v, want only task %d", list, id)
	}
	task := list[0]
	if task.State != tasks.StateWorking || task.Holder != (tasks.Holder{State: dispatchTaskSD(f), Agent: "worker"}) {
		t.Fatalf("task = %+v, want working held by the worker", task)
	}
	if task.Title != "asked by another project" || task.CreatedBy != "asker" || task.Project != f.root {
		t.Fatalf("task = %+v, want the asker's title, creator and project kept", task)
	}
	raw, err := os.ReadFile(f.brief)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(raw)
	if want := "brief:" + hex.EncodeToString(sum[:]) + ":worker"; task.Key != want {
		t.Fatalf("key = %q, want %q", task.Key, want)
	}
	// The heavy queue reads the worker's current task from its
	// registry row: the handed task is that number.
	f.env["SOHO_REGISTRY_DIR"] = dispatchTaskSD(f)
	f.env["HERDR_PANE_ID"] = "w0test:p0a"
	if got := queueTaskForEnv(f.env); got != id {
		t.Fatalf("queueTaskForEnv = %d, want the handed task %d", got, id)
	}
}

// A task this session's @orchestrator already holds is moved to the
// worker with Reassign, then Begin takes it again: two new claim
// numbers over the one @orchestrator held.
func TestDispatchTaskAlreadyHeldByOrchestrator(t *testing.T) {
	f := newDispatchArrivalFixture(t, "idle", 1, 2, "", "0")
	id := createDispatchTask(t, f.env, f.root, "orchestrator's own", "orch")
	claim := takeDispatchTaskFor(t, f.env, id, tasks.Holder{State: dispatchTaskSD(f), Agent: "@orchestrator"})
	code, out, stderr := workerTaskDispatch(t, f, "worker", f.brief, "--no-wait", "--task", strconv.FormatInt(id, 10))
	if code != 0 {
		t.Fatalf("dispatch code=%d out=%s stderr=%s", code, out, stderr)
	}
	task := getDispatchTask(t, f.env, id)
	if task.Holder != (tasks.Holder{State: dispatchTaskSD(f), Agent: "worker"}) || task.Claim != claim.Number+2 {
		t.Fatalf("task = %+v, want the worker holding it at claim %d", task, claim.Number+2)
	}
	if list := workerTaskList(t, f.env); len(list) != 1 {
		t.Fatalf("tasks = %+v, want only the handed task", list)
	}
}

// E2: two sessions dispatch the same task at once, ten times: one
// sends, the other gives 17 and its worker gets nothing.
func TestDispatchTaskTwoSessionsRace(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("process race test on Unix")
	}
	f := newDispatchArrivalFixture(t, "idle", 1, 2, "", "0")
	repoRoot, err := filepath.EvalSymlinks(filepath.Join(packageDir, "..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(t.TempDir(), "soho")
	build := exec.Command("go", "build", "-o", bin, "./cmd/soho")
	build.Dir = repoRoot
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("go build: %s: %v", out, err)
	}
	// A second session state folder under the same state root and the
	// same database, with its own fake herdr and the same roster.
	sd2 := filepath.Join(f.state, "ws2")
	for _, dir := range []string{filepath.Join(sd2, "wait"), filepath.Join(sd2, "briefs"), filepath.Join(sd2, "reports")} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	roster, err := os.ReadFile(filepath.Join(f.state, "ws", "agents.tsv"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sd2, "agents.tsv"), roster, 0o600); err != nil {
		t.Fatal(err)
	}
	bin2 := t.TempDir()
	if _, err := fakecli.Install(t, bin2, "herdr", []fakecli.Rule{
		{Argv: []string{"agent", "list"}, ArgvPrefix: true, Stdout: `{"result":{"agents":[]}}`},
		{Argv: []string{"agent", "get", "worker"}, ArgvPrefix: true, Stdout: `{"result":{"agent":{"agent_status":"idle","state_change_seq":2}}}`},
		{Argv: []string{"agent", "read", "worker"}, ArgvPrefix: true},
		{Argv: []string{"agent", "prompt", "worker"}, ArgvPrefix: true, Stdout: `{"result":{"submitted":true}}`},
		{Argv: []string{"pane", "title"}, ArgvPrefix: true, Code: 1},
	}); err != nil {
		t.Fatal(err)
	}
	envSlice := func(workspace, path string) []string {
		out := make([]string, 0, len(f.env)+1)
		for k, v := range f.env {
			if k == "HERDR_WORKSPACE_ID" || k == "PATH" {
				continue
			}
			out = append(out, k+"="+v)
		}
		out = append(out, "HERDR_WORKSPACE_ID="+workspace, "PATH="+path+string(os.PathListSeparator)+f.env["PATH"], "SOHO_PROMPT_CHECK_SECONDS=0")
		return out
	}
	for round := 0; round < 10; round++ {
		id := createDispatchTask(t, f.env, f.root, "race", "orch")
		brief := filepath.Join(f.root, "race-brief.md")
		if err := os.WriteFile(brief, []byte("# Goal\n\nRace round "+strconv.Itoa(round)+".\n# Expected result\n\nObserved.\n# Owned files\n\nnone\n# Forbidden\n\nNo commit.\n# Report\n\ndone\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		codes := make([]int, 2)
		var wg sync.WaitGroup
		runOne := func(idx int, workspace, path string) {
			defer wg.Done()
			cmd := exec.Command(bin, "dispatch", "worker", brief, "--no-wait", "--task", strconv.FormatInt(id, 10))
			cmd.Dir = f.root
			cmd.Env = envSlice(workspace, path)
			_ = cmd.Run()
			codes[idx] = cmd.ProcessState.ExitCode()
		}
		wg.Add(2)
		go runOne(0, "ws", f.bin)
		go runOne(1, "ws2", bin2)
		wg.Wait()
		wins := 0
		for _, code := range codes {
			if code == 0 {
				wins++
			} else if code != 17 {
				t.Fatalf("round %d codes=%v, want one 0 and one 17", round, codes)
			}
		}
		if wins != 1 {
			t.Fatalf("round %d codes=%v, want exactly one 0", round, codes)
		}
		task := getDispatchTask(t, f.env, id)
		wantSD := dispatchTaskSD(f)
		if codes[1] == 0 {
			wantSD = sd2
		}
		if task.Holder != (tasks.Holder{State: wantSD, Agent: "worker"}) || task.State != tasks.StateWorking {
			t.Fatalf("round %d task = %+v, want the winning session's worker holding it", round, task)
		}
		// End the handed task so the next round starts free.
		worktask.End(f.env, tasks.Holder{State: wantSD, Agent: "worker"}, false, nil)
		if got := getDispatchTask(t, f.env, id); got.State != tasks.StateTodo {
			t.Fatalf("round %d task after End = %+v, want todo", round, got)
		}
	}
}

// E1: the same session dispatches one task to two workers at once:
// one sends, the other gives 17, and the winner's worker holds the
// task. Then the same with @orchestrator holding the task before.
func TestDispatchTaskSameSessionTwoWorkersRace(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("process race test on Unix")
	}
	f := newDispatchArrivalFixture(t, "idle", 1, 2, "", "0")
	// Add worker2 to the roster of the same session.
	rosterPath := filepath.Join(f.state, "ws", "agents.tsv")
	roster, err := os.ReadFile(rosterPath)
	if err != nil {
		t.Fatal(err)
	}
	roster = append(roster, []byte("worker2\tw0test:p0b\tcodex\timplementer\topenai\t0\t\tnow\tgpt-5\ttask\timplementer\t\t\t\thigh\n")...)
	if err := os.WriteFile(rosterPath, roster, 0o600); err != nil {
		t.Fatal(err)
	}
	// worker2 gets its own fake herdr install: the two dispatches run
	// at once, and one shared fakecli call log would race the Call
	// counting of the arrival probes.
	bin2 := t.TempDir()
	if _, err := fakecli.Install(t, bin2, "herdr", []fakecli.Rule{
		{Argv: []string{"agent", "list"}, ArgvPrefix: true, Stdout: `{"result":{"agents":[]}}`},
		{Argv: []string{"agent", "get", "worker2"}, Call: 1, Stdout: `{"result":{"agent":{"agent_status":"idle","state_change_seq":1}}}`},
		{Argv: []string{"agent", "get", "worker2"}, Call: 2, Stdout: `{"result":{"agent":{"agent_status":"idle","state_change_seq":2}}}`},
		{Argv: []string{"agent", "get", "worker2"}, ArgvPrefix: true, Stdout: `{"result":{"agent":{"agent_status":"idle","state_change_seq":2}}}`},
		{Argv: []string{"agent", "read", "worker2"}, ArgvPrefix: true},
		{Argv: []string{"agent", "prompt", "worker2"}, ArgvPrefix: true, Stdout: `{"result":{"submitted":true}}`},
		{Argv: []string{"pane", "title"}, ArgvPrefix: true, Code: 1},
	}); err != nil {
		t.Fatal(err)
	}
	repoRoot, err := filepath.EvalSymlinks(filepath.Join(packageDir, "..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(t.TempDir(), "soho")
	build := exec.Command("go", "build", "-o", bin, "./cmd/soho")
	build.Dir = repoRoot
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("go build: %s: %v", out, err)
	}
	envSlice := func(path string) []string {
		out := make([]string, 0, len(f.env)+1)
		for k, v := range f.env {
			if k == "PATH" || k == "SOHO_FAKECLI_CONFIG" {
				continue
			}
			out = append(out, k+"="+v)
		}
		return append(out, "PATH="+path+string(os.PathListSeparator)+f.env["PATH"], "SOHO_FAKECLI_CONFIG="+path, "SOHO_PROMPT_CHECK_SECONDS=0")
	}
	agents := []string{"worker", "worker2"}
	phase := func(orchestratorHeld bool) {
		for round := 0; round < 10; round++ {
			id := createDispatchTask(t, f.env, f.root, "same-session race", "orch")
			if orchestratorHeld {
				takeDispatchTaskFor(t, f.env, id, tasks.Holder{State: dispatchTaskSD(f), Agent: "@orchestrator"})
			}
			brief := filepath.Join(f.root, "same-race-brief.md")
			if err := os.WriteFile(brief, []byte("# Goal\n\nSame-session race round "+strconv.Itoa(round)+".\n# Expected result\n\nObserved.\n# Owned files\n\nnone\n# Forbidden\n\nNo commit.\n# Report\n\ndone\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			codes := make([]int, 2)
			outputs := make([]string, 2)
			var wg sync.WaitGroup
			for idx, agent := range agents {
				wg.Add(1)
				go func(idx int, agent string) {
					defer wg.Done()
					path := f.bin
					if agent == "worker2" {
						path = bin2
					}
					cmd := exec.Command(bin, "dispatch", agent, brief, "--no-wait", "--task", strconv.FormatInt(id, 10))
					cmd.Dir = f.root
					cmd.Env = envSlice(path)
					out, _ := cmd.CombinedOutput()
					outputs[idx] = string(out)
					codes[idx] = cmd.ProcessState.ExitCode()
				}(idx, agent)
			}
			wg.Wait()
			wins := 0
			for _, code := range codes {
				if code == 0 {
					wins++
				} else if code != 17 {
					t.Fatalf("orchestratorHeld=%v round %d codes=%v outputs=%q, want one 0 and one 17", orchestratorHeld, round, codes, outputs)
				}
			}
			if wins != 1 {
				t.Fatalf("orchestratorHeld=%v round %d codes=%v, want exactly one 0", orchestratorHeld, round, codes)
			}
			winner := agents[0]
			if codes[1] == 0 {
				winner = agents[1]
			}
			task := getDispatchTask(t, f.env, id)
			if task.Holder != (tasks.Holder{State: dispatchTaskSD(f), Agent: winner}) || task.State != tasks.StateWorking {
				t.Fatalf("orchestratorHeld=%v round %d task = %+v, want %s holding it", orchestratorHeld, round, task, winner)
			}
			worktask.End(f.env, tasks.Holder{State: dispatchTaskSD(f), Agent: winner}, false, nil)
			if got := getDispatchTask(t, f.env, id); got.State != tasks.StateTodo {
				t.Fatalf("orchestratorHeld=%v round %d task after End = %+v, want todo", orchestratorHeld, round, got)
			}
		}
	}
	phase(false)
	phase(true)
}

// E3: held by another session, waiting, done, unknown, or of another
// project: the rule's code, no send, and the task files as before.
func TestDispatchTaskRefusals(t *testing.T) {
	t.Run("unknown", func(t *testing.T) {
		f := newDispatchArrivalFixture(t, "idle", 1, 2, "", "0")
		code, _, _ := workerTaskDispatch(t, f, "worker", f.brief, "--no-wait", "--task", "999")
		if code != 3 {
			t.Fatalf("code=%d, want 3", code)
		}
		if _, err := os.Stat(filepath.Join(f.env["XDG_STATE_HOME"], "soho", "soho.db")); !os.IsNotExist(err) {
			t.Fatalf("unknown task created the database: %v", err)
		}
		if _, err := os.Stat(filepath.Join(dispatchTaskSD(f), "last-report-worker")); !os.IsNotExist(err) {
			t.Fatal("unknown task published a last-report pointer")
		}
	})
	t.Run("held by another session", func(t *testing.T) {
		f := newDispatchArrivalFixture(t, "idle", 1, 2, "", "0")
		id := createDispatchTask(t, f.env, f.root, "held", "orch")
		other := tasks.Holder{State: filepath.Join(t.TempDir(), "other"), Agent: "@orchestrator"}
		takeDispatchTaskFor(t, f.env, id, other)
		before := getDispatchTask(t, f.env, id)
		code, _, _ := workerTaskDispatch(t, f, "worker", f.brief, "--no-wait", "--task", strconv.FormatInt(id, 10))
		if code != 17 {
			t.Fatalf("code=%d, want 17", code)
		}
		if after := getDispatchTask(t, f.env, id); !reflect.DeepEqual(after, before) {
			t.Fatalf("task changed: %+v -> %+v", before, after)
		}
		if _, err := os.Stat(filepath.Join(dispatchTaskSD(f), "last-report-worker")); !os.IsNotExist(err) {
			t.Fatal("held task published a last-report pointer")
		}
	})
	t.Run("waiting", func(t *testing.T) {
		f := newDispatchArrivalFixture(t, "idle", 1, 2, "", "0")
		need := createDispatchTask(t, f.env, f.root, "need", "orch")
		id := createDispatchTask(t, f.env, f.root, "waiting", "orch", need)
		code, _, _ := workerTaskDispatch(t, f, "worker", f.brief, "--no-wait", "--task", strconv.FormatInt(id, 10))
		if code != 17 {
			t.Fatalf("code=%d, want 17", code)
		}
		if got := getDispatchTask(t, f.env, id); got.State != tasks.StateTodo || len(got.WaitsFor) != 1 {
			t.Fatalf("task = %+v, want todo waiting on its need", got)
		}
	})
	t.Run("done", func(t *testing.T) {
		f := newDispatchArrivalFixture(t, "idle", 1, 2, "", "0")
		id := createDispatchTask(t, f.env, f.root, "done", "orch")
		claim := takeDispatchTaskFor(t, f.env, id, tasks.Holder{State: dispatchTaskSD(f), Agent: "worker"})
		store, err := tasks.Open(context.Background(), f.env, "test")
		if err != nil {
			t.Fatal(err)
		}
		if err := store.Finish(context.Background(), claim, tasks.Finished); err != nil {
			t.Fatal(err)
		}
		_ = store.Close()
		code, _, _ := workerTaskDispatch(t, f, "worker", f.brief, "--no-wait", "--task", strconv.FormatInt(id, 10))
		if code != 17 {
			t.Fatalf("code=%d, want 17", code)
		}
		if got := getDispatchTask(t, f.env, id); got.State != tasks.StateDone {
			t.Fatalf("task = %+v, want done unchanged", got)
		}
	})
	t.Run("other project", func(t *testing.T) {
		f := newDispatchArrivalFixture(t, "idle", 1, 2, "", "0")
		other := t.TempDir()
		id := createDispatchTask(t, f.env, other, "foreign", "orch")
		code, _, stderr := workerTaskDispatch(t, f, "worker", f.brief, "--no-wait", "--task", strconv.FormatInt(id, 10))
		if code != 2 {
			t.Fatalf("code=%d, want 2 (stderr=%s)", code, stderr)
		}
		if !strings.Contains(stderr, other) || !strings.Contains(stderr, f.root) {
			t.Fatalf("stderr=%q, want both projects", stderr)
		}
		if got := getDispatchTask(t, f.env, id); got.State != tasks.StateTodo {
			t.Fatalf("task = %+v, want todo unchanged", got)
		}
	})
}

// A locked database stops a --task dispatch with exit 4, and the
// task is unchanged once the lock is released.
func TestDispatchTaskLockedDatabase(t *testing.T) {
	f := newDispatchArrivalFixture(t, "idle", 1, 2, "", "0")
	id := createDispatchTask(t, f.env, f.root, "handed", "orch")
	unlock := holdWorkerTaskLock(t, f.env)
	code, _, _ := workerTaskDispatch(t, f, "worker", f.brief, "--no-wait", "--task", strconv.FormatInt(id, 10))
	unlock()
	if code != 4 {
		t.Fatalf("code=%d, want 4 on a locked database", code)
	}
	if got := getDispatchTask(t, f.env, id); got.State != tasks.StateTodo {
		t.Fatalf("task = %+v, want todo unchanged", got)
	}
}

// E4: a refused send gives a free task this dispatch took back to
// To do; one @orchestrator already held moves back to @orchestrator.
func TestDispatchTaskRefusedSendGivesBack(t *testing.T) {
	refusing := func(t *testing.T) *dispatchArrivalFixture {
		f := newDispatchArrivalFixture(t, "idle", 1, 2, "", "0")
		bin := t.TempDir()
		if _, err := fakecli.Install(t, bin, "herdr", []fakecli.Rule{
			{Argv: []string{"agent", "list"}, ArgvPrefix: true, Stdout: `{"result":{"agents":[]}}`},
			{Argv: []string{"agent", "get", "worker"}, ArgvPrefix: true, Stdout: `{"result":{"agent":{"agent_status":"idle","state_change_seq":2}}}`},
			{Argv: []string{"agent", "prompt", "worker"}, ArgvPrefix: true, Code: 7, Stderr: "refused"},
		}); err != nil {
			t.Fatal(err)
		}
		f.env["PATH"], f.env["SOHO_FAKECLI_CONFIG"] = bin, bin
		return f
	}
	t.Run("taken by this dispatch", func(t *testing.T) {
		f := refusing(t)
		id := createDispatchTask(t, f.env, f.root, "handed", "orch")
		code, _, _ := workerTaskDispatch(t, f, "worker", f.brief, "--no-wait", "--task", strconv.FormatInt(id, 10))
		if code == 0 {
			t.Fatal("refused send returned success")
		}
		if got := getDispatchTask(t, f.env, id); got.State != tasks.StateTodo || got.Holder != (tasks.Holder{}) {
			t.Fatalf("task = %+v, want todo without holder", got)
		}
	})
	t.Run("already held by this orchestrator", func(t *testing.T) {
		f := refusing(t)
		id := createDispatchTask(t, f.env, f.root, "orchestrator's", "orch")
		claim := takeDispatchTaskFor(t, f.env, id, tasks.Holder{State: dispatchTaskSD(f), Agent: "@orchestrator"})
		code, _, _ := workerTaskDispatch(t, f, "worker", f.brief, "--no-wait", "--task", strconv.FormatInt(id, 10))
		if code == 0 {
			t.Fatal("refused send returned success")
		}
		got := getDispatchTask(t, f.env, id)
		// The dispatch moved it to the worker and back to @orchestrator:
		// the holder is the same, the claim number grew by two.
		if got.Holder != (tasks.Holder{State: dispatchTaskSD(f), Agent: "@orchestrator"}) || got.Claim != claim.Number+2 {
			t.Fatalf("task = %+v, want @orchestrator again at claim %d", got, claim.Number+2)
		}
	})
}

// E5: a correction with the same Slice: goes on in the handed task.
func TestDispatchTaskCorrectionSameSlice(t *testing.T) {
	f := newDispatchArrivalFixture(t, "idle", 1, 2, "", "0")
	if err := os.WriteFile(f.brief, []byte("# Goal\n\nSlice: my-slice\n\nFirst round.\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	id := createDispatchTask(t, f.env, f.root, "handed slice", "orch")
	if code, out, stderr := workerTaskDispatch(t, f, "worker", f.brief, "--no-wait", "--task", strconv.FormatInt(id, 10)); code != 0 {
		t.Fatalf("dispatch code=%d out=%s stderr=%s", code, out, stderr)
	}
	first := getDispatchTask(t, f.env, id)
	if first.Key != "slice:my-slice" || first.Holder.Agent != "worker" {
		t.Fatalf("first task = %+v, want the worker holding the slice key", first)
	}
	if err := os.WriteFile(f.brief, []byte("# Goal\n\nSlice: my-slice\n\nCorrection round.\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if code, out, stderr := workerTaskDispatch(t, f, "worker", f.brief, "--no-wait"); code != 0 {
		t.Fatalf("correction code=%d out=%s stderr=%s", code, out, stderr)
	}
	list := workerTaskList(t, f.env)
	if len(list) != 1 || list[0].ID != id {
		t.Fatalf("tasks = %+v, want only the handed task %d", list, id)
	}
}

// E2: a handed task 1 and a free task 2 with the same key: a
// correction to the worker goes on in 1, and 2 does not change.
func TestDispatchTaskCorrectionPrefersHeldTaskOverFreeDuplicate(t *testing.T) {
	f := newDispatchArrivalFixture(t, "idle", 1, 2, "", "0")
	if err := os.WriteFile(f.brief, []byte("# Goal\n\nSlice: dup-slice\n\nFirst round.\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	id := createDispatchTask(t, f.env, f.root, "handed", "orch")
	if code, out, stderr := workerTaskDispatch(t, f, "worker", f.brief, "--no-wait", "--task", strconv.FormatInt(id, 10)); code != 0 {
		t.Fatalf("dispatch code=%d out=%s stderr=%s", code, out, stderr)
	}
	// A second task with the same key, held by another agent and then
	// given back, so it is free with a higher number than the handed one.
	store, err := tasks.Open(context.Background(), f.env, "test")
	if err != nil {
		t.Fatal(err)
	}
	other, err := store.Begin(context.Background(), tasks.BeginRequest{
		Holder: tasks.Holder{State: dispatchTaskSD(f), Agent: "other"},
		New:    tasks.New{Project: f.root, Title: "duplicate", CreatedBy: "other"},
		Key:    "slice:dup-slice",
	}, 2*time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.End(context.Background(), tasks.Holder{State: dispatchTaskSD(f), Agent: "other"}, false); err != nil {
		t.Fatal(err)
	}
	_ = store.Close()
	if other.Task <= id {
		t.Fatalf("duplicate task %d is not higher than handed task %d", other.Task, id)
	}
	duplicate := getDispatchTask(t, f.env, other.Task)
	if err := os.WriteFile(f.brief, []byte("# Goal\n\nSlice: dup-slice\n\nCorrection round.\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if code, out, stderr := workerTaskDispatch(t, f, "worker", f.brief, "--no-wait"); code != 0 {
		t.Fatalf("correction code=%d out=%s stderr=%s", code, out, stderr)
	}
	if got := getDispatchTask(t, f.env, id); got.State != tasks.StateWorking || got.Holder.Agent != "worker" {
		t.Fatalf("handed task = %+v, want the worker still holding it", got)
	}
	if got := getDispatchTask(t, f.env, other.Task); !reflect.DeepEqual(got, duplicate) {
		t.Fatalf("duplicate task changed: %+v -> %+v", duplicate, got)
	}
}

// E6: a handed task ends like any worker task: accept finishes it,
// release without a report gives it back.
func TestDispatchTaskAcceptEndsHandedTask(t *testing.T) {
	f := soh269AcceptFixture(t, "idle", true)
	id := createDispatchTask(t, f.env, f.cwd, "handed", "orch")
	store, err := tasks.Open(context.Background(), f.env, "test")
	if err != nil {
		t.Fatal(err)
	}
	claim, err := store.Begin(context.Background(), tasks.BeginRequest{
		Holder: tasks.Holder{State: f.state, Agent: "worker"},
		New:    tasks.New{Project: f.cwd, Title: "worker title", CreatedBy: "worker"},
		Key:    "slice:handed",
		Task:   id,
	}, 2*time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	_ = store.Close()
	if claim.Task != id {
		t.Fatalf("Begin claim = %v, want task %d", claim, id)
	}
	r := f.runCommand(t, "accept", "worker", "--keep", "reuse")
	if r.code != 0 {
		t.Fatalf("accept exit=%d stdout=%q stderr=%q", r.code, r.stdout, r.stderr)
	}
	got := getDispatchTask(t, f.env, id)
	if got.State != tasks.StateDone || got.Outcome != tasks.Finished || got.Holder != (tasks.Holder{}) {
		t.Fatalf("after accept task = %+v, want done finished", got)
	}
}

func TestDispatchTaskReleaseNoReportGivesBack(t *testing.T) {
	f := newReleaseFixture(t, "idle", "")
	id := createDispatchTask(t, f.env, f.cwd, "handed", "orch")
	store, err := tasks.Open(context.Background(), f.env, "test")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Begin(context.Background(), tasks.BeginRequest{
		Holder: tasks.Holder{State: f.state, Agent: "worker"},
		New:    tasks.New{Project: f.cwd, Title: "worker title", CreatedBy: "worker"},
		Key:    "slice:handed",
		Task:   id,
	}, 2*time.Hour); err != nil {
		t.Fatal(err)
	}
	_ = store.Close()
	r := f.run(t, "worker", "--force")
	if r.code != 0 {
		t.Fatalf("release exit=%d stdout=%q stderr=%q", r.code, r.stdout, r.stderr)
	}
	got := getDispatchTask(t, f.env, id)
	if got.State != tasks.StateTodo || got.Holder != (tasks.Holder{}) {
		t.Fatalf("after release task = %+v, want todo without holder", got)
	}
}

// E7: --task with --amend is wrong use, with nothing sent.
func TestDispatchTaskWithAmendRefused(t *testing.T) {
	f := newDispatchArrivalFixture(t, "idle", 1, 2, "", "0")
	id := createDispatchTask(t, f.env, f.root, "handed", "orch")
	// A last-report file lets the ordinary --amend pre-check pass, so
	// only the --task/--amend combination check can refuse this.
	if err := os.WriteFile(filepath.Join(dispatchTaskSD(f), "last-report-worker"), []byte("reports/worker.md\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	code, _, _ := workerTaskDispatch(t, f, "worker", f.brief, "--no-wait", "--task", strconv.FormatInt(id, 10), "--amend")
	if code != 2 {
		t.Fatalf("code=%d, want 2", code)
	}
	if got := getDispatchTask(t, f.env, id); got.State != tasks.StateTodo {
		t.Fatalf("task = %+v, want todo unchanged", got)
	}
	if raw, err := os.ReadFile(filepath.Join(dispatchTaskSD(f), "last-report-worker")); err != nil || string(raw) != "reports/worker.md\n" {
		t.Fatalf("--task --amend changed the last-report pointer: %q, %v", raw, err)
	}
}

// --task numbers that are not positive are wrong use before any store
// is opened.
func TestDispatchTaskInvalidNumber(t *testing.T) {
	for _, value := range []string{"0", "-1", "x", ""} {
		f := newDispatchArrivalFixture(t, "idle", 1, 2, "", "0")
		code, _, _ := workerTaskDispatch(t, f, "worker", f.brief, "--no-wait", "--task", value)
		if code != 2 {
			t.Fatalf("--task %q code=%d, want 2", value, code)
		}
		if _, err := os.Stat(filepath.Join(f.env["XDG_STATE_HOME"], "soho", "soho.db")); !os.IsNotExist(err) {
			t.Fatalf("--task %q created the database", value)
		}
	}
}

// E9: without --task the dispatch output is byte by byte the same,
// with and without a database, and a dispatch that never named a
// task opens no store before the flag parse.
func TestDispatchTaskAbsentOutputUnchanged(t *testing.T) {
	run := func(preCreate bool) (int, string, string) {
		f := newDispatchArrivalFixture(t, "idle", 1, 2, "", "0")
		if preCreate {
			store, err := tasks.Open(context.Background(), f.env, "test")
			if err != nil {
				t.Fatal(err)
			}
			_ = store.Close()
		}
		code, out, stderr := workerTaskDispatch(t, f, "worker", f.brief, "--no-wait")
		if code != 0 {
			t.Fatalf("dispatch code=%d out=%s stderr=%s", code, out, stderr)
		}
		stamp := regexp.MustCompile(`worker-\d{8}T\d{6}`)
		normalize := func(s string) string {
			s = strings.ReplaceAll(s, f.root, "<root>")
			s = strings.ReplaceAll(s, f.state, "<state>")
			return stamp.ReplaceAllString(s, "worker-<stamp>")
		}
		return code, normalize(out), normalize(stderr)
	}
	code1, out1, err1 := run(false)
	code2, out2, err2 := run(true)
	if code1 != code2 || out1 != out2 || err1 != err2 {
		t.Fatalf("without --task: no-database (%d, %q, %q) != with-database (%d, %q, %q)", code1, out1, err1, code2, out2, err2)
	}
}

// The wait for a busy worker can be longer than a lease, so the task stays in
// To do until the worker is idle. When another session takes it meanwhile, the
// dispatch is refused and nothing is sent.
func TestDispatchTaskTakenAfterTheWait(t *testing.T) {
	for _, stolen := range []bool{false, true} {
		t.Run(fmt.Sprintf("stolen=%v", stolen), func(t *testing.T) {
			gate := filepath.Join(t.TempDir(), "gate")
			record := func(state string) string {
				return hcOpencodeGet(hcOpencodeRecord{address: "t7", nativeState: "live", state: state, reported: true, app: "opencode", profile: kinds.OpenCodePrimaryProfile})
			}
			f := newDispatchHcOpencodeFixture(t, append(guardProbeRules(), []fakecli.Rule{
				{Argv: []string{"get", "t7", "--json"}, ArgvPrefix: true, Stdout: record("working")},
				{Argv: []string{"get", "worker", "--json"}, Call: 1, Stdout: record("working")},
				{Argv: []string{"get", "worker", "--json"}, Call: 2, WaitFile: gate, Stdout: record("idle")},
				{Argv: []string{"get", "worker", "--json"}, ArgvPrefix: true, Stdout: record("idle")},
				{Argv: []string{"send", "--if", "idle", "--json", "--", "worker"}, ArgvPrefix: true, Stdout: `{"turn":7,"started":true}`},
				{Argv: []string{"read", "worker"}, ArgvPrefix: true},
			}...))
			f.env["SOHO_PROMPT_CHECK_SECONDS"] = "30"
			f.env["FAKECLI_WAIT_FILE_TIMEOUT_MS"] = "10000"
			id := createDispatchTask(t, f.env, f.root, "asked", "orch")
			during := make(chan tasks.Task, 1)
			go func() {
				defer func() { _ = os.WriteFile(gate, []byte("ready"), 0o600) }()
				for deadline := time.Now().Add(8 * time.Second); time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
					calls, err := fakecli.ReadCallsForConfig(filepath.Join(f.bin, "hc.json"))
					reads := 0
					for _, call := range calls {
						if len(call.Argv) > 1 && call.Argv[0] == "get" && call.Argv[1] == "worker" {
							reads++
						}
					}
					if err != nil || reads < 2 {
						continue
					}
					task, _ := tasks.Get(context.Background(), f.env, id)
					during <- task
					if stolen {
						store, err := tasks.Open(context.Background(), f.env, "test")
						if err != nil {
							return
						}
						_, _ = store.Take(context.Background(), id, tasks.Holder{State: filepath.Join(f.root, "other"), Agent: tasks.Orchestrator}, time.Hour)
						_ = store.Close()
					}
					return
				}
				during <- tasks.Task{}
			}()
			code, out, stderr := f.run(t, "worker", f.brief, "--no-wait", "--when-idle", "--task", strconv.FormatInt(id, 10))
			if task := <-during; task.State != tasks.StateTodo {
				t.Fatalf("task during the wait = %+v, want todo", task)
			}
			want, holder := 0, tasks.Holder{State: f.sd, Agent: "worker"}
			if stolen {
				want, holder = 17, tasks.Holder{State: filepath.Join(f.root, "other"), Agent: tasks.Orchestrator}
			}
			if code != want {
				t.Fatalf("code=%d, want %d; out=%s stderr=%s", code, want, out, stderr)
			}
			if sends := len(hcSends(f.hcCalls(t))); (sends > 0) == stolen {
				t.Fatalf("sends=%d with stolen=%v", sends, stolen)
			}
			if task := getDispatchTask(t, f.env, id); task.Holder != holder {
				t.Fatalf("holder=%+v, want %+v", task.Holder, holder)
			}
		})
	}
}
