package cli

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/queue"
	"github.com/djalmajr/soho/internal/sessionmeta"
	"github.com/djalmajr/soho/internal/tasks"
	"github.com/djalmajr/soho/internal/testutil/fakecli"
)

// taskCmdEnv builds a commandFixture and names the caller: a worker
// with a roster row, or the orchestrator with no roster row. The state
// folder is the registry hint in both cases.
func taskCmdEnv(t *testing.T, worker bool) (platform.Env, string, string) {
	t.Helper()
	env, cwd := commandFixture(t)
	sd := filepath.Join(t.TempDir(), "state")
	if err := os.MkdirAll(sd, 0o700); err != nil {
		t.Fatal(err)
	}
	if worker {
		if err := os.WriteFile(filepath.Join(sd, "agents.tsv"), []byte("worker\tpane-1\tclaude\timplementer\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		env["HERDR_PANE_ID"] = "pane-1"
	}
	env["SOHO_REGISTRY_DIR"] = sd
	return env, cwd, sd
}

func taskCmdCreate(t *testing.T, env platform.Env, cwd string, args ...string) (int, string, string) {
	t.Helper()
	full := append([]string{"task", "create"}, args...)
	return runIn(t, full, env, cwd)
}

func taskCmdCreateJSON(t *testing.T, env platform.Env, cwd string, args ...string) map[string]any {
	t.Helper()
	code, out, errOut := taskCmdCreate(t, env, cwd, args...)
	if code != 0 {
		t.Fatalf("task create %v code=%d out=%q err=%q", args, code, out, errOut)
	}
	var doc map[string]any
	if err := json.Unmarshal([]byte(strings.TrimSpace(out)), &doc); err != nil {
		t.Fatalf("task create %v out=%q is not one JSON line: %v", args, out, err)
	}
	return doc
}

func taskCmdShowJSON(t *testing.T, env platform.Env, cwd string, id int64) map[string]any {
	t.Helper()
	code, out, errOut := runIn(t, []string{"task", "show", strconv.FormatInt(id, 10), "--json"}, env, cwd)
	if code != 0 {
		t.Fatalf("task show %d code=%d out=%q err=%q", id, code, out, errOut)
	}
	var doc map[string]any
	if err := json.Unmarshal([]byte(strings.TrimSpace(out)), &doc); err != nil {
		t.Fatalf("task show %d out=%q is not one JSON line: %v", id, out, err)
	}
	return doc
}

func taskCmdRun(t *testing.T, env platform.Env, cwd string, args ...string) (int, string, string) {
	t.Helper()
	return runIn(t, append([]string{"task"}, args...), env, cwd)
}

func taskCmdMakeProject(t *testing.T, name string) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), name)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("git", "init", "-q")
	cmd.Dir = dir
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git init %s: %s: %v", dir, out, err)
	}
	resolved, err := filepath.EvalSymlinks(dir)
	if err != nil {
		t.Fatal(err)
	}
	return resolved
}

// E1: a task created for project B is B's, however the folder was
// typed, and list in A does not see it.
func TestTaskCommandCreateForOtherProject(t *testing.T) {
	env, cwd, sd := taskCmdEnv(t, true)
	projB := taskCmdMakeProject(t, "projB")
	sub := filepath.Join(projB, "sub")
	if err := os.MkdirAll(sub, 0o700); err != nil {
		t.Fatal(err)
	}
	doc := taskCmdCreateJSON(t, env, cwd, "x", "--project", sub)
	id, _ := doc["task"].(float64)
	if id != 1 {
		t.Fatalf("created task=%v, want 1", doc["task"])
	}
	if doc["project"] != platform.StateProjectRoot(env, projB) {
		t.Fatalf("created project=%v, want project root %q", doc["project"], platform.StateProjectRoot(env, projB))
	}
	if doc["state"] != "todo" || doc["title"] != "x" {
		t.Fatalf("created doc=%v, want todo task x", doc)
	}
	if doc["created_by"] != filepath.Base(sd) {
		t.Fatalf("created_by=%v, want session %q", doc["created_by"], filepath.Base(sd))
	}
	if _, hasHolder := doc["holder"]; hasHolder {
		t.Fatalf("todo doc=%v, want no holder", doc)
	}
	if _, hasClaim := doc["claim"]; hasClaim {
		t.Fatalf("todo doc=%v, want no claim", doc)
	}
	if needs, _ := doc["needs"].([]any); len(needs) != 0 {
		t.Fatalf("needs=%v, want empty", doc["needs"])
	}
	// List in B shows it; list in A does not; --all shows it in both.
	code, out, errOut := runIn(t, []string{"task", "list"}, env, projB)
	if code != 0 || !strings.Contains(out, "x") || !strings.Contains(out, "todo") {
		t.Fatalf("list in B code=%d out=%q err=%q, want the task", code, out, errOut)
	}
	code, out, errOut = runIn(t, []string{"task", "list"}, env, cwd)
	if code != 0 || out != "no tasks\n" {
		t.Fatalf("list in A code=%d out=%q err=%q, want no tasks", code, out, errOut)
	}
	for _, dir := range []string{cwd, projB} {
		code, out, errOut = runIn(t, []string{"task", "list", "--all"}, env, dir)
		if code != 0 || !strings.Contains(out, "PROJECT") || !strings.Contains(out, "x") {
			t.Fatalf("list --all in %s code=%d out=%q err=%q, want PROJECT column and x", dir, code, out, errOut)
		}
	}
	// A relative --project resolves against cwd.
	parent := taskCmdMakeProject(t, "parent")
	relB := filepath.Join(parent, "b")
	if err := os.MkdirAll(relB, 0o700); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("git", "init", "-q")
	cmd.Dir = relB
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git init relB: %s: %v", out, err)
	}
	code, out, errOut = runIn(t, []string{"task", "create", "rel", "--project", "b"}, env, parent)
	if code != 0 {
		t.Fatalf("relative --project code=%d out=%q err=%q", code, out, errOut)
	}
	var relDoc map[string]any
	if err := json.Unmarshal([]byte(strings.TrimSpace(out)), &relDoc); err != nil || relDoc["project"] != platform.StateProjectRoot(env, relB) {
		t.Fatalf("relative --project doc=%v err=%v, want root %q", relDoc, err, platform.StateProjectRoot(env, relB))
	}
}

