package spawn

// SOH-860: worker.env.<NAME> is a configuration key family (user or project
// file, `soho config set|get`) whose entries a native Core worker gets in
// its own environment at exec, without --env-from or --fresh. The motivating
// case is the pi worker that loads the oppi extension (args.pi with -e) and
// needs OPPI_OUTPUT_DIR pointed at its repository's .tmp/oppi-output, or it
// writes under the system temp dir. The caller resolves and validates the
// family here, before any warning, reuse or terminal; the hc backend merges
// the entries below the --env-from snapshot and the launch profile's own
// overrides. The legacy transport warns once that the family is not applied.
// Windows applies the family: environment values carry no list separator.

import (
	"fmt"
	"sort"
	"strings"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/text"
)

const (
	// workerEnvStoredPrefix is the loader's normalized key prefix of the
	// family (NormalizeKey turns "." into "_" and keeps the NAME case):
	// entries land under worker_env_<NAME>. The environment layer reads a
	// name as SOHO_WORKER_ENV_<NAME> (core.Cfg's rule for the stored key).
	workerEnvStoredPrefix = "worker_env_"

	// workerEnvPlaceholder is the family's only placeholder: it expands to
	// the repository root of the worker's cwd, the git top-level of the
	// worktree the worker opens in. No other placeholder exists; a literal
	// "{" anywhere else in a value is kept as is.
	workerEnvPlaceholder = "{repo_root}"

	workerEnvLegacyWarn = "spawn: worker.env is not applied on the legacy transport"
)

// The SOH-860/SOH-866 scrub lists lived here until SOH-879 moved them to
// internal/gitenv, shared by every Git probe in the product: the
// repository-local Git environment variables Git itself lists in
// `git rev-parse --local-env-vars` (git 2.56.1 on this host; the list is
// hard-coded so the probe never asks a possibly redirected Git for it)
// plus the two discovery guards the redirect class also carries — a
// ceiling directory or a discovery opt-out in the caller's environment
// would move or stop the top-level probe away from the worker's cwd
// (SOH-860 F4). gitenv.Scrub adds the trace family, so an inherited
// GIT_TRACE pointing at a file cannot make a probe write trace output,
// and spawn scrubs through scrubbedGitEnv (git_env.go), which delegates
// to it; the gitLocalEnvVars and gitDiscoveryEnvVars aliases the
// SOH-866 tests name live there too, reading the lists from gitenv.
// workerRepoRoot runs Git with that scrubbed environment.

// workerEnvEntry is one resolved family member: key is the loader's stored
// (normalized) key core.Cfg reads the value through, name is the NAME the
// raw key carried — the file's own spelling when the loader preserved it
// (ConfigEntry.Original), else the normalized suffix — and raw is that raw
// key as the file wrote it, "" for an entry with no raw spelling (the
// environment layer, a fixture). The raw NAME is what validation and the
// refusal message name: a file key NormalizeKey would silently reshape
// (worker.env.FOO-BAR) is refused as written, never applied under the
// reshaped name (SOH-860 F2).
type workerEnvEntry struct {
	key, name, raw string
}

// resolveWorkerEnv resolves the worker.env.<NAME> family for this spawn and
// returns the entries the backend must merge into the worker's environment,
// or nil when the family is absent, not applied, or carries no value. A
// reserved or malformed name — in the file's raw spelling or the environment
// layer's — and a {repo_root} value whose worker cwd sits outside a
// repository end the spawn with exit 2 and a fixed message naming the key,
// never a value, before any terminal exists. An empty value is no
// assignment, like every other config key. On the legacy transport the family
// cannot be applied: the spawn warns once that it is not applied and starts
// normally. warn is the spawn's warning closure (silent on admission-only
// runs).
func resolveWorkerEnv(ctx *core.Config, env platform.Env, cwd string, warn func(string, *core.Config, platform.Env, string)) map[string]string {
	entries := workerEnvEntries(ctx, env)
	if len(entries) == 0 {
		return nil
	}
	for _, entry := range entries {
		// The family's own spelling first (SOH-867): a key the loader
		// folds into the family without the dotted prefix is refused
		// before its NAME is judged, on every transport, because the
		// normalized key is what the readers enumerate.
		if refusal := core.WorkerEnvKeyRefusal(entry.raw); refusal != "" {
			core.DieFriction("spawn: "+refusal, 2, "", "spawn")
		}
		if refusal := core.WorkerEnvNameRefusal(entry.name); refusal != "" {
			core.DieFriction("spawn: "+refusal, 2, "", "spawn")
		}
	}
	if env.Get("SOHO_TRANSPORT") != "hc" {
		warn(workerEnvLegacyWarn, ctx, env, "spawn")
		return nil
	}
	values := make(map[string]string, len(entries))
	repoRoot, repoRootChecked := "", false
	for _, entry := range entries {
		value := core.Cfg(ctx, entry.key, "", env)
		if value == "" {
			continue
		}
		if strings.Contains(value, workerEnvPlaceholder) {
			if !repoRootChecked {
				repoRoot, repoRootChecked = workerRepoRoot(env, cwd), true
			}
			if repoRoot == "" {
				core.DieFriction("spawn: worker.env."+entry.name+" uses {repo_root} but '"+cwd+"' is not inside a git repository", 2, "", "spawn")
			}
			value = strings.ReplaceAll(value, workerEnvPlaceholder, repoRoot)
		}
		values[entry.name] = value
	}
	if len(values) == 0 {
		return nil
	}
	return values
}

