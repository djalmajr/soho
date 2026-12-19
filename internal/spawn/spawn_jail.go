package spawn

import (
	"context"
	"errors"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/hcbackend"
	"github.com/djalmajr/soho/internal/kinds"
	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/transport"
)

// SOH-560: --ai-jail is the per-worker opt-in write boundary. The value is
// a prearranged private Claude session directory, never an ordinary Claude
// home and never learned from configuration or from a brief: no option
// means no jail, with no auto-detection and no config key. The CLI gate
// here refuses every mode the reviewed backend admission cannot carry
// (unsupported kind, host, transport, reuse, pane placement, launch
// profile, unprepared paths) before any state changes, and the fresh
// launch attaches the exact spec the same backend admission revalidates
// before terminal.run. Reopen carries the stored choice through the
// optional roster column below.

const (
	jailRowColumn     = 20 // After e2e_port, the OMP approval column, the env-drop policy and the OMP receipt.
	jailMarkerPrefix  = "ai-jail:v1:"
	jailMarkerMaxSize = 4096
)

// The jail refusals are fixed and value-free, like the backend's: a
// refusal line names no path and no argument, and it is a plain exit-2
// death so no friction record is written by a read-only preflight.
const (
	jailUnsupportedMessage = "--ai-jail is unsupported for this launch"
	jailSessionMessage     = "--ai-jail names a session directory that is not a prepared private directory"
	jailExecutableMessage  = "--ai-jail requires a resolved absolute worker executable"
	jailReadOnlyMessage    = "--jail-read-only requires --ai-jail"
	jailReportMessage      = "spawn: worker jail report directory could not be prepared; nothing was launched"
)

func refuseSpawnJail(message string) {
	platform.Die("spawn: "+message, 2)
}

func jailMarker(fields []string) string { return fieldAt(fields, jailRowColumn) }

// RosterAIJail reads the stored private session directory from the optional
// roster column. A missing or empty column describes a worker that was
// never jailed and behaves exactly as before this column existed; a
// malformed marker is an error, so reopen refuses before it closes the old
// worker rather than silently dropping the opt-in.
func RosterAIJail(fields []string) (string, error) {
	marker := jailMarker(fields)
	if marker == "" {
		return "", nil
	}
	invalid := errors.New("invalid stored --ai-jail session directory")
	dir, ok := strings.CutPrefix(marker, jailMarkerPrefix)
	if !ok || !jailSessionSyntax(dir) {
		return "", invalid
	}
	return dir, nil
}

// jailRowMarker is the optional column's stored value: the exact
// caller-supplied directory, never a canonicalized or defaulted one.
func jailRowMarker(o spawnOptions) string {
	if o.aiJail == "" {
		return ""
	}
	return jailMarkerPrefix + o.aiJail
}

// jailSessionSyntax accepts only a plain absolute cleaned path that carries
// no TSV separators and still fits the roster marker: the choice is stored
// in one roster field, so a NUL, CR, LF or tab (or an oversized path) is a
// caller error checked before any state or launch, and refused identically
// by the roster decoding below.
func jailSessionSyntax(path string) bool {
	return path != "" && filepath.IsAbs(path) && filepath.Clean(path) == path &&
		!strings.ContainsAny(path, "\x00\r\n\t") &&
		len(jailMarkerPrefix)+len(path) <= jailMarkerMaxSize
}

// jailSessionDirUsable accepts only an absolute, cleaned path that already
// stands as a real directory: the session directory is prepared by its
// owner before the spawn, and a symlink or a file at the path is refused,
// never adopted.
func jailSessionDirUsable(path string) bool {
	if path == "" || !filepath.IsAbs(path) || filepath.Clean(path) != path {
		return false
	}
	info, err := os.Lstat(path)
	return err == nil && info.IsDir() && info.Mode()&os.ModeSymlink == 0
}

