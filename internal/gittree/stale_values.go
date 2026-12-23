package gittree

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/reportscan"
)

// The bounds of one stale-value audit, next to the shared time budget
// (guardPatchTimeout) and the capture bound of each Git command
// (guardPatchLimit).
const (
	staleMaxCandidates = 400
	staleMaxHits       = 100
	staleMaxNewBytes   = 4 << 20
	// One git grep takes at most this many patterns and pattern bytes, below
	// the command-line limit of every supported system.
	staleGrepPatterns = 64
	staleGrepBytes    = 16 << 10
)

// The sources of a stale value: the whole removed line, a quoted string of a
// removed line, or the report's own ## Changed values.
const (
	StaleSourceLine     = "line"
	StaleSourceString   = "string"
	StaleSourceDeclared = "declared"
)

// StaleFromReport is the From of a value that the report declares.
const StaleFromReport = "report"

// StaleValue is one line of a tracked file outside the task's change that
// still holds a value the change removed. It never carries the value, which
// can be a secret: From is the first removed line that held it, as path:line
// before the change, or StaleFromReport. A path that itself holds a reported
// value has "*" in its place.
type StaleValue struct {
	Path   string
	Line   int
	Source string
	From   string
}

// StaleValues is one completed audit: the first staleMaxHits hits and the
// number of all of them.
type StaleValues struct {
	Hits  []StaleValue
	Total int
	// TimedOut is set, with no hits, when the time limit ended the audit of an
	// admitted record.
	TimedOut bool
}

// AuditStaleValues looks for what still uses a value the task changed. It
// admits the same dispatch record, live baseline and worktree origin as
// AuditRemovedBehavior, before and after its reads, so the diff is the one of
// this task and only an edit role has one. It reads the tracked delta and the
// new untracked files, derives the old values, adds the ones the report
// declares, and searches them with git grep in the tracked files the change
// did not touch. It writes nothing.
//
// The second result is false, with no hits, when the proof is missing, a Git
// output was cut, or the shared time budget ended; only the last one sets
// TimedOut.
func AuditStaleValues(ctx context.Context, env platform.Env, sidecar, repository, reportText string, matches GuardOriginMatcher) (StaleValues, bool) {
	if matches == nil {
		return StaleValues{}, false
	}
	ctx, cancel := context.WithTimeout(ctx, guardPatchTimeout)
	defer cancel()
	record, ok := readGuardDispatchRecord(sidecar, env)
	if !ok {
		return StaleValues{}, false
	}
	origin, ok := guardSnapshotOrigin(record.fields, record.snapshot)
	if !ok {
		return StaleValues{}, false
	}
	marker, ok := stringField(origin, "marker")
	if !ok {
		return StaleValues{}, false
	}
	gitEnv := collectorGitEnv(env)
	live := func() bool {
		return verifyGuardDispatchBaseline(ctx, env, record.baseline) &&
			matches(ctx, gitEnv, repository, record.baseline.worktree, marker)
	}
	unavailable := func() (StaleValues, bool) {
		return StaleValues{TimedOut: errors.Is(ctx.Err(), context.DeadlineExceeded)}, false
	}
	if !live() {
		return unavailable()
	}
	result, ok := collectStaleValues(ctx, env, record.baseline, staleStateDir(sidecar, record.baseline.worktree), reportText)
	if !ok || !live() || ctx.Err() != nil {
		return unavailable()
	}
	return result, true
}

func collectStaleValues(ctx context.Context, env platform.Env, baseline guardDispatchBaseline, stateDir, reportText string) (StaleValues, bool) {
	change, ok := readStaleChange(ctx, env, baseline, stateDir)
	if !ok {
		return StaleValues{}, false
	}
	declared := reportscan.ChangedValues(reportText)
	candidates := staleCandidates(change, declared.Old)
	found, ok := grepStaleValues(ctx, env, baseline.worktree, candidates, change.paths)
	if !ok {
		return StaleValues{}, false
	}
	blocked := map[string]bool{}
	for _, file := range reportscan.BlockedByScopeFiles(reportText) {
		blocked[staleReportPath(file, baseline.worktree)] = true
	}
	files := staleFiles{ctx: ctx, env: env, baseline: baseline, generated: map[string]bool{}}
	var result StaleValues
	var reported []string
	seen := map[string]bool{}
	for i, candidate := range candidates {
		hits := files.counted(candidate, found[i])
		if candidate.source != StaleSourceDeclared && candidate.common(hits) {
			continue
		}
		for _, hit := range hits {
			key := hit.path + "\x00" + strconv.Itoa(hit.line)
			if seen[key] || blocked[hit.path] || !candidate.means(hit.path, hit.text) ||
				declared.Explains(baseline.worktree, hit.path, hit.line, candidate.value) {
				continue
			}
			seen[key] = true
			result.Total++
			reported = append(reported, candidate.forms...)
			if len(result.Hits) < staleMaxHits {
				from := StaleFromReport
				if candidate.source != StaleSourceDeclared {
					from = candidate.from.path + ":" + strconv.Itoa(candidate.from.line)
				}
				result.Hits = append(result.Hits, StaleValue{Path: hit.path, Line: hit.line, Source: candidate.source, From: from})
			}
		}
		if ctx.Err() != nil {
			return StaleValues{}, false
		}
	}
	hideStaleValues(result.Hits, reported)
	return result, ctx.Err() == nil
}

