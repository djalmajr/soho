package tasks

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"pgregory.net/rapid"

	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/testutil/testenv"
)

// The model below is written from the brief alone: it never calls
// the code under test for its expected values.

type mTask struct {
	id           int64
	project      string
	title        string
	state        State
	outcome      Outcome
	createdNs    int64
	updatedNs    int64
	claim        int64
	holder       Holder
	takenNs      int64
	leaseUntilNs int64
	needs        []int64
}

type model struct {
	now   int64
	next  int64
	tasks map[int64]*mTask
}

func newModel(now time.Time) *model {
	return &model{now: now.UnixNano(), next: 1, tasks: map[int64]*mTask{}}
}

func (m *model) view(t *mTask) Task {
	out := Task{
		ID: t.id, Project: t.project, Title: t.title, State: t.state,
		Outcome: t.outcome, CreatedNs: t.createdNs, UpdatedNs: t.updatedNs,
		Claim: t.claim, Holder: t.holder, TakenNs: t.takenNs, LeaseUntilNs: t.leaseUntilNs,
	}
	if t.state == StateWorking && m.now >= t.leaseUntilNs {
		out.State = StateTodo
		out.Holder = Holder{}
	}
	var waits []int64
	for _, need := range sortedCopy(t.needs) {
		nt := m.tasks[need]
		if nt == nil || nt.state != StateDone || nt.outcome != Finished {
			waits = append(waits, need)
		}
	}
	out.WaitsFor = waits
	return out
}

func sortedCopy(in []int64) []int64 {
	out := append([]int64(nil), in...)
	for i := 1; i < len(out); i++ {
		for j := i; j > 0 && out[j] < out[j-1]; j-- {
			out[j], out[j-1] = out[j-1], out[j]
		}
	}
	return out
}

func (m *model) create(n New) (int64, error) {
	if n.Project == "" {
		return 0, ErrInvalid
	}
	if n.Title == "" {
		return 0, ErrInvalid
	}
	var needs []int64
	seen := map[int64]bool{}
	for _, need := range n.Needs {
		if seen[need] {
			continue
		}
		seen[need] = true
		if _, ok := m.tasks[need]; !ok {
			return 0, ErrUnknown
		}
		needs = append(needs, need)
	}
	id := m.next
	m.next++
	m.tasks[id] = &mTask{id: id, project: n.Project, title: n.Title, state: StateTodo, createdNs: m.now, updatedNs: m.now, needs: needs}
	return id, nil
}

func (m *model) take(id int64, holder Holder, lease time.Duration) (Claim, error) {
	if lease <= 0 || holder.State == "" || holder.Agent == "" {
		return Claim{}, ErrInvalid
	}
	t, ok := m.tasks[id]
	if !ok {
		return Claim{}, ErrUnknown
	}
	if t.state == StateDone {
		return Claim{}, ErrClosed
	}
	if t.state == StateWorking && m.now < t.leaseUntilNs {
		return Claim{}, ErrHeld
	}
	for _, need := range t.needs {
		nt := m.tasks[need]
		if nt == nil || nt.state != StateDone || nt.outcome != Finished {
			return Claim{}, ErrWaiting
		}
	}
	t.state = StateWorking
	t.holder = holder
	t.takenNs = m.now
	t.leaseUntilNs = m.now + lease.Nanoseconds()
	t.claim++
	t.updatedNs = m.now
	return Claim{Task: id, Number: t.claim}, nil
}

func (m *model) renew(claim Claim, lease time.Duration) error {
	if lease <= 0 {
		return ErrInvalid
	}
	t, ok := m.tasks[claim.Task]
	if !ok {
		return ErrUnknown
	}
	if t.state != StateWorking || t.claim != claim.Number || m.now >= t.leaseUntilNs {
		return ErrLost
	}
	if until := m.now + lease.Nanoseconds(); until > t.leaseUntilNs {
		t.leaseUntilNs = until
	}
	t.updatedNs = m.now
	return nil
}

