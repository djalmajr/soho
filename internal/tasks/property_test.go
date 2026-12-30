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
	key          string
	createdBy    string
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
		ID: t.id, Project: t.project, Title: t.title, Key: t.key, State: t.state,
		Outcome: t.outcome, CreatedBy: t.createdBy, CreatedNs: t.createdNs, UpdatedNs: t.updatedNs,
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
	out.Needs = append([]int64{}, sortedCopy(t.needs)...)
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
	taken := m.now
	for _, other := range m.tasks {
		if other.holder == holder && other.takenNs >= taken {
			taken = other.takenNs + 1
		}
	}
	t.state = StateWorking
	t.holder = holder
	t.takenNs = taken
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

func (m *model) endHeld(holder Holder, complete bool, exceptID int64) {
	for _, t := range m.tasks {
		if t.state != StateWorking || t.holder != holder || t.id == exceptID {
			continue
		}
		if complete {
			t.state = StateDone
			t.outcome = Finished
		} else {
			t.state = StateTodo
		}
		t.holder = Holder{}
		t.takenNs, t.leaseUntilNs = 0, 0
		t.updatedNs = m.now
	}
}

// modelTake mirrors takeClaim: it is used by Begin and Heartbeat
// after the caller has settled which task to take.
func (m *model) modelTake(t *mTask, holder Holder, lease time.Duration, allowSame bool) (Claim, error) {
	if t.state == StateDone {
		return Claim{}, ErrClosed
	}
	same := t.state == StateWorking && t.holder == holder
	if t.state == StateWorking && m.now < t.leaseUntilNs && !(allowSame && same) {
		return Claim{}, ErrHeld
	}
	for _, need := range t.needs {
		nt := m.tasks[need]
		if nt == nil || nt.state != StateDone || nt.outcome != Finished {
			return Claim{}, ErrWaiting
		}
	}
	taken := m.now
	for _, other := range m.tasks {
		if other.holder == holder && other.takenNs >= taken {
			taken = other.takenNs + 1
		}
	}
	t.state = StateWorking
	t.holder = holder
	t.takenNs = taken
	t.leaseUntilNs = m.now + lease.Nanoseconds()
	t.claim++
	t.updatedNs = m.now
	return Claim{Task: t.id, Number: t.claim}, nil
}

func (m *model) reassign(claim Claim, agent string, lease time.Duration) (Claim, error) {
	if lease <= 0 || agent == "" {
		return Claim{}, ErrInvalid
	}
	t, ok := m.tasks[claim.Task]
	if !ok {
		return Claim{}, ErrUnknown
	}
	if t.state != StateWorking || t.claim != claim.Number || m.now >= t.leaseUntilNs {
		return Claim{}, ErrLost
	}
	if t.holder.Agent == agent {
		return Claim{}, ErrInvalid
	}
	taken := m.now
	for _, other := range m.tasks {
		if other.holder.State == t.holder.State && other.holder.Agent == agent && other.takenNs >= taken {
			taken = other.takenNs + 1
		}
	}
	t.holder.Agent = agent
	t.takenNs = taken
	t.leaseUntilNs = m.now + lease.Nanoseconds()
	t.claim++
	t.updatedNs = m.now
	return Claim{Task: t.id, Number: t.claim}, nil
}

