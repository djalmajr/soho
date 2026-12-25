package cli

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/djalmajr/soho/internal/backend"
	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/doctor"
	"github.com/djalmajr/soho/internal/hcbackend"
	"github.com/djalmajr/soho/internal/herdr"
	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/taskreport"
	"github.com/djalmajr/soho/internal/transport"
	waitpkg "github.com/djalmajr/soho/internal/wait"
)

const (
	copiesUsage = "usage: soho copies [list | add <path> [--agent <name>] | release <path>...]"
	gcUsage     = "usage: soho gc [--yes] [--verbose] [--older-than HOURS] [--include-unregistered] [--include-unregistered-procs]"

	// copiesTimeLayout is the ISO-8601 UTC format the registry stores in the
	// created column (core.FrictionISO).
	copiesTimeLayout = "2006-01-02T15:04:05Z"

	// gcUnregisteredHeader is the separate output block for mutation copies
	// that the registry does not know.
	gcUnregisteredHeader = "unregistered mutation copies (another project or an older version may own them):"
)

// copyRefusal is the single decision-7 safety check release, gc and copies
// add run before removing or registering a path; it returns the cause or "".
func copyRefusal(path string, env platform.Env, cwd string) string {
	_, cause := checkCopyPath(path, env, cwd)
	return cause
}

// withoutTrailingSeparators drops trailing path separators without cleaning
// the rest of the text (a volume root keeps its separator), so `..` and
// symlinks in the middle of the path keep their meaning.
func withoutTrailingSeparators(path string) string {
	volume := filepath.VolumeName(path)
	for len(path) > len(volume)+1 && os.IsPathSeparator(path[len(path)-1]) {
		path = path[:len(path)-1]
	}
	return path
}

// isFinalSymlink reports whether the last entry of path is a symlink. Lstat
// on "link/" follows the link on macOS and Linux, so the trailing separators
// are dropped first (SOH-464): copies add refuses, and copies release never
// follows, a symlink as the copy whatever the spelling.
func isFinalSymlink(path string) bool {
	info, err := os.Lstat(withoutTrailingSeparators(path))
	return err == nil && info.Mode()&os.ModeSymlink != 0
}

// checkCopyPath is copyRefusal with the resolved path on success. The
// identity comparison runs before the textual checks, which stay as the
// second barrier. The .git refusal is delegated to gitRefusal so the gc
// variant can reuse it without changing this guard.
func checkCopyPath(path string, env platform.Env, cwd string) (string, string) {
	return copyPathCheck(path, env, cwd, false, true)
}

// nestedCopyDirs are the nested-copy directories under a registered
// lifecycle root (SOH-501): a sibling-layout mutation copy registers its
// root while the copy itself sits at root/<suffix>, the suffix being the
// last components of the source the origin marker beside the root names.
// Every suffix length whose directory exists (and is not a symlink) is a
// candidate; only the true placement exists in practice. unread is true when
// one of them could not be read, so its existence is unknown.
func nestedCopyDirs(resolved string) (out []string, unread bool) {
	_, source, ok := readOriginMarker(originMarkerPath(resolved))
	if !ok || !filepath.IsAbs(source) {
		return nil, false
	}
	source = filepath.Clean(source)
	if volume := filepath.VolumeName(source); strings.HasSuffix(volume, ":") {
		// A drive ("D:") is never a folder of the copy, and Windows answers
		// "invalid name" for it, not "absent": the path would count as unread.
		source = strings.TrimPrefix(source, volume)
	}
	parts := []string{}
	for _, part := range strings.Split(source, string(os.PathSeparator)) {
		if part != "" {
			parts = append(parts, part)
		}
	}
	for d := 1; d <= len(parts); d++ {
		cand := filepath.Join(append([]string{resolved}, parts[len(parts)-d:]...)...)
		if cand == resolved {
			continue
		}
		info, err := os.Lstat(cand)
		if err == nil && info.IsDir() {
			out = append(out, cand)
		}
		unread = unread || err != nil && !pathAbsent(err)
	}
	return out, unread
}

// protectedIdentityRefusal compares protected directories by os.SameFile,
// not by text: EvalSymlinks does not normalize case on the current macOS
// volume, so a textual path can still be the HOME or the project root. It
// refuses when the path is the same file as the HOME or any of its
// ancestors, or as the project root, one of its ancestors, or an ancestor
// of the path. A HOME or root that cannot be Stat'd also refuses.
func protectedIdentityRefusal(resolved string, env platform.Env, cwd string) string {
	resolvedInfo, err := os.Stat(resolved)
	if err != nil {
		return "cannot verify the copy path"
	}
	home := mutationCopyHome(env)
	if home != "" {
		found, verified := sameDirChain(home, resolvedInfo)
		if !verified {
			return "cannot verify HOME"
		}
		if found {
			return "is HOME or above it"
		}
	}
	if root := platform.StateProjectRoot(env, cwd); root != "" {
		rootInfo, err := os.Stat(root)
		if err != nil {
			return "cannot verify the project root"
		}
		atOrAbove, verifiedAbove := sameDirChain(root, resolvedInfo)
		inside, verifiedInside := sameDirChain(resolved, rootInfo)
		if !verifiedAbove || !verifiedInside {
			return "cannot verify the project root"
		}
		if atOrAbove || inside {
			return "is the project root or inside it"
		}
	}
	return ""
}

// sameDirChain reports whether dir or one of its textual ancestors up to
// the root is the same file (os.SameFile) as target. The second result is
// false when a directory along the chain cannot be read, so the caller
// refuses when in doubt.
func sameDirChain(dir string, target fs.FileInfo) (found bool, verified bool) {
	for {
		info, err := os.Stat(dir)
		if err != nil {
			return false, false
		}
		if os.SameFile(info, target) {
			return true, true
		}
		if dir == filepath.Dir(dir) {
			return false, true
		}
		dir = filepath.Dir(dir)
	}
}

// checkedCopy runs the decision-7 check and, when the path passes, also
// captures the identity of the resolved path's parent. The removal helper
// proves the directory it opens is still that parent, so the removal stays
// bound to the validated directory.
func checkedCopy(path string, env platform.Env, cwd string) (resolved string, parentInfo fs.FileInfo, cause string) {
	resolved, cause = checkCopyPathFor(path, env, cwd, false)
	if cause != "" {
		return "", nil, cause
	}
	parentInfo, err := statByHandle(filepath.Dir(resolved))
	if err != nil {
		return "", nil, "cannot verify the copy path"
	}
	return resolved, parentInfo, ""
}

// statByHandle stats an open handle of path, not the path. On Windows a
// FileInfo from os.Stat loads its file id lazily, by path, when os.SameFile
// first compares it: a parent swapped after the check would then compare as
// the same file. A handle's Stat carries the id of the directory that was
// opened.
func statByHandle(path string) (fs.FileInfo, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return f.Stat()
}

var errCopyChanged = errors.New("changed after the check")

// removeCopyHook runs between the decision-7 check and the removal; tests
// swap the copy's parent there to prove the removal stays bound to the
// validated directory.
var removeCopyHook func(path string)

var gcBeforeBatchHook func()

// removeMarkerHook runs between the copy's removal and its marker's; tests
// swap the parent there to prove the marker's removal stays bound to the
// verified directory too.
var removeMarkerHook func(parent string)

// nestedKeepError is the removal error of a copy the removal gate kept: a
// nested copy with a live core reached the registry after the check that
// ran before the removal, or a registration was refused inside the parent
// while it was being removed, and the recursive removal must not delete it
// with the parent (SOH-865 review round 2 F1, slice 2). cause is the kept
// line. kind says which check kept it, so the caller prints the line that
// check has when it refuses before the removal.
type nestedKeepError struct {
	cause string
	kind  keptKind
}

type keptKind int

const (
	keptByGate  keptKind = iota // the removal gate (removalGate.keepCause)
	keptByPath                  // the path check (copyPathCheck)
	keptByGuard                 // the deletion guard: the copy holds another's
	keptByRead                  // a registry the deletion guard could not read
	keptByCore                  // a live Herdr Core, or one that cannot be ruled out
)

func (e *nestedKeepError) Error() string { return e.cause }

// removeCopy runs the (test-only) hook and the descriptor-bound removal,
// gated by the removal claim check (SOH-865 slice 2): after the hook —
// the window a concurrent registration lands in — the gate keeps the copy
// when a live claim on it finds a nested live core or a refused
// registration inside it, and the claim is cleared either way: a removal
// that ran or was abandoned must not leave the path claimed.
func removeCopy(resolved string, parentInfo fs.FileInfo, gate removalGate) error {
	if removeCopyHook != nil {
		removeCopyHook(resolved)
	}
	if cause := gate.keepCause(resolved); cause != "" {
		clearRemovingClaim(gate.sd, resolved)
		return &nestedKeepError{cause: cause}
	}
	kind := keptByGate
	err := removeVerifiedCopy(resolved, parentInfo, func() (cause string) {
		kind, cause = gate.secondDecision(resolved, parentInfo)
		return cause
	})
	clearRemovingClaim(gate.sd, resolved)
	var kept *nestedKeepError
	if errors.As(err, &kept) {
		kept.kind = kind
	}
	return err
}

// removingIdentity is the start identity the removal claims record for
// their own process, the way the procs registry identifies one; "" when
// the platform cannot read it, and the claim is then judged on liveness
// alone.
func removingIdentity(env platform.Env) string {
	identity, _, live := platform.ProcStartIdentity(os.Getpid(), env)
	if live != platform.ProcRunning {
		return ""
	}
	return identity
}

// claimRemoving records the removal claim of path (its canonical spelling)
// under the registry lock: from here on every registration inside path is
// refused (core.UpsertCopies) until the removal finishes or is abandoned
// and the claim is cleared. A claim that cannot be written fails the
// removal shut: the caller keeps the copy.
func claimRemoving(sd, path string, env platform.Env) error {
	canonical, ok := canonicalCopyPath(path)
	if !ok {
		return fmt.Errorf("cannot resolve %s for the removal claim", path)
	}
	return core.ClaimCopiesRemoving(sd, canonical, os.Getpid(), removingIdentity(env))
}

// claimRemovingHeld is claimRemoving for a caller that already holds the
// registry lock (the copies release phase one and the gc idle section).
func claimRemovingHeld(sd, path string, env platform.Env) error {
	canonical, ok := canonicalCopyPath(path)
	if !ok {
		return fmt.Errorf("cannot resolve %s for the removal claim", path)
	}
	return core.ClaimCopiesRemovingHeld(sd, canonical, os.Getpid(), removingIdentity(env))
}

// clearRemovingClaim releases the claim on path, best effort: the claim's
// process is the clearer, so a claim it could not clear dies with it
// instead of blocking a registration forever.
func clearRemovingClaim(sd, path string) {
	if canonical, ok := canonicalCopyPath(path); ok {
		_ = core.ClearCopiesRemoving(sd, canonical)
	}
}

// removeVerifiedCopy deletes the copy directory relative to a descriptor of
// its parent (os.OpenRoot + Root.RemoveAll), which a parent swapped for a
// symlink cannot redirect. Before the removal it proves the opened parent
// is the same file (os.SameFile) as the parent the check validated and the
// entry inside it is a directory, not a symlink; a failed proof removes
// nothing and returns errCopyChanged (the copy stays, reported as
// "changed after the check"). The copy's origin marker goes with it through
// the same verified parent descriptor, best effort and only when it is a
// regular file: a parent swapped after the copy's removal cannot redirect
// the marker's removal outside that directory either.
//
// A removal that fails with a permission error runs once more, after
// makeCopyFoldersWritable gave the user's own folders of the copy u+rwx
// through the same descriptor (SOH-921). No mode changes before that first
// failure. A closed folder hid its content from every check that ran before,
// so recheck runs between the two: a non-empty cause keeps what is left of
// the copy (nestedKeepError). The caller's removal claim stays held for both.
// When the second removal fails, its error is the result. Modes that changed
// stay changed, and the cause or the error then says so (openedFoldersNote).
func removeVerifiedCopy(resolved string, parentInfo fs.FileInfo, recheck func() string) error {
	parent := filepath.Dir(resolved)
	base := filepath.Base(resolved)
	root, err := openVerifiedParent(resolved, parentInfo)
	if err != nil {
		return err
	}
	defer root.Close()
	checked, err := root.Lstat(base)
	if err != nil {
		return errCopyChanged
	}
	err = root.RemoveAll(base)
	if errors.Is(err, fs.ErrPermission) {
		if removeRetryHook != nil {
			removeRetryHook(resolved, false)
		}
		note := ""
		if makeCopyFoldersWritable(root, base) {
			note = openedFoldersNote
		}
		if removeRetryHook != nil {
			removeRetryHook(resolved, true)
		}
		if cause := recheck(); cause != "" {
			return &nestedKeepError{cause: cause + note}
		}
		// The second removal takes only the directory the first one took on.
		if now, statErr := root.Lstat(base); statErr != nil || !now.IsDir() || !os.SameFile(checked, now) {
			return errCopyChanged
		}
		if err = root.RemoveAll(base); err != nil && note != "" {
			err = fmt.Errorf("%w%s", err, note)
		}
	}
	if err != nil {
		return err
	}
	if removeMarkerHook != nil {
		removeMarkerHook(parent)
	}
	marker := originMarkerPath(base)
	if info, err := root.Lstat(marker); err == nil && info.Mode().IsRegular() {
		_ = root.Remove(marker)
	}
	return nil
}

// removePrepareLogForRoot removes a copy's prepare log
// (<state>/prepare/<MutationCopyPrepareLogName(root)>) after the copy
// itself is gone (SOH-691 part B): never before, so a failed removal
// keeps the log. A missing log (or prepare directory) is silence. The
// removal runs through the same state-dir confinement as the other
// state files: the prepare directory is opened descriptor-bound and
// proved to be the directory that was stat'd, the entry is removed by
// name inside it, and a symlinked log is removed as a link, never
// followed out of prepare/.
func removePrepareLogForRoot(sd string, env platform.Env, root string) {
	if root == "" {
		return
	}
	dirs := []string{sd}
	if hint := registryDestination(env); hint != "" && filepath.Clean(hint) != filepath.Clean(sd) {
		dirs = append(dirs, hint)
	}
	for _, dir := range dirs {
		removePrepareLogFromStateDir(dir, root)
	}
}

func removePrepareLogFromStateDir(sd, root string) {
	prepareDir := filepath.Join(sd, "prepare")
	info, err := os.Lstat(prepareDir)
	if err != nil || !info.IsDir() || info.Mode()&fs.ModeSymlink != 0 {
		return
	}
	fd, err := os.OpenRoot(prepareDir)
	if err != nil {
		return
	}
	defer fd.Close()
	dir, err := fd.Open(".")
	if err != nil {
		return
	}
	opened, err := dir.Stat()
	_ = dir.Close()
	if err != nil || !os.SameFile(opened, info) {
		return
	}
	name := MutationCopyPrepareLogName(root)
	entry, err := fd.Lstat(name)
	if err != nil || entry.IsDir() {
		return
	}
	_ = fd.Remove(name)
}

// openedFoldersNote ends the kept line of a copy whose closed folders were
// opened for the second removal: their modes stay changed.
const openedFoldersNote = "; its closed folders are writable now"

