package cli

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/djalmajr/soho/internal/localdb"
	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/tasks"
	"github.com/djalmajr/soho/internal/testutil/fakecli"
)

func workerTaskList(t *testing.T, env platform.Env) []tasks.Task {
	t.Helper()
	list, err := tasks.List(context.Background(), env, "")
	if err != nil {
		t.Fatalf("tasks.List: %v", err)
	}
	return list
}

func workerTaskDispatch(t *testing.T, f *dispatchArrivalFixture, args ...string) (int, string, string) {
	t.Helper()
	f.env["SOHO_PROMPT_CHECK_SECONDS"] = "0"
	return f.run(t, args...)
}

func TestWorkerTaskDispatchCreatesWorkingTask(t *testing.T) {
	f := newDispatchArrivalFixture(t, "idle", 1, 2, "", "0")
	code, out, stderr := workerTaskDispatch(t, f, "worker", f.brief, "--no-wait")
	if code != 0 {
		t.Fatalf("dispatch code=%d out=%s stderr=%s", code, out, stderr)
	}
	list := workerTaskList(t, f.env)
	if len(list) != 1 {
		t.Fatalf("tasks = %+v, want exactly one", list)
	}
	task := list[0]
	sd := filepath.Join(f.state, "ws")
	if task.State != tasks.StateWorking || task.Holder != (tasks.Holder{State: sd, Agent: "worker"}) {
		t.Fatalf("task = %+v, want working held by %s/worker", task, sd)
	}
	if task.Title != "implementer: brief" {
		t.Fatalf("title = %q, want %q", task.Title, "implementer: brief")
	}
	if task.Project != f.root {
		t.Fatalf("project = %q, want the orchestrator root %q", task.Project, f.root)
	}
	raw, err := os.ReadFile(f.brief)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(raw)
	wantKey := "brief:" + hex.EncodeToString(sum[:]) + ":worker"
	if task.Key != wantKey {
		t.Fatalf("key = %q, want %q", task.Key, wantKey)
	}
	if task.CreatedBy != "ws" {
		t.Fatalf("CreatedBy = %q, want the session name ws", task.CreatedBy)
	}
}

