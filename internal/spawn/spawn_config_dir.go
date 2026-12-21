package spawn

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/kinds"
	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/text"
)

// SOH-727: --config-dir (or role.<role>.config_dir / lane.<lane>.config_dir)
// points a claude or codex worker at its own assistant profile directory on
// native Core. The choice is delivered only through the start's EnvOverrides
// (CLAUDE_CONFIG_DIR or CODEX_HOME), kept in the optional roster column 21,
// recarried by reopen, and never reused by a later spawn.

const (
	configDirColumn     = 21 // After the jail column 20.
	configDirPrefix     = "config-dir:v1:"
	configDirMarkerSize = 4096
)

func refuseSpawnConfigDir(message string) {
	platform.Die("spawn: "+message, 2)
}

// configDirEnvName maps the effective kind to its profile-directory variable.
func configDirEnvName(kind string) (string, bool) {
	switch kind {
	case "claude":
		return "CLAUDE_CONFIG_DIR", true
	case "codex":
		return "CODEX_HOME", true
	}
	return "", false
}

func configDirMarker(fields []string) string { return fieldAt(fields, configDirColumn) }

// RosterConfigDir reads the stored profile directory from the optional
// roster column. A missing column describes a worker opened before the
// column existed and behaves exactly as before.
func RosterConfigDir(fields []string) (string, error) {
	marker := configDirMarker(fields)
	if marker == "" {
		return "", nil
	}
	invalid := errors.New("invalid stored --config-dir directory")
	dir, ok := strings.CutPrefix(marker, configDirPrefix)
	if !ok || !configDirSyntax(dir) {
		return "", invalid
	}
	return dir, nil
}

func configDirRowMarker(o spawnOptions) string {
	if o.configDir == "" {
		return ""
	}
	return configDirPrefix + o.configDir
}

// configDirSyntax accepts only an absolute, cleaned path with no TSV
// separators that still fits the roster marker.
func configDirSyntax(path string) bool {
	return core.ConfigDirValueOk(path) && len(configDirPrefix)+len(path) <= configDirMarkerSize
}

func configDirRefusal(path, reason string) {
	platform.Die(fmt.Sprintf("spawn: config_dir %s: %s", text.SanitizeCause(path), reason), 2)
}

// warnDroppedConfigDir reports a configured profile directory that was
// discarded because its layer kind differs from the worker's effective kind.
func warnDroppedConfigDir(res core.RoleSettings, ctx *core.Config, env platform.Env, warn func(string, *core.Config, platform.Env, string)) {
	if res.DiscardedConfigDirFrom == "" {
		return
	}
	warn(fmt.Sprintf("spawn: %s is for kind '%s'; this %s worker starts without it", res.DiscardedConfigDirFrom, res.DiscardedConfigDirKind, res.Kind), ctx, env, "spawn")
}

// preflightSpawnConfigDir validates the resolved config_dir before any
// terminal, roster write or reuse emission: kind, transport, syntax, the
// directory itself, and conflicts with --env-drop, --env-from, --ai-jail
// (claude: the jail delivers its session directory through the same
// CLAUDE_CONFIG_DIR variable) and the launch profile's environment overrides.
func preflightSpawnConfigDir(o spawnOptions, kind string, profile kinds.LaunchProfile, env platform.Env) {
	if o.configDir == "" {
		return
	}
	name, supported := configDirEnvName(kind)
	if !supported {
		platform.Die(fmt.Sprintf("spawn: config_dir is not supported for kind '%s' (claude and codex only)", kind), 2)
	}
	if env.Get("SOHO_TRANSPORT") != "hc" {
		platform.Die("spawn: config_dir needs transport=hc", 2)
	}
	if kind == "claude" && o.aiJail != "" {
		refuseSpawnConfigDir("config_dir and --ai-jail both set CLAUDE_CONFIG_DIR; choose one")
	}
	path := o.configDir
	if strings.ContainsAny(path, "\x00\r\n\t") {
		configDirRefusal(path, "invalid characters")
	}
	if !filepath.IsAbs(path) {
		configDirRefusal(path, "not absolute")
	}
	if filepath.Clean(path) != path || len(configDirPrefix)+len(path) > configDirMarkerSize {
		configDirRefusal(path, "invalid characters")
	}
	if info, err := os.Stat(path); err != nil || !info.IsDir() {
		configDirRefusal(path, "not a directory")
	}
	for drop := range profile.EnvOverrides {
		if strings.EqualFold(drop, name) {
			refuseSpawnConfigDir("config_dir conflicts with a launch profile environment override")
		}
	}
	for _, dropped := range o.envDrop {
		if strings.EqualFold(dropped, name) {
			refuseSpawnConfigDir("config_dir conflicts with --env-drop")
		}
	}
	for _, from := range o.envFrom {
		if strings.EqualFold(from, name) {
			refuseSpawnConfigDir("config_dir conflicts with --env-from")
		}
	}
}

// configDirOverrides returns base with the profile variable added. The base
// map (the launch profile's or the env snapshot's) is copied, never mutated;
// with no config_dir the base is returned untouched.
func configDirOverrides(o spawnOptions, kind string, base map[string]string) map[string]string {
	if o.configDir == "" {
		return base
	}
	name, _ := configDirEnvName(kind)
	out := make(map[string]string, len(base)+1)
	for k, v := range base {
		out[k] = v
	}
	out[name] = o.configDir
	return out
}