// openVerifiedParent opens a descriptor of the copy's parent (os.OpenRoot)
// and proves it is the same file (os.SameFile) as the parent the check
// validated and the copy inside it is a directory, not a symlink; a failed
// proof returns errCopyChanged.
func openVerifiedParent(resolved string, parentInfo fs.FileInfo) (*os.Root, error) {
	root, err := os.OpenRoot(filepath.Dir(resolved))
	if err != nil {
		return nil, errCopyChanged
	}
	// The opened parent's identity comes from a handle too (see statByHandle).
	dir, err := root.Open(".")
	if err != nil {
		_ = root.Close()
		return nil, errCopyChanged
	}
	opened, err := dir.Stat()
	_ = dir.Close()
	if err != nil || !os.SameFile(opened, parentInfo) {
		_ = root.Close()
		return nil, errCopyChanged
	}
	entry, err := root.Lstat(filepath.Base(resolved))
	if err != nil || entry.Mode()&fs.ModeSymlink != 0 || !entry.IsDir() {
		_ = root.Close()
		return nil, errCopyChanged
	}
	return root, nil
}

// discardNamePattern matches the names renameToDiscard gives. The case is
// ignored because macOS and Windows volumes open the same directory under
// any case.
var discardNamePattern = regexp.MustCompile(`(?i)\.soho-gc-[0-9]+-[0-9]+$`)

// isDiscardName reports whether the last component of path is a discard.
func isDiscardName(path string) bool {
	return discardNamePattern.MatchString(filepath.Base(path))
}

// gcDiscardNameTries bounds the search for a free discard name.
const gcDiscardNameTries = 100

// renameToDiscard renames the verified copy, through the descriptor of its
// validated parent, to the first free <name>.soho-gc-<pid>-<n> beside it
// (the name and its marker's name both free), and its origin marker, when
// it is a regular file, to the discard's marker (best effort). It returns
// the discard's path.
func renameToDiscard(resolved string, parentInfo fs.FileInfo) (string, error) {
	root, err := openVerifiedParent(resolved, parentInfo)
	if err != nil {
		return "", err
	}
	defer root.Close()
	base := filepath.Base(resolved)
	for n := 1; n <= gcDiscardNameTries; n++ {
		name := fmt.Sprintf("%s.soho-gc-%d-%d", base, os.Getpid(), n)
		if _, err := root.Lstat(name); !errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if _, err := root.Lstat(originMarkerPath(name)); !errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err := renameCopyFolder(root, base, name); err != nil {
			return "", err
		}
		if info, err := root.Lstat(originMarkerPath(base)); err == nil && info.Mode().IsRegular() {
			_ = root.Rename(originMarkerPath(base), originMarkerPath(name))
		}
		return filepath.Join(filepath.Dir(resolved), name), nil
	}
	return "", errors.New("no free discard name")
}

// rosterAgentForPane returns the roster name whose pane is pane, or "".
func rosterAgentForPane(stateDir, pane string) string {
	if pane == "" {
		return ""
	}
	for _, line := range core.RosterRows(stateDir) {
		fields := strings.Split(line, "\t")
		if len(fields) > 1 && fields[1] == pane && fields[0] != "" {
			return fields[0]
		}
	}
	return ""
}

// upsertCopies is the registry write of mutation-copy and copies add; tests
// swap it to inject the permission error of a sandbox that cannot write the
// state dir.
var upsertCopies = core.UpsertCopies

// queueCopy is the fallback of a copy registration that the state dir
// refused with a permission error or a read-only file system (DJA-323,
// platform.WriteRefused): the row goes to the copy queue
// below the soho scratch dir, with the stderr line that says so. Any other
// error, the held lock included, is returned as it is, with no queue.
func queueCopy(cmd, sd string, row core.CopyRow, err error, env platform.Env) error {
	if !platform.WriteRefused(err) {
		return err
	}
	queue, queueErr := core.QueueCopy(env, filepath.Base(sd), sd, row)
	if queueErr != nil {
		return fmt.Errorf("%v; the queue failed too: %v", err, queueErr)
	}
	pendingQueuedLine(cmd, sd, queue)
	return nil
}

func pendingQueuedLine(cmd, sd, queue string) {
	_, _ = fmt.Fprintf(platform.Stderr, "%s: the state dir %s is not writable from here; the registration is queued for the orchestrator in %s\n", cmd, sd, queue)
}

// incorporateCopies and incorporateProcs are the queue incorporations;
// tests swap them to inject the permission error of a sandbox that cannot
// write the state dir.
var (
	incorporateCopies = core.IncorporatePendingCopies
	incorporateProcs  = core.IncorporatePendingProcs
)

// incorporatePendingCopies moves the copy queue lines for sd into
// copies.tsv before a command reads the registry to act (DJA-323). Each
// line passes the copies add check (checkCopyPath, then an existing
// directory); a refused line, a copy that no longer exists included, and a
// malformed one leave the queue with a stderr line. When the incorporation
// fails the command goes on with the registry as it is and the queue
// stays, with a stderr line, except for a permission error: that is a
// sandboxed worker that cannot write the state dir, and it says nothing.
func incorporatePendingCopies(cmd, sd string, env platform.Env, cwd string) error {
	res, err := incorporateCopies(sd, filepath.Base(sd), env, queuedCopyCheck(env, cwd))
	pendingResultLines(cmd, "copy", res, err)
	return err
}

// queuedCopyCheck is the check that every queued copy passes before it counts
// as registered.
func queuedCopyCheck(env platform.Env, cwd string) func(core.CopyRow) (core.CopyRow, string) {
	return func(row core.CopyRow) (core.CopyRow, string) {
		resolved, cause := checkCopyPath(row.Path, env, cwd)
		if cause != "" {
			return row, cause
		}
		if !isExistingDir(resolved) {
			return row, "not an existing directory"
		}
		row.Path = resolved
		return row, ""
	}
}

// The settle of wait needs the queue checks of this package, which imports
// wait: it gets them here, for every command that settles a report.
func init() { waitpkg.QueuedCopies = queuedCopiesOf }

// queuedCopiesOf prepares the queued copies of one worker for the settle of
// its report (SOH-838). With write it moves the worker's queue lines into
// copies.tsv, with the locks, the check and the stderr lines of release. It
// returns the rows that pass the check and are still in the queue, with their
// owners: those of this worker without write or after a failed incorporation,
// and always those of a peer, whose copy can stand inside this worker's. A
// queue that cannot be read is a stderr line, never a failure of the settle.
func queuedCopiesOf(agent, sd string, write bool, env platform.Env, cwd string) []core.CopyRow {
	check, workspace := queuedCopyCheck(env, cwd), filepath.Base(sd)
	if write {
		res, err := core.IncorporatePendingCopiesOf(sd, workspace, agent, env, check)
		pendingResultLines("wait", "copy", res, err)
		if err != nil && platform.WriteRefused(err) {
			// Silence is for a sandboxed worker; who settles must know.
			pendingFailedLine("wait", "copy", res.Queue, err)
		}
	} else if _, err := core.ReadPendingCopiesFor(sd, workspace, env); err != nil {
		pendingFailedLine("wait", "copy", core.PendingCopiesFile(env, workspace), err)
	}
	out := []core.CopyRow{}
	for _, row := range core.PendingCopiesFor(sd, workspace, env) {
		if checked, cause := check(row); cause == "" {
			out = append(out, checked)
		}
	}
	return out
}

// incorporatePendingProcs is incorporatePendingCopies for the process
// queue: a line only has to be well formed.
func incorporatePendingProcs(cmd, sd string, env platform.Env) {
	res, err := incorporateProcs(sd, filepath.Base(sd), env)
	pendingResultLines(cmd, "process", res, err)
}

func pendingResultLines(cmd, kind string, res core.PendingResult, err error) {
	for _, drop := range res.Dropped {
		if drop.Malformed {
			_, _ = fmt.Fprintf(platform.Stderr, "%s: dropped a malformed line from %s: %q\n", cmd, res.Queue, drop.What)
			continue
		}
		_, _ = fmt.Fprintf(platform.Stderr, "%s: dropped the queued copy '%s' from %s, not registered: %s\n", cmd, drop.What, res.Queue, drop.Cause)
	}
	if err != nil && !platform.WriteRefused(err) {
		pendingFailedLine(cmd, kind, res.Queue, err)
	}
}

func pendingFailedLine(cmd, kind, queue string, err error) {
	_, _ = fmt.Fprintf(platform.Stderr, "%s: the queued %s registrations in %s were not incorporated (%v); the queue stays and the registry is used as it is\n", cmd, kind, queue, err)
}

// cmdCopies lists the copy registry, or registers a copy made by hand.
func cmdCopies(argv []string, ctx *core.Config, env platform.Env, cwd string) int {
	if len(argv) == 0 || (len(argv) == 1 && argv[0] == "list") {
		return copiesList(ctx, env, cwd)
	}
	if argv[0] == "release" {
		return copiesReleaseCmd(argv[1:], ctx, env, cwd)
	}
	if argv[0] != "add" {
		_, _ = fmt.Fprintf(platform.Stderr, "soho: %s\n", copiesUsage)
		return 2
	}
	return copiesAdd(argv[1:], ctx, env, cwd)
}

// copiesReleaseCmd is the copies release dispatch (SOH-691 part B):
// copiesRelease validates and removes each copy; this wrapper then
// removes the prepare log of every released copy (the requested paths
// and the registry children they covered), and only on success, so a
// failed or refused release keeps its log with its copy. A copy whose
// removal left a discard behind fails the release (exit 4), so its log
// is kept by the same rule.
func copiesReleaseCmd(paths []string, ctx *core.Config, env platform.Env, cwd string) int {
	sd := registryDestination(env)
	if sd == "" {
		sd = core.StateDir(ctx, env, cwd)
	}
	// The rows come from copiesRelease after it incorporates the pending
	// queue, so a queued-only copy's prepare log is removed too (F2).
	code, rows := copiesRelease(paths, ctx, env, cwd)
	if code != 0 {
		return code
	}
	for _, row := range rows {
		if !copyReleasedBy(row.Path, paths) {
			continue
		}
		if _, err := os.Lstat(row.Path); !os.IsNotExist(err) {
			continue
		}
		removePrepareLogForRoot(sd, env, row.Path)
	}
	return code
}

// copyReleasedBy reports whether releasing the typed paths covered the
// registered path: as typed, canonically (the way copies add resolves
// it), or as a child of a released parent.
func copyReleasedBy(registered string, paths []string) bool {
	for _, typed := range paths {
		if registered == typed || inside(typed, registered) {
			return true
		}
		if canonical, ok := canonicalCopyPath(typed); ok && (registered == canonical || inside(canonical, registered)) {
			return true
		}
	}
	return false
}

// copiesList prints one line per registered copy, "<path>  <owner>  <age>
// <state>". It is read-only: it removes nothing and writes nothing, and it
// does not show sizes.
func copiesList(ctx *core.Config, env platform.Env, cwd string) int {
	svc := backend.New(env)
	// A worker lists the registry its copies go to (SOH-311): without this,
	// a native worker read its own state dir and said "no registered copies"
	// right after mutation-copy registered one in the orchestrator's.
	sd := registryDestination(env)
	if sd == "" {
		sd = core.StateDir(ctx, env, cwd)
	}
	// Incorporating the queue writes the registry: a read-only run lists
	// what is registered and leaves the queue in place (R404 F1).
	if !core.Nowrite(env) {
		incorporatePendingCopies("copies", sd, env, cwd)
	}
	rows, err := core.ReadCopies(sd)
	if err != nil {
		core.DieFriction(fmt.Sprintf("copies: cannot read the copy registry (%v)", err), 4, frictionLogPath, "copies")
	}
	if len(rows) == 0 {
		// An empty registry says so, apart from a silent failure (G3).
		_, _ = fmt.Fprintln(platform.Stdout, "no registered copies")
		return 0
	}
	now := platform.Now()
	for _, row := range rows {
		_, _ = fmt.Fprintf(platform.Stdout, "%s  %s  %s  %s\n", row.Path, row.Owner, humanAge(copyAge(row, now)), copyRowState(row, sd, env, svc))
	}
	return 0
}

// Ownership of a recorded terminal is three-valued. live: a successful
// machine-wide listing holds the address. absent: a successful listing does
// not hold it, or the line records no terminal at all. unknown: the listing
// failed or is not valid, so nothing is proven. Only absent may make a line
// an orphan; unknown is the "unverified" state, which gc never acts on.
const (
	terminalLive    = "live"
	terminalAbsent  = "absent"
	terminalUnknown = "unknown"
	// stateUnverified is the state word of a line whose owning terminal
	// could not be checked; copies and gc print it, and gc --yes keeps the
	// line (the copy on disk, the process running).
	stateUnverified = "unverified"
)

// copyRowState is the state of a registry line: missing when the path is
// gone, owned when the owner is a live roster agent, orphan otherwise (the
// owner is "-", is not in the roster, or is gone). An owner Herdr cannot
// answer for stays owned: gc must not drop a copy it cannot prove orphaned.
// On the native transport a line with owner "-" and a recorded terminal
// (a live caller outside the roster registered it) is owned while that
// terminal is live, unverified when the listing cannot say, and an orphan
// only when the listing proves the terminal absent; its age decides
// nothing. The legacy transport does not read the recorded terminal.
func copyRowState(row core.CopyRow, sd string, env platform.Env, svc transport.Services) string {
	state, _ := copyRowOwnerState(row, sd, env, svc)
	return state
}

// copyRowOwnerState is copyRowState plus the roster owner's state from the
// same single read ("" when the owner was not read): gc's in-use line uses
// it without a second liveness read (SOH-416, R575).
//
// A path that cannot be read is not missing: gc would drop the line, and
// with it the protection of a copy below a closed folder.
func copyRowOwnerState(row core.CopyRow, sd string, env platform.Env, svc transport.Services) (string, string) {
	if _, err := os.Stat(row.Path); err != nil && pathAbsent(err) {
		return "missing", ""
	}
	if row.Owner != "-" && core.RosterLine(sd, row.Owner) != "" {
		if owner := readState(svc, row.Owner, transport.Call{Timeout: herdr.Timeout}).State; owner != "gone" {
			return "owned", owner
		}
	}
	if row.Owner == "-" && env.Get("SOHO_TRANSPORT") == "hc" {
		switch terminalOwnership(svc, row.Pane) {
		case terminalLive:
			return "owned", ""
		case terminalUnknown:
			return stateUnverified, ""
		}
	}
	return "orphan", ""
}

// gcProcState classifies one process line for gc: owned (running, the
// owner is a live roster agent - the copies' rule, never touched), owned
// (running, the owner is "-" and the line's registered pane is still alive
// in the machine-wide pane list - the orchestrator's own line), unverified
// (running, the owner is "-" and the pane list cannot be read or is not
// valid: nothing proves the terminal gone, so gc never stops it), orphan
// (running, the owner is not live - or a "-" line whose pane the successful
// list lacks, or that records no pane), or gone/reused (any owner: --yes
// drops the line, and a reused pid is never signalled).
func gcProcState(row core.ProcRow, sd string, env platform.Env, svc transport.Services) string {
	if st := core.ProcRowState(row, env); st != "running" {
		return st
	}
	if row.Owner != "-" && core.RosterLine(sd, row.Owner) != "" && readState(svc, row.Owner, transport.Call{Timeout: herdr.Timeout}).State != "gone" {
		return "owned"
	}
	if row.Owner == "-" {
		switch terminalOwnership(svc, row.Pane) {
		case terminalLive:
			return "owned"
		case terminalUnknown:
			return stateUnverified
		}
	}
	return "orphan"
}