func (m *model) finish(claim Claim, outcome Outcome) error {
	switch outcome {
	case Finished, Failed, Canceled:
	default:
		return ErrInvalid
	}
	t, ok := m.tasks[claim.Task]
	if !ok {
		return ErrUnknown
	}
	if t.state != StateWorking || t.claim != claim.Number || m.now >= t.leaseUntilNs {
		return ErrLost
	}
	t.state = StateDone
	t.outcome = outcome
	t.holder = Holder{}
	t.takenNs, t.leaseUntilNs = 0, 0
	t.updatedNs = m.now
	return nil
}

func (m *model) giveBack(claim Claim) error {
	t, ok := m.tasks[claim.Task]
	if !ok {
		return ErrUnknown
	}
	if t.state != StateWorking || t.claim != claim.Number || m.now >= t.leaseUntilNs {
		return ErrLost
	}
	t.state = StateTodo
	t.holder = Holder{}
	t.takenNs, t.leaseUntilNs = 0, 0
	t.updatedNs = m.now
	return nil
}

func (m *model) cancel(id int64) error {
	t, ok := m.tasks[id]
	if !ok {
		return ErrUnknown
	}
	if t.state == StateDone {
		return ErrClosed
	}
	if t.state == StateWorking && m.now < t.leaseUntilNs {
		return ErrHeld
	}
	t.state = StateDone
	t.outcome = Canceled
	t.holder = Holder{}
	t.takenNs, t.leaseUntilNs = 0, 0
	t.updatedNs = m.now
	return nil
}

// propEnv and propOpenStore mirror testEnv and openStore for a
// rapid.T, which has no TempDir or Helper.
func propEnv(rt *rapid.T) platform.Env {
	root, err := os.MkdirTemp("", "tasks-prop-*")
	if err != nil {
		rt.Fatalf("MkdirTemp: %v", err)
	}
	rt.Cleanup(func() { _ = os.RemoveAll(root) })
	env := platform.Env{"HOME": filepath.Join(root, "home"), "PATH": testenv.HostPath()}
	env["XDG_STATE_HOME"] = filepath.Join(root, "state")
	env["LOCALAPPDATA"] = filepath.Join(root, "state")
	return env
}

func propOpenStore(rt *rapid.T, env platform.Env, now *time.Time) *Store {
	prevClock := readClock
	readClock = func() time.Time { return *now }
	store, err := Open(context.Background(), env, "test")
	if err != nil {
		rt.Fatalf("Open: %v", err)
	}
	store.now = func() time.Time { return *now }
	rt.Cleanup(func() {
		readClock = prevClock
		_ = store.Close()
	})
	return store
}

