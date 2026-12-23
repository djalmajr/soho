package core_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/cli"
	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/platform"
)

// loginShellLayers is a repository with one file per configuration layer.
type loginShellLayers struct {
	env   platform.Env
	root  string
	files map[string]string // layer -> file
}

func newLoginShellLayers(t *testing.T) loginShellLayers {
	t.Helper()
	root, home, skill, state := t.TempDir(), t.TempDir(), t.TempDir(), t.TempDir()
	env := platform.Env{"HOME": home, "USERPROFILE": home, "XDG_CONFIG_HOME": filepath.Join(home, ".config"), "TMPDIR": t.TempDir(), "PATH": t.TempDir(), "SOHO_SKILL_DIR": skill, "SOHO_DIR": state, "HERDR_WORKSPACE_ID": "ws"}
	return loginShellLayers{env: env, root: root, files: map[string]string{
		"defaults": filepath.Join(skill, "config.defaults"),
		"user":     platform.UserConfigPath(platform.Current(), env),
		"project":  filepath.Join(root, ".agents", "soho.conf"),
		"session":  filepath.Join(state, "ws", "session.conf"),
	}}
}

// set writes key=value in one layer; env is the environment layer.
func (l loginShellLayers) set(t *testing.T, layer, key, value string) {
	t.Helper()
	if layer == "env" {
		l.env["SOHO_"+strings.ToUpper(strings.ReplaceAll(key, ".", "_"))] = value
		return
	}
	file := l.files[layer]
	if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
		t.Fatal(err)
	}
	old, err := os.ReadFile(file)
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, append(old, []byte(key+"="+value+"\n")...), 0o600); err != nil {
		t.Fatal(err)
	}
}

// The scoped key wins over the general one in every pair of layers, for its own
// kind only, and the setting names the layer and file that decided.
func TestLoginShellKindWinsInEveryLayer(t *testing.T) {
	layers := []string{"defaults", "user", "project", "session", "env"}
	for _, general := range layers {
		for _, scoped := range layers {
			for _, on := range []bool{true, false} {
				l := newLoginShellLayers(t)
				generalValue, scopedValue := "off", "on"
				if !on {
					generalValue, scopedValue = "on", "off"
				}
				l.set(t, general, "login_shell", generalValue)
				l.set(t, scoped, "login_shell.pi", scopedValue)
				ctx := core.LoadConfig(l.env, l.root)
				name := "general " + general + "=" + generalValue + ", pi " + scoped + "=" + scopedValue
				pi, claude := core.LoginShellFor(&ctx, "pi", l.env), core.LoginShellFor(&ctx, "claude", l.env)
				if pi.On != on || pi.Key != "login_shell.pi" || !pi.Scoped {
					t.Errorf("%s: pi=%+v, want on=%t from login_shell.pi", name, pi, on)
				}
				if claude.On == on || claude.Key != "login_shell" || claude.Scoped {
					t.Errorf("%s: claude=%+v, want on=%t from login_shell", name, claude, !on)
				}
				for _, side := range []struct{ layer, variable, origin string }{
					{scoped, "SOHO_LOGIN_SHELL_PI", pi.Origin}, {general, "SOHO_LOGIN_SHELL", claude.Origin},
				} {
					want := side.layer + ", " + l.files[side.layer]
					switch side.layer {
					case "env":
						want = "env, " + side.variable
					case "user":
						want = "user, ~/.config/soho/config"
						if platform.Current() == "win32" {
							want = "user, ~/"
						}
					}
					if !strings.HasPrefix(side.origin, want) {
						t.Errorf("%s: origin=%q, want %q", name, side.origin, want)
					}
				}
			}
		}
	}
}

func TestLoginShellKindFallbacks(t *testing.T) {
	l := newLoginShellLayers(t)
	l.set(t, "project", "login_shell", "on")
	l.set(t, "project", "login_shell.pi", "")
	l.set(t, "project", "login_shell.claude", "yes")
	l.set(t, "project", "login_shell.fx", "off")
	ctx := core.LoadConfig(l.env, l.root)
	for kind, want := range map[string]bool{
		"pi":      true,  // an empty value assigns nothing
		"claude":  false, // an invalid value applies as off
		"fx":      false,
		"FX":      false, // the kind's case does not pick another key
		"grok":    true,
		"unknown": true,
		"":        true,
	} {
		if got := core.LoginShellFor(&ctx, kind, l.env).On; got != want {
			t.Errorf("kind %q: on=%t, want %t", kind, got, want)
		}
	}
	if core.LoginShellFor(nil, "pi", platform.Env{}).On {
		t.Error("without configuration the login shell is off")
	}
}