// terminalOwnership is the check of a recorded terminal address against the
// transport's machine-wide listing: live when the successful listing holds
// it, absent when the successful listing lacks it (or the line records no
// terminal: an older version, "-"), unknown when the read fails or the
// reply is not valid, and unknown, without reading the listing, for the
// recorded literal "unverified" (a registration that could not identify its
// terminal).
func terminalOwnership(svc transport.Services, pane string) string {
	if pane == registrantUnverifiedPane {
		// A registration whose terminal could not be identified: nothing
		// proves it gone, so gc never removes or stops the row.
		return terminalUnknown
	}
	if pane == "" || pane == "-" {
		return terminalAbsent
	}
	if svc.Window == nil {
		return terminalUnknown
	}
	rep := svc.Window.ListPanes(context.Background(), transport.Scope{All: true}, transport.Call{Timeout: herdr.Timeout})
	if rep.Err != nil || !rep.Valid {
		return terminalUnknown
	}
	for _, view := range rep.Value {
		if view.PaneID == pane {
			return terminalLive
		}
	}
	return terminalAbsent
}

// gcOrphanProcs is the dry-run list: the running lines gc would stop.
func gcOrphanProcs(rows []core.ProcRow, sd string, env platform.Env, svc transport.Services) []core.ProcRow {
	out := []core.ProcRow{}
	for _, row := range rows {
		if gcProcState(row, sd, env, svc) == "orphan" {
			out = append(out, row)
		}
	}
	return out
}

// gcProcsInState is the running lines gcProcState classifies as state.
func gcProcsInState(rows []core.ProcRow, state, sd string, env platform.Env, svc transport.Services) []core.ProcRow {
	out := []core.ProcRow{}
	for _, row := range rows {
		if gcProcState(row, sd, env, svc) == state {
			out = append(out, row)
		}
	}
	return out
}

// gcUnverifiedHeader opens the block of lines gc keeps because the terminal
// that owns them could not be checked.
const gcUnverifiedHeader = "unverified (kept: the terminal that owns them could not be checked):"

// gcPrintUnverified lists the lines gc does not touch because their
// owning terminal is unverified: copies first, then running processes. It
// prints nothing when there are none.
func gcPrintUnverified(copies []gcCandidate, procs []core.ProcRow) {
	if len(copies) == 0 && len(procs) == 0 {
		return
	}
	now := platform.Now()
	_, _ = fmt.Fprintln(platform.Stdout, gcUnverifiedHeader)
	for _, c := range copies {
		_, _ = fmt.Fprintf(platform.Stdout, "copy %s  %s  %s\n", c.path, c.owner, humanAge(c.age))
	}
	for _, row := range procs {
		_, _ = fmt.Fprintf(platform.Stdout, "process %d  %s  %s  %s\n", row.Pid, row.Name, row.Owner, humanAge(procAge(row, now)))
	}
}

// gcProjectOrphans is gc's read of the unregistered orphan processes of
// the project (procs' block). Windows detects none, with no line; a read
// that failed is a warning on stderr and lists none.
func gcProjectOrphans(sd string, procRows []core.ProcRow, env platform.Env, cwd string) []projectOrphan {
	orphans, err := projectOrphans(sd, procRows, env, cwd)
	if err != nil {
		if !errors.Is(err, platform.ErrOrphansNotDetected) {
			_, _ = fmt.Fprintf(platform.Stderr, "gc: could not list the unregistered processes (%v)\n", err)
		}
		return nil
	}
	return orphans
}

// gcOrphanWouldStop is the age gate of a stoppable orphan: its start is
// at least threshold ago.
func gcOrphanWouldStop(orphan projectOrphan, threshold time.Duration, now time.Time) bool {
	return orphan.stoppable() && orphan.age(now) >= threshold
}

func gcOrphansWouldStop(orphans []projectOrphan, threshold time.Duration, now time.Time) bool {
	for _, orphan := range orphans {
		if gcOrphanWouldStop(orphan, threshold, now) {
			return true
		}
	}
	return false
}

// gcPrintOrphanProcs prints "would stop <line>" only for stoppable
// processes past --older-than, followed by the flag that stops them.
// Nothing to show prints nothing.
func gcPrintOrphanProcs(orphans []projectOrphan, threshold time.Duration, now time.Time) {
	lines := []string{}
	for _, orphan := range orphans {
		if gcOrphanWouldStop(orphan, threshold, now) {
			lines = append(lines, "would stop "+orphan.line(now))
		}
	}
	if len(lines) == 0 {
		return
	}
	_, _ = fmt.Fprintln(platform.Stdout, orphanHeader)
	for _, line := range lines {
		_, _ = fmt.Fprintln(platform.Stdout, line)
	}
	_, _ = fmt.Fprintln(platform.Stdout, "run 'soho gc --yes --include-unregistered-procs' to stop them")
}

// gcStopOrphanProcs is --include-unregistered-procs --yes: each stoppable
// orphan past --older-than is stopped through core.StopUnregisteredProc,
// which re-reads the start identity and the cwd (orphanStill) before each
// signal round and keeps a process that changed; scratch, root and
// worktree processes are omitted. It returns how many were stopped.
func gcStopOrphanProcs(orphans []projectOrphan, threshold time.Duration, now time.Time, env platform.Env) int {
	header := false
	stopped := 0
	for _, orphan := range orphans {
		if !gcOrphanWouldStop(orphan, threshold, now) {
			continue
		}
		if !header {
			_, _ = fmt.Fprintln(platform.Stdout, orphanHeader)
			header = true
		}
		res := core.StopUnregisteredProc(orphan.Pid, orphan.Name, orphanStill(orphan, env), env)
		if res.Line != "" {
			_, _ = fmt.Fprintln(platform.Stdout, res.Line)
		}
		if res.Err != nil {
			core.Warn(fmt.Sprintf("gc: could not stop process %d (%v)", orphan.Pid, res.Err), frictionLogPath, "gc")
			continue
		}
		if res.Stopped {
			stopped++
		}
	}
	return stopped
}

// copyTaskColumns are the task and report columns of a new registry line:
// the task_report and current of the owner's task pointer, or "-" without
// an owner or a pointer.
func copyTaskColumns(sd, owner string) (string, string) {
	if owner == "" || owner == "-" {
		return "-", "-"
	}
	pointer := taskreport.ReadTaskReportPointer(sd, owner)
	if pointer == nil {
		return "-", "-"
	}
	task, _ := pointer.Get("task_report")
	current, _ := pointer.Get("current")
	return dashIfBlank(task.(string)), dashIfBlank(current.(string))
}

func dashIfBlank(value string) string {
	if value == "" {
		return "-"
	}
	return value
}

// gcIdleOwnerMark closes the dry-run line of a copy of a live owner that gc
// offers because the owner is idle and its tasks are closed.
const gcIdleOwnerMark = "(idle owner, task closed)"

// gcIdleOwnerChanged is the kept-line cause when the owner's state or task
// pointer changed between the listing and the removal.
const gcIdleOwnerChanged = "the owner's state or task changed"

// gcIdleClosed is what gc saw when it offered a live owner's copy: the
// owner's state and its current task pointer, compared again before the
// removal.
type gcIdleClosed struct {
	state   string
	task    string
	current string
}

// gcIdleOwnerCopy decides whether gc offers the copy of a live owner: the
// owner is in the roster and idle or done; the line carries the task and
// report it was registered under (never a line from an earlier binary) and
// that report is a non-empty file; the owner's current task is closed too
// (its current report is a non-empty file); and both the line's created and
// the newest modification of any entry of the copy, symlinks not followed,
// are at least threshold old. ok is false when any of them fails.
func gcIdleOwnerCopy(row core.CopyRow, sd string, svc transport.Services, now time.Time, threshold time.Duration) (gcIdleClosed, bool) {
	if row.Owner == "-" || core.RosterLine(sd, row.Owner) == "" {
		return gcIdleClosed{}, false
	}
	if row.Task == "" || row.Task == "-" || row.Report == "" || row.Report == "-" {
		return gcIdleClosed{}, false
	}
	if copyAge(row, now) < threshold {
		return gcIdleClosed{}, false
	}
	state := readState(svc, row.Owner, transport.Call{Timeout: herdr.Timeout}).State
	if state != "idle" && state != "done" {
		return gcIdleClosed{}, false
	}
	if !nonEmptyFile(row.Report) {
		return gcIdleClosed{}, false
	}
	task, current := copyTaskColumns(sd, row.Owner)
	if current == "-" || !nonEmptyFile(current) {
		return gcIdleClosed{}, false
	}
	newest, ok := newestModification(row.Path)
	if !ok || now.Sub(newest) < threshold {
		return gcIdleClosed{}, false
	}
	return gcIdleClosed{state: state, task: task, current: current}, true
}

// gcIdleOwnerStillClosed re-reads the owner's state and task pointer right
// before the removal: the copy goes only when the rule still holds and
// neither the state nor the pointer changed since gc offered it.
func gcIdleOwnerStillClosed(row core.CopyRow, seen gcIdleClosed, sd string, svc transport.Services, now time.Time, threshold time.Duration) bool {
	fresh, ok := gcIdleOwnerCopy(row, sd, svc, now, threshold)
	return ok && fresh == seen
}

// sameCopyLine is true when two registry lines of a copy agree on path,
// owner, pane, created, task and report.
func sameCopyLine(a, b core.CopyRow) bool {
	return a.Path == b.Path && a.Owner == b.Owner && a.Pane == b.Pane && a.Created == b.Created && a.Task == b.Task && a.Report == b.Report
}

// gcCurrentCopyLine is the registry line of path as copies.tsv holds it
// now; ok is false when the line is gone or the registry cannot be read.
func gcCurrentCopyLine(sd, path string) (core.CopyRow, bool) {
	rows, err := core.ReadCopies(sd)
	if err != nil {
		return core.CopyRow{}, false
	}
	for _, row := range rows {
		if row.Path == path {
			return row, true
		}
	}
	return core.CopyRow{}, false
}

// gcIdleSectionHook runs right after gcDiscardIdleOwnerCopy takes the
// registry lock; tests change the owner's task or the copy there, or try
// the lock, to prove what the section reads and that it holds the lock.
var gcIdleSectionHook func(path string)

// gcRemoveIdleOwnerCopy removes the copy of a live, idle owner that gc
// offered. The slow re-reads run first, outside the registry lock: the
// idle rule again (herdr's state for the owner, the reports and the walk of
// the copy's tree), which must give what gc saw at the listing. Then
// gcDiscardIdleOwnerCopy takes the copy out of the registry under the lock,
// with file operations only, and the renamed directory is removed after
// the lock is released. A removal that fails leaves the discard directory,
// with its kept line (gcDiscardLeft). It reports whether the copy was
// removed.
func gcRemoveIdleOwnerCopy(cand gcCandidate, sd string, env platform.Env, svc transport.Services, cwd string, threshold time.Duration) bool {
	if !gcIdleOwnerStillClosed(cand.row, *cand.idle, sd, svc, platform.Now(), threshold) {
		_, _ = fmt.Fprintf(platform.Stdout, "kept %s (%s)\n", cand.path, gcIdleOwnerChanged)
		return false
	}
	discard := gcDiscardIdleOwnerCopy(cand, sd, env, cwd)
	if discard == "" {
		return false
	}
	resolved, parentInfo, cause := checkedCopyFor(discard, env, cwd, cand.allowEmptyGit)
	if cause != "" {
		gcDiscardLeft(discard, cause, env, cwd)
		return false
	}
	held, guardErr := copyDeletionGuardFor(discard, cand.owner, sd, env, cwd, cand.allowEmptyGit)
	if guardErr != nil {
		core.DieFriction(fmt.Sprintf("%s: kept: %v", discard, guardErr), 4, frictionLogPath, "gc")
	}
	if held != "" {
		_, _ = fmt.Fprintf(platform.Stderr, "%s: kept: %s; %s\n", discard, held, discardNext(discard, env, cwd))
		return false
	}
	// The copy moved to its discard name after the first check (the
	// registry section above): a core started in between reads here and
	// keeps the copy, left at the discard (SOH-865 F5).
	if scan := liveHerdrCoreScan(resolved); scan.kept() {
		clearRemovingClaim(sd, discard)
		gcDiscardLeft(discard, scan.keptLine(resolved), env, cwd)
		return false
	}
	if err := removeCopy(resolved, parentInfo, removalGate{sd: sd, env: env, cwd: cwd, owner: cand.owner, allowEmptyGit: cand.allowEmptyGit, remap: remapRenamed(cand.path, discard)}); err != nil {
		var nested *nestedKeepError
		if errors.As(err, &nested) {
			switch nested.kind {
			case keptByRead:
				core.DieFriction(fmt.Sprintf("%s: kept: %s", discard, nested.cause), 4, frictionLogPath, "gc")
			case keptByGuard:
				_, _ = fmt.Fprintf(platform.Stderr, "%s: kept: %s; %s\n", discard, nested.cause, discardNext(discard, env, cwd))
			default:
				gcDiscardLeft(discard, nested.cause, env, cwd)
			}
			return false
		}
		gcDiscardLeft(discard, copyErrorCause(err), env, cwd)
		return false
	}
	removePrepareLogForRoot(sd, env, cand.path)
	_, _ = fmt.Fprintf(platform.Stdout, "removed %s  %s\n", cand.path, cand.size)
	return true
}

