package wait

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/gittree"
	"github.com/djalmajr/soho/internal/jsonjs"
	"github.com/djalmajr/soho/internal/platform"
)

const (
	// staleWarningHits is how many hits the one warning names.
	staleWarningHits = 5
	// staleTimedOut is the Total of an audit that its time limit ended. It has
	// no hits; only the metrics line says so.
	staleTimedOut = -1
)

// emitWithStaleValues emits the settled report's JSON line, with the
// stale_values field when the audit found leftovers, and then sends the one
// warning (SOH-893). The audit is read-only and advisory: it changes no
// status, verdict or exit code.
func emitWithStaleValues(emit func(*jsonjs.Object), sd, agent, report, text string, readOK bool, deadline time.Time, env platform.Env, cwd string, matches gittree.GuardOriginMatcher, line *jsonjs.Object) gittree.StaleValues {
	stale := settledStaleValues(sd, report, text, readOK, deadline, env, cwd, matches, line)
	emit(line)
	warnStaleValues(sd, agent, report, stale)
	return stale
}

// settledStaleValues runs the stale-value audit for one settled report and
// adds the stale_values field when it found leftovers. Any missing evidence,
// a read-only caller or an ended wait deadline is silent.
func settledStaleValues(sd, report, text string, readOK bool, deadline time.Time, env platform.Env, cwd string, matches gittree.GuardOriginMatcher, line *jsonjs.Object) gittree.StaleValues {
	if matches == nil || !readOK || core.Nowrite(env) {
		return gittree.StaleValues{}
	}
	remaining := deadline.Sub(platform.Now())
	if remaining <= 0 {
		return gittree.StaleValues{}
	}
	ctx, cancel := context.WithTimeout(context.Background(), remaining)
	defer cancel()
	sidecar := gittree.SidecarInspect(sd, report)
	if sidecar == "" {
		return gittree.StaleValues{}
	}
	stale, ok := gittree.AuditStaleValues(ctx, env, sidecar, cwd, text, matches)
	if stale.TimedOut {
		return gittree.StaleValues{Total: staleTimedOut}
	}
	if !ok || stale.Total == 0 || deadline.Sub(platform.Now()) <= 0 {
		return gittree.StaleValues{}
	}
	entries := make([]any, len(stale.Hits))
	for i, hit := range stale.Hits {
		entries[i] = jsonjs.O("path", stalePath(hit.Path), "line", hit.Line, "source", hit.Source, "from", stalePath(hit.From))
	}
	line.Set("stale_values", entries)
	return stale
}

// warnStaleValues sends the one warning of a report, once per report.
func warnStaleValues(sd, agent, report string, stale gittree.StaleValues) {
	if stale.Total <= 0 {
		return
	}
	const marker = "stale-values-warned"
	if prev, _ := readWaitFile(sd, agent, marker); prev == report {
		return
	}
	shown := stale.Hits[:min(len(stale.Hits), staleWarningHits)]
	parts := make([]string, len(shown))
	for i, hit := range shown {
		why := "that this change replaced at " + stalePath(hit.From)
		if hit.From == gittree.StaleFromReport {
			why = "that the report declares as changed"
		}
		parts[i] = fmt.Sprintf("%s:%d still has a text %s", stalePath(hit.Path), hit.Line, why)
	}
	more := ""
	if rest := stale.Total - len(shown); rest > 0 {
		more = fmt.Sprintf(" and %d more", rest)
	}
	sendWarning(fmt.Sprintf("report of '%s' leaves %d use(s) of an old value in files the change did not touch: %s%s. Update each one, or answer it in the report under ## Changed values or ## Sweep with a reason", agent, stale.Total, strings.Join(parts, "; "), more))
	writeWaitFile(sd, agent, marker, report+"\n")
}

// stalePath writes the unsafe characters of a path as Go escapes; every other
// path stays as it is.
func stalePath(path string) string {
	if !strings.ContainsFunc(path, gittree.UnsafeStaleRune) {
		return path
	}
	var out strings.Builder
	for _, r := range path {
		if gittree.UnsafeStaleRune(r) {
			out.WriteString(strings.Trim(strconv.QuoteRuneToASCII(r), "'"))
		} else {
			out.WriteRune(r)
		}
	}
	return out.String()
}
