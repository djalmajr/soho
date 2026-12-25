package doctor

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/kinds"
	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/spawn"
)

// accountFiles has, for each kind whose accounts doctor checks, the variable
// that selects the folder and how a line spells the folder used without it.
// soho does not know that folder for fx.
var accountFiles = map[string]struct{ variable, standard string }{
	"claude": {"CLAUDE_CONFIG_DIR", "~/.claude"},
	"codex":  {"CODEX_HOME", "~/.codex"},
	"pi":     {"PI_CODING_AGENT_DIR", "~/.pi/agent"},
	"fx":     {"FX_HOME", ""},
}

// doctorAccount is one assistant account that the caller has or that a worker
// of a configured role would use (SOH-981, SOH-997).
type doctorAccount struct {
	kind     string
	folder   string
	standard bool     // the folder used without any variable, in the caller's home
	only     bool     // standard, and the caller has no other one: a line needs no name
	keys     []string // the configuration keys and variables that choose the folder
	env      platform.Env
	roles    map[string]bool // the roles whose worker can run on it
}

// file is how a line names a file of the account: by the keys that choose the
// account, never by its folder.
func (a doctorAccount) file(name string) string {
	if a.standard {
		return accountFiles[a.kind].standard + "/" + name
	}
	return name + " of " + a.name()
}

func (a doctorAccount) name() string {
	if a.standard {
		return "the default account"
	}
	return "the account in " + strings.Join(a.keys, ", ")
}

// runs reports whether the worker of role can run on a.
func (a doctorAccount) runs(role string) bool { return a.roles[role] }

// sameFolder compares two folders by what they resolve to, so a symlink or
// another spelling of one folder is the same account.
func sameFolder(a, b string) bool {
	if a == "" || b == "" {
		return false
	}
	if filepath.Clean(a) == filepath.Clean(b) {
		return true
	}
	left, errLeft := os.Stat(a)
	right, errRight := os.Stat(b)
	return errLeft == nil && errRight == nil && os.SameFile(left, right)
}

// accountFolder is the folder of the account of kind that env selects, or ""
// without a home.
func accountFolder(kind string, env platform.Env) string {
	switch kind {
	case "claude":
		if file := claudeUserSettingsPath(env); file != "" {
			return filepath.Dir(file)
		}
		return ""
	case "codex":
		return filepath.Dir(codexConfigPath(env))
	case "pi":
		return kinds.PiAgentDir(env)
	}
	if folder := env.Get("FX_HOME"); folder != "" {
		return folder
	}
	// No path has a NUL: this only tells the unknown folders of two homes apart.
	return platform.HomeDir(platform.Current(), env) + "\x00fx"
}

func codexConfigPath(env platform.Env) string {
	home := env.Get("CODEX_HOME")
	if home == "" {
		home = filepath.Join(platform.HomeDir(platform.Current(), env), ".codex")
	}
	return filepath.Join(home, "config.toml")
}

// roleConfigDir is the config_dir a role's worker opens with. Only native
// Core applies one: the legacy transport refuses the spawn.
func roleConfigDir(res core.RoleSettings, ctx *core.Config, env platform.Env) string {
	if core.TransportMode(ctx, env) != "hc" {
		return ""
	}
	return res.ConfigDir
}

// accountSource gives the accounts of one doctor run, so that every check of
// the run shares one question to Core and one look at worker.env.
type accountSource struct {
	ctx        *core.Config
	env        platform.Env
	cwd        string
	configured *spawn.ConfiguredAccounts
}

// accounts is the source of this run. Core is asked for the variables of the
// kinds that the roles use, when the first role without a choice needs it.
func (s *Say) accounts(ctx *core.Config, env platform.Env, cwd string) *accountSource {
	if s.source == nil {
		var used []string
		for _, role := range accountRoles(ctx, env, cwd) {
			kind := core.ResolveRoleSettings(role, ctx, env, cwd, core.RoleFlags{}).Kind
			if _, checked := accountFiles[kind]; checked && !slices.Contains(used, kind) {
				used = append(used, kind)
			}
		}
		s.source = &accountSource{ctx: ctx, env: env, cwd: cwd, configured: spawn.NewConfiguredAccounts(ctx, env, cwd, used...)}
	}
	return s.source
}

// accountRoles lists the roles that can open a worker: with lanes on, one that
// has a lane, or a kind of its own.
func accountRoles(ctx *core.Config, env platform.Env, cwd string) []string {
	return slices.DeleteFunc(doctorModelRoles(ctx, env, cwd), func(role string) bool {
		return core.LanesEnabled(ctx, env) && core.LaneOfRole(ctx, role, env) == "" && core.Cfg(ctx, "role_"+strings.ReplaceAll(role, "-", "_")+"_kind", "", env) == ""
	})
}