func (m *model) begin(req BeginRequest, lease time.Duration) (Claim, error) {
	if lease <= 0 || req.Holder.State == "" || req.Holder.Agent == "" || req.Key == "" || req.New.Project == "" || req.New.Title == "" || req.Task < 0 || (req.Task != 0 && req.Continue) {
		return Claim{}, ErrInvalid
	}
	if req.Task != 0 {
		t, ok := m.tasks[req.Task]
		if !ok {
			return Claim{}, ErrUnknown
		}
		if t.project != req.New.Project {
			return Claim{}, ErrInvalid
		}
		// The store runs this in one transaction: a refused take
		// rolls back the key write and the ending of the holder's
		// other tasks, so the model restores both on error.
		saved := make(map[int64]*mTask, len(m.tasks))
		for id, task := range m.tasks {
			cp := *task
			cp.needs = append([]int64(nil), task.needs...)
			saved[id] = &cp
		}
		m.endHeld(req.Holder, req.PreviousComplete, t.id)
		t.key = req.Key
		t.updatedNs = m.now
		claim, err := m.modelTake(t, req.Holder, lease, true)
		if err != nil {
			m.tasks = saved
		}
		return claim, err
	}
	var held []*mTask
	for _, t := range m.tasks {
		if t.state == StateWorking && t.holder == req.Holder {
			held = append(held, t)
		}
	}
	sortHeldDesc(held)
	if req.Continue && len(held) > 0 {
		cont := held[0]
		m.endHeld(req.Holder, req.PreviousComplete, cont.id)
		if m.now < cont.leaseUntilNs {
			if until := m.now + lease.Nanoseconds(); until > cont.leaseUntilNs {
				cont.leaseUntilNs = until
			}
			cont.updatedNs = m.now
			return Claim{Task: cont.id, Number: cont.claim}, nil
		}
		return m.modelTake(cont, req.Holder, lease, false)
	}
	var cand *mTask
	// The holder's own task first, highest-numbered among them.
	for _, t := range m.tasks {
		if t.state == StateDone || t.project != req.New.Project || t.key != req.Key || t.key == "" || t.holder != req.Holder {
			continue
		}
		if cand == nil || t.id > cand.id {
			cand = t
		}
	}
	if cand == nil {
		for _, t := range m.tasks {
			if t.state == StateDone || t.project != req.New.Project || t.key != req.Key || t.key == "" {
				continue
			}
			if t.state != StateTodo && m.now < t.leaseUntilNs && t.holder != req.Holder {
				continue
			}
			if cand == nil || t.id > cand.id {
				cand = t
			}
		}
	}
	if cand == nil {
		cand = &mTask{id: m.next, project: req.New.Project, title: req.New.Title, key: req.Key, createdBy: req.New.CreatedBy, state: StateTodo, createdNs: m.now, updatedNs: m.now}
		m.tasks[cand.id] = cand
		m.next++
	}
	m.endHeld(req.Holder, req.PreviousComplete, cand.id)
	return m.modelTake(cand, req.Holder, lease, true)
}

func (m *model) heartbeat(holder Holder, lease time.Duration) error {
	if lease <= 0 || holder.State == "" || holder.Agent == "" {
		return ErrInvalid
	}
	var held []*mTask
	for _, t := range m.tasks {
		if t.state == StateWorking && t.holder == holder {
			held = append(held, t)
		}
	}
	sortHeldDesc(held)
	// An expired task with an unfinished need fails the whole
	// heartbeat: the store rolls its transaction back.
	for _, t := range held {
		if m.now < t.leaseUntilNs {
			continue
		}
		for _, need := range t.needs {
			nt := m.tasks[need]
			if nt == nil || nt.state != StateDone || nt.outcome != Finished {
				return ErrWaiting
			}
		}
	}
	for _, t := range held {
		if m.now < t.leaseUntilNs {
			if until := m.now + lease.Nanoseconds(); until > t.leaseUntilNs {
				t.leaseUntilNs = until
			}
			t.updatedNs = m.now
			continue
		}
		if _, err := m.modelTake(t, holder, lease, false); err != nil {
			return err
		}
	}
	return nil
}

func (m *model) end(holder Holder, complete bool) error {
	if holder.State == "" || holder.Agent == "" {
		return ErrInvalid
	}
	m.endHeld(holder, complete, 0)
	return nil
}

