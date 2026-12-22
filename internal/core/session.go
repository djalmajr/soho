package core

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/djalmajr/soho/internal/backend"
	"github.com/djalmajr/soho/internal/launchprofile"
	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/transport"
)

func SessionConfPath(ctx *Config, env platform.Env, cwd string) string {
	// The base configuration is already loaded here. Resolve its transport
	// before asking for the caller, so a project-selected hc session is read
	// by the same layer that writes it. Do not mutate the caller's env.
	if env.Get("HC_TERMINAL_ID") != "" && TransportMode(ctx, env) == "hc" && env.Get("SOHO_TRANSPORT") != "hc" {
		env = env.Clone()
		env["SOHO_TRANSPORT"] = "hc"
	}
	svc := backend.New(env)
	workspace := svc.Runtime.Caller().WorkspaceID
	if workspace == "" && !svc.Runtime.Caller().Inside {
		return ""
	}
	if workspace == "" && env.Get("SOHO_TRANSPORT") != "hc" {
		// The herdr fallback: hc has no pane current, and without a session
		// there is no session.conf to name (DJA-604 stage 2b).
		result := svc.Legacy.PaneCurrentRaw(nil, transport.Call{Timeout: 10 * time.Second})
		if !result.Process.NotFound && result.Process.Status != nil && *result.Process.Status == 0 {
			var payload struct {
				Result struct {
					Pane struct {
						WorkspaceID string `json:"workspace_id"`
					} `json:"pane"`
				} `json:"result"`
			}
			if json.Unmarshal([]byte(result.Value), &payload) == nil {
				workspace = payload.Result.Pane.WorkspaceID
			}
		}
	}
	if workspace == "" {
		return ""
	}
	return filepath.Join(StateRootPath(ctx, env, cwd), workspace, "session.conf")
}

func CmdSession(argv []string, ctx *Config, env platform.Env, cwd string) {
	sub := ""
	if len(argv) != 0 {
		sub = argv[0]
	}
	switch sub {
	case "set":
		CmdSessionSet(argv[1:], ctx, env, cwd)
	case "clear":
		CmdSessionClear(argv[1:], ctx, env, cwd)
	case "show", "":
		CmdSessionShow(ctx, env, cwd)
	default:
		platform.Die(fmt.Sprintf("session: unknown subcommand '%s' (set <key> <value> | clear [key] | show)", sub), 2)
	}
}

// parseSessionPair reads <key> <value> or <key>=<value>. A value may begin
// with hyphens (lane.review.args --add-dir /x): only an argument before the
// key, or after a value that does not begin with a hyphen, is an unknown
// option, and a "--" ends option parsing for what follows.
func parseSessionPair(argv []string, command string) (key, value string, sawValue, inline bool) {
	noOptions := false
	for _, arg := range argv {
		if !noOptions && arg == "--" {
			noOptions = true
			continue
		}
		if !noOptions && strings.HasPrefix(arg, "--") && (key == "" || (sawValue && !strings.HasPrefix(value, "-"))) {
			platform.Die(fmt.Sprintf("%s: unknown option '%s'", command, arg), 2)
		}
		if key == "" {
			if eq := strings.IndexByte(arg, '='); eq > 0 {
				key, value = arg[:eq], arg[eq+1:]
				inline = true
				sawValue = value != ""
			} else {
				key = arg
			}
			continue
		}
		if !sawValue {
			value, sawValue = arg, true
		} else if strings.HasPrefix(value, "-") {
			value += " " + arg
		} else {
			platform.Die(fmt.Sprintf("%s: unexpected argument '%s'", command, arg), 2)
		}
	}
	return key, value, sawValue, inline
}

// refuseSessionStateInSkill makes session set/clear exit 2 with the skill
// refusal before SessionConfPath (no herdr pane current), StateRoot (no
// .gitignore append) or any MkdirAll/write, the same way StateDir does.
func refuseSessionStateInSkill(ctx *Config, env platform.Env, cwd, command string) {
	if skill := StateInSkill(ctx, env, cwd); skill != "" {
		platform.Die(StateInSkillMessage(command, StateRootPath(ctx, env, cwd), skill), 2)
	}
}

