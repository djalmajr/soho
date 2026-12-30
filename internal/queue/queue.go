// Package queue is a host-wide (per OS user) queue for heavy jobs: a
// private directory holding waiting tickets and flock-held slots, so only
// a configured number of heavy jobs run at a time across every project.
package queue

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"sort"
	"strconv"
	"sync"
	"time"

	"github.com/djalmajr/soho/internal/hostpressure"
	"github.com/djalmajr/soho/internal/platform"
)

// Priority ranks a queued job. Lower runs first.
type Priority int

const (
	PriorityRelease Priority = 0
	PriorityE2E     Priority = 1
	PriorityNormal  Priority = 2
)

// ParsePriority accepts exactly "release", "e2e" or "normal".
func ParsePriority(s string) (Priority, error) {
	switch s {
	case "release":
		return PriorityRelease, nil
	case "e2e":
		return PriorityE2E, nil
	case "normal":
		return PriorityNormal, nil
	default:
		return 0, fmt.Errorf("invalid priority %q: must be one of release, e2e, normal", s)
	}
}

func (p Priority) String() string {
	switch p {
	case PriorityRelease:
		return "release"
	case PriorityE2E:
		return "e2e"
	case PriorityNormal:
		return "normal"
	default:
		return "unknown"
	}
}

// ErrUnsupported is returned by every queue operation on Windows.
var ErrUnsupported = errors.New("queue is not supported on this platform")

// Options configures queue operations.
type Options struct {
	Dir      string
	Slots    int           // 0 = no limit; < 0 is treated as 0
	Aging    time.Duration // <= 0 disables aging
	MaxHold  time.Duration // <= 0 records no max hold
	Env      platform.Env
	Now      func() time.Time // nil = time.Now
	Liveness func(pid int) (identity string, live platform.ProcLiveness)
	// Machine checks (0 disables each): MaxLoadPerCore is the load
	// limit per logical CPU, MinMemoryPercent the minimum available
	// memory percent (Linux) or the on/off switch for the macOS
	// pressure level, and PressureWait the maximum time one ticket
	// waits for the machine (0 turns the whole check off).
	MaxLoadPerCore   float64
	MinMemoryPercent int
	PressureWait     time.Duration
	// ReservePercent is the part of the memory and of the cores
	// that stays free for the sessions (0 to 90; the configured
	// default is 20): a job fits only inside what is left.
	ReservePercent int
	// StartGap is the minimum time between two starts while a job
	// runs (queue_start_gap_seconds; the configured default is 30s).
	StartGap time.Duration
	// MachineReader supplies the machine reading; nil reads the real
	// host through hostpressure. Tests inject a fake.
	MachineReader func() hostpressure.Machine
	// ProcReader supplies the process-table reading check 3 uses;
	// nil reads the real host. Tests inject a fake.
	ProcReader procReader
}

// Ticket is one waiter's place in the queue.
type Ticket struct {
	Name     string
	Priority Priority
	Arrival  time.Time
	PID      int
	Identity string
	Label    string
	Project  string
	Locks    []string
	Alone    bool
	Parallel bool
	Repo     string
	Worktree string
	// MemoryBytes and Cores are the caller's declaration (--memory
	// and --cores) for this run; 0 means undeclared.
	MemoryBytes int64
	Cores       float64
	// WeightMemoryBytes and WeightCores are the weight the caller
	// computed for this job (Weight over its record and its
	// declaration); 0 means no weight recorded, and the ticket
	// then counts as the default weight.
	WeightMemoryBytes int64
	WeightCores       float64
	// WeightMemoryGuess and WeightCoresGuess say, per dimension,
	// whether the weight is a guess: no kept run ended with 0
	// and no value was declared. Absent (false) on an older
	// soho's ticket, which is not a guess.
	WeightMemoryGuess bool
	WeightCoresGuess  bool
	// Short is the caller's short-job decision, computed at entry
	// from the record or --short; UsualWallMs is the median wall
	// time of the record's passing runs (0 when there is none).
	Short       bool
	UsualWallMs int64
	// Task is the number of the caller's current task, when the caller
	// is a worker with one; 0 means no task. Test says the command is
	// a test (--test, --once, or this soho's once/validate).
	Task int64
	Test bool

	dir string
}

