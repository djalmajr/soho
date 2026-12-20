package core

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/djalmajr/soho/internal/backend"
	"github.com/djalmajr/soho/internal/jsonjs"
	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/transport"
)

// copiesHeader is the first line of the per-workspace copy registry,
// copies.tsv. It names only the first six columns: the task and report
// columns follow them unnamed, so an earlier binary, which skips this
// header and keeps the first six fields of a line, reads the file as before.
const copiesHeader = "path\towner\tpane\tcreated\tsource\torigin"

// namedTaskCopiesHeader is the eight-name header an intermediate build
// wrote; the reader skips it, and nothing writes it any more.
const namedTaskCopiesHeader = "path\towner\tpane\tcreated\tsource\torigin\ttask\treport"

const (
	// copiesLockName sits next to the registry: the exclusive creation of
	// this file is the inter-process lock of the registry transactions.
	copiesLockName = "copies.tsv.lock"
	// New lock attempts every 50 ms, for at most CopiesLockTimeout.
	registryLockPoll = 50 * time.Millisecond
	// A lock older than 60 s by mtime is taken as abandoned and removed.
	registryLockStale = 60 * time.Second
)

// CopiesLockTimeout is how long a caller waits for the registry lock before
// giving up (copy and process registries alike). Tests shorten it so they
// never wait the real 10 s.
var CopiesLockTimeout = 10 * time.Second

// RegistryLockedError is the registry lock timeout error; its message is
// the exact text the commands print with exit 4, with the registry name in
// front.
type RegistryLockedError struct {
	Kind string
	Path string
}

func (e *RegistryLockedError) Error() string {
	return fmt.Sprintf("%s: registry is locked by another soho (%s)", e.Kind, e.Path)
}

// CopiesLockedError is the copies flavor of the registry lock error.
type CopiesLockedError = RegistryLockedError

// LockCopies takes the inter-process copies.tsv lock: the exclusive
// creation (O_CREATE|O_EXCL) of copies.tsv.lock next to the registry, with
// the PID and the time inside. It retries every 50 ms until the timeout; a
// lock older than 60 s by mtime is abandoned and taken. It returns the
// unlock function (defer it, it removes the lock) or a *CopiesLockedError.
func LockCopies(stateDir string) (func(), error) {
	return lockRegistry(stateDir, copiesLockName, "copies")
}

// lockRegistry is the shared inter-process registry lock (copies and
// procs): the exclusive file creation next to the registry, with the same
// retry, stale and timeout rules.
func lockRegistry(stateDir, lockName, kind string) (func(), error) {
	lockPath := filepath.Join(stateDir, lockName)
	deadline := time.Now().Add(CopiesLockTimeout)
	for {
		err := takeRegistryLock(lockPath)
		if err == nil {
			return func() { _ = os.Remove(lockPath) }, nil
		}
		// On Windows an exclusive create of a lock file that another
		// process has just removed (its deletion still pending) fails with
		// ERROR_ACCESS_DENIED instead of "exists": that is contention too,
		// retried until the timeout, which then reports this error. The
		// rule is shared with the other soho locks via platform.DeletePending.
		pendingDelete := platform.DeletePending(err, runtime.GOOS)
		if !errors.Is(err, os.ErrExist) && !pendingDelete {
			return nil, err
		}
		if pendingDelete {
			if time.Now().After(deadline) {
				return nil, err
			}
			time.Sleep(registryLockPoll)
			continue
		}
		if held, statErr := os.Stat(lockPath); statErr == nil && time.Since(held.ModTime()) > registryLockStale {
			_ = os.Remove(lockPath)
			continue
		}
		if time.Now().After(deadline) {
			return nil, &RegistryLockedError{Kind: kind, Path: lockPath}
		}
		time.Sleep(registryLockPoll)
	}
}

func takeRegistryLock(path string) error {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	_, _ = fmt.Fprintf(f, "%d %s\n", os.Getpid(), time.Now().UTC().Format(time.RFC3339))
	return f.Close()
}

