package gittree

import (
	"context"
	"io"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/reportscan"
)

// guardTestContext is the context size that makes one Git patch carry the
// whole file. A patch is refused past guardPatchLimit bytes, so no admitted
// file has more lines than this.
const guardTestContext = guardPatchLimit

// guardTestChange is one disabled or removed test: oldLine for a removed
// declaration, newLine for an added skip, and zero for the other one. It keeps
// no name and no line text.
type guardTestChange struct {
	path     string
	oldLine  int
	newLine  int
	category guardCategory
}

// line is the line a disclosure must name.
func (c guardTestChange) line() int {
	if c.category == guardTestSkipped {
		return c.newLine
	}
	return c.oldLine
}

// auditGuardTests runs collectGuardTests in half of the time the audit has
// left. An unavailable collection is no change at all.
func auditGuardTests(ctx context.Context, env platform.Env, baseline guardDispatchBaseline) []guardTestChange {
	deadline, ok := ctx.Deadline()
	if !ok {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, time.Until(deadline)/2)
	defer cancel()
	changes, ok := collectGuardTests(ctx, env, baseline)
	if !ok {
		return nil
	}
	return changes
}

// undisclosedGuardTests keeps the changes that no citation names by exact path
// and line.
func undisclosedGuardTests(changes []guardTestChange, citations []reportscan.BehaviorChangeCitation) []guardTestChange {
	var out []guardTestChange
	for _, change := range changes {
		if !guardDisclosed(change.path, change.line(), citations) {
			out = append(out, change)
		}
	}
	return out
}

// collectGuardTests lists the tests that the change disabled or removed, from
// the same verified baseline as the guard batch and with its caps: at most
// guardBatchMaxPaths test files, guardPatchLimit bytes for each patch and
// guardBatchMaxRemovals changes. Past a cap, after a failed read or after the
// deadline it is unavailable, never a prefix.
//
// Each changed test file is read once, as one patch with the whole file as
// context, so the scan sees both sides with their comments and split
// declarations. Paths already dirty at dispatch give no change, as in the guard
// audit. They still count as the destination of a move.
//
// A removed name that another file of the change adds is a moved test. Tracked
// files are compared first; untracked files are read only while a removal is
// still unexplained. When one of those reads is cut or refused, the move cannot
// be excluded, so the removals left are dropped and the skips stay.
//
// The names are compared, not the tests: when two files each lose a test of one
// name and the change adds that name once, neither is reported, because nothing
// tells which of them moved.
//
// A test that moved to an untracked file and is disabled there is a test
// skipped in that file. Any other skip in an untracked file is silent: a test
// that is new in the change got no weaker.
func collectGuardTests(ctx context.Context, env platform.Env, baseline guardDispatchBaseline) ([]guardTestChange, bool) {
	capture, ok := captureGuardNumstat(ctx, env, baseline)
	if !ok || capture.waitErr != nil || capture.readErr != nil || capture.over || ctx.Err() != nil {
		return nil, false
	}
	entries, err := parseGuardNumstat(capture.data)
	if err != nil {
		return nil, false
	}
	paths, destinations := guardTestPaths(entries, baseline.dirty)
	if len(paths) > guardBatchMaxPaths {
		return nil, false
	}
	files, ok := readGuardTestFiles(ctx, env, baseline, paths)
	if !ok {
		return nil, false
	}
	added := map[string]bool{}
	for _, file := range files {
		for _, name := range file.added {
			added[name] = true
		}
	}
	proven := true
	if unexplainedTestRemoval(files, added) {
		proven = addDirtyTestNames(ctx, env, baseline, destinations, added)
	}
	var disabled []guardTestChange
	if proven && unexplainedTestRemoval(files, added) {
		disabled, proven = addUntrackedTestNames(ctx, env, baseline, files, added)
	}
	changes := append(guardTestChanges(files, added, proven), disabled...)
	sort.SliceStable(changes, func(i, j int) bool { return changes[i].path < changes[j].path })
	if len(changes) > guardBatchMaxRemovals || ctx.Err() != nil {
		return nil, false
	}
	return changes, true
}

