package tasks

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/djalmajr/soho/internal/localdb"
	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/testutil/testenv"
)

var baseTime = time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)

func testEnv(t *testing.T) platform.Env {
	t.Helper()
	root := t.TempDir()
	env := platform.Env{"HOME": filepath.Join(root, "home"), "PATH": testenv.HostPath()}
	env["XDG_STATE_HOME"] = filepath.Join(root, "state")
	env["LOCALAPPDATA"] = filepath.Join(root, "state")
	return env
}

// openStore opens a Store on env whose clock the test moves by
// assigning *now.
func openStore(t *testing.T, env platform.Env, now *time.Time) *Store {
	t.Helper()
	prevClock := readClock
	readClock = func() time.Time { return *now }
	store, err := Open(context.Background(), env, "test")
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	store.now = func() time.Time { return *now }
	t.Cleanup(func() {
		readClock = prevClock
		_ = store.Close()
	})
	return store
}

func mustCreate(t *testing.T, s *Store, n New) int64 {
	t.Helper()
	id, err := s.Create(context.Background(), n)
	if err != nil {
		t.Fatalf("Create(%+v): %v", n, err)
	}
	return id
}

func holder(state, agent string) Holder { return Holder{State: state, Agent: agent} }

func TestCreateValidation(t *testing.T) {
	now := baseTime
	s := openStore(t, testEnv(t), &now)
	for _, tc := range []New{
		{Project: "", Title: "x"},
		{Project: "relative/path", Title: "x"},
		{Project: abs("/p"), Title: ""},
		{Project: abs("/p"), Title: " \n\t "},
	} {
		if _, err := s.Create(context.Background(), tc); !errors.Is(err, ErrInvalid) {
			t.Fatalf("Create(%+v) err = %v, want ErrInvalid", tc, err)
		}
	}
}

func TestCreateStoresCleanedProjectAndTitle(t *testing.T) {
	now := baseTime
	env := testEnv(t)
	s := openStore(t, env, &now)
	id := mustCreate(t, s, New{Project: abs("/a//b/"), Title: "  a\nb\rc\x01d  ", CreatedBy: "alice"})
	task, err := Get(context.Background(), env, id)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if task.Project != abs("/a/b") || task.Title != "a b c d" {
		t.Fatalf("stored project/title = %q/%q, want /a/b and 'a b c d'", task.Project, task.Title)
	}
	if task.State != StateTodo || task.Outcome != "" || task.Claim != 0 || task.CreatedBy != "alice" {
		t.Fatalf("stored task = %+v", task)
	}
}

func TestCreateTitleRuneBoundaries(t *testing.T) {
	now := baseTime
	env := testEnv(t)
	s := openStore(t, env, &now)
	for _, tc := range []struct{ title, want string }{
		{strings.Repeat("界", 200), strings.Repeat("界", 200)},
		{strings.Repeat("界", 201), strings.Repeat("界", 200)},
		{strings.Repeat("a", 200), strings.Repeat("a", 200)},
		{strings.Repeat("a", 201), strings.Repeat("a", 200)},
	} {
		id := mustCreate(t, s, New{Project: abs("/p"), Title: tc.title})
		task, err := Get(context.Background(), env, id)
		if err != nil {
			t.Fatalf("Get: %v", err)
		}
		if task.Title != tc.want {
			t.Fatalf("title of %d runes stored as %d runes", len([]rune(tc.title)), len([]rune(task.Title)))
		}
	}
}

func TestCreateTitleHostile(t *testing.T) {
	now := baseTime
	env := testEnv(t)
	s := openStore(t, env, &now)
	id := mustCreate(t, s, New{Project: abs("/p"), Title: "x'; DROP TABLE tasks; --"})
	task, err := Get(context.Background(), env, id)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if task.Title != "x'; DROP TABLE tasks; --" {
		t.Fatalf("title = %q, want the SQL text kept literally", task.Title)
	}
	if _, err := s.Create(context.Background(), New{Project: abs("/p"), Title: "after"}); err != nil {
		t.Fatalf("tasks table damaged by hostile title: %v", err)
	}
	id2 := mustCreate(t, s, New{Project: abs("/p"), Title: string([]byte{'a', 0xff, 'b'})})
	task2, err := Get(context.Background(), env, id2)
	if err != nil {
		t.Fatalf("Get invalid UTF-8 title: %v", err)
	}
	if !strings.Contains(task2.Title, "a b") || strings.ContainsRune(task2.Title, 0xff) {
		t.Fatalf("invalid UTF-8 title = %q, want a space in place of the bad byte", task2.Title)
	}
}

