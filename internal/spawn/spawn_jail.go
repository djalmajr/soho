package spawn

import (
	"context"
	"errors"
	"os"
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
	if !ok || dir == "" || len(marker) > jailMarkerMaxSize || !filepath.IsAbs(dir) ||
		filepath.Clean(dir) != dir || strings.ContainsAny(dir, "\x00\r\n\t") {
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
	if o.aiJail == "" {
		return
	}
	if o.reuseSet || o.reuse != "off" || o.paneSet || profile.Name != "" {
		refuseSpawnJail(jailUnsupportedMessage)
	}
	if kind != "claude" || runtime.GOOS != "darwin" || env.Get("SOHO_TRANSPORT") != "hc" {
		refuseSpawnJail(jailUnsupportedMessage)
	}
	if !jailSessionDirUsable(o.aiJail) {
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
	start := transport.Start{
		Kind:         kind,
		Cwd:          o.cwd,
		RegistryDir:  stateDir,
		EnvDrop:      append([]string(nil), o.envDrop...),
		EnvOverrides: overrides,
		Agent:        o.name,
		// The plain supervisor is the only admitted shape for this kind, so
		// the placeholder root stands in for the session the launch will
		// prepare; the admission binds the adapter, not the root.
		WorkerExit: &transport.WorkerExitLaunch{Root: stateDir},
		WorkerJail: &transport.WorkerJailLaunch{SessionDir: o.aiJail, ReportDir: jailReportDir(stateDir, o.name)},
	}
	if failure := hcbackend.PreflightWorkerJail(context.Background(), env, looked, start); failure != nil {
		refuseSpawnJail(failure.Message)
	}
}

// stageWorkerJail materializes the exact report directory the jailed launch
// needs, at the coordinates the gate derived from the resolved state
// directory and the admitted name, and refuses the adoption of anything
// that already stands there: a file or a symlink at the path keeps the
// launch from starting. An existing directory is kept whole; no file
// inside it is moved or removed.
func stageWorkerJail(o *spawnOptions) *transport.WorkerJailLaunch {
	if o.aiJail == "" {
		return nil
	}
	if o.registryDir == "" || !jailNameBounded(o.name) {
		platform.Die(jailReportMessage, 4)
	}
	reportDir := jailReportDir(o.registryDir, o.name)
	info, err := os.Lstat(reportDir)
	switch {
	case err == nil && (!info.IsDir() || info.Mode()&os.ModeSymlink != 0):
		platform.Die(jailReportMessage, 4)
	case err != nil:
		if !errors.Is(err, os.ErrNotExist) {
			platform.Die(jailReportMessage, 4)
		}
		if mkErr := os.MkdirAll(reportDir, 0o700); mkErr != nil {
			platform.Die(jailReportMessage, 4)
		}
	}
	return &transport.WorkerJailLaunch{SessionDir: o.aiJail, ReportDir: reportDir}
}
