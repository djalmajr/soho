//go:build !windows

package queue

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"os"
	"path/filepath"
	"sort"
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

// writeTempJSON writes data to a fresh O_EXCL temp file (0600) named
// .tmp-* in dir and returns its path; the caller publishes or removes it.
func writeTempJSON(dir string, data []byte) (string, error) {
	f, err := os.CreateTemp(dir, ".tmp-*")
	if err != nil {
		return "", err
	}
	tmp := f.Name()
	fail := func(err error) error {
		_ = f.Close()
		_ = os.Remove(tmp)
		return err
	}
	if _, err := f.Write(data); err != nil {
		return "", fail(err)
	}
	if err := f.Chmod(0o600); err != nil {
		return "", fail(err)
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(tmp)
		return "", err
	}
	return tmp, nil
}

// writeJSONAtomic writes data to a fresh O_EXCL temp file (0600) in path's
// directory and renames it over path, so a scanner never reads a partial
// file and a link at path is replaced, never followed. Holder records use
// it: one writer per slot, under the scan lock.
func writeJSONAtomic(path string, data []byte) error {
	tmp, err := writeTempJSON(filepath.Dir(path), data)
	if err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}

// cleanupStaleTemps removes .tmp-* files in dir whose modification time is
// older than 5 minutes relative to now. Called under the scan lock by
// TryAcquire and Read; a live writer's temp file is seconds old at most,
// so only crash orphans are collected. Foreign files are left alone.
func cleanupStaleTemps(dir string, now time.Time) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	cutoff := now.Add(-5 * time.Minute)
	for _, e := range entries {
		if e.IsDir() || !strings.HasPrefix(e.Name(), ".tmp-") {
			continue
		}
		info, err := e.Info()
		if err != nil {
			continue
		}
		if info.ModTime().Before(cutoff) {
			_ = os.Remove(filepath.Join(dir, e.Name()))
		}
	}
}

func (r resolvedOptions) cleanupStaleTemps() {
	now := r.now()
	cleanupStaleTemps(waitingDir(r.dir), now)
	cleanupStaleTemps(slotsDir(r.dir), now)
}

// Enqueue writes a waiting ticket for the current process and returns it.
// It enqueues with no locks, no alone or parallel choice and no known
// repository or worktree.
func Enqueue(o Options, p Priority, label, project string) (*Ticket, error) {
	return EnqueueWith(o, p, label, project, EnqueueSpec{})
}

// EnqueueWith writes a waiting ticket carrying the conflict identity
// in spec (locks are validated and deduplicated).
func EnqueueWith(o Options, p Priority, label, project string, spec EnqueueSpec) (*Ticket, error) {
	if p < PriorityRelease || p > PriorityNormal {
		return nil, fmt.Errorf("queue: invalid priority %d: must be one of release, e2e, normal", int(p))
	}
	locks, problem := NormalizeLocks(spec.Locks)
	if problem != "" {
		return nil, fmt.Errorf("queue: %s", problem)
	}
	spec.Locks = locks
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
	// Publish without clobbering: write a temp file, then os.Link it onto
	// the final name; Link fails with EEXIST instead of overwriting, so
	// concurrent enqueues at the same arrival (same pid, same ns) bump the
	// arrival by 1ns and retry rather than losing a ticket. The temp file
	// is always removed.
	for attempt := 0; attempt < 10000; attempt++ {
		name := ticketName(p, arrival, pid)
		final := filepath.Join(waitingDir(r.dir), name)
		t := Ticket{
			Name:              name,
			Priority:          p,
			Arrival:           arrival,
			PID:               pid,
			Identity:          identity,
			Label:             label,
			Project:           project,
			Locks:             append([]string(nil), spec.Locks...),
			Alone:             spec.Alone,
			Parallel:          spec.Parallel,
			Repo:              spec.Repo,
			Worktree:          spec.Worktree,
			MemoryBytes:       spec.MemoryBytes,
			Cores:             spec.Cores,
			WeightMemoryBytes: spec.WeightMemoryBytes,
			WeightCores:       spec.WeightCores,
			WeightMemoryGuess: spec.WeightMemoryGuess,
			WeightCoresGuess:  spec.WeightCoresGuess,
			Short:             spec.Short,
			UsualWallMs:       spec.UsualWallMs,
			dir:               r.dir,
		}
		data, err := json.Marshal(ticketFromTicket(t))
		if err != nil {
			return nil, err
		}
		tmp, err := writeTempJSON(waitingDir(r.dir), data)
		if err != nil {
			return nil, err
		}
		linkErr := ticketLink(tmp, final)
		_ = os.Remove(tmp)
		if linkErr == nil {
			return &t, nil
		}
		if isLinkFallbackError(linkErr) {
			// Filesystems that refuse hard links (some network or
			// case-insensitive mounts): publish exclusively instead.
			// A scanner already skips a ticket whose JSON is not yet
			// complete, so the direct write cannot surface a torn
			// ticket as a valid one.
			if fbErr := writeTicketExclusive(final, data); fbErr == nil {
				return &t, nil
			} else if errors.Is(fbErr, os.ErrExist) {
				arrival = arrival.Add(time.Nanosecond)
				continue
			} else {
				return nil, fbErr
			}
		}
		if !errors.Is(linkErr, os.ErrExist) {
			return nil, linkErr
		}
		arrival = arrival.Add(time.Nanosecond)
	}
	return nil, fmt.Errorf("queue: could not publish ticket for pid %d after 10000 attempts", pid)
}

