package spawn

// SOH-997: doctor and the probe of setup ask about workers that do not exist
// yet. They read the account that such a worker would get from the
// configuration of now, through the same function as a real launch.

import (
	"slices"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/platform"
)

// ConfiguredAccount is what a worker opened now, without spawn options, would
// read its account from.
type ConfiguredAccount struct {
	Env platform.Env
	// Key names what chooses the folder: a worker.env entry, or a variable of
	// Herdr Core. It is "" when neither does.
	Key string
	// Unusable names the variable of Herdr Core whose value soho cannot use as
	// a folder, or is "". The account is then unknown.
	Unusable string
}

// ConfiguredAccounts resolves the accounts of one configuration. It works out
// worker.env once, because a {repo_root} there runs git, and asks Core at most
// once, for the variables of kinds.
type ConfiguredAccounts struct {
	ctx         *core.Config
	env, launch platform.Env
	cwd         string
	kinds       []string
	workerEnv   map[string]string
	loaded      bool
	answer      *coreAccountAnswer
}

// NewConfiguredAccounts reads and asks nothing yet. It never ends the caller: a
// worker.env entry that the spawn refuses is left out, and doctorWorkerEnv
// reports it.
func NewConfiguredAccounts(ctx *core.Config, env platform.Env, cwd string, kinds ...string) *ConfiguredAccounts {
	if ctx == nil {
		ctx = &core.Config{}
	}
	launch := env.Clone()
	launch["SOHO_TRANSPORT"] = core.TransportMode(ctx, env)
	return &ConfiguredAccounts{ctx: ctx, env: env, launch: launch, cwd: cwd, kinds: kinds}
}

func (c *ConfiguredAccounts) options(kind, configDir string) *spawnOptions {
	if !c.loaded {
		c.loaded = true
		quiet := func(string, *core.Config, platform.Env, string) {}
		c.workerEnv = workerEnvValues(c.ctx, c.launch, c.cwd, quiet, func(string) {})
	}
	o := &spawnOptions{cwd: c.cwd, configDir: configDir, workerEnv: c.workerEnv}
	if LoginShellApplies(c.ctx, kind, c.launch) {
		o.loginShell = "on"
	}
	return o
}

// askCore gives o what Core said. The one question has the variables of all
// the kinds, so a second kind does not ask again. Without an answer, and for a
// kind outside the question, the variable counts as absent: here the caller's
// value never stands for the worker's.
func (c *ConfiguredAccounts) askCore(o *spawnOptions, kind string) []string {
	question := coreQuestion(o, kind, c.launch, platform.Current())
	if len(question) == 0 {
		return nil
	}
	if c.answer == nil && slices.Contains(c.kinds, kind) {
		c.answer = &coreAccountAnswer{asked: true}
		for _, asked := range c.kinds {
			c.answer.names = append(c.answer.names, coreQuestion(c.options(asked, ""), asked, c.launch, platform.Current())...)
		}
		if len(c.answer.names) > 0 {
			c.answer.values, _ = askCoreAccount(c.launch, c.answer.names)
		}
	}
	o.coreAccount = &coreAccountAnswer{asked: true, names: question, values: map[string]string{}}
	if !slices.Contains(c.kinds, kind) {
		return question
	}
	for _, name := range question {
		if value, set := c.answer.values[name]; set {
			o.coreAccount.values[name] = value
		}
	}
	return question
}

// Of is the account of a worker of kind with the config_dir configDir ("" for
// none).
func (c *ConfiguredAccounts) Of(kind, configDir string) ConfiguredAccount {
	o := c.options(kind, configDir)
	question := c.askCore(o, kind)
	account := ConfiguredAccount{Env: workerLaunchEnv(o, kind, c.launch)}
	if mode, set := c.env["SOHO_TRANSPORT"]; set {
		account.Env["SOHO_TRANSPORT"] = mode
	} else {
		delete(account.Env, "SOHO_TRANSPORT")
	}
	if configDir != "" {
		return account
	}
	// The list has the homes last, so a folder of the assistant wins. A
	// worker.env name is always in upper case.
	for _, name := range accountVariablesOf(kind) {
		if o.workerEnv[name] != "" {
			account.Key = "worker.env." + name
			break
		}
		if !slices.Contains(question, name) || o.coreAccount.values[name] == "" {
			continue
		}
		if coreFolderKept(o.coreAccount.values[name]) {
			account.Key = name + " of Herdr Core"
		} else {
			account.Unusable = name + " of Herdr Core"
		}
		break
	}
	return account
}

// LoginShellApplies reports whether a worker of kind opened now starts through
// the login shell. It does not check that SHELL can be used: a spawn that
// cannot use it refuses.
func LoginShellApplies(ctx *core.Config, kind string, env platform.Env) bool {
	return core.TransportMode(ctx, env) == "hc" && core.LoginShellFor(ctx, kind, env).On && !core.LoginShellUnsupported(kind)
}

// LeftOpen reports whether soho left open a variable that kind reads when it
// opened the worker of a row. That is a worker of the login shell, whose
// profile may have set the variable, or one opened while Core did not answer;
// the row does not tell the two apart. A row without the account field says
// nothing, and the private folder of an fx worker with mcp=none is never
// recorded.
func (a WorkerAccount) LeftOpen(kind, mcp string) bool {
	if !a.known || privateFxHome(&spawnOptions{mcp: mcp}, kind, "FX_HOME") {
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
