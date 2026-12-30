// Package tasks is the numbered task store in soho's local database:
// create, take with a lease, renew, finish, give back and cancel.
// Reads need no Store; writes go through one, over localdb.
package tasks

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/djalmajr/soho/internal/localdb"
	"github.com/djalmajr/soho/internal/platform"
)

var (
	// ErrInvalid is a call whose arguments cannot name a task.
	ErrInvalid = errors.New("tasks: invalid argument")
	// ErrUnknown is a task number that does not exist.
	ErrUnknown = errors.New("tasks: unknown task")
	// ErrClosed is a task that is already done.
	ErrClosed = errors.New("tasks: task is done")
	// ErrHeld is a task whose claim is still alive.
	ErrHeld = errors.New("tasks: task is held")
	// ErrWaiting is a task whose needs are not all finished.
	ErrWaiting = errors.New("tasks: task waits for its needs")
	// ErrLost is a claim that is no longer the current one.
	ErrLost = errors.New("tasks: claim is no longer current")
)

// State is the stored state of a task.
type State string

const (
	// StateTodo waits to be taken.
	StateTodo State = "todo"
	// StateWorking is held under a claim.
	StateWorking State = "working"
	// StateDone has finished, failed or was canceled.
	StateDone State = "done"
)

// Outcome is how a done task ended.
type Outcome string

const (
	// Finished means the task completed.
	Finished Outcome = "finished"
	// Failed means the task ended in failure.
	Failed Outcome = "failed"
	// Canceled means the task was canceled.
	Canceled Outcome = "canceled"
)

// New is the request to create a task.
type New struct {
	Project   string
	Title     string
	CreatedBy string
	Needs     []int64
}

// Holder says who holds a task: the absolute state folder of the
// session and the name in its roster.
type Holder struct {
	State string
	Agent string
}

// Claim is a take: the task number and the claim number that proves
// the holder may write to it.
type Claim struct {
	Task   int64
	Number int64
}

// Task is one stored task, with the state and holder computed at the
// read when its lease is over.
type Task struct {
	ID           int64
	Project      string
	Title        string
	State        State
	Outcome      Outcome
	CreatedBy    string
	CreatedNs    int64
	UpdatedNs    int64
	Claim        int64
	Holder       Holder
	TakenNs      int64
	LeaseUntilNs int64
	WaitsFor     []int64
}

// readClock supplies the time reads compute expiry with; tests
// replace it with the same manual clock as the store's.
var readClock = time.Now

// Store writes tasks through one localdb handle. The clock is read
// only inside a write transaction, after its lock is held.
type Store struct {
	db  *localdb.DB
	now func() time.Time
}

// Open opens the local database for writing and returns a Store for it.
func Open(ctx context.Context, env platform.Env, version string) (*Store, error) {
	db, err := localdb.Open(ctx, env, version)
	if err != nil {
		return nil, err
	}
	return &Store{db: db, now: readClock}, nil
}

// Close closes the database handle.
func (s *Store) Close() error {
	if s == nil || s.db == nil {
		return nil
	}
	return s.db.Close()
}

