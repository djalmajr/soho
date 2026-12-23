package spawn

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/startup"
)

// The login shell refusals. The first %s is the key that asked for the login
// shell, the last one the layer and file that set it.
const (
	loginShellNeedsShell = "spawn: %s=on needs SHELL to be an absolute path to zsh, bash, ksh or sh; set by %s"
	loginShellOnWindows  = "spawn: %s=on is not supported on Windows; set by %s"
	loginShellNoKind     = "spawn: %s=on is not supported for %s workers; set by %s"
)

// loginShellSupported lists the base names of the shells whose `-l -c` pair
// runs the profile and then the command.
var loginShellSupported = map[string]bool{"zsh": true, "bash": true, "ksh": true, "sh": true}

// resolveLoginShell returns the absolute path of the login shell a native
// worker starts through, or "" when it starts directly, with the setting that
// decided it. Only transport=hc reads the key: the legacy transport returns
// "" without a word, and so do off and an invalid value (it applies as off,
// like trust_cwd).
//
// A kind that cannot use the login shell starts directly when only the general
// login_shell=on reaches it, and warning is the line to print. An explicit
// login_shell.<kind>=on for that kind, a platform or a SHELL that cannot honor
// the key ends the spawn with exit 2 here, before any terminal exists.
func resolveLoginShell(ctx *core.Config, env platform.Env, kind string, kindOrigin func() string) (shell, warning string, setting core.LoginShellSetting) {
	if env.Get("SOHO_TRANSPORT") != "hc" {
		return "", "", core.LoginShellSetting{}
	}
	setting = core.LoginShellFor(ctx, kind, env)
	if !setting.On {
		return "", "", setting
	}
	if core.LoginShellUnsupported(kind) {
		if setting.Scoped {
			core.DieFriction(fmt.Sprintf(loginShellNoKind, setting.Key, kind, setting.Origin), 2, "", "spawn")
		}
		return "", fmt.Sprintf("spawn: %s=on (%s) does not apply to %s workers (kind from %s); the worker starts without the login shell, so keys and PATH entries that only the shell profile sets do not reach it. Set login_shell.%s=off to end this warning",
			setting.Key, setting.Origin, kind, kindOrigin(), strings.ToLower(kind)), setting
	}
	if startup.CurrentPlatform() == "win32" {
		core.DieFriction(fmt.Sprintf(loginShellOnWindows, setting.Key, setting.Origin), 2, "", "spawn")
	}
	needsShell := fmt.Sprintf(loginShellNeedsShell, setting.Key, setting.Origin)
	shell = env.Get("SHELL")
	if !filepath.IsAbs(shell) || !loginShellSupported[filepath.Base(shell)] {
		core.DieFriction(needsShell, 2, "", "spawn")
	}
	info, err := os.Stat(shell)
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0o111 == 0 {
		core.DieFriction(needsShell, 2, "", "spawn")
	}
	return shell, "", setting
}
