package tasks

import (
	"context"
	"database/sql"
	"errors"
	"reflect"
	"testing"
	"time"
)

func beginReq(h Holder, key string) BeginRequest {
	return BeginRequest{Holder: h, New: New{Project: abs("/p"), Title: "work", CreatedBy: "orch"}, Key: key}
}

func TestBeginCreatesAndTakes(t *testing.T) {
	now := baseTime
	env := testEnv(t)
	s := openStore(t, env, &now)
	claim, err := s.Begin(context.Background(), beginReq(holder("/s", "a"), "slice:x"), 2*time.Hour)
	if err != nil || claim.Number != 1 {
		t.Fatalf("Begin = %v, %v", claim, err)
	}
	task, err := Get(context.Background(), env, claim.Task)
	if err != nil || task.State != StateWorking || task.Key != "slice:x" || task.Holder != holder("/s", "a") || task.Title != "work" || task.Project != abs("/p") {
		t.Fatalf("task = %+v, %v", task, err)
	}
}

func TestBeginCorrectionSameTaskSameNumber(t *testing.T) {
	now := baseTime
	env := testEnv(t)
	s := openStore(t, env, &now)
	first, err := s.Begin(context.Background(), beginReq(holder("/s", "a"), "slice:x"), 2*time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	// A correction to the same holder is an ordinary begin: it finds
	// the task free for this same holder and takes it again.
	again, err := s.Begin(context.Background(), beginReq(holder("/s", "a"), "slice:x"), 2*time.Hour)
	if err != nil || again.Task != first.Task {
		t.Fatalf("correction = %v, %v, want same task %d", again, err, first.Task)
	}
	// A correction to another holder takes the task once its lease is over.
	now = now.Add(3 * time.Hour)
	other, err := s.Begin(context.Background(), beginReq(holder("/s", "b"), "slice:x"), 2*time.Hour)
	if err != nil || other.Task != first.Task || other.Number != again.Number+1 {
		t.Fatalf("other correction = %v, %v, want task %d next number", other, err, first.Task)
	}
}

func TestBeginContinueSameClaimAliveAndNextAfterExpiry(t *testing.T) {
	now := baseTime
	env := testEnv(t)
	s := openStore(t, env, &now)
	first, err := s.Begin(context.Background(), beginReq(holder("/s", "a"), "slice:x"), 2*time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	req := beginReq(holder("/s", "a"), "slice:x")
	req.Continue = true
	amended, err := s.Begin(context.Background(), req, 2*time.Hour)
	if err != nil || amended != first {
		t.Fatalf("amendment = %v, %v, want same claim %v", amended, err, first)
	}
	now = now.Add(3 * time.Hour)
	again, err := s.Begin(context.Background(), req, 2*time.Hour)
	if err != nil || again.Task != first.Task || again.Number != first.Number+1 {
		t.Fatalf("amendment after expiry = %v, %v, want task %d number %d", again, err, first.Task, first.Number+1)
	}
}

func TestBeginContinueWithNothingHeldIsOrdinary(t *testing.T) {
	now := baseTime
	env := testEnv(t)
	s := openStore(t, env, &now)
	req := beginReq(holder("/s", "a"), "slice:x")
	req.Continue = true
	claim, err := s.Begin(context.Background(), req, 2*time.Hour)
	if err != nil || claim.Number != 1 {
		t.Fatalf("Continue with nothing held = %v, %v", claim, err)
	}
}

func TestBeginDoesNotTakeAnotherLivingHolder(t *testing.T) {
	now := baseTime
	env := testEnv(t)
	s := openStore(t, env, &now)
	first, err := s.Begin(context.Background(), beginReq(holder("/s", "a"), "slice:x"), 2*time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	second, err := s.Begin(context.Background(), beginReq(holder("/s", "b"), "slice:x"), 2*time.Hour)
	if err != nil || second.Task == first.Task {
		t.Fatalf("begin by other living holder = %v, %v, want a new task", second, err)
	}
	if got, err := Get(context.Background(), env, first.Task); err != nil || got.Holder != holder("/s", "a") || got.State != StateWorking {
		t.Fatalf("first task changed by other holder: %+v, %v", got, err)
	}
}

func TestBeginEndsOtherHeldTasks(t *testing.T) {
	now := baseTime
	env := testEnv(t)
	s := openStore(t, env, &now)
	old, err := s.Begin(context.Background(), beginReq(holder("/s", "a"), "slice:old"), 2*time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Begin(context.Background(), beginReq(holder("/s", "a"), "slice:new"), 2*time.Hour); err != nil {
		t.Fatal(err)
	}
	task, err := Get(context.Background(), env, old.Task)
	if err != nil || task.State != StateTodo || task.Holder != (Holder{}) {
		t.Fatalf("other held task = %+v, %v, want todo without holder", task, err)
	}
	// With PreviousComplete the other task finishes instead.
	now = now.Add(time.Minute)
	second, err := s.Begin(context.Background(), beginReq(holder("/s", "a"), "slice:older"), 2*time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	_ = second
	req := beginReq(holder("/s", "a"), "slice:next")
	req.PreviousComplete = true
	if _, err := s.Begin(context.Background(), req, 2*time.Hour); err != nil {
		t.Fatal(err)
	}
	finished, err := Get(context.Background(), env, second.Task)
	if err != nil || finished.State != StateDone || finished.Outcome != Finished {
		t.Fatalf("previous complete task = %+v, %v, want done finished", finished, err)
	}
	_ = old
}

// takeClaim with allowSameHolder must take only the row named by
// its id and claim: a second task the same holder holds, still
// working and not ended, does not change. Two Takes leave both
// rows working, so the guard runs with the other row present.
func TestTakeClaimSameHolderLeavesOtherTaskUnchanged(t *testing.T) {
	now := baseTime
	env := testEnv(t)
	s := openStore(t, env, &now)
	h := holder("/s", "a")
	firstID := mustCreate(t, s, New{Project: abs("/p"), Title: "first"})
	secondID := mustCreate(t, s, New{Project: abs("/p"), Title: "second"})
	if _, err := s.Take(context.Background(), firstID, h, 2*time.Hour); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Take(context.Background(), secondID, h, 2*time.Hour); err != nil {
		t.Fatal(err)
	}
	before, err := Get(context.Background(), env, firstID)
	if err != nil {
		t.Fatal(err)
	}
	var got Claim
	if err := s.db.Tx(context.Background(), func(tx *sql.Tx) error {
		row, found, err := selectRow(context.Background(), tx, secondID)
		if err != nil || !found {
			return err
		}
		got, err = takeClaim(context.Background(), tx, row, h, 2*time.Hour, s.now(), true)
		return err
	}); err != nil {
		t.Fatalf("takeClaim: %v", err)
	}
	if got != (Claim{Task: secondID, Number: 2}) {
		t.Fatalf("takeClaim = %v, want task %d number 2", got, secondID)
	}
	after, err := Get(context.Background(), env, firstID)
	if err != nil || !reflect.DeepEqual(after, before) {
		t.Fatalf("other task changed: %+v -> %+v", before, after)
	}
}

func TestBeginValidation(t *testing.T) {
	now := baseTime
	s := openStore(t, testEnv(t), &now)
	for _, tc := range []struct {
		req   BeginRequest
		lease time.Duration
	}{
		{beginReq(holder("/s", "a"), ""), time.Hour},
		{beginReq(holder("", "a"), "k"), time.Hour},
		{beginReq(holder("/s", "a"), "k"), 0},
	} {
		if _, err := s.Begin(context.Background(), tc.req, tc.lease); !errors.Is(err, ErrInvalid) {
			t.Fatalf("Begin(%+v, %v) err = %v, want ErrInvalid", tc.req, tc.lease, err)
		}
	}
	relative := beginReq(holder("/s", "a"), "k")
	relative.New.Project = "relative/path"
	if _, err := s.Begin(context.Background(), relative, time.Hour); !errors.Is(err, ErrInvalid) {
		t.Fatalf("Begin with relative project err = %v, want ErrInvalid", err)
	}
}

func TestHeartbeatRenewsAndRetakesExpired(t *testing.T) {
	now := baseTime
	env := testEnv(t)
	s := openStore(t, env, &now)
	claim, err := s.Begin(context.Background(), beginReq(holder("/s", "a"), "slice:x"), 2*time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	now = now.Add(time.Hour)
	if err := s.Heartbeat(context.Background(), holder("/s", "a"), 2*time.Hour); err != nil {
		t.Fatal(err)
	}
	task, err := Get(context.Background(), env, claim.Task)
	if err != nil || task.Claim != claim.Number || task.LeaseUntilNs <= now.Add(time.Hour).UnixNano() {
		t.Fatalf("after heartbeat = %+v, %v", task, err)
	}
	now = now.Add(3 * time.Hour)
	if err := s.Heartbeat(context.Background(), holder("/s", "a"), 2*time.Hour); err != nil {
		t.Fatal(err)
	}
	task, err = Get(context.Background(), env, claim.Task)
	if err != nil || task.Claim != claim.Number+1 || task.State != StateWorking {
		t.Fatalf("after expired heartbeat = %+v, %v, want next claim", task, err)
	}
}

func TestHeartbeatNothingHeldIsNoOp(t *testing.T) {
	now := baseTime
	s := openStore(t, testEnv(t), &now)
	if err := s.Heartbeat(context.Background(), holder("/s", "nobody"), 2*time.Hour); err != nil {
		t.Fatalf("Heartbeat with nothing held: %v", err)
	}
}

func TestHeartbeatMatchesStateAndAgent(t *testing.T) {
	now := baseTime
	env := testEnv(t)
	s := openStore(t, env, &now)
	claim, err := s.Begin(context.Background(), beginReq(holder("/s", "a"), "slice:x"), 2*time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	now = now.Add(3 * time.Hour)
	// Same agent name, different state folder: not this holder.
	if err := s.Heartbeat(context.Background(), holder("/other", "a"), 2*time.Hour); err != nil {
		t.Fatal(err)
	}
	task, err := Get(context.Background(), env, claim.Task)
	if err != nil || task.Claim != claim.Number {
		t.Fatalf("heartbeat by same name other state changed claim: %+v", task)
	}
}

func TestEndCompleteAndIncompleteIncludingExpiredLease(t *testing.T) {
	now := baseTime
	env := testEnv(t)
	s := openStore(t, env, &now)
	done, err := s.Begin(context.Background(), beginReq(holder("/s", "a"), "slice:done"), 2*time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	todo, err := s.Begin(context.Background(), beginReq(holder("/s", "b"), "slice:todo"), 2*time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	now = now.Add(3 * time.Hour)
	if err := s.End(context.Background(), holder("/s", "a"), true); err != nil {
		t.Fatal(err)
	}
	if err := s.End(context.Background(), holder("/s", "b"), false); err != nil {
		t.Fatal(err)
	}
	first, err := Get(context.Background(), env, done.Task)
	if err != nil || first.State != StateDone || first.Outcome != Finished || first.Holder != (Holder{}) {
		t.Fatalf("ended complete = %+v, %v", first, err)
	}
	second, err := Get(context.Background(), env, todo.Task)
	if err != nil || second.State != StateTodo || second.Holder != (Holder{}) {
		t.Fatalf("ended incomplete = %+v, %v", second, err)
	}
}

func TestEndNothingHeldIsNoOp(t *testing.T) {
	now := baseTime
	s := openStore(t, testEnv(t), &now)
	if err := s.End(context.Background(), holder("/s", "nobody"), true); err != nil {
		t.Fatalf("End with nothing held: %v", err)
	}
}

func TestBeginWithTaskFindsWorkerHeldTask(t *testing.T) {
	now := baseTime
	env := testEnv(t)
	s := openStore(t, env, &now)
	id := mustCreate(t, s, New{Project: abs("/p"), Title: "asked", CreatedBy: "asker"})
	if _, err := s.Take(context.Background(), id, holder("/s", "a"), 2*time.Hour); err != nil {
		t.Fatal(err)
	}
	req := beginReq(holder("/s", "a"), "slice:x")
	req.New.Title = "worker title"
	req.New.CreatedBy = "worker"
	req.Task = id
	claim, err := s.Begin(context.Background(), req, 2*time.Hour)
	if err != nil || claim.Task != id || claim.Number != 2 {
		t.Fatalf("Begin with Task = %v, %v, want task %d claim 2", claim, err, id)
	}
	task, err := Get(context.Background(), env, id)
	if err != nil || task.Holder != holder("/s", "a") || task.Key != "slice:x" || task.Title != "asked" || task.CreatedBy != "asker" || task.Project != abs("/p") {
		t.Fatalf("handed task = %+v, %v, want worker holder, key, and the asker's title, creator and project", task, err)
	}
}

// Begin with a task number no longer takes a task from @orchestrator:
// the dispatch moves it with Reassign first.
func TestBeginWithTaskRefusesOrchestratorHeld(t *testing.T) {
	now := baseTime
	env := testEnv(t)
	s := openStore(t, env, &now)
	id := mustCreate(t, s, New{Project: abs("/p"), Title: "asked", CreatedBy: "asker"})
	if _, err := s.Take(context.Background(), id, holder("/s", "@orchestrator"), 2*time.Hour); err != nil {
		t.Fatal(err)
	}
	req := beginReq(holder("/s", "a"), "slice:x")
	req.Task = id
	if _, err := s.Begin(context.Background(), req, 2*time.Hour); !errors.Is(err, ErrHeld) {
		t.Fatalf("Begin with Task held by @orchestrator err = %v, want ErrHeld", err)
	}
	if got, err := Get(context.Background(), env, id); err != nil || got.Holder != holder("/s", "@orchestrator") || got.Key != "" {
		t.Fatalf("refused Begin changed the task: %+v, %v", got, err)
	}
}

func TestReassignMovesLivingClaim(t *testing.T) {
	now := baseTime
	env := testEnv(t)
	s := openStore(t, env, &now)
	id := mustCreate(t, s, New{Project: abs("/p"), Title: "asked", CreatedBy: "asker"})
	claim, err := s.Take(context.Background(), id, holder("/s", "@orchestrator"), 2*time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	moved, err := s.Reassign(context.Background(), claim, "a", 2*time.Hour)
	if err != nil || moved.Task != id || moved.Number != claim.Number+1 {
		t.Fatalf("Reassign = %v, %v, want task %d claim %d", moved, err, id, claim.Number+1)
	}
	task, err := Get(context.Background(), env, id)
	if err != nil || task.Holder != holder("/s", "a") || task.Claim != moved.Number {
		t.Fatalf("reassigned task = %+v, %v, want holder /s/a at claim %d", task, err, moved.Number)
	}
	// The claim that was read is stale now.
	if _, err := s.Reassign(context.Background(), claim, "b", 2*time.Hour); !errors.Is(err, ErrLost) {
		t.Fatalf("Reassign with stale claim err = %v, want ErrLost", err)
	}
	// Back to @orchestrator with the new claim.
	back, err := s.Reassign(context.Background(), moved, "@orchestrator", 2*time.Hour)
	if err != nil || back.Number != moved.Number+1 {
		t.Fatalf("Reassign back = %v, %v, want claim %d", back, err, moved.Number+1)
	}
}

func TestBeginWithTaskFromTodoEndsOtherHeld(t *testing.T) {
	now := baseTime
	env := testEnv(t)
	s := openStore(t, env, &now)
	old, err := s.Begin(context.Background(), beginReq(holder("/s", "a"), "slice:old"), 2*time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	id := mustCreate(t, s, New{Project: abs("/p"), Title: "handed"})
	req := beginReq(holder("/s", "a"), "slice:handed")
	req.Task = id
	if _, err := s.Begin(context.Background(), req, 2*time.Hour); err != nil {
		t.Fatal(err)
	}
	previous, err := Get(context.Background(), env, old.Task)
	if err != nil || previous.State != StateTodo || previous.Holder != (Holder{}) {
		t.Fatalf("other held task = %+v, %v, want todo without holder", previous, err)
	}
}

func TestBeginWithTaskRefusals(t *testing.T) {
	now := baseTime
	env := testEnv(t)
	s := openStore(t, env, &now)
	id := mustCreate(t, s, New{Project: abs("/p"), Title: "handed"})
	unknown := beginReq(holder("/s", "a"), "slice:x")
	unknown.Task = id + 99
	if _, err := s.Begin(context.Background(), unknown, 2*time.Hour); !errors.Is(err, ErrUnknown) {
		t.Fatalf("Begin unknown Task err = %v, want ErrUnknown", err)
	}
	wrongProject := beginReq(holder("/s", "a"), "slice:x")
	wrongProject.Task = id
	wrongProject.New.Project = abs("/other")
	if _, err := s.Begin(context.Background(), wrongProject, 2*time.Hour); !errors.Is(err, ErrInvalid) {
		t.Fatalf("Begin wrong-project Task err = %v, want ErrInvalid", err)
	}
	continuing := beginReq(holder("/s", "a"), "slice:x")
	continuing.Task = id
	continuing.Continue = true
	if _, err := s.Begin(context.Background(), continuing, 2*time.Hour); !errors.Is(err, ErrInvalid) {
		t.Fatalf("Begin Task+Continue err = %v, want ErrInvalid", err)
	}
	negative := beginReq(holder("/s", "a"), "slice:x")
	negative.Task = -1
	if _, err := s.Begin(context.Background(), negative, 2*time.Hour); !errors.Is(err, ErrInvalid) {
		t.Fatalf("Begin negative Task err = %v, want ErrInvalid", err)
	}
	// Held by another session's @orchestrator: never handed.
	if _, err := s.Take(context.Background(), id, holder("/other", "@orchestrator"), 2*time.Hour); err != nil {
		t.Fatal(err)
	}
	held := beginReq(holder("/s", "a"), "slice:x")
	held.Task = id
	if _, err := s.Begin(context.Background(), held, 2*time.Hour); !errors.Is(err, ErrHeld) {
		t.Fatalf("Begin held Task err = %v, want ErrHeld", err)
	}
	got, err := Get(context.Background(), env, id)
	if err != nil || got.Holder != holder("/other", "@orchestrator") || got.Key != "" {
		t.Fatalf("refused handover changed the task: %+v, %v", got, err)
	}
}

func TestBeginWithTaskKeepsOtherFreeKey(t *testing.T) {
	now := baseTime
	env := testEnv(t)
	s := openStore(t, env, &now)
	// A free task already carries the brief's key; the handover by
	// number still takes the named task, and the other keeps its key.
	other, err := s.Begin(context.Background(), beginReq(holder("/s", "b"), "slice:x"), 2*time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	_ = s.End(context.Background(), holder("/s", "b"), false)
	id := mustCreate(t, s, New{Project: abs("/p"), Title: "handed"})
	req := beginReq(holder("/s", "a"), "slice:x")
	req.Task = id
	claim, err := s.Begin(context.Background(), req, 2*time.Hour)
	if err != nil || claim.Task != id {
		t.Fatalf("Begin with Task = %v, %v, want task %d", claim, err, id)
	}
	kept, err := Get(context.Background(), env, other.Task)
	if err != nil || kept.Key != "slice:x" || kept.State != StateTodo {
		t.Fatalf("other free task = %+v, %v, want its key kept and todo", kept, err)
	}
}

// An ordinary begin takes first the task this holder holds with the
// same key, even when a free task with a higher number carries it.
func TestBeginPrefersHolderHeldTask(t *testing.T) {
	now := baseTime
	env := testEnv(t)
	s := openStore(t, env, &now)
	handed, err := s.Begin(context.Background(), beginReq(holder("/s", "a"), "slice:x"), 2*time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	other, err := s.Begin(context.Background(), beginReq(holder("/s", "b"), "slice:x"), 2*time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.End(context.Background(), holder("/s", "b"), false); err != nil {
		t.Fatal(err)
	}
	// other is now free with a higher number and the same key.
	claim, err := s.Begin(context.Background(), beginReq(holder("/s", "a"), "slice:x"), 2*time.Hour)
	if err != nil || claim.Task != handed.Task {
		t.Fatalf("correction = %v, %v, want the holder's task %d, not free task %d", claim, err, handed.Task, other.Task)
	}
	free, err := Get(context.Background(), env, other.Task)
	if err != nil || free.State != StateTodo || free.Key != "slice:x" || free.Claim != other.Number {
		t.Fatalf("free task = %+v, %v, want unchanged todo with its key", free, err)
	}
}

// A task that waits for others cannot be held at once, so Begin refuses needs
// instead of dropping them.
func TestBeginRefusesNeeds(t *testing.T) {
	now := baseTime
	env := testEnv(t)
	s := openStore(t, env, &now)
	need := mustCreate(t, s, New{Project: abs("/p"), Title: "need"})
	req := beginReq(holder("/s", "a"), "slice:dependent")
	req.New.Needs = []int64{need}
	if _, err := s.Begin(context.Background(), req, time.Hour); !errors.Is(err, ErrInvalid) {
		t.Fatalf("Begin with needs = %v, want ErrInvalid", err)
	}
	if list, err := List(context.Background(), env, ""); err != nil || len(list) != 1 {
		t.Fatalf("tasks = %+v, %v; want only the need", list, err)
	}
}
