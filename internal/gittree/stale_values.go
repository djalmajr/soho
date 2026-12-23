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
	"sort"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/reportscan"
	"github.com/djalmajr/soho/internal/text"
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
	staleRedacted     = "[redacted]"
)

// The sources of a stale value: the whole removed line, a quoted string of a
// removed line, or the report's own ## Changed values.
const (
	StaleSourceLine     = "line"
	StaleSourceString   = "string"
	StaleSourceDeclared = "declared"
)

// StaleValue is one tracked file outside the task's change that still holds a
// value the change removed. A value that looks like a secret is replaced by
// "[redacted]".
type StaleValue struct {
	Value  string
	Path   string
	Line   int
	Source string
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
	files := staleFiles{ctx: ctx, env: env, baseline: baseline, generated: map[string]bool{}, lines: map[string][]string{}}
	var result StaleValues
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
			if len(result.Hits) < staleMaxHits {
				value := candidate.value
				if files.secret(candidate, hit) {
					value = staleRedacted
				}
				result.Hits = append(result.Hits, StaleValue{Value: value, Path: hit.path, Line: hit.line, Source: candidate.source})
			}
		}
		if ctx.Err() != nil {
			return StaleValues{}, false
		}
	}
	return result, true
}

// staleFiles reads, once each, the files that decide about a hit.
type staleFiles struct {
	ctx       context.Context
	env       platform.Env
	baseline  guardDispatchBaseline
	generated map[string]bool
	lines     map[string][]string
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

// secret reports whether the value of a hit must not be printed: the value,
// a removed line that held it or the line of the hit looks like a secret,
// alone or with the lines above it. A file that cannot be read counts as one.
func (f *staleFiles) secret(candidate staleCandidate, hit staleHit) bool {
	if staleSecret(candidate.value) || staleSecret(hit.text) || staleSecretAt(f.current(hit.path), hit.line) {
		return true
	}
	for _, place := range candidate.from {
		if staleSecretAt(f.old(place.path), place.line) {
			return true
		}
	}
	return false
}

func (f *staleFiles) old(name string) []string {
	return f.read("old\x00"+name, func() (string, bool) {
		return staleGitOutput(f.ctx, f.env, []string{
			"--no-replace-objects", "-C", f.baseline.worktree, "--no-pager", "cat-file", "blob", f.baseline.base + ":" + name,
		})
	})
}

func (f *staleFiles) current(name string) []string {
	return f.read("current\x00"+name, func() (string, bool) {
		full := filepath.Join(f.baseline.worktree, filepath.FromSlash(name))
		info, err := os.Lstat(full)
		if err != nil || !info.Mode().IsRegular() || info.Size() > guardPatchLimit {
			return "", false
		}
		data, err := os.ReadFile(full)
		return string(data), err == nil
	})
}

func (f *staleFiles) read(key string, load func() (string, bool)) []string {
	lines, known := f.lines[key]
	if !known {
		if text, ok := load(); ok {
			lines = strings.Split(text, "\n")
		}
		f.lines[key] = lines
	}
	return lines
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

// staleSecretName is the list of names of the project's redaction rules
// (text.RedactSecrets and the opencode summary of internal/spawn), which match
// a name with its value, plus the words credential and passphrase.
const staleSecretName = `(?i:api[_-]?key|(?:access|secret|private)[_-]?key|(?-i:_KEY)|token|secret|passw(?:or)?d|passphrase|credential|authorization)[\w-]*`

var (
	// A name with its value: an assignment with an optional type, an argument
	// after a quoted name, a call, an XML element or a command-line flag.
	// \x60 is the back quote.
	staleSecretKeyRE = regexp.MustCompile(staleSecretName + `(?:` +
		`["'\x60\])\\]*(?:\s+[\w.*\[\]]+)?\s*(?:=>|:=|==?|:)\s*["'\x60\\]*[^\s"'\x60].{5,}` +
		`|\\?["'\x60]\s*,\s*\\?["'\x60]?[^\s"'\x60].{5,}` +
		`|\(\s*["'\x60][^\s"'\x60].{5,}` +
		`|>\s*[^\s<].{5,}` +
		`)|--[\w-]*` + staleSecretName + `\s+\S{6,}`)
	// A name whose value starts on the next line: nothing after the separator
	// but the mark of a block, a string, a list, a call or a continued line,
	// or a here-document with its end word.
	staleSecretOpenRE = regexp.MustCompile(staleSecretName +
		`["'\x60\])]*(?:\s+[\w.*\[\]]+)?\s*(?:(?:=>|:=|==?|:|\(|,|>)\s*([|>][-+0-9]*|"""|'{3}|["'\x60({\[\\])?|\\|.*<<-?\s*["']?(\w+)["']?)\s*(?:#.*)?$`)
	staleSecretShapeRE = regexp.MustCompile(`(?:gh[pousr]_|github_pat_|glpat-|xox[abprs]-|AKIA|ASIA|AIza|eyJ|-----BEGIN )[A-Za-z0-9]`)
	staleSecretWordRE  = regexp.MustCompile(`[A-Za-z0-9+/=_]{20,}`)
	staleURLUserRE     = regexp.MustCompile(`://[^/\s:@]*:[^/\s]+@`)
)

// staleSecret reports a text that looks like a credential: a known key shape,
// a key with a value, credentials in a URL, or a long word that mixes digits
// with upper and lower case letters.
func staleSecret(value string) bool {
	if text.RedactSecrets(value) != value || staleSecretKeyRE.MatchString(value) || staleSecretShapeRE.MatchString(value) || staleURLUserRE.MatchString(value) {
		return true
	}
	for _, word := range staleSecretWordRE.FindAllString(value, -1) {
		if strings.ContainsAny(word, "0123456789") &&
			strings.ToLower(word) != word && strings.ToUpper(word) != word {
			return true
		}
	}
	return false
}

// staleSecretReach is how many lines above a value can name it.
const staleSecretReach = 200

// staleSecretAt reports whether a line, counted from 1, holds a secret in its
// file: it looks like one, it is inside a key block, or a line above names it
// with a key that has no value of its own. That line is the previous one, a
// parent by indentation, or the start of a string that is still open.
func staleSecretAt(lines []string, number int) bool {
	at := number - 1
	if at < 0 || at >= len(lines) || staleSecret(lines[at]) {
		return true
	}
	indent, previous, block := staleIndent(lines[at]), true, true
	for i := at - 1; i >= 0 && i >= at-staleSecretReach; i-- {
		line := strings.TrimRight(lines[i], " \t\r")
		if line == "" {
			continue
		}
		if strings.Contains(line, "-----END ") {
			block = false
		} else if block && strings.Contains(line, "-----BEGIN ") {
			return true
		}
		own := staleIndent(line)
		if open := staleSecretOpenRE.FindStringSubmatch(line); open != nil {
			if previous || own < indent || staleStillOpen(open[1]+open[2], lines[i+1:at]) {
				return true
			}
		}
		indent, previous = min(indent, own), false
	}
	return false
}

func staleIndent(line string) int { return len(line) - len(strings.TrimLeft(line, " \t")) }

// staleStillOpen reports whether none of the lines ends the string that
// starts with the given mark.
func staleStillOpen(mark string, lines []string) bool {
	mark = strings.Trim(mark, `"'`)
	switch {
	case mark == "`":
	case mark == "" || strings.ContainsAny(mark, "|>({[\\"):
		return false
	}
	for _, line := range lines {
		if strings.Contains(line, mark) {
			return false
		}
	}
	return true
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
