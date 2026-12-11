//go:build !windows

package queue

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/platform"
)

// DefaultDir resolves $XDG_STATE_HOME/soho/queue when XDG_STATE_HOME is set
// and absolute (a relative value is ignored, per the XDG spec), else
// $HOME/.local/state/soho/queue. It reads only from env and errors when
// neither gives an absolute path.
func DefaultDir(env platform.Env) (string, error) {
	if xdg := env.Get("XDG_STATE_HOME"); xdg != "" && filepath.IsAbs(xdg) {
		return filepath.Join(xdg, "soho", "queue"), nil
	}
	if home := env.Get("HOME"); home != "" && filepath.IsAbs(home) {
		return filepath.Join(home, ".local", "state", "soho", "queue"), nil
	}
	return "", fmt.Errorf("queue: cannot resolve the queue directory: set an absolute XDG_STATE_HOME or HOME")
}

// EnsureDir creates dir, dir/waiting and dir/slots at 0700. Every existing
// level from dir down must be a real directory (not a symlink) owned by the
// current user; group or other bits on an existing level are narrowed to
// 0700. Parents above dir are created with MkdirAll(…, 0700) and not
// otherwise checked.
func EnsureDir(dir string) error {
	if dir == "" {
		return fmt.Errorf("queue: empty queue directory")
	}
	if err := os.MkdirAll(filepath.Dir(dir), 0o700); err != nil {
		return err
	}
	for _, level := range []string{dir, filepath.Join(dir, "waiting"), filepath.Join(dir, "slots")} {
		if err := ensurePrivateLevel(level); err != nil {
			return err
		}
	}
	return nil
}

func ensurePrivateLevel(path string) error {
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		if mkErr := os.Mkdir(path, 0o700); mkErr != nil && !errors.Is(mkErr, os.ErrExist) {
			return mkErr
		}
		info, err = os.Lstat(path)
	}
	if err != nil {
		return err
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("queue: %s: refusing symbolic link", path)
	}
	if !info.IsDir() {
		return fmt.Errorf("queue: %s: not a directory", path)
	}
	if uid, ok := core.ScratchOwnerOf(info); !ok || uid != os.Getuid() {
		return fmt.Errorf("queue: %s: belongs to another user", path)
	}
	if info.Mode().Perm()&0o077 != 0 {
		if err := os.Chmod(path, 0o700); err != nil {
			return err
		}
	}
	return nil
}

func (r resolvedOptions) ensure() error {
	return EnsureDir(r.dir)
}

func waitingDir(dir string) string { return filepath.Join(dir, "waiting") }
func slotsDir(dir string) string   { return filepath.Join(dir, "slots") }
func slotLockPath(dir string, n int) string {
	return filepath.Join(slotsDir(dir), strconv.Itoa(n)+".lock")
}
func slotRecordPath(dir string, n int) string {
	return filepath.Join(slotsDir(dir), strconv.Itoa(n)+".json")
}
func scanLockPath(dir string) string { return filepath.Join(dir, "scan.lock") }

