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
	"sort"
	"strings"
	"time"
	"unicode"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/gittree"
	"github.com/djalmajr/soho/internal/jsonjs"
	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/reportscan"
	"github.com/djalmajr/soho/internal/text"
)

// Warning kinds of the settle-time leftover-process, citation and
// blocked-by-scope-owned warnings (SOH-544, SOH-44, SOH-539). All three
// are warnings only: none carries a marker and none changes a status or
// an exit code.
const (
	WarningLiveProcess    = "live-process"
	WarningCitation       = "citation"
	WarningBlockedOwned   = "blocked-by-scope-owned"
	WarningCopyEvidence   = "copy-evidence"
	WarningWorktreeEscape = "worktree-escape"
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
	return LiveRegisteredProcWarningsForPane(agent, "", rows, env)
}

// LiveRegisteredProcWarningsForPane is LiveRegisteredProcWarnings with
// the worker's roster pane: an ownerless row (Owner "-") whose pane is
// the worker's pane counts as the worker's, exactly as `procs stop`
// attributes it by pane. An ownerless row of another pane, a dead or a
// reused pid stays silent.
func LiveRegisteredProcWarningsForPane(agent, pane string, rows []core.ProcRow, env platform.Env) []ReportWarning {
	out := []ReportWarning{}
	for _, row := range rows {
		owned := row.Owner == agent || (row.Owner == "-" && pane != "" && row.Pane != "-" && row.Pane == pane)
		if !owned || core.ProcRowState(row, env) != "running" {
			continue
		}
		name := procWarningName(row.Name)
		out = append(out, ReportWarning{WarningLiveProcess, fmt.Sprintf("report of '%s' leaves registered process %d (%s) still running: stop it with 'soho procs stop %d'", agent, row.Pid, name, row.Pid)})
	}
	return out
}

// MergeProcRows joins the registry rows with the still-queued
// registrations of the same state dir, in registry order first. Rows
// are deduplicated by the canonical process key (pid + start time,
// core.ProcRow.Key): a queue row and a registry row for the same
// process merge into one, keeping the richer row (the same pid with a
// different start time stays a second process). The merged row keeps
// the position of its first occurrence. On equal richness the first
// row (the registry row, in this order) is kept, but its empty
// Owner/Pane/Created are filled from the other row, so no attribution
// the other row carries is lost.
func MergeProcRows(registered, queued []core.ProcRow) []core.ProcRow {
	out := []core.ProcRow{}
	indexByKey := map[string]int{}
	for _, row := range append(append([]core.ProcRow{}, registered...), queued...) {
		if at, seen := indexByKey[row.Key()]; seen {
			when, kept := procRowRichness(row), procRowRichness(out[at])
			switch {
			case when > kept:
				out[at] = row
			case when == kept:
				out[at].Owner = fillProcField(out[at].Owner, row.Owner)
				out[at].Pane = fillProcField(out[at].Pane, row.Pane)
				out[at].Created = fillProcField(out[at].Created, row.Created)
			}
			continue
		}
		indexByKey[row.Key()] = len(out)
		out = append(out, row)
	}
	return out
}

// procRowRichness counts the populated fields that can differ between
// two rows for the same process: name, owner, pane and creation time,
// where "" and "-" (the registry's absent markers) count as missing.
// Pid and start time are the shared key and never differ here.
func procRowRichness(row core.ProcRow) int {
	rich := 0
	for _, field := range []string{row.Name, row.Owner, row.Pane, row.Created} {
		if field != "" && field != "-" {
			rich++
		}
	}
	return rich
}

// fillProcField returns fill when kept counts as missing ("" or the
// registry's "-" absent marker, as in procRowRichness) and fill is
// populated; otherwise it keeps kept.
func fillProcField(kept, fill string) string {
	if (kept == "" || kept == "-") && fill != "" && fill != "-" {
		return fill
	}
	return kept
}

// settledWorkspaceID is the workspace id of a settled state dir,
// taken from recorded data only: a state dir is the state root joined
// with the workspace id (core.StateDirPath), so its last element is
// that id. Settlement must not resolve it through the transport (an
// hc `get` on the caller terminal): the settle path makes exactly the
// transport calls the poll loop made before it, and this read adds
// none. A last element that is not a clean component yields "" and
// the still-queued rows stay unread, as when no id is known.
func settledWorkspaceID(sd string) string {
	id := filepath.Base(sd)
	if id == "" || id == "." || id == ".." || id == string(filepath.Separator) {
		return ""
	}
	return id
}

