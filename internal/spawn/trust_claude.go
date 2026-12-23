package spawn

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/text"
)

// claudeTrustRaceHook is a test seam for the compare-before-rename window.
// Production leaves it as a no-op; tests replace it to change the file after
// the temporary file is written and before the original is re-read.
var claudeTrustRaceHook = func(string, []byte) {}

func claudeTrustArgs(o spawnOptions, kind string, ctx *core.Config, env platform.Env, admissionOnly bool, args []string) []string {
	if kind == "claude" && core.TrustCwdMode(ctx, env) == "on" && !admissionOnly {
		seedClaudeTrustCwd(o, env)
	}
	return args
}

// claudeTrustWorkerEnv is the environment the trust root probe runs with, and
// on the legacy transport the one the trust file is resolved from: the caller,
// then the explicit worker channels, the config-dir override and finally the
// env-drop filter. Keep a private copy so resolving the trust file never
// changes the caller's environment.
func claudeTrustWorkerEnv(o spawnOptions, env platform.Env) platform.Env {
	effective := effectivePreSpawnEnv(env, &o)
	withConfigDir := platform.Env(configDirOverrides(o, "claude", effective))
	out := withConfigDir.Clone()
	for _, dropped := range o.envDrop {
		for name := range out {
			if strings.EqualFold(name, dropped) {
				delete(out, name)
			}
		}
	}
	return out
}

// claudeConfigDirEnv moves the file Claude reads its trust entries from.
const claudeConfigDirEnv = "CLAUDE_CONFIG_DIR"

// claudeTrustLoginShellNote follows the success line when a login shell runs
// before the worker: the profile runs after the launch environment, and soho
// cannot know whether it sets or replaces the variable.
const claudeTrustLoginShellNote = "; login_shell=on: a shell profile that sets " + claudeConfigDirEnv + " makes the worker read another file"

// claudeEnvDropped reports whether --env-drop removes name from the native
// worker. The match is exact, like the filter at the worker's final exec.
func claudeEnvDropped(o spawnOptions, name string) bool {
	for _, dropped := range o.envDrop {
		if dropped == name {
			return true
		}
	}
	return false
}

// claudeSentConfigDir is the config directory the native Core launch itself
// sends to the worker: worker.env, then --env-from, then the launch profile,
// then config_dir, unless --env-drop removes it. The caller's own variable is
// not sent, so it does not count.
func claudeSentConfigDir(o spawnOptions) string {
	if claudeEnvDropped(o, claudeConfigDirEnv) {
		return ""
	}
	return configDirOverrides(o, "claude", preSpawnEnvOverrides(&o))[claudeConfigDirEnv]
}

// claudeTrustDir is the directory of the .claude.json the worker reads, and
// the note the success line carries when soho cannot be sure of it. The legacy
// transport reads the variable from workerEnv; native Core reads only what the
// launch sends and resolves a relative value from the worker's cwd.
func claudeTrustDir(o spawnOptions, env, workerEnv platform.Env) (dir, note string) {
	if env.Get("SOHO_TRANSPORT") == "hc" {
		dir = claudeSentConfigDir(o)
		if o.loginShell != "" && !claudeEnvDropped(o, claudeConfigDirEnv) {
			note = o.loginShellSetting.NameKey(claudeTrustLoginShellNote)
		}
		if dir != "" && !filepath.IsAbs(dir) {
			dir = filepath.Join(o.cwd, dir)
		}
	} else {
		dir = workerEnv.Get(claudeConfigDirEnv)
	}
	if dir == "" {
		dir = workerEnv.Get("HOME")
	}
	if dir == "" {
		dir = workerEnv.Get("USERPROFILE")
	}
	return dir, note
}

// seedClaudeTrustCwd applies the persistent Claude workspace-trust entry for
// a fresh launch. Every failure is advisory: the worker still starts.
func seedClaudeTrustCwd(o spawnOptions, env platform.Env) {
	if o.aiJail != "" {
		// The jail replaces CLAUDE_CONFIG_DIR with its private session dir.
		// Soho cannot seed that directory through the caller's configuration.
		claudeTrustWarning(o.name, "ai-jail uses a private configuration directory")
		return
	}
	workerEnv := claudeTrustWorkerEnv(o, env)
	root, reason := trustRootEnv(o.cwd, workerEnv, trustOwned)
	if reason != "" {
		claudeTrustWarning(o.name, reason)
		return
	}
	configDir, note := claudeTrustDir(o, env, workerEnv)
	if configDir == "" {
		claudeTrustWarning(o.name, "cannot resolve configuration directory")
		return
	}
	file := filepath.Join(configDir, ".claude.json")
	if _, reason := updateClaudeTrustFile(file, root); reason != "" {
		claudeTrustWarning(o.name, reason)
		return
	}
	_, _ = fmt.Fprintf(platform.Stderr, "spawn: trust_cwd: trusted %s in %s for '%s'%s\n", text.QuoteControls(root), text.QuoteControls(file), text.QuoteControls(o.name), note)
}