// E2: a need makes the task waiting; a failed or canceled need keeps
// it waiting; finishing the need frees it.
func TestTaskCommandNeedsWaiting(t *testing.T) {
	env, cwd, _ := taskCmdEnv(t, true)
	need := taskCmdCreateJSON(t, env, cwd, "need")
	needID := int64(need["task"].(float64))
	dep := taskCmdCreateJSON(t, env, cwd, "--needs", strconv.FormatInt(needID, 10), "y")
	depID := int64(dep["task"].(float64))
	if dep["state"] != "waiting" {
		t.Fatalf("dep doc=%v, want waiting", dep)
	}
	waits, _ := dep["waits_for"].([]any)
	if len(waits) != 1 || waits[0].(float64) != float64(needID) {
		t.Fatalf("dep waits_for=%v, want [%d]", dep["waits_for"], needID)
	}
	code, _, errOut := taskCmdRun(t, env, cwd, "take", strconv.FormatInt(depID, 10))
	if code != 17 || !strings.Contains(errOut, strconv.FormatInt(needID, 10)) {
		t.Fatalf("take waiting code=%d err=%q, want 17 naming need %d", code, errOut, needID)
	}
	if code, _, _ := taskCmdRun(t, env, cwd, "take", strconv.FormatInt(needID, 10)); code != 0 {
		t.Fatalf("take need code=%d, want 0", code)
	}
	if code, out, errOut := taskCmdRun(t, env, cwd, "finish", strconv.FormatInt(needID, 10)); code != 0 || !strings.Contains(out, `"state":"done"`) {
		t.Fatalf("finish need code=%d out=%q err=%q, want done", code, out, errOut)
	}
	if got := taskCmdShowJSON(t, env, cwd, depID); got["state"] != "todo" {
		t.Fatalf("dep after finish=%v, want todo", got)
	}
	if code, _, _ := taskCmdRun(t, env, cwd, "take", strconv.FormatInt(depID, 10)); code != 0 {
		t.Fatalf("take dep after finish code=%d, want 0", code)
	}

	// A failed need keeps the dependent waiting.
	need2 := taskCmdCreateJSON(t, env, cwd, "need2")
	need2ID := int64(need2["task"].(float64))
	dep2 := taskCmdCreateJSON(t, env, cwd, "dep2", "--needs", strconv.FormatInt(need2ID, 10))
	if code, _, errOut := taskCmdRun(t, env, cwd, "take", strconv.FormatInt(need2ID, 10)); code != 0 {
		t.Fatalf("take need2 code=%d err=%q", code, errOut)
	}
	if code, _, errOut := taskCmdRun(t, env, cwd, "finish", "--failed", strconv.FormatInt(need2ID, 10)); code != 0 {
		t.Fatalf("finish --failed code=%d err=%q", code, errOut)
	}
	if got := taskCmdShowJSON(t, env, cwd, int64(dep2["task"].(float64))); got["state"] != "waiting" {
		t.Fatalf("dep2 after failed need=%v, want waiting", got)
	}
	// A canceled need keeps the dependent waiting too.
	need3 := taskCmdCreateJSON(t, env, cwd, "need3")
	need3ID := int64(need3["task"].(float64))
	if code, _, errOut := taskCmdRun(t, env, cwd, "cancel", strconv.FormatInt(need3ID, 10)); code != 0 {
		t.Fatalf("cancel need3 code=%d err=%q", code, errOut)
	}
	dep3 := taskCmdCreateJSON(t, env, cwd, "dep3", "--needs", strconv.FormatInt(need3ID, 10))
	if got := taskCmdShowJSON(t, env, cwd, int64(dep3["task"].(float64))); got["state"] != "waiting" {
		t.Fatalf("dep3 after canceled need=%v, want waiting", got)
	}
}

// E3: two processes taking the same task at once: exactly one wins,
// twenty times.
func TestTaskCommandTakeRace(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("process race test on Unix")
	}
	env, cwd, _ := taskCmdEnv(t, true)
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
	// Two callers, two state folders, one database (same HOME).
	mkCaller := func(name, pane string) platform.Env {
		sd := filepath.Join(t.TempDir(), "state")
		if err := os.MkdirAll(sd, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(sd, "agents.tsv"), []byte(name+"\t"+pane+"\tclaude\timplementer\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		e := make(platform.Env, len(env))
		for k, v := range env {
			e[k] = v
		}
		e["SOHO_REGISTRY_DIR"] = sd
		e["HERDR_PANE_ID"] = pane
		return e
	}
	callerA := mkCaller("worker-a", "pane-a")
	callerB := mkCaller("worker-b", "pane-b")
	envSlice := func(e platform.Env) []string {
		out := make([]string, 0, len(e))
		for k, v := range e {
			out = append(out, k+"="+v)
		}
		return out
	}
	for round := 0; round < 20; round++ {
		doc := taskCmdCreateJSON(t, env, cwd, "race")
		id := strconv.FormatInt(int64(doc["task"].(float64)), 10)
		var wg sync.WaitGroup
		codes := make([]int, 2)
		runTake := func(idx int, caller platform.Env) {
			defer wg.Done()
			cmd := exec.Command(bin, "task", "take", id)
			cmd.Dir = cwd
			cmd.Env = envSlice(caller)
			_ = cmd.Run()
			codes[idx] = cmd.ProcessState.ExitCode()
		}
		wg.Add(2)
		go runTake(0, callerA)
		go runTake(1, callerB)
		wg.Wait()
		wins := 0
		for _, code := range codes {
			if code == 0 {
				wins++
			} else if code != 17 {
				t.Fatalf("round %d take code=%d, want 0 or 17", round, code)
			}
		}
		if wins != 1 {
			t.Fatalf("round %d take wins=%d codes=%v, want exactly one 0", round, wins, codes)
		}
		// Free the task for the next round.
		winner := callerA
		if codes[1] == 0 {
			winner = callerB
		}
		cmd := exec.Command(bin, "task", "give-back", id)
		cmd.Dir = cwd
		cmd.Env = envSlice(winner)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("round %d give-back: %s: %v", round, out, err)
		}
	}
}