// SettledLiveProcWarnings reads the worker's registrations at
// settlement: the registry rows plus any registration still in the
// pending queue for this state dir (read-only, with the same identity
// check), attributed by owner or, for an ownerless row, by the worker's
// roster pane. It writes nothing and signals nothing.
func SettledLiveProcWarnings(agent, pane, stateDir, workspaceID string, env platform.Env) []ReportWarning {
	rows, err := core.ReadProcs(stateDir)
	if err != nil {
		return []ReportWarning{}
	}
	if workspaceID != "" {
		rows = MergeProcRows(rows, core.PendingProcsFor(stateDir, workspaceID, env))
	}
	return LiveRegisteredProcWarningsForPane(agent, pane, rows, env)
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
// file's end, earns one warning naming the citation. A citation that is
// not a file at the worktree root is first tried against the resolution
// bases (SOH-783 item 2): the caller-supplied base paths — the brief's
// Owned files — and the report's own Files changed paths, each standing
// for its directory and every directory above it up to the root, so a
// subpackage-relative claim (`tests/foo.ts:12` from a report inside
// packages/ui-races) does not warn when a base resolves it. The
// warning stands only when no base resolves the citation. SOH-804:
// a citation that no base resolves is then matched against the
// worktree's tracked files — one `git ls-files` per call
// (gittree.TrackedFiles: argv only, a timeout and the cleaned Git
// environment, never one per citation, and no argument derived from
// the report): a unique suffix match (the tracked path equals the
// citation path or ends with `/` + it) resolves the citation and keeps
// the span check against the resolved file, two or more matches earn
// one ambiguity warning naming up to 3 candidates, and zero keep the
// warning. A citation that is not a regular file at the worktree root is
// then skipped entirely when it sits under a `node_modules` component or
// is elided with a leading `…/` or `.../` (SOH-804 correction F1: the
// skip applies only after the direct root lookup has failed, so a real
// tracked file under those shapes keeps every check it had). A failing
// `git ls-files` behaves as today: the warning stands, never a crash,
// and the failed listing is cached for the rest of the call
// (correction F2: at most one listing attempt per call, success or
// failure). Citations
// inside fenced code and paths outside the worktree never reach the
// check, and every read stays inside root (an os.Root handle plus the
// parser's tree-relative path rule and the bases' own validation), so
// hostile report text cannot read outside it. An unreadable root
// abstains silently, like the evidence audit's not-checked.
func CitationWarnings(agent, text, root string, bases ...string) []ReportWarning {
	citations := reportscan.Citations(text)
	if len(citations) == 0 || root == "" {
		return []ReportWarning{}
	}
	handle, err := os.OpenRoot(root)
	if err != nil {
		return []ReportWarning{}
	}
	defer func() { _ = handle.Close() }()
	resolvers := citationResolutionBases(text, bases)
	tracked := citationTrackedIndex{root: root}
	out := []ReportWarning{}
	for _, cit := range citations {
		lines, regular, ok := citationFileLines(handle, cit.Path)
		if !ok || !regular {
			// SOH-804 correction F1: the skip rules (dependency
			// trees, elided prefixes) apply only after the direct
			// root lookup has failed to resolve a regular file —
			// a real file under node_modules/ or under a literal
			// `…/` or `.../` component keeps its checks above.
			if citationSkipped(cit.Path) {
				continue
			}
			// An extensionless token that resolves to no file and
			// carries no dot or slash (localhost:8080, host:22) is
			// not a citation claim; one that does resolve was
			// checked above, so only path-shaped tokens warn.
			if !strings.Contains(cit.Path, ".") && !strings.Contains(cit.Path, "/") {
				continue
			}
			// SOH-783 item 2: a subpackage-relative claim resolves
			// against the bases before the warning stands. A resolved
			// citation keeps the baseline's span check (SOH-783
			// correction F3): the resolved file's length bounds it
			// like a root hit's, so a span past its end warns as at
			// the baseline.
			if resolved, inBase := citationResolvesInBase(handle, cit.Path, resolvers); inBase {
				if baseLines, baseRegular, baseOK := citationFileLines(handle, resolved); baseOK && baseRegular && cit.End > baseLines {
					out = append(out, ReportWarning{WarningCitation, fmt.Sprintf("report of '%s' cites `%s`, but line %d is past the end of '%s' (%d lines)", agent, cit.Raw, cit.End, resolved, baseLines)})
				}
				continue
			}
			// SOH-804: a bare base name or a subdirectory-relative
			// claim that no base resolves is matched against the
			// tracked files by unique suffix; the tracked listing is
			// read once per call and abstains when git fails.
			if files, listed := tracked.load(); listed {
				switch matches := citationSuffixMatches(files, cit.Path); {
				case len(matches) > 1:
					out = append(out, ReportWarning{WarningCitation, fmt.Sprintf("report of '%s' cites `%s`, which matches several files in the worktree (%s)", agent, cit.Raw, citationCandidatePreview(matches))})
					continue
				case len(matches) == 1:
					resolved := matches[0]
					sLines, sRegular, sOK := citationFileLines(handle, resolved)
					switch {
					case !sOK || !sRegular:
						// Listed but gone or unreadable at read time:
						// today's warning, never a crash.
						out = append(out, ReportWarning{WarningCitation, fmt.Sprintf("report of '%s' cites `%s`, but that is not a file in the worktree", agent, cit.Raw)})
					case cit.End > sLines:
						out = append(out, ReportWarning{WarningCitation, fmt.Sprintf("report of '%s' cites `%s`, but line %d is past the end of '%s' (%d lines)", agent, cit.Raw, cit.End, resolved, sLines)})
					}
					continue
				}
			}
			out = append(out, ReportWarning{WarningCitation, fmt.Sprintf("report of '%s' cites `%s`, but that is not a file in the worktree", agent, cit.Raw)})
			continue
		}
		if cit.End > lines {
			out = append(out, ReportWarning{WarningCitation, fmt.Sprintf("report of '%s' cites `%s`, but line %d is past the end of '%s' (%d lines)", agent, cit.Raw, cit.End, cit.Path, lines)})
		}
	}
	return out
}

// citationResolutionBases returns the directories a citation that is not
// a file at the worktree root is tried against, in order (SOH-783
// item 2): the directories of the caller-supplied base paths (the brief's
// Owned files), then those of the report's Files changed paths. Each
// base path contributes its own directory and every directory above it
// up to the worktree root ("."), a base given with a trailing separator
// standing for itself as well, and duplicates are removed in first-seen
// order. A base path that is not a clean tree-relative path (an escape,
// an absolute path, a control character, a ".git" component) is dropped,
// so no base can redirect a lookup outside the worktree root.
func citationResolutionBases(text string, supplied []string) []string {
	out := []string{}
	seen := map[string]bool{}
	addPath := func(entry string) {
		entry = stripCitedLineTail(strings.TrimSpace(entry))
		self := strings.HasSuffix(entry, "/")
		if self {
			entry = strings.TrimSuffix(entry, "/")
		}
		if !citationBaseEntryValid(entry) {
			return
		}
		dirs := []string{}
		if self {
			dirs = append(dirs, entry)
		}
		for dir := path.Dir(entry); ; {
			dirs = append(dirs, dir)
			if dir == "." {
				break
			}
			parent := path.Dir(dir)
			if parent == dir {
				break
			}
			dir = parent
		}
		for _, dir := range dirs {
			if !seen[dir] {
				seen[dir] = true
				out = append(out, dir)
			}
		}
	}
	for _, entry := range supplied {
		addPath(entry)
	}
	for _, entry := range citationFilesChangedPaths(text) {
		addPath(entry)
	}
	return out
}

// citationBaseEntryValid reports whether entry is a clean tree-relative
// path usable as a citation resolution base (SOH-783 item 2): no leading
// slash, no backslash, no colon and no control character, and no empty,
// ".", ".." or ".git" component — the citation parser's own rule, so a
// hostile base can never redirect a lookup outside the worktree root.
func citationBaseEntryValid(entry string) bool {
	if entry == "" || strings.HasPrefix(entry, "/") || strings.ContainsAny(entry, "\\:") {
		return false
	}
	if strings.IndexFunc(entry, unicode.IsControl) >= 0 {
		return false
	}
	for _, component := range strings.Split(entry, "/") {
		if component == "" || component == "." || component == ".." || strings.EqualFold(component, ".git") {
			return false
		}
	}
	return true
}

// citationFilesChangedPaths returns the backticked paths of the report's
// Files changed sections, in report order (SOH-783 item 2): the section
// opens on an ATX heading (one to three `#`, then a space) whose
// normalized title starts with "files changed" — the report contract's
// `## Files changed` list — and closes on any heading of the same or a
// lower level; a deeper heading inside is structure, and its lines still
// belong to the section. Fenced code does not count. Each backticked
// token of a section line becomes a path with a trailing `:<line>` or
// `:<start>-<end>` citation tail dropped; entries that are not clean
// tree-relative paths are dropped by the base validation.
func citationFilesChangedPaths(text string) []string {
	out := []string{}
	inSection := false
	sectionLevel := 0
	fence := ""
	for _, raw := range strings.Split(text, "\n") {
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
		if level, changed := filesChangedHeading(trim); changed {
			inSection, sectionLevel = true, level
			continue
		} else if level > 0 && inSection && level <= sectionLevel {
			inSection = false
			continue
		}
		if !inSection || trim == "" {
			continue
		}
		if lvl, _ := filesChangedHeading(trim); lvl > 0 {
			continue
		}
		for i, segment := range strings.Split(trim, "`") {
			if i%2 == 0 {
				continue
			}
			if token := strings.TrimSpace(segment); token != "" {
				out = append(out, token)
			}
		}
	}
	return out
}

// filesChangedHeading reports whether trim is an ATX heading (one to
// three `#`, then a space) whose normalized title starts with "files
// changed", and its level — the section rule the report contract's
// `## Files changed` list uses.
func filesChangedHeading(trim string) (int, bool) {
	level := 0
	for level < len(trim) && level < 4 && trim[level] == '#' {
		level++
	}
	if level < 1 || level > 3 || level >= len(trim) || trim[level] != ' ' {
		return 0, false
	}
	title := strings.TrimSpace(strings.TrimRight(trim[level:], "# \t"))
	normalized := text.StripMarksNFD(text.JSLower(title))
	return level, strings.HasPrefix(normalized, "files changed")
}

// citationResolvesInBase reports the tree-relative path under which name
// resolves to a regular file under one of the base directories through
// the same root handle (SOH-783 item 2), in base order; ok is false when
// no base resolves it. The resolved path lets the caller keep the
// baseline's span check on a base-resolved citation (SOH-783 correction
// F3). Every base is a validated tree-relative directory, so the lookup
// stays inside the worktree like every other read here.
func citationResolvesInBase(root *os.Root, name string, bases []string) (string, bool) {
	for _, base := range bases {
		joined := name
		if base != "." {
			joined = base + "/" + name
		}
		f, err := root.Open(filepath.FromSlash(joined))
		if err != nil {
			continue
		}
		regular := false
		if info, statErr := f.Stat(); statErr == nil {
			regular = info.Mode().IsRegular()
		}
		_ = f.Close()
		if regular {
			return joined, true
		}
	}
	return "", false
}

// citationTrackedIndex is the once-per-call lazy index of the worktree's
// tracked files (SOH-804): the first suffix lookup lists the tree with
// gittree.TrackedFiles (`git ls-files`, argv only, a timeout and the
// cleaned Git environment), and every later lookup of the same call
// reuses it. The attempt is cached whether it succeeded or failed
// (SOH-804 correction F2): when git cannot list the tree the index stays
// empty and listed is false, so resolution abstains, the caller keeps
// today's warning, and a later unresolved citation of the same call does
// not call git again.
type citationTrackedIndex struct {
	root      string
	files     []string
	listed    bool
	attempted bool
}

// load lists the tracked files at most once per call, success or failure
// alike (SOH-804 correction F2).
func (idx *citationTrackedIndex) load() ([]string, bool) {
	if !idx.attempted {
		idx.attempted = true
		idx.files, idx.listed = gittree.TrackedFiles(platform.EnvFromOS(), idx.root)
		if !idx.listed {
			idx.files = nil
		}
	}
	return idx.files, idx.listed
}

// citationSuffixMatches returns the tracked paths that equal name or end
// with "/" + name, in `git ls-files` order (the SOH-804 settled rule).
// The "/" boundary keeps a citation from matching a longer file name
// that merely ends with it (ller_check.go stays outside caller_check.go),
// and the comparison is byte-exact, so a case difference or an elided
// variant never matches.
func citationSuffixMatches(files []string, name string) []string {
	suffix := "/" + name
	out := []string{}
	for _, file := range files {
		if file == name || strings.HasSuffix(file, suffix) {
			out = append(out, file)
		}
	}
	return out
}

// citationCandidatePreview names at most three matches, in `git ls-files`
// order, for the ambiguity warning.
func citationCandidatePreview(matches []string) string {
	if len(matches) > 3 {
		matches = matches[:3]
	}
	return strings.Join(matches, ", ")
}

// citationSkipped reports whether SOH-804 skips the citation entirely:
// an empty path, a path under a `node_modules` component (dependency
// code is not the report's claim), or a path elided with a leading
// ellipsis (`…/x.go`, `.../x.go`), which never names a tree path. The
// caller applies it only after the direct root lookup has failed to
// resolve a regular file (SOH-804 correction F1), so a real file under
// these shapes is still checked; an elided prefix that does name a real
// file at the root (the ellipsis is only a character in a directory
// name) is checked too, and one that resolves to nothing stays silent.
func citationSkipped(path string) bool {
	if path == "" {
		return true
	}
	if strings.HasPrefix(path, "…/") || strings.HasPrefix(path, ".../") {
		return true
	}
	for _, component := range strings.Split(path, "/") {
		if component == "node_modules" {
			return true
		}
	}
	return false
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

// settledCitationRoot resolves the worktree the settled report's
// citations are checked against: the accepted dispatch's recorded
// worktree, read from the dispatch sidecar only when it agrees with
// the accepted dispatch identity (the same identity the SOH-541
// evidence audit requires: the current pointer naming this report,
// the sidecar's stable task report and role, an accepted submission
// whose arrival was not not-received). Without a recorded worktree it
// falls back to the worker's roster cwd. It never uses the wait
// caller's cwd: the orchestrator's cwd is its own checkout, not the
// worker's, and checking there warns falsely or abstains silently.
func settledCitationRoot(sd, agent, report string, pointer *jsonjs.Object, env platform.Env) string {
	if tree := sidecarCitationTree(sd, report, pointer); tree != "" {
		return tree
	}
	fields := strings.Split(core.RosterLine(sd, agent), "\t")
	if len(fields) > 6 {
		return fields[6]
	}
	return ""
}

// sidecarCitationTree returns the git_tree of the accepted dispatch's
// sidecar for report, or "" when no sidecar agrees with the pointer
// identity or the recorded tree is not an absolute path.
func sidecarCitationTree(sd, report string, pointer *jsonjs.Object) string {
	identity := evidenceIdentity(report, pointer)
	if identity.Current == "" {
		return ""
	}
	sidecar := gittree.SidecarInspect(sd, report)
	if sidecar == "" {
		return ""
	}
	raw, err := core.ReadScratchReportLimited(sidecar, 1<<20)
	if err != nil {
		return ""
	}
	parsed, err := jsonjs.Parse(raw)
	if err != nil {
		return ""
	}
	o, ok := parsed.(*jsonjs.Object)
	if !ok {
		return ""
	}
	field := func(k string) string {
		v, ok := o.Get(k)
		s, isStr := v.(string)
		if !ok || !isStr {
			return ""
		}
		return s
	}
	if field("task_report") != identity.TaskReport || field("role") != identity.Role || field("submission") != "accepted" || field("arrival") == "not-received" {
		return ""
	}
	tree := field("git_tree")
	if !filepath.IsAbs(tree) {
		return ""
	}
	return tree
}

// OwnedFilesFromBrief reads the brief's Owned files section: one
// pattern per bullet (backticks dropped, the first token of each
// comma-separated item taken), in brief order. A pattern is a file, a
// directory prefix or a glob, matched by MatchOwnedFile. Fenced
// examples do not count. The heading is matched by the same rule the
// brief lint uses for that section: an ATX heading whose normalized
// title starts with "Owned files" or "Owned", or with "Arquivos" at a
// strict word boundary.
func OwnedFilesFromBrief(body string) []string {
	out := []string{}
	inSection := false
	sectionLevel := 0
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
		if level, owned := ownedFilesHeading(trim); owned {
			inSection, sectionLevel = true, level
			continue
		} else if level > 0 && inSection && level <= sectionLevel {
			inSection = false
			continue
		}
		if !inSection || trim == "" {
			continue
		}
		if lvl, _ := ownedFilesHeading(trim); lvl > 0 {
			// A deeper heading inside the section is structure, not a
			// pattern; its lines still belong to the section.
			continue
		}
		entry := strings.TrimSpace(strings.TrimPrefix(strings.TrimPrefix(trim, "- "), "* "))
		entry = strings.TrimSpace(strings.TrimPrefix(entry, "+ "))
		for _, part := range strings.Split(entry, ",") {
			fields := strings.Fields(part)
			if len(fields) == 0 {
				continue
			}
			pattern := strings.Trim(fields[0], "` ,")
			if pattern != "" {
				out = append(out, pattern)
			}
		}
	}
	return out
}

// ownedFilesHeading reports whether trim is an ATX heading (one to three
// `#`, then a space) the brief lint accepts as the Owned files section,
// and its level. The title match is the lint's: normalized (lowercased,
// marks stripped) prefix "owned files"/"owned" without a boundary, or
// "arquivos" with a strict boundary (the next word char must not be a
// letter or digit).
func ownedFilesHeading(trim string) (int, bool) {
	level := 0
	for level < len(trim) && level < 4 && trim[level] == '#' {
		level++
	}
	if level < 1 || level > 3 || level >= len(trim) || trim[level] != ' ' {
		return 0, false
	}
	title := strings.TrimSpace(strings.TrimRight(trim[level:], "# \t"))
	normalized := text.StripMarksNFD(text.JSLower(title))
	if strings.HasPrefix(normalized, "owned") {
		return level, true
	}
	if strings.HasPrefix(normalized, "arquivos") {
		rest := strings.TrimLeftFunc(normalized[len("arquivos"):], unicode.IsSpace)
		if rest == "" {
			return level, true
		}
		if r, _ := firstRune(rest); !unicode.IsLetter(r) && !unicode.IsDigit(r) {
			return level, true
		}
	}
	return level, false
}

func firstRune(s string) (rune, int) {
	for _, r := range s {
		return r, len(string(r))
	}
	return 0, 0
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

// CopyEvidenceWarnings builds at most one warning (SOH-430): when the
// report cites an absolute path inside a mutation copy registered to the
// same agent, the cited evidence (a log, a probe, a receipt) would vanish
// when release removes the copy. The first such cited path, in report
// order, is named. A copy registered to another agent, an ownerless row
// or a relative registry path never warns. Cited paths are only cleaned
// lexically (filepath.Clean resolves `..` without touching the file
// system), so a `..` that escapes the copy never matches and no symlink
// is ever followed.
func CopyEvidenceWarnings(agent, text string, rows []core.CopyRow) []ReportWarning {
	own := []string{}
	seen := map[string]bool{}
	for _, row := range rows {
		if row.Owner != agent || !filepath.IsAbs(row.Path) {
			continue
		}
		clean := filepath.Clean(row.Path)
		if !seen[clean] {
			seen[clean] = true
			own = append(own, clean)
		}
	}
	if len(own) == 0 {
		return []ReportWarning{}
	}
	for _, cited := range citedAbsolutePaths(text) {
		for _, cp := range own {
			if cited == cp || strings.HasPrefix(cited, cp+string(filepath.Separator)) {
				return []ReportWarning{{WarningCopyEvidence, fmt.Sprintf("report of '%s' cites '%s', inside a mutation copy registered to '%s' that is removed at release: keep the cited evidence beside the report, never only inside the copy", agent, cited, agent)}}
			}
		}
	}
	return []ReportWarning{}
}

// SettledCopyEvidenceWarnings reads the copy registry of the state dir
// bounded and without following symlinks (core.ReadCopiesLimited) and
// builds the copy-evidence warning. An unreadable, symlinked, oversize or
// malformed registry abstains silently, like the other settle-time reads.
func SettledCopyEvidenceWarnings(agent, text, stateDir string) []ReportWarning {
	rows, err := core.ReadCopiesLimited(stateDir, 1<<20)
	if err != nil {
		return []ReportWarning{}
	}
	return CopyEvidenceWarnings(agent, text, rows)
}

// citedAbsolutePaths extracts, in order and without duplicates, the
// absolute paths a report cites outside fenced code and HTML comments
// (reportscan.VisibleLines, SOH-430 correction F5): whitespace, backtick,
// quote, bracket and comma delimited tokens (a comma joins two cited
// paths into one token, so it splits them), with trailing sentence
// punctuation and a trailing `:<line>` or `:<start>-<end>` citation
// stripped, cleaned lexically so `..` segments resolve on paper only.
func citedAbsolutePaths(text string) []string {
	out := []string{}
	seen := map[string]bool{}
	for _, line := range reportscan.VisibleLines(text) {
		for _, token := range strings.FieldsFunc(line, func(r rune) bool {
			if unicode.IsSpace(r) {
				return true
			}
			switch r {
			case '`', '\'', '"', '<', '>', '(', ')', '[', ']', '{', '}', '|', ',':
				return true
			}
			return false
		}) {
			token = stripCitedLineTail(token)
			if !filepath.IsAbs(token) {
				continue
			}
			clean := filepath.Clean(token)
			if !seen[clean] {
				seen[clean] = true
				out = append(out, clean)
			}
		}
	}
	return out
}

// stripCitedLineTail drops trailing sentence punctuation and a trailing
// `:<line>` or `:<start>-<end>` citation tail from one token.
func stripCitedLineTail(token string) string {
	token = strings.TrimRight(token, ".,;:)")
	if at := strings.LastIndex(token, ":"); at > 1 {
		tail := token[at+1:]
		start, _, hasRange := strings.Cut(tail, "-")
		isNumber := func(s string) bool {
			return s != "" && strings.IndexFunc(s, func(r rune) bool { return r < '0' || r > '9' }) < 0
		}
		if isNumber(start) && (!hasRange || isNumber(tail[len(start)+1:])) {
			token = token[:at]
		}
	}
	return strings.TrimRight(token, ".,;:)")
}

// SOH-826 (E1): the settle warning of edits that landed in the main
// checkout instead of the brief's declared worktree. The card's field
// report: a pi worker whose brief declared `Worktree: <linked worktree>`
// edited the main checkout; the worktree stayed clean and settle said
// nothing. When the settled report of an edit role declares a Worktree:
// that is a linked worktree of a repository, that worktree shows no
// change, and the main checkout of the same repository shows an owned
// file modified or untracked with an mtime after the dispatch time, wait
// warns once. Every Git call is bounded (5 s) with the cleaned Git
// environment gittree.CleanGitEnv already uses, and every failure — an
// unreadable tree, a Git error, a timeout, a missing dispatch marker —
// abstains silently: the warning stands on positive evidence only.

// worktreeEscapeRole gates the warning to the edit roles of the card:
// implementer, critical-implementer, tasker, designer, tester and the
// retired documenter alias. A read-only role (reviewer included) never
// warns.
func worktreeEscapeRole(role string) bool {
	return role != "" && strings.Contains(" "+core.EditRoles+" documenter ", " "+role+" ")
}

// SettledWorktreeEscapeWarnings reads the settled task at settlement:
// the composed brief's declared Worktree: and Owned files, and the
// dispatch time — the mtime of the last-report marker the dispatch
// writes, the same clock reportDurationS (metrics.go) and the renamed
// report lookup (report_lookup.go) already read. It builds
// WorktreeEscapeWarnings; a role outside the edit set, a brief without an
// absolute Worktree: declaration and a missing marker each abstain.
func SettledWorktreeEscapeWarnings(agent, role, sd, report string, env platform.Env) []ReportWarning {
	if !worktreeEscapeRole(role) {
		return []ReportWarning{}
	}
	body := composedBriefBody(sd, report)
	tree, state := verifyDeclaredWorktree(body)
	if state != verifyWorktreePath {
		return []ReportWarning{}
	}
	info, err := os.Stat(core.LastReportPath(sd, agent))
	if err != nil {
		return []ReportWarning{}
	}
	return WorktreeEscapeWarnings(agent, tree, OwnedFilesFromBrief(body), info.ModTime(), env)
}

// WorktreeEscapeWarnings builds the one warning (or none) of the
// settled-worktree check: worktree is the declared linked worktree, owned
// the brief's Owned files patterns, dispatched the dispatch time. It
// resolves the repository identity through `git rev-parse
// --git-common-dir` (never path guessing), abstains when the declared
// tree is the main checkout itself, when the worktree shows any change,
// or when Git fails; otherwise it counts the main checkout's modified or
// untracked paths that an owned pattern covers and whose mtime (read
// through an os.Root opened at the main checkout, so hostile brief paths
// cannot redirect a read) is strictly after dispatched. Untracked paths
// are listed one file at a time (`--untracked-files=all`), so an owned
// file inside a wholly untracked directory matches by its own path and
// mtime, and both paths of a rename or copy count with the clock of that
// operation — the newest mtime of the two parent directories, which the
// removed and added entries update, since the moved file keeps the mtime it
// had before. More than three matching paths name the first three sorted
// and the full count.
func WorktreeEscapeWarnings(agent, worktree string, owned []string, dispatched time.Time, env platform.Env) []ReportWarning {
	none := []ReportWarning{}
	if worktree == "" || dispatched.IsZero() {
		return none
	}
	patterns := []string{}
	for _, pattern := range owned {
		// A directory entry may carry its trailing slash; the matching rule
		// treats it as the prefix, and the validation reads the cleaned form.
		pattern = strings.TrimSuffix(pattern, "/")
		if citationBaseEntryValid(pattern) {
			patterns = append(patterns, pattern)
		}
	}
	if len(patterns) == 0 {
		return none
	}
	common, ok := worktreeEscapeGit(env, worktree, "rev-parse", "--path-format=absolute", "--git-common-dir")
	if !ok {
		return none
	}
	common = strings.TrimSpace(common)
	if !filepath.IsAbs(common) || filepath.Base(common) != ".git" {
		return none
	}
	main := filepath.Dir(common)
	if sameEscapeTree(worktree, main) {
		// The declared tree is the main checkout itself: nothing escaped.
		return none
	}
	if dirty, ok := worktreeEscapeGitDirty(env, worktree); !ok || dirty {
		// A changed worktree did its job; a failed read abstains.
		return none
	}
	paths, ok := worktreeEscapeGitStatusPaths(env, main)
	if !ok {
		return none
	}
	root, err := os.OpenRoot(main)
	if err != nil {
		return none
	}
	defer func() { _ = root.Close() }()
	matched := []string{}
	seen := map[string]bool{}
	for _, listed := range paths {
		name := strings.TrimSuffix(listed.path, "/")
		if seen[name] || !citationBaseEntryValid(name) {
			continue
		}
		covered := false
		for _, pattern := range patterns {
			if MatchOwnedFile(name, pattern) {
				covered = true
				break
			}
		}
		if !covered {
			continue
		}
		if !worktreeEscapeChangedAfter(listed, dispatched, root) {
			// A deleted path has no mtime, and a change older than the
			// dispatch predates the task: neither counts.
			continue
		}
		seen[name] = true
		matched = append(matched, name)
	}
	if len(matched) == 0 {
		return none
	}
	sort.Strings(matched)
	preview := matched
	if len(preview) > 3 {
		preview = preview[:3]
	}
	return []ReportWarning{{WarningWorktreeEscape, fmt.Sprintf("report of '%s' declares Worktree %s, which has no changes, but the main checkout %s changed %d owned file(s) during the task (%s); the edits may have landed outside the worktree", agent, worktree, main, len(matched), strings.Join(preview, ", "))}}
}

// sameEscapeTree reports whether two spellings name the same directory:
// cleaned, symlink-resolved when both resolve, and compared through the
// shared platform.CanonPath normalization (case-insensitive on Windows).
func sameEscapeTree(left, right string) bool {
	goos := platform.Current()
	l, r := filepath.Clean(left), filepath.Clean(right)
	if resolved, err := filepath.EvalSymlinks(l); err == nil {
		l = resolved
	}
	if resolved, err := filepath.EvalSymlinks(r); err == nil {
		r = resolved
	}
	return platform.CanonPath(l, goos) == platform.CanonPath(r, goos)
}

// worktreeEscapeGit is the bounded, environment-cleaned read-only Git run
// of the check: argv only (no shell), the gittree.CleanGitEnv environment
// gitOutput already uses, and the same 5 s cap gittree's runner applies.
func worktreeEscapeGit(env platform.Env, tree string, args ...string) (string, bool) {
	r := platform.RunCli("git", append([]string{"-C", tree}, args...), platform.RunOptions{Env: gittree.CleanGitEnv(env), TimeoutMs: 5000})
	return r.Stdout, r.Status != nil && *r.Status == 0 && !r.TimedOut && r.Error == ""
}

// worktreeEscapeGitDirty reports whether the tree shows any staged,
// unstaged or untracked change; ok is false when Git fails or times out.
func worktreeEscapeGitDirty(env platform.Env, tree string) (dirty, ok bool) {
	out, ok := worktreeEscapeGit(env, tree, "status", "--porcelain", "-z", "--untracked-files=normal")
	if !ok {
		return false, false
	}
	return strings.Trim(out, "\x00") != "", true
}

// worktreeEscapeStatusPath is one changed path of the settle check: path
// is matched against the owned patterns, and the change is dated by
// statPath's mtime — except for a rename or copy entry, whose dirs name the
// two parent directories that date the operation instead, the moved file
// keeping the mtime it had before. Both are read through the checkout's
// os.Root, so a hostile path cannot redirect a read outside it.
type worktreeEscapeStatusPath struct {
	path     string
	statPath string
	dirs     []string
}

// worktreeEscapeDirClock is that rename or copy clock (correction F1): the
// newest mtime of dirs, a parent that no longer exists being skipped. A
// rename removes an entry in one directory and adds it in the other, and
// both updates move those directories' mtimes, while the moved file keeps
// its own. With no listed parent left to read there is no clock, and the
// entry abstains like a deleted path.
func worktreeEscapeDirClock(dirs []string, root *os.Root) (newest time.Time, ok bool) {
	for _, dir := range dirs {
		info, err := root.Stat(filepath.FromSlash(dir))
		if err != nil || !info.IsDir() {
			continue
		}
		if !ok || info.ModTime().After(newest) {
			newest, ok = info.ModTime(), true
		}
	}
	return newest, ok
}

// worktreeEscapeChangedAfter reports whether the entry's change postdates
// dispatched, strictly, as the file-mtime rule does: a rename or copy entry
// by its directory clock, every other entry by its own mtime, which a
// deleted path never has.
func worktreeEscapeChangedAfter(entry worktreeEscapeStatusPath, dispatched time.Time, root *os.Root) bool {
	if len(entry.dirs) > 0 {
		newest, ok := worktreeEscapeDirClock(entry.dirs, root)
		return ok && newest.After(dispatched)
	}
	info, err := root.Lstat(filepath.FromSlash(entry.statPath))
	return err == nil && info.ModTime().After(dispatched)
}

// worktreeEscapeGitStatusPaths lists the tree's changed paths from
// `git status --porcelain -z --untracked-files=all`: one NUL-separated
// `XY <path>` entry per change, so a wholly untracked directory is
// listed as each of its files instead of one collapsed directory entry.
// A rename or copy entry carries its source path as the bare field after
// the destination's, and both paths are listed with the entry's directory
// clock; unmerged, type-change and deleted entries are single paths like
// any other. ok is false when Git fails or times out.
func worktreeEscapeGitStatusPaths(env platform.Env, tree string) ([]worktreeEscapeStatusPath, bool) {
	out, ok := worktreeEscapeGit(env, tree, "status", "--porcelain", "-z", "--untracked-files=all")
	if !ok {
		return nil, false
	}
	fields := strings.Split(out, "\x00")
	paths := []worktreeEscapeStatusPath{}
	for i := 0; i < len(fields); i++ {
		entry := fields[i]
		if len(entry) < 4 {
			continue
		}
		destination := entry[3:]
		source := ""
		// Only a rename or copy entry carries a directory clock: every other
		// form is dated by its own mtime.
		var dirs []string
		if strings.ContainsAny(entry[:2], "RC") && i+1 < len(fields) {
			i++
			source = fields[i]
			if source != "" {
				dirs = worktreeEscapeRenameDirs(source, destination)
			}
		}
		if source != "" {
			paths = append(paths, worktreeEscapeStatusPath{path: source, statPath: destination, dirs: dirs})
		}
		paths = append(paths, worktreeEscapeStatusPath{path: destination, statPath: destination, dirs: dirs})
	}
	return paths, true
}

// worktreeEscapeRenameDirs returns the distinct parent directories of a
// rename or copy's two paths, in source-then-destination order: the ones
// the operation removed and added an entry in, and so the ones whose mtimes
// date it. A path with no directory component stands for the checkout root,
// and a parent shared by both paths is listed once.
func worktreeEscapeRenameDirs(source, destination string) []string {
	dirs := []string{}
	seen := map[string]bool{}
	for _, entry := range []string{source, destination} {
		dir := path.Dir(strings.TrimSuffix(entry, "/"))
		if dir == "" {
			dir = "."
		}
		if !seen[dir] {
			seen[dir] = true
			dirs = append(dirs, dir)
		}
	}
	return dirs
}