// jailSessionDirOrdinary reports a session directory that is not a private
// one at all: the caller's own HOME or the default Claude state directory
// under it. The comparison runs on fully resolved paths, so a platform
// alias (a symlinked home or temp root) still names the same directory. A
// HOME the environment does not carry, or a default directory that does not
// exist, matches nothing: the ordinary comparison never invents a refusal.
func jailSessionDirOrdinary(path string, env platform.Env) bool {
	jailCanonical := func(p string) (string, bool) {
		resolved, err := filepath.EvalSymlinks(p)
		return resolved, err == nil
	}
	cSession, ok := jailCanonical(path)
	if !ok {
		return true // the gate only calls this for a directory that just stood; a race refuses
	}
	home := env.Get("HOME")
	if home == "" {
		return false
	}
	if cHome, ok := jailCanonical(home); ok && cHome == cSession {
		return true
	}
	if cDefault, ok := jailCanonical(filepath.Join(home, ".claude")); ok && cDefault == cSession {
		return true
	}
	return false
}

// jailNameBounded keeps the derived report directory inside the state
// tree: the admitted name must be one plain path element.
func jailNameBounded(name string) bool {
	return name != "" && name == filepath.Base(name) && name != "." && name != ".."
}

// jailReportDir derives the worker's private report directory from the
// resolved state directory and the admitted name. The reports tree and the
// registry keep their own boundaries; only this one subtree is ever staged.
func jailReportDir(stateDir, name string) string {
	return filepath.Join(stateDir, "reports", name)
}

// preflightSpawnJail is the CLI gate, shared by a fresh spawn and by the
// reopen preflight through cmdSpawnPrepared's admission path: it runs
// before any reuse decision, name allocation, terminal or roster write.
// The backend admission runs here read-only against the same spec the
// launch will attach, so an unusable tool or path refuses while the old
// worker (in a reopen) is still untouched. Two situations narrow the gate
// to the local checks alone, and the launch admits the full spec again in
// both: a request whose name is not yet fixed (auto-naming finalizes
// later), and a session whose state directory does not exist yet — the
// gate creates nothing, while the launch stages the state and report
// directories before the backend admits them.
func preflightSpawnJail(o *spawnOptions, kind string, profile kinds.LaunchProfile, ctx *core.Config, env platform.Env, cwd string) {
	if len(o.jailReadOnly) > 0 && o.aiJail == "" {
		refuseSpawnJail(jailReadOnlyMessage)
	}
	if o.aiJail == "" {
		return
	}
	if o.reuseSet || o.reuse != "off" || o.paneSet || profile.Name != "" {
		refuseSpawnJail(jailUnsupportedMessage)
	}
	if kind != "claude" || runtime.GOOS != "darwin" || env.Get("SOHO_TRANSPORT") != "hc" {
		refuseSpawnJail(jailUnsupportedMessage)
	}
	if !jailSessionSyntax(o.aiJail) || !jailSessionDirUsable(o.aiJail) || jailSessionDirOrdinary(o.aiJail, env) {
		refuseSpawnJail(jailSessionMessage)
	}
	if o.name == "" {
		return // auto-naming finalizes later; staging and the launch admission bind the final name
	}
	if !jailNameBounded(o.name) {
		refuseSpawnJail(jailUnsupportedMessage)
	}
	stateDir := core.StateDirPath(ctx, env, cwd)
	if info, err := os.Stat(stateDir); err != nil || !info.IsDir() {
		return
	}
	assistant, found := platform.FindExecutable(kinds.KindExe(kind), env, platform.Current())
	if !found {
		refuseSpawnJail(jailExecutableMessage)
	}
	looked, err := filepath.Abs(assistant)
	if err != nil || !filepath.IsAbs(looked) {
		refuseSpawnJail(jailExecutableMessage)
	}
	overrides := map[string]string(nil)
	if o.envSnapshot != nil {
		overrides = make(map[string]string, len(o.envSnapshot))
		for name, value := range o.envSnapshot {
			overrides[name] = value
		}
	}
	// SOH-860 (F1): the worker.env family is the base layer of the child
	// environment, and the jail admission binds that same merged view — a
	// worker.env entry the final launch refuses (a name that pre-empts the
	// session directory, a dropped forwarded name) must refuse in this
	// preflight too, before reopen releases the old worker and before any
	// reports/<name> staging. The family also rides the Start, the same
	// value the final start carries.
	if len(o.workerEnv) > 0 {
		merged := make(map[string]string, len(o.workerEnv)+len(overrides))
		for name, value := range o.workerEnv {
			merged[name] = value
		}
		for name, value := range overrides {
			merged[name] = value
		}
		overrides = merged
	}
	start := transport.Start{
		Kind:         kind,
		Cwd:          o.cwd,
		RegistryDir:  stateDir,
		EnvDrop:      append([]string(nil), o.envDrop...),
		EnvOverrides: overrides,
		WorkerEnv:    o.workerEnv,
		Agent:        o.name,
		// The plain supervisor is the only admitted shape for this kind, so
		// the placeholder root stands in for the session the launch will
		// prepare; the admission binds the adapter, not the root.
		WorkerExit: &transport.WorkerExitLaunch{Root: stateDir},
		WorkerJail: &transport.WorkerJailLaunch{SessionDir: o.aiJail, ReportDir: jailReportDir(stateDir, o.name), ReadOnlyPaths: o.jailReadOnlyResolved()},
	}
	if failure := hcbackend.PreflightWorkerJail(context.Background(), env, looked, start); failure != nil {
		refuseSpawnJail(failure.Message)
	}
}

