package cli

// SOH-435: gc lists the caller's orphan worker terminals (the same scan
// doctor warns from, doctor.OrphanWorkerTerminals) and, with --yes, closes
// only a registered idle or done one through releaseOrphan — the close path
// soho release <name> --close uses, so the released-panes row and the
// per-kind exit state are cleaned the same way. Everything else is listed
// and left alone, with the reason. Native Core only: the scan is empty on
// the legacy transport, so gc keeps its previous behavior there.

import (
	"fmt"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/doctor"
	"github.com/djalmajr/soho/internal/herdr"
	"github.com/djalmajr/soho/internal/platform"
	textutil "github.com/djalmajr/soho/internal/text"
	"github.com/djalmajr/soho/internal/transport"
)

// gcWorkerReason is the reason a worker terminal is listed: why it is not
// in the roster, plus its cwd when that is gone.
func gcWorkerReason(worker doctor.OrphanWorkerTerminal) string {
	reason := "not in the roster or the released registry"
	if worker.Registered {
		reason = "released without --close"
	}
	if worker.CwdGone {
		reason += "; its cwd no longer exists"
	}
	return reason
}

// gcWorkerClosable reports whether gc --yes may close the terminal: only a
// registered one that reads idle or done.
func gcWorkerClosable(worker doctor.OrphanWorkerTerminal) bool {
	return worker.Registered && (worker.State == "idle" || worker.State == "done")
}

// gcWorkerKeptReason is the reason a terminal gc leaves alone stays: it is
// not registered, or it is not idle or done.
func gcWorkerKeptReason(worker doctor.OrphanWorkerTerminal) string {
	if !worker.Registered {
		return "gc closes only registered terminals"
	}
	return "not idle or done"
}

// gcPrintWorkerTerminals lists the orphan worker terminals, one line each
// with the address, the name and the reason. It prints nothing when the
// scan found none.
func gcPrintWorkerTerminals(workers []doctor.OrphanWorkerTerminal) {
	if len(workers) == 0 {
		return
	}
	_, _ = fmt.Fprintln(platform.Stdout, "orphan worker terminals:")
	for _, worker := range workers {
		_, _ = fmt.Fprintf(platform.Stdout, "orphan worker terminal %s %s (%s)\n",
			textutil.SanitizeCause(worker.PaneID), textutil.SanitizeCause(worker.Name), gcWorkerReason(worker))
	}
}

// gcCloseWorkerTerminals is gc --yes for worker terminals: a registered
// idle or done terminal is closed through releaseOrphan; every other
// terminal is listed as kept, with the reason. A terminal whose state
// changed between the scan and the close (its re-read no longer reads
// idle or done) is kept with its current state and gc goes on with the
// remaining terminals: releaseOrphan itself still refuses such a
// terminal fatally for `soho release`, so gc re-reads first (a
// non-dying check) and recovers any refusal the close path raises
// anyway. It returns how many terminals were closed.
func gcCloseWorkerTerminals(ctx *core.Config, workers []doctor.OrphanWorkerTerminal, env platform.Env, cwd string, svc transport.Services) int {
	closed := 0
	for _, worker := range workers {
		name := textutil.SanitizeCause(worker.Name)
		pane := textutil.SanitizeCause(worker.PaneID)
		if !gcWorkerClosable(worker) {
			_, _ = fmt.Fprintf(platform.Stdout, "kept orphan worker terminal %s %s (%s; %s)\n",
				pane, name, gcWorkerReason(worker), gcWorkerKeptReason(worker))
			continue
		}
		released, keptReason := gcReleaseOrphan(worker, ctx, env, cwd, svc)
		if released {
			closed++
			continue
		}
		_, _ = fmt.Fprintf(platform.Stdout, "kept orphan worker terminal %s %s (%s; %s)\n",
			pane, name, gcWorkerReason(worker), keptReason)
	}
	return closed
}

// gcReleaseOrphan closes one closable worker terminal through
// releaseOrphan without letting a refusal kill gc: it re-reads the
// terminal's state first and, when that read no longer says idle or
// done, keeps the terminal with its current state as the reason. A
// refusal raised by the close path itself (*platform.ExitError, the
// pattern releaseAutoRegrid recovers) is turned into the same kept
// outcome, naming the re-read state when it is no longer idle or done
// and gc's own fixed sentence otherwise: release's refusal text advises
// `--force`, which gc does not take. `soho release` keeps its refusal.
func gcReleaseOrphan(worker doctor.OrphanWorkerTerminal, ctx *core.Config, env platform.Env, cwd string, svc transport.Services) (bool, string) {
	state := readState(svc, worker.Name, transport.Call{Timeout: herdr.Timeout}).State
	if state != "idle" && state != "done" {
		return false, "now " + gcWorkerStateWord(state)
	}
	closed, refusal := func() (closed bool, refusal string) {
		defer func() {
			if value := recover(); value != nil {
				if exitErr, ok := value.(*platform.ExitError); ok {
					refusal = exitErr.Msg
					return
				}
				panic(value)
			}
		}()
		return releaseOrphan(worker.Name, false, ctx, env, cwd, svc), ""
	}()
	if refusal != "" {
		state = readState(svc, worker.Name, transport.Call{Timeout: herdr.Timeout}).State
		if state != "idle" && state != "done" {
			return false, "now " + gcWorkerStateWord(state)
		}
		return false, "close refused; the terminal stays (run soho release " + textutil.SanitizeCause(worker.Name) + " --close to retry)"
	}
	if !closed {
		return false, "no longer listed as a released orphan"
	}
	return true, ""
}

// gcWorkerStateWord renders a re-read state for a kept line; an
// unreported state reads as unknown, never as empty.
func gcWorkerStateWord(state string) string {
	if word := textutil.SanitizeCause(state); word != "" {
		return word
	}
	return "unknown"
}