// CopyRow is one line of copies.tsv: a copy directory and who made it.
type CopyRow struct {
	Path    string // the canonical path
	Owner   string // the roster name, or "-"
	Pane    string // the pane id, or "-"
	Created string // ISO-8601 UTC
	Source  string // the copied origin, or "-"
	Origin  string // "mutation-copy" or "add"
	// Task and Report are the owner's task pointer at registration time
	// (task_report and current), or "-" without an owner or a pointer. A
	// six-column line from an earlier binary reads them as "".
	Task   string
	Report string
}

func (r CopyRow) fields() []string {
	return []string{r.Path, r.Owner, r.Pane, r.Created, r.Source, r.Origin, dashIfEmpty(r.Task), dashIfEmpty(r.Report)}
}

func dashIfEmpty(value string) string {
	if value == "" {
		return "-"
	}
	return value
}

// CopiesFile returns the copy registry path inside the state dir.
func CopiesFile(stateDir string) string { return filepath.Join(stateDir, "copies.tsv") }

// ReadCopies reads the copy registry without the header, in file order. A
// registry that does not exist yet reads as no rows.
func ReadCopies(stateDir string) ([]CopyRow, error) {
	raw, err := platform.ReadTextFile(CopiesFile(stateDir))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return []CopyRow{}, nil
		}
		return nil, err
	}
	return parseCopies(raw)
}

// ReadCopiesLimited reads the copy registry bounded to limit bytes and
// never follows a symlink: a missing registry reads as no rows, while a
// symlink, a non-regular file, an oversize or a malformed registry is an
// error and reads nothing (SOH-430). The opened file must be the entry
// that was checked.
func ReadCopiesLimited(stateDir string, limit int64) ([]CopyRow, error) {
	file := CopiesFile(stateDir)
	info, err := os.Lstat(file)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return []CopyRow{}, nil
		}
		return nil, err
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
		return nil, fmt.Errorf("copies.tsv: %s is not a regular file", file)
	}
	if info.Size() > limit {
		return nil, fmt.Errorf("copies.tsv: %s exceeds the %d-byte cap", file, limit)
	}
	f, err := os.Open(file)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	opened, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !os.SameFile(info, opened) {
		return nil, fmt.Errorf("copies.tsv: %s changed after the check", file)
	}
	data, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, fmt.Errorf("copies.tsv: %s exceeds the %d-byte cap", file, limit)
	}
	return parseCopies(platform.DecodeText(data))
}

func parseCopies(raw string) ([]CopyRow, error) {
	out := []CopyRow{}
	for _, line := range strings.Split(raw, "\n") {
		if line == "" || line == copiesHeader || line == namedTaskCopiesHeader {
			continue
		}
		fields := strings.Split(line, "\t")
		if len(fields) < 6 {
			return nil, fmt.Errorf("copies.tsv: malformed line %q", line)
		}
		row := CopyRow{Path: fields[0], Owner: fields[1], Pane: fields[2], Created: fields[3], Source: fields[4], Origin: fields[5]}
		if len(fields) >= 8 {
			row.Task, row.Report = fields[6], fields[7]
		}
		out = append(out, row)
	}
	return out, nil
}

// WriteCopies rewrites the copy registry atomically (temporary file plus
// rename, like the other state files).
func WriteCopies(stateDir string, rows []CopyRow) error {
	lines := []string{copiesHeader}
	for _, row := range rows {
		lines = append(lines, strings.Join(row.fields(), "\t"))
	}
	return platform.AtomicWrite(CopiesFile(stateDir), strings.Join(lines, "\n")+"\n")
}

// UpsertCopies records row, replacing the line with the same path when it
// exists, so re-registering a path never duplicates it. The whole
// read-modify-write runs under the inter-process registry lock, so two
// concurrent registrations never lose a line. Under the same lock the
// registration is refused when row.Path sits inside a copy a live removal
// claim names (CopiesRemovingError): the claim and the refusal check are
// one section, so a registration can never slip between a removal path's
// last nested check and its recursive removal (SOH-865 slice 2).
func UpsertCopies(stateDir string, row CopyRow) error {
	unlock, err := LockCopies(stateDir)
	if err != nil {
		return err
	}
	defer unlock()
	cause, err := copiesRemovingRefusal(stateDir, row.Path)
	if err != nil {
		return err
	}
	if cause != "" {
		return &CopiesRemovingError{Cause: cause}
	}
	rows, err := ReadCopies(stateDir)
	if err != nil {
		return err
	}
	for i, existing := range rows {
		if existing.Path == row.Path {
			rows[i] = row
			return WriteCopies(stateDir, rows)
		}
	}
	return WriteCopies(stateDir, append(rows, row))
}