// gcDiscardIdleOwnerCopy is the section under the copies.tsv lock
// (core.LockCopies, the lock copies add takes through UpsertCopies), file
// operations only, in this order: the line copies.tsv holds now must be the
// one gc listed; the owner's task pointer (task_report and current) must
// still be what gc saw, with a non-empty current report; the copy, checked
// again (decision 7), is renamed beside itself to a discard name
// (renameToDiscard); and its line leaves the registry. Any change keeps the
// copy and its line. A copies add of the same path waits for the section,
// then finds no directory. It returns the discard's path, or "" when the
// copy stays.
func gcDiscardIdleOwnerCopy(cand gcCandidate, sd string, env platform.Env, cwd string) string {
	unlock, err := core.LockCopies(sd)
	if err != nil {
		var locked *core.CopiesLockedError
		if errors.As(err, &locked) {
			core.DieFriction(err.Error(), 4, frictionLogPath, "gc")
		}
		core.DieFriction(fmt.Sprintf("gc: could not take the copy registry lock (%v)", err), 4, frictionLogPath, "gc")
	}
	defer unlock()
	if gcIdleSectionHook != nil {
		gcIdleSectionHook(cand.path)
	}
	current, ok := gcCurrentCopyLine(sd, cand.path)
	if !ok || !sameCopyLine(current, cand.row) {
		_, _ = fmt.Fprintf(platform.Stdout, "kept %s (%s)\n", cand.path, gcIdleOwnerChanged)
		return ""
	}
	if task, report := copyTaskColumns(sd, cand.row.Owner); task != cand.idle.task || report != cand.idle.current || !nonEmptyFile(report) {
		_, _ = fmt.Fprintf(platform.Stdout, "kept %s (%s)\n", cand.path, gcIdleOwnerChanged)
		return ""
	}
	resolved, parentInfo, cause := checkedCopyFor(cand.path, env, cwd, cand.allowEmptyGit)
	if cause != "" {
		gcKeptGuardLine(cand.path, cause)
		return ""
	}
	held, guardErr := copyDeletionGuardFor(cand.path, cand.owner, sd, env, cwd, cand.allowEmptyGit)
	if guardErr != nil {
		core.DieFriction(fmt.Sprintf("%s: kept: %v", cand.path, guardErr), 4, frictionLogPath, "gc")
	}
	if held != "" {
		_, _ = fmt.Fprintf(platform.Stderr, "%s: kept: %s\n", cand.path, held)
		return ""
	}
	discard, err := renameToDiscard(resolved, parentInfo)
	if err != nil {
		keptCopyError(cand.path, err)
		return ""
	}
	// The tree moved to its discard name: from here the removal claims the
	// discard itself (SOH-865 slice 2), so a registration spelled through
	// the discard fails like one inside the original path, and the phase
	// two of the removal finds the claim it must keep on.
	if err := claimRemovingHeld(sd, discard, env); err != nil {
		if restoreErr := restoreDiscard(discard, resolved, parentInfo); restoreErr != nil {
			gcDiscardLeft(discard, "removal claim failed; restore failed: "+restoreErr.Error(), env, cwd)
		}
		keptCopyError(cand.path, err)
		return ""
	}
	if err := core.DropCopiesLinesHeld(sd, map[string]bool{cand.path: true}); err != nil {
		core.DieFriction(fmt.Sprintf("gc: cannot update the copy registry (%v)", err), 4, frictionLogPath, "gc")
	}
	return discard
}

// gcDiscardLeft prints the kept line of a discard whose removal failed,
// with what becomes of it.
func gcDiscardLeft(discard, cause string, env platform.Env, cwd string) {
	_, _ = fmt.Fprintf(platform.Stdout, "kept %s (%s; %s)\n", discard, cause, discardNext(discard, env, cwd))
}

// discardNext says what becomes of a discard that stays, so a worker does
// not try to register or release it again (SOH-921). It has no registry
// line, so only the block of the unregistered copies (gcUnregistered) can
// offer it again: a soho-mutation-* directory directly below TMPDIR or
// copies_dir, removed by --include-unregistered past --older-than when its
// marker names this project and no live terminal. gc never lists any other
// discard, and the line says so instead of promising it.
func discardNext(discard string, env platform.Env, cwd string) string {
	if gcUnregisteredOffers(discard, env, cwd) {
		return "nothing else to do now: the orchestrator's 'soho gc --yes --include-unregistered' removes it once it is older than --older-than and the terminal that made it is gone"
	}
	return "nothing else to do now: soho gc does not list it, so name it in the report and the orchestrator removes it by hand"
}

// gcUnregisteredOffers reports whether gcUnregistered lists path, while it
// is not registered, as a copy of this project: a soho-mutation-* name
// directly below a configured scan directory with this project's marker.
func gcUnregisteredOffers(path string, env platform.Env, cwd string) bool {
	if !strings.HasPrefix(filepath.Base(path), "soho-mutation-") {
		return false
	}
	dir := filepath.Dir(path)
	found := false
	for _, scanDir := range mutationCopyScanDirs(env, cwd) {
		resolved, err := filepath.EvalSymlinks(scanDir)
		if dir == filepath.Clean(scanDir) || (err == nil && dir == resolved) {
			found = true
			break
		}
	}
	if !found {
		return false
	}
	current := ""
	if project, err := gitCommonDirResolved(cwd, env); err == nil {
		current = project
	}
	return copyOrigin(path, current) == originThisProject
}

func nonEmptyFile(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.Mode().IsRegular() && info.Size() > 0
}

// newestModification is the newest mtime of the copy root and every entry
// below it, read without following symlinks. ok is false when the walk
// fails anywhere, so an unreadable copy never reads as old.
func newestModification(root string) (time.Time, bool) {
	var newest time.Time
	err := filepath.WalkDir(root, func(_ string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		if info.ModTime().After(newest) {
			newest = info.ModTime()
		}
		return nil
	})
	return newest, err == nil
}

// copyAge is how long the copy has existed; an unparseable or future created
// reads as 0, so gc never treats an unknown age as old.
func copyAge(row core.CopyRow, now time.Time) time.Duration {
	created, err := time.Parse(copiesTimeLayout, row.Created)
	if err != nil {
		return 0
	}
	age := now.Sub(created)
	if age < 0 {
		return 0
	}
	return age
}

// copiesAdd registers a copy made by hand (a reviewer's copy or the
// orchestrator's own) with origin add.
func copiesAdd(argv []string, ctx *core.Config, env platform.Env, cwd string) int {
	var path, agent string
	agentSeen := false
	for i := 0; i < len(argv); i++ {
		arg := argv[i]
		if arg == "--agent" {
			if agentSeen || i+1 >= len(argv) || argv[i+1] == "" {
				return copiesAddUsageError()
			}
			agent = argv[i+1]
			agentSeen = true
			i++
			continue
		}
		if strings.HasPrefix(arg, "-") {
			return copiesAddUsageError()
		}
		if path != "" {
			return copiesAddUsageError()
		}
		path = arg
	}
	if path == "" {
		return copiesAddUsageError()
	}
	if cause := copyRefusal(path, env, cwd); cause != "" {
		_, _ = fmt.Fprintf(platform.Stderr, "copies add: refusing '%s': %s\n", path, cause)
		return 2
	}
	resolved, err := filepath.EvalSymlinks(path)
	if err == nil && isDiscardName(resolved) {
		_, _ = fmt.Fprintf(platform.Stderr, "copies add: refusing '%s': it is what a removal left behind, not a copy; %s\n", path, discardNext(resolved, env, cwd))
		return 2
	}
	if err != nil || !isExistingDir(resolved) {
		_, _ = fmt.Fprintf(platform.Stderr, "copies add: refusing '%s': not an existing directory\n", path)
		return 2
	}
	sd := registryDestination(env)
	if sd == "" {
		sd = core.StateDir(ctx, env, cwd)
	}
	incorporatePendingCopies("copies add", sd, env, cwd)
	pane, lookupFailed := registrantPane(env)
	caller, _ := registrantFromEnv(sd, env, pane, lookupFailed)
	owner := "-"
	if agentSeen {
		line := core.RosterLine(sd, agent)
		if line == "" {
			core.DieFriction(fmt.Sprintf("copies add: agent '%s' is not in the roster (state dir: %s)", agent, sd), 3, frictionLogPath, "copies")
		}
		owner = agent
		if fields := strings.Split(line, "\t"); len(fields) > 1 && fields[1] != "" {
			pane = fields[1]
		}
		pane = registrantPaneOrUnknown(pane, lookupFailed)
	} else {
		owner, pane = registrantFromEnv(sd, env, pane, lookupFailed)
	}
	task, report := copyTaskColumns(sd, owner)
	if warning := copiesAddNestedWarning(sd, resolved); warning != "" {
		core.Warn(warning, frictionLogPath, "copies")
	}
	row := core.CopyRow{Path: resolved, Owner: owner, Pane: pane, Created: core.FrictionISO(platform.Now()), Source: "-", Origin: "add", Task: task, Report: report}
	if err := upsertCopies(sd, row); err != nil {
		var removing *core.CopiesRemovingError
		if errors.As(err, &removing) {
			// A removal path claims its copy and every registration inside
			// it while the claim is live (SOH-865 slice 2): the same
			// refusal line and exit code as the path checks above.
			_, _ = fmt.Fprintf(platform.Stderr, "copies add: refusing '%s': %s\n", path, removing.Cause)
			return 2
		}
		if err = queueCopy("copies add", sd, row, err, env); err == nil {
			finishCopiesAdd(sd, owner, caller, pane, resolved, env)
			return 0
		}
		var locked *core.CopiesLockedError
		if errors.As(err, &locked) {
			core.DieFriction(err.Error(), 4, frictionLogPath, "copies")
		}
		core.DieFriction(fmt.Sprintf("copies add: could not register '%s' (%v)", path, err), 4, frictionLogPath, "copies")
	}
	finishCopiesAdd(sd, owner, caller, pane, resolved, env)
	return 0
}

const liveCopyWarningThreshold = 3

// warnLiveCopies is advisory; an unreadable registry does not block registration.
func warnLiveCopies(sd, owner, caller string, env platform.Env) {
	if owner == "" || owner == "-" || owner != caller {
		return
	}
	rows, err := core.ReadCopies(sd)
	if err != nil {
		return
	}
	pending := core.PendingCopiesFor(sd, filepath.Base(sd), env)
	paths := map[string]bool{}
	for _, row := range append(rows, pending...) {
		if row.Owner == owner && isRealDir(row.Path) {
			paths[row.Path] = true
		}
	}
	if len(paths) < liveCopyWarningThreshold {
		return
	}
	ordered := make([]string, 0, len(paths))
	for path := range paths {
		ordered = append(ordered, path)
	}
	sort.Strings(ordered)
	_, _ = fmt.Fprintf(platform.Stderr, "warning: %d registered copies held by %s:\n", len(ordered), owner)
	sizer := copySizer{}
	for _, path := range ordered {
		_, _ = fmt.Fprintf(platform.Stderr, "  %s  %s\n", path, sizer.size(path))
	}
	_, _ = fmt.Fprintln(platform.Stderr, "release superseded copies from outside them: soho copies release <path>")
}

// isRealDir is true for a directory that is not reached through a final
// symlink: a registered path replaced by a link is not a live copy.
func isRealDir(path string) bool {
	info, err := os.Lstat(path)
	return err == nil && info.IsDir()
}

// copiesAddNestedWarning uses one registry snapshot for this advisory check;
// registration still follows its usual locked upsert, even if the scan fails.
func copiesAddNestedWarning(sd, parent string) string {
	rows, err := core.ReadCopies(sd)
	if err != nil {
		return ""
	}
	var children []string
	for _, row := range rows {
		child, err := filepath.EvalSymlinks(row.Path)
		if err == nil && strictlyInside(parent, child) {
			children = append(children, child)
		}
	}
	if len(children) == 0 {
		return ""
	}
	inner := children[0]
	if len(children) > 1 {
		inner += fmt.Sprintf(" (+%d more)", len(children)-1)
	}
	other := ""
	if hasOtherEntries(parent, children[0]) {
		other = " (and other entries)"
	}
	return fmt.Sprintf("copies add: %s contains the registered copy %s%s; release removes all of %s, logs included. Register only the copy, or release with --keep-copies to keep it", parent, inner, other, parent)
}

// strictlyInside is inside without equality: the relative path must name a
// descendant, so a spelling of parent itself (a UNC volume in another case
// on Windows, where Rel folds case) never counts as a child.
func strictlyInside(parent, child string) bool {
	relative, err := filepath.Rel(parent, child)
	return err == nil && relative != "." && inside(parent, child)
}

// hasOtherEntries reports whether a directory on the way from parent down to
// child, parent included and child excluded, holds anything besides the next
// step toward child. Each directory on that path holds that step, so reading
// two entries of each one decides it: the work is bounded by the depth, not
// by how wide the directories are, and child itself is never opened. A
// directory that cannot be read counts as holding other entries.
func hasOtherEntries(parent, child string) bool {
	relative, err := filepath.Rel(parent, child)
	if err != nil {
		return true
	}
	dir := parent
	for _, step := range strings.Split(relative, string(filepath.Separator)) {
		f, err := os.Open(dir)
		if err != nil {
			return true
		}
		entries, _ := f.ReadDir(2)
		_ = f.Close()
		if len(entries) != 1 {
			return true
		}
		dir = filepath.Join(dir, step)
	}
	return false
}

func copiesAddUsageError() int {
	_, _ = fmt.Fprintf(platform.Stderr, "soho: %s\n", copiesUsage)
	return 2
}

func isExistingDir(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.IsDir()
}

// gcCandidate is one registry line gc may act on: an orphan old enough, a
// copy of an idle owner whose tasks are closed (idle, with what gc saw), or
// a missing line that only leaves the registry.
type gcCandidate struct {
	path    string
	owner   string
	age     time.Duration
	size    core.CopySize
	missing bool
	row     core.CopyRow
	idle    *gcIdleClosed
	// allowEmptyGit lets the guard pass an empty .git (gcAllowEmptyGit);
	// every gc site that decides on this candidate reads it.
	allowEmptyGit bool
}

// gcUnregisteredCopy is a soho-mutation-* directory below TMPDIR that
// the registry does not know, with the class of its origin marker.
type gcUnregisteredCopy struct {
	path   string
	size   core.CopySize
	age    time.Duration
	origin string
}

// gcVolumes takes one before sample per device before any copy removal.
// Only devices with a successful removal are sampled afterward and printed.
// Unknown devices stay separate and produce a not-measured line.
type gcVolumes struct {
	byPath map[string]*gcVolume
	order  []*gcVolume
}

type gcVolume struct {
	removedParent string
	before, after int64
	ok            bool
}

func gcMeasureVolumes(paths []string) *gcVolumes {
	v := &gcVolumes{byPath: map[string]*gcVolume{}}
	byDevice := map[string]*gcVolume{}
	for _, path := range paths {
		if path == "" {
			continue
		}
		parent := filepath.Dir(path)
		device, known := platform.DiskDevice(path)
		volume := byDevice[device]
		if !known || volume == nil {
			volume = &gcVolume{}
			if known {
				volume.before, _, volume.ok = platform.DiskFree(parent)
				byDevice[device] = volume
			}
			v.order = append(v.order, volume)
		}
		v.byPath[path] = volume
	}
	return v
}

func (v *gcVolumes) removed(path string) {
	if volume := v.byPath[path]; volume != nil && volume.removedParent == "" {
		volume.removedParent = filepath.Dir(path)
	}
}

func (v *gcVolumes) finish() {
	for _, volume := range v.order {
		if volume.removedParent != "" {
			after, _, ok := platform.DiskFree(volume.removedParent)
			volume.after, volume.ok = after, volume.ok && ok
		}
	}
}

// printsAny reports whether print writes a line: some copy left the disk
// of a sampled (or unknown) device.
func (v *gcVolumes) printsAny() bool {
	for _, volume := range v.order {
		if volume.removedParent != "" {
			return true
		}
	}
	return false
}

func (v *gcVolumes) print() {
	for _, volume := range v.order {
		if volume.removedParent == "" {
			continue
		}
		if !volume.ok {
			_, _ = fmt.Fprintf(platform.Stdout, "volume free: not measured on %s\n", volume.removedParent)
			continue
		}
		delta, sign := volume.after-volume.before, "+"
		if delta < 0 {
			delta, sign = -delta, "-"
		}
		_, _ = fmt.Fprintf(platform.Stdout, "volume free: %s -> %s (%s%s, includes other processes' activity) on %s\n", humanSize(volume.before), humanSize(volume.after), sign, humanSize(delta), volume.removedParent)
	}
}