func TestCreateUnknownNeedCreatesNothing(t *testing.T) {
	now := baseTime
	env := testEnv(t)
	s := openStore(t, env, &now)
	if _, err := s.Create(context.Background(), New{Project: abs("/p"), Title: "x", Needs: []int64{99}}); !errors.Is(err, ErrUnknown) {
		t.Fatalf("Create with unknown need err = %v, want ErrUnknown", err)
	}
	if list, err := List(context.Background(), env, ""); err != nil || len(list) != 0 {
		t.Fatalf("List after rejected create = %v, %v, want empty", list, err)
	}
	// Duplicate needs count once.
	first := mustCreate(t, s, New{Project: abs("/p"), Title: "first"})
	second := mustCreate(t, s, New{Project: abs("/p"), Title: "second", Needs: []int64{first, first}})
	task, err := Get(context.Background(), env, second)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if len(task.WaitsFor) != 1 || task.WaitsFor[0] != first {
		t.Fatalf("WaitsFor = %v, want [%d]", task.WaitsFor, first)
	}
}

func TestTakeBasicAndHeld(t *testing.T) {
	now := baseTime
	env := testEnv(t)
	s := openStore(t, env, &now)
	id := mustCreate(t, s, New{Project: abs("/p"), Title: "one"})
	if _, err := s.Take(context.Background(), id, holder("/state", "a"), 0); !errors.Is(err, ErrInvalid) {
		t.Fatalf("Take lease 0 err = %v, want ErrInvalid", err)
	}
	if _, err := s.Take(context.Background(), id, holder("", "a"), time.Minute); !errors.Is(err, ErrInvalid) {
		t.Fatalf("Take empty holder err = %v, want ErrInvalid", err)
	}
	if _, err := s.Take(context.Background(), 999, holder("/state", "a"), time.Minute); !errors.Is(err, ErrUnknown) {
		t.Fatalf("Take unknown err = %v, want ErrUnknown", err)
	}
	claim, err := s.Take(context.Background(), id, holder("/state", "a"), time.Minute)
	if err != nil || claim != (Claim{Task: id, Number: 1}) {
		t.Fatalf("Take = %v, %v, want {%d 1}", claim, err, id)
	}
	if _, err := s.Take(context.Background(), id, holder("/state", "a"), time.Minute); !errors.Is(err, ErrHeld) {
		t.Fatalf("re-Take by same holder err = %v, want ErrHeld", err)
	}
	if _, err := s.Take(context.Background(), id, holder("/state", "b"), time.Minute); !errors.Is(err, ErrHeld) {
		t.Fatalf("Take by other holder err = %v, want ErrHeld", err)
	}
	task, err := Get(context.Background(), env, id)
	if err != nil || task.State != StateWorking || task.Claim != 1 || task.Holder != holder("/state", "a") {
		t.Fatalf("after Take task = %+v, %v", task, err)
	}
}