// hideStaleValues puts "*" in place of every reported value in the paths of
// the hits, the longest value first. A value of one to three characters is
// hidden only as a whole word: inside a longer one it says nothing.
func hideStaleValues(hits []StaleValue, values []string) {
	slices.SortFunc(values, func(a, b string) int {
		if len(a) != len(b) {
			return len(b) - len(a)
		}
		return strings.Compare(a, b)
	})
	values = slices.Compact(values)
	for i := range hits {
		for _, value := range values {
			hits[i].Path = hideStaleValue(hits[i].Path, value)
			if hits[i].Source != StaleSourceDeclared {
				at := strings.LastIndexByte(hits[i].From, ':')
				hits[i].From = hideStaleValue(hits[i].From[:at], value) + hits[i].From[at:]
			}
		}
	}
}

func hideStaleValue(path, value string) string {
	var out strings.Builder
	for from := 0; from < len(path); {
		at := strings.Index(path[from:], value)
		if at < 0 || value == "" {
			out.WriteString(path[from:])
			break
		}
		at += from
		end := at + len(value)
		out.WriteString(path[from:at])
		if utf8.RuneCountInString(value) > 3 || reportscan.WholeWordAt(path, at, end) {
			out.WriteByte('*')
		} else {
			out.WriteString(value)
		}
		from = end
	}
	return out.String()
}

// staleFiles remembers which hit files are generated.
type staleFiles struct {
	ctx       context.Context
	env       platform.Env
	baseline  guardDispatchBaseline
	generated map[string]bool
}

// counted drops the hits in files that do not count. For a derived value it
// stops as soon as the rest cannot change that the value is common.
func (f *staleFiles) counted(candidate staleCandidate, hits []staleHit) []staleHit {
	var out []staleHit
	paths := map[string]bool{}
	for _, hit := range hits {
		if f.ctx.Err() != nil {
			return nil
		}
		if staleIgnoredPath(hit.path) {
			continue
		}
		generated, known := f.generated[hit.path]
		if !known {
			generated = staleGeneratedFile(filepath.Join(f.baseline.worktree, filepath.FromSlash(hit.path)))
			f.generated[hit.path] = generated
		}
		if generated {
			continue
		}
		out = append(out, hit)
		paths[hit.path] = true
		if candidate.source != StaleSourceDeclared && len(paths) > staleCommonFiles {
			break
		}
	}
	return out
}

func staleReportPath(file, tree string) string {
	file = filepath.ToSlash(file)
	file = strings.TrimPrefix(file, strings.TrimSuffix(filepath.ToSlash(tree), "/")+"/")
	return strings.TrimPrefix(file, "./")
}

// staleRemoved is one removed line of a file the task changed. joined is true
// when the previous old-side line was removed too, so a string can continue.
type staleRemoved struct {
	path   string
	line   int
	text   string
	joined bool
}

func (r staleRemoved) place() stalePlace { return stalePlace{path: r.path, line: r.line} }

// staleChange is the task's change: every changed path, the removed lines and
// one text with all the added lines.
type staleChange struct {
	paths   map[string]bool
	removed []staleRemoved
	added   string
}

func readStaleChange(ctx context.Context, env platform.Env, baseline guardDispatchBaseline, stateDir string) (staleChange, bool) {
	diff := func(format ...string) (string, bool) {
		args := []string{
			"--no-replace-objects",
			"-C", baseline.worktree,
			"--no-pager",
			"-c", "color.ui=false",
			"-c", "core.autocrlf=false",
			"-c", "core.quotePath=false",
			"-c", "diff.autoRefreshIndex=false",
			"diff",
			"--no-color",
			"--no-ext-diff",
			"--no-textconv",
			"--no-renames",
			"--ignore-submodules=all",
			"--no-relative",
		}
		args = append(append(args, format...), baseline.base, "--")
		return staleGitOutput(ctx, env, args)
	}
	stat, ok := diff("--numstat", "-z")
	if !ok {
		return staleChange{}, false
	}
	entries, err := parseGuardNumstat(stat)
	if err != nil {
		return staleChange{}, false
	}
	change := staleChange{paths: make(map[string]bool, len(entries))}
	for _, entry := range entries {
		change.paths[entry.path] = true
	}
	patch, ok := diff("--inter-hunk-context=0", "-U0", "--src-prefix=a/", "--dst-prefix=b/")
	if !ok {
		return staleChange{}, false
	}
	dirty := make(map[string]bool, len(baseline.dirty))
	for _, name := range baseline.dirty {
		dirty[name] = true
	}
	var added strings.Builder
	if !parseStalePatch(patch, dirty, &change, &added) {
		return staleChange{}, false
	}
	if !readStaleNewFiles(ctx, env, baseline.worktree, stateDir, dirty, &added) {
		return staleChange{}, false
	}
	change.added = added.String()
	return change, true
}