// cmdGc lists the orphan copies the registry holds (dry run), or removes the
// ones at least --older-than hours old. Unregistered mutation copies are
// always listed in their own block and are only removed with
// --include-unregistered --yes. Unregistered orphan processes of the
// project are listed in their own block and only stopped with
// --include-unregistered-procs --yes.
func cmdGc(argv []string, ctx *core.Config, env platform.Env, cwd string) int {
	svc := backend.New(env)
	yes, verbose, includeUnregistered, includeProcs := false, false, false, false
	hours := "2"
	for i := 0; i < len(argv); i++ {
		arg := argv[i]
		switch arg {
		case "--yes":
			yes = true
		case "--verbose":
			verbose = true
		case "--include-unregistered":
			includeUnregistered = true
		case "--include-unregistered-procs":
			includeProcs = true
		case "--older-than":
			if i+1 >= len(argv) || argv[i+1] == "" {
				return gcUsageError()
			}
			hours = argv[i+1]
			i++
		default:
			return gcUsageError()
		}
	}
	thresholdHours, err := parseGcHours(hours)
	if err != nil {
		_, _ = fmt.Fprintf(platform.Stderr, "soho: gc: --older-than expects a non-negative integer (%s)\n", hours)
		return 2
	}
	sd := core.StateDir(ctx, env, cwd)
	// SOH-435: the caller's orphan worker terminals (native Core only;
	// empty on the legacy transport), listed below and, with --yes,
	// closed when registered and idle or done.
	workerTerminals := doctor.OrphanWorkerTerminals(ctx, svc, env, cwd)
	// The pressure line goes out first, on every run (stdout): the s85
	// warning text when the disk or the swap passed the configured limits
	// (same keys, defaults and strictness), or a "none" line with the
	// measured values; a metric that could not be measured shows as
	// "<metric> not measured". No throttle, no stamp.
	_, _ = fmt.Fprintln(platform.Stdout, gcPressureLine(ctx, env, sd))
	// The registry sweep (SOH-581b): a tmp.tsv or worktrees.tsv line whose
	// path is gone leaves the registry; the step reports or drops it, never
	// changes gc's exit code, and its count of reported/dropped lines keeps
	// the closing lines below honest. The read-only gate skips it.
	registryActivity := gcRegistryLines(sd, cwd, env, yes)
	// The collection step (SOH-581): registered worktrees and task
	// directories soho can prove finished are listed or removed here;
	// it never changes gc's exit code, and its count keeps the closing
	// lines below honest, as the registry sweep's does.
	collectActivity := gcCollect(sd, cwd, env, svc, yes)
	snapshotActivity := sweepReviewSnapshots(sd, yes, env, cwd)
	incorporatePendingCopies("gc", sd, env, cwd)
	incorporatePendingProcs("gc", sd, env)
	rows, err := core.ReadCopies(sd)
	if err != nil {
		core.DieFriction(fmt.Sprintf("gc: cannot read the copy registry (%v)", err), 4, frictionLogPath, "gc")
	}
	procRows, err := core.ReadProcs(sd)
	if err != nil {
		core.DieFriction(fmt.Sprintf("gc: cannot read the process registry (%v)", err), 4, frictionLogPath, "gc")
	}
	now := platform.Now()
	threshold := time.Duration(thresholdHours) * time.Hour

	// One machine-wide listing serves every copy and process line of this
	// read. It runs at the first line that needs it, after the registries and
	// the markers were read, so a terminal that a line names is never newer
	// than the listing.
	listed := listTerminalsOnce(svc, env)
	unregistered := gcUnregistered(env, rows, now, threshold, cwd, listed)

	candidates := []gcCandidate{}
	unverifiedCopies := []gcCandidate{}
	ownedLines := []string{}
	holders := gcTerminals{env: env, known: map[string]*callerTerminal{}}
	inUseCount := 0
	for _, row := range rows {
		rowState, ownerState := copyRowOwnerState(row, sd, env, listed)
		switch rowState {
		case stateUnverified:
			// Its owning terminal could not be checked: never a candidate,
			// whatever its age; listed apart.
			unverifiedCopies = append(unverifiedCopies, gcCandidate{path: row.Path, owner: row.Owner, age: copyAge(row, now)})
		case "missing":
			candidates = append(candidates, gcCandidate{path: row.Path, owner: row.Owner, age: copyAge(row, now), missing: true})
		case "orphan":
			age := copyAge(row, now)
			if age >= threshold {
				candidates = append(candidates, gcCandidate{path: row.Path, owner: row.Owner, age: age, row: row, allowEmptyGit: gcAllowEmptyGit(row, rows)})
			}
		case "owned":
			// A live owner's copy is offered only when the owner is idle
			// and the copy's task and its current one are closed.
			if seen, ok := gcIdleOwnerCopy(row, sd, svc, now, threshold); ok {
				candidates = append(candidates, gcCandidate{path: row.Path, owner: row.Owner, age: copyAge(row, now), row: row, idle: &seen, allowEmptyGit: gcAllowEmptyGit(row, rows)})
			} else if ownerState == "working" {
				// The in-use line names the copies of working owners, from
				// the classification read above: no second liveness read,
				// so the reads that decide removal stay as on main (R575).
				// No size measure.
				inUseCount++
			} else if row.Owner == "-" {
				ownedLines = append(ownedLines, gcOwnedLine(row, holders.terminal(row.Pane)))
			}
		}
		// the other owned lines are never touched
	}
	guarded := map[string][]string{}
	for _, cand := range candidates {
		if cand.missing {
			continue
		}
		if _, _, cause := checkedCopyFor(cand.path, env, cwd, cand.allowEmptyGit); cause != "" {
			continue
		}
		held, guardErr := copyDeletionGuardsFor(cand.path, cand.owner, sd, env, cwd, cand.allowEmptyGit)
		if guardErr != nil {
			_, _ = fmt.Fprintf(platform.Stderr, "%s: kept: %v\n", cand.path, guardErr)
			return 4
		}
		guarded[cand.path] = held
	}
	orphanProcs := gcProjectOrphans(sd, procRows, env, cwd)
	// Worker-exit roots are scanned with the same reads: darwin/linux only,
	// under the /tmp literal, and measured before anything is printed or
	// removed. Windows and every other platform scan nothing.
	sizes := newGcMeasure()
	defer func() { sizes.cancel() }()
	parents := core.CopyParents(env, listed)
	for _, line := range gcLowDiskLines(ctx, sd, rows, env, cwd, now, sizes, parents) {
		_, _ = fmt.Fprintln(platform.Stdout, line)
	}
	workerExitRoots := gcWorkerExitScan(svc, env, now)
	workerExitPaths := make([]string, len(workerExitRoots))
	for i := range workerExitRoots {
		workerExitPaths[i] = workerExitRoots[i].path
	}
	sizes.copies(workerExitPaths, func(i int, size core.CopySize) { workerExitRoots[i].size = size })

	candidatePaths := make([]string, len(candidates))
	measureCount := len(unregistered)
	for i, cand := range candidates {
		if !cand.missing {
			candidatePaths[i] = cand.path
			measureCount++
		}
	}
	unregisteredPaths := make([]string, len(unregistered))
	for i, entry := range unregistered {
		unregisteredPaths[i] = entry.path
	}
	if measureCount >= 20 {
		_, _ = fmt.Fprintf(platform.Stderr, "gc: measuring the size of %d copies; each line appears as soon as its copy is measured\n", measureCount)
	}

	total := core.CopySize{}
	keptCount := 0
	printKept := func() {
		if keptCount > 0 {
			// Copy candidates only: a refused snapshot row has its own line
			// above and is not counted here.
			noun := "copies"
			if keptCount == 1 {
				noun = "copy"
			}
			_, _ = fmt.Fprintf(platform.Stdout, "kept: %d %s not removed (listed above)\n", keptCount, noun)
		}
	}
	// The in-use line follows the kept line in both modes: it names the
	// owned rows the liveness rule kept out of the candidate list, without
	// measuring them or changing which rows gc removes.
	printInUse := func() {
		for _, line := range ownedLines {
			_, _ = fmt.Fprintln(platform.Stdout, line)
		}
		if inUseCount == 0 {
			return
		}
		noun := "copies"
		if inUseCount == 1 {
			noun = "copy"
		}
		_, _ = fmt.Fprintf(platform.Stdout, "in use: %d %s held by working agents (soho copies lists them)\n", inUseCount, noun)
	}
	if !yes {
		// Orphan processes: the running lines whose owner is not a live
		// roster agent (the copies' rule). Gone and reused lines are not
		// listed; --yes drops them with a note. Processes of live owners
		// are never candidates.
		orphan := gcOrphanProcs(procRows, sd, env, listed)
		unverifiedProcs := gcProcsInState(procRows, stateUnverified, sd, env, listed)
		// Nothing to remove or stop: only the line itself, no total and no
		// hint (G1). Registry activity counts: the sweep's own lines above
		// are work gc did, so the closing line would contradict them.
		if !snapshotActivity && registryActivity == 0 && collectActivity == 0 && len(candidates) == 0 && len(unregistered) == 0 && len(orphan) == 0 && len(workerExitRoots) == 0 && len(workerTerminals) == 0 && !gcOrphansWouldStop(orphanProcs, threshold, now) {
			_, _ = fmt.Fprintln(platform.Stdout, "nothing to remove")
			printInUse()
			gcPrintOrphanProcs(orphanProcs, threshold, now)
			gcPrintUnverified(unverifiedCopies, unverifiedProcs)
			return 0
		}
		removable := 0
		dropLines := 0
		// SOH-399: the preview walks the candidates in the order --yes
		// removes them, keeping the paths already planned for removal; a
		// later candidate's guard ignores a blocker among them. A blocker
		// from the snapshot sweep is not modelled that way: its kept line
		// says it depends on that earlier removal.
		plannedRemovals := []string{}
		plannedSnapshots := gcPlannedSnapshotPaths(sd, env, cwd)
		if len(candidates) > 0 {
			sizes.copies(candidatePaths, func(i int, size core.CopySize) {
				cand := candidates[i]
				cand.size = size
				if held := guarded[cand.path]; len(held) > 0 {
					// Every blocker counts: a candidate is promised only
					// when each one is planned for an earlier removal.
					if blocker, depends := gcPreviewBlocker(held, plannedRemovals, plannedSnapshots); blocker != "" {
						_, _ = fmt.Fprintf(platform.Stdout, "%s: kept: %s\n", cand.path, blocker)
						keptCount++
						return
					} else if depends {
						_, _ = fmt.Fprintf(platform.Stdout, "kept %s (%s)\n", cand.path, gcDependsCause)
						keptCount++
						return
					}
				}
				// The same guard the removal phase runs (checkedCopyFor): a
				// copy it refuses is a kept line, not a promise.
				if !cand.missing {
					if _, _, cause := checkedCopyFor(cand.path, env, cwd, cand.allowEmptyGit); cause != "" {
						gcKeptGuardLine(cand.path, cause)
						keptCount++
						return
					}
					// The same live-core checks the removal phase runs
					// (SOH-865 F4): the preview promises nothing --yes
					// keeps.
					if scan := liveHerdrCoreScan(cand.path); scan.kept() {
						_, _ = fmt.Fprintf(platform.Stdout, "%s: kept: %s\n", cand.path, scan.keptLine(cand.path))
						keptCount++
						return
					}
					if cause := liveNestedCoreKept(cand.path, rows, nil); cause != "" {
						_, _ = fmt.Fprintf(platform.Stdout, "%s: kept: %s\n", cand.path, cause)
						keptCount++
						return
					}
				} else {
					dropLines++
					plannedRemovals = append(plannedRemovals, cand.path)
					_, _ = fmt.Fprintf(platform.Stdout, "would drop the line of %s (already gone from disk)\n", cand.path)
					return
				}
				removable++
				plannedRemovals = append(plannedRemovals, cand.path)
				total = total.Add(size)
				if cand.idle != nil {
					_, _ = fmt.Fprintf(platform.Stdout, "would remove %s  %s  %s  %s  %s\n", cand.path, cand.size, cand.owner, humanAge(cand.age), gcIdleOwnerMark)
					return
				}
				_, _ = fmt.Fprintf(platform.Stdout, "would remove %s  %s  %s  %s\n", cand.path, cand.size, cand.owner, humanAge(cand.age))
			})
		}
		for _, root := range workerExitRoots {
			_, _ = fmt.Fprintf(platform.Stdout, "would remove %s  %s  %s  worker-exit root (%s)\n", root.path, root.size, humanAge(root.age), root.rule)
			total = total.Add(root.size)
		}
		if removable > 0 || len(workerExitRoots) > 0 {
			// The total counts only what --yes removes from disk, copies
			// and worker-exit roots alike. The hint goes out for removals
			// and for lines to drop.
			_, _ = fmt.Fprintf(platform.Stdout, "total: %s\n", total)
		}
		if removable > 0 || dropLines > 0 || len(workerExitRoots) > 0 {
			_, _ = fmt.Fprintln(platform.Stdout, "run 'soho gc --yes' to remove them")
		}
		printKept()
		printInUse()
		if len(unregistered) > 0 {
			_, _ = fmt.Fprintln(platform.Stdout, gcUnregisteredHeader)
			listing := gcUnregisteredListing{verbose: verbose, parents: parents}
			eligible := false
			sizes.copies(unregisteredPaths, func(i int, size core.CopySize) {
				entry := unregistered[i]
				if entry.origin == originThisProject {
					if _, _, cause := checkedCopy(entry.path, env, cwd); cause != "" {
						gcKeptGuardLine(entry.path, cause)
						return
					}
					held, err := copyDeletionGuardsFor(entry.path, "", sd, env, cwd, false)
					if err != nil {
						_, _ = fmt.Fprintf(platform.Stdout, "%s: kept: %v\n", entry.path, err)
						return
					}
					if len(held) > 0 {
						// Every blocker counts: an entry is eligible only
						// when each one is planned for an earlier removal.
						if blocker, depends := gcPreviewBlocker(held, plannedRemovals, plannedSnapshots); blocker != "" {
							_, _ = fmt.Fprintf(platform.Stdout, "%s: kept: %s\n", entry.path, blocker)
							return
						} else if depends {
							_, _ = fmt.Fprintf(platform.Stdout, "kept %s (%s)\n", entry.path, gcDependsCause)
							return
						}
					}
					// The same live-core checks the removal phase runs
					// (SOH-865 F4).
					if scan := liveHerdrCoreScan(entry.path); scan.kept() {
						_, _ = fmt.Fprintf(platform.Stdout, "%s: kept: %s\n", entry.path, scan.keptLine(entry.path))
						return
					}
					if cause := liveNestedCoreKept(entry.path, rows, nil); cause != "" {
						_, _ = fmt.Fprintf(platform.Stdout, "%s: kept: %s\n", entry.path, cause)
						return
					}
					eligible = true
					plannedRemovals = append(plannedRemovals, entry.path)
				}
				listing.print(entry, size)
			})
			listing.summary()
			if len(candidates) == 0 {
				// Only unregistered copies: name the flag that actually removes
				// them, but only when gc may remove at least one of them (this
				// project's); otherwise say what gc will not touch.
				if eligible {
					_, _ = fmt.Fprintln(platform.Stdout, "run 'soho gc --yes --include-unregistered' to remove the unregistered ones")
				} else if !unregisteredHasThisProject(unregistered) {
					_, _ = fmt.Fprintln(platform.Stdout, "the unregistered copies belong to another project or have no origin marker; gc does not remove them (check each one and remove it by hand)")
				}
			}
		}
		if len(orphan) > 0 {
			now := platform.Now()
			_, _ = fmt.Fprintln(platform.Stdout, "orphan processes:")
			for _, row := range orphan {
				_, _ = fmt.Fprintf(platform.Stdout, "%d  %s  %s  %s\n", row.Pid, row.Name, row.Owner, humanAge(procAge(row, now)))
			}
			if len(candidates) == 0 {
				_, _ = fmt.Fprintln(platform.Stdout, "run 'soho gc --yes' to stop them")
			}
		}
		gcPrintOrphanProcs(orphanProcs, threshold, now)
		gcPrintWorkerTerminals(workerTerminals)
		gcPrintUnverified(unverifiedCopies, unverifiedProcs)
		return 0
	}

	// Finish every measurement before deleting anything: nested copy paths
	// must retain the sizes they had before the destructive phase.
	sizes.copies(candidatePaths, func(i int, size core.CopySize) { candidates[i].size = size })
	sizes.copies(unregisteredPaths, func(i int, size core.CopySize) { unregistered[i].size = size })

	// The lock gates the destructive phase: without it within the timeout
	// the command exits 4 before deleting anything. The removals then run
	// outside the lock; it is taken again around the re-read and the
	// re-write (DropCopiesLines).
	if unlock, lockErr := core.LockCopies(sd); lockErr != nil {
		var locked *core.CopiesLockedError
		if errors.As(lockErr, &locked) {
			core.DieFriction(lockErr.Error(), 4, frictionLogPath, "gc")
		}
		core.DieFriction(fmt.Sprintf("gc: could not take the copy registry lock (%v)", lockErr), 4, frictionLogPath, "gc")
	} else {
		unlock()
	}

	removedLines := map[string]bool{}
	removedWith := map[string]string{}
	stagedDescendants := map[string]core.CopyRow{}
	// Record containment while both paths still exist; a later missing path
	// alone cannot distinguish this run's removal from an external change.
	descendants := func(parent string) []string {
		info, err := os.Stat(parent)
		if err != nil {
			return nil
		}
		parentCanonical, parentOK := canonicalCopyPath(parent)
		var paths []string
		for _, other := range candidates {
			// Containment by filesystem identity, as the nested live-core
			// check runs it (SOH-865 review round 2 F1): an alias- or
			// case-spelled child leaves the registry with its parent.
			if other.missing || other.path == parent || !nestedCopyInside(parent, parentCanonical, parentOK, other.path) || copyAncestorGuard(other.path, env, cwd) != "" {
				continue
			}
			leaf, err := os.Lstat(other.path)
			resolved, resolveErr := filepath.EvalSymlinks(other.path)
			if err == nil && leaf.IsDir() && leaf.Mode()&os.ModeSymlink == 0 && resolveErr == nil && copyIdentityInside(info, filepath.Dir(resolved)) {
				paths = append(paths, other.path)
			}
		}
		return paths
	}
	markDescendants := func(parent string, paths []string) {
		for _, path := range paths {
			removedWith[path] = parent
		}
	}
	volumePaths := append([]string{}, candidatePaths...)
	if includeUnregistered {
		for _, entry := range unregistered {
			if entry.origin == originThisProject {
				volumePaths = append(volumePaths, entry.path)
			}
		}
	}
	volumes := gcMeasureVolumes(volumePaths)
	freed := core.CopySize{}
	removedAny := false
	removedOnDisk := false
	procsHandled := 0
	unverifiedProcs := []core.ProcRow{}
	for _, cand := range candidates {
		if cand.missing {
			// Nothing is left on disk: the line only leaves the registry.
			removedLines[cand.path] = true
			removedAny = true
			removePrepareLogForRoot(sd, env, cand.path)
			_, _ = fmt.Fprintf(platform.Stdout, "removed %s  %s\n", cand.path, humanSize(0))
			continue
		}
		if ancestor := removedWith[cand.path]; ancestor != "" {
			if _, err := os.Lstat(cand.path); os.IsNotExist(err) {
				stagedDescendants[cand.path] = cand.row
				removedAny = true
				removePrepareLogForRoot(sd, env, cand.path)
				_, _ = fmt.Fprintf(platform.Stdout, "removed %s (with %s)\n", cand.path, ancestor)
				continue
			}
		}
		if cand.idle != nil {
			// A live Herdr Core in the copy (its e2e fake home still
			// listens) keeps it, as a guard-kept copy does: the copy and
			// its line stay, the rest of the run proceeds. A registered
			// copy nested under it is checked too: the recursive removal
			// would delete that core with the parent (SOH-865 F3).
			if scan := liveHerdrCoreScan(cand.path); scan.kept() {
				_, _ = fmt.Fprintf(platform.Stderr, "%s: kept: %s\n", cand.path, scan.keptLine(cand.path))
				keptCount++
				continue
			}
			// The claim makes every registration inside the copy fail from
			// the last nested check on, until the removal finishes or is
			// abandoned (SOH-865 slice 2).
			if err := claimRemoving(sd, cand.path, env); err != nil {
				_, _ = fmt.Fprintf(platform.Stderr, "%s: kept: %v\n", cand.path, err)
				keptCount++
				continue
			}
			if cause := liveNestedCoreKeptFresh(cand.path, sd, rows, nil); cause != "" {
				clearRemovingClaim(sd, cand.path)
				_, _ = fmt.Fprintf(platform.Stderr, "%s: kept: %s\n", cand.path, cause)
				keptCount++
				continue
			}
			children := descendants(cand.path)
			// The line's drop runs in a short section under the registry
			// lock, apart from the batch below.
			if gcRemoveIdleOwnerCopy(cand, sd, env, svc, cwd, threshold) {
				markDescendants(cand.path, children)
				volumes.removed(cand.path)
				removedAny = true
				removedOnDisk = true
				freed = freed.Add(cand.size)
			} else {
				keptCount++
			}
			clearRemovingClaim(sd, cand.path)
			continue
		}
		resolved, parentInfo, cause := checkedCopyFor(cand.path, env, cwd, cand.allowEmptyGit)
		if cause != "" {
			gcKeptGuardLine(cand.path, cause)
			keptCount++
			continue
		}
		held, guardErr := copyDeletionGuardFor(cand.path, cand.owner, sd, env, cwd, cand.allowEmptyGit)
		if guardErr != nil {
			_, _ = fmt.Fprintf(platform.Stderr, "%s: kept: %v\n", cand.path, guardErr)
			return 4
		}
		if held != "" {
			_, _ = fmt.Fprintf(platform.Stderr, "%s: kept: %s\n", cand.path, held)
			continue
		}
		if scan := liveHerdrCoreScan(cand.path); scan.kept() {
			_, _ = fmt.Fprintf(platform.Stderr, "%s: kept: %s\n", cand.path, scan.keptLine(cand.path))
			continue
		}
		// The claim makes every registration inside the copy fail from the
		// last nested check on, until the removal finishes or is abandoned
		// (SOH-865 slice 2).
		if err := claimRemoving(sd, cand.path, env); err != nil {
			_, _ = fmt.Fprintf(platform.Stderr, "%s: kept: %v\n", cand.path, err)
			keptCount++
			continue
		}
		if cause := liveNestedCoreKeptFresh(cand.path, sd, rows, nil); cause != "" {
			clearRemovingClaim(sd, cand.path)
			_, _ = fmt.Fprintf(platform.Stderr, "%s: kept: %s\n", cand.path, cause)
			continue
		}
		children := descendants(cand.path)
		if err := removeCopy(resolved, parentInfo, removalGate{sd: sd, snapshot: rows, env: env, cwd: cwd, owner: cand.owner, allowEmptyGit: cand.allowEmptyGit}); err != nil {
			var nested *nestedKeepError
			if errors.As(err, &nested) {
				if nested.kind == keptByPath {
					gcKeptGuardLine(cand.path, nested.cause)
				} else {
					_, _ = fmt.Fprintf(platform.Stderr, "%s: kept: %s\n", cand.path, nested.cause)
				}
				if nested.kind == keptByRead {
					return 4
				}
				if nested.kind == keptByGate || nested.kind == keptByPath {
					keptCount++
				}
				continue
			}
			keptCopyError(cand.path, err)
			keptCount++
			continue
		}
		removedLines[cand.path] = true
		markDescendants(cand.path, children)
		volumes.removed(cand.path)
		removedAny = true
		removedOnDisk = true
		freed = freed.Add(cand.size)
		removePrepareLogForRoot(sd, env, cand.path)
		_, _ = fmt.Fprintf(platform.Stdout, "removed %s  %s\n", cand.path, cand.size)
	}
	if len(removedLines) > 0 || len(stagedDescendants) > 0 {
		if gcBeforeBatchHook != nil {
			gcBeforeBatchHook()
		}
		if err := core.DropCopiesLinesConditional(sd, removedLines, stagedDescendants); err != nil {
			var locked *core.CopiesLockedError
			if errors.As(err, &locked) {
				core.DieFriction(err.Error(), 4, frictionLogPath, "gc")
			}
			core.DieFriction(fmt.Sprintf("gc: cannot update the copy registry (%v)", err), 4, frictionLogPath, "gc")
		}
	}
	// Worker-exit roots run under the same lock gate as the copies above:
	// each removed root is proved again at removal, the freed total sums
	// them, and the launch index entries naming a removed root are pruned
	// after the removals, with the registry's error pattern.
	removedWorkerExitRoots := []string{}
	for _, root := range workerExitRoots {
		if err := gcWorkerExitRemove(root, env); err != nil {
			_, _ = fmt.Fprintf(platform.Stdout, "kept %s (%s)\n", root.path, gcWorkerExitCause(err))
			continue
		}
		removedAny = true
		removedOnDisk = true
		freed = freed.Add(root.size)
		removedWorkerExitRoots = append(removedWorkerExitRoots, root.path)
		_, _ = fmt.Fprintf(platform.Stdout, "removed %s  %s\n", root.path, root.size)
	}
	if len(removedWorkerExitRoots) > 0 {
		if err := gcWorkerExitPruneIndex(sd, removedWorkerExitRoots); err != nil {
			core.DieFriction(fmt.Sprintf("gc: cannot prune the worker-exit launch index (%v)", err), 4, frictionLogPath, "gc")
		}
	}
	if len(unregistered) > 0 {
		_, _ = fmt.Fprintln(platform.Stdout, gcUnregisteredHeader)
		if includeUnregistered {
			for _, entry := range unregistered {
				// Only this project's unregistered copies are removal
				// candidates; the others stay, with the reason in the line.
				if entry.origin != originThisProject {
					_, _ = fmt.Fprintf(platform.Stdout, "kept %s (%s)\n", entry.path, entry.origin)
					keptCount++
					continue
				}
				resolved, parentInfo, cause := checkedCopy(entry.path, env, cwd)
				if cause != "" {
					gcKeptGuardLine(entry.path, cause)
					keptCount++
					continue
				}
				held, guardErr := copyDeletionGuard(entry.path, "", sd, env, cwd)
				if guardErr != nil {
					_, _ = fmt.Fprintf(platform.Stderr, "%s: kept: %v\n", entry.path, guardErr)
					return 4
				}
				if held != "" {
					_, _ = fmt.Fprintf(platform.Stderr, "%s: kept: %s\n", entry.path, held)
					continue
				}
				if scan := liveHerdrCoreScan(entry.path); scan.kept() {
					_, _ = fmt.Fprintf(platform.Stderr, "%s: kept: %s\n", entry.path, scan.keptLine(entry.path))
					continue
				}
				// The claim makes every registration inside the copy fail
				// from the last nested check on, until the removal finishes
				// or is abandoned (SOH-865 slice 2).
				if err := claimRemoving(sd, entry.path, env); err != nil {
					_, _ = fmt.Fprintf(platform.Stderr, "%s: kept: %v\n", entry.path, err)
					keptCount++
					continue
				}
				if cause := liveNestedCoreKeptFresh(entry.path, sd, rows, nil); cause != "" {
					clearRemovingClaim(sd, entry.path)
					_, _ = fmt.Fprintf(platform.Stderr, "%s: kept: %s\n", entry.path, cause)
					continue
				}
				if err := removeCopy(resolved, parentInfo, removalGate{sd: sd, snapshot: rows, env: env, cwd: cwd}); err != nil {
					var nested *nestedKeepError
					if errors.As(err, &nested) {
						if nested.kind == keptByPath {
							gcKeptGuardLine(entry.path, nested.cause)
						} else {
							_, _ = fmt.Fprintf(platform.Stderr, "%s: kept: %s\n", entry.path, nested.cause)
						}
						if nested.kind == keptByRead {
							return 4
						}
						if nested.kind == keptByGate || nested.kind == keptByPath {
							keptCount++
						}
						continue
					}
					keptCopyError(entry.path, err)
					keptCount++
					continue
				}
				removedAny = true
				removedOnDisk = true
				volumes.removed(entry.path)
				freed = freed.Add(entry.size)
				removePrepareLogForRoot(sd, env, entry.path)
				_, _ = fmt.Fprintf(platform.Stdout, "removed %s  %s\n", entry.path, entry.size)
			}
		} else {
			listing := gcUnregisteredListing{verbose: verbose, parents: parents}
			for _, entry := range unregistered {
				listing.print(entry, entry.size)
			}
			listing.summary()
		}
	}
	printKept()
	printInUse()
	volumes.finish()
	// Processes: stop the running orphan lines (no age limit) and drop the
	// gone/reused ones, whatever their owner. The lock gates the phase: a
	// held lock exits 4 before any process is stopped (s92); the stops run
	// outside it, the re-read of the registry under it.
	if len(procRows) > 0 {
		cands := procRows
		if unlock, lockErr := core.LockProcs(sd); lockErr != nil {
			var locked *core.RegistryLockedError
			if errors.As(lockErr, &locked) {
				core.DieFriction(lockErr.Error(), 4, frictionLogPath, "gc")
			}
			core.DieFriction(fmt.Sprintf("gc: could not take the process registry lock (%v)", lockErr), 4, frictionLogPath, "gc")
		} else {
			if fresh, err := core.ReadProcs(sd); err == nil {
				cands = fresh
			}
			unlock()
		}
		// These lines were read again, so they get a listing of their own.
		listed := listTerminalsOnce(svc, env)
		for _, row := range cands {
			// Owned lines are never touched, and an unverified one (its
			// terminal could not be checked) is kept and listed: only a
			// successful listing that lacks the terminal makes it an orphan.
			switch gcProcState(row, sd, env, listed) {
			case "owned":
				continue
			case stateUnverified:
				unverifiedProcs = append(unverifiedProcs, row)
				continue
			}
			res := core.StopProcRow(sd, row, env)
			if res.Line != "" {
				_, _ = fmt.Fprintln(platform.Stdout, res.Line)
			}
			if res.Err != nil {
				core.Warn(fmt.Sprintf("gc: could not stop process %d (%v); the registry line was kept", row.Pid, res.Err), frictionLogPath, "gc")
				continue
			}
			if res.Dropped {
				procsHandled++
			}
		}
	}
	orphansStopped := 0
	if includeProcs {
		orphansStopped = gcStopOrphanProcs(orphanProcs, threshold, now, env)
	} else {
		gcPrintOrphanProcs(orphanProcs, threshold, now)
	}
	if removedAny {
		if volumes.printsAny() {
			volumes.print()
			_, _ = fmt.Fprintf(platform.Stdout, "copies removed: %s (logical size)\n", freed)
		} else if !removedOnDisk {
			// Only registry lines whose copies were already gone: no
			// volume line follows, so none is promised.
			_, _ = fmt.Fprintf(platform.Stdout, "freed: %s (the copies were already gone from disk)\n", freed)
		} else {
			_, _ = fmt.Fprintf(platform.Stdout, "freed: %s\n", freed)
		}
	}
	if procsHandled > 0 {
		_, _ = fmt.Fprintf(platform.Stdout, "process lines handled: %d\n", procsHandled)
	}
	workersClosed := gcCloseWorkerTerminals(ctx, workerTerminals, env, cwd, svc)
	if !snapshotActivity && registryActivity == 0 && collectActivity == 0 && !removedAny && procsHandled == 0 && orphansStopped == 0 && workersClosed == 0 {
		// --yes with nothing removed or stopped: the dry run's closing line.
		// Registry activity counts, as in the dry run.
		_, _ = fmt.Fprintln(platform.Stdout, "nothing to remove")
	}
	gcPrintUnverified(unverifiedCopies, unverifiedProcs)
	return 0
}

