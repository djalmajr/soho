//go:build !windows

package queue

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"syscall"
	"time"

	"github.com/djalmajr/soho/internal/core"
)

// Weights live in <queue dir>/weights, one JSON file per
// (repository, label), written whole through a temporary file and a
// rename. Every error in the measure or the record changes nothing:
// the caller of recordWeight never sees one.

// weightRecordFileRe is the only name shape a record may have; the
// prune pass never opens or removes anything else.
var weightRecordFileRe = regexp.MustCompile(`^[0-9a-f]{64}\.json$`)

// weightLockWait is how long a write waits for the lock of its record. A
// variable only for the tests.
var weightLockWait = time.Second

const weightRetentionAge = 90 * 24 * time.Hour
const weightMaxRecords = 500

func weightsDir(dir string) string { return filepath.Join(dir, "weights") }

// ensureWeightsDir creates the weights folder at 0700, refusing a
// link, a non-directory or a folder of another user.
func ensureWeightsDir(dir string) error {
	info, err := os.Lstat(dir)
	if errors.Is(err, os.ErrNotExist) {
		if mkErr := os.Mkdir(dir, 0o700); mkErr != nil && !errors.Is(mkErr, os.ErrExist) {
			return mkErr
		}
		info, err = os.Lstat(dir)
	}
	if err != nil {
		return err
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("queue: %s: refusing symbolic link", dir)
	}
	if !info.IsDir() {
		return fmt.Errorf("queue: %s: not a directory", dir)
	}
	if uid, ok := core.ScratchOwnerOf(info); !ok || uid != os.Getuid() {
		return fmt.Errorf("queue: %s: belongs to another user", dir)
	}
	if info.Mode().Perm()&0o077 != 0 {
		if err := os.Chmod(dir, 0o700); err != nil {
			return err
		}
	}
	return nil
}