// Hold is an acquired slot. File is the locked descriptor; pass it to a
// payload through exec.Cmd.ExtraFiles so the slot stays held while the
// payload (or its children holding the descriptor) live.
//
// The caller must keep the Hold referenced (or call Release) for as long
// as the slot is needed: Hold.File is the locked descriptor itself, held
// by an *os.File finalizer, so a dropped Hold is closed by the garbage
// collector and frees the slot while the holder record remains on disk
// (the record is advisory only).
type Hold struct {
	File    *os.File
	Slot    int
	Ticket  Ticket
	Since   time.Time
	MaxHold time.Duration

	// MachineExceeded is true when the grant waited out the machine
	// maximum (PressureWait) and started anyway.
	MachineExceeded bool
	// MachineWaited is the accumulated machine-refused wait at the grant.
	MachineWaited time.Duration

	dir      string
	released bool
	// seenMu serializes seen publishing with Release: a publish
	// holds it while it writes the holder record, and Release
	// holds it while it marks the hold released, so no write
	// lands after Release and Release waits for a write in
	// progress and for nothing else.
	seenMu sync.Mutex
}

// Holder describes one slot in a Snapshot or Position.
type Holder struct {
	Slot    int
	Ticket  Ticket // from the holder record; zero when missing or unreadable
	Since   time.Time
	MaxHold time.Duration // 0 = none or unreadable record
	Held    bool          // the slot lock is held right now (probe)
	// SeenPeakBytes, SeenCores and SeenAt are what the running
	// job published about itself (see seen.go): the highest
	// memory and cores seen so far, and when. A nil pointer or
	// a zero SeenAt means nothing was published for it.
	SeenPeakBytes *int64
	SeenCores     *float64
	SeenAt        time.Time
}

// Position is a waiter's current place in the queue.
type Position struct {
	Rank    int // 0-based among live waiters in effective order
	Waiting int
	Holders []Holder
	Machine MachineState
	// BlockedBy lists, in waiting-for form, what holds this waiter
	// back (locks, repository, worktree, alone, earlier jobs, slots).
	// Empty when the waiter could start now.
	BlockedBy []string
}

// Snapshot is a point-in-time view of holders and waiters.
type Snapshot struct {
	Holders []Holder
	Waiting []Ticket // effective order
}

type ticketJSON struct {
	Priority  Priority `json:"priority"`
	ArrivalNS int64    `json:"arrival_ns"`
	PID       int      `json:"pid"`
	Identity  string   `json:"identity"`
	Label     string   `json:"label"`
	Project   string   `json:"project"`
	// Locks, Alone, Parallel, Repo and Worktree are new fields: an
	// older record without them reads with no locks and no known
	// repository, and an older reader ignores them.
	Locks    []string `json:"locks,omitempty"`
	Alone    bool     `json:"alone,omitempty"`
	Parallel bool     `json:"parallel,omitempty"`
	Repo     string   `json:"repo,omitempty"`
	Worktree string   `json:"worktree,omitempty"`
	// MemoryBytes and Cores are new fields: an older record without
	// them reads as undeclared, and an older reader ignores them.
	MemoryBytes int64   `json:"memory_bytes,omitempty"`
	Cores       float64 `json:"cores,omitempty"`
	// WeightMemoryBytes and WeightCores are new fields: an older
	// record without them reads with no weight (the default), and
	// an older reader ignores them.
	WeightMemoryBytes int64   `json:"weight_memory_bytes,omitempty"`
	WeightCores       float64 `json:"weight_cores,omitempty"`
	// WeightMemoryGuess and WeightCoresGuess are new fields: an
	// older record without them reads as not a guess, and an
	// older reader ignores them.
	WeightMemoryGuess bool `json:"weight_memory_guess,omitempty"`
	WeightCoresGuess  bool `json:"weight_cores_guess,omitempty"`
	// Short and UsualWallMs are new fields, decoded tolerantly:
	// a `short` that is not the JSON boolean true counts as false
	// and a `usual_wall_ms` that is not a whole number in range
	// counts as absent, so a foreign record still reads. An older
	// record without them reads as not short with no usual time.
	Short       json.RawMessage `json:"short,omitempty"`
	UsualWallMs json.RawMessage `json:"usual_wall_ms,omitempty"`
	// Task and Test are new fields, decoded tolerantly like Short and
	// UsualWallMs: a `task` that is not a whole number above zero and
	// a `test` that is not the JSON boolean true count as absent, so
	// a foreign record still reads. An older record without them
	// reads with no task and not a test.
	Task json.RawMessage `json:"task,omitempty"`
	Test json.RawMessage `json:"test,omitempty"`
}

