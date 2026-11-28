//go:build (darwin && !ios) || (linux && !android)

package workerexit

import (
	"context"
	"errors"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/djalmajr/soho/internal/platform"
)

// This file is a private building block for a future legacy Gemini release
// path. It is not wired into spawn, release, flags, docs or configuration.
// The only observation is one bounded read of /bin/ps carrying PID, PGID and
// state: no command line, process name, host identity or raw system output
// ever leaves this file.

var (
	errLegacyGroupArgument = errors.New("workerexit: invalid foreground group wait argument")
	errLegacyGroupOwner    = errors.New("workerexit: foreground group is not owned by this supervisor")
	errLegacyGroupSnapshot = errors.New("workerexit: foreground group snapshot is unavailable")
)

// legacyGroupProc is one row of the process snapshot. Only the three fields
// needed by the group fence are retained.
type legacyGroupProc struct {
	pid   int
	pgid  int
	state string
}

// legacyGroupState is the three-way classification of one state token. An
// unrecognized same-group token is inconclusive, never a safe dead record.
type legacyGroupState int

const (
	legacyStateLive legacyGroupState = iota
	legacyStateDead
	legacyStateInconclusive
)

// legacyGroupSnapshotFunc is the narrow seam the focused tests replace. The
// production reader takes one absolute /bin/ps snapshot with a fixed locale
// environment; no caller PATH, library injection or other environment value
// reaches that read.
type legacyGroupSnapshotFunc func(context.Context) ([]legacyGroupProc, error)

var (
	legacyGroupSnapshot      legacyGroupSnapshotFunc = readLegacyGroupSnapshot
	legacyGroupSupervisorPID                         = os.Getpid
)

const legacyGroupPS = "/bin/ps"

// readLegacyGroupSnapshot reads the whole process table once with the trusted
// absolute ps installed on the Darwin and Linux targets. The environment is
// a fixed map with only LC_ALL=C: no PATH lookup, no LD_*/DYLD_* library
// injection and no other worker setting can alter the observer. The caller's
// context bounds the in-flight child through platform.RunOptions.Context.
func readLegacyGroupSnapshot(ctx context.Context) ([]legacyGroupProc, error) {
	// ps is our own child and inherits the observed group. Record its exact
	// PID at start and exclude it, so the observer never mistakes itself for
	// a remaining group member.
	observerPID := 0
	opts := platform.RunOptions{
		Context:   ctx,
		Env:       platform.Env{"LC_ALL": "C"},
		TimeoutMs: 5000,
		OnStart:   func(pid int) { observerPID = pid },
	}
	r := platform.RunExecutable(legacyGroupPS, []string{"-eo", "pid=,pgid=,state="}, opts)
	if r.NotFound || r.TimedOut || r.Error != "" || r.Status == nil || *r.Status != 0 {
		return nil, errLegacyGroupSnapshot
	}
	return parseLegacyGroupSnapshot(r.Stdout, observerPID)
}

func parseLegacyGroupSnapshot(stdout string, observerPID int) ([]legacyGroupProc, error) {
	lines := strings.Split(strings.TrimSpace(stdout), "\n")
	rows := make([]legacyGroupProc, 0, len(lines))
	seen := make(map[int]bool, len(lines))
	for _, line := range lines {
		fields := strings.Fields(line)
		if len(fields) != 3 {
			return nil, errLegacyGroupSnapshot
		}
		pid, ok := legacyGroupID(fields[0])
		if !ok {
			return nil, errLegacyGroupSnapshot
		}
		if observerPID > 0 && pid == observerPID {
			continue
		}
		// Linux ps can report zero for a process with no visible group.
		// Retain its PID for uniqueness checks and leave group ownership
		// to the consumer, which requires a matching positive PGID.
		var pgid int
		if fields[1] != "0" {
			pgid, ok = legacyGroupID(fields[1])
			if !ok {
				return nil, errLegacyGroupSnapshot
			}
		}
		if seen[pid] {
			return nil, errLegacyGroupSnapshot
		}
		seen[pid] = true
		rows = append(rows, legacyGroupProc{pid: pid, pgid: pgid, state: fields[2]})
	}
	return rows, nil
}

// legacyGroupID accepts one positive decimal PID or PGID only: a sign, a
// separator, a zero value or an overflow is not a usable process identity.
func legacyGroupID(raw string) (int, bool) {
	if raw == "" {
		return 0, false
	}
	for _, c := range raw {
		if c < '0' || c > '9' {
			return 0, false
		}
	}
	id, err := strconv.Atoi(raw)
	if err != nil || id <= 0 {
		return 0, false
	}
	return id, true
}