func TestWorkerTaskCorrectionSharesSliceTask(t *testing.T) {
	f := newDispatchArrivalFixture(t, "idle", 1, 2, "", "0")
	if err := os.WriteFile(f.brief, []byte("# Goal\n\nSlice: my-slice\n\nFirst round.\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if code, out, stderr := workerTaskDispatch(t, f, "worker", f.brief, "--no-wait"); code != 0 {
		t.Fatalf("first dispatch code=%d out=%s stderr=%s", code, out, stderr)
	}
	first := workerTaskList(t, f.env)
	if len(first) != 1 || first[0].Key != "slice:my-slice" {
		t.Fatalf("first tasks = %+v, want one slice:my-slice task", first)
	}
	if err := os.WriteFile(f.brief, []byte("# Goal\n\nSlice: my-slice\n\nCorrection round.\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if code, out, stderr := workerTaskDispatch(t, f, "worker", f.brief, "--no-wait"); code != 0 {
		t.Fatalf("correction code=%d out=%s stderr=%s", code, out, stderr)
	}
	second := workerTaskList(t, f.env)
	if len(second) != 1 || second[0].ID != first[0].ID {
		t.Fatalf("correction tasks = %+v, want the same task %d", second, first[0].ID)
	}
}

func TestWorkerTaskAmendKeepsClaim(t *testing.T) {
	f := newDispatchArrivalFixture(t, "idle", 1, 2, "", "0")
	if code, out, stderr := workerTaskDispatch(t, f, "worker", f.brief, "--no-wait"); code != 0 {
		t.Fatalf("dispatch code=%d out=%s stderr=%s", code, out, stderr)
	}
	first := workerTaskList(t, f.env)
	if len(first) != 1 {
		t.Fatalf("tasks = %+v, want one", first)
	}
	if code, out, stderr := workerTaskDispatch(t, f, "worker", f.brief, "--no-wait", "--amend"); code != 0 {
		t.Fatalf("amend code=%d out=%s stderr=%s", code, out, stderr)
	}
	second := workerTaskList(t, f.env)
	if len(second) != 1 || second[0].ID != first[0].ID || second[0].Claim != first[0].Claim {
		t.Fatalf("amend tasks = %+v, want same task and claim as %+v", second, first)
	}
}

func TestWorkerTaskTwoReviewersGetTwoTasks(t *testing.T) {
	stateJSON := func(seq int) string {
		return `{"result":{"agent":{"agent_status":"idle","state_change_seq":` + string(rune('0'+seq)) + `}}}`
	}
	f := newDispatchArrivalFixture(t, "idle", 1, 2, "", "0",
		fakecli.Rule{Argv: []string{"agent", "get", "rev1"}, ArgvPrefix: true, Stdout: stateJSON(2)},
		fakecli.Rule{Argv: []string{"agent", "get", "rev2"}, ArgvPrefix: true, Stdout: stateJSON(2)},
		fakecli.Rule{Argv: []string{"agent", "prompt", "rev1"}, ArgvPrefix: true, Stdout: `{"result":{"submitted":true}}`},
		fakecli.Rule{Argv: []string{"agent", "prompt", "rev2"}, ArgvPrefix: true, Stdout: `{"result":{"submitted":true}}`},
	)
	if err := os.WriteFile(filepath.Join(f.root, "roles", "reviewer.md"), []byte("---\nname: Reviewer\nmode: read-only\n---\nRole body.\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	row := func(name string) string {
		return name + "\tw0test:p0a\tcodex\treviewer\topenai\t0\t\tnow\tgpt-5\ttask\treviewer\t\t\t\thigh\n"
	}
	roster := "# name\tpane\tkind\trole\tfamily\tcreated_pane\tcwd\tstarted\tmodel\tapprovals\troles\tlane\tmode\targs\teffort\n" + row("rev1") + row("rev2")
	if err := os.WriteFile(filepath.Join(f.state, "ws", "agents.tsv"), []byte(roster), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, agent := range []string{"rev1", "rev2"} {
		if code, out, stderr := workerTaskDispatch(t, f, agent, f.brief, "--no-wait"); code != 0 {
			t.Fatalf("dispatch %s code=%d out=%s stderr=%s", agent, code, out, stderr)
		}
	}
	list := workerTaskList(t, f.env)
	if len(list) != 2 {
		t.Fatalf("tasks = %+v, want two, one per reviewer", list)
	}
	if list[0].Holder.Agent == list[1].Holder.Agent || list[0].Key == list[1].Key {
		t.Fatalf("reviewer tasks share holder or key: %+v", list)
	}
}

func TestWorkerTaskUndoneSendKeepsPreviousTask(t *testing.T) {
	f := newDispatchArrivalFixture(t, "idle", 1, 2, "", "0")
	if code, out, stderr := workerTaskDispatch(t, f, "worker", f.brief, "--no-wait"); code != 0 {
		t.Fatalf("first dispatch code=%d out=%s stderr=%s", code, out, stderr)
	}
	first := workerTaskList(t, f.env)
	if len(first) != 1 || first[0].State != tasks.StateWorking {
		t.Fatalf("first tasks = %+v, want one working", first)
	}
	// Switch to a fake that refuses the prompt: the send is undone,
	// so no new task begins and the previous one stays held.
	bin := t.TempDir()
	if _, err := fakecli.Install(t, bin, "herdr", []fakecli.Rule{
		{Argv: []string{"agent", "list"}, ArgvPrefix: true, Stdout: `{"result":{"agents":[]}}`},
		{Argv: []string{"agent", "get", "worker"}, ArgvPrefix: true, Stdout: `{"result":{"agent":{"agent_status":"idle","state_change_seq":2}}}`},
		{Argv: []string{"agent", "prompt", "worker"}, ArgvPrefix: true, Code: 7, Stderr: "refused"},
	}); err != nil {
		t.Fatal(err)
	}
	f.env["PATH"], f.env["SOHO_FAKECLI_CONFIG"] = bin, bin
	code, _, _ := workerTaskDispatch(t, f, "worker", f.brief, "--no-wait", "--resend")
	if code == 0 {
		t.Fatal("undone dispatch returned success")
	}
	second := workerTaskList(t, f.env)
	if len(second) != 1 || second[0].ID != first[0].ID || second[0].Claim != first[0].Claim || second[0].Holder != first[0].Holder {
		t.Fatalf("after undone send tasks = %+v, want unchanged %+v", second, first)
	}
}

// An hc amendment whose send is not started is undone: the task
// keeps its lease exactly, so the defer must not begin it.
func TestWorkerTaskHcAmendNotStartedKeepsLease(t *testing.T) {
	hcRules := func(started string) []fakecli.Rule {
		return append(guardProbeRules(), []fakecli.Rule{
			{Argv: []string{"get", "worker", "--json"}, ArgvPrefix: true, Stdout: hcWorkerGet(7, "idle")},
			{Argv: []string{"send", "--if", "idle", "--json", "--", "worker"}, ArgvPrefix: true, Stdout: `{"turn":7,"started":` + started + `}`},
			{Argv: []string{"read", "worker"}, ArgvPrefix: true},
		}...)
	}
	f := newDispatchHcFixture(t, hcRules("true"))
	if code, out, errText := f.run(t, "worker", f.brief, "--no-wait"); code != 0 {
		t.Fatalf("first dispatch code=%d out=%s stderr=%s", code, out, errText)
	}
	list := workerTaskList(t, f.env)
	if len(list) != 1 || list[0].State != tasks.StateWorking {
		t.Fatalf("tasks after first dispatch = %+v, want one working", list)
	}
	before := list[0]
	// Switch to a fake that does not start the amendment's turn.
	bin := t.TempDir()
	if _, err := fakecli.Install(t, bin, "hc", append([]fakecli.Rule{
		{Argv: []string{"get", "t1", "--json"}, ArgvPrefix: true, Stdout: hcDispatchCaller},
		{Argv: []string{"ls", "--label", "soho.session=sX", "--json"}, ArgvPrefix: true, Stdout: hcDispatchSessionLS},
	}, hcRules("false")...)); err != nil {
		t.Fatal(err)
	}
	f.env["PATH"], f.env["SOHO_FAKECLI_CONFIG"] = bin, bin
	time.Sleep(1100 * time.Millisecond)
	code, _, _ := f.run(t, "worker", f.brief, "--no-wait", "--amend")
	if code == 0 {
		t.Fatal("undone hc amendment returned success")
	}
	after := workerTaskList(t, f.env)
	if len(after) != 1 || after[0].ID != before.ID || after[0].LeaseUntilNs != before.LeaseUntilNs || after[0].Claim != before.Claim {
		t.Fatalf("after undone hc amendment tasks = %+v, want unchanged %+v", after, before)
	}
}

func seedWorkerTask(t *testing.T, env platform.Env, sd, agent string, lease time.Duration) tasks.Task {
	t.Helper()
	store, err := tasks.Open(context.Background(), env, "test")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = store.Close() }()
	claim, err := store.Begin(context.Background(), tasks.BeginRequest{
		Holder: tasks.Holder{State: sd, Agent: agent},
		New:    tasks.New{Project: absTestProject(t), Title: "work", CreatedBy: "orch"},
		Key:    "slice:seed",
	}, lease)
	if err != nil {
		t.Fatal(err)
	}
	task, err := tasks.Get(context.Background(), env, claim.Task)
	if err != nil {
		t.Fatal(err)
	}
	return task
}

func absTestProject(t *testing.T) string {
	t.Helper()
	if runtime.GOOS == "windows" {
		return `C:\proj`
	}
	return "/proj"
}

func TestWorkerTaskAcceptEndsFinished(t *testing.T) {
	f := soh269AcceptFixture(t, "idle", true)
	seed := seedWorkerTask(t, f.env, f.state, "worker", 2*time.Hour)
	r := f.runCommand(t, "accept", "worker", "--keep", "reuse")
	if r.code != 0 {
		t.Fatalf("accept exit=%d stdout=%q stderr=%q", r.code, r.stdout, r.stderr)
	}
	list := workerTaskList(t, f.env)
	if len(list) != 1 || list[0].ID != seed.ID || list[0].State != tasks.StateDone || list[0].Outcome != tasks.Finished || list[0].Holder != (tasks.Holder{}) {
		t.Fatalf("after accept tasks = %+v, want task %d done finished", list, seed.ID)
	}
}

func TestWorkerTaskReleaseForceNoReportBackToTodo(t *testing.T) {
	f := newReleaseFixture(t, "idle", "")
	seed := seedWorkerTask(t, f.env, f.state, "worker", 2*time.Hour)
	r := f.run(t, "worker", "--force")
	if r.code != 0 {
		t.Fatalf("release exit=%d stdout=%q stderr=%q", r.code, r.stdout, r.stderr)
	}
	list := workerTaskList(t, f.env)
	if len(list) != 1 || list[0].ID != seed.ID || list[0].State != tasks.StateTodo || list[0].Holder != (tasks.Holder{}) {
		t.Fatalf("after release --force tasks = %+v, want task %d todo without holder", list, seed.ID)
	}
}

func TestWorkerTaskReleasePointerOnlyReportBackToTodo(t *testing.T) {
	f := newReleaseFixture(t, "idle", "")
	// A pointer naming a report that does not exist is not ready.
	addReleaseReport(t, f.state, "worker", true)
	seed := seedWorkerTask(t, f.env, f.state, "worker", 2*time.Hour)
	r := f.run(t, "worker", "--force")
	if r.code != 0 {
		t.Fatalf("release exit=%d stdout=%q stderr=%q", r.code, r.stdout, r.stderr)
	}
	list := workerTaskList(t, f.env)
	if len(list) != 1 || list[0].ID != seed.ID || list[0].State != tasks.StateTodo || list[0].Holder != (tasks.Holder{}) {
		t.Fatalf("after release tasks = %+v, want task %d todo without holder", list, seed.ID)
	}
}

func TestWorkerTaskAcceptAfterLeaseExpiryFinishes(t *testing.T) {
	f := soh269AcceptFixture(t, "idle", true)
	seed := seedWorkerTask(t, f.env, f.state, "worker", time.Minute)
	// The machine slept through the lease: expire it in the database
	// before accept runs in the morning.
	raw, err := localdb.Open(context.Background(), f.env, "test")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := raw.SQL().Exec("UPDATE tasks SET lease_until_ns = 1 WHERE id = ?", seed.ID); err != nil {
		t.Fatal(err)
	}
	_ = raw.Close()
	r := f.runCommand(t, "accept", "worker")
	if r.code != 0 {
		t.Fatalf("accept exit=%d stdout=%q stderr=%q", r.code, r.stdout, r.stderr)
	}
	list := workerTaskList(t, f.env)
	if len(list) != 1 || list[0].ID != seed.ID || list[0].State != tasks.StateDone || list[0].Outcome != tasks.Finished {
		t.Fatalf("after accept tasks = %+v, want task %d done finished despite the expired lease", list, seed.ID)
	}
}

// holdWorkerTaskLock takes a BEGIN IMMEDIATE on env's database and
// returns the unlock that releases it.
func holdWorkerTaskLock(t *testing.T, env platform.Env) func() {
	t.Helper()
	db, err := localdb.Open(context.Background(), env, "test")
	if err != nil {
		t.Fatal(err)
	}
	conn, err := db.SQL().Conn(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := conn.ExecContext(context.Background(), "BEGIN IMMEDIATE"); err != nil {
		t.Fatal(err)
	}
	return func() {
		_, _ = conn.ExecContext(context.Background(), "ROLLBACK")
		_ = conn.Close()
		_ = db.Close()
	}
}

func TestWorkerTaskAcceptLockedMatchesUnlocked(t *testing.T) {
	f := soh269AcceptFixture(t, "idle", true)
	seed := seedWorkerTask(t, f.env, f.state, "worker", 2*time.Hour)
	started := time.Now()
	unlocked := f.runCommand(t, "accept", "worker")
	unlockedElapsed := time.Since(started)
	if unlocked.code != 0 {
		t.Fatalf("unlocked accept exit=%d stdout=%q stderr=%q", unlocked.code, unlocked.stdout, unlocked.stderr)
	}
	// Restore the same fixture and a held task, then run accept
	// against a locked database: same answer, at most 3 s longer.
	if err := os.WriteFile(filepath.Join(f.state, "agents.tsv"), []byte("# header\n"+releaseRow("worker", "p-worker", "1", "implementer", false, "/tmp/work")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	addReleaseReport(t, f.state, "worker", false)
	_ = os.Remove(filepath.Join(f.state, "accepted", "worker"))
	seed = seedWorkerTask(t, f.env, f.state, "worker", 2*time.Hour)
	unlock := holdWorkerTaskLock(t, f.env)
	started = time.Now()
	locked := f.runCommand(t, "accept", "worker")
	lockedElapsed := time.Since(started)
	unlock()
	if locked.code != unlocked.code || locked.stdout != unlocked.stdout || locked.stderr != unlocked.stderr {
		t.Fatalf("locked accept code=%d stdout=%q stderr=%q, want the unlocked %d %q %q", locked.code, locked.stdout, locked.stderr, unlocked.code, unlocked.stdout, unlocked.stderr)
	}
	if lockedElapsed > unlockedElapsed+3*time.Second {
		t.Fatalf("locked accept took %v, unlocked %v, want at most 3 s longer", lockedElapsed, unlockedElapsed)
	}
	held, err := tasks.Get(context.Background(), f.env, seed.ID)
	if err != nil || held.State != tasks.StateWorking || held.Holder != (tasks.Holder{State: f.state, Agent: "worker"}) {
		t.Fatalf("locked accept changed the held task: %+v, %v", held, err)
	}
}

func TestWorkerTaskLockedDatabaseDispatchUnchanged(t *testing.T) {
	f := newDispatchArrivalFixture(t, "idle", 1, 2, "", "0")
	db, err := localdb.Open(context.Background(), f.env, "test")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	conn, err := db.SQL().Conn(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	if _, err := conn.ExecContext(context.Background(), "BEGIN IMMEDIATE"); err != nil {
		t.Fatal(err)
	}
	defer func() { _, _ = conn.ExecContext(context.Background(), "ROLLBACK") }()
	started := time.Now()
	code, out, _ := workerTaskDispatch(t, f, "worker", f.brief, "--no-wait")
	elapsed := time.Since(started)
	if code != 0 {
		t.Fatalf("locked dispatch code=%d out=%s", code, out)
	}
	if !strings.Contains(out, `"wait_status":"submitted"`) {
		t.Fatalf("locked dispatch out=%s, want submitted as without a database", out)
	}
	if elapsed > 6*time.Second {
		t.Fatalf("locked dispatch took %v, want the two-second call bound", elapsed)
	}
	// The lock holder is the test itself: no task was recorded while
	// the database was locked.
	if list := workerTaskList(t, f.env); len(list) != 0 {
		t.Fatalf("locked dispatch recorded tasks = %+v, want none", list)
	}
	raw, err := os.ReadFile(filepath.Join(f.state, "ws", "friction.log"))
	if err != nil {
		t.Fatalf("friction log missing after locked dispatch: %v", err)
	}
	if n := strings.Count(string(raw), "worktask:"); n != 1 {
		t.Fatalf("friction log = %q, want exactly one worktask line", raw)
	}
}

// A send that reaches the ceiling is uncertain: the pointer stays, so the
// task begins.
func TestWorkerTaskUncertainSendBegins(t *testing.T) {
	f, _, _, _ := newHcAmendCeilingFixture(t, []fakecli.Rule{
		{Argv: []string{"get", "worker", "--json"}, ArgvPrefix: true, Stdout: hcWorkerGet(7, "idle")},
		{Argv: []string{"send"}, ArgvPrefix: true, Delay: 1300, Code: 1, Stderr: "send did not finish\n"},
	})
	code, out, stderr := f.run(t, "worker", f.brief, "--amend", "--no-wait")
	if code != 15 {
		t.Fatalf("dispatch code=%d out=%q stderr=%q", code, out, stderr)
	}
	if list := workerTaskList(t, f.env); len(list) != 1 || list[0].State != tasks.StateWorking || list[0].Holder.Agent != "worker" {
		t.Fatalf("tasks after an uncertain send = %+v, want one held by the worker", list)
	}
}

// reopen --redispatch sends the same brief again: the task goes on, with and
// without a finished report of the old worker.
func TestWorkerTaskReopenRedispatchKeepsTask(t *testing.T) {
	f := newReopenHcFixture(t)
	composed := filepath.Join(f.sd, "briefs", "worker-20261119T210000.md")
	raw := "# Role: implementer\n\n# Brief\n\n# Goal\n\nRedispatch this brief.\nSlice: my-slice\n\n# Report contract\n\nwrite it\n"
	if err := os.WriteFile(composed, []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}
	store, err := tasks.Open(context.Background(), f.env, "test")
	if err != nil {
		t.Fatal(err)
	}
	claim, err := store.Begin(context.Background(), tasks.BeginRequest{
		Holder: tasks.Holder{State: f.sd, Agent: "worker"},
		New:    tasks.New{Project: f.root, Title: "work", CreatedBy: "orch"},
		Key:    "slice:my-slice",
	}, 2*time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	_ = store.Close()
	if code, out, stderr := f.run(t, "reopen", "worker", "--kind", "claude", "--redispatch"); code != 0 {
		t.Fatalf("reopen code=%d out=%q stderr=%q", code, out, stderr)
	}
	if list := workerTaskList(t, f.env); len(list) != 1 || list[0].ID != claim.Task || list[0].State != tasks.StateWorking {
		t.Fatalf("tasks after the redispatch = %+v, want only task %d, working", list, claim.Task)
	}
}

// A send that Core refused before it wrote begins no task, also when the
// refusal arrives at the end of the ceiling.
func TestWorkerTaskRefusedSendAtCeilingBeginsNone(t *testing.T) {
	f, _, _, _ := newHcAmendCeilingFixture(t, []fakecli.Rule{
		{Argv: []string{"get", "worker", "--json"}, ArgvPrefix: true, Stdout: hcWorkerGet(7, "idle")},
		{Argv: []string{"send"}, ArgvPrefix: true, Code: 10, Stderr: `{"error":{"kind":"status_mismatch","message":"busy"}}`},
	})
	sent := func() bool {
		for _, call := range f.hcCalls(t) {
			if len(call.Argv) > 1 && call.Argv[0] == "send" && call.Argv[1] == "--if" {
				return true
			}
		}
		return false
	}
	oldNow := dispatchCeilingNow
	t.Cleanup(func() { dispatchCeilingNow = oldNow })
	dispatchCeilingNow = func() time.Time {
		if sent() {
			return oldNow().Add(time.Hour)
		}
		return oldNow()
	}
	code, out, stderr := f.run(t, "worker", f.brief, "--amend", "--no-wait")
	if code != 15 || !sent() {
		t.Fatalf("dispatch code=%d sent=%v out=%q stderr=%q", code, sent(), out, stderr)
	}
	if list := workerTaskList(t, f.env); len(list) != 0 {
		t.Fatalf("tasks after a refused send = %+v, want none", list)
	}
}