// ticketLink publishes a temp ticket file onto its final name. It is a
// test seam (tests restore it with t.Cleanup); production is os.Link.
var ticketLink = os.Link

// isLinkFallbackError reports whether publishing by hard link is refused
// by the filesystem itself, so Enqueue falls back to an exclusive create.
func isLinkFallbackError(err error) bool {
	for _, errno := range []syscall.Errno{syscall.EPERM, syscall.ENOTSUP, syscall.EOPNOTSUPP, syscall.EXDEV} {
		if errors.Is(err, errno) {
			return true
		}
	}
	return false
}

// writeTicketExclusive publishes data at final with O_EXCL, never
// clobbering an existing ticket.
func writeTicketExclusive(final string, data []byte) error {
	f, err := os.OpenFile(final, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		_ = os.Remove(final)
		return err
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(final)
		return err
	}
	return nil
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
// unlinks the lock file, so every contender keeps sharing one inode. It
// takes the hold's seen mutex first: a seen publish in progress holds
// it, so Release waits for that write and for nothing else, and then
// marks the hold released under the same mutex, so no publish can
// land after this point.
func (h *Hold) Release() error {
	if h == nil {
		return nil
	}
	h.seenMu.Lock()
	if h.released {
		h.seenMu.Unlock()
		return nil
	}
	h.released = true
	h.seenMu.Unlock()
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

// slotNumbers lists the slot numbers that have a `<n>.lock` file in
// slotsDir, in ascending order. It is the filesystem-driven bound
// for retired slots: a slot whose number is at or above the
// configured queue_slots still counts while its lock is held.
func slotNumbers(dir string) []int {
	entries, err := os.ReadDir(slotsDir(dir))
	if err != nil {
		return nil
	}
	var out []int
	seen := map[int]bool{}
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		name := e.Name()
		if !strings.HasSuffix(name, ".lock") {
			continue
		}
		n, err := strconv.Atoi(strings.TrimSuffix(name, ".lock"))
		if err != nil || n < 0 || seen[n] {
			continue
		}
		seen[n] = true
		out = append(out, n)
	}
	sort.Ints(out)
	return out
}

// lockNumbers lists the numbers of every `<n>.lock` entry in
// slotsDir, in ascending order, whatever the entry's type: a
// folder or a link with the name of a slot is still a busy slot
// for the no-limit scan. It is the bound of that scan: the lowest
// number without an entry is free by construction.
func lockNumbers(dir string) []int {
	entries, err := os.ReadDir(slotsDir(dir))
	if err != nil {
		return nil
	}
	var out []int
	seen := map[int]bool{}
	for _, e := range entries {
		name := e.Name()
		if !strings.HasSuffix(name, ".lock") {
			continue
		}
		n, err := strconv.Atoi(strings.TrimSuffix(name, ".lock"))
		if err != nil || n < 0 || seen[n] {
			continue
		}
		seen[n] = true
		out = append(out, n)
	}
	sort.Ints(out)
	return out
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

// errFileChanged: the path names another file than the one of the stat.
var errFileChanged = errors.New("file changed")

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
		return nil, errFileChanged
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

// tryFlock attempts a non-blocking exclusive flock. busy reports only
// contention (EWOULDBLOCK/EAGAIN); any other flock error is a failure.
func tryFlock(f *os.File) (busy bool, err error) {
	err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
	if errors.Is(err, syscall.EWOULDBLOCK) || errors.Is(err, syscall.EAGAIN) {
		return true, nil
	}
	return false, err
}

// lockedFDMatchesPath reports whether f and the file currently named by
// path are the same file. A stat failure on the path side (the name was
// unlinked or replaced) is a mismatch, never an error; a failure to stat
// the descriptor itself is an error.
func lockedFDMatchesPath(f *os.File, path string) (bool, error) {
	info, err := f.Stat()
	if err != nil {
		return false, err
	}
	current, err := os.Stat(path)
	if err != nil {
		return false, nil
	}
	return os.SameFile(info, current), nil
}

func isHostileSlotPath(path string) bool {
	info, err := os.Lstat(path)
	if err != nil {
		return false
	}
	return info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular()
}

type freeSlot struct {
	slot int
	file *os.File
}

func closeFreeSlots(free []freeSlot) {
	for _, fs := range free {
		_ = fs.file.Close()
	}
}

// afterSlotLock, when non-nil, is called in trySlotLock right after a
// successful flock and before the post-lock SameFile recheck. It is a
// test seam only (tests restore it with t.Cleanup); nil in production.
var afterSlotLock func(path string)

// trySlotLock opens slot n and tries to lock it. Only contention
// (EWOULDBLOCK/EAGAIN), a failed post-lock SameFile recheck and a hostile
// slot path (symlink, non-regular) count as busy (ok=false, err=nil); any
// other open or flock error is returned as a failure. On success ok=true
// and the caller owns the locked descriptor.
func trySlotLock(dir string, n int) (*os.File, bool, error) {
	path := slotLockPath(dir, n)
	if hostile := isHostileSlotPath(path); hostile {
		return nil, false, nil
	}
	if _, err := os.Lstat(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, false, err
	}
	f, err := openSlotFile(path)
	if err != nil {
		if errors.Is(err, syscall.ELOOP) || isHostileSlotPath(path) {
			return nil, false, nil
		}
		return nil, false, err
	}
	busy, err := tryFlock(f)
	if err != nil {
		_ = f.Close()
		return nil, false, err
	}
	if busy {
		_ = f.Close()
		return nil, false, nil
	}
	if afterSlotLock != nil {
		afterSlotLock(path)
	}
	match, err := lockedFDMatchesPath(f, path)
	if err != nil {
		_ = f.Close()
		return nil, false, err
	}
	if !match {
		_ = f.Close()
		return nil, false, nil
	}
	return f, true, nil
}

func writeHolderRecord(dir string, slot int, t Ticket, since time.Time) error {
	return writeHolderRecordMaxHold(dir, slot, t, since, 0)
}

func writeHolderRecordMaxHold(dir string, slot int, t Ticket, since time.Time, maxHold time.Duration) error {
	data, err := json.Marshal(holderRecordJSON(t, since, maxHold))
	if err != nil {
		return err
	}
	return writeJSONAtomic(slotRecordPath(dir, slot), data)
}

func readHolderRecord(dir string, slot int) (Ticket, time.Time) {
	t, since, _ := readHolderRecordFull(dir, slot)
	return t, since
}

func readHolderRecordFull(dir string, slot int) (Ticket, time.Time, time.Duration) {
	t, since, maxHold, _, _, _ := readHolderRecordFullSeen(dir, slot)
	return t, since, maxHold
}

// holderReadTries bounds the reads of a record that is replaced each
// time between its stat and its open.
const holderReadTries = 5

// afterHolderStat, when non-nil, runs between the stat and the open of
// a holder record. It is a test seam only; nil in production.
var afterHolderStat func(path string)

// readHolderRecordData reads a holder record. A running job replaces
// its record while it holds the slot (publishSeen, outside the scan
// lock), so a record replaced between the stat and the open is read
// again: giving up would show a holder with no locks and no weight, and
// a job with the same lock could start beside it.
func readHolderRecordData(path string) ([]byte, error) {
	var err error
	for try := 0; try < holderReadTries; try++ {
		var info os.FileInfo
		if info, err = os.Lstat(path); err != nil {
			return nil, err
		}
		if !info.Mode().IsRegular() {
			return nil, fmt.Errorf("queue: %s is not a regular file", path)
		}
		if afterHolderStat != nil {
			afterHolderStat(path)
		}
		var data []byte
		if data, err = readRegularFile(path, info); !errors.Is(err, errFileChanged) {
			return data, err
		}
	}
	return nil, err
}

func readHolderRecordFullSeen(dir string, slot int) (Ticket, time.Time, time.Duration, *int64, *float64, time.Time) {
	data, err := readHolderRecordData(slotRecordPath(dir, slot))
	if err != nil {
		return Ticket{}, time.Time{}, 0, nil, nil, time.Time{}
	}
	var rec holderJSON
	if err := json.Unmarshal(data, &rec); err != nil {
		return Ticket{}, time.Time{}, 0, nil, nil, time.Time{}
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
	var maxHold time.Duration
	if rec.MaxHoldSeconds > 0 {
		maxHold = time.Duration(rec.MaxHoldSeconds) * time.Second
	}
	peak, cores, at := parseHolderSeen(rec)
	return t, since, maxHold, peak, cores, at
}

// writeSlotMeta writes the holder record JSON into the slot's lock
// file itself, through the locked descriptor. The lock file is the
// proof of a holder, so the names, alone/parallel choices and
// repository/worktree of a held slot live there too: a supervisor
// that exits normally removes the holder record but a descendant
// still holding the descriptor keeps the slot, and the slot's names
// must stay visible until the last holder dies. Release never clears
// the lock file, and a free slot's stale contents are ignored.
func writeSlotMeta(f *os.File, rec holderJSON) error {
	data, err := json.Marshal(rec)
	if err != nil {
		return err
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return err
	}
	if err := f.Truncate(0); err != nil {
		return err
	}
	_, err = f.Write(data)
	return err
}

func readSlotMeta(dir string, slot int) (Ticket, time.Time, time.Duration, bool) {
	path := slotLockPath(dir, slot)
	info, err := os.Lstat(path)
	if err != nil || info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
		return Ticket{}, time.Time{}, 0, false
	}
	data, err := readRegularFile(path, info)
	if err != nil || len(data) == 0 {
		return Ticket{}, time.Time{}, 0, false
	}
	var rec holderJSON
	if err := json.Unmarshal(data, &rec); err != nil {
		return Ticket{}, time.Time{}, 0, false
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
	var maxHold time.Duration
	if rec.MaxHoldSeconds > 0 {
		maxHold = time.Duration(rec.MaxHoldSeconds) * time.Second
	}
	return t, since, maxHold, true
}

// holderInfo reads a slot's holder record, falling back to the slot
// lock file's own contents only when the slot is held and the record
// is absent (a descendant kept the slot after the supervisor removed
// the record on release). A present but unreadable record keeps the
// historical zero-Ticket view, and a free slot's stale contents are
// never surfaced as a holder identity. The returned Holder carries
// the slot and the held probe, and the seen values when a record
// published them.
func holderInfo(dir string, slot int, held bool) Holder {
	t, since, maxHold, peak, cores, at := readHolderRecordFullSeen(dir, slot)
	h := Holder{Slot: slot, Ticket: t, Since: since, MaxHold: maxHold, Held: held, SeenPeakBytes: peak, SeenCores: cores, SeenAt: at}
	if !t.Arrival.IsZero() {
		// A readable record (even an old one without the new
		// fields) is authoritative.
		return h
	}
	if held {
		if _, err := os.Lstat(slotRecordPath(dir, slot)); errors.Is(err, os.ErrNotExist) {
			if mt, ms, mh, ok := readSlotMeta(dir, slot); ok {
				return Holder{Slot: slot, Ticket: mt, Since: ms, MaxHold: mh, Held: true}
			}
		}
	}
	return h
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
	hold, ok, err, _, _, _, _, _ := tryAcquire(o, t, 0)
	return hold, ok, err
}

// tryAcquire is TryAcquire with the accumulated machine-refused wait
// (machineWaited) so a waiter that has spent its maximum starts anyway.
// It also returns the machine evaluation, whether the machine refused
// the first grantable waiter (only that waiter counts time toward the
// maximum), the rank, whether this ticket was the first grantable
// waiter, and the waiting-for reasons of this ticket when the grant
// decision held it back (nil when the decision was the machine's or
// the scan lock was busy), for Acquire's accumulation and waiting line.
func tryAcquire(o Options, t *Ticket, machineWaited time.Duration) (*Hold, bool, error, MachineState, bool, int, bool, []string) {
	if t == nil {
		return nil, false, fmt.Errorf("queue: nil ticket"), MachineState{Memory: "unknown"}, false, -1, false, nil
	}
	rank := -1
	r, err := o.resolve()
	if err != nil {
		return nil, false, err, MachineState{Memory: "unknown"}, false, rank, false, nil
	}
	if err := r.ensure(); err != nil {
		return nil, false, err, MachineState{Memory: "unknown"}, false, rank, false, nil
	}
	unlock, err := core.TryLockPath(scanLockPath(r.dir))
	if err != nil {
		if errors.Is(err, core.ErrWorkerLifecycleBusy) {
			return nil, false, nil, MachineState{Memory: "unknown"}, false, rank, false, nil
		}
		return nil, false, err, MachineState{Memory: "unknown"}, false, rank, false, nil
	}
	defer unlock()

	r.cleanupStaleTemps()
	waiters, err := r.scanWaiting(true)
	if err != nil {
		return nil, false, err, MachineState{Memory: "unknown"}, false, rank, false, nil
	}
	ordered := Order(waiters, r.now(), r.aging, r.pressureWait)
	var mine Ticket
	for i, w := range ordered {
		if matchTicket(w, t) {
			rank = i
			mine = w
			break
		}
	}
	if rank < 0 {
		return nil, false, fmt.Errorf("queue: ticket %s is not waiting", t.Name), MachineState{Memory: "unknown"}, false, rank, false, nil
	}
	// Try the slot locks non-blocking and keep the descriptors got,
	// so the grant decision (locks, alone, repository, worktree,
	// fit) is atomic under the scan lock; busy slots contribute
	// their holder identity from the record or the lock file.
	// With a limit, the numbers 0 to limit-1 are probed and a held
	// retired slot above the limit still counts as busy. With no
	// limit, every existing slot file is probed and the job takes
	// the lowest free one, opening the first gap when every
	// existing number is busy.
	var free []freeSlot
	var busy []Holder
	if r.slots > 0 {
		for n := 0; n < r.slots; n++ {
			f, ok, err := trySlotLock(r.dir, n)
			if err != nil {
				closeFreeSlots(free)
				return nil, false, err, MachineState{Memory: "unknown"}, false, rank, false, nil
			}
			if ok {
				free = append(free, freeSlot{slot: n, file: f})
			} else {
				busy = append(busy, holderInfo(r.dir, n, true))
			}
		}
		// Retired slots (number at or above the configured count,
		// left by a lowered queue_slots) are never granted, but a
		// held one still counts as busy with all its names.
		for _, n := range slotNumbers(r.dir) {
			if n < r.slots {
				continue
			}
			if probeSlotHeld(r.dir, n) {
				busy = append(busy, holderInfo(r.dir, n, true))
			}
		}
	} else {
		nums := lockNumbers(r.dir)
		seen := map[int]bool{}
		for _, n := range nums {
			if seen[n] {
				continue
			}
			seen[n] = true
			// A folder or a link with the name of a slot is not
			// a running job: it is skipped, never counted as a
			// holder of the default weight. With a limit, the
			// slice-1 rule stays: a hostile path counts as busy.
			if isHostileSlotPath(slotLockPath(r.dir, n)) {
				continue
			}
			f, ok, err := trySlotLock(r.dir, n)
			if err != nil {
				closeFreeSlots(free)
				return nil, false, err, MachineState{Memory: "unknown"}, false, rank, false, nil
			}
			if ok {
				if len(free) == 0 {
					free = append(free, freeSlot{slot: n, file: f})
				} else {
					_ = f.Close()
				}
			} else {
				busy = append(busy, holderInfo(r.dir, n, true))
			}
		}
		if len(free) == 0 {
			n := 0
			for seen[n] {
				n++
			}
			f, ok, err := trySlotLock(r.dir, n)
			if err != nil {
				closeFreeSlots(free)
				return nil, false, err, MachineState{Memory: "unknown"}, false, rank, false, nil
			}
			if ok {
				free = append(free, freeSlot{slot: n, file: f})
			}
		}
	}
	// One machine reading per round, when the machine check is on
	// or a job runs (fit needs the totals): the capacity and the
	// available memory for check 3 come from it too.
	var machine MachineState
	var cap *capacity
	var check3 *check3State
	if r.machineEnabled() || len(busy) > 0 {
		m := r.readMachine()
		if r.machineEnabled() {
			machine = evaluateMachine(m, r.maxLoadPerCore, r.minMemoryPercent, r.pressureWait)
		} else {
			machine = evaluateMachine(m, r.maxLoadPerCore, r.minMemoryPercent, 0)
		}
		c := capacityFromMachine(m, r.reservePercent)
		cap = &c
		if len(busy) > 0 {
			mergeFitUnknown(&machine, !c.MemoryOK || m.MemoryAvailableBytes == nil, !c.CoresOK)
			// Without the total there is no reserve to keep, so the
			// check of the available memory is off too.
			check3 = newCheck3State(busy, m.MemoryAvailableBytes, c, r.now(), r.procReader, r.liveness)
		}
	}
	var fit3 func(w Ticket, committedCores float64) (bool, string)
	if check3 != nil {
		fit3 = check3.fit3
	}
	ctx := grantContext{
		now:          r.now(),
		limit:        r.slots,
		noFreeSlot:   len(free) == 0,
		cap:          cap,
		gap:          r.startGap,
		pressureWait: r.pressureWait,
		fit3:         fit3,
		check3:       check3,
	}
	firstGrantable, reasons := evaluateGrant(ordered, busy, ctx)
	if rank != firstGrantable {
		// Blocked by a holder, an earlier claim, or an earlier
		// grantable waiter: this ticket is not first to start.
		// A held machine is the reason only of the first job that
		// could start; the others get their own reasons, so the
		// machine state reaches them without its hold.
		if machine.Held {
			machine.Held, machine.Kind, machine.Reason = false, "", ""
		}
		closeFreeSlots(free)
		return nil, false, nil, machine, false, rank, false, reasons[rank]
	}
	// The machine check is one more condition of the grant: it runs
	// only for the first grantable waiter, under the same scan
	// lock, before the holder record is written. After the maximum
	// the first in line starts anyway only when no job is running:
	// while one runs, its end is what frees the machine.
	if r.machineEnabled() && machine.Held && (machineWaited < r.pressureWait || len(busy) > 0) {
		closeFreeSlots(free)
		return nil, false, nil, machine, true, rank, true, nil
	}
	if len(free) == 0 {
		// No free slot descriptor: evaluateGrant would have held
		// every waiter back, so this is unreachable; guard anyway.
		closeFreeSlots(free)
		return nil, false, nil, machine, false, rank, false, reasons[rank]
	}
	chosen := free[0]
	since := r.now().UTC()
	rec := holderRecordJSON(mine, since, r.maxHold)
	if err := writeSlotMeta(chosen.file, rec); err != nil {
		closeFreeSlots(free)
		return nil, false, err, machine, false, rank, true, nil
	}
	if err := writeHolderRecordMaxHold(r.dir, chosen.slot, mine, since, r.maxHold); err != nil {
		closeFreeSlots(free)
		return nil, false, err, machine, false, rank, true, nil
	}
	// The ticket is consumed by the acquisition.
	_ = os.Remove(filepath.Join(waitingDir(r.dir), mine.Name))
	// Keep the caller's ticket pointing at the (now removed) file.
	*t = mine
	closeFreeSlots(free[1:])
	hold := &Hold{File: chosen.file, Slot: chosen.slot, Ticket: mine, Since: since, MaxHold: r.maxHold, dir: r.dir}
	if machine.Held {
		// The grant waited out the maximum and starts anyway.
		hold.MachineExceeded = true
		hold.MachineWaited = machineWaited
	}
	return hold, true, nil, machine, false, rank, true, nil
}

func holderRecordJSON(t Ticket, since time.Time, maxHold time.Duration) holderJSON {
	return holderRecordJSONSeen(t, since, maxHold, 0, nil, time.Time{})
}

// holderRecordJSONSeen is holderRecordJSON plus the seen values a
// running job publishes: the peak, the cores when known, and when.
// The seen fields are set only when at is not the zero time.
func holderRecordJSONSeen(t Ticket, since time.Time, maxHold time.Duration, peak int64, cores *float64, at time.Time) holderJSON {
	var maxHoldSeconds int64
	if maxHold > 0 {
		maxHoldSeconds = int64(maxHold / time.Second)
	}
	rec := holderJSON{
		ticketJSON:     ticketFromTicket(t),
		SinceNS:        since.UTC().UnixNano(),
		SinceRFC:       since.UTC().Format(time.RFC3339Nano),
		MaxHoldSeconds: maxHoldSeconds,
	}
	if !at.IsZero() {
		rec.SeenPeakBytes = seenPeakRaw(peak)
		if cores != nil {
			rec.SeenCores = seenCoresRaw(*cores)
		}
		rec.SeenAtNS = seenAtRaw(at)
	}
	return rec
}

// duringPublishSeen, when non-nil, runs inside publishSeen after the
// released check, under the hold's seen mutex. It is a test seam only;
// nil in production.
var duringPublishSeen func()

// publishSeen writes the sampler's snapshot into this hold's slot
// record, atomically like the initial record. Only the owning
// process calls it, only while it holds the slot: the hold's seen
// mutex makes a write and Release exclusive, so a publish after
// Release drops and a Release waits for a publish in progress. A
// write failure changes nothing and prints nothing.
func (h *Hold) publishSeen(peak int64, cores *float64, at time.Time) {
	if h == nil {
		return
	}
	h.seenMu.Lock()
	defer h.seenMu.Unlock()
	if h.released {
		return
	}
	if duringPublishSeen != nil {
		duringPublishSeen()
	}
	dir := h.dir
	if dir == "" && h.File != nil {
		dir = filepath.Dir(filepath.Dir(filepath.Clean(h.File.Name())))
	}
	if dir == "" {
		return
	}
	data, err := json.Marshal(holderRecordJSONSeen(h.Ticket, h.Since, h.MaxHold, peak, cores, at))
	if err != nil {
		return
	}
	_ = writeJSONAtomic(slotRecordPath(dir, h.Slot), data)
}

// machineClock is the clock for machine-wait intervals; tests replace
// it to advance time without waiting in real time.
var machineClock = time.Now

// busyRetryDelay is the wait after a round that found the scan lock
// busy (tryAcquire returned no hold, no error and rank -1). It is
// uniform from 1/20 to 1/5 of the poll, never less than 1 ms, so two
// waiters that wake at the same rhythm do not stay in step. Tests
// replace it and restore it with t.Cleanup.
var busyRetryDelay = func(poll time.Duration) time.Duration {
	if poll <= 0 {
		return time.Millisecond
	}
	lo := poll / 20
	hi := poll / 5
	if lo < time.Millisecond {
		lo = time.Millisecond
	}
	if hi < time.Millisecond {
		hi = time.Millisecond
	}
	if hi <= lo {
		return lo
	}
	return lo + time.Duration(rand.Float64()*float64(hi-lo))
}

// machineWait is the time that a ticket was the head of the line and the
// machine refused it: the only time that counts toward the maximum.
type machineWait struct {
	total time.Duration
	since time.Time // start of the current refused interval; zero for none
}

// observe takes the result of one round. Only the first grantable
// waiter counts machine-refused time; a ticket that is not first
// grantable starts again from zero. A round with no rank (the scan
// lock was busy) says nothing, so it changes nothing: under
// contention the first grantable waiter would otherwise never
// reach its maximum.
func (w *machineWait) observe(firstGrantable bool, rank int, held bool, now time.Time, poll time.Duration) {
	if rank < 0 {
		return
	}
	if !firstGrantable {
		*w = machineWait{}
		return
	}
	if !w.since.IsZero() {
		w.total += clampMachineInterval(now.Sub(w.since), poll)
	}
	w.since = time.Time{}
	if held {
		w.since = now
	}
}

// clampMachineInterval bounds one accumulated machine-wait interval to
// at most three times the poll, never less than one second: a stopped
// process adds only the clamp, not the pause.
func clampMachineInterval(d, poll time.Duration) time.Duration {
	bound := 3 * poll
	if bound < time.Second {
		bound = time.Second
	}
	if d > bound {
		return bound
	}
	return d
}

// Acquire polls TryAcquire every poll until it gets a hold, calling onWait
// after each unsuccessful round with a decision. A round that found the
// scan lock busy (no hold, no error, rank -1) makes no onWait call and
// retries after busyRetryDelay instead of a whole poll; once a whole
// poll has passed since Acquire started or since the last onWait call,
// whichever is later, and every round since then was busy, it calls
// onWait once with BlockedBy ["the queue is busy"] and the position of
// the last decision round, or one read then when there was none. When ctx ends first it removes the ticket
// and returns ctx.Err(); on any other error return it also removes the
// ticket, so a failed waiter never blocks the queue. A hold won in that
// round still returns even if ctx ended meanwhile.
func Acquire(ctx context.Context, o Options, t *Ticket, poll time.Duration, onWait func(Position)) (*Hold, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if poll <= 0 {
		poll = 100 * time.Millisecond
	}
	var waited machineWait
	warnedUnknown := false
	startedAt := machineClock()
	var lastWaitAt time.Time
	var lastPos *Position
	for {
		hold, ok, err, machine, machineHeld, rank, firstGrantable, blockedBy := tryAcquire(o, t, waited.total)
		if err != nil {
			if t != nil {
				_ = t.Remove()
			}
			return nil, err
		}
		if ok {
			if machine.Unknown && !warnedUnknown && onWait != nil {
				warnedUnknown = true
				if pos, posErr := currentPosition(o, t); posErr == nil {
					pos.Machine = machine
					onWait(pos)
				}
			}
			return hold, nil
		}
		now := machineClock()
		waited.observe(firstGrantable, rank, machineHeld, now, poll)
		if rank < 0 {
			// Scan lock busy: no decision, so no currentPosition
			// re-scan and no onWait, except once a whole poll of
			// busy rounds has passed.
			if onWait != nil {
				anchor := startedAt
				if !lastWaitAt.IsZero() && lastWaitAt.After(anchor) {
					anchor = lastWaitAt
				}
				if !now.Before(anchor.Add(poll)) {
					// With no decision yet there is no position: the
					// one read here waits for the lock, once per poll.
					// Its reasons are dropped, and so is the machine
					// state of an earlier round.
					if lastPos == nil {
						if pos, err := currentPosition(o, t); err == nil {
							lastPos = &pos
						}
					}
					if lastPos != nil {
						pos := *lastPos
						pos.Machine = machine
						pos.BlockedBy = []string{"the queue is busy"}
						onWait(pos)
					}
					lastWaitAt = machineClock()
				}
			}
			timer := time.NewTimer(busyRetryDelay(poll))
			select {
			case <-ctx.Done():
				timer.Stop()
				if t != nil {
					_ = t.Remove()
				}
				return nil, ctx.Err()
			case <-timer.C:
			}
			continue
		}
		if onWait != nil {
			if pos, err := currentPosition(o, t); err == nil {
				pos.Machine = machine
				// The round's own grant decision already computed
				// this ticket's reasons (fit included); the
				// read-only re-scan leaves check 3 out.
				if blockedBy != nil {
					pos.BlockedBy = blockedBy
				}
				onWait(pos)
				lastWaitAt = now
				saved := pos
				lastPos = &saved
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
	ordered := Order(snap.Waiting, r.now(), r.aging, r.pressureWait)
	rank := len(ordered)
	if t != nil {
		for i, w := range ordered {
			if matchTicket(w, t) {
				rank = i
				break
			}
		}
	}
	// The waiting line re-evaluates with the machine reading of the
	// round (capacity and gap) but leaves check 3 out: the round
	// already read the process table for it, and tryAcquire's own
	// reasons reach onWait through Acquire.
	var cap *capacity
	if len(holdersHeld(snap.Holders)) > 0 {
		m := r.readMachine()
		c := capacityFromMachine(m, r.reservePercent)
		cap = &c
	}
	_, blocked := evaluateGrant(ordered, snap.Holders, grantContext{
		now:          r.now(),
		limit:        r.slots,
		noFreeSlot:   r.slots > 0 && freeHolders(snap.Holders) == 0,
		cap:          cap,
		gap:          r.startGap,
		pressureWait: r.pressureWait,
	})
	pos := Position{Rank: rank, Waiting: len(ordered), Holders: snap.Holders}
	if rank >= 0 && rank < len(ordered) {
		pos.BlockedBy = blocked[rank]
	}
	return pos, nil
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

	r.cleanupStaleTemps()
	waiters, err := r.scanWaiting(true)
	if err != nil {
		return Snapshot{}, err
	}
	ordered := Order(waiters, r.now(), r.aging, r.pressureWait)

	holders := make([]Holder, 0, r.slots)
	for n := 0; n < r.slots; n++ {
		held := probeSlotHeld(r.dir, n)
		holders = append(holders, holderInfo(r.dir, n, held))
	}
	for _, n := range slotNumbers(r.dir) {
		if n < r.slots {
			continue
		}
		if held := probeSlotHeld(r.dir, n); held {
			holders = append(holders, holderInfo(r.dir, n, true))
		}
	}
	return Snapshot{Holders: holders, Waiting: ordered}, nil
}

// ReadOnly snapshots holders and waiters without writing anything: it
// never creates the queue directory or any lock file, never cleans stale
// temps and never deletes a dead waiter's ticket — dead tickets are
// filtered out of the view instead, so their files stay on disk. The scan
// lock is taken only when its file already exists (and is left in place,
// never removed on release); without it the scan reads unlocked. A
// missing queue directory is an empty queue.
func ReadOnly(o Options) (Snapshot, error) {
	r, err := o.resolve()
	if err != nil {
		return Snapshot{}, err
	}
	holders := make([]Holder, 0, r.slots)
	for n := 0; n < r.slots; n++ {
		holders = append(holders, Holder{Slot: n})
	}
	if _, err := os.Lstat(r.dir); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return Snapshot{Holders: holders, Waiting: []Ticket{}}, nil
		}
		return Snapshot{}, err
	}
	unlock, err := lockExistingScanLock(r.dir)
	if err != nil {
		return Snapshot{}, err
	}
	if unlock != nil {
		defer unlock()
	}
	waiters, err := r.scanWaiting(false)
	if err != nil {
		return Snapshot{}, err
	}
	live := waiters[:0]
	for _, t := range waiters {
		if r.isLive(t) {
			live = append(live, t)
		}
	}
	ordered := Order(live, r.now(), r.aging, r.pressureWait)
	for n := 0; n < r.slots; n++ {
		held := probeSlotHeldReadOnly(r.dir, n)
		holders[n] = holderInfo(r.dir, n, held)
	}
	for _, n := range slotNumbers(r.dir) {
		if n < r.slots {
			continue
		}
		if held := probeSlotHeldReadOnly(r.dir, n); held {
			holders = append(holders, holderInfo(r.dir, n, true))
		}
	}
	if ordered == nil {
		ordered = []Ticket{}
	}
	return Snapshot{Holders: holders, Waiting: ordered}, nil
}

// lockExistingScanLock flocks the scan lock file when it already exists as
// a regular file, opening it without O_CREATE so nothing is created, and
// leaving the inode in place on release. It returns nil (read without the
// lock) when the file is absent, hostile or unopenable; a lock that stays
// contended past the bounded wait is an error, like LockPath.
func lockExistingScanLock(dir string) (func(), error) {
	path := scanLockPath(dir)
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() {
		return nil, nil
	}
	fd, err := syscall.Open(path, syscall.O_RDWR|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0)
	if err != nil {
		return nil, nil
	}
	f := os.NewFile(uintptr(fd), path)
	deadline := time.Now().Add(10 * time.Second)
	for {
		busy, err := tryFlock(f)
		if err != nil {
			_ = f.Close()
			return nil, nil
		}
		if !busy {
			return func() {
				_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
				_ = f.Close()
			}, nil
		}
		if time.Now().After(deadline) {
			_ = f.Close()
			return nil, fmt.Errorf("queue: scan lock held for too long")
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// probeSlotHeldReadOnly reports whether slot n's lock is held now, opening
// the existing lock file without O_CREATE (a missing or hostile path is a
// free slot) and never chmodding it.
func probeSlotHeldReadOnly(dir string, n int) bool {
	path := slotLockPath(dir, n)
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() {
		return false
	}
	fd, err := syscall.Open(path, syscall.O_RDWR|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0)
	if err != nil {
		return false
	}
	f := os.NewFile(uintptr(fd), path)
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
