package doctor

import (
	"fmt"
	"os"
	"path/filepath"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/spawn"
	"github.com/djalmajr/soho/internal/text"
)

// doctorAccount is one assistant account a worker of a kind can run on
// (SOH-981): the caller's own folder, or a folder a config_dir selects.
type doctorAccount struct {
	folder string
	own    bool
	env    platform.Env // the caller's environment with this account selected
}

// display is how a line names file, a file of the account. The caller's own
// account keeps the spelling it always had; a configured folder is escaped.
func (a doctorAccount) display(file string) string {
	if a.own {
		return file
	}
	return text.QuoteControls(file)
}

// holds reports whether a role that resolves to config_dir dir runs on a.
func (a doctorAccount) holds(dir string) bool {
	if dir == "" {
		return a.own
	}
	return sameFolder(a.folder, dir)
}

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

// ownAccountFolder is the folder of the caller's own account of kind.
func ownAccountFolder(kind string, env platform.Env) string {
	if kind == "claude" {
		if file := claudeUserSettingsPath(env); file != "" {
			return filepath.Dir(file)
		}
		return ""
	}
	return filepath.Dir(codexConfigPath(env))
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

// doctorAccounts lists the accounts of kind (claude or codex): the caller's
// own first, then every other config_dir folder a lane or a role sets for that
// kind, each folder once. problems has one line per folder that cannot be
// used; such a folder is not listed.
func doctorAccounts(kind string, ctx *core.Config, env platform.Env, cwd string) (accounts []doctorAccount, problems []string) {
	accounts = []doctorAccount{{folder: ownAccountFolder(kind, env), own: true, env: env}}
	refused := map[string]bool{}
	for _, role := range doctorModelRoles(ctx, env, cwd) {
		res := core.ResolveRoleSettings(role, ctx, env, cwd, core.RoleFlags{})
		dir := roleConfigDir(res, ctx, env)
		if res.Kind != kind || dir == "" || refused[dir] {
			continue
		}
		problem := ""
		if !core.ConfigDirValueOk(dir) {
			problem = "is not a clean absolute path"
		} else if info, err := os.Stat(dir); err != nil {
			problem = "does not exist or cannot be read"
		} else if !info.IsDir() {
			problem = "is not a folder"
		}
		if problem != "" {
			refused[dir] = true
			problems = append(problems, fmt.Sprintf("config: %s: the %s account folder %s %s; the spawn refuses it", res.ConfigDirFrom, kind, text.QuoteControls(dir), problem))
			continue
		}
		known := false
		for _, account := range accounts {
			known = known || account.holds(dir)
		}
		if !known {
			accounts = append(accounts, doctorAccount{folder: dir, env: spawn.ConfigDirEnv(env, kind, dir)})
		}
	}
	return accounts, problems
}

// doctorAccountFolders reports, once each, the configured account folders the
// other checks cannot read.
func doctorAccountFolders(ctx *core.Config, env platform.Env, cwd string, s *Say) {
	for _, kind := range []string{"claude", "codex"} {
		_, problems := doctorAccounts(kind, ctx, env, cwd)
		for _, problem := range problems {
			s.Warning(problem)
		}
	}
}
