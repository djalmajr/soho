package wait

// SOH-529: the final-shape rule behind the early settle. A report that holds
// the complete final shape the worker's recorded role requires, and keeps the
// same bytes while the terminal still shows working, settles after
// settled_grace instead of report_working_max. Every other stable report
// keeps the SOH-131 ceiling: a report that is still being written changes
// bytes, and a role whose contract names no checkable final shape can never
// prove completion by shape alone.

import (
	"regexp"
	"strconv"
	"strings"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/reportscan"
	"github.com/djalmajr/soho/internal/taskreport"
)

// reportShape is what one role's final report needs, judged by shape.
type reportShape uint8

const (
	shapeNone reportShape = iota // no recorded shape: never complete by shape
	shapeReviewHeader
	shapeValidationLine
	shapeFilesChanged
)

// reportShapes maps each shipped worker role to the final shape its report
// contract names (skills/soho/roles/<role>.md): the review roles end with the
// first-line summary, the validator adds the validation line, the edit roles
// carry the `## Files changed` section the `wait` claims check reads. Roles
// whose contract names no mechanically checkable shape (planner, scouter,
// researcher, the orchestrator roles) and custom project roles are absent:
// their reports are never complete by shape and keep report_working_max.
var reportShapes = map[string]reportShape{
	"implementer":          shapeFilesChanged,
	"critical-implementer": shapeFilesChanged,
	"designer":             shapeFilesChanged,
	"documenter":           shapeFilesChanged,
	"tasker":               shapeFilesChanged,
	"tester":               shapeFilesChanged,
	"reviewer":             shapeReviewHeader,
	"security-reviewer":    shapeReviewHeader,
	"inspector":            shapeReviewHeader,
	"ui-reviewer":          shapeReviewHeader,
	"validator":            shapeValidationLine,
}

// reportIsComplete reports whether the report text holds the final shape the
// role's contract requires. The reviewer first line and the validator
// validation line are judged by reportscan, the same parser the wait's
// verdict and warnings use; the files section is judged by the one
// Files changed heading reader (levels 1 to 3, title prefix, fence
// skipping). An unknown role, or a role with no recorded shape, is never
// complete.
func reportIsComplete(role, text string) bool {
	switch reportShapes[role] {
	case shapeReviewHeader:
		return reportscan.ReviewHeader(text) != nil
	case shapeValidationLine:
		if reportscan.ReviewHeader(text) == nil {
			return false
		}
		_, ok := reportscan.ValidationLine(text)
		return ok
	case shapeFilesChanged:
		return hasFilesChangedHeading(text)
	}
	return false
}

var (
	completeFenceOpen  = regexp.MustCompile(`^ {0,3}(\x60{3,}|~{3,})`)
	completeFenceClose = regexp.MustCompile(`^ {0,3}(\x60{3,}|~{3,})[ \t\r]*$`)
	// completeHeading is the level-1/2 ATX heading grammar verify.go's
	// no-change skip still reads; the completion and citation checks use
	// filesChangedHeading instead.
	completeHeading = regexp.MustCompile(`^ {0,3}(#{1,2})(?:[ \t]+(.*?))?(?:[ \t]+#+)?[ \t]*$`)
)

// hasFilesChangedHeading reports whether the text holds a Files changed
// heading, outside fenced code blocks: the one reader shared by the
// completion check and the cited-files check (filesChangedHeading in
// report_settle_warnings.go). Levels 1 to 3 and a title that starts with
// `Files changed`, without regard to case; a list item is not a title, and
// a contract quoted in a fence never makes an unfinished report look
// complete.
func hasFilesChangedHeading(text string) bool {
	var fence string
	for _, line := range strings.Split(text, "\n") {
		if fence != "" {
			if close := completeFenceClose.FindStringSubmatch(line); close != nil && close[1][0] == fence[0] && len(close[1]) >= len(fence) {
				fence = ""
			}
			continue
		}
		if open := completeFenceOpen.FindStringSubmatch(line); open != nil {
			fence = open[1]
			continue
		}
		trimmed := strings.TrimRight(line, "\r")
		// Up to three leading spaces only: a four-space indented line is
		// a code block, not a heading (filesChangedHeading trims).
		indent := 0
		for indent < len(trimmed) && trimmed[indent] == ' ' {
			indent++
		}
		if indent >= 4 {
			continue
		}
		if _, changed := filesChangedHeading(strings.TrimSpace(trimmed)); changed {
			return true
		}
	}
	return false
}

// reportSettledGrace is settled_grace in whole seconds: the key keeps its
// default and its meaning (the stable-screen grace of a settled-no-report),
// and an unparseable or negative value falls back to the default, as
// reportWorkingMax does for its key.
func reportSettledGrace(ctx *core.Config, env platform.Env) int64 {
	grace, err := strconv.ParseFloat(core.Cfg(ctx, "settled_grace", "45", env), 64)
	if err != nil || grace < 0 {
		return 45
	}
	return int64(grace)
}

// reportWorkingFinalLimit decides the ceiling that settles a stable report
// whose pane still shows working: a report complete for the recorded role
// that has held the same bytes for settled_grace seconds settles on the
// grace; every other stable report keeps report_working_max. The report is
// read only after the grace window has passed, so an unfinished poll pays no
// read, and a read failure keeps the ceiling.
func reportWorkingFinalLimit(sd, agent, report string, ctx *core.Config, env platform.Env, max, elapsed int64) (int64, bool) {
	grace := reportSettledGrace(ctx, env)
	if elapsed <= grace || !reportCompleteForTask(sd, agent, report) {
		return max, false
	}
	return grace, true
}