type holderJSON struct {
	ticketJSON
	SinceNS        int64  `json:"since_ns"`
	SinceRFC       string `json:"since,omitempty"`
	MaxHoldSeconds int64  `json:"max_hold_seconds"`
	// SeenPeakBytes, SeenCores and SeenAtNS are new fields, the
	// running job's published usage (see seen.go). They are raw
	// so a foreign value reads as absent instead of breaking
	// the whole record, and an older reader ignores them.
	SeenPeakBytes json.RawMessage `json:"seen_peak_bytes,omitempty"`
	SeenCores     json.RawMessage `json:"seen_cores,omitempty"`
	SeenAtNS      json.RawMessage `json:"seen_at_ns,omitempty"`
}

func (t ticketJSON) toTicket(name, dir string) Ticket {
	return Ticket{
		Name:              name,
		Priority:          t.Priority,
		Arrival:           time.Unix(0, t.ArrivalNS).UTC(),
		PID:               t.PID,
		Identity:          t.Identity,
		Label:             t.Label,
		Project:           t.Project,
		Locks:             sanitizeLocks(t.Locks),
		Alone:             t.Alone,
		Parallel:          t.Parallel,
		Repo:              t.Repo,
		Worktree:          t.Worktree,
		MemoryBytes:       t.MemoryBytes,
		Cores:             t.Cores,
		WeightMemoryBytes: t.WeightMemoryBytes,
		WeightCores:       t.WeightCores,
		WeightMemoryGuess: t.WeightMemoryGuess,
		WeightCoresGuess:  t.WeightCoresGuess,
		Short:             parseShortRaw(t.Short),
		UsualWallMs:       parseUsualRaw(t.UsualWallMs),
		Task:              parseTaskRaw(t.Task),
		Test:              parseTestRaw(t.Test),
		dir:               dir,
	}
}

func shortRaw(b bool) json.RawMessage {
	if b {
		return json.RawMessage("true")
	}
	return nil
}

func usualRaw(v int64) json.RawMessage {
	if v <= 0 {
		return nil
	}
	return json.RawMessage(strconv.FormatInt(v, 10))
}

func taskRaw(v int64) json.RawMessage {
	if v <= 0 {
		return nil
	}
	return json.RawMessage(strconv.FormatInt(v, 10))
}

func testRaw(b bool) json.RawMessage {
	if b {
		return json.RawMessage("true")
	}
	return nil
}

// parseTaskRaw reads a whole number above zero as a task; anything
// else (missing, negative, not a number, not whole) counts as absent.
func parseTaskRaw(raw json.RawMessage) int64 {
	if len(raw) == 0 {
		return 0
	}
	v, err := strconv.ParseInt(string(raw), 10, 64)
	if err != nil || v <= 0 {
		return 0
	}
	return v
}

// parseTestRaw reads only the JSON boolean true as a test mark: any
// other value counts as not a test.
func parseTestRaw(raw json.RawMessage) bool {
	return string(raw) == "true"
}

// parseShortRaw reads only the JSON boolean true as short: any
// other value (a string, a number, null) counts as not short.
func parseShortRaw(raw json.RawMessage) bool {
	return string(raw) == "true"
}

// parseUsualRaw reads a whole number in the record sanity range
// as a usual time; anything else (missing, negative, out of
// range, not a number) counts as absent.
func parseUsualRaw(raw json.RawMessage) int64 {
	if len(raw) == 0 {
		return 0
	}
	v, err := strconv.ParseInt(string(raw), 10, 64)
	if err != nil || v < 0 || v > maxSanityMs {
		return 0
	}
	return v
}

// sanitizeLocks re-checks lock names decoded from a record: an
// invalid name (control characters, wrong shape) is left out and
// the rest of the record goes on counting.
func sanitizeLocks(locks []string) []string {
	var out []string
	for _, name := range locks {
		if ValidateLock(name) {
			out = append(out, name)
		}
	}
	return out
}

func ticketFromTicket(t Ticket) ticketJSON {
	return ticketJSON{
		Priority:          t.Priority,
		ArrivalNS:         t.Arrival.UnixNano(),
		PID:               t.PID,
		Identity:          t.Identity,
		Label:             t.Label,
		Project:           t.Project,
		Locks:             append([]string(nil), t.Locks...),
		Alone:             t.Alone,
		Parallel:          t.Parallel,
		Repo:              t.Repo,
		Worktree:          t.Worktree,
		MemoryBytes:       t.MemoryBytes,
		Cores:             t.Cores,
		WeightMemoryBytes: t.WeightMemoryBytes,
		WeightCores:       t.WeightCores,
		WeightMemoryGuess: t.WeightMemoryGuess,
		WeightCoresGuess:  t.WeightCoresGuess,
		Short:             shortRaw(t.Short),
		UsualWallMs:       usualRaw(t.UsualWallMs),
		Task:              taskRaw(t.Task),
		Test:              testRaw(t.Test),
	}
}

