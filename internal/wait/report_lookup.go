package wait

// SOH-538: the report lookup for wait's poll loop. A worker that wrote its
// report under a different name — its own stamp instead of the one the
// dispatch published in the pointer — left wait at settled-no-report while
// the answer sat one directory entry away. The rules the lookup honors: a
// renamed report is accepted only inside the expected report's own
// directory, only when its mtime is strictly newer than the pointer's
// (dispatch writes the pointer before it sends, so the pointer's mtime is
// the dispatch instant), and only when exactly one candidate qualifies.
// The expected report always wins, the pointer is never rewritten here, and
// another worker's or another task's file is never picked: candidates must
// carry the worker's own "<agent>-" name prefix.

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/platform"
)

// resolveRenamedReport returns the report path wait should observe and the
// warning to print for this pass. The warning is once per state dir, agent
// and path pair (core.WarnOnce); the resolution itself repeats on every
// pass, so a marker never hides a still-true substitution.
func resolveRenamedReport(sd, agent, report string, env platform.Env) (string, string) {
	if report == "" {
		return report, ""
	}
	// SOH-690: a candidate must also carry a dispatch-shaped name —
	// "<agent>-<stamp>.md" (stamp YYYYMMDDTHHMMSS, core.NowStamp), optionally
	// with the collision counter dispatch appends ("-2", "-3", …,
	// dispatch.DispatchPairSuffix) between the stamp and ".md". Sidecar files
	// such as "<report stem>.probe.x.md" never qualify, so a probe saved
	// beside a not-yet-written report can no longer settle wait.
	//
	// SOH-560: the pointer is decided before anything is listed or selected
	// within its directory: a nested shape that is not the expected worker's
	// own never has its directory listed, and the lookup reports the ordinary
	// absence instead of searching a peer's (or a linked) directory.
	nested := core.ClassifyReportPointer(sd, agent, report) == core.ReportPointerOwnNested
	if !nested && core.FollowReportPointer(sd, agent, report) == "" {
		return "", ""
	}
	if reportNonEmpty(sd, agent, report) {
		return report, ""
	}
	pointer := core.LastReportPath(sd, agent)
	dispatched, err := os.Stat(pointer)
	if err != nil {
		return report, ""
	}
	dir := filepath.Dir(report)
	entries, err := os.ReadDir(dir)
	if err != nil {
		return report, ""
	}
	candidates := []string{}
	for _, entry := range entries {
		name := entry.Name()
		if !isRenamedReportName(name, agent) {
			continue
		}
		if !entry.Type().IsRegular() {
			// SOH-555: a candidate must be a real regular file whether the
			// lookup is nested or not: the directory entry's own type
			// (Lstat semantics, never following the link) keeps a planted
			// link — live or broken — out of the reports folder.
			continue
		}
		path := filepath.Join(dir, name)
		if path == report {
			continue
		}
		info, err := core.StatReport(sd, agent, path)
		if err != nil || !info.Mode().IsRegular() || info.Size() == 0 {
			continue
		}
		if !info.ModTime().After(dispatched.ModTime()) {
			continue
		}
		candidates = append(candidates, path)
	}
	switch len(candidates) {
	case 0:
		return report, ""
	case 1:
		found := candidates[0]
		warn := ""
		core.WarnOnce("wait-report-renamed:"+agent+":"+report+":"+found, func() string { return sd }, env, false, func() {
			warn = "the report of '" + agent + "' was written to " + found + " instead of the dispatched " + report + "; wait follows the file that is there"
		})
		return found, warn
	default:
		warn := ""
		core.WarnOnce("wait-report-ambiguous:"+agent+":"+report+":"+strings.Join(candidates, "\n"), func() string { return sd }, env, false, func() {
			warn = "the report of '" + agent + "' is missing and " + strconv.Itoa(len(candidates)) + " reports written after the dispatch stand in " + dir + " beside the dispatched " + report + "; wait keeps waiting for the dispatched report"
		})
		return report, warn
	}
}

// isRenamedReportName reports whether name is exactly the shape dispatch
// builds for a report of agent: "<agent>-<stamp>.md", where <stamp> is
// core.NowStamp's "20060102T150405" layout and the only permitted suffix
// is the collision counter DispatchPairSuffix appends ("-2", "-3", …).
// Anything else — a probe sidecar ("<stem>.probe.x.md"), a notes file, a
// "-draft" suffix — is never a renamed report. The stamp must also parse
// as a real instant, so digit strings that only look like a date fail.
func isRenamedReportName(name, agent string) bool {
	rest, ok := strings.CutPrefix(name, agent+"-")
	if !ok {
		return false
	}
	stem, ok := strings.CutSuffix(rest, ".md")
	if !ok {
		return false
	}
	stamp := stem
	if len(stem) > 15 {
		// A collision counter may follow the 15-byte stamp: "-<digits>".
		if stem[15] != '-' {
			return false
		}
		suffix := stem[16:]
		if suffix == "" {
			return false
		}
		for _, r := range suffix {
			if r < '0' || r > '9' {
				return false
			}
		}
		stamp = stem[:15]
	}
	if len(stamp) != 15 || stamp[8] != 'T' {
		return false
	}
	_, err := time.Parse("20060102T150405", stamp)
	return err == nil
}

// CurrentReport is the report that a settle of agent reads now, found as the
// wait finds it and without a warning: the recorded path, the protected mirror
// when a scratch report is gone, and the renamed form. "" when there is none.
func CurrentReport(sd, agent string, ctx *core.Config, env platform.Env, cwd string) string {
	report := core.FollowReportPointer(sd, agent, core.LastReport(sd, agent))
	if core.RosterLine(sd, agent) == "" {
		if complete, ok := completeTaskReportForMissingRoster(sd, agent); ok {
			report = complete
		}
	}
	if report == "" {
		return ""
	}
	return ResolveRenamedReport(sd, agent, observeReport(sd, agent, report, ctx, env, cwd), env)
}

// ResolveRenamedReport is the read-only form of resolveRenamedReport for
// the inspection-path consumers (accept's pre-check through
// InspectAgentStatus, doctor's done-open check): it returns the exact
// path wait's poll loop resolves — the pointer report when it is
// present and eligible, the single newer stamp candidate when the
// pointer report is missing or empty, the pointer report unchanged
// when no candidate qualifies or several do, and "" for an ineligible
// pointer — without emitting the warning or writing its once-marker:
// the lookup runs under a NOWRITE clone, so WarnOnce never creates the
// warned/ directory and the computed warning is discarded. Wait's
// command loop keeps calling resolveRenamedReport directly for the
// warning it prints; there is one resolution rule, not two.
func ResolveRenamedReport(sd, agent, report string, env platform.Env) string {
	readEnv := env.Clone()
	readEnv["SOHO_NOWRITE"] = "1"
	resolved, _ := resolveRenamedReport(sd, agent, report, readEnv)
	return resolved
}