// writeJSONAtomic writes data to a fresh O_EXCL temp file (0600) in path's
// directory and renames it over path, so a scanner never reads a partial
// file and a link at path is replaced, never followed.
func writeJSONAtomic(path string, data []byte) error {
	f, err := os.CreateTemp(filepath.Dir(path), ".tmp-*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	fail := func(err error) error {
		_ = f.Close()
		_ = os.Remove(tmp)
		return err
	}
	if _, err := f.Write(data); err != nil {
		return fail(err)
	}
	if err := f.Chmod(0o600); err != nil {
		return fail(err)
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}

// Enqueue writes a waiting ticket for the current process and returns it.
func Enqueue(o Options, p Priority, label, project string) (*Ticket, error) {
	if p < PriorityRelease || p > PriorityNormal {
		return nil, fmt.Errorf("queue: invalid priority %d: must be one of release, e2e, normal", int(p))
	}
	r, err := o.resolve()
	if err != nil {
		return nil, err
	}
	if err := r.ensure(); err != nil {
		return nil, err
	}
	pid := os.Getpid()
	identity, _ := r.liveness(pid)
	arrival := r.now().UTC()
	for {
		name := ticketName(p, arrival, pid)
		final := filepath.Join(waitingDir(r.dir), name)
		if _, err := os.Lstat(final); errors.Is(err, os.ErrNotExist) {
			t := Ticket{
				Name:     name,
				Priority: p,
				Arrival:  arrival,
				PID:      pid,
				Identity: identity,
				Label:    label,
				Project:  project,
				dir:      r.dir,
			}
			data, err := json.Marshal(ticketFromTicket(t))
			if err != nil {
				return nil, err
			}
			if err := writeJSONAtomic(final, data); err != nil {
				return nil, err
			}
			return &t, nil
		} else if err != nil {
			return nil, err
		}
		// Same pid and arrival namespace already taken: nudge by 1ns.
		arrival = arrival.Add(time.Nanosecond)
	}
}

func (t *Ticket) filePath() string {
	if t == nil {
		return ""
	}
	dir := t.dir
	if dir == "" {
		if d, err := DefaultDir(platform.EnvFromOS()); err == nil {
			dir = d
		}
	}
	name := t.Name
	if name == "" {
		name = ticketName(t.Priority, t.Arrival, t.PID)
	} else {
		name = filepath.Base(name)
	}
	return filepath.Join(waitingDir(dir), name)
}

// Remove deletes the ticket file. It is idempotent.
func (t *Ticket) Remove() error {
	if t == nil {
		return nil
	}
	path := t.filePath()
	if path == "" {
		return nil
	}
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

// Release removes the holder record, then closes the locked file. It never
// unlinks the lock file, so every contender keeps sharing one inode.
func (h *Hold) Release() error {
	if h == nil || h.released {
		return nil
	}
	h.released = true
	dir := h.dir
	if dir == "" && h.File != nil {
		// File path is <dir>/slots/<n>.lock.
		dir = filepath.Dir(filepath.Dir(filepath.Clean(h.File.Name())))
	}
	var firstErr error
	if dir != "" {
		if err := os.Remove(slotRecordPath(dir, h.Slot)); err != nil && !errors.Is(err, os.ErrNotExist) {
			firstErr = err
		}
	}
	if h.File != nil {
		if err := h.File.Close(); err != nil && firstErr == nil {
			firstErr = err
		}
		h.File = nil
	}
	return firstErr
}

func parseTicketName(name string) (Priority, int64, int, bool) {
	rest, ok := strings.CutSuffix(name, ".json")
	if !ok {
		return 0, 0, 0, false
	}
	parts := strings.Split(rest, "-")
	if len(parts) != 3 {
		return 0, 0, 0, false
	}
	if len(parts[0]) != 1 || len(parts[1]) != 19 {
		return 0, 0, 0, false
	}
	prio, err := strconv.Atoi(parts[0])
	if err != nil || prio < 0 || prio > 2 {
		return 0, 0, 0, false
	}
	for _, c := range parts[1] {
		if c < '0' || c > '9' {
			return 0, 0, 0, false
		}
	}
	ns, err := strconv.ParseInt(parts[1], 10, 64)
	if err != nil {
		return 0, 0, 0, false
	}
	pid, err := strconv.Atoi(parts[2])
	if err != nil || pid <= 0 {
		return 0, 0, 0, false
	}
	return Priority(prio), ns, pid, true
}

// scanWaiting reads matching ticket files in waiting/, ignoring foreign,
// malformed, symlinked or mismatched names without failing. When dropDead
// is set, tickets failing liveness are removed and excluded.
func (r resolvedOptions) scanWaiting(dropDead bool) ([]Ticket, error) {
	entries, err := os.ReadDir(waitingDir(r.dir))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	var out []Ticket
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		prio, ns, pid, ok := parseTicketName(e.Name())
		if !ok {
			continue
		}
		path := filepath.Join(waitingDir(r.dir), e.Name())
		info, err := os.Lstat(path)
		if err != nil || !info.Mode().IsRegular() {
			continue
		}
		data, err := readRegularFile(path, info)
		if err != nil {
			continue
		}
		var rec ticketJSON
		if err := json.Unmarshal(data, &rec); err != nil {
			continue
		}
		if rec.Priority != prio || rec.ArrivalNS != ns || rec.PID != pid {
			continue
		}
		t := rec.toTicket(e.Name(), r.dir)
		if dropDead && !r.isLive(t) {
			_ = os.Remove(path)
			continue
		}
		out = append(out, t)
	}
	return out, nil
}

func readRegularFile(path string, info os.FileInfo) ([]byte, error) {
	if info.Size() > 1<<20 {
		return nil, fmt.Errorf("file too large")
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	opened, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !os.SameFile(info, opened) {
		return nil, fmt.Errorf("file changed")
	}
	return io.ReadAll(io.LimitReader(f, 1<<20+1))
}

func openSlotFile(path string) (*os.File, error) {
	fd, err := syscall.Open(path, syscall.O_RDWR|syscall.O_CREAT|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0o600)
	if err != nil {
		return nil, err
	}
	f := os.NewFile(uintptr(fd), path)
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() {
		_ = f.Close()
		if err == nil {
			err = fmt.Errorf("queue: %s is not a regular file", path)
		}
		return nil, err
	}
	if info.Mode().Perm()&0o077 != 0 {
		_ = f.Chmod(0o600)
	}
	return f, nil
}

// tryFlock attempts a non-blocking exclusive flock. busy reports contention.
func tryFlock(f *os.File) (busy bool, err error) {
	err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
	if errors.Is(err, syscall.EWOULDBLOCK) {
		return true, nil
	}
	return false, err
}

// trySlotLock opens slot n and tries to lock it. A foreign or contended
// slot counts as busy, never as a failure.
func trySlotLock(dir string, n int) (*os.File, bool) {
	path := slotLockPath(dir, n)
	f, err := openSlotFile(path)
	if err != nil {
		return nil, false
	}
	busy, err := tryFlock(f)
	if err != nil || busy {
		_ = f.Close()
		return nil, false
	}
	info, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return nil, false
	}
	current, err := os.Stat(path)
	if err != nil || !os.SameFile(info, current) {
		_ = f.Close()
		return nil, false
	}
	return f, true
}

func writeHolderRecord(dir string, slot int, t Ticket, since time.Time) error {
	rec := holderJSON{
		ticketJSON: ticketFromTicket(t),
		SinceNS:    since.UTC().UnixNano(),
		SinceRFC:   since.UTC().Format(time.RFC3339Nano),
	}
	data, err := json.Marshal(rec)
	if err != nil {
		return err
	}
	return writeJSONAtomic(slotRecordPath(dir, slot), data)
}

func readHolderRecord(dir string, slot int) (Ticket, time.Time) {
	path := slotRecordPath(dir, slot)
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() {
		return Ticket{}, time.Time{}
	}
	data, err := readRegularFile(path, info)
	if err != nil {
		return Ticket{}, time.Time{}
	}
	var rec holderJSON
	if err := json.Unmarshal(data, &rec); err != nil {
		return Ticket{}, time.Time{}
	}
	name := ticketName(rec.Priority, time.Unix(0, rec.ArrivalNS).UTC(), rec.PID)
	t := rec.ticketJSON.toTicket(name, dir)
	var since time.Time
	if rec.SinceNS != 0 {
		since = time.Unix(0, rec.SinceNS).UTC()
	} else if rec.SinceRFC != "" {
		since, _ = time.Parse(time.RFC3339Nano, rec.SinceRFC)
		since = since.UTC()
	}
	return t, since
}

func matchTicket(w Ticket, t *Ticket) bool {
	if t == nil {
		return false
	}
	if t.Name != "" {
		return filepath.Base(t.Name) == w.Name
	}
	return w.Name == ticketName(t.Priority, t.Arrival, t.PID)
}

// TryAcquire tries to take a slot for t under the scan lock. On a busy scan
// lock it returns (nil, false, nil).
func TryAcquire(o Options, t *Ticket) (*Hold, bool, error) {
	if t == nil {
		return nil, false, fmt.Errorf("queue: nil ticket")
	}
	r, err := o.resolve()
	if err != nil {
		return nil, false, err
	}
	if err := r.ensure(); err != nil {
		return nil, false, err
	}
	unlock, err := core.TryLockPath(scanLockPath(r.dir))
	if err != nil {
		if errors.Is(err, core.ErrWorkerLifecycleBusy) {
			return nil, false, nil
		}
		return nil, false, err
	}
	defer unlock()

	waiters, err := r.scanWaiting(true)
	if err != nil {
		return nil, false, err
	}
	ordered := Order(waiters, r.now(), r.aging)
	rank := -1
	var mine Ticket
	for i, w := range ordered {
		if matchTicket(w, t) {
			rank = i
			mine = w
			break
		}
	}
	if rank < 0 {
		return nil, false, fmt.Errorf("queue: ticket %s is not waiting", t.Name)
	}
	if rank >= r.slots {
		return nil, false, nil
	}
	for n := 0; n < r.slots; n++ {
		f, ok := trySlotLock(r.dir, n)
		if !ok {
			continue
		}
		since := r.now().UTC()
		if err := writeHolderRecord(r.dir, n, mine, since); err != nil {
			_ = f.Close()
			continue
		}
		// The ticket is consumed by the acquisition.
		_ = os.Remove(filepath.Join(waitingDir(r.dir), mine.Name))
		// Keep the caller's ticket pointing at the (now removed) file.
		*t = mine
		return &Hold{File: f, Slot: n, Ticket: mine, Since: since, dir: r.dir}, true, nil
	}
	return nil, false, nil
}

// Acquire polls TryAcquire every poll until it gets a hold, calling onWait
// after each unsuccessful round. When ctx ends first it removes the ticket
// and returns ctx.Err(); a hold won in that round still returns.
func Acquire(ctx context.Context, o Options, t *Ticket, poll time.Duration, onWait func(Position)) (*Hold, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if poll <= 0 {
		poll = 100 * time.Millisecond
	}
	for {
		hold, ok, err := TryAcquire(o, t)
		if err != nil {
			return nil, err
		}
		if ok {
			return hold, nil
		}
		if onWait != nil {
			if pos, err := currentPosition(o, t); err == nil {
				onWait(pos)
			}
		}
		timer := time.NewTimer(poll)
		select {
		case <-ctx.Done():
			timer.Stop()
			if t != nil {
				_ = t.Remove()
			}
			return nil, ctx.Err()
		case <-timer.C:
		}
	}
}

func currentPosition(o Options, t *Ticket) (Position, error) {
	snap, err := Read(o)
	if err != nil {
		return Position{}, err
	}
	r, err := o.resolve()
	if err != nil {
		return Position{}, err
	}
	ordered := Order(snap.Waiting, r.now(), r.aging)
	rank := len(ordered)
	if t != nil {
		for i, w := range ordered {
			if matchTicket(w, t) {
				rank = i
				break
			}
		}
	}
	return Position{Rank: rank, Waiting: len(ordered), Holders: snap.Holders}, nil
}

// Read snapshots holders and waiters under the scan lock, dropping dead
// tickets and probing each slot lock with a fresh descriptor.
func Read(o Options) (Snapshot, error) {
	r, err := o.resolve()
	if err != nil {
		return Snapshot{}, err
	}
	if err := r.ensure(); err != nil {
		return Snapshot{}, err
	}
	unlock, err := core.LockPath(scanLockPath(r.dir))
	if err != nil {
		return Snapshot{}, err
	}
	defer unlock()

	waiters, err := r.scanWaiting(true)
	if err != nil {
		return Snapshot{}, err
	}
	ordered := Order(waiters, r.now(), r.aging)

	holders := make([]Holder, 0, r.slots)
	for n := 0; n < r.slots; n++ {
		ticket, since := readHolderRecord(r.dir, n)
		held := probeSlotHeld(r.dir, n)
		holders = append(holders, Holder{Slot: n, Ticket: ticket, Since: since, Held: held})
	}
	return Snapshot{Holders: holders, Waiting: ordered}, nil
}

func probeSlotHeld(dir string, n int) bool {
	path := slotLockPath(dir, n)
	f, err := openSlotFile(path)
	if err != nil {
		return false
	}
	defer f.Close()
	busy, err := tryFlock(f)
	if err != nil {
		return false
	}
	if !busy {
		_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
		return false
	}
	return true
}