// tryWeightsLock takes the per-record lock, waiting at most
// weightLockWait. A lock that stays busy drops the measure.
func tryWeightsLock(path string) (func(), bool) {
	deadline := time.Now().Add(weightLockWait)
	for {
		unlock, err := core.TryLockPath(path)
		if err == nil {
			return unlock, true
		}
		if !errors.Is(err, core.ErrWorkerLifecycleBusy) {
			return nil, false
		}
		if time.Now().After(deadline) {
			return nil, false
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// parseWeightRecord decodes and checks one record: valid shape,
// and the (repo, label) inside names the file it was read from.
// A record under another name counts as no record.
func parseWeightRecord(data []byte, wantName string) *weightRecord {
	var rec weightRecord
	if json.Unmarshal(data, &rec) != nil || !validateWeightRecord(rec) || weightRecordName(rec.Repo, rec.Label) != wantName {
		return nil
	}
	return &rec
}

// recordWeight folds run into the (repo, label) record and prunes.
// Every failure is swallowed: the command that produced the run keeps
// its output and exit code byte for byte.
func recordWeight(dir, repo, label string, run weightRun) {
	if dir == "" || repo == "" || label == "" {
		return
	}
	wdir := weightsDir(dir)
	if err := ensureWeightsDir(wdir); err != nil {
		return
	}
	name := weightRecordName(repo, label)
	unlock, ok := tryWeightsLock(filepath.Join(wdir, name+".lock"))
	if !ok {
		return
	}
	defer unlock()
	path := filepath.Join(wdir, name)
	rec := weightRecord{Schema: 1, Repo: repo, Label: label}
	if info, err := os.Lstat(path); err == nil && info.Mode().IsRegular() {
		if uid, ok := core.ScratchOwnerOf(info); ok && uid == os.Getuid() {
			if data, err := readRegularFile(path, info); err == nil {
				if existing := parseWeightRecord(data, name); existing != nil {
					rec = *existing
				}
			}
		}
	} else if err == nil {
		// A link or a non-regular file at the record's name: never
		// follow it or replace it.
		return
	}
	rec = appendWeightRun(rec, run)
	data, err := json.Marshal(rec)
	if err != nil {
		return
	}
	tmp, err := writeTempJSON(wdir, data)
	if err != nil {
		return
	}
	// Re-check the destination right before publishing: a link that
	// appeared meanwhile is replaced never, only dropped.
	if info, err := os.Lstat(path); err == nil && (info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular()) {
		_ = os.Remove(tmp)
		return
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return
	}
	pruneWeights(wdir, time.Now())
}

// recordMeasuredRun folds one finished command into its record:
// wall time from start to reap, processor time from the ProcessState
// (which carries the descendants that were waited for), and the peak
// raised to the ProcessState's ru_maxrss floor (bytes on macOS,
// kilobytes on Linux). Any error is dropped by recordWeight.
func recordMeasuredRun(m *measureConfig, run *measuredRun, exit int) {
	if m == nil || run == nil || run.state == nil {
		return
	}
	cpuMs := int64((run.state.UserTime() + run.state.SystemTime()) / time.Millisecond)
	wallMs := int64(run.end.Sub(run.start) / time.Millisecond)
	if wallMs < 0 {
		wallMs = 0
	}
	peak := run.peak
	if ru, ok := run.state.SysUsage().(*syscall.Rusage); ok {
		floor := ru.Maxrss
		if runtime.GOOS != "darwin" {
			floor *= 1024
		}
		if floor > peak {
			peak = floor
		}
	}
	recordWeight(m.dir, m.repo, m.label, weightRun{
		Ended:     run.end.UTC().Format(time.RFC3339),
		WallMs:    wallMs,
		CpuMs:     cpuMs,
		PeakBytes: peak,
		Exit:      exit,
	})
}

// readWeights lists every readable record, newest first. Records that
// cannot be read are skipped and counted; a missing weights folder is
// an empty list, never an error.
func readWeights(dir string) ([]weightSummary, int) {
	wdir := weightsDir(dir)
	info, err := os.Lstat(wdir)
	if err != nil || info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return nil, 0
	}
	entries, err := os.ReadDir(wdir)
	if err != nil {
		return nil, 0
	}
	var rows []weightSummary
	skipped := 0
	for _, e := range entries {
		if e.IsDir() || !weightRecordFileRe.MatchString(e.Name()) {
			continue
		}
		path := filepath.Join(wdir, e.Name())
		fi, err := os.Lstat(path)
		if err != nil || !fi.Mode().IsRegular() {
			skipped++
			continue
		}
		if uid, ok := core.ScratchOwnerOf(fi); !ok || uid != os.Getuid() {
			skipped++
			continue
		}
		data, err := readRegularFile(path, fi)
		if err != nil {
			skipped++
			continue
		}
		if rec := parseWeightRecord(data, e.Name()); rec != nil {
			rows = append(rows, summarizeWeights(*rec))
		} else {
			skipped++
		}
	}
	sortWeightSummaries(rows)
	return rows, skipped
}

// pruneWeights drops records not changed for 90 days and, above 500
// records, the oldest ones. Only record-shaped names are touched.
func pruneWeights(wdir string, now time.Time) {
	entries, err := os.ReadDir(wdir)
	if err != nil {
		return
	}
	type aged struct {
		name string
		mod  time.Time
	}
	var records []aged
	cutoff := now.Add(-weightRetentionAge)
	for _, e := range entries {
		if e.IsDir() || !weightRecordFileRe.MatchString(e.Name()) {
			continue
		}
		info, err := e.Info()
		if err != nil {
			continue
		}
		if info.ModTime().Before(cutoff) {
			_ = os.Remove(filepath.Join(wdir, e.Name()))
			continue
		}
		records = append(records, aged{e.Name(), info.ModTime()})
	}
	if len(records) > weightMaxRecords {
		sort.Slice(records, func(i, j int) bool { return records[i].mod.Before(records[j].mod) })
		for _, r := range records[:len(records)-weightMaxRecords] {
			_ = os.Remove(filepath.Join(wdir, r.name))
		}
	}
}

// readWeightRecord reads the one (repo, label) record, or nil when
// the folder, the file or the record cannot be trusted. It never
// creates anything.
func readWeightRecord(dir, repo, label string) *weightRecord {
	if dir == "" || repo == "" || label == "" {
		return nil
	}
	wdir := weightsDir(dir)
	info, err := os.Lstat(wdir)
	if err != nil || info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return nil
	}
	path := filepath.Join(wdir, weightRecordName(repo, label))
	fi, err := os.Lstat(path)
	if err != nil || !fi.Mode().IsRegular() {
		return nil
	}
	if uid, ok := core.ScratchOwnerOf(fi); !ok || uid != os.Getuid() {
		return nil
	}
	data, err := readRegularFile(path, fi)
	if err != nil {
		return nil
	}
	return parseWeightRecord(data, weightRecordName(repo, label))
}

// WeightFor is the weight of one job entering the line: Weight over
// its (repository path, label) record in dir and the caller's
// declaration. An unreadable record counts as no record.
func WeightFor(dir, repoPath, label string, declaredMemory int64, declaredCores float64) (int64, float64) {
	mem, cores, _, _ := WeightForWithGuesses(dir, repoPath, label, declaredMemory, declaredCores)
	return mem, cores
}

// WeightForWithGuesses is WeightFor plus, per dimension, whether
// the weight is a guess.
func WeightForWithGuesses(dir, repoPath, label string, declaredMemory int64, declaredCores float64) (int64, float64, bool, bool) {
	rec := readWeightRecord(dir, repoPath, label)
	mem, cores := Weight(rec, declaredMemory, declaredCores)
	memGuess, coresGuess := guessFromRecord(rec, declaredMemory, declaredCores)
	return mem, cores, memGuess, coresGuess
}

// WeightForCwd is the weight of one job entering the line from
// cwd: Weight over its (repository path, label) record in dir and
// the caller's declaration, the same path `soho queue run` uses.
// An unreadable record counts as no record.
func WeightForCwd(dir, cwd, label string, declaredMemory int64, declaredCores float64) (int64, float64) {
	mem, cores, _, _ := WeightForCwdWithGuesses(dir, cwd, label, declaredMemory, declaredCores)
	return mem, cores
}

// WeightForCwdWithGuesses is WeightForCwd plus, per dimension,
// whether the weight is a guess.
func WeightForCwdWithGuesses(dir, cwd, label string, declaredMemory int64, declaredCores float64) (int64, float64, bool, bool) {
	return WeightForWithGuesses(dir, resolveRepoPath(cwd), label, declaredMemory, declaredCores)
}

// entryStats reads the one (repository, label) record of a job
// entering the line and folds it into its weight, its short flag
// and its usual wall time, so the caller reads the record once.
// An unreadable record counts as no record. A --memory-max limit
// follows WeightWithLimit, the one rule for it.
func entryStats(dir, cwd, label string, declaredMemory int64, declaredCores float64, declaredShort bool, limit int64) (weightMemory int64, weightCores float64, short bool, usual int64) {
	weightMemory, weightCores, short, usual, _, _ = entryStatsWithGuesses(dir, cwd, label, declaredMemory, declaredCores, declaredShort, limit)
	return weightMemory, weightCores, short, usual
}

// entryStatsWithGuesses is entryStats plus, per dimension, whether
// the weight is a guess, decided from the same single record read.
func entryStatsWithGuesses(dir, cwd, label string, declaredMemory int64, declaredCores float64, declaredShort bool, limit int64) (weightMemory int64, weightCores float64, short bool, usual int64, memoryGuess, coresGuess bool) {
	rec := readWeightRecord(dir, resolveRepoPath(cwd), label)
	weightMemory, weightCores = WeightWithLimit(rec, declaredMemory, declaredCores, limit)
	short = shortFromRecord(rec, declaredShort)
	if u, ok := usualWallMsFromRecord(rec); ok {
		usual = u
	}
	memoryGuess, coresGuess = guessFromRecord(rec, declaredMemory, declaredCores)
	return weightMemory, weightCores, short, usual, memoryGuess, coresGuess
}

// resolveRepoPath is the key of a record: the resolved path of the
// common Git folder from the one identity walk. Two worktrees of
// one repository share a record; a device or inode number is never
// used.
func resolveRepoPath(cwd string) string {
	repoPath, _ := resolveIdentityPaths(cwd)
	return repoPath
}
