package cli

import (
	"context"
	"fmt"
	"os"
	"path/filepath"

	"github.com/djalmajr/soho/internal/backend"
	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/hcbackend"
	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/sessionmeta"
	"github.com/djalmajr/soho/internal/transport"
)

// refuseOrchestratorChild runs before command dispatch and does not initialize state.
// The transport is resolved with core.LoadConfigFor — the loader spawn
// and init themselves use for their configuration in cli.go (defaults,
// user, project and session layers) — so a transport set only in the
// session layer counts (SOH-569). It previously used
// core.ChildGuardConfig, which stops at the project layer;
// ChildGuardConfig stays for its other callers.
func refuseOrchestratorChild(args []string, env platform.Env) {
	if len(args) == 0 || (args[0] != "spawn" && args[0] != "init") || (len(args) > 1 && (args[1] == "--help" || args[1] == "-h")) {
		return
	}
	child := env.Get("HC_TERMINAL_ID")
	if child == "" || env.Get("SOHO_AGENT") != "" || env.Get("SOHO_DIR") != "" || env.Get("SOHO_STATE_DIR") != "" || !sessionmeta.ValidSessionID("hc-"+child) {
		return
	}
	cwd, err := os.Getwd()
	if err != nil {
		return
	}
	cfg := core.LoadConfigFor(env, cwd, core.UserSelection{})
	if core.TransportMode(&cfg, env) != "hc" {
		return
	}
	if entry, ok := cfg.Entries["state_dir"]; ok && entry.Source != "defaults" && entry.Value != "" {
		return
	}
	root := core.StateRootPath(&cfg, env, cwd)
	ownSession, err := hcbackend.Session(env)
	if err != nil || !sessionmeta.ValidSessionID(ownSession) {
		return
	}
	if _, err := os.Lstat(filepath.Join(root, ownSession)); !os.IsNotExist(err) {
		return
	}
	parent, err := hcbackend.Parent(env)
	if err != nil || parent == "" || parent == child || !sessionmeta.ValidSessionID("hc-"+parent) {
		return
	}
	parentEnv := make(platform.Env, len(env))
	for k, v := range env {
		parentEnv[k] = v
	}
	parentEnv["HC_TERMINAL_ID"] = parent
	parentSession, err := hcbackend.Session(parentEnv)
	if err != nil || !sessionmeta.ValidSessionID(parentSession) {
		return
	}
	record, found, err := (sessionmeta.Store{StateBase: root, SessionID: parentSession}).Read()
	if err != nil || !found || record.Terminal != parent {
		return
	}
	platform.Die(fmt.Sprintf("%s: this terminal (%s) is a child of the orchestrator %s; run soho from the orchestrator's terminal (builds and tests can stay in children)", args[0], child, parent), 2)
}

// adoptDispatchParentSession is the dispatch counterpart of the guard
// above (SOH-545): a dispatch run in a Core child terminal that has no
// roster of its own (a delayed redispatch under `hc run --bg
// --outlive-parent`, say) uses the session of its live Core parent when
// that parent is the registered orchestrator of an existing session —
// the same state dir and locks the orchestrator's own dispatch would
// use — and says so once on stderr. The parent is proved through Core
// records (its own hc get, live, and the sessionmeta record naming it
// the session's terminal), never by name or cwd alone. A child whose
// parent is gone or is not that registered orchestrator refuses with
// exit 4 naming the parent, before anything is written. A terminal with
// a roster of its own, a worker identity, or no Core parent keeps the
// ordinary path unchanged, and so does every other command: adoption
// applies only to dispatch, while spawn and init keep refusing above.
func adoptDispatchParentSession(args []string, env platform.Env) platform.Env {
	if len(args) == 0 || args[0] != "dispatch" || (len(args) > 1 && (args[1] == "--help" || args[1] == "-h")) || core.Nowrite(env) {
		return env
	}
	child := env.Get("HC_TERMINAL_ID")
	if child == "" || env.Get("SOHO_AGENT") != "" || !sessionmeta.ValidSessionID("hc-"+child) {
		return env
	}
	cwd, err := os.Getwd()
	if err != nil {
		return env
	}
	cfg := core.LoadConfigFor(env, cwd, core.UserSelection{})
	if core.TransportMode(&cfg, env) != "hc" {
		return env
	}
	root := core.StateRootPath(&cfg, env, cwd)
	hasRoster := func(session string) bool {
		if !sessionmeta.ValidSessionID(session) {
			return false
		}
		_, err := os.Lstat(filepath.Join(root, session, "agents.tsv"))
		return err == nil
	}
	if hasRoster("hc-" + child) {
		return env
	}
	if ownSession, err := hcbackend.Session(env); err == nil && hasRoster(ownSession) {
		return env
	}
	parent, err := hcbackend.Parent(env)
	if err != nil || parent == "" || parent == child || !sessionmeta.ValidSessionID("hc-"+parent) {
		return env
	}
	refuse := func() platform.Env {
		platform.Die(fmt.Sprintf("dispatch: this terminal (%s) is a child of %s, which is not a live registered orchestrator of a soho session; run soho dispatch from the orchestrator's terminal", child, parent), 4)
		return env
	}
	parentEnv, parentSession, ok := liveParentSession(env, root, parent)
	if !ok {
		return refuse()
	}
	fmt.Fprintf(platform.Stderr, "soho: dispatch: this terminal (%s) is a child of the orchestrator %s; using the orchestrator's session %s\n", child, parent, parentSession)
	return parentEnv
}

// liveParentSession proves that parent is the live terminal of a registered
// orchestrator under root, through its own Core record and the sessionmeta
// record that names it, and returns its environment and its session.
func liveParentSession(env platform.Env, root, parent string) (platform.Env, string, bool) {
	parentEnv := env.Clone()
	parentEnv["HC_TERMINAL_ID"] = parent
	session, err := hcbackend.Session(parentEnv)
	if err != nil || !sessionmeta.ValidSessionID(session) {
		return nil, "", false
	}
	record, found, err := (sessionmeta.Store{StateBase: root, SessionID: session}).Read()
	if err != nil || !found || record.Terminal != parent {
		return nil, "", false
	}
	live := backend.New(parentEnv).Runtime.Get(context.Background(), transport.Target{ID: parent}, transport.Call{})
	if live.Err != nil || live.Value.State == "gone" || live.Value.NativeState == "finished" {
		return nil, "", false
	}
	return parentEnv, session, true
}
