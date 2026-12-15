package hcbackend

// SOH-224: the native caller check. It mirrors the legacy caller-pane
// contract (internal/herdr/caller_check.go) on the hc transport: the
// declared terminal is read through `hc get` for its recorded PID and
// creation timestamp, and the calling process is approved only when its
// ancestor chain reaches that PID and the process behind the PID started
// when the terminal was created (a reused PID carries a different start).
// When the chain reaches the PID of a different live terminal of the same
// Core, the result is the shared-executor mismatch naming both terminals
// (ShownIn), which core.CallerGate refuses with exit 2 in the shared-
// refusal shape. When ancestry or a
// start time cannot be read, the result is unknown — commands proceed, as
// they did while CheckCaller was unsupported — and one notice says the
// check could not run. Only parent PIDs and start times are read: never a
// command line or an environment of another process.

import (
	"context"
	"fmt"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/djalmajr/soho/internal/herdr"
	"github.com/djalmajr/soho/internal/jsonjs"
	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/transport"
)

// callerStartSkewMS is how far before the terminal's created_ms a
// legitimate terminal process may appear to have started (clock and
// recording skew between Core and the kernel); callerStartWindowMS is how
// long after creation the terminal's own process may start: Core creates
// the terminal and launches its process in one operation, so a process
// that started outside this window is not that terminal's process.
const (
	callerStartSkewMS   = 5_000
	callerStartWindowMS = 60_000
)

// CallerReasonOtherTerminal is the Reason of the native mismatch whose
// ancestor chain reaches a different live terminal of the same Core
// (ShownIn names it). core.CallerGate matches this literal; the legacy
// shared-Codex reason stays reserved for the legacy backend.
const CallerReasonOtherTerminal = "native caller in another terminal"

func callerStartMatches(startMS, createdMS int64) bool {
	return startMS >= createdMS-callerStartSkewMS && startMS <= createdMS+callerStartWindowMS
}

// callerState is the per-backend caller-check memo and test seams
// (SOH-224): nil seams mean the platform readers.
type callerState struct {
	pidFn       func() int
	ancestorsFn func(pid int) ([]int, error)
	startMSFn   func(pid int) (int64, bool)
	mu          sync.Mutex
	done        bool
	value       transport.CallerCheck
	notified    bool
}

// checkCallerNative verifies that this process runs in the terminal
// HC_TERMINAL_ID claims, with the legacy contract above. The result is
// memoized per backend instance (one check per command, like the legacy
// per-command memo), so the could-not-run notice is said once.
func (b *backend) checkCallerNative(ctx context.Context, call transport.Call) transport.Reply[transport.CallerCheck] {
	b.caller.mu.Lock()
	if b.caller.done {
		value := b.caller.value
		b.caller.mu.Unlock()
		return transport.Reply[transport.CallerCheck]{Value: value, Valid: true}
	}
	b.caller.mu.Unlock()
	value := b.checkCaller(ctx, call)
	b.caller.mu.Lock()
	if !b.caller.done {
		b.caller.value, b.caller.done = value, true
		value = b.caller.value
	}
	b.caller.mu.Unlock()
	return transport.Reply[transport.CallerCheck]{Value: value, Valid: true}
}

func (b *backend) checkCaller(ctx context.Context, call transport.Call) transport.CallerCheck {
	declared := b.env.Get("HC_TERMINAL_ID")
	if declared == "" {
		return transport.CallerCheck{State: string(herdr.CallerUnknown), Reason: "HC_TERMINAL_ID is unset"}
	}
	unknown := func(reason string) transport.CallerCheck {
		return transport.CallerCheck{State: string(herdr.CallerUnknown), Pane: declared, Reason: reason}
	}
	out, err := b.run(ctx, call, "get", declared)
	if err != nil {
		return unknown("caller terminal unavailable")
	}
	obj, ok := terminalObject(out)
	if !ok || addressOf(obj) == "" || stateOf(obj) == "finished" {
		return unknown("caller terminal unavailable")
	}
	pid64 := nativePIDOf(out)
	createdMS := createdMSOf(out)
	if pid64 <= 0 || pid64 > int64(^uint(0)>>1) || createdMS <= 0 {
		return unknown("caller terminal identity unavailable")
	}
	pid := int(pid64)

	self := os.Getpid()
	if b.caller.pidFn != nil {
		self = b.caller.pidFn()
	}
	ancestors := b.caller.ancestorsFn
	if ancestors == nil {
		ancestors = func(pid int) ([]int, error) { return platform.ProcessAncestors(pid, b.env) }
	}
	chain, err := ancestors(self)
	if err != nil || len(chain) == 0 {
		return b.callerUnknownNotified(declared, "process ancestry is unreadable")
	}
	inChain := make(map[int]bool, len(chain))
	for _, ancestor := range chain {
		if inChain[ancestor] {
			return b.callerUnknownNotified(declared, "process ancestry is unreadable")
		}
		inChain[ancestor] = true
	}

	// Another live terminal of this Core in the chain makes the claimed
	// identity ambiguous, exactly the legacy shared-executor case: refuse
	// naming both terminals, ahead of a declared-terminal match.
	for _, other := range b.callerOtherTerminals(ctx, call, declared) {
		if !inChain[other.pid] {
			continue
		}
		if startMS, ok := b.callerStartOf(other.pid); ok && callerStartMatches(startMS, other.createdMS) {
			return transport.CallerCheck{
				State:    string(herdr.CallerMismatch),
				Pane:     declared,
				ShellPID: pid,
				Reason:   CallerReasonOtherTerminal,
				ShownIn:  other.address,
			}
		}
	}

	if !inChain[pid] {
		return transport.CallerCheck{
			State:    string(herdr.CallerMismatch),
			Pane:     declared,
			ShellPID: pid,
			Reason:   "tree does not reach the caller terminal's process",
		}
	}
	startMS, ok := b.callerStartOf(pid)
	if !ok {
		return b.callerUnknownNotified(declared, "the caller terminal process start time is unreadable")
	}
	if !callerStartMatches(startMS, createdMS) {
		return transport.CallerCheck{
			State:    string(herdr.CallerMismatch),
			Pane:     declared,
			ShellPID: pid,
			Reason:   "tree reaches the caller terminal's pid with a different start time",
		}
	}
	return transport.CallerCheck{
		State:    string(herdr.CallerVerified),
		Pane:     declared,
		ShellPID: pid,
		Reason:   "tree reaches the caller terminal's process",
	}
}

