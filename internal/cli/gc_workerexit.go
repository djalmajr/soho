package cli

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"time"

	"github.com/djalmajr/soho/internal/herdr"
	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/transport"
	"github.com/djalmajr/soho/internal/workerexit"
)

// Worker-exit roots are the short exclusive supervisor directories
// workerexit.Prepare creates under the /tmp literal (the rootParent
// constant of internal/workerexit/session.go) for managed native launches.
// Refusal and failure paths preserve them on purpose, and no periodic
// mechanism collected them; gc now lists and removes the orphaned ones
// with conservative rules. The whole rule is darwin/linux only — the
// platforms workerexit creates roots on — and scans only the direct
// children of the scanned parent, never TMPDIR.

const (
	// gcWorkerExitRootPrefix is the root prefix of workerexit.Prepare (the
	// rootPrefix constant of internal/workerexit/session.go, package
	// private): every production root is named wx-<random>.
	gcWorkerExitRootPrefix = "wx-"

	// gcWorkerExitEmptyAge is the fixed age of the no-receipt rule: a root
	// with no readable receipt and no socket is collected only at 24 h or
	// older. --older-than does not change it in this slice.
	gcWorkerExitEmptyAge = 24 * time.Hour

	// gcWorkerExitIndexDir is the workerexit launch index directory under
	// the project state directory: <stateDir>/workerexit/<address>.json is
	// the index's on-disk contract (the indexDirName constant of
	// internal/workerexit/session.go is package private).
	gcWorkerExitIndexDir = "workerexit"

	// gcWorkerExitMaxIndexBytes bounds one launch index read, mirroring the
	// bound of the index writer.
	gcWorkerExitMaxIndexBytes = 4096
)

// gcWorkerExitRootParent is the directory gc scans for worker-exit roots.
// The default is the /tmp literal workerexit.Prepare creates roots under,
// never TMPDIR; it is a package variable so tests inject their own
// temporary root.
var gcWorkerExitRootParent = "/tmp"

// gcWorkerExitRootShape is the root-shape predicate of the scan; the
// production default is workerexit.ValidRoot — the exact shape Prepare
// creates under the /tmp literal (absolute path, the /tmp parent, the wx-
// prefix, the bounded length). It is a seam because the tests inject a
// scan parent outside the /tmp literal: the injected predicate keeps every
// shape element with the scanned parent in place of the literal. An
// injected parent with the production predicate keeps every root (the
// parents differ), so the two are injected together.
var gcWorkerExitRootShape = workerexit.ValidRoot

// The two collection rules, as gc names them in the would-remove line.
const (
	gcWorkerExitRulePidsGone = "pids gone"
	gcWorkerExitRuleEmpty    = "empty, 24h+"
)

// gcWorkerExitRoot is one scanned root gc would collect, with the rule
// that collected it and its measured size and age.
type gcWorkerExitRoot struct {
	path string
	size int64
	age  time.Duration
	rule string
}

var (
	// errWorkerExitShape marks a path that fails the root shape guard: it
	// is never collected, and the removal phase keeps it with the changed
	// cause.
	errWorkerExitShape = errors.New("not a worker-exit root shape")
	// errWorkerExitChanged marks a root that changed between the scan and
	// the removal, the same cause the copy removal gives.
	errWorkerExitChanged = errors.New("changed after the check")
)

// gcWorkerExitPidGone is the liveness seam of the readable-receipt rule:
// the production read is platform.ProcStartIdentity, and only ProcGone is
// a proved absence — ProcRunning and ProcUnknown both keep the root.
var gcWorkerExitPidGone = func(pid int, env platform.Env) bool {
	_, _, live := platform.ProcStartIdentity(pid, env)
	return live == platform.ProcGone
}

// gcWorkerExitOwned mirrors the owned() check of the workerexit package:
// the root must be the current user's. The uid lives in the platform stat
// type's Uid field — present on the unix platforms this rule runs on,
// absent on Windows, where the scan never runs — so the field is read by
// name, and a stat type without a readable Uid is not proof of ownership:
// the root is kept.
func gcWorkerExitOwned(info os.FileInfo) bool {
	value := reflect.ValueOf(info.Sys())
	if !value.IsValid() || value.Kind() != reflect.Pointer || value.IsNil() {
		return false
	}
	field := value.Elem().FieldByName("Uid")
	if !field.IsValid() || field.Kind() != reflect.Uint32 {
		return false
	}
	return field.Uint() == uint64(os.Getuid())
}