// copiesRemovingName is the sidecar beside copies.tsv that records the
// removal claims and the registrations they refused (copies-removing.tsv).
// Its lines are written atomically under the copies registry lock; the
// file is removed when the last claim and refusal leave it.
const copiesRemovingName = "copies-removing.tsv"

const (
	removingKindClaim   = "removing"
	removingKindRefusal = "refused"
)

// RemovingClaim is one live removal claim: a copy a removal path is taking
// out. PID and Started identify the claiming process the way the procs
// registry identifies one (platform.ProcStartIdentity): a claim whose
// process is proved gone, or whose pid reads as another start (a reused
// pid), is stale and never blocks a registration; an unknown read is not
// an absence and keeps the claim.
type RemovingClaim struct {
	Path    string // the copy being removed, in its canonical spelling
	PID     int
	Started string // the claiming process's start identity, "" when unread
}

// RemovingRefusal is a registration a claim refused: Target is the path
// the registration named, Claim the claimed copy it landed inside and At
// the refusal time (ISO-8601 UTC). The removal's last gate keeps the
// parent when a refusal is recorded inside it: the worker is still
// registering there, so the removal is abandoned instead.
type RemovingRefusal struct {
	Target string
	Claim  string
	At     string
}

// RemovingClaimStale reports whether a claim's process is proved gone or
// its pid reads as another start (reused): only those release the claim.
// An unknown read keeps it, as the procs registry keeps a line on one, and
// a claim recorded without a start identity is judged on liveness alone.
// It is the seam the tests swap; the default reads the platform identity.
var RemovingClaimStale = func(pid int, started string) bool {
	identity, _, live := platform.ProcStartIdentity(pid, platform.Env{})
	if live == platform.ProcGone {
		return true
	}
	if live != platform.ProcRunning || started == "" {
		return false
	}
	return !platform.SameStarted(identity, started)
}

// CopiesRemovingFile returns the removing-claims sidecar inside the state
// dir.
func CopiesRemovingFile(stateDir string) string {
	return filepath.Join(stateDir, copiesRemovingName)
}

// CopiesRemovingError is the refusal of a registration inside a copy a
// removal path is taking out, or inside a gc discard name: Cause is the
// line the registration commands print with their refusal exit code.
type CopiesRemovingError struct{ Cause string }

func (e *CopiesRemovingError) Error() string { return e.Cause }

// copiesRemovingRefusal is the registration-side half of the removal
// claim, run under the registry lock by UpsertCopies: it reports the cause
// when target sits inside a live claim's copy, recording the refusal
// against the claim so the removal's last gate can keep the parent. A
// malformed or unreadable sidecar refuses the registration too (fail
// closed, as the registry's own errors do); an empty cause with a nil
// error is no refusal.
//
// A discard name alone is not a refusal: a copy registered under a
// discard-shaped name stays registrable (TestGcRegisteredDiscardStaysOwned
// pins it, and the fixture's own temp root carries the subtest's
// discard-shaped name), and a real discard exists only while its removal
// runs — the removal paths claim the discard itself when they rename a
// tree to it (copies release phase one, the gc idle section), so the claim
// covers every discard spelling: canonical, case alias and nested.
func copiesRemovingRefusal(stateDir, target string) (string, error) {
	claims, _, err := readCopiesRemovingHeld(stateDir)
	if err != nil {
		return "", fmt.Errorf("cannot read the removing claims %s (%v)", CopiesRemovingFile(stateDir), err)
	}
	canonical := target
	if resolved, resolveErr := filepath.EvalSymlinks(target); resolveErr == nil {
		canonical = resolved
	}
	at := time.Now().UTC().Format(time.RFC3339)
	for _, claim := range claims {
		if RemovingClaimStale(claim.PID, claim.Started) {
			continue
		}
		if removingPathInside(claim.Path, target) || removingPathInside(claim.Path, canonical) {
			_ = recordCopiesRemovingRefusalHeld(stateDir, target, claim.Path, at)
			return fmt.Sprintf("%s is being removed (soho pid %d); a copy inside it cannot survive the removal", claim.Path, claim.PID), nil
		}
	}
	return "", nil
}

