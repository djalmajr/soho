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
// A skip is paired by the test that holds it: with the skips the same test had
// before, in this file or in the one it came from. Only their number counts, not
// their text or condition, so a new reason or a formatter is silent, and so is a
// condition made wider. A skip on a test that is new in the change is silent: no
// file loses a test of that name, so nothing got weaker. A suite or class with
// only new tests is the same. The other skips that belong to no test pair by
// title or text, also with a test that lost the same line to a helper. .only is
// always reported.
//
// The reads are not one snapshot. When there is something to report, the
// inventory and, when it was used, the list of untracked files are taken again,
// and a difference makes the audit unavailable. A rewrite between the two that
// keeps the line counts of every file is not seen.
func collectGuardTests(ctx context.Context, env platform.Env, baseline guardDispatchBaseline) ([]guardTestChange, bool) {
	inventory, ok := guardTestInventory(ctx, env, baseline)
	if !ok {
		return nil, false
	}
	entries, err := parseGuardNumstat(inventory)
	if err != nil {
		return nil, false
	}
	paths, dirty := guardTestPaths(entries, baseline.dirty)
	if len(paths) > guardBatchMaxPaths {
		return nil, false
	}
	files, ok := readGuardTestFiles(ctx, env, baseline, paths)
	if !ok {
		return nil, false
	}
	tests := newChangedTests(files)
	proven := true
	if tests.unexplainedRemoval(files) || tests.skippedNewTest(files) {
		var others []guardTestFile
		if len(dirty) <= guardBatchMaxPaths {
			others, proven = readGuardTestFiles(ctx, env, baseline, dirty)
		} else {
			proven = false
		}
		if proven {
			tests.add(others)
		}
	}
	var disabled []guardTestChange
	untracked, listed := "", false
	if proven && tests.unexplainedRemoval(files) {
		if untracked, proven = guardUntracked(ctx, env, baseline.worktree); proven {
			listed = true
			disabled, proven = tests.addUntracked(ctx, baseline, files, untracked)
		}
	}
	changes := append(tests.changes(files, proven), disabled...)
	sort.SliceStable(changes, func(i, j int) bool { return changes[i].path < changes[j].path })
	if len(changes) > guardBatchMaxRemovals || ctx.Err() != nil {
		return nil, false
	}
	if len(changes) == 0 {
		return changes, true
	}
	if again, ok := guardTestInventory(ctx, env, baseline); !ok || again != inventory {
		return nil, false
	}
	if listed {
		if again, ok := guardUntracked(ctx, env, baseline.worktree); !ok || again != untracked {
			return nil, false
		}
	}
	return changes, true
}

// guardTestInventory is the raw numstat of the change, read whole.
func guardTestInventory(ctx context.Context, env platform.Env, baseline guardDispatchBaseline) (string, bool) {
	capture, ok := captureGuardNumstat(ctx, env, baseline)
	if !ok || capture.waitErr != nil || capture.readErr != nil || capture.over || ctx.Err() != nil {
		return "", false
	}
	return capture.data, true
}

// guardUntracked is the raw list of the untracked files that Git does not
// ignore, read whole.
func guardUntracked(ctx context.Context, env platform.Env, worktree string) (string, bool) {
	capture, ok := captureGuardCommand(ctx, env, []string{
		"-C", worktree,
		"--no-pager",
		"-c", "core.fsmonitor=false",
		"ls-files", "--others", "--exclude-standard", "-z", "--",
	})
	if !ok || capture.waitErr != nil || capture.readErr != nil || capture.over || ctx.Err() != nil {
		return "", false
	}
	if capture.data != "" && !strings.HasSuffix(capture.data, "\x00") {
		return "", false
	}
	return capture.data, true
}

// guardTestPaths splits the text entries that are test code into the files the
// task answers for and the files dirty at dispatch, that only tell where a moved
// test went or came from. An addition-only file and a deleted file both qualify. Both lists
// are sorted by literal path.
func guardTestPaths(entries []guardNumstatEntry, dirty []string) (paths, others []string) {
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
		} else {
			others = append(others, entry.path)
		}
	}
	sort.Strings(paths)
	sort.Strings(others)
	return paths, others
}

