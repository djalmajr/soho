package core

// report_forms.go holds the one shape check of the two approved state
// report forms of one report name: the flat reports/<name> directly under
// the session state dir, and the single additional state shape
// reports/<agent>/<name> under the expected worker's own directory. The
// nested directory is a caller-supplied agent identity, never a value read
// from the pointer: a pointer naming another worker's subdirectory matches
// no form built for the expected worker, so it authorizes no nested read.
// The nested form stays on the state branch (scratch reports are flat and
// no nested scratch form exists), and both forms keep the safe-component
// validation of every appended level.

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/djalmajr/soho/internal/platform"
)

// stateReportComponents is the approved reports-relative component chain of
// one report under the session root for the expected agent: the flat
// ["reports"] level and, for a safe nonempty agent, that agent's nested
// ["reports", agent] level. An empty or unsafe agent approves the flat form
// alone: a caller without an expected worker never authorizes a nested
// read.
func stateReportComponents(agent string) [][]string {
	levels := [][]string{{"reports"}}
	if platform.ValidStateComponent(agent) {
		levels = append(levels, []string{"reports", agent})
	}
	return levels
}

// ApprovedStateReportParent reports whether report names one approved state
// report path of the expected agent inside the session state dir sd: the
// flat sd/reports/<name>, or sd/reports/<agent>/<name> under the expected
// worker's own directory. This is the raw-path form of the SessionSource
// state-shape check for consumers that know only the session state dir
// (the restart-task brief derivation and the raw-CLI classifications); it
// performs no I/O and approves only the configured form, never a base alias.
func ApprovedStateReportParent(sd, agent, report string) bool {
	clean := filepath.Clean(report)
	name := filepath.Base(report)
	for _, level := range stateReportComponents(agent) {
		path := append(append([]string{sd}, level...), name)
		if clean == filepath.Join(path...) {
			return true
		}
	}
	return false
}

// pointerSep is the single-component separator of the nested form.
const pointerSep = string(filepath.Separator)

// ReportPointerForm classifies a last-report pointer value for one expected
// worker before any consumer follows it with a raw path read.
type ReportPointerForm int

const (
	// ReportPointerOther is a path the raw consumers keep handling exactly as
	// before the nested layout existed: the flat state report, an approved
	// scratch report, and any path outside the state reports tree (including
	// a relative or empty pointer, and a path that matches the state reports
	// tree in no form of this host's layout). The nested policy never reaches
	// these, so no historical behavior moves.
	ReportPointerOther ReportPointerForm = iota
	// ReportPointerOwnNested is the expected worker's own nested state form
	// under the configured or the canonical state root: the worker's own
	// single-level directory under the state reports dir, whose real
	// components are plain directories and whose existing final entry is a
	// regular file. An intermediate or final entry that is simply absent
	// still classifies here (the ordinary absence of a report not written
	// yet), so wait keeps waiting instead of treating the task as settled.
	ReportPointerOwnNested
	// ReportPointerRefused is a path inside the state reports tree that is
	// not the expected worker's own regular report: a nested directory of
	// another worker, a link at the agent directory or at the final report,
	// a non-directory intermediate, a nonregular final entry, or a deeper or
	// otherwise ambiguous path under the reports dir. A refused pointer
	// reaches no read, no listing and no completion decision.
	ReportPointerRefused
)

// ClassifyReportPointer decides, for the expected agent and before any read,
// which form the raw pointer report names inside the session state dir sd.
// The state root is checked in both its configured and its canonical
// (EvalSymlinks) form, so a host whose state dir sits behind a link applies
// the same nested policy whichever spelling dispatch recorded. The nested
// and ambiguous paths are decided by an Lstat walk of the real components
// against the state root: every intermediate must be a plain non-link
// directory and an existing final entry must be a regular non-link file, so
// neither a peer's nested report nor a planted link becomes eligible.
//
// This function is the raw-path companion of the source's confined
// observation. A raw consumer must not classify and then read the text
// through an unconstrained pathname: it either reads through a confined open
// (the SessionSource's bounded state reads) or accepts only the report's
// metadata, because a bare read of a classified path re-opens the component
// race the confined walk closes.
func ClassifyReportPointer(sd, agent, report string) ReportPointerForm {
	clean := filepath.Clean(report)
	for _, root := range stateRootForms(sd) {
		prefix := filepath.Join(root, "reports") + pointerSep
		rest, underReports := strings.CutPrefix(clean, prefix)
		if !underReports {
			continue
		}
		agentDir, final, deeper := strings.Cut(rest, pointerSep)
		if !deeper || strings.Contains(final, pointerSep) {
			// Flat under the reports dir (no agent component) is the
			// historical shape; anything deeper than the single nested level
			// is ambiguous and never eligible.
			if deeper {
				return ReportPointerRefused
			}
			return ReportPointerOther
		}
		// A single-level nested path: eligible only for the expected agent,
		// whose own name is a safe state component.
		if agent == "" || !platform.ValidStateComponent(agent) || agent != agentDir {
			return ReportPointerRefused
		}
		return classifyNestedComponents(root, agentDir, final)
	}
	return ReportPointerOther
}

