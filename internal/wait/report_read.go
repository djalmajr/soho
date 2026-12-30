package wait

// SOH-1017: a report that a non-observe settle already read is not pending
// work, even when its titles do not match the recorded role's final form
// (a Portuguese `Arquivos alterados` section, or `- Files changed: …` as a
// list item). The settle writes a mark in <state>/wait/ naming the report
// path and its identity; AlreadyCompleteReport answers from the mark before falling back to the final form, which
// stays the rule for a report nobody read. Release removes every
// <agent>.* file under wait/, so the mark ends with the worker like the
// other wait files; a new dispatch points at another path and a rewritten
// report has another identity, so both read as pending again. `soho accept`
// settles through the same wait, so an accepted report has the mark too; its
// own record names only a path and is not looked at here.

import (
	"encoding/hex"
	"strings"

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
// the form, or when the role declares none. A missing review header has its
// own warning (HeaderWarnings), so it is not said twice here.
func finalFormWarning(agent, role, text string) (string, bool) {
	switch reportShapes[role] {
	case shapeFilesChanged:
		if hasFilesChangedHeading(text) {
			return "", false
		}
		return "report of '" + agent + "' has no \"## Files changed\" section; the role requires that exact title", true
	case shapeValidationLine:
		if _, ok := reportscan.ValidationLine(text); ok {
			return "", false
		}
		return "report of '" + agent + "' has no validation line; the role requires that exact line", true
	}
	return "", false
}
