package worktask

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/djalmajr/soho/internal/localdb"
	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/tasks"
	"github.com/djalmajr/soho/internal/testutil/testenv"
)

func worktaskEnv(t *testing.T) (platform.Env, string) {
	t.Helper()
	root := t.TempDir()
	sd := filepath.Join(root, "state", "ws")
	env := platform.Env{"HOME": filepath.Join(root, "home"), "PATH": testenv.HostPath()}
	env["XDG_STATE_HOME"] = filepath.Join(root, "xdg-state")
	env["LOCALAPPDATA"] = filepath.Join(root, "xdg-state")
	return env, sd
}

func TestKeyFor(t *testing.T) {
	if got := KeyFor(true, "slice-x", true, "abc", "worker"); got != "slice:slice-x" {
		t.Fatalf("edit slice key = %q", got)
	}
	if got := KeyFor(false, "slice-x", true, "abc", "worker"); got != "brief:abc:worker" {
		t.Fatalf("read-only key = %q, want brief key", got)
	}
	if got := KeyFor(true, "", false, "abc", "worker"); got != "brief:abc:worker" {
		t.Fatalf("malformed slice key = %q, want brief key", got)
	}
}

func TestBeginRoundTripThroughCurrentAndList(t *testing.T) {
	env, sd := worktaskEnv(t)
	Begin(env, tasks.BeginRequest{
		Holder: tasks.Holder{State: sd, Agent: "worker"},
		New:    tasks.New{Project: abs("/proj"), Title: "work", CreatedBy: "orch"},
		Key:    "slice:x",
	}, "test", NewFriction(filepath.Join(sd, "friction.log"), "dispatch"))
	current, found, err := tasks.Current(context.Background(), env, tasks.Holder{State: sd, Agent: "worker"})
	if err != nil || !found || current.Key != "slice:x" || current.Project != abs("/proj") {
		t.Fatalf("Current = %+v, %v, %v", current, found, err)
	}
	list, err := tasks.List(context.Background(), env, "")
	if err != nil || len(list) != 1 || list[0].ID != current.ID {
		t.Fatalf("List = %+v, %v", list, err)
	}
}

func TestRefusalSilencesThePathForAMinute(t *testing.T) {
	env, sd := worktaskEnv(t)
	if err := os.MkdirAll(sd, 0o700); err != nil {
		t.Fatal(err)
	}
	friction := NewFriction(filepath.Join(sd, "friction.log"), "dispatch")
	db, err := localdb.Open(context.Background(), env, "test")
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
	req := tasks.BeginRequest{
		Holder: tasks.Holder{State: sd, Agent: "worker"},
		New:    tasks.New{Project: abs("/proj"), Title: "work"},
		Key:    "slice:x",
	}
	Begin(env, req, "test", friction)
	raw, err := os.ReadFile(filepath.Join(sd, "friction.log"))
	if err != nil || len(raw) == 0 {
		t.Fatalf("first refused Begin wrote no friction line: %v", err)
	}
	second := time.Now()
	Begin(env, req, "test", friction)
	if time.Since(second) > time.Second {
		t.Fatalf("second Begin in the quiet minute took %v, want instant", time.Since(second))
	}
	raw2, _ := os.ReadFile(filepath.Join(sd, "friction.log"))
	if len(raw2) != len(raw) {
		t.Fatalf("second Begin wrote a line: %q -> %q", raw, raw2)
	}
	// Another database path in the same process still writes.
	env2, sd2 := worktaskEnv(t)
	Begin(env2, tasks.BeginRequest{
		Holder: tasks.Holder{State: sd2, Agent: "worker"},
		New:    tasks.New{Project: abs("/proj"), Title: "work"},
		Key:    "slice:x",
	}, "test", nil)
	if list, err := tasks.List(context.Background(), env2, ""); err != nil || len(list) != 1 {
		t.Fatalf("other path Begin = %+v, %v, want one task", list, err)
	}
}

func TestBeginRecordsTheGivenVersion(t *testing.T) {
	env, sd := worktaskEnv(t)
	Begin(env, tasks.BeginRequest{
		Holder: tasks.Holder{State: sd, Agent: "worker"},
		New:    tasks.New{Project: abs("/proj"), Title: "work"},
		Key:    "slice:x",
	}, "v-test", nil)
	db, err := localdb.Open(context.Background(), env, "other")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	var recorded string
	if err := db.SQL().QueryRow("SELECT value FROM meta WHERE key = 'version'").Scan(&recorded); err != nil {
		t.Fatal(err)
	}
	if recorded != "v-test" {
		t.Fatalf("meta.version = %q, want the version Begin was given", recorded)
	}
}