// guardTestPaths splits the text entries that are test code into the files the
// task answers for and the files, dirty at dispatch, that can only receive a
// moved test. An addition-only file and a deleted file both qualify. Both lists
// are sorted by literal path.
func guardTestPaths(entries []guardNumstatEntry, dirty []string) (paths, destinations []string) {
	excluded := make(map[string]bool, len(dirty))
	for _, name := range dirty {
		excluded[name] = true
	}
	for _, entry := range entries {
		if entry.binary || entry.added+entry.deleted == 0 || testLanguageOf(entry.path) == nil {
			continue
		}
		if !excluded[entry.path] {
			paths = append(paths, entry.path)
		} else if entry.added > 0 {
			destinations = append(destinations, entry.path)
		}
	}
	sort.Strings(paths)
	sort.Strings(destinations)
	return paths, destinations
}

// guardTestFile is the comparison of one file with itself: the removed
// declarations and the added skips that its own lines do not explain, the names
// it gained, and the named skips it lost.
type guardTestFile struct {
	path      string
	removed   []testDecl
	skips     []testSkip
	added     []string
	lostSkips []testSkip
}

// guardTestReaders is how many Git children read test files at the same time.
// One process for each file, in turn, would spend the budget on starting Git.
const guardTestReaders = 4

// readGuardTestFiles reads the files in the order of paths. One refused read
// refuses all of them, and no further child starts after it.
func readGuardTestFiles(ctx context.Context, env platform.Env, baseline guardDispatchBaseline, paths []string) ([]guardTestFile, bool) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	files := make([]guardTestFile, len(paths))
	var next atomic.Int64
	var refused atomic.Bool
	var readers sync.WaitGroup
	for range min(guardTestReaders, len(paths)) {
		readers.Go(func() {
			for {
				i := int(next.Add(1)) - 1
				if i >= len(paths) {
					return
				}
				file, ok := readGuardTestFile(ctx, env, baseline, paths[i])
				if !ok {
					refused.Store(true)
					cancel()
					return
				}
				files[i] = file
			}
		})
	}
	readers.Wait()
	return files, !refused.Load()
}

// readGuardTestFile reads one whole-file patch and compares its two sides.
func readGuardTestFile(ctx context.Context, env platform.Env, baseline guardDispatchBaseline, relPath string) (guardTestFile, bool) {
	if ctx.Err() != nil {
		return guardTestFile{}, false
	}
	capture, ok := captureGuardCommand(ctx, env, guardPatchArgs(baseline.worktree, baseline.base, relPath, guardTestContext))
	if !ok || capture.waitErr != nil || capture.readErr != nil || capture.over || ctx.Err() != nil {
		return guardTestFile{}, false
	}
	before, after, ok := guardTestSides(relPath, capture.data)
	if !ok {
		return guardTestFile{}, false
	}
	return compareTestSides(relPath, before, after), true
}

// testSide is one side of a changed file: its lines and which of them the patch
// removed (old side) or added (new side).
type testSide struct {
	lines   []string
	changed []bool
}

// guardTestSides rebuilds both sides of a file from a patch that carries the
// whole file. A patch the parser refuses, a binary one, or one with a gap
// between its hunks is not evidence.
func guardTestSides(relPath, patch string) (before, after testSide, ok bool) {
	whole := true
	p := guardPatchParser{relPath: relPath}
	p.onLine = func(marker byte, oldLine, newLine int, content string) {
		if marker != '+' {
			whole = whole && oldLine == len(before.lines)+1
			before.lines = append(before.lines, content)
			before.changed = append(before.changed, marker == '-')
		}
		if marker != '-' {
			whole = whole && newLine == len(after.lines)+1
			after.lines = append(after.lines, content)
			after.changed = append(after.changed, marker == '+')
		}
	}
	if err := p.parse(patch); err != nil || p.binary || !whole {
		return testSide{}, testSide{}, false
	}
	return before, after, true
}

