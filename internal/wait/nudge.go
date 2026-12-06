package wait

// SOH-588: the bounded push of a worker that stopped without a report. When
// the wait loop is about to report settled-no-report, a worker an active task
// still owns gets one fixed message through the transport's neutral Send — at
// most nudge_max accepted sends per task, each one after nudge_idle_seconds
// of stillness — and only after the budget is spent does the wait report the
// settlement, with the stalled-after cause. The counter is a wait-file keyed
// by the task identity, so the foreground wait and the `wait --wake` observer
// share one budget and a new task starts at zero.
//
// Amendment 1 (spacing): the decision-2 clock is the later of the probe's
// `since` marker and the last accepted send, recorded in the same wait-file.
// Inside nudge_idle_seconds of an accepted send the worker does not count as
// stopped again: the agent keeps being watched and nothing is sent or
// emitted, so two accepted pushes never go out in consecutive rounds.

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/transport"
)

const (
	// nudgeMaxDefault is the nudge_max default: at most two accepted pushes
	// per task before the wait reports the settlement (SOH-588 decision 9).
	nudgeMaxDefault int64 = 2
	// nudgeIdleSecondsDefault is the nudge_idle_seconds default (SOH-588
	// decision 9).
	nudgeIdleSecondsDefault int64 = 90
)

// nudgeMax resolves nudge_max the way idleAlertMinutes resolves
// idle_alert_minutes: an invalid or negative value falls back to the default.
// 0 is valid and disables the push (decision 9).
func nudgeMax(ctx *core.Config, env platform.Env) int64 {
	n, err := strconv.ParseInt(core.Cfg(ctx, "nudge_max", "2", env), 10, 64)
	if err != nil || n < 0 {
		return nudgeMaxDefault
	}
	return n
}

// nudgeIdleSeconds resolves nudge_idle_seconds like nudgeMax; the threshold
// must be positive, so 0 and every invalid value take the default.
func nudgeIdleSeconds(ctx *core.Config, env platform.Env) int64 {
	n, err := strconv.ParseInt(core.Cfg(ctx, "nudge_idle_seconds", "90", env), 10, 64)
	if err != nil || n <= 0 {
		return nudgeIdleSecondsDefault
	}
	return n
}

// nudgeMessage is the fixed push text (SOH-588 decision 3): it names the
// report path and nothing else — it never invents task content.
func nudgeMessage(report string) string {
	return "Your brief is not finished: no report at " + report + ". Continue from your checklist; when everything is done, write the report and reply with its path."
}

// nudgeAtSettlement evaluates the push in the settled case, before the
// settled-no-report line goes out (decision 1). It returns:
//   - push: the worker stopped by the decision-2 criterion and the push
//     budget is not spent — the fixed message went out (or was refused and
//     will be retried): the agent goes back to being watched, nothing is
//     emitted this round, and the persisted counter carries the attempt;
//   - hold: the stop threshold is not met yet and an accepted send is on
//     record (the amendment's spacing): the agent keeps being watched,
//     nothing is sent and nothing is emitted, so two accepted pushes never
//     go out in consecutive rounds;
//   - stalled: the worker stopped again with the push budget spent: the
//     count of accepted pushes the line names in its stalled-after cause.
//     0 otherwise.
//
// An agent outside the session roster is never pushed (decision 8); a
// working worker never reaches the settled case (the probe settles only a
// terminal that is not working and the settled case re-validates the
// settlement), and an agent with an active collaboration is diverted before
// the probe, so neither can be pushed from here.
func nudgeAtSettlement(sd, agent, report, task string, ctx *core.Config, env platform.Env, svc transport.Services) (push bool, stalled int, hold bool) {
	max := nudgeMax(ctx, env)
	if max <= 0 {
		return false, 0, false
	}
	if core.RosterLine(sd, agent) == "" {
		return false, 0, false
	}
	if !nudgeTaskActive(sd, agent) {
		return false, 0, false
	}
	if report == "" || reportNonEmpty(report) {
		return false, 0, false
	}
	count, refused, lastSend := nudgeState(sd, agent, task)
	idle := nudgeIdleSeconds(ctx, env)
	if nudgeStalled(sd, agent, report, idle, lastSend) {
		if int64(count) >= max {
			return false, count, false
		}
		if nudgeSend(svc, agent, report) {
			count++
			nudgeWrite(sd, agent, task, count, refused, platform.Now().Unix())
			sendWarning(fmt.Sprintf("nudged %s (%d/%d): no report at %s", agent, count, max, report))
			return true, 0, false
		}
		// Decision 4: a refusal (the hc idle guard found the worker working,
		// a person's prompt, or any other failure) consumes no budget — the
		// agent stays watched, the push is retried on the next round, and
		// the warning is recorded once per task. A refusal is not an
		// accepted send: it does not start a stillness window.
		if !refused {
			sendWarning(fmt.Sprintf("nudge of '%s' was refused; the push will be retried on the next round", agent))
			nudgeWrite(sd, agent, task, count, true, lastSend)
		}
		return true, 0, false
	}
	// Not stalled. With an accepted send on record the agent keeps being
	// watched through the decision-2 window (the amendment's spacing) —
	// emitting today's line here would return before the budget is spent.
	// With none, today's path stands.
	return false, 0, lastSend > 0
}