// E4: the same caller taking again renews: same claim, end not earlier.
func TestTaskCommandTakeAgainRenews(t *testing.T) {
	env, cwd, _ := taskCmdEnv(t, true)
	doc := taskCmdCreateJSON(t, env, cwd, "renew")
	id := strconv.FormatInt(int64(doc["task"].(float64)), 10)
	firstCode, firstOut, errOut := taskCmdRun(t, env, cwd, "take", id)
	if firstCode != 0 {
		t.Fatalf("first take code=%d err=%q", firstCode, errOut)
	}
	var firstDoc map[string]any
	if err := json.Unmarshal([]byte(strings.TrimSpace(firstOut)), &firstDoc); err != nil {
		t.Fatal(err)
	}
	second, out2, errOut := taskCmdRun(t, env, cwd, "take", id)
	if second != 0 {
		t.Fatalf("second take code=%d out=%q err=%q, want renewal", second, out2, errOut)
	}
	var secondDoc map[string]any
	if err := json.Unmarshal([]byte(strings.TrimSpace(out2)), &secondDoc); err != nil {
		t.Fatal(err)
	}
	if firstDoc["claim"] != secondDoc["claim"] {
		t.Fatalf("claim first=%v second=%v, want the same claim", firstDoc["claim"], secondDoc["claim"])
	}
	if secondDoc["state"] != "working" {
		t.Fatalf("second doc=%v, want working", secondDoc)
	}
	firstEnd, _ := time.Parse(time.RFC3339, firstDoc["lease_until"].(string))
	secondEnd, _ := time.Parse(time.RFC3339, secondDoc["lease_until"].(string))
	if secondEnd.Before(firstEnd) {
		t.Fatalf("lease_until first=%v second=%v, want not earlier", firstEnd, secondEnd)
	}
}

