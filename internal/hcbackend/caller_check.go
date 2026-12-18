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
	"encoding/json"
	"fmt"
	"os"
	"sort"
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

// CallerReasonMissesDeclared and CallerReasonReusedPID are the two
// generic native mismatch reasons: the chain never reaches the declared
// terminal's pid, or it reaches that pid but the process behind it started
// outside the terminal's creation window (a reused pid). core renders
// both with HC_TERMINAL_ID text, never the legacy pane text (SOH-224 F1).
const (
	CallerReasonMissesDeclared = "tree does not reach the caller terminal's process"
	CallerReasonReusedPID      = "tree reaches the caller terminal's pid with a different start time"
)

// CallerReasonRestoredTerminal is the Reason of the SOH-795 acceptance:
// a Core restart restores a keep=true terminal with its old created_ms
// while the terminal's process is born now, so the creation window misses
// by construction. The caller is verified instead of refused when the
// terminal's process is a child of the running Core and started after it
// (callerRestoredTerminal); the reason names that proof.
const CallerReasonRestoredTerminal = "restored terminal: its process is a child of the running Core and started after it"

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
	// F2a: the declared value may be the terminal's name (as `soho bind`
	// records it), not its <type>N address. Compare by the record's
	// address from here on, so the declared terminal is never counted as
	// its own "other terminal" and results name the address.
	declared = addressOf(obj)
	pid64 := nativePIDOf(out)
	createdMS := createdMSOf(out)
	if pid64 <= 0 || pid64 > int64(^uint(0)>>1) || createdMS <= 0 {
		return unknown("caller terminal identity unavailable")
	}
	pid := int(pid64)

	// F2b: a Claude Code background job's identity is a soho binding
	// record, not its ancestry. enforceBackgroundJobIdentity
	// (internal/cli/bind.go) swaps HC_TERMINAL_ID only from a valid,
	// still-live binding, and refuses an unbound job under
	// caller_check=refuse before any gated command runs (warn/off already
	// continue with the binding gate's own notice). The bound terminal's
	// pid is therefore never in this daemon-spawned process's ancestry,
	// so an ancestry walk would refuse a validly bound job by
	// construction; the binding seam has already verified this identity.
	// The record read above still proves the terminal is live; only the
	// ancestry walk is skipped.
	if b.env.Get("CLAUDE_JOB_DIR") != "" {
		return transport.CallerCheck{
			State:    string(herdr.CallerVerified),
			Pane:     declared,
			ShellPID: pid,
			Reason:   "bound background job identity",
		}
	}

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
	for _, other := range b.callerOtherTerminals(ctx, call, declared, inChain) {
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
			Reason:   CallerReasonMissesDeclared,
		}
	}
	startMS, ok := b.callerStartOf(pid)
	if !ok {
		return b.callerUnknownNotified(declared, "the caller terminal process start time is unreadable")
	}
	if !callerStartMatches(startMS, createdMS) {
		// SOH-795: the window misses, but a Core restart restores a
		// keep=true terminal with its old created_ms while its process is
		// born now. When the terminal's process hangs directly off the
		// running Core and started at or after that Core, the ancestry is
		// legitimate: verify with the restored reason. Every failure of
		// that proof keeps today's reused-pid mismatch.
		if b.callerRestoredTerminal(ctx, call, chain, pid, startMS) {
			return transport.CallerCheck{
				State:    string(herdr.CallerVerified),
				Pane:     declared,
				ShellPID: pid,
				Reason:   CallerReasonRestoredTerminal,
			}
		}
		return transport.CallerCheck{
			State:    string(herdr.CallerMismatch),
			Pane:     declared,
			ShellPID: pid,
			Reason:   CallerReasonReusedPID,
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

// callerOtherTerminalGets bounds the `hc get` fallback below (F3): an
// `hc ls` record without top-level pid/created_ms is completed with one
// get, but only for this many candidates, so a large listing on a shared
// Core cannot turn the caller check into a get per terminal.
const callerOtherTerminalGets = 16

// callerOtherCandidate is one eligible ls record of callerOtherTerminals:
// its index in the listing, its top-level pid/created_ms as listed (either
// may be missing), and hintPID, the pid the listing itself offers for
// ordering the get fallback — the top-level pid when present, else the
// nested foreground pid. The hint is never trusted as identity (SOH-740):
// a candidate is named only from its `hc get` pid/created_ms.
type callerOtherCandidate struct {
	index     int
	address   string
	pid       int64
	createdMS int64
	hintPID   int64
}

// foregroundPIDOf reads the nested foreground.pid of one ls record with
// the same strict positive-integer rule as nativePIDOf. It is an ordering
// hint only: nativePIDOf deliberately never substitutes it for the
// top-level pid, and neither does the caller check.
func foregroundPIDOf(record string) int64 {
	var rec struct {
		Foreground struct {
			PID json.RawMessage `json:"pid"`
		} `json:"foreground"`
	}
	if err := json.Unmarshal([]byte(record), &rec); err != nil {
		return 0
	}
	pid, err := strconv.ParseInt(strings.TrimSpace(string(rec.Foreground.PID)), 10, 64)
	if err != nil || pid <= 0 {
		return 0
	}
	return pid
}

// callerOtherTerminals lists the live local terminals of this Core other
// than the declared one (compared by record address, F2a), best effort: a
// failed listing names no other terminal, and the declared-terminal
// outcome below still decides. An ls record that carries no top-level
// pid/created_ms (the repository's own ls fixture shape carries
// foreground.pid instead) is completed with one bounded `hc get` of its
// address (F3), never by trusting the nested foreground pid.
//
// SOH-740: the bounded gets are spent on chain candidates first — a
// candidate whose listing pid hint (top-level, else foreground) is in
// the caller's ancestor chain is probed ahead of every other candidate,
// in listing order within each group, so a chain terminal at the end of
// a listing longer than the bound is still reached. When the listing
// gives no hint at all (no candidate's pid hint is in the chain), the
// partition is empty and the probes keep the listing order unchanged.
// cwd/name cannot order the fallback: nothing in the chain maps them to
// an ancestor pid (only parent pids and start times are read), so a pid
// hint is the only chain-candidate signal the listing can give. The
// bound, the chain filter and the start-time check are unchanged, and
// the returned candidates keep listing order, so a chain found early
// names the same terminal as before.
func (b *backend) callerOtherTerminals(ctx context.Context, call transport.Call, declared string, inChain map[int]bool) []callerOtherTerminal {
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
	// Collect the eligible candidates first (SOH-740): the bounded gets
	// below are ordered, not spent in listing order.
	var candidates []callerOtherCandidate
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
		hintPID := pid64
		if hintPID <= 0 {
			hintPID = foregroundPIDOf(string(records[i]))
		}
		candidates = append(candidates, callerOtherCandidate{
			index: i, address: address, pid: pid64,
			createdMS: createdMSOf(string(records[i])), hintPID: hintPID,
		})
	}
	// Partition the candidates needing a get into chain candidates
	// (pid hint in the ancestor chain) and the rest, each group keeping
	// listing order; with no chain candidate the probe order is the
	// listing order, exactly as before.
	var chainProbes, restProbes []callerOtherCandidate
	type foundOther struct {
		index int
		other callerOtherTerminal
	}
	var found []foundOther
	for _, cand := range candidates {
		if cand.pid > 0 && cand.createdMS > 0 {
			// Complete in the listing: no get spent. A known pid outside
			// the chain cannot be the reaching terminal; skipping it
			// here keeps the candidate list to the chain's pids.
			if inChain[int(cand.pid)] {
				found = append(found, foundOther{cand.index, callerOtherTerminal{address: cand.address, pid: int(cand.pid), createdMS: cand.createdMS}})
			}
			continue
		}
		if cand.hintPID > 0 && inChain[int(cand.hintPID)] {
			chainProbes = append(chainProbes, cand)
		} else {
			restProbes = append(restProbes, cand)
		}
	}
	gets := 0
	for _, cand := range append(chainProbes, restProbes...) {
		if gets >= callerOtherTerminalGets {
			break
		}
		gets++
		got, err := b.run(ctx, call, "get", cand.address)
		if err != nil {
			continue
		}
		pid64 := nativePIDOf(got)
		createdMS := createdMSOf(got)
		if pid64 <= 0 || createdMS <= 0 {
			continue
		}
		// A known pid outside the chain cannot be the reaching terminal;
		// skipping it here keeps the candidate list to the chain's pids.
		// The hint that ordered this probe is not trusted here: only the
		// get's own pid, filtered by the chain, names a candidate.
		if !inChain[int(pid64)] {
			continue
		}
		found = append(found, foundOther{cand.index, callerOtherTerminal{address: cand.address, pid: int(pid64), createdMS: createdMS}})
	}
	// Return in listing order, as before: probe order decides which
	// candidates the bound reaches, never which one is named first.
	sort.SliceStable(found, func(a, b int) bool { return found[a].index < found[b].index })
	others := make([]callerOtherTerminal, 0, len(found))
	for _, f := range found {
		others = append(others, f.other)
	}
	return others
}

// serverStatusHolder is one holder entry of an `hc server status --json`
// answer: the pid it runs under and whether it is the running Core.
type serverStatusHolder struct {
	PID     int64 `json:"pid"`
	Current bool  `json:"current"`
}

// serverStatusCurrentHolderPID reads the pid of the holder the server
// status names as the running Core: the holder with current: true and a
// positive pid, from the top-level holder object first, then from the
// holders array. A parse failure, a missing current holder or a pid that
// is not a positive integer is not the Core (the caller keeps its
// mismatch).
func serverStatusCurrentHolderPID(stdout string) (int64, bool) {
	var status struct {
		Holder  *serverStatusHolder  `json:"holder"`
		Holders []serverStatusHolder `json:"holders"`
	}
	if err := json.Unmarshal([]byte(stdout), &status); err != nil {
		return 0, false
	}
	if status.Holder != nil && status.Holder.Current && status.Holder.PID > 0 {
		return status.Holder.PID, true
	}
	for _, holder := range status.Holders {
		if holder.Current && holder.PID > 0 {
			return holder.PID, true
		}
	}
	return 0, false
}

// callerRestoredTerminal reports the SOH-795 case on the reused-pid path:
// the declared terminal's pid is in the chain (checked before this call)
// and its start misses created_ms, but the terminal's process is a child
// of the running Core. All three conditions hold together, or the proof
// fails and the caller keeps today's CallerReasonReusedPID mismatch:
//
//  1. `hc server status --json` names a holder with current: true and a
//     pid — the running Core.
//  2. That pid is the element right after the terminal's pid in the chain
//     already read (the terminal process's parent).
//  3. The terminal process start time is at or after the Core process
//     start time, both read with callerStartOf.
//
// A pid reused by an unrelated process is never a direct child of the
// running Core started after it, so the proof stays narrow.
func (b *backend) callerRestoredTerminal(ctx context.Context, call transport.Call, chain []int, pid int, terminalStartMS int64) bool {
	// Condition 2 first, over the chain already read: the terminal's
	// parent is the element right after its pid.
	parent := 0
	for i, ancestor := range chain {
		if ancestor == pid && i+1 < len(chain) {
			parent = chain[i+1]
			break
		}
	}
	if parent <= 0 {
		return false
	}
	// Condition 1: the running Core from the server status.
	out, err := b.run(ctx, call, "server", "status")
	if err != nil {
		return false
	}
	corePID, ok := serverStatusCurrentHolderPID(out)
	if !ok || corePID != int64(parent) {
		return false
	}
	// Condition 3: the terminal process started at or after the Core.
	coreStartMS, ok := b.callerStartOf(int(corePID))
	if !ok {
		return false
	}
	return terminalStartMS >= coreStartMS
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