// workerEnvEntries collects the family's members from the loaded
// configuration entries and the environment layer, deduplicated by NAME and
// sorted so a refusal names the same key on every run. A file entry keeps
// the raw NAME the loader preserved in ConfigEntry.Original — the stored key
// is already normalized and would hide a malformed spelling — and the raw
// key itself, which is what the spelling rule (core.WorkerEnvKeyRefusal)
// judges; an entry built without an Original (a test fixture, a session
// value written after the gate) validates its normalized suffix and carries
// no raw spelling to judge. The environment layer enumerates like every
// other key: SOHO_WORKER_ENV_<NAME>, and for a name both carry the
// environment value wins exactly as core.Cfg decides.
func workerEnvEntries(ctx *core.Config, env platform.Env) []workerEnvEntry {
	seen := make(map[string]bool)
	var entries []workerEnvEntry
	add := func(key, name, raw string) {
		if !seen[name] {
			seen[name] = true
			entries = append(entries, workerEnvEntry{key: key, name: name, raw: raw})
		}
	}
	if ctx != nil {
		for key, entry := range ctx.Entries {
			stored, ok := strings.CutPrefix(key, workerEnvStoredPrefix)
			if !ok {
				continue
			}
			name, raw := stored, entry.Original
			if suffix, ok := strings.CutPrefix(entry.Original, "worker.env."); ok {
				name = suffix
			}
			add(key, name, raw)
		}
	}
	for name := range env {
		if rest, ok := strings.CutPrefix(name, "SOHO_WORKER_ENV_"); ok {
			add(workerEnvStoredPrefix+rest, rest, "")
		}
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].name < entries[j].name })
	return entries
}

// workerRepoRoot returns the git top-level of the worker's cwd — the
// repository root of the worktree the worker opens in — or "" when cwd is
// outside a repository or git cannot answer. Git runs with the caller's
// environment cleaned of every repository-local variable it can be
// redirected by (scrubbedGitEnv, SOH-866): a caller holding
// GIT_DIR or GIT_WORK_TREE — a Git hook, a spawned subshell — must not move
// the probe into the caller's repository (SOH-860 F4). The resolver refuses
// a {repo_root} value on the empty answer, before any terminal exists.
func workerRepoRoot(env platform.Env, cwd string) string {
	clean := scrubbedGitEnv(env)
	result := platform.RunCli("git", []string{"-C", cwd, "rev-parse", "--show-toplevel"}, platform.RunOptions{Env: clean, Cwd: cwd, TimeoutMs: 5000})
	if result.NotFound || result.Error != "" || result.TimedOut || result.Status == nil || *result.Status != 0 {
		return ""
	}
	return strings.TrimSpace(result.Stdout)
}

// preSpawnEnvOverrides merges the spawn's explicit environment channels in
// the final start's precedence order: the worker.env family as the base,
// the --env-from snapshot above it, the launch-profile overrides above
// both — the child environment's own merge (internal/hcbackend/backend.go).
// Only the explicit entries: the caller's environment is not an override
// and stays out of the map, so an admission view (the jail preflight) and
// an exec request see exactly the channels the final start carries. Nil
// when no channel carries an entry.
func preSpawnEnvOverrides(o *spawnOptions) map[string]string {
	if len(o.workerEnv) == 0 && len(o.envSnapshot) == 0 && len(o.launchProfile.EnvOverrides) == 0 {
		return nil
	}
	merged := make(map[string]string, len(o.workerEnv)+len(o.envSnapshot)+len(o.launchProfile.EnvOverrides))
	for name, value := range o.workerEnv {
		merged[name] = value
	}
	for name, value := range o.envSnapshot {
		merged[name] = value
	}
	for name, value := range o.launchProfile.EnvOverrides {
		merged[name] = value
	}
	return merged
}