// gcWorkerExitShape is the shape guard gc mirrors from the checkRoot of
// the workerexit package: the root-shape predicate (workerexit.ValidRoot
// in production), then a real 0700 directory of the current user with no
// symlink at the leaf. A read error, a symlink, a non-directory and a
// foreign owner all keep the root; the guard never collects on a shape it
// cannot prove. It returns the leaf info for the age read.
func gcWorkerExitShape(path string) (os.FileInfo, error) {
	if !gcWorkerExitRootShape(path) {
		return nil, errWorkerExitShape
	}
	info, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if info.Mode()&fs.ModeSymlink != 0 || !info.IsDir() || info.Mode().Perm() != 0o700 || !gcWorkerExitOwned(info) {
		return nil, errWorkerExitShape
	}
	return info, nil
}

// gcWorkerExitListing is the machine-wide terminal listing gc reads once
// per scan, with the terminalOwnership pattern of the copy registry: a
// successful, valid listing answers live or absent per recorded address;
// a failed or invalid read — or no window service — is unknown, and no
// root is collected on it.
type gcWorkerExitListing struct {
	ok   bool
	live map[string]bool
}

func gcWorkerExitReadListing(svc transport.Services) *gcWorkerExitListing {
	out := &gcWorkerExitListing{live: map[string]bool{}}
	if svc.Window == nil {
		return out
	}
	rep := svc.Window.ListPanes(context.Background(), transport.Scope{All: true}, transport.Call{Timeout: herdr.Timeout})
	if rep.Err != nil || !rep.Valid {
		return out
	}
	out.ok = true
	for _, view := range rep.Value {
		out.live[view.PaneID] = true
	}
	return out
}

// gcWorkerExitScanner carries one gc scan: the transport the terminal
// listing is read through, the environment the liveness reads take, and
// the scan's clock. The listing is read once, on the first root that
// reaches the terminal check.
type gcWorkerExitScanner struct {
	svc     transport.Services
	env     platform.Env
	now     time.Time
	listing *gcWorkerExitListing
}

// gcWorkerExitScan lists the worker-exit roots gc would collect under the
// scanned parent, each with its rule. The whole rule is darwin/linux only;
// every other platform scans nothing. A root is kept — and never listed —
// when it fails the shape guard, when its readable receipt does not prove
// both PIDs gone with no live terminal, or when it has no readable receipt
// and no socket but is younger than the fixed 24 h. A root of another user
// never appears in the output.
func gcWorkerExitScan(svc transport.Services, env platform.Env, now time.Time) []gcWorkerExitRoot {
	if runtime.GOOS != "darwin" && runtime.GOOS != "linux" {
		return nil
	}
	entries, err := os.ReadDir(gcWorkerExitRootParent)
	if err != nil {
		return nil
	}
	scanner := &gcWorkerExitScanner{svc: svc, env: env, now: now}
	out := []gcWorkerExitRoot{}
	for _, entry := range entries {
		if !strings.HasPrefix(entry.Name(), gcWorkerExitRootPrefix) {
			continue
		}
		path := filepath.Join(gcWorkerExitRootParent, entry.Name())
		info, err := gcWorkerExitShape(path)
		if err != nil {
			continue
		}
		rule := scanner.classify(path, info)
		if rule == "" {
			continue
		}
		out = append(out, gcWorkerExitRoot{path: path, age: scanner.now.Sub(info.ModTime()), rule: rule})
	}
	return out
}

// classify answers the rule that collects one shaped root, or "" when the
// root is kept. The readable-receipt rule collects a root whose receipt
// names both PIDs proved gone and a terminal the successful machine-wide
// listing lacks; the no-receipt rule collects a root with no socket at the
// fixed 24 h or older. ProcRunning, ProcUnknown, a failed listing, a live
// terminal, a socket leaf and a young root all keep.
func (s *gcWorkerExitScanner) classify(path string, info os.FileInfo) string {
	if receipt, err := workerexit.ReadReceipt(context.Background(), path); err == nil {
		if !gcWorkerExitPidGone(receipt.SupervisorPID, s.env) || !gcWorkerExitPidGone(receipt.ChildPID, s.env) {
			return ""
		}
		if s.listing == nil {
			s.listing = gcWorkerExitReadListing(s.svc)
		}
		if s.listing.ok && !s.listing.live[receipt.Identity.Terminal] {
			return gcWorkerExitRulePidsGone
		}
		return ""
	}
	// No readable receipt: any leaf named request.sock keeps the root
	// whatever its age, and a read that failed proves nothing about it.
	_, lstatErr := os.Lstat(filepath.Join(path, workerexit.SocketFile))
	switch {
	case lstatErr == nil:
		return ""
	case !errors.Is(lstatErr, os.ErrNotExist):
		return ""
	}
	if s.now.Sub(info.ModTime()) < gcWorkerExitEmptyAge {
		return ""
	}
	return gcWorkerExitRuleEmpty
}

