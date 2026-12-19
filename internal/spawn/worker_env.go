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
	"sort"
	"strings"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/platform"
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

// resolveWorkerEnv resolves the worker.env.<NAME> family for this spawn and
// returns the entries the backend must merge into the worker's environment,
// or nil when the family is absent or not applied. A reserved or malformed
// name, and a {repo_root} value whose worker cwd sits outside a repository,
// end the spawn with exit 2 and a fixed message naming the key — never a
// value — before any terminal exists. On the legacy transport the family
// cannot be applied: the spawn warns once that it is not applied and starts
// normally. warn is the spawn's warning closure (silent on admission-only
// runs).
func resolveWorkerEnv(ctx *core.Config, env platform.Env, cwd string, warn func(string, *core.Config, platform.Env, string)) map[string]string {
	names := workerEnvNames(ctx, env)
	if len(names) == 0 {
		return nil
	}
	for _, name := range names {
		if refusal := core.WorkerEnvNameRefusal(name); refusal != "" {
			core.DieFriction("spawn: "+refusal, 2, "", "spawn")
		}
	}
	if env.Get("SOHO_TRANSPORT") != "hc" {
		warn(workerEnvLegacyWarn, ctx, env, "spawn")
		return nil
	}
	values := make(map[string]string, len(names))
	repoRoot, repoRootChecked := "", false
	for _, name := range names {
		value := core.Cfg(ctx, workerEnvStoredPrefix+name, "", env)
		if strings.Contains(value, workerEnvPlaceholder) {
			if !repoRootChecked {
				repoRoot, repoRootChecked = workerRepoRoot(env, cwd), true
			}
			if repoRoot == "" {
				core.DieFriction("spawn: worker.env."+name+" uses {repo_root} but '"+cwd+"' is not inside a git repository", 2, "", "spawn")
			}
			value = strings.ReplaceAll(value, workerEnvPlaceholder, repoRoot)
		}
		values[name] = value
	}
	return values
}

// workerEnvNames collects the family's NAMEs from the loaded configuration
// entries and the environment layer, sorted so a refusal names the same key
// on every run. An entry stored under the normalized prefix and an
// environment variable spelled SOHO_WORKER_ENV_<NAME> are one name; the
// value precedence stays core.Cfg's (the environment layer wins).
func workerEnvNames(ctx *core.Config, env platform.Env) []string {
	seen := make(map[string]bool)
	var names []string
	add := func(name string) {
		if name != "" && !seen[name] {
			seen[name] = true
			names = append(names, name)
		}
	}
	if ctx != nil {
		for key := range ctx.Entries {
			if name, ok := strings.CutPrefix(key, workerEnvStoredPrefix); ok {
				add(name)
			}
		}
	}
	for name := range env {
		if rest, ok := strings.CutPrefix(name, "SOHO_WORKER_ENV_"); ok {
			add(rest)
		}
	}
	sort.Strings(names)
	return names
}

// workerRepoRoot returns the git top-level of the worker's cwd — the
// repository root of the worktree the worker opens in — or "" when cwd is
// outside a repository or git cannot answer. The resolver refuses a
// {repo_root} value on the empty answer, before any terminal exists.
func workerRepoRoot(env platform.Env, cwd string) string {
	result := platform.RunCli("git", []string{"-C", cwd, "rev-parse", "--show-toplevel"}, platform.RunOptions{Env: env, Cwd: cwd, TimeoutMs: 5000})
	if result.NotFound || result.Error != "" || result.TimedOut || result.Status == nil || *result.Status != 0 {
		return ""
	}
	return strings.TrimSpace(result.Stdout)
}