// stageWorkerJail materializes the exact report directory the jailed launch
// needs inside the actual registry root, and refuses the adoption of
// anything else standing in the report path. Both report components — the
// shared `reports` ancestor and the worker's own leaf — are checked against
// the opened registry root before anything is created: a symlink or
// non-directory at either component would redirect staging outside the
// registry (MkdirAll walks symlinks down), so the launch refuses and no
// directory appears outside the worker registry. A genuinely missing safe
// directory is created; an existing directory is kept whole, and no file
// inside it is moved or removed.
func stageWorkerJail(o *spawnOptions) *transport.WorkerJailLaunch {
	if o.aiJail == "" {
		return nil
	}
	if o.registryDir == "" || !jailNameBounded(o.name) {
		platform.Die(jailReportMessage, 4)
	}
	root, err := os.OpenRoot(o.registryDir)
	if err != nil {
		platform.Die(jailReportMessage, 4)
	}
	defer root.Close()
	for _, component := range []string{"reports", path.Join("reports", o.name)} {
		info, err := root.Lstat(component)
		switch {
		case err == nil && (!info.IsDir() || info.Mode()&os.ModeSymlink != 0):
			platform.Die(jailReportMessage, 4)
		case err == nil:
		case !errors.Is(err, os.ErrNotExist):
			platform.Die(jailReportMessage, 4)
		default:
			// A race that put a non-directory here between the check and
			// the create is caught by the next component's check or, at the
			// leaf, by the backend's own admission; Mkdir itself never
			// adopts an existing entry.
			if mkErr := root.Mkdir(component, 0o700); mkErr != nil {
				platform.Die(jailReportMessage, 4)
			}
		}
	}
	return &transport.WorkerJailLaunch{SessionDir: o.aiJail, ReportDir: jailReportDir(o.registryDir, o.name), ReadOnlyPaths: o.jailReadOnlyResolved()}
}

// jailReadOnlyResolved resolves each declared --jail-read-only path
// against the worker's cwd: an absolute path passes as given, a relative
// one joins the worker cwd. No admission happens here; the backend
// stays the only validator of the resolved list.
func (o spawnOptions) jailReadOnlyResolved() []string {
	if len(o.jailReadOnly) == 0 {
		return nil
	}
	out := make([]string, 0, len(o.jailReadOnly))
	for _, p := range o.jailReadOnly {
		if filepath.IsAbs(p) {
			out = append(out, p)
		} else {
			out = append(out, filepath.Join(o.cwd, p))
		}
	}
	return out
}

// jailReadOnlySidecarPath is the per-agent sidecar recording the admitted
// read-only list (SOH-623 stage a): <state dir>/jail-readonly/<agent>.txt,
// beside the roster, never in the worktree. Reopen replay reads it back
// through ReadJailReadOnlySidecar; the roster row and marker carry no
// read-only paths. An empty state directory or a name that fails
// jailNameBounded names no file: the
// writer, the remover and the reader all apply the same bound, so an
// unbounded name can neither escape the sidecar directory nor be joined
// into a path outside it (SOH-623 stage c, F1).
func jailReadOnlySidecarPath(stateDir, name string) string {
	if stateDir == "" || !jailNameBounded(name) {
		return ""
	}
	return filepath.Join(stateDir, "jail-readonly", name+".txt")
}

// JailReadOnlySidecarPath names the sidecar file for an agent in the
// given state directory; release removes it through
// RemoveJailReadOnlySidecar. It returns "" for a name that fails the
// writer's bound.
func JailReadOnlySidecarPath(stateDir, name string) string {
	return jailReadOnlySidecarPath(stateDir, name)
}