// gcWorkerExitRemove removes one collected root. The shape guard runs
// again at removal time, and the directory itself goes through a descriptor
// of its parent (os.OpenRoot + RemoveAll), the removal pattern the copy
// removal uses, so a leaf swapped after the check cannot redirect the
// removal outside the root; every leaf of the owned directory goes with
// it, the claim directory included. A root that changed since the scan, or
// that fails the guard, is kept with errWorkerExitChanged.
func gcWorkerExitRemove(path string) error {
	if _, err := gcWorkerExitShape(path); err != nil {
		return errWorkerExitChanged
	}
	dir, err := os.OpenRoot(filepath.Dir(path))
	if err != nil {
		return errWorkerExitChanged
	}
	defer func() { _ = dir.Close() }()
	info, err := dir.Lstat(filepath.Base(path))
	if err != nil || info.Mode()&fs.ModeSymlink != 0 || !info.IsDir() {
		return errWorkerExitChanged
	}
	return dir.RemoveAll(filepath.Base(path))
}

// gcWorkerExitIndexRecord is the read-only view gc parses from one launch
// index entry: the root field is the binding gc prunes. The workerexit
// package owns the record's write side and full shape; gc reads only
// enough to recognize an entry that names a removed root.
type gcWorkerExitIndexRecord struct {
	Root string `json:"root"`
}

// gcWorkerExitPruneIndex removes this project's launch index entries that
// name any of the removed roots (<stateDir>/workerexit/<address>.json), so
// no index is left pointing at a root gc removed. Only this state
// directory's index is read; other projects' indexes are never touched. A
// missing index directory means no entry to prune; an entry that is not a
// regular file, a symlink, or does not parse is left alone.
func gcWorkerExitPruneIndex(stateDir string, removedRoots []string) error {
	if len(removedRoots) == 0 {
		return nil
	}
	dir := filepath.Join(stateDir, gcWorkerExitIndexDir)
	info, err := os.Lstat(dir)
	if err != nil || info.Mode()&fs.ModeSymlink != 0 || !info.IsDir() {
		return nil
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	wanted := make(map[string]bool, len(removedRoots))
	for _, root := range removedRoots {
		wanted[root] = true
	}
	var first error
	for _, entry := range entries {
		if !strings.HasSuffix(entry.Name(), ".json") {
			continue
		}
		path := filepath.Join(dir, entry.Name())
		entryInfo, err := os.Lstat(path)
		if err != nil || entryInfo.Mode()&fs.ModeSymlink != 0 || !entryInfo.Mode().IsRegular() {
			continue
		}
		rec, err := gcWorkerExitReadIndexEntry(path)
		if err != nil || !wanted[rec.Root] {
			continue
		}
		if err := os.Remove(path); err != nil && first == nil {
			first = err
		}
	}
	return first
}

func gcWorkerExitReadIndexEntry(path string) (gcWorkerExitIndexRecord, error) {
	var rec gcWorkerExitIndexRecord
	file, err := os.Open(path)
	if err != nil {
		return rec, err
	}
	defer func() { _ = file.Close() }()
	data, err := io.ReadAll(io.LimitReader(file, gcWorkerExitMaxIndexBytes+1))
	if err != nil {
		return rec, err
	}
	if len(data) > gcWorkerExitMaxIndexBytes {
		return rec, errors.New("workerexit launch index entry is too large")
	}
	if err := json.Unmarshal(data, &rec); err != nil {
		return rec, err
	}
	return rec, nil
}

// gcWorkerExitCause is the reason a kept root line gives for a failed
// removal: the "changed after the check" cause when the removal proved the
// root changed since the scan, the error otherwise.
func gcWorkerExitCause(err error) string {
	if errors.Is(err, errWorkerExitChanged) {
		return "changed after the check"
	}
	return err.Error()
}