func TestEndAndHeartbeatDoNotCreateDatabase(t *testing.T) {
	env, sd := worktaskEnv(t)
	End(env, tasks.Holder{State: sd, Agent: "worker"}, true, nil)
	Heartbeat(env, tasks.Holder{State: sd, Agent: "worker"}, nil)
	path, err := localdb.Path(env)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("Heartbeat/End created the database: %v", err)
	}
}

func TestNowriteDoesNothing(t *testing.T) {
	env, sd := worktaskEnv(t)
	env["SOHO_NOWRITE"] = "1"
	Begin(env, tasks.BeginRequest{
		Holder: tasks.Holder{State: sd, Agent: "worker"},
		New:    tasks.New{Project: abs("/proj"), Title: "work"},
		Key:    "slice:x",
	}, "test", nil)
	path, _ := localdb.Path(env)
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("SOHO_NOWRITE=1 created the database: %v", err)
	}
}

func TestHeartbeatLeavesFreshLeaseAlone(t *testing.T) {
	env, sd := worktaskEnv(t)
	holder := tasks.Holder{State: sd, Agent: "worker"}
	Begin(env, tasks.BeginRequest{
		Holder: holder,
		New:    tasks.New{Project: abs("/proj"), Title: "work"},
		Key:    "slice:x",
	}, "test", nil)
	before, found, err := tasks.Current(context.Background(), env, holder)
	if err != nil || !found {
		t.Fatalf("Current = %v, %v, %v", before, found, err)
	}
	Heartbeat(env, holder, nil)
	after, found, err := tasks.Current(context.Background(), env, holder)
	if err != nil || !found || after.LeaseUntilNs != before.LeaseUntilNs || after.Claim != before.Claim {
		t.Fatalf("fresh heartbeat changed lease: %+v -> %+v, %v, %v", before, after, found, err)
	}
}

