package spawn

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/pishutdown"
	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/transport"
)

// piReadyPollInterval is the floor between two readiness screen reads
// (SOH-779 decision 4): the proof never polls faster than every 500 ms.
const piReadyPollInterval = 500 * time.Millisecond

// piReadyFooterModel returns the model the pi footer names: the text before
// the bullet of the last bullet line of the screen — the footer line the
// thinking check reads (text.ThinkingFooterLevel scans the same line) — or
// "" when that line carries no model or no bullet line exists at all. A
// footer caught mid-draw still names its model, so it counts.
func piReadyFooterModel(screen string) string {
	lines := strings.Split(strings.ReplaceAll(screen, "\r\n", "\n"), "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		line := strings.TrimSpace(lines[i])
		if !strings.Contains(line, "•") {
			continue
		}
		bullet := strings.Index(line, "•")
		if bullet <= 0 {
			return ""
		}
		return strings.TrimSpace(line[:bullet])
	}
	return ""
}

// waitPiReadyFooter waits until read() answers a screen whose pi footer
// names a model, bounded by timeoutMS milliseconds (SOH-779 decision 1).
// The first read happens immediately; a further read only starts a whole
// piReadyPollInterval after the previous one and no later than the
// deadline, so the proof never polls faster than the interval and never
// reads after the deadline. now and sleep are parameters so the timing is
// exercised without a real pause (the readPiThinkingLevel convention). It
// returns the model, or "" when the deadline passed without the footer.
func waitPiReadyFooter(read func() string, timeoutMS int, now func() time.Time, sleep func(time.Duration)) string {
	deadline := now().Add(time.Duration(timeoutMS) * time.Millisecond)
	for {
		if model := piReadyFooterModel(read()); model != "" {
			return model
		}
		// The next poll must fit inside the deadline while keeping the
		// interval floor; when it cannot, the deadline owns the answer.
		if !now().Add(piReadyPollInterval).Before(deadline) {
			return ""
		}
		sleep(piReadyPollInterval)
	}
}

// proofPiReadyStartup runs the SOH-779 readiness proof for a fresh hc pi
// worker: hc readiness reports a terminal at rest, which does not prove the
// pi composer is up, so the spawn waits until the worker's own visible
// screen shows the pi footer with the model — the same footer read the
// thinking check uses — bounded by pi_ready_timeout_ms (0 turns the proof
// off). A footer already visible passes at once: the screen the start
// already read decides without a new read (the SOH-685 convention). The
// deadline passes without the footer: the worker this spawn just opened is
// closed through the same close family as the other startup refusals, its
// roster row and its jail read-only sidecar are retired and the spawn
// exits 7; no model call is made.
func proofPiReadyStartup(svc transport.Services, o *spawnOptions, sd string, ctx *core.Config, env platform.Env) {
	timeoutMS := core.PiReadyTimeoutMS(ctx, env)
	if timeoutMS <= 0 {
		return
	}
	if o.piStartScreenOK && piReadyFooterModel(o.piStartScreen) != "" {
		return
	}
	read := func() string {
		return svc.Runtime.Read(context.Background(), transport.Target{ID: o.pane}, transport.Read{Source: "visible"}, transport.Call{}).Value
	}
	row := ""
	for _, candidate := range core.RosterRows(sd) {
		fields := strings.Split(candidate, "\t")
		if fieldAt(fields, 0) == o.name && fieldAt(fields, 1) == o.pane {
			row = candidate
		}
	}
	if waitPiReadyFooter(read, timeoutMS, time.Now, time.Sleep) != "" {
		return
	}
	// Close the worker this spawn just opened. A failed close leaves the
	// terminal named for inspection; a confirmed close retires the managed
	// channel index so no record points at the dead terminal. Either way
	// the roster row and the jail read-only sidecar go — the same pair the
	// SOH-623c fail-closed path retires — and the spawn exits 7 with the
	// fixed message.
	closed := svc.Runtime.Close(context.Background(), transport.Target{ID: o.pane}, transport.Call{})
	if closed.Err != nil || !closed.Value {
		warnHcStartup(o, env, fmt.Sprintf("spawn: could not close hc terminal %s after the readiness proof refused the start; it may still hold the name '%s'", o.pane, o.name))
	} else {
		_ = pishutdown.DiscardLaunch(o.registryDir, o.pane)
	}
	removePiReadyRosterRow(sd, *o, strings.Split(row, "\t"), ctx, env)
	RemoveJailReadOnlySidecar(sd, o.name)
	core.DieFriction(fmt.Sprintf("spawn: pi worker '%s' showed no ready footer within %d ms; the model or provider may not be answering; check models.json and the provider", o.name, timeoutMS), 7, "", "")
}
