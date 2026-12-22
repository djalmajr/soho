package spawn

// SOH-562 stage d: the fresh-open advisory. When soho spawn opens a new
// worker (not a reuse) for an edit or review role, and a live idle worker of
// the same role kind in this state dir authored (edit role) or reviewed
// (review role) the last round of a slice whose pending-findings ledger
// still carries open P0–P2 findings, spawn points at that worker: one stderr
// line per such worker, at most three. The line names the correction target
// ('--amend') or the self-contained-brief alternative, so the round chain of
// the slice is not lost when another worker is opened instead.
//
// The advisory reads only: the roster rows and the transport state the reuse
// path already reads (lastRosterRows/core.RosterRows and agentGetState), the
// dispatch sidecars that record the slice keys — walked once per spawn in a
// single pass, never once per slice key — and the read-only ledger of
// internal/rounds, built from the rounds that pass already read
// (rounds.LedgerFrom, SOH-803) and read only for a slice whose last-round
// worker passes the roster and idle checks. Only live idle workers count:
// a roster row in this state dir whose transport state the reuse path
// accepts as idle ("idle" or "done", the states eligible() reads) — and a
// ledger that cannot be read is skipped silently. Spawn status, the JSON
// result and the exit code do not change: the lines go to stderr and nothing
// else is written. The role kind comes from the role's own rule, the same one
// the dispatch round identity uses: an edit role is the slice's author, a
// review role its reviewer; a role that is neither gets no advisory.

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/jsonjs"
	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/rounds"
	"github.com/djalmajr/soho/internal/transport"
)

// roundAdvisoryMaxLines caps the advisory at three lines (decision 2): the
// first three matching slices in slice-key order.
const roundAdvisoryMaxLines = 3

// roundAdvisorySidecarRE mirrors the rounds package's sidecar name pattern:
// a sidecar name carries the worker's roster name before the dispatch stamp
// ("agent-20261217T180204-2.dispatch.json" -> "agent"), so the last round of
// a slice names the worker that authored or reviewed it. A name without the
// stamp carries no worker and is skipped.
var roundAdvisorySidecarRE = regexp.MustCompile(`^(.+)-(\d{8}T\d{6})(?:-(\d+))?\.dispatch\.json$`)

