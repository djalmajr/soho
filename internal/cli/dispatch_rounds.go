package cli

// SOH-562 stage c: the round guard of the dispatch path. A correction round
// of a slice whose last review still carries open P0–P2 findings must name
// that review on a Review: line (decision 1): the guard reads the slice's
// pending-findings ledger the way the round identity records the slice key
// (dispatchRoundIdentityFor above), faults an edit-role brief that carries no
// Review: line or one naming another report, and follows brief_lint (decision
// 2): warn prints one stderr line and the dispatch goes on, strict refuses
// with exit 2 before any task file, sidecar or pointer write and before any
// send, off checks nothing. A ledger that cannot be read never refuses: one
// warning line and the dispatch goes on (decision 3). Review-role dispatches
// and slices without a review round are unchanged: the guard only ever runs
// for an edit role, whose ledger carries the findings its own author rounds
// must answer.

import (
	"fmt"
	"path/filepath"
	"strings"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/dispatch"
	"github.com/djalmajr/soho/internal/jsonjs"
	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/rounds"
	"github.com/djalmajr/soho/internal/taskreport"
)

// openFindingsReviewCause is the machine-readable reason a --no-wait consumer
// reads when dispatch refuses a correction round whose slice still carries
// open P0–P2 findings and whose brief names no Review: line (SOH-562 stage c,
// decision 2); the human line stays on stderr with exit 2. The refusal runs
// before the report pointer, the composed prompt and the task pointer exist,
// so the JSON carries those fields empty and report_exists false, as in the
// read-only/edit refusal.
const openFindingsReviewCause = "open-findings-without-review"

// guardDispatchRounds is the one call site of the round guard in the dispatch
// path (decision 4): it runs before the first write of the dispatch — the
// state dir initialization, the composed brief, the task file, the sidecar,
// the pointer and the send — so a strict refusal leaves the worker exactly as
// it was. The role kind decides the slice's author (decision 1): only an edit
// role is guarded; a review role and every other role dispatch as before. The
// mode is brief_lint itself (decision 2); the ledger is the read-only
// pending-findings ledger of internal/rounds (decision 3).
func guardDispatchRounds(briefRaw, sd, agent, kind, role string, amend, noWait bool, ctx *core.Config, env platform.Env, cwd string, w dispatchWriter) {
	if !core.RoleIsEdit(role, env, cwd) {
		return
	}
	mode := core.Cfg(ctx, "brief_lint", "warn", env)
	if mode == "off" {
		return
	}
	key := dispatchRoundSliceKey(briefRaw, sd, agent, amend)
	if key == "" {
		return
	}
	ledger, err := rounds.LedgerOf(sd, key)
	if err != nil {
		// Decision 3: a ledger that cannot be read never refuses — one
		// warning line and the dispatch goes on.
		core.Warn(fmt.Sprintf("dispatch: the pending-findings ledger of slice '%s' cannot be read (%s); the Review: round guard checked nothing", sanitizeDispatchCause(key), sanitizeDispatchCause(err.Error())), frictionLogPath, "dispatch")
		return
	}
	if len(ledger.Open) == 0 {
		return
	}
	// Decision 1: the brief must carry a Review: line naming the slice's last
	// review report — the same path the ledger read. A missing Review: line
	// (DeclaredReview returns empty for an absent, relative or malformed one)
	// or one naming another report is the round fault.
	if review := dispatch.DeclaredReview(briefRaw); review != "" && sameReviewPath(review, ledger.ReviewReport) {
		return
	}
	ids := make([]string, 0, len(ledger.Open))
	for _, n := range ledger.Open {
		ids = append(ids, fmt.Sprintf("F%d", n))
	}
	message := fmt.Sprintf("dispatch: slice '%s' has open P0–P2 findings (%s) in %s; name it on a Review: line", sanitizeDispatchCause(key), strings.Join(ids, ", "), sanitizeDispatchCause(ledger.ReviewReport))
	if mode == "strict" {
		if noWait {
			w.line(jsonjs.O("wait_status", "error", "agent", agent, "role", role, "kind", kind, "cause", openFindingsReviewCause, "composed_prompt", "", "report", "", "task_report", "", "report_exists", false, "raw", message))
		}
		core.DieFriction(message, 2, frictionLogPath, "dispatch")
		return
	}
	// Decision 2, warn: one stderr line — the same line the strict refusal
	// prints — and the dispatch goes on.
	fmt.Fprintf(platform.Stderr, "soho: %s\n", message)
}

// dispatchRoundSliceKey derives the slice key the guard checks, the way
// dispatchRoundIdentityFor derives the key the sidecar records (decision 1):
// the brief's declared 'Slice:' key when it is well formed, else the task
// lineage's key of an amendment — the stem of the open task's stable report,
// the same for the original brief and all its amendments. A fresh dispatch
// without a declared key derives its key from the report about to be
// composed, a key no sidecar carries yet: its ledger is empty and the guard
// has nothing to check, so the empty result skips the check.
func dispatchRoundSliceKey(briefRaw, sd, agent string, amend bool) string {
	if decl := dispatch.DeclaredSlice(briefRaw); decl.Found && decl.WellFormed {
		return decl.Key
	}
	if !amend {
		return ""
	}
	ptr := taskreport.ReadTaskReportPointer(sd, agent)
	if ptr == nil {
		return ""
	}
	value, ok := ptr.Get("task_report")
	if !ok {
		return ""
	}
	taskReport, isStr := value.(string)
	if !isStr || taskReport == "" {
		return ""
	}
	return strings.TrimSuffix(filepath.Base(taskReport), ".current.md")
}

// sameReviewPath reports whether the brief's declared Review: path names the
// ledger's last review report: the same path after cleaning. No symlink
// resolution and no existence check run here — the ledger read the report
// already when it built the ledger — so a declaration naming another report,
// an older review among them, stays the round fault of decision 1.
func sameReviewPath(declared, recorded string) bool {
	if declared == "" || recorded == "" {
		return false
	}
	return filepath.Clean(declared) == filepath.Clean(recorded)
}