func ticketName(p Priority, arrival time.Time, pid int) string {
	return fmt.Sprintf("%d-%019d-%d.json", int(p), arrival.UnixNano(), pid)
}

func effectivePriority(t Ticket, now time.Time, aging time.Duration) Priority {
	if aging > 0 && t.Priority == PriorityNormal && now.Sub(t.Arrival) > aging {
		return PriorityE2E
	}
	return t.Priority
}

// agedForShort reports whether t has waited the pressure maximum
// since its arrival. A zero maximum ages every job at once, like
// the fit bypass.
func agedForShort(t Ticket, now time.Time, pressureWait time.Duration) bool {
	if pressureWait <= 0 {
		return true
	}
	return !now.Before(t.Arrival.Add(pressureWait))
}

// Order returns a sorted copy of ts by effective priority (with aging),
// then, inside one effective priority, the jobs that are short or
// have waited pressureWait first (by arrival among them), then the
// others by arrival, then PID, then name. The input is not modified.
func Order(ts []Ticket, now time.Time, aging, pressureWait time.Duration) []Ticket {
	out := make([]Ticket, len(ts))
	copy(out, ts)
	sort.SliceStable(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if ea, eb := effectivePriority(a, now, aging), effectivePriority(b, now, aging); ea != eb {
			return ea < eb
		}
		pa, pb := a.Short || agedForShort(a, now, pressureWait), b.Short || agedForShort(b, now, pressureWait)
		if pa != pb {
			return pa
		}
		if !a.Arrival.Equal(b.Arrival) {
			return a.Arrival.Before(b.Arrival)
		}
		if a.PID != b.PID {
			return a.PID < b.PID
		}
		return a.Name < b.Name
	})
	return out
}

type resolvedOptions struct {
	dir              string
	slots            int
	aging            time.Duration
	maxHold          time.Duration
	env              platform.Env
	now              func() time.Time
	liveness         func(pid int) (string, platform.ProcLiveness)
	maxLoadPerCore   float64
	minMemoryPercent int
	pressureWait     time.Duration
	reservePercent   int
	startGap         time.Duration
	machineReader    func() hostpressure.Machine
	procReader       procReader
}

func (o Options) resolve() (resolvedOptions, error) {
	dir := o.Dir
	if dir == "" {
		d, err := DefaultDir(o.Env)
		if err != nil {
			return resolvedOptions{}, err
		}
		dir = d
	}
	slots := o.Slots
	if slots < 0 {
		slots = 0
	}
	now := o.Now
	if now == nil {
		now = time.Now
	}
	live := o.Liveness
	if live == nil {
		env := o.Env
		live = func(pid int) (string, platform.ProcLiveness) {
			id, _, liveness := platform.ProcStartIdentity(pid, env)
			return id, liveness
		}
	}
	reserve := o.ReservePercent
	if reserve < 0 {
		reserve = 0
	}
	if reserve > 90 {
		reserve = 90
	}
	proc := o.ProcReader
	if proc == nil {
		proc = defaultProcReader()
	}
	return resolvedOptions{
		dir:              dir,
		slots:            slots,
		aging:            o.Aging,
		maxHold:          o.MaxHold,
		env:              o.Env,
		now:              now,
		liveness:         live,
		maxLoadPerCore:   o.MaxLoadPerCore,
		minMemoryPercent: o.MinMemoryPercent,
		pressureWait:     o.PressureWait,
		reservePercent:   reserve,
		startGap:         o.StartGap,
		machineReader:    o.MachineReader,
		procReader:       proc,
	}, nil
}

// isLive reports whether a waiter's ticket survives a liveness scan:
// ProcGone or a running pid with a different recorded identity drop the
// ticket; ProcUnknown keeps it. The current process's own tickets go
// through the same comparison, so a stale ticket left by a dead process
// whose pid was reused by this process is dropped like any other: the
// liveness read of the own pid can only be running, never gone.
func (r resolvedOptions) isLive(t Ticket) bool {
	identity, live := r.liveness(t.PID)
	switch live {
	case platform.ProcGone:
		return false
	case platform.ProcRunning:
		return t.Identity == "" || identity == t.Identity
	default: // ProcUnknown and anything else: keep.
		return true
	}
}
