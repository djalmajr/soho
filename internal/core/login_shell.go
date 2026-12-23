package core

import (
	"fmt"
	"path/filepath"
	"strings"

	"github.com/djalmajr/soho/internal/agentexec"
	"github.com/djalmajr/soho/internal/platform"
)

// loginShellKeyPrefix starts the per-assistant form of login_shell:
// login_shell.<kind>=on|off.
const loginShellKeyPrefix = "login_shell."

// LoginShellSetting is the login shell decision for one assistant kind and the
// key that made it.
type LoginShellSetting struct {
	On     bool
	Key    string // login_shell.<kind> when that key has a value, else login_shell
	Scoped bool   // Key is the per-assistant key
	Origin string // layer and file (or variable) that set Key
}

// LoginShellFor is the one reader of login_shell. For a kind,
// login_shell.<kind> wins over login_shell whatever layer sets either one. A
// value other than on applies as off.
func LoginShellFor(ctx *Config, kind string, env platform.Env) LoginShellSetting {
	if ctx == nil {
		ctx = &Config{}
	}
	kind = strings.ToLower(kind)
	if kind != "" {
		stored := NormalizeKey(loginShellKeyPrefix + kind)
		if value := Cfg(ctx, stored, "", env); value != "" {
			return LoginShellSetting{On: value == "on", Key: loginShellKeyPrefix + kind, Scoped: true, Origin: configKeyOrigin(ctx, stored, env)}
		}
	}
	return LoginShellSetting{On: Cfg(ctx, "login_shell", "off", env) == "on", Key: "login_shell", Origin: configKeyOrigin(ctx, "login_shell", env)}
}

// LoginShellUnsupported reports whether workers of this kind cannot start
// through the login shell.
func LoginShellUnsupported(kind string) bool {
	return strings.EqualFold(kind, "opencode")
}

// NameKey rewrites a message about login_shell to name the per-assistant key
// when that key decided the setting: changing login_shell would do nothing
// there. Without a per-assistant key the message comes back unchanged.
func (s LoginShellSetting) NameKey(message string) string {
	if !s.Scoped {
		return message
	}
	return strings.NewReplacer(
		"SOHO_LOGIN_SHELL=off", s.Key+"=off",
		"login_shell=on", s.Key+"=on",
		"config set login_shell on", "config set "+s.Key+" on",
	).Replace(message)
}

// loginShellKindOk reports whether a login_shell.<kind> key names an active
// assistant.
func loginShellKindOk(key string) bool {
	kind, ok := strings.CutPrefix(key, loginShellKeyPrefix)
	return ok && contains(KnownKinds, kind)
}

// loginShellKeyKnown is the key gate of the family. A retired kind passes it so
// that the value gate can answer with the retirement message, as for the other
// per-kind keys; any other name is an unknown key.
func loginShellKeyKnown(key string) bool {
	kind, ok := strings.CutPrefix(key, loginShellKeyPrefix)
	return ok && (contains(KnownKinds, kind) || agentexec.RetiredKind(kind) != "")
}

// configKeyOrigin names the layer that decides a stored key and its file, or
// the environment variable. The user file is shown relative to the home.
func configKeyOrigin(ctx *Config, key string, env platform.Env) string {
	source := CfgSource(ctx, key, env)
	if source == "env" {
		return "env, " + configEnvName(key)
	}
	for _, layer := range ctx.Layers {
		if layer.Source != source || layer.File == "" {
			continue
		}
		file := layer.File
		if home := platform.HomeDir(platform.Current(), env); source == "user" && home != "" {
			if rel, err := filepath.Rel(home, file); err == nil && filepath.IsLocal(rel) {
				file = "~/" + filepath.ToSlash(rel)
			}
		}
		return source + ", " + file
	}
	return source
}

// RoleKindOrigin names what chose a role's effective kind: the key with its
// layer and file, the --kind flag, or the role file.
func RoleKindOrigin(role string, res RoleSettings, ctx *Config, env platform.Env, cwd string) string {
	key := ""
	if strings.HasPrefix(res.KindFrom, "role config (") {
		key = "role." + role + ".kind"
	} else if rest, ok := strings.CutPrefix(res.KindFrom, "lane "); ok {
		lane, _, _ := strings.Cut(rest, " (")
		key = "lane." + lane + ".kind"
	}
	switch {
	case key != "":
		return fmt.Sprintf("%s (%s)", key, configKeyOrigin(ctx, NormalizeKey(key), env))
	case res.KindFrom == "flag":
		return "--kind"
	case res.KindFrom == "role file":
		return fmt.Sprintf("role file (%s)", RoleFile(role, env, cwd))
	}
	return res.KindFrom
}