// compareTestSides pairs the tests of one file by declared name, one old for
// one new. When fewer remain, declarations on unchanged lines are the ones that
// stayed, and the later ones are reported.
//
// An added skip is new unless a removed line of the file held the same skip:
// the same text (a moved line), or the same named test already disabled (a
// rewritten declaration).
func compareTestSides(relPath string, before, after testSide) guardTestFile {
	oldScan := scanTestSource(relPath, before.lines)
	newScan := scanTestSource(relPath, after.lines)
	file := guardTestFile{path: relPath}

	left := map[string]int{}
	for _, decl := range newScan.decls {
		left[decl.name]++
	}
	gone := make([]bool, len(oldScan.decls))
	for _, pass := range []bool{false, true} {
		for i, decl := range oldScan.decls {
			if before.touched(decl.first, decl.last) != pass {
				continue
			}
			if left[decl.name] > 0 {
				left[decl.name]--
			} else {
				gone[i] = true
			}
		}
	}
	for i, decl := range oldScan.decls {
		if gone[i] {
			file.removed = append(file.removed, decl)
		}
	}
	for name, count := range left {
		if count > 0 {
			file.added = append(file.added, name)
		}
	}

	var lost []testSkip
	byText, byTest := map[string][]int{}, map[string][]int{}
	for _, skip := range oldScan.skips {
		if !before.touched(skip.line, skip.line) {
			continue
		}
		byText[skip.text] = append(byText[skip.text], len(lost))
		if skip.name != "" {
			byTest[skip.test()] = append(byTest[skip.test()], len(lost))
		}
		lost = append(lost, skip)
	}
	used := make([]bool, len(lost))
	take := func(pool map[string][]int, key string) bool {
		for len(pool[key]) > 0 {
			i := pool[key][0]
			pool[key] = pool[key][1:]
			if !used[i] {
				used[i] = true
				return true
			}
		}
		return false
	}
	for _, skip := range newScan.skips {
		if !after.touched(skip.line, skip.line) {
			continue
		}
		if skip.name != "" && take(byTest, skip.test()) || take(byText, skip.text) {
			continue
		}
		file.skips = append(file.skips, skip)
	}
	removedNames := map[string]bool{}
	for _, decl := range file.removed {
		removedNames[decl.name] = true
	}
	for i, skip := range lost {
		if !used[i] && skip.name != "" && removedNames[skip.name] {
			file.lostSkips = append(file.lostSkips, skip)
		}
	}
	return file
}

// touched reports whether the patch changed a line of the 1-based range.
func (s testSide) touched(first, last int) bool {
	for line := first; line <= last && line <= len(s.changed); line++ {
		if s.changed[line-1] {
			return true
		}
	}
	return false
}

// unexplainedTestRemoval reports whether a removed name is still in no other
// file of the change.
func unexplainedTestRemoval(files []guardTestFile, added map[string]bool) bool {
	for _, file := range files {
		for _, decl := range file.removed {
			if !added[decl.name] {
				return true
			}
		}
	}
	return false
}

// addDirtyTestNames adds the names that the files dirty at dispatch gained
// since the base commit. False means one of them was not read whole.
func addDirtyTestNames(ctx context.Context, env platform.Env, baseline guardDispatchBaseline, paths []string, added map[string]bool) bool {
	if len(paths) > guardBatchMaxPaths {
		return false
	}
	files, ok := readGuardTestFiles(ctx, env, baseline, paths)
	if !ok {
		return false
	}
	for _, file := range files {
		for _, name := range file.added {
			added[name] = true
		}
	}
	return true
}

// addUntrackedTestNames adds the names declared in the untracked test files
// that Git does not ignore. The files together stay inside guardPatchLimit
// bytes. False means the list or one file was not read whole: past a cap,
// unreadable, or not a regular file. A symlink is never followed.
//
// The changes are the tests that moved here and are disabled here. A skip that
// the test already had before the move does not count, nor does a file that was
// already untracked at dispatch, nor a name that is also declared here without
// a skip.
func addUntrackedTestNames(ctx context.Context, env platform.Env, baseline guardDispatchBaseline, files []guardTestFile, added map[string]bool) ([]guardTestChange, bool) {
	moved := map[string][]testSkip{}
	for _, file := range files {
		for _, decl := range file.removed {
			if !added[decl.name] {
				moved[decl.name] = append(moved[decl.name], decl.skips...)
			}
		}
	}
	enabled := map[string]bool{}
	disabled := map[string]guardTestChange{}
	worktree := baseline.worktree
	capture, ok := captureGuardCommand(ctx, env, []string{
		"-C", worktree,
		"--no-pager",
		"-c", "core.fsmonitor=false",
		"ls-files", "--others", "--exclude-standard", "-z", "--",
	})
	if !ok || capture.waitErr != nil || capture.readErr != nil || capture.over {
		return nil, false
	}
	if capture.data != "" && !strings.HasSuffix(capture.data, "\x00") {
		return nil, false
	}
	read, budget := 0, int64(guardPatchLimit)
	for _, relPath := range strings.Split(capture.data, "\x00") {
		if relPath == "" || testLanguageOf(relPath) == nil {
			continue
		}
		if read++; read > guardBatchMaxPaths || ctx.Err() != nil || !validGuardRelativePath(relPath) {
			return nil, false
		}
		text, ok := readGuardUntracked(filepath.Join(worktree, filepath.FromSlash(relPath)), budget)
		if !ok {
			return nil, false
		}
		budget -= int64(len(text))
		atDispatch := untrackedAtDispatch(relPath, baseline.dirty)
		for _, decl := range scanTestSource(relPath, strings.Split(text, "\n")).decls {
			added[decl.name] = true
			before, isMoved := moved[decl.name]
			if !isMoved {
				continue
			}
			skip, weaker := newTestSkip(decl.skips, before)
			if !weaker || atDispatch {
				enabled[decl.name] = true
			} else if _, found := disabled[decl.name]; !found {
				disabled[decl.name] = guardTestChange{path: relPath, newLine: skip.line, category: guardTestSkipped}
			}
		}
	}
	var changes []guardTestChange
	for name, change := range disabled {
		if !enabled[name] {
			changes = append(changes, change)
		}
	}
	sort.Slice(changes, func(i, j int) bool {
		a, b := changes[i], changes[j]
		return a.path < b.path || a.path == b.path && a.newLine < b.newLine
	})
	return slices.Compact(changes), ctx.Err() == nil
}