// removingPathInside reports whether candidate sits strictly below parent
// — the copy itself re-registering while its removal runs is not a refusal
// (its row only reads missing afterwards; the gc idle long-pause tests pin
// it) — folding the case on darwin and Windows the way the copies
// containment checks do.
func removingPathInside(parent, candidate string) bool {
	if runtime.GOOS == "darwin" || runtime.GOOS == "windows" {
		parent, candidate = strings.ToLower(parent), strings.ToLower(candidate)
	}
	relative, err := filepath.Rel(parent, candidate)
	if err != nil {
		return false
	}
	return relative != "." && relative != ".." && !strings.HasPrefix(relative, ".."+string(filepath.Separator)) && !filepath.IsAbs(relative)
}

// ReadCopiesRemoving reads the claims and the refusals of the sidecar
// under the registry lock.
func ReadCopiesRemoving(stateDir string) ([]RemovingClaim, []RemovingRefusal, error) {
	unlock, err := LockCopies(stateDir)
	if err != nil {
		return nil, nil, err
	}
	defer unlock()
	return ReadCopiesRemovingHeld(stateDir)
}

// ReadCopiesRemovingHeld is ReadCopiesRemoving for a caller that already
// holds the registry lock.
func ReadCopiesRemovingHeld(stateDir string) ([]RemovingClaim, []RemovingRefusal, error) {
	return readCopiesRemovingHeld(stateDir)
}

func readCopiesRemovingHeld(stateDir string) ([]RemovingClaim, []RemovingRefusal, error) {
	raw, err := platform.ReadTextFile(CopiesRemovingFile(stateDir))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return []RemovingClaim{}, []RemovingRefusal{}, nil
		}
		return nil, nil, err
	}
	claims, refusals := []RemovingClaim{}, []RemovingRefusal{}
	for _, line := range strings.Split(raw, "\n") {
		if line == "" {
			continue
		}
		fields := strings.Split(line, "\t")
		if len(fields) < 4 {
			return nil, nil, fmt.Errorf("copies-removing.tsv: malformed line %q", line)
		}
		switch fields[0] {
		case removingKindClaim:
			pid, pidErr := strconv.Atoi(fields[2])
			if pidErr != nil {
				return nil, nil, fmt.Errorf("copies-removing.tsv: malformed line %q", line)
			}
			claims = append(claims, RemovingClaim{Path: fields[1], PID: pid, Started: fields[3]})
		case removingKindRefusal:
			refusals = append(refusals, RemovingRefusal{Target: fields[1], Claim: fields[2], At: fields[3]})
		default:
			return nil, nil, fmt.Errorf("copies-removing.tsv: malformed line %q", line)
		}
	}
	return claims, refusals, nil
}

// ClaimCopiesRemoving records that a removal path is taking path out: the
// claim runs under the registry lock until ClearCopiesRemoving removes it
// (removal finished, kept or failed). A claim already on the path is
// replaced by the latest remover. It returns the lock timeout error like
// the other registry transactions.
func ClaimCopiesRemoving(stateDir, path string, pid int, started string) error {
	unlock, err := LockCopies(stateDir)
	if err != nil {
		return err
	}
	defer unlock()
	return ClaimCopiesRemovingHeld(stateDir, path, pid, started)
}

// ClaimCopiesRemovingHeld is ClaimCopiesRemoving for a caller that already
// holds the registry lock.
func ClaimCopiesRemovingHeld(stateDir, path string, pid int, started string) error {
	claims, refusals, err := readCopiesRemovingHeld(stateDir)
	if err != nil {
		return err
	}
	kept := make([]RemovingClaim, 0, len(claims)+1)
	for _, claim := range claims {
		if claim.Path != path {
			kept = append(kept, claim)
		}
	}
	kept = append(kept, RemovingClaim{Path: path, PID: pid, Started: started})
	return writeCopiesRemovingHeld(stateDir, kept, refusals)
}