func TestHeartbeatRenewsShortLease(t *testing.T) {
	env, sd := worktaskEnv(t)
	holder := tasks.Holder{State: sd, Agent: "worker"}
	store, err := tasks.Open(context.Background(), env, "test")
	if err != nil {
		t.Fatal(err)
	}
	claim, err := store.Begin(context.Background(), tasks.BeginRequest{
		Holder: holder,
		New:    tasks.New{Project: abs("/proj"), Title: "work"},
		Key:    "slice:x",
	}, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	_ = store.Close()
	Heartbeat(env, holder, nil)
	current, found, err := tasks.Current(context.Background(), env, holder)
	if err != nil || !found || current.Claim != claim.Number || current.LeaseUntilNs <= time.Now().Add(time.Hour).UnixNano() {
		t.Fatalf("short heartbeat = %+v, %v, %v, want renewed lease", current, found, err)
	}
}

func TestHeartbeatRetakesLeaseOverInTheNight(t *testing.T) {
	env, sd := worktaskEnv(t)
	holder := tasks.Holder{State: sd, Agent: "worker"}
	store, err := tasks.Open(context.Background(), env, "test")
	if err != nil {
		t.Fatal(err)
	}
	claim, err := store.Begin(context.Background(), tasks.BeginRequest{
		Holder: holder,
		New:    tasks.New{Project: abs("/proj"), Title: "work"},
		Key:    "slice:x",
	}, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	_ = store.Close()
	// The machine slept through the lease: Current hides the task,
	// but the row still names the holder.
	raw, err := localdb.Open(context.Background(), env, "test")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := raw.SQL().Exec("UPDATE tasks SET lease_until_ns = 1 WHERE id = ?", claim.Task); err != nil {
		t.Fatal(err)
	}
	_ = raw.Close()
	if _, found, err := tasks.Current(context.Background(), env, holder); err != nil || found {
		t.Fatalf("Current after expiry found=%v err=%v, want hidden", found, err)
	}
	Heartbeat(env, holder, nil)
	current, found, err := tasks.Current(context.Background(), env, holder)
	if err != nil || !found || current.ID != claim.Task || current.Claim != claim.Number+1 {
		t.Fatalf("morning heartbeat = %+v, %v, %v, want task %d with number %d", current, found, err, claim.Task, claim.Number+1)
	}
}

func TestEndThroughWorktask(t *testing.T) {
	env, sd := worktaskEnv(t)
	holder := tasks.Holder{State: sd, Agent: "worker"}
	Begin(env, tasks.BeginRequest{
		Holder: holder,
		New:    tasks.New{Project: abs("/proj"), Title: "work"},
		Key:    "slice:x",
	}, "test", nil)
	End(env, holder, true, nil)
	list, err := tasks.List(context.Background(), env, "")
	if err != nil || len(list) != 1 || list[0].State != tasks.StateDone || list[0].Outcome != tasks.Finished {
		t.Fatalf("List after End = %+v, %v", list, err)
	}
}

func TestCurrentNumberReturnsHeldTask(t *testing.T) {
	env, sd := worktaskEnv(t)
	holder := tasks.Holder{State: sd, Agent: "worker"}
	Begin(env, tasks.BeginRequest{
		Holder: holder,
		New:    tasks.New{Project: abs("/proj"), Title: "work"},
		Key:    "slice:x",
	}, "test", nil)
	if got := CurrentNumber(env, holder); got <= 0 {
		t.Fatalf("CurrentNumber=%d, want the held task number", got)
	}
	if got := CurrentNumber(env, tasks.Holder{State: sd, Agent: "other"}); got != 0 {
		t.Fatalf("CurrentNumber for other holder=%d, want 0", got)
	}
	if got := CurrentNumber(env, tasks.Holder{}); got != 0 {
		t.Fatalf("CurrentNumber for empty holder=%d, want 0", got)
	}
}

func TestCurrentNumberFindsAndRenewsExpiredLease(t *testing.T) {
	env, sd := worktaskEnv(t)
	holder := tasks.Holder{State: sd, Agent: "worker"}
	store, err := tasks.Open(context.Background(), env, "test")
	if err != nil {
		t.Fatal(err)
	}
	claim, err := store.Begin(context.Background(), tasks.BeginRequest{
		Holder: holder,
		New:    tasks.New{Project: abs("/proj"), Title: "work"},
		Key:    "slice:x",
	}, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	_ = store.Close()
	raw, err := localdb.Open(context.Background(), env, "test")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := raw.SQL().Exec("UPDATE tasks SET lease_until_ns = 1 WHERE id = ?", claim.Task); err != nil {
		t.Fatal(err)
	}
	_ = raw.Close()
	if got := CurrentNumber(env, holder); got != claim.Task {
		t.Fatalf("CurrentNumber after expiry=%d, want task %d", got, claim.Task)
	}
	current, found, err := tasks.Current(context.Background(), env, holder)
	if err != nil || !found || current.Claim != claim.Number+1 {
		t.Fatalf("after CurrentNumber current=%+v found=%v err=%v, want renewed claim %d", current, found, err, claim.Number+1)
	}
}

func TestCurrentNumberNoDatabaseAndNowriteRead(t *testing.T) {
	env, sd := worktaskEnv(t)
	if got := CurrentNumber(env, tasks.Holder{State: sd, Agent: "worker"}); got != 0 {
		t.Fatalf("CurrentNumber without database=%d, want 0", got)
	}
	path, err := localdb.Path(env)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("CurrentNumber created the database: %v", err)
	}
	Begin(env, tasks.BeginRequest{
		Holder: tasks.Holder{State: sd, Agent: "worker"},
		New:    tasks.New{Project: abs("/proj"), Title: "work"},
		Key:    "slice:x",
	}, "test", nil)
	env["SOHO_NOWRITE"] = "1"
	if got := CurrentNumber(env, tasks.Holder{State: sd, Agent: "worker"}); got <= 0 {
		t.Fatalf("CurrentNumber under SOHO_NOWRITE=%d, want the held task (read still works)", got)
	}
}

func TestCurrentNumberLockedDatabaseReturnsQuickly(t *testing.T) {
	env, sd := worktaskEnv(t)
	holder := tasks.Holder{State: sd, Agent: "worker"}
	store, err := tasks.Open(context.Background(), env, "test")
	if err != nil {
		t.Fatal(err)
	}
	// A short lease makes Heartbeat attempt a write, which the lock
	// refuses; a fresh lease would leave Heartbeat a no-op.
	if _, err := store.Begin(context.Background(), tasks.BeginRequest{
		Holder: holder,
		New:    tasks.New{Project: abs("/proj"), Title: "work"},
		Key:    "slice:x",
	}, time.Minute); err != nil {
		t.Fatal(err)
	}
	_ = store.Close()
	db, err := localdb.Open(context.Background(), env, "test")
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
	start := time.Now()
	if got := CurrentNumber(env, holder); got != 0 {
		t.Fatalf("CurrentNumber on locked database=%d, want 0", got)
	}
	if elapsed := time.Since(start); elapsed > 3*time.Second {
		t.Fatalf("CurrentNumber on locked database took %v, want at most 3s", elapsed)
	}
}

func abs(path string) string {
	if runtime.GOOS == "windows" {
		return `C:` + filepath.FromSlash(path)
	}
	return path
}
