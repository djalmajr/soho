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
//
// The 1st-review fixes: the push goes to the terminal address recorded in
// the roster row (rosterAddress), never to the agent name — an agent with no
// row or no address is never pushed (the capacity continue in wait.go uses
// the same helper and the same rule); the read-counter → send →
// write-counter sequence runs under the per-agent exclusive lock
// <state>/wait/<agent>.nudges.lock, so two waits (the foreground one and the
// --wake observer) cannot both read the same count and push — a held lock
// skips the round and keeps watching; and an invalid nudge_max or
// nudge_idle_seconds value — from the config file or from its SOHO_NUDGE_*
// environment variable — warns once per wait run and the default stands.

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
// idle_alert_minutes: a value config set would refuse (core.ConfigValueOk:
// "+0", "01", a negative or non-numeric value) falls back to the default.
// 0 is valid and disables the push (decision 9). The 1st-review fix: the
// fallback warns once per wait run (decision 3 of the fix brief) instead of
// passing silently.
func nudgeMax(ctx *core.Config, env platform.Env) int64 {
	raw := core.Cfg(ctx, "nudge_max", "2", env)
	n, err := strconv.ParseInt(raw, 10, 64)
	if !core.ConfigValueOk("nudge_max", raw, env, "") || err != nil || n < 0 {
		warnNudgeConfig("nudge_max", raw, nudgeMaxDefault)
		return nudgeMaxDefault
	}
	return n
}

// nudgeIdleSeconds resolves nudge_idle_seconds like nudgeMax; the threshold
// must be positive, so 0 and every invalid value take the default — with the
// once-per-run configuration warning.
func nudgeIdleSeconds(ctx *core.Config, env platform.Env) int64 {
	raw := core.Cfg(ctx, "nudge_idle_seconds", "90", env)
	n, err := strconv.ParseInt(raw, 10, 64)
	if !core.ConfigValueOk("nudge_idle_seconds", raw, env, "") || err != nil || n <= 0 {
		warnNudgeConfig("nudge_idle_seconds", raw, nudgeIdleSecondsDefault)
		return nudgeIdleSecondsDefault
	}
	return n
}

// nudgeConfigWarned records the invalid configuration values this process
// already warned about: every `soho wait` is one process, so one wait run
// warns once per key and value however many settled rounds it runs, and the
// next run warns again (the decision is "per wait run", not WarnOnce's
// once-per-state-dir).
var nudgeConfigWarned = map[string]bool{}

// warnNudgeConfig is the fix brief's decision-3 warning: an invalid
// nudge_max or nudge_idle_seconds value — reached through the config file or
// through SOHO_NUDGE_MAX / SOHO_NUDGE_IDLE_SECONDS, which core.Cfg reads
// first — goes to the friction log and stderr through core.Warn (sendWarning
// is the wait wrapper of it), once per wait run, and the default stands. The
// message follows the SOH-585 slice-size pattern.
func warnNudgeConfig(key, raw string, def int64) {
	id := key + "\x00" + raw
	if nudgeConfigWarned[id] {
		return
	}
	nudgeConfigWarned[id] = true
	sendWarning(fmt.Sprintf("invalid value '%s' for %s; using the default %d", raw, key, def))
}

// rosterAddress is the roster identity rule of the 1st-review fix (F1): the
// push target is the terminal address recorded in the agent's roster row —
// the pane column of the line core.RosterLine returns — never the agent
// name, so a name selector resolved to another terminal can never receive
// the push or the report path. It returns "" for an agent with no roster row
// or a row with no address column: no address, no push.
func rosterAddress(sd, agent string) string {
	return field(strings.Split(core.RosterLine(sd, agent), "\t"), 1)
}

// rosterAddressSend is the capacity retry's send under the same F1 rule: the
// continue goes to the roster row's terminal address, never to the agent
// name. With no address there is no terminal to address: the continue is a
// send failure, and the caller's failure path acts as exhausted — the
// outcome the failed name-based send produced. The wait call site stays one
// line so the retry's line numbers stand.
func rosterAddressSend(svc transport.Services, sd, agent, prompt string) transport.Reply[string] {
	address := rosterAddress(sd, agent)
	if address == "" {
		return transport.Reply[string]{Err: &transport.Failure{Kind: transport.FailureCommand, Message: "the roster row records no terminal address"}}
	}
	return svc.Runtime.Send(context.Background(), transport.Target{ID: address}, transport.Send{Text: prompt}, transport.Call{})
}

// nudgeMessage is the fixed push text (SOH-588 decision 3): it names the
// report path and nothing else — it never invents task content.
func nudgeMessage(report string) string {
	return "Your brief is not finished: no report at " + report + ". Continue from your checklist; when everything is done, write the report and reply with its path."
}