func TestTakeWaitingAndWaitsFor(t *testing.T) {
	now := baseTime
	env := testEnv(t)
	s := openStore(t, env, &now)
	need := mustCreate(t, s, New{Project: abs("/p"), Title: "need"})
	taskID := mustCreate(t, s, New{Project: abs("/p"), Title: "task", Needs: []int64{need}})
	if _, err := s.Take(context.Background(), taskID, holder("/s", "a"), time.Minute); !errors.Is(err, ErrWaiting) {
		t.Fatalf("Take waiting err = %v, want ErrWaiting", err)
	}
	claim, err := s.Take(context.Background(), need, holder("/s", "a"), time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Finish(context.Background(), claim, Failed); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Take(context.Background(), taskID, holder("/s", "a"), time.Minute); !errors.Is(err, ErrWaiting) {
		t.Fatalf("Take after failed need err = %v, want ErrWaiting", err)
	}
	task, err := Get(context.Background(), env, taskID)
	if err != nil || len(task.WaitsFor) != 1 || task.WaitsFor[0] != need {
		t.Fatalf("WaitsFor = %v, %v, want [%d]", task.WaitsFor, err, need)
	}
	if _, err := s.Take(context.Background(), need, holder("/s", "a"), time.Minute); !errors.Is(err, ErrClosed) {
		t.Fatalf("Take done err = %v, want ErrClosed", err)
	}
}

func TestTakeAfterFinishedNeed(t *testing.T) {
	now := baseTime
	env := testEnv(t)
	s := openStore(t, env, &now)
	need := mustCreate(t, s, New{Project: abs("/p"), Title: "need"})
	taskID := mustCreate(t, s, New{Project: abs("/p"), Title: "task", Needs: []int64{need}})
	claim, err := s.Take(context.Background(), need, holder("/s", "a"), time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Finish(context.Background(), claim, Finished); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Take(context.Background(), taskID, holder("/s", "a"), time.Minute); err != nil {
		t.Fatalf("Take after finished need: %v", err)
	}
}

func TestLeaseExpiryRetakeAndOldClaimLost(t *testing.T) {
	now := baseTime
	env := testEnv(t)
	s := openStore(t, env, &now)
	id := mustCreate(t, s, New{Project: abs("/p"), Title: "one"})
	old, err := s.Take(context.Background(), id, holder("/s", "a"), time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	now = now.Add(2 * time.Minute)
	task, err := Get(context.Background(), env, id)
	if err != nil || task.State != StateTodo || task.Holder != (Holder{}) {
		t.Fatalf("expired Get = %+v, %v, want todo with empty holder", task, err)
	}
	if err := s.Renew(context.Background(), old, time.Minute); !errors.Is(err, ErrLost) {
		t.Fatalf("Renew expired err = %v, want ErrLost", err)
	}
	if err := s.Finish(context.Background(), old, Finished); !errors.Is(err, ErrLost) {
		t.Fatalf("Finish expired err = %v, want ErrLost", err)
	}
	if err := s.GiveBack(context.Background(), old); !errors.Is(err, ErrLost) {
		t.Fatalf("GiveBack expired err = %v, want ErrLost", err)
	}
	fresh, err := s.Take(context.Background(), id, holder("/s", "b"), time.Minute)
	if err != nil || fresh != (Claim{Task: id, Number: 2}) {
		t.Fatalf("retake = %v, %v, want {%d 2}", fresh, err, id)
	}
	if err := s.Finish(context.Background(), old, Finished); !errors.Is(err, ErrLost) {
		t.Fatalf("Finish old claim err = %v, want ErrLost", err)
	}
	task, err = Get(context.Background(), env, id)
	if err != nil || task.Claim != 2 || task.Holder != holder("/s", "b") {
		t.Fatalf("row changed by old claim: %+v, %v", task, err)
	}
}

func TestRenewNeverEarlierAndWrongNumber(t *testing.T) {
	now := baseTime
	env := testEnv(t)
	s := openStore(t, env, &now)
	id := mustCreate(t, s, New{Project: abs("/p"), Title: "one"})
	claim, err := s.Take(context.Background(), id, holder("/s", "a"), 10*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	before, err := Get(context.Background(), env, id)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Renew(context.Background(), claim, time.Minute); err != nil {
		t.Fatal(err)
	}
	after, err := Get(context.Background(), env, id)
	if err != nil || after.LeaseUntilNs != before.LeaseUntilNs {
		t.Fatalf("short renew changed lease: %d -> %d", before.LeaseUntilNs, after.LeaseUntilNs)
	}
	if err := s.Renew(context.Background(), Claim{Task: id, Number: 99}, time.Minute); !errors.Is(err, ErrLost) {
		t.Fatalf("Renew wrong number err = %v, want ErrLost", err)
	}
	if err := s.Renew(context.Background(), Claim{Task: 999, Number: 1}, time.Minute); !errors.Is(err, ErrUnknown) {
		t.Fatalf("Renew unknown err = %v, want ErrUnknown", err)
	}
	if err := s.Renew(context.Background(), claim, 20*time.Minute); err != nil {
		t.Fatal(err)
	}
	extended, err := Get(context.Background(), env, id)
	if err != nil || extended.LeaseUntilNs <= before.LeaseUntilNs {
		t.Fatalf("long renew did not extend: %d -> %d", before.LeaseUntilNs, extended.LeaseUntilNs)
	}
}

func TestFinishValidationAndLost(t *testing.T) {
	now := baseTime
	env := testEnv(t)
	s := openStore(t, env, &now)
	id := mustCreate(t, s, New{Project: abs("/p"), Title: "one"})
	claim, err := s.Take(context.Background(), id, holder("/s", "a"), time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Finish(context.Background(), claim, Outcome("bogus")); !errors.Is(err, ErrInvalid) {
		t.Fatalf("Finish bogus outcome err = %v, want ErrInvalid", err)
	}
	if err := s.Finish(context.Background(), claim, ""); !errors.Is(err, ErrInvalid) {
		t.Fatalf("Finish empty outcome err = %v, want ErrInvalid", err)
	}
	if err := s.Finish(context.Background(), Claim{Task: id, Number: 7}, Finished); !errors.Is(err, ErrLost) {
		t.Fatalf("Finish wrong number err = %v, want ErrLost", err)
	}
	if err := s.Finish(context.Background(), Claim{Task: 999, Number: 1}, Finished); !errors.Is(err, ErrUnknown) {
		t.Fatalf("Finish unknown err = %v, want ErrUnknown", err)
	}
	if err := s.Finish(context.Background(), claim, Canceled); err != nil {
		t.Fatal(err)
	}
	task, err := Get(context.Background(), env, id)
	if err != nil || task.State != StateDone || task.Outcome != Canceled || task.Holder != (Holder{}) {
		t.Fatalf("finished task = %+v, %v", task, err)
	}
}

func TestGiveBackKeepsClaimNumber(t *testing.T) {
	now := baseTime
	env := testEnv(t)
	s := openStore(t, env, &now)
	id := mustCreate(t, s, New{Project: abs("/p"), Title: "one"})
	claim, err := s.Take(context.Background(), id, holder("/s", "a"), time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.GiveBack(context.Background(), Claim{Task: id, Number: 9}); !errors.Is(err, ErrLost) {
		t.Fatalf("GiveBack wrong number err = %v, want ErrLost", err)
	}
	if err := s.GiveBack(context.Background(), claim); err != nil {
		t.Fatal(err)
	}
	task, err := Get(context.Background(), env, id)
	if err != nil || task.State != StateTodo || task.Claim != 1 || task.Holder != (Holder{}) {
		t.Fatalf("given back = %+v, %v, want todo, claim 1, no holder", task, err)
	}
	next, err := s.Take(context.Background(), id, holder("/s", "a"), time.Minute)
	if err != nil || next.Number != 2 {
		t.Fatalf("next take = %v, %v, want number 2", next, err)
	}
}

func TestCancel(t *testing.T) {
	now := baseTime
	env := testEnv(t)
	s := openStore(t, env, &now)
	if err := s.Cancel(context.Background(), 999); !errors.Is(err, ErrUnknown) {
		t.Fatalf("Cancel unknown err = %v, want ErrUnknown", err)
	}
	todo := mustCreate(t, s, New{Project: abs("/p"), Title: "todo"})
	if err := s.Cancel(context.Background(), todo); err != nil {
		t.Fatal(err)
	}
	task, err := Get(context.Background(), env, todo)
	if err != nil || task.State != StateDone || task.Outcome != Canceled {
		t.Fatalf("canceled todo = %+v, %v", task, err)
	}
	if err := s.Cancel(context.Background(), todo); !errors.Is(err, ErrClosed) {
		t.Fatalf("Cancel done err = %v, want ErrClosed", err)
	}
	held := mustCreate(t, s, New{Project: abs("/p"), Title: "held"})
	_, err = s.Take(context.Background(), held, holder("/s", "a"), time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Cancel(context.Background(), held); !errors.Is(err, ErrHeld) {
		t.Fatalf("Cancel held err = %v, want ErrHeld", err)
	}
	now = now.Add(2 * time.Minute)
	if err := s.Cancel(context.Background(), held); err != nil {
		t.Fatalf("Cancel expired err = %v, want success", err)
	}
}

func TestReadsAbsentDatabase(t *testing.T) {
	env := testEnv(t)
	if _, err := Get(context.Background(), env, 1); !errors.Is(err, ErrUnknown) {
		t.Fatalf("Get absent err = %v, want ErrUnknown", err)
	}
	if list, err := List(context.Background(), env, ""); err != nil || len(list) != 0 {
		t.Fatalf("List absent = %v, %v, want empty", list, err)
	}
	if _, ok, err := Current(context.Background(), env, holder("/s", "a")); err != nil || ok {
		t.Fatalf("Current absent = %v, %v, want false", ok, err)
	}
	path, _ := localdb.Path(env)
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("reads created the file: %v", err)
	}
}

func TestReadsNewerDatabasePassesThrough(t *testing.T) {
	env := testEnv(t)
	db, err := localdb.Open(context.Background(), env, "test")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.SQL().Exec("PRAGMA user_version = 3"); err != nil {
		t.Fatal(err)
	}
	_ = db.Close()
	if _, err := List(context.Background(), env, ""); !errors.Is(err, localdb.ErrNewer) {
		t.Fatalf("List newer err = %v, want localdb.ErrNewer", err)
	}
}

func TestListOrderAndProjectFilter(t *testing.T) {
	now := baseTime
	env := testEnv(t)
	s := openStore(t, env, &now)
	a := mustCreate(t, s, New{Project: abs("/a"), Title: "a1"})
	mustCreate(t, s, New{Project: abs("/b"), Title: "b1"})
	b := mustCreate(t, s, New{Project: abs("/a"), Title: "a2"})
	_ = a
	list, err := List(context.Background(), env, abs("/a"))
	if err != nil || len(list) != 2 || list[0].ID != a || list[1].ID != b {
		t.Fatalf("List /a = %+v, %v", list, err)
	}
	all, err := List(context.Background(), env, "")
	if err != nil || len(all) != 3 || all[0].ID != 1 || all[2].ID != 3 {
		t.Fatalf("List all = %+v, %v", all, err)
	}
	if _, err := List(context.Background(), env, ""); err != nil {
		t.Fatal(err)
	}
	again, err := List(context.Background(), env, "")
	if err != nil || len(again) != 3 {
		t.Fatalf("second List = %d items, %v, want 3 (no accumulation)", len(again), err)
	}
}

func TestCurrentLastTakenAndExpired(t *testing.T) {
	now := baseTime
	env := testEnv(t)
	s := openStore(t, env, &now)
	one := mustCreate(t, s, New{Project: abs("/p"), Title: "one"})
	two := mustCreate(t, s, New{Project: abs("/p"), Title: "two"})
	_, err := s.Take(context.Background(), one, holder("/s", "a"), 10*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	now = now.Add(time.Minute)
	_, err = s.Take(context.Background(), two, holder("/s", "a"), time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	task, ok, err := Current(context.Background(), env, holder("/s", "a"))
	if err != nil || !ok || task.ID != two {
		t.Fatalf("Current = %+v, %v, %v, want task %d", task, ok, err, two)
	}
	if _, ok, err := Current(context.Background(), env, holder("/s", "other")); err != nil || ok {
		t.Fatalf("Current other holder = %v, %v, want false", ok, err)
	}
	now = now.Add(2 * time.Minute) // two's lease ends, one's still lives
	task, ok, err = Current(context.Background(), env, holder("/s", "a"))
	if err != nil || !ok || task.ID != one {
		t.Fatalf("Current after expiry = %+v, %v, %v, want task %d", task, ok, err, one)
	}
	now = now.Add(10 * time.Minute)
	if _, ok, err := Current(context.Background(), env, holder("/s", "a")); err != nil || ok {
		t.Fatalf("Current all expired = %v, %v, want false", ok, err)
	}
}

func TestGetExpiredWaitsForIncludesFailedNeeds(t *testing.T) {
	now := baseTime
	env := testEnv(t)
	s := openStore(t, env, &now)
	need := mustCreate(t, s, New{Project: abs("/p"), Title: "need"})
	dependent := mustCreate(t, s, New{Project: abs("/p"), Title: "dep", Needs: []int64{need}})
	claim, err := s.Take(context.Background(), need, holder("/s", "a"), time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	now = now.Add(2 * time.Minute)
	if err := s.Finish(context.Background(), claim, Failed); !errors.Is(err, ErrLost) {
		t.Fatalf("Finish after expiry err = %v, want ErrLost", err)
	}
	// The need is still working (expired), so the dependent waits.
	task, err := Get(context.Background(), env, dependent)
	if err != nil || len(task.WaitsFor) != 1 || task.WaitsFor[0] != need {
		t.Fatalf("WaitsFor = %v, %v, want [%d]", task.WaitsFor, err, need)
	}
}