// guardTestFile is the comparison of one file with itself. removed and added
// are the declarations that found no partner in the file. skips are the lines
// that disable a test that stayed. loose and lostLoose are the skips of no test
// that only one side has. decls are the declarations of the new side in source
// order, and stayed tells which of them found a partner.
type guardTestFile struct {
	path      string
	removed   []testDecl
	added     []testDecl
	skips     []int
	loose     []testSkip
	lostLoose []testSkip
	decls     []testDecl
	stayed    []bool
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

// testSide is one side of a changed file: its lines and, for each, the 1-based
// number of the same line on the other side, zero for a line that the patch
// removed (old side) or added (new side).
type testSide struct {
	lines []string
	peers []int
}

// guardTestSides rebuilds both sides of a file from a patch that carries the
// whole file. A patch the parser refuses, a binary one, or one with a gap
// between its hunks is not evidence.
func guardTestSides(relPath, patch string) (before, after testSide, ok bool) {
	whole := true
	peer := func(marker byte, other int) int {
		if marker != ' ' {
			return 0
		}
		return other
	}
	p := guardPatchParser{relPath: relPath}
	p.onLine = func(marker byte, oldLine, newLine int, content string) {
		if marker != '+' {
			whole = whole && oldLine == len(before.lines)+1
			before.lines = append(before.lines, content)
			before.peers = append(before.peers, peer(marker, newLine))
		}
		if marker != '-' {
			whole = whole && newLine == len(after.lines)+1
			after.lines = append(after.lines, content)
			after.peers = append(after.peers, peer(marker, oldLine))
		}
	}
	if err := p.parse(patch); err != nil || p.binary || !whole {
		return testSide{}, testSide{}, false
	}
	return before, after, true
}

// compareTestSides pairs the tests of one file by declared name, one old for
// one new: first the declarations on a line that both sides share, then the rest
// in order. When fewer remain, the later ones are reported.
func compareTestSides(relPath string, before, after testSide) guardTestFile {
	oldScan := scanTestSource(relPath, before.lines)
	newScan := scanTestSource(relPath, after.lines)
	file := guardTestFile{path: relPath, decls: newScan.decls, stayed: make([]bool, len(newScan.decls))}

	type place struct {
		name string
		line int
	}
	at := map[place]int{}
	for i, decl := range newScan.decls {
		at[place{decl.name, decl.last}] = i
	}
	partner := make([]int, len(oldScan.decls))
	for i, decl := range oldScan.decls {
		partner[i] = -1
		if j, ok := at[place{decl.name, before.peers[decl.last-1]}]; ok && !file.stayed[j] {
			partner[i], file.stayed[j] = j, true
		}
	}
	free := map[string][]int{}
	for j, decl := range newScan.decls {
		if !file.stayed[j] {
			free[decl.name] = append(free[decl.name], j)
		}
	}
	var freed []testSkip
	for i, decl := range oldScan.decls {
		if partner[i] < 0 && len(free[decl.name]) > 0 {
			partner[i] = free[decl.name][0]
			free[decl.name] = free[decl.name][1:]
			file.stayed[partner[i]] = true
		}
		if partner[i] < 0 {
			file.removed = append(file.removed, decl)
			freed = append(freed, decl.skips...)
			continue
		}
		freed = append(freed, gainedSkips(decl.skips, newScan.decls[partner[i]].skips, after.peers)...)
		for _, skip := range gainedSkips(newScan.decls[partner[i]].skips, decl.skips, before.peers) {
			file.skips = append(file.skips, skip.line)
		}
	}
	for j, decl := range newScan.decls {
		if !file.stayed[j] {
			file.added = append(file.added, decl)
		}
	}
	changed := func(skips []testSkip, side testSide) []testSkip {
		return slices.DeleteFunc(slices.Clone(skips), func(skip testSkip) bool { return side.peers[skip.line-1] != 0 })
	}
	file.loose, file.lostLoose = unpairedSkips(changed(newScan.loose, after), changed(oldScan.loose, before))
	file.loose = pulledOutSkips(file.loose, freed)
	return file
}

// gainedSkips lists the skips by which now exceeds before, two states of one
// test. The ones on a shared line pair first, then the same text, then the rest
// in order. peers maps the lines of before, and is nil when the test came from
// another file.
func gainedSkips(now, before []testSkip, peers []int) []testSkip {
	if len(now) <= len(before) {
		return nil
	}
	lines, texts := map[int]int{}, map[string]int{}
	spare := len(before)
	for _, old := range before {
		if peers != nil && peers[old.line-1] != 0 {
			lines[peers[old.line-1]]++
		} else {
			texts[old.text]++
		}
	}
	var left []testSkip
	for _, skip := range now {
		if lines[skip.line] > 0 {
			lines[skip.line]--
			spare--
		} else {
			left = append(left, skip)
		}
	}
	left = slices.DeleteFunc(left, func(skip testSkip) bool {
		if texts[skip.text] == 0 {
			return false
		}
		texts[skip.text]--
		spare--
		return true
	})
	return left[spare:]
}

// unpairedSkips drops from both lists the skips that share a key, one for one.
func unpairedSkips(now, before []testSkip) (gained, lost []testSkip) {
	count := map[string]int{}
	for _, skip := range before {
		count[skip.key()]++
	}
	for _, skip := range now {
		if count[skip.key()] > 0 {
			count[skip.key()]--
		} else {
			gained = append(gained, skip)
		}
	}
	for _, skip := range before {
		if count[skip.key()] > 0 {
			count[skip.key()]--
			lost = append(lost, skip)
		}
	}
	return gained, lost
}

// pulledOutSkips drops the skips of a helper that a test of the file had with
// the same text and no longer has: the condition moved out of the test. A skip of
// a suite or class is never one of them, because it reaches more tests.
func pulledOutSkips(loose, freed []testSkip) []testSkip {
	texts := map[string]int{}
	for _, skip := range freed {
		texts[skip.text]++
	}
	return slices.DeleteFunc(loose, func(skip testSkip) bool {
		if skip.focus || skip.name != "" || skip.scope > 0 || texts[skip.text] == 0 {
			return false
		}
		texts[skip.text]--
		return true
	})
}

// changedTests is what the whole change did to the test names: the names that a
// file gained, and the skips that the tests a file lost had there.
type changedTests struct {
	added map[string]bool
	lost  map[string][]testSkip
}

func newChangedTests(files []guardTestFile) *changedTests {
	tests := &changedTests{added: map[string]bool{}, lost: map[string][]testSkip{}}
	tests.add(files)
	return tests
}

func (t *changedTests) add(files []guardTestFile) {
	for _, file := range files {
		for _, decl := range file.added {
			t.added[decl.name] = true
		}
		for _, decl := range file.removed {
			t.lost[decl.name] = append(t.lost[decl.name], decl.skips...)
		}
	}
}

// isNew reports a name that no file of the change loses.
func (t *changedTests) isNew(name string) bool {
	_, lost := t.lost[name]
	return !lost
}

// unexplainedRemoval reports whether a removed name is still in no other file
// of the change.
func (t *changedTests) unexplainedRemoval(files []guardTestFile) bool {
	for _, file := range files {
		for _, decl := range file.removed {
			if !t.added[decl.name] {
				return true
			}
		}
	}
	return false
}

// skippedNewTest reports whether a skip depends on a test that looks new, so
// the files dirty at dispatch must say whether it came from one of them.
func (t *changedTests) skippedNewTest(files []guardTestFile) bool {
	for _, file := range files {
		for _, decl := range file.added {
			if len(decl.skips) > 0 && t.isNew(decl.name) {
				return true
			}
		}
		for _, skip := range file.loose {
			if skip.scope > 0 {
				return true
			}
		}
	}
	return false
}

// addUntracked adds the names declared in the untracked test files of a raw
// list. The files together stay inside guardPatchLimit bytes. False means that
// one file was not read whole: past a cap, unreadable, or not a regular file. A
// symlink is never followed.
//
// The changes are the tests that moved here and are disabled here, one for each
// test. A file that was already untracked at dispatch does not count, nor does a
// name that is also declared here without a new skip.
func (t *changedTests) addUntracked(ctx context.Context, baseline guardDispatchBaseline, files []guardTestFile, list string) ([]guardTestChange, bool) {
	moved := map[string]bool{}
	for _, file := range files {
		for _, decl := range file.removed {
			if !t.added[decl.name] {
				moved[decl.name] = true
			}
		}
	}
	enabled := map[string]bool{}
	disabled := map[string]guardTestChange{}
	read, budget := 0, int64(guardPatchLimit)
	for _, relPath := range strings.Split(list, "\x00") {
		if relPath == "" || testLanguageOf(relPath) == nil {
			continue
		}
		if read++; read > guardBatchMaxPaths || ctx.Err() != nil || !validGuardRelativePath(relPath) {
			return nil, false
		}
		text, ok := readGuardUntracked(filepath.Join(baseline.worktree, filepath.FromSlash(relPath)), budget)
		if !ok {
			return nil, false
		}
		budget -= int64(len(text))
		atDispatch := untrackedAtDispatch(relPath, baseline.dirty)
		for _, decl := range scanTestSource(relPath, strings.Split(text, "\n")).decls {
			t.added[decl.name] = true
			if !moved[decl.name] {
				continue
			}
			gained := gainedSkips(decl.skips, t.lost[decl.name], nil)
			if len(gained) == 0 || atDispatch {
				enabled[decl.name] = true
			} else if _, found := disabled[decl.name]; !found {
				disabled[decl.name] = guardTestChange{path: relPath, newLine: gained[0].line, category: guardTestSkipped}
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

// untrackedAtDispatch reports a file that the dispatch snapshot already held,
// by its own path or by the untracked directory that Git lists instead of it.
func untrackedAtDispatch(relPath string, dirty []string) bool {
	return slices.ContainsFunc(dirty, func(name string) bool {
		return name == relPath || strings.HasSuffix(name, "/") && strings.HasPrefix(relPath, name)
	})
}

// changes joins the files into the final list, in path order, with the removals
// of a file before its skips and one entry for each skipped line. A removal is
// reported only when no file of the change adds its name and every possible
// destination was read (proven).
func (t *changedTests) changes(files []guardTestFile, proven bool) []guardTestChange {
	var lost []testSkip
	for _, file := range files {
		lost = append(lost, file.lostLoose...)
	}
	changes := []guardTestChange{}
	for _, file := range files {
		for _, decl := range file.removed {
			if proven && !t.added[decl.name] {
				changes = append(changes, guardTestChange{path: file.path, oldLine: decl.line, category: guardTestRemoved})
			}
		}
		lines := slices.Clone(file.skips)
		for _, decl := range file.added {
			if t.isNew(decl.name) {
				continue
			}
			for _, skip := range gainedSkips(decl.skips, t.lost[decl.name], nil) {
				lines = append(lines, skip.line)
			}
		}
		var loose []testSkip
		loose, lost = unpairedSkips(file.loose, lost)
		weakened := t.weakenedBefore(file)
		for _, skip := range loose {
			if !newSuite(file, skip, weakened) {
				lines = append(lines, skip.line)
			}
		}
		slices.Sort(lines)
		for _, line := range slices.Compact(lines) {
			changes = append(changes, guardTestChange{path: file.path, newLine: line, category: guardTestSkipped})
		}
	}
	return changes
}

// weakenedBefore counts, for each prefix of the declarations of a file, the
// tests that are not new in the change.
func (t *changedTests) weakenedBefore(file guardTestFile) []int {
	counts := make([]int, len(file.decls)+1)
	for i, decl := range file.decls {
		counts[i+1] = counts[i]
		if file.stayed[i] || !t.isNew(decl.name) {
			counts[i+1]++
		}
	}
	return counts
}

// newSuite reports a skipped suite or class that holds tests, all of them new
// in the change.
func newSuite(file guardTestFile, skip testSkip, weakened []int) bool {
	if skip.focus || skip.scope == 0 {
		return false
	}
	offset := func(end int) int {
		return sort.Search(len(file.decls), func(i int) bool { return file.decls[i].at >= end })
	}
	first, last := offset(skip.offset), offset(skip.scope)
	return last > first && weakened[last] == weakened[first]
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