// list has the accounts of kind: the caller's own first, then
// every other one that the worker of a role would use, each folder once. The
// default account is one of them when a role chooses none and the caller has
// another one in its variable, also with the login shell: the shell profile may
// or may not set the variable. There are at most two accounts per role and one
// more. The only process here is one git call, bounded to 5 s, when a worker.env
// value has {repo_root}, and one question to Core, also with 5 s. problems has one line per folder that cannot be used;
// such a folder is not listed.
func (c *accountSource) list(kind string) (accounts []doctorAccount, problems []string) {
	ctx, env, cwd := c.ctx, c.env, c.cwd
	variable := accountFiles[kind].variable
	defaultEnv := env.Clone()
	delete(defaultEnv, variable)
	defaultFolder := accountFolder(kind, defaultEnv)
	callerFolder := accountFolder(kind, env)
	isStandard := func(folder string) bool { return folder == "" || sameFolder(folder, defaultFolder) }
	add := func(accountEnv platform.Env, key, role string) {
		folder := accountFolder(kind, accountEnv)
		if folder == "" && role != "" {
			return
		}
		at := slices.IndexFunc(accounts, func(a doctorAccount) bool { return sameFolder(a.folder, folder) })
		if at < 0 {
			at = len(accounts)
			standard := isStandard(folder)
			accounts = append(accounts, doctorAccount{kind: kind, folder: folder, standard: standard, only: standard && isStandard(callerFolder), env: accountEnv, roles: map[string]bool{}})
		}
		if key != "" && !slices.Contains(accounts[at].keys, key) {
			accounts[at].keys = append(accounts[at].keys, key)
		}
		if role != "" {
			accounts[at].roles[role] = true
		}
	}
	callerKey := ""
	if env.Get(variable) != "" {
		callerKey = variable + " of this shell"
	}
	add(env, callerKey, "")

	type refusal struct{ dir, problem string }
	var refusals []refusal
	unusable := ""
	refusedKeys := map[string][]string{}
	for _, role := range accountRoles(ctx, env, cwd) {
		res := core.ResolveRoleSettings(role, ctx, env, cwd, core.RoleFlags{})
		if res.Kind != kind {
			continue
		}
		dir := ""
		if kind == "claude" || kind == "codex" {
			dir = roleConfigDir(res, ctx, env)
		}
		if dir != "" {
			if problem := configDirProblem(dir); problem != "" {
				if refusedKeys[dir] == nil {
					refusals = append(refusals, refusal{dir, problem})
				}
				if !slices.Contains(refusedKeys[dir], res.ConfigDirFrom) {
					refusedKeys[dir] = append(refusedKeys[dir], res.ConfigDirFrom)
				}
				continue
			}
		}
		account := c.configured.Of(kind, dir)
		if account.Unusable != "" {
			unusable = account.Unusable
			continue
		}
		key := account.Key
		if dir != "" {
			key = res.ConfigDirFrom
		}
		add(account.Env, key, role)
		if key == "" && callerKey != "" && core.TransportMode(ctx, env) == "hc" {
			add(defaultEnv, "", role)
		}
	}
	for _, refused := range refusals {
		problems = append(problems, fmt.Sprintf("config: %s: the %s account folder %s; the spawn refuses it", strings.Join(refusedKeys[refused.dir], ", "), kind, refused.problem))
	}
	if unusable != "" {
		problems = append(problems, fmt.Sprintf("config: %s: its value cannot be used as a folder, so the %s checks skip the account of the workers that get it", unusable, kind))
	}
	return accounts, problems
}

func configDirProblem(dir string) string {
	if !core.ConfigDirValueOk(dir) {
		return "is not a clean absolute path"
	}
	if info, err := os.Stat(dir); err != nil {
		return "does not exist or cannot be read"
	} else if !info.IsDir() {
		return "is not a folder"
	}
	return ""
}

// ofWorkers lists only the accounts that a worker of kind can use. When no role
// uses the kind, it is the one a worker opened by hand would get. An account
// that cannot be used is left out, and nothing stands for it.
func (c *accountSource) ofWorkers(kind string) []doctorAccount {
	all, problems := c.list(kind)
	var used []doctorAccount
	for _, account := range all {
		if len(account.roles) > 0 {
			used = append(used, account)
		}
	}
	if len(used) > 0 || len(problems) > 0 {
		return used
	}
	configured := c.configured.Of(kind, "")
	account := doctorAccount{kind: kind, folder: accountFolder(kind, configured.Env), env: configured.Env}
	switch {
	case configured.Key != "":
		account.keys = []string{configured.Key}
	case configured.Env.Get(accountFiles[kind].variable) != "":
		account.keys = []string{accountFiles[kind].variable + " of this shell"}
	default:
		account.standard = true
		account.only = all[0].standard
	}
	return []doctorAccount{account}
}

// doctorAccountFolders reports, once each, the configured account folders the
// other checks cannot read.
func doctorAccountFolders(ctx *core.Config, env platform.Env, cwd string, s *Say) {
	for _, kind := range []string{"claude", "codex", "pi", "fx"} {
		_, problems := s.accounts(ctx, env, cwd).list(kind)
		for _, problem := range problems {
			s.Warning(problem)
		}
	}
}