// Create adds a task and returns its number. Needs are checked inside
// the same transaction: a missing need creates nothing.
func (s *Store) Create(ctx context.Context, n New) (int64, error) {
	if n.Project == "" || !filepath.IsAbs(n.Project) {
		return 0, fmt.Errorf("%w: project is empty or not an absolute path: create the task in an absolute project", ErrInvalid)
	}
	title := cleanTitle(n.Title)
	if title == "" {
		return 0, fmt.Errorf("%w: title is empty: give the task a title", ErrInvalid)
	}
	project := filepath.Clean(n.Project)
	needs := dedup(n.Needs)
	var id int64
	err := s.db.Tx(ctx, func(tx *sql.Tx) error {
		now := s.now().UnixNano()
		for _, need := range needs {
			var found int
			if err := tx.QueryRowContext(ctx, "SELECT COUNT(*) FROM tasks WHERE id = ?", need).Scan(&found); err != nil {
				return err
			}
			if found == 0 {
				return fmt.Errorf("%w: need %d does not exist: create the needed task first", ErrUnknown, need)
			}
		}
		res, err := tx.ExecContext(ctx,
			"INSERT INTO tasks (project, title, state, outcome, created_by, created_ns, updated_ns) VALUES (?, ?, 'todo', '', ?, ?, ?)",
			project, title, n.CreatedBy, now, now)
		if err != nil {
			return err
		}
		id, err = res.LastInsertId()
		if err != nil {
			return err
		}
		for _, need := range needs {
			if _, err := tx.ExecContext(ctx, "INSERT INTO task_needs (task, needs) VALUES (?, ?)", id, need); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return 0, err
	}
	return id, nil
}

// Take claims a task for holder for lease and returns the claim.
// The claim number grows by one on every successful take.
func (s *Store) Take(ctx context.Context, id int64, holder Holder, lease time.Duration) (Claim, error) {
	if lease <= 0 {
		return Claim{}, fmt.Errorf("%w: task %d: lease is not positive: take the task with a positive lease", ErrInvalid, id)
	}
	if holder.State == "" || holder.Agent == "" {
		return Claim{}, fmt.Errorf("%w: task %d: holder is empty: take the task with a state folder and an agent", ErrInvalid, id)
	}
	var claim Claim
	err := s.db.Tx(ctx, func(tx *sql.Tx) error {
		now := s.now()
		row, found, err := selectRow(ctx, tx, id)
		if err != nil {
			return err
		}
		if !found {
			return fmt.Errorf("%w: task %d: no such task: create the task first", ErrUnknown, id)
		}
		if row.State == StateDone {
			return fmt.Errorf("%w: task %d: the task is done: create a new task instead", ErrClosed, id)
		}
		if row.State == StateWorking && now.UnixNano() < row.LeaseUntilNs {
			return fmt.Errorf("%w: task %d: the claim is still alive: wait for the lease to end", ErrHeld, id)
		}
		waiting, err := unfinishedNeeds(ctx, tx, id)
		if err != nil {
			return err
		}
		if len(waiting) > 0 {
			return fmt.Errorf("%w: task %d: a need is not finished: wait for its needs to finish", ErrWaiting, id)
		}
		// Current gives the task taken last. Two takes of one holder can
		// read the same time on a coarse clock, or an earlier one after the
		// clock went back: the later take always gets the later time.
		taken := now.UnixNano()
		var last int64
		if err := tx.QueryRowContext(ctx, "SELECT COALESCE(MAX(taken_ns), 0) FROM tasks WHERE holder_state = ? AND holder_agent = ?", holder.State, holder.Agent).Scan(&last); err != nil {
			return err
		}
		if taken <= last {
			taken = last + 1
		}
		claim = Claim{Task: id, Number: row.Claim + 1}
		res, err := tx.ExecContext(ctx,
			`UPDATE tasks SET state = 'working', holder_state = ?, holder_agent = ?, taken_ns = ?, lease_until_ns = ?, updated_ns = ?, claim = claim + 1
			 WHERE id = ? AND claim = ? AND (state = 'todo' OR (state = 'working' AND lease_until_ns <= ?))`,
			holder.State, holder.Agent, taken, now.Add(lease).UnixNano(), now.UnixNano(), id, row.Claim, now.UnixNano())
		if err != nil {
			return err
		}
		if n, err := res.RowsAffected(); err != nil || n != 1 {
			return fmt.Errorf("%w: task %d: the claim is still alive: wait for the lease to end", ErrHeld, id)
		}
		return nil
	})
	if err != nil {
		return Claim{}, err
	}
	return claim, nil
}

// Renew extends the lease of a claim, never making its limit earlier.
func (s *Store) Renew(ctx context.Context, claim Claim, lease time.Duration) error {
	if lease <= 0 {
		return fmt.Errorf("%w: task %d: lease is not positive: renew the task with a positive lease", ErrInvalid, claim.Task)
	}
	return s.db.Tx(ctx, func(tx *sql.Tx) error {
		now := s.now()
		row, found, err := selectRow(ctx, tx, claim.Task)
		if err != nil {
			return err
		}
		if !found {
			return fmt.Errorf("%w: task %d: no such task: create the task first", ErrUnknown, claim.Task)
		}
		if row.State != StateWorking || row.Claim != claim.Number || now.UnixNano() >= row.LeaseUntilNs {
			return fmt.Errorf("%w: task %d: claim %d is no longer current: take the task again", ErrLost, claim.Task, claim.Number)
		}
		until := now.Add(lease).UnixNano()
		if until < row.LeaseUntilNs {
			until = row.LeaseUntilNs
		}
		res, err := tx.ExecContext(ctx,
			"UPDATE tasks SET lease_until_ns = ?, updated_ns = ? WHERE id = ? AND state = 'working' AND claim = ? AND lease_until_ns > ?",
			until, now.UnixNano(), claim.Task, claim.Number, now.UnixNano())
		if err != nil {
			return err
		}
		if n, err := res.RowsAffected(); err != nil || n != 1 {
			return fmt.Errorf("%w: task %d: claim %d is no longer current: take the task again", ErrLost, claim.Task, claim.Number)
		}
		return nil
	})
}

// Finish ends a claimed task with outcome.
func (s *Store) Finish(ctx context.Context, claim Claim, outcome Outcome) error {
	switch outcome {
	case Finished, Failed, Canceled:
	default:
		return fmt.Errorf("%w: task %d: outcome is not finished, failed or canceled: finish the task with one of those outcomes", ErrInvalid, claim.Task)
	}
	return s.db.Tx(ctx, func(tx *sql.Tx) error {
		now := s.now()
		row, found, err := selectRow(ctx, tx, claim.Task)
		if err != nil {
			return err
		}
		if !found {
			return fmt.Errorf("%w: task %d: no such task: create the task first", ErrUnknown, claim.Task)
		}
		if row.State != StateWorking || row.Claim != claim.Number || now.UnixNano() >= row.LeaseUntilNs {
			return fmt.Errorf("%w: task %d: claim %d is no longer current: take the task again", ErrLost, claim.Task, claim.Number)
		}
		res, err := tx.ExecContext(ctx,
			"UPDATE tasks SET state = 'done', outcome = ?, holder_state = '', holder_agent = '', taken_ns = 0, lease_until_ns = 0, updated_ns = ? WHERE id = ? AND state = 'working' AND claim = ? AND lease_until_ns > ?",
			string(outcome), now.UnixNano(), claim.Task, claim.Number, now.UnixNano())
		if err != nil {
			return err
		}
		if n, err := res.RowsAffected(); err != nil || n != 1 {
			return fmt.Errorf("%w: task %d: claim %d is no longer current: take the task again", ErrLost, claim.Task, claim.Number)
		}
		return nil
	})
}

// GiveBack returns a claimed task to todo, clearing its holder. The
// claim number stays, so the next take gets the next number.
func (s *Store) GiveBack(ctx context.Context, claim Claim) error {
	return s.db.Tx(ctx, func(tx *sql.Tx) error {
		now := s.now()
		row, found, err := selectRow(ctx, tx, claim.Task)
		if err != nil {
			return err
		}
		if !found {
			return fmt.Errorf("%w: task %d: no such task: create the task first", ErrUnknown, claim.Task)
		}
		if row.State != StateWorking || row.Claim != claim.Number || now.UnixNano() >= row.LeaseUntilNs {
			return fmt.Errorf("%w: task %d: claim %d is no longer current: take the task again", ErrLost, claim.Task, claim.Number)
		}
		res, err := tx.ExecContext(ctx,
			"UPDATE tasks SET state = 'todo', holder_state = '', holder_agent = '', taken_ns = 0, lease_until_ns = 0, updated_ns = ? WHERE id = ? AND state = 'working' AND claim = ? AND lease_until_ns > ?",
			now.UnixNano(), claim.Task, claim.Number, now.UnixNano())
		if err != nil {
			return err
		}
		if n, err := res.RowsAffected(); err != nil || n != 1 {
			return fmt.Errorf("%w: task %d: claim %d is no longer current: take the task again", ErrLost, claim.Task, claim.Number)
		}
		return nil
	})
}

// Cancel ends a task nobody holds, as canceled.
func (s *Store) Cancel(ctx context.Context, id int64) error {
	return s.db.Tx(ctx, func(tx *sql.Tx) error {
		now := s.now()
		row, found, err := selectRow(ctx, tx, id)
		if err != nil {
			return err
		}
		if !found {
			return fmt.Errorf("%w: task %d: no such task: create the task first", ErrUnknown, id)
		}
		if row.State == StateDone {
			return fmt.Errorf("%w: task %d: the task is done: create a new task instead", ErrClosed, id)
		}
		if row.State == StateWorking && now.UnixNano() < row.LeaseUntilNs {
			return fmt.Errorf("%w: task %d: the claim is still alive: wait for the lease to end", ErrHeld, id)
		}
		res, err := tx.ExecContext(ctx,
			"UPDATE tasks SET state = 'done', outcome = 'canceled', holder_state = '', holder_agent = '', taken_ns = 0, lease_until_ns = 0, updated_ns = ? WHERE id = ? AND state <> 'done' AND (state = 'todo' OR lease_until_ns <= ?)",
			now.UnixNano(), id, now.UnixNano())
		if err != nil {
			return err
		}
		if n, err := res.RowsAffected(); err != nil || n != 1 {
			return fmt.Errorf("%w: task %d: the claim is still alive: wait for the lease to end", ErrHeld, id)
		}
		return nil
	})
}

// Get returns one task. An absent database gives ErrUnknown.
func Get(ctx context.Context, env platform.Env, id int64) (Task, error) {
	var task Task
	err := localdb.Read(ctx, env, func(ctx context.Context, tx *sql.Tx) error {
		row, found, err := selectRow(ctx, tx, id)
		if err != nil {
			return err
		}
		if !found {
			return fmt.Errorf("%w: task %d: no such task: create the task first", ErrUnknown, id)
		}
		task = computeRow(row, readClock().UnixNano())
		waiting, err := unfinishedNeeds(ctx, tx, id)
		if err != nil {
			return err
		}
		task.WaitsFor = waiting
		return nil
	})
	if errors.Is(err, localdb.ErrAbsent) {
		return Task{}, fmt.Errorf("%w: task %d: no such task: create the task first", ErrUnknown, id)
	}
	if err != nil {
		return Task{}, err
	}
	return task, nil
}

// List returns tasks in number order; an empty project means all.
// An absent database gives an empty list.
func List(ctx context.Context, env platform.Env, project string) ([]Task, error) {
	var tasks []Task
	err := localdb.Read(ctx, env, func(ctx context.Context, tx *sql.Tx) error {
		rows, err := scanTasks(ctx, tx, project)
		if err != nil {
			return err
		}
		now := readClock().UnixNano()
		out := make([]Task, 0, len(rows))
		for _, row := range rows {
			task := computeRow(row, now)
			waiting, err := unfinishedNeeds(ctx, tx, row.ID)
			if err != nil {
				return err
			}
			task.WaitsFor = waiting
			out = append(out, task)
		}
		tasks = out
		return nil
	})
	if errors.Is(err, localdb.ErrAbsent) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return tasks, nil
}

// Current returns the living task of holder, the one taken last when
// there are several. An absent database gives false.
func Current(ctx context.Context, env platform.Env, holder Holder) (Task, bool, error) {
	var task Task
	var found bool
	err := localdb.Read(ctx, env, func(ctx context.Context, tx *sql.Tx) error {
		now := readClock().UnixNano()
		var row storedRow
		err := tx.QueryRowContext(ctx,
			"SELECT id, project, title, state, outcome, created_by, created_ns, updated_ns, claim, holder_state, holder_agent, taken_ns, lease_until_ns FROM tasks WHERE state = 'working' AND holder_state = ? AND holder_agent = ? AND lease_until_ns > ? ORDER BY taken_ns DESC, id DESC LIMIT 1",
			holder.State, holder.Agent, now).Scan(&row.ID, &row.Project, &row.Title, &row.State, &row.Outcome, &row.CreatedBy, &row.CreatedNs, &row.UpdatedNs, &row.Claim, &row.HolderState, &row.HolderAgent, &row.TakenNs, &row.LeaseUntilNs)
		if errors.Is(err, sql.ErrNoRows) {
			task, found = Task{}, false
			return nil
		}
		if err != nil {
			return err
		}
		task = computeRow(row, now)
		waiting, err := unfinishedNeeds(ctx, tx, row.ID)
		if err != nil {
			return err
		}
		task.WaitsFor = waiting
		found = true
		return nil
	})
	if errors.Is(err, localdb.ErrAbsent) {
		return Task{}, false, nil
	}
	if err != nil {
		return Task{}, false, err
	}
	return task, found, nil
}

type storedRow struct {
	ID           int64
	Project      string
	Title        string
	State        State
	Outcome      Outcome
	CreatedBy    string
	CreatedNs    int64
	UpdatedNs    int64
	Claim        int64
	HolderState  string
	HolderAgent  string
	TakenNs      int64
	LeaseUntilNs int64
}

const taskColumns = "id, project, title, state, outcome, created_by, created_ns, updated_ns, claim, holder_state, holder_agent, taken_ns, lease_until_ns"

func selectRow(ctx context.Context, tx *sql.Tx, id int64) (storedRow, bool, error) {
	var row storedRow
	err := tx.QueryRowContext(ctx, "SELECT "+taskColumns+" FROM tasks WHERE id = ?", id).Scan(
		&row.ID, &row.Project, &row.Title, &row.State, &row.Outcome, &row.CreatedBy, &row.CreatedNs, &row.UpdatedNs, &row.Claim, &row.HolderState, &row.HolderAgent, &row.TakenNs, &row.LeaseUntilNs)
	if errors.Is(err, sql.ErrNoRows) {
		return storedRow{}, false, nil
	}
	if err != nil {
		return storedRow{}, false, err
	}
	return row, true, nil
}

func scanTasks(ctx context.Context, tx *sql.Tx, project string) ([]storedRow, error) {
	query := "SELECT " + taskColumns + " FROM tasks"
	var args []any
	if project != "" {
		query += " WHERE project = ?"
		args = append(args, filepath.Clean(project))
	}
	query += " ORDER BY id"
	rows, err := tx.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []storedRow
	for rows.Next() {
		var row storedRow
		if err := rows.Scan(&row.ID, &row.Project, &row.Title, &row.State, &row.Outcome, &row.CreatedBy, &row.CreatedNs, &row.UpdatedNs, &row.Claim, &row.HolderState, &row.HolderAgent, &row.TakenNs, &row.LeaseUntilNs); err != nil {
			return nil, err
		}
		out = append(out, row)
	}
	return out, rows.Err()
}

// unfinishedNeeds lists the needs of task that are not done with the
// finished outcome, in need order.
func unfinishedNeeds(ctx context.Context, tx *sql.Tx, id int64) ([]int64, error) {
	rows, err := tx.QueryContext(ctx,
		`SELECT n.needs FROM task_needs n LEFT JOIN tasks t ON t.id = n.needs
		 WHERE n.task = ? AND (t.id IS NULL OR t.state <> 'done' OR t.outcome <> 'finished') ORDER BY n.needs`,
		id)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []int64
	for rows.Next() {
		var need int64
		if err := rows.Scan(&need); err != nil {
			return nil, err
		}
		out = append(out, need)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

// computeRow applies the read-time view: a working task whose lease
// is over reads as todo with no holder.
func computeRow(row storedRow, nowNs int64) Task {
	task := Task{
		ID: row.ID, Project: row.Project, Title: row.Title, State: row.State,
		Outcome: row.Outcome, CreatedBy: row.CreatedBy, CreatedNs: row.CreatedNs,
		UpdatedNs: row.UpdatedNs, Claim: row.Claim,
		Holder:  Holder{State: row.HolderState, Agent: row.HolderAgent},
		TakenNs: row.TakenNs, LeaseUntilNs: row.LeaseUntilNs,
	}
	if row.State == StateWorking && nowNs >= row.LeaseUntilNs {
		task.State = StateTodo
		task.Holder = Holder{}
	}
	return task
}

// cleanTitle turns line breaks (the Unicode line and paragraph
// separators too), control characters and invalid UTF-8 bytes into one
// space each, cuts the title at 200 runes and leaves no space at the ends.
func cleanTitle(title string) string {
	var b strings.Builder
	for len(title) > 0 {
		r, size := utf8.DecodeRuneInString(title)
		title = title[size:]
		if unicode.IsControl(r) || unicode.In(r, unicode.Zl, unicode.Zp) || r == utf8.RuneError && size == 1 {
			b.WriteByte(' ')
			continue
		}
		b.WriteRune(r)
	}
	trimmed := strings.TrimSpace(b.String())
	runes := []rune(trimmed)
	if len(runes) > 200 {
		runes = runes[:200]
	}
	return strings.TrimSpace(string(runes))
}

func dedup(values []int64) []int64 {
	seen := make(map[int64]bool, len(values))
	out := make([]int64, 0, len(values))
	for _, v := range values {
		if !seen[v] {
			seen[v] = true
			out = append(out, v)
		}
	}
	return out
}