// staleGitOutput is one Git command with a complete, successful output.
func staleGitOutput(ctx context.Context, env platform.Env, args []string) (string, bool) {
	capture, ok := captureGuardCommand(ctx, env, args)
	if !ok || capture.waitErr != nil || capture.readErr != nil || capture.over || ctx.Err() != nil {
		return "", false
	}
	return capture.data, true
}

// parseStalePatch reads a zero-context patch of many files. The hunk counts
// decide what is content, so a removed "-- a/x" line is never a header. Lines
// removed from a path that was dirty at dispatch are not the task's.
func parseStalePatch(patch string, dirty map[string]bool, change *staleChange, added *strings.Builder) bool {
	path := ""
	oldLine, oldLeft, newLeft := 0, 0, 0
	joined := false
	for raw := range strings.SplitSeq(patch, "\n") {
		if oldLeft > 0 || newLeft > 0 {
			if raw == "" {
				return false
			}
			content := strings.TrimSuffix(raw[1:], "\r")
			switch raw[0] {
			case '-':
				oldLeft--
				if oldLeft < 0 || path == "" {
					return false
				}
				if !dirty[path] {
					change.removed = append(change.removed, staleRemoved{path: path, line: oldLine, text: content, joined: joined})
				}
				oldLine++
				joined = true
			case '+':
				newLeft--
				if newLeft < 0 {
					return false
				}
				added.WriteString(content)
				added.WriteByte('\n')
			case '\\':
			default:
				return false
			}
			continue
		}
		switch {
		case strings.HasPrefix(raw, "diff --git "):
			path = ""
		case strings.HasPrefix(raw, "--- "):
			name := strings.TrimSuffix(raw[4:], "\t")
			if strings.HasPrefix(name, `"`) {
				unquoted, err := strconv.Unquote(name)
				if err != nil {
					return false
				}
				name = unquoted
			}
			path = strings.TrimPrefix(name, "a/")
		case strings.HasPrefix(raw, "@@"):
			oldStart, oldCount, _, newCount, err := parseGuardHunkHeader(raw)
			if err != nil {
				return false
			}
			oldLine, oldLeft, newLeft, joined = oldStart, oldCount, newCount, false
			// Nothing continues from one hunk to the next.
			added.WriteString("\x00\n")
		}
	}
	return oldLeft == 0 && newLeft == 0
}

// staleStateDir is the slash path, relative to the worktree, of the state
// directory that holds the sidecar, or empty when it is not inside the
// worktree. The report and the brief there quote old values and are no part of
// the change, even when the project does not ignore that directory.
func staleStateDir(sidecar, tree string) string {
	dir := filepath.Dir(sidecar)
	if filepath.Base(dir) == "briefs" {
		dir = filepath.Dir(dir)
	}
	real, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return ""
	}
	root, err := filepath.EvalSymlinks(tree)
	if err != nil {
		return ""
	}
	rel, err := filepath.Rel(root, real)
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return ""
	}
	return filepath.ToSlash(rel)
}

// readStaleNewFiles adds the untracked files the task created to the added
// lines: a value that moved into one of them is not stale. An untracked file
// that was there at dispatch is not part of the change. A binary file, a link,
// a file that cannot be read and a file above the size limit are skipped alone.
func readStaleNewFiles(ctx context.Context, env platform.Env, tree, stateDir string, dirty map[string]bool, added *strings.Builder) bool {
	list, ok := staleGitOutput(ctx, env, []string{
		"--no-replace-objects", "-C", tree, "--no-pager",
		"ls-files", "--others", "--exclude-standard", "-z", "--full-name",
	})
	if !ok {
		return false
	}
	left := int64(staleMaxNewBytes)
	for name := range strings.SplitSeq(list, "\x00") {
		if name == "" || dirty[name] || !validGuardRelativePath(name) || stateDir != "" && strings.HasPrefix(name, stateDir+"/") {
			continue
		}
		if ctx.Err() != nil {
			return false
		}
		full := filepath.Join(tree, filepath.FromSlash(name))
		info, err := os.Lstat(full)
		if err != nil || !info.Mode().IsRegular() || info.Size() > left {
			continue
		}
		data, err := os.ReadFile(full)
		if err != nil || int64(len(data)) > left || bytes.IndexByte(data[:min(len(data), 8000)], 0) >= 0 {
			continue
		}
		left -= int64(len(data))
		added.WriteString("\x00\n")
		added.WriteString(strings.ReplaceAll(string(data), "\r\n", "\n"))
		added.WriteByte('\n')
	}
	return true
}

