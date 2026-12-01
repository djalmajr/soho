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
// verdict and warnings use; the files section is judged here with the same
// level-1/2 ATX heading grammar and fence skipping. An unknown role, or a
// role with no recorded shape, is never complete.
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
		return hasReportSection(text, "files changed")
	}
	return false
}

var (
	completeFenceOpen  = regexp.MustCompile(`^ {0,3}(\x60{3,}|~{3,})`)
	completeFenceClose = regexp.MustCompile(`^ {0,3}(\x60{3,}|~{3,})[ \t\r]*$`)
	completeHeading    = regexp.MustCompile(`^ {0,3}(#{1,2})(?:[ \t]+(.*?))?(?:[ \t]+#+)?[ \t]*$`)
)

// hasReportSection reports whether the text holds a level-1 or level-2 ATX
// heading with the lower-cased title, outside fenced code blocks: a contract
// quoted in a fence never makes an unfinished report look complete. The
// heading grammar is reportscan's (up to three leading spaces, an optional
// closing sequence); Setext headings are not recognized.
func hasReportSection(text, title string) bool {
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
		m := completeHeading.FindStringSubmatch(strings.TrimRight(line, "\r"))
		if m != nil && strings.ToLower(strings.TrimSpace(m[2])) == title {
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
func reportCompleteForTask(sd, agent, report string) bool {
	text, err := platform.ReadTextFile(report)
	if err != nil {
		return false
	}
	return reportIsComplete(TaskRole(sd, agent), text)
}

// atomicAssignedReport is the GH-565 fast path: on the native transport, a
// task whose pointer records the atomic publication contract (the dispatch
// or amendment emitted the publish step) is final the moment the pointer's
// exact current report exists and holds the recorded role's complete final
// shape — the rename published it, so no idle screen and no settled grace
// is needed, and a pane that keeps reporting working cannot hold the
// settlement. The point-of-use check re-reads pointer and file each call: a
// previous path (LastReport pointing at an older report), a pointer without
// the discriminator, a `.md.part` staging path, or an incomplete file keeps
// the existing grace and completeness behavior. Collaboration and failed
// submissions are decided before the probe runs, so they keep precedence
// here too.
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
	return reportCompleteForTask(sd, agent, report)
}

// reportWorkingFinalLine picks the stderr line naming why the stable report
// settled: the complete-report grace, or the report_working_max ceiling.
func reportWorkingFinalLine(complete bool) string {
	if complete {
		return "soho: wait: '%s' complete report stable for %ds while the terminal still shows working; treating the report as final\n"
	}
	return "soho: wait: '%s' wrote its report but its pane is still working after %ds; treating the report as final\n"
}