// callerUnknownNotified is the E4 outcome: today's behavior (unknown, the
// command proceeds) plus one notice that the check could not run.
func (b *backend) callerUnknownNotified(declared, reason string) transport.CallerCheck {
	b.caller.mu.Lock()
	notify := !b.caller.notified
	b.caller.notified = true
	b.caller.mu.Unlock()
	if notify {
		fmt.Fprintf(platform.Stderr, "soho: warning: the native caller check could not run (%s); continuing without it\n", reason)
	}
	return transport.CallerCheck{State: string(herdr.CallerUnknown), Pane: declared, Reason: reason}
}

type callerOtherTerminal struct {
	address   string
	pid       int
	createdMS int64
}

// callerOtherTerminals lists the live local terminals of this Core other
// than the declared one, best effort: a failed listing names no other
// terminal, and the declared-terminal outcome below still decides.
func (b *backend) callerOtherTerminals(ctx context.Context, call transport.Call, declared string) []callerOtherTerminal {
	out, err := b.run(ctx, call, "ls")
	if err != nil {
		return nil
	}
	v, err := jsonjs.Parse([]byte(out))
	if err != nil {
		return nil
	}
	obj, ok := v.(*jsonjs.Object)
	if !ok {
		return nil
	}
	rawList, ok := obj.Get("terminals")
	if !ok {
		return nil
	}
	list, ok := rawList.([]any)
	if !ok {
		return nil
	}
	records := listRecords(out)
	var others []callerOtherTerminal
	for i, item := range list {
		rec, ok := item.(*jsonjs.Object)
		if !ok {
			continue
		}
		address := addressOf(rec)
		if address == "" || address == declared || strings.Contains(address, "/") || stateOf(rec) == "finished" {
			continue
		}
		if i >= len(records) {
			continue
		}
		pid64 := nativePIDOf(string(records[i]))
		createdMS := createdMSOf(string(records[i]))
		if pid64 <= 0 || createdMS <= 0 {
			continue
		}
		others = append(others, callerOtherTerminal{address: address, pid: int(pid64), createdMS: createdMS})
	}
	return others
}

func (b *backend) callerStartOf(pid int) (int64, bool) {
	if b.caller.startMSFn != nil {
		return b.caller.startMSFn(pid)
	}
	identity, _, live := platform.ProcStartIdentity(pid, b.env)
	if live != platform.ProcRunning || identity == "" {
		return 0, false
	}
	return startMSFromIdentity(identity)
}

// startMSFromIdentity converts one platform.ProcStartIdentity string to
// epoch milliseconds: macOS "darwin:sec.usec", Windows
// "windows:<FILETIME ticks>", Linux "linux:<boot-id>:<ticks since boot>"
// (btime from /proc/stat, USER_HZ 100), other unix "ps:<lstart>". An
// identity in none of these shapes stays unreadable, never guessed.
func startMSFromIdentity(identity string) (int64, bool) {
	if rest, ok := strings.CutPrefix(identity, "darwin:"); ok {
		secText, usecText, found := strings.Cut(rest, ".")
		if !found {
			return 0, false
		}
		sec, err1 := strconv.ParseInt(secText, 10, 64)
		usec, err2 := strconv.ParseInt(usecText, 10, 64)
		if err1 != nil || err2 != nil || sec <= 0 {
			return 0, false
		}
		return sec*1000 + usec/1000, true
	}
	if rest, ok := strings.CutPrefix(identity, "windows:"); ok {
		ticks, err := strconv.ParseInt(rest, 10, 64)
		if err != nil {
			return 0, false
		}
		ms := ticks/10_000 - 11_644_473_600_000
		return ms, ms > 0
	}
	if rest, ok := strings.CutPrefix(identity, "linux:"); ok {
		_, ticksText, found := strings.Cut(rest, ":")
		// The boot id holds no colon; the ticks are the last field. Cut
		// from the right by re-splitting on the final colon.
		if idx := strings.LastIndex(rest, ":"); idx >= 0 {
			ticksText = rest[idx+1:]
			found = true
		}
		ticks, err := strconv.ParseInt(ticksText, 10, 64)
		if err != nil || !found {
			return 0, false
		}
		btime := linuxBootTimeMS()
		if btime <= 0 {
			return 0, false
		}
		return btime + ticks*10, true // USER_HZ is 100 user-space ticks per second.
	}
	if rest, ok := strings.CutPrefix(identity, "ps:"); ok {
		when, err := time.ParseInLocation("Mon Jan _2 15:04:05 2006", rest, time.Local)
		if err != nil {
			return 0, false
		}
		return when.UnixMilli(), true
	}
	return 0, false
}

func linuxBootTimeMS() int64 {
	data, err := os.ReadFile("/proc/stat")
	if err != nil {
		return 0
	}
	for _, line := range strings.Split(string(data), "\n") {
		if value, ok := strings.CutPrefix(line, "btime "); ok {
			if sec, err := strconv.ParseInt(strings.TrimSpace(value), 10, 64); err == nil {
				return sec * 1000
			}
		}
	}
	return 0
}