// reportCompleteForTask judges the report file's current bytes against the
// shape recorded for the task's role (the recorded role, then the roster).
// SOH-560: a nested pointer's bytes come through the confined open, never a
// pathname re-open a replaced link could redirect; flat and scratch reports
// keep the command's direct text read.
func reportCompleteForTask(sd, agent, report string) bool {
	text, err := core.ReadReportText(sd, agent, report)
	if err != nil {
		return false
	}
	return reportIsComplete(TaskRole(sd, agent), text)
}

// reportCompleteMarker is the shared completion indication the standard
// atomic publish step asks the worker to append (after all proof, just
// before the rename) as the report's final line outside any code fence. It
// is a completion contract, not a guarantee about how a file got its inode:
// it tells the wait the worker considered the report done; it does not
// prove the rename. Only the GH-565 fast path requires it, so old pointers,
// legacy transport and unrelated reports keep their existing behavior, and
// a role that declares a final shape keeps that shape check here too — the
// marker alone completes a role whose contract names no checkable shape
// (scouter, project roles), which is the case the role-shape map alone
// could never settle.
const reportCompleteMarker = "<!-- soho:report-complete -->"

// reportCarriesCompletionMarker reports whether the exact marker line is
// the report's final nonblank line and sits outside every code fence,
// using the same fence grammar as hasReportSection. Deliberate decisions:
// an empty or all-blank report never carries it; a marker inside an open or
// closed fence never counts; and any nonblank line after the marker —
// including a fence delimiter that opens after it and leaves the file with
// an unclosed fence — makes the marker not final. Trailing blank lines and
// a trailing carriage return or spaces on the marker line are tolerated,
// leading whitespace is not.
func reportCarriesCompletionMarker(text string) bool {
	var fence, last string
	lastOutside := true
	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimRight(line, "\r")
		blank := strings.TrimSpace(line) == ""
		if fence != "" {
			if close := completeFenceClose.FindStringSubmatch(line); close != nil && close[1][0] == fence[0] && len(close[1]) >= len(fence) {
				fence = ""
			}
			if !blank {
				last, lastOutside = line, false
			}
			continue
		}
		if open := completeFenceOpen.FindStringSubmatch(line); open != nil {
			fence = open[1]
			if !blank {
				last, lastOutside = line, false
			}
			continue
		}
		if !blank {
			last, lastOutside = line, true
		}
	}
	return lastOutside && strings.TrimRight(last, " \t") == reportCompleteMarker
}

// atomicReportFinished decides completion for an atomic-contract report
// from its bytes: the shared marker must be final, and where the recorded
// role declares a final shape that shape must still hold (the established
// reportIsComplete check, reused unchanged). A role with no declared shape
// completes on the marker alone. Unreadable or empty files are unfinished.
func atomicReportFinished(sd, agent, report string) bool {
	// SOH-560: the atomic fast path reads the assigned report through the
	// confined open, so an entry replaced for a link after the pointer check
	// finishes the pass with no bytes instead of finishing the task on the
	// linked target.
	text, err := core.ReadReportText(sd, agent, report)
	if err != nil || text == "" {
		return false
	}
	if !reportCarriesCompletionMarker(text) {
		return false
	}
	role := TaskRole(sd, agent)
	if reportShapes[role] == shapeNone {
		return true
	}
	return reportIsComplete(role, text)
}

// atomicAssignedReport is the GH-565 fast path: on the native transport, a
// task whose pointer records the atomic publication contract (the composer
// emitted the publish step, recorded structurally by dispatch) is final the
// moment the pointer's exact current report exists and is finished in the
// atomic sense — the shared completion marker is its final line, and the
// recorded role's shape holds where one is declared. The rename published
// the file, so no idle screen and no settled grace is needed, and a pane
// that keeps reporting working cannot hold the settlement. The point-of-use
// check re-reads pointer and file each call: a previous path (LastReport
// pointing at an older report), a pointer without the discriminator, a
// `.md.part` staging path, a marker inside a fence or mid-report, or an
// unfinished file keeps the existing grace and completeness behavior.
// Collaboration and failed submissions are decided before the probe runs,
// so they keep precedence here too.
func atomicAssignedReport(sd, agent, report string, env platform.Env) bool {
	if env.Get("SOHO_TRANSPORT") != "hc" || report == "" || strings.HasSuffix(report, ".part") {
		return false
	}
	pointer := taskreport.ReadTaskReportPointer(sd, agent)
	if !taskreport.PointerAtomicReport(pointer) {
		return false
	}
	current, _ := pointer.Get("current")
	if path, ok := current.(string); !ok || path == "" || path != report {
		return false
	}
	return atomicReportFinished(sd, agent, report)
}

// reportWorkingFinalLine picks the stderr line naming why the stable report
// settled: the complete-report grace, or the report_working_max ceiling.
func reportWorkingFinalLine(complete bool) string {
	if complete {
		return "soho: wait: '%s' complete report stable for %ds while the terminal still shows working; treating the report as final\n"
	}
	return "soho: wait: '%s' wrote its report but its pane is still working after %ds; treating the report as final\n"
}