// legacyGroupStateOf classifies one ps state token. Ps appends modifier
// letters to the base state; only the base letter decides. A zombie is a
// known dead record. "?" and any unrecognized token are inconclusive, and
// the BSD "E" flag still denotes a resident process. No unknown token is
// ever claimed dead.
func legacyGroupStateOf(state string) legacyGroupState {
	if state == "" {
		return legacyStateInconclusive
	}
	switch state[0] {
	case 'Z':
		return legacyStateDead
	case 'R', 'S', 'D', 'T', 'W', 'X', 'I', 'U', 't':
		return legacyStateLive
	}
	if strings.Contains(state, "E") {
		return legacyStateLive
	}
	return legacyStateInconclusive
}

// waitLegacyForegroundGroupDrained waits until no live or inconclusive
// process remains in the foreground group of the current supervisor except
// that still-live leader. In production the supervisor is the calling
// process; the seam exists only so a focused test can own a real group
// leader helper. Every snapshot must contain the exact supervisor PID with a
// positive PGID equal to it in a known live state. Unrelated groups are
// ignored before their state is inspected; a zombie in the owned group is
// the only dead record that may be skipped. A snapshot that fails, disagrees
// about ownership or has no positive live leader refuses. The caller's
// context bounds the whole wait and an in-flight snapshot; it is checked
// before the read, after the read, and after a successful snapshot, so a
// read that finishes after expiry cannot report a drain. poll is the
// observation cadence, not a settling delay. The helper never signals a
// process and returns only fixed, value-free errors.
func waitLegacyForegroundGroupDrained(ctx context.Context, poll time.Duration) error {
	if ctx == nil || poll <= 0 {
		return errLegacyGroupArgument
	}
	supervisorPID := legacyGroupSupervisorPID()
	if supervisorPID <= 0 {
		return errLegacyGroupArgument
	}
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		default:
		}
		rows, err := legacyGroupSnapshot(ctx)
		if err != nil {
			return errLegacyGroupSnapshot
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		leaderSeen := false
		others, inconclusive := 0, 0
		for _, row := range rows {
			if row.pid == supervisorPID {
				// The leader is checked before any group filter: a second
				// row for it in another group is an ownership conflict.
				if row.pgid <= 0 || row.pgid != supervisorPID ||
					legacyGroupStateOf(row.state) != legacyStateLive {
					return errLegacyGroupOwner
				}
				leaderSeen = true
				continue
			}
			// Unrelated groups and non-positive PGIDs are out of scope;
			// their state is never inspected.
			if row.pgid != supervisorPID || row.pgid <= 0 {
				continue
			}
			switch legacyGroupStateOf(row.state) {
			case legacyStateLive:
				others++
			case legacyStateDead:
				// A zombie is known dead and cannot hold the drain.
			default:
				inconclusive++
			}
		}
		if !leaderSeen {
			return errLegacyGroupOwner
		}
		if others == 0 && inconclusive == 0 {
			if err := ctx.Err(); err != nil {
				return err
			}
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(poll):
		}
	}
}

// LegacyGroupLeaderLive reports whether pid is still a live leader of its own
// foreground group in the trusted PID/PGID/state snapshot. It is the exact
// group check a public legacy Gemini consumer uses after ProcessInfo has
// supplied the supervisor identity.
func LegacyGroupLeaderLive(ctx context.Context, pid int) bool {
	if pid <= 0 {
		return false
	}
	rows, err := legacyGroupSnapshot(ctx)
	if err != nil {
		return false
	}
	for _, row := range rows {
		if row.pid == pid && row.pgid == pid && legacyGroupStateOf(row.state) == legacyStateLive {
			return true
		}
	}
	return false
}

// WaitLegacyGroupDrained waits, without signalling anything, until the positive
// process group pgid has no live or inconclusive member. A known zombie is the
// only member that may be excluded. Every read uses the trusted snapshot above;
// an unavailable, malformed or ownership-inconsistent observation refuses, and
// a repurposed group with any surviving member simply holds the wait until the
// caller's context expires. The context is checked before each read, after the
// read and once more before a successful return, so a late snapshot cannot
// report a drain after expiry. poll is the observation cadence, not a settling
// delay. Errors are fixed and value-free; no process or group is signalled.
func WaitLegacyGroupDrained(ctx context.Context, pgid int, poll time.Duration) error {
	if ctx == nil || pgid <= 0 || poll <= 0 {
		return errLegacyGroupArgument
	}
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		default:
		}
		rows, err := legacyGroupSnapshot(ctx)
		if err != nil {
			return errLegacyGroupSnapshot
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		open := 0
		for _, row := range rows {
			if row.pgid <= 0 || row.pgid != pgid {
				continue
			}
			switch legacyGroupStateOf(row.state) {
			case legacyStateDead:
				// A zombie is known dead and cannot hold the drain.
			default:
				open++
			}
		}
		if open == 0 {
			if err := ctx.Err(); err != nil {
				return err
			}
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(poll):
		}
	}
}