func sortHeldDesc(held []*mTask) {
	for i := 1; i < len(held); i++ {
		for j := i; j > 0 && (held[j].takenNs > held[j-1].takenNs || held[j].takenNs == held[j-1].takenNs && held[j].id > held[j-1].id); j-- {
			held[j], held[j-1] = held[j-1], held[j]
		}
	}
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
	// How often each operation succeeded: a generator that only draws
	// refused operations would prove nothing about the others. rapid
	// prefers the first values of a list, so the valid ones come first.
	succeeded := map[string]int{}
	count := func(name string, wantErr error) {
		if wantErr == nil {
			succeeded[name]++
		}
	}
	defer func() {
		for _, name := range []string{"create", "take", "renew", "finish", "give back", "cancel", "begin", "heartbeat", "end", "reassign"} {
			if !t.Failed() && succeeded[name] == 0 {
				t.Errorf("%s never succeeded in the whole run: %v", name, succeeded)
			}
		}
	}()
	rapid.Check(t, func(rt *rapid.T) {
		// Claims that Take gave, the lost ones too, newest last.
		var claims []Claim
		drawClaim := func(name string) Claim {
			if len(claims) > 0 && rapid.IntRange(0, 9).Draw(rt, name+"known") < 9 {
				back := rapid.IntRange(0, min(2, len(claims)-1)).Draw(rt, name+"back")
				return claims[len(claims)-1-back]
			}
			return Claim{Task: int64(rapid.IntRange(1, len(claims)+2).Draw(rt, name+"id")), Number: int64(rapid.IntRange(0, 3).Draw(rt, name+"num"))}
		}
		now := baseTime
		env := propEnv(rt)
		s := propOpenStore(rt, env, &now)
		m := newModel(now)
		// Three tasks from the start, so that the first steps have one to take.
		for i := 0; i < 3; i++ {
			n := New{Project: abs("/a"), Title: "start"}
			wantID, _ := m.create(n)
			if gotID, err := s.Create(context.Background(), n); err != nil || gotID != wantID {
				rt.Fatalf("Create at the start = %d, %v; want %d", gotID, err, wantID)
			}
		}
		steps := rapid.IntRange(10, 20).Draw(rt, "steps")
		for step := 0; step < steps; step++ {
			kind := rapid.SampledFrom([]int{1, 2, 3, 4, 1, 6, 0, 1, 5, 2, 7, 7, 8, 9, 7, 8, 10, 10}).Draw(rt, "kind")
			switch kind {
			case 0: // create
				project := rapid.SampledFrom([]string{abs("/a"), abs("/a"), abs("/b"), abs("/b"), ""}).Draw(rt, "project")
				title := rapid.SampledFrom([]string{"one", "two", "three"}).Draw(rt, "title")
				var needs []int64
				for i, n := 0, rapid.SampledFrom([]int{0, 0, 0, 1, 2, 3}).Draw(rt, "needcount"); i < n; i++ {
					needs = append(needs, int64(rapid.IntRange(0, int(m.next+1)).Draw(rt, "need")))
				}
				n := New{Project: project, Title: title, Needs: needs}
				wantID, wantErr := m.create(n)
				gotID, err := s.Create(context.Background(), n)
				checkErr(rt, err, wantErr)
				if wantErr == nil && gotID != wantID {
					rt.Fatalf("step %d: Create id = %d, want %d", step, gotID, wantID)
				}
				count("create", wantErr)
			case 1: // take
				id := int64(rapid.IntRange(1, int(m.next+1)).Draw(rt, "takeid"))
				holder := Holder{
					State: rapid.SampledFrom([]string{"/s1", "/s1", "/s2", "/s2", ""}).Draw(rt, "hstate"),
					Agent: rapid.SampledFrom([]string{"a", "a", "b", "b", "@orchestrator", ""}).Draw(rt, "hagent"),
				}
				lease := rapid.SampledFrom([]time.Duration{10 * time.Minute, time.Minute, 0, -time.Minute}).Draw(rt, "lease")
				want, wantErr := m.take(id, holder, lease)
				got, err := s.Take(context.Background(), id, holder, lease)
				checkErr(rt, err, wantErr)
				if wantErr == nil && got != want {
					rt.Fatalf("step %d: Take = %v, want %v", step, got, want)
				}
				count("take", wantErr)
				if wantErr == nil {
					claims = append(claims, got)
				}
			case 2: // renew
				claim := drawClaim("renew")
				lease := rapid.SampledFrom([]time.Duration{10 * time.Minute, time.Minute, 0}).Draw(rt, "renewlease")
				wantErr := m.renew(claim, lease)
				checkErr(rt, s.Renew(context.Background(), claim, lease), wantErr)
				count("renew", wantErr)
			case 3: // finish
				claim := drawClaim("finish")
				outcome := rapid.SampledFrom([]Outcome{Finished, Failed, Canceled, "", Outcome("bogus")}).Draw(rt, "outcome")
				wantErr := m.finish(claim, outcome)
				checkErr(rt, s.Finish(context.Background(), claim, outcome), wantErr)
				count("finish", wantErr)
			case 4: // give back
				claim := drawClaim("give")
				wantErr := m.giveBack(claim)
				checkErr(rt, s.GiveBack(context.Background(), claim), wantErr)
				count("give back", wantErr)
			case 5: // cancel
				id := int64(rapid.IntRange(1, int(m.next+1)).Draw(rt, "cancelid"))
				wantErr := m.cancel(id)
				checkErr(rt, s.Cancel(context.Background(), id), wantErr)
				count("cancel", wantErr)
			case 6: // time passes
				d := time.Duration(rapid.IntRange(0, 12).Draw(rt, "advance")) * time.Minute
				now = now.Add(d)
				m.now += d.Nanoseconds()
			case 7: // begin
				holder := Holder{
					State: rapid.SampledFrom([]string{"/s1", "/s1", "/s2", "/s2"}).Draw(rt, "bhstate"),
					Agent: rapid.SampledFrom([]string{"a", "a", "b", "b"}).Draw(rt, "bhagent"),
				}
				req := BeginRequest{
					Holder: holder,
					New: New{
						Project:   rapid.SampledFrom([]string{abs("/a"), abs("/a"), abs("/b")}).Draw(rt, "bproject"),
						Title:     rapid.SampledFrom([]string{"one", "two"}).Draw(rt, "btitle"),
						CreatedBy: "prop",
					},
					Key:              rapid.SampledFrom([]string{"slice:x", "slice:x", "slice:y", "brief:h:a", ""}).Draw(rt, "bkey"),
					Continue:         rapid.SampledFrom([]bool{true, false, false}).Draw(rt, "bcontinue"),
					PreviousComplete: rapid.SampledFrom([]bool{true, false}).Draw(rt, "bprevious"),
				}
				if rapid.IntRange(0, 3).Draw(rt, "btaskpick") == 0 {
					req.Task = int64(rapid.IntRange(1, int(m.next+1)).Draw(rt, "btask"))
				}
				lease := rapid.SampledFrom([]time.Duration{10 * time.Minute, time.Minute, 0}).Draw(rt, "blease")
				want, wantErr := m.begin(req, lease)
				got, err := s.Begin(context.Background(), req, lease)
				checkErr(rt, err, wantErr)
				if wantErr == nil && got != want {
					rt.Fatalf("step %d: Begin = %v, want %v", step, got, want)
				}
				count("begin", wantErr)
			case 8: // heartbeat
				holder := Holder{
					State: rapid.SampledFrom([]string{"/s1", "/s1", "/s2", "/s2"}).Draw(rt, "hbstate"),
					Agent: rapid.SampledFrom([]string{"a", "a", "b", "b"}).Draw(rt, "hbagent"),
				}
				lease := rapid.SampledFrom([]time.Duration{10 * time.Minute, time.Minute, 0}).Draw(rt, "hbleases")
				wantErr := m.heartbeat(holder, lease)
				checkErr(rt, s.Heartbeat(context.Background(), holder, lease), wantErr)
				count("heartbeat", wantErr)
			case 9: // end
				holder := Holder{
					State: rapid.SampledFrom([]string{"/s1", "/s1", "/s2", "/s2"}).Draw(rt, "estate"),
					Agent: rapid.SampledFrom([]string{"a", "a", "b", "b"}).Draw(rt, "eagent"),
				}
				complete := rapid.SampledFrom([]bool{true, false}).Draw(rt, "ecomplete")
				wantErr := m.end(holder, complete)
				checkErr(rt, s.End(context.Background(), holder, complete), wantErr)
				count("end", wantErr)
			case 10: // reassign
				claim := drawClaim("reassign")
				agent := rapid.SampledFrom([]string{"a", "a", "b", "b", "@orchestrator", ""}).Draw(rt, "reassignagent")
				lease := rapid.SampledFrom([]time.Duration{10 * time.Minute, time.Minute, 0}).Draw(rt, "reassignlease")
				want, wantErr := m.reassign(claim, agent, lease)
				got, err := s.Reassign(context.Background(), claim, agent, lease)
				checkErr(rt, err, wantErr)
				if wantErr == nil && got != want {
					rt.Fatalf("step %d: Reassign = %v, want %v", step, got, want)
				}
				count("reassign", wantErr)
				if wantErr == nil {
					claims = append(claims, got)
				}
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
