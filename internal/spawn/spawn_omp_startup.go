package spawn

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/startup"
	"github.com/djalmajr/soho/internal/transport"
)

type ompStartupAgent struct {
	Name     string          `json:"name"`
	Pane     string          `json:"pane_id"`
	Kind     string          `json:"agent"`
	Terminal string          `json:"terminal_id"`
	State    string          `json:"agent_status"`
	Sequence json.Number     `json:"state_change_seq"`
	Session  ompAgentSession `json:"agent_session"`
}

type ompAgentSession struct {
	Kind   string `json:"kind"`
	Source string `json:"source"`
	Value  string `json:"value"`
}

func decodeOMPStartupAgent(raw string) ompStartupAgent {
	var reply struct {
		Result struct {
			Agent ompStartupAgent `json:"agent"`
		} `json:"result"`
	}
	if json.Unmarshal([]byte(raw), &reply) != nil {
		return ompStartupAgent{}
	}
	return reply.Result.Agent
}

func (agent ompStartupAgent) matches(name, pane string) bool {
	return name != "" && pane != "" && agent.Name == name && agent.Pane == pane && agent.Kind == "omp" && agent.Terminal != ""
}

func readOMPAgent(ctx context.Context, legacy transport.LegacyTransport, pane string, call transport.Call) (ompStartupAgent, bool) {
	reply := legacy.AgentGetRaw(ctx, transport.Target{ID: pane}, call)
	if reply.Err != nil || !reply.Valid {
		return ompStartupAgent{}, false
	}
	return decodeOMPStartupAgent(reply.Value), true
}

// observeOMPStart brackets a current, pane-addressed agent viewport with
// liveness checks under the same deadline. The start receipt pins the
// terminal even if its native session has not been reported yet.
func observeOMPStart(o spawnOptions, svc transport.Services, deadline time.Time) (string, string, bool) {
	ctx, cancel := context.WithDeadline(context.Background(), deadline)
	defer cancel()
	unverified := func(reason string) {
		core.DieFriction(fmt.Sprintf("spawn: could not verify OMP startup for '%s' in pane %s (%s); nothing was registered; the pane stays open for inspection", o.name, o.pane, reason), 4, "", "")
	}
	if o.ompLaunch == nil || !o.ompLaunch.matches(o.name, o.pane) {
		unverified("the start did not prove the terminal identity")
	}
	launch := *o.ompLaunch
	target := transport.Target{ID: o.pane}
	waitingForAnimation := false
	expired := func() {
		if waitingForAnimation {
			unverified("the startup animation did not resolve before the startup window expired")
		}
		unverified("the startup window expired")
	}
	call := func() transport.Call {
		left := time.Until(deadline)
		if left <= 0 {
			expired()
		}
		return transport.Call{Timeout: left}
	}
	readAgent := func() ompStartupAgent {
		agent, ok := readOMPAgent(ctx, svc.Legacy, target.ID, call())
		if !ok {
			// A read that failed because this context's deadline passed is
			// the startup window expiring, not an unobservable agent. The
			// legacy runner rounds its timeout up (herdr.runWithTimeout), so
			// its own timeout never ends a read before the deadline; a
			// transport that still did would not be caught by this check.
			if ctx.Err() != nil {
				expired()
			}
			unverified("the launched agent could not be observed")
		}
		if !time.Now().Before(deadline) {
			expired()
		}
		return agent
	}
	before := readAgent()
	if !before.matches(o.name, o.pane) || before.Terminal != launch.Terminal || (launch.Session.Value != "" && before.Session != launch.Session) || before.Session.Value == "" {
		unverified("the launched terminal and OMP session could not be confirmed")
	}
	switch before.State {
	case "idle", "done", "working", "blocked":
	default:
		unverified("the launched agent was not live")
	}
	checkAgent := func() {
		if readAgent() != before {
			unverified("the agent identity or state changed while observing the pane")
		}
	}
	for {
		screen := svc.Runtime.Read(ctx, target, transport.Read{Source: startup.SourceVisible}, call())
		if screen.Err != nil || !screen.Valid || (!waitingForAnimation && strings.TrimSpace(screen.Value) == "") {
			if ctx.Err() != nil {
				expired()
			}
			unverified("the visible screen could not be verified")
		}
		if !time.Now().Before(deadline) {
			expired()
		}
		checkAgent()
		if waitingForAnimation && (startup.OMPSetupWizard(screen.Value) || startup.OMPStartupComposer(screen.Value)) ||
			!waitingForAnimation && !startup.OMPStartupAnimation(screen.Value) {
			*o.ompLaunch = before
			return before.State, screen.Value, false
		}
		waitingForAnimation = true

		timer := time.NewTimer(500 * time.Millisecond)
		select {
		case <-timer.C:
		case <-ctx.Done():
		}
		timer.Stop()
		// Recheck after the pause too, before reading the pane again.
		checkAgent()
	}
}