// nudgeSend sends the fixed message through the transport's neutral Send —
// the same call the capacity retry uses, carrying the transport's idle guard
// (`hc send --if idle` on hc, `agent prompt` on herdr). Only an accepted
// send returns true (decision 4): every failure consumes no budget.
func nudgeSend(svc transport.Services, agent, report string) bool {
	sent := svc.Runtime.Send(context.Background(), transport.Target{ID: agent}, transport.Send{Text: nudgeMessage(report)}, transport.Call{})
	return sent.Err == nil
}

// nudgeStalled evaluates the decision-2 stop criterion: an active task
// (<state>/task-<agent> exists and is not marked done), a LastReport path
// with no published report, no <report>.part staging file touched within the
// threshold, and the decision-2 idle clock — the later of the probe's
// `since` marker and the last accepted send (amendment 1) — held still for
// nudge_idle_seconds or more. The settled tag itself — terminal not working,
// stable screen past settled_grace — is what brought the loop here, and the
// settled case's re-validation re-proved it before this call.
func nudgeStalled(sd, agent, report string, idleSeconds int64, lastSend int64) bool {
	if !nudgeTaskActive(sd, agent) {
		return false
	}
	if report == "" || reportNonEmpty(report) {
		return false
	}
	// A .part staging file touched within the threshold is the worker
	// writing its report: the push waits for it to finish or go stale.
	if info, err := os.Stat(report + ".part"); err == nil {
		if platform.Now().Sub(info.ModTime()) < time.Duration(idleSeconds)*time.Second {
			return false
		}
	}
	// The clock is the later of the two: the moment the visible screen last
	// moved (the `since` marker the probe maintains — a missing or unreadable
	// marker proves nothing, so it never stalls, the way the probe reads it)
	// and the unix second of the last accepted send.
	clock := lastSend
	sinceRaw, ok := readWaitFile(sd, agent, "since")
	since, err := strconv.ParseFloat(strings.TrimSpace(sinceRaw), 64)
	if ok && err == nil && int64(since) > clock {
		clock = int64(since)
	}
	if clock <= 0 {
		return false
	}
	return float64(platform.Now().Unix())-float64(clock) >= float64(idleSeconds)
}

// nudgeTaskActive reports whether <state>/task-<agent> exists and is not
// marked done: MarkTaskDone appends " ✓" when the task settles (internal/
// core/tasks.go), and a new dispatch rewrites the title.
func nudgeTaskActive(sd, agent string) bool {
	text, err := platform.ReadTextFile(filepath.Join(sd, "task-"+agent))
	if err != nil {
		return false
	}
	return !strings.HasSuffix(strings.TrimRight(text, "\n"), " ✓")
}

// nudgeState reads the persisted per-task record from
// <state>/wait/<agent>.nudges — the accepted count, the once-per-task refusal
// flag and the unix second of the last accepted send (amendment 1), keyed by
// the task identity idleTask derives (decision 5). A marker of another task
// — a new dispatch — or a malformed one is stale and drops: an old counter
// never gates the next task.
func nudgeState(sd, agent, task string) (count int, refused bool, lastSend int64) {
	raw, ok := readWaitFile(sd, agent, "nudges")
	if !ok {
		return 0, false, 0
	}
	parts := strings.SplitN(strings.TrimRight(raw, "\n"), "\t", 4)
	if len(parts) != 4 || parts[0] != task {
		removeWaitFile(sd, agent, "nudges")
		return 0, false, 0
	}
	count, err := strconv.Atoi(parts[1])
	if err != nil || count < 0 {
		removeWaitFile(sd, agent, "nudges")
		return 0, false, 0
	}
	send, err := strconv.ParseInt(parts[3], 10, 64)
	if err != nil || send < 0 {
		removeWaitFile(sd, agent, "nudges")
		return 0, false, 0
	}
	return count, parts[2] == "1", send
}

// nudgeCount reports the accepted nudge count of the report's task for the
// wait's done line and the metrics line. Read-only: a stale or malformed
// marker counts 0 and stays on disk for the settled case to drop.
func nudgeCount(sd, agent, report string) int {
	raw, ok := readWaitFile(sd, agent, "nudges")
	if !ok {
		return 0
	}
	parts := strings.SplitN(strings.TrimRight(raw, "\n"), "\t", 4)
	if len(parts) != 4 || parts[0] != idleTask(sd, agent, report) {
		return 0
	}
	count, err := strconv.Atoi(parts[1])
	if err != nil || count < 0 {
		return 0
	}
	return count
}

func nudgeWrite(sd, agent, task string, count int, refused bool, lastSend int64) {
	flag := "0"
	if refused {
		flag = "1"
	}
	writeWaitFile(sd, agent, "nudges", fmt.Sprintf("%s\t%d\t%s\t%d\n", task, count, flag, lastSend))
}