// roundAdvisoryHolders prints the advisory on the fresh-open path, after the
// reuse decision has settled. sd is the state dir the spawn registers its
// worker in; role decides the round kind the advisory looks for; redact is
// the spawn's output redaction for the stderr line.
func roundAdvisoryHolders(sd, role string, rt transport.Transport, env platform.Env, cwd string, redact func(string) string) {
	wantKind := ""
	switch {
	case core.RoleIsEdit(role, env, cwd):
		wantKind = "author"
	case core.IsReviewRole(role):
		wantKind = "reviewer"
	default:
		return
	}
	if sd == "" || rt == nil {
		return
	}
	// The sidecars are read once per spawn: the single pass indexes every
	// recorded round by slice key, so no slice key costs another walk of the
	// state dir (the correction round's F1), and the ledger of an idle holder's
	// slice is built from those recorded rounds instead of re-listing the state
	// dir (SOH-803).
	index := roundAdvisoryIndex(sd)
	if len(index) == 0 {
		return
	}
	keys := make([]string, 0, len(index))
	for key := range index {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	rows := lastRosterRows(core.RosterRows(sd))
	printed := 0
	for _, key := range keys {
		if printed >= roundAdvisoryMaxLines {
			return
		}
		worker := roundAdvisoryLastRoundWorker(index[key], wantKind)
		if worker == "" {
			continue
		}
		row := roundAdvisoryRosterRow(rows, worker)
		if row == "" || !roundAdvisoryRoleMatches(wantKind, fieldAt(strings.Split(row, "\t"), 3), fieldAt(strings.Split(row, "\t"), 10), env, cwd) {
			continue
		}
		// The live idle read mirrors the reuse path: the transport state
		// eligible() accepts as idle. A gone, busy or unreadable worker is
		// not a holder the correction can reach.
		state, _ := agentGetState(rt, worker)
		if state != "idle" && state != "done" {
			continue
		}
		// The read-only ledger, from the rounds the single pass already read:
		// an unreadable one is skipped silently (decision 2), and a slice without
		// open P0–P2 findings needs no correction pointer.
		ledger, err := rounds.LedgerFrom(roundAdvisoryLedgerRounds(index[key]), key)
		if err != nil || len(ledger.Open) == 0 {
			continue
		}
		ids := make([]string, 0, len(ledger.Open))
		for _, n := range ledger.Open {
			ids = append(ids, fmt.Sprintf("F%d", n))
		}
		line := fmt.Sprintf("soho: spawn: '%s' holds slice '%s' with open P0–P2 findings (%s); dispatch the correction to it with --amend, or give the new worker a self-contained brief",
			worker, key, strings.Join(ids, ", "))
		_, _ = fmt.Fprintln(platform.Stderr, redact(line))
		printed++
	}
}

// roundAdvisoryReadSidecar is the confined read the advisory's single pass
// gives every dispatch sidecar: production keeps core.ReadScratchReport, and
// the correction round's read-count proof injects a counting reader into it.
var roundAdvisoryReadSidecar = core.ReadScratchReport

// roundAdvisoryRound is one dispatch round the advisory's single pass
// recorded for a slice key: the round's number and role kind, the report path
// it records, the worker the sidecar name carries (empty when the name carries
// none) and the name's ordering pieces. The number, kind and report are what
// rounds.LedgerFrom reads, so the ledger of an idle holder's slice needs no
// sidecar read of its own.
type roundAdvisoryRound struct {
	number   int
	roleKind string
	report   string
	worker   string
	stamp    string
	suffix   int
	sidecar  string
}

// roundAdvisoryIndexed is one sidecar the index kept: its slice key and the
// round the sidecar records.
type roundAdvisoryIndexed struct {
	key   string
	round roundAdvisoryRound
}

// roundAdvisoryIndex walks the state dir's dispatch sidecars once and builds
// the slice key -> rounds map the advisory reads (correction round F1): one
// read and one parse per sidecar, each key's rounds in the order the rounds
// package lists them for that key — the stamped names first by dispatch
// stamp, agent name and name suffix, the unstamped names last. A sidecar
// that cannot be read or parsed, one without a non-empty slice key and one
// without a positive integer round carry no round and are skipped, never an
// error.
func roundAdvisoryIndex(sd string) map[string][]roundAdvisoryRound {
	index := map[string][]roundAdvisoryRound{}
	for _, dir := range []string{filepath.Join(sd, "briefs"), filepath.Join(sd, "reports")} {
		entries, err := os.ReadDir(dir)
		if err != nil {
			continue
		}
		for _, entry := range entries {
			if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".dispatch.json") {
				continue
			}
			info, err := entry.Info()
			if err != nil || !info.Mode().IsRegular() {
				continue
			}
			path := filepath.Join(dir, entry.Name())
			rec, ok := roundAdvisoryReadRound(path)
			if !ok {
				continue
			}
			index[rec.key] = append(index[rec.key], rec.round)
		}
	}
	for key := range index {
		list := index[key]
		sort.SliceStable(list, func(i, j int) bool { return roundAdvisoryRoundBefore(list[i], list[j]) })
	}
	return index
}

