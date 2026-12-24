package spawn

// SOH-997: doctor and the probe of setup ask about workers that do not exist
// yet. They read the account that such a worker would get from the
// configuration of now, through the same function as a real launch.

import (
	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/platform"
)

// ConfiguredAccount is what a worker opened now, without spawn options, would
// read its account from.
type ConfiguredAccount struct {
	Env platform.Env
	// Key names the worker.env entry that chooses the folder, or is "" when
	// none does.
	Key string
}

// ConfiguredAccounts resolves the accounts of one configuration. It reads
// worker.env once, because a {repo_root} there runs git.
type ConfiguredAccounts struct {
	ctx         *core.Config
	env, launch platform.Env
	cwd         string
	workerEnv   map[string]string
}

// NewConfiguredAccounts never ends the caller: a worker.env entry that the
// spawn refuses is left out, and doctorWorkerEnv reports it.
func NewConfiguredAccounts(ctx *core.Config, env platform.Env, cwd string) ConfiguredAccounts {
	launch := env.Clone()
	launch["SOHO_TRANSPORT"] = core.TransportMode(ctx, env)
	quiet := func(string, *core.Config, platform.Env, string) {}
	return ConfiguredAccounts{ctx: ctx, env: env, launch: launch, cwd: cwd, workerEnv: workerEnvValues(ctx, launch, cwd, quiet, func(string) {})}
}

// Of is the account of a worker of kind with the config_dir configDir ("" for
// none).
func (c ConfiguredAccounts) Of(kind, configDir string) ConfiguredAccount {
	ctx, env, launch := c.ctx, c.env, c.launch
	o := &spawnOptions{cwd: c.cwd, configDir: configDir, workerEnv: c.workerEnv}
	if LoginShellApplies(ctx, kind, launch) {
		o.loginShell = "on"
	}
	account := ConfiguredAccount{Env: workerLaunchEnv(o, kind, launch)}
	if mode, set := env["SOHO_TRANSPORT"]; set {
		account.Env["SOHO_TRANSPORT"] = mode
	} else {
		delete(account.Env, "SOHO_TRANSPORT")
	}
	if configDir == "" {
		// The list has the homes last, so a folder of the assistant wins. A
		// worker.env name is always in upper case.
		for _, name := range accountVariablesOf(kind) {
			if o.workerEnv[name] != "" {
				account.Key = "worker.env." + name
				break
			}
		}
	}
	return account
}

// LoginShellApplies reports whether a worker of kind opened now starts through
// the login shell. It does not check that SHELL can be used: a spawn that
// cannot use it refuses.
func LoginShellApplies(ctx *core.Config, kind string, env platform.Env) bool {
	return core.TransportMode(ctx, env) == "hc" && core.LoginShellFor(ctx, kind, env).On && !core.LoginShellUnsupported(kind)
}

// FromLoginShell reports whether the worker of a row was opened through the
// login shell: soho then left open a variable that kind reads, because the
// shell profile may have set it. A row without the account field says nothing.
// The private folder of an fx worker with mcp=none is not recorded either, and
// is no sign of a login shell.
func (a WorkerAccount) FromLoginShell(kind, mcp string) bool {
	if !a.known || kind == "fx" && mcp == "none" {
		return false
	}
	for _, name := range accountVariablesOf(kind) {
		if !homeVariable(name) && a.entries[name].state == accountOpen {
			return true
		}
	}
	return false
}

func homeVariable(name string) bool { return name == "HOME" || name == "USERPROFILE" }
