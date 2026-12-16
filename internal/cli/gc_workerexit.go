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

// The collection rules, as gc names them in the would-remove line. The
// socket rule names the stale request.sock leaf so the dry run shows why
// a socket root is listed.
const (
	gcWorkerExitRulePidsGone       = "pids gone"
	gcWorkerExitRuleSocketPidsGone = "pids gone, stale socket"
	gcWorkerExitRuleEmpty          = "empty, 24h+"
)

// gcWorkerExitRoot is one scanned root gc would collect, with the rule
// that collected it and its measured size and age. The classification
// also pins the directory's FileInfo and the scan's clock: the removal
// revalidates the identity and the rule's conditions against them before
// deleting, so a root replaced or changed after the scan is kept.
type gcWorkerExitRoot struct {
	path string
	size int64
	age  time.Duration
	rule string
	// info is the directory's FileInfo at classification; the removal
	// compares it with os.SameFile, so a replacement under the same name
	// is kept.
	info os.FileInfo
	// checkedAt is the clock the classification read; the empty rule's
	// age is revalidated against it at removal.
	checkedAt time.Time
	// receipt is the receipt the classification proved (terminal, nonce
	// and both PIDs); the removal keeps the root when the revalidated
	// receipt differs in any of those fields. It is the zero Receipt
	// under the empty rule, which proves no readable receipt.
	receipt workerexit.Receipt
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
// root is collected on it. Only transport=hc reads it at all: the legacy
// backend answers a failed or invalid pane list with an empty, valid
// list, so outside the native transport a listing proves nothing and the
// receipt rule keeps the root (unknown state).
type gcWorkerExitListing struct {
	ok   bool
	live map[string]bool
}

func gcWorkerExitReadListing(svc transport.Services, env platform.Env) *gcWorkerExitListing {
	out := &gcWorkerExitListing{live: map[string]bool{}}
	if svc.Window == nil {
		return out
	}
	if env.Get("SOHO_TRANSPORT") != "hc" {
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
// when it fails the shape guard, when a request.sock leaf exists without
// the socket rule's proof (a readable receipt with both PIDs proved gone
// and no live terminal under a successful Core listing), when its readable
// receipt does not prove both PIDs gone with no live terminal under a
// successful Core listing, or when it has no readable receipt and is
// younger than the fixed 24 h. A root of another
// user never appears in the output.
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
		rule, receipt := scanner.classify(path, info)
		if rule == "" {
			continue
		}
		out = append(out, gcWorkerExitRoot{path: path, age: scanner.now.Sub(info.ModTime()), rule: rule, info: info, checkedAt: scanner.now, receipt: receipt})
	}
	return out
}

// classify answers the rule that collects one shaped root and, for the
// readable-receipt rules, the proved receipt, or "" when the root is
// kept. A leaf named request.sock collects only under the socket rule:
// the same proof as the readable-receipt rule (a readable receipt naming
// both PIDs proved gone and a terminal the successful Core listing lacks
// — the listing is read only under transport=hc, where a failed read
// cannot mask as an empty one); every other socket root is kept, including
// one whose receipt is unreadable, whatever its age, and a socket read
// that failed proves nothing about the leaf. The no-receipt rule collects
// a socketless root at the fixed 24 h or older. ProcRunning, ProcUnknown,
// a failed listing, a non-hc transport, a live terminal and a young root
// all keep.
func (s *gcWorkerExitScanner) classify(path string, info os.FileInfo) (string, workerexit.Receipt) {
	// The socket is consulted before the receipt and the PIDs: a proved
	// leaf selects the socket rule, and a read that is not a proved
	// absence keeps the root.
	hasSocket := false
	_, lstatErr := os.Lstat(filepath.Join(path, workerexit.SocketFile))
	switch {
	case lstatErr == nil:
		hasSocket = true
	case !errors.Is(lstatErr, os.ErrNotExist):
		return "", workerexit.Receipt{}
	}
	if receipt, err := workerexit.ReadReceipt(context.Background(), path); err == nil {
		if !gcWorkerExitPidGone(receipt.SupervisorPID, s.env) || !gcWorkerExitPidGone(receipt.ChildPID, s.env) {
			return "", workerexit.Receipt{}
		}
		if s.listing == nil {
			s.listing = gcWorkerExitReadListing(s.svc, s.env)
		}
		if s.listing.ok && !s.listing.live[receipt.Identity.Terminal] {
			if hasSocket {
				return gcWorkerExitRuleSocketPidsGone, receipt
			}
			return gcWorkerExitRulePidsGone, receipt
		}
		return "", workerexit.Receipt{}
	}
	// A socket root with an unreadable receipt never falls through to the
	// empty rule: the socket rule is its only collection path.
	if hasSocket {
		return "", workerexit.Receipt{}
	}
	if s.now.Sub(info.ModTime()) < gcWorkerExitEmptyAge {
		return "", workerexit.Receipt{}
	}
	return gcWorkerExitRuleEmpty, workerexit.Receipt{}
}

// gcWorkerExitRemove removes one collected root. The shape guard runs
// again at removal time, the directory's identity is compared with the
// FileInfo the scan classified (a replacement under the same name is
// kept), the socket leaf and the rule's own conditions — the readable
// receipt, identical to the proved one in terminal, nonce and both PIDs,
// with both PIDs proved gone again, or the illegible receipt at the
// fixed 24 h or older — are proved again immediately before the removal,
// and any divergence keeps the root with errWorkerExitChanged. The
// directory itself goes through a descriptor of its parent (os.OpenRoot +
// RemoveAll), the removal pattern the copy removal uses, so a leaf swapped
// after the check cannot redirect the removal outside the root; every leaf
// of the owned directory goes with it, the claim directory included.
func gcWorkerExitRemove(root gcWorkerExitRoot, env platform.Env) error {
	if _, err := gcWorkerExitShape(root.path); err != nil {
		return errWorkerExitChanged
	}
	dir, err := os.OpenRoot(filepath.Dir(root.path))
	if err != nil {
		return errWorkerExitChanged
	}
	defer func() { _ = dir.Close() }()
	info, err := dir.Lstat(filepath.Base(root.path))
	if err != nil || info.Mode()&fs.ModeSymlink != 0 || !info.IsDir() {
		return errWorkerExitChanged
	}
	// Identity: the directory about to be removed must be the one the scan
	// classified; a replacement under the same name fails the check.
	if !os.SameFile(root.info, info) {
		return errWorkerExitChanged
	}
	// A socket leaf blocks the removal under the plain rules: one that
	// appeared after the scan blocks it, and a read that failed proves
	// nothing about it. The socket rule already proved the leaf at
	// classification, and the receipt identity compared below carries
	// that proof to the removal, so its leaf may still be there.
	_, sockErr := dir.Lstat(filepath.Join(filepath.Base(root.path), workerexit.SocketFile))
	switch {
	case sockErr == nil && root.rule != gcWorkerExitRuleSocketPidsGone:
		return errWorkerExitChanged
	case sockErr != nil && !errors.Is(sockErr, os.ErrNotExist):
		return errWorkerExitChanged
	}
	// The rule's conditions are proved again immediately before the
	// removal; any divergence keeps the root.
	switch root.rule {
	case gcWorkerExitRulePidsGone, gcWorkerExitRuleSocketPidsGone:
		receipt, err := workerexit.ReadReceipt(context.Background(), root.path)
		if err != nil {
			return errWorkerExitChanged
		}
		// Receipt identity: the receipt about to be acted on must be the
		// one the classification proved. A rewrite naming another
		// terminal, nonce or PID keeps the root, even when the new
		// values would pass the reads below on their own.
		if receipt.Identity != root.receipt.Identity {
			return errWorkerExitChanged
		}
		if !gcWorkerExitPidGone(receipt.SupervisorPID, env) || !gcWorkerExitPidGone(receipt.ChildPID, env) {
			return errWorkerExitChanged
		}
	case gcWorkerExitRuleEmpty:
		if _, err := workerexit.ReadReceipt(context.Background(), root.path); err == nil {
			return errWorkerExitChanged
		}
		if root.checkedAt.Sub(info.ModTime()) < gcWorkerExitEmptyAge {
			return errWorkerExitChanged
		}
	default:
		return errWorkerExitChanged
	}
	return dir.RemoveAll(filepath.Base(root.path))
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