// gcPressure*Key/Default are the s85 limits (internal/core/pressure.go):
// same keys and defaults, read the same way; only the presentation differs
// (stdout, printed on every run, no throttle, no stamp).
const (
	gcPressureDiskKey     = "pressure_disk_free_percent"
	gcPressureSwapKey     = "pressure_swap_percent"
	gcPressureDiskDefault = 15
	gcPressureSwapDefault = 80
)

// gcPressureDecimalRE mirrors the s85 validity check (core's decimalRE): a
// non-negative decimal integer is the only accepted shape.
var gcPressureDecimalRE = regexp.MustCompile(`^[0-9]+$`)

// gcPressureLine renders the gc pressure line from the s85 measurements
// (platform.DiskFree/platform.SwapUsage). A metric contributes the s85
// warning part when its configured limit passed (0 disables it), shows its
// measured value on the "none" line, and shows as "<metric> not measured"
// when it could not be measured.
func gcPressureLine(ctx *core.Config, env platform.Env, stateDir string) string {
	diskLimit := gcPressureThreshold(ctx, gcPressureDiskKey, gcPressureDiskDefault, env)
	diskFloor := core.PressureDiskFloor(ctx, env, false)
	swapLimit := gcPressureThreshold(ctx, gcPressureSwapKey, gcPressureSwapDefault, env)

	diskMeasured := false
	diskPct := int64(0)
	diskPart := ""
	if free, total, ok := platform.DiskFree(stateDir); ok && total > 0 {
		diskMeasured = true
		diskPct = free * 100 / total
		if core.DiskUnderPressure(free, diskPct, diskLimit, diskFloor) {
			diskPart = fmt.Sprintf("disk %s has %d%% free (%s of %s)", stateDir, diskPct, platform.HumanSize(free), platform.HumanSize(total))
		}
	}
	swapMeasured := false
	swapPct := int64(0)
	swapPart := ""
	if used, total, ok := platform.SwapUsage(env); ok && total > 0 {
		swapMeasured = true
		swapPct = used * 100 / total
		if swapLimit > 0 && swapPct > int64(swapLimit) {
			swapPart = fmt.Sprintf("swap %d%% used (%s of %s)", swapPct, platform.HumanSize(used), platform.HumanSize(total))
		}
	}

	if diskPart != "" || swapPart != "" {
		// The s85 warning line; a metric that could not be measured is
		// named as "<metric> not measured" (a measured metric that is not
		// under pressure, or one whose limit is 0, stays out of the line).
		parts := []string{}
		if diskPart != "" {
			parts = append(parts, diskPart)
		} else if !diskMeasured {
			parts = append(parts, "disk not measured")
		}
		if swapPart != "" {
			parts = append(parts, swapPart)
		} else if !swapMeasured {
			parts = append(parts, "swap not measured")
		}
		return "resource pressure: " + strings.Join(parts, "; ") + "; run 'soho gc' and close idle panes before opening more"
	}
	if !diskMeasured && !swapMeasured {
		return "resource pressure: not measured (disk not measured, swap not measured)"
	}
	diskText, swapText := "disk not measured", "swap not measured"
	if diskMeasured {
		diskText = fmt.Sprintf("disk %d%% free, limit off", diskPct)
		if diskLimit > 0 {
			floorText := "off"
			if diskFloor > 0 {
				floorText = fmt.Sprintf("%d GiB", diskFloor/(1024*1024*1024))
			}
			diskText = fmt.Sprintf("disk %d%% free, limit %d%% / %s", diskPct, diskLimit, floorText)
		}
	}
	if swapMeasured {
		swapText = fmt.Sprintf("swap %d%% used, limit off", swapPct)
		if swapLimit > 0 {
			swapText = fmt.Sprintf("swap %d%% used, limit %d%%", swapPct, swapLimit)
		}
	}
	return fmt.Sprintf("resource pressure: not detected (%s; %s)", diskText, swapText)
}