// effectivePreSpawnEnv builds the worker's effective environment for a
// pre-spawn reader in the final start's exact order: the caller's
// environment, then the worker.env family, then the --env-from snapshot,
// then the launch-profile overrides (SOH-860 round 2, F1). A reader that
// runs the worker's tool or reads its configuration sees the environment
// the worker itself will run in — the same precedence the backend gives
// the child. With no explicit channel it returns the caller's environment
// byte for byte.
func effectivePreSpawnEnv(env platform.Env, o *spawnOptions) platform.Env {
	overrides := preSpawnEnvOverrides(o)
	if overrides == nil {
		return env
	}
	out := env.Clone()
	for name, value := range overrides {
		out[name] = value
	}
	return out
}

// workerLaunchEnv is the environment a fresh launch of kind reads its account
// from (SOH-981): the caller's environment, then the explicit channels
// (effectivePreSpawnEnv), then config_dir, then the --env-drop filter. Every
// fresh-launch reader of a file of the worker's account uses it. The result
// is a private copy; the caller's environment never changes.
//
// Native Core does not send the caller's own profile variable to the worker,
// so a CLAUDE_CONFIG_DIR or CODEX_HOME that only the caller has does not
// count there, unless the worker starts through the login shell: the shell
// profile then sets the variable again, and the caller's value is the best
// evidence of what it sets (callerProfileAccount). A dropped PATH stays: soho finds its own tools (git, sqlite3,
// the assistant's CLI) with it, and it names no account.
func workerLaunchEnv(o *spawnOptions, kind string, env platform.Env) platform.Env {
	out := platform.Env(configDirOverrides(*o, kind, effectivePreSpawnEnv(env, o))).Clone()
	if name, unsent := unsentProfileVariable(o, kind, env); unsent && o.loginShell == "" {
		delete(out, name)
	}
	for name := range out {
		if name != "PATH" && envDropRemoves(o.envDrop, name, platform.Current()) {
			delete(out, name)
		}
	}
	return out
}

// unsentProfileVariable names the profile variable of kind, and reports
// whether native Core starts the worker without any channel that sends it.
func unsentProfileVariable(o *spawnOptions, kind string, env platform.Env) (string, bool) {
	name, ok := configDirEnvName(kind)
	if !ok || env.Get("SOHO_TRANSPORT") != "hc" || o.configDir != "" {
		return name, false
	}
	_, sent := preSpawnEnvOverrides(o)[name]
	return name, !sent
}

// callerProfileAccount is the profile folder soho takes from the caller only
// because the login shell probably sets it again, or "" when the folder is
// known: a channel sends it, --env-drop removes it after the profile, or the
// caller has none.
func callerProfileAccount(o *spawnOptions, kind string, env platform.Env) string {
	name, unsent := unsentProfileVariable(o, kind, env)
	if !unsent || o.loginShell == "" {
		return ""
	}
	return workerLaunchEnv(o, kind, env).Get(name)
}

// codexAccountLoginShellNote is the line of a codex launch whose account soho
// cannot be sure of, like the note of the Claude trust line.
const codexAccountLoginShellNote = "spawn: codex account: soho reads %s for '%s'; login_shell=on: the shell profile decides, and one that does not set CODEX_HOME to this folder makes the worker read another one\n"

// noteCodexLoginShellAccount prints that line for a fresh codex launch.
func noteCodexLoginShellAccount(o *spawnOptions, kind string, env platform.Env) {
	if kind != "codex" {
		return
	}
	if folder := callerProfileAccount(o, kind, env); folder != "" {
		_, _ = fmt.Fprintf(platform.Stderr, o.loginShellSetting.NameKey(codexAccountLoginShellNote), text.QuoteControls(folder), text.QuoteControls(o.name))
	}
}

// envDropRemoves reports whether the --env-drop names remove name from the
// worker. It compares as the final filter does: exactly on Unix, and without
// case on Windows, where the environment itself has no case.
func envDropRemoves(dropped []string, name, goos string) bool {
	for _, drop := range dropped {
		if drop == name || goos == "win32" && strings.EqualFold(drop, name) {
			return true
		}
	}
	return false
}

// LiveWorkerEnv is the environment a reader of a live worker's account uses:
// the caller's, with the config_dir the roster row records on top. The roster
// records nothing else of the worker's environment, so nothing else is
// guessed. Without a recorded directory, or for a kind without a profile
// variable, it returns the caller's environment unchanged.
func LiveWorkerEnv(env platform.Env, kind string, fields []string) platform.Env {
	dir, err := RosterConfigDir(fields)
	name, ok := configDirEnvName(kind)
	if err != nil || dir == "" || !ok {
		return env
	}
	out := env.Clone()
	out[name] = dir
	return out
}

// ConfigDirEnv is env with the profile variable of kind set to dir: the
// account a lane or a role config_dir selects. An empty dir, or a kind
// without a profile variable, returns env unchanged.
func ConfigDirEnv(env platform.Env, kind, dir string) platform.Env {
	if _, ok := configDirEnvName(kind); !ok {
		return env
	}
	return configDirOverrides(spawnOptions{configDir: dir}, kind, env)
}
