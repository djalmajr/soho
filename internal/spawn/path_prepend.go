package spawn

// SOH-781: worker.path_prepend is a colon-separated list of absolute
// directories a native Core worker gets prepended to its own PATH at exec,
// so a tool the Core environment does not carry (a ~/.bun/bin directory,
// for example) reaches the worker without turning on the whole login shell.
// The caller resolves and validates the key here, before any warning, reuse
// or terminal; the hc backend performs the exec wrap. The legacy transport
// and Windows warn once that the key is not applied.

import (
	"os"
	"path/filepath"
	"strings"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/startup"
)

const (
	// pathPrependKey is the loader's normalized spelling of
	// worker.path_prepend (NormalizeKey turns "." and "-" into "_"); the
	// environment layer reads it as SOHO_WORKER_PATH_PREPEND.
	pathPrependKey = "worker_path_prepend"

	pathPrependLegacyWarn  = "spawn: worker.path_prepend is not applied on the legacy transport"
	pathPrependWindowsWarn = "spawn: worker.path_prepend is not applied on Windows"
)

// resolvePathPrepend resolves worker.path_prepend for this spawn and returns
// the directories the backend must prepend, or nil when the key is absent or
// not applied. An invalid entry ends the spawn with exit 2 and a fixed
// message naming the entry, before any terminal exists. On the legacy
// transport the key cannot be applied: the spawn warns once that it is not
// applied and starts normally. On Windows it is not applied on either
// transport and the value is not parsed, so no value can end the spawn
// there (SOH-979). warn is the spawn's warning closure (silent on
// admission-only runs).
func resolvePathPrepend(ctx *core.Config, env platform.Env, warn func(string, *core.Config, platform.Env, string)) []string {
	raw := core.Cfg(ctx, pathPrependKey, "", env)
	if raw == "" {
		return nil
	}
	if startup.CurrentPlatform() == "win32" {
		// The list grammar splits on ":", which every Windows path carries
		// after its drive, so the value is never parsed here.
		if env.Get("SOHO_TRANSPORT") != "hc" {
			warn(pathPrependLegacyWarn, ctx, env, "spawn")
		} else {
			warn(pathPrependWindowsWarn, ctx, env, "spawn")
		}
		return nil
	}
	dirs, refusal := parsePathPrepend(raw, env.Get("HOME"))
	if refusal != "" {
		core.DieFriction("spawn: worker.path_prepend: "+refusal, 2, "", "spawn")
	}
	if env.Get("SOHO_TRANSPORT") != "hc" {
		warn(pathPrependLegacyWarn, ctx, env, "spawn")
		return nil
	}
	return dirs
}

// parsePathPrepend splits the colon-separated value and returns the
// expanded directories, or — when an entry is refused — the fixed one-line
// reason naming the entry as written. A leading ~/ in an entry expands
// against the caller's HOME at spawn; anything else must already be an
// absolute path to an existing directory.
func parsePathPrepend(value, home string) ([]string, string) {
	entries := strings.Split(value, ":")
	dirs := make([]string, 0, len(entries))
	for _, entry := range entries {
		dir, refusal := pathPrependEntry(entry, home)
		if refusal != "" {
			return nil, refusal
		}
		dirs = append(dirs, dir)
	}
	return dirs, ""
}

// pathPrependEntry validates one entry and returns the expanded directory.
// The reason it returns names the entry exactly as the caller wrote it: a
// colon inside an entry, an entry that is not an absolute path (after the
// ~/ expansion) or a path that is not an existing directory. The colon rule
// is the value grammar's own guard: the split above never leaves a colon in
// an entry, and a caller holding a segment from another source meets the
// same rule.
func pathPrependEntry(entry, home string) (string, string) {
	if strings.Contains(entry, ":") {
		return "", "'" + entry + "' must not contain ':'"
	}
	dir := entry
	if rest, ok := strings.CutPrefix(dir, "~/"); ok {
		dir = filepath.Join(home, rest)
	}
	if !filepath.IsAbs(dir) {
		return "", "'" + entry + "' must be an absolute path"
	}
	if info, err := os.Stat(dir); err != nil || !info.IsDir() {
		return "", "'" + entry + "' is not an existing directory"
	}
	return dir, ""
}