func TestPropertyAgainstModel(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		now := baseTime
		env := propEnv(rt)
		s := propOpenStore(rt, env, &now)
		m := newModel(now)
		steps := rapid.IntRange(10, 20).Draw(rt, "steps")
		for step := 0; step < steps; step++ {
			kind := rapid.IntRange(0, 6).Draw(rt, "kind")
			switch kind {
			case 0: // create
				project := rapid.SampledFrom([]string{abs("/a"), abs("/b"), ""}).Draw(rt, "project")
				title := rapid.SampledFrom([]string{"one", "two", "three"}).Draw(rt, "title")
				var needs []int64
				for i, n := 0, rapid.IntRange(0, 3).Draw(rt, "needcount"); i < n; i++ {
					needs = append(needs, int64(rapid.IntRange(0, int(m.next+1)).Draw(rt, "need")))
				}
				n := New{Project: project, Title: title, Needs: needs}
				wantID, wantErr := m.create(n)
				gotID, err := s.Create(context.Background(), n)
				checkErr(rt, err, wantErr)
				if wantErr == nil && gotID != wantID {
					rt.Fatalf("step %d: Create id = %d, want %d", step, gotID, wantID)
				}
			case 1: // take
				id := int64(rapid.IntRange(1, int(m.next+1)).Draw(rt, "takeid"))
				holder := Holder{
					State: rapid.SampledFrom([]string{"/s1", "/s2", ""}).Draw(rt, "hstate"),
					Agent: rapid.SampledFrom([]string{"a", "b", ""}).Draw(rt, "hagent"),
				}
				lease := rapid.SampledFrom([]time.Duration{0, -time.Minute, time.Minute, 10 * time.Minute}).Draw(rt, "lease")
				want, wantErr := m.take(id, holder, lease)
				got, err := s.Take(context.Background(), id, holder, lease)
				checkErr(rt, err, wantErr)
				if wantErr == nil && got != want {
					rt.Fatalf("step %d: Take = %v, want %v", step, got, want)
				}
			case 2: // renew
				claim := Claim{Task: int64(rapid.IntRange(1, int(m.next+1)).Draw(rt, "renewid")), Number: int64(rapid.IntRange(0, 3).Draw(rt, "renewnum"))}
				lease := rapid.SampledFrom([]time.Duration{0, time.Minute, 10 * time.Minute}).Draw(rt, "renewlease")
				checkErr(rt, s.Renew(context.Background(), claim, lease), m.renew(claim, lease))
			case 3: // finish
				claim := Claim{Task: int64(rapid.IntRange(1, int(m.next+1)).Draw(rt, "finishid")), Number: int64(rapid.IntRange(0, 3).Draw(rt, "finishnum"))}
				outcome := rapid.SampledFrom([]Outcome{Finished, Failed, Canceled, "", Outcome("bogus")}).Draw(rt, "outcome")
				checkErr(rt, s.Finish(context.Background(), claim, outcome), m.finish(claim, outcome))
			case 4: // give back
				claim := Claim{Task: int64(rapid.IntRange(1, int(m.next+1)).Draw(rt, "giveid")), Number: int64(rapid.IntRange(0, 3).Draw(rt, "giveness"))}
				checkErr(rt, s.GiveBack(context.Background(), claim), m.giveBack(claim))
			case 5: // cancel
				id := int64(rapid.IntRange(1, int(m.next+1)).Draw(rt, "cancelid"))
				checkErr(rt, s.Cancel(context.Background(), id), m.cancel(id))
			case 6: // time passes
				d := time.Duration(rapid.IntRange(0, 30).Draw(rt, "advance")) * time.Minute
				now = now.Add(d)
				m.now += d.Nanoseconds()
			}
			if step%5 == 4 || step == steps-1 {
				verifyAll(rt, env, m)
			}
		}
	})
}

func checkErr(t *rapid.T, got, want error) {
	t.Helper()
	if want == nil {
		if got != nil {
			t.Fatalf("error = %v, want nil", got)
		}
		return
	}
	if !errors.Is(got, want) {
		t.Fatalf("error = %v, want %v", got, want)
	}
}

func verifyAll(t *rapid.T, env platform.Env, m *model) {
	t.Helper()
	for id := int64(1); id < m.next; id++ {
		got, err := Get(context.Background(), env, id)
		if err != nil {
			t.Fatalf("Get(%d): %v", id, err)
		}
		if want := m.view(m.tasks[id]); !reflect.DeepEqual(got, want) {
			t.Fatalf("Get(%d) = %+v, want %+v", id, got, want)
		}
	}
	list, err := List(context.Background(), env, "")
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(list) != len(m.tasks) {
		t.Fatalf("List has %d tasks, want %d", len(list), len(m.tasks))
	}
	for i, task := range list {
		if task.ID != int64(i+1) || !reflect.DeepEqual(task, m.view(m.tasks[task.ID])) {
			t.Fatalf("List[%d] = %+v, want %+v", i, task, m.view(m.tasks[task.ID]))
		}
	}
}
