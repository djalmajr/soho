package wait

// Settle-time warnings of SOH-544 (leftover registered processes),
// SOH-44 (backticked file:line citations) and SOH-539 (blocked-by-scope
// markers naming an owned file). Pure builders like report_warnings.go:
// they format strings and read only what their arguments hand them (the
// registry rows, the report text, one worktree root); gating and output
// stay with wait's settle path.

import (
	"bufio"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/reportscan"
)

// Warning kinds of the settle-time leftover-process, citation and
// blocked-by-scope-owned warnings (SOH-544, SOH-44, SOH-539). All three
// are warnings only: none carries a marker and none changes a status or
// an exit code.
const (
	WarningLiveProcess  = "live-process"
	WarningCitation     = "citation"
	WarningBlockedOwned = "blocked-by-scope-owned"
)

// LiveRegisteredProcWarnings builds one warning per registry row the
// worker (agent) registered and that the registry's identity check
// (core.ProcRowState: pid, start time, with the name the command line
// never contributed) still reads as running. A gone, reused or unreadable
// pid is silent — a reused pid is never named, so a later process behind
// it is never blamed. The warning names the pid and the command name
// only (the first field of the stored name, never an argument list) and
// the `soho procs stop <pid>` hint; it signals nothing and reads no
// process beyond the registry rows given.
func LiveRegisteredProcWarnings(agent string, rows []core.ProcRow, env platform.Env) []ReportWarning {
	out := []ReportWarning{}
	for _, row := range rows {
		if row.Owner != agent || core.ProcRowState(row, env) != "running" {
			continue
		}
		name := procWarningName(row.Name)
		out = append(out, ReportWarning{WarningLiveProcess, fmt.Sprintf("report of '%s' leaves registered process %d (%s) still running: stop it with 'soho procs stop %d'", agent, row.Pid, name, row.Pid)})
	}
	return out
}

// procWarningName reduces a registry name to the command name only: the
// first whitespace-separated field, cut at the last path separator.
func procWarningName(name string) string {
	fields := strings.Fields(name)
	if len(fields) == 0 {
		return "process"
	}
	base := fields[0]
	if at := strings.LastIndexAny(base, "/\\"); at >= 0 {
		base = base[at+1:]
	}
	if base == "" || base == "." {
		return "process"
	}
	return base
}

// CitationWarnings checks every backticked `path:line` or
// `path:start-end` claim of a report (reportscan.Citations) against the
// worktree at root: a path that is not a file there, or a span past the
// file's end, earns one warning naming the citation. Citations inside
// fenced code and paths outside the worktree never reach the check, and
// every read stays inside root (an os.Root handle plus the parser's
// tree-relative path rule), so hostile report text cannot read outside
// it. An unreadable root abstains silently, like the evidence audit's
// not-checked.
func CitationWarnings(agent, text, root string) []ReportWarning {
	citations := reportscan.Citations(text)
	if len(citations) == 0 || root == "" {
		return []ReportWarning{}
	}
	handle, err := os.OpenRoot(root)
	if err != nil {
		return []ReportWarning{}
	}
	defer func() { _ = handle.Close() }()
	out := []ReportWarning{}
	for _, cit := range citations {
		lines, regular, ok := citationFileLines(handle, cit.Path)
		if !ok || !regular {
			out = append(out, ReportWarning{WarningCitation, fmt.Sprintf("report of '%s' cites `%s`, but that is not a file in the worktree", agent, cit.Raw)})
			continue
		}
		if cit.End > lines {
			out = append(out, ReportWarning{WarningCitation, fmt.Sprintf("report of '%s' cites `%s`, but line %d is past the end of '%s' (%d lines)", agent, cit.Raw, cit.End, cit.Path, lines)})
		}
	}
	return out
}

// citationFileLines counts the lines of one tree-relative file through
// the worktree root handle, without following anything outside it. ok is
// false when the entry cannot be opened; regular reports whether it is a
// regular file.
func citationFileLines(root *os.Root, name string) (lines int, regular, ok bool) {
	f, err := root.Open(filepath.FromSlash(name))
	if err != nil {
		return 0, false, false
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return 0, false, true
	}
	reader := bufio.NewReader(f)
	var last byte
	for {
		chunk, readErr := reader.ReadBytes('\n')
		if len(chunk) > 0 {
			lines += strings.Count(string(chunk), "\n")
			last = chunk[len(chunk)-1]
		}
		if readErr == io.EOF {
			break
		}
		if readErr != nil {
			return 0, false, false
		}
	}
	if last != 0 && last != '\n' {
		lines++
	}
	return lines, true, true
}

// OwnedFilesFromBrief reads the brief's `## Owned files` section: one
// pattern per bullet (backticks dropped, the first token taken), in
// brief order. A pattern is a file, a directory prefix or a glob, matched
// by MatchOwnedFile. Fenced examples do not count.
func OwnedFilesFromBrief(body string) []string {
	out := []string{}
	inSection := false
	fence := ""
	for _, raw := range strings.Split(body, "\n") {
		if fence != "" {
			if close := metricsFenceClose.FindStringSubmatch(raw); close != nil && close[1][0] == fence[0] && len(close[1]) >= len(fence) {
				fence = ""
			}
			continue
		}
		if open := metricsFenceOpen.FindStringSubmatch(raw); open != nil {
			fence = open[1]
			continue
		}
		trim := strings.TrimSpace(raw)
		if strings.HasPrefix(trim, "## ") {
			inSection = trim == "## Owned files"
			continue
		}
		if strings.HasPrefix(trim, "# ") {
			inSection = false
			continue
		}
		if !inSection || trim == "" {
			continue
		}
		entry := strings.TrimSpace(strings.TrimPrefix(strings.TrimPrefix(trim, "- "), "* "))
		fields := strings.Fields(entry)
		if len(fields) == 0 {
			continue
		}
		pattern := strings.Trim(fields[0], "`")
		if pattern != "" {
			out = append(out, pattern)
		}
	}
	return out
}

// MatchOwnedFile reports whether file (a slash-separated tree-relative
// path) is covered by one Owned files pattern: an exact file, a glob, or
// a directory given with or without its trailing slash.
func MatchOwnedFile(file, pattern string) bool {
	pattern = strings.TrimSuffix(filepath.ToSlash(pattern), "/")
	if pattern == "" {
		return false
	}
	if strings.ContainsAny(pattern, "*?[") {
		if ok, err := path.Match(pattern, file); err == nil && ok {
			return true
		}
		return strings.HasPrefix(file, pattern+"/")
	}
	return file == pattern || strings.HasPrefix(file, pattern+"/")
}

// BlockedOwnedWarnings builds one warning per blocked-by-scope marker
// whose file the brief lists in Owned files: the worker had permission
// to edit it, so the block needs the evidence a scope refusal requires.
// A marker naming a file outside Owned files warns nothing here.
func BlockedOwnedWarnings(agent, text string, owned []string) []ReportWarning {
	out := []ReportWarning{}
	if len(owned) == 0 {
		return out
	}
	for _, file := range reportscan.BlockedByScopeFiles(text) {
		for _, pattern := range owned {
			if MatchOwnedFile(file, pattern) {
				out = append(out, ReportWarning{WarningBlockedOwned, fmt.Sprintf("report of '%s' marks '%s' blocked by scope, but that file is in the brief's Owned files: the worker had permission to edit it", agent, file)})
				break
			}
		}
	}
	return out
}
