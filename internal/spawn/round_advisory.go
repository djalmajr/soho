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
// read-only rounds list and the read-only ledger of internal/rounds, and the
// dispatch sidecars that record the slice keys. Only live idle workers count
// — a roster row in this state dir whose transport state the reuse path
// accepts as idle ("idle" or "done", the states eligible() reads) — and a
// ledger that cannot be read is skipped silently. Spawn status, the JSON
// result and the exit code do not change: the lines go to stderr and nothing
// else is written. The role kind comes from the role's own rule, the same
// one the dispatch round identity uses: an edit role is the slice's author,
// a review role its reviewer; a role that is neither gets no advisory.

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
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
	keys := roundAdvisorySliceKeys(sd)
	if len(keys) == 0 {
		return
	}
	rows := lastRosterRows(core.RosterRows(sd))
	printed := 0
	for _, key := range keys {
		if printed >= roundAdvisoryMaxLines {
			return
		}
		worker := roundAdvisoryLastRoundWorker(sd, key, wantKind)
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
		// The read-only ledger: an unreadable one is skipped silently
		// (decision 2), and a slice without open P0–P2 findings needs no
		// correction pointer.
		ledger, err := rounds.LedgerOf(sd, key)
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

// roundAdvisorySliceKeys lists the slice keys recorded in the state dir's
// dispatch sidecars, sorted: the briefs and reports directories carry the
// '*.dispatch.json' files the rounds list reads, and each one whose 'slice'
// object holds a non-empty key contributes it. A sidecar that cannot be read
// or parsed carries no key and is skipped, never an error.
func roundAdvisorySliceKeys(sd string) []string {
	seen := map[string]bool{}
	var keys []string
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
			raw, err := core.ReadScratchReport(filepath.Join(dir, entry.Name()))
			if err != nil {
				continue
			}
			value, err := jsonjs.Parse(raw)
			if err != nil {
				continue
			}
			obj, ok := value.(*jsonjs.Object)
			if !ok {
				continue
			}
			sliceValue, ok := obj.Get("slice")
			if !ok {
				continue
			}
			slice, ok := sliceValue.(*jsonjs.Object)
			if !ok {
				continue
			}
			keyValue, ok := slice.Get("key")
			key, isStr := keyValue.(string)
			if !ok || !isStr || key == "" || seen[key] {
				continue
			}
			seen[key] = true
			keys = append(keys, key)
		}
	}
	sort.Strings(keys)
	return keys
}

// roundAdvisoryLastRoundWorker names the worker of the slice's last round of
// the given kind: the rounds list is oldest first, so the last recorded
// round of the kind is the one a correction chains onto. The worker's name
// comes from the sidecar name the rounds list records; a slice without a
// round of the kind, or one whose sidecar name carries no worker, names none.
func roundAdvisoryLastRoundWorker(sd, sliceKey, wantKind string) string {
	recorded := rounds.List(sd, sliceKey)
	worker := ""
	for _, rec := range recorded {
		if rec.RoleKind != wantKind {
			continue
		}
		m := roundAdvisorySidecarRE.FindStringSubmatch(filepath.Base(rec.Sidecar))
		if m == nil {
			continue
		}
		worker = m[1]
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