// gcPressureThreshold reads the key through the usual layers (env override
// included), exactly like the s85 pressureThreshold: only a non-negative
// decimal integer is valid, anything else falls back to the default with
// the s85 warning line, so only 0 turns a metric off.
func gcPressureThreshold(ctx *core.Config, key string, limit int, env platform.Env) int {
	raw := core.Cfg(ctx, key, strconv.Itoa(limit), env)
	if gcPressureDecimalRE.MatchString(raw) {
		if value, err := strconv.Atoi(raw); err == nil {
			return value
		}
	}
	_, _ = fmt.Fprintf(platform.Stderr, "soho: warning: invalid value '%s' for %s; using the default %d\n", raw, key, limit)
	return limit
}

// gcUnregisteredListing streams visible rows and summarizes other projects.
type gcUnregisteredListing struct {
	verbose bool
	count   int
	size    core.CopySize
	// parents answers the parent of a terminal for the owner fields.
	parents func(string) string
}

func (listing *gcUnregisteredListing) print(entry gcUnregisteredCopy, size core.CopySize) {
	if !listing.verbose && strings.HasPrefix(entry.origin, originOtherProject) {
		listing.count++
		listing.size = listing.size.Add(size)
		return
	}
	owner := ""
	if strings.HasPrefix(entry.origin, originOtherProject) {
		fields := core.ReadCopyOwner(entry.path, nil)
		fields.Parent = listing.parents(fields.Terminal)
		owner = "  " + fields.Fields()
	}
	_, _ = fmt.Fprintf(platform.Stdout, "%s  %s  %s  %s%s\n", core.PrintableText(entry.path), size, humanAge(entry.age), entry.origin, owner)
}

func (listing *gcUnregisteredListing) summary() {
	if listing.count == 0 {
		return
	}
	noun, verb := "copies", "are"
	if listing.count == 1 {
		noun, verb = "copy", "is"
	}
	_, _ = fmt.Fprintf(platform.Stdout, "%d unregistered %s of other projects (%s) %s not listed; 'soho gc --verbose' lists them\n", listing.count, noun, listing.size, verb)
}

// unregisteredHasThisProject reports whether the marker of at least one
// unregistered copy names the current project, a copy kept for its live
// terminal included.
func unregisteredHasThisProject(entries []gcUnregisteredCopy) bool {
	for _, entry := range entries {
		if strings.HasPrefix(entry.origin, originThisProject) {
			return true
		}
	}
	return false
}

// The origin classes of an unregistered mutation copy.
const (
	originThisProject  = "this project"
	originNoMarker     = "no origin marker"
	originOtherProject = "another project: "
)

// originMarkerPath is the marker beside a copy: the copy's path with the
// .soho-origin suffix.
func originMarkerPath(copyPath string) string {
	return copyPath + ".soho-origin"
}

// readOriginMarker reads the marker beside a copy. It is valid only when it
// is a regular file (not a symlink) holding the three lines project=,
// source= and created= in that order, with non-empty project and source
// values, and at most one worker=, terminal= and workspace= line after them
// (the earlier three-line form and the later attribution forms all read);
// anything else — missing, unreadable or malformed — reads as no origin
// marker.
func readOriginMarker(markerPath string) (project, source string, ok bool) {
	return core.ReadCopyOriginMarker(markerPath)
}

// copyOrigin classifies the marker beside an unregistered copy against the
// current project's identity (the gc's cwd's git common dir, "" when the
// cwd is not in a git repository): this project when the marker is valid
// and its project= matches (case-insensitively on Windows), another
// project: <source> when the marker names a different project, and no
// origin marker otherwise. Outside a git repository no copy is this
// project: a valid marker still classifies the copy as another project
// (it names one), and the marker-less reads as no origin marker.
func copyOrigin(copyPath, current string) string {
	project, source, ok := readOriginMarker(originMarkerPath(copyPath))
	if !ok {
		return originNoMarker
	}
	if current != "" && sameOriginProject(project, current) {
		return originThisProject
	}
	return originOtherProject + core.MarkerField(source)
}

func sameOriginProject(marker, current string) bool {
	return core.SameCopyProject(marker, current)
}

// gcUnregistered lists the soho-mutation-* directories directly below
// TMPDIR and copies_dir that are not in the registry and
// whose mtime is older than the threshold, sorted by path. Each entry
// carries the class of the marker beside it, computed against the git
// common dir of cwd (the current project's identity; "" when cwd is not in
// a git repository).
func gcUnregistered(env platform.Env, rows []core.CopyRow, now time.Time, threshold time.Duration, cwd string, svc transport.Services) []gcUnregisteredCopy {
	current := ""
	if project, err := gitCommonDirResolved(cwd, env); err == nil {
		current = project
	}
	entries := core.UnregisteredCopies(mutationCopyScanDirs(env, cwd), rows, now, threshold)
	out := make([]gcUnregisteredCopy, 0, len(entries))
	terminals := make([]string, len(entries))
	for i, entry := range entries {
		origin := copyOrigin(entry.Path, current)
		if marker, ok := core.ReadCopyOriginMarkerFull(originMarkerPath(entry.Path)); ok && origin == originThisProject {
			terminals[i] = marker.Terminal
		}
		out = append(out, gcUnregisteredCopy{path: entry.Path, age: entry.Age, origin: origin})
	}
	// Every marker is read before the first terminal is looked up.
	for i, terminal := range terminals {
		out[i].origin += markerTerminalHolds(terminal, env, svc)
	}
	return out
}

// listTerminalsOnce is svc with a machine-wide terminal listing that runs
// once, at the first use, and answers every later one from memory.
func listTerminalsOnce(svc transport.Services, env platform.Env) transport.Services {
	native := env.Get("SOHO_TRANSPORT") == "hc" && svc.Runtime != nil
	if native {
		svc.Runtime = &onceRuntime{Transport: svc.Runtime}
	}
	if svc.Window != nil {
		window := &onceWindow{Window: svc.Window}
		if native {
			window.terminals = svc.Runtime
		}
		svc.Window = window
	}
	return svc
}

// onceRuntime keeps the machine-wide terminal listing, parents included.
type onceRuntime struct {
	transport.Transport
	all *transport.Reply[[]transport.Terminal]
}

func (r *onceRuntime) List(ctx context.Context, scope transport.Scope, call transport.Call) transport.Reply[[]transport.Terminal] {
	if scope != (transport.Scope{All: true}) {
		return r.Transport.List(ctx, scope, call)
	}
	if r.all == nil {
		reply := r.Transport.List(ctx, scope, call)
		r.all = &reply
	}
	return *r.all
}

// onceWindow keeps the machine-wide pane listing. On native Core terminals
// is set, the panes are the terminals, and both answers come from its one
// listing.
type onceWindow struct {
	transport.Window
	terminals transport.Transport
	all       *transport.Reply[[]transport.View]
}

func (w *onceWindow) ListPanes(ctx context.Context, scope transport.Scope, call transport.Call) transport.Reply[[]transport.View] {
	if scope != (transport.Scope{All: true}) {
		return w.Window.ListPanes(ctx, scope, call)
	}
	if w.all == nil {
		reply := transport.Reply[[]transport.View]{}
		if w.terminals == nil {
			reply = w.Window.ListPanes(ctx, scope, call)
		} else {
			listed := w.terminals.List(ctx, scope, call)
			reply.Err, reply.Valid = listed.Err, listed.Valid
			for _, terminal := range listed.Value {
				reply.Value = append(reply.Value, transport.View{ID: terminal.PaneID, PaneID: terminal.PaneID, WorkspaceID: terminal.WorkspaceID})
			}
		}
		w.all = &reply
	}
	return *w.all
}

// markerTerminalHolds is what a copy of this project adds to its origin on
// native Core when the terminal its marker names is live, or when the
// listing could not say (SOH-921): two sessions of one project have
// different state directories and the same project=, so the copy of a live
// worker of the other session is unregistered here. The longer origin is
// not originThisProject, so gc lists the copy and never removes it. A
// marker without a terminal ("", or the "-" and "unverified" that stand for
// an unidentified one) adds nothing.
func markerTerminalHolds(terminal string, env platform.Env, svc transport.Services) string {
	if env.Get("SOHO_TRANSPORT") != "hc" || terminal == registrantUnverifiedPane {
		return ""
	}
	state := terminalOwnership(svc, terminal)
	terminal = core.MarkerField(terminal)
	switch state {
	case terminalLive:
		return "; its terminal " + terminal + " is live"
	case terminalUnknown:
		return "; its terminal " + terminal + " could not be checked"
	}
	return ""
}

// mutationCopyScanDirs deduplicates aliases so a copy is offered only once.
func mutationCopyScanDirs(env platform.Env, cwd string) []string {
	return core.CopiesScanDirs(env, cwd)
}

func gcUsageError() int {
	_, _ = fmt.Fprintf(platform.Stderr, "soho: %s\n", gcUsage)
	return 2
}

// keptCopyError prints the kept line for a failed removal: the
// "changed after the check" cause when the removal proved the directory
// moved since the check, the error otherwise.
func keptCopyError(path string, err error) {
	_, _ = fmt.Fprintf(platform.Stdout, "kept %s (%s)\n", path, copyErrorCause(err))
}

// gcKeptGuardSuffix is the end of a kept line whose cause is the path
// guard's (the checkCopyPath causes): the copy is the project root or
// inside it (or another protected place), gc never removes it in any mode,
// so the line says how to get rid of it.
const gcKeptGuardSuffix = "; gc never removes it: delete it by hand if it is yours"