// E5: after the lease ends and another takes it, the old holder's
// finish is refused and changes nothing.
func TestTaskCommandExpiredLeaseFinishRefused(t *testing.T) {
	env, cwd, sd := taskCmdEnv(t, true)
	doc := taskCmdCreateJSON(t, env, cwd, "expiry")
	id := int64(doc["task"].(float64))
	// Hold it with a lease that ends at once, straight from the store.
	store, err := tasks.Open(context.Background(), env, "test")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Take(context.Background(), id, tasks.Holder{State: sd, Agent: "worker"}, time.Nanosecond); err != nil {
		t.Fatal(err)
	}
	_ = store.Close()
	time.Sleep(20 * time.Millisecond)
	if code, _, errOut := taskCmdRun(t, env, cwd, "finish", strconv.FormatInt(id, 10)); code != 17 {
		t.Fatalf("expired finish code=%d err=%q, want 17", code, errOut)
	}
	if got := taskCmdShowJSON(t, env, cwd, id); got["state"] == "done" {
		t.Fatalf("expired finish changed task to %v", got)
	}
	// Another caller takes it; the first holder's finish still fails.
	env2 := make(platform.Env, len(env))
	for k, v := range env {
		env2[k] = v
	}
	sd2 := filepath.Join(t.TempDir(), "state")
	if err := os.MkdirAll(sd2, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sd2, "agents.tsv"), []byte("other\tpane-2\tclaude\timplementer\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	env2["SOHO_REGISTRY_DIR"] = sd2
	env2["HERDR_PANE_ID"] = "pane-2"
	if code, _, errOut := taskCmdRun(t, env2, cwd, "take", strconv.FormatInt(id, 10)); code != 0 {
		t.Fatalf("retake by other code=%d err=%q", code, errOut)
	}
	if code, _, _ := taskCmdRun(t, env, cwd, "finish", strconv.FormatInt(id, 10)); code != 17 {
		t.Fatalf("old holder finish after retake code=%d, want 17", code)
	}
	if got := taskCmdShowJSON(t, env2, cwd, id); got["state"] != "working" {
		t.Fatalf("task after old finish=%v, want still working by other", got)
	}
}

// E6: queue waiting gives in-queue, a held test gives testing, a held
// non-test gives working.
func TestTaskCommandQueueStates(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("queue is not supported on Windows")
	}
	env, cwd, _ := taskCmdEnv(t, true)
	qdir := filepath.Join(t.TempDir(), "queue")
	writeConfigFile(t, platform.UserConfigPath(platform.Current(), env),
		"queue_dir="+qdir+"\nqueue_slots=1\nqueue_pressure_wait_minutes=0\n")
	doc := taskCmdCreateJSON(t, env, cwd, "queued")
	id := int64(doc["task"].(float64))
	if code, _, errOut := taskCmdRun(t, env, cwd, "take", strconv.FormatInt(id, 10)); code != 0 {
		t.Fatalf("take code=%d err=%q", code, errOut)
	}
	opts := queue.Options{Dir: qdir, Slots: 1, Env: env}
	// One ticket at a time: a second waiter would wait behind the first.
	testTicket, err := queue.EnqueueWith(opts, queue.PriorityNormal, "testcmd", "proj", queue.EnqueueSpec{Task: id, Test: true})
	if err != nil {
		t.Fatal(err)
	}
	if got := taskCmdShowJSON(t, env, cwd, id); got["state"] != "in-queue" {
		t.Fatalf("show with waiting ticket=%v, want in-queue", got)
	}
	// Hold the slot with the test mark.
	hold, err := queue.Acquire(context.Background(), opts, testTicket, 10*time.Millisecond, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := taskCmdShowJSON(t, env, cwd, id); got["state"] != "testing" {
		t.Fatalf("show with held test=%v, want testing", got)
	}
	_ = hold.Release()
	plain, err := queue.EnqueueWith(opts, queue.PriorityNormal, "plain", "proj", queue.EnqueueSpec{Task: id, Test: false})
	if err != nil {
		t.Fatal(err)
	}
	hold, err = queue.Acquire(context.Background(), opts, plain, 10*time.Millisecond, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = hold.Release() }()
	if got := taskCmdShowJSON(t, env, cwd, id); got["state"] != "working" {
		t.Fatalf("show with held non-test=%v, want working", got)
	}
}

// E7: with no database, list says no tasks and creates nothing.
func TestTaskCommandListWithoutDatabase(t *testing.T) {
	env, cwd := commandFixture(t)
	// Resolve the database path the way localdb does: HOME based.
	wantDB := filepath.Join(env.Get("HOME"), ".local", "state", "soho", "soho.db")
	if _, err := os.Stat(wantDB); !os.IsNotExist(err) {
		t.Fatalf("fixture already has a database at %s", wantDB)
	}
	code, out, errOut := runIn(t, []string{"task", "list"}, env, cwd)
	if code != 0 || out != "no tasks\n" {
		t.Fatalf("list code=%d out=%q err=%q, want no tasks", code, out, errOut)
	}
	code, out, errOut = runIn(t, []string{"task", "list", "--json"}, env, cwd)
	if code != 0 || out != "{\"schema\":1,\"tasks\":[]}\n" {
		t.Fatalf("list --json code=%d out=%q err=%q, want empty schema document", code, out, errOut)
	}
	if _, err := os.Stat(wantDB); !os.IsNotExist(err) {
		t.Fatalf("list created the database at %s", wantDB)
	}
	if _, err := os.Stat(filepath.Dir(wantDB)); !os.IsNotExist(err) {
		t.Fatalf("list created the state folder for %s", wantDB)
	}
	code, _, errOut = runIn(t, []string{"task", "show", "1"}, env, cwd)
	if code != 3 {
		t.Fatalf("show without database code=%d err=%q, want 3", code, errOut)
	}
}

// E8: a caller with no session cannot create, but can list.
func TestTaskCommandNoSession(t *testing.T) {
	env, cwd := commandFixture(t)
	if _, err := os.Stat(filepath.Join(env.Get("SOHO_DIR"), "ws")); !os.IsNotExist(err) {
		t.Fatalf("fixture already has a session state dir")
	}
	code, _, errOut := runIn(t, []string{"task", "create", "nope"}, env, cwd)
	if code != 3 || !strings.Contains(errOut, "soho init") {
		t.Fatalf("create without session code=%d err=%q, want 3 naming soho init", code, errOut)
	}
	code, out, errOut := runIn(t, []string{"task", "list"}, env, cwd)
	if code != 0 {
		t.Fatalf("list without session code=%d out=%q err=%q, want 0", code, out, errOut)
	}
}

// E9: SOHO_NOWRITE refuses writes and admits reads.
func TestTaskCommandNowrite(t *testing.T) {
	env, cwd, _ := taskCmdEnv(t, true)
	env["SOHO_NOWRITE"] = "1"
	code, _, errOut := runIn(t, []string{"task", "create", "nope"}, env, cwd)
	if code != 2 || !strings.Contains(errOut, "SOHO_NOWRITE") {
		t.Fatalf("create under NOWRITE code=%d err=%q, want 2", code, errOut)
	}
	code, out, errOut := runIn(t, []string{"task", "list"}, env, cwd)
	if code != 0 {
		t.Fatalf("list under NOWRITE code=%d out=%q err=%q, want 0", code, out, errOut)
	}
}

// E10: a task made by dispatch appears with its worker as holder.
func TestTaskCommandDispatchTaskShowsWorker(t *testing.T) {
	f := newDispatchArrivalFixture(t, "idle", 1, 2, "", "0")
	if code, out, stderr := workerTaskDispatch(t, f, "worker", f.brief, "--no-wait"); code != 0 {
		t.Fatalf("dispatch code=%d out=%s stderr=%s", code, out, stderr)
	}
	code, out, errOut := runIn(t, []string{"task", "list", "--json"}, f.env, f.root)
	if code != 0 {
		t.Fatalf("task list code=%d out=%q err=%q", code, out, errOut)
	}
	var doc struct {
		Schema int              `json:"schema"`
		Tasks  []map[string]any `json:"tasks"`
	}
	if err := json.Unmarshal([]byte(strings.TrimSpace(out)), &doc); err != nil {
		t.Fatal(err)
	}
	if len(doc.Tasks) != 1 {
		t.Fatalf("tasks=%v, want one dispatch task", doc.Tasks)
	}
	holder, _ := doc.Tasks[0]["holder"].(map[string]any)
	if holder == nil || holder["agent"] != "worker" {
		t.Fatalf("holder=%v, want worker", holder)
	}
	if doc.Tasks[0]["state"] != "working" {
		t.Fatalf("task=%v, want working", doc.Tasks[0])
	}
}

// The orchestrator's holder is @orchestrator, never a worker name,
// even when both share one state folder.
func TestTaskCommandOrchestratorAndWorkerHoldersDistinct(t *testing.T) {
	env, cwd := commandFixture(t)
	sd := filepath.Join(env["SOHO_DIR"], "ws")
	if err := os.MkdirAll(sd, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sd, "agents.tsv"), []byte("worker\tpane-1\tclaude\timplementer\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	fakeDir := t.TempDir()
	if _, err := fakecli.Install(t, fakeDir, "hc", []fakecli.Rule{
		{Argv: []string{"get", "t1", "--json"}, Stdout: taskCmdHcRecord("t1", "ws", "")},
	}); err != nil {
		t.Fatal(err)
	}
	orchEnv := withFakeCLI(env, fakeDir)
	orchEnv["SOHO_TRANSPORT"] = "hc"
	orchEnv["HC_TERMINAL_ID"] = "t1"
	workEnv := make(platform.Env, len(env))
	for k, v := range env {
		workEnv[k] = v
	}
	workEnv["SOHO_REGISTRY_DIR"] = sd
	workEnv["HERDR_PANE_ID"] = "pane-1"
	doc := taskCmdCreateJSON(t, orchEnv, cwd, "shared")
	if doc["created_by"] != "ws" {
		t.Fatalf("created_by=%v, want ws", doc["created_by"])
	}
	id := strconv.FormatInt(int64(doc["task"].(float64)), 10)
	if code, out, errOut := taskCmdRun(t, orchEnv, cwd, "take", id); code != 0 {
		t.Fatalf("orchestrator take code=%d out=%q err=%q", code, out, errOut)
	} else {
		var taken map[string]any
		_ = json.Unmarshal([]byte(strings.TrimSpace(out)), &taken)
		holder, _ := taken["holder"].(map[string]any)
		if holder == nil || holder["agent"] != "@orchestrator" || holder["session"] != sd {
			t.Fatalf("holder=%v, want @orchestrator in %s", holder, sd)
		}
	}
	if code, _, _ := taskCmdRun(t, workEnv, cwd, "take", id); code != 17 {
		t.Fatalf("worker take while orchestrator holds code=%d, want 17", code)
	}
	if code, _, _ := taskCmdRun(t, orchEnv, cwd, "finish", id); code != 0 {
		t.Fatalf("orchestrator finish code=%d, want 0", code)
	}
}

// taskCmdHcRecord is one fake-hc terminal record: live, idle, with a
// soho.session label when session is set and a parent when set.
func taskCmdHcRecord(address, session, parent string) string {
	rec := map[string]any{
		"address": address,
		"name":    address,
		"state":   "live",
		"status":  map[string]any{"state": "idle", "app": "claude"},
	}
	if session != "" {
		rec["labels"] = map[string]any{"soho.session": session}
	}
	if parent != "" {
		rec["parent"] = parent
	}
	data, _ := json.Marshal(rec)
	return string(data)
}

func taskCmdFakeHcEnv(t *testing.T, env platform.Env, terminal string, rules []fakecli.Rule) (platform.Env, string) {
	t.Helper()
	fakeDir := t.TempDir()
	if _, err := fakecli.Install(t, fakeDir, "hc", rules); err != nil {
		t.Fatal(err)
	}
	out := withFakeCLI(env, fakeDir)
	out["SOHO_TRANSPORT"] = "hc"
	out["HC_TERMINAL_ID"] = terminal
	return out, fakeDir
}

// E1 (amendment): on native Core the session id is not the terminal
// address: session hc-t1dz8 runs in terminal t2b24.
func TestTaskCommandHcSessionIsNotTerminalAddress(t *testing.T) {
	env, cwd := commandFixture(t)
	sessionDir := filepath.Join(env["SOHO_DIR"], "hc-t1dz8")
	if err := os.MkdirAll(sessionDir, 0o700); err != nil {
		t.Fatal(err)
	}
	hcEnv, _ := taskCmdFakeHcEnv(t, env, "t2b24", []fakecli.Rule{
		{Argv: []string{"get", "t2b24", "--json"}, Stdout: taskCmdHcRecord("t2b24", "hc-t1dz8", "")},
	})
	doc := taskCmdCreateJSON(t, hcEnv, cwd, "hc task")
	if doc["created_by"] != "hc-t1dz8" {
		t.Fatalf("created_by=%v, want hc-t1dz8", doc["created_by"])
	}
	id := strconv.FormatInt(int64(doc["task"].(float64)), 10)
	if code, out, errOut := taskCmdRun(t, hcEnv, cwd, "take", id); code != 0 {
		t.Fatalf("orchestrator take code=%d out=%q err=%q", code, out, errOut)
	} else {
		var taken map[string]any
		_ = json.Unmarshal([]byte(strings.TrimSpace(out)), &taken)
		holder, _ := taken["holder"].(map[string]any)
		if holder == nil || holder["session"] != sessionDir || holder["agent"] != "@orchestrator" {
			t.Fatalf("holder=%v, want @orchestrator in %s", holder, sessionDir)
		}
	}
}

// E2 (amendment): the same on the legacy transport, resolved through
// herdr pane current when no workspace id is in the environment.
func TestTaskCommandLegacyOrchestratorPaneCurrent(t *testing.T) {
	env, cwd := commandFixture(t)
	delete(env, "HERDR_WORKSPACE_ID")
	sessionDir := filepath.Join(env["SOHO_DIR"], "legacy-1")
	if err := os.MkdirAll(sessionDir, 0o700); err != nil {
		t.Fatal(err)
	}
	fakeDir := t.TempDir()
	if _, err := fakecli.Install(t, fakeDir, "herdr", []fakecli.Rule{
		{Argv: []string{"pane", "current", "--current"}, Stdout: `{"result":{"pane":{"pane_id":"p1","workspace_id":"legacy-1"}}}`},
	}); err != nil {
		t.Fatal(err)
	}
	herdrEnv := withFakeCLI(env, fakeDir)
	herdrEnv = withHostGit(t, herdrEnv, fakeDir)
	herdrEnv["HERDR_ENV"] = "1"
	doc := taskCmdCreateJSON(t, herdrEnv, cwd, "legacy task")
	if doc["created_by"] != "legacy-1" {
		t.Fatalf("created_by=%v, want legacy-1", doc["created_by"])
	}
}

// E3 (amendment): a child terminal of the orchestrator uses the
// parent's session, as dispatch does.
func TestTaskCommandHcChildUsesParentSession(t *testing.T) {
	env, cwd := commandFixture(t)
	sessionDir := filepath.Join(env["SOHO_DIR"], "hc-t1dz8")
	if err := os.MkdirAll(sessionDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := (sessionmeta.Store{StateBase: env["SOHO_DIR"], SessionID: "hc-t1dz8"}).Register(sessionmeta.Record{
		Schema: 1, ProjectRoot: cwd, SessionID: "hc-t1dz8", Terminal: "t-parent", Name: "orchestrator", Kind: "claude", StartedMS: 1,
	}); err != nil {
		t.Fatal(err)
	}
	childEnv, _ := taskCmdFakeHcEnv(t, env, "t-child", []fakecli.Rule{
		{Argv: []string{"get", "t-child", "--json"}, Stdout: taskCmdHcRecord("t-child", "", "t-parent")},
		{Argv: []string{"get", "t-parent", "--json"}, Stdout: taskCmdHcRecord("t-parent", "hc-t1dz8", "")},
	})
	doc := taskCmdCreateJSON(t, childEnv, cwd, "child task")
	if doc["created_by"] != "hc-t1dz8" {
		t.Fatalf("child created_by=%v, want hc-t1dz8", doc["created_by"])
	}
	id := strconv.FormatInt(int64(doc["task"].(float64)), 10)
	if code, out, errOut := taskCmdRun(t, childEnv, cwd, "take", id); code != 0 {
		t.Fatalf("child take code=%d out=%q err=%q", code, out, errOut)
	} else {
		var taken map[string]any
		_ = json.Unmarshal([]byte(strings.TrimSpace(out)), &taken)
		holder, _ := taken["holder"].(map[string]any)
		if holder == nil || holder["session"] != sessionDir {
			t.Fatalf("child holder=%v, want session %s", holder, sessionDir)
		}
	}
}

// E4 (amendment): a caller with a valid registry hint whose pane is
// not in the roster is refused, and holds nothing.
func TestTaskCommandReleasedWorkerRefused(t *testing.T) {
	env, cwd, _ := taskCmdEnv(t, true)
	doc := taskCmdCreateJSON(t, env, cwd, "held by worker")
	id := strconv.FormatInt(int64(doc["task"].(float64)), 10)
	released := make(platform.Env, len(env))
	for k, v := range env {
		released[k] = v
	}
	released["HERDR_PANE_ID"] = "pane-gone"
	if code, _, errOut := taskCmdRun(t, released, cwd, "take", id); code != 3 || !strings.Contains(errOut, "roster") {
		t.Fatalf("released take code=%d err=%q, want 3 naming the roster", code, errOut)
	}
	if code, _, _ := taskCmdRun(t, released, cwd, "create", "released"); code != 3 {
		t.Fatalf("released create code=%d, want 3", code)
	}
	if got := taskCmdShowJSON(t, env, cwd, int64(doc["task"].(float64))); got["state"] != "todo" {
		t.Fatalf("after released take=%v, want still todo", got)
	}
}

// E5 (amendment): when Core does not answer, writes give 3 with one
// message; list gives 0 and makes no call.
func TestTaskCommandNoTransportAnswersThree(t *testing.T) {
	env, cwd := commandFixture(t)
	hcEnv, fakeHcDir := taskCmdFakeHcEnv(t, env, "t9", nil)
	// List first, on a fresh fake: the only hc launch allowed is the
	// one Run's transport resolution makes for every command; a list
	// that resolved the caller would add session reads of its own.
	code, out, errOut := runIn(t, []string{"task", "list"}, hcEnv, cwd)
	if code != 0 {
		t.Fatalf("list without Core code=%d out=%q err=%q, want 0", code, out, errOut)
	}
	calls, err := fakecli.ReadCalls(filepath.Join(fakeHcDir, "hc.calls.jsonl"))
	if err == nil && len(calls) > 1 {
		t.Fatalf("list made %d hc calls, want at most the transport resolution one", len(calls))
	}
	code, _, errOut = runIn(t, []string{"task", "create", "nope"}, hcEnv, cwd)
	if code != 3 || !strings.Contains(errOut, "soho init") || strings.Count(errOut, "\n") != 1 {
		t.Fatalf("create without Core code=%d err=%q, want one exit-3 message naming soho init", code, errOut)
	}
	// The legacy side: no herdr answer either.
	fakeDir := t.TempDir()
	if _, err := fakecli.Install(t, fakeDir, "herdr", nil); err != nil {
		t.Fatal(err)
	}
	herdrEnv := withFakeCLI(env, fakeDir)
	herdrEnv = withHostGit(t, herdrEnv, fakeDir)
	herdrEnv["HERDR_ENV"] = "1"
	delete(herdrEnv, "HERDR_WORKSPACE_ID")
	code, _, errOut = runIn(t, []string{"task", "create", "nope"}, herdrEnv, cwd)
	if code != 3 || !strings.Contains(errOut, "soho init") {
		t.Fatalf("create without herdr code=%d err=%q, want 3 naming soho init", code, errOut)
	}
}

// E6 (amendment): show as text has no claim; show --json has it.
func TestTaskCommandShowTextHasNoClaim(t *testing.T) {
	env, cwd, _ := taskCmdEnv(t, true)
	doc := taskCmdCreateJSON(t, env, cwd, "claim text")
	id := strconv.FormatInt(int64(doc["task"].(float64)), 10)
	if code, _, errOut := taskCmdRun(t, env, cwd, "take", id); code != 0 {
		t.Fatalf("take code=%d err=%q", code, errOut)
	}
	code, out, errOut := runIn(t, []string{"task", "show", id}, env, cwd)
	if code != 0 || strings.Contains(out, "claim:") {
		t.Fatalf("show text code=%d out=%q err=%q, want no claim line", code, out, errOut)
	}
	if got := taskCmdShowJSON(t, env, cwd, int64(doc["task"].(float64))); got["claim"] == nil {
		t.Fatalf("show --json=%v, want a claim", got)
	}
}

// Boundaries: bad numbers, empty and long titles, bad needs, flags.
func TestTaskCommandBoundaries(t *testing.T) {
	env, cwd, _ := taskCmdEnv(t, true)
	for _, bad := range []string{"0", "-1", "1.5", "x", ""} {
		code, _, _ := runIn(t, []string{"task", "show", bad}, env, cwd)
		if code != 2 {
			t.Fatalf("show %q code=%d, want 2", bad, code)
		}
	}
	code, _, _ := runIn(t, []string{"task", "show", "999"}, env, cwd)
	if code != 3 {
		t.Fatalf("show 999 code=%d, want 3", code)
	}
	if code, _, _ := taskCmdRun(t, env, cwd, "take", "999"); code != 3 {
		t.Fatalf("take 999 code=%d, want 3", code)
	}
	if code, _, _ := taskCmdRun(t, env, cwd, "create", ""); code != 2 {
		t.Fatalf("create empty title code=%d, want 2", code)
	}
	if code, _, _ := taskCmdRun(t, env, cwd, "create", "\x01\x02"); code != 2 {
		t.Fatalf("create control-only title code=%d, want 2", code)
	}
	doc := taskCmdCreateJSON(t, env, cwd, strings.Repeat("界", 201))
	if title, _ := doc["title"].(string); len([]rune(title)) != 200 {
		t.Fatalf("long title stored as %d runes, want 200", len([]rune(title)))
	}
	if code, _, _ := taskCmdRun(t, env, cwd, "create", "n", "--needs", "0"); code != 2 {
		t.Fatalf("create --needs 0 code=%d, want 2", code)
	}
	if code, _, _ := taskCmdRun(t, env, cwd, "create", "n", "--needs", "1.5"); code != 2 {
		t.Fatalf("create --needs 1.5 code=%d, want 2", code)
	}
	if code, _, errOut := taskCmdRun(t, env, cwd, "create", "n", "--needs", "999"); code != 3 || !strings.Contains(errOut, "999") {
		t.Fatalf("create --needs 999 code=%d err=%q, want 3 naming the need", code, errOut)
	}
	if code, _, _ := runIn(t, []string{"task", "list", "--project", filepath.Join(cwd, "missing")}, env, cwd); code != 2 {
		t.Fatalf("list --project missing code=%d, want 2", code)
	}
	if code, _, _ := runIn(t, []string{"task", "list", "--all", "--project", cwd}, env, cwd); code != 2 {
		t.Fatalf("list --all --project code=%d, want 2", code)
	}
	if code, _, _ := runIn(t, []string{"task", "list", "--bogus"}, env, cwd); code != 2 {
		t.Fatalf("list --bogus code=%d, want 2", code)
	}
	if code, _, _ := runIn(t, []string{"task", "bogus"}, env, cwd); code != 2 {
		t.Fatalf("task bogus code=%d, want 2", code)
	}
}

// Finish and give-back need the holder; cancel needs no holder.
func TestTaskCommandHolderRules(t *testing.T) {
	env, cwd, _ := taskCmdEnv(t, true)
	doc := taskCmdCreateJSON(t, env, cwd, "holder")
	id := strconv.FormatInt(int64(doc["task"].(float64)), 10)
	if code, _, _ := taskCmdRun(t, env, cwd, "finish", id); code != 17 {
		t.Fatalf("finish untaken code=%d, want 17", code)
	}
	if code, _, _ := taskCmdRun(t, env, cwd, "take", id); code != 0 {
		t.Fatalf("take code=%d, want 0", code)
	}
	// A second caller cannot finish or give back or cancel a held task.
	other := make(platform.Env, len(env))
	for k, v := range env {
		other[k] = v
	}
	sd2 := filepath.Join(t.TempDir(), "state")
	if err := os.MkdirAll(sd2, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sd2, "agents.tsv"), []byte("other\tpane-2\tclaude\timplementer\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	other["SOHO_REGISTRY_DIR"] = sd2
	other["HERDR_PANE_ID"] = "pane-2"
	if code, _, _ := taskCmdRun(t, other, cwd, "finish", id); code != 17 {
		t.Fatalf("other finish code=%d, want 17", code)
	}
	if code, _, _ := taskCmdRun(t, other, cwd, "give-back", id); code != 17 {
		t.Fatalf("other give-back code=%d, want 17", code)
	}
	if code, _, _ := taskCmdRun(t, other, cwd, "cancel", id); code != 17 {
		t.Fatalf("other cancel held code=%d, want 17", code)
	}
	if code, _, _ := taskCmdRun(t, env, cwd, "give-back", id); code != 0 {
		t.Fatalf("holder give-back code=%d, want 0", code)
	}
	if got := taskCmdShowJSON(t, env, cwd, int64(doc["task"].(float64))); got["state"] != "todo" {
		t.Fatalf("after give-back=%v, want todo", got)
	}
	if code, _, _ := taskCmdRun(t, env, cwd, "take", id); code != 0 {
		t.Fatalf("retake code=%d, want 0", code)
	}
	if code, out, _ := taskCmdRun(t, env, cwd, "finish", id); code != 0 || !strings.Contains(out, `"outcome":"finished"`) {
		t.Fatalf("finish code=%d out=%q, want finished", code, out)
	}
	if code, _, _ := taskCmdRun(t, env, cwd, "cancel", id); code != 17 {
		t.Fatalf("cancel done code=%d, want 17", code)
	}
}

// A hostile title does not reach the terminal raw in text form.
func TestTaskCommandHostileTitleText(t *testing.T) {
	env, cwd, _ := taskCmdEnv(t, true)
	doc := taskCmdCreateJSON(t, env, cwd, "a\nb\x01c\x1b[31mred")
	code, out, errOut := runIn(t, []string{"task", "list"}, env, cwd)
	if code != 0 {
		t.Fatalf("list code=%d err=%q", code, errOut)
	}
	if strings.Contains(out, "\x1b") || strings.Contains(out, "\x01") {
		t.Fatalf("list text=%q, want no control characters", out)
	}
	_ = doc
}

// cancel needs a session, and a number that does not exist creates nothing.
func TestTaskCommandCancelRefusals(t *testing.T) {
	env, cwd := commandFixture(t)
	if code, _, errOut := runIn(t, []string{"task", "cancel", "1"}, env, cwd); code != 3 || !strings.Contains(errOut, "soho init") {
		t.Fatalf("cancel without session code=%d err=%q, want 3 naming soho init", code, errOut)
	}
	env, cwd, _ = taskCmdEnv(t, true)
	if code, _, errOut := taskCmdRun(t, env, cwd, "cancel", "1"); code != 3 || !strings.Contains(errOut, "no such task") {
		t.Fatalf("cancel of an unknown task code=%d err=%q, want 3", code, errOut)
	}
	if db := filepath.Join(env.Get("HOME"), ".local", "state", "soho", "soho.db"); fileExists(db) {
		t.Fatalf("cancel of an unknown task created %s", db)
	}
}

func fileExists(path string) bool {
	_, err := os.Lstat(path)
	return err == nil
}

// Done tasks are listed only with --done.
func TestTaskCommandListDone(t *testing.T) {
	env, cwd, _ := taskCmdEnv(t, true)
	taskCmdCreateJSON(t, env, cwd, "over")
	taskCmdCreateJSON(t, env, cwd, "open")
	for _, args := range [][]string{{"take", "1"}, {"finish", "1"}} {
		if code, _, errOut := taskCmdRun(t, env, cwd, args...); code != 0 {
			t.Fatalf("%v code=%d err=%q", args, code, errOut)
		}
	}
	if _, out, _ := taskCmdRun(t, env, cwd, "list"); strings.Contains(out, "over") || !strings.Contains(out, "open") {
		t.Fatalf("list = %q, want only the open task", out)
	}
	if _, out, _ := taskCmdRun(t, env, cwd, "list", "--done"); !strings.Contains(out, "over") || !strings.Contains(out, "open") {
		t.Fatalf("list --done = %q, want both", out)
	}
}

// A ticket of a task that nobody holds does not change its state.
func TestTaskCommandQueueStateNeedsHolder(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("queue is not supported on Windows")
	}
	env, cwd, _ := taskCmdEnv(t, true)
	qdir := filepath.Join(t.TempDir(), "queue")
	writeConfigFile(t, platform.UserConfigPath(platform.Current(), env),
		"queue_dir="+qdir+"\nqueue_slots=1\nqueue_pressure_wait_minutes=0\n")
	id := int64(taskCmdCreateJSON(t, env, cwd, "free")["task"].(float64))
	opts := queue.Options{Dir: qdir, Slots: 1, Env: env}
	ticket, err := queue.EnqueueWith(opts, queue.PriorityNormal, "old", "proj", queue.EnqueueSpec{Task: id, Test: true})
	if err != nil {
		t.Fatal(err)
	}
	if got := taskCmdShowJSON(t, env, cwd, id); got["state"] != "todo" {
		t.Fatalf("free task with a waiting ticket = %v, want todo", got["state"])
	}
	hold, err := queue.Acquire(context.Background(), opts, ticket, 10*time.Millisecond, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = hold.Release() }()
	if got := taskCmdShowJSON(t, env, cwd, id); got["state"] != "todo" {
		t.Fatalf("free task with a held slot = %v, want todo", got["state"])
	}
}

// The text of an error has no terminal escape, whatever the name of the holder
// or the folder of the session.
func TestTaskCommandErrorsHaveNoEscape(t *testing.T) {
	env, cwd, _ := taskCmdEnv(t, true)
	taskCmdCreateJSON(t, env, cwd, "held")
	store, err := tasks.Open(context.Background(), env, "test")
	if err != nil {
		t.Fatal(err)
	}
	other := tasks.Holder{State: filepath.Join(t.TempDir(), "s"), Agent: "bad\x1b[31m"}
	if _, err := store.Take(context.Background(), 1, other, time.Hour); err != nil {
		t.Fatal(err)
	}
	_ = store.Close()
	for _, args := range [][]string{{"finish", "1"}, {"take", "1"}, {"cancel", "1"}} {
		code, _, errOut := taskCmdRun(t, env, cwd, args...)
		if code != 17 || strings.Contains(errOut, "\x1b") {
			t.Fatalf("%v code=%d err=%q, want 17 without an escape", args, code, errOut)
		}
	}
}

// A worker whose session folder is gone is not the orchestrator.
func TestTaskCommandRegistryGone(t *testing.T) {
	env, cwd := commandFixture(t)
	if err := os.MkdirAll(filepath.Join(env.Get("SOHO_DIR"), "ws"), 0o700); err != nil {
		t.Fatal(err)
	}
	if code, _, errOut := taskCmdCreate(t, env, cwd, "orchestrator"); code != 0 {
		t.Fatalf("control create code=%d err=%q", code, errOut)
	}
	for _, dir := range []string{filepath.Join(t.TempDir(), "gone"), "relative"} {
		env["SOHO_REGISTRY_DIR"] = dir
		if code, _, errOut := taskCmdCreate(t, env, cwd, "worker"); code != 3 || !strings.Contains(errOut, "is gone") {
			t.Fatalf("SOHO_REGISTRY_DIR=%s: create code=%d err=%q, want 3", dir, code, errOut)
		}
	}
}

// A link to a subfolder of a repository names the repository.
func TestTaskCommandProjectLinkToSubfolder(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symbolic links need a privilege on Windows")
	}
	env, cwd, _ := taskCmdEnv(t, true)
	project := taskCmdMakeProject(t, "linked")
	sub := filepath.Join(project, "sub")
	if err := os.MkdirAll(sub, 0o700); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(t.TempDir(), "alias")
	if err := os.Symlink(sub, link); err != nil {
		t.Fatal(err)
	}
	direct := taskCmdCreateJSON(t, env, cwd, "direct", "--project", project)
	linked := taskCmdCreateJSON(t, env, cwd, "linked", "--project", link)
	if direct["project"] != linked["project"] {
		t.Fatalf("project by link = %v, want %v", linked["project"], direct["project"])
	}
}

// A wrong queue configuration does not stop a read.
func TestTaskCommandWrongQueueConfig(t *testing.T) {
	env, cwd, _ := taskCmdEnv(t, true)
	taskCmdCreateJSON(t, env, cwd, "held")
	if code, _, errOut := taskCmdRun(t, env, cwd, "take", "1"); code != 0 {
		t.Fatalf("take code=%d err=%q", code, errOut)
	}
	for _, line := range []string{"queue_slots=9223372036854775807", "queue_dir=relative-queue"} {
		writeConfigFile(t, platform.UserConfigPath(platform.Current(), env), line+"\n")
		code, out, errOut := taskCmdRun(t, env, cwd, "list")
		if code != 0 || !strings.Contains(out, "working") || errOut != "" {
			t.Fatalf("%s: list code=%d out=%q err=%q, want working and no message", line, code, out, errOut)
		}
	}
}

// After -- everything is the title.
func TestTaskCommandTitleWithDashes(t *testing.T) {
	env, cwd, _ := taskCmdEnv(t, true)
	if doc := taskCmdCreateJSON(t, env, cwd, "--", "--memory-max is ignored"); doc["title"] != "--memory-max is ignored" {
		t.Fatalf("title = %v", doc["title"])
	}
}

// Every form answers 4 for a database that cannot be used, and every form that
// writes is refused by SOHO_NOWRITE.
func TestTaskCommandDatabaseFailures(t *testing.T) {
	env, cwd, _ := taskCmdEnv(t, true)
	taskCmdCreateJSON(t, env, cwd, "one")
	db := filepath.Join(env.Get("HOME"), ".local", "state", "soho", "soho.db")
	writes := [][]string{{"create", "x"}, {"take", "1"}, {"finish", "1"}, {"give-back", "1"}, {"cancel", "1"}}
	env["SOHO_NOWRITE"] = "1"
	for _, args := range writes {
		if code, _, errOut := taskCmdRun(t, env, cwd, args...); code != 2 || !strings.Contains(errOut, "SOHO_NOWRITE") {
			t.Fatalf("NOWRITE %v code=%d err=%q, want 2", args, code, errOut)
		}
	}
	delete(env, "SOHO_NOWRITE")
	for _, suffix := range []string{"-wal", "-shm"} {
		_ = os.Remove(db + suffix)
	}
	if err := os.WriteFile(db, []byte(strings.Repeat("this is not a database\n", 400)), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, args := range append(writes, []string{"list"}, []string{"show", "1"}) {
		if code, _, errOut := taskCmdRun(t, env, cwd, args...); code != 4 || errOut == "" {
			t.Fatalf("damaged %v code=%d err=%q, want 4 with a message", args, code, errOut)
		}
	}
}
