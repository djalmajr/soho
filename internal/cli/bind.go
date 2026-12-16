package cli

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/hcbackend"
	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/transport"
)

// Identity gate modes for a command: gated runs the whole check; soft only
// swaps in a valid binding (it never refuses); skip leaves the environment
// alone.
const (
	bgGated = iota
	bgSoft
	bgSkip
)

// backgroundGateMode classifies a command for the background-job identity
// gate. Commands that derive nothing from the inherited terminal id, the
// help forms, bind itself and the read-only diagnostics skip it; doctor and
// hook read the binding when there is one but never refuse. An unknown
// command dies as unknown without effects, so it skips as well.
func backgroundGateMode(args []string) int {
	if len(args) == 0 {
		return bgSkip
	}
	command := args[0]
	switch command {
	case "doctor", "hook":
		return bgSoft
	case "bind", "help", "-h", "--help", "--version", "gate", "queue", "mutation-guard", "inventory", "pressure", "kinds", "lint", "evidence":
		return bgSkip
	case "config":
		if len(args) > 1 && args[1] == "get" {
			return bgSkip
		}
	case "capabilities":
		if len(args) == 2 && args[1] == "--json" {
			return bgSkip
		}
	}
	if len(args) == 2 && (args[1] == "--help" || args[1] == "-h") {
		return bgSkip
	}
	if !knownCommands[command] && command != "plugin" {
		return bgSkip
	}
	return bgGated
}

// enforceBackgroundJobIdentity is the single point where a Claude Code
// background job's inherited HC_TERMINAL_ID stops being trusted. A job
// inherits the id of the terminal that started the daemon, so under
// transport=hc it acts through a terminal that is not its own unless a
// binding (soho bind) names the terminal that shows it. With a valid binding
// the returned environment carries the bound terminal as HC_TERMINAL_ID,
// which is the identity the caller, the session and the state directory all
// derive from; without one the command is refused (caller_check=refuse),
// continues with a warning (warn) or is left alone (off). The gate decides
// with the effective configuration the command loads, the session layer
// included: transport=hc that only session.conf carries still asks for the
// binding, and caller_check=off there lifts the refusal. Reading the
// inherited session configuration decides nothing else — the identity swap
// still comes from the binding file alone — and the gate writes no state of
// its own.
func enforceBackgroundJobIdentity(args []string, env platform.Env) platform.Env {
	if !core.BackgroundJob(env) {
		return env
	}
	inherited := env.Get("HC_TERMINAL_ID")
	if inherited == "" {
		return env
	}
	mode := backgroundGateMode(args)
	if mode == bgSkip {
		return env
	}
	cwd, err := os.Getwd()
	if err != nil {
		return env
	}
	// The same loader cli.Run gives the command right after this gate
	// (LoadConfigFor: the defaults, user, project and session layers). The
	// managed supervisor's user selection is not known here yet; it only
	// replaces the user layer's file, and this gate decides refuse, warn or
	// bind, never an effect.
	cfg := core.LoadConfig(env, cwd)
	if core.TransportMode(&cfg, env) != "hc" {
		return env
	}
	policy := core.CallerCheckMode(&cfg, env)
	if policy == "off" {
		return env
	}
	root := core.StateRootPath(&cfg, env, cwd)
	if terminal, ok := core.BoundTerminal(root, env); ok {
		bound := env.Clone()
		bound["HC_TERMINAL_ID"] = terminal
		return bound
	}
	if mode == bgSoft {
		return env
	}
	if policy == "refuse" {
		platform.Die(core.BackgroundJobLine(args[0], inherited, true), 2)
	}
	_, _ = fmt.Fprintf(platform.Stderr, "soho: %s\n", core.BackgroundJobLine(args[0], inherited, false))
	return env
}