// staleHit is one line of an unchanged tracked file with a searched value.
type staleHit struct {
	path string
	line int
	text string
}

// grepStaleValues searches every candidate and returns its hits, in path and
// line order. A search whose output passes the capture bound is split until
// the value that fills it is alone; that value is too common to report.
func grepStaleValues(ctx context.Context, env platform.Env, tree string, candidates []staleCandidate, changed map[string]bool) ([][]staleHit, bool) {
	found := make([][]staleHit, len(candidates))
	for start := 0; start < len(candidates); {
		end, patterns, size := start, 0, 0
		for end < len(candidates) {
			count, bytes := 0, 0
			for _, form := range candidates[end].forms {
				count++
				bytes += len(form) + 4
			}
			if end > start && (patterns+count > staleGrepPatterns || size+bytes > staleGrepBytes) {
				break
			}
			patterns += count
			size += bytes
			end++
		}
		if !grepStaleChunk(ctx, env, tree, candidates[start:end], changed, found[start:end]) {
			return nil, false
		}
		start = end
	}
	return found, true
}

func grepStaleChunk(ctx context.Context, env platform.Env, tree string, candidates []staleCandidate, changed map[string]bool, found [][]staleHit) bool {
	args := []string{
		"--no-replace-objects", "-C", tree, "--no-pager",
		"-c", "color.ui=false",
		"grep", "--no-color", "--no-recurse-submodules", "--no-textconv",
		"--full-name", "--no-column", "-I", "-n", "-z", "-F",
	}
	for _, candidate := range candidates {
		for _, form := range candidate.forms {
			args = append(args, "-e", form)
		}
	}
	capture, ok := captureGuardCommand(ctx, env, append(args, "--"))
	if !ok || capture.readErr != nil || ctx.Err() != nil {
		return false
	}
	if capture.waitErr != nil {
		// Exit 1 with no output is Git's "no match".
		var exit *exec.ExitError
		return errors.As(capture.waitErr, &exit) && exit.ExitCode() == 1 && capture.data == ""
	}
	if capture.over {
		if len(candidates) == 1 {
			return true
		}
		half := len(candidates) / 2
		return grepStaleChunk(ctx, env, tree, candidates[:half], changed, found[:half]) &&
			grepStaleChunk(ctx, env, tree, candidates[half:], changed, found[half:])
	}
	for data := capture.data; data != ""; {
		path, rest, ok := strings.Cut(data, "\x00")
		if !ok {
			return false
		}
		number, rest, ok := strings.Cut(rest, "\x00")
		if !ok {
			return false
		}
		content, rest, _ := strings.Cut(rest, "\n")
		data = rest
		line, err := strconv.Atoi(number)
		if err != nil {
			return false
		}
		if changed[path] {
			continue
		}
		for i, candidate := range candidates {
			if candidate.in(content) {
				found[i] = append(found[i], staleHit{path: path, line: line, text: content})
			}
		}
		if ctx.Err() != nil {
			return false
		}
	}
	for i := range found {
		sort.SliceStable(found[i], func(a, b int) bool {
			if found[i][a].path != found[i][b].path {
				return found[i][a].path < found[i][b].path
			}
			return found[i][a].line < found[i][b].line
		})
	}
	return true
}

var staleGeneratedRE = regexp.MustCompile(`(?i)code generated .*do not edit|@generated\b|do not edit (?:this file )?(?:manually|by hand)`)

// staleGeneratedFile reads the head of one hit file for a generated-code mark.
func staleGeneratedFile(path string) bool {
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() {
		return false
	}
	file, err := os.Open(path)
	if err != nil {
		return false
	}
	defer file.Close()
	head, err := io.ReadAll(io.LimitReader(file, 1024))
	return err == nil && staleGeneratedRE.Match(head)
}

// staleText reports a value that is plain text of one line.
func staleText(value string) bool {
	return utf8.ValidString(value) && !strings.ContainsFunc(value, func(r rune) bool { return r != '\t' && UnsafeStaleRune(r) })
}

// UnsafeStaleRune reports a rune that can change how a terminal shows the text
// around it: a control character of any range, a line or paragraph separator,
// or a direction mark.
func UnsafeStaleRune(r rune) bool {
	return unicode.IsControl(r) || unicode.In(r, unicode.Zl, unicode.Zp, unicode.Bidi_Control)
}