// roundAdvisoryReadRound reads one sidecar through the advisory's confined
// read and keeps it when it carries a non-empty slice key and a positive
// integer round: the round's role kind and the worker and ordering pieces
// the sidecar name carries.
func roundAdvisoryReadRound(path string) (roundAdvisoryIndexed, bool) {
	raw, err := roundAdvisoryReadSidecar(path)
	if err != nil {
		return roundAdvisoryIndexed{}, false
	}
	value, err := jsonjs.Parse(raw)
	if err != nil {
		return roundAdvisoryIndexed{}, false
	}
	obj, ok := value.(*jsonjs.Object)
	if !ok {
		return roundAdvisoryIndexed{}, false
	}
	sliceValue, ok := obj.Get("slice")
	if !ok {
		return roundAdvisoryIndexed{}, false
	}
	slice, ok := sliceValue.(*jsonjs.Object)
	if !ok {
		return roundAdvisoryIndexed{}, false
	}
	keyValue, ok := slice.Get("key")
	key, isStr := keyValue.(string)
	if !ok || !isStr || key == "" {
		return roundAdvisoryIndexed{}, false
	}
	roundValue, ok := obj.Get("round")
	if !ok {
		return roundAdvisoryIndexed{}, false
	}
	number, isNum := roundValue.(float64)
	if !isNum || number < 1 || number != float64(int(number)) {
		return roundAdvisoryIndexed{}, false
	}
	rec := roundAdvisoryRound{number: int(number), sidecar: path}
	if roleValue, ok := obj.Get("role_kind"); ok {
		rec.roleKind, _ = roleValue.(string)
	}
	if reportValue, ok := obj.Get("report"); ok {
		rec.report, _ = reportValue.(string)
	}
	if m := roundAdvisorySidecarRE.FindStringSubmatch(filepath.Base(path)); m != nil {
		rec.worker = m[1]
		rec.stamp = m[2]
		if m[3] != "" {
			rec.suffix, _ = strconv.Atoi(m[3])
		}
	}
	return roundAdvisoryIndexed{key: key, round: rec}, true
}

// roundAdvisoryRoundBefore mirrors the rounds package's round order: the
// stamped names first by dispatch stamp, agent name and name suffix, then
// the sidecar path; names without a stamp come last.
func roundAdvisoryRoundBefore(r, o roundAdvisoryRound) bool {
	if r.stamp != o.stamp {
		if r.stamp == "" {
			return false
		}
		if o.stamp == "" {
			return true
		}
		return r.stamp < o.stamp
	}
	if r.worker != o.worker {
		return r.worker < o.worker
	}
	if r.suffix != o.suffix {
		return r.suffix < o.suffix
	}
	return r.sidecar < o.sidecar
}

// roundAdvisoryLedgerRounds turns the rounds the index recorded for one slice
// key into the round records rounds.LedgerFrom reads: the round number, the
// role kind and the report path, in the order rounds.List returns them, so the
// ledger of that slice comes out the same as rounds.LedgerOf's without a second
// walk of the state dir.
func roundAdvisoryLedgerRounds(recorded []roundAdvisoryRound) []rounds.Round {
	rs := make([]rounds.Round, 0, len(recorded))
	for _, rec := range recorded {
		rs = append(rs, rounds.Round{Round: rec.number, RoleKind: rec.roleKind, Report: rec.report})
	}
	return rs
}

// roundAdvisoryLastRoundWorker names the worker of the slice's last round of
// the given kind: the index keeps a key's rounds oldest first, so the last
// recorded round of the kind is the one a correction chains onto. The
// worker's name comes from the sidecar name the index parsed; a slice
// without a round of the kind, or one whose sidecar name carries no worker,
// names none.
func roundAdvisoryLastRoundWorker(recorded []roundAdvisoryRound, wantKind string) string {
	worker := ""
	for _, rec := range recorded {
		if rec.roleKind != wantKind {
			continue
		}
		if rec.worker == "" {
			continue
		}
		worker = rec.worker
	}
	return worker
}

// roundAdvisoryRosterRow returns the retained roster row of the worker in
// this state dir, "" when the worker holds no row: only a worker the roster
// knows is "in this state dir".
func roundAdvisoryRosterRow(rows []string, worker string) string {
	for _, row := range rows {
		if fieldAt(strings.Split(row, "\t"), 0) == worker {
			return row
		}
	}
	return ""
}

// roundAdvisoryRoleMatches keeps the holder of the same role kind as the
// spawn: an edit-role spawn is pointed at a holder whose roster role is an
// edit role or carries edit history, and a review-role spawn at a holder the
// review lock does not exclude — the same current-role and history check the
// lane reuse lock reads, mirrored from the review direction.
func roundAdvisoryRoleMatches(wantKind, cur, hist string, env platform.Env, cwd string) bool {
	switch wantKind {
	case "author":
		return core.RoleIsEdit(cur, env, cwd) || core.HistoryHasEdit(hist, env, cwd)
	case "reviewer":
		return !core.RoleIsEdit(cur, env, cwd) && !core.HistoryHasEdit(hist, env, cwd)
	}
	return false
}