// ClearCopiesRemoving removes the claim on path and the refusals recorded
// against it, under the registry lock: the removal finished, kept or
// failed, and the path must not stay claimed.
func ClearCopiesRemoving(stateDir, path string) error {
	unlock, err := LockCopies(stateDir)
	if err != nil {
		return err
	}
	defer unlock()
	return ClearCopiesRemovingHeld(stateDir, path)
}

// ClearCopiesRemovingHeld is ClearCopiesRemoving for a caller that already
// holds the registry lock.
func ClearCopiesRemovingHeld(stateDir, path string) error {
	claims, refusals, err := readCopiesRemovingHeld(stateDir)
	if err != nil {
		return err
	}
	keptClaims := make([]RemovingClaim, 0, len(claims))
	for _, claim := range claims {
		if claim.Path != path {
			keptClaims = append(keptClaims, claim)
		}
	}
	keptRefusals := make([]RemovingRefusal, 0, len(refusals))
	for _, refusal := range refusals {
		if refusal.Claim != path {
			keptRefusals = append(keptRefusals, refusal)
		}
	}
	return writeCopiesRemovingHeld(stateDir, keptClaims, keptRefusals)
}

func recordCopiesRemovingRefusalHeld(stateDir, target, claim, at string) error {
	claims, refusals, err := readCopiesRemovingHeld(stateDir)
	if err != nil {
		return err
	}
	refusals = append(refusals, RemovingRefusal{Target: target, Claim: claim, At: at})
	return writeCopiesRemovingHeld(stateDir, claims, refusals)
}

// writeCopiesRemovingHeld rewrites the sidecar atomically; with nothing
// left to record the file is removed, so a finished removal leaves no
// trace beside the registry.
func writeCopiesRemovingHeld(stateDir string, claims []RemovingClaim, refusals []RemovingRefusal) error {
	lines := make([]string, 0, len(claims)+len(refusals))
	for _, claim := range claims {
		lines = append(lines, strings.Join([]string{removingKindClaim, claim.Path, strconv.Itoa(claim.PID), claim.Started}, "\t"))
	}
	for _, refusal := range refusals {
		lines = append(lines, strings.Join([]string{removingKindRefusal, refusal.Target, refusal.Claim, refusal.At}, "\t"))
	}
	if len(lines) == 0 {
		err := os.Remove(CopiesRemovingFile(stateDir))
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		return nil
	}
	return platform.AtomicWrite(CopiesRemovingFile(stateDir), strings.Join(lines, "\n")+"\n")
}

// DropCopiesLines re-reads the registry under the inter-process lock and
// rewrites it without the lines whose path is in removed, keeping every
// other line, including lines added meanwhile. The slow removals happen
// outside the lock, by the caller.
func DropCopiesLines(stateDir string, removed map[string]bool) error {
	unlock, err := LockCopies(stateDir)
	if err != nil {
		return err
	}
	defer unlock()
	return DropCopiesLinesHeld(stateDir, removed)
}

// DropCopiesLinesConditional drops ordinary paths and only unchanged, absent staged descendants under the registry lock.
func DropCopiesLinesConditional(stateDir string, removed map[string]bool, staged map[string]CopyRow) error {
	unlock, err := LockCopies(stateDir)
	if err != nil {
		return err
	}
	defer unlock()
	rows, err := ReadCopies(stateDir)
	if err != nil {
		return err
	}
	out := make([]CopyRow, 0, len(rows))
	for _, row := range rows {
		if removed[row.Path] {
			continue
		}
		if old, ok := staged[row.Path]; ok && row.Owner == old.Owner && row.Created == old.Created {
			if _, err := os.Lstat(row.Path); os.IsNotExist(err) {
				continue
			}
		}
		out = append(out, row)
	}
	return WriteCopies(stateDir, out)
}