// newTestSkip is the first skip of a moved test that it did not have before:
// neither the same text nor, for a form on the declaration, any such form.
func newTestSkip(now, before []testSkip) (testSkip, bool) {
	for _, skip := range now {
		if !slices.ContainsFunc(before, func(old testSkip) bool {
			return old.text == skip.text || skip.name != "" && old.name == skip.name
		}) {
			return skip, true
		}
	}
	return testSkip{}, false
}

// untrackedAtDispatch reports a file that the dispatch snapshot already held,
// by its own path or by the untracked directory that Git lists instead of it.
func untrackedAtDispatch(relPath string, dirty []string) bool {
	return slices.ContainsFunc(dirty, func(name string) bool {
		return name == relPath || strings.HasSuffix(name, "/") && strings.HasPrefix(relPath, name)
	})
}

// readGuardUntracked reads one regular file of at most limit bytes, refusing a
// symlink in its last component.
func readGuardUntracked(file string, limit int64) (string, bool) {
	f, err := platform.OpenRegularFileNoFollow(file)
	if err != nil {
		return "", false
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil || int64(len(data)) > limit {
		return "", false
	}
	return string(data), true
}

// guardTestChanges joins the files into the final list, in path order, with the
// removals of a file before its skips. A removal is reported only when no file
// of the change adds its name and every possible destination was read. A named
// skip that came with its test from another file was already there.
func guardTestChanges(files []guardTestFile, added map[string]bool, proven bool) []guardTestChange {
	carried := map[string]int{}
	for _, file := range files {
		for _, skip := range file.lostSkips {
			carried[skip.test()]++
		}
	}
	changes := []guardTestChange{}
	for _, file := range files {
		for _, decl := range file.removed {
			if proven && !added[decl.name] {
				changes = append(changes, guardTestChange{path: file.path, oldLine: decl.line, category: guardTestRemoved})
			}
		}
		reported := 0
		for _, skip := range file.skips {
			if skip.name != "" && carried[skip.test()] > 0 {
				carried[skip.test()]--
				continue
			}
			if skip.line != reported {
				changes = append(changes, guardTestChange{path: file.path, newLine: skip.line, category: guardTestSkipped})
				reported = skip.line
			}
		}
	}
	return changes
}

// guardPatchArgs is the read-only single-file diff of the guard collectors,
// with the given number of context lines.
func guardPatchArgs(tree, base, relPath string, contextLines int) []string {
	return []string{
		"--no-replace-objects",
		"-C", tree,
		"--literal-pathspecs",
		"--no-pager",
		"-c", "color.ui=false",
		"-c", "core.autocrlf=false",
		"diff",
		"--no-color",
		"--no-ext-diff",
		"--no-textconv",
		"--no-renames",
		"--ignore-submodules=all",
		"--inter-hunk-context=0",
		"-U" + strconv.Itoa(contextLines),
		base,
		"--",
		relPath,
	}
}