// stalledErrorNote reads the screen for the warning of a spent budget, so the
// operator sees why the pushes did not move the worker.
func stalledErrorNote(sd, agent string, svc transport.Services) string {
	screen, _ := readScreen(svc, agent, "recent-unwrapped", intPtr(sessionScreenLines))
	return lastErrorNote(screen, rosterKind(sd, agent))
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
//     0 otherwise;
//   - dead: after at least one accepted push the recent screen shows the same
//     error before and after it, and the error is not a passing one
//     (SOH-976): nothing more is sent. It does not
//     wait for the stillness window. A screen that holds a provider refusal
//     marker keeps the path above, so the refusal result stands. nil
//     otherwise.
//
// An agent outside the session roster — or with a roster row that records no
// terminal address (the fix brief's F1) — is never pushed (decision 8); a
// working worker never reaches the settled case (the probe settles only a
// terminal that is not working and the settled case re-validates the
// settlement), and an agent with an active collaboration is diverted before
// the probe, so neither can be pushed from here.
//
// The counter read, the session and stop decisions, the send and the counter
// write run under the per-agent exclusive lock
// <state>/wait/<agent>.nudges.lock (the fix brief's F2): two waits sharing
// the budget cannot both read the same count and push. A held lock (or a
// lock that cannot be taken) skips the round — the agent keeps being watched
// and the next round re-reads the counter the holder
// persisted.
func nudgeAtSettlement(sd, agent, report, task string, ctx *core.Config, env platform.Env, svc transport.Services, deadline time.Time) (push bool, stalled int, hold bool, dead *sessionUnusable) {
	// Both keys are resolved before any early return, so an invalid
	// nudge_idle_seconds warns even when nudge_max=0 turns the push off
	// (2nd review, F1).
	max := nudgeMax(ctx, env)
	idle := nudgeIdleSeconds(ctx, env)
	if max <= 0 {
		return false, 0, false, nil
	}
	address := rosterAddress(sd, agent)
	if address == "" {
		return false, 0, false, nil
	}
	if !nudgeTaskActive(sd, agent) {
		return false, 0, false, nil
	}
	if report == "" || reportNonEmpty(sd, agent, report) {
		return false, 0, false, nil
	}
	unlock, err := core.TryLockPath(filepath.Join(sd, "wait", agent+".nudges.lock"))
	if err != nil {
		// The lock is held by another wait mid-push, or cannot be taken:
		// no push this round, the agent keeps being watched.
		return false, 0, true, nil
	}
	defer unlock()
	count, refused, lastSend := nudgeState(sd, agent, task)
	due := nudgeStalled(sd, agent, report, idle, lastSend)
	screen := ""
	if count > 0 || (due && int64(count) < max) {
		screen, _ = readScreen(svc, agent, "recent-unwrapped", intPtr(sessionScreenLines))
	}
	// The composer and the blank rows above it are no content: without them a
	// refusal on a tall screen stays inside the lines the marker is read from.
	content := strings.TrimRight(composerless(screen, rosterKind(sd, agent)), " \t\r\n")
	if count > 0 && ProviderRefusalMarker(content) == "" {
		if shown, ok := repeatedSessionError(content, nudgeMessage(report)); ok {
			// A report published while the screen was read wins: the next
			// poll settles it.
			if reportNonEmpty(sd, agent, report) {
				return false, 0, true, nil
			}
			return false, 0, false, &sessionUnusable{cause: sessionUnusableCause + shown, nudges: count, next: "soho reopen " + agent + " --redispatch"}
		}
	}
	if due {
		if int64(count) >= max {
			return false, count, false, nil
		}
		// SOH-616: the send is bounded by the wait's remaining time: when
		// the deadline passes during a slow send, the context expires, the
		// send reads as refused (no budget consumed), and the wait loop's
		// own deadline check returns its normal timeout result.
		sendCtx, cancel := context.WithTimeout(context.Background(), deadline.Sub(platform.Now()))
		sent := nudgeSend(svc, address, report, sendCtx)
		cancel()
		if sent {
			count++
			nudgeWrite(sd, agent, task, count, refused, platform.Now().Unix())
			warning := fmt.Sprintf("nudged %s (%d/%d): no report at %s", agent, count, max, report)
			sendWarning(warning + lastErrorNote(screen, rosterKind(sd, agent)))
			return true, 0, false, nil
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
		return true, 0, false, nil
	}
	// Not stalled yet. While the budget lasts and the idle clock is known,
	// the agent keeps being watched until the push is due: settled_grace
	// (45 s by default) settles a worker well before nudge_idle_seconds (90
	// s), and emitting today's line at the settlement would end the wait
	// before the first push could ever go out (review of the simplified
	// slice, F1). With an accepted send on record the same holds through the
	// amendment's spacing. With an unknown clock (no readable `since` marker
	// and no send) today's path stands, so a wait never holds forever.
	return false, 0, lastSend > 0 || (int64(count) < max && nudgeClockKnown(sd, agent)), nil
}

// sessionUnusable is the outcome of a session that answered the nudge with
// the same error: the cause the wait reports, the accepted push count and the
// command that opens a fresh worker.
type sessionUnusable struct {
	cause  string
	nudges int
	next   string
}

// nudgeClockKnown reports whether the probe's `since` marker is readable, so
// the decision-2 idle clock can come due.
func nudgeClockKnown(sd, agent string) bool {
	raw, ok := readWaitFile(sd, agent, "since")
	if !ok {
		return false
	}
	since, err := strconv.ParseFloat(strings.TrimSpace(raw), 64)
	return err == nil && since > 0
}

// nudgeSend sends the fixed message through the transport's neutral Send —
// the same call the capacity retry uses, carrying the transport's idle guard
// (`hc send --if idle` on hc, `agent prompt` on herdr). The target is the
// roster row's terminal address (rosterAddress), never the agent name: both
// transports accept the address (hc: the terminal id; herdr: `agent prompt`
// resolves a pane id and refuses an agent that no longer controls it). Only
// an accepted send returns true (decision 4): every failure consumes no
// budget.
func nudgeSend(svc transport.Services, address, report string, sendCtx context.Context) bool {
	sent := svc.Runtime.Send(sendCtx, transport.Target{ID: address}, transport.Send{Text: nudgeMessage(report)}, transport.Call{})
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
	if report == "" || reportNonEmpty(sd, agent, report) {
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