func CmdSessionSet(argv []string, ctx *Config, env platform.Env, cwd string) {
	// Only the new selector defers state lookup until after validation.
	// Other keys preserve their existing state-refusal diagnostic order.
	tuiSelector := false
	for _, arg := range argv {
		if arg == "--" {
			continue
		}
		tuiSelector = arg == "opencode_tui_profile" || strings.HasPrefix(arg, "opencode_tui_profile=")
		break
	}
	if !tuiSelector {
		refuseSessionStateInSkill(ctx, env, cwd, "session set")
	}
	key, value, sawValue, inline := parseSessionPair(argv, "session set")
	key, value, sawValue = SplitPairArg(key, value, sawValue, "session set")
	if key == "" || (!sawValue && !inline) {
		platform.Die("usage: session set <key> <value> | <key>=<value>", 2)
	}
	// SOH-567 parity with config set: an explicit empty value is accepted
	// for the args keys (configEmptyValueOk), in both spellings; every
	// other key keeps refusing, the inline spelling with the usage line
	// it always got and the two-argument spelling with the empty-value
	// refusal.
	if value == "" && !configEmptyValueOk(key) {
		if inline {
			platform.Die("usage: session set <key> <value> | <key>=<value>", 2)
		}
		platform.Die("session set: empty value", 2)
	}
	// SOH-870: a worker.env key spelled outside the family's own spelling is
	// refused with the spawn's fixed message, ahead of the name rule and the
	// key gate, so it never falls through to an "unknown key" message; the
	// message names the key, never the supplied value.
	if refusal := WorkerEnvSpellingRefusal(key); refusal != "" {
		platform.Die("session set: "+refusal, 2)
	}
	// SOH-860 (F3): the family's own rule speaks before the key gate, so
	// the refusal names the key and never the supplied value.
	if name, ok := WorkerEnvNameFromKey(key); ok {
		if refusal := WorkerEnvNameRefusal(name); refusal != "" {
			platform.Die("session set: "+refusal, 2)
		}
	}
	if !ConfigKeyOk(key) {
		platform.Die("session set: unknown key '"+key+"'", 2)
	}
	if !ConfigValueOk(key, value, env, cwd) {
		if key == "opencode_tui_profile" {
			platform.Die("session set: "+launchprofile.ErrInvalidTUIProfile.Error(), 2)
		}
		if retired := RetiredKindRefusal(key, value); retired != "" {
			platform.Die("session set: "+retired, 2)
		}
		// SOH-860 F3: a worker.env refusal names the key only, never the value.
		if _, family := WorkerEnvNameFromKey(key); family {
			platform.Die("session set: invalid value for "+key, 2)
		}
		platform.Die("session set: invalid value '"+value+"' for "+key, 2)
	}
	if tuiSelector {
		refuseSessionStateInSkill(ctx, env, cwd, "session set")
	}
	sessionFile := SessionConfPath(ctx, env, cwd)
	if sessionFile == "" {
		platform.Die("session set: no Herdr workspace here (run inside Herdr, or set HERDR_WORKSPACE_ID)", 2)
	}
	func() {
		defer func() { _ = recover() }()
		StateRoot(ctx, env, cwd)
	}()
	if err := os.MkdirAll(filepath.Dir(sessionFile), 0o777); err != nil {
		platform.Die(fmt.Sprintf("session set: could not rewrite %s (file left untouched)", sessionFile), 4)
	}
	configWritePair(sessionFile, key, value, env, cwd, "session set")
	fmt.Fprintf(platform.Stdout, "set %s=%s in %s (session: this Herdr workspace only; above project and user, below flags and SOHO_*)\n", key, value, sessionFile)
}

func CmdSessionClear(argv []string, ctx *Config, env platform.Env, cwd string) {
	refuseSessionStateInSkill(ctx, env, cwd, "session clear")
	key := ""
	if len(argv) > 0 {
		key = argv[0]
	}
	if len(argv) > 1 {
		platform.Die("usage: session clear [key]", 2)
	}
	sessionFile := SessionConfPath(ctx, env, cwd)
	if sessionFile == "" {
		platform.Die("session clear: no Herdr workspace here (run inside Herdr, or set HERDR_WORKSPACE_ID)", 2)
	}
	if key == "" {
		if info, err := os.Lstat(sessionFile); err == nil {
			if info.Mode()&os.ModeSymlink != 0 {
				if _, err := os.Stat(sessionFile); os.IsNotExist(err) {
					fmt.Fprintln(platform.Stdout, "session is empty (nothing to clear)")
					return
				}
			}
			if info.IsDir() {
				platform.Die(fmt.Sprintf("session clear: could not clear %s (file left untouched)", sessionFile), 4)
			}
			if err := os.Remove(sessionFile); err != nil {
				platform.Die(fmt.Sprintf("session clear: could not clear %s (file left untouched)", sessionFile), 4)
			}
			fmt.Fprintf(platform.Stdout, "session cleared: %s\n", sessionFile)
		} else if os.IsNotExist(err) {
			fmt.Fprintln(platform.Stdout, "session is empty (nothing to clear)")
		} else {
			platform.Die(fmt.Sprintf("session clear: could not clear %s (file left untouched)", sessionFile), 4)
		}
		return
	}
	if refusal := WorkerEnvSpellingRefusal(key); refusal != "" {
		platform.Die("session clear: "+refusal, 2)
	}
	if !ConfigKeyOk(key) {
		platform.Die("session clear: unknown key '"+key+"'", 2)
	}
	if _, err := os.Stat(sessionFile); os.IsNotExist(err) {
		fmt.Fprintln(platform.Stdout, "session is empty (nothing to clear)")
		return
	}
	ConfigClearKey(sessionFile, key)
	fmt.Fprintf(platform.Stdout, "cleared %s from %s\n", key, sessionFile)
}

func CmdSessionShow(ctx *Config, env platform.Env, cwd string) {
	sessionFile := SessionConfPath(ctx, env, cwd)
	if sessionFile != "" {
		if info, err := os.Stat(sessionFile); err == nil && info.Size() > 0 {
			text, readErr := platform.ReadTextFile(sessionFile)
			if readErr == nil {
				fmt.Fprintf(platform.Stdout, "%s\nsession file: %s\n", text, sessionFile)
				return
			}
		}
	}
	fmt.Fprintln(platform.Stdout, "session is empty (no session overrides for this workspace)")
}