func claudeTrustWarning(name, reason string) {
	_, _ = fmt.Fprintf(platform.Stderr, "spawn: trust_cwd: %s; '%s' starts without a trust seed (claude may ask to trust the folder)\n", text.QuoteControls(reason), text.QuoteControls(name))
}

// updateClaudeTrustFile returns ok=true when the root is trusted, including
// when it was already trusted. A nonempty reason always means no rename was
// performed by this call.
func updateClaudeTrustFile(path, root string) (bool, string) {
	for attempt := 0; attempt < 3; attempt++ {
		original, mode, err := readClaudeTrustFile(path)
		if err != nil {
			return false, err.Error()
		}
		updated, already, reason := claudeTrustUpdate(original, root)
		if reason != "" {
			return false, reason
		}
		if already {
			return true, ""
		}
		temp, err := writeClaudeTrustTemp(path, updated, mode)
		if err != nil {
			return false, err.Error()
		}
		if claudeTrustRaceHook != nil {
			claudeTrustRaceHook(path, original)
		}
		current, err := os.ReadFile(path)
		if err != nil {
			_ = os.Remove(temp)
			return false, "cannot re-read configuration file before rename"
		}
		if !bytes.Equal(current, original) {
			_ = os.Remove(temp)
			if attempt == 2 {
				return false, "configuration changed during 3 attempts"
			}
			continue
		}
		if err := os.Rename(temp, path); err != nil {
			_ = os.Remove(temp)
			return false, "cannot replace configuration file"
		}
		return true, ""
	}
	return false, "configuration changed during 3 attempts"
}

func readClaudeTrustFile(path string) ([]byte, os.FileMode, error) {
	info, err := os.Stat(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, 0, fmt.Errorf("configuration file is missing")
		}
		return nil, 0, fmt.Errorf("cannot read configuration file")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, 0, fmt.Errorf("configuration file is missing")
		}
		return nil, 0, fmt.Errorf("cannot read configuration file")
	}
	return data, info.Mode(), nil
}

func claudeTrustUpdate(original []byte, root string) ([]byte, bool, string) {
	var document map[string]json.RawMessage
	if err := json.Unmarshal(original, &document); err != nil {
		if !json.Valid(original) {
			return nil, false, "configuration is not valid JSON"
		}
		return nil, false, "configuration is not a JSON object"
	}
	if document == nil {
		return nil, false, "configuration is not a JSON object"
	}
	projects := make(map[string]json.RawMessage)
	if raw, ok := document["projects"]; ok {
		if err := json.Unmarshal(raw, &projects); err != nil || projects == nil {
			return nil, false, "projects is not an object"
		}
	}
	entry := make(map[string]json.RawMessage)
	if raw, ok := projects[root]; ok {
		if err := json.Unmarshal(raw, &entry); err != nil || entry == nil {
			return nil, false, "project entry is not an object"
		}
	}
	var accepted bool
	if raw, ok := entry["hasTrustDialogAccepted"]; ok {
		if err := json.Unmarshal(raw, &accepted); err == nil && accepted {
			return nil, true, ""
		}
	}
	entry["hasTrustDialogAccepted"] = json.RawMessage("true")
	entryJSON, err := json.Marshal(entry)
	if err != nil {
		return nil, false, "cannot encode project entry"
	}
	projects[root] = entryJSON
	projectsJSON, err := json.Marshal(projects)
	if err != nil {
		return nil, false, "cannot encode projects"
	}
	document["projects"] = projectsJSON
	updated, err := json.Marshal(document)
	if err != nil {
		return nil, false, "cannot encode configuration"
	}
	return updated, false, ""
}

func writeClaudeTrustTemp(path string, data []byte, mode os.FileMode) (string, error) {
	file, err := os.CreateTemp(filepath.Dir(path), ".claude.json-*")
	if err != nil {
		return "", fmt.Errorf("cannot create temporary configuration file")
	}
	name := file.Name()
	keep := false
	defer func() {
		_ = file.Close()
		if !keep {
			_ = os.Remove(name)
		}
	}()
	if err := file.Chmod(mode); err != nil {
		return "", fmt.Errorf("cannot preserve configuration file mode")
	}
	n, err := file.Write(data)
	if err != nil || n != len(data) {
		return "", fmt.Errorf("cannot write temporary configuration file")
	}
	if err := file.Close(); err != nil {
		return "", fmt.Errorf("cannot close temporary configuration file")
	}
	keep = true
	return name, nil
}