// RemoveJailReadOnlySidecar drops the agent's sidecar file, if any. An
// unbounded name drops nothing.
func RemoveJailReadOnlySidecar(stateDir, name string) {
	filePath := jailReadOnlySidecarPath(stateDir, name)
	if filePath == "" {
		return
	}
	_ = os.Remove(filePath)
}

// jailReadOnlySidecarMaxPaths bounds the lines a sidecar may carry: the
// backend admits at most this many read-only paths per launch, so a
// longer recorded set can only be corrupt.
const jailReadOnlySidecarMaxPaths = 256

// errInvalidJailReadOnlySidecar is the one fixed refusal for a sidecar
// that exists but cannot be trusted; it names no path and no line, so a
// value from the file never reaches a refusal message.
var errInvalidJailReadOnlySidecar = errors.New("invalid stored worker jail read-only sidecar")

// ReadJailReadOnlySidecar reads the recorded read-only set for an agent
// (SOH-623 stage c): one absolute path per line, in file order. A missing
// sidecar is no set and no error. A sidecar that exists but cannot be
// read, is not a plain regular file (SOH-772: a symlink, a dangling
// symlink or any other entry type is refused, never followed), carries a
// non-absolute line, or carries more than jailReadOnlySidecarMaxPaths
// lines is an error, so reopen refuses before closing the old worker
// instead of reopening without the maps.
func ReadJailReadOnlySidecar(stateDir, name string) ([]string, error) {
	filePath := jailReadOnlySidecarPath(stateDir, name)
	if filePath == "" {
		return nil, errInvalidJailReadOnlySidecar
	}
	// SOH-772: mirror the writer's entry checks. The sidecar directory
	// must be a plain directory when it exists, and the sidecar itself
	// must be a plain regular file: ReadFile follows a symlink, and a
	// dangling symlink reads as ENOENT, which would look like a missing
	// sidecar and reopen without the maps. Only Lstat ENOENT means missing.
	dir := filepath.Dir(filePath)
	if info, err := os.Lstat(dir); err == nil {
		if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
			return nil, errInvalidJailReadOnlySidecar
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, errInvalidJailReadOnlySidecar
	}
	info, err := os.Lstat(filePath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, errInvalidJailReadOnlySidecar
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
		return nil, errInvalidJailReadOnlySidecar
	}
	body, err := os.ReadFile(filePath)
	if err != nil {
		return nil, errInvalidJailReadOnlySidecar
	}
	if len(body) == 0 {
		return nil, nil
	}
	lines := strings.Split(strings.TrimSuffix(string(body), "\n"), "\n")
	if len(lines) > jailReadOnlySidecarMaxPaths {
		return nil, errInvalidJailReadOnlySidecar
	}
	for _, line := range lines {
		if !filepath.IsAbs(line) {
			return nil, errInvalidJailReadOnlySidecar
		}
	}
	return lines, nil
}

// writeJailReadOnlySidecar records the resolved read-only list after a
// jailed launch succeeds: one absolute path per line in the sidecar
// above (file 0600, directory 0700). With no declared paths it removes
// a stale sidecar for the agent name instead of writing one. A plain
// (unjailed) spawn touches nothing here.
func writeJailReadOnlySidecar(o *spawnOptions, stateDir string) error {
	if o.aiJail == "" || stateDir == "" || !jailNameBounded(o.name) {
		return nil
	}
	paths := o.jailReadOnlyResolved()
	filePath := jailReadOnlySidecarPath(stateDir, o.name)
	if len(paths) == 0 {
		_ = os.Remove(filePath)
		return nil
	}
	dir := filepath.Join(stateDir, "jail-readonly")
	if info, err := os.Lstat(dir); err == nil && (!info.IsDir() || info.Mode()&os.ModeSymlink != 0) {
		return errors.New("jail-readonly sidecar directory is not a plain directory")
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		return err
	}
	if info, err := os.Lstat(filePath); err == nil && info.Mode()&os.ModeSymlink != 0 {
		if err := os.Remove(filePath); err != nil {
			return err
		}
	}
	body := strings.Join(paths, "\n") + "\n"
	if err := os.WriteFile(filePath, []byte(body), 0o600); err != nil {
		return err
	}
	if err := os.Chmod(filePath, 0o600); err != nil {
		return err
	}
	return nil
}
