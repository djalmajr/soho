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

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/platform"
)

// resolveRenamedReport returns the report path wait should observe and the
// warning to print for this pass. The warning is once per state dir, agent
// and path pair (core.WarnOnce); the resolution itself repeats on every
// pass, so a marker never hides a still-true substitution.
func resolveRenamedReport(sd, agent, report string, env platform.Env) (string, string) {
	if report == "" || reportNonEmpty(report) {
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
	prefix := agent + "-"
	candidates := []string{}
	for _, entry := range entries {
		name := entry.Name()
		if !strings.HasPrefix(name, prefix) || !strings.HasSuffix(name, ".md") {
			continue
		}
		path := filepath.Join(dir, name)
		if path == report {
			continue
		}
		info, err := os.Stat(path)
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