// gcKeptGuardLine prints the kept line of a copy the path guard refused:
// the same kept line the removal phase prints, with the suffix above. The
// dry run and --yes both use it, so the preview promises nothing --yes
// will not do. A removal failure (keptCopyError) and the discard line
// (gcDiscardLeft) carry their own causes and keep their own form.
func gcKeptGuardLine(path, cause string) {
	_, _ = fmt.Fprintf(platform.Stdout, "kept %s (%s%s)\n", path, cause, gcKeptGuardSuffix)
}

// gcDependsCause is the kept-line cause of a preview candidate whose
// blocker is removed by an earlier phase the candidate walk does not
// model (the snapshot sweep): --yes rechecks and may remove it, so the
// preview must not promise it the way a modelled planned removal does.
const gcDependsCause = "depends on an earlier removal"

// gcPreviewBlocker decides a preview candidate from every blocker the
// deletion guard returned: it yields the first blocker line that is
// neither planned for an earlier removal nor a planned snapshot
// removal, or, when every remaining blocker is a planned snapshot, the
// depends outcome. An empty line with depends false means every blocker
// is planned, so the candidate falls through to the checks --yes runs
// after those removals (SOH-399 F1).
func gcPreviewBlocker(held []string, plannedRemovals, plannedSnapshots []string) (string, bool) {
	depends := false
	for _, line := range held {
		blocker, isHolds := gcHoldsBlocker(line)
		if !isHolds {
			return line, false
		}
		if gcPathPlanned(blocker, plannedRemovals) {
			continue
		}
		if gcIsPlannedSnapshot(blocker, plannedSnapshots) {
			depends = true
			continue
		}
		return line, false
	}
	return "", depends
}

// gcHoldsBlocker extracts the held path from a deletion-guard held line
// ("holds <path> registered by <owner>").
func gcHoldsBlocker(held string) (string, bool) {
	if !strings.HasPrefix(held, "holds ") {
		return "", false
	}
	rest := held[len("holds "):]
	i := strings.LastIndex(rest, " registered by ")
	if i <= 0 {
		return "", false
	}
	return rest[:i], true
}

// gcPathPlanned reports whether blocker is a path already planned for
// removal, or inside one (SOH-399).
func gcPathPlanned(blocker string, planned []string) bool {
	for _, p := range planned {
		if inside(p, blocker) {
			return true
		}
	}
	return false
}

// gcPlannedSnapshotPaths are the worktree and patch paths of the orphan
// snapshots the gc sweep removes before the candidates (the same
// validation the sweep runs): a candidate held only by one of them
// depends on that earlier removal (SOH-399).
func gcPlannedSnapshotPaths(sd string, env platform.Env, cwd string) []string {
	rows, err := readReviewSnapshots(sd)
	if err != nil {
		return nil
	}
	out := []string{}
	for _, row := range rows {
		if len(row) < 4 || row[0] == "" || core.RosterLine(sd, row[0]) != "" {
			continue
		}
		if _, err := validateReviewSnapshot(sd, row, env, cwd); err != nil {
			continue
		}
		out = append(out, row[1], row[3])
	}
	return out
}

func gcIsPlannedSnapshot(blocker string, planned []string) bool {
	for _, p := range planned {
		if snapshotPathsEqual(blocker, p, runtime.GOOS == "windows") {
			return true
		}
	}
	return false
}

// copyErrorCause is the reason a kept line gives for a failed removal.
func copyErrorCause(err error) string {
	if errors.Is(err, errCopyChanged) {
		return "changed after the check"
	}
	return err.Error()
}

func parseGcHours(value string) (int64, error) {
	if !cleanDaysPattern.MatchString(value) {
		return 0, fmt.Errorf("invalid hour count")
	}
	var n int64
	for _, r := range value {
		n = n*10 + int64(r-'0')
		if n > 1<<60 {
			return 0, fmt.Errorf("hour count too large")
		}
	}
	return n, nil
}

// humanAge renders an age for the copies and gc output: 0m, 3h, 2d.
func humanAge(d time.Duration) string { return core.HumanAge(d) }

// humanSize renders a byte count in base-1024 human units (1.2 GB).
// humanSize is core.HumanSize: the shared byte formatting of the copy and
// gc reports (moved to core so the footprint line of explain and the
// doctor warning format the sizes in one place).
func humanSize(n int64) string { return core.HumanSize(n) }

// copySizeTimeout bounds the walks of one command that measures copies: gc,
// copies add, copies release and mutation-copy.
var copySizeTimeout = 30 * time.Second

// copyMeasure is the walk of every copy measure of these commands, and the
// tests' seam.
var copyMeasure = core.CopiesDirSize

// copySizer measures copies one after another. All its walks together take
// at most copySizeTimeout; the time spent between them does not count, so a
// long removal does not take the measure of the next copy.
type copySizer struct{ spent time.Duration }

func (s *copySizer) size(root string) core.CopySize {
	// The clock starts before the deadline is set, so a walk that used all the
	// time leaves none to the next one.
	start := time.Now()
	ctx, cancel := context.WithTimeout(context.Background(), copySizeTimeout-s.spent)
	defer cancel()
	bytes, whole := copyMeasure(ctx, root)
	s.spent += time.Since(start)
	return core.CopySize{Bytes: bytes, Partial: !whole}
}

// gcMeasure is the measure of one gc run: one deadline for every walk, from
// the first one on, and each copy walked once.
type gcMeasure struct {
	ctx    context.Context
	cancel context.CancelFunc
	known  map[string]core.CopySize
}

func newGcMeasure() *gcMeasure {
	return &gcMeasure{cancel: func() {}, known: map[string]core.CopySize{}}
}

func (m *gcMeasure) deadline() context.Context {
	if m.ctx == nil {
		m.ctx, m.cancel = context.WithTimeout(context.Background(), copySizeTimeout)
	}
	return m.ctx
}

// copies delivers the sizes in input order as each next one is ready. An
// empty path is a registry line without a folder and needs no walk.
func (m *gcMeasure) copies(paths []string, consume func(int, core.CopySize)) {
	walk := make([]string, len(paths))
	for i, path := range paths {
		if _, ok := m.known[path]; !ok {
			walk[i] = path
		}
	}
	core.MeasureCopies(m.deadline(), copyMeasure, walk, func(i int, size core.CopySize) {
		if walk[i] == "" {
			size = m.known[paths[i]]
		}
		consume(i, size)
	})
}

// gcTerminals reads each terminal that a line names once.
type gcTerminals struct {
	env   platform.Env
	known map[string]*callerTerminal
}

// terminal is the address with its creation time, or nil when it cannot be
// read.
func (g gcTerminals) terminal(address string) *callerTerminal {
	if read, ok := g.known[address]; ok {
		return read
	}
	var read *callerTerminal
	if info, err := hcbackend.Inspect(g.env, address); err == nil && info.CreatedMS > 0 {
		read = &callerTerminal{address: info.Address, createdMS: info.CreatedMS}
	}
	g.known[address] = read
	return read
}

// gcOwnedLine is the line of a copy without a worker whose terminal address
// is live. The release command is for the terminal that registered the copy,
// by the rule of copies release itself: when that rule refuses the live
// terminal, the line gives no command. A terminal whose creation cannot be
// read proves nothing against the copy, and the command checks it again.
func gcOwnedLine(row core.CopyRow, holder *callerTerminal) string {
	path, address := core.PrintableText(row.Path), core.PrintableText(row.Pane)
	if holder == nil || holder.registered(row) {
		return fmt.Sprintf("kept %s (its terminal %s is live; from that terminal: %s)", path, address, core.CopyReleaseCommand(row.Path))
	}
	if _, err := time.Parse(copiesTimeLayout, row.Created); err != nil {
		return fmt.Sprintf("kept %s (its terminal %s is live, but its line has no valid date, so soho cannot tell whether that terminal made it)", path, address)
	}
	return fmt.Sprintf("kept %s (its terminal address %s now belongs to a newer terminal)", path, address)
}

// gcLowDiskLines is what gc adds while a disk of the state folder or of the
// copies is under the warning limit: the largest copies of all projects with
// their owners, and the Go build cache. It removes nothing.
func gcLowDiskLines(ctx *core.Config, sd string, rows []core.CopyRow, env platform.Env, cwd string, now time.Time, sizes *gcMeasure, parents func(string) string) []string {
	low := core.CopiesLowDisks(ctx, env, sd)
	if len(low) == 0 {
		return nil
	}
	project, _ := gitCommonDirResolved(cwd, env)
	copies := core.CopiesOnLowDisks(low, mutationCopyScanDirs(env, cwd), rows, project, now)
	lines := core.LowDiskReport(sizes.deadline(), copyMeasure, low, sd, copies, parents, env)
	for _, entry := range copies {
		sizes.known[entry.Path] = entry.Size
	}
	return lines
}

const gitRepositoryCause = "contains a .git (another repository or a worktree)"

// gitRefusal is the .git part of the decision-7 guard. The gc variant passes
// allowEmptyGit only for a registered mutation-copy line; every other caller
// passes false and keeps the main refusal.
func gitRefusal(info os.FileInfo, gitDir string, allowEmptyGit bool) string {
	if allowEmptyGit && info.IsDir() && emptyGitRepository(gitDir) {
		return ""
	}
	return gitRepositoryCause
}

// checkCopyPathFor is checkCopyPath with one gc-only exception: an empty git
// repository does not refuse a registered mutation copy. The body mirrors
// checkCopyPath in one pass; the .git refusal is the only difference, and it
// is shared through gitRefusal. Unregistered copies do not use this variant.
func checkCopyPathFor(path string, env platform.Env, cwd string, allowEmptyGit bool) (string, string) {
	return copyPathCheck(path, env, cwd, allowEmptyGit, false)
}

// copyPathCheck is the body of both. With strict, a .git (or a folder on the
// way to it) that cannot be read refuses the path: not being able to look is
// not the same as finding nothing. The first check of a removal is not
// strict: nothing in a folder that cannot be read can be removed before
// makeCopyFoldersWritable opens it, and the strict check runs right after
// that (removalGate.secondDecision).
func copyPathCheck(path string, env platform.Env, cwd string, allowEmptyGit, strict bool) (string, string) {
	if !filepath.IsAbs(path) {
		return "", "not an absolute path"
	}
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		if !pathAbsent(err) {
			return "", copyPathUnverified
		}
		return "", "does not exist"
	}
	if isFinalSymlink(path) {
		return "", "is a symlink"
	}
	if isFilesystemRoot(resolved) {
		return "", "is the filesystem root"
	}
	if cause := protectedIdentityRefusal(resolved, env, cwd); cause != "" {
		return "", cause
	}
	if home := mutationCopyHome(env); home != "" && (resolved == home || inside(resolved, home)) {
		return "", "is HOME or above it"
	}
	if root := platform.StateProjectRoot(env, cwd); root != "" && (inside(root, resolved) || inside(resolved, root)) {
		return "", "is the project root or inside it"
	}
	nested, unread := nestedCopyDirs(resolved)
	for _, dir := range append([]string{resolved}, nested...) {
		gitDir := filepath.Join(dir, ".git")
		info, err := os.Lstat(gitDir)
		if err == nil && gitRefusal(info, gitDir, allowEmptyGit) != "" {
			return "", gitRepositoryCause
		}
		unread = unread || err != nil && !pathAbsent(err)
	}
	if strict && unread {
		return "", copyPathUnverified
	}
	return resolved, ""
}

const copyPathUnverified = "cannot verify the copy path"

// pathAbsent reports whether an Lstat or Stat error proves that nothing is
// there. Any other error, a folder that cannot be searched above all, proves
// nothing.
func pathAbsent(err error) bool {
	return errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR)
}

// emptyGitRepository reports whether gitDir is the layout git init leaves
// before the first commit: directories only under objects and refs, no
// packed-refs entries, and no symlinks or other files there. Any read error
// refuses. A .git file or symlink never reaches this check.
func emptyGitRepository(gitDir string) bool {
	for _, name := range []string{"objects", "refs"} {
		empty := true
		err := filepath.WalkDir(filepath.Join(gitDir, name), func(_ string, entry fs.DirEntry, walkErr error) error {
			if walkErr != nil {
				return walkErr
			}
			if !entry.IsDir() {
				empty = false
			}
			return nil
		})
		if err != nil || !empty {
			return false
		}
	}
	data, err := os.ReadFile(filepath.Join(gitDir, "packed-refs"))
	if errors.Is(err, fs.ErrNotExist) {
		return true
	}
	if err != nil {
		return false
	}
	for _, line := range strings.Split(string(data), "\n") {
		if strings.TrimSpace(line) == "" || strings.HasPrefix(line, "#") {
			continue
		}
		return false
	}
	return true
}

// gcAllowEmptyGit says whether gc may pass a registry line whose copy holds
// an empty .git (SOH-428): only a mutation-copy line whose copy has a .git
// entry at all (a copy without one never needs the exception, so the live
// guard keeps main's owner rule for it, R594), and only when no other
// registry line lies inside it. gc removes a copy recursively, so a copy
// that contains another registered copy keeps main's guard: the inner copy
// may have history its own guard would keep (R591). Containment is the
// registry text or filesystem identity (copyIdentityInside on the inner
// copy's resolved parent), so a symlink or a different case spelling of the
// same directory is still inside; a copy that cannot be read keeps the guard.
func gcAllowEmptyGit(row core.CopyRow, rows []core.CopyRow) bool {
	if row.Origin != "mutation-copy" {
		return false
	}
	if _, err := os.Lstat(filepath.Join(row.Path, ".git")); err != nil {
		return false
	}
	info, err := os.Stat(row.Path)
	if err != nil {
		return false
	}
	for _, other := range rows {
		if other.Path == row.Path {
			continue
		}
		if inside(row.Path, other.Path) {
			return false
		}
		if resolved, err := filepath.EvalSymlinks(other.Path); err == nil && copyIdentityInside(info, filepath.Dir(resolved)) {
			return false
		}
	}
	return true
}

// checkedCopyFor is checkedCopy with the gc-only empty-git exception. Only
// registry candidates call it (the idle-owner discard included), with
// allowEmptyGit from gcAllowEmptyGit; release and its discard path, copies
// add and the unregistered copies keep using checkedCopy.
func checkedCopyFor(path string, env platform.Env, cwd string, allowEmptyGit bool) (resolved string, parentInfo fs.FileInfo, cause string) {
	resolved, cause = checkCopyPathFor(path, env, cwd, allowEmptyGit)
	if cause != "" {
		return "", nil, cause
	}
	parentInfo, err := statByHandle(filepath.Dir(resolved))
	if err != nil {
		return "", nil, "cannot verify the copy path"
	}
	return resolved, parentInfo, ""
}

// finishCopiesAdd is the shared ending of a written and a queued registration:
// the advisory lines and one stdout confirmation naming the registered path
// and owner (SOH-464). The queue line itself is printed by queueCopy.
func finishCopiesAdd(sd, owner, caller, pane, resolved string, env platform.Env) {
	registrantOwnerlessLine("copies add", owner, pane, "copy", env)
	warnLiveCopies(sd, owner, caller, env)
	_, _ = fmt.Fprintf(platform.Stdout, "copies add: registered %s (owner %s)\n", resolved, owner)
}
