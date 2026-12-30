package wait

// SOH-1017: a report that a non-observe settle already read is not pending
// work, even when its titles do not match the recorded role's final form
// (a Portuguese `Arquivos alterados` section, or `- Files changed: …` as a
// list item). The settle writes a mark in <state>/wait/ naming the report
// path and its identity; AlreadyCompleteReport answers from the mark (or
// from an acceptance record) before falling back to the final form, which
// stays the rule for a report nobody read. Release removes every
// <agent>.* file under wait/, so the mark ends with the worker like the
// other wait files; a new dispatch points at another path and a rewritten
// report has another identity, so both read as pending again.

import (
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/reportscan"
)

// reportReadMarker is the wait file the settle of a done report writes:
// the report path, a tab, and its ReportIdentity. The atomic rename of
// writeWaitFile is enough when two waits settle the same report at once.
const reportReadMarker = "report-read"

// markReportRead records that a non-observe settle read report. A report
// that cannot be read, is empty or is a .part staging file is never read.
// A report rewritten after the settle read text gets no mark: the file is
// read again after its identity is taken, and any other text means that
// nobody read what is there now, so the agent stays pending.
func markReportRead(sd, agent, report, text string) bool {
	if report == "" || strings.HasSuffix(report, ".part") || text == "" {
		return false
	}
	id, ok := ReportIdentity(sd, agent, report)
	if !ok {
		return false
	}
	if now, err := core.ReadReportText(sd, agent, report); err != nil || now != text {
		return false
	}
	writeWaitFile(sd, agent, reportReadMarker, report+"\t"+id+"\n")
	return true
}

// reportReadMarked reports whether the mark names report with its present
// identity. A malformed mark — not exactly one tab, an empty field, a
// non-SHA-256 identity — counts as absent, as does a report that cannot
// be read now.
func reportReadMarked(sd, agent, report string) bool {
	raw, ok := readWaitFile(sd, agent, reportReadMarker)
	if !ok || report == "" {
		return false
	}
	parts := strings.Split(raw, "\t")
	if len(parts) != 2 || parts[0] != report || parts[1] == "" {
		return false
	}
	if _, err := hex.DecodeString(parts[1]); err != nil || len(parts[1]) != 64 {
		return false
	}
	id, ok := ReportIdentity(sd, agent, report)
	return ok && id == parts[1]
}

// acceptedReportNames reports whether <state>/accepted/<agent> names
// report: the record's first tab-separated field is the settled report
// path and its second field is the RFC3339 acceptance time. A malformed
// record counts as absent.
func acceptedReportNames(sd, agent, report string) bool {
	if report == "" {
		return false
	}
	raw, err := os.ReadFile(filepath.Join(sd, "accepted", agent))
	if err != nil {
		return false
	}
	line := strings.TrimSuffix(string(raw), "\n")
	if strings.ContainsAny(line, "\r\n") {
		return false
	}
	parts := strings.Split(line, "\t")
	if len(parts) < 2 || parts[0] != report {
		return false
	}
	_, parseErr := time.Parse(time.RFC3339, parts[1])
	return parseErr == nil
}

// reportAlreadyRead reports whether report was already read: the settle
// mark names it with its present identity, or an acceptance record names
// its path. The present report is the one the caller resolved as the
// current report, so a scratch report read from its protected mirror and
// a renamed report both answer from the path the settle marked.
func reportAlreadyRead(sd, agent, report string) bool {
	return reportReadMarked(sd, agent, report) || acceptedReportNames(sd, agent, report)
}

// ReportWithoutFinalForm reports whether report has text, its recorded
// role declares a final form, and the text does not hold it. An unreadable
// or empty report, a .part, and a role with no declared shape answer
// false: the Stop hook keeps its present sentence for those.
func ReportWithoutFinalForm(sd, agent, report string) bool {
	if report == "" || strings.HasSuffix(report, ".part") {
		return false
	}
	text, err := core.ReadReportText(sd, agent, report)
	if err != nil || text == "" {
		return false
	}
	role := TaskRole(sd, agent)
	if reportShapes[role] == shapeNone {
		return false
	}
	return !reportIsComplete(role, text)
}

// finalFormWarning names the missing final form of a settled report of a
// role that declares one. The second result is false when the report holds
// the form, or when the role declares none.
func finalFormWarning(agent, role, text string) (string, bool) {
	switch reportShapes[role] {
	case shapeFilesChanged:
		if hasFilesChangedHeading(text) {
			return "", false
		}
		return "report of '" + agent + "' has no \"## Files changed\" section; the role requires that exact title", true
	case shapeReviewHeader:
		if reportscan.ReviewHeader(text) != nil {
			return "", false
		}
		return "report of '" + agent + "' has no review header on its first line; the role requires that exact first line", true
	case shapeValidationLine:
		if _, ok := reportscan.ValidationLine(text); reportscan.ReviewHeader(text) != nil && ok {
			return "", false
		}
		return "report of '" + agent + "' has no validation line; the role requires that exact line", true
	}
	return "", false
}