// DropCopiesLinesHeld is DropCopiesLines for a caller that already holds
// the registry lock (LockCopies): it re-reads and rewrites the registry
// without taking the lock again.
func DropCopiesLinesHeld(stateDir string, removed map[string]bool) error {
	rows, err := ReadCopies(stateDir)
	if err != nil {
		return err
	}
	out := make([]CopyRow, 0, len(rows))
	for _, row := range rows {
		if !removed[row.Path] {
			out = append(out, row)
		}
	}
	return WriteCopies(stateDir, out)
}

// WorkspaceIDOrError is the non-dying variant of WorkspaceID for callers
// that must keep running when the workspace cannot be resolved: a missing
// herdr CLI or a failing pane current comes back as an error.
func WorkspaceIDOrError(env platform.Env) (string, error) {
	svc := backend.New(env)
	if id := svc.Runtime.Caller().WorkspaceID; id != "" {
		return id, nil
	}
	if env.Get("SOHO_TRANSPORT") == "hc" {
		// hc has no pane current: the session is the workspace, and when it
		// cannot be resolved that comes back as the hc error, never a Herdr
		// error (DJA-604 stage 2b).
		if svc.Runtime.Caller().Inside {
			return "", errors.New("transport=hc: the caller terminal's soho session could not be read (hc get failed for HC_TERMINAL_ID)")
		}
		return "", errors.New("transport=hc: not inside an hc terminal (HC_TERMINAL_ID is not set)")
	}
	rep := svc.Legacy.PaneCurrentRaw(nil, transport.Call{Timeout: 30 * time.Second})
	if rep.Process.NotFound {
		return "", errors.New("herdr CLI not found in PATH")
	}
	if rep.Process.Status == nil || *rep.Process.Status != 0 {
		code := 0
		if rep.Process.Status != nil {
			code = *rep.Process.Status
		}
		return "", fmt.Errorf("herdr pane current failed (exit %d)", code)
	}
	v, err := jsonjs.Parse([]byte(rep.Value))
	if err != nil {
		return "", errors.New("herdr pane current returned invalid JSON")
	}
	root, ok := v.(*jsonjs.Object)
	if !ok {
		return "", errors.New("herdr pane current returned a non-object result")
	}
	result, _ := root.Get("result")
	resultObject, ok := result.(*jsonjs.Object)
	if !ok {
		return "", errors.New("herdr pane current returned a non-object result")
	}
	pane, _ := resultObject.Get("pane")
	paneObject, ok := pane.(*jsonjs.Object)
	if !ok {
		return "", errors.New("herdr pane current returned a non-object pane")
	}
	id, ok := paneObject.Get("workspace_id")
	if !ok || id == nil {
		return "null", nil
	}
	if s, ok := id.(string); ok {
		return s, nil
	}
	switch id.(type) {
	case *jsonjs.Object, []any:
		return "", errors.New("herdr pane current returned an unsupported workspace_id type")
	}
	return jsString(id), nil
}

// StateDirResolved is the non-dying variant of StateDir for callers that
// must keep running when the state dir cannot be resolved or created (the
// mutation-copy registration). The state-inside-skill refusal and every I/O
// failure come back as an error, decided before anything is written.
func StateDirResolved(ctx *Config, env platform.Env, cwd string) (string, error) {
	if !Nowrite(env) {
		if skill := StateInSkill(ctx, env, cwd); skill != "" {
			return "", fmt.Errorf("the state dir '%s' would be inside the soho skill ('%s'); run soho from the project's directory (nothing was written)", StateRootPath(ctx, env, cwd), skill)
		}
	}
	workspace, err := WorkspaceIDOrError(env)
	if err != nil {
		return "", err
	}
	dir := filepath.Join(StateRootPath(ctx, env, cwd), workspace)
	if Nowrite(env) {
		return dir, nil
	}
	for _, name := range []string{"briefs", "reports", "wait"} {
		if err := os.MkdirAll(filepath.Join(dir, name), 0o777); err != nil {
			return "", err
		}
	}
	roster := filepath.Join(dir, "agents.tsv")
	if _, err := os.Stat(roster); os.IsNotExist(err) {
		if err := os.WriteFile(roster, []byte(rosterHeader), 0o666); err != nil {
			return "", err
		}
	}
	return dir, nil
}