func loginShellExit(t *testing.T, run func()) (code int, msg string) {
	t.Helper()
	defer func() {
		if v := recover(); v != nil {
			exit, ok := v.(*platform.ExitError)
			if !ok {
				panic(v)
			}
			code, msg = exit.Code, exit.Msg
		}
	}()
	run()
	return 0, ""
}

func loginShellOutput(t *testing.T) (out, errOut *strings.Builder) {
	t.Helper()
	out, errOut = &strings.Builder{}, &strings.Builder{}
	oldOut, oldErr := platform.Stdout, platform.Stderr
	platform.Stdout, platform.Stderr = out, errOut
	t.Cleanup(func() { platform.Stdout, platform.Stderr = oldOut, oldErr })
	return out, errOut
}

// config set and session set accept the key for an active kind with on or off
// and write nothing for anything else.
func TestLoginShellKindConfigSetAndSessionSet(t *testing.T) {
	for _, tc := range []struct{ key, value, refusal string }{
		{key: "login_shell.opencode", value: "off"},
		{key: "login_shell.pi", value: "on"},
		{key: "login_shell.pi", value: "yes", refusal: "invalid value 'yes' for login_shell.pi"},
		{key: "login_shell.pi", value: "ON", refusal: "invalid value 'ON' for login_shell.pi"},
		{key: "login_shell.nosuch", value: "on", refusal: "unknown key 'login_shell.nosuch'"},
		{key: "login_shell.PI", value: "on", refusal: "unknown key 'login_shell.PI'"},
		{key: "login_shell.", value: "on", refusal: "unknown key 'login_shell.'"},
		{key: "login_shell.pi.x", value: "on", refusal: "unknown key 'login_shell.pi.x'"},
		{key: "login_shell.cursor", value: "on", refusal: "worker kind 'cursor' is retired; choose an active kind from 'soho kinds'"},
	} {
		for command, layer := range map[string]string{"config set": "project", "session set": "session"} {
			t.Run(command+" "+tc.key+"="+tc.value, func(t *testing.T) {
				l := newLoginShellLayers(t)
				loginShellOutput(t)
				code, msg := loginShellExit(t, func() {
					ctx := core.LoadConfig(l.env, l.root)
					if command == "config set" {
						core.CmdConfigSet([]string{tc.key, tc.value}, &ctx, l.env, l.root)
					} else {
						core.CmdSessionSet([]string{tc.key, tc.value}, &ctx, l.env, l.root)
					}
				})
				raw, _ := os.ReadFile(l.files[layer])
				if tc.refusal != "" {
					if code != 2 || msg != command+": "+tc.refusal || len(raw) != 0 {
						t.Fatalf("exit=%d msg=%q file=%q", code, msg, raw)
					}
					return
				}
				if code != 0 || !strings.Contains(string(raw), tc.key+"="+tc.value+"\n") {
					t.Fatalf("exit=%d msg=%q file=%q", code, msg, raw)
				}
			})
		}
	}
}

func TestLoginShellKindConfigGetAndListing(t *testing.T) {
	l := newLoginShellLayers(t)
	l.set(t, "project", "login_shell.pi", "on")
	l.env["SOHO_LOGIN_SHELL_OPENCODE"] = "off"
	t.Chdir(l.root)
	out, errOut := loginShellOutput(t)
	for key, want := range map[string]string{"login_shell.pi": "on\n", "login_shell.opencode": "off\n"} {
		out.Reset()
		if code := cli.Run([]string{"config", "get", key}, l.env); code != 0 || out.String() != want {
			t.Errorf("config get %s: exit=%d out=%q err=%q", key, code, out, errOut)
		}
	}
	errOut.Reset()
	if code := cli.Run([]string{"config", "get", "login_shell.nosuch"}, l.env); code != 2 || !strings.Contains(errOut.String(), "unknown key 'login_shell.nosuch'") {
		t.Errorf("config get of an unknown kind: exit=%d err=%q", code, errOut)
	}
	out.Reset()
	ctx := core.LoadConfig(l.env, l.root)
	core.CmdConfig(&ctx, l.env, l.root)
	rows := map[string]string{}
	for _, line := range strings.Split(out.String(), "\n") {
		if fields := strings.Fields(line); len(fields) == 3 {
			rows[fields[0]] = fields[1] + " " + fields[2]
		}
	}
	if rows["login_shell.pi"] != "on project" || rows["login_shell.opencode"] != "off env" {
		t.Errorf("config listing rows: %v", rows)
	}
}

func TestLoginShellKindRetiredKeyIsReported(t *testing.T) {
	l := newLoginShellLayers(t)
	l.set(t, "project", "login_shell.gemini", "on")
	ctx := core.LoadConfig(l.env, l.root)
	if got := strings.Join(core.PersistedRetiredKindKeys(&ctx, l.env), "\n"); got != "login_shell.gemini (project)" {
		t.Errorf("retired keys=%q", got)
	}
}