// FollowReportPointer is the shared raw-path decision every wait, status,
// wake and command-path consumer applies to a pointer before trusting it:
// the pointer itself for every historical form and for the expected worker's
// eligible nested form, and the empty string (the absence every consumer
// already treats as "no report yet", never as done) for a refused one.
func FollowReportPointer(sd, agent, report string) string {
	if report != "" && ClassifyReportPointer(sd, agent, report) == ReportPointerRefused {
		return ""
	}
	return report
}

// stateRootForms is the configured state dir plus its canonical form when
// EvalSymlinks resolves the dir itself to another spelling.
func stateRootForms(sd string) []string {
	roots := []string{sd}
	if canon, err := filepath.EvalSymlinks(sd); err == nil && canon != sd {
		roots = append(roots, canon)
	}
	return roots
}

// classifyNestedComponents walks the worker's nested path against the state
// root with Lstat (never through a link): the reports dir and the agent dir
// must exist as plain directories, and the final entry is either absent (the
// ordinary absence) or a regular file.
func classifyNestedComponents(root, agentDir, final string) ReportPointerForm {
	reports := filepath.Join(root, "reports")
	for _, dir := range []string{reports, filepath.Join(reports, agentDir)} {
		info, err := os.Lstat(dir)
		if err != nil {
			if os.IsNotExist(err) {
				return ReportPointerOwnNested
			}
			return ReportPointerRefused
		}
		if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
			return ReportPointerRefused
		}
	}
	info, err := os.Lstat(filepath.Join(reports, agentDir, final))
	if err != nil {
		if os.IsNotExist(err) {
			return ReportPointerOwnNested
		}
		return ReportPointerRefused
	}
	if !info.Mode().IsRegular() {
		return ReportPointerRefused
	}
	return ReportPointerOwnNested
}

// NestedReportTextMax bounds one confined nested report text read: worker
// reports are small documents, and the bounded state text reads of the
// source and of the collaboration refuse an overlong file instead of
// truncating it (the collaboration's bounded state record uses the same
// 1 MiB bound). A longer report is refused, never partially read.
const NestedReportTextMax int64 = 1 << 20

// ReadNestedReportText is the confined text read of the expected agent's
// nested report: it opens the report through the session state dir without
// following a single link — the reports dir and the agent dir are each
// Lstat'd against their opened parent and only the very directory checked is
// kept (a component swapped for a link between the check and the open fails
// the identity comparison), the final entry must be a regular non-link file,
// and the bytes pass the same bounded, refuse-instead-of-truncate, text
// decoding the command's flat read applies. Absence is an os.ErrNotExist
// error, a refusal is a distinct error; classification alone never authorizes
// the read, this walk is the authorization.
func ReadNestedReportText(sd, agent, report string) (string, error) {
	if ClassifyReportPointer(sd, agent, report) != ReportPointerOwnNested {
		return "", os.ErrNotExist
	}
	root, err := os.OpenRoot(sd)
	if err != nil {
		return "", err
	}
	defer func() { _ = root.Close() }()
	dir := root
	for _, name := range []string{"reports", agent, filepath.Base(filepath.Clean(report))} {
		info, err := dir.Lstat(name)
		if err != nil {
			return "", err
		}
		last := name == filepath.Base(filepath.Clean(report))
		if last {
			if !info.Mode().IsRegular() {
				return "", errors.New("the nested report is not a regular file; links are not followed")
			}
		} else if !info.IsDir() {
			return "", errors.New("the nested report path is not a real directory; links are not followed")
		}
		if !last {
			next, err := dir.OpenRoot(name)
			if err != nil {
				return "", err
			}
			opened, err := next.Stat(".")
			if err != nil || !os.SameFile(info, opened) {
				_ = next.Close()
				return "", errors.New("the nested report path changed while it was being opened; links are not followed")
			}
			if dir != root {
				_ = dir.Close()
			}
			dir = next
			continue
		}
		f, err := dir.Open(name)
		if err != nil {
			return "", err
		}
		defer func() { _ = f.Close() }()
		opened, err := f.Stat()
		if err != nil || !os.SameFile(info, opened) {
			return "", errors.New("the nested report changed while it was being opened; links are not followed")
		}
		data, err := io.ReadAll(io.LimitReader(f, NestedReportTextMax+1))
		if err != nil {
			return "", err
		}
		if int64(len(data)) > NestedReportTextMax {
			return "", errors.New("the nested report is longer than the confined text limit")
		}
		return platform.DecodeText(data), nil
	}
	return "", os.ErrNotExist
}
