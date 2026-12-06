package doctor

import (
	"context"
	"fmt"
	"strings"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/kinds"
	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/sessionmeta"
	textutil "github.com/djalmajr/soho/internal/text"
	"github.com/djalmajr/soho/internal/transport"
)

// doctorHandoffOrchestrators warns when one hc session can be orchestrated
// from two terminals (SOH-504 slice 2). Case (a): the session's private
// record names another terminal while this terminal is a live non-worker of
// the session — an incomplete handoff or a second terminal in the session.
// Case (b): the record names this caller while another live non-worker
// terminal resolves the same session — the post-handoff pair with the old
// terminal still open. Detection is the one Core listing of the doctor run
// (Scope.All), each terminal's session resolution and the session roster;
// the check only reads: it never labels, closes or rewrites a terminal and
// never changes the doctor's exit. A failed listing prints one unverified
// line and no warning. A finished terminal, a wake child, an orchestrator
// child that is not an assistant, a roster worker and a terminal whose cwd
// resolves to another project (a forged session label included) never count
// as a second orchestrator. The transport=herdr doctor runs none of it.
func doctorHandoffOrchestrators(ctx *core.Config, svc transport.Services, env platform.Env, cwd string, s *Say) {
	if core.TransportMode(ctx, env) != "hc" {
		return
	}
	caller := svc.Runtime.Caller()
	if !caller.Inside || caller.PaneID == "" {
		return
	}
	session := caller.WorkspaceID
	if session == "" || !sessionmeta.ValidSessionID(session) {
		return
	}
	root, err := StrictProjectRoot(env, cwd)
	if err != nil {
		return
	}
	stateBase := core.StateRootPathForProject(ctx, env, root)
	record, present, err := (sessionmeta.Store{StateBase: stateBase, SessionID: session}).Read()
	if err != nil || !present {
		return
	}
	rep := svc.Runtime.List(context.Background(), transport.Scope{All: true}, transport.Call{})
	if rep.Err != nil || !rep.Valid {
		cause := "the listing is invalid"
		if rep.Err != nil {
			cause = rep.Err.Error()
		}
		fmt.Fprintf(s.Out, "note   handoff: unverified: the terminal listing failed (%s); the two-orchestrator check ran nothing\n", cause)
		return
	}
	if record.Terminal != caller.PaneID {
		// (a) The record names another terminal. This terminal is the second
		// one only when it is live (it runs the doctor) and outside the
		// worker roster; a record naming no terminal is defensive only — a
		// corrupt record fails the Read above.
		if record.Terminal == "" {
			return
		}
		inRoster, err := rosterWorker(stateBase, session, caller.PaneID)
		if err != nil {
			return
		}
		if !inRoster {
			recorded := textutil.SanitizeCause(record.Terminal)
			s.Warning(fmt.Sprintf("orchestrator record of session %s names %s; this terminal is %s: an incomplete handoff or a second terminal in the session; run 'soho handoff %s' from %s, or close %s",
				session, recorded, caller.PaneID, caller.PaneID, recorded, caller.PaneID))
		}
		return
	}
	// (b) The record names the caller: the first other live non-worker
	// terminal of the session is the second orchestration candidate.
	for _, term := range rep.Value {
		if !handoffSecondOrchestrator(term, env, record.Terminal, caller.PaneID, session, root, stateBase) {
			continue
		}
		other := textutil.SanitizeCause(term.PaneID)
		s.Warning(fmt.Sprintf("session %s has two live non-worker terminals (%s, %s); only one orchestrates: close %s, or run 'soho handoff %s' to move the session there",
			session, caller.PaneID, other, other, other))
		return
	}
}

// handoffSecondOrchestrator reports whether one listed terminal is the
// second orchestration candidate of the session: it resolves the session,
// is live, is not the caller, is not a wake child, is not an orchestrator
// child that is not an assistant, is not a roster worker, and its cwd
// resolves to the same project root — a forged session label on another
// project's terminal, a terminal that reports no cwd and a terminal whose
// root cannot be resolved all fail this filter instead of warning.
func handoffSecondOrchestrator(term transport.Terminal, env platform.Env, orchestrator, caller, session, root, stateBase string) bool {
	address := term.PaneID
	if address == "" || address == caller {
		return false
	}
	if term.WorkspaceID != session {
		return false
	}
	if term.NativeState != "live" {
		return false
	}
	if strings.HasPrefix(term.Name, "wake-") {
		return false
	}
	if term.ParentKnown && term.Parent == orchestrator && kinds.KindFromProgramHints(term.ProgramHints) == "" {
		return false
	}
	if inRoster, err := rosterWorker(stateBase, session, address); err == nil && inRoster {
		return false
	}
	if term.Cwd == "" {
		return false
	}
	termRoot, err := StrictProjectRoot(env, term.Cwd)
	return err == nil && termRoot == root
}