// cmdBind records which terminal shows this Claude Code background job.
// It verifies, before writing anything, that the process is a background
// job with a session UUID, that the terminal name is a Core name, and that
// hc reports the terminal live and showing a Claude Code session.
func cmdBind(args []string, env platform.Env, cwd string) int {
	if len(args) != 1 || args[0] == "" || args[0][0] == '-' {
		platform.Die("bind: usage: soho bind <terminal>", 2)
	}
	session := env.Get("CLAUDE_CODE_SESSION_ID")
	if !core.BackgroundJob(env) || !core.ValidBindSession(session) {
		platform.Die("bind: this process is not a Claude Code background job; nothing to bind", 2)
	}
	cfg := core.ChildGuardConfig(env, cwd)
	full := false
	if core.TransportMode(&cfg, env) != "hc" {
		// The gate also reads the session layer: transport=hc set only in
		// session.conf refuses the job, so bind must accept it too.
		cfg = core.LoadConfig(env, cwd)
		full = true
	}
	if core.TransportMode(&cfg, env) != "hc" {
		platform.Die("bind: needs transport=hc; nothing to bind", 2)
	}
	terminal := args[0]
	if !transport.ValidTerminalName(terminal) {
		platform.Die("bind: "+strconv.Quote(terminal)+" is not a valid Core terminal name (1-32 characters of a-z 0-9 - _); nothing was changed", 2)
	}
	info, err := hcbackend.Inspect(env, terminal)
	if err != nil {
		platform.Die("bind: cannot read terminal "+terminal+": "+err.Error()+"; nothing was changed", 2)
	}
	if info.State != "live" {
		platform.Die(fmt.Sprintf("bind: terminal %s is not live (state %s); nothing was changed", terminal, strconv.Quote(info.State)), 2)
	}
	if info.App != "claude-code" {
		platform.Die(fmt.Sprintf("bind: terminal %s does not show a Claude Code session (status.app %s); nothing was changed", terminal, strconv.Quote(info.App)), 2)
	}
	if info.CreatedMS <= 0 {
		platform.Die("bind: terminal "+terminal+" reports no creation time; nothing was changed", 2)
	}
	// Record under the state root the gate reads: the same layers, session
	// included, so a state_dir set in session.conf finds this binding. The
	// full layered load reads the inherited terminal again (one hc get),
	// so load it only when the configuration already held is not the full
	// one and a session layer actually resolves for the inherited
	// terminal: with no session.conf under the pre-session root the
	// already-loaded configuration names the same root the gate reads,
	// and a refusal at the write below makes no hc call at all beyond the
	// inspection above.
	root := core.SessionStateRootPath(env, cwd)
	if full {
		root = core.StateRootPath(&cfg, env, cwd)
	} else if bindSessionLayerExists(root, env) {
		cfg = core.LoadConfig(env, cwd)
		root = core.StateRootPath(&cfg, env, cwd)
	}
	if err := core.WriteBind(root, core.BindRecord{SessionID: session, Terminal: terminal, TerminalCreatedMS: info.CreatedMS}); err != nil {
		platform.Die("bind: cannot record the binding: "+err.Error(), 2)
	}
	_, _ = io.WriteString(platform.Stdout, fmt.Sprintf("{\"bound\":%q,\"session_id\":%q}\n", terminal, session))
	return 0
}

// bindSessionLayerExists reports whether a session.conf exists under the
// pre-session state root (SessionStateRootPath, the root SessionConfPath
// joins a workspace to), probing the filesystem only. Resolving the
// inherited terminal's workspace through hc would itself cost the hc get
// this probe exists to avoid on the no-session path, so any
// <workspace>/session.conf under the root counts as resolving: a false
// positive merely loads the full configuration, while a session file
// present for the inherited terminal is always seen.
func bindSessionLayerExists(root string, env platform.Env) bool {
	candidates := []string{}
	if terminal := env.Get("HC_TERMINAL_ID"); terminal != "" {
		candidates = append(candidates, "s-"+terminal, "hc-"+terminal)
	}
	for _, candidate := range candidates {
		if _, err := os.Lstat(filepath.Join(root, candidate, "session.conf")); err == nil {
			return true
		}
	}
	entries, err := os.ReadDir(root)
	if err != nil {
		return false
	}
	for _, entry := range entries {
		if _, err := os.Lstat(filepath.Join(root, entry.Name(), "session.conf")); err == nil {
			return true
		}
	}
	return false
}
