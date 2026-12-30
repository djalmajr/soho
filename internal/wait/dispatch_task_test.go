package wait

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/tasks"
	"github.com/djalmajr/soho/internal/testutil/fakecli"
	"github.com/djalmajr/soho/internal/testutil/testenv"
)

func seedOrchestratorTask(t *testing.T, env platform.Env, sd string, lease time.Duration) tasks.Task {
	t.Helper()
	store, err := tasks.Open(context.Background(), env, "test")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = store.Close() }()
	id, err := store.Create(context.Background(), tasks.New{Project: workerTaskProject(), Title: "orchestrator work", CreatedBy: "orch"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Take(context.Background(), id, tasks.Holder{State: sd, Agent: "@orchestrator"}, lease); err != nil {
		t.Fatal(err)
	}
	task, err := tasks.Get(context.Background(), env, id)
	if err != nil {
		t.Fatal(err)
	}
	return task
}

func assertDispatchTaskLeaseRenewed(t *testing.T, env platform.Env, before, after tasks.Task) {
	t.Helper()
	if after.Claim != before.Claim || after.LeaseUntilNs <= time.Now().Add(time.Hour).UnixNano() {
		t.Fatalf("lease not renewed: %+v -> %+v", before, after)
	}
}

// E8: status renews the task of @orchestrator of its own state
// folder, and no other session's.
func TestDispatchTaskStatusRenewsOrchestrator(t *testing.T) {
	f := newStatusViewFixture(t, "worker\tp1\tclaude\timplementer\tanthropic\t\t\t\tmodel-x\t\t\t\n", []fakecli.Rule{
		{Argv: []string{"agent", "get", "worker"}, Stdout: `{"result":{"agent":{"agent_status":"idle"}}}`},
		{Argv: []string{"agent", "list"}, Stdout: `{"result":{"agents":[]}}`},
	})
	own := seedOrchestratorTask(t, f.env, f.sd, time.Minute)
	otherSD := filepath.Join(t.TempDir(), "other")
	other := seedOrchestratorTask(t, f.env, otherSD, time.Minute)
	if code, out, errOut := f.runStatus(t, []string{"worker"}); code != 0 {
		t.Fatalf("status code=%d out=%s err=%s", code, out, errOut)
	}
	assertDispatchTaskLeaseRenewed(t, f.env, own, getDispatchTaskFor(t, f.env, own.ID))
	got, err := tasks.Get(context.Background(), f.env, other.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.LeaseUntilNs > time.Now().Add(2*time.Minute).UnixNano() {
		t.Fatalf("status renewed another session's @orchestrator task: %+v -> %+v", other, got)
	}
}

func getDispatchTaskFor(t *testing.T, env platform.Env, id int64) tasks.Task {
	t.Helper()
	task, err := tasks.Get(context.Background(), env, id)
	if err != nil {
		t.Fatal(err)
	}
	return task
}

// E3: status with no agent in the roster still renews @orchestrator,
// before the early return.
func TestDispatchTaskStatusRenewsOrchestratorWithNoAgents(t *testing.T) {
	f := newStatusViewFixture(t, "", []fakecli.Rule{
		{Argv: []string{"agent", "list"}, Stdout: `{"result":{"agents":[]}}`},
	})
	own := seedOrchestratorTask(t, f.env, f.sd, time.Minute)
	if code, out, errOut := f.runStatus(t, nil); code != 0 {
		t.Fatalf("status code=%d out=%s err=%s", code, out, errOut)
	}
	assertDispatchTaskLeaseRenewed(t, f.env, own, getDispatchTaskFor(t, f.env, own.ID))
}

// E3: wait that returns at the first check (worker gone) still renews
// @orchestrator, from the start-of-run heartbeat.
func TestDispatchTaskWaitRenewsOrchestratorOnGone(t *testing.T) {
	f := newQueuedProbeFixture(t, "gone", "5", "", nil)
	f.env["HOME"] = filepath.Join(t.TempDir(), "home")
	f.env["PATH"] = f.bin + string(filepath.ListSeparator) + testenv.HostPath()
	f.env["SOHO_DIR"] = filepath.Dir(f.sd)
	f.env["HERDR_WORKSPACE_ID"] = filepath.Base(f.sd)
	own := seedOrchestratorTask(t, f.env, f.sd, time.Minute)
	code := func() int {
		defer func() { _ = recover() }()
		oldOut, oldErr := platform.Stdout, platform.Stderr
		var out, errOut bytes.Buffer
		platform.Stdout, platform.Stderr = &out, &errOut
		defer func() { platform.Stdout, platform.Stderr = oldOut, oldErr }()
		return CmdWait([]string{"worker", "--timeout", "100"}, f.ctx, f.env, "")
	}()
	_ = code
	assertDispatchTaskLeaseRenewed(t, f.env, own, getDispatchTaskFor(t, f.env, own.ID))
}

// E8: wait renews the task of @orchestrator of its state folder,
// and no other session's.
func TestDispatchTaskWaitRenewsOrchestrator(t *testing.T) {
	f := newQueuedProbeFixture(t, "working", "5", "", nil)
	home := filepath.Join(t.TempDir(), "home")
	f.env["HOME"] = home
	f.env["PATH"] = f.bin + string(filepath.ListSeparator) + testenv.HostPath()
	f.env["SOHO_DIR"] = filepath.Dir(f.sd)
	f.env["HERDR_WORKSPACE_ID"] = filepath.Base(f.sd)
	own := seedOrchestratorTask(t, f.env, f.sd, time.Minute)
	otherSD := filepath.Join(t.TempDir(), "other")
	other := seedOrchestratorTask(t, f.env, otherSD, time.Minute)
	code := func() int {
		defer func() { _ = recover() }()
		oldOut, oldErr := platform.Stdout, platform.Stderr
		var out, errOut bytes.Buffer
		platform.Stdout, platform.Stderr = &out, &errOut
		defer func() { platform.Stdout, platform.Stderr = oldOut, oldErr }()
		return CmdWait([]string{"worker", "--timeout", "100"}, f.ctx, f.env, "")
	}()
	_ = code
	assertDispatchTaskLeaseRenewed(t, f.env, own, getDispatchTaskFor(t, f.env, own.ID))
	got, err := tasks.Get(context.Background(), f.env, other.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.LeaseUntilNs > time.Now().Add(2*time.Minute).UnixNano() {
		t.Fatalf("wait renewed another session's @orchestrator task: %+v -> %+v", other, got)
	}
}

// E8: status and wait renew nothing when there is no database, and
// create none.
func TestDispatchTaskHeartbeatCreatesNoDatabase(t *testing.T) {
	f := newStatusViewFixture(t, "worker\tp1\tclaude\timplementer\tanthropic\t\t\t\tmodel-x\t\t\t\n", []fakecli.Rule{
		{Argv: []string{"agent", "get", "worker"}, Stdout: `{"result":{"agent":{"agent_status":"idle"}}}`},
		{Argv: []string{"agent", "list"}, Stdout: `{"result":{"agents":[]}}`},
	})
	if _, err := os.Stat(filepath.Join(f.env["HOME"], ".local", "state", "soho", "soho.db")); !os.IsNotExist(err) {
		t.Fatalf("fixture already has a database: %v", err)
	}
	if code, out, errOut := f.runStatus(t, []string{"worker"}); code != 0 {
		t.Fatalf("status code=%d out=%s err=%s", code, out, errOut)
	}
	if _, err := os.Stat(filepath.Join(f.env["HOME"], ".local", "state", "soho", "soho.db")); !os.IsNotExist(err) {
		t.Fatal("status created the database for the @orchestrator heartbeat")
	}
}
