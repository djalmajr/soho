package wait

import (
	"bytes"
	"context"
	"encoding/json"
	"path/filepath"
	"reflect"
	"runtime"
	"testing"
	"time"

	"github.com/djalmajr/soho/internal/localdb"
	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/tasks"
	"github.com/djalmajr/soho/internal/testutil/fakecli"
	"github.com/djalmajr/soho/internal/testutil/testenv"
)

func workerTaskSeed(t *testing.T, env platform.Env, sd, agent string, lease time.Duration) tasks.Task {
	t.Helper()
	store, err := tasks.Open(context.Background(), env, "test")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = store.Close() }()
	claim, err := store.Begin(context.Background(), tasks.BeginRequest{
		Holder: tasks.Holder{State: sd, Agent: agent},
		New:    tasks.New{Project: workerTaskProject(), Title: "work", CreatedBy: "orch"},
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

func workerTaskProject() string {
	if runtime.GOOS == "windows" {
		return `C:\proj`
	}
	return "/proj"
}

func TestWorkerTaskStatusRenewsAliveAgent(t *testing.T) {
	f := newStatusViewFixture(t, "worker\tp1\tclaude\timplementer\tanthropic\t\t\t\tmodel-x\t\t\t\n", []fakecli.Rule{
		{Argv: []string{"agent", "get", "worker"}, Stdout: `{"result":{"agent":{"agent_status":"idle"}}}`},
		{Argv: []string{"agent", "list"}, Stdout: `{"result":{"agents":[]}}`},
	})
	seed := workerTaskSeed(t, f.env, f.sd, "worker", time.Minute)
	if code, out, errOut := f.runStatus(t, []string{"worker"}); code != 0 {
		t.Fatalf("status code=%d out=%s err=%s", code, out, errOut)
	}
	got, err := tasks.Get(context.Background(), f.env, seed.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Claim != seed.Claim || got.LeaseUntilNs <= time.Now().Add(time.Hour).UnixNano() {
		t.Fatalf("status did not renew the short lease: %+v -> %+v", seed, got)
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

func setWorkerTaskLease(t *testing.T, env platform.Env, id int64, until time.Time) {
	t.Helper()
	db, err := localdb.Open(context.Background(), env, "test")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	if _, err := db.SQL().Exec("UPDATE tasks SET lease_until_ns = ? WHERE id = ?", until.UnixNano(), id); err != nil {
		t.Fatal(err)
	}
}

func TestWorkerTaskStatusLockedMatchesUnlocked(t *testing.T) {
	f := newStatusViewFixture(t, "worker\tp1\tclaude\timplementer\tanthropic\t\t\t\tmodel-x\t\t\t\nrev\tp2\tclaude\treviewer\tanthropic\t\t\t\tmodel-x\t\t\t\n", []fakecli.Rule{
		{Argv: []string{"agent", "get"}, ArgvPrefix: true, Stdout: `{"result":{"agent":{"agent_status":"idle"}}}`},
		{Argv: []string{"agent", "list"}, Stdout: `{"result":{"agents":[]}}`},
	})
	seed := workerTaskSeed(t, f.env, f.sd, "worker", time.Minute)
	started := time.Now()
	unlockedCode, unlockedOut, unlockedErr := f.runStatus(t, []string{"worker", "rev"})
	unlockedElapsed := time.Since(started)
	if unlockedCode != 0 {
		t.Fatalf("unlocked status code=%d out=%q err=%q", unlockedCode, unlockedOut, unlockedErr)
	}
	renewed, err := tasks.Get(context.Background(), f.env, seed.ID)
	if err != nil || renewed.LeaseUntilNs <= time.Now().Add(time.Hour).UnixNano() {
		t.Fatalf("unlocked status did not renew: %+v, %v", renewed, err)
	}
	setWorkerTaskLease(t, f.env, seed.ID, time.Now().Add(time.Minute))
	unlock := holdWorkerTaskLock(t, f.env)
	started = time.Now()
	lockedCode, lockedOut, lockedErr := f.runStatus(t, []string{"worker", "rev"})
	lockedElapsed := time.Since(started)
	unlock()
	if lockedCode != unlockedCode || lockedOut != unlockedOut || lockedErr != unlockedErr {
		t.Fatalf("locked status code=%d out=%q err=%q, want the unlocked %d %q %q", lockedCode, lockedOut, lockedErr, unlockedCode, unlockedOut, unlockedErr)
	}
	if lockedElapsed > unlockedElapsed+3*time.Second {
		t.Fatalf("locked status took %v, unlocked %v, want at most 3 s longer", lockedElapsed, unlockedElapsed)
	}
	held, err := tasks.Get(context.Background(), f.env, seed.ID)
	if err != nil || held.LeaseUntilNs > time.Now().Add(2*time.Minute).UnixNano() {
		t.Fatalf("locked status renewed the lease: %+v, %v", held, err)
	}
}

func TestWorkerTaskWaitLockedMatchesUnlocked(t *testing.T) {
	f := newQueuedProbeFixture(t, "working", "5", "", nil)
	home := filepath.Join(t.TempDir(), "home")
	f.env["HOME"] = home
	f.env["PATH"] = f.bin + string(filepath.ListSeparator) + testenv.HostPath()
	f.env["SOHO_DIR"] = filepath.Dir(f.sd)
	f.env["HERDR_WORKSPACE_ID"] = filepath.Base(f.sd)
	seed := workerTaskSeed(t, f.env, f.sd, "worker", time.Minute)
	runWait := func() (int, string, string, time.Duration) {
		started := time.Now()
		oldOut, oldErr := platform.Stdout, platform.Stderr
		var out, errOut bytes.Buffer
		platform.Stdout, platform.Stderr = &out, &errOut
		code := func() (code int) {
			defer func() {
				if value := recover(); value != nil {
					if exitErr, ok := value.(*platform.ExitError); ok {
						code = exitErr.Code
					} else {
						panic(value)
					}
				}
			}()
			return CmdWait([]string{"worker", "--timeout", "100"}, f.ctx, f.env, "")
		}()
		platform.Stdout, platform.Stderr = oldOut, oldErr
		return code, out.String(), errOut.String(), time.Since(started)
	}
	unlockedCode, unlockedOut, unlockedErr, unlockedElapsed := runWait()
	if renewed, err := tasks.Get(context.Background(), f.env, seed.ID); err != nil || renewed.LeaseUntilNs <= time.Now().Add(time.Hour).UnixNano() {
		t.Fatalf("unlocked wait did not renew: %+v, %v", renewed, err)
	}
	setWorkerTaskLease(t, f.env, seed.ID, time.Now().Add(time.Minute))
	unlock := holdWorkerTaskLock(t, f.env)
	lockedCode, lockedOut, lockedErr, lockedElapsed := runWait()
	unlock()
	if lockedCode != unlockedCode || lockedErr != unlockedErr {
		t.Fatalf("locked wait code=%d err=%q, want the unlocked %d %q", lockedCode, lockedErr, unlockedCode, unlockedErr)
	}
	// The timeout line is the same JSON except elapsed_ms, which
	// carries the two seconds the lock cost.
	var unlockedLine, lockedLine map[string]any
	if err := json.Unmarshal([]byte(unlockedOut), &unlockedLine); err != nil {
		t.Fatalf("unlocked wait stdout is not one JSON line: %q", unlockedOut)
	}
	if err := json.Unmarshal([]byte(lockedOut), &lockedLine); err != nil {
		t.Fatalf("locked wait stdout is not one JSON line: %q", lockedOut)
	}
	delete(unlockedLine, "elapsed_ms")
	delete(lockedLine, "elapsed_ms")
	if !reflect.DeepEqual(lockedLine, unlockedLine) {
		t.Fatalf("locked wait out=%v, want the unlocked %v", lockedLine, unlockedLine)
	}
	if lockedElapsed > unlockedElapsed+3*time.Second {
		t.Fatalf("locked wait took %v, unlocked %v, want at most 3 s longer", lockedElapsed, unlockedElapsed)
	}
	if held, err := tasks.Get(context.Background(), f.env, seed.ID); err != nil || held.LeaseUntilNs > time.Now().Add(2*time.Minute).UnixNano() {
		t.Fatalf("locked wait renewed the lease: %+v, %v", held, err)
	}
}

func TestWorkerTaskWaitRenewsAliveAgent(t *testing.T) {
	f := newQueuedProbeFixture(t, "working", "5", "", nil)
	home := filepath.Join(t.TempDir(), "home")
	f.env["HOME"] = home
	f.env["PATH"] = f.bin + string(filepath.ListSeparator) + testenv.HostPath()
	f.env["SOHO_DIR"] = filepath.Dir(f.sd)
	f.env["HERDR_WORKSPACE_ID"] = filepath.Base(f.sd)
	seed := workerTaskSeed(t, f.env, f.sd, "worker", time.Minute)
	code := func() int {
		defer func() { _ = recover() }()
		return CmdWait([]string{"worker", "--timeout", "100"}, f.ctx, f.env, "")
	}()
	_ = code
	got, err := tasks.Get(context.Background(), f.env, seed.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Claim != seed.Claim || got.LeaseUntilNs <= time.Now().Add(time.Hour).UnixNano() {
		t.Fatalf("wait did not renew the short lease: %+v -> %+v", seed, got)
	}
}
